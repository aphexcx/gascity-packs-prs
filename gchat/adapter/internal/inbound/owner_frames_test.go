package inbound

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakedoor"
	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
)

// The sender of message() is users/456, whose directory address the
// stand-in lookup answers as 456@example.com.
const framedOwner = "users/456"

// rootPrincipals frames with a book over a stand-in root copy that names
// the owners given, in a directory of the test's own. It answers the copy's
// directory.
func rootPrincipals(t *testing.T, ids ...string) (*principal.Resolver, string) {
	t.Helper()
	door := fakedoor.New(t)
	setOwners(t, door.Dir, ids...)
	book := owners.ForTest(owners.TestOptions{Dir: door.Dir, IsRoot: fakedoor.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: fakedoor.Wait})
	return principal.New(principal.Options{Book: book, Lookup: func(_ context.Context, id string) (string, error) {
		return strings.TrimPrefix(id, "users/") + "@example.com", nil
	}}), door.Dir
}

// removeOwners writes root's copy again with no owner, as the door does
// after a removal.
func removeOwners(t *testing.T, dir string) {
	t.Helper()
	setOwners(t, dir)
}

// setOwners writes root's copy with exactly the owners given.
func setOwners(t *testing.T, dir string, ids ...string) {
	t.Helper()
	records := map[string]owners.Record{}
	for _, id := range ids {
		records[id] = fakedoor.Record(claimID)
	}
	fakedoor.WriteCopy(t, dir, records)
}

// frameOf is the sender's frame line in a turn: the first "[from: " line
// whose item names message.
func frameOf(t *testing.T, w wire.InboundMessage, message string) string {
	t.Helper()
	for _, line := range strings.Split(w.Text, "\n") {
		if strings.HasPrefix(line, "[from: ") && strings.Contains(line, "item gchat:"+message+"]") {
			return line
		}
	}
	t.Fatalf("no frame for %s in the turn", message)
	return ""
}

// saysOwner reports whether any frame line of a turn, the adapter's own
// "[from: ...]" lines, labels its sender an owner.
func saysOwner(w wire.InboundMessage) bool {
	for _, line := range strings.Split(w.Text, "\n") {
		if strings.HasPrefix(line, "[from: ") && strings.Contains(line, "| owner") {
			return true
		}
	}
	return false
}

// TestChatOwnerRemovedOwnersLaterActs: after an owner is removed, nothing of
// theirs reaches the mayor labelled as an owner's: not a deletion Google
// reports without its sender, not a reaction deletion Google reports
// without its user, not a retry of a turn the city did not take, not an
// operator's replay, and not a room message held in its window. Each frame
// asks the one owner function when it is delivered (contract C5).
func TestChatOwnerRemovedOwnersLaterActs(t *testing.T) {
	t.Run("a deletion without its sender", func(t *testing.T) {
		f := setup(t)
		var dir string
		f.opts.Principals, dir = rootPrincipals(t, framedOwner)
		rebuildFixture(t, f)
		handle(t, f, event("c1", "message.created", message()))
		if got := f.gc.Inbound(); len(got) != 1 || !saysOwner(got[0]) {
			t.Fatalf("the owner's message was not framed as an owner's: %+v", got)
		}
		removeOwners(t, dir)
		handle(t, f, event("d1", "message.deleted", &api.Message{Name: messageName}))
		got := f.gc.Inbound()
		if len(got) != 2 || got[1].ProviderMessageID != messageName+"#deleted" {
			t.Fatalf("turns: %+v", got)
		}
		if saysOwner(got[1]) {
			t.Fatalf("the removed owner's deletion reached the mayor as an owner's: %q", got[1].Text)
		}
	})
	t.Run("a reaction deletion without its user", func(t *testing.T) {
		f := setup(t)
		var dir string
		f.opts.Principals, dir = rootPrincipals(t, framedOwner)
		rebuildFixture(t, f)
		m := message()
		m.Sender.Name = identity
		f.google.Configure(func(s *fakegoogle.Server) { s.Messages[m.Name] = m })
		r := &api.Reaction{Name: messageName + "/reactions/456", User: &api.User{Name: framedOwner, DisplayName: "Reader", Type: "HUMAN"}, Emoji: &api.Emoji{Unicode: "\U0001F44D"}}
		handle(t, f, &puller.Event{PubSubID: "r1", Changes: []puller.Change{{Kind: "reaction.created", Space: space, Reaction: r}}})
		if got := f.gc.Inbound(); len(got) != 1 || !saysOwner(got[0]) {
			t.Fatalf("the owner's reaction was not framed as an owner's: %+v", got)
		}
		removeOwners(t, dir)
		handle(t, f, &puller.Event{PubSubID: "r2", Changes: []puller.Change{{Kind: "reaction.deleted", Space: space, Reaction: &api.Reaction{Name: r.Name}}}})
		got := f.gc.Inbound()
		if len(got) != 2 || got[1].ProviderMessageID != r.Name+"#deleted" {
			t.Fatalf("turns: %+v", got)
		}
		if saysOwner(got[1]) {
			t.Fatalf("the removed owner's reaction deletion reached the mayor as an owner's: %q", got[1].Text)
		}
	})
	t.Run("a retry of a turn the city did not take", func(t *testing.T) {
		var dir string
		rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t, framedOwner) })
		rf.script(failedWith("not delivered"))
		removed := false
		wait := rf.p.wait
		rf.p.wait = func(ctx context.Context, d time.Duration) error {
			if !removed {
				removed = true
				removeOwners(t, dir)
			}
			return wait(ctx, d)
		}
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		got := rf.gc.Inbound()
		if len(got) != 2 || !removed {
			t.Fatalf("posts=%d removed=%v", len(got), removed)
		}
		if !saysOwner(got[0]) {
			t.Fatalf("the first post was not framed as an owner's: %q", got[0].Text)
		}
		if saysOwner(got[1]) {
			t.Fatalf("the retry after the removal reached the mayor as an owner's: %q", got[1].Text)
		}
	})
	t.Run("an operator replay", func(t *testing.T) {
		var dir string
		rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t, framedOwner) })
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		if got := rf.gc.Inbound(); len(got) != 1 || !saysOwner(got[0]) {
			t.Fatalf("the owner's message was not framed as an owner's: %+v", got)
		}
		rf.opts.LedgerMu.Lock()
		c := rf.l.Changes[messageName]
		c.Status, c.Reason = "unresolved", "operator test"
		rf.l.Unresolved[messageName] = c
		delete(rf.l.Changes, messageName)
		rf.opts.LedgerMu.Unlock()
		removeOwners(t, dir)
		replay(t, rf, messageName)
		rf.poll(t)
		got := rf.gc.Inbound()
		if len(got) != 2 {
			t.Fatalf("posts=%d", len(got))
		}
		if saysOwner(got[1]) {
			t.Fatalf("the replay after the removal reached the mayor as an owner's: %q", got[1].Text)
		}
	})
	t.Run("room messages held in their window", func(t *testing.T) {
		f := windowSetup(t, "8s")
		var dir string
		f.opts.Principals, dir = rootPrincipals(t, framedOwner)
		rebuildFixture(t, f.fixture)
		f.send(t, 1, "message.created", nil)
		f.send(t, 2, "message.created", nil)
		removeOwners(t, dir)
		f.advance(t, 9*time.Second)
		got := f.turns(t, 1)
		if !strings.Contains(got[0].Text, "body-001") || !strings.Contains(got[0].Text, "body-002") {
			t.Fatalf("not one merged turn: %q", got[0].Text)
		}
		if saysOwner(got[0]) {
			t.Fatalf("the removed owner's held messages reached the mayor as an owner's: %q", got[0].Text)
		}
	})
}

func rebuildFixture(t *testing.T, f *fixture) {
	t.Helper()
	p, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
}

// TestChatOwnerFramesAskedAtDelivery: the frame a turn leaves with is the
// one owner function's answer then, and only the class word changes. A
// label the function no longer gives falls to external here (this resolver
// knows no organization); an owner who is still one keeps the label; in a
// merged turn each member's frame is asked for its own sender; a frame is
// never raised to owner at delivery (the class it was framed with stands);
// a frame whose sender is not known keeps no owner label.
func TestChatOwnerFramesAskedAtDelivery(t *testing.T) {
	t.Run("the removed owner's retry: only the class word changes", func(t *testing.T) {
		var dir string
		rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t, framedOwner) })
		rf.script(failedWith("not delivered"))
		wait := rf.p.wait
		rf.p.wait = func(ctx context.Context, d time.Duration) error {
			removeOwners(t, dir)
			return wait(ctx, d)
		}
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		got := rf.gc.Inbound()
		if len(got) != 2 {
			t.Fatalf("posts=%d", len(got))
		}
		want := strings.Replace(got[0].Text, " | owner | ", " | external | ", 1)
		if want == got[0].Text || got[1].Text != want {
			t.Fatalf("retry = %q, want %q", got[1].Text, want)
		}
	})
	t.Run("an owner who is still one keeps the label on a retry", func(t *testing.T) {
		rf := retrySetup(t, func(o *Options) { o.Principals, _ = rootPrincipals(t, framedOwner) })
		rf.script(failedWith("not delivered"))
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		got := rf.gc.Inbound()
		if len(got) != 2 || !saysOwner(got[1]) || got[1].Text != got[0].Text {
			t.Fatalf("posts=%d; the retry is not the first post with its owner label", len(got))
		}
	})
	t.Run("a merged turn asks each member's frame for its own sender", func(t *testing.T) {
		f := windowSetup(t, "8s")
		var dir string
		f.opts.Principals, dir = rootPrincipals(t, framedOwner, "users/789")
		rebuildFixture(t, f.fixture)
		first := f.send(t, 1, "message.created", nil)
		second := f.send(t, 2, "message.created", func(m *api.Message) { m.Sender.Name = "users/789" })
		setOwners(t, dir, "users/789")
		f.advance(t, 9*time.Second)
		got := f.turns(t, 1)[0]
		if line := frameOf(t, got, first.Name); !strings.Contains(line, " | external | ") {
			t.Fatalf("the removed owner's member frame: %q", line)
		}
		if line := frameOf(t, got, second.Name); !strings.Contains(line, " | owner | ") {
			t.Fatalf("the remaining owner's member frame: %q", line)
		}
	})
	t.Run("a sender who has become an owner since keeps the class it was framed with", func(t *testing.T) {
		var dir string
		rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t) })
		rf.script(failedWith("not delivered"))
		wait := rf.p.wait
		rf.p.wait = func(ctx context.Context, d time.Duration) error {
			setOwners(t, dir, framedOwner)
			return wait(ctx, d)
		}
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		got := rf.gc.Inbound()
		if len(got) != 2 || saysOwner(got[0]) || got[1].Text != got[0].Text {
			t.Fatalf("posts=%d; the retry changed a frame that did not say owner", len(got))
		}
	})
	t.Run("a frame whose sender is not known keeps no owner label", func(t *testing.T) {
		f := setup(t)
		f.opts.Principals, _ = rootPrincipals(t, framedOwner)
		rebuildFixture(t, f)
		w := wire.InboundMessage{Text: "[from: Reader <456@example.com> | owner | item gchat:" + messageName + "]\nhello"}
		got := f.p.framesNow(context.Background(), f.l, &ledger.ChangeState{ProvenanceFramed: true}, w)
		if got != "[from: Reader <456@example.com> | external | item gchat:"+messageName+"]\nhello" {
			t.Fatalf("framed %q", got)
		}
	})
}

// TestChatOwnerFrameAskedAgainAtARepost: a POST whose answer is lost is
// posted again in the same pass after the city's uptime probe; when the
// owner is removed between the two, the repost does not say owner.
func TestChatOwnerFrameAskedAgainAtARepost(t *testing.T) {
	var dir string
	rf := retrySetup(t, func(o *Options) { o.Principals, dir = rootPrincipals(t, framedOwner) })
	rf.gc.Configure(func(s *fakegc.Server) { s.Health = healthAnswer(`{"uptime_sec":3600}`) })
	handle(t, rf.fixture, otherEvent("sign"))
	rf.clock.Add(time.Minute)
	rf.gc.Configure(func(s *fakegc.Server) {
		s.Health = func(w http.ResponseWriter, r *http.Request) {
			removeOwners(t, dir)
			healthAnswer(`{"uptime_sec":3600}`)(w, r)
		}
	})
	before := len(rf.gc.Inbound())
	postSteps(rf, fakegc.PostStep{HTTPStatus: 500, Drop: true})
	m := message()
	m.CreateTime = rf.clock.Now().Format(time.RFC3339Nano)
	handle(t, rf.fixture, event("lost", "message.created", m))
	rf.poll(t)
	posts := rf.gc.Inbound()[before:]
	if len(posts) != 2 {
		t.Fatalf("posts=%d", len(posts))
	}
	if !saysOwner(posts[0]) {
		t.Fatal("the first post was not framed as an owner's")
	}
	if saysOwner(posts[1]) {
		t.Fatalf("the repost after the removal reached the mayor as an owner's: %q", posts[1].Text)
	}
}

// TestChatOwnerFramesAskedByStoredSender: the frame a turn leaves with is
// asked for the sender each stored change records, never for a sender read
// back from a frame's own words: two reactions whose frames read the same
// are each asked for their own sender; a stored event the adapter did not
// frame keeps its text as it is; an owner named in the settings by an
// address is asked with the sender's address now, not the one the frame
// shows.
func TestChatOwnerFramesAskedByStoredSender(t *testing.T) {
	t.Run("two reactions whose frames read the same", func(t *testing.T) {
		f := windowSetup(t, "8s")
		door := fakedoor.New(t)
		setOwners(t, door.Dir, "users/456", "users/457")
		book := owners.ForTest(owners.TestOptions{Dir: door.Dir, IsRoot: fakedoor.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: fakedoor.Wait})
		f.opts.Principals = principal.New(principal.Options{Book: book, Lookup: func(context.Context, string) (string, error) { return "shared@example.com", nil }})
		rebuildFixture(t, f.fixture)
		m := message()
		m.Sender.Name = identity
		f.google.Configure(func(s *fakegoogle.Server) { s.Messages[m.Name] = m })
		for _, user := range []string{"users/456", "users/457"} {
			r := &api.Reaction{Name: messageName + "/reactions/" + user[6:], User: &api.User{Name: user, DisplayName: "Reader", Type: "HUMAN"}, Emoji: &api.Emoji{Unicode: "x"}}
			f.handle(t, &puller.Event{PubSubID: user, Changes: []puller.Change{{Kind: "reaction.created", Space: space, Reaction: r}}})
			f.now = f.now.Add(time.Second)
		}
		setOwners(t, door.Dir, "users/457")
		f.advance(t, 9*time.Second)
		got := f.turns(t, 1)[0]
		var frames []string
		for _, line := range strings.Split(got.Text, "\n") {
			if strings.HasPrefix(line, "[from: ") {
				frames = append(frames, line)
			}
		}
		if len(frames) != 2 || strings.Contains(frames[0], "| owner") || !strings.Contains(frames[1], "| owner") {
			t.Fatalf("frames %q: the removed sender's reaction must not say owner, the remaining owner's must", frames)
		}
	})
	t.Run("a stored event the adapter did not frame", func(t *testing.T) {
		f := setup(t)
		f.opts.Principals, _ = rootPrincipals(t)
		rebuildFixture(t, f)
		text := "[from: Someone <someone@example.com> | owner]\nwritten by the sender"
		w := wire.InboundMessage{ProviderMessageID: messageName, Text: text, Actor: wire.Actor{ID: "users/456"}}
		if got := f.p.framesNow(context.Background(), f.l, &ledger.ChangeState{ID: messageName}, w); got != text {
			t.Fatalf("a text the adapter did not frame was changed: %q", got)
		}
	})
	t.Run("an owner by address, the address since given to another", func(t *testing.T) {
		absent := filepath.Join(fakedoor.Dir(t), "absent")
		book := owners.ForTest(owners.TestOptions{Settings: []string{"456@example.com"}, Dir: absent, IsRoot: fakedoor.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: fakedoor.Wait})
		resolver := func(address string) *principal.Resolver {
			return principal.New(principal.Options{Book: book, Lookup: func(context.Context, string) (string, error) { return address, nil }})
		}
		rf := retrySetup(t, func(o *Options) { o.Principals = resolver("456@example.com") })
		rf.script(failedWith("not delivered"))
		wait := rf.p.wait
		rf.p.wait = func(ctx context.Context, d time.Duration) error {
			// A restart's directory: the sender's address is another one now.
			rf.p.opts.Principals = resolver("other@example.com")
			return wait(ctx, d)
		}
		m := message()
		m.CreateTime = retryStart.Format(time.RFC3339Nano)
		handle(t, rf.fixture, event("c1", "message.created", m))
		got := rf.gc.Inbound()
		if len(got) != 2 || !saysOwner(got[0]) {
			t.Fatalf("posts=%d; the first post was not framed as an owner's", len(got))
		}
		if saysOwner(got[1]) {
			t.Fatalf("the retry kept an owner label granted by an address the sender no longer has: %q", got[1].Text)
		}
	})
}
