package main

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The mention-only road keeps the rule of company_read_test.go: gc's success
// says that a line was typed, and a line is delivered when the session's
// transcript shows it (gp-stu6i).

// goOn takes the lane's next steps, one each time the clock moves by d.
func (l *openLane) goOn(o mentionOnlyOutcomes, in externalInboundMessage, n int, d time.Duration) mentionOnlyOutcomes {
	for i := 0; i < n && len(o.uncertain) > 0; i++ {
		l.clock.sleep(l.cfg, d)
		again := o.uncertain
		o.uncertain = nil
		o.add(deliverMentionOnlyOutcomes(l.cfg, again, in, l.lane))
	}
	return o
}

func (l *openLane) given(texts ...string) (out []string) {
	l.gc.mu.Lock()
	defer l.gc.mu.Unlock()
	for _, e := range l.gc.entries["mayor-session"] {
		for _, text := range texts {
			if strings.Contains(e.text, text) {
				out = append(out, text)
			}
		}
	}
	return out
}

func (l *openLane) mustBeOpen(t *testing.T, when string, o mentionOnlyOutcomes) {
	t.Helper()
	if len(o.delivered) != 0 || len(o.uncertain) != 1 {
		t.Fatalf("%s: delivered=%d open=%d, want the line open: no turn was given it", when, len(o.delivered), len(o.uncertain))
	}
}

func TestMentionOnlyLineBetweenTwoSessionsReachesTheNext(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.leave()
	in := l.line("the older line")
	older := l.first(in)
	l.mustBeOpen(t, "at once after gc's success", older)
	older = l.goOn(older, in, 4, 30*time.Second)
	l.mustBeOpen(t, "before the next session", older)
	if posts, _ := l.gc.counts(); posts != 1 {
		t.Fatalf("typed %d times with nobody there, want 1", posts)
	}

	l.gc.handoff(l.clock.now())
	l.clock.sleep(l.cfg, time.Second)
	next := l.line("the newer line")
	newer := l.first(next) // its lane is quicker than the older line's
	if got := l.given("the older line", "the newer line"); len(got) != 0 {
		t.Fatalf("the next session was given %v first, want the newer line to wait", got)
	}
	older = l.goOn(older, in, 4, 30*time.Second)
	newer = l.goOn(newer, next, 4, 30*time.Second)
	if len(older.delivered) != 1 || len(newer.delivered) != 1 {
		t.Fatalf("delivered: older=%d newer=%d, want both", len(older.delivered), len(newer.delivered))
	}
	if got := l.given("the older line", "the newer line"); !slices.Equal(got, []string{"the older line", "the newer line"}) {
		t.Fatalf("the next session was given %v, want each line once and the older one first", got)
	}
	if text := l.gc.landed[0]; !strings.Contains(text, "You may have this already") {
		t.Errorf("the copy for the next session does not say that there was one before:\n%s", text)
	}
}

func TestMentionOnlyLineInTheInputQueueIsNotDelivered(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	in := l.line("are you there")
	o := l.goOn(l.first(in), in, 9, 30*time.Second)
	l.mustBeOpen(t, "in the middle of the turn", o)
	if sent := l.mails.all(); len(sent) != 0 {
		t.Fatalf("%d mail(s) before five minutes, want none", len(sent))
	}
	o = l.goOn(o, in, 80, 30*time.Second)
	l.mustBeOpen(t, "after forty minutes of the same turn", o)
	sent := l.mails.all()
	if len(sent) != 1 || sent[0].To != "second-reader" || !strings.Contains(sent[0].Body, "waits in the input queue") {
		t.Fatalf("mails = %+v, want one that says that the line waits in the queue", sent)
	}
	mentionOnlyFailures.mu.Lock()
	signed := len(mentionOnlyFailures.m)
	mentionOnlyFailures.mu.Unlock()
	if signed != 0 {
		t.Error("the line carries the warning sign while a live session has it")
	}
	if d := l.cfg.mentionOnlyDeliveries.forSession("mayor-session"); len(d) != 1 || d[0].Provisional {
		t.Errorf("a reply of the session does not find the line it may have read: %+v", d)
	}
	l.gc.readQueue(l.clock.now())
	l.gc.mu.Lock()
	l.gc.working = false
	l.gc.mu.Unlock()
	o = l.goOn(o, in, 4, 30*time.Second)
	if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 1 || landed != 1 {
		t.Fatalf("delivered=%d posts=%d landed=%d, want 1, 1 and 1", len(o.delivered), posts, landed)
	}
}

// A company bot's line keeps gc's word.
func TestMentionOnlyBotLineKeepsGCsWord(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.lane.person = false
	l.gc.typedAway(1)
	if o := l.first(l.line("a bot's line")); len(o.delivered) != 1 {
		t.Fatalf("delivered=%d, want 1", len(o.delivered))
	}
}

// olderOpen reports an older line on record, typed or not.
func (m *mentionOnlyOrder) olderOpen(session, ts string) bool {
	holds, typed := m.older(session, ts)
	return holds || len(typed) > 0
}

// observed puts the lane's posts in a journal and an observer beside them, and
// counts the observer's mails.
func (l *openLane) observed(t *testing.T) (step func(), alerts *int) {
	t.Helper()
	t.Setenv("SLACK_INGESTION_OBSERVER_DISABLED", "")
	l.cfg.draining = &atomic.Bool{}
	l.cfg.inboundJournal = &inboundJournal{dir: t.TempDir(), now: l.clock.now}
	alerts = new(int)
	o := &ingestionObserver{cfg: l.cfg, now: l.clock.now, notify: func(context.Context, []inboundJournalRecord) error { *alerts++; return nil }}
	o.fetch = o.fetchTranscript
	return func() {
		t.Helper()
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}, alerts
}

// One unread line gives one mail. While the lane looks for a line it has the
// mail, and the observer of ingested lines has none. A line whose lane is gone
// is the observer's again, unless a receipt brings it back to a lane.
func TestMentionOnlyUnreadLineIsOneMail(t *testing.T) {
	for _, durable := range []bool{false, true} {
		l := newOpenLane(t, func(int, string, string) string { return "" })
		step, alerts := l.observed(t)
		l.lane.durable = durable
		l.gc.typedAway(1)
		in := l.line("are you there")
		o := l.first(in)
		for i := 0; i < 24; i++ {
			o = l.goOn(o, in, 1, 30*time.Second)
			step()
		}
		if sent := l.mails.all(); len(sent) != 1 || *alerts != 0 {
			t.Fatalf("durable=%t: %d mail(s) of the lane and %d of the observer, want 1 and 0", durable, len(sent), *alerts)
		}

		// The adapter stops, and starts anew without the lane.
		l.cfg.draining.Store(true)
		o = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
		if sent := l.mails.all(); len(sent) != 1 {
			t.Fatalf("durable=%t: %d mails after the stop, want still 1", durable, len(sent))
		}
		// The next start would not know of a sign, and not take it off again.
		mentionOnlyFailures.mu.Lock()
		signed := len(mentionOnlyFailures.m)
		mentionOnlyFailures.mu.Unlock()
		if signed != 0 {
			t.Errorf("durable=%t: the stop put a warning sign on a line the next start goes on with", durable)
		}
		run := adapterRun
		adapterRun = "another run"
		step()
		step()
		adapterRun = run
		if want := map[bool]int{false: 1, true: 0}[durable]; *alerts != want {
			t.Errorf("durable=%t: %d mail(s) of the observer after a restart, want %d", durable, *alerts, want)
		}
	}
}

// The receipt keeps what the next start has to know about a typed line: it is
// not typed a second time behind the same turn, nobody is told twice, and the
// next conversation gets it.
func TestMentionOnlyTypedLineOverARestart(t *testing.T) {
	l := newRestartedLane(t, func(int, string, string) string { return "" })
	mails := &noticeSpy{}
	l.gw.sendLateNotice, l.looks, l.gw.assumeRead = mails.send, true, false
	posts := func() (n int) { // under gc.mu
		for _, session := range l.gc.sessions {
			if session == "outsider-session" {
				n++
			}
		}
		return n
	}
	l.gc.working = true
	l.gc.unread = func(n int) bool { return l.gc.sessions[n-1] == "outsider-session" && posts() == 1 }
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
	outsider := func() (n int) {
		for _, m := range mails.all() {
			if strings.Contains(m.Subject, "outsider") {
				n++
			}
		}
		return n
	}
	within(t, func() bool { return pending().Told })
	if p := pending(); p.TypedAt.IsZero() || p.TypedInto != "conversation-1" || outsider() != 1 {
		t.Fatalf("on the receipt: %+v, mails=%d, want where the line was typed to and one mail", p, outsider())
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
	within(t, func() bool { return l.clock.now().Sub(again) > 15*time.Minute })
	l.gc.mu.Lock()
	typed := posts()
	l.gc.mu.Unlock()
	if typed != 1 || outsider() != 1 {
		t.Fatalf("fifteen minutes after the restart: posts=%d mails=%d, want still 1 and 1", typed, outsider())
	}
	l.gc.handoff(l.clock.now())
	if got := l.landedLines(1); !slices.Equal(got, []string{"line one"}) {
		t.Fatalf("the next conversation was given %v, want the line once", got)
	}
}

// within waits for something the lane does by its own clock.
func within(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not in 30 seconds")
		}
	}
}
