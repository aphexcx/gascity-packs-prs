package inbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"

	api "google.golang.org/api/chat/v1"
)

const otherIdentity = "users/789"

// pair is one city with two accounts in one space, each with its own adapter.
func pair(t *testing.T) (first, second *fixture) {
	t.Helper()
	city := t.TempDir()
	join := func(service, name, user string) *fixture {
		f := setup(t)
		f.opts.Config.Settings.Identities = []config.Identity{{Name: name, Agent: "mayor"}}
		f.opts.IdentityUserID = user
		f.opts.Accounts, f.opts.Config.City = accounts.Open(city, service, nil), city
		var err error
		if f.p, err = New(f.opts); err != nil {
			t.Fatal(err)
		}
		return f
	}
	first, second = join("gchat", "example", identity), join("gchat-2", "second", otherIdentity)
	for _, f := range []*fixture{second, first} {
		if err := f.opts.Accounts.Announce(accounts.Account{Name: f.opts.Config.Identity().Name, UserID: f.opts.IdentityUserID, Subscription: f.opts.IdentityUserID, Spaces: []string{space}}); err != nil {
			t.Fatal(err)
		}
	}
	return first, second
}

func tags(users ...string) (out []*api.Annotation) {
	for _, user := range users {
		out = append(out, &api.Annotation{Type: "USER_MENTION", UserMention: &api.UserMentionMetadata{User: &api.User{Name: user}}})
	}
	return out
}

func told(f *fixture) (texts []string) {
	for _, w := range f.gc.Inbound() {
		_, body, _ := strings.Cut(w.Text, "\n")
		texts = append(texts, w.Conversation.AccountID+": "+body)
	}
	return texts
}

func check(t *testing.T, first, second *fixture, want ...string) {
	t.Helper()
	got := strings.Join(append(told(first), told(second)...), " | ")
	if got != strings.Join(want, " | ") {
		t.Fatalf("the city was told %q, want %q", got, strings.Join(want, " | "))
	}
}

func TestMessageInARoomOfBothAccountsIsToldOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tagged []string
		order  string // who gets Google's event first
		want   string
	}{
		{"no tag, the first account is first", nil, "12", "example: hello"},
		{"no tag, the second account is first", nil, "21", "example: hello"},
		{"the second is tagged and comes last", []string{otherIdentity}, "12", "second: hello"},
		{"the first is tagged and comes last", []string{identity}, "21", "example: hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, second := pair(t)
			m := message()
			m.Annotations = tags(tc.tagged...)
			done := make(chan struct{})
			a, b := first, second
			if tc.order == "21" {
				a, b = second, first
			}
			go func() { defer close(done); handle(t, a, event("a", "message.created", m)) }()
			time.Sleep(200 * time.Millisecond) // the one it is not meant for waits
			handle(t, b, event("b", "message.created", m))
			<-done
			check(t, first, second, tc.want)
			for _, f := range []*fixture{first, second} {
				if c := f.l.Changes[m.Name]; c == nil || c.Status != "committed" {
					t.Fatalf("not settled in both ledgers: %+v", c)
				}
			}
			// The edit and the deletion go the way of the message.
			edit := *m
			edit.Text, edit.LastUpdateTime = "hello again", "2026-10-22T10:05:00Z"
			for _, f := range []*fixture{second, first} {
				handle(t, f, event("edit", "message.updated", &edit))
			}
			gone := *m
			gone.LastUpdateTime = "2026-10-22T10:06:00Z"
			for _, f := range []*fixture{first, second} {
				handle(t, f, event("gone", "message.deleted", &gone))
			}
			who, _, _ := strings.Cut(tc.want, ":")
			check(t, first, second, tc.want, who+": edited: hello again", who+": deleted")
		})
	}
}

func TestWhatOneAccountWritesIsNotToldByTheOther(t *testing.T) {
	first, second := pair(t)
	m := message()
	m.Sender = &api.User{Name: otherIdentity, DisplayName: "Second", Type: "HUMAN"}
	m.Annotations = tags(identity) // not even with a tag of the first
	for _, f := range []*fixture{first, second} {
		handle(t, f, event("own", "message.created", m))
	}
	check(t, first, second)
	if c := first.l.Changes[m.Name]; c.Reason != "local" || c.Cause != causeOtherAccount {
		t.Fatalf("recorded as %+v", c)
	}
	// The post itself is held for the account that wrote it.
	if first.opts.Accounts.Peers()[0].Name != "second" {
		t.Fatal("wrong fixture")
	}
	for _, f := range []*fixture{first, second} {
		told, err := f.opts.Accounts.Tell(t.Context(), accounts.Message{Name: m.Name}, f.opts.IdentityUserID, f.opts.Accounts.Peers())
		if err != nil || told != (f == second) {
			t.Fatalf("held for the wrong account: %v %v", told, err)
		}
	}
	// Nor its reaction on a message of the first.
	mine := message()
	mine.Name, mine.Sender = space+"/messages/mine", &api.User{Name: identity}
	handle(t, first, event("mine", "message.created", mine))
	r := &api.Reaction{Name: mine.Name + "/reactions/r", User: &api.User{Name: otherIdentity, Type: "HUMAN"}, Emoji: &api.Emoji{Unicode: "👍"}}
	ev := event("reaction", "reaction.created", nil)
	ev.Changes[0].Reaction = r
	handle(t, first, ev)
	check(t, first, second)
	// A person's answer in the second's thread goes to the second.
	answer := message()
	answer.Name, answer.Text, answer.CreateTime = space+"/messages/answer", "thanks", "2026-10-22T10:01:00Z"
	done := make(chan struct{})
	go func() { defer close(done); handle(t, first, event("answer", "message.created", answer)) }()
	time.Sleep(200 * time.Millisecond)
	handle(t, second, event("answer", "message.created", answer))
	<-done
	check(t, first, second, "second: thanks")
}

// A post older than the ledger, or than the second account.
func TestAReactionOnAnOldPostIsAnsweredByItsAuthor(t *testing.T) {
	first, second := pair(t)
	old := message()
	old.Name, old.Sender = space+"/messages/old", &api.User{Name: identity}
	first.google.Configure(func(g *fakegoogle.Server) { g.Messages[old.Name] = old })
	ev := event("reaction", "reaction.created", nil)
	ev.Changes[0].Reaction = &api.Reaction{Name: old.Name + "/reactions/r", User: &api.User{Name: "users/456", Type: "HUMAN"}, Emoji: &api.Emoji{Unicode: "👍"}}
	handle(t, first, ev)
	if len(told(first)) != 1 {
		t.Fatalf("told %v", told(first))
	}
	mine, err := second.opts.Accounts.Tell(t.Context(), accounts.Message{Name: old.Name, Tagged: []string{otherIdentity}}, otherIdentity, second.opts.Accounts.Peers())
	if err != nil || mine {
		t.Fatalf("the post is not held for its author: %v %v", mine, err)
	}
}

func TestOnlyTheAccountThatTellsAMessageReactsToIt(t *testing.T) {
	for name, known := range map[string]bool{"a new room": false, "a known room": true} {
		t.Run(name, func(t *testing.T) { onlyTheTellerReacts(t, known, "second", otherIdentity) })
		t.Run(name+", both tagged", func(t *testing.T) { onlyTheTellerReacts(t, known, "example", identity, otherIdentity) })
	}
}

func onlyTheTellerReacts(t *testing.T, known bool, teller string, tagged ...string) {
	t.Helper()
	first, second := pair(t)
	reactions := make(chan string, 8)
	for _, f := range []*fixture{first, second} {
		choice, err := ack.New(ack.Options{Mode: "eyes", Catalog: ack.Catalog})
		if err != nil {
			t.Fatal(err)
		}
		name := f.opts.Config.Identity().Name
		f.opts.Ack = &ack.Service{Choice: choice, Dir: t.TempDir(), Send: func(_ context.Context, in ack.Input, _ ack.Row) error {
			reactions <- name + " " + in.Message
			return nil
		}}
		if f.p, err = New(f.opts); err != nil {
			t.Fatal(err)
		}
	}
	if known { // a room with history reacts on a road of its own
		for _, f := range []*fixture{first, second} {
			f.l.Spaces[space] = &ledger.SpaceState{Kind: "room", Wake: "all", JoinedAt: time.Now().Add(-time.Hour)}
		}
	}
	m := message()
	m.CreateTime = time.Now().UTC().Format(time.RFC3339Nano)
	m.Annotations = tags(tagged...)
	done := make(chan struct{})
	go func() { defer close(done); handle(t, first, event("a", "message.created", m)) }()
	time.Sleep(200 * time.Millisecond)
	handle(t, second, event("b", "message.created", m))
	<-done
	// The reaction has goroutines of its own: wait for one, then see that no
	// second one follows.
	select {
	case got := <-reactions:
		if got != teller+" "+messageName {
			t.Fatalf("%s reacted, and %s tells the message", got, teller)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nobody reacted")
	}
	select {
	case got := <-reactions:
		t.Fatalf("%s reacted too", got)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestARoomOnMentionsLeavesTheMessageToTheOther(t *testing.T) {
	first, second := pair(t)
	first.opts.Config.Settings.Spaces = []config.Space{{ID: space, Wake: config.WakeMentions}}
	handle(t, first, event("a", "message.created", message()))
	handle(t, second, event("b", "message.created", message()))
	check(t, first, second, "second: hello")
	if c := first.l.Changes[messageName]; c.Reason != "wake_policy" {
		t.Fatalf("recorded as %+v", c)
	}
}

// hearing is pair with a second account that says what it was last ready for.
func hearing(t *testing.T, heard time.Time) (first, second *fixture) {
	t.Helper()
	first, second = pair(t)
	hears(t, second, heard)
	return first, second
}

func hears(t *testing.T, f *fixture, heard time.Time) {
	t.Helper()
	if err := f.opts.Accounts.Announce(accounts.Account{Name: f.opts.Config.Identity().Name, UserID: f.opts.IdentityUserID, Subscription: f.opts.IdentityUserID, Spaces: []string{space}, Heard: heard}); err != nil {
		t.Fatal(err)
	}
}

// lines are one that tags the other account and one that tags nobody.
func lines() (theirs, open *api.Message) {
	theirs, open = message(), message()
	theirs.Annotations = tags(otherIdentity)
	open.Name, open.Text = space+"/messages/open", "and this"
	return theirs, open
}

func onDisk(t *testing.T, f *fixture) *ledger.Ledger {
	t.Helper()
	l, err := ledger.Load(f.opts.LedgerPath, true)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Live, in one event of Google's with several, and in catch-up.
func TestALineForTheOtherAccountHoldsUpNoOther(t *testing.T) {
	for _, way := range []string{"one after the other", "in one event", "catch-up", "catch-up, one by one"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			first, second := hearing(t, time.Now())
			theirs, open := lines()
			changes := append(event("", "message.created", theirs).Changes, event("", "message.created", open).Changes...)
			began := time.Now()
			switch way {
			case "one after the other":
				handle(t, first, event("a", "message.created", theirs))
				handle(t, first, event("b", "message.created", open))
			case "in one event":
				handle(t, first, &puller.Event{PubSubID: "ab", Changes: changes})
			case "catch-up":
				if out, err := first.p.HandleChanges(t.Context(), changes); err != nil || out != puller.Ack {
					t.Fatalf("the pass ends at the other account's line: %v %v", out, err)
				}
			default:
				for _, c := range changes {
					if out, err := first.p.HandleChange(t.Context(), c); err != nil || out != puller.Ack {
						t.Fatalf("the pass ends at the other account's line: %v %v", out, err)
					}
				}
			}
			if took := time.Since(began); took > 2500*time.Millisecond {
				t.Errorf("it waited for the other account: %s", took)
			}
			if got := told(first); len(got) != 1 || !strings.HasSuffix(got[0], "and this") {
				t.Fatalf("the first account told %q", got)
			}
			handle(t, second, event("c", "message.created", theirs))
			if got := told(second); len(got) != 1 || got[0] != "second: hello" {
				t.Fatalf("the second account told %q", got)
			}
		})
	}
}

// The first account told the message before there was a second one.
func TestWhatThisAccountToldIsNotLeftToTheOther(t *testing.T) {
	first, second := pair(t)
	theirs, _ := lines()
	handle(t, first, event("a", "message.created", theirs))
	told, err := filepath.Glob(filepath.Join(first.opts.Config.City, ".gc/gchat-accounts/told/*/*"))
	if err != nil || len(told) != 1 {
		t.Fatalf("%v %v", told, err)
	}
	if err := os.Remove(told[0]); err != nil {
		t.Fatal(err)
	}
	hears(t, second, time.Now())
	gone := *theirs
	gone.LastUpdateTime = "2026-10-22T10:06:00Z"
	handle(t, first, event("gone", "message.deleted", &gone))
	check(t, first, second, "example: hello", "example: deleted")
}

func TestTheNoteOfALeftLineIsOnDiskBeforeGoogleHearsOfIt(t *testing.T) {
	first, second := hearing(t, time.Now())
	theirs, _ := lines()
	broken := true
	first.opts.Save = func(l *ledger.Ledger) error {
		for _, c := range l.Changes {
			if broken && c.LeftTo != "" {
				return errors.New("no space left on device")
			}
		}
		return l.Save(first.opts.LedgerPath)
	}
	var err error
	if first.p, err = New(first.opts); err != nil {
		t.Fatal(err)
	}
	ev := event("a", "message.created", theirs)
	if out, err := first.p.Handle(t.Context(), ev); out != puller.Nack || err == nil {
		t.Fatalf("Google was told that it is taken care of, and nothing is written: %v %v", out, err)
	}
	if c := first.l.Changes[theirs.Name]; c != nil {
		t.Fatalf("settled: %+v", c)
	}
	broken = false
	handle(t, first, ev)
	if c := onDisk(t, first).Changes[theirs.Name]; c == nil || c.LeftTo != "gchat-2" || c.Status != "committed" || c.Cause != causeOtherAccount {
		t.Fatalf("on disk: %+v", c)
	}
	check(t, first, second)
	if err := first.p.SettleLeft(t.Context()); err != nil || onDisk(t, first).Changes[theirs.Name].LeftTo == "" {
		t.Fatalf("the note went while the other account still hears: %v", err)
	}
	handle(t, second, event("b", "message.created", theirs))
	if err := first.p.SettleLeft(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := onDisk(t, first).Changes[theirs.Name]; c.LeftTo != "" || c.Cause != causeOtherAccount {
		t.Fatalf("told, and the note stays: %+v", c)
	}
	check(t, first, second, "second: hello")
}

// Both services were stopped after the line was left. It is told as it stands
// at Google now, once.
func TestALeftLineOutlivesARestart(t *testing.T) {
	for _, way := range []string{"live", "catch-up"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			first, second := hearing(t, time.Now())
			theirs, _ := lines()
			if way == "live" {
				handle(t, first, event("a", "message.created", theirs))
			} else if _, err := first.p.HandleChanges(t.Context(), event("", "message.created", theirs).Changes); err != nil {
				t.Fatal(err)
			}
			edited := *theirs
			edited.Text, edited.LastUpdateTime = "hello again", "2026-10-22T10:05:00Z"
			first.google.Configure(func(g *fakegoogle.Server) { g.Messages[theirs.Name] = &edited })
			handle(t, first, event("edit", "message.updated", &edited)) // it was left too
			check(t, first, second)

			first.l = onDisk(t, first)
			first.opts.Ledger = first.l
			var err error
			if first.p, err = New(first.opts); err != nil {
				t.Fatal(err)
			}
			hears(t, second, time.Now().Add(-time.Hour))
			for range 2 {
				if err := first.p.SettleLeft(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			want := "example: hello again"
			if way == "catch-up" {
				if got := first.gc.Inbound(); len(got) != 1 || !strings.HasPrefix(got[0].Text, "[catch-up]\n") {
					t.Fatalf("told as %+v", got)
				}
				want = "example: " + strings.SplitN(framed("hello again"), "\n", 2)[0] + "\nhello again"
			}
			check(t, first, second, want)
			for id, c := range onDisk(t, first).Changes {
				if c.LeftTo != "" {
					t.Fatalf("the note of %s stays", id)
				}
			}
			handle(t, second, event("late", "message.created", theirs)) // the other one is back
			check(t, first, second, want)
		})
	}
}

func TestALeftLineThatGoogleDoesNotGive(t *testing.T) {
	first, second := hearing(t, time.Now())
	theirs, _ := lines()
	var log bytes.Buffer
	now := time.Now()
	first.opts.Logger, first.opts.Now = slog.New(slog.NewTextHandler(&log, nil)), func() time.Time { return now }
	var err error
	if first.p, err = New(first.opts); err != nil {
		t.Fatal(err)
	}
	handle(t, first, event("a", "message.created", theirs))
	hears(t, second, time.Now().Add(-time.Hour))
	var asked atomic.Int64
	var answer atomic.Int64
	answer.Store(http.StatusServiceUnavailable)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(answer.Load()))
		_, _ = w.Write([]byte(`{"error":{"status":"` + map[int64]string{503: "UNAVAILABLE", 404: "NOT_FOUND"}[answer.Load()] + `"}}`))
	}))
	t.Cleanup(google.Close)
	endpoints := first.opts.Config.Endpoints
	endpoints.ChatAPIBase = google.URL
	if first.p.opts.Chat, err = chat.New(t.Context(), http.DefaultClient, endpoints); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		later time.Duration
		asks  bool
	}{{0, true}, {9 * time.Second, false}, {2 * time.Second, true}, {19 * time.Second, false}, {2 * time.Second, true}} {
		now = now.Add(step.later)
		before := asked.Load()
		err := first.p.SettleLeft(t.Context())
		if asks := asked.Load() != before; asks != step.asks || asks != (err != nil) || first.l.Changes[theirs.Name].LeftTo == "" {
			t.Fatalf("look %d: Google was asked: %v (%v), want %v; the note: %q", i, asks, err, step.asks, first.l.Changes[theirs.Name].LeftTo)
		}
	}
	answer.Store(http.StatusNotFound)
	now = now.Add(time.Hour)
	for range 2 {
		if err := first.p.SettleLeft(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if c := onDisk(t, first).Changes[theirs.Name]; c.LeftTo != "" || strings.Count(log.String(), "gone at Google") != 1 {
		t.Fatalf("the note: %q, the log:\n%s", c.LeftTo, log.String())
	}
	check(t, first, second)
}

// The other account wakes in the second in which its line is told here.
func TestALeftLineIsToldOnceWhenBothTakeIt(t *testing.T) {
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			first, second := hearing(t, time.Now())
			theirs, _ := lines()
			handle(t, first, event("a", "message.created", theirs))
			first.google.Configure(func(g *fakegoogle.Server) { g.Messages[theirs.Name] = theirs })
			hears(t, second, time.Now().Add(-time.Hour))
			var both sync.WaitGroup
			both.Go(func() {
				if err := first.p.SettleLeft(t.Context()); err != nil {
					t.Error(err)
				}
			})
			both.Go(func() {
				if out, err := second.p.Handle(t.Context(), event("b", "message.created", theirs)); err != nil || out != puller.Ack {
					t.Errorf("%v %v", out, err)
				}
			})
			both.Wait()
			if got := append(told(first), told(second)...); len(got) != 1 {
				t.Fatalf("told %q", got)
			}
			if c := onDisk(t, first).Changes[theirs.Name]; c.LeftTo != "" {
				t.Fatal("the note stays")
			}
		})
	}
}

func TestATaggedAccountThatIsDownCostsNoMessage(t *testing.T) {
	first, second := pair(t)
	m := message()
	m.Annotations = tags(otherIdentity)
	handle(t, first, event("a", "message.created", m))
	check(t, first, second, "example: hello")
	handle(t, second, event("late", "message.created", m)) // it is back, and Google repeats the event
	check(t, first, second, "example: hello")
}

// Meant for nobody, or for both, and the first account is down.
func TestAMessageForNeitherOrBothIsToldOnceWhileTheFirstIsDown(t *testing.T) {
	for name, tagged := range map[string][]string{"no tag": nil, "both tagged": {identity, otherIdentity}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, second := pair(t)
			m := message()
			m.Annotations = tags(tagged...)
			handle(t, second, event("a", "message.created", m))
			check(t, first, second, "second: hello")
			// The first comes back: Google repeats the event, and its catch-up reads the room.
			handle(t, first, event("late", "message.created", m))
			if _, err := first.p.HandleChanges(t.Context(), event("", "message.created", m).Changes); err != nil {
				t.Fatal(err)
			}
			check(t, first, second, "second: hello")
		})
	}
}

func TestOneAccountTellsAsBeforeAndWritesNothing(t *testing.T) {
	plain, booked := setup(t), setup(t)
	city := t.TempDir()
	booked.opts.Accounts = accounts.Open(city, "gchat", nil)
	var err error
	if booked.p, err = New(booked.opts); err != nil {
		t.Fatal(err)
	}
	var turns [2][]wire.InboundMessage
	for i, f := range []*fixture{plain, booked} {
		own := message()
		own.Name, own.Sender = space+"/messages/own", &api.User{Name: identity}
		handle(t, f, event("own", "message.created", own))
		theirs := message()
		theirs.Annotations = tags(otherIdentity)
		handle(t, f, event("a", "message.created", theirs))
		before, err := os.ReadFile(f.opts.LedgerPath)
		if err != nil || bytes.Contains(before, []byte("left_to")) {
			t.Fatalf("a note in a city with one account: %v", err)
		}
		if err := f.p.SettleLeft(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after, _ := os.ReadFile(f.opts.LedgerPath); !bytes.Equal(before, after) {
			t.Fatal("the look wrote something")
		}
		turns[i] = f.gc.Inbound()
		for j := range turns[i] {
			turns[i][j].ReceivedAt = time.Time{}
		}
	}
	if len(turns[0]) != 1 || len(turns[1]) != 1 || turns[0][0].Text != turns[1][0].Text || turns[0][0].Conversation != turns[1][0].Conversation {
		t.Fatalf("turns differ:\n%+v\n%+v", turns[0], turns[1])
	}
	if left, _ := os.ReadDir(filepath.Join(city, ".gc")); len(left) != 0 {
		t.Fatalf("a city with one account got %v", left)
	}
}

// queuedPair is pair with one gc, one agent's session and one clock for both.
func queuedPair(t *testing.T) (first, second *retryFixture) {
	t.Helper()
	one, two := pair(t)
	two.gc, two.opts.GC = one.gc, one.opts.GC
	clock := &retryClock{now: retryStart}
	one.gc.Configure(func(s *fakegc.Server) {
		s.Now = clock.Now
		s.SessionLogs = map[string][]json.RawMessage{seatSession: {}}
		s.Seats = map[string]string{space: seatName}
	})
	join := func(f *fixture) *retryFixture {
		rf := &retryFixture{fixture: f, clock: clock, raises: &raiseLog{}}
		rf.opts.Now, rf.opts.RetryDelay, rf.opts.Raise = clock.Now, time.Second, rf.raises.raise
		rf.rebuild(t)
		return rf
	}
	return join(one), join(two)
}

// A message gc queued stays with the account that told of it: only that one
// looks for it, posts the second copy when it is lost, and mails about it.
func TestAQueuedMessageStaysWithTheAccountThatToldIt(t *testing.T) {
	for _, tc := range []struct {
		name, tagged, account string
		shown                 bool
	}{
		{"the first's, and the session shows it", identity, "example", true},
		{"the second's, and the session shows it", otherIdentity, "second", true},
		{"the first's, and it is lost", identity, "example", false},
		{"the second's, and it is lost", otherIdentity, "second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, other := queuedPair(t)
			if tc.account == "second" {
				teller, other = other, teller
			}
			m := message()
			m.Annotations = tags(tc.tagged)
			teller.script(wire.Delivery{Status: "pending"})
			handle(t, teller.fixture, event("a", "message.created", m))
			handle(t, other.fixture, event("b", "message.created", m))
			teller.conclude(t, m.Name, queuedFor(seatSession))
			if c := teller.change(t, m.Name); !IsQueued(&c) {
				t.Fatalf("not held: %s %q", c.Status, c.Reason)
			}
			for minute := range 70 {
				if tc.shown && minute == 5 {
					teller.log(teller.entry(t, userTurn(reminder(m.Name))))
				}
				teller.log(teller.entry(t, working()))
				teller.clock.Add(time.Minute)
				other.poll(t)
				teller.poll(t)
			}
			posts := teller.gc.Inbound()
			if want := map[bool]int{true: 1, false: 2}[tc.shown]; len(posts) != want {
				t.Fatalf("%d posts of one message, want %d", len(posts), want)
			}
			for i, post := range posts {
				if post.Conversation.AccountID != tc.account || strings.HasPrefix(post.Text, "[possible repeat]") != (i == 1) {
					t.Errorf("post %d by %s: %q", i, post.Conversation.AccountID, post.Text)
				}
			}
			if c := teller.change(t, m.Name); c.Status != "committed" || c.Reason != "delivered" {
				t.Errorf("the teller ended with %s %q", c.Status, c.Reason)
			}
			if c := other.change(t, m.Name); c.Status != "committed" || c.Cause != causeOtherAccount {
				t.Errorf("the other account holds %s %q %q", c.Status, c.Reason, c.Cause)
			}
			if mails := teller.raises.list(); len(mails) != 1 || mails[0].To != seatName {
				t.Errorf("the teller's mails: %+v", mails)
			}
			if mails := other.raises.list(); len(mails) != 0 {
				t.Errorf("the other account mailed too: %+v", mails)
			}
		})
	}
}

// So does a message whose POST gc did not answer: the account that told of it
// looks for it in the agent's log and posts the marked copy, and the other one
// does not take it for a message nobody told.
func TestAMessageInDoubtStaysWithTheAccountThatToldIt(t *testing.T) {
	for _, tc := range []struct {
		name, tagged, account string
		shown                 bool
	}{
		{"the first's, and the log shows it", identity, "example", true},
		{"the second's, and the log shows it", otherIdentity, "second", true},
		{"the first's, and it is lost", identity, "example", false},
		{"the second's, and it is lost", otherIdentity, "second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, other := queuedPair(t)
			if tc.account == "second" {
				teller, other = other, teller
			}
			teller.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatName] = []json.RawMessage{} })
			postSteps(teller, notTaken)
			m := message()
			m.Annotations = tags(tc.tagged)
			handle(t, teller.fixture, event("a", "message.created", m))
			handle(t, other.fixture, event("b", "message.created", m))
			if c := teller.change(t, m.Name); !IsUnanswered(&c) {
				t.Fatalf("not in doubt: %s %q", c.Status, c.Reason)
			}
			if tc.shown {
				teller.seatIsGiven(t, m.Name)
			}
			for range 24 {
				teller.clock.Add(5 * time.Second)
				other.poll(t)
				teller.poll(t)
			}
			posts := teller.posts(m.Name)
			if want := map[bool]int{true: 1, false: 2}[tc.shown]; len(posts) != want {
				t.Fatalf("%d posts of one message, want %d", len(posts), want)
			}
			for i, post := range posts {
				if post.Conversation.AccountID != tc.account || marked(post) != (i == 1) {
					t.Errorf("post %d by %s: %q", i, post.Conversation.AccountID, post.Text)
				}
			}
			teller.wantDelivered(t, m.Name, len(posts))
			if c := other.change(t, m.Name); c.Status != "committed" || c.Cause != causeOtherAccount {
				t.Errorf("the other account holds %s %q %q", c.Status, c.Reason, c.Cause)
			}
		})
	}
}

// Google leaves the person out when a reaction is taken away.
func TestAReactionTheOtherAccountTakesBackIsNotTold(t *testing.T) {
	first, second := pair(t)
	mine := message()
	mine.Name, mine.Sender = space+"/messages/mine", &api.User{Name: identity}
	handle(t, first, event("mine", "message.created", mine))
	react := func(kind, id string, user *api.User) {
		ev := event(kind+id, "reaction."+kind, nil)
		ev.Changes[0].Reaction = &api.Reaction{Name: mine.Name + "/reactions/" + id, User: user, Emoji: &api.Emoji{Unicode: "👍"}}
		handle(t, first, ev)
	}
	react("created", "ours", &api.User{Name: otherIdentity, Type: "HUMAN"})
	react("deleted", "ours", nil)
	check(t, first, second)
	// A person's still is.
	react("created", "theirs", &api.User{Name: "users/456", Type: "HUMAN"})
	react("deleted", "theirs", nil)
	if got := told(first); len(got) != 2 || !strings.Contains(got[1], "reaction deleted") {
		t.Fatalf("a person's reaction: %q", got)
	}
}

// While the second service is stopped the first one tells nothing that is the
// second's: not a message it told, not an edit of one, not what its user writes.
func TestWhileTheSecondIsStoppedNothingOfItIsTold(t *testing.T) {
	first, second := pair(t)
	m := message()
	m.Annotations = tags(otherIdentity)
	handle(t, second, event("m", "message.created", m))
	mine := message()
	mine.Name, mine.Sender = space+"/messages/mine", &api.User{Name: identity}
	handle(t, first, event("mine", "message.created", mine))
	second.opts.Accounts.Stopped()

	edit := *m
	edit.Text, edit.LastUpdateTime = "hello again", "2026-10-22T10:05:00Z"
	theirs := message()
	theirs.Name, theirs.Sender = space+"/messages/theirs", &api.User{Name: otherIdentity, Type: "HUMAN"}
	reacted := func(kind string, user *api.User) *puller.Event {
		ev := event(kind, "reaction."+kind, nil)
		ev.Changes[0].Reaction = &api.Reaction{Name: mine.Name + "/reactions/r", User: user, Emoji: &api.Emoji{Unicode: "👍"}}
		return ev
	}
	for _, ev := range []*puller.Event{
		event("late", "message.created", m), event("edit", "message.updated", &edit), event("theirs", "message.created", theirs),
		reacted("created", &api.User{Name: otherIdentity, Type: "HUMAN"}), reacted("deleted", nil),
	} {
		handle(t, first, ev)
	}
	check(t, first, second, "second: hello")
	if err := second.opts.Accounts.Announce(accounts.Account{Name: "second", UserID: otherIdentity, Subscription: otherIdentity, Spaces: []string{space}}); err != nil {
		t.Fatal(err)
	}
	handle(t, second, event("edit", "message.updated", &edit))
	check(t, first, second, "second: hello", "second: edited: hello again")
}

// Google's event of an own post can be late: then only the send knows its time.
func TestAnOwnPostWithoutItsEventIsKept(t *testing.T) {
	l := ledger.New()
	now := time.Now()
	for name, at := range map[string]time.Time{space + "/messages/now": now, space + "/messages/old": now.Add(-48 * time.Hour)} {
		l.Messages[name] = &ledger.MessageState{Mine: true, SendKey: name}
		l.Sends[name] = &ledger.SendState{Key: name, Parts: []ledger.SendPart{{MessageName: name, SentAt: at}}}
	}
	if got := Kept(l, now.Add(-24*time.Hour)); !slices.Equal(got, []string{space + "/messages/now"}) {
		t.Fatalf("kept %v", got)
	}
}
