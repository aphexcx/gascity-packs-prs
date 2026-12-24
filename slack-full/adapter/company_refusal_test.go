package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// refusedByANewWord is a failure no list of ours knows.
const refusedByANewWord = "sending message to session: nudge: the pane is resting"

// A refusal in words we do not know is taken for "nothing was pasted": the
// line is looked for and posted again, until it lands, once.
func TestLineRefusedByANewWordIsPostedAgain(t *testing.T) {
	const refusals = companyMaxDeliveryAttempts + 2 // more than the cap of other failures
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n <= refusals {
			return refusedByANewWord
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "please stop the rollout")
	for i := 0; i < refusals; i++ {
		h.sweepAfter(40 * time.Second)
	}
	if posts, landed := gc.counts(); posts != refusals+1 || landed != 1 {
		t.Fatalf("posts=%d landed=%d after %d refusals, want one post after each and one landing", posts, landed, refusals)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// The look comes first: a text that stands in the input line is not followed
// by a second one. The line is not given up either, and after ten minutes it
// holds no newer line back.
func TestLineRefusedByANewWordIsLookedForFirst(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedByANewWord
		}
		return ""
	})
	gc.pane = "text\n────────────\n❯ [Pasted text #3 +20 lines]\n────────────\n"
	h := newPersonRetryHarness(t, srv.URL, gc)
	older := h.say(t, "line one")
	h.advance(time.Second)
	newer := h.say(t, "line two")
	for i := 0; i < 9; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posts = %d while a pasted text stands in the input line, want 1", posts)
	}
	for i := 0; i < 5; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, newer); got != ingressStatusDelivered {
		t.Fatalf("newer = %q after ten minutes, want delivered", got)
	}
	if got := h.status(t, older); got != ingressStatusRouting {
		t.Fatalf("older = %q, want it still tried", got)
	}
	gc.mu.Lock()
	gc.pane = "" // the text was not this line, and it is gone
	gc.mu.Unlock()
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, older); got != ingressStatusDelivered || len(gc.landed) != 2 {
		t.Fatalf("older = %q with %d landed, want both lines there once", got, len(gc.landed))
	}
}

// A refusal that never ends, such as a prompt nobody answers, ends the line
// after a day, and somebody is told. The newer line behind it goes then. It is
// a day old too, and still gets ten minutes of tries of its own.
func TestLineRefusedForADayEnds(t *testing.T) {
	for name, why := range map[string]string{"in known words": refusedHooksRunning, "in a new word": refusedByANewWord} {
		t.Run(name, func(t *testing.T) {
			second := 0
			gc, srv := newPasteGC(t, func(_ int, _, body string) string {
				if strings.Contains(body, "line two") {
					if second++; second > 3 {
						return ""
					}
				}
				return why
			})
			h := newPersonRetryHarness(t, srv.URL, gc)
			spy := &noticeSpy{}
			h.watchNotices(spy, &ackSpy{})
			older := h.say(t, "line one")
			h.advance(time.Second)
			newer := h.say(t, "line two")
			h.sweepAfter(time.Minute)
			h.advance(23*time.Hour + 50*time.Minute)
			for i := 0; i < 5; i++ {
				h.sweepAfter(time.Minute)
			}
			if got := h.status(t, older); got != ingressStatusRouting {
				t.Fatalf("older = %q before the day is over, want it still tried", got)
			}
			for i := 0; i < 14; i++ {
				h.sweepAfter(time.Minute)
			}
			if one, two := h.status(t, older), h.status(t, newer); one != ingressStatusFailed || two != ingressStatusDelivered {
				t.Fatalf("older = %q, newer = %q, want failed and delivered", one, two)
			}
			ended := 0
			for _, m := range spy.all() {
				if strings.HasSuffix(m.Key, ":ended") && m.To == "second-reader" {
					ended++
					if !strings.Contains(m.Body, "It is not posted again.") || !strings.Contains(m.Body, older.TS) {
						t.Errorf("the mail does not say what became of the line:\n%s", m.Body)
					}
				}
			}
			if ended != 1 {
				t.Errorf("%d mails about the end, want 1", ended)
			}
		})
	}
}

// A name that fits several sessions, or a closed session, does not get better
// by waiting: the line ends at the first refusal, with the sign and the reply.
func TestLineForASessionThatCannotTakeItEndsAtOnce(t *testing.T) {
	conflict := func(why string) func(gc *pasteGC) {
		return func(gc *pasteGC) {
			gc.conflict = `{"title":"Session State Conflict","status":409,"detail":` + quoteJSON(why) + `,"code":"session-conflict"}`
			gc.status = func(int) int { return http.StatusConflict }
		}
	}
	for name, arm := range map[string]func(gc *pasteGC){
		"ambiguous name": conflict("ambiguous: ambiguous session identifier: \"ollie\" matches 2 sessions: a, b"),
		// gc accepts the line for a session named by its id and looks afterwards.
		"closed session":                     func(gc *pasteGC) { gc.refuse = func(int, string, string) string { return "session is closed: gc-1" } },
		"closed while gc looks for a prompt": conflict("conflict: session is closed: gc-1"),
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			arm(gc)
			h := newPersonRetryHarness(t, srv.URL, gc)
			spy, acks := &noticeSpy{}, &ackSpy{}
			h.watchNotices(spy, acks)
			h.gw.visibleAcks, h.gw.replyHook = true, acks.reply
			origin := h.say(t, "are you there?")
			posts, _ := gc.counts()
			if got := h.status(t, origin); got != ingressStatusFailed || posts != 1 {
				t.Fatalf("receipt = %q after %d posts, want failed after 1", got, posts)
			}
			if _, replies := acks.snapshot(); len(replies) != 1 || len(signs(acks)) == 0 {
				t.Fatalf("replies=%d signs=%v, want both", len(replies), signs(acks))
			}
			if len(spy.all()) == 0 {
				t.Fatal("nobody was told")
			}
		})
		t.Run(name+", on the mention-only road", func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			arm(l.gc)
			o := l.say("are you there?")
			if posts, _ := l.gc.counts(); len(o.failed) != 1 || posts != 1+len(companyMentionOnlyRetryBackoff) {
				t.Fatalf("failed=%d posts=%d, want 1 and the bounded retries", len(o.failed), posts)
			}
			if len(l.mails.all()) == 0 {
				t.Fatal("nobody was told")
			}
		})
	}
}

// Every other 409 speaks of a state that passes, and nothing was pasted.
func TestLineRefusedByAnyConflictIsTriedAgain(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.conflict = "conflict: the session is being replaced"
	gc.status = func(n int) int {
		if n <= 2 {
			return http.StatusConflict
		}
		return 0
	}
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "are you there?")
	h.sweepAfter(30 * time.Second)
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// A session that was missing at first is no post with an unknown end: the next
// refusal is retried at the pace of any first refusal.
func TestRefusalAfterAMissingSessionKeepsItsPace(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 2 {
			return refusedHooksRunning
		}
		return ""
	})
	gc.status = func(n int) int {
		if n == 1 {
			return http.StatusNotFound
		}
		return 0
	}
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "are you there?")
	for i := 0; i < 6; i++ {
		if posts, _ := gc.counts(); posts == 2 {
			break
		}
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("posts = %d, want the refused second one", posts)
	}
	h.sweepAfter(10 * time.Second)
	if posts, _ := gc.counts(); posts != 3 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts = %d, receipt = %q ten seconds after the refusal, want 3 and delivered", posts, h.status(t, origin))
	}
}

// Refusals do not use up the tries of a line that had one unknown end.
func TestRefusalsAfterAnUnknownEndDoNotUseUpTheTries(t *testing.T) {
	const refusals = companyMaxDeliveryAttempts + 2
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		switch {
		case n == 1:
			return "timeout|"
		case n <= refusals+1:
			return refusedTypedText
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "order twelve more")
	for i := 0; i < refusals+8; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != refusals+2 || landed != 1 {
		t.Fatalf("posts=%d landed=%d, want %d and 1", posts, landed, refusals+2)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// A line that waits behind an older one is on record at once, not when the
// other seats of its message have answered. Otherwise a third line finds
// nothing that holds it back once the oldest one has landed.
func TestLineBehindAnOlderOneIsOnRecordAtOnce(t *testing.T) {
	gc, srv := newPasteGC(t, func(_ int, session, _ string) string {
		if session == "ollie-main" {
			return refusedHooksRunning
		}
		return ""
	})
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Rooms[0].AmbientWake = []string{"ollie", "riley"}
	h := &personRetryHarness{companyHarness: newCompanyHarness(t, srv.URL, &df, &bf, 4), clock: time.Now().UTC().Truncate(time.Second)}
	h.gw.now, h.gw.cfg.cityPath = h.now, t.TempDir()
	h.gw.after = func(time.Duration, func()) func() bool { return func() bool { return true } }
	gc.now, gc.start = h.now, h.clock
	h.openBarrier()
	h.say(t, "line one")

	gc.mu.Lock()
	gc.blocked = map[string]bool{"riley-main": true} // the pass of line two waits for riley
	gc.mu.Unlock()
	h.advance(time.Second)
	second := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now())}
	began := time.Now()
	if w, handled := h.admitViaHandler(t, humanMessage(second.TS, "line two"), 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("admit: handled=%v status=%d", handled, w.Code)
	}
	onRecord := func() bool {
		r, err := h.receipts.Get(second)
		if err != nil || r == nil {
			return false
		}
		for _, td := range r.Targets {
			if td.Session == "ollie-main" && td.waiting() && td.Detail == companyDetailBehindOlderLine {
				return true
			}
		}
		return false
	}
	for !onRecord() && time.Since(began) < 20*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	found := onRecord()
	third := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now().Add(time.Second))}}
	first := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now().Add(-time.Second))}
	h.gw.forgetHeldLine("\x00ollie-main", receiptID(first)) // line one has landed
	held := h.gw.olderLineHeld(third, TargetDelivery{Session: "ollie-main"})
	gc.mu.Lock()
	gc.blocked = nil
	gc.mu.Unlock()
	h.wait()
	if !found || !held {
		t.Fatalf("while its pass still ran, line two was on record: %v, and held a third line back: %v; want both", found, held)
	}
}

// gc's words that say the text was pasted. After them a line is never posted
// again, whatever a look shows.
func TestWordsOfAPaste(t *testing.T) {
	for _, words := range []string{
		`nudge: payload delivered to tmux but submit not confirmed: session "s"`,
		`nudge: payload delivered to tmux but submit not confirmed: the payload is still in the input line: session "s"`,
		`nudge: draft ownership lost before acceptance; preserved input requires attention, automatic replay stopped: session "s"`,
		`sending message to session: nudge: submit Enter delivered and composer drained but busy state was never observed: session "s"`,
		`sending message to session: nudge: preserved draft deferred delivery: the pane shows a prompt's UserPromptSubmit hooks running: the paste is in the input line and its submit is held`,
		`sending message to session: nudge: preserved draft deferred delivery: paste not rendered, submit not attempted`,
		`sending message to session: nudge: partial paste delivery: 100 of 200 bytes`,
	} {
		td := TargetDelivery{Kind: wakeKindTargeted, Status: companyTargetPending, Attempts: 1}
		td.endOfPaste(companyPostResult{errorCode: "message_failed", detail: "message_failed: " + words}, time.Now())
		if !td.MayBeInPane {
			t.Errorf("%q does not count as pasted", words)
		}
	}
	for _, words := range []string{refusedByANewWord, refusedHooksRunning, "sending message to session: session has a pending interaction: a prompt is waiting for an answer"} {
		td := TargetDelivery{Kind: wakeKindTargeted, Status: companyTargetPending, Attempts: 1}
		td.endOfPaste(companyPostResult{errorCode: "message_failed", detail: "message_failed: " + words}, time.Now())
		if td.MayBeInPane {
			t.Errorf("%q counts as pasted", words)
		}
	}
}

// The mention-only road follows the same rule.
func TestMentionOnlyLineRefusedByANewWordIsPostedAgain(t *testing.T) {
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n <= 3 {
			return refusedByANewWord
		}
		return ""
	})
	o := l.say("please stop the rollout")
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 4 || landed != 1 {
		t.Fatalf("delivered=%d posts=%d landed=%d, want 1, 4 and 1", len(o.delivered), posts, landed)
	}
}

// A line with one unknown end and then nothing but refusals still ends: a
// bot's after ten minutes, a person's after a day.
func TestMentionOnlyUnsureLineEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		person bool
		after  time.Duration
	}{"bot": {false, companyLateLineAge}, "person": {true, companyMentionOnlyReplayMaxAge}} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(n int, _, _ string) string {
				if n == 1 {
					return "timeout|"
				}
				return strings.ReplaceAll(refusedTypedText, "ollie-main", "mayor-session")
			})
			l.lane.person = tc.person
			in := l.line("order twelve more")
			o := l.first(in)
			start := l.clock.now()
			step := tc.after / 24
			for i := 0; i < 40 && len(o.uncertain) == 1; i++ {
				l.clock.sleep(l.cfg, step)
				o = deliverMentionOnlyOutcomes(l.cfg, o.uncertain, in, l.lane)
			}
			took := l.clock.now().Sub(start)
			if len(o.ended) != 1 || took < tc.after || took > tc.after+companyPostSettled+step {
				t.Fatalf("ended=%d after %s, want 1 after %s", len(o.ended), took, tc.after)
			}
		})
	}
}

// A refusal at the post itself, after an earlier post with no known end, leads
// to a look too.
func TestRefusalAtThePostAfterAnUnknownEndLeadsToALook(t *testing.T) {
	now := time.Now()
	td := TargetDelivery{Kind: wakeKindTargeted, Status: companyTargetPending, Attempts: 2, FirstPostAt: now, PostedAt: now, Unsure: true}
	if got := td.endRefused("409 Conflict: pending_interaction", true, now); got != postUnknown || !td.postUnanswered() {
		t.Errorf("disposition = %v, looked for = %v, want an unknown end that is looked for", got, td.postUnanswered())
	}
	td.Unsure = false
	if got := td.endRefused("409 Conflict: pending_interaction", true, now); got != postRefused || td.postUnanswered() {
		t.Errorf("disposition = %v, looked for = %v, want a plain refusal", got, td.postUnanswered())
	}
}
