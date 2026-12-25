package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"

	api "google.golang.org/api/chat/v1"
)

// inCity makes a fixture one service of a city, with an account of its own.
func inCity(t *testing.T, city, service, account string) *fixture {
	t.Helper()
	f := newFixture(t, true)
	f.cfg.City, f.cfg.Service = city, service
	f.cfg.Secrets.Subscription = "projects/example/subscriptions/chat"
	f.cfg.Settings.Identities = []config.Identity{{Name: account, Agent: "mayor", TokenFile: f.cfg.Secrets.TokenFile}}
	if err := os.MkdirAll(filepath.Join(city, ".gc/services", service), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func (f *fixture) registered() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(strings.Join(f.requests, "\n"), "/extmsg/adapters")
}

func shared(city string) string { return filepath.Join(city, ".gc/gchat-accounts") }

func TestTheOnlyAccountMakesNoSharedFolder(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	f.startOptions(t, Options{accountsTick: 10 * time.Millisecond})
	f.health(t, "ready", 10*time.Second)
	time.Sleep(100 * time.Millisecond) // ten looks for another account
	if _, err := os.Stat(shared(city)); !os.IsNotExist(err) {
		t.Fatalf("a city with one account got the folder: %v", err)
	}
}

func TestTheFirstAccountAnswersOnceASecondIsThere(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	f.replaceIdentityToken(t, "users/1")
	f.google.Configure(func(g *fakegoogle.Server) {
		for _, name := range []string{"spaces/all", "spaces/tags"} {
			g.Spaces[name] = &api.Space{Name: name, SpaceType: "SPACE"}
			g.Memberships[name+"/members/1"] = &api.Membership{State: "JOINED", CreateTime: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
		}
	})
	f.cfg.Settings.Spaces = []config.Space{{ID: "spaces/tags", Wake: config.WakeMentions}}
	f.startOptions(t, Options{accountsTick: 10 * time.Millisecond})
	f.health(t, "ready", 10*time.Second)
	second := accounts.Open(city, "gchat-2", nil)
	if err := second.Announce(accounts.Account{Name: "two", UserID: "users/2", Subscription: "other"}); err != nil {
		t.Fatal(err)
	}
	var peers []accounts.Account
	for deadline := time.Now().Add(5 * time.Second); len(peers) == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		peers = second.Peers()
	}
	if len(peers) != 1 || peers[0].Name != "one" || peers[0].UserID != "users/1" || peers[0].Subscription != f.cfg.Secrets.Subscription {
		t.Fatalf("the first service says %+v", peers)
	}
	if !slices.Equal(peers[0].Spaces, []string{"spaces/all", "spaces/tags"}) || !slices.Equal(peers[0].Mentions, []string{"spaces/tags"}) {
		t.Fatalf("its spaces: %+v", peers[0])
	}
}

// Before the second account existed nothing was written down. The first one
// does it when they meet, before the second one goes on.
func TestWhatTheFirstAccountDidAloneIsItsOwn(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	l := ledger.New()
	now := time.Now().UTC()
	l.Spaces["spaces/room"] = &ledger.SpaceState{Kind: "room", Wake: "all", JoinedAt: now.Add(-time.Hour), MessageCursor: now, EventCursor: now}
	add := func(id, reason string, mine bool, at time.Time) {
		name := "spaces/room/messages/" + id
		l.Messages[name] = &ledger.MessageState{Mine: mine, Revision: at}
		if reason != "" {
			l.Changes[name] = &ledger.ChangeState{ID: name, Space: "spaces/room", Message: name, Kind: "message.created", Status: "committed", Reason: reason, Created: at}
		}
	}
	add("told", "delivered", false, now)
	add("mine", "own", true, now)
	add("sent", "", true, now) // posted, and Google's event of it not seen
	add("left-alone", "wake_policy", false, now)
	add("long-ago", "delivered", false, now.Add(-2*alone))
	for i := range 500 {
		add(fmt.Sprintf("m%d", i), "delivered", false, now)
	}
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	if err := ledger.MarkEstablished(f.cfg.SecretsDir); err != nil {
		t.Fatal(err)
	}
	f.startOptions(t, Options{accountsTick: 10 * time.Millisecond})
	f.health(t, "ready", 10*time.Second)
	if err := accounts.Open(city, "gchat-2", nil).Announce(accounts.Account{Name: "two", UserID: "users/2", Subscription: "other"}); err != nil {
		t.Fatal(err)
	}
	met := time.Now()
	for { // the second service goes on when this file is there
		if _, err := os.Stat(filepath.Join(shared(city), "gchat.json")); err == nil {
			break
		}
		// Not a measure of speed: on a busy machine this takes longer than the
		// second service waits. That one then stops and tries again.
		if time.Since(met) > time.Minute {
			t.Fatal("the first service never named itself")
		}
		time.Sleep(time.Millisecond)
	}
	t.Logf("written down in %s", time.Since(met).Round(time.Millisecond))
	for id, want := range map[string]string{"told": "gchat", "mine": "gchat", "sent": "gchat", "m499": "gchat", "left-alone": "", "long-ago": ""} {
		if got, _ := os.ReadFile(filepath.Join(shared(city), "told/room", id)); string(got) != want {
			t.Errorf("%s is held for %q, want %q", id, got, want)
		}
	}
}

// The other account must know whose tag it is from the first message on, not
// from the next look at the folder on.
func TestTheUserIDIsToldBeforeTheFirstMessage(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	f.replaceIdentityToken(t, "users/2")
	f.startOptions(t, Options{accountsTick: time.Hour})
	f.health(t, "ready", 10*time.Second)
	peers := accounts.Open(city, accounts.DefaultService, nil).Peers()
	if len(peers) != 1 || peers[0].UserID != "users/2" {
		t.Fatalf("ready, and the folder says %+v", peers)
	}
}

func TestASecondServiceThatSharesASettingStopsBeforeItReachesGC(t *testing.T) {
	for name, tc := range map[string]struct{ account, subscription, want string }{
		"account name": {"one", "projects/example/subscriptions/two", "the account name"},
		"subscription": {"two", "projects/example/subscriptions/chat", "the same Pub/Sub subscription"},
	} {
		t.Run(name, func(t *testing.T) {
			city := t.TempDir()
			f := inCity(t, city, "gchat-2", tc.account)
			f.cfg.Secrets.Subscription = tc.subscription
			if err := os.MkdirAll(filepath.Join(city, ".gc/services/gchat"), 0o700); err != nil {
				t.Fatal(err)
			}
			// The first service answers a moment after the second one's start.
			go func() {
				first := accounts.Open(city, accounts.DefaultService, nil)
				for range 200 {
					time.Sleep(20 * time.Millisecond)
					_ = first.Announce(accounts.Account{Name: "one", Subscription: "projects/example/subscriptions/chat"})
				}
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := RunWithOptions(ctx, f.cfg, Options{Logger: quiet(), accountsTick: time.Second, Notify: func(context.Context, string, string) error { return nil }})
			var setting *accounts.SettingError
			if !errors.As(err, &setting) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the second service ended with %v", err)
			}
			if f.registered() {
				t.Fatal("it registered at gc first, over the first service")
			}
		})
	}
}

func TestASecondServiceRunsWhileTheFirstIsDownAndNamesItsAccount(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	if err := os.Remove(f.cfg.Secrets.TokenFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(city, ".gc/services/gchat"), 0o700); err != nil {
		t.Fatal(err)
	}
	mails := make(chan string, 8)
	f.startOptions(t, Options{accountsTick: 20 * time.Millisecond, Notify: func(_ context.Context, _, body string) error { mails <- body; return nil }})
	if h := f.health(t, "needs-sign-in", 10*time.Second); !strings.Contains(h.Reason, "run gc gchat auth --account two") {
		t.Fatalf("health %+v", h)
	}
	select {
	case body := <-mails:
		if !strings.Contains(body, "run gc gchat auth --account two.") {
			t.Fatalf("mail %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no mail")
	}
}

func TestASecondServiceDoesNotStartBesideAnOlderAdapter(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	lock := filepath.Join(city, ".gc/services/gchat/state.json.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	// The older adapter: it holds its lock, answers on its socket, and says
	// nothing in the shared folder.
	socket := f.cfg.Secrets.ServiceSocket + ".old"
	older, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, lock, socket+"\n")
	run := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		return RunWithOptions(ctx, f.cfg, Options{Logger: quiet(), accountsTick: 50 * time.Millisecond, Notify: func(context.Context, string, string) error { return nil }})
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "restart the first with gc service restart gchat") {
		t.Fatalf("it ended with %v", err)
	}
	if f.registered() {
		t.Fatal("it registered at gc")
	}
	if err := older.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil { // stopped, not older: the second one runs alone
		t.Fatal(err)
	}
	if !f.registered() {
		t.Fatal("it did not start while the first one is down")
	}
}
