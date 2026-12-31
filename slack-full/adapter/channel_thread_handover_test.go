package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjarmak/gc-slack-adapter/internal/neversilent"
)

// A hand-over in a channel that is no company room. gc wakes everybody bound to
// such a channel with the copy that the adapter posts there; "channel" stands for
// that copy in the lists of who was woken.

const (
	ordinaryChannel = "C0ORDINARY"
	otherThread     = "1700000000.060000"
)

// ordinaryRoom is a channel that gc binds mayor to. mayor and two seats of the
// directory, boxes-intake and cards, posted in the thread. stranger did not.
type ordinaryRoom struct {
	cfg     config
	gw      *companyGateway
	gc      *mentionOnlyGCStub
	url     string
	aliases *handleAliasRegistry
	sticky  *threadHandleStickiness

	mu     sync.Mutex
	live   map[string]string // the sessions gc has, id by name
	loose  map[string]string // names gc finds a session by that are not its own
	bound  map[string]bool   // the names gc binds to the channel
	silent bool              // gc does not answer about sessions
	slack  []slackThreadMessage
	posts  []slackPostMessageReq
	ts     int
}

func newOrdinaryRoom(t *testing.T) *ordinaryRoom {
	t.Helper()
	r := &ordinaryRoom{
		gc:     &mentionOnlyGCStub{},
		sticky: newThreadHandleStickiness(),
		live:   map[string]string{"mayor": "ci-mayor", "boxes-intake": "ci-boxes", "cards": "ci-cards", "stranger": "ci-stranger"},
		bound:  map[string]bool{"mayor": true},
		slack:  []slackThreadMessage{{User: "U_ALICE", Text: "can somebody look at this?", TS: handOverRoot, ThreadTS: handOverRoot}},
	}
	base := r.gc.handler()
	gcServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !r.answersAbout(w, req) {
			base(w, req)
		}
	}))
	t.Cleanup(gcServer.Close)
	r.url = gcServer.URL
	slack := httptest.NewServer(http.HandlerFunc(r.serveSlack))
	t.Cleanup(slack.Close)
	withSlackAPIStub(t, slack)

	r.cfg = mentionOnlyTestConfig(t, r.url)
	r.cfg.bindingCheck = newBindingCheckCache()
	r.cfg.threadContextCache = newThreadContextCache()
	r.cfg.deliveredIDs = newDeliveredIDs()
	r.cfg.companyHandOversDir = t.TempDir()
	r.cfg.busyReaction = "" // its calls to Slack can outlive the test
	r.aliases = newTestHandleAliasRegistry(t)
	r.start(t)
	for _, session := range []string{"ci-mayor", "ci-boxes", "ci-cards"} {
		r.cfg.ownThreads.record(ordinaryChannel, handOverRoot, session)
	}
	r.cfg.ownThreads.record(ordinaryChannel, otherThread, "ci-boxes")
	return r
}

// start makes the gateway, as a start of the adapter does.
func (r *ordinaryRoom) start(t *testing.T) {
	t.Helper()
	df := standardSeatDirectory()
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{
		{Agent: "boxes-intake", Session: "boxes-intake"}, {Agent: "cards", Session: "cards"},
	}}
	fix := newSeatPublishFixture(t, r.url, &df, nil, &dmf, writeSecretsTokens(t, map[string]string{
		"boxes-intake": seatTestBoxesToken, "cards": seatTestCardsToken,
	}))
	r.gw = fix.cfg.companyGateway
	r.cfg.companyGateway, r.cfg.companySecretsDir = nil, fix.secrets
	r.gw.cfg = r.cfg
	r.cfg.companyGateway = r.gw
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// answersAbout answers what the adapter asks gc about sessions and bindings.
func (r *ordinaryRoom) answersAbout(w http.ResponseWriter, req *http.Request) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	named := func(who string) (id, name string) {
		if own, ok := r.loose[who]; ok {
			who = own
		}
		for name, id := range r.live {
			if who == id || who == name {
				return id, name
			}
		}
		return "", ""
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	last := parts[len(parts)-1]
	switch {
	case req.Method != http.MethodGet:
		return false
	case r.silent && !strings.HasSuffix(req.URL.Path, "/events/stream"):
		w.WriteHeader(http.StatusServiceUnavailable)
	case parts[len(parts)-2] == "session":
		id, name := named(last)
		if id == "" {
			w.WriteHeader(http.StatusNotFound)
			break
		}
		writeTestJSON(w, map[string]string{"id": id, "alias": name, "session_name": name})
	case last == "bindings":
		items := []any{}
		if _, name := named(req.URL.Query().Get("session_id")); r.bound[name] {
			items = append(items, map[string]any{"Status": "active", "Conversation": map[string]string{"Provider": "slack", "ConversationID": ordinaryChannel}})
		}
		writeTestJSON(w, map[string]any{"items": items})
	case last == "groups", parts[len(parts)-2] == "bead":
		w.WriteHeader(http.StatusNotFound)
	case last == "events", last == "sessions":
		writeTestJSON(w, map[string]any{"items": []any{}})
	default:
		return false
	}
	return true
}

func (r *ordinaryRoom) serveSlack(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.HasSuffix(req.URL.Path, "/conversations.replies"):
		// Slack gives the whole thread for its root, and one message for a reply.
		asked := req.URL.Query().Get("ts")
		found := []slackThreadMessage{}
		for _, m := range r.slack {
			if m.TS == asked || m.ThreadTS == asked {
				found = append(found, m)
			}
		}
		if len(found) == 0 {
			writeTestJSON(w, map[string]any{"ok": false, "error": "thread_not_found"})
			return
		}
		writeTestJSON(w, map[string]any{"ok": true, "messages": found})
	case strings.HasSuffix(req.URL.Path, "/chat.postMessage"):
		var post slackPostMessageReq
		_ = json.NewDecoder(req.Body).Decode(&post)
		r.posts = append(r.posts, post)
		ts := fmt.Sprintf("1700000099.%06d", len(r.posts))
		r.slack = append(r.slack, slackThreadMessage{User: seatTestCardsBotUser, BotID: "B0CARDS", Text: post.Text, TS: ts, ThreadTS: post.ThreadTS})
		writeTestJSON(w, map[string]any{"ok": true, "ts": ts, "message": map[string]string{"text": post.Text, "thread_ts": post.ThreadTS}})
	default:
		writeTestJSON(w, map[string]any{"ok": true})
	}
}

// change does f to what gc and Slack answer.
func (r *ordinaryRoom) change(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// says sends a person's line and returns who was woken by it: "channel" for the
// copy that gc gives to everybody bound to the channel, and the sessions that got
// a copy of their own.
func (r *ordinaryRoom) says(t *testing.T, thread, text string) []string {
	t.Helper()
	copies, direct := r.gc.snapshot()
	r.mu.Lock()
	r.ts++
	ts := fmt.Sprintf("17000001%02d.050001", r.ts)
	r.slack = append(r.slack, slackThreadMessage{User: "U_ALICE", Text: text, TS: ts, ThreadTS: thread})
	r.mu.Unlock()
	env := plainRoomEnvelope(t, "Ev-"+ts, ordinaryChannel, ts, thread, text)
	processSlackEvent(r.cfg, r.aliases, nil, nil, nil, r.sticky, env, func() {})
	dispatchInflightWG.Wait()

	allCopies, allDirect := r.gc.snapshot()
	var woken []string
	for range allCopies[len(copies):] {
		woken = append(woken, "channel")
	}
	for _, one := range allDirect[len(direct):] {
		woken = append(woken, strings.TrimPrefix(one.sessionID, "ci-"))
	}
	slices.Sort(woken)
	return woken
}

func (r *ordinaryRoom) handOver(t *testing.T, session, to string, change ...func(*threadHandOverRequest)) (int, map[string]any) {
	t.Helper()
	req := threadHandOverRequest{Session: session, City: "test-city", ChannelID: ordinaryChannel, ThreadTS: handOverRoot, To: to}
	for _, f := range change {
		f(&req)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.gw.handleThreadHandOver(w, httptest.NewRequest(http.MethodPost, "/internal/company/thread-handover", strings.NewReader(string(body))))
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("answer %q: %v", w.Body.String(), err)
	}
	return w.Code, answer
}

func (r *ordinaryRoom) mustHandOver(t *testing.T, session, to string) map[string]any {
	t.Helper()
	status, answer := r.handOver(t, session, to)
	if status != http.StatusOK {
		t.Fatalf("hand-over from %s to %s: status %d, %v", session, to, status, answer)
	}
	return answer
}

func (r *ordinaryRoom) mustRefuse(t *testing.T, session, to, says string, change ...func(*threadHandOverRequest)) {
	t.Helper()
	status, answer := r.handOver(t, session, to, change...)
	reason, _ := answer["error"].(string)
	if status < 400 || status >= 500 || !strings.Contains(reason, says) {
		t.Errorf("hand-over from %s to %s: status %d, %v, want a refusal with %q", session, to, status, answer, says)
	}
}

// Neither the own-thread road nor the channel's copy wakes another session, and
// other threads and the channel's own lines go as before.
func TestChannelThreadHandOver_TheTakerIsWokenAlone(t *testing.T) {
	r := newOrdinaryRoom(t)
	if err := r.cfg.mentionOnly.Set(ordinaryChannel, mentionOnlyBinding{SessionID: "ci-boxes", Handle: "boxes"}); err != nil {
		t.Fatal(err)
	}
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "boxes", "cards", "channel")
	answer := r.mustHandOver(t, "mayor", "cards")
	want := map[string]any{"channel_id": ordinaryChannel, "thread_ts": handOverRoot, "from": "mayor", "to": "cards", "to_session": "cards"}
	if len(answer) != len(want) {
		t.Errorf("answer = %v, want %v", answer, want)
	}
	for k, v := range want {
		if answer[k] != v {
			t.Errorf("answer[%s] = %v, want %v", k, answer[k], v)
		}
	}
	wantWoken(t, r.says(t, handOverRoot, "any update now?"), "cards")
	wantWoken(t, r.says(t, handOverRoot, "<@U_BOB> do you know?"), "cards")
	wantWoken(t, r.says(t, otherThread, "another thread"), "boxes", "channel")
	wantWoken(t, r.says(t, "", "a new line in the channel"), "channel")
}

// Who leaves and who takes is known by a post in the thread or by a binding to
// the channel: gc's own, or a mention-only one.
func TestChannelThreadHandOver_APostOrABinding(t *testing.T) {
	bind := map[string]func(*ordinaryRoom){
		"bound by gc": func(r *ordinaryRoom) { r.change(func() { r.bound["stranger"] = true }) },
		"bound mention-only": func(r *ordinaryRoom) {
			_ = r.cfg.mentionOnly.Set(ordinaryChannel, mentionOnlyBinding{SessionID: "stranger", Handle: "stranger"})
		},
		"it posted there": func(r *ordinaryRoom) { r.cfg.ownThreads.record(ordinaryChannel, handOverRoot, "ci-stranger") },
	}
	for name, sign := range bind {
		t.Run("takes: "+name, func(t *testing.T) {
			r := newOrdinaryRoom(t)
			r.mustRefuse(t, "mayor", "stranger", "neither posted in thread "+handOverRoot+" nor is bound to the channel")
			sign(r)
			r.mustHandOver(t, "mayor", "stranger")
			wantWoken(t, r.says(t, handOverRoot, "any update?"), "stranger")
		})
		t.Run("leaves: "+name, func(t *testing.T) {
			r := newOrdinaryRoom(t)
			r.mustRefuse(t, "stranger", "cards", "stranger neither posted in thread")
			sign(r)
			if answer := r.mustHandOver(t, "stranger", "cards"); answer["from"] != "stranger" {
				t.Errorf("answer = %v, want from stranger", answer)
			}
			wantWoken(t, r.says(t, handOverRoot, "any update?"), "cards")
		})
	}
}

// --to takes a session by its name or id, and an agent of the directory by its
// name, whose session has another one.
func TestChannelThreadHandOver_TheTakerByItsAgentsName(t *testing.T) {
	for _, to := range []string{"ci-desk-two", "desk.two", "cards"} {
		t.Run(to, func(t *testing.T) {
			r := newOrdinaryRoom(t)
			r.change(func() {
				delete(r.live, "cards")
				r.live["desk.two"] = "ci-desk-two"
			})
			r.gw.dmBindStore.snap.byAgent["cards"].Session = "desk.two"
			r.cfg.ownThreads.record(ordinaryChannel, handOverRoot, "ci-desk-two")
			answer := r.mustHandOver(t, "mayor", to)
			if answer["to"] != to || answer["to_session"] != "desk.two" {
				t.Errorf("answer = %v, want to %s, session desk.two", answer, to)
			}
			wantWoken(t, r.says(t, handOverRoot, "any update?"), "desk-two")
		})
	}
}

// A tag of the switchboard, of the old session's handle or of a seat's app goes
// the way it went before, and gives nothing back.
func TestChannelThreadHandOver_TagsGoTheOldWay(t *testing.T) {
	tagged := []string{"<@" + testBotUserID + "> and you?", "@boxes: and you?", "<@" + seatTestBoxesBotUser + "> and you?"}
	r := newOrdinaryRoom(t)
	if err := r.aliases.Set("boxes", "ci-boxes"); err != nil {
		t.Fatal(err)
	}
	if err := r.cfg.mentionOnly.Set(ordinaryChannel, mentionOnlyBinding{SessionID: "ci-cards", Handle: "cards"}); err != nil {
		t.Fatal(err)
	}
	before := make([][]string, len(tagged))
	for i, text := range tagged {
		before[i] = r.says(t, handOverRoot, text)
		if !slices.Contains(before[i], "channel") {
			t.Fatalf("%q woke %v before the hand-over, want the channel among them", text, before[i])
		}
	}
	r.mustHandOver(t, "boxes-intake", "cards")
	for i, text := range tagged {
		if got := r.says(t, handOverRoot, text); !slices.Equal(got, before[i]) {
			t.Errorf("%q woke %v, want %v as before", text, got, before[i])
		}
		wantWoken(t, r.says(t, handOverRoot, "thanks"), "cards")
	}
}

// A thread that began with a handle sends its later lines to that handle. They
// carry no tag, so they are the taker's.
func TestChannelThreadHandOver_AThreadThatBeganWithAHandle(t *testing.T) {
	for name, tc := range map[string]struct {
		bound  bool
		before []string
	}{
		"its session gets a copy of its own": {before: []string{"boxes", "channel"}},
		"the channel's copy reaches it":      {bound: true, before: []string{"channel"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newOrdinaryRoom(t)
			r.change(func() { r.bound["boxes-intake"] = tc.bound })
			if err := r.aliases.Set("boxes", "ci-boxes"); err != nil {
				t.Fatal(err)
			}
			r.sticky.Bind(ordinaryChannel, handOverRoot, "boxes")
			wantWoken(t, r.says(t, handOverRoot, "any update?"), tc.before...)
			r.mustHandOver(t, "mayor", "cards")
			wantWoken(t, r.says(t, handOverRoot, "any update now?"), "cards")
			_, direct := r.gc.snapshot()
			if body := direct[len(direct)-1].body; strings.Contains(body, "@boxes: any update now?") {
				t.Errorf("the taker's line has a handle that nobody wrote: %s", body)
			}
			wantWoken(t, r.says(t, handOverRoot, "@boxes: and you?"), tc.before...)
		})
	}
}

// When the taker's session is not found the line goes the old way, the channel's
// copy included, and another session may hand the thread on.
func TestChannelThreadHandOver_NoTakersSession(t *testing.T) {
	t.Run("its session ended", func(t *testing.T) {
		r := newOrdinaryRoom(t)
		r.mustHandOver(t, "mayor", "cards")
		r.mustRefuse(t, "mayor", "boxes-intake", "the thread is with cards")
		r.change(func() { delete(r.live, "cards") })
		wantWoken(t, r.says(t, handOverRoot, "is anybody here?"), "boxes", "channel")
		r.mustHandOver(t, "mayor", "boxes-intake")
		wantWoken(t, r.says(t, handOverRoot, "and now?"), "boxes")
	})
	t.Run("another session has its name", func(t *testing.T) {
		r := newOrdinaryRoom(t)
		r.mustHandOver(t, "mayor", "cards")
		r.change(func() { r.live["cards"] = "ci-next" })
		wantWoken(t, r.says(t, handOverRoot, "is anybody here?"), "boxes", "channel")
	})
	t.Run("its binding ended", func(t *testing.T) {
		r := newOrdinaryRoom(t)
		r.change(func() { r.bound["stranger"] = true })
		r.mustHandOver(t, "mayor", "stranger")
		wantWoken(t, r.says(t, handOverRoot, "any update?"), "stranger")
		r.change(func() { delete(r.bound, "stranger") })
		wantWoken(t, r.says(t, handOverRoot, "is anybody here?"), "boxes", "cards", "channel")
	})
	t.Run("gc does not answer", func(t *testing.T) {
		r := newOrdinaryRoom(t)
		r.mustHandOver(t, "mayor", "cards")
		r.change(func() { r.silent = true })
		if got := r.says(t, handOverRoot, "is anybody here?"); !slices.Contains(got, "channel") {
			t.Errorf("woken = %v, want the channel among them", got)
		}
		r.mustRefuse(t, "mayor", "boxes-intake", "gc did not say")
		r.change(func() { r.silent = false })
		wantWoken(t, r.says(t, handOverRoot, "and now?"), "cards")
	})
	t.Run("the file is not readable", func(t *testing.T) {
		r := newOrdinaryRoom(t)
		r.mustHandOver(t, "mayor", "cards")
		files, err := filepath.Glob(filepath.Join(r.cfg.companyHandOversDir, "*.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("files = %v, %v, want one", files, err)
		}
		if err := os.WriteFile(files[0], []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		wantWoken(t, r.says(t, handOverRoot, "is anybody here?"), "boxes", "cards", "channel")
	})
}

func TestChannelThreadHandOver_Refusals(t *testing.T) {
	r := newOrdinaryRoom(t)
	with := func(change func(*threadHandOverRequest)) func(*threadHandOverRequest) { return change }
	r.mustRefuse(t, "mayor", "cards", "not a Slack timestamp", with(func(q *threadHandOverRequest) { q.ThreadTS = "../cards" }))
	r.mustRefuse(t, "mayor", "cards", "is no channel", with(func(q *threadHandOverRequest) { q.ChannelID = "D0DIRECT" }))
	r.mustRefuse(t, "mayor", "cards", "in city other-city", with(func(q *threadHandOverRequest) { q.City = "other-city" }))
	r.mustRefuse(t, "mayor", "cards", "Slack did not show message 1600000000.000001", with(func(q *threadHandOverRequest) { q.ThreadTS = "1600000000.000001" }))
	r.mustRefuse(t, "mayor", "nobody", `gc has no session "nobody"`)
	r.mustRefuse(t, "nobody", "cards", `gc has no session "nobody"`)
	r.change(func() {
		r.live[""] = "ci-ended" // gc keeps the record of a session that ended, without its names
		r.loose = map[string]string{"helper": "cards"}
	})
	r.cfg.ownThreads.record(ordinaryChannel, handOverRoot, "ci-ended")
	r.mustRefuse(t, "mayor", "ci-ended", `gc has no session "ci-ended"`)
	r.mustRefuse(t, "mayor", "helper", `gc has no session "helper"`)
	r.mustRefuse(t, "mayor", "mayor", "is the calling session")
	r.mustRefuse(t, "cards", "ci-cards", "is the calling session")
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "boxes", "cards", "channel")
	if files, _ := filepath.Glob(filepath.Join(r.cfg.companyHandOversDir, "*")); len(files) != 0 {
		t.Errorf("files = %v, want none after refusals alone", files)
	}
}

// The ts of a reply names its thread, as in a company room.
func TestChannelThreadHandOver_ByTheTimestampOfAReply(t *testing.T) {
	r := newOrdinaryRoom(t)
	r.says(t, handOverRoot, "a reply")
	r.mu.Lock()
	reply := r.slack[len(r.slack)-1].TS
	r.mu.Unlock()
	status, answer := r.handOver(t, "mayor", "cards", func(q *threadHandOverRequest) { q.ThreadTS = reply })
	if status != http.StatusOK || answer["thread_ts"] != handOverRoot {
		t.Fatalf("status %d, answer %v, want thread %s", status, answer, handOverRoot)
	}
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "cards")
}

func TestChannelThreadHandOver_BackAndOverARestart(t *testing.T) {
	r := newOrdinaryRoom(t)
	r.mustHandOver(t, "mayor", "cards")
	if again := r.mustHandOver(t, "mayor", "cards"); again["from"] != "mayor" {
		t.Errorf("repeated: %v, want from mayor", again)
	}
	r.start(t)
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "cards")
	r.mustHandOver(t, "cards", "mayor")
	wantWoken(t, r.says(t, handOverRoot, "any update now?"), "mayor")
	var kept struct {
		From, To string
		Earlier  []struct{ From, To string }
	}
	data, err := os.ReadFile(r.gw.threadHandOverPath(threadParticipantKey{ChannelID: ordinaryChannel, ThreadRootTS: handOverRoot}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.From != "cards" || kept.To != "mayor" || len(kept.Earlier) != 1 || kept.Earlier[0].From != "mayor" || kept.Earlier[0].To != "cards" {
		t.Errorf("file = %+v, want cards to mayor after mayor to cards", kept)
	}
}

// The taker's first line brings what was said in the thread, its second one does
// not repeat it, and the channel's next copy has what the channel did not get.
func TestChannelThreadHandOver_EachReaderGetsTheThreadItMissed(t *testing.T) {
	r := newOrdinaryRoom(t)
	r.says(t, handOverRoot, "the first line")
	r.mustHandOver(t, "mayor", "cards")
	r.says(t, handOverRoot, "the second line")
	r.says(t, handOverRoot, "the third line")
	_, direct := r.gc.snapshot()
	second, third := direct[len(direct)-2].body, direct[len(direct)-1].body
	for _, want := range []string{"can somebody look at this?", "the first line", "the second line"} {
		if !strings.Contains(second, want) {
			t.Errorf("the taker's first line lacks %q: %s", want, second)
		}
	}
	if strings.Contains(third, "the first line") || strings.Contains(third, "the second line") {
		t.Errorf("the taker's second line repeats what it had: %s", third)
	}
	r.says(t, handOverRoot, "<@"+testBotUserID+"> back to you")
	copies, _ := r.gc.snapshot()
	last := copies[len(copies)-1].Text
	if strings.Contains(last, "the first line") || !strings.Contains(last, "the second line") || !strings.Contains(last, "the third line") {
		t.Errorf("the channel's copy = %s, want the second and the third line and not the first", last)
	}
}

// A line that does not reach the taker leaves its context for the next one.
func TestChannelThreadHandOver_ALostLineLosesNoContext(t *testing.T) {
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	r := newOrdinaryRoom(t)
	r.mustHandOver(t, "mayor", "cards")
	r.gc.mu.Lock()
	r.gc.failInject = true
	r.gc.mu.Unlock()
	wantWoken(t, r.says(t, handOverRoot, "the lost line"))
	r.gc.mu.Lock()
	r.gc.failInject = false
	r.gc.mu.Unlock()
	wantWoken(t, r.says(t, handOverRoot, "the next line"), "cards")
	_, direct := r.gc.snapshot()
	if next := direct[len(direct)-1].body; !strings.Contains(next, "the lost line") || !strings.Contains(next, "can somebody look at this?") {
		t.Errorf("the next line = %s, want the thread with the lost line", next)
	}
}

// Acknowledged delivery answers for the channel's copy, so it does not keep a
// line that has none.
func TestChannelThreadHandOver_AcknowledgedDeliveryDoesNotKeepTheLine(t *testing.T) {
	r := newOrdinaryRoom(t)
	policy := filepath.Join(t.TempDir(), "guaranteed.json")
	if err := os.WriteFile(policy, []byte(`{"priority_users":["U_ALICE"],"target_session":"ci-mayor"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acked := r.cfg
	acked.cityPath, acked.ackedDeliveryEnabled, acked.guaranteedDeliveryPath = t.TempDir(), true, policy
	m, err := newAckedDeliveryManager(acked)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.ackedDelivery = m
	r.says(t, handOverRoot, "any update?")
	if len(m.state.Entries) != 1 {
		t.Fatalf("ledger = %v, want the line before the hand-over", m.state.Entries)
	}
	r.mustHandOver(t, "mayor", "cards")
	wantWoken(t, r.says(t, handOverRoot, "any update now?"), "cards")
	if len(m.state.Entries) != 1 {
		t.Errorf("ledger = %v, want nothing of the taker's line", m.state.Entries)
	}
}

// In a group message every line is watched for an answer of gc to the channel's
// copy. The taker's line has no copy, so the watch would tell the person that it
// was not delivered.
func TestChannelThreadHandOver_NoWatchForACopyThatIsHeldBack(t *testing.T) {
	r := newOrdinaryRoom(t)
	state := filepath.Join(t.TempDir(), "never-silent.json")
	watch, err := neversilent.New(neversilent.Options{Enabled: true, Path: state, Post: func(context.Context, neversilent.Message, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.neverSilent = watch
	watched := func(ts string) bool {
		event, err := json.Marshal(slackMessageEvent{Type: "message", Channel: ordinaryChannel, ChannelType: "mpim", User: "U_ALICE", TS: ts, ThreadTS: handOverRoot, Text: "any update?"})
		if err != nil {
			t.Fatal(err)
		}
		processSlackEvent(r.cfg, r.aliases, nil, nil, nil, r.sticky, slackEventEnvelope{Type: "event_callback", EventID: "Ev-" + ts, Event: event}, func() {})
		dispatchInflightWG.Wait()
		kept, err := os.ReadFile(state)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(kept), ts)
	}
	if !watched("1700000201.000001") {
		t.Fatal("the line before the hand-over is not watched")
	}
	r.mustHandOver(t, "mayor", "cards")
	if watched("1700000202.000001") {
		t.Error("the taker's line is watched")
	}
}

// A city without a company directory hands threads over as well.
func TestChannelThreadHandOver_WithoutACompanyDirectory(t *testing.T) {
	r := newOrdinaryRoom(t)
	r.gw.dirStore, r.gw.bindStore = &companyDirectoryStore{}, &companyBindingsStore{}
	r.mustHandOver(t, "mayor", "cards")
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "cards")
}

// Buffered chatter is the channel's copy too, only later.
func TestChannelThreadHandOver_NothingWaitsInTheBuffer(t *testing.T) {
	r := newOrdinaryRoom(t)
	r.cfg.coalescer = newInboundCoalescer(time.Hour, nil)
	r.mustHandOver(t, "mayor", "cards")
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "cards")
	if r.cfg.coalescer.pendingContains(ordinaryChannel, "1700000101.050001") {
		t.Error("the taker's line waits in the channel's buffer")
	}
	wantWoken(t, r.says(t, "", "a new line in the channel"))
	if !r.cfg.coalescer.pendingContains(ordinaryChannel, "1700000102.050001") {
		t.Error("the channel's own line is not in its buffer")
	}
}

// The line's reaction goes by the same rule as its delivery.
func TestChannelThreadHandOver_ArrivalFollowsTheTaker(t *testing.T) {
	r := newOrdinaryRoom(t)
	for _, name := range []string{"boxes-intake", "cards"} {
		r.change(func() { r.bound[name] = true }) // each gets the channel's copy alone
	}
	inputs := captureArrivalInputs(t, &r.cfg)
	line := func() slackEventEnvelope {
		ts := slackTimestamp(time.Now())
		return plainRoomEnvelope(t, "Ev-"+ts, ordinaryChannel, ts, handOverRoot, "any update?")
	}
	processSlackEvent(r.cfg, r.aliases, nil, nil, nil, r.sticky, line(), func() {})
	requireArrivalInput(t, inputs, false)
	r.mustHandOver(t, "mayor", "cards")
	processSlackEvent(r.cfg, r.aliases, nil, nil, nil, r.sticky, line(), func() {})
	requireArrivalInput(t, inputs, true)
}

// The whole way with the pack's own commands: the taker answers its line by the
// command the reminder names, and by reply-current.
func TestChannelThreadHandOver_TheTakerCanAnswer(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required to run the real commands")
	}
	r := newOrdinaryRoom(t)
	r.change(func() { r.bound["stranger"] = true })
	identities, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	service := http.NewServeMux()
	service.HandleFunc("/v0/city/test-city/svc/slack/publish", handlePublish(r.cfg, identities, nil, newPublishDedupCache(publishDedupTTL)))
	service.HandleFunc("/v0/city/test-city/svc/slack/mention-only/deliveries", handleMentionOnlyDeliveries(r.cfg.mentionOnlyDeliveries))
	base := r.gc.handler()
	service.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if !r.answersAbout(w, req) {
			base(w, req)
		}
	})
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)
	home := t.TempDir()
	answers := 0
	run := func(script string, args ...string) {
		t.Helper()
		answers++
		text := fmt.Sprintf("answer %d", answers)
		file := filepath.Join(home, "answer.txt")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(python, append([]string{filepath.Join("..", "scripts", script), "--body-file", file}, args...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GC_CITY_NAME=test-city", "GC_CITY_PATH=" + home,
			"GC_SESSION_ID=ci-stranger", "GC_SESSION_NAME=stranger", "SLACK_WORKSPACE_ID=T1",
			"SLACK_API_BASE_URL=" + slackAPIBase, "GC_API_BASE_URL=" + server.URL,
			"GC_SLACK_ADAPTER_ENV=" + filepath.Join(home, "no-env"),
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", script, args, err, out)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if last := r.posts[len(r.posts)-1]; len(r.posts) != answers || last.Channel != ordinaryChannel || last.ThreadTS != handOverRoot || last.Text != text {
			t.Errorf("%s posted %+v, want %q in the thread", script, last, text)
		}
	}

	r.mustHandOver(t, "mayor", "stranger")
	wantWoken(t, r.says(t, handOverRoot, "any update?"), "stranger")
	if t.Failed() {
		return
	}
	_, direct := r.gc.snapshot()
	_, command, found := strings.Cut(direct[len(direct)-1].body, "Reply: gc slack publish-to-channel ")
	if !found {
		t.Fatalf("the taker's line names no command: %s", direct[len(direct)-1].body)
	}
	words := strings.Fields(command)
	run("slack_chat_publish_to_channel.py", words[:slices.Index(words, "--body-file")]...)
	run("slack_chat_reply_current.py")
	// It posted there now, so the thread stays its own without the binding.
	r.change(func() { delete(r.bound, "stranger") })
	wantWoken(t, r.says(t, handOverRoot, "thank you"), "stranger")
}
