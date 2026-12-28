package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// company_seat_reply_test.go: the reply command a woken seat is shown is run as
// the seat would run it, against the records the adapter really wrote.

// slackPost is one chat.postMessage the fake Slack received.
type slackPost struct{ token, channel, threadTS, text string }

type fakeSlackPosts struct {
	url   string
	mu    sync.Mutex
	posts []slackPost
}

func newFakeSlackPosts(t *testing.T) *fakeSlackPosts {
	t.Helper()
	f := &fakeSlackPosts{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p struct {
			Channel  string `json:"channel"`
			ThreadTS string `json:"thread_ts"`
			Text     string `json:"text"`
		}
		_ = json.Unmarshal(body, &p)
		if strings.HasSuffix(r.URL.Path, "/chat.postMessage") {
			f.mu.Lock()
			f.posts = append(f.posts, slackPost{strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), p.Channel, p.ThreadTS, p.Text})
			f.mu.Unlock()
		}
		_, _ = io.WriteString(w, `{"ok":true,"ts":"1700000000.009900"}`)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeSlackPosts) all() []slackPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]slackPost(nil), f.posts...)
}

var shownReplyCommand = regexp.MustCompile(`(?m)^Reply: (?:gc slack reply-current )?(--turn-ref gct-[0-9a-f]{20})`)

// lastReplyCommand returns the turn-ref arguments of the reply command in the
// last reminder gc was given.
func lastReplyCommand(t *testing.T, gc *fakeGC) []string {
	t.Helper()
	calls := gc.sessionCalls()
	if len(calls) == 0 {
		t.Fatal("nobody was woken")
	}
	m := shownReplyCommand.FindStringSubmatch(calls[len(calls)-1].body)
	if m == nil {
		t.Fatalf("the reminder shows no reply command: %s", calls[len(calls)-1].body)
	}
	return strings.Fields(m[1])
}

// runReply runs gc slack reply-current from session, with the registries and
// the turn records of h and the given dm_bindings rows.
func runReply(t *testing.T, h *companyHarness, slack *fakeSlackPosts, session string, dm []DMBinding, args ...string) (string, error) {
	t.Helper()
	city := t.TempDir()
	dmPath, bodyPath := filepath.Join(city, "dm_bindings.json"), filepath.Join(city, "answer.txt")
	for path, data := range map[string][]byte{
		dmPath:   marshalDMBindings(t, dmBindingsFile{SchemaVersion: 1, DMBindings: dm}),
		bodyPath: []byte("on it"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("python3", append([]string{"../scripts/slack_chat_reply_current.py", "--body-file", bodyPath}, args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + city, "PYTHONDONTWRITEBYTECODE=1",
		"GC_CITY_NAME=test-city", "GC_CITY_PATH=" + city,
		"GC_SESSION_NAME=" + session, "GC_SESSION_ID=ci-wisp-made-up",
		"GC_API_BASE_URL=http://127.0.0.1:9", "LISTEN_INTERNAL=127.0.0.1:9",
		"GC_SLACK_ADAPTER_ENV=" + filepath.Join(city, "no-adapter-env"),
		"SLACK_WORKSPACE_ID=" + testTeamID, "SLACK_BOT_TOKEN=xoxb-SWITCHBOARD",
		"SLACK_API_BASE_URL=" + slack.url,
		"SLACK_COMPANY_DIRECTORY_PATH=" + h.dirPath, "SLACK_COMPANY_BINDINGS_PATH=" + h.bindPath,
		"SLACK_COMPANY_DM_BINDINGS_PATH=" + dmPath, "SLACK_COMPANY_TURNS_DIR=" + h.turnsDir,
		"SLACK_COMPANY_SECRETS_DIR=" + h.gw.secretsDir,
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// sage's app sits in a directory room whose row omits her, and no room binding
// names her: a tag wakes her through dm_bindings. Whichever copy comes first,
// she is woken once and can answer with the command she is shown.
func TestSeatReplyCommandWorksForASeatTheRoomOmits(t *testing.T) {
	sage := []DMBinding{{Agent: "sage", Session: "sage"}}
	for _, apps := range [][]string{{switchAppID, sageAppID}, {sageAppID, switchAppID}} {
		t.Run(apps[0]+" first", func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			var probes int32
			h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
			ev := seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID))
			for _, app := range apps {
				sendSeatLine(t, h, app, ev)
			}
			wantWoken(t, gc, "sage")
			command, slack := lastReplyCommand(t, gc), newFakeSlackPosts(t)

			// The spoof guard still refuses whoever neither binding names.
			for name, run := range map[string]func() (string, error){
				"another session": func() (string, error) { return runReply(t, h, slack, "riley-main", sage, command...) },
				"a session she is no longer bound to": func() (string, error) {
					return runReply(t, h, slack, "sage", []DMBinding{{Agent: "sage", Session: "sage-two"}}, command...)
				},
				"a session with no binding left": func() (string, error) { return runReply(t, h, slack, "sage", []DMBinding{}, command...) },
				"a namesake in another city": func() (string, error) {
					return runReply(t, h, slack, "sage", []DMBinding{{Agent: "sage", Session: "sage", City: "other"}}, command...)
				},
			} {
				if out, err := run(); err == nil || len(slack.all()) != 0 || !strings.Contains(out, "spoof guard") {
					t.Fatalf("%s was not refused: err=%v posts=%v\n%s", name, err, slack.all(), out)
				}
			}

			out, err := runReply(t, h, slack, "sage", sage, command...)
			if err != nil {
				t.Fatalf("the reply command she was shown failed: %v\n%s", err, out)
			}
			want := slackPost{"xoxb-sage", testChannelID, claimLineTS, "on it"}
			if posts := slack.all(); len(posts) != 1 || posts[0] != want {
				t.Fatalf("posts = %+v, want one %+v", posts, want)
			}
		})
	}
}

// A seat the room does bind answers by that binding alone, as before: her
// dm_bindings session gives her nothing in a room turn.
func TestSeatReplyInARoomThatBindsTheSeatGoesByTheRoomsBinding(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	sendSeatLine(t, h, switchAppID, seatLine(testChannelID, claimLineTS, "<@U0AAAAAA2> please take a look"))
	wantWoken(t, gc, "riley-main")
	command, slack := lastReplyCommand(t, gc), newFakeSlackPosts(t)
	if out, err := runReply(t, h, slack, "riley-main", []DMBinding{}, command...); err != nil {
		t.Fatalf("reply refused: %v\n%s", err, out)
	}
	bf := baseBindingsFile()
	bf.Bindings = []CompanyBinding{}
	if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runReply(t, h, slack, "riley-main", []DMBinding{{Agent: "riley", Session: "riley-main"}}, command...)
	if err == nil || !strings.Contains(out, "spoof guard") || len(slack.all()) != 1 {
		t.Fatalf("a room turn was answered without the room's binding: err=%v posts=%v\n%s", err, slack.all(), out)
	}
}

// bindRoomAndRedrive gives sage a binding of the room's own and redrives her
// line.
func bindRoomAndRedrive(t *testing.T, h *companyHarness, session string) {
	t.Helper()
	bf := baseBindingsFile()
	bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "sage", Session: session})
	if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.bindStore.Load(h.bindPath, h.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
	code, answer := postAdmin(t, h.gw.handleCompanyRedrive, map[string]any{"include_failed": true,
		"origin": map[string]string{"team_id": testTeamID, "channel_id": testChannelID, "ts": claimLineTS}})
	h.wait()
	if code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("redrive = %d %s", code, answer)
	}
}

// The room gets a binding of its own after the wake failed. The redriven turn
// goes to the session that binding names, also when that is the first one
// again, and the room's binding is what the answer is checked against.
func TestSeatReplyAfterARedriveGoesByTheBindingUsedThen(t *testing.T) {
	for _, rooms := range [][]string{{"sage-room"}, {"sage-room", "sage"}} {
		t.Run(strings.Join(rooms, ", then "), func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			var probes int32
			h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
			refuse := true
			gc.respStatus = func(int) int {
				if refuse {
					return http.StatusBadRequest
				}
				return http.StatusOK
			}
			sendSeatLine(t, h, switchAppID, seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID)))
			for i, session := range rooms {
				refuse = i < len(rooms)-1
				bindRoomAndRedrive(t, h, session)
			}
			last := rooms[len(rooms)-1]
			calls := gc.sessionCalls()
			if path := calls[len(calls)-1].path; !strings.Contains(path, "/session/"+last+"/") {
				t.Fatalf("the last redrive went to %s, want %s", path, last)
			}
			slack := newFakeSlackPosts(t)
			out, err := runReply(t, h, slack, last, []DMBinding{{Agent: "sage", Session: "sage-elsewhere"}}, lastReplyCommand(t, gc)...)
			if err != nil || len(slack.all()) != 1 {
				t.Fatalf("the session the room binds could not answer: err=%v posts=%v\n%s", err, slack.all(), out)
			}
		})
	}
}

// The same for the retry path, which moves a target whose session is gone to
// the one the room binds now.
func TestSeatTargetHealedByTheRoomsBindingLosesTheMark(t *testing.T) {
	h, _, _ := setupSeatChannel(t)
	bf := baseBindingsFile()
	bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "sage", Session: "sage-room"})
	if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.bindStore.Load(h.bindPath, h.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
	room, _ := h.dirStore.Snapshot().RoomByChannel(testTeamID, testChannelID)
	healed := h.gw.healSessionMissing(&IngressReceipt{ID: "in-made-up"}, room, "bound:sage",
		TargetDelivery{Session: "sage", Agent: "sage", Kind: wakeKindTargeted, BoundBy: boundByDMBindings}, false).td
	if healed.Session != "sage-room" || healed.BoundBy != "" {
		t.Fatalf("healed target = %+v, want sage-room by the room's binding", healed)
	}
}
