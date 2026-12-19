package token

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"teams-adapter/internal/fakes/fakekeyholder"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/notice"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type notices struct {
	mu  sync.Mutex
	all []string
}

func (n *notices) send(_ context.Context, _, _, message, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.all = append(n.all, message)
	return nil
}

func (n *notices) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.all)
}

func client(t *testing.T, socket string) *keyholder.Client {
	t.Helper()
	c, err := keyholder.New(socket)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// running starts a Source with a real notifier and fast retries, and stops it
// when the test ends.
func running(t *testing.T, socket string) (*Source, *notices, *notice.Notifier) {
	t.Helper()
	sent := &notices{}
	n, err := notice.New(filepath.Join(t.TempDir(), "state.json"), "mayor", sent.send, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s := New(client(t, socket), Options{Scopes: keyholder.GraphScopes, Retry: 20 * time.Millisecond,
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 40 * time.Millisecond, Log: quiet,
		Hooks: Hooks{Refused: n.Refused, Recovered: n.Recovered}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, sent, n
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A key holder may hand out a token with less life than the margin (its own
// cached one near its end). It is used for half of what it has left, not
// asked for again at once and on every retry.
func TestAShortLivedTokenIsReusedForHalfItsLife(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c := &clock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	kh.SetLifetime(4*time.Minute, c.Now)
	s := New(client(t, kh.Socket), Options{Scopes: keyholder.GraphScopes, Margin: 5 * time.Minute, Now: c.Now, Log: quiet})
	first, err := s.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c.Advance(2*time.Minute - time.Second)
	if again, err := s.Token(context.Background()); err != nil || again != first || kh.Mints() != 1 {
		t.Fatalf("a 4-minute token was not reused for 2 minutes: %d mints, %v", kh.Mints(), err)
	}
	c.Advance(2 * time.Second)
	if again, err := s.Token(context.Background()); err != nil || again == first || kh.Mints() != 2 {
		t.Fatalf("no new token after half of a 4-minute life: %d mints, %v", kh.Mints(), err)
	}
}

func TestATokenIsServedAndReusedUntilNearItsExpiry(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c := &clock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	kh.SetLifetime(time.Hour, c.Now)
	s := New(client(t, kh.Socket), Options{Scopes: keyholder.GraphScopes, Margin: 5 * time.Minute, Now: c.Now, Log: quiet})
	ctx := context.Background()
	first, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Status(); got.State != Ready || !got.ExpiresAt.Equal(c.Now().Add(time.Hour)) {
		t.Fatalf("status %+v", got)
	}
	c.Advance(54 * time.Minute)
	second, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second != first || kh.Mints() != 1 {
		t.Fatalf("token not reused 6 minutes before expiry: %d mints", kh.Mints())
	}
	c.Advance(time.Minute + time.Second)
	third, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if third == first || kh.Mints() != 2 {
		t.Fatalf("no new token inside the 5-minute margin: %d mints", kh.Mints())
	}
}

func TestAPermanentRefusalIsNeedsSignInWithExactlyOneNoticeAndALaterTokenLeavesIt(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.Answer(fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"})
	s, sent, n := running(t, kh.Socket)
	eventually(t, "needs-sign-in and three refusals", func() bool {
		return s.Status().State == NeedsSignIn && kh.Mints() >= 3
	})
	if sent.count() != 1 {
		t.Fatalf("%d notices after %d refusals, want exactly 1", sent.count(), kh.Mints())
	}
	st := s.Status()
	if st.Refusal != "sign_in_lapsed" || !strings.Contains(st.Reason, "sign_in_lapsed") {
		t.Fatalf("status %+v does not name the refusal", st)
	}
	if _, err := s.Token(context.Background()); !errors.Is(err, ErrNeedsSignIn) {
		t.Fatalf("Token in needs-sign-in = %v, want ErrNeedsSignIn", err)
	}
	if n.Outage().IsZero() {
		t.Fatal("no outage on record")
	}
	kh.Mint()
	eventually(t, "ready, and the outage ended with the first token", func() bool {
		return s.Status().State == Ready && n.Outage().IsZero()
	})
	if sent.count() != 1 {
		t.Fatalf("recovery sent a notice: %d in all", sent.count())
	}
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatalf("Token after recovery: %v", err)
	}
}

// The key holder's contract is a token about an hour ahead. One that has
// already expired is no token: it does not end an outage, so the refusal
// after it is the same outage and sends no second notice.
func TestAnExpiredTokenDoesNotEndAnOutage(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.Answer(fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"})
	s, sent, n := running(t, kh.Socket)
	eventually(t, "needs-sign-in with its notice", func() bool {
		return s.Status().State == NeedsSignIn && sent.count() == 1
	})
	kh.SetLifetime(-time.Hour, time.Now)
	kh.Mint()
	from := kh.Mints()
	eventually(t, "three expired tokens served", func() bool { return kh.Mints() >= from+3 })
	if st := s.Status(); st.State != NeedsSignIn || n.Outage().IsZero() {
		t.Fatalf("an expired token ended the outage: status %+v", st)
	}
	kh.Answer(fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"})
	from = kh.Mints()
	eventually(t, "two more refusals", func() bool { return kh.Mints() >= from+2 })
	if sent.count() != 1 {
		t.Fatalf("%d notices, want 1: the expired token split one outage in two", sent.count())
	}
	kh.SetLifetime(time.Hour, time.Now)
	kh.Mint()
	eventually(t, "ready, and the outage ended by a token that works", func() bool {
		return s.Status().State == Ready && n.Outage().IsZero()
	})
}

// slowInfo is a key holder whose GET /v1/info takes d by the test's clock.
type slowInfo struct {
	*keyholder.Client
	c *clock
	d time.Duration
}

func (s slowInfo) Info(ctx context.Context) (keyholder.Info, error) {
	s.c.Advance(s.d)
	return s.Client.Info(ctx)
}

// A token that has expired by the time it would be installed, whether it came
// expired or ran out during the account lookup, is a transient failure: it is
// not handed out and the state is not ready.
func TestATokenExpiredBeforeItIsInstalledIsATransientFailure(t *testing.T) {
	for _, tc := range []struct {
		name             string
		lifetime, lookup time.Duration
	}{
		{"expired when served", -time.Minute, 0},
		{"expired during the account lookup", 5 * time.Second, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kh := fakekeyholder.Start(t)
			c := &clock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
			kh.SetLifetime(tc.lifetime, c.Now)
			s := New(slowInfo{client(t, kh.Socket), c, tc.lookup},
				Options{Scopes: keyholder.GraphScopes, Now: c.Now, Log: quiet})
			if tok, err := s.Token(context.Background()); err == nil || tok != "" {
				t.Fatalf("an expired token was handed out: %q, %v", tok, err)
			}
			if st := s.Status(); st.State != Initializing || !strings.Contains(st.Reason, "expired") {
				t.Fatalf("status %+v, want initializing naming the expired token", st)
			}
			kh.SetLifetime(time.Hour, c.Now)
			if _, err := s.Token(context.Background()); err != nil || s.Status().State != Ready {
				t.Fatalf("a good token after an expired one: %v, status %+v", err, s.Status())
			}
		})
	}
}

func TestATransientFailureStaysInitializingWithNoNotice(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.Answer(fakekeyholder.Answer{Status: 502, Code: "endpoint_unavailable"})
	s, sent, n := running(t, kh.Socket)
	eventually(t, "three tries", func() bool { return kh.Mints() >= 3 })
	st := s.Status()
	if st.State != Initializing || !strings.Contains(st.Reason, "endpoint_unavailable") {
		t.Fatalf("status %+v", st)
	}
	if sent.count() != 0 || !n.Outage().IsZero() {
		t.Fatalf("a transient failure sent %d notices", sent.count())
	}
	kh.Mint()
	eventually(t, "ready", func() bool { return s.Status().State == Ready })
}

func TestAMissingSocketIsNamedPlainlyInTheState(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "teams-src-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "absent.sock")
	s, sent, _ := running(t, socket)
	want := "no key holder socket at " + socket + " (TEAMS_KEYHOLDER_SOCKET): it does not exist"
	eventually(t, "the missing socket in the reason", func() bool {
		st := s.Status()
		return st.State == Initializing && strings.Contains(st.Reason, want)
	})
	if sent.count() != 0 {
		t.Fatal("a missing socket sent a notice")
	}
}

func TestStatusCarriesTheKeyHoldersAccountAndNeverTheToken(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": "example-tenant",
		"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	s, _, _ := running(t, kh.Socket)
	eventually(t, "ready with the account", func() bool {
		st := s.Status()
		return st.State == Ready && st.Subject != ""
	})
	st := s.Status()
	if st.Subject != "agent@example.com" || st.ClientID != "example-client" || st.Tenant != "example-tenant" {
		t.Fatalf("status %+v", st)
	}
	tok, err := s.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.Reason, tok) {
		t.Fatal("status reason carries the access token")
	}
}

func TestRenewalMustReestablishKnownAccount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"unavailable", 500}, {"missing subject", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			kh := fakekeyholder.Start(t)
			c := &clock{now: time.Now()}
			kh.SetLifetime(time.Hour, c.Now)
			s := New(client(t, kh.Socket), Options{Scopes: keyholder.GraphScopes, Now: c.Now, Log: quiet})
			ctx := context.Background()
			if _, err := s.Token(ctx); err != nil || s.Status().SubjectID != "example-user-id" {
				t.Fatalf("initial sign-in: %v", err)
			}
			first := s.SignIn()
			c.Advance(56 * time.Minute) // old token still usable for four minutes
			kh.MintAs("next-account", tc.status)
			kh.SetInfo(map[string]any{"signed_in": true})
			for range 2 {
				tok, err := s.Token(ctx)
				st := s.Status()
				if tok != "" || err == nil || st.State == Ready || first.Err() == nil || !strings.Contains(st.Reason, "account") {
					t.Fatalf("unverified renewal served=%t, state=%s, reason=%q, canceled=%t", tok != "", st.State, st.Reason, first.Err() != nil)
				}
			}
			kh.MintAs("next-account", 0)
			kh.SetInfo(map[string]any{"signed_in": true, "subject": map[string]any{"id": "next-account"}})
			tok, err := s.Token(ctx)
			if err != nil || kh.Account(tok) != "next-account" || s.Status().SubjectID != "next-account" || s.Status().State != Ready || s.SignIn().Err() != nil || first.Err() == nil {
				t.Fatalf("verified renewal did not start a new sign-in: %v", err)
			}
		})
	}
}

func TestATransientFailureWhileTheTokenStillWorksStaysReady(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c := &clock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	kh.SetLifetime(time.Hour, c.Now)
	s := New(client(t, kh.Socket), Options{Scopes: keyholder.GraphScopes, Margin: 5 * time.Minute, Now: c.Now, Log: quiet})
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Advance(56 * time.Minute)
	kh.Answer(fakekeyholder.Answer{Status: 502, Code: "endpoint_unavailable"})
	tok, err := s.Token(context.Background())
	if err != nil || tok == "" {
		t.Fatalf("a token with four minutes left was not served while renewal failed: %v", err)
	}
	if st := s.Status(); st.State != Ready || !strings.Contains(st.Reason, "endpoint_unavailable") {
		t.Fatalf("status %+v", st)
	}
	c.Advance(5 * time.Minute)
	if _, err := s.Token(context.Background()); err == nil {
		t.Fatal("an expired token was served")
	}
	if st := s.Status(); st.State != Initializing {
		t.Fatalf("status %+v, want initializing once the token expired", st)
	}
}
