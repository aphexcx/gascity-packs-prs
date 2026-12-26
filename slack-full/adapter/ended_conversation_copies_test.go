package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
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
// the copies, it hands off, and the observer passes. A line that nobody answered is
// for the next conversation, or its loss is told. One that was answered comes once.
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
			"a prompt":        pending("ir-pending", ""), // the hold loop has the line too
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
