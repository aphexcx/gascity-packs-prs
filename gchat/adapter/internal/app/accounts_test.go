package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/server"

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

// The other account leaves a line to this one by what it says here, so a hanging
// POST must end it, although the service itself lives on. Lines are kept back for
// a moment as in every city, so the POST is not made where the line arrives.
func TestAnAccountThatHangsNoLongerSaysThatItHears(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	f.cfg.Settings.CoalesceWindow = nil
	f.replaceIdentityToken(t, "users/1")
	inRoom(f)
	second := accounts.Open(city, "gchat-2", nil)
	if err := second.Announce(accounts.Account{Name: "two", UserID: "users/2", Subscription: "other"}); err != nil {
		t.Fatal(err)
	}
	hangs, goOn := make(chan struct{}), make(chan struct{})
	goesOn := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(goesOn)
	var once sync.Once
	f.intercept = func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/extmsg/inbound") {
			once.Do(func() { close(hangs); <-goOn })
		}
	}
	f.startOptions(t, Options{accountsTick: 5 * time.Millisecond})
	f.health(t, "ready", 30*time.Second)
	says := func() accounts.Account {
		t.Helper()
		peers := second.Peers()
		if len(peers) != 1 {
			t.Fatalf("the folder says %+v", peers)
		}
		return peers[0]
	}
	hears := func(what string) {
		t.Helper()
		before := says()
		waitFor(t, 20*time.Second, func() bool { now := says(); return now.Heard.After(before.Heard) && !now.Free.IsZero() })
	}
	hears("ready")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	data := `{"message":{"name":"spaces/all/messages/one","text":"hello","createTime":"` + at + `","space":{"name":"spaces/all","spaceType":"SPACE"},"sender":{"name":"users/9","type":"HUMAN"}}}`
	if _, err := f.pub.Publish(t.Context(), &pubsub.Message{Data: []byte(data), Attributes: map[string]string{"ce-type": "google.workspace.chat.message.v1.created", "ce-id": "one", "ce-time": at}}).Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hangs:
	case <-time.After(30 * time.Second):
		t.Fatal("the line did not reach gc")
	}
	waitFor(t, 20*time.Second, func() bool { return says().Free.IsZero() })
	before := says()
	time.Sleep(time.Second)
	if now := says(); !now.Heard.Equal(before.Heard) || !now.Free.IsZero() || now.Heard.IsZero() {
		t.Fatalf("a POST hangs, and it says that it hears: %+v, then %+v", before, now)
	}
	goesOn()
	hears("it goes on")
}

func TestALeftLineIsToldRightAfterTheStart(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	f.replaceIdentityToken(t, "users/1")
	inRoom(f)
	at := time.Now().Add(-time.Minute).UTC()
	name := "spaces/all/messages/one"
	f.google.Configure(func(g *fakegoogle.Server) {
		g.Messages[name] = &api.Message{Name: name, Text: "hello", CreateTime: at.Format(time.RFC3339Nano), Space: &api.Space{Name: "spaces/all", SpaceType: "SPACE"},
			Sender: &api.User{Name: "users/9", Type: "HUMAN"}, Thread: &api.Thread{Name: "spaces/all/threads/one"}}
	})
	l := ledger.New()
	l.IdentityUserID = "users/1"
	l.Messages[name] = &ledger.MessageState{Revision: at, Thread: "spaces/all/threads/one"}
	l.Changes[name] = &ledger.ChangeState{ID: name, Space: "spaces/all", Message: name, Kind: "message.created", Status: "committed", Created: at, Reason: "local", Cause: "other_account", LeftTo: "gchat-2"}
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	if err := accounts.Open(city, "gchat-2", nil).Announce(accounts.Account{Name: "two", UserID: "users/2", Subscription: "other", Spaces: []string{"spaces/all"}}); err != nil {
		t.Fatal(err)
	}
	f.startOptions(t, Options{accountsTick: time.Hour, pollInterval: time.Hour})
	waitFor(t, 30*time.Second, func() bool { return len(f.gc.Inbound()) == 1 })
}

func inRoom(f *fixture) {
	f.google.Configure(func(g *fakegoogle.Server) {
		g.Spaces["spaces/all"] = &api.Space{Name: "spaces/all", SpaceType: "SPACE"}
		g.Memberships["spaces/all/members/1"] = &api.Membership{State: "JOINED", CreateTime: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
	})
}

func TestWhatAnAccountSaysOfItself(t *testing.T) {
	f := newFixture(t, false)
	s, err := server.New(server.Options{Config: f.cfg, Ledger: ledger.New(), LedgerMu: &sync.Mutex{}, LedgerPath: f.cfg.Endpoints.StateFile})
	if err != nil {
		t.Fatal(err)
	}
	a := &application{cfg: f.cfg, log: quiet(), s: s}
	start := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	for i, step := range []struct {
		state       string
		at          time.Duration // since start
		hand        string        // what happened since the last look
		heard, free time.Duration // -1 is not said
	}{
		{"needs-sign-in", time.Minute, "", -1, -1},
		{"ready", 2 * time.Minute, "", 2 * time.Minute, 2 * time.Minute},
		{"ready", 3 * time.Minute, "", 3 * time.Minute, 2 * time.Minute},
		{"ready", 4 * time.Minute, "takes one", 4 * time.Minute, -1},
		{"ready", 9 * time.Minute, "", 4 * time.Minute, -1}, // it hangs
		{"ready", 10 * time.Minute, "is done", 10 * time.Minute, 10 * time.Minute},
		{"ready", 11 * time.Minute, "takes one and is done", 11 * time.Minute, 11 * time.Minute},
		{"catching-up", 12 * time.Minute, "", 11 * time.Minute, -1},
		{"needs-sign-in", 13 * time.Minute, "", 11 * time.Minute, -1},
		{"ready", 14 * time.Minute, "", 14 * time.Minute, 14 * time.Minute},
	} {
		s.SetHealth(server.Health{State: step.state})
		if strings.HasPrefix(step.hand, "takes one") {
			a.hand(true)
			a.inHand = start.Add(step.at)
		}
		if strings.HasSuffix(step.hand, "is done") {
			a.hand(false)
		}
		heard, free := a.hears(start.Add(step.at))
		for _, one := range []struct {
			got  time.Time
			want time.Duration
		}{{heard, step.heard}, {free, step.free}} {
			if one.want < 0 && !one.got.IsZero() || one.want >= 0 && !one.got.Equal(start.Add(one.want)) {
				t.Fatalf("look %d: heard %v, free %v; want %s, %s", i, heard, free, step.heard, step.free)
			}
		}
	}
}

// A line for this account is left to it while it starts again, and it says that
// it is ready as soon as it is.
func TestARestartKeepsWhatTheOtherAccountGoesBy(t *testing.T) {
	for _, service := range []string{accounts.DefaultService, "gchat-2"} {
		t.Run(service, func(t *testing.T) {
			city := t.TempDir()
			f := inCity(t, city, service, "one")
			f.replaceIdentityToken(t, "users/1")
			inRoom(f)
			l := ledger.New()
			l.IdentityUserID = "users/1"
			l.Spaces["spaces/all"] = &ledger.SpaceState{Kind: "room", JoinedAt: time.Now().Add(-time.Hour), MessageCursor: time.Now().Add(-time.Minute)}
			if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
				t.Fatal(err)
			}
			before := time.Now().Add(-40 * time.Second).UTC().Truncate(30 * time.Second) // as a service writes it
			own := accounts.Account{Name: "one", UserID: "users/1", Subscription: f.cfg.Secrets.Subscription, Spaces: []string{"spaces/all"}, Heard: before, Free: before}
			var other *accounts.Book
			for _, name := range []string{"gchat-2", accounts.DefaultService} {
				book, a := accounts.Open(city, name, nil), own
				if name != service {
					other, a = book, accounts.Account{Name: "two", UserID: "users/2", Subscription: "other"}
				}
				if err := book.Announce(a); err != nil {
					t.Fatal(err)
				}
			}
			var wiped atomic.Value
			watched, ready := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(watched)
				for {
					select {
					case <-ready:
						return
					default:
					}
					if peers := other.Peers(); len(peers) == 1 && (peers[0].Idle != "" || peers[0].UserID != "users/1" || peers[0].Heard.Before(before) || !slices.Contains(peers[0].Spaces, "spaces/all")) {
						wiped.CompareAndSwap(nil, peers[0])
					}
				}
			}()
			f.startOptions(t, Options{accountsTick: time.Hour})
			f.health(t, "ready", 30*time.Second)
			waitFor(t, 10*time.Second, func() bool { peers := other.Peers(); return len(peers) == 1 && peers[0].Heard.After(before) })
			close(ready)
			<-watched
			if a := wiped.Load(); a != nil {
				t.Fatalf("while it started it said %+v", a)
			}
		})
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
	seen := false
	for second := accounts.Open(city, "gchat-2", nil); ; { // the second service goes on when the first says it is ready
		if peers := second.Peers(); len(peers) == 1 && peers[0].Runs() {
			break
		} else if len(peers) == 1 {
			seen = true
		} else if told, _ := os.ReadDir(filepath.Join(shared(city), "told/room")); len(told) != 0 && len(second.Peers()) == 0 {
			t.Fatal("it writes its past down before it is in the folder")
		}
		// Not a measure of speed: on a busy machine this takes longer than the
		// second service waits. That one then stops and tries again.
		if time.Since(met) > time.Minute {
			t.Fatal("the first service never named itself")
		}
		time.Sleep(time.Millisecond)
	}
	t.Logf("written down in %s", time.Since(met).Round(time.Millisecond))
	if !seen {
		t.Error("it never said that it is not ready")
	}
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
			if got := idle(t, city); got != "stopped" {
				t.Fatalf("refused, it left itself %q in the folder", got)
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
	if got := idle(t, city); got != "stopped" {
		t.Fatalf("refused, it left itself %q in the folder", got)
	}
	// It is tried again for ever. While it waits, no command counts it.
	waits := make(chan error, 1)
	go func() { waits <- run() }()
	for deadline := time.Now().Add(2 * time.Second); idle(t, city) != "waiting"; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it never said that it waits")
		}
	}
	<-waits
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

// idle reads what the second service's file says of it: "", waiting or stopped.
func idle(t *testing.T, city string) string {
	t.Helper()
	var said struct{ Idle string }
	data, err := os.ReadFile(filepath.Join(shared(city), "gchat-2.json"))
	if err != nil || json.Unmarshal(data, &said) != nil {
		t.Fatalf("the second service's file: %v %s", err, data)
	}
	return said.Idle
}

// It signs in as the first one's user, as can happen at any sign-in: only the
// credential shows it, after the start. It ends at once with that sentence, and
// not as a lost connection. The right sign-in brings it back.
func TestASecondServiceSignedInAsTheFirstUserComesBackWithItsOwn(t *testing.T) {
	city := t.TempDir()
	first := accounts.Open(city, accounts.DefaultService, nil)
	f := inCity(t, city, "gchat-2", "two")
	if err := accounts.Open(city, "gchat-2", nil).Announce(accounts.Account{Name: "two", Subscription: f.cfg.Secrets.Subscription}); err != nil {
		t.Fatal(err)
	}
	if err := first.Announce(accounts.Account{Name: "one", UserID: "users/1", Subscription: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(city, ".gc/services/gchat"), 0o700); err != nil {
		t.Fatal(err)
	}
	signIn := func(user string) error {
		f.replaceIdentityToken(t, user)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- RunWithOptions(ctx, f.cfg, Options{Logger: quiet(), accountsTick: time.Hour, Notify: func(context.Context, string, string) error { return nil }})
		}()
		for {
			select {
			case err := <-done:
				return err
			case <-time.After(5 * time.Millisecond):
				l, err := ledger.Load(f.cfg.Endpoints.StateFile, true)
				if user == "users/2" && err == nil && l.IdentityUserID == user && !l.SpacesListedAt.IsZero() {
					cancel() // it runs as its own user
				}
			}
		}
	}
	for i, user := range []string{"users/2", "users/1", "users/2", "users/1", "users/1", "users/2"} {
		err := signIn(user)
		if user == "users/2" {
			if err != nil {
				t.Fatalf("sign-in %d as its own user: %v", i, err)
			}
			continue
		}
		var setting *accounts.SettingError
		if !errors.As(err, &setting) || !strings.Contains(err.Error(), "signed in as the same Google user") {
			t.Fatalf("sign-in %d as the first one's user ended with %v", i, err)
		}
		if peers := first.Peers(); idle(t, city) != "stopped" || accounts.Ours(peers, "users/1") || !accounts.Ours(peers, "users/2") {
			t.Fatalf("after sign-in %d the first reads %+v", i, peers)
		}
	}
}

// A second copy of the adapter that finds the state file in use ends at once.
// It must not say that the service, which goes on, is stopped.
func TestACopyThatFindsTheStateInUseStopsNobody(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	f.replaceIdentityToken(t, "users/2")
	f.startOptions(t, Options{accountsTick: time.Hour})
	f.health(t, "ready", 10*time.Second)
	if err := RunWithOptions(t.Context(), f.cfg, Options{Logger: quiet(), accountsTick: time.Hour}); err == nil {
		t.Fatal("two adapters on one state file")
	}
	if got := idle(t, city); got != "" {
		t.Fatalf("the running service is said to be %q", got)
	}
}

// Without a media folder it ends before it meets the first one.
func TestASecondServiceThatFailsAtItsStartIsStopped(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	if err := accounts.Open(city, "gchat-2", nil).Announce(accounts.Account{Name: "two", Subscription: "s"}); err != nil {
		t.Fatal(err)
	}
	f.cfg.Endpoints.MediaDir = ""
	if err := RunWithOptions(t.Context(), f.cfg, Options{Logger: quiet(), accountsTick: time.Hour}); err == nil {
		t.Fatal("it runs without a media folder")
	}
	if got := idle(t, city); got != "stopped" {
		t.Fatalf("it left itself %q", got)
	}
}

func TestTheFirstAccountNamesItsSpacesAtItsStart(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	f.replaceIdentityToken(t, "users/1")
	f.google.Configure(func(g *fakegoogle.Server) {
		g.Spaces["spaces/all"] = &api.Space{Name: "spaces/all", SpaceType: "SPACE"}
		g.Memberships["spaces/all/members/1"] = &api.Membership{State: "JOINED", CreateTime: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
	})
	second := accounts.Open(city, "gchat-2", nil)
	if err := second.Announce(accounts.Account{Name: "two", UserID: "users/2", Subscription: "other"}); err != nil {
		t.Fatal(err)
	}
	f.startOptions(t, Options{accountsTick: time.Hour})
	f.health(t, "ready", 10*time.Second)
	if peers := second.Peers(); len(peers) != 1 || !slices.Equal(peers[0].Spaces, []string{"spaces/all"}) {
		t.Fatalf("ready, and the folder says %+v", peers)
	}
}

// A settings reload replaces the configuration while a mail is written.
func TestAMailReadsTheSettingsInForce(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, "gchat-2", "two")
	s, err := server.New(server.Options{Config: f.cfg, Ledger: ledger.New(), LedgerMu: &sync.Mutex{}, LedgerPath: f.cfg.Endpoints.StateFile})
	if err != nil {
		t.Fatal(err)
	}
	a := &application{cfg: f.cfg, log: quiet(), s: s}
	var body string
	a.opts.Notify = func(_ context.Context, _, b string) error { body = b; return nil }
	next := *f.cfg
	next.Settings.Identities = []config.Identity{{Name: "renamed", Agent: "mayor"}}
	a.s.SetConfig(next)
	if err := a.raiseDelivery(t.Context(), inbound.Raise{ID: "x", Body: "see gc gchat status"}); err != nil || body != "see gc gchat status --account renamed" {
		t.Fatalf("mailed %q, %v", body, err)
	}
}

// The second service makes the folder a moment before its file is in it. What
// the first one did alone is written down in that moment, too.
func TestTheFolderAloneMakesTheFirstWriteItsPast(t *testing.T) {
	city := t.TempDir()
	f := inCity(t, city, accounts.DefaultService, "one")
	l := ledger.New()
	l.Messages["spaces/room/messages/mine"] = &ledger.MessageState{Mine: true, Revision: time.Now()}
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	if err := ledger.MarkEstablished(f.cfg.SecretsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shared(city), 0o700); err != nil {
		t.Fatal(err)
	}
	f.startOptions(t, Options{accountsTick: time.Hour})
	f.health(t, "ready", 10*time.Second)
	if got, err := os.ReadFile(filepath.Join(shared(city), "told/room/mine")); string(got) != "gchat" {
		t.Fatalf("held for %q, %v", got, err)
	}
}

// The outage mail to the operator names a command: the one for this account.
func TestTheOutageMailNamesTheAccount(t *testing.T) {
	f := inCity(t, t.TempDir(), "gchat-2", "two")
	args := filepath.Join(t.TempDir(), "args")
	bin := filepath.Join(t.TempDir(), "gc")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+args+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", bin)
	f.cfg.NeverSilent.Enabled, f.cfg.NeverSilent.OperatorContext = true, "example-operator"
	a := &application{cfg: f.cfg, log: quiet()}
	engine, err := a.newNeverSilent()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(engine.Track(neversilent.Message{ID: "m", Conversation: "spaces/x", Created: time.Now()}), engine.Stop("m", true), engine.Poll(t.Context())); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(args); !strings.Contains(string(got), "status: gc gchat status --account two --json") {
		t.Fatalf("mailed with %q, %v", got, err)
	}
}
