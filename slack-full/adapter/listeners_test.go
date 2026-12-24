package main

import (
	"errors"
	"net"
	"net/http"
	"strings"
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

// Both listeners of a new adapter wait for the one it replaces (gp-57rt3). It
// used to quit, and nothing started it again.
func TestBothListenersWaitForTheAdapterTheyReplace(t *testing.T) {
	for _, taken := range []string{"public", "internal"} {
		t.Run(taken, func(t *testing.T) {
			old, other := takenPort(t), takenPort(t)
			held, free := old.Addr().String(), other.Addr().String()
			other.Close()
			cfg := config{publicListen: held, internalListen: free}
			if taken == "internal" {
				cfg = config{publicListen: free, internalListen: held}
			}
			answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			public, internal := &http.Server{Handler: answer}, &http.Server{Handler: answer}
			t.Cleanup(func() { public.Close(); internal.Close() })
			errCh := startListeners(cfg, public, internal)
			time.AfterFunc(300*time.Millisecond, func() { old.Close() })
			client := &http.Client{Timeout: time.Second}
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				select {
				case err := <-errCh:
					t.Fatalf("the start ended while the old adapter was closing: %v", err)
				default:
				}
				if resp, err := client.Get("http://" + held); err == nil {
					resp.Body.Close()
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("nothing serves the port that came free")
				}
			}
		})
	}
}

func TestAWaitForThePortIsLoggedOnce(t *testing.T) {
	old := takenPort(t)
	read, restore := captureLog(t)
	defer restore()
	time.AfterFunc(150*time.Millisecond, func() { old.Close() })
	lis, err := listenWhenFree(old.Addr().String(), 20*time.Millisecond, 10*time.Second)
	if err != nil {
		t.Fatalf("the port came free, but the start failed: %v", err)
	}
	lis.Close()
	if got := read(); strings.Count(got, "is taken") != 1 || strings.Count(got, "came free") != 1 {
		t.Fatalf("log = %q, want one line at the start of the wait and one at its end", got)
	}
}

// The wait ends, and then the start fails as it did before.
func TestAStartGivesUpOnATakenPort(t *testing.T) {
	old := takenPort(t)
	begun := time.Now()
	lis, err := listenWhenFree(old.Addr().String(), 20*time.Millisecond, 200*time.Millisecond)
	if err == nil {
		lis.Close()
		t.Fatal("listens on a taken port")
	}
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "200ms") {
		t.Errorf("error = %v, want the taken port and how long the start waited", err)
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
