package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// Claude Code keeps a second copy of each request in a conversation's file, in
// entries of type api-request-blob that can stand far behind what they copy
// (gp-d8i42). A copy says nothing about when a command ran.

// blobsOf copies entries as Claude Code does: the same message, and no record of
// what a command did.
func blobsOf(entries ...map[string]any) (blobs []map[string]any) {
	for _, e := range entries {
		blobs = append(blobs, map[string]any{"type": "api-request-blob", "message": e["message"]})
	}
	return blobs
}

// named gives the call of ranEntries an id of its own.
func named(id string, entries []map[string]any) []map[string]any {
	for _, e := range entries {
		for _, block := range e["message"].(map[string]any)["content"].([]map[string]any) {
			for _, key := range []string{"id", "tool_use_id"} {
				if block[key] != nil {
					block[key] = id
				}
			}
		}
	}
	return entries
}

// passedBy is a command that names a leave and did not take it.
func passedBy() []map[string]any {
	return named("passed-by", ranEntries("if ./full; then gc handoff 'context is full'; else echo 'no need yet'; fi", "no need yet"))
}

func TestCopyOfARequestIsNoCommand(t *testing.T) {
	const line = "1767348000.000100"
	given := []map[string]any{givenEntry}
	attached := []map[string]any{{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": "the line"}}}
	reply := named("reply", ranEntries("gc slack reply-current --reply-to "+line+" --body-file answer.md", slackReceipt))
	leave, went := handedOff(), passedBy()
	closing := []map[string]any{saidEntry("end_turn")}
	later := blobsOf(reply...) // copies in entries of a type that nobody knows yet
	for _, e := range later {
		e["type"] = "a-type-of-tomorrow"
	}
	for _, tc := range []struct {
		name     string
		entries  [][]map[string]any
		answered bool
	}{
		{"a reply before the line, its copies behind it", [][]map[string]any{reply, given, blobsOf(reply...), leave}, false},
		{"a reply whose result comes behind the line", [][]map[string]any{reply[:1], given, reply[1:], leave}, false},
		{"the same with a copy of the call before the result", [][]map[string]any{reply[:1], given, blobsOf(reply[0]), reply[1:], leave}, false},
		{"only the copies of a reply", [][]map[string]any{given, blobsOf(reply...), leave}, false},
		{"a call behind the line whose only result is a copy", [][]map[string]any{given, reply[:1], blobsOf(reply[1]), leave}, false},
		{"only copies of a type that comes later", [][]map[string]any{given, later, leave}, false},
		{"a leave that was passed by, with its copies", [][]map[string]any{given, went, blobsOf(went...), closing}, true},

		{"a reply behind the line", [][]map[string]any{given, reply, leave}, true},
		{"a reply behind the line, with its copies", [][]map[string]any{given, reply, blobsOf(reply...), leave}, true},
		{"a reply to a line that an attachment gave", [][]map[string]any{attached, reply, blobsOf(reply...), leave}, true},
		{"the end of a turn behind a line that an attachment gave", [][]map[string]any{attached, closing, leave}, true},
		{"a leave with its copies, then the closing word", [][]map[string]any{given, leave[:2], blobsOf(leave[:2]...), closing}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := answeredIn(t, line, slices.Concat(tc.entries...)...); got != tc.answered {
				t.Errorf("answered = %t, want %t", got, tc.answered)
			}
		})
	}
}

// The whole road: the session takes a line that stands in a thread, its file gets
// the copies, it hands off, and the observer passes. A line that nobody answered goes
// to the next conversation, in its thread, when gc said that it took the post. For any
// other receipt nobody posts it again, and the mail about its loss names it. One that
// was answered comes once, and the entry that gave it is on record as the proof.
func TestCopiesOfRequestsSettleNoLineOverAHandoff(t *testing.T) {
	const seat, before, after, thread = "session-of-the-seat", "conversation-before", "conversation-after", "1767347000.000100"
	pending := func(id, fields string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"%s}]}`, id, seat, fields)
	}
	reply := named("reply", ranEntries("gc slack reply-current --conversation-id CTEST01 --reply-to "+thread+" --body-file answer.md", slackReceipt))
	for _, way := range []struct {
		name            string
		earlier, ending []map[string]any // before the line, and behind it
		answered        bool
	}{
		{"it answered an older line of the thread", reply, blobsOf(reply...), false},
		{"the same without the copies", reply, nil, false},
		{"it answered and passed by a leave", nil, slices.Concat(passedBy(), blobsOf(passedBy()...), []map[string]any{saidEntry("end_turn")}), true},
		{"it answered in the thread", nil, slices.Concat(reply, blobsOf(reply...)), true},
	} {
		for form, delivery := range map[string]string{ // how the file shows the line, and gc's answer to its post
			"a queued prompt": "", // the fake's own answer: delivered
			"a hook's output": pending("ir-queued", `,"delivered_bytes":0,"expected_bytes":120,"error":"queued for the replacement session; do not resend"`),
			"a prompt":        pending("ir-pending", ""), // in the hold loop
		} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", way.name, form, restart), func(t *testing.T) {
					rig := &answeredRig{t: t, dir: t.TempDir(), projects: t.TempDir(), channel: "CTEST01", ts: "1767348000.000100"}
					rig.now = time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
					rig.city = newFakeHandoffCity(seat, before, func() time.Time { return rig.now })
					if delivery != "" {
						rig.city.inboundReceipts[rig.ts] = `{"delivery":` + delivery + `}`
						for _, id := range []string{"ir-queued", "ir-pending"} {
							rig.city.pollResponses[id] = fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":%s}`, id, delivery)
						}
					}
					srv := httptest.NewServer(rig.city.handler())
					t.Cleanup(srv.Close)
					rig.url = srv.URL
					add := func(entries ...map[string]any) {
						for _, e := range entries {
							rig.city.appendEntry(before, mustMarshalRaw(e))
						}
					}
					rig.city.appendEntry(before, fakeUserEntry(before, "first", rig.now.Add(-time.Hour), "the first prompt"))
					add(way.earlier...)
					rig.start(false)
					said := examplePending(rig.channel, rig.ts, answeredLine)
					said.inbound.ReplyToMessageID = thread
					rig.cfg.coalescer.enqueue(rig.channel, said)
					rig.cfg.coalescer.flushAheadOf(rig.channel, "")
					rig.pass(20*time.Second, 5*time.Second)

					// Between two passes: it reads the line, and hands off.
					at, text := rig.now.Add(time.Second), rig.city.extmsgPosts[0].Text
					rig.city.appendEntry(before, map[string]json.RawMessage{
						"a prompt":        fakeUserEntry(before, "taken", at, fakeExtmsgReminder(rig.channel, "Example Person", text, rig.ts, thread)),
						"a queued prompt": fakeQueuedCommandEntry(before, "taken", at, fakeExtmsgReminder(rig.channel, "Example Person", text, rig.ts, thread)),
						"a hook's output": fakeDeferredHookSuccess(before, "taken", at, rig.channel, "Example Person", text, rig.ts, thread),
					}[form])
					add(slices.Concat(way.ending, handedOff())...)
					rig.now = rig.now.Add(3 * time.Second)
					rig.handOff(before, after)
					if restart {
						rig.start(true)
					}
					rig.pass(4*time.Minute, 5*time.Second)
					rig.pass(45*time.Minute, time.Minute)

					var later []string // what any conversation was given behind the first post
					for _, p := range rig.city.extmsgPosts[1:] {
						later = append(later, fakeExtmsgReminder(rig.channel, "Example Person", p.Text, p.ProviderMessageID, p.ReplyToMessageID))
					}
					later = append(later, rig.city.sessionDirectPosts...)
					dead := deadLetterRowsFor(t, rig.cfg.inboundDeadLetterDir, rig.ts)
					carried := !way.answered && delivery == ""
					if want := map[bool]int{true: 1}[carried]; len(later) != want || rig.unseen != 0 {
						t.Fatalf("%d copies went to later conversations and %d mail(s) said that nobody read the line, want %d and none: %q", len(later), rig.unseen, want, later)
					}
					if want := map[bool]int{true: 1}[!way.answered && !carried]; rig.lost != want || dead != want {
						t.Fatalf("%d loss mail(s) and %d dead letter(s), want %d of each", rig.lost, dead, want)
					}
					switch rows := ingestionJournalRows(t, rig.cfg.inboundJournal); {
					case way.answered:
						if last := rows[len(rows)-1]; last.Status != "ingested" || last.Evidence == nil || last.Evidence.EntryID != "taken" {
							t.Errorf("the last word on the line is %q with the proof %+v, want it ingested by the entry that gave it", last.Status, last.Evidence)
						}
					case carried:
						for _, want := range []string{" (human): ", "\n" + answeredLine + "\n", "\n\nMessage id: " + rig.ts + " (in thread " + thread + ")\n", " --reply-to " + thread + " ", lateLineTwice} {
							if !strings.Contains(later[0], want) {
								t.Errorf("the next conversation's copy has no %q: %q", want, later[0])
							}
						}
					default:
						for _, want := range []string{"\nchannel: " + rig.channel + "\n", "\nthread_ts: " + thread + "\n", "\nmessage_ts: " + rig.ts + "\n"} {
							if !strings.Contains(rig.why, want) {
								t.Errorf("the loss mail has no %q: %q", want, rig.why)
							}
						}
					}
				})
			}
		}
	}
}

// The same over the ledger of acknowledged delivery, which asks an ended conversation
// by itself (SLACK_ACKED_DELIVERY=on): the next conversation gets the line once when
// the only answer behind it is a copy, and not at all when it was answered.
func TestCopiesOfRequestsSettleNoLineOfTheLedger(t *testing.T) {
	entries := func(r *seatRig, name string, es []map[string]any) {
		r.now = r.now.Add(time.Second)
		for i, e := range es {
			e["uuid"], e["timestamp"] = fmt.Sprintf("%s-%d", name, i), r.now
			r.add(seatBefore, mustMarshalRaw(e))
		}
	}
	reply := func() []map[string]any {
		return named("reply", ranEntries("gc slack reply-current --reply-to "+seatLineTS+" --body-file answer.md", slackReceipt))
	}
	step := func(r *seatRig, act func(conv string)) {
		r.now = r.now.Add(time.Second)
		act(seatBefore)
	}
	for _, way := range []struct {
		name     string
		play     func(r *seatRig)
		answered bool
	}{
		{"a reply before the line, its copies behind it", func(r *seatRig) {
			entries(r, "reply", reply())
			step(r, r.asksToLeave)
			step(r, r.given)
			entries(r, "copy", blobsOf(reply()...))
		}, false},
		{"it ended its turn behind a leave that was passed by, with its copies", func(r *seatRig) {
			step(r, r.given)
			entries(r, "went", passedBy())
			entries(r, "copy", blobsOf(passedBy()...))
			entries(r, "closing", []map[string]any{saidEntry("end_turn")})
			step(r, r.asksToLeave)
		}, true},
		{"a reply behind the line, with its copies", func(r *seatRig) {
			step(r, r.asksToLeave)
			step(r, r.given)
			entries(r, "reply", reply())
			entries(r, "copy", blobsOf(reply()...))
		}, true},
	} {
		for post, receipt := range map[string]string{"gc took the post": tookThePost, "gc kept the post": keptByGC} {
			for _, incarnation := range []string{"inc-before", "inc-after"} {
				t.Run(way.name+"/"+post+"/"+incarnation, func(t *testing.T) {
					r := newSeatRig(t, receipt)
					r.cfg.ackedDelivery.tick(context.Background())
					way.play(r)
					r.now = r.now.Add(time.Second)
					r.goes(seatBefore, seatAfter, incarnation)
					r.passes(4, 5*time.Second)
					r.passes(8, 5*time.Minute)
					copies := r.copies()
					if want := map[bool]int{false: 1}[way.answered]; len(copies) != want {
						t.Fatalf("the next conversation was given the line %d times, want %d; the row is %q: %q", len(copies), want, r.state(), copies)
					}
					if kind := ackedEntry(r.cfg.ackedDelivery, r.id).AckKind; way.answered && kind != ackAnswered {
						t.Errorf("the ledger's row ended as %q, want %q", kind, ackAnswered)
					}
					for _, text := range copies {
						if !strings.Contains(text, answeredLine) || !strings.Contains(text, lateLineTwice) || strings.Contains(r.city.extmsgPosts[0].Text, lateLineTwice) {
							t.Errorf("the second copy is %q, want the line, and that it may be there already in this copy alone", text)
						}
					}
				})
			}
		}
	}
}
