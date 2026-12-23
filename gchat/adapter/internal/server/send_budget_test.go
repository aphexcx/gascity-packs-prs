package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"gchat-adapter/internal/wire"
)

// The setting bounds a send command and a sweep's attempt; gc's callback keeps
// the shorter bound, since gc hangs up on it after 30 seconds.
func TestSendBudgetBoundsCommandsAndSweeps(t *testing.T) {
	for _, sweep := range []bool{false, true} {
		t.Run(map[bool]string{false: "command", true: "sweep"}[sweep], func(t *testing.T) {
			f := setup(t)
			budget := "700ms" // a loaded settings file allows no less than 25s
			f.cfg.Settings.SendBudget = &budget
			f.s.SetConfig(*f.cfg)
			f.gc.Bind(conversation("spaces/room"), "session")
			over := make(chan struct{})
			defer close(over)
			f.s.SetClients(f.options.Chat, f.slowGC(t, func() { <-over }, func() {}))
			started := time.Now()
			if sweep {
				p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: "hello", IdempotencyKey: "bounded"}
				if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
					t.Fatal(err)
				}
				if err := f.s.RetryPending(t.Context()); err == nil {
					t.Error("a sweep without gc's answer reports success")
				}
				f.assertPending(t, p.IdempotencyKey, true)
			} else if got := f.try(t, t.Context(), command("bounded")); got.Delivered || got.FailureKind != "unknown" {
				t.Errorf("%+v", got)
			}
			if took := time.Since(started); took > publishBudget/2 {
				t.Fatalf("ended after %s", took)
			}
		})
	}
}

func TestCommandBudgetAddsTheTransferOfAnUpload(t *testing.T) {
	f := setup(t)
	if got := f.s.commandBudget(false); got != 5*time.Minute {
		t.Errorf("default budget = %s", got)
	}
	budget := "2m"
	f.cfg.Settings.SendBudget = &budget
	for limit, transfer := range map[int64]time.Duration{1: time.Second, 2 << 20: 8 * time.Second, 0: 800 * time.Second, 1 << 40: 800 * time.Second} {
		f.cfg.Endpoints.MediaMaxBytes = limit
		f.s.SetConfig(*f.cfg)
		if text, upload := f.s.commandBudget(false), f.s.commandBudget(true); text != 2*time.Minute || upload != text+transfer {
			t.Errorf("maximum %d: text=%s upload=%s, want 2m and %s more", limit, text, upload, transfer)
		}
	}
}

// Nothing comes in while the app replaces its clients, and that waits for the
// sends in flight. A send that waits for a slow gc must not hold it for minutes.
func TestDrainEndsAWaitForASlowGC(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	f.s.drainPatience = 300 * time.Millisecond
	arrived, goOn, posted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() { close(arrived); <-goOn }, func() { close(posted) }))
	sent := make(chan CommandResult, 1)
	go func() { sent <- f.try(t, t.Context(), command("drained")) }()
	<-arrived
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := f.s.Drain(ctx); err != nil {
		t.Fatalf("drain: %v after %s", err, time.Since(started))
	}
	if took := time.Since(started); took < f.s.drainPatience {
		t.Errorf("a send had only %s to finish", took)
	}
	if got := <-sent; got.Delivered || got.FailureKind != "unknown" {
		t.Fatalf("drained send: %+v", got)
	}
	// gc goes on with that send, and the next send waits for gc as before.
	close(goOn)
	<-posted
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() { time.Sleep(2 * f.s.drainPatience) }, func() {}))
	if got := f.try(t, t.Context(), command("after")); !got.Delivered || !got.Recorded || f.count() != 2 {
		t.Fatalf("send after the drain: %+v, messages=%d", got, f.count())
	}
	// A short drain leaves a waiting send alone.
	arrived, goOn = make(chan struct{}), make(chan struct{})
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() { close(arrived); <-goOn }, func() {}))
	go func() { sent <- f.try(t, t.Context(), command("undisturbed")) }()
	<-arrived
	drained := make(chan error, 1)
	f.s.drainPatience = time.Minute
	go func() { drained <- f.s.Drain(ctx) }()
	time.Sleep(50 * time.Millisecond)
	close(goOn)
	if got := <-sent; !got.Delivered || !got.Recorded {
		t.Errorf("send during a short drain: %+v", got)
	}
	if err := <-drained; err != nil {
		t.Error(err)
	}
}

// The first try's end is unknown, so gc may have posted. A later try that
// fails for a reason of its own does not turn that into "not delivered".
func TestALaterFailureKeepsAnUnknownOutcome(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	goOn := make(chan struct{})
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() { hangUp(); <-goOn }, func() {}))
	defer close(goOn)
	if got := f.try(t, ctx, command("open")); got.FailureKind != "unknown" {
		t.Fatalf("first try: %+v", got)
	}
	for _, step := range []struct {
		name string
		fail func()
	}{
		{"gc refuses", func() {
			f.s.SetClients(f.options.Chat, f.answeringGC(t, http.StatusUnprocessableEntity))
		}},
		{"gc is busy", func() {
			f.s.SetClients(f.options.Chat, f.answeringGC(t, http.StatusServiceUnavailable))
		}},
		{"the adapter is not ready", func() { f.s.SetHealth(Health{State: "initializing"}) }},
	} {
		step.fail()
		got := f.try(t, t.Context(), command("open"))
		if got.Delivered || got.FailureKind != "unknown" || got.Reason == "" {
			t.Errorf("%s: %+v", step.name, got)
		}
		f.restart(t) // the next step relies on what was saved
		if v := f.l.Sends["open"]; v.RecordPending || v.Receipt == nil || !v.Open {
			t.Errorf("%s: saved %+v", step.name, v)
		}
	}
	f.s.SetClients(f.options.Chat, f.options.GC)
	if got := f.try(t, t.Context(), command("open")); !got.Delivered || !got.Recorded || got.FailureKind != "" || f.count() != 1 {
		t.Fatalf("last try: %+v, messages=%d", got, f.count())
	}
}
