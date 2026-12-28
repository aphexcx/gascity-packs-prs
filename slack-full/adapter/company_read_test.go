package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// "Delivered" means that a turn of the seat was given the line, not that gc
// typed it (gp-stu6i). gc names a seat's session by one record that outlives
// every handoff, so its success does not say that anybody was there to read.
// These tests play a seat whose record stays and whose conversations change.

// typedOnly makes gc answer success for a post whose text nobody reads: it
// stands in the live conversation's input queue, or went to a pane between two
// conversations. The transcript does not show it.
func typedOnly(gc *pasteGC, n ...int) {
	gc.unread = func(post int) bool {
		if len(n) == 0 {
			return true
		}
		for _, p := range n {
			if p == post {
				return true
			}
		}
		return false
	}
}

// typedAway puts the n-th post into the queue of a turn that goes on.
func (gc *pasteGC) typedAway(n int) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	gc.working = true
	gc.unread = func(post int) bool { return post == n }
}

func (h *personRetryHarness) mustNotBeDelivered(t *testing.T, when string, origins ...ReceiptOrigin) {
	t.Helper()
	for _, origin := range origins {
		if got := h.status(t, origin); got == ingressStatusDelivered {
			t.Fatalf("%s: on record as delivered, and no turn was given the line", when)
		}
	}
}

// (a) A line sent between two conversations of a seat, to which gc answered
// success, is given to the next one, before a newer line, and once.
func TestLineSentBetweenTwoSessionsReachesTheNext(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	older := h.say(t, "the line of the night")
	h.mustNotBeDelivered(t, "at once after gc's success", older)
	h.sweepAfter(2 * time.Minute)
	h.mustNotBeDelivered(t, "before the next session", older)

	gc.handoff(h.now())
	h.advance(time.Second)
	newer := h.say(t, "a newer line")
	for i := 0; i < 10; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, older); got != ingressStatusDelivered {
		t.Fatalf("the older line = %q, want delivered", got)
	}
	if got := h.status(t, newer); got != ingressStatusDelivered {
		t.Fatalf("the newer line = %q, want delivered", got)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.landed) != 2 || !strings.Contains(gc.landed[0], "the line of the night") || !strings.Contains(gc.landed[1], "a newer line") {
		t.Fatalf("the next session was given %d lines, want the older and then the newer:\n%s", len(gc.landed), strings.Join(gc.landed, "\n---\n"))
	}
}

// (b) A line that stands only in a live session's input queue is not delivered
// and is not typed a second time, however long the turn is. It is delivered
// once the turn ends and the line is read.
func TestLineInTheInputQueueIsNotDelivered(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	typedOnly(gc)
	gc.working = true
	origin := h.say(t, "are you there")
	for i := 0; i < 45; i++ {
		h.sweepAfter(time.Minute)
		h.mustNotBeDelivered(t, "in the middle of the turn", origin)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("typed %d times behind the same turn, want 1", posts)
	}
	gc.readQueue(h.now())
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("after the turn ended and the line was read: %q", got)
	}
	if posts, landed := gc.counts(); posts != 1 || landed != 1 {
		t.Fatalf("posts=%d landed=%d, want 1 and 1", posts, landed)
	}
}

// (b) A session that ends with lines in its queue leaves them to the next one:
// in their order, before a newer line, and once.
func TestQueuedLinesOfAnEndedSessionGoToTheNext(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	typedOnly(gc, 1, 2)
	gc.working = true
	one := h.say(t, "line one")
	h.advance(time.Second)
	two := h.say(t, "line two")
	h.sweepAfter(12 * time.Minute)
	h.mustNotBeDelivered(t, "before the handoff", one, two)

	gc.handoff(h.now())
	gc.working = false
	h.advance(time.Second)
	three := h.say(t, "line three")
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	for name, origin := range map[string]ReceiptOrigin{"one": one, "two": two, "three": three} {
		if got := h.status(t, origin); got != ingressStatusDelivered {
			t.Errorf("line %s = %q, want delivered", name, got)
		}
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	var order []string
	for _, text := range gc.landed {
		for _, name := range []string{"one", "two", "three"} {
			if strings.Contains(text, "line "+name) {
				order = append(order, name)
			}
		}
	}
	if strings.Join(order, " ") != "one two three" {
		t.Fatalf("the next session was given %v, want one two three", order)
	}
}

// Claude keeps typed lines in a queue the transcript does not show. That a tool
// answered after a line was typed does not say that the queue was emptied: when
// the seat's own start line stands at its head, nothing behind it is read
// before the first turn ends. The end of the turn says so, and a queued line
// that was given to the model later.
func TestWhatShowsThatTheInputQueueWasRead(t *testing.T) {
	at := time.Date(2026, 11, 10, 20, 0, 0, 0, time.UTC)
	entry := func(minutes int, fields map[string]any) json.RawMessage {
		fields["timestamp"] = at.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano)
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	assistant := func(minutes int, stop string) json.RawMessage {
		return entry(minutes, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "stop_reason": stop}})
	}
	toolResult := func(minutes int) json.RawMessage {
		return entry(minutes, map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": "done"}}}})
	}
	queued := func(minutes int) json.RawMessage {
		return entry(minutes, map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": "another line"}})
	}
	settled := at.Add(10 * time.Minute)
	for _, tc := range []struct {
		name string
		log  []json.RawMessage
		now  int // seconds
		read bool
	}{
		{"tools answer in a turn that goes on", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), assistant(13, "tool_use"), toolResult(14), assistant(15, "tool_use")}, 9999, false},
		{"the turn ended", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), assistant(13, "end_turn")}, 14 * 60, true},
		{"the turn ended just now", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), assistant(13, "end_turn")}, 13*60 + 20, false},
		{"the next turn began", []json.RawMessage{assistant(0, "tool_use"), assistant(13, "end_turn"), toolResult(14), assistant(14, "tool_use")}, 9999, false},
		{"the next turn ended too", []json.RawMessage{assistant(0, "tool_use"), assistant(13, "end_turn"), assistant(14, "end_turn")}, 14 * 60, true},
		{"a queued line was given later", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), queued(12), assistant(13, "tool_use")}, 9999, true},
		{"a queued line was given before", []json.RawMessage{queued(5), assistant(6, "tool_use"), toolResult(12), assistant(13, "tool_use")}, 9999, false},
	} {
		if got := sessionReadItsInput(tc.log, settled, at.Add(time.Duration(tc.now)*time.Second)); got != tc.read {
			t.Errorf("%s: read = %v, want %v", tc.name, got, tc.read)
		}
	}
}

// (c) A line no turn has read five minutes after it came in is told about in one
// mail to the mayor, also when the adapter starts anew. The mail tells a line that
// waits behind a live session's turn from one that no session has. Only the
// second kind gets the warning sign.
func TestUnreadLineIsOneMailToTheMayor(t *testing.T) {
	for name, tc := range map[string]struct {
		arm         func(gc *pasteGC)
		says, never string
		signs       int
	}{
		"in a live session's queue": {func(gc *pasteGC) { typedOnly(gc); gc.working = true }, "waits in the input queue", "no live session", 0},
		"between two sessions":      {func(gc *pasteGC) { gc.leave() }, "no live session is known to have it", "waits in the input queue", 1},
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			tc.arm(gc)
			h := newPersonRetryHarness(t, srv.URL, gc)
			spy, acks := &noticeSpy{}, &ackSpy{}
			watch := func() {
				h.watchNotices(spy, acks)
				h.gw.cfg.companyLateLineReaders = map[string]string{"*": "mayor"}
			}
			watch()
			origin := h.say(t, "are you there")
			for i := 0; i < 9; i++ {
				h.sweepAfter(30 * time.Second)
			}
			if sent := spy.all(); len(sent) != 0 {
				t.Fatalf("%d mail(s) before five minutes, want none", len(sent))
			}
			for i := 0; i < 3; i++ {
				h.sweepAfter(30 * time.Second)
			}
			sent := spy.all()
			if len(sent) != 1 || sent[0].To != "mayor" || !sent[0].Wake {
				t.Fatalf("mails = %+v, want one that wakes the mayor", sent)
			}
			for _, want := range []string{origin.ChannelID, origin.TS, tc.says} {
				if !strings.Contains(sent[0].Body, want) {
					t.Errorf("the mail does not say %q:\n%s", want, sent[0].Body)
				}
			}
			if strings.Contains(sent[0].Body, tc.never) || strings.Contains(sent[0].Body, "are you there") {
				t.Errorf("the mail says %q or repeats the line's text:\n%s", tc.never, sent[0].Body)
			}

			h.reopen(t, srv.URL, 4)
			h.gw.now, h.gw.cfg.cityPath = h.now, t.TempDir()
			watch()
			if err := h.gw.recoverPending(); err != nil {
				t.Fatal(err)
			}
			h.openBarrier()
			h.wait()
			for i := 0; i < 20; i++ {
				h.sweepAfter(time.Minute)
			}
			if n := len(spy.all()); n != 1 {
				t.Fatalf("%d mails after a restart and twenty more minutes, want still 1", n)
			}
			if got := signs(acks); len(got) != tc.signs {
				t.Fatalf("warning signs = %v, want %d", got, tc.signs)
			}
			h.mustNotBeDelivered(t, "at the end", origin)
		})
	}
}

// A line gc refused for some minutes and then typed is not told about before the
// session had a moment to show it.
func TestLineTypedLateHasAMomentToBeRead(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	typedOnly(gc)
	gc.working = true
	h := newPersonRetryHarness(t, srv.URL, gc)
	r := &IngressReceipt{ID: "in-x", ReceivedAt: h.now().Add(-time.Hour)}
	td := TargetDelivery{Session: "ollie-main", Kind: wakeKindTargeted, Status: companyTargetPending, PostedAt: h.now(), TypedAt: h.now(), RetryAt: h.now()}
	r.Targets = map[string]TargetDelivery{"a": td}
	if due, late := lateTargets(r, h.now().Add(10*time.Second)); len(due) != 0 || late {
		t.Errorf("ten seconds after it was typed: due = %d, late = %t, want nobody told and no sign", len(due), late)
	}
	if due, _ := lateTargets(r, h.now().Add(2*time.Minute)); len(due) != 1 {
		t.Errorf("two minutes after it was typed: due = %d, want 1", len(due))
	}
}

// Some agents keep no transcript gc can serve. Nobody can see there whether a
// line was read, so after two minutes gc's word stands, as it did before: no line
// is typed twice and nobody is mailed about each of them.
func TestLineForASessionWithoutATranscriptKeepsGCsWord(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.transcript, gc.provider = "none", "example-agent"
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy := &noticeSpy{}
	h.gw.sendLateNotice = spy.send
	origin := h.say(t, "are you there")
	h.mustNotBeDelivered(t, "before the look had its time", origin)
	for i := 0; i < 14; i++ {
		h.sweepAfter(30 * time.Second)
	}
	posts, _ := gc.counts()
	if got := h.status(t, origin); got != ingressStatusDelivered || posts != 1 || len(spy.all()) != 0 {
		t.Fatalf("status=%q posts=%d mails=%d, want delivered on gc's word, one post and no mail", got, posts, len(spy.all()))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.transcript, l.gc.provider = "none", "example-agent"
	in := l.line("are you there")
	o := l.goOn(l.first(in), in, 14, 30*time.Second)
	if posts, _ := l.gc.counts(); len(o.delivered) != 1 || posts != 1 || len(l.mails.all()) != 0 {
		t.Fatalf("mention-only road: delivered=%d posts=%d mails=%d, want 1, 1 and 0", len(o.delivered), posts, len(l.mails.all()))
	}
}

// A live session can stop writing its transcript and work on for a day. Such a
// transcript looks like that of an idle session that never got the line. It
// proves nothing: the line is typed once, one mail says what is known, and the
// next conversation gets it.
func TestLineIsNotTypedAgainWhenTheTranscriptStopped(t *testing.T) {
	const says = "transcript has no entry since"
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.stopped = true
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy := &noticeSpy{}
	h.gw.sendLateNotice = spy.send
	origin := h.say(t, "are you there")
	for i := 0; i < 40; i++ {
		h.sweepAfter(time.Minute)
	}
	h.mustNotBeDelivered(t, "with a transcript that stopped", origin)
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("typed %d times into a live session, want 1", posts)
	}
	if sent := spy.all(); len(sent) != 1 || !strings.Contains(sent[0].Body, says) {
		t.Fatalf("mails = %+v, want one that says %q", sent, says)
	}
	gc.handoff(h.now())
	for i := 0; i < 4; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 2 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d status=%q, want the next conversation to get it once", posts, h.status(t, origin))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.stopped = true
	in := l.line("are you there")
	o := l.goOn(l.first(in), in, 80, 30*time.Second)
	l.mustBeOpen(t, "mention-only road, with a transcript that stopped", o)
	if posts, _ := l.gc.counts(); posts != 1 {
		t.Fatalf("mention-only road: typed %d times into a live session, want 1", posts)
	}
	if sent := l.mails.all(); len(sent) != 1 || !strings.Contains(sent[0].Body, says) {
		t.Fatalf("mention-only road: mails = %+v, want one that says %q", sent, says)
	}
}

// gc's success can also say that it put the line into its own queue, which it
// does for a session that is being replaced. It once left a line there for seven
// hours and four conversations without one try. When gc missed a turn's end or a
// new conversation, the adapter posts the line itself, once for each conversation.
func TestLineThatGCLeavesInItsQueueIsPosted(t *testing.T) {
	const says = "stands in gc's own queue"
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.gw.sendLateNotice, h.gw.visibleAcks, h.gw.reactHook = spy.send, true, acks.react
	gc.leave()
	origin := h.say(t, "the line of the night")
	putInGCQueue(t, h.gw.cfg.cityPath, gc.posts[0])
	h.sweepAfter(time.Minute)
	gc.handoff(h.now())
	for i := 0; i < 2; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posted %d times while gc can still give the line to the new conversation, want 1", posts)
	}
	if calls, _ := acks.snapshot(); len(calls) != 0 {
		t.Fatalf("reactions = %v, want none: no session has the line", calls)
	}
	gc.typedAway(2) // its own post waits behind a turn, and gc's copy is still there
	for i := 0; i < 20; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("posted %d times, want 2: once for this conversation", posts)
	}
	h.mustNotBeDelivered(t, "behind the turn", origin)
	if sent := spy.all(); len(sent) != 1 {
		t.Fatalf("%d mails, want 1", len(sent))
	}
	gc.readQueue(h.now())
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d status=%q, want 2, 1 and delivered", posts, landed, h.status(t, origin))
	}

	// While nobody is there it stays in gc's queue, and the mail says so.
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	in := l.line("the line of the night")
	o := l.first(in)
	putInGCQueue(t, l.cfg.cityPath, l.gc.posts[0])
	o = l.goOn(o, in, 20, 30*time.Second)
	if posts, _ := l.gc.counts(); posts != 1 {
		t.Fatalf("mention-only road: posted %d times with nobody there, want 1", posts)
	}
	if sent := l.mails.all(); len(sent) != 1 || !strings.Contains(sent[0].Body, says) {
		t.Fatalf("mention-only road: mails = %+v, want one that says %q", sent, says)
	}
	l.gc.handoff(l.clock.now())
	o = l.goOn(o, in, 4, 30*time.Second)
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 2 || landed != 1 {
		t.Fatalf("mention-only road: delivered=%d posts=%d landed=%d, want 1, 2 and 1", len(o.delivered), posts, landed)
	}
}

// An older line that cannot be moved to the next conversation, because a pasted
// text keeps standing in its input line, holds the newer ones for ten minutes of
// that conversation and not for a day.
func TestLineThatCannotMoveHoldsNewerOnesForAWhile(t *testing.T) {
	const pasted = "an answer\n────────────\n❯ [Pasted text #1 +20 lines]\n────────────\n"
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	h.say(t, "the older line")
	h.sweepAfter(time.Minute)
	gc.handoff(h.now())
	gc.pane = pasted
	h.advance(time.Second)
	newer := h.say(t, "the newer line")
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("%d posts, want the newer line to wait for the older one", posts)
	}
	for i := 0; i < 6; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, newer); got != ingressStatusDelivered {
		t.Fatalf("the newer line after thirteen minutes = %q, want delivered", got)
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	l.first(l.line("the older line"))
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	l.gc.pane = pasted
	in := l.line("the newer line")
	o := l.goOn(l.first(in), in, 14, 30*time.Second)
	l.mustBeOpen(t, "mention-only road, after seven minutes", o)
	if o = l.goOn(o, in, 12, 30*time.Second); len(o.delivered) != 1 {
		t.Fatalf("mention-only road: delivered=%d after thirteen minutes, want 1", len(o.delivered))
	}
}

// Claude writes a turn's end before it takes up what waits in its queue, and
// prompt hooks can run in between. A look in that gap must not take the line for
// lost: it would stand in the session twice.
func TestLookBetweenATurnsEndAndTheQueuedLine(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	origin := h.say(t, "are you there")
	for i := 0; i < 3; i++ {
		h.sweepAfter(time.Minute)
	}
	gc.endTurn(h.now())
	h.sweepAfter(10 * time.Second)
	h.sweepAfter(20 * time.Second)
	gc.readQueue(h.now())
	for i := 0; i < 5; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != 1 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d status=%q, want one post that landed", posts, landed, h.status(t, origin))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	in := l.line("are you there")
	o := l.goOn(l.first(in), in, 6, 30*time.Second)
	l.gc.endTurn(l.clock.now())
	o = l.goOn(o, in, 1, 20*time.Second)
	l.gc.readQueue(l.clock.now())
	o = l.goOn(o, in, 4, 30*time.Second)
	if posts, landed := l.gc.counts(); posts != 1 || landed != 1 || len(o.delivered) != 1 {
		t.Fatalf("mention-only road: posts=%d landed=%d delivered=%d, want 1, 1 and 1", posts, landed, len(o.delivered))
	}
}

// A line that a turn's end passed over is posted again, and says that the session
// may have it.
func TestLineATurnsEndPassedOverIsPostedAgain(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	origin := h.say(t, "are you there")
	h.sweepAfter(time.Minute)
	gc.mu.Lock()
	gc.queued = nil // the pane was cleared
	gc.mu.Unlock()
	gc.endTurn(h.now())
	for i := 0; i < 5; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d status=%q, want a second post that landed", posts, landed, h.status(t, origin))
	}
	if !strings.Contains(gc.landed[0], "You may have this already") {
		t.Errorf("the second copy does not say that there was one:\n%s", gc.landed[0])
	}
}

// Of a seat in another city gc's queue cannot be read. Its line still goes to the
// next conversation.
func TestLineForASeatInAnotherCityGoesToTheNextConversation(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.cfg.companyCityAPIs = map[string]string{"elsewhere": srv.URL}
	at := h.now()
	td := TargetDelivery{City: "elsewhere", Session: "seat-1", Kind: wakeKindTargeted, Status: companyTargetPending, Detail: companyDetailTyped,
		Attempts: 1, FirstPostAt: at, PostedAt: at, TypedAt: at, TypedInto: "conversation-1", RetryAt: at.Add(companyFirstLook)}
	r := &IngressReceipt{ID: "in-x", Status: ingressStatusRouting, ReceivedAt: at, Targets: map[string]TargetDelivery{"k": td},
		Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(at)}}
	h.advance(3 * time.Minute)
	if h.gw.resolveUnknownEnd(r, &td) {
		t.Fatal("posted again while the same conversation goes on")
	}
	gc.handoff(h.now())
	h.advance(time.Minute)
	if !h.gw.resolveUnknownEnd(r, &td) || !td.EarlierSession {
		t.Fatalf("not posted to the next conversation: %+v", td)
	}
}

// Between two conversations gc can serve a transcript without an entry, or none
// at all. The line is not delivered for that, and the next conversation gets it.
func TestLineSentWhileThereIsNoTranscriptReachesTheNextConversation(t *testing.T) {
	for _, state := range []string{"none", "unreadable"} {
		for _, gap := range []time.Duration{40 * time.Second, 4 * time.Minute} {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			h := newPersonRetryHarness(t, srv.URL, gc)
			gc.leave()
			gc.transcript = state
			origin := h.say(t, "the line of the night")
			for at := time.Duration(0); at < gap; at += 20 * time.Second {
				h.sweepAfter(20 * time.Second)
			}
			h.mustNotBeDelivered(t, state+", before the next conversation", origin)
			gc.mu.Lock()
			gc.transcript = ""
			gc.mu.Unlock()
			gc.handoff(h.now())
			for i := 0; i < 5; i++ {
				h.sweepAfter(time.Minute)
			}
			if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
				t.Errorf("transcript %s for %s: posts=%d landed=%d status=%q, want the next conversation to get it once", state, gap, posts, landed, h.status(t, origin))
			}
		}
	}
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	l.gc.transcript = "none"
	in := l.line("the line of the night")
	o := l.goOn(l.first(in), in, 6, 30*time.Second)
	l.mustBeOpen(t, "mention-only road, before the next conversation", o)
	l.gc.transcript = ""
	l.gc.handoff(l.clock.now())
	o = l.goOn(o, in, 4, 30*time.Second)
	if posts, landed := l.gc.counts(); posts != 2 || landed != 1 || len(o.delivered) != 1 {
		t.Errorf("mention-only road: posts=%d landed=%d delivered=%d, want 2, 1 and 1", posts, landed, len(o.delivered))
	}
}

// A post with no known end that woke the seat can stand in the queue of the
// conversation it began. It is not posted again behind that one's first turn.
func TestPostThatBeganTheConversationIsNotRepeatedBehindItsTurn(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.silent = func(n int) bool { return n == 1 }
	gc.typedAway(1)
	gc.began = h.now().Add(20 * time.Second) // gc started the seat for it
	origin := h.say(t, "are you there")
	for i := 0; i < 9; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("typed %d times behind the first turn, want 1", posts)
	}
	gc.readQueue(h.now())
	gc.endTurn(h.now())
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
}

// putInGCQueue makes texts the whole of gc's own queue.
func putInGCQueue(t *testing.T, city string, texts ...string) {
	t.Helper()
	var pending []any
	for _, text := range texts {
		pending = append(pending, map[string]any{"message": text})
	}
	data, _ := json.Marshal(map[string]any{"pending": pending})
	if err := os.MkdirAll(filepath.Join(city, ".gc", "nudges"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(city, ".gc", "nudges", "state.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// gc can answer the post past its queue as it did the first: yes, and into the
// queue. A conversation gets one such post, however many turns it ends, and the
// line is told about once.
func TestLineThatGCQueuesAgainIsNotPostedAtEveryLook(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy := &noticeSpy{}
	h.gw.sendLateNotice = spy.send
	typedOnly(gc)
	origin := h.say(t, "the line of the night")
	for i := 0; i < 30; i++ {
		gc.mu.Lock()
		texts := append([]string(nil), gc.posts...)
		gc.mu.Unlock()
		putInGCQueue(t, h.gw.cfg.cityPath, texts...)
		gc.endTurn(h.now())
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("%d posts in half an hour of one conversation, want 2", posts)
	}
	if got := h.status(t, origin); got != ingressStatusRouting || len(spy.all()) != 1 {
		t.Fatalf("status=%q mails=%d, want the line kept and one mail", got, len(spy.all()))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	typedOnly(l.gc)
	in := l.line("the line of the night")
	o := l.first(in)
	for i := 0; i < 30; i++ {
		l.gc.mu.Lock()
		texts := append([]string(nil), l.gc.posts...)
		l.gc.mu.Unlock()
		putInGCQueue(t, l.cfg.cityPath, texts...)
		l.gc.endTurn(l.clock.now())
		o = l.goOn(o, in, 3, 30*time.Second)
	}
	l.mustBeOpen(t, "mention-only road", o)
	if posts, _ := l.gc.counts(); posts != 2 || len(l.mails.all()) != 1 {
		t.Fatalf("mention-only road: %d posts and %d mails in three quarters of an hour, want 2 and 1", posts, len(l.mails.all()))
	}
}

// A seat that showed a conversation of Claude Code before is one, whatever its
// provider is called, and a provider without a name says nothing.
func TestSeatWithAnotherProviderNameIsNotTakenForOneWithoutATranscript(t *testing.T) {
	for _, name := range []string{"opus-example", "-"} {
		gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
		gc.provider = name
		h := newPersonRetryHarness(t, srv.URL, gc)
		if name != "-" {
			h.say(t, "an earlier line")
		}
		gc.leave()
		gc.transcript = "none"
		h.advance(time.Second)
		origin := h.say(t, "the line of the night")
		for i := 0; i < 4; i++ {
			h.sweepAfter(time.Minute)
		}
		h.mustNotBeDelivered(t, "provider "+name, origin)
	}
}

// A look that cannot read the transcript says nothing about who has the line.
func TestFailedLookLeavesALiveSessionItsLine(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.typedAway(1)
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "are you there")
	h.sweepAfter(4 * time.Minute)
	gc.mu.Lock()
	gc.transcript = "unreadable"
	gc.mu.Unlock()
	h.sweepAfter(2 * time.Minute)
	if sent := spy.all(); len(sent) != 1 || !strings.Contains(sent[0].Body, "waits in the input queue") || len(signs(acks)) != 0 {
		t.Fatalf("mails=%+v signs=%v, want one that says that the live session has it, and no sign", sent, signs(acks))
	}
}
