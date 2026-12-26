package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// putBeforeToolCall makes text gc's waiting message for a session's next tool
// call, and returns what takes it away again.
func putBeforeToolCall(t *testing.T, city, session, text string) (take func()) {
	t.Helper()
	dir := filepath.Join(city, ".gc", "tool-context")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"message": text})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, session+"@0000000000000000001-1.ready")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// A line that waits for the next tool call is not typed as well, however long the
// call takes, and not when another conversation of the session begins meanwhile:
// that one's tool hook gives it too.
func TestLineThatWaitsForAToolCallIsPostedOnce(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.gw.sendLateNotice, h.gw.visibleAcks, h.gw.reactHook = spy.send, true, acks.react
	gc.typedAway(1)
	origin := h.say(t, "the line of a long call")
	take := putBeforeToolCall(t, h.gw.cfg.cityPath, gc.sessions[0], gc.posts[0])
	for i := 0; i < 40; i++ {
		if i == 20 {
			gc.handoff(h.now())
			gc.set(func() { gc.working = true })
		}
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posted %d times while gc still had the line, want 1", posts)
	}
	h.mustNotBeDelivered(t, "before the tool call ended", origin)
	if td := h.target(t, origin); td.Detail != companyDetailToolCall || !td.AtSession {
		t.Fatalf("target = %+v, want a line that a live session gets next", td)
	}
	calls, _ := acks.snapshot()
	for _, call := range calls {
		if call.method != "reactions.add" || call.name != ackEmojiEyes {
			t.Fatalf("reactions = %v, want the eyes alone", calls)
		}
	}
	if len(calls) == 0 {
		t.Fatal("no eyes, and a live session gets the line next")
	}
	for _, mail := range spy.all() {
		if !strings.Contains(mail.Body, "The session is at work.") {
			t.Fatalf("mail = %q", mail.Body)
		}
	}

	take()
	gc.set(func() {
		gc.toolHooks = append(gc.toolHooks, hookOutput{at: h.now(), shown: gcToolContext(strings.TrimSpace(gc.posts[0]))})
	})
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if posts, _ := gc.counts(); posts != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d status=%q, want one post and delivered", posts, h.status(t, origin))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	in := l.line("the line of a long call")
	o := l.first(in)
	take = putBeforeToolCall(t, l.cfg.cityPath, "mayor-session", l.gc.posts[0])
	o = l.goOn(o, in, 20, time.Minute)
	l.gc.handoff(l.clock.now())
	newer := l.line("a newer line")
	if olderMentionOnlyFirst(l.cfg, "mayor-session", newer.ProviderMessageID) {
		t.Fatal("mention-only road: a newer line is held, and gc hands its messages over in their order")
	}
	o = l.goOn(o, in, 20, time.Minute)
	if posts, _ := l.gc.counts(); posts != 1 {
		t.Fatalf("mention-only road: posted %d times while gc still had the line, want 1", posts)
	}
	l.mustBeOpen(t, "mention-only road, before the tool call ended", o)
	take()
	l.gc.set(func() {
		l.gc.toolHooks = append(l.gc.toolHooks, hookOutput{at: l.clock.now(), shown: gcToolContext(strings.TrimSpace(l.gc.posts[0]))})
	})
	o = l.goOn(o, in, 3, time.Minute)
	if posts, _ := l.gc.counts(); posts != 1 || len(o.delivered) != 1 {
		t.Fatalf("mention-only road: posts=%d delivered=%d, want 1 and 1", posts, len(o.delivered))
	}
}

// A room's line has a copy for each of its sessions. One that waits for another
// session's tool call does not keep this session from getting its own.
func TestWaitingCopyOfAnotherSessionHidesNothing(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	origin := h.say(t, "a line for two")
	putBeforeToolCall(t, h.gw.cfg.cityPath, "the-other-session", gc.posts[0])
	h.sweepAfter(time.Minute)
	gc.handoff(h.now())
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d status=%q, want 2, 1 and delivered", posts, landed, h.status(t, origin))
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	in := l.line("a line for two")
	o := l.first(in)
	putBeforeToolCall(t, l.cfg.cityPath, "the-other-session", l.gc.posts[0])
	o = l.goOn(o, in, 2, 30*time.Second)
	l.gc.handoff(l.clock.now())
	o = l.goOn(o, in, 4, 30*time.Second)
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 2 || landed != 1 {
		t.Fatalf("mention-only road: delivered=%d posts=%d landed=%d, want 1, 2 and 1", len(o.delivered), posts, landed)
	}
}

// Every form that a reminder has today is known in a hand-over, with and without
// the mark of a late copy, and is not taken for its neighbor.
func TestToolContextKnowsEveryReminder(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	company := h.say(t, "a company line")
	h.advance(time.Second)
	h.say(t, "another company line")
	l := newOpenLane(t, func(int, string, string) string { return "" })
	in := l.line("a mention")
	l.first(in)
	l.clock.sleep(l.cfg, time.Second)
	l.first(l.line("another mention"))
	for name, tc := range map[string]struct {
		match       lineMatch
		ts          string
		mine, other string
	}{
		"company":      {h.lineMatchOf(t, company), company.TS, gc.posts[0], gc.posts[1]},
		"mention-only": {mentionOnlyMatch(in), in.ProviderMessageID, l.gc.posts[0], l.gc.posts[1]},
	} {
		mine, other := strings.TrimSpace(tc.mine), strings.TrimSpace(tc.other)
		late := markLateCopy(tc.ts, mine, true, true, time.Now().Add(time.Hour))
		if late == mine {
			t.Fatalf("%s: no mark on the late copy", name)
		}
		for form, given := range map[string]struct {
			text   string
			stands bool
		}{
			"alone":            {gcToolContext(mine), true},
			"behind another":   {gcToolContext(other, mine), true},
			"a late copy":      {gcToolContext(other, late), true},
			"another one only": {gcToolContext(other), false},
		} {
			raw := toolHookEntry(t, "given", time.Now(), "PostToolUse", given.text)
			entry, ok := readTranscriptInput(raw)
			if !ok {
				t.Fatal("entry not read")
			}
			if stands, may, cut := tc.match.inEntry(entry); stands != given.stands || !stands && may || cut {
				t.Errorf("%s, %s: stands=%t may=%t cut=%t", name, form, stands, may, cut)
			}
		}
	}

	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	direct := ingestionTestRecord("1700000603.000100", at, "a direct line")
	body := "<system-reminder>\na direct line\n</system-reminder>"
	direct.ProofKind, direct.PayloadSHA256 = "session", ingestionDigest(body)
	if ingestionProof(toolHookEntry(t, "direct", at.Add(time.Second), "PostToolUse", gcToolContext(body)), direct) == nil {
		t.Error("a direct line was not known by its whole text")
	}
	if ingestionProof(toolHookEntry(t, "direct", at.Add(time.Second), "PostToolUse", gcToolContext("<system-reminder>\nanother\n</system-reminder>")), direct) != nil {
		t.Error("another direct line was taken for it")
	}
}
