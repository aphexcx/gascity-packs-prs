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
