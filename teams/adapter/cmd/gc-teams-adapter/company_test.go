package main

import (
	"encoding/json"
	"fmt"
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

// Two made-up companies, each in two parts, because no file of the pack holds
// an id that could be a real one (tests/test_teams_docs.py).
const (
	ours   = "aaaaaaaa-1111-4222-" + "8333-bbbbbbbbbbbb"
	theirs = "cccccccc-1111-4222-" + "8333-dddddddddddd"
)

// The ways in which a box throws every message away while the sign-in, the
// enrolment and the subscription are good, as a person sees them.
func TestABoxThatThrowsItsMessagesAwaySaysSo(t *testing.T) {
	t.Parallel()
	var state atomic.Value       // the subscription's clientState
	var sent, acked atomic.Int32 // one notice of another company, then one of ours; neither has a token
	sent.Store(1)
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/subscriptions" {
			emptyChat(w, r)
			return
		}
		var body struct{ ClientState string }
		if json.NewDecoder(r.Body).Decode(&body) == nil {
			state.Store(body.ClientState)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "sub", "expirationDateTime": time.Now().Add(23 * time.Hour).Format(time.RFC3339)})
	})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		word, _ := state.Load().(string)
		switch {
		case r.URL.Path == "/v1/addresses":
			io.WriteString(w, `{"notification_url":"https://ingress.invalid/n","lifecycle_url":"https://ingress.invalid/l"}`)
		case r.URL.Path == "/v1/client-states":
			io.WriteString(w, `{"ok":true,"count":1}`)
		case r.URL.Path == "/v1/inbox" && word != "" && acked.Load() < sent.Load() && r.URL.Query().Get("after") == "0":
			id := acked.Load() + 1
			fmt.Fprintf(w, `{"notifications":[{"id":%d,"kind":"notification","received_at":%d,"payload":{"value":[{"tenantId":%q,"clientState":%q}],"validationTokens":null}}],"cursor":%d}`,
				id, time.Now().Unix(), []string{theirs, ours}[id-1], word, id)
		case r.URL.Path == "/v1/inbox":
			io.WriteString(w, `{"notifications":[],"cursor":0}`)
		case r.URL.Path == "/v1/inbox/ack":
			acked.Add(1)
			io.WriteString(w, `{"ok":true}`)
		case r.URL.Path == "/v1/status":
			io.WriteString(w, `{"held":0,"dropped":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gateway.Close)
	set := func(company string) {
		b.stop()
		b.kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": company,
			"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	}
	says := func(want string) {
		t.Helper()
		eventually(t, want, func() bool {
			_, s := get(t, b.socket, "/status")
			reason, _ := s["reason"].(string)
			return s["state"] == "not-hearing" && strings.HasPrefix(reason, want)
		})
		if out, err := b.command("status"); err != nil || !strings.HasPrefix(out, "State: not-hearing — "+want) {
			t.Errorf("gc teams status: %v\n%s", err, out)
		}
	}
	credential := filepath.Join(filepath.Dir(b.socket), "credential")
	b.env = map[string]string{"TEAMS_GATEWAY_URL": gateway.URL, "TEAMS_GATEWAY_CREDENTIAL": credential, "GC_CITY_NAME": "test"}

	set("common") // no company's name; nobody is asked about it
	b.startIn("not-hearing")
	says(`The key holder is set to "common", which is neither a company's id nor a domain, so no message from Teams is read; `)

	if err := os.WriteFile(credential, []byte("tgc_"+strings.Repeat("x", 43)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set(ours)
	b.startIn("not-hearing")
	const thrown = `1 Teams notice did not name the company that this box is set to ("company not ours") and was dropped, the newest at `
	says(thrown)
	eventually(t, "the ack", func() bool { return acked.Load() == 1 })
	b.stop()
	b.startIn("not-hearing")
	says(thrown)
	b.stop()
	sent.Store(2)
	b.startIn("not-hearing")
	says(`1 Teams notice came without Microsoft's proof token ("token missing") and was dropped, and 1 more for other reasons ("company not ours"), the newest at `)
}
