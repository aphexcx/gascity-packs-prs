// Package server serves the local command surface and gc's publish callback.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gchat-adapter/internal/catchup"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/provenance"
	"gchat-adapter/internal/stopwatch"
	"gchat-adapter/internal/wire"
	"github.com/BurntSushi/toml"
	api "google.golang.org/api/chat/v1"
	"google.golang.org/api/googleapi"
)

// publishBudget bounds every request but a send command. For gc's callback it
// must stay below 30 seconds: gc hangs up then, and could not hear the outcome.
const publishBudget = 25 * time.Second

// kindUnknown is gc's word for a send that may have been posted, or may still
// be: nothing that would settle it was heard.
const kindUnknown = "unknown"
const maxFailureLogKeys = 1024

// commandBudget bounds a send command and each attempt of the recovery sweep.
// For an upload, allow 256 KiB/s for the configured maximum (Chat caps it at
// 200 MiB) on top. The shell uses the file size and 20 seconds of extra
// response margin with the same transfer rate.
func (s *Server) commandBudget(upload bool) time.Duration {
	cfg := s.configuration()
	if !upload {
		return cfg.SendBudget()
	}
	limit := int64(200 << 20)
	if maxBytes := cfg.Endpoints.MediaMaxBytes; maxBytes > 0 && maxBytes < limit {
		limit = maxBytes
	}
	return cfg.SendBudget() + time.Duration((limit+(256<<10)-1)/(256<<10))*time.Second
}

type Health struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type Options struct {
	Stopwatch *stopwatch.Writer
	Config    *config.Config
	Ledger    *ledger.Ledger
	// LedgerMu must be shared with inbound, catch-up, and the subscription manager.
	// Consumers must release it for I/O and between batches; continuous re-locking
	// can starve the server's deadline-aware TryLock polling.
	LedgerMu   *sync.Mutex
	LedgerPath string
	// LedgerReady is false until the application's existing state is loaded.
	// It must be safe to call concurrently. Standalone servers use health.
	LedgerReady  func() bool
	SettingsPath string
	Chat         *chat.Client
	GC           *gcclient.Client
	Logger       *slog.Logger
	// Poll is inbound.Processor.Poll; replay persists an intent before invoking it.
	Poll func(context.Context) error
	// LastEvent returns the app's last observed event time, including skipped
	// events. It must be safe to call concurrently with event processing.
	LastEvent func() time.Time
	// SubscriptionStatus is a nonblocking snapshot from the subscription manager.
	SubscriptionStatus func() (int, time.Time, ledger.SubscriptionState, error)
	// StateChanged asks the app to reconcile after a restore or reset. The app
	// must quiesce its other ledger consumers while invoking the state route.
	// It runs under the state gate and must tolerate retries: after an error,
	// the same /state request retries reconciliation without replacing the ledger.
	StateChanged func(context.Context) error
	// Owners is the app's one answer to who is an owner; each request pairs it
	// with the current settings. Nil means owners.New on the fixed directory.
	Owners *owners.Book
}

type Server struct {
	opts            Options
	mu              sync.RWMutex // config snapshot, clients, health, poll
	cfg             config.Config
	health          Health
	chat            *chat.Client
	gc              *gcclient.Client
	poll            func(context.Context) error
	neverSilent     *neversilent.Engine
	mux             *http.ServeMux
	ctx             context.Context
	cancel          context.CancelFunc
	regGate         chan struct{}
	registering     bool
	regFailed       bool // protected by regGate
	logMu           sync.Mutex
	publishFailures map[string]time.Time
	stateGate       sync.RWMutex
	pendingState    *stateRecoveryKey // protected by stateGate
	keysMu          sync.Mutex
	keys            map[string]*keyLock
	waits           context.Context    // protected by mu; see untilDrained
	endWaits        context.CancelFunc // protected by mu
	drainPatience   time.Duration
}

type keyLock struct {
	gate  chan struct{}
	users int
}

func New(opts Options) (*Server, error) {
	if opts.Config == nil || opts.Ledger == nil || opts.LedgerMu == nil || opts.LedgerPath == "" {
		return nil, errors.New("server: config, ledger, shared mutex and ledger path are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{opts: opts, cfg: *opts.Config, health: Health{State: "initializing", Reason: "initialization in progress"}, chat: opts.Chat, gc: opts.GC, poll: opts.Poll, ctx: ctx, cancel: cancel, regGate: make(chan struct{}, 1), keys: map[string]*keyLock{}, publishFailures: map[string]time.Time{}, mux: http.NewServeMux(), drainPatience: publishBudget}
	s.waits, s.endWaits = context.WithCancel(ctx)
	s.cfg.Settings.Spaces = append([]config.Space(nil), opts.Config.Settings.Spaces...)
	s.cfg.Settings.Identities = append([]config.Identity(nil), opts.Config.Settings.Identities...)
	if s.gc != nil {
		s.gc.SetConnectionRefusedHandler(s.ObserveGCError)
	}
	s.mux.HandleFunc("GET /healthz", s.healthz)
	s.mux.HandleFunc("POST /publish", s.publishHTTP)
	s.mux.HandleFunc("POST /commands/publish", s.commandHTTP)
	s.mux.HandleFunc("POST /commands/upload", s.commandHTTP)
	s.mux.HandleFunc("POST /react", s.react)
	s.mux.HandleFunc("GET /read", s.read)
	s.mux.HandleFunc("GET /spaces", s.spaces)
	s.mux.HandleFunc("POST /spaces", s.spaces)
	s.mux.HandleFunc("POST /join", s.joinHTTP)
	s.mux.HandleFunc("POST /owners", s.ownersHTTP)
	s.mux.HandleFunc("GET /status", s.status)
	s.mux.HandleFunc("POST /resolve", s.resolve)
	s.mux.HandleFunc("POST /state", s.state)
	return s, nil
}

func (s *Server) Close()             { s.cancel() }
func (s *Server) SetHealth(h Health) { s.mu.Lock(); defer s.mu.Unlock(); s.health = h }

// Drain waits for requests and an already-running recovery sweep to finish.
// The app sets initializing health before calling it, so no new delivery starts.
// Health and status remain reachable while credential clients are replaced.
// Nothing comes in either until it returns, so it does not sit out the minutes
// a send may take: after drainPatience it ends a text send, and an upload's wait
// for gc. gc finishes a send it has, and its callback finds the new clients.
func (s *Server) Drain(ctx context.Context) error {
	s.mu.RLock()
	patience := time.AfterFunc(s.drainPatience, s.endWaits)
	s.mu.RUnlock()
	defer func() {
		if !patience.Stop() {
			s.mu.Lock()
			s.waits, s.endWaits = context.WithCancel(s.ctx)
			s.mu.Unlock()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.stateGate.TryLock() {
			s.stateGate.Unlock()
			return nil
		}
		t := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// sendContext bounds one send, a caller's or the sweep's, by its budget, and a
// text send by Drain too.
func (s *Server) sendContext(ctx context.Context, upload bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, s.commandBudget(upload))
	if upload {
		return ctx, cancel
	}
	ctx, done := s.untilDrained(ctx)
	return ctx, func() { done(); cancel() }
}

// untilDrained is ctx, ended early by a Drain that ran out of patience.
func (s *Server) untilDrained(ctx context.Context) (context.Context, context.CancelFunc) {
	s.mu.RLock()
	waits := s.waits
	s.mu.RUnlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(waits, cancel)
	return ctx, func() { stop(); cancel() }
}

// SetConfig publishes a validated config reload to future requests. The app
// separately rebuilds clients and reloads inbound policy using the same config.
func (s *Server) SetConfig(cfg config.Config) {
	cfg.Settings.Spaces = append([]config.Space(nil), cfg.Settings.Spaces...)
	cfg.Settings.Identities = append([]config.Identity(nil), cfg.Settings.Identities...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
}
func (s *Server) SetClients(c *chat.Client, g *gcclient.Client) {
	if g != nil {
		g.SetConnectionRefusedHandler(s.ObserveGCError)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat = c
	s.gc = g
}
func (s *Server) SetPoll(p func(context.Context) error) { s.mu.Lock(); defer s.mu.Unlock(); s.poll = p }
func (s *Server) SetNeverSilent(e *neversilent.Engine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.neverSilent = e
}
func (s *Server) notices() *neversilent.Engine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.neverSilent
}
func (s *Server) Health() Health { s.mu.RLock(); defer s.mu.RUnlock(); return s.health }
func (s *Server) clients() (*chat.Client, *gcclient.Client) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.chat, s.gc
}
func (s *Server) configuration() config.Config { s.mu.RLock(); defer s.mu.RUnlock(); return s.cfg }

// Config is the configuration in force, which a settings reload replaces.
func (s *Server) Config() config.Config { return s.configuration() }

// hint is config.Hint for a text the agent reads in an answer.
func (s *Server) hint(text string) string {
	cfg := s.configuration()
	return cfg.Hint(text)
}

// ownerBook is the one answer to who is an owner, with cfg's settings.
func (s *Server) ownerBook(cfg config.Config) *owners.Book {
	if s.opts.Owners != nil {
		return s.opts.Owners.With(cfg.Secrets.Owners)
	}
	return owners.New(cfg.Secrets.Owners, s.opts.Logger)
}

func (s *Server) Listen() (net.Listener, error) {
	ln, err := net.Listen("unix", s.configuration().Secrets.ServiceSocket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(s.configuration().Secrets.ServiceSocket, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Listen binds before asynchronous initialization. Serve shuts down on ctx.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	h := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: publishBudget, IdleTimeout: time.Minute}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = h.Close()
			s.Close()
		case <-done:
		}
	}()
	err := h.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var ctx context.Context
	var cancel context.CancelFunc
	switch r.URL.Path {
	case "/commands/publish", "/commands/upload":
		ctx, cancel = s.sendContext(r.Context(), r.URL.Path == "/commands/upload")
	default:
		ctx, cancel = context.WithTimeout(r.Context(), publishBudget)
	}
	defer cancel()
	if r.URL.Path != "/state" && r.URL.Path != "/healthz" && r.URL.Path != "/status" {
		if !s.stateGate.TryRLock() {
			if r.URL.Path == "/publish" {
				var p wire.PublishRequest
				_ = body(w, r, &p)
				_ = s.normalize(&p)
				err := errors.New("state recovery in progress")
				receipt := s.failure(p, err)
				s.logPublish(p, receipt, err)
				respond(w, 200, receipt)
			} else {
				problem(w, 503, errors.New("state recovery in progress"))
			}
			return
		}
		defer s.stateGate.RUnlock()
		if s.Health().State == "recovery-required" && r.URL.Path != "/publish" {
			problem(w, 503, errors.New("ledger recovery required"))
			return
		}
	}
	s.mux.ServeHTTP(w, r.WithContext(ctx))
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, err error) {
	respond(w, status, map[string]string{"error": err.Error()})
}
func body(w http.ResponseWriter, r *http.Request, v any) error {
	return bodyWithLimit(w, r, v, 4<<20)
}

func bodyWithLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return errors.New("expected one JSON object")
	}
	return nil
}
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	h := s.Health()
	v := "degraded"
	if h.State == "ready" {
		v = "ok"
	}
	w.Header().Set("X-GC-Health", v)
	respond(w, 200, h)
}
func (s *Server) available() error {
	h := s.Health()
	if h.State != "ready" && h.State != "catching-up" {
		return fmt.Errorf("%s: %s", h.State, h.Reason)
	}
	c, _ := s.clients()
	if c == nil {
		return errors.New("chat client is initializing")
	}
	return nil
}

func copyLedger(l *ledger.Ledger) (*ledger.Ledger, error) {
	return l.Clone(), nil
}

// Other consumers share a sync.Mutex, so use TryLock with a cancellable wait
// instead of spawning a waiter that could outlive the request and take the lock.
// This is bounded, not FIFO: consumers must release for I/O and between batches.
// Fair acquisition would require changing the mutex shared by every consumer.
func (s *Server) lockLedger(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.opts.LedgerMu.TryLock() {
			return nil
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Server) snapshot(ctx context.Context) (*ledger.Ledger, error) {
	if err := s.lockLedger(ctx); err != nil {
		return nil, err
	}
	defer s.opts.LedgerMu.Unlock()
	return copyLedger(s.opts.Ledger)
}
func (s *Server) update(ctx context.Context, fn func(*ledger.Ledger) error) error {
	if err := s.lockLedger(ctx); err != nil {
		return err
	}
	defer s.opts.LedgerMu.Unlock()
	l, err := copyLedger(s.opts.Ledger)
	if err != nil {
		return err
	}
	if err = fn(l); err != nil {
		return err
	}
	if err = l.Save(s.opts.LedgerPath); err != nil {
		return err
	}
	*s.opts.Ledger = *l
	return nil
}

// Outcome writes must survive a canceled command request. This extra bounded
// budget is local only: it never permits another network call or delivery.
func (s *Server) settle(ctx context.Context, fn func(*ledger.Ledger) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return s.update(ctx, fn)
}

// Separate command/send locks avoid holding the send lock over gc's callback.
func (s *Server) lock(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.keysMu.Lock()
	k := s.keys[key]
	if k == nil {
		k = &keyLock{gate: make(chan struct{}, 1)}
		s.keys[key] = k
	}
	k.users++
	s.keysMu.Unlock()
	release := func() {
		s.keysMu.Lock()
		defer s.keysMu.Unlock()
		k.users--
		if k.users == 0 {
			delete(s.keys, key)
		}
	}
	select {
	case k.gate <- struct{}{}:
		return func() { <-k.gate; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

func (s *Server) locked(key string) bool {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	return s.keys[key] != nil
}

func keyFor(p wire.PublishRequest) string {
	if p.IdempotencyKey != "" {
		return p.IdempotencyKey
	}
	// Length-delimited JSON avoids collisions when input contains separators.
	b, _ := json.Marshal([]any{p.SessionID, p.Conversation, p.ReplyToMessageID, p.Text})
	sum := sha256.Sum256(b)
	return "derived-" + hex.EncodeToString(sum[:])
}
func (s *Server) normalize(p *wire.PublishRequest) error {
	cfg := s.configuration()
	if p.Conversation.ScopeID == "" {
		p.Conversation.ScopeID = cfg.Secrets.CityName
	}
	if p.Conversation.Provider == "" {
		p.Conversation.Provider = "gchat"
	}
	if p.Conversation.AccountID == "" {
		p.Conversation.AccountID = cfg.Identity().Name
	}
	if p.Conversation.ScopeID != cfg.Secrets.CityName || p.Conversation.Provider != "gchat" || p.Conversation.AccountID != cfg.Identity().Name || !validSpace(p.Conversation.ConversationID) {
		return errors.New("invalid conversation for this adapter")
	}
	if p.Conversation.Kind == "" {
		p.Conversation.Kind = "room"
	}
	if p.Conversation.Kind != "room" && p.Conversation.Kind != "dm" && p.Conversation.Kind != "thread" {
		return errors.New("invalid conversation kind")
	}
	if err := validateThread(p.Conversation.ConversationID, p.ReplyToMessageID); err != nil {
		return err
	}
	p.IdempotencyKey = keyFor(*p)
	return nil
}
func validSpace(space string) bool {
	parts := strings.Split(space, "/")
	return len(parts) == 2 && parts[0] == "spaces" && parts[1] != "" && parts[1] != "." && parts[1] != ".."
}

var errSpaceNotInInventory = errors.New("space not found in identity inventory")

func (s *Server) failure(p wire.PublishRequest, err error) wire.PublishReceipt {
	if errors.Is(err, errSpaceNotInInventory) {
		return wire.PublishReceipt{Conversation: p.Conversation, FailureKind: "not_found"}
	}
	if errors.Is(err, errOtherText) || errors.Is(err, errOtherParts) {
		return permanent(p)
	}
	kind, delay := chat.Classify(err)
	var gcErr *gcclient.HTTPError
	isGC := errors.As(err, &gcErr)
	if isGC {
		kind, delay = chat.Classify(&googleapi.Error{Code: gcErr.StatusCode, Header: http.Header{"Retry-After": []string{gcErr.RetryAfter}}})
		if gcErr.StatusCode == http.StatusRequestTimeout || s.isNoAdapter(err) || gcclient.IsCityNotRunning(err) {
			kind = "transient"
		}
	}
	if kind == "transient" && delay == 0 {
		delay = time.Second
	}
	if gcclient.IsUnanswered(err) || chat.Unconfirmed(err) {
		kind = kindUnknown
	}
	receipt := wire.PublishReceipt{Conversation: p.Conversation, FailureKind: kind, RetryAfter: int64(delay)}
	if !isGC {
		if ge, ok := chat.ExtractGoogleError(err); ok {
			receipt.Metadata = googleMetadata(ge)
		}
	}
	return receipt
}
func permanent(p wire.PublishRequest) wire.PublishReceipt {
	return wire.PublishReceipt{Conversation: p.Conversation, FailureKind: "permanent"}
}

func googleMetadata(ge chat.GoogleError) map[string]string {
	m := make(map[string]string, 3)
	if ge.HTTPStatus > 0 {
		m["google_http_status"] = strconv.Itoa(ge.HTTPStatus)
	}
	if ge.Status != "" {
		m["google_status"] = ge.Status
	}
	if ge.Reason != "" {
		m["google_reason"] = ge.Reason
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func googleErrorFromMetadata(m map[string]string) (chat.GoogleError, bool) {
	if len(m) == 0 {
		return chat.GoogleError{}, false
	}
	var ge chat.GoogleError
	if raw := m["google_http_status"]; raw != "" {
		if code, err := strconv.Atoi(raw); err == nil && code > 0 {
			ge.HTTPStatus = code
		}
	}
	ge.Status = m["google_status"]
	ge.Reason = m["google_reason"]
	if ge.HTTPStatus == 0 && ge.Status == "" && ge.Reason == "" {
		return chat.GoogleError{}, false
	}
	return ge, true
}

func googleErrorForLog(err error, metadata map[string]string) (chat.GoogleError, bool) {
	var gcErr *gcclient.HTTPError
	if errors.As(err, &gcErr) {
		return chat.GoogleError{}, false
	}
	if ge, ok := chat.ExtractGoogleError(err); ok {
		return ge, true
	}
	return googleErrorFromMetadata(metadata)
}

func appendGoogleLogAttrs(attrs []any, ge chat.GoogleError) []any {
	if ge.HTTPStatus > 0 {
		attrs = append(attrs, "google_http_status", ge.HTTPStatus)
	}
	if ge.Status != "" {
		attrs = append(attrs, "google_status", ge.Status)
	}
	if ge.Reason != "" {
		attrs = append(attrs, "google_reason", ge.Reason)
	}
	return attrs
}

func applyGoogleMetadata(result *CommandResult, metadata map[string]string) {
	ge, ok := googleErrorFromMetadata(metadata)
	if !ok {
		return
	}
	result.GoogleHTTPStatus = ge.HTTPStatus
	result.GoogleStatus = ge.Status
	result.GoogleReason = ge.Reason
}

func clearGoogleFields(result *CommandResult) {
	result.GoogleHTTPStatus = 0
	result.GoogleStatus = ""
	result.GoogleReason = ""
}

func googleMetadataFromCommand(result CommandResult) map[string]string {
	return googleMetadata(chat.GoogleError{
		HTTPStatus: result.GoogleHTTPStatus,
		Status:     result.GoogleStatus,
		Reason:     result.GoogleReason,
	})
}

func safeErrorReason(err error) string {
	if err == nil {
		return ""
	}
	if ge, ok := chat.ExtractGoogleError(err); ok {
		return ge.Summary()
	}
	return err.Error()
}

// No caller has accepted responsibility for an automatic attempt's transient
// failure. Keep its durable intent until a sweep succeeds or definitely fails.
// An absent classification is ambiguous, not evidence of a definite rejection.
func retryAutomatically(automatic bool, receipt wire.PublishReceipt) bool {
	return automatic && !receipt.Delivered && (receipt.FailureKind == "" || receipt.FailureKind == "transient" || receipt.FailureKind == "rate_limited" || receipt.FailureKind == kindUnknown)
}

// Log identifiers and classification only. Error strings and HTTP bodies may
// contain credentials, URLs with tokens, or message text and must never be logged.
func logCause(err error) (string, int) {
	if errors.Is(err, errSpaceNotInInventory) {
		return "not_found", 0
	}
	kind, _ := chat.Classify(err)
	var googleErr *googleapi.Error
	if errors.As(err, &googleErr) {
		return kind, googleErr.Code
	}
	var gcErr *gcclient.HTTPError
	if errors.As(err, &gcErr) {
		switch {
		case gcErr.StatusCode == 429:
			kind = "rate_limited"
		case gcErr.StatusCode == 401 || gcErr.StatusCode == 403:
			kind = "auth"
		case gcclient.IsCityNotRunning(err):
			kind = "transient"
		case gcErr.StatusCode == 404:
			kind = "not_found"
		case gcErr.StatusCode >= 400 && gcErr.StatusCode < 500 && gcErr.StatusCode != 408 && gcErr.StatusCode != 409:
			kind = "permanent"
		}
		return kind, gcErr.StatusCode
	}
	return kind, 0
}

func (s *Server) logPublish(p wire.PublishRequest, receipt wire.PublishReceipt, err error) {
	s.logOutcome("publish", p, receipt, err)
}

func (s *Server) logOutcome(operation string, p wire.PublishRequest, receipt wire.PublishReceipt, err error) {
	failed := err != nil || !receipt.Delivered
	key := operation + ":" + p.IdempotencyKey
	s.logMu.Lock()
	_, previouslyFailed := s.publishFailures[key]
	recovered := previouslyFailed && !failed
	if failed {
		// WARNs are never suppressed. Bound only the best-effort INFO recovery
		// history, evicting the oldest failure when callers abandon their keys.
		if !previouslyFailed && len(s.publishFailures) >= maxFailureLogKeys {
			var oldest string
			var at time.Time
			for k, when := range s.publishFailures {
				if at.IsZero() || when.Before(at) {
					oldest, at = k, when
				}
			}
			delete(s.publishFailures, oldest)
		}
		s.publishFailures[key] = time.Now()
	} else {
		delete(s.publishFailures, key)
	}
	s.logMu.Unlock()
	attrs := []any{"operation", operation, "space", p.Conversation.ConversationID, "key", p.IdempotencyKey, "message_id", receipt.MessageID}
	if failed {
		_, status := logCause(err)
		ge, hasGoogle := googleErrorForLog(err, receipt.Metadata)
		if status == 0 && hasGoogle {
			status = ge.HTTPStatus
		}
		attrs = append(attrs, "cause_kind", receipt.FailureKind, "failure_kind", receipt.FailureKind, "http_status", status)
		if hasGoogle {
			attrs = appendGoogleLogAttrs(attrs, ge)
		}
		s.opts.Logger.Warn(operation+" failed", attrs...)
	} else if recovered {
		s.opts.Logger.Info(operation+" recovered", append(attrs, "cause_kind", "", "http_status", http.StatusOK)...)
	}
}

func (s *Server) publishHTTP(w http.ResponseWriter, r *http.Request) {
	var p wire.PublishRequest
	if err := body(w, r, &p); err != nil {
		s.logPublish(p, permanent(p), err)
		respond(w, 200, permanent(p))
		return
	}
	if err := s.normalize(&p); err != nil {
		s.logPublish(p, permanent(p), err)
		respond(w, 200, permanent(p))
		return
	}
	receipt, _ := s.publish(r.Context(), p, nil)
	respond(w, 200, receipt)
}

// prepare runs under the send lock. A receipt is durable only after update
// succeeds; failed saves never make in-memory progress look committed.
func (s *Server) prepare(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload, record bool, reference ...string) error {
	_, err := s.prepareSend(ctx, p, upload, record, reference...)
	return err
}

// prepareSend also returns the record with its text, for the attempt that
// follows. The ledger may lack that text: a retry brings its own, and a command
// can return a failure, and so finish the send, while gc's callback still posts.
func (s *Server) prepareSend(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload, record bool, reference ...string) (saved *ledger.SendState, err error) {
	err = s.update(ctx, func(l *ledger.Ledger) error {
		if old := l.Sends[p.IdempotencyKey]; old != nil {
			if old.Space != p.Conversation.ConversationID {
				return errors.New("idempotency key already belongs to another conversation")
			}
			if old.Request != nil && old.Request.SessionID != p.SessionID {
				return errors.New("idempotency key already belongs to another session")
			}
			if old.Receipt == nil || !old.Receipt.Delivered {
				if err := s.restoreText(old, p); err != nil {
					return err
				}
			}
			if record && !old.Recorded && (old.Receipt == nil || !old.Receipt.Delivered) {
				// A command retry or recovery sweep re-arms an undelivered
				// intent. A session may have gained a binding since the last
				// attempt; ask gc again, retaining the diagnostic until then.
				old.RecordPending = true
				old.Receipt = nil
				if old.Request != nil && old.Request.SessionID != "" {
					old.NotRecordable = false
				}
			}
			saved = l.Clone().Sends[p.IdempotencyKey]
			// A caller's retry has its text at hand; only a sweep needs it saved.
			settleText(old, p.Text)
			return nil
		}
		send := &ledger.SendState{Key: p.IdempotencyKey, Space: p.Conversation.ConversationID, Thread: p.ReplyToMessageID, Created: time.Now().UTC(), Parts: s.sendParts(p.IdempotencyKey, p), Request: &p, Upload: upload, RecordPending: record}
		if len(reference) != 0 {
			send.InReplyTo = reference[0]
		}
		if space := l.Spaces[send.Space]; space != nil {
			send.SpaceName = space.DisplayName
		}
		l.Sends[send.Key] = send
		saved = l.Clone().Sends[p.IdempotencyKey]
		return nil
	})
	return saved, err
}

func (s *Server) publish(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload) (receipt wire.PublishReceipt, err error) {
	newDelivery := false
	defer func() {
		if !newDelivery {
			s.logPublish(p, receipt, err)
			return
		}
		s.logMu.Lock()
		delete(s.publishFailures, "publish:"+p.IdempotencyKey)
		s.logMu.Unlock()
	}()
	unlock, err := s.lock(ctx, "send:"+p.IdempotencyKey)
	if err != nil {
		return s.failure(p, err), err
	}
	defer unlock()
	l, err := s.snapshot(ctx)
	if err != nil {
		return s.failure(p, err), err
	}
	if old := l.Sends[p.IdempotencyKey]; old != nil {
		if old.Space != p.Conversation.ConversationID || (old.Request != nil && old.Request.SessionID != p.SessionID) {
			return permanent(p), errors.New("idempotency key belongs to another conversation or session")
		}
		if err := validateSendAddress(old); err != nil {
			return permanent(p), err
		}
		if old.Receipt != nil && old.Receipt.Delivered && s.Health().State != "recovery-required" {
			return *old.Receipt, nil
		}
	}
	if err = s.available(); err != nil {
		return s.failure(p, err), err
	}
	send, err := s.prepareSend(ctx, p, upload, false)
	if err != nil {
		return s.failure(p, err), err
	}
	defer func() {
		if err != nil {
			s.endFailedSend(ctx, send.Key)
		}
	}()
	if err := validateSendAddress(send); err != nil {
		return permanent(p), err
	}
	if send.Request != nil {
		p = *send.Request
	}
	if send.Receipt != nil && send.Receipt.Delivered {
		return *send.Receipt, nil
	}
	c, _ := s.clients()
	named, err := s.named(ctx, send.Space)
	if err != nil {
		return s.failure(p, err), err
	}
	if send.Upload != nil && send.Parts[0].MessageName == "" && send.Upload.ResourceName == "" && send.Upload.UploadToken == "" {
		ref, e := c.UploadAttachment(ctx, send.Space, send.Upload.Path)
		if e != nil {
			return s.refused(ctx, p, e), e
		}
		send.Upload.ResourceName = ref.ResourceName
		send.Upload.UploadToken = ref.AttachmentUploadToken
		if err = s.update(ctx, func(l *ledger.Ledger) error { l.Sends[send.Key].Upload = send.Upload; return nil }); err != nil {
			return s.failure(p, err), err
		}
	}
	// Google has the message, but the record does not say so.
	unsaved := func(err error) (wire.PublishReceipt, error) {
		receipt := s.failure(p, err)
		receipt.FailureKind = kindUnknown
		return receipt, err
	}
	// Saved before a create leaves: gc may answer for this send without having
	// heard its end, and this process may die before it hears it.
	openBefore := false
	if err = s.update(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[send.Key]
		openBefore, v.Open = v.Open, true
		return nil
	}); err != nil {
		return s.failure(p, err), err
	}
	for i, part := range send.Parts {
		if part.MessageName != "" {
			continue
		}
		var attachments []*api.Attachment
		if i == 0 && send.Upload != nil {
			attachments = []*api.Attachment{{AttachmentDataRef: &api.AttachmentDataRef{ResourceName: send.Upload.ResourceName, AttachmentUploadToken: send.Upload.UploadToken}}}
		}
		name, thread, sentAt, e := c.CreateMessageWithAttachmentsAndTime(ctx, send.Space, part.Text, send.Thread, part.RequestID, named, attachments)
		if e != nil {
			if !chat.Unconfirmed(e) && !openBefore {
				// Refused, and no earlier try can have posted. A mark that could
				// not be taken off only costs the caller a look in the room.
				if err := s.settle(ctx, func(l *ledger.Ledger) error { l.Sends[send.Key].Open = false; return nil }); err != nil {
					s.opts.Logger.Warn("could not close a refused send", "key", send.Key)
				}
			}
			return s.refused(ctx, p, e), e
		}
		send.Parts[i].MessageName = name
		send.Thread = thread
		if strings.TrimSpace(part.Text) != "" && !sentAt.IsZero() {
			actThread := thread
			if p.ReplyToMessageID == "" {
				actThread = ""
			}
			if err := s.notices().Act(send.Space, actThread, p.SessionID, sentAt); err != nil {
				s.opts.Logger.Warn("never-silent: could not record session reply")
			}
		}
		if err = s.update(ctx, func(l *ledger.Ledger) error {
			current := l.Sends[send.Key]
			current.Parts[i].MessageName = name
			current.Parts[i].SentAt = sentAt
			current.Thread = thread
			m := l.Messages[name]
			if m == nil {
				m = &ledger.MessageState{}
				l.Messages[name] = m
			}
			m.Mine = true
			m.SendKey = send.Key
			m.Thread = thread
			return nil
		}); err != nil {
			return unsaved(err)
		}
	}
	receipt = wire.PublishReceipt{MessageID: send.Parts[0].MessageName, Conversation: p.Conversation, Delivered: true, Metadata: map[string]string{"thread": send.Thread, "parts": strconv.Itoa(len(send.Parts))}}
	if err = s.update(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[send.Key]
		// A callback may finish after the command returned a gc failure.
		// Its late success must revive transcript recovery, not delivery.
		if v.Receipt != nil && !v.Receipt.Delivered && !v.NotRecordable && !v.Recorded {
			v.RecordPending = true
		}
		v.Receipt, v.Open = &receipt, false
		if v.NotRecordable || v.Recorded {
			v.RecordPending = false
		}
		settleText(v, p.Text)
		return nil
	}); err != nil {
		return unsaved(err)
	}
	operation := "publish"
	newDelivery = true
	if send.Upload != nil {
		operation = "upload"
	}
	s.opts.Logger.Info("send delivered", "operation", operation, "space", send.Space, "thread", send.Thread,
		"in_reply_to", send.InReplyTo, "key", send.Key, "message_id", receipt.MessageID, "session", p.SessionID)
	return receipt, nil
}

func (s *Server) named(ctx context.Context, space string) (bool, error) {
	c, _ := s.clients()
	return s.namedWithClient(ctx, c, space)
}

func (s *Server) namedWithClient(ctx context.Context, c *chat.Client, space string) (bool, error) {
	l, err := s.snapshot(ctx)
	if err != nil {
		return false, err
	}
	if v := l.Spaces[space]; v != nil && v.ChatType != "" {
		return v.ChatType == "SPACE", nil
	}
	spaces, err := c.ListSpaces(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range spaces {
		if v.Name == space {
			displayName := v.DisplayName
			kind := v.SpaceType
			if kind == "" {
				return false, errors.New("space type unavailable")
			}
			err = s.update(ctx, func(l *ledger.Ledger) error {
				v := l.Spaces[space]
				if v == nil {
					v = &ledger.SpaceState{}
					l.Spaces[space] = v
				}
				l.StartSpace(v, time.Now())
				v.ChatType = kind
				v.DisplayName = displayName
				v.Kind = "room"
				if kind == "DIRECT_MESSAGE" {
					v.Kind = "dm"
				}
				return nil
			})
			return kind == "SPACE", err
		}
	}
	return false, errSpaceNotInInventory
}

// PostNotice is separate from publishing and its session/reply bookkeeping.
func (s *Server) PostNotice(ctx context.Context, m neversilent.Message, line string) error {
	c, _ := s.clients()
	return s.PostNoticeWithClient(ctx, c, m, line)
}

// PostNoticeWithClient lets the service's outage watch use its provider client
// before registration without enabling normal publishing or inbound work.
func (s *Server) PostNoticeWithClient(ctx context.Context, c *chat.Client, m neversilent.Message, line string) error {
	if c == nil {
		return errors.New("Chat credentials are not available for the owner notice")
	}
	named, err := s.namedWithClient(ctx, c, m.Conversation)
	if err != nil {
		return err
	}
	_, _, err = c.CreateNotice(ctx, m.Conversation, line, m.Thread, named, m.CanPost)
	return err
}

type commandRequest struct {
	To             string `json:"to"`
	TopLevel       bool   `json:"top_level"`
	SessionID      string `json:"session_id"`
	ConversationID string `json:"conversation_id"`
	Thread         string `json:"thread"`
	Text           string `json:"text"`
	Path           string `json:"path"`
	IdempotencyKey string `json:"idempotency_key"`
}
type CommandResult struct {
	ConversationID   string `json:"conversation_id"`
	SpaceName        string `json:"space_name"`
	Thread           string `json:"thread"`
	InReplyTo        string `json:"in_reply_to"`
	Delivered        bool   `json:"delivered"`
	Recorded         bool   `json:"recorded"`
	MessageID        string `json:"message_id"`
	Key              string `json:"key"`
	Reason           string `json:"reason,omitempty"`
	FailureKind      string `json:"failure_kind,omitempty"`
	RetryAfter       int64  `json:"retry_after,omitempty"`
	GoogleHTTPStatus int    `json:"google_http_status,omitempty"`
	GoogleStatus     string `json:"google_status,omitempty"`
	GoogleReason     string `json:"google_reason,omitempty"`
}

func (s *Server) commandHTTP(w http.ResponseWriter, r *http.Request) {
	var cmd commandRequest
	if err := body(w, r, &cmd); err != nil {
		problem(w, 400, err)
		return
	}
	reference, err := s.resolveReference(r.Context(), &cmd)
	if err != nil {
		var apiErr *googleapi.Error
		var lookupErr referenceLookupError
		if errors.As(err, &lookupErr) {
			_ = errors.As(err, &apiErr)
			_, space, _ := parseMessageReference(cmd.To)
			receipt := s.refused(r.Context(), wire.PublishRequest{Conversation: wire.Conversation{ConversationID: space}}, err)
			reason := "could not read the --to message"
			if apiErr != nil && (apiErr.Code == http.StatusNotFound || apiErr.Code == http.StatusForbidden) {
				reason = "--to message does not exist or cannot be read"
			}
			res := CommandResult{Key: cmd.IdempotencyKey, Reason: refusalReason(receipt.Metadata, reason), FailureKind: receipt.FailureKind, RetryAfter: receipt.RetryAfter}
			applyGoogleMetadata(&res, receipt.Metadata)
			if _, open, _ := s.record(r.Context(), cmd.IdempotencyKey); open {
				res.Reason, res.FailureKind = reason+"; an earlier try with this key may be in the room", kindUnknown
			}
			respond(w, 200, res)
		} else {
			problem(w, 400, err)
		}
		return
	}
	p := wire.PublishRequest{SessionID: cmd.SessionID, Conversation: wire.Conversation{ConversationID: cmd.ConversationID}, Text: cmd.Text, ReplyToMessageID: cmd.Thread, IdempotencyKey: cmd.IdempotencyKey}
	if err := s.normalize(&p); err != nil {
		problem(w, 400, err)
		return
	}
	var upload *ledger.SendUpload
	if r.URL.Path == "/commands/upload" {
		if cmd.Path == "" {
			problem(w, 400, errors.New("upload path is required"))
			return
		}
		upload = &ledger.SendUpload{Path: cmd.Path}
	}
	// A derived key includes the conversation kind. Probe both possible kinds
	// before inventory so a saved DM outcome survives missing credentials or
	// stale space inventory as well as one with an explicit key.
	l, err := s.snapshot(r.Context())
	if err != nil {
		respond(w, 200, CommandResult{Key: p.IdempotencyKey, Reason: err.Error(), FailureKind: kindUnknown})
		return
	}
	found := false
	for _, kind := range []string{"room", "dm"} {
		p.Conversation.Kind = kind
		p.IdempotencyKey = commandKey(p, cmd.IdempotencyKey, upload, reference)
		if l.Sends[p.IdempotencyKey] != nil {
			found = true
			break
		}
	}
	if !found {
		if err := s.available(); err != nil {
			respond(w, 200, CommandResult{Key: p.IdempotencyKey, Reason: err.Error(), FailureKind: "transient"})
			return
		}
		// A DM's gc binding is distinct from a room binding.
		if _, err := s.named(r.Context(), p.Conversation.ConversationID); err != nil {
			r := s.failure(p, err)
			s.logPublish(p, r, err)
			res := CommandResult{Key: p.IdempotencyKey, Reason: safeErrorReason(err), FailureKind: r.FailureKind, RetryAfter: r.RetryAfter}
			applyGoogleMetadata(&res, r.Metadata)
			respond(w, 200, res)
			return
		}
		l, err = s.snapshot(r.Context())
		if err != nil {
			problem(w, 500, err)
			return
		}
		space := l.Spaces[p.Conversation.ConversationID]
		if space == nil {
			problem(w, http.StatusNotFound, errors.New("space retired during request"))
			return
		}
		p.Conversation.Kind = space.Kind
		p.IdempotencyKey = commandKey(p, cmd.IdempotencyKey, upload, reference)
	}
	result, _ := s.command(r.Context(), p, upload, reference)
	respond(w, 200, result)
}

func commandKey(p wire.PublishRequest, explicit string, upload *ledger.SendUpload, reference string) string {
	if explicit != "" {
		return explicit
	}
	p.IdempotencyKey = ""
	key := keyFor(p)
	if reference != "" {
		sum := sha256.Sum256([]byte(key + "\x00" + reference))
		key = "derived-" + hex.EncodeToString(sum[:])
	}
	if upload != nil {
		sum := sha256.Sum256([]byte(key + "\x00" + upload.Path))
		key = "derived-" + hex.EncodeToString(sum[:])
	}
	return key
}

func commandOutcome(send *ledger.SendState) CommandResult {
	result := CommandResult{Key: send.Key, Recorded: send.Recorded, Reason: send.RecordingReason}
	addressResult(&result, send)
	if r := send.Receipt; r != nil {
		result.Delivered, result.MessageID = r.Delivered, r.MessageID
		result.FailureKind, result.RetryAfter = r.FailureKind, r.RetryAfter
		receiptAddress(&result, r.Metadata)
		if !r.Delivered {
			applyGoogleMetadata(&result, r.Metadata)
		}
	}
	if send.RecordingFailureKind != "" {
		result.FailureKind = send.RecordingFailureKind
	}
	return result
}

func (s *Server) command(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload, reference ...string) (CommandResult, error) {
	return s.runCommand(ctx, p, upload, false, reference...)
}

func (s *Server) runCommand(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload, automatic bool, reference ...string) (result CommandResult, resultErr error) {
	result = CommandResult{Key: p.IdempotencyKey}
	unlock, err := s.lock(ctx, "command:"+p.IdempotencyKey)
	if err != nil {
		result.Reason, result.FailureKind = "another command with this key is still at work: "+err.Error(), kindUnknown
		return result, err
	}
	defer unlock()
	l, err := s.snapshot(ctx)
	if err != nil {
		result.Reason, result.FailureKind = err.Error(), kindUnknown
		return result, err
	}
	send := l.Sends[p.IdempotencyKey]
	if send != nil && (send.Space != p.Conversation.ConversationID || (send.Request != nil && send.Request.SessionID != p.SessionID)) {
		err := errors.New("idempotency key belongs to another conversation or session")
		result.FailureKind = "permanent"
		if send.Space == p.Conversation.ConversationID && mayBePosted(send) {
			// A session that took over from another retries its send.
			err, result.FailureKind = errOpenSession, kindUnknown
		}
		result.Reason = err.Error()
		return result, err
	}
	if send != nil && !send.Open && mayBePosted(send) && !(send.Receipt != nil && send.Receipt.Delivered) {
		// Save this before the new try writes over the receipt that shows it.
		if err := s.update(ctx, func(l *ledger.Ledger) error { l.Sends[p.IdempotencyKey].Open = true; return nil }); err != nil {
			result.Reason, result.FailureKind = err.Error(), kindUnknown
			return result, err
		}
		send.Open = true
	}
	defer s.judge(ctx, p.IdempotencyKey, &result)
	if send != nil {
		result = commandOutcome(send)
		if err := validateSendAddress(send); err != nil {
			return s.failPreparedCommand(ctx, p, err, automatic)
		}
		// Repair receipts written by older versions between their receipt
		// commit and the separate pending-flag clear.
		if send.RecordPending && (send.Recorded || (result.Delivered && send.NotRecordable)) {
			err := s.update(ctx, func(l *ledger.Ledger) error {
				v := l.Sends[p.IdempotencyKey]
				v.RecordPending = false
				settleText(v, p.Text)
				return nil
			})
			return result, err
		}
		// Re-check under the command lock: a caller may have finished or
		// rejected this intent since RetryPending took its snapshot.
		if (automatic && !send.RecordPending) || send.Recorded || (result.Delivered && send.NotRecordable && send.RecordingFailureKind == "") {
			return result, nil
		}
		if p, err = savedRequest(send, p); err != nil {
			if send.Open {
				err = errOpenText
			}
			return refuseText(result, err)
		}
	}
	if !result.Delivered {
		if err := s.available(); err != nil {
			if send != nil {
				return s.failPreparedCommand(ctx, p, err, automatic)
			}
			result.Reason = err.Error()
			return result, err
		}
		// Only hold the send lock for preparation; gc recursively calls /publish.
		sendUnlock, err := s.lock(ctx, "send:"+p.IdempotencyKey)
		if err == nil {
			err = s.prepare(ctx, p, upload, true, reference...)
			sendUnlock()
		}
		if err != nil {
			if send != nil {
				return s.failPreparedCommand(ctx, p, err, automatic)
			}
			result.Reason = err.Error()
			return result, err
		}
		l, err = s.snapshot(ctx)
		if err != nil {
			return s.failPreparedCommand(ctx, p, err, automatic)
		}
		send = l.Sends[p.IdempotencyKey]
		result = commandOutcome(send)
		if p, err = savedRequest(send, p); err != nil {
			return refuseText(result, err)
		}
	}
	s.logOutcome("command_prepare", p, wire.PublishReceipt{Delivered: true}, nil)
	if p.SessionID == "" {
		return s.direct(ctx, p, send.Upload, noBindingReason(""), result, automatic)
	}
	if send.NotRecordable && send.RecordingFailureKind == "" {
		return s.direct(ctx, p, send.Upload, noBindingReason(send.RecordingReason), result, automatic)
	}
	if send.Upload != nil && !result.Delivered {
		r, e := s.publish(ctx, p, send.Upload)
		receiptAddress(&result, r.Metadata)
		result.Delivered = r.Delivered
		result.MessageID = r.MessageID
		result.FailureKind = r.FailureKind
		result.RetryAfter = r.RetryAfter
		if r.Delivered {
			clearGoogleFields(&result)
		} else {
			applyGoogleMetadata(&result, r.Metadata)
		}
		if e != nil || !r.Delivered {
			if e != nil {
				result.Reason = refusalReason(r.Metadata, safeErrorReason(e))
			}
			if retryAutomatically(automatic, r) {
				return result, e
			}
			return result, errors.Join(e, s.stopRetry(ctx, p, r, result.Reason))
		}
	}
	_, g := s.clients()
	var outReceiptMeta map[string]string
	if g == nil {
		err = errors.New("gc client is initializing")
	} else {
		var out wire.OutboundResult
		wait, done := s.untilDrained(ctx)
		out, err = g.Outbound(wait, wire.OutboundRequest{SessionID: p.SessionID, Conversation: p.Conversation, Text: p.Text, ReplyToMessageID: p.ReplyToMessageID, IdempotencyKey: p.IdempotencyKey})
		done()
		if err == nil {
			outReceiptMeta = out.Receipt.Metadata
			// Direct uploads are already delivered, even when gc's recording
			// callback cannot retrieve their receipt. Keep the durable outcome.
			if !result.Delivered {
				receiptAddress(&result, out.Receipt.Metadata)
				result.Delivered = out.Receipt.Delivered
				result.MessageID = out.Receipt.MessageID
				result.FailureKind = out.Receipt.FailureKind
				result.RetryAfter = out.Receipt.RetryAfter
				if out.Receipt.Delivered {
					clearGoogleFields(&result)
				} else {
					applyGoogleMetadata(&result, out.Receipt.Metadata)
				}
			}
			result.Recorded = out.TranscriptEntry != nil
		}
	}
	if !gcclient.IsNoBinding(err) {
		if err != nil {
			s.logOutcome("gc_outbound", p, s.failure(p, err), err)
		} else {
			// A 200 result can carry a failed callback even when that callback
			// never reached this process. Account for every failed attempt.
			s.logOutcome("gc_outbound", p, wire.PublishReceipt{Delivered: result.Delivered, MessageID: result.MessageID, FailureKind: result.FailureKind, Metadata: outReceiptMeta}, nil)
		}
	}
	if gcclient.IsNoBinding(err) {
		return s.direct(ctx, p, send.Upload, detail(err), result, automatic)
	}
	if err != nil {
		s.ObserveGCError(err)
		result.Reason = detail(err)
		// A caller owns its returned failures; automatic attempts retain
		// transient failures for the next sweep. Settlement is bounded and
		// independent of the request, with no network calls or delivery.
		settleErr := s.settle(ctx, func(l *ledger.Ledger) error {
			v := l.Sends[p.IdempotencyKey]
			// Read the callback outcome and settle under the same ledger lock.
			if r := v.Receipt; r != nil && r.Delivered {
				receiptAddress(&result, r.Metadata)
				result.Delivered = true
				result.MessageID = r.MessageID
				result.FailureKind, result.RetryAfter = "", 0
				clearGoogleFields(&result)
			}
			if !result.Delivered {
				r := s.failure(p, err)
				result.FailureKind, result.RetryAfter = r.FailureKind, r.RetryAfter
				applyGoogleMetadata(&result, r.Metadata)
				if !retryAutomatically(automatic, r) {
					v.Receipt, v.RecordPending, v.RecordingReason = &r, false, result.Reason
				}
			} else {
				// Delivery is durable; only recording failed. Definite rejections
				// belong to the caller, while ambiguous recording failures recover.
				var gcErr *gcclient.HTTPError
				definite := errors.As(err, &gcErr) && gcErr.StatusCode >= 400 && gcErr.StatusCode < 500 && gcErr.StatusCode != 408 && gcErr.StatusCode != 429 && !s.isNoAdapter(err) && !gcclient.IsCityNotRunning(err)
				if definite {
					result.FailureKind = s.failure(p, err).FailureKind
				}
				v.RecordPending = !definite && !v.Recorded
				v.NotRecordable = definite
				v.RecordingReason = result.Reason
				v.RecordingFailureKind = result.FailureKind
			}
			settleText(v, p.Text)
			return nil
		})
		return result, errors.Join(err, settleErr)
	}
	err = s.settle(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[p.IdempotencyKey]
		// gc can return HTTP 200 with Delivered:false after losing the
		// callback response. Reconcile under the ledger lock so that answer
		// can never overwrite a success committed by the callback.
		if r := v.Receipt; r != nil && r.Delivered {
			receiptAddress(&result, r.Metadata)
			result.Delivered, result.MessageID = true, r.MessageID
			result.FailureKind, result.RetryAfter = "", 0
			clearGoogleFields(&result)
		}
		result.Recorded = result.Recorded || v.Recorded
		result.Reason = ""
		if !result.Recorded {
			if result.Delivered {
				result.Reason = "delivered, but gc did not confirm a transcript entry"
			} else if result.FailureKind == kindUnknown {
				result.Reason = "gc does not know whether the message went out"
			} else {
				result.Reason = refusalReason(outReceiptMeta, "gc did not deliver the message")
			}
		}
		if retryAutomatically(automatic, wire.PublishReceipt{Delivered: result.Delivered, FailureKind: result.FailureKind}) {
			// A 200 gc result can carry a transient callback failure. Reconcile
			// the durable receipt above before leaving this intent pending.
			return errors.New(result.Reason)
		}
		v.Recorded = result.Recorded
		v.RecordPending = result.Delivered && !result.Recorded
		v.NotRecordable = false
		v.RecordingFailureKind = ""
		v.RecordingReason = result.Reason
		if !result.Delivered {
			v.Receipt = &wire.PublishReceipt{Conversation: p.Conversation, FailureKind: result.FailureKind, RetryAfter: result.RetryAfter, Metadata: googleMetadataFromCommand(result)}
		}
		settleText(v, p.Text)
		return nil
	})
	if err != nil {
		result.Reason = err.Error()
	}
	return result, err
}

// mayBePosted reads a record for what "not delivered" must rule out: a part in
// the room, a try whose end was not seen, and a sweep that will send it yet.
func mayBePosted(v *ledger.SendState) bool {
	r := v.Receipt
	return v.Open || v.RecordPending || r == nil || r.Delivered || r.FailureKind == "" || r.FailureKind == kindUnknown ||
		slices.ContainsFunc(v.Parts, func(part ledger.SendPart) bool { return part.MessageName != "" })
}

// record reads a send and whether it may be in the room: by its record, or
// because gc's callback, which holds the send lock, is still at work. The lock
// is asked first, so a callback that ends in between has saved its outcome.
func (s *Server) record(ctx context.Context, key string) (v *ledger.SendState, open bool, err error) {
	atWork := s.locked("send:" + key)
	l, err := s.snapshot(ctx)
	if err != nil {
		return nil, true, err
	}
	v = l.Sends[key]
	return v, atWork || (v != nil && mayBePosted(v)), nil
}

// judge runs last in every command and gives an undelivered send its kind. Any
// kind but "unknown" promises that nothing was posted, so the saved record must
// prove it.
func (s *Server) judge(ctx context.Context, key string, result *CommandResult) {
	if result.Delivered {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	v, open, err := s.record(ctx, key)
	if err == nil && v != nil && v.Receipt != nil && v.Receipt.Delivered { // gc's callback came meanwhile
		*result = commandOutcome(v)
		return
	}
	if open {
		result.FailureKind = kindUnknown
		return
	}
	kind := "transient" // without a record there was no attempt
	if v != nil {
		kind = v.Receipt.FailureKind
	}
	if result.FailureKind == "" {
		result.FailureKind = kind
	}
}

// Preparation failures follow the same retry ownership rule as delivery errors,
// including cancellation just after prepare saved the intent.
func (s *Server) failPreparedCommand(ctx context.Context, p wire.PublishRequest, cause error, automatic bool) (CommandResult, error) {
	receipt := s.failure(p, cause)
	result := CommandResult{Key: p.IdempotencyKey, Reason: safeErrorReason(cause), FailureKind: receipt.FailureKind, RetryAfter: receipt.RetryAfter}
	applyGoogleMetadata(&result, receipt.Metadata)
	s.logOutcome("command_prepare", p, receipt, cause)
	err := s.settle(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[p.IdempotencyKey]
		if v.Receipt != nil && v.Receipt.Delivered {
			// A concurrent callback may have completed while preparation waited.
			result = commandOutcome(v)
			return nil
		}
		if retryAutomatically(automatic, receipt) {
			return nil
		}
		v.Receipt = &receipt
		v.RecordPending = false
		v.RecordingReason = result.Reason
		settleText(v, p.Text)
		return nil
	})
	return result, errors.Join(cause, err)
}

// Receipt plus RecordPending distinguish interrupted sends (pending, no receipt),
// returned failures (not pending), and delivered sends awaiting recording
// (pending, delivered receipt). A caller can retry a returned failure explicitly.
func (s *Server) stopRetry(ctx context.Context, p wire.PublishRequest, receipt wire.PublishReceipt, reason string) error {
	return s.settle(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[p.IdempotencyKey]
		if v.Receipt == nil || !v.Receipt.Delivered {
			v.Receipt = &receipt
			v.RecordPending = false
		}
		v.RecordingReason = reason
		settleText(v, p.Text)
		return nil
	})
}
func noBindingReason(reason string) string {
	if reason != "" {
		return reason
	}
	return "no active binding: session_id is empty"
}
func detail(err error) string {
	var e *gcclient.HTTPError
	if errors.As(err, &e) && e.Problem != nil {
		return e.Problem.Detail
	}
	return err.Error()
}
func (s *Server) direct(ctx context.Context, p wire.PublishRequest, upload *ledger.SendUpload, reason string, result CommandResult, automatic bool) (CommandResult, error) {
	result.Reason = reason
	if err := s.settle(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[p.IdempotencyKey]
		v.NotRecordable = true
		v.RecordingFailureKind = ""
		v.RecordPending = v.Receipt == nil || !v.Receipt.Delivered
		v.RecordingReason = reason
		settleText(v, p.Text)
		return nil
	}); err != nil {
		result.Reason = err.Error()
		return result, err
	}
	if result.Delivered {
		result.FailureKind, result.RetryAfter = "", 0
		clearGoogleFields(&result)
		return result, nil
	}
	r, err := s.publish(ctx, p, upload)
	receiptAddress(&result, r.Metadata)
	result.Delivered = r.Delivered
	result.MessageID = r.MessageID
	result.FailureKind = r.FailureKind
	result.RetryAfter = r.RetryAfter
	if r.Delivered {
		clearGoogleFields(&result)
	} else {
		applyGoogleMetadata(&result, r.Metadata)
	}
	if err != nil {
		result.Reason = refusalReason(r.Metadata, safeErrorReason(err))
	}
	if !retryAutomatically(automatic, r) {
		err = errors.Join(err, s.stopRetry(ctx, p, r, result.Reason))
	}
	return result, err
}

// RetryPending repairs persisted command sends and transcript writes after a
// restart. The app calls it after readiness and periodically; callback-only
// sends remain caller-driven because gc owns their transcript operation.
func (s *Server) RetryPending(ctx context.Context) error {
	if !s.stateGate.TryRLock() {
		return errors.New("state recovery in progress")
	}
	defer s.stateGate.RUnlock()
	if err := s.available(); err != nil {
		return err
	}
	l, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	var keys []string
	for key, v := range l.Sends {
		if v.Request != nil && v.RecordPending {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var failures []error
	for _, key := range keys {
		if s.locked("command:" + key) {
			continue // its caller is still at work, perhaps for minutes
		}
		ctx, cancel := s.sendContext(ctx, l.Sends[key].Upload != nil)
		_, err := s.runCommand(ctx, *l.Sends[key].Request, l.Sends[key].Upload, true)
		cancel()
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Registration builds the production callback contract for a validated base.
// Tests may supply an isolated HTTP callback; the service uses its gc proxy URL.
func Registration(cfg *config.Config, base string) (wire.Registration, error) {
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if cfg == nil || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return wire.Registration{}, errors.New("registrar: absolute gc callback URL required")
	}
	return wire.Registration{Provider: "gchat", AccountID: cfg.Identity().Name, CallbackURL: base, Capabilities: wire.Capabilities{SupportsAttachments: true, MaxMessageLength: 32000}, ReplyInstructions: cfg.Hint("gc gchat reply-current --to {message_ts} --body-file <path>")}, nil
}

// Register retries with bounded backoff until successful or canceled. The base
// includes gc's service proxy prefix; gc itself appends /publish.
func (s *Server) Register(ctx context.Context) error {
	select {
	case s.regGate <- struct{}{}:
		defer func() { <-s.regGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	cfg := s.configuration()
	base := strings.TrimRight(cfg.Secrets.GCAPIBase, "/") + "/" + strings.Trim(cfg.Secrets.ServiceURLPrefix, "/")
	base = strings.TrimRight(base, "/")
	reg, err := Registration(&cfg, base)
	if err != nil {
		return err
	}
	for delay := time.Second; ; {
		_, g := s.clients()
		err := errors.New("gc client is initializing")
		if g != nil {
			err = g.Register(ctx, reg)
		}
		if err == nil {
			if s.regFailed {
				s.opts.Logger.Info("gc registration recovered", "operation", "register", "account", reg.AccountID, "cause_kind", "", "http_status", http.StatusOK)
				s.regFailed = false
			}
			return nil
		}
		kind, status := logCause(err)
		s.opts.Logger.Warn("gc registration failed", "operation", "register", "account", reg.AccountID, "cause_kind", kind, "http_status", status)
		s.regFailed = true
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-s.ctx.Done():
			t.Stop()
			return s.ctx.Err()
		case <-t.C:
		}
		if delay < time.Minute {
			delay *= 2
			if delay > time.Minute {
				delay = time.Minute
			}
		}
	}
}

// Use the configured identity, not the account persisted in an older intent.
func (s *Server) isNoAdapter(err error) bool {
	cfg := s.configuration()
	return gcclient.IsNoAdapter(err, cfg.Identity().Name)
}

// ObserveGCError is also available to app-owned gc call sites (inbound/poll).
// Re-registration uses service lifetime, not the failed request's deadline.
func (s *Server) ObserveGCError(err error) {
	if !errors.Is(err, syscall.ECONNREFUSED) && !s.isNoAdapter(err) && !gcclient.IsCityNotRunning(err) {
		return
	}
	// Coalesce without blocking the failed command or accumulating waiters.
	s.mu.Lock()
	if s.registering {
		s.mu.Unlock()
		return
	}
	s.registering = true
	s.mu.Unlock()
	go func() {
		defer func() { s.mu.Lock(); s.registering = false; s.mu.Unlock() }()
		_ = s.Register(s.ctx)
	}()
}

func (s *Server) react(w http.ResponseWriter, r *http.Request) {
	if err := s.available(); err != nil {
		problem(w, 503, err)
		return
	}
	var v struct {
		Message   string `json:"message"`
		Emoji     string `json:"emoji"`
		Remove    bool   `json:"remove"`
		SessionID string `json:"session_id"`
	}
	if err := body(w, r, &v); err != nil || v.Message == "" || v.Emoji == "" {
		problem(w, 400, errors.New("message and emoji are required"))
		return
	}
	c, _ := s.clients()
	// With ACK_REACTION on, the session's calls on one reaction reach Google
	// one at a time, each with its bookkeeping below, so the session's mark
	// follows the order in which Google applied them (arrival.Wire). The
	// call's own bound (CreateReaction's retry bound, RemoveReaction's
	// timeout) bounds a turn. A call that waited is dated back by its wait:
	// the session acted when it asked, so a message that arrived meanwhile is
	// not answered. The wait ends with r's context, which ends when the
	// session's command stops waiting (through gc's proxy, the connection
	// closes): a call whose caller has given up by the time it has its turn
	// never reaches Google and records nothing. A call that holds the turn
	// runs on as before.
	var waited time.Duration
	var err error
	if c.ArrivalHold != nil {
		var release func()
		release, waited, err = c.ArrivalHold(r.Context(), v.Message, v.Emoji)
		if err != nil {
			problem(w, 502, err)
			return
		}
		defer release()
	}
	var name string
	if v.Remove {
		var removed bool
		removed, err = c.RemoveReaction(r.Context(), v.Message, v.Emoji)
		// The session's own reaction was there and is gone: its next one
		// counts as it would with the acknowledgement off. Nothing found
		// proves nothing (Google may hold the emoji in another form), so the
		// mark stays.
		if err == nil && removed && c.ArrivalRemoved != nil {
			c.ArrivalRemoved(v.Message, v.Emoji)
		}
	} else {
		name, err = c.CreateReaction(r.Context(), v.Message, v.Emoji)
		// With ACK_REACTION on, the reaction already there may be the
		// acknowledgement's own (arrival.Wire): the session's then counts as
		// it would with the acknowledgement off. Google's created answer marks
		// the session's own reaction, so a later 409 is its repeat even when
		// the acknowledgement's record was written after it.
		if (err == nil || chat.AlreadyThere(err)) && c.ArrivalPlaced != nil && c.ArrivalPlaced(v.Message, v.Emoji, err == nil) {
			err = nil
		}
	}
	if err != nil {
		s.reactProblem(r.Context(), w, v.Message, v.Remove, err)
		return
	}
	if !v.Remove {
		s.opts.Stopwatch.Record(stopwatch.Event{Event: "reaction", Conversation: strings.Split(v.Message, "/messages/")[0], Message: v.Message, At: time.Now(), Actor: "agent"})
	}
	if !v.Remove && v.SessionID != "" {
		space, _, valid := strings.Cut(v.Message, "/messages/")
		if valid {
			if err := s.notices().Act(space, "", v.SessionID, time.Now().Add(-waited)); err != nil {
				s.opts.Logger.Warn("never-silent: could not record session reaction")
			}
		}
	}
	respond(w, 200, map[string]any{"name": name, "removed": v.Remove})
}

type reactionProblem struct {
	Error            string `json:"error"`
	FailureKind      string `json:"failure_kind,omitempty"`
	RetryAfter       int64  `json:"retry_after,omitempty"`
	GoogleHTTPStatus int    `json:"google_http_status,omitempty"`
	GoogleStatus     string `json:"google_status,omitempty"`
	GoogleReason     string `json:"google_reason,omitempty"`
}

func (s *Server) reactProblem(ctx context.Context, w http.ResponseWriter, message string, remove bool, err error) {
	space, _, _ := strings.Cut(message, "/messages/")
	if !validSpace(space) {
		space = ""
	}
	kind, delay := chat.Classify(err)
	resp := reactionProblem{
		Error:       safeErrorReason(err),
		FailureKind: kind,
		RetryAfter:  int64(delay),
	}
	if s.refusedForAccept(ctx, space, err) {
		resp.Error = acceptText
	}
	attrs := []any{"operation", "react", "space", space, "remove", remove, "cause_kind", kind, "failure_kind", kind}
	if ge, ok := chat.ExtractGoogleError(err); ok {
		resp.GoogleHTTPStatus = ge.HTTPStatus
		resp.GoogleStatus = ge.Status
		resp.GoogleReason = ge.Reason
		attrs = append(attrs, "http_status", ge.HTTPStatus)
		attrs = appendGoogleLogAttrs(attrs, ge)
	}
	s.opts.Logger.Warn("react failed", attrs...)
	respond(w, 502, resp)
}

func (s *Server) read(w http.ResponseWriter, r *http.Request) {
	if err := s.available(); err != nil {
		problem(w, 503, err)
		return
	}
	q := r.URL.Query()
	if !validSpace(q.Get("space")) {
		problem(w, 400, errors.New("space is required"))
		return
	}
	var since time.Time
	var err error
	if q.Get("since") != "" {
		since, err = time.Parse(time.RFC3339Nano, q.Get("since"))
		if err != nil {
			problem(w, 400, err)
			return
		}
	}
	limit := 100
	if q.Get("limit") != "" {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 1000 {
			problem(w, 400, errors.New("limit must be between 1 and 1000"))
			return
		}
	}
	c, _ := s.clients()
	var messages []*api.Message
	err = c.ListMessages(r.Context(), q.Get("space"), since, q.Get("thread"), func(page []*api.Message) error {
		messages = append(messages, page...)
		sort.SliceStable(messages, func(i, j int) bool {
			a, _ := time.Parse(time.RFC3339Nano, messages[i].CreateTime)
			b, _ := time.Parse(time.RFC3339Nano, messages[j].CreateTime)
			return a.Before(b)
		})
		if len(messages) > limit {
			messages = messages[len(messages)-limit:]
		}
		return nil
	})
	if err != nil {
		problem(w, 502, err)
		return
	}
	if _, err := s.named(r.Context(), q.Get("space")); err != nil {
		problem(w, 502, err)
		return
	}
	l, err := s.snapshot(r.Context())
	if err != nil {
		problem(w, 500, err)
		return
	}
	cfg := s.configuration()
	kind := "room"
	space := l.Spaces[q.Get("space")]
	if space == nil {
		problem(w, http.StatusNotFound, errors.New("space retired during request"))
		return
	}
	if space.Kind == "dm" {
		kind = "dm"
	}
	result := make([]wire.InboundMessage, 0, len(messages))
	for _, m := range messages {
		at, _ := time.Parse(time.RFC3339Nano, m.CreateTime)
		v := wire.InboundMessage{ProviderMessageID: m.Name, Conversation: wire.Conversation{ScopeID: cfg.Secrets.CityName, Provider: "gchat", AccountID: cfg.Identity().Name, ConversationID: q.Get("space"), Kind: kind}, Text: m.Text, ReceivedAt: at}
		if m.Sender != nil {
			v.Actor = wire.Actor{ID: m.Sender.Name, DisplayName: m.Sender.DisplayName, IsBot: m.Sender.Type == "BOT"}
			if v.Actor.DisplayName == "" {
				v.Actor.DisplayName = v.Actor.ID
			}
		}
		if m.Thread != nil {
			v.ReplyToMessageID = m.Thread.Name
		}
		if saved, ok := historyContent(l, m); ok {
			v.Text, v.Attachments = saved.Text, saved.Attachments
		} else {
			store := &inbound.MediaStore{
				Snapshot: func() (*ledger.Ledger, error) { return s.snapshot(r.Context()) },
				Update: func(fn func(*ledger.Ledger)) error {
					return s.update(r.Context(), func(l *ledger.Ledger) error { fn(l); return nil })
				},
			}
			v.Text, v.Attachments = inbound.NormalizeContent(r.Context(), c, cfg.Endpoints, m, store)
		}
		result = append(result, v)
	}
	respond(w, 200, result)
}

// Reuse the turn's exact normalized content for the same revision, including
// its local media paths. Locally skipped messages still need normalization.
func historyContent(l *ledger.Ledger, m *api.Message) (wire.InboundMessage, bool) {
	var saved wire.InboundMessage
	revision := m.LastUpdateTime
	if revision == "" {
		revision = m.CreateTime
	}
	at, err := time.Parse(time.RFC3339Nano, revision)
	state := l.Messages[m.Name]
	if err != nil || state == nil || state.Deleted || !state.Revision.Equal(at) {
		return saved, false
	}
	ids := []string{m.Name + "#updated#" + m.LastUpdateTime, m.Name}
	for _, id := range ids {
		change := l.Changes[id]
		if change == nil {
			continue
		}
		if id == m.Name && m.LastUpdateTime != "" && change.OriginalKind() != "message.updated" {
			return saved, false
		}
		if strings.HasPrefix(change.Reason, "space unavailable") {
			return saved, false
		}
		switch change.Reason {
		case "local", "own", "wake_policy", "before_history_floor":
			return saved, false
		}
		if json.Unmarshal([]byte(change.OriginalEvent()), &saved) == nil && saved.ProviderMessageID == id {
			if change.CatchUp {
				saved.Text = strings.TrimPrefix(saved.Text, "[catch-up]\n")
			}
			// History is the message as Chat has it: the provenance frame is
			// the turn's, not the text's. Invisible characters stay removed.
			if line, ok := provenance.FrameOf(saved.Text); change.ProvenanceFramed && ok {
				saved.Text = strings.TrimPrefix(saved.Text, line+"\n")
			}
			// The line the adapter added from root's door's answer is the
			// turn's, not the text's.
			if i := strings.LastIndex(saved.Text, "\n"); change.ProvenanceFramed && change.FixedLine && i >= 0 {
				saved.Text = saved.Text[:i]
			}
			// So is the line that says a room set to mentions delivered it as
			// a reply in the identity's thread. A turn that ends with that
			// line and does not record it (the sender's line, or a record an
			// older adapter saved without the field) is not used: the message
			// is read as Chat has it.
			if change.ProvenanceFramed && change.ThreadLine {
				saved.Text = strings.TrimSuffix(saved.Text, "\n"+inbound.ThreadReplyLine)
			} else if strings.HasSuffix(saved.Text, "\n"+inbound.ThreadReplyLine) {
				return saved, false
			}
			if change.OriginalKind() == "message.updated" && id != m.Name {
				// An edit folded into its held create was rendered without the
				// adapter's prefix. Its own member link survives a later merge.
				create := l.Changes[change.MemberOf]
				folded := create != nil && create.Message == change.Message && create.OriginalKind() == "message.created"
				if !folded {
					saved.Text = strings.TrimPrefix(saved.Text, "edited: ")
				}
			}
			return saved, true
		}
	}
	return saved, false
}

func (s *Server) spaces(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.setSpace(w, r)
		return
	}
	if err := s.available(); err != nil {
		problem(w, 503, err)
		return
	}
	c, _ := s.clients()
	spaces, err := c.ListSpaces(r.Context())
	if err != nil {
		problem(w, 502, err)
		return
	}
	cfg := s.configuration()
	type view struct {
		ID   string            `json:"id"`
		Name string            `json:"name"`
		Kind string            `json:"kind"`
		Wake config.WakePolicy `json:"wake"`
	}
	result := make([]view, 0, len(spaces))
	for _, v := range spaces {
		result = append(result, view{v.Name, v.DisplayName, v.SpaceType, cfg.Wake(v.Name)})
	}
	respond(w, 200, result)
}

func (s *Server) setSpace(w http.ResponseWriter, r *http.Request) {
	var v config.Space
	var input struct {
		ID   string            `json:"id"`
		Wake config.WakePolicy `json:"wake"`
	}
	if err := body(w, r, &input); err != nil || !validSpace(input.ID) || (input.Wake != "" && input.Wake != config.WakeAll && input.Wake != config.WakeMentions) {
		problem(w, 400, errors.New("valid id and wake (all, mentions, or empty for default) required"))
		return
	}
	v = config.Space{ID: input.ID, Wake: input.Wake}
	unlock, err := s.lock(r.Context(), "settings")
	if err != nil {
		problem(w, 503, err)
		return
	}
	defer unlock()
	var settings config.Settings
	meta, err := toml.DecodeFile(s.opts.SettingsPath, &settings)
	if err != nil {
		problem(w, 500, err)
		return
	}
	if len(meta.Undecoded()) != 0 {
		problem(w, 400, errors.New("settings contains unknown fields; refusing to discard them"))
		return
	}
	found := false
	for i := range settings.Spaces {
		if settings.Spaces[i].ID == v.ID {
			settings.Spaces[i] = v
			found = true
		}
	}
	if !found {
		settings.Spaces = append(settings.Spaces, v)
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(settings); err != nil {
		problem(w, 500, err)
		return
	}
	if err := writeSettings(s.opts.SettingsPath, b.Bytes()); err != nil {
		problem(w, 500, err)
		return
	}
	if err := s.update(r.Context(), func(l *ledger.Ledger) error {
		if space := l.Spaces[v.ID]; space != nil {
			space.Wake = string(v.Wake)
		}
		return nil
	}); err != nil {
		problem(w, 500, err)
		return
	}
	s.mu.Lock()
	s.cfg.Settings = settings
	s.mu.Unlock()
	respond(w, 200, input)
}
func writeSettings(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".gchat-settings-*")
	if err != nil {
		return err
	}
	// Preserve a failed temporary write for diagnosis, never replace good settings.
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	l, err := s.snapshot(r.Context())
	if err != nil {
		problem(w, 500, err)
		return
	}
	backlog := 0
	pending := 0
	type spaceStatus struct {
		*ledger.SpaceState
		Backlog      []string `json:"backlog,omitempty"`
		BacklogCount int      `json:"backlog_count"`
	}
	spaces := make(map[string]spaceStatus, len(l.Spaces))
	for name, v := range l.Spaces {
		backlog += len(v.Backlog)
		spaces[name] = spaceStatus{SpaceState: v, BacklogCount: len(v.Backlog)}
	}
	for _, v := range l.Sends {
		if v.RecordPending {
			pending++
		}
	}
	// Status, rather than reason text, determines what is still in flight and
	// what an operator can resolve. Do not include the persisted message body.
	// The retry fields are left out when empty, so an old row reads as before.
	type delivery struct {
		ID          string    `json:"id"`
		Status      string    `json:"status"`
		Reason      string    `json:"reason"`
		ReceiptID   string    `json:"receipt_id,omitempty"`
		Created     time.Time `json:"created,omitzero"`
		AgeSeconds  *int64    `json:"age_seconds,omitempty"`
		Cause       string    `json:"cause,omitempty"`
		Attempts    int       `json:"attempts,omitempty"`
		NextAttempt time.Time `json:"next_attempt,omitzero"`
		Raised      time.Time `json:"raised,omitzero"`
		RaisedEnd   time.Time `json:"raised_end,omitzero"`
		Fragment    bool      `json:"fragment,omitempty"`
		Members     int       `json:"members,omitempty"`
		QueuedAt    time.Time `json:"queued_at,omitzero"`
		// UnansweredAt is when gc first gave no clear answer to a POST.
		UnansweredAt time.Time `json:"unanswered_at,omitzero"`
		RaisedTo     string    `json:"raised_to,omitempty"`
		Repeat       bool      `json:"repeat,omitempty"`
	}
	deliveries := make([]delivery, 0)
	inFlight, stuck, held, queued, unanswered := 0, 0, 0, 0, 0
	now := time.Now()
	for _, change := range l.Changes {
		if change.Status == "intent" && !change.HeldUntil.IsZero() {
			held++
			continue
		}
		waiting := false
		switch change.Status {
		case "intent", "pending":
			inFlight++
			waiting = true
		case "unresolved":
		default:
			continue
		}
		row := delivery{ID: change.ID, Status: change.Status, Reason: change.Reason, ReceiptID: change.ReceiptID, Created: change.Created,
			Cause: change.Cause, Attempts: change.Attempts, NextAttempt: change.NextAttempt, Raised: change.Raised, RaisedEnd: change.RaisedEnd, Fragment: change.Fragment}
		row.Members = len(change.Members)
		row.QueuedAt, row.RaisedTo, row.Repeat = change.QueuedAt, change.RaisedTo, change.RepeatOf != ""
		row.UnansweredAt = change.UnansweredAt
		if inbound.IsQueued(change) {
			queued++
		}
		if inbound.IsUnanswered(change) {
			unanswered++
		}
		if !change.Created.IsZero() {
			age := max(now.Sub(change.Created), 0)
			seconds := int64(age / time.Second)
			row.AgeSeconds = &seconds
			if waiting && now.Sub(inbound.WaitingSince(change)) >= inbound.DefaultStuckAfter {
				stuck++
			}
		}
		deliveries = append(deliveries, row)
	}
	sort.Slice(deliveries, func(i, j int) bool { return deliveries[i].ID < deliveries[j].ID })
	var lastEvent any
	if s.opts.LastEvent != nil {
		if at := s.opts.LastEvent(); !at.IsZero() {
			lastEvent = at.UTC().Format(time.RFC3339Nano)
		}
	}
	status := map[string]any{"health": s.Health(), "subscription": l.Subscription, "spaces": spaces, "backlog": backlog, "counters": l.Counters, "unresolved": len(l.Unresolved), "unrecorded": pending, "quarantine": len(l.Quarantine), "last_event_time": lastEvent}
	status["pending"], status["deliveries"], status["stuck"], status["queued"] = inFlight, deliveries, stuck, queued
	status["unanswered"] = unanswered
	status["jev_api_key"] = "not set"
	s.mu.RLock()
	if s.cfg.Acknowledgement.Key != "" {
		status["jev_api_key"] = "set"
	}
	s.mu.RUnlock()
	cfg := s.configuration()
	status["coalesce_window"], status["held_acts"] = cfg.CoalesceWindow().String(), held
	status["never_silent"] = s.notices().Status()
	if !l.HistoryFloor.IsZero() {
		status["history_floor"] = l.HistoryFloor
	}
	if s.opts.SubscriptionStatus != nil {
		failures, next, state, err := s.opts.SubscriptionStatus()
		kind, code := logCause(err)
		if code == http.StatusForbidden || code == http.StatusNotFound {
			kind = "subscription-refused"
		}
		status["subscription_retry"] = map[string]any{"failures": failures, "next_attempt": next, "cause_kind": kind, "http_status": code, "state": state.State}
	}
	respond(w, 200, status)
}

func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	var v struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := body(w, r, &v); err != nil || (v.Action != "accept" && v.Action != "replay") {
		problem(w, 400, errors.New("id and action accept or replay required"))
		return
	}
	if err := s.available(); err != nil {
		problem(w, 503, err)
		return
	}
	s.mu.RLock()
	poll := s.poll
	s.mu.RUnlock()
	if v.Action == "replay" && poll == nil {
		problem(w, 503, errors.New("inbound processor is initializing"))
		return
	}
	var noticeIDs []string
	err := s.update(r.Context(), func(l *ledger.Ledger) error {
		c := l.Unresolved[v.ID]
		if c == nil {
			return errors.New("unresolved delivery not found")
		}
		if v.Action == "replay" {
			var m wire.InboundMessage
			if json.Unmarshal([]byte(c.Event), &m) != nil || m.ProviderMessageID != v.ID {
				return errors.New("stored turn is malformed; cannot replay")
			}
			c.Status = "intent"
			c.Attempts = 0
			c.ReceiptID = ""
			c.Created = time.Now().UTC()
			c.Reason = "operator replay"
			// POST at once, in the space's order by the new recorded time. A
			// replay starts a new allowance of one waiting and one end mail.
			// The fragment mark bounds the POSTs of one life too.
			c.Raised, c.RaisedEnd = time.Time{}, time.Time{}
			c.NextAttempt, c.Posted, c.Cause, c.Fragment = time.Time{}, time.Time{}, "", false
			c.QueuedAt, c.QueuedFor, c.RepeatOf, c.RaisedTo = time.Time{}, nil, "", ""
			c.UnansweredAt = time.Time{}
		} else {
			c.Status = "committed"
			c.Reason = "operator accepted"
		}
		c.NoticeResolved = true
		l.Changes[v.ID] = c
		noticeIDs = inbound.NoticeDeliveryIDs(l, v.ID)
		for _, id := range noticeIDs {
			if member := l.Changes[id]; member != nil {
				member.NoticeResolved = true
			}
		}
		delete(l.Unresolved, v.ID)
		return nil
	})
	if err != nil {
		problem(w, 400, err)
		return
	}
	result := map[string]string{"id": v.ID, "action": v.Action}
	if err := s.notices().Forget(v.ID); err != nil {
		problem(w, 500, err)
		return
	}
	for _, id := range noticeIDs {
		if id != v.ID {
			if err := s.notices().ForgetTracked(id); err != nil {
				problem(w, 500, err)
				return
			}
		}
	}
	if v.Action == "replay" {
		if err := poll(r.Context()); err != nil {
			s.ObserveGCError(err)
			// The replay is already durable. Report its state even if this
			// pass could not finish (possibly on another message).
			result["pass_error"] = s.hint("delivery pass could not complete; check gc gchat status")
		}
		// As with settle, allow a short local-only read after the delivery
		// budget expires. This never permits another POST or an unbounded wait.
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
		defer cancel()
		l, err := s.snapshot(readCtx)
		if err != nil {
			problem(w, 500, err)
			return
		}
		status, reason := inbound.ReplayResult(l.Changes[v.ID])
		result["status"], result["reason"] = status, s.hint(reason)
	}
	respond(w, 200, result)
}

// Allow room for the 10,000-ID transport ring, message/change maps and JSON
// string escaping. The maps have no fixed maximum. Larger backups use offline restore.
const stateBodyLimit = 32 << 20

type stateRecoveryKey struct {
	action string
	digest [sha256.Size]byte
}

// POST /state accepts {"action":"restore","ledger":"<ledger JSON text>"}
// or {"action":"reset"}. Only the caller reads the backup file.
func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Action string `json:"action"`
		Ledger string `json:"ledger"`
		File   string `json:"file"` // diagnose requests from older callers
	}
	if err := bodyWithLimit(w, r, &v, stateBodyLimit); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			problem(w, http.StatusRequestEntityTooLarge, err)
		} else {
			problem(w, http.StatusBadRequest, err)
		}
		return
	}
	if v.File != "" {
		problem(w, 400, errors.New("restore now sends the ledger itself; remove the file field"))
		return
	}
	if v.Action != "restore" && v.Action != "reset" {
		problem(w, 400, errors.New("action restore or reset required"))
		return
	}
	if v.Action == "reset" && v.Ledger != "" {
		problem(w, 400, errors.New("reset takes no ledger"))
		return
	}
	if !s.stateGate.TryLock() {
		problem(w, 409, errors.New("delivery is still in flight; retry state recovery"))
		return
	}
	defer s.stateGate.Unlock()
	// Check under the exclusive gate: another recovery may have completed
	// since this request arrived. Never authorize a reset from stale health.
	if s.Health().State != "recovery-required" {
		problem(w, 409, errors.New("state restore/reset requires recovery-required health"))
		return
	}
	data := []byte(v.Ledger)
	key := stateRecoveryKey{action: v.Action, digest: sha256.Sum256(data)}
	if s.pendingState != nil && *s.pendingState != key {
		problem(w, 409, errors.New("state reconciliation pending; retry the same restore/reset request"))
		return
	}
	var err error
	if s.pendingState == nil {
		l := ledger.New()
		cfg := s.configuration()
		l.HistoryFloor = time.Now().UTC().Add(-cfg.FirstStartWindow())
		if v.Action == "restore" {
			l, err = ledger.Parse(data)
			if err != nil {
				problem(w, 400, err)
				return
			}
			if err = catchup.InitializeHistory(l, &cfg, time.Now(), s.opts.Logger); err != nil {
				problem(w, 400, err)
				return
			}
		}
		err = s.update(r.Context(), func(current *ledger.Ledger) error { current.Replace(l); return nil })
		if err != nil {
			problem(w, 500, err)
			return
		}
		s.pendingState = &key
	}
	if err = ledger.MarkEstablished(s.configuration().SecretsDir); err != nil {
		problem(w, 500, err)
		return
	}
	s.SetHealth(Health{State: "initializing", Reason: "state restored; reconciliation required"})
	if s.opts.StateChanged != nil {
		if err = s.opts.StateChanged(r.Context()); err != nil {
			s.SetHealth(Health{State: "recovery-required", Reason: "state reconciliation failed; retry the same restore/reset request"})
			problem(w, 503, err)
			return
		}
	}
	s.pendingState = nil
	reason := "state restored"
	if v.Action == "reset" {
		reason = "state reset; messages written before the reset history bound will not be delivered (gc gchat read still reads them); use state restore to keep them"
	}
	respond(w, 200, map[string]string{"state": s.Health().State, "reason": s.hint(reason)})
}
