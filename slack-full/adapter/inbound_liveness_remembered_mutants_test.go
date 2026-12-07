package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Two rules round 1's mutation run left without a test (gp-34qs, rider 5),
// taken from the Fable read of round 1 under names of this branch. Both pass
// at round 1's head; each fails on its mutant (M19, M21).

// M19: a reply the backfill replayed makes its thread one a session took part
// in. The thread's only tie is a founder's answer the backfill replayed; three
// days on (its parent long off the page) a second answer is written in a
// socket gap and reaches gc once.
func TestAReplayedReplyRemembersItsThread(t *testing.T) {
	f := newRememberedFleet(t, 0, []string{"C1"}, "C1")
	parent := oldParent(tsAt(f.base, -30*time.Minute), "", 0)
	q1 := rememberedReply(tsAt(f.base, time.Minute), parent.TS, "the first answer, written in a socket gap")
	parent.LatestReply, parent.ReplyCount = q1.TS, 1
	f.hist.mu.Lock()
	f.hist.byChan["C1"] = []slackHistoryMessage{parent}
	f.hist.threads["C1|"+parent.TS] = []slackHistoryMessage{q1}
	f.hist.mu.Unlock()
	f.clock.t = f.base.Add(2 * time.Minute)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	if n := f.delivered(q1); n != 1 {
		t.Fatalf("the first answer was delivered %d times, want once (the listing finds a 30-minute-old parent)", n)
	}
	later := 72 * time.Hour
	f.clock.t = f.base.Add(later)
	noteLiveTopLevel(t, f.l, "EvLater", "C1", tsAt(f.base, later), "live traffic three days on")
	q2 := f.write("C1", parent.TS, later+time.Minute, "the second answer, three days on, in a socket gap")
	f.clock.t = f.base.Add(later + 2*time.Minute)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	if n := f.delivered(q2); n != 1 {
		t.Fatalf("the second answer, in a thread known only by a replayed reply, was delivered %d times, want once", n)
	}
}

// M21: a remembered-path read that fails stays owed on its entry (it never
// enters the pending set) and goes to the back of the queue.
func TestAFailedRememberedReadStaysOwedAtTheBack(t *testing.T) {
	f := newRememberedFleet(t, 21, []string{"C1"}, "C1")
	f.hist.mu.Lock()
	f.hist.errs["C1|"+f.parents[0]] = errors.New("conversations.replies not ok: ratelimited")
	f.hist.mu.Unlock()
	f.clock.t = f.base.Add(time.Second)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	if pending := f.l.pendingThreadsOf("C1"); len(pending) != 0 {
		t.Fatalf("the failed remembered read entered the pending set: %+v", pending)
	}
	if owed, _ := f.owed(); owed != 2 {
		t.Fatalf("owed after the first probe = %d, want 2 (the failed one and the 21st)", owed)
	}
}
