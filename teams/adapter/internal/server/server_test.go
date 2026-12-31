package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"teams-adapter/internal/inbound"
	"teams-adapter/internal/token"
)

func TestHealthzIsAlways200AndSaysOkOnlyWhenReady(t *testing.T) {
	for state, header := range map[token.State]string{
		token.Initializing: "degraded", token.NeedsSignIn: "degraded", token.Ready: "ok",
	} {
		h := New(func() token.Status { return token.Status{State: state, Reason: "because"} }, "", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != 200 || rec.Header().Get("X-GC-Health") != header {
			t.Fatalf("%s: HTTP %d X-GC-Health %q", state, rec.Code, rec.Header().Get("X-GC-Health"))
		}
		var body Health
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.State != state || body.Reason != "because" {
			t.Fatalf("%s: body %s", state, rec.Body)
		}
	}
}

func TestStatusReportsTheSignInWithoutAToken(t *testing.T) {
	since := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	h := New(func() token.Status {
		return token.Status{State: token.NeedsSignIn, Reason: "refused", Since: since, Refusal: "sign_in_lapsed",
			Account: token.Account{Subject: "agent@example.com", ClientID: "example-client", Tenant: "example-tenant",
				LapsedAt: "2030-01-02T03:00:00Z", LapsedError: "invalid_grant"}}
	}, "", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"state": "needs-sign-in", "refusal": "sign_in_lapsed", "subject": "agent@example.com",
		"client_id": "example-client", "tenant": "example-tenant", "since": "2030-01-02T03:04:05Z",
		"lapsed_at": "2030-01-02T03:00:00Z", "lapsed_error": "invalid_grant"} {
		if body[key] != want {
			t.Errorf("%s = %v, want %q", key, body[key], want)
		}
	}
	if strings.Contains(rec.Body.String(), "access") {
		t.Fatalf("status mentions a token: %s", rec.Body)
	}
}

// The status says "not-hearing" in place of "ready" only. A sign-in that is
// missing has its own word, and health goes by the sign-in alone.
func TestStatusOfABoxThatDoesNotHear(t *testing.T) {
	early, late := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC), time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state       token.State
		in          inbound.Status
		want, since string
		health      string
	}{
		{token.Ready, inbound.Status{}, "ready because", "2030-01-02T03:00:00Z", "ok"},
		{token.Ready, inbound.Status{NotHearing: "silence", Since: late}, "not-hearing silence", "2030-01-02T04:00:00Z", "ok"},
		{token.Ready, inbound.Status{NotHearing: "silence"}, "not-hearing silence", "2030-01-02T03:00:00Z", "ok"},
		{token.NeedsSignIn, inbound.Status{NotHearing: "silence", Since: late}, "needs-sign-in because", "2030-01-02T03:00:00Z", "degraded"},
		{token.Initializing, inbound.Status{NotHearing: "silence", Since: late}, "initializing because", "2030-01-02T03:00:00Z", "degraded"},
	} {
		h := WithInbound(func() token.Status { return token.Status{State: tc.state, Reason: "because", Since: early} },
			func() inbound.Status { return tc.in }, nil, "", nil, nil)
		for path, want := range map[string]string{"/status": tc.want, "/healthz": string(tc.state) + " because"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			var body struct{ State, Reason, Since string }
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.State+" "+body.Reason != want {
				t.Errorf("%s with %v: %s, want %s", path, tc.in, rec.Body, want)
			}
			if path == "/status" && body.Since != tc.since {
				t.Errorf("since %s, want %s", body.Since, tc.since)
			}
			if path == "/healthz" && rec.Header().Get("X-GC-Health") != tc.health {
				t.Errorf("health %s, want %s", rec.Header().Get("X-GC-Health"), tc.health)
			}
		}
	}
}

func TestNoPublishRouteWithoutASender(t *testing.T) {
	h := New(func() token.Status { return token.Status{State: token.Ready} }, "", nil)
	for _, path := range []string{"/publish", "/reply-current", "/inbound", "/commands/send"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s answered HTTP %d", method, path, rec.Code)
			}
		}
	}
}

func socketDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "teams-svc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestListenReplacesAStaleSocketButNotALiveOne(t *testing.T) {
	path := filepath.Join(socketDir(t), "svc.sock")
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	ln, err := Listen(path)
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	defer ln.Close()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v, %v", info, err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if _, err := Listen(path); err == nil || !strings.Contains(err.Error(), "already answers") {
		t.Fatalf("a live socket was taken over: %v", err)
	}
	file := filepath.Join(filepath.Dir(path), "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(file); err == nil {
		t.Fatal("a regular file was replaced")
	}
}

// The command was ended before the reader took its request up. The request has
// a body, as the command sends it.
func TestASenderWhoGivesUpIsNoticed(t *testing.T) {
	began, ended := make(chan struct{}), make(chan bool, 1)
	srv := httptest.NewServer(WithInbound(nil, nil, func(ctx context.Context) inbound.Resubscribed {
		close(began)
		select {
		case <-ctx.Done():
			ended <- true
		case <-time.After(5 * time.Second):
			ended <- false
		}
		return inbound.Resubscribed{}
	}, "", nil, nil))
	defer srv.Close()
	ctx, giveUp := context.WithCancel(t.Context())
	go func() { <-began; giveUp() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/commands/resubscribe", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := http.DefaultClient.Do(req); err == nil {
		res.Body.Close()
		t.Error("the request was answered")
	}
	if !<-ended {
		t.Error("the service did not notice")
	}
}

// The sender is gone before its request was whole, or it sent something else
// than the command does. The reader is not asked.
func TestARequestThatIsNotWholeIsNotTakenUp(t *testing.T) {
	for name, request := range map[string]string{
		"broken off": "Content-Length: 2\r\n\r\n{",
		"too long":   "Content-Length: 5000\r\n\r\n" + strings.Repeat(" ", 5000),
	} {
		asked := false
		srv := httptest.NewServer(WithInbound(nil, nil, func(context.Context) inbound.Resubscribed {
			asked = true
			return inbound.Resubscribed{}
		}, "", nil, nil))
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "POST /commands/resubscribe HTTP/1.1\r\nHost: service\r\n"+request); err != nil {
			t.Fatal(err)
		}
		_ = conn.(*net.TCPConn).CloseWrite()
		answer, _ := io.ReadAll(conn)
		conn.Close()
		srv.Close() // waits for the request
		if asked || !strings.Contains(string(answer), " 400 ") {
			t.Errorf("%s: asked %v, answer %q", name, asked, answer)
		}
	}
}
