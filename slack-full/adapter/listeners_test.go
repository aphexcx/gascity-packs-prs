package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// takenPort is a listener of its own, as the adapter that is being replaced
// still holds one.
func takenPort(t *testing.T) net.Listener {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lis.Close() })
	return lis
}

// startBesideAnother starts the adapter's own main while port is taken.
func startBesideAnother(t *testing.T, port net.Listener, extraEnv ...string) (p *registrationProcess, posts *atomic.Int32) {
	t.Helper()
	posts = new(atomic.Int32)
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/extmsg/inbound") {
			posts.Add(1)
			w.Write([]byte(`{"delivery":{"receipt_id":"r1","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}}`))
		}
	}))
	t.Cleanup(gc.Close)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"ok":true}`)) }))
	t.Cleanup(slack.Close)
	env := append([]string{"LISTEN_PUBLIC=" + port.Addr().String(), "SLACK_TEST_API_BASE=" + slack.URL}, extraEnv...)
	return startRegistrationProcess(t, gc.URL, env...), posts
}

// A new adapter that starts while the old one still holds the port waits for it
// (gp-57rt3). It answers gc's health check meanwhile, because gc gives a service
// five seconds, and reads no state before the old one is gone: a line the old
// one held last is taken over, not overwritten.
func TestAStartWaitsForTheAdapterItReplaces(t *testing.T) {
	old := takenPort(t)
	p, posts := startBesideAnother(t, old)
	p.waitHealth(t, "starting", 5*time.Second)

	now := time.Now()
	line := testPending("D1", slackTSFromTime(now), "a line the old adapter held last")
	state := inboundRecoveryState{Notices: map[string]inboundHoldNotice{}, Entries: map[string]inboundRecoveryEntry{
		recoveryKey(line.inbound): {Inbound: line.inbound, Rendered: true, HeldAt: now, NextAttemptAt: now},
	}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(p.log), ".gc", "slack", "inbound-holds")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	old.Close()

	p.waitHealth(t, "ok", 15*time.Second)
	for deadline := time.Now().Add(10 * time.Second); posts.Load() == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the line the old adapter held last was never posted")
		}
	}
	if resp, err := (&http.Client{Timeout: time.Second}).Get(p.public + "/"); err == nil {
		resp.Body.Close()
	}
	log := readFileString(t, p.log)
	if strings.Count(log, "is taken") != 1 || strings.Count(log, "came free") != 1 {
		t.Errorf("log = %q, want one line at the start of the wait and one at its end", log)
	}
}

// When the wait ends without the port, the start fails as it did before: with
// an exit status that says so.
func TestAStartThatNeverGetsItsPortFails(t *testing.T) {
	p, _ := startBesideAnother(t, takenPort(t), "SLACK_TEST_PORT_WAIT=300ms")
	select {
	case err := <-p.done:
		p.done <- err // for the cleanup
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Errorf("exit = %v, want status 1", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the start still waits")
	}
	if log := readFileString(t, p.log); !strings.Contains(log, "still taken after 300ms") {
		t.Errorf("log = %q, want how long the start waited", log)
	}
}

func TestAStartGivesUpOnATakenPort(t *testing.T) {
	old := takenPort(t)
	begun := time.Now()
	lis, err := listenWhenFree(old.Addr().String(), 20*time.Millisecond, 200*time.Millisecond)
	if err == nil {
		lis.Close()
		t.Fatal("listens on a taken port")
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("error = %v, want the taken port", err)
	}
	if took := time.Since(begun); took < 150*time.Millisecond {
		t.Errorf("gave up after %s, want 200ms", took)
	}
}

// Any other error ends the start at once.
func TestAStartDoesNotWaitForABadAddress(t *testing.T) {
	begun := time.Now()
	if lis, err := listenWhenFree("256.0.0.1:1", time.Minute, time.Hour); err == nil {
		lis.Close()
		t.Fatal("listens on a bad address")
	}
	if took := time.Since(begun); took > 30*time.Second {
		t.Errorf("a bad address was tried for %s", took)
	}
}
