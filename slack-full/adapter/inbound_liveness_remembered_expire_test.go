package main

import (
	"testing"
	"time"
)

// A gap probe marks owed before it forgets (gp-34qs, rider 4). A thread idle
// six days and 23 hours when an outage starts, with a founder's reply written
// in the outage, is read by the reconnect after the seventh day, not
// forgotten by it.
//
// This test drives the surfaces round 1 already has, so it compiles at round
// 1's head and fails there by behavior.
func TestAGapProbeReadsAThreadThatCrossedSevenDaysInTheOutage(t *testing.T) {
	g := newGapThread(t) // the thread's last message arrived live at base
	day := 24 * time.Hour
	g.clock.t = g.base.Add(6*day + 23*time.Hour)
	noteLiveTopLevel(t, g.l, "EvLast", "C1", tsAt(g.base, 6*day+23*time.Hour), "the last line that arrived live")
	answer := g.written(6*day+23*time.Hour+30*time.Minute, "a founder's reply written in the outage")
	g.reconnectAt(7*day + 10*time.Minute)
	if n := g.delivered(answer); n != 1 {
		t.Errorf("the reply written in the outage, in a thread that passed seven days idle during it, was delivered %d times after the reconnect, want once", n)
	}
}
