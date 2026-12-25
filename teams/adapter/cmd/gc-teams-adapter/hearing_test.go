package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Microsoft does not take the subscription. The status says so in place of
// "ready", and a reply still goes out: sending asks only for the sign-in.
func TestABoxThatDoesNotHearStillSends(t *testing.T) {
	t.Parallel()
	var takes atomic.Bool
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1.0/subscriptions" && takes.Load():
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sub", "expirationDateTime": time.Now().Add(23 * time.Hour).Format(time.RFC3339)})
		case r.URL.Path == "/v1.0/subscriptions":
			http.Error(w, "private text", http.StatusForbidden)
		case r.Method == http.MethodPost:
			posts.Add(1)
			created(w, "sent")
		default:
			emptyChat(w, r)
		}
	})
	b.stop()
	b.kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": "example-tenant",
		"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/addresses":
			io.WriteString(w, `{"notification_url":"https://ingress.invalid/n","lifecycle_url":"https://ingress.invalid/l"}`)
		case "/v1/client-states":
			io.WriteString(w, `{"ok":true,"count":1}`)
		case "/v1/inbox":
			io.WriteString(w, `{"notifications":[],"cursor":0}`)
		case "/v1/status":
			io.WriteString(w, `{"held":0,"dropped":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gateway.Close)
	credential := filepath.Join(filepath.Dir(b.socket), "credential")
	if err := os.WriteFile(credential, []byte("tgc_"+strings.Repeat("x", 43)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.env = map[string]string{"TEAMS_GATEWAY_URL": gateway.URL, "TEAMS_GATEWAY_CREDENTIAL": credential, "GC_CITY_NAME": "test"}
	for len(b.registered) > 0 {
		<-b.registered
	}
	b.startIn("not-hearing")
	eventually(t, "a failed subscription", func() bool {
		_, s := get(t, b.socket, "/status")
		in, _ := s["inbound"].(map[string]any)
		return in["renewal_failure"] == "HTTP 403"
	})
	out, err := b.command("status")
	if err != nil || !strings.HasPrefix(out, "State: not-hearing — Microsoft has not confirmed a subscription yet; messages may not arrive\n") {
		t.Errorf("gc teams status: %v\n%s", err, out)
	}
	if got := b.send(chat, "k"); got["delivered"] != true || posts.Load() != 1 {
		t.Errorf("a reply did not go out: %v", got)
	}
	if got := b.raw("/healthz"); !strings.HasPrefix(got, "ok ") || !strings.Contains(got, `"state":"ready"`) {
		t.Errorf("health %s", got)
	}
	select {
	case <-b.registered:
	case <-time.After(10 * time.Second):
		t.Error("the adapter did not register with gc")
	}
	takes.Store(true)
	b.stop()
	// The wait after the refusal outlives a restart. Half a minute goes by.
	path := filepath.Join(filepath.Dir(b.socket), "inbound.json")
	data, err := os.ReadFile(path)
	var state map[string]any
	if err != nil || json.Unmarshal(data, &state) != nil || state["Retry"] == nil {
		t.Fatalf("no wait in the state file: %v", err)
	}
	state["Retry"] = time.Time{}
	if data, err = json.Marshal(state); err != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatalf("the state file was not written: %v", err)
	}
	b.startIn("ready")
	eventually(t, "a subscription", func() bool {
		_, s := get(t, b.socket, "/status")
		in, _ := s["inbound"].(map[string]any)
		return s["state"] == "ready" && in["last_confirmed"] != nil
	})
}
