// Package token keeps the adapter's Microsoft Graph access token and the
// state of the sign-in behind it: initializing, needs-sign-in or ready.
//
// Tokens come only from the box's key holder. A permanent refusal is
// needs-sign-in, asked again every Retry without a restart; anything else is
// transient and retried with a backoff. A served token is reused until Margin
// before its expiry, then asked for again ahead of time by Run.
package token

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"teams-adapter/internal/keyholder"
)

// State is the sign-in's state as health and status report it.
type State string

const (
	Initializing State = "initializing"
	NeedsSignIn  State = "needs-sign-in"
	Ready        State = "ready"
)

// ErrNeedsSignIn is returned while the key holder refuses permanently.
var ErrNeedsSignIn = errors.New("the Teams sign-in is needed again")

var errAccountUnknown = errors.New("cannot verify the Teams sign-in account")

// Minter is the key holder, as the Source uses it.
type Minter interface {
	Token(ctx context.Context, scopes []string) (keyholder.Token, error)
	Info(ctx context.Context) (keyholder.Info, error)
}

// Hooks are told about each permanent refusal and each served token.
type Hooks struct {
	Refused   func(ctx context.Context, code string)
	Recovered func()
}

// Options tune a Source. Zero values take the production defaults.
type Options struct {
	Scopes     []string
	Retry      time.Duration // between asks while needs-sign-in (30 s)
	Margin     time.Duration // ask for a new token this long before expiry (5 min)
	MinBackoff time.Duration // first wait after a transient failure (1 s)
	MaxBackoff time.Duration // longest wait after transient failures (1 min)
	Now        func() time.Time
	Log        *slog.Logger
	Hooks
}

// Status is what /status reports. It never carries the token.
type Status struct {
	State     State     `json:"state"`
	Reason    string    `json:"reason"`
	Since     time.Time `json:"since"`
	Refusal   string    `json:"refusal,omitempty"`
	ExpiresAt time.Time `json:"token_expires_at,omitzero"`
	Account
}

// Account is the key holder's account of the sign-in, from GET /v1/info.
type Account struct {
	SubjectID   string `json:"-"` // Graph's user id for outbound delivery
	Subject     string `json:"subject,omitempty"`
	ClientID    string `json:"client_id,omitempty"`
	Tenant      string `json:"tenant,omitempty"`
	LapsedAt    string `json:"lapsed_at,omitempty"`
	LapsedError string `json:"lapsed_error,omitempty"`
}

// Source serves access tokens and tracks the sign-in's state.
type Source struct {
	m    Minter
	opts Options
	gate chan struct{}

	mu        sync.Mutex
	tok       keyholder.Token
	servedAt  time.Time
	status    Status
	graphID   string                               // last verified /me in this sign-in, even if /info omits the ID
	recheck   func(context.Context, string) string // non-nil while Graph disputes the sign-in
	signIn    context.Context
	endSignIn context.CancelCauseFunc
}

// New returns a Source in initializing; Run or Token asks the key holder.
func New(m Minter, opts Options) *Source {
	if opts.Retry <= 0 {
		opts.Retry = 30 * time.Second
	}
	if opts.Margin <= 0 {
		opts.Margin = 5 * time.Minute
	}
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = time.Second
	}
	if opts.MaxBackoff < opts.MinBackoff {
		opts.MaxBackoff = max(time.Minute, opts.MinBackoff)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	signIn, end := context.WithCancelCause(context.Background())
	return &Source{m: m, opts: opts, gate: make(chan struct{}, 1), signIn: signIn, endSignIn: end,
		status: Status{State: Initializing, Reason: "asking the key holder for a token", Since: opts.Now().UTC()}}
}

// Status returns a copy of the current state.
func (s *Source) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// SignIn gives a send the lifetime of the current sign-in. A refusal cancels
// it before any account lookup or notice. Recovery cannot revive old work.
func (s *Source) SignIn() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signIn
}

// renewAt is when the current token is asked for again: Margin before it
// expires, or halfway through its life when it was served with less than
// twice Margin left (a key holder may hand out its own cached token near its
// end), so a short token is not asked for again at once and on every retry.
func (s *Source) renewAt() time.Time {
	margin := s.opts.Margin
	if half := s.tok.ExpiresAt.Sub(s.servedAt) / 2; half < margin {
		margin = half
	}
	return s.tok.ExpiresAt.Add(-margin)
}

func (s *Source) fresh() bool {
	return s.tok.AccessToken != "" && s.opts.Now().Before(s.renewAt())
}

func (s *Source) usable() bool {
	return s.tok.AccessToken != "" && s.opts.Now().Before(s.tok.ExpiresAt)
}

// Token returns an access token for the configured scopes. It reuses the
// cached one until Margin before its expiry. While needs-sign-in it returns
// ErrNeedsSignIn without asking: Run does the asking.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.status.State == NeedsSignIn {
		code := s.status.Refusal
		s.mu.Unlock()
		return "", fmt.Errorf("%w: the key holder answered %s", ErrNeedsSignIn, code)
	}
	if s.fresh() {
		tok := s.tok.AccessToken
		s.mu.Unlock()
		return tok, nil
	}
	s.mu.Unlock()
	return s.renew(ctx)
}

// renew asks the key holder once, unless another caller just did.
func (s *Source) renew(ctx context.Context) (string, error) {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	s.mu.Lock()
	if s.status.State != NeedsSignIn && s.fresh() {
		tok := s.tok.AccessToken
		s.mu.Unlock()
		return tok, nil
	}
	s.mu.Unlock()
	mintCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	tok, err := s.m.Token(mintCtx, s.opts.Scopes)
	cancel()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil {
		if err = s.served(ctx, tok); err == nil {
			return tok.AccessToken, nil
		}
		return s.failed(err)
	}
	if keyholder.Permanent(err) {
		var refusal *keyholder.Refusal
		errors.As(err, &refusal)
		s.refused(ctx, refusal.Code)
		return "", fmt.Errorf("%w: %w", ErrNeedsSignIn, err)
	}
	return s.failed(err)
}

// learn reads the account without publishing it ahead of the token. A key
// holder may omit IDs, but losing a previously reported ID is ambiguous.
func (s *Source) learn(ctx context.Context, minted bool) (Account, error) {
	infoCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	info, err := s.m.Info(infoCtx)
	cancel()
	if err != nil {
		return Account{}, errAccountUnknown
	}
	if minted && ((info.SignedIn != nil && !*info.SignedIn) || (info.SubjectID == "" && s.Status().SubjectID != "")) {
		return Account{}, errAccountUnknown
	}
	return Account{SubjectID: info.SubjectID, Subject: info.Subject, ClientID: info.ClientID, Tenant: info.Tenant,
		LapsedAt: info.LapsedAt, LapsedError: info.LapsedError}, nil
}

// VerifyAccount binds Graph's /me answer to the exact token it saw. A
// delayed answer for a retired token must not cancel a newer sign-in.
func (s *Source) VerifyAccount(ctx context.Context, tok string, lookup func(context.Context, string) string) string {
	id := lookup(ctx, tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || s.status.State != Ready || tok != s.tok.AccessToken || !s.usable() {
		return ""
	}
	if (s.status.SubjectID != "" && s.status.SubjectID != id) || (s.graphID != "" && s.graphID != id) {
		s.recheck = lookup
		s.stopAccount(errors.New("the Teams account changed"))
		return ""
	}
	s.graphID = id
	return id
}

// stopAccount runs under mu. Even a still-usable old token is unsafe when
// the account cannot be established. Never revive work from this sign-in.
func (s *Source) stopAccount(err error) {
	s.endSignIn(err)
	s.tok = keyholder.Token{}
	s.status = Status{State: Initializing, Reason: err.Error() + "; retrying", Since: s.opts.Now().UTC(), Account: s.status.Account}
}

// served installs a new token. The account is learned and the outage ended
// first, so whoever sees ready also sees the account and no running outage.
// A token that has expired by then, served expired or run out during the
// account lookup, is refused: it changes nothing and the caller fails.
func (s *Source) served(ctx context.Context, tok keyholder.Token) error {
	account, err := s.learn(ctx, true)
	if err != nil {
		return err
	}
	// Once /info and /me disagree, another /info alone cannot resolve
	// the conflict. Check the replacement token before reporting ready.
	s.mu.Lock()
	recheck := s.recheck
	s.mu.Unlock()
	var verified string
	if recheck != nil {
		verified = recheck(ctx, tok.AccessToken)
		if verified == "" || (account.SubjectID != "" && verified != account.SubjectID) {
			return errAccountUnknown
		}
	}
	if !s.opts.Now().Before(tok.ExpiresAt) {
		return fmt.Errorf("the key holder served a token that expired at %s", tok.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if s.opts.Recovered != nil {
		s.opts.Recovered()
	}
	s.mu.Lock()
	if s.recheck != nil && recheck == nil {
		// A lookup disputed the outgoing token during this renewal.
		s.mu.Unlock()
		return errAccountUnknown
	}
	was := s.status
	if id := account.SubjectID; id != "" && ((was.SubjectID != "" && was.SubjectID != id) || (s.graphID != "" && s.graphID != id)) {
		s.endSignIn(errors.New("the Teams account changed"))
	}
	s.tok, s.servedAt = tok, s.opts.Now()
	if s.signIn.Err() != nil {
		s.signIn, s.endSignIn = context.WithCancelCause(context.Background())
		s.graphID = verified
		s.recheck = nil
	}
	next := Status{State: Ready, Reason: "the key holder serves Graph tokens", Since: was.Since,
		ExpiresAt: tok.ExpiresAt.UTC(), Account: account}
	if was.State != Ready {
		next.Since = s.opts.Now().UTC()
	}
	s.status = next
	s.mu.Unlock()
	if was.State != Ready {
		s.opts.Log.Info("teams sign-in ready", "operation", "token", "was", string(was.State))
	}
	return nil
}

func (s *Source) refused(ctx context.Context, code string) {
	s.mu.Lock()
	was := s.status
	s.tok = keyholder.Token{}
	s.status = Status{State: NeedsSignIn, Refusal: code, Since: was.Since, Account: was.Account,
		Reason: fmt.Sprintf("the key holder refused the sign-in (%s): %s; asking again every %s", code, keyholder.Explain(code), s.opts.Retry)}
	s.endSignIn(fmt.Errorf("%s: %s", NeedsSignIn, s.status.Reason))
	if was.State != NeedsSignIn {
		s.status.Since = s.opts.Now().UTC()
	}
	s.mu.Unlock()
	if account, err := s.learn(ctx, false); err == nil {
		s.mu.Lock()
		s.status.Account = account
		s.mu.Unlock()
	}
	if was.State != NeedsSignIn {
		s.opts.Log.Warn("teams sign-in refused", "operation", "token", "code", code)
	}
	if s.opts.Refused != nil {
		s.opts.Refused(ctx, code)
	}
}

func (s *Source) failed(err error) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.status.State == NeedsSignIn:
		// The refusal stands until the key holder serves a token again.
		return "", fmt.Errorf("%w: %w", ErrNeedsSignIn, err)
	case errors.Is(err, errAccountUnknown):
		s.stopAccount(err)
		return "", err
	case s.usable():
		s.status.Reason = "renewing the token failed; retrying: " + err.Error()
		return s.tok.AccessToken, nil
	default:
		if s.status.State != Initializing {
			s.status.Since = s.opts.Now().UTC()
		}
		s.tok = keyholder.Token{}
		s.status.State, s.status.Refusal, s.status.ExpiresAt = Initializing, "", time.Time{}
		s.status.Reason = err.Error() + "; retrying"
		return "", err
	}
}

// Run keeps the token current until ctx ends: it asks ahead of expiry, every
// Retry while needs-sign-in, and with a backoff after transient failures.
func (s *Source) Run(ctx context.Context) {
	backoff := s.opts.MinBackoff
	for {
		_, _ = s.renew(ctx)
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		state, fresh, renewAt := s.status.State, s.fresh(), s.renewAt()
		var changed <-chan struct{}
		if state == Ready {
			changed = s.signIn.Done()
		}
		s.mu.Unlock()
		var wait time.Duration
		switch {
		case state == NeedsSignIn:
			wait, backoff = s.opts.Retry, s.opts.MinBackoff
		case state == Ready && fresh:
			wait, backoff = max(renewAt.Sub(s.opts.Now()), time.Second), s.opts.MinBackoff
		default:
			wait, backoff = backoff, min(2*backoff, s.opts.MaxBackoff)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-changed:
			// A Graph mismatch can invalidate a freshly minted token.
			// Don't sleep until its original renewal time.
			t.Stop()
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.opts.MinBackoff):
			}
		case <-t.C:
		}
	}
}
