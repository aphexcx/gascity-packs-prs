package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/wire"
)

// "Not delivered" is a promise that nothing was posted, so it needs proof. The
// tests here each take one piece of that proof away.

// creating puts create in the place of each message create at Google.
func (f *fixture) creating(t *testing.T, create func(*http.Request) (*http.Response, error)) *chat.Client {
	t.Helper()
	c, err := chat.New(t.Context(), &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
			return create(r)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// postThen lets Google take the message and its whole answer arrive, then runs
// after.
func postThen(after func()) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(answer))
		after()
		return resp, err
	}
}

func (f *fixture) wantUnknown(t *testing.T, what string, got CommandResult) {
	t.Helper()
	if got.Delivered || got.FailureKind != "unknown" || got.Reason == "" {
		t.Errorf("%s: %+v, messages=%d", what, got, f.count())
	}
}

// Google took the message, but the adapter could not save that.
func TestAPostThatWasNotSavedIsUnknown(t *testing.T) {
	for _, cause := range []string{"the state file cannot be written", "the caller's time ends"} {
		t.Run(cause, func(t *testing.T) {
			f := setup(t)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			dir, after := filepath.Dir(f.options.LedgerPath), hangUp
			if cause == "the state file cannot be written" {
				after = func() { _ = os.Chmod(dir, 0o500) }
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}
			f.s.SetClients(f.creating(t, postThen(after)), f.options.GC)
			f.wantUnknown(t, "first try", f.try(t, ctx, command("unsaved")))
			if f.count() != 1 {
				t.Fatal("Google did not take the message")
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			f.s.SetClients(f.options.Chat, f.options.GC)
			if got := f.try(t, t.Context(), command("unsaved")); !got.Delivered || f.count() != 1 {
				t.Fatalf("second try: %+v, messages=%d", got, f.count())
			}
		})
	}
}

// The adapter died after Google took the message. Neither a retry that fails
// nor a sweep that gives up learns that.
func TestAnInterruptedSendStaysUnknown(t *testing.T) {
	for _, sweep := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "sweep first"}[sweep], func(t *testing.T) {
			f := setup(t)
			p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: "**hello**", IdempotencyKey: "crash"}
			if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.options.Chat.CreateMessage(t.Context(), "spaces/room", "*hello*", "", "crash-1", true); err != nil {
				t.Fatal(err)
			}
			f.restart(t)
			if sweep {
				f.s.SetClients(f.options.Chat, f.answeringGC(t, http.StatusUnprocessableEntity))
				if err := f.s.RetryPending(t.Context()); err == nil {
					t.Error("a refused sweep reports success")
				}
				if v := f.l.Sends["crash"]; v.RecordPending || v.Receipt == nil {
					t.Errorf("after the sweep: %+v", v)
				}
				f.restart(t)
			}
			f.s.SetHealth(Health{State: "initializing"})
			f.wantUnknown(t, "retry", f.try(t, t.Context(), command("crash")))
			f.s.SetHealth(Health{State: "ready"})
			f.s.SetClients(f.options.Chat, f.options.GC)
			f.gc.Bind(p.Conversation, p.SessionID)
			if got := f.try(t, t.Context(), command("crash")); !got.Delivered || !got.Recorded || f.count() != 1 {
				t.Fatalf("last try: %+v, messages=%d", got, f.count())
			}
		})
	}
}

// The first text may be in the room. To send a corrected one with a new key at
// once, as the refusal of another text otherwise advises, could say it twice.
func TestAnotherTextUnderAnOpenKeyIsUnknown(t *testing.T) {
	f := setup(t)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	f.s.SetClients(f.creating(t, func(r *http.Request) (*http.Response, error) {
		if _, err := postThen(hangUp)(r); err != nil {
			return nil, err
		}
		return nil, io.ErrUnexpectedEOF
	}), f.options.GC)
	f.wantUnknown(t, "first try", f.try(t, ctx, command("text")))
	f.s.SetClients(f.options.Chat, f.options.GC)
	corrected := command("text")
	corrected["text"] = "hello, corrected"
	got := f.try(t, t.Context(), corrected)
	f.wantUnknown(t, "other text", got)
	if !strings.Contains(got.Reason, "may be in the room") {
		t.Errorf("reason: %q", got.Reason)
	}
	if got := f.try(t, t.Context(), command("text")); !got.Delivered || f.count() != 1 {
		t.Fatalf("first text again: %+v, messages=%d", got, f.count())
	}
	// Once nothing is open, another text is refused as before.
	refused := command("refused")
	f.s.SetClients(f.creating(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: http.NoBody, Request: r}, nil
	}), f.options.GC)
	if got := f.try(t, t.Context(), refused); got.FailureKind != "permanent" {
		t.Fatalf("refused send: %+v", got)
	}
	refused["text"] = "another"
	if got := f.try(t, t.Context(), refused); got.FailureKind != "permanent" || !strings.Contains(got.Reason, "another text") {
		t.Errorf("another text: %+v", got)
	}
}

// Another part of the adapter holds the ledger past the second an outcome may
// wait. The send stays pending, so the sweep will still post it.
func TestAnOutcomeThatWasNotSavedIsUnknown(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	goOn := make(chan struct{})
	defer close(goOn)
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() {
		f.mu.Lock()
		time.AfterFunc(1300*time.Millisecond, f.mu.Unlock)
		hangUp()
		<-goOn
	}, func() {}))
	f.wantUnknown(t, "busy ledger", f.try(t, ctx, command("busy")))
}

// A send that never started is not in doubt.
func TestASendThatNeverStartedIsNotDelivered(t *testing.T) {
	f := setup(t)
	f.s.SetHealth(Health{State: "initializing"})
	if got := f.try(t, t.Context(), command("early")); got.Delivered || got.FailureKind != "transient" || got.Reason == "" {
		t.Errorf("adapter not ready: %+v", got)
	}
}

// A session that took over from another repeats its last send with the same
// key. The adapter refuses that, and says what it knows of the first one.
func TestASuccessorSessionLearnsThatTheMessageMayBeThere(t *testing.T) {
	refuse := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: http.NoBody, Request: r}, nil
	}
	lose := func(hangUp func()) func(*http.Request) (*http.Response, error) {
		return func(r *http.Request) (*http.Response, error) {
			if _, err := postThen(hangUp)(r); err != nil {
				return nil, err
			}
			return nil, io.ErrUnexpectedEOF
		}
	}
	for first, want := range map[string]string{"delivered": "unknown", "lost": "unknown", "refused": "permanent"} {
		t.Run(first, func(t *testing.T) {
			f := setup(t)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			switch first {
			case "lost":
				f.s.SetClients(f.creating(t, lose(hangUp)), f.options.GC)
			case "refused":
				f.s.SetClients(f.creating(t, refuse), f.options.GC)
			}
			f.try(t, ctx, command("handed-over"))
			f.s.SetClients(f.options.Chat, f.options.GC)
			before := f.count()
			successor := command("handed-over")
			successor["session_id"] = "successor"
			got := f.try(t, t.Context(), successor)
			if got.Delivered || got.FailureKind != want || f.count() != before || strings.Contains(got.Reason, "may be in the room") != (want == "unknown") {
				t.Errorf("%+v, messages=%d", got, f.count())
			}
			// Nothing of the first session's message goes to another room.
			successor["conversation_id"] = "spaces/group"
			if got := f.try(t, t.Context(), successor); got.Delivered || got.FailureKind != "permanent" {
				t.Errorf("another room: %+v", got)
			}
		})
	}
}

// The sweep repairs sends nobody works on. It must not stand behind a caller
// whose own command may take minutes.
func TestSweepPassesOverASendStillAtWork(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	arrived, goOn := make(chan struct{}), make(chan struct{})
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() { close(arrived); <-goOn }, func() {}))
	sent := make(chan CommandResult, 1)
	go func() { sent <- f.try(t, t.Context(), command("a-slow-one")) }()
	<-arrived
	f.s.SetClients(f.options.Chat, f.options.GC)
	p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: "hello", IdempotencyKey: "b-interrupted"}
	if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() { swept <- f.s.RetryPending(t.Context()) }()
	select {
	case err := <-swept:
		if err != nil || f.count() != 1 {
			t.Errorf("sweep: %v, messages=%d", err, f.count())
		}
	case <-time.After(20 * time.Second):
		t.Error("the sweep waits for a caller's send")
	}
	close(goOn)
	if got := <-sent; !got.Delivered || !got.Recorded || f.count() != 2 {
		t.Fatalf("slow send: %+v, messages=%d", got, f.count())
	}
}

// A text send that waits for Google, a caller's or the sweep's, holds a drain
// no longer than one that waits for gc.
func TestDrainEndsAWaitForGoogle(t *testing.T) {
	for _, sweep := range []bool{false, true} {
		t.Run(map[bool]string{false: "command", true: "sweep"}[sweep], func(t *testing.T) {
			f := setup(t)
			f.s.drainPatience = 300 * time.Millisecond
			arrived := make(chan struct{})
			f.s.SetClients(f.creating(t, func(r *http.Request) (*http.Response, error) {
				close(arrived)
				<-r.Context().Done()
				return nil, r.Context().Err()
			}), f.options.GC)
			sent := make(chan CommandResult, 1)
			if sweep {
				p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: "**hello**", IdempotencyKey: "google"}
				if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
					t.Fatal(err)
				}
			}
			go func() {
				if sweep {
					_ = f.s.RetryPending(t.Context())
					sent <- CommandResult{}
					return
				}
				sent <- f.try(t, t.Context(), command("google"))
			}()
			<-arrived
			started := time.Now()
			if err := f.s.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(started); took > 10*time.Second {
				t.Errorf("the drain took %s", took)
			}
			if got := <-sent; !sweep {
				f.wantUnknown(t, "drained send", got)
			} else {
				f.assertPending(t, "google", true)
			}
		})
	}
}
