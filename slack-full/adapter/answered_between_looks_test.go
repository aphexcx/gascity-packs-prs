package main

import (
	"fmt"
	"testing"
	"time"
)

// The session reads a line that waited behind its turn, answers it and hands off.
// Whether the adapter looked at the old transcript in between must not matter: no
// mail, and no copy for the next conversation. looked=true is the control.
func TestLineAnsweredBetweenTwoLooksStaysSettledOverAHandoff(t *testing.T) {
	for _, s := range personSurfaces {
		for _, nextIsBusy := range []bool{false, true} {
			for _, looked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/nextIsBusy=%t/looked=%t", s.name, nextIsBusy, looked), func(t *testing.T) {
					t.Parallel()
					gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
					h := openPersonSurface(t, s, gc, srv.URL)
					h.looks, h.gw.assumeRead = true, false
					gc.projects = t.TempDir()
					h.gw.cfg.claudeProjectsDir = gc.projects
					mails := &noticeSpy{}
					h.gw.sendLateNotice = mails.send
					h.gw.cfg.companyLateLineReaders = map[string]string{"*": "mayor"}

					gc.typedAway(1) // the session is in the middle of a turn
					h.sayOn(t, s, "please order twelve more")
					h.sweepAfter(30 * time.Second)
					h.sweepAfter(30 * time.Second)
					h.advance(5 * time.Second)
					gc.readQueue(h.now()) // it reads the line, and answers
					if looked {
						h.sweepAfter(30 * time.Second)
					}
					h.advance(20 * time.Second)
					gc.ending = []map[string]any{saidEntry("end_turn")}
					gc.handoff(h.now())
					gc.set(func() { gc.working, gc.unread = nextIsBusy, func(int) bool { return nextIsBusy } })
					for i := 0; i < 30; i++ {
						h.sweepAfter(30 * time.Second)
					}

					if posts, _ := gc.counts(); posts != 1 {
						t.Errorf("posted %d times, want once: the next conversation was given a line that is answered", posts)
					}
					for _, m := range mails.all() {
						t.Errorf("a mail about a line that is answered: %s", m.Subject)
					}
				})
			}
		}
	}
}
