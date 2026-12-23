package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/wire"
)

// slowGC stands before the fake gc. It runs before once a send has arrived and
// after once gc has posted and recorded it, so a test decides where a slow
// store spends its time. Like the real gc, it finishes a keyed send whose
// caller has hung up.
func (f *fixture) slowGC(t *testing.T, before, after func()) *gcclient.Client {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		before()
		req, err := http.NewRequestWithContext(context.WithoutCancel(r.Context()), r.Method, f.gc.URL()+r.URL.Path, bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		answer, _ := io.ReadAll(resp.Body)
		after()
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(h.Close)
	return gcclient.New(h.URL, "examplecity")
}

// try runs one send command; its caller hangs up when ctx ends.
func (f *fixture) try(t *testing.T, ctx context.Context, cmd map[string]any) CommandResult {
	t.Helper()
	raw, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/commands/publish", bytes.NewReader(raw)).WithContext(ctx))
	return decode[CommandResult](t, w.Body.Bytes())
}

// Forty seconds is past each limit a send once met: 25 seconds for the request
// and 35 for the call to gc. It runs in real time, through the adapter's own
// listener, so a limit added on that road shows here too.
func TestSendOutlivesASlowGC(t *testing.T) {
	t.Parallel()
	const slow = 40 * time.Second
	wait, pass := func() { time.Sleep(slow) }, func() {}
	for name, at := range map[string][2]func(){"before the post": {wait, pass}, "after the post": {pass, wait}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.gc.Bind(conversation("spaces/room"), "session")
			f.s.SetClients(f.options.Chat, f.slowGC(t, at[0], at[1]))
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = f.s.Serve(t.Context(), ln) }()
			f.url = "http://" + ln.Addr().String()
			started := time.Now()
			_, raw, _ := f.call(t, "/commands/publish", command("slow"))
			got := decode[CommandResult](t, raw)
			if !got.Delivered || !got.Recorded || got.FailureKind != "" || got.Reason != "" || f.count() != 1 {
				t.Fatalf("after %s: %+v, messages=%d", time.Since(started), got, f.count())
			}
			if time.Since(started) < slow {
				t.Fatal("gc was not slow")
			}
		})
	}
}

// Only an answer from gc, or a call that never reached it, tells that a send
// did not go out. Without one gc may still post it.
func TestSendOutcomeSaysOnlyWhatIsKnown(t *testing.T) {
	status := func(code int) func(http.ResponseWriter, func()) {
		return func(w http.ResponseWriter, _ func()) { w.WriteHeader(code) }
	}
	for _, row := range []struct {
		name, kind string
		gc         func(w http.ResponseWriter, hangUp func())
	}{
		{"no answer in time", "unknown", func(_ http.ResponseWriter, hangUp func()) { hangUp() }},
		{"connection lost", "unknown", func(w http.ResponseWriter, _ func()) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}},
		{"answer cut short", "unknown", func(w http.ResponseWriter, _ func()) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"Receipt":`)
		}},
		{"gc does not know", "unknown", func(w http.ResponseWriter, _ func()) {
			_, _ = io.WriteString(w, `{"Receipt":{"Delivered":null,"FailureKind":"unknown"}}`)
		}},
		{"gc refused", "permanent", status(http.StatusUnprocessableEntity)},
		{"gc busy", "transient", status(http.StatusServiceUnavailable)},
		{"gc not reached", "transient", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setup(t)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				row.gc(w, func() { hangUp(); <-r.Context().Done() })
			}))
			defer h.Close()
			if row.gc == nil {
				h.Close()
			}
			f.s.SetClients(f.options.Chat, gcclient.New(h.URL, "examplecity"))
			got := f.try(t, ctx, command("outcome"))
			if got.Delivered || got.Recorded || got.FailureKind != row.kind || got.Reason == "" {
				t.Fatalf("%+v, want failure_kind %q and a reason", got, row.kind)
			}
			if row.kind == "unknown" && strings.Contains(got.Reason, "did not deliver") {
				t.Fatalf("an unknown outcome is told as a failure: %q", got.Reason)
			}
			// The caller owns the next try: no sweep sends it, and that try works.
			f.restart(t)
			if v := f.l.Sends["outcome"]; v.RecordPending || v.Receipt == nil || v.Receipt.FailureKind != row.kind {
				t.Fatalf("saved outcome: %+v", v)
			}
			f.gc.Bind(conversation("spaces/room"), "session")
			if err := f.s.RetryPending(t.Context()); err != nil || f.count() != 0 {
				t.Fatalf("swept a returned outcome: %v, messages=%d", err, f.count())
			}
			if got := f.try(t, t.Context(), command("outcome")); !got.Delivered || !got.Recorded || f.count() != 1 {
				t.Fatalf("second try: %+v, messages=%d", got, f.count())
			}
		})
	}
}

// gc posts although its caller gave up. A second try with the key must give
// that message back, whether it comes before or after gc's own post.
func TestSecondTryWithTheKeyPostsNothingNew(t *testing.T) {
	for _, order := range []string{"after gc posted", "before gc posted"} {
		t.Run(order, func(t *testing.T) {
			f := setup(t)
			f.gc.Bind(conversation("spaces/room"), "session")
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			goOn, posted := make(chan struct{}), make(chan struct{})
			f.s.SetClients(f.options.Chat, f.slowGC(t, func() { hangUp(); <-goOn }, func() { close(posted) }))
			if first := f.try(t, ctx, command("again")); first.Delivered || first.FailureKind != "unknown" {
				t.Errorf("first try: %+v", first)
			}
			f.s.SetClients(f.options.Chat, f.options.GC)
			if order == "after gc posted" {
				close(goOn)
				<-posted
			}
			second := f.try(t, t.Context(), command("again"))
			if order == "before gc posted" {
				close(goOn)
				<-posted
			}
			if !second.Delivered || !second.Recorded || f.count() != 1 {
				t.Fatalf("second try: %+v, messages=%d", second, f.count())
			}
			f.restart(t)
			third := f.try(t, t.Context(), command("again"))
			if !third.Delivered || !third.Recorded || third.MessageID != second.MessageID || f.count() != 1 {
				t.Fatalf("third try: %+v after %+v, messages=%d", third, second, f.count())
			}
		})
	}
}

// Google took the message, then the record failed: gc says so, or its answer is
// lost after the callback. Both are a delivered message without a record.
func TestPostedButUnrecordedIsDelivered(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "gc says so", true: "answer lost"}[lost], func(t *testing.T) {
			f := setup(t)
			f.gc.Bind(conversation("spaces/room"), "session")
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			if lost {
				f.s.SetClients(f.options.Chat, f.slowGC(t, func() {}, func() { hangUp(); <-t.Context().Done() }))
			} else {
				f.gc.FailTranscript = true
			}
			got := f.try(t, ctx, command("unrecorded"))
			if !got.Delivered || got.Recorded || got.MessageID == "" || got.FailureKind != "" || got.Reason == "" || f.count() != 1 {
				t.Fatalf("%+v, messages=%d", got, f.count())
			}
		})
	}
}

// A send without a binding goes straight to Google. A create that Google did
// not answer, or answered with a server error, may have posted; one that never
// left this machine did not.
func TestUnansweredCreateIsUnknown(t *testing.T) {
	answer := func(status int) func(*http.Request, func()) (*http.Response, error) {
		return func(r *http.Request, _ func()) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"60"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		}
	}
	for _, row := range []struct {
		name, kind string
		posted     int
		create     func(r *http.Request, hangUp func()) (*http.Response, error)
	}{
		{"answer lost after the post", "unknown", 1, func(r *http.Request, hangUp func()) (*http.Response, error) {
			resp, err := http.DefaultTransport.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			_ = resp.Body.Close()
			hangUp()
			return nil, io.ErrUnexpectedEOF
		}},
		{"server error", "unknown", 0, answer(503)},
		{"never sent", "transient", 0, func(_ *http.Request, hangUp func()) (*http.Response, error) {
			time.AfterFunc(100*time.Millisecond, hangUp) // in the pause before the next attempt
			return nil, &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
		}},
		{"refused", "permanent", 0, answer(400)},
		{"quota", "rate_limited", 0, answer(429)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setup(t)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			c, err := chat.New(t.Context(), &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
					return row.create(r, hangUp)
				}
				return http.DefaultTransport.RoundTrip(r)
			})}, f.cfg.Endpoints)
			if err != nil {
				t.Fatal(err)
			}
			f.s.SetClients(c, f.options.GC)
			got := f.try(t, ctx, command("create"))
			if got.Delivered || got.FailureKind != row.kind || f.count() != row.posted {
				t.Fatalf("%+v, messages=%d; want %q, %d", got, f.count(), row.kind, row.posted)
			}
			f.s.SetClients(f.options.Chat, f.options.GC)
			if got := f.try(t, t.Context(), command("create")); !got.Delivered || f.count() != 1 {
				t.Fatalf("second try: %+v, messages=%d", got, f.count())
			}
		})
	}
}

// Google refuses the second part of a long message. The first is in the room,
// so "not delivered" would be false; the next try posts only what is missing.
func TestHalfAMessageInTheRoomIsUnknown(t *testing.T) {
	f := setup(t)
	creates := 0
	c, err := chat.New(t.Context(), &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
			if creates++; creates == 2 {
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetClients(c, f.options.GC)
	cmd := command("half")
	cmd["text"] = strings.Repeat("x", 40000)
	if got := f.try(t, t.Context(), cmd); got.Delivered || got.FailureKind != "unknown" || f.count() != 1 {
		t.Fatalf("%+v, messages=%d", got, f.count())
	}
	f.restart(t)
	f.s.SetHealth(Health{State: "initializing"})
	if got := f.try(t, t.Context(), cmd); got.Delivered || got.FailureKind != "unknown" {
		t.Fatalf("a try that cannot start: %+v", got)
	}
	f.s.SetHealth(Health{State: "ready"})
	if got := f.try(t, t.Context(), cmd); !got.Delivered || f.count() != 2 {
		t.Fatalf("second try: %+v, messages=%d", got, f.count())
	}
}

// Two commands with one key: the second waits for the first. When its own time
// ends first, the first is still at work, so the outcome is not known.
func TestSecondCommandCannotKnowTheFirstOnesOutcome(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	posted, goOn := make(chan struct{}), make(chan struct{})
	f.s.SetClients(f.options.Chat, f.slowGC(t, func() {}, func() { close(posted); <-goOn }))
	first := make(chan CommandResult, 1)
	go func() { first <- f.try(t, t.Context(), command("shared")) }()
	<-posted
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if second := f.try(t, ctx, command("shared")); second.Delivered || second.FailureKind != "unknown" {
		t.Errorf("second command: %+v", second)
	}
	close(goOn)
	if got := <-first; !got.Delivered || !got.Recorded || f.count() != 1 {
		t.Fatalf("first command: %+v, messages=%d", got, f.count())
	}
}

// An interrupted send stays in the sweep while gc answers "unknown": gc gives
// that answer for two minutes after an attempt whose end it did not see.
func TestSweepKeepsASendGCDoesNotKnow(t *testing.T) {
	f := setup(t)
	p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: "hello", IdempotencyKey: "interrupted"}
	if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Receipt":{"Delivered":null,"FailureKind":"unknown"}}`)
	}))
	defer h.Close()
	f.s.SetClients(f.options.Chat, gcclient.New(h.URL, "examplecity"))
	if err := f.s.RetryPending(t.Context()); err == nil {
		t.Error("an unknown outcome was taken as settled")
	}
	f.assertPending(t, p.IdempotencyKey, true)
	f.s.SetClients(f.options.Chat, f.options.GC)
	f.gc.Bind(p.Conversation, p.SessionID)
	if err := f.s.RetryPending(t.Context()); err != nil || f.count() != 1 || !f.l.Sends[p.IdempotencyKey].Recorded {
		t.Fatalf("sweep: %v, messages=%d, %+v", err, f.count(), f.l.Sends[p.IdempotencyKey])
	}
}

// answeringGC answers every request with one status.
func (f *fixture) answeringGC(t *testing.T, status int) *gcclient.Client {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(h.Close)
	return gcclient.New(h.URL, "examplecity")
}
