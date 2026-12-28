package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestCompanyPostsMatchPublishToChannel runs the real commands on both roads
// with one body: publish-to-channel through /publish, and a room reply, a
// delegation and a result, which post to Slack themselves. Slack must receive
// the same bytes, but for the one mention the service puts first.
func TestCompanyPostsMatchPublishToChannel(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required to run the real commands")
	}

	var mu sync.Mutex
	var texts []string
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat.postMessage") {
			var post slackPostMessageReq
			if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
				t.Errorf("decode post: %v", err)
			}
			texts = append(texts, post.Text)
			_, _ = fmt.Fprintf(w, `{"ok":true,"ts":"1700000000.%06d"}`, 900000+len(texts))
			return
		}
		// The /publish readback asks for the message it just posted.
		messages := []map[string]string{}
		for i, text := range texts {
			messages = append(messages, map[string]string{"ts": fmt.Sprintf("1700000000.%06d", 900001+i), "text": text})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": messages})
	}))
	t.Cleanup(slack.Close)
	withSlackAPIStub(t, slack)

	aliases := &userAliasMap{byHandle: map[string]string{"casey": "<@U0CASEY00>", "oncall": "<!subteam^S0ONCALL>"}}
	const service = "/v0/city/test-city/svc/slack"
	mux := http.NewServeMux()
	mux.HandleFunc(service+"/publish", handlePublish(config{slackBotToken: "xoxb-switchboard"}, nil, aliases, newPublishDedupCache(publishDedupTTL)))
	mux.HandleFunc("POST "+service+"/internal/mentions", aliases.handleMentions)
	// A command that names no room asks gc which rooms the session heard.
	mux.HandleFunc("GET /v0/city/test-city/events", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	})
	adapter := httptest.NewServer(mux)
	t.Cleanup(adapter.Close)

	city := t.TempDir()
	state := filepath.Join(city, ".gc", "slack")
	write := func(name string, data []byte) {
		t.Helper()
		path := filepath.Join(state, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(session, agent, kind, key string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{
			"schema_version": 1, "session": session, "receipt_id": "in-example",
			"team_id": testTeamID, "channel_id": testChannelID, "ts": "1700000000.000100",
			"room": "orchestrator-team", "kind": kind, "thread_root_ts": "1700000000.000100",
			"agent": agent, "delegation_key": key, "delivered_at": "2026-07-17T12:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		write("company-current-turn/"+session+".json", data)
	}
	write("company_directory.json", marshalDirectory(t, baseDirectoryFile()))
	write("company_bindings.json", marshalBindings(t, baseBindingsFile()))
	write("secrets/bot-token-ollie.txt", []byte("xoxb-ollie"))
	write("secrets/bot-token-riley.txt", []byte("xoxb-riley"))

	body := "<@U12345678> <@" + botRiley + "|riley> <@U0OTHERCITY> @casey @oncall @nobody a@casey.example\n" +
		"<https://example.com/?a=1&b=2|a link> & R&D &amp; &lt;kept&gt; <b>\n> quoted\n" +
		"<!channel> <!here> <!everyone> <!subteam^S123|@team> #general ~$5k to ~$6k é 🎉"
	bodyFile := filepath.Join(city, "body.txt")
	if err := os.WriteFile(bodyFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(session, script string, args ...string) string {
		t.Helper()
		cmd := exec.Command(python, append([]string{filepath.Join("..", "scripts", script)}, append(args, "--body-file", bodyFile)...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + city, "GC_CITY_NAME=test-city", "GC_CITY_PATH=" + city,
			"GC_API_BASE_URL=" + adapter.URL, "GC_SESSION_ID=gc-" + session, "GC_SESSION_NAME=" + session,
			"SLACK_WORKSPACE_ID=" + testTeamID, "SLACK_API_BASE_URL=" + slack.URL,
			"GC_SLACK_ADAPTER_ENV=" + filepath.Join(city, "no-env"),
		}
		mu.Lock()
		before := len(texts)
		mu.Unlock()
		out, err := cmd.CombinedOutput()
		mu.Lock()
		defer mu.Unlock()
		if err != nil || len(texts) != before+1 {
			t.Fatalf("%s %v: %v, %d posts\n%s", script, args, err, len(texts)-before, out)
		}
		return texts[before]
	}

	outside := run("mayor", "slack_chat_publish_to_channel.py", "--conversation-id", testChannelID)
	for _, live := range []string{"<@U12345678> <@" + botRiley + "|riley>", "<@U0CASEY00> <!subteam^S0ONCALL> @nobody a@casey.example", "&b=2|a link> & R&D &amp; &lt;kept&gt; <b>\n> quoted\n<!channel>"} {
		if !strings.Contains(outside, live) {
			t.Fatalf("publish-to-channel sent %q, want it to hold %q", outside, live)
		}
	}

	turn("ollie-main", "ollie", wakeKindTargeted, "")
	if got := run("ollie-main", "slack_chat_reply_current.py", "--kind", "room"); got != outside {
		t.Errorf("room reply sent\n%q\npublish-to-channel sent\n%q", got, outside)
	}
	if got, want := run("ollie-main", "slack_company_outbound.py", "delegate", "--to", "riley"), "<@"+botRiley+"> "+outside; got != want {
		t.Errorf("delegation sent\n%q\nwant\n%q", got, want)
	}
	records, err := filepath.Glob(filepath.Join(state, "company-delegations", "*.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("delegation records = %v, %v", records, err)
	}
	turn("riley-main", "riley", wakeKindPeerDelegation, filepath.Base(records[0]))
	if got, want := run("riley-main", "slack_chat_reply_current.py", "--kind", "room"), "<@"+botOllie+"> "+outside; got != want {
		t.Errorf("result sent\n%q\nwant\n%q", got, want)
	}
}

// TestHandleMentionsRefusesWhatItCannotRead: the caller then sends the seat's
// text as it is.
func TestHandleMentionsRefusesWhatItCannotRead(t *testing.T) {
	w := httptest.NewRecorder()
	(&userAliasMap{}).handleMentions(w, httptest.NewRequest(http.MethodPost, "/internal/mentions", strings.NewReader("not json")))
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}
