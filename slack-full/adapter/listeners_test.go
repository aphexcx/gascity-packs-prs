package main

import (
	"encoding/json"
	"errors"
	"io"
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

// An adapter that shuts down gives its port back first and writes the lines it
// could not deliver to the spool last. A new one that read the spool in between
// found it empty, and the line lay there until the start after that, without a
// mail (gp-57rt3). Both adapters here are real processes on one city.
func TestAStartWaitsUntilTheOldAdapterIsGone(t *testing.T) {
	var takes atomic.Bool
	var landed atomic.Int32
	posted, release := make(chan struct{}, 1), make(chan struct{})
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/extmsg/inbound") {
			return
		}
		io.Copy(io.Discard, r.Body)
		if takes.Load() {
			landed.Add(1)
			w.Write([]byte(`{"delivery":{"receipt_id":"r1","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}}`))
			return
		}
		select {
		case posted <- struct{}{}:
		default:
		}
		select { // the old adapter's drain waits for this answer
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, "gc is busy", http.StatusServiceUnavailable)
	}))
	defer gc.Close()
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"ok":true}`)) }))
	defer slack.Close()

	city := t.TempDir()
	spool := filepath.Join(city, ".gc", "slack", "inbound_spool.jsonl")
	row, err := json.Marshal(spooledInbound{Channel: "D1", Inbound: testPending("D1", slackTSFromTime(time.Now()), "a line the old adapter held last").inbound})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(spool), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spool, append(row, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"GC_CITY_PATH=" + city, "LISTEN_PUBLIC=" + registrationUnusedAddress(t), "SLACK_TEST_API_BASE=" + slack.URL, "SLACK_COALESCE_WINDOW=100ms"}
	old := startRegistrationProcess(t, gc.URL, env...)
	old.waitHealth(t, "ok", 15*time.Second)
	select {
	case <-posted:
	case <-time.After(20 * time.Second):
		t.Fatal("the old adapter never posted the line")
	}
	next := startRegistrationProcess(t, gc.URL, env...)
	next.waitHealth(t, "starting", 15*time.Second)
	old.cmd.Process.Signal(syscall.SIGTERM)
	waitFor(t, "the old adapter's port", func() bool { return strings.Contains(readFileString(t, next.log), "came free") })

	// The old one still drains. The new one answers gc and goes no further.
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if log := readFileString(t, next.log); strings.Contains(log, "registered with gc") {
			t.Fatalf("the new adapter started while the old one still drained; its log:\n%s", log)
		}
	}
	next.waitHealth(t, "starting", 5*time.Second)
	close(release)
	select {
	case err := <-old.done:
		old.done <- err // for the cleanup
	case <-time.After(60 * time.Second):
		t.Fatal("the old adapter still drains")
	}
	if left := readFileString(t, spool); !strings.Contains(left, "a line the old adapter held last") {
		t.Fatalf("spool = %q, want the line the old adapter could not deliver", left)
	}
	takes.Store(true)
	next.waitHealth(t, "ok", 20*time.Second)
	for deadline := time.Now().Add(20 * time.Second); landed.Load() == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the line the old adapter spooled last was never posted")
		}
	}
}

// When the wait ends without the port, or while another adapter still holds the
// city's spool, the start fails as it did before: with an exit status that says
// so.
func TestAStartThatNeverTakesOverFails(t *testing.T) {
	for _, held := range []string{"port", "spool"} {
		t.Run(held, func(t *testing.T) {
			port, city := takenPort(t), t.TempDir()
			if held == "spool" {
				port.Close()
				spool := filepath.Join(city, ".gc", "slack", "inbound_spool.jsonl")
				if err := os.MkdirAll(filepath.Dir(spool), 0o700); err != nil {
					t.Fatal(err)
				}
				lock, err := os.OpenFile(spool+".lock", os.O_CREATE|os.O_RDWR, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			p, posts := startBesideAnother(t, port, "SLACK_TEST_HANDOVER_WAIT=300ms", "GC_CITY_PATH="+city)
			select {
			case err := <-p.done:
				p.done <- err // for the cleanup
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Errorf("exit = %v, want status 1", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("the start did not end; its log:\n%s", readFileString(t, p.log))
			}
			if log := readFileString(t, p.log); !strings.Contains(log, "still taken after 300ms") {
				t.Errorf("log = %q, want how long the start waited", log)
			}
			if posts.Load() != 0 {
				t.Errorf("%d posts by an adapter that never started", posts.Load())
			}
		})
	}
}

// A spool that is off needs no lock, and a folder that takes no lock file does
// not keep the adapter down.
func TestAStartGoesOnWithoutALock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, spool := range map[string]string{"the spool is off": "", "no folder for the lock": filepath.Join(file, "inbound_spool.jsonl")} {
		if lock, err := lockSpool(spool, time.Millisecond, time.Second); lock != nil || err != nil {
			t.Errorf("%s: lock = %v, error = %v, want neither", name, lock, err)
		}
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
