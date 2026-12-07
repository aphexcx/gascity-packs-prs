package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Two guards on how an owed thread's debt ends (gp-34qs, order 2), added
// after round 2's mutation run found no test for them (mutants N7, N10).

// A read that goes through resets the failed-read count: nine failed reads,
// then one that goes through, then a later gap whose first read fails: the
// thread is still owed and named nowhere. Without the reset the tenth failure
// would end a debt that is one failure old. Green at round 1's head by design
// (there the debt never ends); red on mutant N7.
func TestAReadThatGoesThroughResetsTheFailedReadCount(t *testing.T) {
	f := newRememberedFleet(t, 0, []string{"C1"}, "C1")
	parent := f.join(t, "C1", tsAt(f.base, -72*time.Hour))
	key := "C1|" + parent
	f.clock.t = f.base
	f.hist.mu.Lock()
	f.hist.errs[key] = errors.New("conversations.replies not ok: ratelimited")
	f.hist.mu.Unlock()
	f.clock.t = f.base.Add(time.Second)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	for i := 1; i < 9; i++ {
		f.clock.t = f.base.Add(time.Duration(i) * 3 * time.Minute)
		f.l.probe(context.Background(), probeModeRetry, "held replay retry")
	}
	if n := f.threadReads("C1", parent); n != 9 {
		t.Fatalf("failed reads of the thread = %d, want 9", n)
	}
	if owed, _ := f.owed(); owed != 1 {
		t.Fatalf("owed after nine failed reads = %d, want 1", owed)
	}
	f.hist.mu.Lock()
	delete(f.hist.errs, key)
	f.hist.mu.Unlock()
	f.clock.t = f.base.Add(30 * time.Minute)
	f.l.probe(context.Background(), probeModeRetry, "held replay retry")
	if owed, _ := f.owed(); owed != 0 {
		t.Fatalf("owed after a read that went through = %d, want 0", owed)
	}
	f.hist.mu.Lock()
	f.hist.errs[key] = errors.New("conversations.replies not ok: ratelimited")
	f.hist.mu.Unlock()
	f.clock.t = f.base.Add(40 * time.Minute)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	if owed, _ := f.owed(); owed != 1 {
		t.Errorf("owed after the next gap's first failed read = %d, want 1: the count was not reset by the read that went through", owed)
	}
	if n := noticeLinesNaming(settledAlerts(f.alerts), parent); n != 0 {
		t.Errorf("notice lines naming the thread = %d, want 0", n)
	}
}

// A debt the failed reads ended is named once, and the stretch it named is
// not read again: the bot is removed from a channel, a founder's reply is
// written there, ten failed reads end the thread's debt and name the
// stretch (the dead letter tells the operator to re-post it by hand); then
// the bot is added back and a later gap reads the thread. The named reply is
// neither replayed (a second copy beside the one re-posted by hand) nor named
// again; a reply written after the debt ended is delivered once. Red on
// mutant N10 (and at round 1's head, where the debt never ends).
func TestADebtTheFailedReadsEndedIsNamedOnceAndNotReadAgain(t *testing.T) {
	f := newRememberedFleet(t, 0, []string{"C1", "C2"}, "C1")
	parent := f.join(t, "C2", tsAt(f.base, -72*time.Hour))
	f.clock.t = f.base
	f.hist.mu.Lock()
	f.hist.errs["C2"] = errors.New("conversations.history not ok: not_in_channel")
	f.hist.mu.Unlock()
	named := f.write("C2", parent, 30*time.Second, "a founder's reply while the bot was out of the channel")

	f.clock.t = f.base.Add(time.Minute)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	f.run(t, 90*time.Second, 45*time.Minute, true)
	if owed, _ := f.owed(); owed != 0 {
		t.Fatalf("owed 45 minutes after the reconnect = %d, want 0 (ten failed reads end the debt)", owed)
	}

	// The bot is added back; a later reply is written in a socket gap.
	f.hist.mu.Lock()
	delete(f.hist.errs, "C2")
	f.hist.mu.Unlock()
	after := f.write("C2", parent, 55*time.Minute, "a reply written after the debt ended")
	f.clock.t = f.base.Add(time.Hour)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	f.run(t, time.Hour+30*time.Second, time.Hour+10*time.Minute, true)

	if n := f.delivered(after); n != 1 {
		t.Errorf("the reply written after the debt ended was delivered %d times, want once", n)
	}
	if n := f.delivered(named); n != 0 {
		t.Errorf("the reply in the stretch the ended debt named was replayed %d times, want 0 (it was named for the operator to re-post by hand)", n)
	}
	if n := noticeLinesNaming(settledAlerts(f.alerts), parent); n != 1 {
		t.Errorf("notice lines naming the thread = %d, want 1", n)
	}
	if n := deadLetterRecordsFor(t, f.cfg, "C2", parent); n != 1 {
		t.Errorf("dead-letter records for the thread = %d, want 1", n)
	}
}
