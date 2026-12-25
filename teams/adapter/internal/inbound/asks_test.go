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
