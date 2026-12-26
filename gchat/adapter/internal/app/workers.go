package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gchat-adapter/internal/arrival"
	"gchat-adapter/internal/catchup"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/events"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/token"

	"cloud.google.com/go/pubsub/v2"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	workspace "google.golang.org/api/workspaceevents/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func (a *application) generation(ctx context.Context, source *token.Source, reloaded bool, registered *atomic.Bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer a.identityDiscoveryHeld.Store(false)
	g := gcclient.New(a.cfg.Secrets.GCAPIBase, a.cfg.Secrets.CityName)
	g.SetConnectionRefusedHandler(func(err error) { a.gcDown.Store(true); a.s.ObserveGCError(err) })
	hc, err := source.Client(ctx)
	if err != nil {
		return err
	}
	c, err := chat.New(ctx, hc, a.cfg.Endpoints)
	if err != nil {
		return err
	}
	arrival.Wire(c, a.arrival, a.watch)
	if err = a.seedIdentity(source.IdentityUserID()); err != nil {
		return err
	}
	a.mu.Lock()
	id := a.l.IdentityUserID
	a.mu.Unlock()
	if err = bindIdentity(c, id, source); err != nil {
		return err
	}
	a.chatClient.Store(c)
	// Before the first message is read: the other account goes by this id.
	if err = a.announce(); err != nil {
		return err
	}
	a.noticeProvider.Store(&noticeProvider{client: c, source: source})
	// Provider access is needed by the service's outage watch even while gc
	// refuses registration. Only inbound work waits at this barrier.
	if err := a.ensureRegistered(ctx, registered); err != nil {
		return err
	}
	a.s.SetClients(c, g)
	g.SetConnectionRefusedHandler(func(err error) { a.gcDown.Store(true); a.s.ObserveGCError(err) })
	es, err := workspace.NewService(ctx, option.WithHTTPClient(hc), option.WithEndpoint(strings.TrimRight(a.cfg.Endpoints.EventsAPIBase, "/")+"/"))
	if err != nil {
		return err
	}
	m, err := events.New(events.Options{Service: es, Topic: a.cfg.Secrets.Topic, Ledger: a.l, LedgerPath: a.cfg.Endpoints.StateFile, LedgerMu: &a.mu, Log: slog.New(subscriptionLogHandler{a.log.Handler()})})
	if err != nil {
		return err
	}
	a.manager.Store(m)
	if a.lookupWarnings == nil {
		a.lookupWarnings = principal.NewWarningLog(a.log)
	}
	lookupHTTP := source.LookupClient(ctx)
	lookupChat, err := chat.New(ctx, lookupHTTP, a.cfg.Endpoints)
	if err != nil {
		return err
	}
	// Addresses come from the Workspace directory, which only the key holder's
	// scopes cover; a desktop sign-in shows Chat ids instead.
	var lookup principal.Lookup
	if a.cfg.Secrets.TokenSource == config.TokenSourceKeyholder {
		lookup = principal.DirectoryLookup(lookupHTTP, a.cfg.Endpoints.PeopleAPIBase)
	}
	principals := principal.New(principal.Options{Book: a.ownerBook(), OrganizationDomain: a.cfg.Secrets.OrganizationDomain, Lookup: lookup, Logger: a.lookupWarnings})
	proc, err := inbound.New(inbound.Options{Accounts: a.accounts, Ack: a.arrival, NeverSilent: a.neverSilent, Config: a.cfg, Ledger: a.l, LedgerMu: &a.mu, LedgerPath: a.cfg.Endpoints.StateFile, GC: g, Chat: c, Principals: principals, SenderFill: inbound.NewSenderFill(lookupChat, a.lookupWarnings), Logger: a.log, RetryDelay: a.opts.RetryDelay, Now: a.opts.inboundNow, SpaceJoined: func(string) { signal(a.spaceJoined) }, Raise: a.raiseDelivery, InHand: a.hand})
	if err != nil {
		return err
	}
	r, err := catchup.New(catchup.Options{Config: a.cfg, Ledger: a.l, LedgerMu: &a.mu, LedgerPath: a.cfg.Endpoints.StateFile, Chat: c, Processor: proc, Logger: a.log})
	if err != nil {
		return err
	}
	// resolve --replay answers a request: it runs the pass, not the raise.
	a.s.SetPoll(proc.Pass)
	defer a.s.SetPoll(nil)
	if err = a.retry(ctx, "subscription", func() error {
		// Every attempt owns its bound. Save it before the manager can record
		// the first subscription, so a crash cannot pair it with an older floor.
		if e := a.advanceHistoryFloor(); e != nil {
			return e
		}
		var e error
		if reloaded {
			_, e = m.TokenReloaded(ctx)
		} else {
			_, e = m.Reconcile(ctx)
		}
		return e
	}); err != nil {
		return err
	}
	// A create notification is covered by this mandatory startup Freeze. Future
	// notifications must trigger a new Freeze, even during unfinished recovery.
	select {
	case <-m.RecoveryNeeded():
	default:
	}
	if err = a.retry(ctx, "freeze", func() error { return r.Freeze(ctx, time.Now()) }); err != nil {
		return err
	}
	// Now the spaces are known, before the first message is read.
	if err = a.announce(); err != nil {
		return err
	}
	pc, err := newPubSub(ctx, a.cfg, source)
	if err != nil {
		return err
	}
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait(); _ = pc.Close() }()
	fatal := make(chan error, 3)
	var caught atomic.Bool
	streamStarted := make(chan struct{})
	workers.Go(func() { close(streamStarted); fatal <- a.pull(ctx, pc, m, proc, c) })
	<-streamStarted
	a.health("catching-up", "recovering retained history")
	workers.Go(func() { m.RenewLoop(ctx) })
	workers.Go(func() { a.poll(ctx, proc, fatal) })
	workers.Go(func() {
		t := time.NewTicker(a.deliveryTick())
		defer t.Stop()
		// Give the immediate recovery pass its first chance to settle old
		// intents. A slow or blocked POST cannot delay this first tick.
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				proc.RaiseDue(ctx)
			}
		}
	})
	workers.Go(func() { a.settle(ctx, proc.SettleQueued) })
	workers.Go(func() { a.settle(ctx, proc.SettleUnanswered) })
	workers.Go(func() { a.settle(ctx, proc.SettleLeft) })
	workers.Go(func() { _ = proc.RunWindows(ctx) })
	workers.Go(func() { fatal <- a.catchup(ctx, r, m, &caught) })
	monitor := time.NewTicker(time.Second)
	defer monitor.Stop()
	credentialProven := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-fatal:
			return err
		case <-monitor.C:
			if err = a.persistIdentity(c); err != nil {
				return err
			}
			last, failures, _, state := m.Status()
			if subscriptionCredentialsError(last) || source.State() == token.NeedsSignIn {
				return token.ErrNeedsSignIn
			}
			if failures == 0 && state.State == "ACTIVE" {
				// Subscription recovery is independent of GC and history readiness.
				a.subscriptionRecovered()
			}
			if failures > 0 {
				a.subscriptionFailure(last)
			} else if a.gcDown.Load() {
				a.health("catching-up", "gc unavailable; deliveries retained for retry")
			} else if state.State != "ACTIVE" {
				a.health("catching-up", "subscription is not active")
			} else if c.IdentityUserID() == "" && a.lastEvent.Load() != 0 {
				a.health("catching-up", "Chat identity not yet known; run gc gchat auth")
			} else if caught.Load() {
				if !credentialProven {
					// Chat and Events both answered this credential: an
					// outage the state still carries (a restart after a
					// sign-in) is over. Events alone cannot prove it.
					a.credentialsRecovered()
					credentialProven = true
				}
				a.health("ready", "")
			}
		}
	}
}

func (a *application) advanceHistoryFloor() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.l.HistoryFloor.IsZero() || a.l.Subscription.Name != "" {
		return nil
	}
	next := a.l.Clone()
	next.HistoryFloor = time.Now().UTC().Add(-a.cfg.FirstStartWindow())
	if err := next.Save(a.cfg.Endpoints.StateFile); err != nil {
		return err
	}
	a.l.Replace(next)
	return nil
}

func newPubSub(ctx context.Context, cfg *config.Config, source *token.Source) (*pubsub.Client, error) {
	opts := []option.ClientOption{option.WithTokenSource(source.TokenSource(ctx))}
	if cfg.Endpoints.PubSubEndpoint != "" {
		opts = []option.ClientOption{option.WithEndpoint(cfg.Endpoints.PubSubEndpoint), option.WithoutAuthentication(), option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials()))}
	}
	return pubsub.NewClient(ctx, cfg.Secrets.ProjectID, opts...)
}

func (a *application) pull(ctx context.Context, pc *pubsub.Client, m *events.Manager, p *inbound.Processor, c *chat.Client) error {
	consecutiveCredentials := 0
	handler := func(ctx context.Context, ev *puller.Event) (puller.Outcome, error) {
		a.lastEvent.Store(time.Now().UnixNano())
		if strings.HasPrefix(ev.Type, "google.workspace.events.subscription.") {
			if err := m.HandleLifecycle(ctx, ev.Type); err != nil {
				a.log.Warn("lifecycle reconciliation pending", "cause", safeReason("retry scheduled", err))
			}
			return puller.Ack, nil // RenewLoop owns retry/backoff, never redelivery.
		}
		outcome, err := p.Handle(ctx, ev)
		if credentialsError(err) {
			consecutiveCredentials++
			if !strings.Contains(err.Error(), "reaction parent") || consecutiveCredentials >= 2 {
				return puller.Nack, err
			}
		} else {
			consecutiveCredentials = 0
		}
		if err != nil && strings.Contains(err.Error(), "gc temporarily unavailable") {
			a.gcDown.Store(true)
		}
		if saveErr := a.persistIdentity(c); saveErr != nil {
			if errors.Is(saveErr, errIdentityChanged) {
				return puller.Nack, saveErr
			}
			return puller.Nack, errors.New("app: identity persistence failed")
		}
		if outcome == puller.Nack {
			_ = sleep(ctx, time.Second)
		}
		return outcome, err
	}
	// Handle credential errors out of band: returning Nack alone would keep
	// Receive running indefinitely with a revoked token and permit new acks.
	pullCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var held error
	wrapped := func(ctx context.Context, ev *puller.Event) (puller.Outcome, error) {
		out, e := handler(ctx, ev)
		if errors.Is(e, errIdentityChanged) || (credentialsError(e) && (!strings.Contains(e.Error(), "reaction parent") || consecutiveCredentials >= 2)) {
			held = e
			cancel()
		}
		return out, e
	}
	err := puller.Run(pullCtx, pc.Subscriber(a.cfg.Secrets.Subscription), wrapped, a.log, puller.RunOptions{MediaDir: a.cfg.Endpoints.MediaDir, RecordQuarantine: a.quarantine})
	if held != nil {
		return held
	}
	if status.Code(err) == codes.Unauthenticated {
		return token.ErrNeedsSignIn
	}
	if status.Code(err) == codes.NotFound {
		a.health("catching-up", "Pub/Sub subscription not found; reconciliation required")
		_, _ = m.Reconcile(ctx)
	}
	// Including Canceled with a live parent: the generation closes and rebuilds
	// this client, then startup Freeze recovers any stream gap before reconnect.
	return err
}

func (a *application) catchup(ctx context.Context, r *catchup.Runner, m *events.Manager, caught *atomic.Bool) error {
	inventory := time.NewTicker(time.Hour)
	defer inventory.Stop()
	var retry <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	pass := true // The generation already froze the mandatory startup interval.
	delay := time.Second
	for {
		if pass {
			_, remaining, err := r.Pass(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if credentialsError(err) {
				return err
			}
			caught.Store(err == nil && remaining == 0)
			if err != nil {
				a.log.Warn("catch-up pass deferred", "cause", safeReason("retrying", err))
			}
			if timer != nil {
				timer.Stop()
			}
			retry = nil
			if !caught.Load() {
				a.health("catching-up", "recovering retained history")
				timer = time.NewTimer(delay)
				retry = timer.C
				if err != nil {
					delay = min(2*delay, time.Minute)
				} else {
					delay = time.Second
				}
			} else {
				delay = time.Second
			}
			pass = false
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry:
			retry = nil
			pass = true
		case <-m.RecoveryNeeded():
			caught.Store(false)
			a.health("catching-up", "subscription recovered; recovering history")
			if err := a.retry(ctx, "freeze", func() error { return r.FreezeFrom(ctx, time.Now(), "recovery") }); err != nil {
				return err
			}
			pass = a.frozenHistory()
			caught.Store(!pass)
		case <-a.spaceJoined:
			// The identity was added to a space. Its first messages may reach
			// the subscription late or not at all, so read them from history.
			caught.Store(false)
			a.health("catching-up", "joined a space; reading its history")
			if err := a.retry(ctx, "freeze", func() error { return r.FreezeFrom(ctx, time.Now(), "event") }); err != nil {
				return err
			}
			pass = a.frozenHistory()
			caught.Store(!pass)
		case <-inventory.C:
			// Freeze opens an interval for every eligible space. This is an
			// hourly history sweep, including spaces whose recovery completed.
			caught.Store(false)
			a.health("catching-up", "hourly history sweep")
			if err := a.retry(ctx, "freeze", func() error { return r.FreezeFrom(ctx, time.Now(), "sweep") }); err != nil {
				return err
			}
			pass = a.frozenHistory()
			caught.Store(!pass)
		}
	}
}

func (a *application) frozenHistory() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, space := range a.l.Spaces {
		if space != nil && !space.FrozenUpper.IsZero() {
			return true
		}
	}
	return false
}

func (a *application) deliveryTick() time.Duration {
	if a.opts.pollInterval > 0 {
		return a.opts.pollInterval
	}
	return 5 * time.Second
}

// settle looks in the sessions' logs for the messages gc queued, or for those
// whose POST it did not answer. A slow log holds up nothing else: each kind has
// a worker, and so have the retries and the mails.
func (a *application) settle(ctx context.Context, look func(context.Context) error) {
	t := time.NewTicker(a.deliveryTick())
	defer t.Stop()
	var lastLog time.Time
	for {
		err := look(ctx)
		if errors.Is(err, inbound.ErrUnavailable) {
			a.gcDown.Store(true)
		}
		if err != nil && ctx.Err() == nil && time.Since(lastLog) >= time.Minute {
			a.log.Warn("inbound recovery deferred", "operation", "settle")
			lastLog = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *application) poll(ctx context.Context, p *inbound.Processor, fatal chan<- error) {
	t := time.NewTicker(a.deliveryTick())
	defer t.Stop()
	var lastLog time.Time
	for {
		err := p.Pass(ctx)
		if err != nil && strings.Contains(err.Error(), "gc temporarily unavailable") {
			a.gcDown.Store(true)
		}
		if credentialsError(err) {
			select {
			case fatal <- err:
			case <-ctx.Done():
			}
			return
		}
		if err != nil && ctx.Err() == nil && time.Since(lastLog) >= time.Minute {
			a.log.Warn("inbound recovery deferred", "operation", "poll")
			lastLog = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *application) retry(ctx context.Context, op string, fn func() error) error {
	for ceiling := time.Second; ; ceiling = min(2*ceiling, time.Minute) {
		err := fn()
		if op == "freeze" {
			a.identityDiscoveryHeld.Store(errors.Is(err, catchup.ErrIdentityUnavailable))
		}
		if err == nil {
			if op == "subscription" {
				a.subscriptionRecovered()
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if (op == "subscription" && subscriptionCredentialsError(err)) || (op != "subscription" && credentialsError(err)) {
			return err
		}
		if op == "freeze" && errors.Is(err, catchup.ErrIdentityUnavailable) {
			// Legacy tokens may learn the identity from their first outbound
			// response. Keep publishing available while discovery waits.
			a.health("catching-up", "Chat identity not yet known; run gc gchat auth or send an outbound message")
		}
		cause := safeReason("retrying", err)
		if op == "subscription" {
			cause = subscriptionReason(err)
		}
		a.log.Warn("initialization deferred", "operation", op, "cause", cause)
		delay := ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)))
		if op == "subscription" {
			a.subscriptionFailure(err)
			if m := a.manager.Load(); m != nil {
				_, _, next, _ := m.Status()
				delay = max(time.Until(next), 0)
			}
		}
		if err = sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func credentialsError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, token.ErrNeedsSignIn) || errors.Is(err, inbound.ErrCredentials) {
		return true
	}
	kind, _ := chat.Classify(err)
	return kind == "auth"
}

func safeReason(reason string, err error) string {
	if err == nil {
		return reason
	}
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		return fmt.Sprintf("%s (HTTP %d)", reason, ge.Code)
	}
	if code := status.Code(err); code != codes.Unknown {
		return reason + " (" + code.String() + ")"
	}
	return reason
}

// ownerBook is the app's one answer to who is an owner with the current
// settings. An application built without RunWithOptions reads the fixed
// directory with no log.
// credential is what bindIdentity reads of the sign-in: the account it
// names, if any, and its generation, which a replacement moves on.
type credential interface {
	IdentityUserID() string
	Generation() uint64
}

// bindIdentity gives a new client the identity the state holds. An identity
// the credential names is the client's own for as long as that credential
// is the one in use; one the state carried over from an earlier credential
// is not proven until a create response shows it, and owner codes wait for
// that proof. The generation is read first, so a replacement between the
// two reads leaves the identity unproven, never proven for the wrong one.
func bindIdentity(c *chat.Client, id string, cred credential) error {
	if id == "" {
		return nil
	}
	generation := cred.Generation()
	if cred.IdentityUserID() != id {
		return c.SetIdentityUserID(id)
	}
	return c.SetCredentialIdentityUserID(id, func() bool { return cred.Generation() == generation && cred.IdentityUserID() == id })
}

func (a *application) ownerBook() *owners.Book {
	if a.owners == nil {
		return owners.New(a.cfg.Secrets.Owners, nil)
	}
	return a.owners.With(a.cfg.Secrets.Owners)
}
