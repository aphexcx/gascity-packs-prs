package inbound

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

func healthAnswer(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }
}

func signedProcessor(t *testing.T) *retryFixture {
	t.Helper()
	rf := retrySetup(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.Health = healthAnswer(`{"uptime_sec":3600}`) })
	handle(t, rf.fixture, otherEvent("sign"))
	rf.clock.Add(time.Minute)
	return rf
}

func postSteps(rf *retryFixture, steps ...fakegc.PostStep) {
	rf.gc.Configure(func(s *fakegc.Server) { s.Posts = steps })
}

func TestUnansweredPostDeletedAfterFanout(t *testing.T) {
	checkInterruptedPostNotice(t, "message.deleted", fakegc.PostStep{Drop: true}, 1)
}

func TestUnansweredPostDeletedWithoutFanout(t *testing.T) {
	checkInterruptedPostNotice(t, "message.deleted", fakegc.PostStep{Drop: true, HTTPStatus: 500}, 0)
}

func TestUnansweredPostEditedBeforeRecovery(t *testing.T) {
	checkInterruptedPostNotice(t, "message.updated", fakegc.PostStep{Drop: true}, 1)
}

func TestUnansweredPostInterruptedWithoutDeletion(t *testing.T) {
	checkInterruptedPostNotice(t, "", fakegc.PostStep{Drop: true}, 1)
}

func checkInterruptedPostNotice(t *testing.T, laterEvent string, step fakegc.PostStep, wantFanouts int) {
	t.Helper()
	rf := retrySetup(t)
	postSteps(rf, step)
	// Lose the process after the POST, before its end is saved. Recovery
	// reads the same intent whether or not the fake actually took the turn.
	interrupted := false
	rf.p.opts.Save = func(l *ledger.Ledger) error {
		if c := l.Changes[messageName]; c != nil && c.Reason == reasonRetry {
			interrupted = true
			return errors.New("stop before saving the retry")
		}
		return l.Save(rf.opts.LedgerPath)
	}
	if _, err := rf.p.Handle(t.Context(), event("lost", "message.created", message())); err == nil || !interrupted {
		t.Fatalf("interruption = %v", err)
	}
	rf.restart(t)
	c := rf.change(t, messageName)
	if c.Status != "intent" || c.Attempts != 1 || !c.Raised.IsZero() || !c.RaisedEnd.IsZero() {
		t.Fatal("expected a persisted attempt without a reply or notice")
	}
	if laterEvent != "" {
		rf.clock.Add(time.Second)
		m := message()
		m.LastUpdateTime = "2026-10-22T10:01:00Z"
		handle(t, rf.fixture, event("later", laterEvent, m))
	}
	rf.poll(t)
	rf.clock.Add(time.Hour)
	rf.gc.Advance(2 * time.Hour)
	rf.poll(t)
	c = rf.change(t, messageName)
	if laterEvent == "" {
		if c.Status != "committed" || c.Attempts != 2 || !c.MayRepeat {
			t.Fatalf("interrupted attempt did not recover: %+v", c)
		}
		return
	}
	if c.Status != "unresolved" || c.Cause != causeWithdrawn || !c.MayRepeat || c.Attempts != 1 {
		t.Fatalf("bad withdrawal: %+v", c)
	}
	notices := rf.raises.list()
	if len(notices) != 1 || notices[0].ID != messageName || !notices[0].Ended || !strings.Contains(notices[0].Body, "may have landed") {
		t.Fatalf("missing uncertainty warning: %+v", notices)
	}
	if got := rf.gc.Fanouts(messageName); got != wantFanouts {
		t.Fatalf("fan-outs = %d, want %d", got, wantFanouts)
	}
}

func TestUnansweredPostDoesNotDependOnGCProcessAge(t *testing.T) {
	for _, signed := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior_receipt=%t", signed), func(t *testing.T) {
			rf := retrySetup(t)
			if signed {
				handle(t, rf.fixture, otherEvent("sign"))
			}
			var probes atomic.Int32
			rf.gc.Configure(func(s *fakegc.Server) {
				s.Health = func(w http.ResponseWriter, _ *http.Request) {
					probes.Add(1)
					fmt.Fprint(w, `{"uptime_sec":3600}`)
				}
			})
			before := len(rf.gc.Inbound())
			postSteps(rf, fakegc.PostStep{HTTPStatus: 500, Drop: true})
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.poll(t)
			rf.clock.Add(time.Hour)
			rf.poll(t)
			if probes.Load() != 0 || len(rf.gc.Inbound()) != before+2 || rf.change(t, messageName).Reason != "delivered" {
				t.Fatal("lost response must recover without a health probe")
			}
		})
	}
}

func TestUnansweredPostRetriesUncertainAnswers(t *testing.T) {
	for _, status := range []string{"no_route", "failed", "held", "partial", "http_500", "no_answer", "unknown"} {
		t.Run(status, func(t *testing.T) {
			rf := signedProcessor(t)
			again := fakegc.PostStep{}
			switch status {
			case "http_500":
				again.HTTPStatus = 500
			case "no_answer":
				again.Drop, again.HTTPStatus = true, 500
			default:
				rf.script(wire.Delivery{Status: status})
			}
			postSteps(rf, fakegc.PostStep{HTTPStatus: 500, Drop: true}, again)
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.restart(t)
			rf.clock.Add(time.Minute)
			err := rf.p.Poll(t.Context())
			if (err != nil) != (status == "http_500") {
				t.Fatalf("unexpected result: %v", err)
			}
			c := rf.change(t, messageName)
			if c.Status != "intent" || !c.MayRepeat || c.Attempts != 2 {
				t.Fatalf("lost retry state: %+v", c)
			}
			rf.clock.Add(time.Minute)
			rf.poll(t)
			posts := rf.gc.Inbound()
			if rf.change(t, messageName).Reason != "delivered" || len(posts) != 4 {
				t.Fatalf("unexpected posts: %d", len(posts))
			}
			for _, post := range posts[2:] {
				if strings.Count(post.Text, "may be a repeat") != 1 || !strings.Contains(post.Text, message().CreateTime) {
					t.Fatalf("bad warning: %q", post.Text)
				}
			}
		})
	}
}

func replaySnapshot(t *testing.T, attempted, legacy bool) *retryFixture {
	t.Helper()
	rf := signedProcessor(t)
	postSteps(rf, fakegc.PostStep{Drop: true, HTTPStatus: 500})
	rf.gc.Configure(func(s *fakegc.Server) { s.Health = nil })
	handle(t, rf.fixture, event("lost", "message.created", message()))
	legacyStop(t, rf, "POST response unavailable; delivery unknown")
	rf.poll(t)
	rf.clock.Add(time.Hour)
	err := rf.p.update(func(l *ledger.Ledger) {
		c := l.Unresolved[messageName]
		c.Status, c.Created, c.Reason, c.Cause = "intent", rf.clock.Now(), "operator replay", ""
		c.Attempts, c.Posted, c.Fragment, c.ReceiptID = 0, time.Time{}, false, ""
		c.NextAttempt, c.MayRepeat = time.Time{}, false
		if !legacy {
			c.Raised, c.RaisedEnd = time.Time{}, time.Time{}
		}
		if attempted {
			c.Attempts, c.Reason, c.Posted = 1, "", rf.clock.Now()
		}
		l.Changes[c.ID] = c
		delete(l.Unresolved, c.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	rf.restart(t)
	postSteps(rf, fakegc.PostStep{Drop: true, HTTPStatus: 500})
	return rf
}

func checkReplaySnapshot(t *testing.T, attempted, legacy bool) {
	t.Helper()
	rf := replaySnapshot(t, attempted, legacy)
	before := len(rf.gc.Inbound())
	rf.poll(t)
	rf.clock.Add(3 * time.Minute)
	rf.p.RaiseDue(t.Context())
	if c := rf.change(t, messageName); c.Status != "intent" || !c.MayRepeat || !waitingMailed(&c) || !c.RaisedEnd.IsZero() {
		t.Fatalf("replay failed to renew waiting state: %+v", c)
	}
	for range 2 {
		rf.clock.Add(time.Minute)
		rf.poll(t)
	}
	c := rf.change(t, messageName)
	if n := len(rf.gc.Inbound()) - before; n != 2 || c.Reason != "delivered" || len(rf.raises.list()) != 2 {
		t.Fatalf("posts=%d status=%s notices=%d", n, c.Status, len(rf.raises.list()))
	}
}

// The first legacy exception is by design: an older replay kept an end mark.
func TestUnansweredPostLegacyExceptionInterruptedReplay(t *testing.T) {
	checkReplaySnapshot(t, true, true)
}

// The second legacy exception is by design: an older intent saved before
// its first POST can also carry a preceding life's end mark.
func TestUnansweredPostSecondLegacyExceptionSavedIntent(t *testing.T) {
	checkReplaySnapshot(t, false, true)
}

func TestUnansweredPostCurrentReplayMarks(t *testing.T) {
	checkReplaySnapshot(t, true, false)
	checkReplaySnapshot(t, false, false)
}

func TestUnansweredPostExistingLedger(t *testing.T) {
	rf := retrySetup(t)
	at := rf.clock.Now()
	records := []ledger.ChangeState{
		{ID: "marked", Status: "unresolved", Cause: "unknown", RaisedEnd: at},
		{ID: "due", Status: "unresolved", Cause: "unknown"},
		{ID: "before-causes", Status: "unresolved"},
		{ID: "interrupted", Status: "intent", Attempts: 1, Posted: at, RaisedEnd: at},
	}
	if err := rf.p.update(func(l *ledger.Ledger) {
		for i := range records {
			c := &records[i]
			c.Created, c.Space = at, space
			l.Changes[c.ID] = c
			if c.Status == "unresolved" {
				l.Unresolved[c.ID] = c
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	rf.restart(t)
	rf.poll(t)
	rf.clock.Add(time.Hour)
	rf.poll(t)
	notices := rf.raises.list()
	if len(rf.gc.Inbound()) != 0 || len(notices) != 2 || notices[0].ID != "due" || !notices[0].Ended {
		t.Fatalf("posts=%d notices=%v", len(rf.gc.Inbound()), notices)
	}
	if c := rf.change(t, "interrupted"); c.Reason != reasonRetry || !c.MayRepeat || c.Cause != "unknown" || c.Status != "intent" {
		t.Fatal("lost the interrupted retry")
	}
}

func TestDeliveryWakeFailureLog(t *testing.T) {
	for _, cause := range []string{"mail_timeout", "mail_exit", "mail_no_result", "wake_timeout", "wake_exit"} {
		t.Run(cause, func(t *testing.T) {
			var logs bytes.Buffer
			rf := retrySetup(t, func(o *Options) {
				o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			})
			postSteps(rf, fakegc.PostStep{Drop: true})
			handle(t, rf.fixture, event("lost", "message.created", message()))
			rf.raises.setFail(fmt.Errorf("private command output: %w", RaiseFailure(cause)))
			rf.clock.Add(2 * time.Minute)
			logs.Reset()
			rf.p.RaiseDue(t.Context())
			rf.p.RaiseDue(t.Context())
			line := logs.String()
			if strings.Count(line, "\n") != 1 || !strings.Contains(line, "cause="+cause) || strings.Contains(line, "private command output") {
				t.Fatalf("unexpected failure log %q", line)
			}
			notice := rf.raises.list()[0]
			if strings.Contains(line, notice.Body) || strings.Contains(line, notice.DedupKey()) {
				t.Fatal("failure log included the mail body or key")
			}
		})
	}
}

func TestUnansweredPostOrder(t *testing.T) {
	for _, status := range []string{"delivered", "failed", "pending"} {
		t.Run(status, func(t *testing.T) { checkPostOrder(t, status) })
	}
}

func checkPostOrder(t *testing.T, status string) {
	t.Helper()
	rf := signedProcessor(t)
	rf.script(wire.Delivery{Status: status})
	open, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	postSteps(rf, fakegc.PostStep{HTTPStatus: 500, Drop: true}, fakegc.PostStep{After: func(*httptest.ResponseRecorder) { close(open); <-release }})
	done := make(chan error, 3)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	rf.clock.Add(time.Minute)
	go func() { done <- rf.p.Pass(t.Context()) }()
	select {
	case <-open:
	case <-done:
		t.Fatal("second POST never started")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out before re-post")
	}
	queued := event("second", "message.created", secondMessage())
	other := otherEvent("another")
	other.Changes[0].Message.Name = otherSpace + "/messages/another"
	queued.Changes = append(queued.Changes, other.Changes...)
	go func() {
		_, err := rf.p.Handle(t.Context(), queued)
		done <- err
	}()
	// The gate still belongs to the same handler until the re-post returns.
	if got := postedIDs(rf.fixture); !slices.Equal(got[1:], []string{messageName, messageName}) {
		t.Fatalf("while open: %v", got)
	}
	release <- struct{}{}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out")
		}
	}
	want := []string{messageName, messageName}
	if status != "failed" {
		want = append(want, secondMessage().Name)
	}
	want = append(want, other.Changes[0].Message.Name)
	if got := postedIDs(rf.fixture); !slices.Equal(got[1:], want) {
		t.Fatalf("post order: %v, want %v", got, want)
	}
	wantStatus := map[string]string{"delivered": "committed", "failed": "intent", "pending": "pending"}
	if c := rf.change(t, messageName); c.Status != wantStatus[status] {
		t.Fatalf("first ended %s after %s", c.Status, status)
	}
}

func TestUnansweredPostDurableAttempts(t *testing.T) {
	for _, result := range []string{"delivered", "pending_delivered", "pending_failed", "gc_restarted", "no_answer"} {
		t.Run(result, func(t *testing.T) { checkDurableAttempts(t, result) })
	}
}

func checkDurableAttempts(t *testing.T, result string) {
	t.Helper()
	rf := signedProcessor(t)
	type saved struct {
		Status, Reason, Cause, Receipt string
		Attempts                       int
	}
	var rows []saved
	rf.p.opts.Save = func(l *ledger.Ledger) error {
		if c := l.Changes[messageName]; c != nil {
			s := saved{c.Status, c.Reason, c.Cause, c.ReceiptID, c.Attempts}
			if len(rows) == 0 || rows[len(rows)-1] != s {
				rows = append(rows, s)
			}
		}
		return l.Save(rf.opts.LedgerPath)
	}
	first := fakegc.PostStep{HTTPStatus: 500, Drop: true}
	second := fakegc.PostStep{}
	switch result {
	case "no_answer":
		second.Drop, second.HTTPStatus = true, 500
	case "gc_restarted":
		first.HTTPStatus = 0
		first.After = func(*httptest.ResponseRecorder) { rf.gc.Restart(healthAnswer(`{"uptime_sec":1}`)) }
	case "pending_delivered", "pending_failed":
		first.HTTPStatus = 0
		rf.script(wire.Delivery{Status: "pending"})
	}
	postSteps(rf, first, second)
	handle(t, rf.fixture, event("lost", "message.created", message()))
	if len(rows) < 3 || rows[0].Attempts != 0 || rows[1].Attempts != 1 || rows[2].Reason != reasonRetry {
		t.Fatalf("missing durable pre-POST or retry state: %+v", rows)
	}
	rf.clock.Add(time.Minute)
	rf.poll(t)
	c := rf.change(t, messageName)
	if len(rows) < 5 || rows[3].Attempts != 2 || rows[3].Reason != "" || c.Attempts != 2 || !c.MayRepeat {
		t.Fatalf("missing second attempt checkpoint: %+v", rows)
	}
	if status, pending := strings.CutPrefix(result, "pending_"); pending {
		if c.Status != "pending" || c.ReceiptID == "" {
			t.Fatalf("missing pending receipt: %+v", c)
		}
		rf.gc.SetReceipt(c.ReceiptID, wire.ReceiptResponse{State: "concluded", Delivery: wire.Delivery{Status: status}})
		rf.poll(t)
	}
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "committed" || c.Reason != "delivered" {
		t.Fatalf("recovery after %s: %+v", result, c)
	}
}
