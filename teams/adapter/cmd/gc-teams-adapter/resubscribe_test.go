package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The command as a person runs it, against the service as it runs on a box.
func TestResubscribeAsAPersonRunsIt(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls []string
	refuse, live := 0, false
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch event := r.Method + " " + r.URL.Path; {
		case event == "POST /v1.0/subscriptions" && live:
			w.WriteHeader(http.StatusConflict) // one at a time
		case event == "POST /v1.0/subscriptions":
			calls, live = append(calls, "made"), true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "example-subscription", "expirationDateTime": time.Now().Add(23 * time.Hour).Format(time.RFC3339)})
		case event == "DELETE /v1.0/subscriptions/example-subscription" && refuse != 0:
			http.Error(w, "private text", refuse)
		case event == "DELETE /v1.0/subscriptions/example-subscription":
			calls, live = append(calls, "ended"), false
			w.WriteHeader(http.StatusNoContent)
		default:
			if !emptyChat(w, r) {
				t.Errorf("unexpected %s", event)
			}
		}
	})
	said := func(when string, code int, stdout, stderr string) {
		t.Helper()
		out, errOut, got := b.verb("resubscribe")
		if got != code || !regexp.MustCompile("^"+stdout+"$").MatchString(out) || !regexp.MustCompile("^"+stderr+"$").MatchString(errOut) {
			t.Errorf("%s: exit %d\n%s%s", when, got, out, errOut)
		}
		if strings.Contains(out+errOut, "example-") || strings.Contains(out+errOut, "private text") {
			t.Errorf("%s it names an id or Microsoft's text:\n%s%s", when, out, errOut)
		}
	}
	said("inbound off", 1, "", "gc teams: inbound is off on this box.*\n")
	b.stop()

	b.kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": ours,
		"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/addresses":
			io.WriteString(w, `{"notification_url":"https://ingress.invalid/n","lifecycle_url":"https://ingress.invalid/l"}`)
		case "/v1/client-states":
			var req struct{ SHA256 []string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "count": len(req.SHA256)})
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
	b.env = map[string]string{"TEAMS_GATEWAY_URL": gateway.URL, "TEAMS_GATEWAY_CREDENTIAL": credential, "GC_CITY_NAME": "test"}
	b.start()
	said("not enrolled", 1, "", "gc teams: the box is not enrolled.*\n")
	if err := os.WriteFile(credential, []byte("tgc_"+strings.Repeat("x", 43)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a subscription", func() bool {
		_, s := get(t, b.socket, "/status")
		in, _ := s["inbound"].(map[string]any)
		return in["last_confirmed"] != nil
	})
	mu.Lock()
	refuse = http.StatusForbidden
	mu.Unlock()
	said("refused", 1, "", "gc teams: Microsoft answered HTTP 403 .* nothing was changed on the box\n")
	mu.Lock()
	refuse = 0
	mu.Unlock()
	said("done", 0, "Ended: the box's old subscription with Microsoft\nMade new: a subscription until 20[0-9T:-]+Z\n", "")
	said("a second time", 1, "", "gc teams: the last use was less than ten minutes ago.* from 20[0-9T:-]+Z on\n")
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(calls, " "); got != "made ended made" || !live {
		t.Errorf("at Microsoft: %s", got)
	}
}
