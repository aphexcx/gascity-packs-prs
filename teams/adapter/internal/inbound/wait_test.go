package inbound

import (
	"testing"
	"time"

	"teams-adapter/internal/config"
)

// Go's monotonic reading stands still while a machine sleeps, so a time that
// carries it would make a box that slept for hours look freshly confirmed.
func TestTimesOfARenewalAreWallTimes(t *testing.T) {
	r := New(config.Config{}, nil, nil)
	if now := time.Now(); now == now.Round(0) {
		t.Skip("this clock has no monotonic reading")
	}
	if at := r.wall(); at != at.Round(0) {
		t.Errorf("a monotonic reading in %v", at)
	}
}

// Microsoft names a day, or the box's clock was wrong when the wait began.
func TestTheWaitAfterAFailureHasAnEnd(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(40 * time.Minute)
	f.fail, f.failCode, f.after = renew, 429, "86400"
	f.poll()
	f.fail = ""
	for _, step := range []struct {
		wait time.Duration
		want int
	}{{59 * time.Minute, 0}, {time.Minute, 1}} {
		f.now = f.now.Add(step.wait)
		f.events = nil
		f.poll()
		if f.count(renew) != step.want {
			t.Errorf("%v more: %d tries, want %d", step.wait, f.count(renew), step.want)
		}
	}
	f.r.s.Owed, f.r.s.Retry = true, f.now.Add(48*time.Hour)
	f.events = nil
	f.poll()
	if f.count(renew) != 1 || !f.r.s.Retry.IsZero() {
		t.Error("a wait of two days held the renewal")
	}
}
