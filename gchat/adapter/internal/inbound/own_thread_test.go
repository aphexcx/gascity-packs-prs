package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	api "google.golang.org/api/chat/v1"
)

// A person's untagged reply in a room thread where the identity has an
// earlier message is delivered in a room set to "mentions" as in a room set
// to "all" (the Slack adapter's own-thread rule).

const (
	ownThread   = space + "/threads/topic" // message()'s thread
	otherThread = space + "/threads/elsewhere"
	mayorPost   = space + "/messages/mayor-post"
)

// wantThreadLine is the last line of a turn that a room set to "mentions"
// delivers only as a person's untagged reply in the identity's thread.
const wantThreadLine = "[reply in your thread]"

// replyAt is message()'s CreateTime.
var replyAt = time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)

// postAsSent records the identity's post as the server's send path writes
// it: Mine, SendKey and Thread on the message, no Revision, and the Chat
// create time on the send's part.
func postAsSent(l *ledger.Ledger, name, thread string, at time.Time) {
	key := "send-key-" + name
	l.Messages[name] = &ledger.MessageState{Mine: true, SendKey: key, Thread: thread}
	l.Sends[key] = &ledger.SendState{Key: key, Space: space, Thread: thread,
		Parts: []ledger.SendPart{{RequestID: "request-example", Text: "a question", MessageName: name, SentAt: at}}}
}

// splitSend records one send whose two parts Chat put in different threads,
// as the server's send path writes it: each part's message has its own
// thread, and the send keeps the thread of its last part.
func splitSend(l *ledger.Ledger, first, second string, firstAt, secondAt time.Time) {
	key := "send-key-split"
	one, two := space+"/messages/part-one", space+"/messages/part-two"
	l.Messages[one] = &ledger.MessageState{Mine: true, SendKey: key, Thread: first}
	l.Messages[two] = &ledger.MessageState{Mine: true, SendKey: key, Thread: second}
	l.Sends[key] = &ledger.SendState{Key: key, Space: space, Thread: second, Parts: []ledger.SendPart{
		{RequestID: "request-example-1", Text: "part one", MessageName: one, SentAt: firstAt},
		{RequestID: "request-example-2", Text: "part two", MessageName: two, SentAt: secondAt}}}
}

// postObserved feeds the identity's post through inbound as its own message.
func postObserved(t *testing.T, f *fixture, name, thread string, at time.Time) {
	t.Helper()
	m := message()
	m.Name, m.Text, m.CreateTime = name, "a question", at.Format(time.RFC3339Nano)
	m.Sender = &api.User{Name: identity, DisplayName: "Example", Type: "HUMAN"}
	m.Thread = &api.Thread{Name: thread}
	handle(t, f, event("own-"+name, "message.created", m))
}

func tagIdentity(m *api.Message) {
	m.Text = "hello @Example"
	m.Annotations = []*api.Annotation{{Type: "USER_MENTION", StartIndex: 6, Length: 8, UserMention: &api.UserMentionMetadata{User: &api.User{Name: identity, DisplayName: "Example"}}}}
}

func TestUntaggedReplyInTheIdentitysThread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wake   config.WakePolicy
		kind   string        // the reply's space type
		post   string        // what the ledger knows of the thread: sent, untimed, untimed_observed, split_first, split_later, observed, person or none
		thread string        // the thread of that post
		offset time.Duration // the post's time minus the reply's
		reply  string        // human, tagged, identity, app, no_thread or empty_thread
		want   int
		reason string
		line   bool // the turn ends with the line that says it came only as such a reply
	}{
		// Acceptance 1 and 2: delivered in both room settings.
		{"mentions_sent_earlier", config.WakeMentions, "SPACE", "sent", ownThread, -time.Minute, "human", 1, "delivered", true},
		{"mentions_observed_earlier", config.WakeMentions, "SPACE", "observed", ownThread, -time.Minute, "human", 1, "delivered", true},
		{"mentions_group_chat", config.WakeMentions, "GROUP_CHAT", "sent", ownThread, -time.Minute, "human", 1, "delivered", true},
		{"all_sent_earlier", config.WakeAll, "SPACE", "sent", ownThread, -time.Minute, "human", 1, "delivered", false},
		// Acceptance 3: a thread the identity never posted in follows the room.
		{"all_other_thread", config.WakeAll, "SPACE", "sent", otherThread, -time.Minute, "human", 1, "delivered", false},
		{"mentions_other_thread", config.WakeMentions, "SPACE", "sent", otherThread, -time.Minute, "human", 0, "wake_policy", false},
		{"mentions_observed_other_thread", config.WakeMentions, "SPACE", "observed", otherThread, -time.Minute, "human", 0, "wake_policy", false},
		{"mentions_person_earlier", config.WakeMentions, "SPACE", "person", ownThread, -time.Minute, "human", 0, "wake_policy", false},
		{"mentions_no_post", config.WakeMentions, "SPACE", "none", "", 0, "human", 0, "wake_policy", false},
		// Acceptance 4: only an earlier post counts.
		{"mentions_sent_later", config.WakeMentions, "SPACE", "sent", ownThread, time.Minute, "human", 0, "wake_policy", false},
		{"mentions_observed_later", config.WakeMentions, "SPACE", "observed", ownThread, time.Minute, "human", 0, "wake_policy", false},
		{"mentions_sent_same_time", config.WakeMentions, "SPACE", "sent", ownThread, 0, "human", 0, "wake_policy", false},
		// A post whose time the ledger does not hold is not known to be
		// earlier; its own message event, once observed, gives it one.
		{"mentions_sent_untimed", config.WakeMentions, "SPACE", "untimed", ownThread, 0, "human", 0, "wake_policy", false},
		{"mentions_sent_untimed_then_observed", config.WakeMentions, "SPACE", "untimed_observed", ownThread, -time.Minute, "human", 1, "delivered", true},
		// Each part of a send counts in its own thread, at its own time.
		{"mentions_split_send_first_part", config.WakeMentions, "SPACE", "split_first", ownThread, -time.Minute, "human", 1, "delivered", true},
		{"mentions_split_send_later_part", config.WakeMentions, "SPACE", "split_later", ownThread, time.Minute, "human", 0, "wake_policy", false},
		// A reply outside any thread is not a thread reply.
		{"mentions_reply_without_thread", config.WakeMentions, "SPACE", "sent", ownThread, -time.Minute, "no_thread", 0, "wake_policy", false},
		{"mentions_reply_with_empty_thread", config.WakeMentions, "SPACE", "sent", "", -time.Minute, "empty_thread", 0, "wake_policy", false},
		// Acceptance 5: the identity's own message and a Chat app's never wake.
		{"mentions_identity_own", config.WakeMentions, "SPACE", "sent", ownThread, -time.Minute, "identity", 0, "own", false},
		{"mentions_chat_app", config.WakeMentions, "SPACE", "sent", ownThread, -time.Minute, "app", 0, "wake_policy", false},
		// Acceptance 6: a tagged reply is the tag path's one turn.
		{"mentions_tagged", config.WakeMentions, "SPACE", "sent", ownThread, -time.Minute, "tagged", 1, "delivered", false},
		// Acceptance 7: a DM is unchanged.
		{"dm_sent_earlier", config.WakeMentions, "DIRECT_MESSAGE", "sent", ownThread, -time.Minute, "human", 1, "delivered", false},
		{"dm_no_post", config.WakeMentions, "DIRECT_MESSAGE", "none", "", 0, "human", 1, "delivered", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = tc.wake
			switch tc.post {
			case "sent":
				postAsSent(f.l, mayorPost, tc.thread, replyAt.Add(tc.offset))
			case "untimed":
				postAsSent(f.l, mayorPost, tc.thread, time.Time{})
			case "untimed_observed":
				postAsSent(f.l, mayorPost, tc.thread, time.Time{})
				postObserved(t, f, mayorPost, tc.thread, replyAt.Add(tc.offset))
			case "split_first":
				// The first part is in the reply's thread; the second went elsewhere.
				splitSend(f.l, tc.thread, otherThread, replyAt.Add(tc.offset), replyAt.Add(tc.offset/2))
			case "split_later":
				// Only the later part is in the reply's thread.
				splitSend(f.l, otherThread, tc.thread, replyAt.Add(-time.Minute), replyAt.Add(tc.offset))
			case "observed":
				postObserved(t, f, mayorPost, tc.thread, replyAt.Add(tc.offset))
			case "person":
				m := message()
				m.Name, m.Text, m.CreateTime = space+"/messages/person-post", "a question", replyAt.Add(tc.offset).Format(time.RFC3339Nano)
				m.Sender = &api.User{Name: "users/789", DisplayName: "Other Reader", Type: "HUMAN"}
				m.Thread = &api.Thread{Name: tc.thread}
				handle(t, f, event("person-post", "message.created", m))
			}
			m := message()
			m.Space.SpaceType = tc.kind
			thread := ownThread
			switch tc.reply {
			case "tagged":
				tagIdentity(m)
			case "identity":
				m.Sender = &api.User{Name: identity, DisplayName: "Example", Type: "HUMAN"}
			case "app":
				m.Sender = &api.User{Name: "users/app-example", DisplayName: "Example App", Type: "BOT"}
			case "no_thread":
				m.Thread, thread = nil, ""
			case "empty_thread":
				m.Thread.Name, thread = "", ""
			}
			handle(t, f, event("reply", "message.created", m))
			got := f.gc.Inbound()
			if len(got) != tc.want || f.l.Counters["turns:"+space] != int64(tc.want) {
				t.Fatalf("turns=%d counter=%d, want %d", len(got), f.l.Counters["turns:"+space], tc.want)
			}
			c := f.l.Changes[messageName]
			if c == nil || c.Reason != tc.reason {
				t.Fatalf("change=%+v, want reason %q", c, tc.reason)
			}
			if tc.want == 0 {
				return
			}
			text := framed("hello")
			if tc.reply == "tagged" {
				text = framed("hello Example")
			}
			if tc.line {
				text += "\n" + wantThreadLine
			}
			if w := got[0]; w.ProviderMessageID != messageName || w.ReplyToMessageID != thread || w.Text != text {
				t.Fatalf("turn: %+v", w)
			}
		})
	}
}

// gp-5qjn A and B: a turn that a room set to "mentions" delivers only as a
// person's untagged reply in the identity's thread ends with one line that
// says so, under [catch-up] too, and its change records that the adapter
// added that line (history leaves it out). A tagged reply in the same
// thread, a DM and a room set to "all" keep main's text byte for byte, and
// no record.
func TestThreadReplyLineEndsOnlyThatTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wake    config.WakePolicy
		kind    string // the reply's space type
		tagged  bool
		catchUp bool
		want    string
		line    bool
	}{
		{"mentions", config.WakeMentions, "SPACE", false, false, framed("hello") + "\n" + wantThreadLine, true},
		{"mentions_catch_up", config.WakeMentions, "SPACE", false, true, "[catch-up]\n" + framed("hello") + "\n" + wantThreadLine, true},
		{"mentions_tagged", config.WakeMentions, "SPACE", true, false, framed("hello Example"), false},
		{"mentions_tagged_catch_up", config.WakeMentions, "SPACE", true, true, "[catch-up]\n" + framed("hello Example"), false},
		{"dm", config.WakeMentions, "DIRECT_MESSAGE", false, false, framed("hello"), false},
		{"all", config.WakeAll, "SPACE", false, false, framed("hello"), false},
		{"all_catch_up", config.WakeAll, "SPACE", false, true, "[catch-up]\n" + framed("hello"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = tc.wake
			postAsSent(f.l, mayorPost, ownThread, replyAt.Add(-time.Minute))
			m := message()
			m.Space.SpaceType = tc.kind
			if tc.tagged {
				tagIdentity(m)
			}
			if tc.catchUp {
				if out, err := f.p.HandleChange(context.Background(), puller.Change{Kind: "message.created", Space: space, Message: m}); out != puller.Ack || err != nil {
					t.Fatalf("catch-up: %v %v", out, err)
				}
			} else {
				handle(t, f, event("reply", "message.created", m))
			}
			got := f.gc.Inbound()
			if len(got) != 1 || got[0].Text != tc.want {
				t.Fatalf("turns=%d %+v, want one with text %q", len(got), got, tc.want)
			}
			data, err := json.Marshal(f.l.Changes[messageName])
			if err != nil {
				t.Fatal(err)
			}
			if recorded := strings.Contains(string(data), `"thread_line":true`); recorded != tc.line {
				t.Fatalf("line recorded=%v, want %v: %s", recorded, tc.line, data)
			}
		})
	}
}

// gp-5qjn A: in a merged catch-up turn each such reply keeps its own line,
// at the end of its own part, under its own from line.
func TestThreadReplyLineInAMergedTurn(t *testing.T) {
	f := windowSetup(t, "8s")
	f.opts.Config.Settings.Defaults.Wake = config.WakeMentions
	var changes []puller.Change
	for i := 1; i <= 2; i++ {
		m := message()
		m.Name = fmt.Sprintf("%s/messages/m%03d", space, i)
		m.Text = fmt.Sprintf("body-%03d", i)
		m.CreateTime = f.now.Format(time.RFC3339Nano)
		m.Thread.Name = fmt.Sprintf("%s/threads/t%03d", space, i)
		postAsSent(f.l, fmt.Sprintf("%s/messages/mayor-%03d", space, i), m.Thread.Name, f.now.Add(-time.Minute))
		changes = append(changes, puller.Change{Kind: "message.created", Space: space, Message: m, EventTime: f.now, PublishTime: f.now})
	}
	if out, err := f.p.HandleChanges(context.Background(), changes); out != puller.Ack || err != nil {
		t.Fatalf("catch-up: %v %v", out, err)
	}
	w := f.turns(t, 1)[0]
	if !strings.HasPrefix(w.Text, "[catch-up: 2 messages") || !strings.Contains(w.Text, "\nbody-001\n"+wantThreadLine+"\n[from: ") || !strings.HasSuffix(w.Text, "\nbody-002\n"+wantThreadLine) {
		t.Fatalf("merged turn: %q", w.Text)
	}
}

// gp-5qjn, the self-review's MINOR 2: an edit of a reply that carried the
// line, forwarded because its first turn was, carries the line when it
// still tags nobody in a room still set to mentions. An edit that adds a
// tag, an edit after the room was set to all, and an untagged edit of a
// tag carry none. Delivery is as at main: every edit is one turn.
func TestThreadReplyLineOnAnEdit(t *testing.T) {
	const editID = messageName + "#updated#2026-10-22T10:01:00Z"
	for _, tc := range []struct {
		name      string
		tagFirst  bool // the first message tags the identity
		tagEdit   bool // the edit tags the identity
		roomToAll bool // the room is set to all before the edit
		want      string
		line      bool
	}{
		{"untagged_edit", false, false, false, framed("edited: changed") + "\n" + wantThreadLine, true},
		{"edit_that_tags", false, true, false, framed("edited: hello Example"), false},
		{"room_set_to_all_before_the_edit", false, false, true, framed("edited: changed"), false},
		{"untagged_edit_of_a_tag", true, false, false, framed("edited: changed"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = config.WakeMentions
			postAsSent(f.l, mayorPost, ownThread, replyAt.Add(-time.Minute))
			first := message()
			if tc.tagFirst {
				tagIdentity(first)
			}
			handle(t, f, event("reply", "message.created", first))
			if tc.roomToAll {
				// As the spaces command stores it.
				f.opts.LedgerMu.Lock()
				f.l.Spaces[space].Wake = string(config.WakeAll)
				f.opts.LedgerMu.Unlock()
			}
			m := message()
			m.Text, m.LastUpdateTime = "changed", "2026-10-22T10:01:00Z"
			if tc.tagEdit {
				tagIdentity(m)
			}
			handle(t, f, event("edit", "message.updated", m))
			got := f.gc.Inbound()
			if len(got) != 2 || got[1].ProviderMessageID != editID || got[1].Text != tc.want {
				t.Fatalf("turns=%d %+v, want the edit's text %q", len(got), got, tc.want)
			}
			data, err := json.Marshal(f.l.Changes[editID])
			if err != nil {
				t.Fatal(err)
			}
			if recorded := strings.Contains(string(data), `"thread_line":true`); recorded != tc.line {
				t.Fatalf("line recorded=%v, want %v: %s", recorded, tc.line, data)
			}
		})
	}
}

// gp-5qjn, Codex round 1's second finding: a reply that came before the
// ledger knew the identity's earlier post is recorded as wake_policy. Once
// the post is known, its first untagged edit comes as a reply in the
// thread, with the line, and so does a second untagged edit, forwarded
// because the first one was.
func TestThreadReplyLineOnASecondEdit(t *testing.T) {
	f := setup(t)
	f.opts.Config.Settings.Defaults.Wake = config.WakeMentions
	handle(t, f, event("reply", "message.created", message()))
	if c := f.l.Changes[messageName]; c == nil || c.Reason != "wake_policy" || len(f.gc.Inbound()) != 0 {
		t.Fatalf("before the post is known: change=%+v turns=%d", c, len(f.gc.Inbound()))
	}
	postAsSent(f.l, mayorPost, ownThread, replyAt.Add(-time.Minute))
	for i, at := range []string{"2026-10-22T10:01:00Z", "2026-10-22T10:02:00Z"} {
		m := message()
		m.Text, m.LastUpdateTime = fmt.Sprintf("changed %d", i+1), at
		handle(t, f, event("edit-"+at, "message.updated", m))
		got := f.gc.Inbound()
		want := framed(fmt.Sprintf("edited: changed %d", i+1)) + "\n" + wantThreadLine
		if len(got) != i+1 || got[i].ProviderMessageID != messageName+"#updated#"+at || got[i].Text != want {
			t.Fatalf("edit %d: turns=%d %+v, want text %q", i+1, len(got), got, want)
		}
	}
}

// Acceptance 1, once: a redelivered event, a second transport ID and a
// catch-up pass make no second turn; an edit makes the one edited turn it
// makes today in a room set to "all".
func TestIdentitysThreadReplyIsOneTurn(t *testing.T) {
	for _, wake := range []config.WakePolicy{config.WakeMentions, config.WakeAll} {
		t.Run(string(wake), func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = wake
			postAsSent(f.l, mayorPost, ownThread, replyAt.Add(-time.Minute))
			ev := event("reply", "message.created", message())
			handle(t, f, ev)
			handle(t, f, ev)
			ev.PubSubID = "reply-again"
			handle(t, f, ev)
			if out, err := f.p.HandleChange(context.Background(), puller.Change{Kind: "message.created", Space: space, Message: message()}); out != puller.Ack || err != nil {
				t.Fatalf("catch-up: %v %v", out, err)
			}
			if n := len(f.gc.Inbound()); n != 1 || f.l.Counters["turns:"+space] != 1 {
				t.Fatalf("turns=%d before the edit, want 1", n)
			}
			m := message()
			m.Text, m.LastUpdateTime = "changed", "2026-10-22T10:01:00Z"
			handle(t, f, event("edit", "message.updated", m))
			handle(t, f, event("edit-again", "message.updated", m))
			got := f.gc.Inbound()
			// gp-5qjn: in a room set to mentions the untagged edit of a reply
			// that carried the line carries it too.
			edited := framed("edited: changed")
			if wake == config.WakeMentions {
				edited += "\n" + wantThreadLine
			}
			if len(got) != 2 || got[1].ProviderMessageID != messageName+"#updated#2026-10-22T10:01:00Z" || got[1].Text != edited || f.l.Counters["turns:"+space] != 2 {
				t.Fatalf("after the edit: %+v", got)
			}
		})
	}
}

// With the default coalescing window the reply goes at once, and once.
func TestIdentitysThreadReplyGoesAtOnceWithTheWindow(t *testing.T) {
	f := windowSetup(t, "8s")
	f.opts.Config.Settings.Defaults.Wake = config.WakeMentions
	postAsSent(f.l, mayorPost, space+"/threads/t001", f.now.Add(-time.Minute))
	f.send(t, 1, "message.created", nil)
	if w := f.turns(t, 1)[0]; w.ProviderMessageID != space+"/messages/m001" {
		t.Fatalf("turn: %+v", w)
	}
	f.advance(t, 8*time.Second)
	f.turns(t, 1)
}

// Acceptance 8: in a room set to "mentions" the acknowledgement treats the
// reply as addressed, so the default scope reacts to it as to a tag. A room
// set to "all" keeps its acknowledgement as today: with the scope that
// observes every arrival, the same reply is still not addressed there.
func TestIdentitysThreadReplyIsAcknowledgedAsAddressed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wake      config.WakePolicy
		scope     string
		addressed bool
	}{
		{"mentions", config.WakeMentions, "", true},
		{"all_as_today", config.WakeAll, "all", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.opts.Config.Settings.Defaults.Wake = tc.wake
			arrived := make(chan ack.Input, 1)
			choice, err := ack.New(ack.Options{Mode: "eyes", Scope: tc.scope, Catalog: ack.Catalog})
			if err != nil {
				t.Fatal(err)
			}
			service := &ack.Service{Choice: choice, Dir: t.TempDir(), Send: func(_ context.Context, in ack.Input, _ ack.Row) error { arrived <- in; return nil }}
			defer service.Wait()
			f.opts.Ack = service
			if f.p, err = New(f.opts); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			postAsSent(f.l, mayorPost, ownThread, now.Add(-time.Minute))
			m := message()
			m.CreateTime = now.Format(time.RFC3339Nano)
			handle(t, f, event("reply", "message.created", m))
			select {
			case in := <-arrived:
				if in.Message != m.Name || in.Addressed != tc.addressed {
					t.Fatalf("acknowledged: %+v, want addressed %v", in, tc.addressed)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the reply was not acknowledged")
			}
		})
	}
}

// Acceptance 9: the rule reads the ledger only. With the acknowledgement on
// (its reaction is the test's own sender, not a Google call), the reply in a
// room set to "mentions", where the gate and the acknowledgement both run
// the rule, costs the same Google requests as the reply a room set to "all"
// delivers today.
func TestIdentitysThreadRuleMakesNoGoogleCall(t *testing.T) {
	requests := map[config.WakePolicy]int32{}
	for _, wake := range []config.WakePolicy{config.WakeAll, config.WakeMentions} {
		f := setup(t)
		f.opts.Config.Settings.Defaults.Wake = wake
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return http.DefaultTransport.RoundTrip(r)
		})}
		var err error
		if f.opts.Chat, err = chat.New(context.Background(), client, f.opts.Config.Endpoints); err != nil {
			t.Fatal(err)
		}
		choice, err := ack.New(ack.Options{Mode: "eyes", Catalog: ack.Catalog})
		if err != nil {
			t.Fatal(err)
		}
		reacted := make(chan struct{}, 1)
		service := &ack.Service{Choice: choice, Dir: t.TempDir(), Send: func(context.Context, ack.Input, ack.Row) error { reacted <- struct{}{}; return nil }}
		f.opts.Ack = service
		if f.p, err = New(f.opts); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 50; i++ {
			postAsSent(f.l, fmt.Sprintf("%s/messages/mayor-post-%02d", space, i), space+"/threads/other", time.Now().Add(-time.Hour))
		}
		now := time.Now().UTC()
		postAsSent(f.l, mayorPost, ownThread, now.Add(-time.Minute))
		m := message()
		m.CreateTime = now.Format(time.RFC3339Nano)
		handle(t, f, event("reply", "message.created", m))
		if len(f.gc.Inbound()) != 1 {
			t.Fatalf("%s: turns=%d, want 1", wake, len(f.gc.Inbound()))
		}
		if wake == config.WakeMentions {
			select {
			case <-reacted:
			case <-time.After(3 * time.Second):
				t.Fatal("the acknowledgement did not run")
			}
		}
		service.Wait()
		requests[wake] = calls.Load()
	}
	if requests[config.WakeMentions] != requests[config.WakeAll] {
		t.Fatalf("Google requests: mentions=%d all=%d", requests[config.WakeMentions], requests[config.WakeAll])
	}
	t.Logf("Google requests per reply: %d", requests[config.WakeAll])
}
