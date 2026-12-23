package server

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
