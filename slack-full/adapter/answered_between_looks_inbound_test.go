package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// The same on gc's inbound road: the session takes the line, answers it and hands
// off between two passes of the observer, which come every five seconds. A reply
// in the line's thread stands in the journal and settles it: that is the control.
// An answer that leaves no such record stands in the old conversation only. A line
// that was read and not answered is for the next conversation, or is reported.
func TestInboundLineAnsweredBetweenTwoLooksStaysSettledOverAHandoff(t *testing.T) {
	const seat, before, after = "session-of-the-seat", "conversation-before", "conversation-after"
	member := func(id, fields string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"%s}]}`, id, seat, fields)
	}
	ran := func(entries []map[string]any) (out []json.RawMessage) {
		for _, e := range entries {
			out = append(out, mustMarshalRaw(e))
		}
		return out
	}
	for _, way := range []struct {
		name            string
		reply, answered bool
		ending          []json.RawMessage
	}{
		{"it replied in the thread", true, true, nil},
		{"it ended its turn", false, true, ran([]map[string]any{saidEntry("end_turn")})},
		{"it answered in the turn of the handoff", false, true, ran(ranEntries("gc slack reply-current --conversation-id DTEST01 --turn-ts 1767348000.000100 --no-thread --body-file answer.md", slackReceipt))},
		{"it only read the line", false, false, nil},
		{"it only placed the eyes", false, false, ran(ranEntries("gc slack react --message-id 1767348000.000100 --emoji eyes", slackReceipt))},
	} {
		for name, delivery := range map[string]string{
			"typed at once":       "", // the fake's own answer: delivered
			"queued by gc":        member("ir-queued", `,"delivered_bytes":0,"expected_bytes":120,"error":"queued for the replacement session; do not resend"`),
			"its end not known":   member("ir-pending", ""),
			"counted, unfinished": member("ir-landed", `,"delivered_bytes":120,"expected_bytes":120`),
		} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", way.name, name, restart), func(t *testing.T) {
					rig := &answeredRig{t: t, dir: t.TempDir(), projects: t.TempDir(), channel: "DTEST01", ts: "1767348000.000100"}
					rig.now = time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
					rig.city = newFakeHandoffCity(seat, before, func() time.Time { return rig.now })
					if delivery != "" {
						var id struct {
							ReceiptID string `json:"receipt_id"`
						}
						if err := json.Unmarshal([]byte(delivery), &id); err != nil {
							t.Fatal(err)
						}
						rig.city.inboundReceipts[rig.ts] = `{"delivery":` + delivery + `}`
						rig.city.pollResponses[id.ReceiptID] = fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":%s}`, id.ReceiptID, delivery)
					}
					srv := httptest.NewServer(rig.city.handler())
					t.Cleanup(srv.Close)
					rig.url = srv.URL
					rig.city.appendEntry(before, fakeUserEntry(before, "first", rig.now.Add(-time.Hour), "the first prompt"))
					rig.start(false)
					rig.cfg.coalescer.enqueue(rig.channel, examplePending(rig.channel, rig.ts, answeredLine))
					rig.cfg.coalescer.flushAheadOf(rig.channel, "")
					rig.pass(20*time.Second, 5*time.Second)

					// Between two passes: it reads the line, does what way says, and hands off.
					at, text := rig.now.Add(time.Second), rig.city.extmsgPosts[0].Text
					switch name { // the three forms in which a transcript shows it
					case "queued by gc":
						rig.city.appendEntry(before, fakeDeferredHookSuccess(before, "taken", at, rig.channel, "Example Person", text, rig.ts, ""))
					case "typed at once":
						rig.city.appendEntry(before, fakeQueuedCommandEntry(before, "taken", at, fakeExtmsgReminder(rig.channel, "Example Person", text, rig.ts, "")))
					default:
						rig.city.appendEntry(before, fakeUserEntry(before, "taken", at, fakeExtmsgReminder(rig.channel, "Example Person", text, rig.ts, "")))
					}
					for _, e := range append(way.ending, ran(handedOff())...) {
						rig.city.appendEntry(before, e)
					}
					if way.reply {
						rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reply", Source: "session_publish", Channel: rig.channel, MessageTS: "1767348022.000100", ThreadTS: rig.ts, SessionID: seat, Timestamp: at})
					}
					rig.now = rig.now.Add(3 * time.Second)
					rig.handOff(before, after)
					if restart {
						rig.start(true)
					}
					rig.pass(4*time.Minute, 5*time.Second)
					rig.pass(45*time.Minute, time.Minute)

					again := len(rig.city.extmsgPosts) - 1 + len(rig.city.sessionDirectPosts)
					dead := deadLetterRowsFor(t, rig.cfg.inboundDeadLetterDir, rig.ts)
					told := rig.lost + rig.unseen
					switch {
					case way.answered && (again != 0 || dead != 0 || told != 0):
						t.Errorf("posted again %d time(s), %d dead letter(s), %d loss mail(s) and %d unseen mail(s), want none: the line is answered", again, dead, rig.lost, rig.unseen)
					case !way.answered && again == 0 && told == 0:
						t.Error("nobody has the line and nobody was told")
					}
				})
			}
		}
	}
}

// A line that one conversation left unread goes to the next one. When that one
// reads it, answers it and hands off between two passes, it is that one which is
// asked, also when the line was reported unseen in the meantime and the adapter
// started anew.
func TestInboundLineIsAskedOfTheConversationThatGotItLast(t *testing.T) {
	const seat = "session-of-the-seat"
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("answered=%t", answered), func(t *testing.T) {
			rig := &answeredRig{t: t, dir: t.TempDir(), projects: t.TempDir(), channel: "DTEST01", ts: "1767348000.000100"}
			rig.now = time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
			rig.city = newFakeHandoffCity(seat, "first", func() time.Time { return rig.now })
			rig.city.autoAppendNewConv = false
			srv := httptest.NewServer(rig.city.handler())
			t.Cleanup(srv.Close)
			rig.url = srv.URL
			rig.city.appendEntry("first", fakeUserEntry("first", "prompt", rig.now.Add(-time.Hour), "the first prompt"))
			rig.start(false)
			rig.cfg.coalescer.enqueue(rig.channel, examplePending(rig.channel, rig.ts, answeredLine))
			rig.cfg.coalescer.flushAheadOf(rig.channel, "")
			rig.pass(4*time.Minute, 5*time.Second)
			if rig.unseen != 1 {
				t.Fatalf("%d unseen mail(s) after four minutes in a queue, want one", rig.unseen)
			}
			rig.handOff("first", "second")
			rig.pass(20*time.Second, 5*time.Second)
			if len(rig.city.sessionDirectPosts) != 1 {
				t.Fatalf("the second conversation was given %d copies, want one", len(rig.city.sessionDirectPosts))
			}

			rig.city.appendEntry("second", fakeUserEntry("second", "taken", rig.now.Add(time.Second), rig.city.sessionDirectPosts[0]))
			if answered {
				rig.city.appendEntry("second", fakeAssistantEntry("second", "answer", rig.now.Add(2*time.Second), "end_turn"))
			}
			rig.now = rig.now.Add(3 * time.Second)
			rig.handOff("second", "third")
			rig.start(true)
			rig.pass(4*time.Minute, 5*time.Second)
			want := 2
			if answered {
				want = 1
			}
			if got := len(rig.city.sessionDirectPosts); got != want {
				t.Errorf("%d copies went to later conversations, want %d", got, want)
			}
		})
	}
}

// Each session of a held line has a conversation of its own.
func TestHeldLineKnowsTheConversationOfEachSession(t *testing.T) {
	r := &inboundRecovery{path: filepath.Join(t.TempDir(), "state.json"), state: inboundRecoveryState{Entries: map[string]inboundRecoveryEntry{"a line": {}}}}
	for _, look := range []struct{ session, present, ended string }{
		{"one", "one-1", ""}, {"two", "two-1", ""}, {"one", "one-1", ""}, {"one", "", ""},
		{"one", "one-2", "one-1"}, {"one", "one-2", ""}, {"two", "two-2", "two-1"},
	} {
		before := r.state.Entries["a line"].Conversations
		held := maps.Clone(before)
		if got := r.nextConversation("a line", look.session, look.present); got != look.ended {
			t.Errorf("%s in %q: %q is over, want %q", look.session, look.present, got, look.ended)
		}
		if !maps.Equal(before, held) {
			t.Error("a copy of the entry that somebody holds was changed")
		}
	}
	r.put("a line", inboundRecoveryEntry{Reason: "a copy from before the first look"})
	if got := r.nextConversation("a line", "one", "one-3"); got != "one-2" {
		t.Errorf("after the hold loop wrote its own copy back: %q is over, want one-2", got)
	}
	if got := r.nextConversation("no line", "one", "one-3"); got != "" || len(r.state.Entries) != 1 {
		t.Errorf("a line that is not held: %q, %d entries", got, len(r.state.Entries))
	}
}

// gc can give a session several lines as one text. An answer to one of them says
// nothing about the others: the next conversation gets them.
func TestInboundLinesOfOneTextAreEachAnswered(t *testing.T) {
	const seat, first, second = "session-of-the-seat", "1767348000.000100", "1767348001.000100"
	reply := func(ts string) []map[string]any {
		return ranEntries("gc slack reply-current --conversation-id CTEST01 --reply-to "+ts+" --body-file answer.md", slackReceipt)
	}
	for name, tc := range map[string]struct {
		answers []map[string]any
		settled bool
	}{
		"the first is answered":  {reply(first), false},
		"the second is answered": {reply(second), false},
		"both are answered":      {append(reply(first), reply(second)...), true},
	} {
		t.Run(name, func(t *testing.T) {
			rig := &answeredRig{t: t, dir: t.TempDir(), projects: t.TempDir(), channel: "CTEST01", ts: second}
			rig.now = time.Date(2026, 1, 2, 10, 0, 2, 0, time.UTC)
			rig.city = newFakeHandoffCity(seat, "before", func() time.Time { return rig.now })
			srv := httptest.NewServer(rig.city.handler())
			t.Cleanup(srv.Close)
			rig.url = srv.URL
			rig.city.appendEntry("before", fakeUserEntry("before", "prompt", rig.now.Add(-time.Hour), "the first prompt"))
			rig.start(false)
			rig.cfg.coalescer.enqueue(rig.channel, examplePending(rig.channel, first, "is the shop open today"))
			rig.cfg.coalescer.enqueue(rig.channel, examplePending(rig.channel, second, answeredLine))
			rig.cfg.coalescer.flushAheadOf(rig.channel, "")
			if len(rig.city.extmsgPosts) != 1 {
				t.Fatalf("%d posts, want both lines in one", len(rig.city.extmsgPosts))
			}
			rig.pass(20*time.Second, 5*time.Second)
			rig.city.appendEntry("before", fakeUserEntry("before", "taken", rig.now.Add(time.Second), fakeExtmsgReminder(rig.channel, "Example Person", rig.city.extmsgPosts[0].Text, second, "")))
			for _, e := range append(tc.answers, handedOff()...) {
				rig.city.appendEntry("before", mustMarshalRaw(e))
			}
			rig.now = rig.now.Add(3 * time.Second)
			rig.handOff("before", "after")
			rig.pass(4*time.Minute, 5*time.Second)
			if again := len(rig.city.sessionDirectPosts); (again == 0) != tc.settled {
				t.Errorf("%d copies went to the next conversation, want them settled: %t", again, tc.settled)
			}
		})
	}
}

// The row that names a session's next conversation says nothing about the other
// sessions of the channel, also when the other one's alert covers the line.
func TestNextConversationLeavesTheChannelItsSessions(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
	j := &inboundJournal{dir: filepath.Join(t.TempDir(), "journal"), now: func() time.Time { return now }}
	conversation := map[string]string{"one": "one-a", "two": "two-a"}
	o := &ingestionObserver{cfg: config{inboundJournal: j}, now: func() time.Time { return now },
		notify: func(context.Context, []inboundJournalRecord) error { return nil }}
	o.fetch = func(_ context.Context, session string) ([]json.RawMessage, error) {
		o.resolved[session] = session
		return []json.RawMessage{fakeUserEntry(conversation[session], "p", now.Add(-time.Hour), "a prompt")}, nil
	}
	step := func(d time.Duration) {
		now = now.Add(d)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	row := inboundJournalRecord{Provider: "slack", Channel: "CTEST01", MessageTS: "1767348000.000100", ReceiptID: "a-receipt", Status: "pending",
		TargetSessions: []string{"one", "two"}, HandoffSessions: []string{"one", "two"}, QueuedSessions: []string{"two"},
		PayloadSHA256: "digest", ProofKind: "extmsg", StartedAt: now, Windows: []injectionWindow{{MessageTS: "1767348000.000100"}}}
	for _, row.Phase = range []string{"accepted", "concluded"} {
		if err := j.append(row); err != nil {
			t.Fatal(err)
		}
		step(5 * time.Second)
	}
	step(3 * time.Minute) // session one's copy is reported unseen
	conversation["two"] = "two-b"
	step(5 * time.Second)
	if got := j.sessionsOf("CTEST01"); len(got) != 2 {
		t.Errorf("the channel's sessions are %v, want both", got)
	}
}

// gc's later word on a delivery names no conversation. The one on record stays.
func TestJournalKeepsTheConversationOfALine(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
	j := &inboundJournal{dir: filepath.Join(t.TempDir(), "journal"), now: func() time.Time { return now }}
	o := &ingestionObserver{cfg: config{inboundJournal: j}, now: j.now}
	row := inboundJournalRecord{Provider: "slack", Channel: "CTEST01", MessageTS: "1767348000.000100", ReceiptID: "a-receipt", Status: "pending",
		TargetSessions: []string{"one"}, HandoffSessions: []string{"one"}, PayloadSHA256: "digest", ProofKind: "extmsg", StartedAt: now}
	for _, look := range []struct{ phase, conversation, want string }{
		{"accepted", "", ""}, {"ingestion_target", "one-a", "one-a"}, {"concluded", "", "one-a"}, {"ingestion_target", "one-b", "one-b"},
	} {
		now = now.Add(time.Second)
		row.Phase, row.Conversation = look.phase, look.conversation
		if err := j.append(row); err != nil {
			t.Fatal(err)
		}
		rows, err := o.pending()
		if err != nil || len(rows) != 1 {
			t.Fatalf("%d rows, err=%v, want one", len(rows), err)
		}
		for _, r := range rows {
			if r.Conversation != look.want {
				t.Errorf("after %q with %q: %q, want %q", look.phase, look.conversation, r.Conversation, look.want)
			}
		}
	}
}
