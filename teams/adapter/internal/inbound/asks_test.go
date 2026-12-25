package inbound

import (
	"slices"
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
