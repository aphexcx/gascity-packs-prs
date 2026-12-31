package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// company_live_seat_test.go: a seat that the room's roster lacks, that Slack has
// in the channel, and that is bound for direct messages only. It gets the turn in
// that session and answers from there, and no other session answers for it.

// liveSeatRoom is newLiveMemberRoom with the real reply command beside it. The
// command and the gateway read the same files, and Slack is a stand-in.
type liveSeatRoom struct {
	*outsideRoom
	state string // the folder with the registries and the turn records
	slack *httptest.Server

	mu    sync.Mutex
	posts []livePost
}

// livePost is one chat.postMessage as Slack got it.
type livePost struct{ Token, Channel, Thread, Text string }

func newLiveSeatRoom(t *testing.T) *liveSeatRoom {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to run the real reply command")
	}
	room := newLiveMemberRoom(t, map[string]bool{botRiley: true})
	r := &liveSeatRoom{outsideRoom: room, state: filepath.Dir(room.dirPath)}
	r.slack = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/chat.postMessage") {
			w.WriteHeader(http.StatusNotFound) // the adapter's rewrite of plain @handles is not here
			return
		}
		var post struct {
			Channel string `json:"channel"`
			Thread  string `json:"thread_ts"`
			Text    string `json:"text"`
		}
		if err := json.NewDecoder(req.Body).Decode(&post); err != nil {
			t.Errorf("decode post: %v", err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.posts = append(r.posts, livePost{
			strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), post.Channel, post.Thread, post.Text})
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"ts":"1700000000.%06d"}`, 900000+len(r.posts))
	}))
	t.Cleanup(r.slack.Close)
	secrets := filepath.Join(r.state, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, seat := range []string{"ollie", "riley"} {
		if err := os.WriteFile(filepath.Join(secrets, "bot-token-"+seat+".txt"), []byte("xoxb-"+seat), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.bindDM("riley-main")
	return r
}

// bindDM binds riley for direct messages to session, or not at all.
func (r *liveSeatRoom) bindDM(session string) {
	r.t.Helper()
	f := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{}}
	if session != "" {
		f.DMBindings = append(f.DMBindings, DMBinding{Agent: "riley", Session: session})
	}
	path := filepath.Join(r.state, "dm_bindings.json")
	if err := os.WriteFile(path, marshalDMBindings(r.t, f), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := r.gw.dmBindStore.StageReload(path, r.dirStore.Snapshot()); err != nil {
		r.t.Fatal(err)
	}
}

// bindRoom binds riley to the room with session, or not at all. Ollie, whom the
// roster has, is always bound.
func (r *liveSeatRoom) bindRoom(session string) {
	r.t.Helper()
	bf := baseBindingsFile()
	bf.Bindings[1].Session = session
	if session == "" {
		bf.Bindings = bf.Bindings[:1]
	}
	reloadRoomBindings(r.t, r.companyHarness, bf)
}

// answers has gc answer the messages to a session with a status; 0 is a success.
func (r *liveSeatRoom) answers(status func(session string) int) {
	r.gc.mu.Lock()
	defer r.gc.mu.Unlock()
	r.gc.respStatus = func(n int) int {
		r.gc.mu.Lock()
		path := r.gc.calls[n].path
		r.gc.mu.Unlock()
		_, rest, _ := strings.Cut(path, "/session/")
		session, verb, _ := strings.Cut(rest, "/")
		if verb != "messages" {
			return 0
		}
		return status(session)
	}
}

// tagged is a person's line that tags riley.
func (r *liveSeatRoom) tagged(ts string) slackMessageEvent {
	return humanMessage(ts, driftMention(botRiley))
}

// redrive is the operator's redrive of the line at ts. It returns the status, and
// the answer once the line went out again.
func (r *liveSeatRoom) redrive(ts string) (int, map[string]any) {
	r.t.Helper()
	code, out := doRedrive(r.t, r.companyHarness, map[string]any{"origin": limitOrigin(ts)})
	r.wait()
	return code, out
}

// wantTarget asserts that the line at ts has one target, with this end.
func (r *liveSeatRoom) wantTarget(ts, session, status string, viaDM bool) {
	r.t.Helper()
	got := r.receipt(ts)
	if len(got.Targets) != 1 {
		r.t.Fatalf("receipt %s: targets = %+v, want one", ts, got.Targets)
	}
	for _, td := range got.Targets {
		if td.Agent != "riley" || td.Session != session || td.Status != status || td.ViaDMBinding != viaDM {
			r.t.Fatalf("receipt %s: target agent=%s session=%s status=%s via_dm_binding=%v detail=%q, want riley, %s, %s, %v",
				ts, td.Agent, td.Session, td.Status, td.ViaDMBinding, td.Detail, session, status, viaDM)
		}
	}
}

var turnRefInReminder = regexp.MustCompile(`gct-[0-9a-f]{20}`)

// lastRef is the turn reference of the newest reminder, which went to session.
func (r *liveSeatRoom) lastRef(session string) string {
	r.t.Helper()
	calls := r.gc.sessionCalls()
	if len(calls) == 0 || !strings.Contains(calls[len(calls)-1].path, "/session/"+session+"/messages") {
		r.t.Fatalf("calls = %+v, want the last one to %s", calls, session)
	}
	ref := turnRefInReminder.FindString(calls[len(calls)-1].body)
	if ref == "" {
		r.t.Fatalf("the reminder has no turn reference:\n%s", calls[len(calls)-1].body)
	}
	return ref
}

// reply runs gc slack reply-current's program as session, for the turn of ref.
func (r *liveSeatRoom) reply(session, ref string) (string, error) {
	r.t.Helper()
	cmd := exec.Command("python3", filepath.Join("..", "scripts", "slack_chat_reply_current.py"),
		"--turn-ref", ref, "--body", "done")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + r.state, "PYTHONDONTWRITEBYTECODE=1",
		"GC_CITY_NAME=test-city", "GC_CITY_PATH=" + r.state,
		"GC_API_BASE_URL=" + r.slack.URL, "SLACK_API_BASE_URL=" + r.slack.URL,
		"GC_SESSION_ID=gc-" + session, "GC_SESSION_NAME=" + session, "SLACK_WORKSPACE_ID=" + testTeamID,
		"GC_SLACK_ADAPTER_ENV=" + filepath.Join(r.state, "no-env"),
		"SLACK_COMPANY_DIRECTORY_PATH=" + r.dirPath, "SLACK_COMPANY_BINDINGS_PATH=" + r.bindPath,
		"SLACK_COMPANY_DM_BINDINGS_PATH=" + filepath.Join(r.state, "dm_bindings.json"),
		"SLACK_COMPANY_SECRETS_DIR=" + filepath.Join(r.state, "secrets"),
		"SLACK_COMPANY_TURNS_DIR=" + r.turnsDir, "SLACK_COMPANY_INTENTS_DIR=" + r.intentsDir,
		"SLACK_COMPANY_DELEGATIONS_DIR=" + r.delegationsDir, "SLACK_COMPANY_LOCKS_DIR=" + r.locksDir,
		"SLACK_COMPANY_INGRESS_DIR=" + r.ingressDir,
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *liveSeatRoom) seen() []livePost {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]livePost(nil), r.posts...)
}

// wantReply asserts that session answers the turn of ref as riley, below root.
func (r *liveSeatRoom) wantReply(session, ref, root string) {
	r.t.Helper()
	before := len(r.seen())
	out, err := r.reply(session, ref)
	posts := r.seen()[before:]
	if want := (livePost{"xoxb-riley", testChannelID, root, "done"}); err != nil || len(posts) != 1 || posts[0] != want {
		r.t.Fatalf("reply of %s: %v, posts %+v, want one: %+v\n%s", session, err, posts, want, out)
	}
}

// wantRefused asserts that session may not answer the turn of ref.
func (r *liveSeatRoom) wantRefused(session, ref, because string) {
	r.t.Helper()
	before := len(r.seen())
	out, err := r.reply(session, ref)
	if posts := r.seen()[before:]; err == nil || len(posts) != 0 || !strings.Contains(out, because) {
		r.t.Fatalf("reply of %s: %v, posts %+v, want a refusal with %q\n%s", session, err, posts, because, out)
	}
}

// TestLiveSeatAnswersItsRoomTurn goes from the delivery through to the reply: the
// seat answers in the thread, with its own app, whoever tagged it.
func TestLiveSeatAnswersItsRoomTurn(t *testing.T) {
	tag := driftMention(botRiley)
	for _, tc := range []struct {
		name string
		ev   slackMessageEvent
	}{
		{"a person's tag", humanMessage(limitTS(0), tag)},
		{"an outside app's tag", outsidePost(limitTS(0), "", tag)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveSeatRoom(t)
			r.want(tc.ev, "riley")
			ref := r.lastRef("riley-main")
			r.wantReply("riley-main", ref, limitTS(0))
			r.wantTarget(limitTS(0), "riley-main", companyTargetDelivered, true)

			// The same turn from another seat's session, and from the seat's own
			// session once the binding names another one.
			r.wantRefused("ollie-main", ref, "spoof guard")
			r.bindDM("riley-two")
			r.wantRefused("riley-main", ref, "spoof guard")
			r.wantRefused("riley-two", ref, "spoof guard")
		})
	}
}

// TestRedriveOfALiveSeatsTurn: the operator's redrive finds the seat's session as
// the delivery did, and the session that gets the turn can answer it.
func TestRedriveOfALiveSeatsTurn(t *testing.T) {
	ts := limitTS(0)
	refuse := func(sessions ...string) func(string) int {
		return func(session string) int {
			for _, s := range sessions {
				if s == session {
					return http.StatusBadRequest
				}
			}
			return 0
		}
	}

	t.Run("the direct-message binding names a new session", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		r.answers(refuse("riley-main"))
		r.want(r.tagged(ts), "riley")
		old := r.lastRef("riley-main")
		r.bindDM("riley-two")
		if code, out := r.redrive(ts); code != http.StatusOK || !resetTargetSet(out)["riley-two"] {
			t.Fatalf("redrive = %d %v, want riley-two reset", code, out)
		}
		r.wantReply("riley-two", r.lastRef("riley-two"), ts)
		r.wantRefused("riley-main", old, "spoof guard")
		r.wantTarget(ts, "riley-two", companyTargetDelivered, true)
	})

	t.Run("the seat had no binding at all", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		r.bindDM("")
		r.want(r.tagged(ts), "")
		r.wantTarget(ts, "", companyTargetFailed, false)
		if code, out := r.redrive(ts); code != http.StatusUnprocessableEntity {
			t.Fatalf("redrive without a binding = %d %v, want 422", code, out)
		}
		r.bindDM("riley-main")
		if code, out := r.redrive(ts); code != http.StatusOK || !resetTargetSet(out)["riley-main"] {
			t.Fatalf("redrive = %d %v, want riley-main reset", code, out)
		}
		r.wantReply("riley-main", r.lastRef("riley-main"), ts)
		r.wantTarget(ts, "riley-main", companyTargetDelivered, true)
	})

	t.Run("the room binds the seat in the meantime", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		r.answers(refuse("riley-main"))
		r.want(r.tagged(ts), "riley")
		r.bindRoom("riley-room")
		if code, out := r.redrive(ts); code != http.StatusOK || !resetTargetSet(out)["riley-room"] {
			t.Fatalf("redrive = %d %v, want riley-room reset: the room's row decides alone", code, out)
		}
		r.wantTarget(ts, "riley-room", companyTargetDelivered, false)
		ref := r.lastRef("riley-room")
		r.wantReply("riley-room", ref, ts)
		// The turn went through the room's row. Without the row nothing speaks for it.
		r.bindRoom("")
		r.bindDM("riley-room")
		r.wantRefused("riley-room", ref, "spoof guard")
	})

	t.Run("the room binds the session that had the turn", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		r.answers(refuse("riley-main"))
		r.want(r.tagged(ts), "riley")
		first := r.gc.sessionCalls()[0]
		r.bindRoom("riley-main")
		r.answers(refuse())
		if code, out := r.redrive(ts); code != http.StatusOK {
			t.Fatalf("redrive = %d %v", code, out)
		}
		// One key at gc has one body, so the turn keeps its reference.
		if again := r.gc.sessionCalls()[1]; again.idemKey != first.idemKey || again.body != first.body {
			t.Errorf("the second post has key %q and body\n%s\nwant key %q and body\n%s", again.idemKey, again.body, first.idemKey, first.body)
		}
		r.wantReply("riley-main", r.lastRef("riley-main"), ts)
	})

	t.Run("the room binds that session in another city", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		r.answers(refuse("riley-main"))
		r.want(r.tagged(ts), "riley")
		bf := baseBindingsFile()
		bf.Bindings[1].City = "other-city"
		reloadRoomBindings(t, r.companyHarness, bf)
		got := r.receipt(ts)
		if _, err := r.gw.applyRedrive(got, companyRedriveRequest{Receipt: got.ID}); err != nil {
			t.Fatal(err)
		}
		r.wantTarget(ts, "riley-main", companyTargetPending, false)
		for _, td := range r.receipt(ts).Targets {
			if td.City != "other-city" {
				t.Errorf("city = %q, want other-city", td.City)
			}
		}
	})
}

// TestOnlyALiveSeatHasItsDirectMessageBindingInARoom: a turn that the live member
// list did not send through the direct-message binding never gets there later.
func TestOnlyALiveSeatHasItsDirectMessageBindingInARoom(t *testing.T) {
	ts := limitTS(0)

	t.Run("redrive of a member without a binding", func(t *testing.T) {
		r := newLiveSeatRoom(t)
		df := baseDirectoryFile() // riley is on the roster
		if err := os.WriteFile(r.dirPath, marshalDirectory(t, df), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.dirStore.Load(r.dirPath); err != nil {
			t.Fatal(err)
		}
		r.want(r.tagged(ts), "")
		if code, out := r.redrive(ts); code != http.StatusUnprocessableEntity {
			t.Fatalf("redrive = %d %v, want 422", code, out)
		}
		r.wantTarget(ts, "", companyTargetFailed, false)
	})

	for _, tc := range []struct {
		name   string
		status int
		again  func(*liveSeatRoom)
	}{
		{"redrive after the room's row is gone", http.StatusBadRequest, func(r *liveSeatRoom) { r.redrive(ts) }},
		{"retry after the room's row is gone", http.StatusNotFound, func(r *liveSeatRoom) {
			r.gw.triggerDelivery(limitOrigin(ts))
			r.wait()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveSeatRoom(t)
			r.bindRoom("riley-room")
			r.answers(func(string) int { return tc.status })
			r.post(r.tagged(ts))
			r.bindRoom("")
			tc.again(r)
			for _, td := range r.receipt(ts).Targets {
				if td.Session != "riley-room" || td.ViaDMBinding {
					t.Errorf("target session=%s via_dm_binding=%v, want riley-room as recorded", td.Session, td.ViaDMBinding)
				}
			}
			for _, c := range r.gc.sessionCalls() {
				if !strings.Contains(c.path, "/session/riley-room/") {
					t.Errorf("call to %s, want riley-room alone", c.path)
				}
			}
		})
	}
}

// TestRetryOfALiveSeatsTurnFindsItsNewSession: gc no longer has the session, and
// the seat's direct-message binding names another one. The retry goes there, as a
// member's does by the room's row, and by that row too once there is one.
func TestRetryOfALiveSeatsTurnFindsItsNewSession(t *testing.T) {
	ts := limitTS(0)
	for _, tc := range []struct {
		name  string
		bind  func(*liveSeatRoom)
		viaDM bool
	}{
		{"by the direct-message binding", func(r *liveSeatRoom) { r.bindDM("riley-two") }, true},
		{"by the room's row", func(r *liveSeatRoom) { r.bindRoom("riley-two") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLiveSeatRoom(t)
			r.answers(func(session string) int {
				if session == "riley-main" {
					return http.StatusNotFound
				}
				return 0
			})
			r.want(r.tagged(ts), "riley")
			tc.bind(r)
			for i := 0; i < 2; i++ { // one pass finds the new session, the next one posts
				r.gw.triggerDelivery(limitOrigin(ts))
				r.wait()
			}
			r.wantReply("riley-two", r.lastRef("riley-two"), ts)
			r.wantTarget(ts, "riley-two", companyTargetDelivered, tc.viaDM)
		})
	}
}

// TestTurnReferenceNamesTheRoad: a record is never rewritten, so the two roads to
// one session have a record each. The reference of a turn through the room's row
// is the one it always had.
func TestTurnReferenceNamesTheRoad(t *testing.T) {
	td := TargetDelivery{Session: "riley-main", Agent: "riley", Kind: wakeKindTargeted}
	room := companyTurnReference("in-example", td)
	if want := "gct-026518e00684ab0d8f7b"; room != want {
		t.Errorf("reference = %s, want %s as before", room, want)
	}
	td.ViaDMBinding = true
	if live := companyTurnReference("in-example", td); live == room || !validCompanyTurnReference(live) {
		t.Errorf("reference through the direct-message binding = %s, want another one than %s", live, room)
	}
}

// TestLiveSeatTurnFixtureParity: the record is byte for byte the file that the
// reply command's tests read.
func TestLiveSeatTurnFixtureParity(t *testing.T) {
	r := &IngressReceipt{ID: "in-example", Origin: ReceiptOrigin{TeamID: "T0AAAAAAA", ChannelID: "C0AAAAAAA", TS: "1700000000.000500"}}
	td := TargetDelivery{Session: "riley-main", Agent: "riley", Kind: wakeKindTargeted, ViaDMBinding: true}
	now, err := time.Parse(time.RFC3339, "2026-07-17T12:00:06Z")
	if err != nil {
		t.Fatal(err)
	}
	got, err := marshalCurrentTurn(companyPointerFromTarget(r, &CompanyRoom{Name: "orchestrator-team"}, td, "1700000000.000100", now))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(string(readFixture(t, "live_seat_current_turn.json"))); string(got) != want {
		t.Errorf("record:\n%s\nwant:\n%s", got, want)
	}
}
