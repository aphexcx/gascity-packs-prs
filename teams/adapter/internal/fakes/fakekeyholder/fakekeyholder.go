// Package fakekeyholder serves the key holder's socket protocol with
// scripted answers, for tests. It never talks to Microsoft.
package fakekeyholder

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Answer is one scripted reply to POST /v1/token. A zero Status mints a token.
type Answer struct {
	Status int
	Code   string // the "error" field of a refusal; empty sends none
	Body   string // a raw body instead of the JSON reply, for malformed answers
}

// Keyholder is a fake key holder listening on a Unix socket.
type Keyholder struct {
	Socket string

	mu       sync.Mutex
	answer   Answer
	info     map[string]any
	lifetime time.Duration
	now      func() time.Time
	scopes   [][]string

	mints atomic.Int32
	seq   atomic.Int32
}

// Start listens on a fresh socket under /tmp (a macOS socket path must stay
// under 104 bytes, which t.TempDir() does not promise) and serves until the
// test ends.
func Start(t testing.TB) *Keyholder {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "teams-kh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	k := &Keyholder{Socket: filepath.Join(dir, "kh.sock"), lifetime: time.Hour, now: time.Now,
		info: map[string]any{"signed_in": true, "subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}, "lapsed": nil}}
	ln, err := net.Listen("unix", k.Socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/token", k.token)
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.Lock()
		info := k.info
		k.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return k
}

func (k *Keyholder) token(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scopes []string `json:"scopes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	k.mints.Add(1)
	k.mu.Lock()
	answer, lifetime, now := k.answer, k.lifetime, k.now
	k.scopes = append(k.scopes, req.Scopes)
	k.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if answer.Body != "" {
		if answer.Status != 0 {
			w.WriteHeader(answer.Status)
		}
		_, _ = w.Write([]byte(answer.Body))
		return
	}
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
		reply := map[string]string{"detail": "scripted refusal"}
		if answer.Code != "" {
			reply["error"] = answer.Code
		}
		_ = json.NewEncoder(w).Encode(reply)
		return
	}
	n := k.seq.Add(1)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "fake-access-" + strings.Repeat("x", int(n)),
		"expires_at":   now().Add(lifetime).UnixMilli(),
	})
}

// Answer scripts the next replies to POST /v1/token.
func (k *Keyholder) Answer(a Answer) {
	k.mu.Lock()
	k.answer = a
	k.mu.Unlock()
}

// Mint restores the default: every request mints a token.
func (k *Keyholder) Mint() { k.Answer(Answer{}) }

// SetInfo replaces the GET /v1/info reply.
func (k *Keyholder) SetInfo(info map[string]any) {
	k.mu.Lock()
	k.info = info
	k.mu.Unlock()
}

// SetLifetime sets how long minted tokens last, measured by the clock now.
func (k *Keyholder) SetLifetime(d time.Duration, now func() time.Time) {
	k.mu.Lock()
	k.lifetime, k.now = d, now
	k.mu.Unlock()
}

// Mints counts POST /v1/token requests, answered or refused.
func (k *Keyholder) Mints() int { return int(k.mints.Load()) }

// Scopes returns the scope lists asked for, in order.
func (k *Keyholder) Scopes() [][]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([][]string(nil), k.scopes...)
}
