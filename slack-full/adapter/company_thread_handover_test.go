package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjarmak/gc-slack-adapter/internal/ack"
)

const (
	handOverRoot = "1700000000.050000"
	botSam       = "U0AAAAAA3"
)

// handOverRoom is a room with three seats: ollie reads it all, riley and sam
// are woken by tags and in threads they posted in.
type handOverRoom struct {
	*companyHarness
	gc *fakeGC
	df companyDirectoryFile
	ts int
}

func newHandOverRoom(t *testing.T, change func(*companyDirectoryFile, *companyBindingsFile)) *handOverRoom {
	t.Helper()
	gc := newFakeGC(t)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "sam", AppID: "A0AAAAAA3", BotUserID: botSam})
	df.Rooms[0].Members = append(df.Rooms[0].Members, "sam")
	df.Rooms[0].MentionWake = append(df.Rooms[0].MentionWake, "sam")
	bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "sam", Session: "sam-main"})
	if change != nil {
		change(&df, &bf)
	}
	r := &handOverRoom{companyHarness: newCompanyHarness(t, gc.server.URL, &df, &bf, 4), gc: gc, df: df}
	r.arm()
	return r
}

func (r *handOverRoom) arm() {
	r.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
		"B0RILEY": {UserID: botRiley, AppID: "A0AAAAAA2"},
		"B0SAM":   {UserID: botSam, AppID: "A0AAAAAA3"},
	}}
	r.openBarrier()
}

func (r *handOverRoom) nextTS() string {
	r.ts++
	return "17000000" + string(rune('0'+r.ts/10)) + string(rune('0'+r.ts%10)) + ".050001"
}

// woken sends ev and returns the sessions that it woke.
func (r *handOverRoom) woken(t *testing.T, ev slackMessageEvent) []string {
	t.Helper()
	before := len(r.gc.sessionCalls())
	admitCompanyRoomMessage(t, r.companyHarness, ev)
	r.wait()
	var sessions []string
	for _, call := range r.gc.sessionCalls()[before:] {
		path := strings.TrimSuffix(call.path, "/messages")
		sessions = append(sessions, path[strings.LastIndex(path, "/")+1:])
	}
	slices.Sort(sessions)
	return sessions
}

// says is a person's line in the thread.
func (r *handOverRoom) says(t *testing.T, text string) []string {
	t.Helper()
	ev := humanMessage(r.nextTS(), text)
	ev.ThreadTS = handOverRoot
	return r.woken(t, ev)
}

func (r *handOverRoom) ollieAndRileyPostInTheThread(t *testing.T) {
	t.Helper()
	r.woken(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", r.nextTS(), handOverRoot, "on it", nil))
	r.woken(t, botEvent("B0RILEY", botRiley, "A0AAAAAA2", r.nextTS(), handOverRoot, "me too", nil))
}

func (r *handOverRoom) handOver(t *testing.T, req threadHandOverRequest) (int, map[string]any) {
	t.Helper()
	if req.ChannelID == "" {
		req.ChannelID = testChannelID
	}
	if req.ThreadTS == "" {
		req.ThreadTS = handOverRoot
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

func (r *handOverRoom) mustHandOver(t *testing.T, session, to string) map[string]any {
	t.Helper()
	status, answer := r.handOver(t, threadHandOverRequest{Session: session, To: to})
	if status != http.StatusOK {
		t.Fatalf("hand-over from %s to %s: status %d, %v", session, to, status, answer)
	}
	return answer
}

func wantWoken(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("woken = %v, want %v", got, want)
	}
}

func TestThreadHandOver_TheLeavingSeatIsNoLongerWoken(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.ollieAndRileyPostInTheThread(t)
	if got := r.says(t, "any update?"); !slices.Contains(got, "ollie-main") {
		t.Fatalf("before the hand-over woken = %v, want ollie-main among them", got)
	}
	r.mustHandOver(t, "ollie-main", "riley")
	if got := r.says(t, "any update now?"); slices.Contains(got, "ollie-main") {
		t.Errorf("woken = %v: ollie left the thread", got)
	}
}

func TestThreadHandOver_TheTakingSeatIsWoken(t *testing.T) {
	r := newHandOverRoom(t, nil)
	if got := r.says(t, "any update?"); slices.Contains(got, "riley-main") {
		t.Fatalf("before the hand-over woken = %v, want no riley-main", got)
	}
	r.mustHandOver(t, "ollie-main", "riley")
	if got := r.says(t, "any update now?"); !slices.Contains(got, "riley-main") {
		t.Errorf("woken = %v: riley took the thread", got)
	}
}

func TestThreadHandOver_ATagOfTheOldSeatStillReachesIt(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.ollieAndRileyPostInTheThread(t)
	r.mustHandOver(t, "ollie-main", "riley")
	wantWoken(t, r.says(t, "<@"+botOllie+"> one more thing"), "ollie-main")
	// The tag gives nothing back.
	wantWoken(t, r.says(t, "thanks"), "riley-main")
}

// "Alone" holds for every other reader too: a third seat and a mention-only
// session that posted in the thread, and the leaving seat's own goodbye.
func TestThreadHandOver_NobodyElseIsWoken(t *testing.T) {
	r := newHandOverRoom(t, nil)
	withMentionOnlyLane(t, r.companyHarness, outsiderBinding())
	r.gw.cfg.ownThreads.record(testChannelID, handOverRoot, "outsider-session")
	r.woken(t, botEvent("B0SAM", botSam, "A0AAAAAA3", r.nextTS(), handOverRoot, "I looked at it", nil))
	wantWoken(t, r.says(t, "any update?"), "ollie-main", "outsider-session", "sam-main")

	r.mustHandOver(t, "ollie-main", "riley")
	r.woken(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", r.nextTS(), handOverRoot, "riley has it now", nil))
	wantWoken(t, r.says(t, "any update now?"), "riley-main")
	// Tags keep their rule for the mention-only session as well.
	wantWoken(t, r.says(t, "@outsider: and you?"), "outsider-session", "riley-main")
	wantWoken(t, r.says(t, "<@"+botSam+"> and you?"), "outsider-session", "sam-main")
}

func TestThreadHandOver_OnlyThatThread(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.mustHandOver(t, "ollie-main", "riley")
	wantWoken(t, r.woken(t, humanMessage(r.nextTS(), "a new line in the room")), "ollie-main")
	other := humanMessage(r.nextTS(), "another thread")
	other.ThreadTS = "1700000000.060000"
	wantWoken(t, r.woken(t, other), "ollie-main")
}

func TestThreadHandOver_IsUndoneTheOtherWay(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.ollieAndRileyPostInTheThread(t)
	r.mustHandOver(t, "ollie-main", "riley")
	answer := r.mustHandOver(t, "riley-main", "ollie")
	if answer["from"] != "riley" || answer["to"] != "ollie" {
		t.Errorf("answer = %v, want from riley to ollie", answer)
	}
	wantWoken(t, r.says(t, "any update?"), "ollie-main")
}

func TestThreadHandOver_OutlivesARestart(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.ollieAndRileyPostInTheThread(t)
	r.mustHandOver(t, "ollie-main", "riley")
	r.reopen(t, r.gc.server.URL, 4)
	r.arm()
	wantWoken(t, r.says(t, "any update?"), "riley-main")
}

func TestThreadHandOver_TheAnswerSaysWhatWasDone(t *testing.T) {
	r := newHandOverRoom(t, nil)
	reply := humanMessage(r.nextTS(), "a reply")
	reply.ThreadTS = handOverRoot
	r.woken(t, reply)
	// A reply names its thread, and gc writes a session's dot as two underscores.
	status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley", ThreadTS: reply.TS})
	want := map[string]any{"room": "orchestrator-team", "channel_id": testChannelID, "thread_ts": handOverRoot, "from": "ollie", "to": "riley", "seen": true}
	if status != http.StatusOK || len(answer) != len(want) {
		t.Fatalf("status %d, answer %v, want %v", status, answer, want)
	}
	for k, v := range want {
		if answer[k] != v {
			t.Errorf("answer[%s] = %v, want %v", k, answer[k], v)
		}
	}
	// The same command once more, as after a lost answer.
	if status, again := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley"}); status != http.StatusOK || again["from"] != "ollie" || again["to"] != "riley" {
		t.Errorf("repeated: status %d, answer %v", status, again)
	}
	// A thread nobody here has a message of is handed over, and the answer says so.
	if status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley", ThreadTS: "1600000000.000001"}); status != http.StatusOK || answer["seen"] != false {
		t.Errorf("unknown thread: status %d, answer %v, want seen false", status, answer)
	}
}

func TestThreadHandOver_SessionNameWithADot(t *testing.T) {
	r := newHandOverRoom(t, func(_ *companyDirectoryFile, bf *companyBindingsFile) {
		bf.Bindings[0].Session = "desk.ollie"
	})
	if answer := r.mustHandOver(t, "desk__ollie", "riley"); answer["from"] != "ollie" {
		t.Errorf("answer = %v, want from ollie", answer)
	}
}

func TestThreadHandOver_Refusals(t *testing.T) {
	ok := threadHandOverRequest{Session: "ollie-main", To: "riley"}
	with := func(change func(*threadHandOverRequest)) threadHandOverRequest {
		req := ok
		change(&req)
		return req
	}
	for _, tc := range []struct {
		name   string
		room   func(*companyDirectoryFile, *companyBindingsFile)
		first  *threadHandOverRequest
		req    threadHandOverRequest
		status int
		says   string
	}{
		{name: "no company room", req: with(func(r *threadHandOverRequest) { r.ChannelID = "C0OTHER" }), status: 404, says: "not a company room"},
		{name: "no timestamp", req: with(func(r *threadHandOverRequest) { r.ThreadTS = "../ollie" }), status: 400, says: "not a Slack timestamp"},
		{name: "no such agent", req: with(func(r *threadHandOverRequest) { r.To = "nobody" }), status: 404, says: "no agent"},
		{name: "no seat", req: with(func(r *threadHandOverRequest) { r.Session = "stranger" }), status: 403, says: "holds no seat"},
		{name: "same name in another city", req: with(func(r *threadHandOverRequest) { r.City = "other-city" }), status: 403, says: "holds no seat"},
		{name: "to itself", req: with(func(r *threadHandOverRequest) { r.To = "ollie" }), status: 409, says: "own seat"},
		{name: "nobody bound", room: func(_ *companyDirectoryFile, bf *companyBindingsFile) {
			bf.Bindings = slices.DeleteFunc(bf.Bindings, func(b CompanyBinding) bool { return b.Agent == "riley" })
		}, req: ok, status: 409, says: "nobody would hear"},
		{name: "not in the room", room: func(df *companyDirectoryFile, _ *companyBindingsFile) {
			df.Rooms[0].Members = []string{"ollie", "sam"}
			df.Rooms[0].MentionWake = []string{"ollie", "sam"}
		}, req: ok, status: 409, says: "is not in room"},
		{name: "another seat has it", first: &threadHandOverRequest{Session: "ollie-main", To: "sam"}, req: ok, status: 409, says: "the thread is with sam"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHandOverRoom(t, tc.room)
			r.gw.channelMembersProbe = func(string) (map[string]bool, bool) { return map[string]bool{botOllie: true}, true }
			after := "ollie-main"
			if tc.first != nil {
				r.mustHandOver(t, tc.first.Session, tc.first.To)
				after = tc.first.To + "-main"
			}
			status, answer := r.handOver(t, tc.req)
			reason, _ := answer["error"].(string)
			if status != tc.status || !strings.Contains(reason, tc.says) {
				t.Errorf("status %d, %q, want %d and %q", status, reason, tc.status, tc.says)
			}
			wantWoken(t, r.says(t, "any update?"), after)
		})
	}
}

// A room whose roster names one seat, and a second seat that is in the channel:
// Slack's member list and its direct-message binding stand for the roster.
func TestThreadHandOver_SeatTheRosterLacks(t *testing.T) {
	r := newHandOverRoom(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
		df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie"}, []string{"ollie"}
		bf.Bindings = bf.Bindings[:1]
	})
	r.gw.dmBindStore = loadDMBindingsStore(t, r.companyHarness, dmBindingsFile{
		SchemaVersion: 1,
		DMBindings:    []DMBinding{{Agent: "riley", Session: "riley-main"}},
	})
	clk := &selfHealClock{t: time.Now()}
	r.gw.now = clk.now
	inRoom, answers := true, true
	r.gw.channelMembersProbe = func(string) (map[string]bool, bool) {
		return map[string]bool{botOllie: true, botRiley: inRoom}, answers
	}
	forget := func() { clk.advance(companyChannelMembersTTL + time.Second) }

	answers = false
	if status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley"}); status != http.StatusServiceUnavailable {
		t.Errorf("without a member list: status %d, %v, want 503", status, answer)
	}
	answers = true
	r.mustHandOver(t, "ollie-main", "riley")
	wantWoken(t, r.says(t, "any update?"), "riley-main")

	// A seat that cannot get the line must not cost the person an answer.
	forget()
	answers = false
	wantWoken(t, r.says(t, "Slack does not say who is here"), "ollie-main")
	if status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley"}); status != http.StatusServiceUnavailable {
		t.Errorf("repeated without a member list: status %d, %v, want 503", status, answer)
	}
	inRoom, answers = false, true
	wantWoken(t, r.says(t, "riley left the channel"), "ollie-main")

	inRoom = true
	forget()
	answer := r.mustHandOver(t, "riley-main", "ollie")
	if answer["from"] != "riley" {
		t.Errorf("answer = %v, want from riley", answer)
	}
	wantWoken(t, r.says(t, "and back"), "ollie-main")
}

// When the seat that has the thread is gone, another one can hand it over.
func TestThreadHandOver_OfASeatThatIsGone(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.gw.channelMembersProbe = func(string) (map[string]bool, bool) { return map[string]bool{botOllie: true}, true }
	r.mustHandOver(t, "ollie-main", "riley")
	df := r.df
	df.Rooms = slices.Clone(df.Rooms)
	df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie", "sam"}, []string{"ollie", "sam"}
	if err := os.WriteFile(r.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.dirStore.StageReload(r.dirPath); err != nil {
		t.Fatal(err)
	}
	wantWoken(t, r.says(t, "riley is off the roster"), "ollie-main")
	r.mustHandOver(t, "ollie-main", "sam")
	wantWoken(t, r.says(t, "and now?"), "sam-main")
}

// The line's reaction goes by the same rule as its delivery.
func TestThreadHandOver_ArrivalFollowsTheTakingSeat(t *testing.T) {
	r := newHandOverRoom(t, func(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].AmbientWake = nil })
	inputs := captureArrivalInputs(t, &r.gw.cfg)
	everyLine, err := ack.New(ack.Options{Catalog: ack.Catalog, Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	r.gw.cfg.arrival.Choice = everyLine
	root := slackTimestamp(time.Now().Add(-time.Second))
	line := func() slackMessageEvent {
		ev := humanMessage(slackTimestamp(time.Now()), "any update?")
		ev.ThreadTS = root
		return ev
	}
	wantWoken(t, r.woken(t, line()))
	requireArrivalInput(t, inputs, false)
	if status, answer := r.handOver(t, threadHandOverRequest{Session: "sam-main", To: "riley", ThreadTS: root}); status != http.StatusOK {
		t.Fatalf("status %d, %v", status, answer)
	}
	wantWoken(t, r.woken(t, line()), "riley-main")
	requireArrivalInput(t, inputs, true)
}

// A record that cannot be read changes no routing, and no hand-over goes over it.
func TestThreadHandOver_AnUnreadableRecord(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.mustHandOver(t, "ollie-main", "riley")
	path := r.gw.threadHandOverPath(threadParticipantKey{TeamID: testTeamID, ChannelID: testChannelID, ThreadRootTS: handOverRoot})
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantWoken(t, r.says(t, "any update?"), "ollie-main")
	if status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley"}); status != http.StatusInternalServerError {
		t.Errorf("status %d, %v, want 500", status, answer)
	}
}
