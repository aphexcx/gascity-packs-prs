// Package app owns the service lifecycle. The socket is served before any disk
// recovery or remote I/O; one cancellable generation owns all inbound workers.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/arrival"
	"gchat-adapter/internal/catchup"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/events"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/server"
	"gchat-adapter/internal/stopwatch"
	"gchat-adapter/internal/token"
)

type Options struct {
	EnvFile, SettingsPath string
	Logger                *slog.Logger
	// Notify sends a single operator notification per incident. Tests replace it.
	Notify func(context.Context, string, string) error
	// RetryDelay is for inbound's bounded delivery retries; zero keeps its 1s default.
	RetryDelay   time.Duration
	mailTimeout  time.Duration
	wakeTimeout  time.Duration
	pollInterval time.Duration
	inboundNow   func() time.Time
	accountsTick time.Duration
	// KeyholderRetry shortens how often a managed credential re-asks a refusing
	// key holder; zero keeps the 30s default. Tests set it.
	KeyholderRetry time.Duration
}

var errIdentityChanged = errors.New("app: observed identity changed; rebuilding client")

type application struct {
	lookupWarnings *principal.WarningLog
	// owners is the one answer to who is an owner, on root's fixed directory;
	// each use pairs it with the current settings.
	owners                *owners.Book
	arrival               *ack.Service
	watch                 *stopwatch.Writer
	stateDir              string
	accounts              *accounts.Book
	clashWarned           atomic.Bool
	announceMu            sync.Mutex // excludes a second announce, and guards met
	met                   bool       // the first service has written its past into the shared folder
	waits                 bool       // a second service has not met the first yet; set before the workers start
	cfg                   *config.Config
	opts                  Options
	log                   *slog.Logger
	l                     *ledger.Ledger
	mu                    sync.Mutex
	stateMu               sync.Mutex // excludes app health transitions during POST /state
	mediaResetMu          sync.Mutex // excludes local cleanup during POST /state
	noticeStateMu         sync.Mutex // orders notice passes with state replacement
	s                     *server.Server
	manager               atomic.Pointer[events.Manager]
	chatClient            atomic.Pointer[chat.Client]
	noticeProvider        atomic.Pointer[noticeProvider]
	credentialHold        atomic.Bool
	identityDiscoveryHeld atomic.Bool
	neverSilent           *neversilent.Engine
	loaded                atomic.Bool
	lastEvent             atomic.Int64
	handMu                sync.Mutex
	inHand, heard, free   time.Time // guarded by handMu; see hears
	ran                   bool      // it ran within the last minutes, before this start
	turnedReady           chan struct{}
	gcDown                atomic.Bool
	registrationMu        sync.Mutex
	registrationNeeded    atomic.Bool
	healthyGeneration     atomic.Bool
	restartDelay          time.Duration // owned by the run loop
	resume                chan struct{}
	spaceJoined           chan struct{}
	notices               chan notification
	noticeMu              sync.Mutex
	notified              map[string]bool
	legacyWarning         sync.Once
	stateLock             *StateLock
	lockWarning           sync.Once
}

func Run(ctx context.Context, cfg *config.Config) error { return RunWithOptions(ctx, cfg, Options{}) }

func RunWithOptions(ctx context.Context, cfg *config.Config, opts Options) (ended error) {
	if cfg == nil {
		return errors.New("app: config is required")
	}
	copy := *cfg
	cfg = &copy
	if cfg.Secrets.ServiceSocket == "" {
		cfg.Secrets.ServiceSocket = filepath.Join(filepath.Dir(cfg.Endpoints.StateFile), "adapter.sock")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	stateDir := os.Getenv("GC_SERVICE_STATE_ROOT")
	if stateDir == "" {
		stateDir = filepath.Dir(cfg.Endpoints.StateFile)
	}
	var a *application // assigned below, before any arrival can run
	service, watch, err := arrival.New(arrival.Options{Acknowledgement: cfg.Acknowledgement, StateDir: stateDir,
		Log:  func(message string) { opts.Logger.Warn(message) },
		Chat: func() *chat.Client { return a.chatClient.Load() }})
	if err != nil {
		return err
	}
	// The writer drains last, after every producer below has stopped.
	defer watch.Close()
	lock, err := LockState(cfg.Endpoints.StateFile)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lock.RecordSocket(cfg.Secrets.ServiceSocket); err != nil {
		return err
	}
	a = &application{cfg: cfg, opts: opts, log: opts.Logger, l: ledger.New(), resume: make(chan struct{}, 1), spaceJoined: make(chan struct{}, 1), turnedReady: make(chan struct{}, 1), notices: make(chan notification, 8), notified: map[string]bool{}}
	a.watch, a.arrival, a.stateDir = watch, service, stateDir
	a.accounts = accounts.Open(cfg.City, cfg.Service, func(s string) { a.log.Warn(s, "operation", "accounts") })
	last := a.accounts.Last()
	a.heard, a.ran = last.Heard, last.Runs()
	// It ends by itself, and not by a restart. Only the owner of the state lock
	// says so: a second copy of the adapter ends above.
	defer func() {
		if ended != nil && ctx.Err() == nil {
			a.accounts.Stopped()
		}
	}()
	a.owners = owners.New(nil, a.log)
	a.owners.With(cfg.Secrets.Owners).NoteSettings()
	a.stateLock = lock
	a.l.SetSaveGuard(a.checkStateLock)
	s, err := server.New(server.Options{Stopwatch: a.watch, Config: cfg, Ledger: a.l, LedgerMu: &a.mu, LedgerPath: cfg.Endpoints.StateFile, LedgerReady: a.loaded.Load, SettingsPath: opts.SettingsPath, Logger: a.log, Owners: a.owners, LastEvent: func() time.Time {
		if n := a.lastEvent.Load(); n != 0 {
			return time.Unix(0, n)
		}
		return time.Time{}
	}, SubscriptionStatus: func() (int, time.Time, ledger.SubscriptionState, error) {
		if m := a.manager.Load(); m != nil {
			err, failures, next, state := m.Status()
			return failures, next, state, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		return 0, time.Time{}, a.l.Subscription, nil
	}, StateChanged: func(context.Context) error { signal(a.resume); return nil }})
	if err != nil {
		return err
	}
	a.s = s
	if err = prepareSocket(cfg.Secrets.ServiceSocket); err != nil {
		s.Close()
		return err
	}
	ln, err := s.Listen()
	if err != nil {
		s.Close()
		return err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go ack.KeepPruned(serviceCtx, a.stateDir)
	defer s.Close()
	h := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/state" {
			// Acquire the cleanup exclusion first: waiting for a download must
			// never hold the health lock needed by a reload that cancels it.
			a.mediaResetMu.Lock()
			defer a.mediaResetMu.Unlock()
			a.stateMu.Lock()
			defer a.stateMu.Unlock()
			a.noticeStateMu.Lock()
			defer a.noticeStateMu.Unlock()
			if err := a.checkStateLock(); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
		}
		s.ServeHTTP(w, r)
	}), BaseContext: func(net.Listener) context.Context { return serviceCtx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 25 * time.Second, IdleTimeout: time.Minute}
	httpDone := make(chan error, 1)
	go func() { httpDone <- h.Serve(ln) }()
	workerDone := make(chan error, 1)
	go func() { workerDone <- a.run(serviceCtx) }()
	var result error
	workerStopped := false
	select {
	case result = <-workerDone:
		workerStopped = true
	case err = <-httpDone:
		if !errors.Is(err, http.ErrServerClosed) {
			result = err
		}
	case <-ctx.Done():
	}
	cancel()
	// gc allows only two seconds before SIGKILL. Stop intake and checkpoint
	// before waiting on any request or worker; request contexts share cancellation.
	s.Close()
	result = errors.Join(result, a.saveShutdownState(cfg.Endpoints.StateFile))
	shutdownCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := h.Shutdown(shutdownCtx); err != nil {
		_ = h.Close()
		if !errors.Is(err, context.DeadlineExceeded) {
			result = errors.Join(result, err)
		}
	}
	_ = ln.Close()
	if !workerStopped {
		select {
		case err := <-workerDone:
			workerStopped = true
			result = errors.Join(result, err)
		case <-shutdownCtx.Done():
		}
	}
	// Capture any completion during the drain without depending on it for the
	// first durable checkpoint. The original path is immutable across reloads.
	if workerStopped && shutdownCtx.Err() == nil {
		result = errors.Join(result, a.saveShutdownState(cfg.Endpoints.StateFile))
	}
	return result
}

func (a *application) saveShutdownState(path string) error {
	if !a.loaded.Load() {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c := a.chatClient.Load(); c != nil {
		if id, _ := c.ObservedIdentityUserID(); id != "" {
			a.l.IdentityUserID = id
		}
	}
	return a.l.Save(path)
}

func prepareSocket(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("app: socket path %s is not a socket", path)
	}
	c, err := net.DialTimeout("unix", path, 50*time.Millisecond)
	if err == nil {
		c.Close()
		return fmt.Errorf("app: service already holds socket %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("app: cannot verify stale socket %s: %w", path, err)
	}
	return RemoveSocket(path, info)
}

func (a *application) health(state, reason string) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.checkStateLock() != nil {
		return
	}
	cfg := a.s.Config() // the run loop replaces a.cfg on a settings reload
	reason = cfg.Hint(reason)
	if state == "ready" {
		a.healthyGeneration.Store(true)
	}
	if a.s.Health() == (server.Health{State: state, Reason: reason}) {
		return
	}
	a.s.SetHealth(server.Health{State: state, Reason: reason})
	if state == "ready" {
		signal(a.turnedReady)
	}
	if a.log != nil {
		a.log.Debug("adapter health changed", "state", state, "reason", reason)
	}
}

// Save callers may already hold the ledger or state mutex. Only the server's
// independent health mutex is used here, keeping the ownership check reentrant.
func (a *application) checkStateLock() error {
	if a.stateLock == nil {
		return nil
	}
	err := a.stateLock.Check()
	if err != nil {
		a.lockWarning.Do(func() {
			if a.log != nil {
				a.log.Error("state lock ownership lost", "operation", "state_lock")
			}
		})
		if a.s != nil {
			a.s.SetHealth(server.Health{State: "recovery-required", Reason: err.Error()})
		}
	}
	return err
}

func (a *application) run(ctx context.Context) error {
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	l, fresh, err := ledger.LoadWithOrigin(a.cfg.Endpoints.StateFile, ledger.Established(a.cfg.SecretsDir))
	recovery := errors.Is(err, ledger.ErrRecoveryRequired)
	if err != nil && !recovery {
		return err
	}
	if recovery {
		a.health("recovery-required", "ledger is missing or invalid; restore a backup or explicitly reset state")
	} else {
		var retired []string
		a.mu.Lock()
		*a.l = *l
		a.l.SetSaveGuard(a.checkStateLock)
		if fresh {
			a.l.HistoryFloor = time.Now().UTC().Add(-a.cfg.FirstStartWindow())
		} else {
			retired, err = catchup.InitializeHistoryWithReport(a.l, a.cfg, time.Now(), a.log)
			if err != nil {
				a.mu.Unlock()
				return err
			}
		}
		err = a.l.Save(a.cfg.Endpoints.StateFile)
		a.mu.Unlock()
		if err != nil {
			return err
		}
		if err = ledger.MarkEstablished(a.cfg.SecretsDir); err != nil {
			return err
		}
		a.noticeHistoryRetired(retired)
		a.loaded.Store(true)
	}
	if err = canonicalize(a.cfg); err != nil {
		return err
	}
	initialMediaRoot, statePath := a.cfg.Endpoints.MediaDir, a.cfg.Endpoints.StateFile
	if !recovery {
		if err = a.rememberMediaRoots(initialMediaRoot); err != nil {
			return err
		}
	}
	a.s.SetConfig(*a.cfg)
	if err = a.meetAccounts(ctx); err != nil {
		return err
	}
	source, err := NewSource(a.cfg)
	if err != nil {
		return err
	}
	source.SetRetryInterval(a.opts.KeyholderRetry)
	reload := make(chan struct{}, 1)
	stopWatch := watchToken(ctx, source, reload)
	defer func() { stopWatch() }()
	a.neverSilent, err = a.newNeverSilent()
	if err != nil {
		return err
	}
	a.s.SetNeverSilent(a.neverSilent)
	var auxiliaries sync.WaitGroup
	accountsClash := make(chan error, 1)
	auxiliaries.Go(func() { a.keepAnnounced(ctx, accountsClash) })
	auxiliaries.Go(func() { a.pollMediaCleanup(ctx, initialMediaRoot, statePath) })
	auxiliaries.Go(func() { a.notifyLoop(ctx) })
	auxiliaries.Go(func() { a.pollNeverSilent(ctx) })
	// Sweeps belong to the service, not a credential generation. A reload does
	// not cancel a recording operation halfway through its gc callback.
	registered := &atomic.Bool{}
	g := gcclient.New(a.cfg.Secrets.GCAPIBase, a.cfg.Secrets.CityName)
	a.s.SetClients(nil, g)
	auxiliaries.Go(func() {
		_ = a.ensureRegistered(ctx, registered)
	})
	auxiliaries.Go(func() { a.retryPending(ctx, registered) })
	var generationCancel context.CancelFunc
	var generationDone chan error
	stopGeneration := func() {
		if generationCancel != nil {
			generationCancel()
			<-generationDone
			generationCancel = nil
			generationDone = nil
		}
	}
	defer func() {
		cancelRun()
		stopGeneration()
		auxiliaries.Wait()
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var retry <-chan time.Time
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	var lastCredentialFailure time.Time
	reloaded := false
	settingsBytes, _ := os.ReadFile(a.opts.SettingsPath)
	start := func() {
		if a.checkStateLock() != nil || recovery || a.credentialHold.Load() || generationDone != nil {
			return
		}
		if source.State() != token.Ready {
			// The outage is saved before health shows it.
			a.credentialsRefused(source)
			a.health("needs-sign-in", "credential missing or revoked; run gc gchat auth")
			return
		}
		a.health("initializing", "connecting and reconciling subscriptions")
		if err := a.s.Drain(ctx); err != nil {
			return
		}
		if c := a.chatClient.Load(); c != nil {
			if err := a.persistIdentity(c); err != nil && !errors.Is(err, errIdentityChanged) {
				a.log.Warn("identity persistence failed", "operation", "identity")
				a.health("initializing", "identity persistence failed; retrying")
				retryTimer = time.NewTimer(time.Second)
				retry = retryTimer.C
				return
			}
		}
		gctx, cancel := context.WithCancel(ctx)
		generationCancel = cancel
		generationDone = make(chan error, 1)
		done := generationDone
		wasReloaded := reloaded
		reloaded = false
		go func() { done <- a.generation(gctx, source, wasReloaded, registered) }()
	}
	start()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-accountsClash:
			return err
		case <-a.resume:
			if a.checkStateLock() != nil {
				continue
			}
			// /state is only admitted while recovery-required, when no generation
			// owns the ledger. It has already replaced and saved the shared value.
			if err = a.rememberMediaRoots(initialMediaRoot, a.cfg.Endpoints.MediaDir); err != nil {
				return err
			}
			recovery = false
			a.loaded.Store(true)
			a.credentialHold.Store(false)
			start()
		case <-reload:
			if !recovery {
				a.health("initializing", "credentials replaced; rebuilding clients")
			}
			stopGeneration()
			a.credentialHold.Store(false)
			lastCredentialFailure = time.Time{}
			reloaded = true
			a.credentialsRecovered()
			a.restartDelay = time.Second
			start()
		case err := <-generationDone:
			generationCancel()
			generationCancel = nil
			generationDone = nil
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, errIdentityChanged) {
				start()
				continue
			}
			var setting *accounts.SettingError
			if errors.As(err, &setting) {
				return err
			}
			bounded := false
			if credentialsError(err) && source.State() == token.Ready {
				a.health("initializing", "refreshing rejected credential")
				state, refreshErr := source.RefreshNow(ctx)
				if ctx.Err() != nil {
					return nil
				}
				if state == token.Ready && refreshErr == nil {
					now := time.Now()
					bounded = !lastCredentialFailure.IsZero() && now.Sub(lastCredentialFailure) <= 5*time.Minute
					lastCredentialFailure = now
					if !bounded {
						a.mu.Lock()
						a.l.Counters["credential_refresh_restarts"]++
						saveErr := a.l.Save(a.cfg.Endpoints.StateFile)
						a.mu.Unlock()
						if saveErr != nil {
							return saveErr
						}
						start()
						continue
					}
				}
			} else if !credentialsError(err) {
				lastCredentialFailure = time.Time{}
			}
			if bounded && source.Managed() {
				// The key holder still mints, so the credential is not the
				// problem: Chat refuses this user (no Chat app configured, Chat
				// off for the user, or a brand-new user with no conversation
				// yet). Nothing to sign in to; keep retrying, and say so once.
				a.health("initializing", "Chat refuses the key holder's token; check the Chat API configuration and the user's Chat access, or send the user a first message; retrying")
				a.log.Warn("chat refuses the managed credential; retrying", "cause", safeReason("repeated credential rejection", err))
				a.notice("chat-access")
				retryTimer = time.NewTimer(a.nextRestartDelay())
				retry = retryTimer.C
			} else if source.State() != token.Ready || bounded {
				a.credentialHold.Store(true)
				reason := "credential rejected; run gc gchat auth"
				if bounded {
					reason = "two consecutive credential rejections within five minutes after refresh; run gc gchat auth"
					a.log.Warn("credential refresh recovery exhausted", "cause", safeReason("repeated credential rejection", err))
				}
				a.credentialsRefused(source)
				a.health("needs-sign-in", reason)
			} else {
				a.health("initializing", safeReason("connection interrupted; retrying", err))
				a.log.Warn("adapter connection interrupted", "operation", "connect", "cause", safeReason("retrying", err))
				retryTimer = time.NewTimer(a.nextRestartDelay())
				retry = retryTimer.C
			}
		case <-retry:
			retry = nil
			start()
		case <-ticker.C:
			if a.checkStateLock() != nil {
				recovery = true
				stopGeneration()
				continue
			}
			if a.opts.EnvFile != "" && a.opts.SettingsPath != "" {
				data, readErr := os.ReadFile(a.opts.SettingsPath)
				if readErr == nil && !bytes.Equal(data, settingsBytes) {
					settingsBytes = data
					next, loadErr := a.loadSettings()
					if loadErr != nil {
						a.log.Warn("settings replacement rejected; keeping previous settings", "operation", "settings_reload")
					} else {
						if !recovery {
							a.health("initializing", "settings changed; rebuilding clients")
						}
						stopGeneration()
						if !recovery {
							if err = a.rememberMediaRoots(a.cfg.Endpoints.MediaDir, next.Endpoints.MediaDir); err != nil {
								return err
							}
						}
						if next.Identity().TokenFile != a.cfg.Identity().TokenFile {
							fresh, tokenErr := NewSource(next)
							if tokenErr != nil {
								a.log.Warn("settings credential rejected; keeping previous settings", "operation", "settings_reload")
								start()
								continue
							}
							stopWatch()
							source = fresh
							stopWatch = watchToken(ctx, source, reload)
							a.credentialHold.Store(false)
							lastCredentialFailure = time.Time{}
							reloaded = true
						}
						a.cfg = next
						a.s.SetConfig(*next)
						a.registrationNeeded.Store(true)
						if !recovery {
							a.mu.Lock()
							for _, space := range a.l.Spaces {
								space.Wake = ""
							}
							err = a.l.Save(a.cfg.Endpoints.StateFile)
							a.mu.Unlock()
							if err != nil {
								return err
							}
						}
						start()
					}
				}
			}
			if !recovery && source.State() == token.NeedsSignIn && !a.credentialHold.Load() {
				a.credentialsRefused(source)
				a.health("needs-sign-in", "credential rejected; run gc gchat auth")
				stopGeneration()
				a.credentialHold.Store(true)
			}
		}
	}
}

func (a *application) nextRestartDelay() time.Duration {
	healthy := a.healthyGeneration.Swap(false)
	if a.restartDelay == 0 || healthy {
		a.restartDelay = time.Second
	}
	delay := a.restartDelay/2 + time.Duration(rand.Int64N(int64(a.restartDelay/2)))
	a.restartDelay = min(2*a.restartDelay, time.Minute)
	return delay
}

// The initial registration also runs without credentials. Generations join
// that attempt, rather than posting a second registration at startup.
func (a *application) ensureRegistered(ctx context.Context, registered *atomic.Bool) error {
	a.registrationMu.Lock()
	defer a.registrationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if registered.Load() && !a.gcDown.Load() && !a.registrationNeeded.Load() {
		return nil
	}
	a.registrationNeeded.Store(false)
	if err := a.s.Register(ctx); err != nil {
		a.registrationNeeded.Store(true)
		return err
	}
	registered.Store(true)
	a.gcDown.Store(false)
	return nil
}

// NewSource builds the identity's token source: the key holder named in the
// secrets, or the desktop OAuth client and token file.
func NewSource(cfg *config.Config) (*token.Source, error) {
	if cfg.Secrets.TokenSource == config.TokenSourceKeyholder {
		return token.NewKeyholder(cfg.Secrets.KeyholderSocket, cfg.Endpoints, token.KeyholderScopes)
	}
	return token.New(cfg.Secrets.OAuthClientFile, cfg.Identity().TokenFile, cfg.Endpoints, token.Scopes)
}

func watchToken(ctx context.Context, source *token.Source, reload chan struct{}) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); source.Watch(ctx, func() { signal(reload) }) }()
	return func() { cancel(); <-done }
}

func (a *application) loadSettings() (*config.Config, error) {
	loaded, err := config.Load(a.opts.EnvFile, a.opts.SettingsPath, a.cfg.SecretsDir)
	if err != nil {
		return nil, err
	}
	// Process/service coordinates are immutable for this run. Only TOML settings
	// are watched; changing a secrets file requires a supervised service restart.
	next := *a.cfg
	next.Settings = loaded.Settings
	next.Endpoints.MediaMaxBytes = loaded.Endpoints.MediaMaxBytes
	next.Endpoints.MediaMaxAttachments = loaded.Endpoints.MediaMaxAttachments
	next.Endpoints.MediaMaxTotalBytes = loaded.Endpoints.MediaMaxTotalBytes
	if loaded.Settings.Media.InboundDir != a.cfg.Settings.Media.InboundDir {
		next.Endpoints.MediaDir = loaded.Endpoints.MediaDir
	}
	if loaded.Settings.Media.UploadRoot != a.cfg.Settings.Media.UploadRoot {
		next.Endpoints.UploadRoot = loaded.Endpoints.UploadRoot
	}
	if err = canonicalize(&next); err != nil {
		return nil, err
	}
	return &next, nil
}

func canonicalize(cfg *config.Config) error {
	for _, p := range []*string{&cfg.Endpoints.MediaDir, &cfg.Endpoints.UploadRoot} {
		if *p == "" {
			return errors.New("app: media and upload directories are required")
		}
		if err := os.MkdirAll(*p, 0700); err != nil {
			return err
		}
		resolved, err := filepath.EvalSymlinks(*p)
		if err != nil {
			return err
		}
		*p, err = filepath.Abs(resolved)
		if err != nil {
			return err
		}
	}
	return nil
}
