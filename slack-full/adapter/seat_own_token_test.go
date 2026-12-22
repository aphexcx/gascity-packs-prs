package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Tests for gp-rhakg item 3: a seat session's reactions, and the read-back
// after a seat's own post, use the seat's own token where its app sits. A seat
// whose token is missing is refused; the switchboard never acts in its place.

// seatSlackCalls records each Slack call as "method token-owner" and answers it
// with what answer returns.
type seatSlackCalls struct {
	mu    sync.Mutex
	calls []string
}

func (c *seatSlackCalls) list() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.calls, ", ")
}

func (c *seatSlackCalls) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = nil
}

func stubSeatSlack(t *testing.T, answer func(method, owner string) string) *seatSlackCalls {
	t.Helper()
	rec := &seatSlackCalls{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		owner := "unknown"
		switch r.Header.Get("Authorization") {
		case "Bearer " + seatTestSwitchboardToken:
			owner = "switchboard"
		case "Bearer " + seatTestBoxesToken:
			owner = "seat"
		}
		rec.mu.Lock()
		rec.calls = append(rec.calls, method+" "+owner)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer(method, owner)))
	}))
	t.Cleanup(srv.Close)
	withSlackAPIStub(t, srv)
	return rec
}

func boxesSeatFixture(t *testing.T) seatPublishFixture {
	t.Helper()
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-boxes": {"id": "ci-wisp-boxes", "alias": "boxes-intake", "session_name": "boxes-intake"},
	})
	df := standardSeatDirectory()
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	return newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
}

func dropBoxesToken(t *testing.T, fix seatPublishFixture) {
	t.Helper()
	if err := os.Remove(filepath.Join(fix.secrets, "bot-token-boxes-intake.txt")); err != nil {
		t.Fatalf("remove token: %v", err)
	}
}

func postJSON(t *testing.T, h http.HandlerFunc, path, body string) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("%s status = %d: %s", path, w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s answer: %v", path, err)
	}
	return out
}

func reactAs(t *testing.T, fix seatPublishFixture, session string, remove bool) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"conversation": map[string]string{"conversation_id": "C0SEATOPEN"}, "message_id": "1700000000.005000",
		"emoji": "eyes", "session_id": session, "remove": remove,
	})
	if err != nil {
		t.Fatal(err)
	}
	return postJSON(t, handleReact(fix.cfg), "/react", string(body))
}

func TestSeatReactUsesTheSeatsToken(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		remove        bool
		want          string
	}{
		{"seat adds", "ci-wisp-boxes", false, "reactions.add seat"},
		{"seat removes", "ci-wisp-boxes", true, "reactions.remove seat"},
		{"a session that is no seat", "ci-wisp-worker", false, "reactions.add switchboard"},
		{"no session named", "", false, "reactions.add switchboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := boxesSeatFixture(t)
			rec := stubSeatSlack(t, func(string, string) string { return `{"ok":true}` })
			if got := reactAs(t, fix, tc.session, tc.remove); got["delivered"] != true {
				t.Errorf("answer = %v, want delivered", got)
			}
			if got := rec.list(); got != tc.want {
				t.Errorf("Slack calls = [%s], want [%s]", got, tc.want)
			}
		})
	}
}

// A seat also works in rooms its own app is not in, or where the app may not do
// this. There the switchboard reacts, as before.
func TestSeatReactWhereTheSeatsAppDoesNotSit(t *testing.T) {
	for _, code := range []string{"not_in_channel", "channel_not_found", "missing_scope"} {
		t.Run(code, func(t *testing.T) {
			fix := boxesSeatFixture(t)
			rec := stubSeatSlack(t, func(_, owner string) string {
				if owner == "seat" {
					return `{"ok":false,"error":"` + code + `"}`
				}
				return `{"ok":true}`
			})
			if got := reactAs(t, fix, "ci-wisp-boxes", false); got["delivered"] != true {
				t.Errorf("answer = %v, want delivered", got)
			}
			if got, want := rec.list(), "reactions.add seat, reactions.add switchboard"; got != want {
				t.Errorf("Slack calls = [%s], want [%s]", got, want)
			}
		})
	}
}

func TestSeatReactOtherRefusalsAreFinal(t *testing.T) {
	for _, code := range []string{"message_not_found", "token_revoked", "invalid_auth"} {
		t.Run(code, func(t *testing.T) {
			fix := boxesSeatFixture(t)
			rec := stubSeatSlack(t, func(string, string) string { return `{"ok":false,"error":"` + code + `"}` })
			if got := reactAs(t, fix, "ci-wisp-boxes", false); got["delivered"] != false {
				t.Errorf("answer = %v, want not delivered", got)
			}
			if got, want := rec.list(), "reactions.add seat"; got != want {
				t.Errorf("Slack calls = [%s], want [%s]", got, want)
			}
		})
	}
}

func TestSeatReactWithoutATokenIsRefused(t *testing.T) {
	fix := boxesSeatFixture(t)
	dropBoxesToken(t, fix)
	rec := stubSeatSlack(t, func(string, string) string { return `{"ok":true}` })
	got := reactAs(t, fix, "ci-wisp-boxes", false)
	if got["delivered"] != false || got["failure_kind"] != "auth" {
		t.Errorf("answer = %v, want a refusal of kind auth", got)
	}
	if msg, _ := got["error"].(string); !strings.Contains(msg, "boxes-intake") {
		t.Errorf("the refusal does not name the seat: %v", got)
	}
	if calls := rec.list(); calls != "" {
		t.Errorf("Slack calls = [%s], want none", calls)
	}
}

const seatPublishBody = `{"idempotency_key":"idem-read","session_id":"ci-wisp-boxes","conversation":{"conversation_id":"C0SEATOPEN","kind":"room"},"text":"hello"}`

func readbackKind(answer map[string]any) any {
	meta, _ := answer["metadata"].(map[string]any)
	return meta["readback"]
}

// The read-back asks with the app that posted. An app that may post but not
// read (the direct-message manifest) leaves the read to the switchboard.
func TestSeatReadbackUsesTheAppThatPosted(t *testing.T) {
	const found = `{"ok":true,"messages":[{"ts":"1700000000.005100","text":"hello"}]}`
	for _, tc := range []struct{ name, seatPost, seatRead, want string }{
		{"seat posts and reads", `{"ok":true,"ts":"1700000000.005100"}`, found,
			"chat.postMessage seat, conversations.history seat"},
		{"seat may not read", `{"ok":true,"ts":"1700000000.005100"}`, `{"ok":false,"error":"missing_scope"}`,
			"chat.postMessage seat, conversations.history seat, conversations.history switchboard"},
		{"switchboard posted", `{"ok":false,"error":"not_in_channel"}`, found,
			"chat.postMessage seat, chat.postMessage switchboard, conversations.history switchboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := boxesSeatFixture(t)
			rec := stubSeatSlack(t, func(method, owner string) string {
				switch {
				case method == "chat.postMessage" && owner == "seat":
					return tc.seatPost
				case method == "chat.postMessage":
					return `{"ok":true,"ts":"1700000000.005100"}`
				case owner == "seat":
					return tc.seatRead
				}
				return found
			})
			got := postJSON(t, handlePublish(fix.cfg, fix.ident, nil, fix.dedup), "/publish", seatPublishBody)
			if got["delivered"] != true || readbackKind(got) != nil {
				t.Errorf("answer = %v, want delivered and confirmed", got)
			}
			if calls := rec.list(); calls != tc.want {
				t.Errorf("Slack calls = [%s], want [%s]", calls, tc.want)
			}
		})
	}
}

// A retry of a post that was accepted but not confirmed reads again, still with
// the app that posted; without that app's token nothing is read.
func TestSeatReadbackOnARetryStaysOnTheAppThatPosted(t *testing.T) {
	for _, tokenGone := range []bool{false, true} {
		name, want := "token there", "conversations.history seat"
		if tokenGone {
			name, want = "token gone", ""
		}
		t.Run(name, func(t *testing.T) {
			fix := boxesSeatFixture(t)
			firstRead := true
			rec := stubSeatSlack(t, func(method, _ string) string {
				if method == "chat.postMessage" {
					return `{"ok":true,"ts":"1700000000.005200"}`
				}
				if firstRead {
					firstRead = false
					return `{"ok":false,"error":"invalid_auth"}`
				}
				return `{"ok":true,"messages":[{"ts":"1700000000.005200","text":"hello"}]}`
			})
			handler := handlePublish(fix.cfg, fix.ident, nil, fix.dedup)
			if first := postJSON(t, handler, "/publish", seatPublishBody); readbackKind(first) == nil {
				t.Fatalf("first answer = %v, want an unconfirmed read-back", first)
			}
			if tokenGone {
				dropBoxesToken(t, fix)
			}
			rec.reset()
			second := postJSON(t, handler, "/publish", seatPublishBody)
			if confirmed := readbackKind(second) == nil; confirmed == tokenGone || second["delivered"] != true {
				t.Errorf("retry answer = %v, want delivered and confirmed=%v", second, !tokenGone)
			}
			if calls := rec.list(); calls != want {
				t.Errorf("Slack calls on the retry = [%s], want [%s]", calls, want)
			}
		})
	}
}
