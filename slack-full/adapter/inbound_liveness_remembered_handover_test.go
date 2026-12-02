package main

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A pending thread whose parent leaves the 24-hour scan window is retired to
// the dead letter. When the thread is one a session took part in, the parent
// leaving the window no longer means it is never read again: the thread goes
// back to its remembered entry, with no dead letter, and its reply reaches gc
// once the read succeeds. A pending thread no session took part in still
// retires, and the notice says why truly.
func TestRememberedPendingThreadIsHandedOverNotRetiredAtTheScanWindow(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver
	l.alert = (&alertRecorder{}).post

	// Two threads under parents 23h40m and 23h39m old: on the page the
	// probe reads until they pass the 24-hour line twenty minutes on.
	mine := oldParent(tsAt(base, -23*time.Hour-40*time.Minute), "", 0)
	other := oldParent(tsAt(base, -23*time.Hour-39*time.Minute), "", 0)
	r0 := rememberedReply(tsAt(base, -time.Minute), mine.TS, "an earlier answer")
	noteLiveThreadReply(t, l, "EvR0", "C1", mine.TS, r0.TS, r0.Text)

	// The outage: a missed top-level line confirms it; one reply in each
	// thread; both threads' reads fail.
	missed := histMsg(tsAt(base, 3*time.Minute), "U1", "a top-level line nobody received")
	r1 := rememberedReply(tsAt(base, 5*time.Minute), mine.TS, "an answer in my thread")
	q1 := rememberedReply(tsAt(base, 6*time.Minute), other.TS, "an answer in the other thread")
	mine.LatestReply, mine.ReplyCount = r1.TS, 2
	other.LatestReply, other.ReplyCount = q1.TS, 1
	hist.byChan["C1"] = []slackHistoryMessage{mine, other, missed}
	hist.threads["C1|"+mine.TS] = []slackHistoryMessage{r0, r1}
	hist.threads["C1|"+other.TS] = []slackHistoryMessage{q1}
	hist.errs["C1|"+mine.TS] = fmt.Errorf("conversations.replies not ok: ratelimited")
	hist.errs["C1|"+other.TS] = fmt.Errorf("conversations.replies not ok: ratelimited")

	clock.t = base.Add(12 * time.Minute)
	for i := 0; i < 3; i++ { // 12, 15, 18 minutes: both pending
		if i > 0 {
			clock.advance(3 * time.Minute)
		}
		l.tick(context.Background())
	}
	pending := map[string]bool{}
	for _, p := range l.pendingThreadsOf("C1") {
		pending[p.ParentTS] = true
	}
	if !pending[mine.TS] || !pending[other.TS] {
		t.Fatalf("pending threads = %+v, want both failing threads", l.pendingThreadsOf("C1"))
	}

	// My thread's read recovers. At 21 minutes my thread's parent passes the
	// 24-hour line, at 24 minutes the other's.
	delete(hist.errs, "C1|"+mine.TS)
	for i := 0; i < 3; i++ { // 21, 24, 27 minutes
		clock.advance(3 * time.Minute)
		l.tick(context.Background())
	}

	counts, _ := deliveredByTS(rec.all())
	if counts[r1.TS] != 1 {
		t.Fatalf("the reply in the remembered thread was delivered %d times, want once after the hand-over", counts[r1.TS])
	}
	var otherRecord *inboundDeadLetterRecord
	for _, r := range readDeadLetter(t, cfg) {
		if r.Inbound.ProviderMessageID == mine.TS {
			t.Fatalf("the remembered thread went to the dead letter: %q", r.Reason)
		}
		if r.Inbound.ProviderMessageID == other.TS {
			r := r
			otherRecord = &r
		}
	}
	if otherRecord == nil {
		t.Fatalf("the thread no session took part in did not retire to the dead letter")
	}
	if !strings.Contains(otherRecord.Reason, "its reads kept failing or its replies outran the probes") {
		t.Fatalf("the retire notice says %q, want the truer words", otherRecord.Reason)
	}
}

// The remembered threads ride the state file: after a restart, the startup
// probe reads them and delivers a reply written while the adapter was down.
func TestRememberedThreadsSurviveARestart(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	cfg.livenessStatePath = filepath.Join(t.TempDir(), "inbound_liveness.json")
	l1 := newTestLiveness(t, cfg, hist, clock)

	parentTS := tsAt(base, -72*time.Hour)
	r0 := rememberedReply(tsAt(base, -time.Minute), parentTS, "an earlier answer")
	noteLiveThreadReply(t, l1, "EvR0", "C1", parentTS, r0.TS, r0.Text)
	l1.saveState()

	// Down for half an hour; a founder answers in the old thread meanwhile.
	r1 := rememberedReply(tsAt(base, 10*time.Minute), parentTS, "written while the adapter was down")
	hist.threads["C1|"+parentTS] = []slackHistoryMessage{r0, r1}
	clock.t = base.Add(30 * time.Minute)
	l2 := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l2.deliver = rec.deliver
	l2.probe(context.Background(), probeModeReconnect, "startup (persisted watermarks)")

	counts, _ := deliveredByTS(rec.all())
	if counts[r1.TS] != 1 {
		t.Fatalf("the reply written during the downtime was delivered %d times after the restart, want once", counts[r1.TS])
	}
	if counts[r0.TS] != 0 {
		t.Fatalf("the reply delivered live before the restart was replayed %d times, want never", counts[r0.TS])
	}
}

// When live delivery returns after a stall, every remembered thread owes one
// more read: a reply written after the last probe and before the recovery is
// delivered by the next retry probe, and a live reply in an owed thread does
// not carry its cursor past it.
func TestRememberedThreadsAreReadOnceMoreWhenLiveDeliveryReturns(t *testing.T) {
	o := newRememberedOutage(t)
	o.probes(2) // 12 and 15 minutes: confirmed, then read

	r3 := rememberedReply(tsAt(o.base, 16*time.Minute), o.parent.TS, "written after the last probe")
	r4 := rememberedReply(tsAt(o.base, 17*time.Minute), o.parent.TS, "the first live event again")
	o.hist.threads["C1|"+o.parent.TS] = []slackHistoryMessage{o.r0, o.r1, o.r2, r3, r4}
	o.clock.t = o.base.Add(17 * time.Minute)
	if got := noteLiveThreadReply(t, o.l, "EvR4", "C1", o.parent.TS, r4.TS, r4.Text); got != inboundOriginLive {
		t.Fatalf("the live reply = %v, want live", got)
	}
	o.clock.advance(2 * time.Minute)
	o.l.tick(context.Background())
	o.clock.advance(3 * time.Minute)
	m := o.hist.mark()
	o.l.tick(context.Background())
	if got := o.hist.repliesSince(m); len(got) != 0 {
		t.Fatalf("replies calls after the recovery read = %v, want none (nothing owed)", got)
	}

	counts, _ := deliveredByTS(o.rec.all())
	if counts[r3.TS] != 1 {
		t.Fatalf("the reply written between the last probe and the recovery was delivered %d times, want once", counts[r3.TS])
	}
	if counts[r4.TS] != 0 {
		t.Fatalf("the reply that arrived live was replayed %d times, want never", counts[r4.TS])
	}
}
