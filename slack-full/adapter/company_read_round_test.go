package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// What a reading of company_read_test.go's rule found (gp-stu6i): lines that
// changed places, came twice or stayed away when a second thing went wrong at
// the same time. Most cases are played on both roads.

// copies counts the posts that carry a text.
func (gc *pasteGC) copies(text string) (n int) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for _, post := range gc.posts {
		if strings.Contains(post, text) {
			n++
		}
	}
	return n
}

// order lists which of the texts the sessions were given, in their order.
func (gc *pasteGC) order(texts ...string) (out []string) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for _, landed := range gc.landed {
		for _, text := range texts {
			if strings.Contains(landed, text) {
				out = append(out, text)
			}
		}
	}
	return out
}

func (gc *pasteGC) set(change func()) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	change()
}

func (h *personRetryHarness) target(t *testing.T, origin ReceiptOrigin) TargetDelivery {
	t.Helper()
	r, err := h.receipts.Get(origin)
	if err != nil || r == nil || len(r.Targets) != 1 {
		t.Fatalf("receipt = %+v, err=%v, want one with one target", r, err)
	}
	for _, td := range r.Targets {
		return td
	}
	return TargetDelivery{}
}

// Lines typed while gc names no conversation go to the next one in their order,
// and before a line that comes before anybody looked for them again.
func TestLinesTypedWhileNoConversationIsNamedKeepTheirOrder(t *testing.T) {
	want := []string{"line one", "line two", "line three"}
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	gc.transcript = "none"
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	h.advance(time.Second)
	gc.set(func() { gc.transcript = "" })
	gc.handoff(h.now())
	h.advance(time.Second)
	h.say(t, "line three")
	for i := 0; i < 8; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := gc.order(want...); !slices.Equal(got, want) {
		t.Errorf("the next conversation was given %v, want %v", got, want)
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	l.gc.transcript = "none"
	one := l.line("line one")
	first := l.first(one)
	l.clock.sleep(l.cfg, time.Second)
	two := l.line("line two")
	second := l.first(two)
	l.clock.sleep(l.cfg, time.Second)
	l.gc.set(func() { l.gc.transcript = "" })
	l.gc.handoff(l.clock.now())
	l.clock.sleep(l.cfg, time.Second)
	three := l.line("line three")
	third := l.first(three)
	second = l.goOn(second, two, 1, time.Second) // looked for before line one is
	for i := 0; i < 5; i++ {
		first = l.goOn(first, one, 1, 10*time.Second)
		second = l.goOn(second, two, 1, 10*time.Second)
		third = l.goOn(third, three, 1, 10*time.Second)
	}
	if got := l.gc.order(want...); !slices.Equal(got, want) {
		t.Errorf("mention-only road: the next conversation was given %v, want %v", got, want)
	}
}

// A line that had to wait through a whole conversation is posted to the one
// after it once, and is known to be there: no second copy behind the same turn.
func TestLineThatWaitedThroughAConversationIsPostedOnce(t *testing.T) {
	// Post 3 is line one's to the second conversation.
	refuse := func(n int, _, _ string) string {
		if n == 3 {
			return refusedHooksRunning
		}
		return ""
	}
	gc, srv := newPasteGC(t, refuse)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.working = true
	typedOnly(gc, 1, 2, 5) // 5 is line two's, behind the third conversation's turn
	h.say(t, "line one")
	h.advance(time.Second)
	two := h.say(t, "line two")
	h.sweepAfter(time.Minute)
	gc.handoff(h.now())
	h.sweepAfter(40 * time.Second)
	if posts, _ := gc.counts(); posts != 3 {
		t.Fatalf("%d posts, want line two to wait behind the refused line one", posts)
	}
	h.advance(time.Minute)
	gc.handoff(h.now())
	for i := 0; i < 60; i++ {
		h.sweepAfter(5 * time.Second)
	}
	if got := gc.copies("line two"); got != 2 {
		t.Errorf("line two was typed %d times, want 2: once for the first conversation and once for the third", got)
	}
	if td := h.target(t, two); !td.AtSession {
		t.Errorf("line two is not on record as standing in the live session's queue: %+v", td)
	}
	gc.readQueue(h.now())
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if got := gc.order("line one", "line two"); !slices.Equal(got, []string{"line one", "line two"}) || h.status(t, two) != ingressStatusDelivered {
		t.Errorf("the third conversation was given %v, line two is %q; want each line once", got, h.status(t, two))
	}

	l := newOpenLane(t, refuse)
	l.gc.working = true
	typedOnly(l.gc, 1, 2, 5)
	one := l.line("line one")
	first := l.first(one)
	l.clock.sleep(l.cfg, time.Second)
	next := l.line("line two")
	second := l.first(next)
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	first = l.goOn(first, one, 1, 40*time.Second)
	second = l.goOn(second, next, 1, time.Second)
	if posts, _ := l.gc.counts(); posts != 3 {
		t.Fatalf("mention-only road: %d posts, want line two to wait behind the refused line one", posts)
	}
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	first = l.goOn(first, one, 2, time.Second)
	second = l.goOn(second, next, 60, 5*time.Second)
	if len(first.delivered) != 1 || l.gc.copies("line two") != 2 {
		t.Errorf("mention-only road: line one delivered=%d, line two typed %d times, want 1 and 2", len(first.delivered), l.gc.copies("line two"))
	}
	if len(second.uncertain) != 1 || !second.uncertain[0].open.atSession {
		t.Errorf("mention-only road: line two is not known to stand in the live session's queue: %+v", second)
	}
}

// An operator's redrive is a new post. What the failed one left on record says
// nothing about it: it is not typed again behind the same turn, neither after
// gc's success nor after a post with no known end.
func TestRedrivenLineIsPostedOnce(t *testing.T) {
	for _, answered := range []bool{true, false} {
		gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
		h := newPersonRetryHarness(t, srv.URL, gc)
		gc.working = true
		typedOnly(gc)
		gc.gateway = func(n int) bool { return n == 2 && !answered }
		origin := h.say(t, "are you there")
		h.sweepAfter(25 * time.Hour)
		if got := h.status(t, origin); got != ingressStatusFailed {
			t.Fatalf("after a day of the same turn the line is %q, want failed", got)
		}
		gc.handoff(h.now())
		gc.set(func() { gc.working = true })
		h.advance(10 * time.Second)
		r, _ := h.receipts.Get(origin)
		if _, err := h.gw.applyRedrive(r, companyRedriveRequest{Origin: &origin, IncludeFailed: true}); err != nil {
			t.Fatal(err)
		}
		if td := h.target(t, origin); !td.TypedAt.IsZero() || td.TypedInto != "" || td.AtSession {
			t.Errorf("answered=%t: the redriven line is still on record as typed: %+v", answered, td)
		}
		h.gw.triggerDelivery(origin)
		h.wait()
		for i := 0; i < 24; i++ {
			h.sweepAfter(10 * time.Second)
		}
		if posts, _ := gc.counts(); posts != 2 {
			t.Errorf("answered=%t: %d posts, want the first one and one redrive", answered, posts)
		}
		if got := h.status(t, origin); got != ingressStatusRouting {
			t.Errorf("answered=%t: four minutes after the redrive the line is %q, want it open: it stands in the live queue", answered, got)
		}
		if answered { // the session hands off once more
			gc.set(func() { gc.unread = nil })
			gc.handoff(h.now())
		} else {
			gc.readQueue(h.now())
		}
		for i := 0; i < 3; i++ {
			h.sweepAfter(time.Minute)
		}
		if _, landed := gc.counts(); landed != 1 || h.status(t, origin) != ingressStatusDelivered {
			t.Errorf("answered=%t: landed=%d, on record as %q, want it read once", answered, landed, h.status(t, origin))
		}
	}
}

// A line that moves to another session leaves behind what is known about its
// copy in the old one.
func TestLineThatMovesToAnotherSessionForgetsTheOldOne(t *testing.T) {
	at := time.Now().UTC()
	known := TargetDelivery{Session: "ollie-old", Agent: "ollie", Kind: wakeKindTargeted, Status: companyTargetPending, Attempts: 2,
		TypedAt: at, TypedInto: "conversation-1", AtSession: true, EarlierSession: true, PastQueue: "conversation-1", BehindCut: true, Unsure: true}
	clean := func(td TargetDelivery) bool {
		return td.Session == "ollie-live" && td.TypedAt.IsZero() && td.TypedInto == "" && td.PastQueue == "" &&
			!td.AtSession && !td.EarlierSession && !td.BehindCut && !td.Unsure
	}
	df, bf := baseDirectoryFile(), roomBinding("ollie-live")
	h := newCompanyHarness(t, "http://127.0.0.1:0", &df, &bf, 4)
	origin := roomOrigin("1700000000.010400")
	room, ok := h.gw.dirStore.Snapshot().RoomByChannel(testTeamID, testChannelID)
	if !ok {
		t.Fatal("no room")
	}
	r := &IngressReceipt{ID: "in-x", Origin: origin, Status: ingressStatusRouting, ReceivedAt: at}
	if heal := h.gw.healSessionMissing(r, room, "bound:ollie-old", known, true); !heal.rekeyed || !clean(heal.td) {
		t.Errorf("moved by the adapter: %+v", heal.td)
	}

	failed := known
	failed.Status, failed.Detail = companyTargetFailed, companyDetailUnknownPrefix+companyDetailTyped
	key := companyBoundTargetKeyPrefix + "ollie-old"
	stored := admitTargetsReceipt(t, h, origin.TS, map[string]TargetDelivery{key: failed})
	if _, err := h.gw.applyRedrive(stored, companyRedriveRequest{Origin: &origin, IncludeFailed: true}); err != nil {
		t.Fatal(err)
	}
	stored, _ = h.receipts.Get(origin)
	for _, td := range stored.Targets {
		if !clean(td) {
			t.Errorf("moved by a redrive: %+v", td)
		}
	}
}

// What the next start has to know is on the receipt as it is now, not as it was
// at the line's first post: after a move to the next conversation whose post has
// no known end, a restart does not type the line a third time.
func TestMentionOnlyMovedLineOverARestart(t *testing.T) {
	l := newRestartedLane(t, func(int, string, string) string { return "" })
	l.looks, l.gw.assumeRead = true, false
	mine := func(n int) (nth int) { // the n-th post's number among the outsider's; under gc.mu
		for _, session := range l.gc.sessions[:n] {
			if session == "outsider-session" {
				nth++
			}
		}
		if l.gc.sessions[n-1] != "outsider-session" {
			return 0
		}
		return nth
	}
	typed := func() (n int) {
		l.gc.mu.Lock()
		defer l.gc.mu.Unlock()
		for _, session := range l.gc.sessions {
			if session == "outsider-session" {
				n++
			}
		}
		return n
	}
	l.gc.working = true
	l.gc.unread = func(n int) bool { return mine(n) > 0 }
	l.gc.drop = func(n int) bool { return mine(n) == 2 }
	t.Cleanup(func() { l.gw.cfg.draining.Store(true); l.wait() })
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(l.clock.now())}
	l.openBarrier()
	admitCompanyRoomMessage(t, l.companyHarness, humanMessage(origin.TS, "<@"+companyMOBotUserID+"> line one"))
	pending := func() (p MentionOnlyPendingTarget) {
		if r, err := l.receipts.Get(origin); err == nil && r != nil && len(r.MentionOnlyPending) == 1 {
			p = r.MentionOnlyPending[0]
		}
		return p
	}
	within(t, func() bool { return pending().TypedInto == "conversation-1" })
	l.gc.handoff(l.clock.now())
	within(t, func() bool { return typed() == 2 })
	if p := pending(); !p.TypedAt.IsZero() || p.TypedInto != "" {
		t.Errorf("on the receipt once the line was posted again: %+v, want nothing of the first post", p)
	}

	l.gw.cfg.draining.Store(true)
	l.wait()
	l.gw.cfg.draining.Store(false)
	run := adapterRun
	adapterRun = "another run"
	t.Cleanup(func() { adapterRun = run })
	l.gw.cfg.channelClaims, l.gw.cfg.mentionOnlyOrder = newEventDedupCache(time.Minute), &mentionOnlyOrder{}
	again := l.clock.now()
	l.gw.replayMentionOnlyPending()
	// Five minutes, or until the lane is done with the line: then nothing waits, and
	// the clock stands still.
	within(t, func() bool { return l.clock.now().Sub(again) > 5*time.Minute || pending().SessionID == "" })
	if got := typed(); got != 2 {
		t.Errorf("five minutes after the restart the line was typed %d times, want 2", got)
	}
}

// The lane's last word on a line is on the receipt also when the receipt came
// after the lane took the line.
func TestMentionOnlyOutcomeKeepsWhatIsKnownOfATypedLine(t *testing.T) {
	l := newRestartedLane(t, func(int, string, string) string { return "" })
	at := l.clock.now()
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(at)}
	raw, _ := json.Marshal(humanMessage(origin.TS, "line one"))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusDelivered, ReceivedAt: at}
	if created, _, err := l.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	line := mentionOnlyTarget{binding: outsiderBinding(), reason: mentionOnlyReasonBotMention,
		open: &mentionOnlyOpen{postedAt: at, typedAt: at, typedInto: "conversation-1", pastQueue: "conversation-1", told: true}}
	for name, record := range map[string]func(){
		"while the line is open": func() { l.gw.recordMentionOnlyOpen(origin, line) },
		"at the lane's end":      func() { l.gw.recordMentionOnlyOutcome(origin, nil, []mentionOnlyTarget{line}, true, false) },
	} {
		r, _ = l.receipts.Get(origin)
		if err := l.gw.commitReceipt(r, func(cur *IngressReceipt) { cur.MentionOnlyPending = nil }); err != nil {
			t.Fatal(err)
		}
		record()
		r, _ = l.receipts.Get(origin)
		if len(r.MentionOnlyPending) != 1 {
			t.Errorf("%s: pending = %+v, want the line", name, r.MentionOnlyPending)
			continue
		}
		if p := r.MentionOnlyPending[0]; !p.TypedAt.Equal(at.UTC()) || p.TypedInto != "conversation-1" || p.PastQueue != "conversation-1" || !p.Told {
			t.Errorf("%s: on the receipt: %+v, want where the line was typed to and that it was told about", name, p)
		}
	}
}

// A Codex seat keeps the rule too. gc serves its transcript, whose entries name
// no conversation, and its pane has no input line that the adapter knows.
func TestCodexSeatGetsALineItsLastConversationDidNotRead(t *testing.T) {
	for name, lose := range map[string]func(gc *pasteGC){
		"between two conversations": func(gc *pasteGC) { gc.leave(); gc.transcript = "none" },
		"in the input queue":        func(gc *pasteGC) { gc.working = true; typedOnly(gc, 1) },
	} {
		t.Run(name, func(t *testing.T) { codexSeatGetsALine(t, lose) })
		t.Run(name+", mention-only road", func(t *testing.T) { codexSeatGetsAMention(t, lose) })
	}
}

// refuseOnce begins to serve the transcript, and refuses the second post.
func refuseOnce(gc *pasteGC) {
	gc.set(func() {
		gc.transcript = ""
		gc.refuse = func(n int, _, _ string) string {
			if n == 2 {
				return refusedHooksRunning
			}
			return ""
		}
	})
}

func codexSeatGetsALine(t *testing.T, lose func(*pasteGC)) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.provider = "codex"
	h := newPersonRetryHarness(t, srv.URL, gc)
	lose(gc)
	origin := h.say(t, "the line of the night")
	for i := 0; i < 8; i++ {
		h.sweepAfter(time.Minute)
		h.mustNotBeDelivered(t, "before the next conversation", origin)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Errorf("typed %d times before the next conversation, want 1", posts)
	}
	refuseOnce(gc)
	gc.handoff(h.now())
	for i := 0; i < 6; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, landed := gc.counts(); posts != 3 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Errorf("posts=%d landed=%d status=%q, want one refused post to the next conversation and one that it gets", posts, landed, h.status(t, origin))
	}
}

func codexSeatGetsAMention(t *testing.T, lose func(*pasteGC)) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.provider = "codex"
	lose(l.gc)
	in := l.line("the line of the night")
	o := l.goOn(l.first(in), in, 16, 30*time.Second)
	l.mustBeOpen(t, "before the next conversation", o)
	refuseOnce(l.gc)
	l.gc.handoff(l.clock.now())
	o = l.goOn(o, in, 12, 30*time.Second)
	if posts, landed := l.gc.counts(); posts != 3 || landed != 1 || len(o.delivered) != 1 {
		t.Errorf("posts=%d landed=%d delivered=%d, want 3, 1 and 1", posts, landed, len(o.delivered))
	}
}

// In one conversation of a Codex seat a line is typed once, however long it
// waits, and is delivered when the transcript shows it.
func TestCodexSeatIsTypedALineOnce(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.provider = "codex"
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	origin := h.say(t, "are you there")
	for i := 0; i < 45; i++ {
		h.sweepAfter(time.Minute)
		h.mustNotBeDelivered(t, "in the middle of the turn", origin)
	}
	gc.readQueue(h.now())
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if posts, landed := gc.counts(); posts != 1 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Fatalf("posts=%d landed=%d status=%q, want 1, 1 and delivered", posts, landed, h.status(t, origin))
	}
}

// A post to a Codex seat with no known end is looked for as before: for ten
// minutes, and then it ends as unknown.
func TestCodexPostWithoutAKnownEndEndsAfterTenMinutes(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.provider = "codex"
	gc.silent = func(int) bool { return true }
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	origin := h.say(t, "are you there")
	for i := 0; i < 20; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 || h.status(t, origin) != ingressStatusFailed {
		t.Fatalf("posts=%d status=%q after twenty minutes, want 1 and failed", posts, h.status(t, origin))
	}
}

// When an older page of the transcript cannot be read, the newest one still says
// that the conversation is the one an older line was typed to: it holds nothing.
func TestUnreadableOlderPageHoldsNoNewerLine(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	h.say(t, "the older line")
	h.advance(time.Minute)
	gc.set(func() { gc.pageFrom, gc.transcript = h.now().Add(-time.Second), "older page unreadable" })
	h.say(t, "the newer line")
	if posts, _ := gc.counts(); posts != 2 {
		t.Errorf("%d posts, want the newer line typed behind the older one", posts)
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	l.first(l.line("the older line"))
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.set(func() { l.gc.pageFrom, l.gc.transcript = l.clock.now().Add(-time.Second), "older page unreadable" })
	l.first(l.line("the newer line"))
	if posts, _ := l.gc.counts(); posts != 2 {
		t.Errorf("mention-only road: %d posts, want the newer line typed behind the older one", posts)
	}
}

// A conversation of many pages is as old as its first page. An older line that
// cannot be moved to it holds the newer ones for its first ten minutes, not for
// ten minutes from the newest page on.
func TestLineThatCannotMoveHoldsNewerOnesNoLongerInALongConversation(t *testing.T) {
	const pasted = "an answer\n────────────\n❯ [Pasted text #1 +20 lines]\n────────────\n"
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	turnPage := func() { gc.set(func() { gc.pageFrom = h.now().Add(-time.Minute) }) }
	gc.leave()
	h.say(t, "the older line")
	h.sweepAfter(time.Minute)
	gc.handoff(h.now())
	gc.pane = pasted
	for i := 0; i < 15; i++ {
		turnPage()
		h.sweepAfter(time.Minute)
	}
	turnPage()
	newer := h.say(t, "the newer line")
	for i := 0; i < 3; i++ {
		turnPage()
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, newer); got != ingressStatusDelivered {
		t.Errorf("eighteen minutes into the conversation the newer line is %q, want delivered", got)
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	l.first(l.line("the older line"))
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	l.gc.pane = pasted
	l.clock.sleep(l.cfg, 15*time.Minute)
	l.gc.set(func() { l.gc.pageFrom = l.clock.now().Add(-time.Minute) })
	in := l.line("the newer line")
	if o := l.goOn(l.first(in), in, 2, 30*time.Second); len(o.delivered) != 1 {
		t.Errorf("mention-only road: delivered=%d sixteen minutes into the conversation, want 1", len(o.delivered))
	}
}

// gc left a line in its own queue and does not take the post past it either, or
// does not say how that ended. The line is tried until it lands, also in the
// conversation after that one.
func TestLinePastGCsQueueIsTriedUntilItLands(t *testing.T) {
	refusedUpTo := func(last int) func(int, string, string) string {
		return func(n int, _, _ string) string {
			if n > 1 && n <= last {
				return refusedHooksRunning
			}
			return ""
		}
	}
	for name, tc := range map[string]struct {
		refuse  func(int, string, string) string
		drop    func(int) bool // no answer, and nothing landed
		handoff bool
		turn    bool // the conversation's first turn takes 25 minutes
	}{
		"refused three times":          {refuse: refusedUpTo(4)},
		"refused in this conversation": {refuse: refusedUpTo(1000), handoff: true},
		"no known end":                 {refuse: refusedUpTo(2), drop: func(n int) bool { return n == 2 }},
		"no known end, in a long turn": {refuse: refusedUpTo(2), drop: func(n int) bool { return n == 2 }, turn: true},
	} {
		gc, srv := newPasteGC(t, tc.refuse)
		gc.drop = tc.drop
		h := newPersonRetryHarness(t, srv.URL, gc)
		gc.leave()
		origin := h.say(t, "the line of the night")
		putInGCQueue(t, h.gw.cfg.cityPath, gc.posts[0])
		h.sweepAfter(time.Minute)
		gc.handoff(h.now())
		gc.set(func() { gc.working = tc.turn })
		for i := 0; i < 30; i++ {
			if h.sweepAfter(time.Minute); i == 25 {
				gc.endTurn(h.now())
			}
		}
		if tc.handoff {
			gc.set(func() { gc.refuse = func(int, string, string) string { return "" } })
			gc.handoff(h.now())
			for i := 0; i < 4; i++ {
				h.sweepAfter(time.Minute)
			}
		}
		if _, landed := gc.counts(); landed != 1 || h.status(t, origin) != ingressStatusDelivered {
			t.Errorf("%s: landed=%d status=%q detail=%q, want 1 and delivered", name, landed, h.status(t, origin), h.target(t, origin).Detail)
		}

		l := newOpenLane(t, tc.refuse)
		l.gc.drop = tc.drop
		l.gc.leave()
		in := l.line("the line of the night")
		o := l.first(in)
		putInGCQueue(t, l.cfg.cityPath, l.gc.posts[0])
		o = l.goOn(o, in, 2, 30*time.Second)
		l.gc.handoff(l.clock.now())
		l.gc.set(func() { l.gc.working = tc.turn })
		o = l.goOn(o, in, 50, 30*time.Second)
		l.gc.endTurn(l.clock.now())
		o = l.goOn(o, in, 10, 30*time.Second)
		if tc.handoff {
			l.gc.set(func() { l.gc.refuse = func(int, string, string) string { return "" } })
			l.gc.handoff(l.clock.now())
			o = l.goOn(o, in, 8, 30*time.Second)
		}
		if _, landed := l.gc.counts(); landed != 1 || len(o.delivered) != 1 {
			t.Errorf("mention-only road, %s: landed=%d delivered=%d ended=%d, want 1, 1 and 0", name, landed, len(o.delivered), len(o.ended))
		}
	}
}

// The conversation after one that did not take the post past gc's queue gets one
// post, however many turns it ends while gc's copy stands there.
func TestLinePastGCsQueueIsPostedOnceForTheNextConversation(t *testing.T) {
	refuse := func(int, string, string) string { return "" }
	refused := func(n int, _, _ string) string {
		if n > 1 {
			return refusedHooksRunning
		}
		return ""
	}
	gc, srv := newPasteGC(t, refused)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	h.say(t, "the line of the night")
	putInGCQueue(t, h.gw.cfg.cityPath, gc.posts[0])
	gc.handoff(h.now().Add(time.Second))
	for i := 0; i < 10; i++ {
		h.sweepAfter(time.Minute)
	}
	gc.set(func() { gc.refuse = refuse })
	typedOnly(gc)
	before, _ := gc.counts()
	gc.handoff(h.now())
	for i := 0; i < 20; i++ {
		h.sweepAfter(time.Minute)
		gc.endTurn(h.now())
	}
	if posts, _ := gc.counts(); before < 2 || posts != before+1 {
		t.Errorf("%d posts to the first conversations and %d to the next, want some and 1", before, posts-before)
	}

	l := newOpenLane(t, refused)
	l.gc.leave()
	in := l.line("the line of the night")
	o := l.first(in)
	putInGCQueue(t, l.cfg.cityPath, l.gc.posts[0])
	l.gc.handoff(l.clock.now().Add(time.Second))
	o = l.goOn(o, in, 20, 30*time.Second)
	l.gc.set(func() { l.gc.refuse = refuse })
	typedOnly(l.gc)
	before, _ = l.gc.counts()
	l.gc.handoff(l.clock.now())
	for i := 0; i < 20; i++ {
		o = l.goOn(o, in, 1, time.Minute)
		l.gc.endTurn(l.clock.now())
	}
	if posts, _ := l.gc.counts(); before < 2 || posts != before+1 {
		t.Errorf("mention-only road: %d posts to the first conversations and %d to the next, want some and 1", before, posts-before)
	}
}

// A text that stands in the input line is in the way of a post past gc's queue.
// The line waits until the input line is free, and is posted then.
func TestLineIsNotPostedPastGCsQueueIntoATypedText(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	origin := h.say(t, "the line of the night")
	putInGCQueue(t, h.gw.cfg.cityPath, gc.posts[0])
	gc.handoff(h.now().Add(time.Second))
	gc.pane = "an answer\n────────────\n❯ [Pasted text #1 +20 lines]\n────────────\n"
	for i := 0; i < 10; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Errorf("%d posts while a text stands in the input line, want 1", posts)
	}
	gc.set(func() { gc.pane = "" })
	h.sweepAfter(time.Minute)
	h.sweepAfter(time.Minute)
	if posts, landed := gc.counts(); posts != 2 || landed != 1 || h.status(t, origin) != ingressStatusDelivered {
		t.Errorf("posts=%d landed=%d status=%q, want 2, 1 and delivered", posts, landed, h.status(t, origin))
	}
}

// A line that had to wait holds the newer ones until gc typed it. Then it stands
// before them in the session's queue, and they are typed behind it.
func TestTypedLineThatHadToWaitHoldsNoNewerOne(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.working = true
	typedOnly(gc)
	one := h.say(t, "line one")
	h.sweepAfter(30 * time.Second)
	if posts, _ := gc.counts(); posts != 2 || !h.target(t, one).Waited || !h.target(t, one).typed() {
		t.Fatalf("posts=%d, line one is %+v, want it typed after it had to wait", posts, h.target(t, one))
	}
	h.advance(time.Second)
	h.say(t, "line two")
	if posts, _ := gc.counts(); posts != 3 {
		t.Errorf("%d posts, want line two typed behind line one at once", posts)
	}
}

// Two lines stand in gc's queue, and gc leaves them there. The second one waits
// behind the first through a whole conversation. The conversation after that one
// gets it once: gc's old copy says nothing about the post.
func TestLineThatWaitedPastGCsQueueIsPostedOnce(t *testing.T) {
	for _, outage := range []bool{false, true} {
		waitedPastGCsQueue(t, outage)
	}
}

// outOfReach makes gc's transcripts unreadable for the first six minutes of its
// steps, when asked to.
func (gc *pasteGC) outOfReach(outage bool, since time.Duration) {
	gc.set(func() {
		if gc.transcript = ""; outage && since > 0 && since < 6*time.Minute {
			gc.transcript = "unreadable"
		}
	})
}

func waitedPastGCsQueue(t *testing.T, outage bool) {
	t.Helper()
	refuse := func(n int, _, _ string) string {
		if n == 3 { // line one's post past the queue
			return refusedHooksRunning
		}
		return ""
	}
	gc, srv := newPasteGC(t, refuse)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	putInGCQueue(t, h.gw.cfg.cityPath, gc.posts...)
	gc.handoff(h.now().Add(time.Second))
	for i := 0; gc.copies("line one") < 2 && i < 20; i++ {
		h.sweepAfter(30 * time.Second)
	}
	if got := gc.copies("line two"); got != 1 {
		t.Fatalf("line two was posted %d times, want it to wait behind line one", got)
	}
	h.advance(time.Minute)
	gc.handoff(h.now())
	gc.set(func() {
		gc.working = true
		gc.unread = func(int) bool { return true }
	})
	var since time.Duration
	for i := 0; i < 60; i++ {
		if gc.copies("line two") == 2 {
			since += 15 * time.Second
		}
		gc.outOfReach(outage, since)
		h.sweepAfter(15 * time.Second)
	}
	if one, two := gc.copies("line one"), gc.copies("line two"); one != 3 || two != 2 {
		t.Errorf("transcripts out of reach=%t: line one was posted %d times and line two %d, want 3 and 2: each once for the second conversation", outage, one, two)
	}

	l := newOpenLane(t, refuse)
	l.gc.leave()
	one := l.line("line one")
	first := l.first(one)
	l.clock.sleep(l.cfg, time.Second)
	two := l.line("line two")
	second := l.first(two)
	putInGCQueue(t, l.cfg.cityPath, l.gc.posts...)
	l.gc.handoff(l.clock.now().Add(time.Second))
	for i := 0; l.gc.copies("line one") < 2 && i < 20; i++ {
		first = l.goOn(first, one, 1, 30*time.Second)
	}
	second = l.goOn(second, two, 1, time.Second)
	if got := l.gc.copies("line two"); got != 1 {
		t.Fatalf("mention-only road: line two was posted %d times, want it to wait behind line one", got)
	}
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	l.gc.set(func() {
		l.gc.working = true
		l.gc.unread = func(int) bool { return true }
	})
	since = 0
	for i := 0; i < 40; i++ {
		if l.gc.copies("line two") == 2 {
			since += 20 * time.Second
		}
		l.gc.outOfReach(outage, since)
		first = l.goOn(first, one, 1, 10*time.Second)
		second = l.goOn(second, two, 1, 10*time.Second)
	}
	if one, two := l.gc.copies("line one"), l.gc.copies("line two"); one != 3 || two != 2 {
		t.Errorf("mention-only road, transcripts out of reach=%t: line one was posted %d times and line two %d, want 3 and 2", outage, one, two)
	}
}

// A mention reaches the lane twice. When the adapter stops, the copy that waited
// for the other one knows nothing about the line: it does not write over what the
// other one put on the receipt, sets no sign and sends no mail.
func TestWaitingCopyLeavesTheLineToTheOther(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse  string
		durable bool
	}{"typed": {durable: true}, "typed, no receipt keeps it": {}, "refused": {refuse: refusedHooksRunning, durable: true}} {
		t.Run(name, func(t *testing.T) {
			l := newRestartedLane(t, func(int, string, string) string { return "" })
			at := l.clock.now()
			origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: "C1", TS: slackTSFromTime(at)}
			raw, _ := json.Marshal(humanMessage(origin.TS, "line one"))
			if created, _, err := l.receipts.Admit(&IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusDelivered, ReceivedAt: at}); err != nil || !created {
				t.Fatalf("admit: %v %v", created, err)
			}
			line := newOpenLane(t, func(int, string, string) string { return tc.refuse })
			line.gc.typedAway(1)
			line.cfg.draining = &atomic.Bool{}
			line.cfg.inboundJournal = &inboundJournal{dir: t.TempDir()} // whose observer goes on with a typed line
			line.lane.durable, line.lane.onOpen = tc.durable, func(t mentionOnlyTarget) { l.gw.recordMentionOnlyOpen(origin, t) }
			in := line.line("line one")
			steps := 12
			if tc.refuse != "" {
				steps = 2 // before anybody is told
			}
			o := line.goOn(line.first(in), in, steps, 30*time.Second)
			line.mustBeOpen(t, "before the stop", o)
			mails := len(line.mails.all())
			line.cfg.draining.Store(true)
			twin := make(chan mentionOnlyOutcomes, 1)
			waits := make(chan struct{})
			go func() { close(waits); twin <- line.first(in) }()
			<-waits
			time.Sleep(50 * time.Millisecond)
			o = retryMentionOnlyFailed(line.cfg, line.lane, o, in)
			signs := func() int {
				mentionOnlyFailures.mu.Lock()
				defer mentionOnlyFailures.mu.Unlock()
				return len(mentionOnlyFailures.m)
			}
			before := signs()
			waited := <-twin
			if len(waited.uncertain) != 1 || !waited.uncertain[0].open.waited {
				t.Fatalf("the second copy did not wait: %+v", waited)
			}
			waited = retryMentionOnlyFailed(line.cfg, line.lane, waited, in)
			l.gw.recordMentionOnlyOutcome(origin, nil, o.uncertain, true, false)
			l.gw.recordMentionOnlyOutcome(origin, nil, waited.uncertain, true, false)
			r, err := l.receipts.Get(origin)
			if err != nil || r == nil || len(r.MentionOnlyPending) != 1 {
				t.Fatalf("receipt = %+v, err=%v, want the line pending", r, err)
			}
			p := r.MentionOnlyPending[0]
			if tc.refuse == "" && (p.TypedAt.IsZero() || p.TypedInto != "conversation-1" || !p.Told) {
				t.Errorf("after the waiting copy ended: %+v, want where the line was typed to and that it was told about", p)
			}
			if tc.refuse != "" && !p.NotThere {
				t.Errorf("after the waiting copy ended: %+v, want on record that gc took nothing", p)
			}
			if got := signs(); got != before {
				t.Errorf("the waiting copy put the warning sign on the message: %d, was %d", got, before)
			}
			if got := len(line.mails.all()); got != mails {
				t.Errorf("%d mails at the stop, want none", got-mails)
			}
		})
	}
}

// When the first look for a typed line fails, nobody knows which conversation has
// it. Newer lines do not wait for that: gc's transcripts can be out of reach for
// long, and the line stands before them in the queue.
func TestFailedFirstLookHoldsNoNewerLine(t *testing.T) {
	for _, state := range []string{"unreadable", "older page unreadable"} {
		failedFirstLook(t, state)
	}
}

func failedFirstLook(t *testing.T, state string) {
	t.Helper()
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	gc.transcript, gc.pageFrom = state, h.now().Add(time.Millisecond)
	h.say(t, "the older line")
	h.advance(time.Second)
	h.say(t, "the newer line")
	if posts, _ := gc.counts(); posts != 2 {
		t.Errorf("transcript %s: %d posts, want the newer line typed behind the older one", state, posts)
	}

	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	l.gc.transcript, l.gc.pageFrom = state, l.clock.now().Add(time.Millisecond)
	l.first(l.line("the older line"))
	l.clock.sleep(l.cfg, time.Second)
	l.first(l.line("the newer line"))
	if posts, _ := l.gc.counts(); posts != 2 {
		t.Errorf("mention-only road, transcript %s: %d posts, want the newer line typed behind the older one", state, posts)
	}
}

// A line that moved to the next conversation keeps its place there when gc refuses
// it for a moment, however old it is and however long the turn runs: it is posted
// again at the usual pace, before newer lines.
func TestMovedLineThatIsRefusedKeepsItsPlace(t *testing.T) {
	refuse := func(n int, _, _ string) string {
		if n == 2 || n == 3 {
			return refusedHooksRunning
		}
		return ""
	}
	want := []string{"line one", "line two"}
	gc, srv := newPasteGC(t, refuse)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.typedAway(1)
	h.say(t, "line one")
	h.sweepAfter(12 * time.Minute)
	gc.handoff(h.now())
	h.sweepAfter(time.Minute)
	if got := gc.copies("line one"); got != 2 {
		t.Fatalf("line one was posted %d times, want the second one refused by the next conversation", got)
	}
	h.say(t, "line two")
	for i := 0; i < 6; i++ {
		h.sweepAfter(30 * time.Second)
	}
	if got := gc.order(want...); !slices.Equal(got, want) {
		t.Errorf("three minutes into the turn the session was given %v, want %v", got, want)
	}

	l := newOpenLane(t, refuse)
	l.gc.typedAway(1)
	one := l.line("line one")
	first := l.goOn(l.first(one), one, 24, 30*time.Second)
	l.gc.handoff(l.clock.now())
	first = l.goOn(first, one, 1, time.Minute)
	two := l.line("line two")
	second := l.first(two)
	for i := 0; i < 6; i++ {
		first = l.goOn(first, one, 1, 30*time.Second)
		second = l.goOn(second, two, 1, time.Second)
	}
	if got := l.gc.order(want...); !slices.Equal(got, want) {
		t.Errorf("mention-only road: three minutes into the turn the session was given %v, want %v", got, want)
	}
}

// Between two refused posts gc can give the session its own copy after all. The
// line is found there and not posted again.
func TestMovedLineThatArrivedIsNotPostedAgain(t *testing.T) {
	refuse := func(n int, _, _ string) string {
		if n == 1 {
			return ""
		}
		return refusedHooksRunning
	}
	arrives := func(gc *pasteGC, city, session string, at time.Time) (posts int) {
		putInGCQueue(t, city)
		gc.set(func() {
			gc.entries[session] = append(gc.entries[session], pasteEntry{at, gc.posts[0]})
			posts = len(gc.posts)
		})
		return posts
	}
	gc, srv := newPasteGC(t, refuse)
	h := newPersonRetryHarness(t, srv.URL, gc)
	gc.leave()
	origin := h.say(t, "the line of the night")
	putInGCQueue(t, h.gw.cfg.cityPath, gc.posts[0])
	gc.handoff(h.now().Add(time.Second))
	gc.set(func() { gc.working = true })
	for i := 0; i < 8; i++ {
		h.sweepAfter(time.Minute)
	}
	had := arrives(gc, h.gw.cfg.cityPath, "ollie-main", h.now())
	for i := 0; i < 3; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); had < 2 || posts != had || h.status(t, origin) != ingressStatusDelivered {
		t.Errorf("%d posts, then %d more after gc gave the line out, status %q; want some, none and delivered", had, posts-had, h.status(t, origin))
	}

	l := newOpenLane(t, refuse)
	l.gc.leave()
	in := l.line("the line of the night")
	o := l.first(in)
	putInGCQueue(t, l.cfg.cityPath, l.gc.posts[0])
	l.gc.handoff(l.clock.now().Add(time.Second))
	l.gc.set(func() { l.gc.working = true })
	o = l.goOn(o, in, 16, 30*time.Second)
	had = arrives(l.gc, l.cfg.cityPath, "mayor-session", l.clock.now())
	o = l.goOn(o, in, 6, 30*time.Second)
	if posts, _ := l.gc.counts(); had < 2 || posts != had || len(o.delivered) != 1 {
		t.Errorf("mention-only road: %d posts, then %d more after gc gave the line out, delivered=%d; want some, none and 1", had, posts-had, len(o.delivered))
	}
}

// Of a message to two seats, what became of the line at one is on record while gc
// still has the other's post: when the first seat hands off meanwhile, a newer
// line has to find the older one.
func TestTypedLineIsOnRecordWhileAnotherSeatIsSlow(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.blocked = map[string]bool{"riley-main": true}
	h := openTwoSeats(t, gc, srv.URL)
	h.looks, h.gw.assumeRead = true, false
	gc.set(func() {
		gc.working = true
		gc.unread = func(int) bool { return true }
	})
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now())}
	if w, handled := h.admitViaHandler(t, humanMessage(origin.TS, "line one"), 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("admit: handled=%v status=%d", handled, w.Code)
	}
	typed := func(session string) bool {
		r, err := h.receipts.Get(origin)
		if err != nil || r == nil {
			return false
		}
		for _, td := range r.Targets {
			if td.Session == session {
				return td.typed()
			}
		}
		return false
	}
	deadline := time.Now().Add(3 * time.Second)
	for !typed("ollie-main") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !typed("ollie-main") || typed("riley-main") {
		t.Errorf("while riley is slow: ollie's line typed on record=%t, riley's=%t, want true and false", typed("ollie-main"), typed("riley-main"))
	}
	gc.set(func() { gc.blocked = nil })
	srv.CloseClientConnections()
	h.wait()
}
