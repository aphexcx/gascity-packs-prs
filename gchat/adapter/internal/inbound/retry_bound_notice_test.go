package inbound

import (
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/puller"
)

// Exercise the stopped-city branch and notice scheduler from an empty ledger.
// A successful Raise hook stands for a mailed notice with its wake requested.
func TestUnansweredPostSameLifeRetryBoundNotice(t *testing.T) {
	for _, waiting := range []bool{true, false} {
		name := "without_waiting_notice"
		if waiting {
			name = "with_waiting_notice"
		}
		t.Run(name, func(t *testing.T) {
			rf := retrySetup(t)
			rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = true })
			out, _ := rf.p.Handle(t.Context(), event("example", "message.created", message()))
			if out != puller.Nack {
				t.Fatalf("stopped city returned %v", out)
			}

			if waiting {
				rf.clock.Add(2 * time.Minute)
				if err := rf.p.Poll(t.Context()); err == nil {
					t.Fatal("expected stopped-city error")
				}
				mails := rf.raises.list()
				if len(mails) != 1 || mails[0].Ended || !strings.Contains(mails[0].Body, "delivery or withdrawal") {
					t.Fatal("expected a current-life waiting notice without a deadline")
				}
			}
			rf.clock.Set(retryStart.Add(24 * time.Hour))
			if err := rf.p.Poll(t.Context()); err == nil {
				t.Fatal("stopped city did not retry")
			}
			if mails := rf.raises.list(); len(mails) != 1 || mails[0].Ended {
				t.Fatalf("waiting: %+v", mails)
			}
			rf.restart(t)
			rf.clock.Add(time.Hour)
			if err := rf.p.Poll(t.Context()); err == nil {
				t.Fatal("stopped city did not retry after restart")
			}
			c := rf.change(t, messageName)
			if c.Status != "intent" || c.NextAttempt.IsZero() || !c.RaisedEnd.IsZero() || len(rf.raises.list()) != 0 {
				t.Fatalf("lost retry state at 25 hours: %+v", c)
			}
			rf.gc.Configure(func(s *fakegc.Server) { s.CityNotRunning = false })
			rf.clock.Add(time.Minute)
			rf.poll(t)
			if mails := rf.raises.list(); len(mails) != 1 || !mails[0].Ended || !strings.Contains(mails[0].Body, "landed") {
				t.Fatalf("recovery: %+v", mails)
			}
		})
	}
}
