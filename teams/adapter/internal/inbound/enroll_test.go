package inbound

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// The order of steps on a box: the two gateway keys, a start of the service,
// then the enrolment. Nothing starts the service again. Microsoft is slow to
// take the subscription here, and the status must not wait for it.
func TestEnrolmentNeedsNoRestart(t *testing.T) {
	f := setup(t)
	for _, path := range []string{f.cfg.Credential, f.r.path} {
		must(t, os.Remove(path))
	}
	f.restart()
	f.hold, f.release = create, make(chan struct{})
	release := sync.OnceFunc(func() { close(f.release) })
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.r.Run(ctx) }()
	t.Cleanup(func() { release(); stop(); <-done })

	wait := func(what string, met func(Status) bool) {
		t.Helper()
		start := time.Now()
		for !met(f.r.Status()) {
			if time.Since(start) > 10*time.Second {
				t.Fatalf("%s: not after 10 seconds, status %+v", what, f.r.Status())
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Logf("%s after %v", what, time.Since(start).Round(100*time.Millisecond))
	}
	time.Sleep(300 * time.Millisecond) // the reader has looked and found nothing
	if s := f.r.Status(); !s.Enabled || s.Enrolled {
		t.Fatalf("before the enrolment: %+v", s)
	}
	must(t, Enroll(t.Context(), f.cfg, "one-time", "box"))
	wait("enrolled", func(s Status) bool { return s.Enrolled })
	if s := f.r.Status(); !s.Expires.IsZero() {
		t.Fatalf("the subscription was not held back: %+v", s)
	}
	release()
	wait("subscribed", func(s Status) bool { return !s.Expires.IsZero() })
	stop()
	<-done
	if !strings.Contains(f.log.String(), "waits for gc teams enroll") {
		t.Error("the log does not say what the reader waits for")
	}
}

// A box that is enrolled already never says that it waits for an enrolment,
// and one that loses its credential file says so.
func TestEnrolledBoxStarts(t *testing.T) {
	f := setup(t)
	f.log.Reset()
	f.restart()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.r.Run(ctx) }()
	for start := time.Now(); !f.r.Status().Enrolled && time.Since(start) < 10*time.Second; {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-done
	if !f.r.Status().Enrolled || strings.Contains(f.log.String(), "gc teams enroll") {
		t.Fatalf("status %+v, log %s", f.r.Status(), f.log.String())
	}
	must(t, os.Remove(f.cfg.Credential))
	if f.r.cycle(t.Context()) == nil || f.r.Status().Enrolled {
		t.Fatal("still enrolled without a credential")
	}
}
