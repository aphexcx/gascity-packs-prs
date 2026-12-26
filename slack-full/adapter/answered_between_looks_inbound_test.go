package main

import (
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
	for _, way := range []struct {
		name            string
		reply, answered bool
		ending          func(at time.Time) []json.RawMessage
	}{
		{"it replied in the thread", true, true, func(time.Time) []json.RawMessage { return nil }},
		{"it ended its turn", false, true, func(at time.Time) []json.RawMessage {
			return []json.RawMessage{fakeAssistantEntry(before, "answer", at, "end_turn")}
		}},
		{"it answered in the turn of the handoff", false, true, func(at time.Time) (out []json.RawMessage) {
			for _, e := range ranEntries("gc slack react --message-id 1767348000.000100 --emoji white_check_mark", slackReceipt) {
				out = append(out, mustMarshalRaw(e))
			}
			return append(out, fakeHandoffRequestEntries(before, at)...)
		}},
		{"it only read the line", false, false, func(at time.Time) []json.RawMessage { return fakeHandoffRequestEntries(before, at) }},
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
					rig.city.appendEntry(before, fakeUserEntry(before, "taken", at, fakeExtmsgReminder(rig.channel, "Example Person", text, rig.ts, "")))
					for _, e := range way.ending(at) {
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
	if got := r.nextConversation("no line", "one", "one-3"); got != "" || len(r.state.Entries) != 1 {
		t.Errorf("a line that is not held: %q, %d entries", got, len(r.state.Entries))
	}
}
