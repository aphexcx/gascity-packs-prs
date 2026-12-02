package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// An owed mark set during a probe stands (gp-34qs, rider 3). A probe drops its
// lock for the reads and the backfill; a gap mark that lands meanwhile — live
// delivery returning, a socket reconnect — covers replies the probe's reads
// may not have seen, so the probe's settle must not clear it, and a reconnect
// that finds a probe in flight must not be dropped.
//
// These tests drive the surfaces round 1 already has, so they compile at round
// 1's head and fail there by behavior.

// A confirmed outage. The probe at +15m reads the remembered thread and
// replays the founder's answer; while it replays, a second reply is written
// into the thread and live delivery returns (the alarm forces a socket
// reconnect before the backfill, which invites this overlap). Then a reply in
// the thread arrives live. The reply written during the replay still reaches
// gc, once.
func TestLiveDeliveryReturningDuringAProbeKeepsTheThreadsOwed(t *testing.T) {
	g := newGapThread(t)
	g.hist.mu.Lock()
	g.hist.byChan["C1"] = []slackHistoryMessage{histMsg(tsAt(g.base, 3*time.Minute), "U1", "a top-level line nobody received")}
	g.hist.mu.Unlock()
	answer := g.written(5*time.Minute, "a founder's answer in the outage")
	var during slackHistoryMessage
	fired := false
	g.l.deliver = func(ctx context.Context, env slackEventEnvelope) backfillDelivery {
		out := g.rec.deliver(ctx, env)
		var inner struct {
			TS string `json:"ts"`
		}
		_ = json.Unmarshal(env.Event, &inner)
		if !fired && inner.TS == answer.TS {
			fired = true
			during = g.written(15*time.Minute+time.Second, "a reply written while the probe replays")
			g.clock.t = g.base.Add(15*time.Minute + 2*time.Second)
			noteLiveTopLevel(t, g.l, "EvBack", "C1", tsAt(g.base, 15*time.Minute+2*time.Second), "live delivery is back")
		}
		return out
	}
	g.tickAt(12 * time.Minute) // the alarm
	g.tickAt(15 * time.Minute) // reads the thread and replays the answer; live delivery returns meanwhile
	if !fired {
		t.Fatalf("the probe at +15m did not replay the answer (deliveries: %d)", len(g.rec.all()))
	}
	g.clock.t = g.base.Add(16 * time.Minute)
	next := rememberedReply(tsAt(g.base, 16*time.Minute), g.parent, "a reply that arrives live")
	g.thread = append(g.thread, next)
	g.hist.mu.Lock()
	g.hist.threads["C1|"+g.parent] = g.thread
	g.hist.mu.Unlock()
	if got := noteLiveThreadReply(t, g.l, "EvNext", "C1", g.parent, next.TS, next.Text); got != inboundOriginLive {
		t.Fatalf("the live reply = %v, want live", got)
	}
	g.tickAt(18 * time.Minute)
	g.tickAt(21 * time.Minute)
	if n := g.delivered(during); n != 1 {
		t.Errorf("the reply written while the probe replayed was delivered %d times, want once", n)
	}
	if n := g.delivered(answer); n != 1 {
		t.Errorf("the answer was delivered %d times, want once", n)
	}
	if n := g.delivered(next); n != 0 {
		t.Errorf("the reply that arrived live was replayed %d times, want 0", n)
	}
}

// A quiet watchdog probe (nothing missed, no alarm) is held in its history
// read when the socket reconnects. The reconnect finds the probe in flight;
// the remembered threads are owed after it, and the next probe reads the
// founder's answer written in the socket gap.
func TestAReconnectDuringAQuietProbeOwesTheRememberedThreads(t *testing.T) {
	g := newGapThread(t)
	answer := g.written(5*time.Minute, "a founder's answer in the socket gap")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.hist.mu.Lock()
	g.hist.onHistory = func(string) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	g.hist.mu.Unlock()

	g.clock.t = g.base.Add(12 * time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.l.tick(context.Background()) // a quiet watchdog probe: idle 12m, nothing missed
	}()
	<-entered
	g.l.onTransportConnected(context.Background(), true) // the socket reconnects while the probe reads
	close(release)
	<-done
	g.hist.mu.Lock()
	g.hist.onHistory = nil
	g.hist.mu.Unlock()

	g.l.mu.Lock()
	owed := g.l.rememberedOwedLocked()
	g.l.mu.Unlock()
	if owed != 1 {
		t.Errorf("remembered threads owed after the quiet probe and the reconnect it overlapped = %d, want 1", owed)
	}
	g.clock.t = g.base.Add(13 * time.Minute)
	noteLiveTopLevel(t, g.l, "EvBack", "C1", tsAt(g.base, 13*time.Minute), "live delivery after the reconnect")
	g.tickAt(14*time.Minute + 30*time.Second)
	if n := g.delivered(answer); n != 1 {
		t.Errorf("the answer written in the socket gap was delivered %d times after the reconnect, want once", n)
	}
}
