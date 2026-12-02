package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// The case no alarm confirms (gp-y1sa, the mayor's pick (y)): live delivery
// stops and nobody writes anything the probe can see — no top-level line, no
// reply under a parent on the history page — so the quiet watchdog probes
// alarm nothing and read no remembered thread. A reply written meanwhile in a
// thread whose parent is past the history page waits for the next probe that
// covers a gap: a socket reconnect owes every remembered thread a read, that
// one included, and the reads that follow reach every one of them within
// ceil(25/20) = 2 probes.
func TestASocketReconnectOwesEveryRememberedThreadARead(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base.Add(-30 * time.Minute)}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver

	// The history page: 250 newer top-level posts (agents' own) push a
	// parent two hours old past the 200 the probe reads.
	var page []slackHistoryMessage
	for i := 0; i < 250; i++ {
		m := histMsg(tsAt(base, -119*time.Minute+time.Duration(i)*10*time.Second), "", fmt.Sprintf("an agent's post %d", i))
		m.BotID = "B1"
		page = append(page, m)
	}

	// 25 remembered threads, one more than a probe reads: thread 0 under the
	// parent past the page, the rest under parents three days old.
	parents := make([]string, 25)
	parents[0] = tsAt(base, -2*time.Hour)
	for k := 1; k < 25; k++ {
		parents[k] = tsAt(base, -72*time.Hour+time.Duration(k)*time.Second)
	}
	for k, parent := range parents {
		clock.advance(time.Second)
		joined := rememberedReply(slackTSFromTime(clock.now()), parent, fmt.Sprintf("joined %d", k))
		hist.threads["C1|"+parent] = []slackHistoryMessage{joined}
		noteLiveThreadReply(t, l, fmt.Sprintf("EvJ%d", k), "C1", parent, joined.TS, joined.Text)
	}
	pastPage := oldParent(parents[0], "", 1)
	hist.byChan["C1"] = append([]slackHistoryMessage{pastPage}, page...)

	// Live delivery stops. Two answers are written, nothing else.
	missedPastPage := rememberedReply(tsAt(base, 5*time.Minute), parents[0], "an answer under the parent past the page")
	missedOld := rememberedReply(tsAt(base, 6*time.Minute), parents[24], "an answer under a three-day-old parent")
	hist.threads["C1|"+parents[0]] = append(hist.threads["C1|"+parents[0]], missedPastPage)
	hist.threads["C1|"+parents[24]] = append(hist.threads["C1|"+parents[24]], missedOld)

	// Quiet watchdog probes: nothing they can see was missed — no alarm, no
	// remembered read.
	clock.t = base.Add(12 * time.Minute)
	m := hist.mark()
	l.tick(context.Background())
	clock.advance(3 * time.Minute)
	l.tick(context.Background())
	if got := hist.repliesSince(m); len(got) != 0 {
		t.Fatalf("the quiet probes made replies calls %v, want none", got)
	}
	if n := len(rec.all()); n != 0 {
		t.Fatalf("the quiet probes delivered %d message(s), want none", n)
	}

	// The socket reconnects, and two probes follow.
	clock.advance(3 * time.Minute)
	read := map[string]bool{}
	m = hist.mark()
	l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	first := hist.repliesSince(m)
	if len(first) != 20 {
		t.Fatalf("the reconnect probe made %d replies calls, want 20 (every remembered thread owed, 20 read a probe)", len(first))
	}
	for _, c := range first {
		read[threadOfCall(c)] = true
	}
	clock.advance(3 * time.Minute)
	m = hist.mark()
	l.tick(context.Background())
	for _, c := range hist.repliesSince(m) {
		read[threadOfCall(c)] = true
	}
	for k, parent := range parents {
		if !read["C1|"+parent] {
			t.Fatalf("remembered thread %d (%s) was not read within two probes of the reconnect", k, parent)
		}
	}
	counts, _ := deliveredByTS(rec.all())
	for _, r := range []slackHistoryMessage{missedPastPage, missedOld} {
		if counts[r.TS] != 1 {
			t.Fatalf("%q was delivered %d times after the reconnect, want once", r.Text, counts[r.TS])
		}
	}
}
