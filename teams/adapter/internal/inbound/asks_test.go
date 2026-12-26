package inbound

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// When and how often Microsoft is asked: requests that come again, a clock
// that is set, and a subscription that Microsoft refuses.

// gc is away, a request to confirm lies in the inbox, and a wake comes every
// five seconds. Every cycle fails and meets the request again.
func TestARequestBehindAFailingCycleIsAnsweredOnce(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.wakes = true
		q.pass(5 * time.Minute)
		q.line()
		q.pass(6 * time.Minute)
		q.fail = post
		q.line()
		q.lifecycle(900, "reauthorizationRequired")
		q.tried, q.events = nil, nil
		for range 120 {
			q.wake()
			q.pass(5 * time.Second)
		}
		t.Logf("ten minutes: %d reads of the inbox, %d renewals", q.count("GET /v1/inbox"), len(q.tried))
		if n := len(q.tried); n < 1 || n > 2 || len(q.rows) != 2 || q.count(post) < 100 {
			t.Errorf("%d renewals, %d rows left, %d tries at gc", n, len(q.rows), q.count(post))
		}
		q.fail = ""
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, numbers(2)) || len(q.rows) != 0 {
			t.Errorf("after gc was back it had %v, and %d rows were left", got, len(q.rows))
		}
	})
}

// A request is news when the last good call is ten minutes old or older. It
// is answered in the same read, long before the clock would do it.
func TestARequestLongAfterTheLastCallIsAnsweredAtOnce(t *testing.T) {
	for _, tc := range []struct {
		after time.Duration
		want  int
	}{{10*time.Minute - time.Second, 0}, {10 * time.Minute, 1}, {28 * time.Minute, 1}} {
		f := setup(t)
		f.now, f.events = f.now.Add(tc.after), nil
		f.lifecycle(1, "reauthorizationRequired")
		f.lifecycle(2, "reauthorizationRequired")
		f.poll()
		if f.count(renew) != tc.want || len(f.rows) != 0 {
			t.Errorf("%v after the last call: %d renewals, want %d, and %d rows left", tc.after, f.count(renew), tc.want, len(f.rows))
		}
	}
}

// The service is off when Microsoft asks, and the box's clock can be set back
// meanwhile, so that the last good call looks young. It was made by another
// process, so it has answered nothing.
func TestAStartAnswersTheRequestThatWaits(t *testing.T) {
	for _, tc := range []struct{ off, back time.Duration }{
		{51 * time.Minute, 45 * time.Minute}, {51 * time.Minute, 0}, {8 * time.Minute, 0}, {3 * time.Hour, 175 * time.Minute},
	} {
		t.Run(fmt.Sprintf("off %v, back %v", tc.off, tc.back), func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				var shift atomic.Int64
				q.moved(&shift)
				q.pass(time.Minute)
				q.stop()
				q.pass(tc.off - 8*time.Minute)
				q.lifecycle(900, "reauthorizationRequired")
				q.pass(8 * time.Minute)
				shift.Store(int64(-tc.back))
				q.tried = nil
				q.moved(&shift)
				if len(q.tried) != 1 || len(q.rows) != 0 {
					t.Errorf("the first read sent %d PATCH, want 1, and left %d rows", len(q.tried), len(q.rows))
				}
				for i := range 45 {
					q.pass(time.Minute)
					if !q.hears() {
						t.Fatalf("Microsoft was quiet %d minutes after the start, the status said %v", i+1, q.words())
					}
				}
				if n := len(q.tried); n > 3 {
					t.Errorf("%d renewals in 45 minutes", n)
				}
			})
		})
	}
}

// A request that comes soon after a good call was sent for a reason of its
// own. It is answered when the ten minutes are over, also by a new process.
// One that lay in the inbox when the call was made asks for nothing more.
func TestARequestSoonAfterAGoodCallWaitsTenMinutes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		late, restart bool
		want          int
	}{{"both before the call", false, false, 1}, {"one after it", true, false, 2}, {"one after it, and a restart", true, true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				q.wakes = true
				q.pass(6 * time.Minute)
				q.lifecycle(1, "reauthorizationRequired")
				q.lifecycle(2, "reauthorizationRequired")
				q.pass(5 * time.Minute)
				if len(q.confirmed) != 2 || len(q.rows) != 0 {
					t.Fatalf("%d good calls, %d rows left", len(q.confirmed), len(q.rows))
				}
				if tc.late {
					q.lifecycle(3, "reauthorizationRequired")
				}
				q.pass(5 * time.Minute)
				if len(q.confirmed) != 2 || len(q.rows) != 0 || q.words()["retrying"] != false {
					t.Fatalf("within the ten minutes: %d good calls, %d rows left, status %v", len(q.confirmed), len(q.rows), q.words())
				}
				if tc.restart {
					q.stop()
					q.start()
				}
				q.pass(6 * time.Minute)
				if n := len(q.confirmed) - 1; n != tc.want {
					t.Fatalf("%d good calls after the requests, want %d", n, tc.want)
				}
				if tc.late {
					if wait := q.confirmed[2].at.Sub(q.confirmed[1].at); wait < answers || wait > answers+2*look {
						t.Errorf("the second one came %v after the first", wait)
					}
				}
				q.pass(12 * time.Minute)
				if n := len(q.confirmed) - 1; n != tc.want {
					t.Errorf("%d good calls twelve minutes later, want %d", n, tc.want)
				}
			})
		})
	}
}

// moved runs the service on a box clock that the test can move. Microsoft and
// the key holder keep the true time.
func (q *quiet) moved(shift *atomic.Int64) {
	q.stop()
	q.begin(func() time.Time { return time.Now().Add(time.Duration(shift.Load())) })
}

// apart is the longest time between two confirmations since then.
func (q *quiet) apart(from time.Time) time.Duration {
	last, longest := from, time.Duration(0)
	for _, c := range append(q.confirmed, confirmation{at: time.Now()}) {
		if c.at.After(from) {
			longest = max(longest, c.at.Sub(last))
		}
		last = c.at
	}
	return longest
}

// However the box's clock is set, Microsoft hears from the box in time.
func TestAClockThatIsSet(t *testing.T) {
	for _, by := range []time.Duration{-10 * time.Minute, -20 * time.Minute, -40 * time.Minute, -2 * time.Hour, 40 * time.Minute} {
		for _, age := range []time.Duration{5 * time.Minute, 25 * time.Minute} {
			t.Run(fmt.Sprintf("%v at %v", by, age), func(t *testing.T) {
				inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
					var shift atomic.Int64
					q.moved(&shift)
					q.pass(age - time.Second)
					q.line()
					q.pass(time.Second)
					last := q.confirmed[len(q.confirmed)-1].at
					shift.Store(int64(by))
					q.events = nil
					for i := range 20 {
						q.pass(5 * time.Minute)
						if !q.hears() {
							t.Fatalf("Microsoft was quiet %d minutes after the move, the status said %v", 5*(i+1), q.words())
						}
						q.line()
					}
					if apart := q.apart(last); apart > 30*time.Minute {
						t.Errorf("%v without a confirmation", apart)
					}
					if n := q.count(renew); n > 6 {
						t.Errorf("%d renewals in 100 minutes", n)
					}
					q.pass(6 * time.Minute)
					if got := q.arrived(); !slices.Equal(got, numbers(21)) {
						t.Errorf("gc got %v", got)
					}
				})
			})
		}
	}
}

// The clock is set back while the service is off, for longer than Microsoft's
// patience. Nobody can say how old the last good call is, so the renewal
// comes at once and what was written meanwhile is read.
func TestAClockSetBackWhileTheServiceWasOff(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		var shift atomic.Int64
		q.moved(&shift)
		q.pass(time.Minute)
		q.line()
		q.pass(6 * time.Minute)
		q.stop()
		q.pass(90 * time.Minute)
		q.line()
		shift.Store(int64(-3 * time.Hour))
		q.fail = renew
		q.moved(&shift)
		want := "The box's clock was set back, so the age of Microsoft's last confirmation is not known; messages may not arrive"
		if s := q.words(); s["not_hearing"] != want || s["not_hearing_since"] != nil {
			t.Errorf("before the renewal the status says %v", s)
		}
		q.fail = ""
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, numbers(2)) || q.words()["not_hearing"] != nil {
			t.Errorf("gc got %v, status %v", got, q.words())
		}
	})
}

// The clock is set back while a renewal waits for its next try.
func TestAClockSetBackDoesNotHoldTheNextTry(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		var shift atomic.Int64
		q.moved(&shift)
		q.fail = renew
		q.pass(30 * time.Minute)
		if len(q.tried) < 2 {
			t.Fatal("no failed renewal")
		}
		shift.Store(int64(-40 * time.Minute))
		q.fail = ""
		n := len(q.confirmed)
		q.pass(time.Minute)
		if len(q.confirmed) != n+1 {
			t.Errorf("a minute after Microsoft was back: %d good renewals", len(q.confirmed)-n)
		}
	})
}

// The subscription has ended and Microsoft refuses a new one.
func TestARefusedSubscriptionIsNotAskedForAtEveryWake(t *testing.T) {
	for _, tc := range []struct {
		name, after string
		code        int
		from, to    int
	}{{"503", "", 503, 15, 21}, {"429 that names five minutes", "300", 429, 2, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				q.wakes = true
				q.pass(5 * time.Minute)
				q.line()
				q.pass(6 * time.Minute)
				q.stop()
				q.pass(24 * time.Hour)
				q.line()
				q.fail, q.failCode, q.after = create, tc.code, tc.after
				q.tried, q.events = nil, nil
				q.start()
				for i := range 120 {
					if i == 91 { // between two tries
						n := len(q.tried)
						q.stop()
						q.start()
						if len(q.tried) != n {
							t.Error("a restart asked again before the time")
						}
					}
					q.wake()
					q.pass(5 * time.Second)
				}
				t.Logf("ten minutes: %d POST, %d reads of the addresses, %d of the client states", len(q.tried), q.count("GET /v1/addresses"), q.count("PUT /v1/client-states"))
				if n := len(q.tried); n < tc.from || n > tc.to || q.count("GET /v1/addresses") != n {
					t.Errorf("%d tries, want %d to %d", n, tc.from, tc.to)
				}
				if s := q.words(); s["not_hearing"] != noSubscription || !strings.HasPrefix(s["renewal_failure"].(string), "HTTP ") {
					t.Errorf("the status says %v", s)
				}
				q.fail = ""
				q.pass(5*time.Minute + 30*time.Second)
				if got := q.arrived(); !slices.Equal(got, numbers(2)) || q.words()["not_hearing"] != nil {
					t.Errorf("after Microsoft was back gc had %v, status %v", got, q.words())
				}
			})
		})
	}
}

// Microsoft refuses a PATCH and names an hour. The subscription ends within
// that hour. A new one is a call of its own and is asked for at once, also
// when the ingress is away at that moment.
func TestTheWaitOfARenewalDoesNotHoldANewSubscription(t *testing.T) {
	for _, away := range []string{"", "GET /v1/addresses"} {
		f := setup(t)
		f.grant, f.now = 20*time.Minute, f.now.Add(30*time.Minute)
		f.poll()
		f.now = f.now.Add(6 * time.Minute)
		f.fail, f.failCode, f.after, f.events = renew, 429, "3600", nil
		f.poll()
		f.now = f.now.Add(13 * time.Minute)
		f.poll()
		if f.count(renew) != 1 || f.count(create) != 0 {
			t.Errorf("before the end: %d PATCH, %d POST", f.count(renew), f.count(create))
		}
		f.now = f.now.Add(2 * time.Minute)
		if away != "" {
			f.fail = away
			if f.r.cycle(t.Context()) == nil {
				t.Error("no address, and the cycle went on")
			}
		}
		f.fail = ""
		if err := f.r.cycle(t.Context()); err != nil || f.count(create) != 1 || f.words()["not_hearing"] != nil {
			t.Errorf("after the end, away %q: %v, %d POST, status %v", away, err, f.count(create), f.words())
		}
	}
}
