package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gc's tool hook runs on every tool call, also on the one that asked for the
// session's own end. It then gives the model the waiting lines in a conversation
// that may never finish its turn. Such a line is delivered only when that
// conversation finished a turn after it.

// handOver is gc's tool hook: it gives the sessions during their turn what gc kept
// for them.
func (gc *pasteGC) handOver(at time.Time) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for session, texts := range gc.queued {
		for _, text := range texts {
			gc.toolHooks = append(gc.toolHooks, hookOutput{at: at, shown: gcToolContext(strings.TrimSpace(text))})
		}
		if gc.entries[session] == nil {
			gc.entries[session] = []pasteEntry{} // the session has a conversation, which handoff keeps
		}
	}
	gc.queued = nil
}

// inConversation puts an entry into the conversation of that name.
func inConversation(t *testing.T, name string, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	entry["sessionId"] = name
	return mustMarshalRaw(entry)
}

// failedHandoffEntries is a handoff that gc refused.
func failedHandoffEntries(t *testing.T, conv string, at time.Time) []json.RawMessage {
	t.Helper()
	entries := fakeHandoffRequestEntries(conv, at)
	var result map[string]any
	if err := json.Unmarshal(entries[1], &result); err != nil {
		t.Fatal(err)
	}
	block := result["message"].(map[string]any)["content"].([]any)[0].(map[string]any)
	block["is_error"], block["content"] = true, "error: subject too long"
	return []json.RawMessage{entries[0], mustMarshalRaw(result)}
}

// T1 and T5. What a look finds in one conversation that was given the line during
// a turn. The line was posted and typed at noon, and the look comes five minutes
// later.
func TestLineHandedOverOnTheWayOutIsNotLanded(t *testing.T) {
	const conv, id = "conversation-1", "in-T1-C1-100.1-aaaa"
	const line = "<system-reminder>\nSlack company room delivery\nturn_ref: turn-1\nreceipt_id: " + id + "\nteam_id: T1\n\nMessage text:\nhi\n</system-reminder>"
	noon := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return noon.Add(time.Duration(seconds) * time.Second) }
	early := []json.RawMessage{fakeUserEntry(conv, "first", at(-3600), "a long job"), fakeAssistantEntry(conv, "at-work", at(-3500), "tool_use")}
	ends := func(conv, stop string, seconds int) []json.RawMessage {
		return []json.RawMessage{fakeAssistantEntry(conv, "end", at(seconds), stop)}
	}
	given := map[string]json.RawMessage{"queued prompt": fakeQueuedCommandEntry(conv, "given", at(20), line)}
	for _, event := range []string{"PostToolUse", "PostToolUseFailure", "Stop"} {
		given[event] = inConversation(t, conv, toolHookEntry(t, "given", at(20), event, gcToolContext(line)))
	}
	for name, tc := range map[string]struct {
		before, after []json.RawMessage
		landed        bool
	}{
		"a living conversation":                     {nil, nil, true},
		"it asked for its end":                      {fakeHandoffRequestEntries(conv, at(10)), nil, false},
		"it asked for its end before the post":      {fakeHandoffRequestEntries(conv, at(-240)), nil, false},
		"its call began before the post":            {fakeHandoffRequestEntries(conv, at(-2)), nil, false},
		"its call has no result yet":                {fakeHandoffRequestEntries(conv, at(-240))[:1], nil, false},
		"its client is gone":                        {nil, []json.RawMessage{fakeCostStateExit(conv)}, false},
		"its handoff failed":                        {failedHandoffEntries(t, conv, at(10)), nil, true},
		"it goes on with its turn":                  {fakeHandoffRequestEntries(conv, at(10)), ends(conv, "tool_use", 30), false},
		"it finished the turn":                      {fakeHandoffRequestEntries(conv, at(10)), ends(conv, "end_turn", 30), true},
		"its turn broke off":                        {fakeHandoffRequestEntries(conv, at(10)), ends(conv, "stop_sequence", 30), true},
		"it finished a turn before it got the line": {append(fakeHandoffRequestEntries(conv, at(10)), ends(conv, "end_turn", 18)...), nil, false},
		"another conversation finished a turn":      {fakeHandoffRequestEntries(conv, at(10)), ends("conversation-2", "end_turn", 30), false},
	} {
		for kind, entry := range given {
			t.Run(name+"/"+kind, func(t *testing.T) {
				var messages []json.RawMessage
				for _, part := range [][]json.RawMessage{early, tc.before, {entry}, tc.after} {
					messages = append(messages, part...)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("peek") == "true" {
						_ = json.NewEncoder(w).Encode(map[string]string{"last_output": emptyInputLine})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "one", "format": "raw", "messages": messages})
				}))
				defer srv.Close()
				g := &companyGateway{cfg: config{gcAPIBase: srv.URL, cityName: "test-city", cityPath: t.TempDir()}, now: func() time.Time { return at(300) }}
				for how, typedAt := range map[string]time.Time{"typed": noon, "its post has no known end": {}} {
					got, _, err := g.findLine(&IngressReceipt{ID: id}, TargetDelivery{Session: "one", PostedAt: noon, FirstPostAt: noon, TypedAt: typedAt})
					want := lineUnproven // neither delivered nor absent
					if tc.landed {
						want = lineLanded
					}
					if got != want {
						t.Errorf("%s: got %d (%v), want %d", how, got, err, want)
					}
				}
			})
		}
	}
}

// The conversation on its way out began after the post, and gc's queue has a copy
// of the line too. Neither is a reason for another post into that conversation.
func TestLineHandedOverOnTheWayOutIsNotPostedPastTheQueue(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", queued), func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			h := newPersonRetryHarness(t, srv.URL, gc)
			gc.leave()
			origin := h.say(t, answeredLine)
			h.advance(time.Second)
			gc.handoff(h.now())
			gc.set(func() {
				gc.working, gc.leaves = true, h.now()
				gc.toolHooks = append(gc.toolHooks, hookOutput{at: h.now().Add(6 * time.Second), shown: gcToolContext(strings.TrimSpace(gc.posts[0]))})
			})
			if queued {
				dir := filepath.Join(h.gw.cfg.cityPath, ".gc", "nudges")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"pending":[{"message":`+quoteJSON(gc.posts[0])+`}]}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 10; i++ {
				h.sweepAfter(time.Minute)
			}
			if posts, _ := gc.counts(); posts != 1 || h.status(t, origin) == ingressStatusDelivered {
				t.Fatalf("posts=%d status=%q, want 1 and not delivered", posts, h.status(t, origin))
			}
		})
	}
}

// T2. The company road from the post to the next conversation. The turn that got
// the line takes a quarter of an hour, and then the session is another one's, or
// the turn ends after all.
func TestCompanyLineHandedOverOnTheWayOutGoesToTheNextConversation(t *testing.T) {
	for _, s := range personSurfaces {
		for _, finishes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/finishes=%t", s.name, finishes), func(t *testing.T) {
				gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
				h := openPersonSurface(t, s, gc, srv.URL)
				h.looks, h.gw.assumeRead = true, false
				mails, acks := &noticeSpy{}, &ackSpy{}
				h.watchNotices(mails, acks)
				h.gw.reactHookTok = func(_, method, channel, ts, name string) ackOutcome { return acks.react(method, channel, ts, name) }
				mustStand := func(when, status string, posts int) {
					t.Helper()
					receipts, err := h.receipts.List()
					if err != nil || len(receipts) != 1 || (receipts[0].Status == ingressStatusDelivered) != (status == ingressStatusDelivered) {
						t.Fatalf("%s: receipts = %+v, err=%v, want one, %s", when, receipts, err, status)
					}
					if got, _ := gc.counts(); got != posts {
						t.Fatalf("%s: posted %d times, want %d", when, got, posts)
					}
				}

				gc.typedAway(1) // gc keeps the line while the session writes its handoff
				gc.set(func() { gc.leaves = h.now().Add(-2 * time.Second) })
				h.sayOn(t, s, answeredLine)
				h.advance(4 * time.Second)
				gc.handOver(h.now())
				for i := 0; i < 15; i++ {
					h.sweepAfter(time.Minute)
					mustStand("on its way out", ingressStatusRouting, 1)
				}
				if sent := mails.all(); len(sent) != 0 {
					t.Errorf("%d mail(s) about a line that a conversation was given, the first: %s", len(sent), sent[0].Subject)
				}
				if got := signs(acks); len(got) != 0 {
					t.Errorf("warning signs = %v, want none", got)
				}

				want := 1
				if finishes {
					gc.endTurn(h.now())
				} else {
					want = 2
					gc.handoff(h.now())
					gc.set(func() { gc.working = false })
				}
				for i := 0; i < 4; i++ {
					h.sweepAfter(30 * time.Second)
				}
				mustStand("after it", ingressStatusDelivered, want)
				for i := 0; i < 20; i++ {
					h.sweepAfter(time.Minute)
				}
				mustStand("later", ingressStatusDelivered, want)
				if _, landed := gc.counts(); landed != want-1 {
					t.Errorf("the next conversation was given %d copies, want %d", landed, want-1)
				}
				if sent := mails.all(); len(sent) != 0 {
					t.Errorf("%d mail(s), want none", len(sent))
				}
			})
		}
	}
}

// T3. The same on the mention-only road.
func TestMentionOnlyLineHandedOverOnTheWayOutGoesToTheNextConversation(t *testing.T) {
	for _, finishes := range []bool{false, true} {
		t.Run(fmt.Sprintf("finishes=%t", finishes), func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			l.gc.typedAway(1)
			l.gc.set(func() { l.gc.leaves = l.clock.now().Add(-2 * time.Second) })
			in := l.line(answeredLine)
			o := l.first(in)
			l.clock.sleep(l.cfg, 4*time.Second)
			l.gc.handOver(l.clock.now())
			o = l.goOn(o, in, 15, time.Minute)
			l.mustBeOpen(t, "on its way out", o)
			if posts, _ := l.gc.counts(); posts != 1 {
				t.Fatalf("posted %d times into the same conversation, want 1", posts)
			}
			if sent := l.mails.all(); len(sent) != 0 {
				t.Errorf("%d mail(s) about a line that a conversation was given, the first: %s", len(sent), sent[0].Subject)
			}
			mentionOnlyFailures.mu.Lock()
			signed := len(mentionOnlyFailures.m)
			mentionOnlyFailures.mu.Unlock()
			if signed != 0 {
				t.Error("the line carries the warning sign")
			}

			want := 1
			if finishes {
				l.gc.endTurn(l.clock.now())
			} else {
				want = 2
				l.gc.handoff(l.clock.now())
				l.gc.set(func() { l.gc.working = false })
			}
			o = l.goOn(o, in, 6, time.Minute)
			if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != want || landed != want-1 {
				t.Fatalf("delivered=%d posts=%d landed=%d, want 1, %d and %d", len(o.delivered), posts, landed, want, want-1)
			}
		})
	}
}

// A post with no known end can have reached gc, whose hook then gives the line in
// a conversation on its way out. That is no end of the line either: ten minutes
// pass and nobody is told that it is lost.
func TestLineWithNoKnownEndHandedOverOnTheWayOutStaysOpen(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	mails, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(mails, acks)
	gc.set(func() { gc.working, gc.leaves = true, h.now().Add(-2*time.Second) })
	origin := h.say(t, answeredLine)
	gc.set(func() {
		gc.toolHooks = append(gc.toolHooks, hookOutput{at: h.now(), shown: gcToolContext(strings.TrimSpace(gc.posts[0]))})
	})
	for i := 0; i < 20; i++ {
		h.sweepAfter(time.Minute)
	}
	if td := h.target(t, origin); td.Status != companyTargetPending || len(mails.all()) != 0 || len(signs(acks)) != 0 {
		t.Fatalf("company road: target = %+v, %d mail(s), signs %v, want an open line and none", td, len(mails.all()), signs(acks))
	}
	gc.handoff(h.now())
	gc.set(func() { gc.working = false })
	for i := 0; i < 4; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("company road: posts=%d landed=%d status=%q, want 2, 1 and delivered", posts, landed, h.status(t, origin))
	}

	l := newOpenLane(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return ""
	})
	l.gc.set(func() { l.gc.working, l.gc.leaves = true, l.clock.now().Add(-2*time.Second) })
	in := l.line(answeredLine)
	o := l.first(in)
	l.gc.set(func() {
		l.gc.toolHooks = append(l.gc.toolHooks, hookOutput{at: l.clock.now(), shown: gcToolContext(strings.TrimSpace(l.gc.posts[0]))})
	})
	o = l.goOn(o, in, 20, time.Minute)
	l.mustBeOpen(t, "mention-only road, on its way out", o)
	if sent := l.mails.all(); len(sent) != 0 {
		t.Errorf("mention-only road: %d mail(s), the first: %s", len(sent), sent[0].Subject)
	}
	l.gc.handoff(l.clock.now())
	l.gc.set(func() { l.gc.working = false })
	o = l.goOn(o, in, 6, time.Minute)
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 2 || landed != 1 {
		t.Fatalf("mention-only road: delivered=%d posts=%d landed=%d, want 1, 2 and 1", len(o.delivered), posts, landed)
	}
}

// The line waits for its post to a second conversation, and gc's own copy comes
// first: the hook gives it there, on the way out. The line is not posted beside
// that copy. A third conversation gets it, once.
func TestLineThatWaitsForItsPostAndIsHandedOverOnTheWayOut(t *testing.T) {
	refuse := func(n int, _, _ string) string {
		if n == 2 {
			return refusedHooksRunning
		}
		return ""
	}
	// second begins the conversation that refuses the post and gets gc's copy.
	second := func(gc *pasteGC, now time.Time) {
		gc.handoff(now)
		gc.set(func() { gc.working = true })
	}
	copied := func(gc *pasteGC, now time.Time) {
		gc.set(func() {
			gc.leaves = now.Add(-10 * time.Second)
			gc.toolHooks = append(gc.toolHooks, hookOutput{at: now, shown: gcToolContext(strings.TrimSpace(gc.posts[0]))})
		})
	}

	gc, srv := newPasteGC(t, refuse)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	origin := h.say(t, answeredLine)
	h.advance(time.Minute)
	second(gc, h.now())
	h.sweepAfter(30 * time.Second)
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("company road: %d posts before gc's copy, want 2", posts)
	}
	copied(gc, h.now())
	for i := 0; i < 6; i++ {
		h.sweepAfter(time.Minute)
		if posts, _ := gc.counts(); posts != 2 || h.status(t, origin) == ingressStatusDelivered {
			t.Fatalf("company road, on its way out: posts=%d status=%q, want 2 and not delivered", posts, h.status(t, origin))
		}
	}
	gc.handoff(h.now())
	gc.set(func() { gc.working = false })
	for i := 0; i < 4; i++ {
		h.sweepAfter(30 * time.Second)
	}
	if posts, landed := gc.counts(); posts != 3 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("company road: posts=%d landed=%d status=%q, want 3, 1 and delivered", posts, landed, h.status(t, origin))
	}

	l := newOpenLane(t, refuse)
	l.gc.leave()
	in := l.line(answeredLine)
	o := l.first(in)
	l.clock.sleep(l.cfg, time.Minute)
	second(l.gc, l.clock.now())
	for i := 0; i < 4; i++ {
		if posts, _ := l.gc.counts(); posts == 2 {
			break
		}
		o = l.goOn(o, in, 1, 30*time.Second)
	}
	copied(l.gc, l.clock.now())
	again := func(n int, d time.Duration) {
		for i := 0; i < n && len(o.uncertain)+len(o.failed) > 0; i++ {
			l.clock.sleep(l.cfg, d)
			open := append(o.uncertain, o.failed...)
			o.uncertain, o.failed = nil, nil
			o.add(deliverMentionOnlyOutcomes(l.cfg, open, in, l.lane))
		}
	}
	again(6, time.Minute)
	if posts, _ := l.gc.counts(); posts != 2 || len(o.delivered) != 0 {
		t.Fatalf("mention-only road, on its way out: posts=%d delivered=%d, want 2 and 0", posts, len(o.delivered))
	}
	l.gc.handoff(l.clock.now())
	l.gc.set(func() { l.gc.working = false })
	again(6, time.Minute)
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 3 || landed != 1 {
		t.Fatalf("mention-only road: delivered=%d posts=%d landed=%d, want 1, 3 and 1", len(o.delivered), posts, landed)
	}
}

// T6. What the ended conversation did with the line decides, by the look into its
// file: without an answer in Slack the line goes to the next conversation, with one
// it stays settled. That a look fell between the hand-over and the handoff changes
// nothing.
func TestLineHandedOverOnTheWayOutIsSettledOnlyByAnAnswer(t *testing.T) {
	for _, way := range []struct {
		name   string
		posts  int
		ending func(text string) []map[string]any
	}{
		{"it did nothing more", 2, func(string) []map[string]any { return nil }},
		{"it answered in Slack", 1, func(text string) []map[string]any {
			return ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(text)[1]+" --body-file answer.md", slackReceipt)
		}},
	} {
		for _, looked := range []bool{false, true} {
			for _, s := range personSurfaces {
				t.Run(fmt.Sprintf("%s/looked=%t/%s", way.name, looked, s.name), func(t *testing.T) {
					gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
					h := openPersonSurface(t, s, gc, srv.URL)
					h.looks, h.gw.assumeRead = true, false
					gc.projects = t.TempDir()
					h.gw.cfg.claudeProjectsDir = gc.projects
					gc.typedAway(1)
					gc.set(func() { gc.leaves = h.now().Add(-2 * time.Second) })
					h.sayOn(t, s, answeredLine)
					h.advance(4 * time.Second)
					gc.handOver(h.now())
					if looked {
						h.sweepAfter(30 * time.Second)
					}
					gc.ending = way.ending(gc.posts[0])
					h.advance(5 * time.Second)
					gc.handoff(h.now())
					gc.set(func() { gc.working = false })
					for i := 0; i < 10; i++ {
						h.sweepAfter(30 * time.Second)
					}
					if posts, landed := gc.counts(); posts != way.posts || landed != way.posts-1 {
						t.Errorf("posts=%d landed=%d, want %d and %d", posts, landed, way.posts, way.posts-1)
					}
					receipts, err := h.receipts.List()
					if err != nil || len(receipts) != 1 || receipts[0].Status != ingressStatusDelivered {
						t.Errorf("receipts = %+v, err=%v, want one, delivered", receipts, err)
					}
				})
			}
			t.Run(fmt.Sprintf("%s/looked=%t/mention-only", way.name, looked), func(t *testing.T) {
				l := newOpenLane(t, func(int, string, string) string { return "" })
				l.gc.projects = t.TempDir()
				l.cfg.claudeProjectsDir = l.gc.projects
				l.gc.typedAway(1)
				l.gc.set(func() { l.gc.leaves = l.clock.now().Add(-2 * time.Second) })
				in := l.line(answeredLine)
				o := l.first(in)
				l.clock.sleep(l.cfg, 4*time.Second)
				l.gc.handOver(l.clock.now())
				if looked {
					o = l.goOn(o, in, 1, 30*time.Second)
				}
				l.gc.ending = way.ending(l.gc.posts[0])
				l.gc.handoff(l.clock.now().Add(time.Second))
				l.gc.set(func() { l.gc.working = false })
				o = l.goOn(o, in, 6, 30*time.Second)
				if posts, _ := l.gc.counts(); posts != way.posts || len(o.delivered) != 1 {
					t.Errorf("posted %d times and delivered %d, want %d and 1", posts, len(o.delivered), way.posts)
				}
			})
			// gc's own inbound road, whose observer looks every five seconds.
			t.Run(fmt.Sprintf("%s/looked=%t/inbound", way.name, looked), func(t *testing.T) {
				const seat, before, after = "session-of-the-seat", "conversation-before", "conversation-after"
				const delivery = `{"receipt_id":"ir-tool-call","status":"pending","members":[{"session_id":"` + seat + `","status":"pending","delivered_bytes":0,"expected_bytes":120,"error":"waits for the session's next tool call; do not resend"}]}`
				rig := &answeredRig{t: t, dir: t.TempDir(), projects: t.TempDir(), channel: "DTEST01", ts: "1767348000.000100"}
				rig.now = time.Date(2026, 1, 2, 10, 0, 1, 0, time.UTC)
				rig.city = newFakeHandoffCity(seat, before, func() time.Time { return rig.now })
				rig.city.inboundReceipts[rig.ts] = `{"delivery":` + delivery + `}`
				rig.city.pollResponses["ir-tool-call"] = `{"receipt_id":"ir-tool-call","state":"concluded","delivery":` + delivery + `}`
				srv := httptest.NewServer(rig.city.handler())
				t.Cleanup(srv.Close)
				rig.url = srv.URL
				rig.city.appendEntry(before, fakeUserEntry(before, "first", rig.now.Add(-time.Hour), "the first prompt"))
				rig.start(false)
				rig.cfg.coalescer.enqueue(rig.channel, examplePending(rig.channel, rig.ts, answeredLine))
				rig.cfg.coalescer.flushAheadOf(rig.channel, "")
				rig.pass(10*time.Second, 5*time.Second)

				for _, e := range fakeHandoffRequestEntries(before, rig.now) {
					rig.city.appendEntry(before, e)
				}
				given := gcToolContext(fakeExtmsgReminder(rig.channel, "Example Person", rig.city.extmsgPosts[0].Text, rig.ts, ""))
				rig.city.appendEntry(before, inConversation(t, before, toolHookEntry(t, "given", rig.now.Add(6*time.Second), "PostToolUse", given)))
				if looked {
					rig.pass(20*time.Second, 5*time.Second)
				}
				if way.posts == 1 {
					for _, e := range ranEntries("gc slack reply-current --conversation-id DTEST01 --turn-ts "+rig.ts+" --no-thread --body-file answer.md", slackReceipt) {
						rig.city.appendEntry(before, inConversation(t, before, mustMarshalRaw(e)))
					}
				}
				rig.now = rig.now.Add(3 * time.Second)
				rig.handOff(before, after)
				rig.pass(4*time.Minute, 5*time.Second)
				rig.pass(45*time.Minute, time.Minute)
				again := len(rig.city.extmsgPosts) + len(rig.city.sessionDirectPosts)
				told := rig.lost + rig.unseen
				if way.posts == 1 && (again != 1 || told != 0) {
					t.Errorf("posted %d times, %d mail(s), want 1 and none: the line is answered", again, told)
				}
				if way.posts == 2 && again == 1 && told == 0 {
					t.Error("nobody has the line and nobody was told")
				}
			})
		}
	}
}

// A line that waits for a tool call outlives its conversation, and the hook of the
// next one gives it. When that one leaves too, it is the one that is asked what
// became of the line, not the one that the line was typed to.
func TestTheConversationThatWasHandedOverTheLineOnTheWayOutIsAsked(t *testing.T) {
	for _, answers := range []bool{false, true} {
		want := 2
		var ending []map[string]any
		reply := func(text string) []map[string]any {
			return ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(text)[1]+" --body-file answer.md", slackReceipt)
		}
		if answers {
			want = 1
		}
		t.Run(fmt.Sprintf("room/answers=%t", answers), func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			h := newPersonRetryHarness(t, srv.URL, gc)
			gc.projects = t.TempDir()
			h.gw.cfg.claudeProjectsDir = gc.projects
			gc.typedAway(1)
			origin := h.say(t, answeredLine)
			take := putBeforeToolCall(t, h.gw.cfg.cityPath, gc.sessions[0], gc.posts[0])
			waiting := gc.queued // the waiting file outlives the conversation
			h.sweepAfter(time.Minute)
			gc.handoff(h.now())
			gc.set(func() { gc.working, gc.leaves, gc.queued = true, h.now().Add(20*time.Second), waiting })
			h.advance(30 * time.Second)
			take()
			gc.handOver(h.now())
			h.sweepAfter(30 * time.Second)
			if answers {
				ending = reply(gc.posts[0])
			}
			gc.set(func() { gc.ending = ending })
			gc.handoff(h.now())
			gc.set(func() { gc.working = false })
			for i := 0; i < 6; i++ {
				h.sweepAfter(30 * time.Second)
			}
			if posts, _ := gc.counts(); posts != want || h.status(t, origin) != ingressStatusDelivered {
				t.Fatalf("posts=%d status=%q, want %d and delivered", posts, h.status(t, origin), want)
			}
		})
		t.Run(fmt.Sprintf("mention-only/answers=%t", answers), func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			l.gc.projects = t.TempDir()
			l.cfg.claudeProjectsDir = l.gc.projects
			l.gc.typedAway(1)
			in := l.line(answeredLine)
			o := l.first(in)
			take := putBeforeToolCall(t, l.cfg.cityPath, "mayor-session", l.gc.posts[0])
			waiting := l.gc.queued
			o = l.goOn(o, in, 1, time.Minute)
			l.gc.handoff(l.clock.now())
			l.gc.set(func() { l.gc.working, l.gc.leaves, l.gc.queued = true, l.clock.now().Add(20*time.Second), waiting })
			l.clock.sleep(l.cfg, 30*time.Second)
			take()
			l.gc.handOver(l.clock.now())
			o = l.goOn(o, in, 1, 30*time.Second)
			if answers {
				ending = reply(l.gc.posts[0])
			}
			l.gc.set(func() { l.gc.ending = ending })
			l.gc.handoff(l.clock.now())
			l.gc.set(func() { l.gc.working = false })
			o = l.goOn(o, in, 6, 30*time.Second)
			if posts, _ := l.gc.counts(); posts != want || len(o.delivered) != 1 {
				t.Fatalf("posts=%d delivered=%d, want %d and 1", posts, len(o.delivered), want)
			}
		})
	}
}
