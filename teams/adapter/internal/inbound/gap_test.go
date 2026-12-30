package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two lines are written while Microsoft is quiet, one after. A late notice
// of the first one can come in the very cycle that reads the gap.
func TestLinesOfAGapArriveOnce(t *testing.T) {
	for name, late := range map[string]int{"no notice": 0, "a late notice": 1} {
		t.Run(name, func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				q.late = late == 1
				q.pass(5 * time.Minute)
				q.line() // the chat is known from here on
				q.fail = renew
				q.pass(patience - 5*time.Minute)
				for range 2 {
					q.line()
					q.pass(time.Minute)
				}
				if len(q.missed) != 2 || len(q.sent) != 1 {
					t.Fatalf("no gap: missed %d, sent %d", len(q.missed), len(q.sent))
				}
				q.fail = ""
				q.pass(time.Minute)
				if got := q.arrived(); !slices.Equal(got, numbers(3)) || q.lateRows != late || len(q.rows) != 0 {
					t.Errorf("a minute after the renewal gc had %v, after %d late notices", got, q.lateRows)
				}
				q.line()
				q.pass(6 * time.Minute)
				if got := q.arrived(); !slices.Equal(got, numbers(4)) {
					t.Errorf("gc got %v", got)
				}
			})
		})
	}
}

// The token of the last good call ends while renewals fail. Microsoft does
// not mind, so the box says nothing of it and reads no chat for it.
func TestTheEndOfATokenIsNoGap(t *testing.T) {
	inQuiet(t, 8*time.Minute, 70*time.Minute, func(q *quiet) {
		q.pass(time.Minute)
		q.line()
		q.fail = renew
		q.pass(5 * time.Minute)
		if q.words()["renewal_failure"] == nil {
			t.Fatal("no failed renewal")
		}
		q.pass(6 * time.Minute) // the token ended four minutes ago
		q.line()
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, numbers(2)) || q.words()["not_hearing"] != nil {
			t.Errorf("gc got %v, status %v", got, q.words())
		}
		q.fail, q.events = "", nil
		q.pass(time.Minute)
		q.stop()
		q.start()
		q.pass(time.Minute)
		if q.count(renew) != 1 || q.count(read)+q.count(list) != 0 {
			t.Errorf("after the renewal: %v", q.events)
		}
	})
}

// The service was off for two hours. Its state file says when Microsoft last
// heard from it.
func TestLineWrittenWhileTheServiceWasOff(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(time.Minute)
		q.line()
		q.pass(6 * time.Minute)
		q.stop()
		q.pass(2 * time.Hour)
		q.line()
		// The first renewal fails. The line is read all the same.
		q.fail = renew
		q.start()
		q.pass(time.Second)
		if got := q.arrived(); !slices.Equal(got, numbers(2)) {
			t.Errorf("gc got %v", got)
		}
	})
}

// gc or Microsoft's history is away in the very cycle that reads the gap. The
// service may be started again before they are back.
func TestLineOfAGapOutlivesAFailedCycle(t *testing.T) {
	for _, tc := range []struct {
		name, away string
		restart    bool
	}{{"gc", post, false}, {"gc and a restart", post, true}, {"history", read, false}, {"history and a restart", read, true}} {
		t.Run(tc.name, func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				q.pass(time.Minute)
				q.line()
				q.pass(5 * time.Minute)
				q.stop()
				q.pass(patience)
				q.line()
				q.fail = tc.away
				q.start()
				q.pass(2 * time.Minute)
				if len(q.confirmed) != 2 || len(q.arrived()) != 1 {
					t.Fatalf("%d renewals, gc got %v", len(q.confirmed)-1, q.arrived())
				}
				if tc.restart {
					q.stop()
					q.start()
				}
				q.pass(2 * time.Minute)
				q.fail, q.events = "", nil
				q.pass(20 * time.Minute)
				if got := q.arrived(); !slices.Equal(got, numbers(2)) {
					t.Errorf("gc got %v", got)
				}
				if n := q.count(read); n != 1 {
					t.Errorf("the chat was read %d times after everything was back", n)
				}
			})
		})
	}
}

// A chat that began during the gap has no cursor. The list of chats finds it,
// at most once more between two daily looks, however many gaps there are.
func TestChatThatBeganInAGap(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		gap := func(meanwhile func()) {
			q.pass(5 * time.Minute)
			q.stop()
			q.pass(time.Hour)
			meanwhile()
			q.start()
			q.pass(time.Minute)
		}
		gap(func() {
			m := q.message("77")
			m["chatId"] = "second"
			q.began = []object{m}
		})
		if len(q.sent) != 1 || q.sent[0]["conversation"].(object)["conversation_id"] != "second" {
			t.Errorf("gc got %d messages", len(q.sent))
		}
		for range 3 {
			n := q.count(read)
			gap(func() {})
			if q.count(read) != n+1 {
				t.Error("no gap")
			}
		}
		if n := q.count(list); n != 2 || len(q.sent) != 1 {
			t.Errorf("after four gaps the chats were listed %d times, gc got %d messages", n, len(q.sent))
		}
	})
}

func TestSaysWhenItDoesNotHear(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		silence := func() any { return q.words()["not_hearing"] }
		last := time.Now().UTC().Format(time.RFC3339)
		q.fail = renew
		q.pass(45 * time.Minute)
		if silence() != nil {
			t.Errorf("after 45 minutes: %v", silence())
		}
		q.pass(time.Second)
		want := "Microsoft has not confirmed the subscription since " + last + "; messages may not arrive"
		if silence() != want {
			t.Errorf("after more than 45 minutes: %v, want %q", silence(), want)
		}
		q.fail = ""
		q.pass(time.Minute)
		if silence() != nil {
			t.Errorf("after a good renewal: %v", silence())
		}
		// Nothing moves in the service any more, and it still knows.
		q.stop()
		q.pass(time.Hour)
		if silence() == nil {
			t.Error("a reader at a standstill says that it hears")
		}
	})
}

// The rest of a cycle can take minutes. The status does not wait for it.
func TestARenewalShowsAtOnce(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(time.Hour)
	if f.words()["not_hearing"] == nil {
		t.Fatal("an hour without a renewal and no word")
	}
	f.hold, f.release = "GET /v1/inbox", make(chan struct{})
	f.events = nil
	done := make(chan error, 1)
	go func() { done <- f.r.cycle(context.Background()) }()
	for start := time.Now(); f.count(f.hold) == 0 && time.Since(start) < 10*time.Second; {
		time.Sleep(10 * time.Millisecond)
	}
	s := f.words()
	if f.count(renew) != 1 || s["not_hearing"] != nil || s["last_confirmed"] != f.now.Format(time.RFC3339) {
		t.Errorf("after the renewal, before the end of the cycle: %v", s)
	}
	close(f.release)
	must(t, <-done)
}

func TestNeverConfirmedIsNotHearing(t *testing.T) {
	f := setup(t)
	if got := f.words()["not_hearing"]; got != nil {
		t.Errorf("a confirmed box: %v", got)
	}
	must(t, os.Remove(f.r.path))
	f.restart()
	// From the first moment, before it has looked at anything.
	if got := f.words()["not_hearing"]; got != unsettled {
		t.Errorf("before it is seen as enrolled: %v", got)
	}
	f.fail = create
	if f.r.cycle(t.Context()) == nil {
		t.Fatal("subscribed")
	}
	if got := f.words(); got["not_hearing"] != "Microsoft has not confirmed a subscription yet; messages may not arrive" || got["renewal_failure"] != "HTTP 503" {
		t.Errorf("without a subscription: %v", got)
	}
	f.r.cfg.GatewayURL = ""
	off := New(f.r.cfg, f.src, nil).Status()
	if data, _ := json.Marshal(off); strings.Contains(string(data), "not_hearing") {
		t.Errorf("inbound off: %s", data)
	}
}

const noSubscription = "The subscription with Microsoft has ended and there is no new one yet; messages may not arrive"

// Three roads lead to a box without a live subscription. Microsoft refuses
// the new one, and the last good call is only minutes old.
func TestWithoutALiveSubscriptionItDoesNotHear(t *testing.T) {
	for name, tc := range map[string]struct {
		grant time.Duration
		end   func(*fixture)
	}{
		"removed": {0, func(f *fixture) { f.lifecycle(1, "subscriptionRemoved") }},
		"404 to the renewal": {0, func(f *fixture) {
			f.now = f.now.Add(29 * time.Minute)
			f.gone = true
		}},
		"the end of a short grant": {6 * time.Minute, func(f *fixture) { f.now = f.now.Add(6 * time.Minute) }},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.grant = tc.grant
			f.now = f.now.Add(30 * time.Minute)
			f.poll()
			if got := f.words()["not_hearing"]; got != nil {
				t.Fatalf("with a subscription: %v", got)
			}
			tc.end(f)
			f.fail = create
			if f.r.cycle(t.Context()) == nil {
				t.Fatal("subscribed")
			}
			if s := f.words(); s["not_hearing"] != noSubscription || s["renewal_failure"] != "HTTP 503" {
				t.Errorf("without a subscription the status says %v", s)
			}
			f.fail, f.gone, f.grant = "", false, 0
			f.rows = nil // a real new subscription has an id of its own
			f.now, f.events = f.now.Add(30*time.Second), nil
			f.poll()
			if s := f.words(); s["not_hearing"] != nil || f.count(create) != 1 {
				t.Errorf("with a new one: %v", s)
			}
			// A chat can have begun without a subscription.
			if f.count(list) != 1 {
				t.Errorf("after the gap: %v", f.events)
			}
		})
	}
}

// The date passes while nothing moves in the service.
func TestASubscriptionThatEndedIsSeenByTheClock(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(30 * time.Minute)
	f.grant = 10 * time.Minute
	f.poll()
	f.now = f.now.Add(10*time.Minute - time.Second)
	if got := f.words()["not_hearing"]; got != nil {
		t.Errorf("before its end: %v", got)
	}
	end := f.now.Add(time.Second)
	f.now = end
	if s := f.words(); s["not_hearing"] != noSubscription || s["not_hearing_since"] != end.Format(time.RFC3339) {
		t.Errorf("at its end: %v", s)
	}
}

// second has a chat of its own begin, with one line that is never announced.
func (f *fixture) second() {
	m := f.message("77")
	m["chatId"] = "second"
	f.began = []object{m}
}

func (f *fixture) secondArrived() bool {
	return slices.ContainsFunc(f.sent, func(m object) bool { return m["conversation"].(object)["conversation_id"] == "second" })
}

// The list of chats fails for a while in the cycle after the renewal. The
// look is not spent, the inbox is acknowledged all the same, and wakes do not
// make the tries more frequent.
func TestAListThatFailsIsNoLook(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart %v", restart), func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				q.wakes = true
				q.pass(5 * time.Minute)
				q.line()
				q.pass(6 * time.Minute)
				q.stop()
				q.pass(2 * time.Hour)
				q.line()
				q.second()
				q.fail, q.events = list, nil
				q.start()
				for i := range 120 {
					if i == 60 {
						q.line()
					}
					q.wake()
					q.pass(5 * time.Second)
				}
				if got := q.arrived(); !slices.Equal(got, numbers(3)) || len(q.rows) != 0 || q.words()["retrying"] != true {
					t.Errorf("without the list gc got %v, %d rows left, status %v", got, len(q.rows), q.words())
				}
				if n := q.count(list); n < 15 || n > 21 {
					t.Errorf("the chats were asked for %d times in ten minutes", n)
				}
				if restart {
					q.stop()
					q.start()
				}
				q.fail, q.events = "", nil
				q.pass(time.Minute)
				if !q.secondArrived() || q.count(list) != 1 || q.words()["retrying"] != false {
					t.Errorf("a minute after the list was back: %v, status %v", q.events, q.words())
				}
				q.pass(2 * time.Hour)
				if n := q.count(list); n != 1 {
					t.Errorf("the chats were listed %d times", n)
				}
			})
		})
	}
}

// The service starts after a long stop and Microsoft refuses the renewal for
// ten minutes. A chat begins in them.
func TestTheLookWaitsForMicrosoft(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(5 * time.Minute)
		q.line()
		q.pass(6 * time.Minute)
		q.stop()
		q.pass(2 * time.Hour)
		q.line()
		q.fail, q.events = renew, nil
		q.start()
		q.pass(5 * time.Minute)
		// The chat the box knows is read at once, as before.
		if got := q.arrived(); !slices.Equal(got, numbers(2)) || q.count(list) != 0 {
			t.Errorf("before the renewal gc got %v, and the chats were listed %d times", got, q.count(list))
		}
		q.second()
		q.pass(5 * time.Minute)
		q.fail = ""
		q.pass(time.Minute)
		if !q.secondArrived() || q.count(list) != 1 {
			t.Errorf("a minute after the renewal: %v", q.events)
		}
	})
}

// The daily look fails, and a chat began in a gap: the look for it is still
// open. Without a gap a daily look that failed waits for the next day. A
// message that waits in the same inbox does not wait for the list.
func TestADailyLookThatFails(t *testing.T) {
	for _, gap := range []bool{true, false} {
		f := setup(t)
		f.second()
		f.r.s.LastDaily = f.now.Add(-24 * time.Hour)
		if gap {
			f.now = f.now.Add(time.Hour)
		}
		f.fail, f.events = list, nil
		f.notice(1, f.message("42"), "created")
		err := f.r.cycle(t.Context())
		if f.count(list) != 1 {
			t.Fatal("no daily look")
		}
		if err != nil || len(f.sent) != 1 || len(f.rows) != 0 {
			t.Errorf("the list failed: %v, %d messages at gc, %d rows left", err, len(f.sent), len(f.rows))
		}
		f.fail, f.events = "", nil
		for range 3 {
			f.now = f.now.Add(30 * time.Second)
			f.poll()
		}
		if f.secondArrived() != gap || (f.count(list) == 1) != gap {
			t.Errorf("after a gap %v: listed %d times, the new chat's line at gc: %v", gap, f.count(list), f.secondArrived())
		}
	}
}
