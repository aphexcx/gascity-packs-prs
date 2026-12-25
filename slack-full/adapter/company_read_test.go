package main

import (
	"encoding/json"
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
		read bool
	}{
		{"tools answer in a turn that goes on", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), assistant(13, "tool_use"), toolResult(14), assistant(15, "tool_use")}, false},
		{"the turn ended", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), assistant(13, "end_turn")}, true},
		{"a queued line was given later", []json.RawMessage{assistant(0, "tool_use"), toolResult(12), queued(12), assistant(13, "tool_use")}, true},
		{"a queued line was given before", []json.RawMessage{queued(5), assistant(6, "tool_use"), toolResult(12), assistant(13, "tool_use")}, false},
	} {
		if got := sessionReadItsInput(tc.log, settled); got != tc.read {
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
	gc.transcript = "none"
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
	l.gc.transcript = "none"
	in := l.line("are you there")
	o := l.goOn(l.first(in), in, 14, 30*time.Second)
	if posts, _ := l.gc.counts(); len(o.delivered) != 1 || posts != 1 || len(l.mails.all()) != 0 {
		t.Fatalf("mention-only road: delivered=%d posts=%d mails=%d, want 1, 1 and 0", len(o.delivered), posts, len(l.mails.all()))
	}
}
