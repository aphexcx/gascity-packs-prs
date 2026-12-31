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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// company_two_roads_test.go: two roads can lead one line to a seat that the
// roster lacks: the gateway's, because Slack has the seat in the channel, and the
// mention-only lane's, because its session is registered for the switchboard's tag
// there. The session gets the line once, from the gateway unless that takes too long.

// newTwoRoadsRoom is a room whose roster has ollie alone. Riley is in the channel,
// bound for direct messages, and its session is registered mention-only.
func newTwoRoadsRoom(t *testing.T, more ...mentionOnlyBinding) *outsideRoom {
	t.Helper()
	r := newLiveMemberRoom(t, map[string]bool{botRiley: true})
	withMentionOnlyLane(t, r.companyHarness, append(more, mentionOnlyBinding{SessionID: "gc-riley", SessionName: "riley-main", Handle: "riley"})...)
	r.gw.cfg.mentionOnlyOrder = &mentionOnlyOrder{}
	logs, restore := captureLog(t)
	t.Cleanup(restore)
	r.logs = logs
	return r
}

// lineForThree tags a member, the seat that the roster lacks, and the switchboard.
func lineForThree(ts string) slackMessageEvent {
	return humanMessage(ts, "<@"+botOllie+"> <@"+botRiley+"> <@"+companyMOBotUserID+"> look")
}

// laneDoesNotWait makes the lane go on although the gateway has not chosen yet, as
// it does when the gateway takes too long.
func laneDoesNotWait(t *testing.T) {
	t.Helper()
	turn := mentionOnlyGatewayTurn
	mentionOnlyGatewayTurn = 0
	t.Cleanup(func() { mentionOnlyGatewayTurn = turn })
}

// wantOnce asserts that the sessions of ollie and of riley have got n lines each.
func (r *outsideRoom) wantOnce(n int) {
	r.t.Helper()
	if ollie, riley := r.linesAtBoth(); ollie != n || riley != n {
		r.t.Fatalf("lines at ollie = %d, at riley = %d, want %d each:\n%s", ollie, riley, n, r.logs())
	}
}

func (r *outsideRoom) linesAtBoth() (ollie, riley int) {
	r.wait()
	for _, c := range r.gc.sessionCalls() {
		switch {
		case strings.Contains(c.path, "/session/ollie-main/"):
			ollie++
		case strings.Contains(c.path, "/session/riley-main/"), strings.Contains(c.path, "/session/gc-riley/"):
			riley++
		}
	}
	return ollie, riley
}

// restart forgets what the process knew, and keeps the receipts.
func (r *outsideRoom) restart() {
	r.gw.mentionOnlyLaneStart = nil
	r.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
	r.gw.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
}

func TestLineWithTwoRoadsReachesASessionOnce(t *testing.T) {
	ev := lineForThree(limitTS(0))
	t.Run("side by side", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		for n := range 10 {
			ev := lineForThree(limitTS(n))
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			admitCompanyRoomAppMention(t, r.companyHarness, ev)
			r.wantOnce(n + 1)
		}
	})
	t.Run("side by side, and the lane does not wait", func(t *testing.T) {
		laneDoesNotWait(t)
		r := newTwoRoadsRoom(t)
		for n := range 10 {
			ev := lineForThree(limitTS(n))
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			admitCompanyRoomAppMention(t, r.companyHarness, ev)
			// Many writes to one receipt can put a post off to a later pass.
			if ollie, riley := r.linesAtBoth(); ollie > n+1 || riley > n+1 {
				t.Fatalf("after %d lines ollie has %d and riley %d:\n%s", n+1, ollie, riley, r.logs())
			}
		}
	})
	t.Run("the lane first", func(t *testing.T) {
		laneDoesNotWait(t)
		r := newTwoRoadsRoom(t)
		admitCompanyRoomAppMention(t, r.companyHarness, ev)
		r.wait()
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		if got := r.receipt(ev.TS); len(got.Targets) != 1 || len(got.MentionOnlyDelivered) != 1 {
			t.Errorf("targets=%+v mention-only=%v, want ollie's alone and riley's session", got.Targets, got.MentionOnlyDelivered)
		}
	})
	t.Run("the lane first, and a restart", func(t *testing.T) {
		laneDoesNotWait(t)
		r := newTwoRoadsRoom(t)
		for range cap(r.gw.cfg.dispatchSem) { // the gateway has no turn before the restart
			r.gw.cfg.dispatchSem <- struct{}{}
		}
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wait()
		for range cap(r.gw.cfg.dispatchSem) {
			<-r.gw.cfg.dispatchSem
		}
		if got := r.receipt(ev.TS); got.Status != ingressStatusReceived || len(got.MentionOnlyDelivered) != 1 {
			t.Fatalf("status=%s mention-only=%v, want the lane's line alone delivered", got.Status, got.MentionOnlyDelivered)
		}
		r.restart()
		r.gw.deliverReceipt(limitOrigin(ev.TS))
		r.wantOnce(1)
	})
	// The run before may have posted the line that it left open. The lane looks for
	// it before it posts again; the gateway would not.
	t.Run("the lane has it open from before a restart", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		got := &IngressReceipt{Origin: limitOrigin(ev.TS), Status: ingressStatusReceived,
			MentionOnlyPending: []MentionOnlyPendingTarget{{SessionID: "riley-main", Run: "an earlier run"}}}
		got.Event, _ = json.Marshal(ev)
		if _, _, err := r.receipts.Admit(got); err != nil {
			t.Fatal(err)
		}
		r.gw.deliverReceipt(got.Origin)
		r.wait()
		if calls := r.gc.sessionCalls(); len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie-main/") {
			t.Errorf("posts = %+v, want ollie's alone", calls)
		}
	})
	t.Run("the gateway first", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.mentionOnlyLaneStart = func() bool { return false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		r.gw.mentionOnlyLaneStart = nil
		admitCompanyRoomAppMention(t, r.companyHarness, ev)
		r.wantOnce(1)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		if got := r.receipt(ev.TS); len(got.Targets) != 2 || len(got.MentionOnlyPending) != 0 || got.MentionOnlyLane != nil {
			t.Errorf("targets=%+v pending=%+v lane=%+v, want two targets and nothing left for the lane", got.Targets, got.MentionOnlyPending, got.MentionOnlyLane)
		}
	})
	t.Run("the gateway first, and a restart", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.mentionOnlyLaneStart = func() bool { return false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		r.restart()
		r.gw.replayMentionOnlyPending()
		r.wantOnce(1)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	// Without the switchboard's tag the lane has nothing to do, and without the
	// seat in the channel the gateway has not.
	t.Run("one road alone", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		admitCompanyRoomMessage(t, r.companyHarness, humanMessage(ev.TS, "<@"+botOllie+"> <@"+botRiley+"> look"))
		r.wantOnce(1)
		r = newTwoRoadsRoom(t)
		r.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) { return nil, false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	t.Run("a line in a thread where the session wrote", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.cfg.ownThreads.record(testChannelID, limitTS(90), "gc-riley")
		ev := humanMessage(limitTS(91), "<@"+botOllie+"> <@"+botRiley+"> and now?")
		ev.ThreadTS = limitTS(90)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	// A session of that name in another city is another session.
	t.Run("the seat is in another city", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.cfg.companyCityAPIs = map[string]string{"two": r.gc.server.URL}
		r.gw.dmBindStore = loadDMBindingsStore(t, r.companyHarness, dmBindingsFile{
			SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-main", City: "two"}},
		})
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wait()
		var paths []string
		for _, c := range r.gc.sessionCalls() {
			if !strings.Contains(c.path, "ollie") {
				paths = append(paths, c.path)
			}
		}
		if len(paths) != 2 || paths[0] == paths[1] {
			t.Errorf("posts = %v, want one in each city", paths)
		}
	})
}

// TestGatewayGoesFirstWhereTheLaneWouldGiveUp: the session was registered
// mention-only under an id that gc no longer knows, and the seat's binding names the
// session that runs now. The lane would end the line there. So it lets the gateway
// choose first, whichever copy comes first and also when the look at Slack's member
// list takes a while.
func TestGatewayGoesFirstWhereTheLaneWouldGiveUp(t *testing.T) {
	ev := lineForThree(limitTS(0))
	room := func(t *testing.T) *outsideRoom {
		r := newTwoRoadsRoom(t)
		behind := r.gc.server.Config.Handler
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.Contains(req.URL.Path, "/session/gc-riley/") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"session-not-found","detail":"not found"}`))
				return
			}
			behind.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		r.gw.cfg.gcAPIBase = front.URL
		return r
	}
	t.Run("the copy of the tag comes first", func(t *testing.T) {
		r := room(t)
		admitCompanyRoomAppMention(t, r.companyHarness, ev)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	t.Run("the member list takes a while", func(t *testing.T) {
		r := room(t)
		r.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
			time.Sleep(300 * time.Millisecond)
			return map[string]bool{botRiley: true}, true
		}
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
}

// TestLineIsKeptWhenTheAdapterStopsBeforeTheGatewayChose: the lane posts nothing
// then, and the next start gives the line to the session once.
func TestLineIsKeptWhenTheAdapterStopsBeforeTheGatewayChose(t *testing.T) {
	r := newTwoRoadsRoom(t)
	ev := lineForThree(limitTS(0))
	r.gw.cfg.draining = &atomic.Bool{}
	r.gw.cfg.draining.Store(true)
	for range cap(r.gw.cfg.dispatchSem) { // the gateway has no turn before the stop
		r.gw.cfg.dispatchSem <- struct{}{}
	}
	admitCompanyRoomMessage(t, r.companyHarness, ev)
	r.wantOnce(0)
	kept := r.receipt(ev.TS)
	if len(kept.MentionOnlyPending) != 1 || !kept.MentionOnlyPending[0].NotThere {
		t.Errorf("pending = %+v, want the line kept for the next start as never posted", kept.MentionOnlyPending)
	}
	if err := r.gw.commitReceipt(kept, func(cur *IngressReceipt) { cur.MentionOnlyPending[0].Run = "an earlier run" }); err != nil {
		t.Fatal(err)
	}
	r.gw.cfg.draining.Store(false)
	r.restart()
	r.gw.deliverReceipt(limitOrigin(ev.TS))
	r.gw.replayMentionOnlyPending()
	r.wantOnce(1)
	got := r.receipt(ev.TS)
	if len(got.Targets) != 2 {
		t.Errorf("targets = %+v, want riley's too: nobody posted the line before", got.Targets)
	}
	if len(got.MentionOnlyPending) != 0 || got.MentionOnlyLane != nil {
		t.Errorf("pending = %+v, lane = %+v: a line that the gateway gave is listed as waiting", got.MentionOnlyPending, got.MentionOnlyLane)
	}
}

// rileyLines lists the lines that riley's session has got, by their last word.
func (r *outsideRoom) rileyLines() (words []string) {
	for _, c := range r.gc.sessionCalls() {
		if strings.Contains(c.path, "/session/riley-main/") || strings.Contains(c.path, "/session/gc-riley/") {
			for _, w := range []string{"FIRST", "SECOND"} {
				if strings.Contains(c.body, w) {
					words = append(words, w)
				}
			}
		}
	}
	return words
}

// inTime waits for a state that comes by itself, for ten seconds at most.
func inTime(t *testing.T, what string, is func() bool) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); !is(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("%s: not within ten seconds", what)
		}
	}
}

// TestNewerLineDoesNotWaitForAnotherSession: a line from before a start has two
// mention-only sessions, and one of them is busy. The gateway takes the line for
// riley. Riley's next line does not wait for the busy one then.
func TestNewerLineDoesNotWaitForAnotherSession(t *testing.T) {
	first := humanMessage(limitTS(0), "<@"+botRiley+"> <@"+companyMOBotUserID+"> FIRST")
	for _, tc := range []struct {
		name  string
		start func(*outsideRoom)
	}{
		{"left by the last run", func(r *outsideRoom) {
			raw, _ := json.Marshal(first)
			if _, _, err := r.receipts.Admit(&IngressReceipt{Origin: limitOrigin(first.TS), Event: raw, Status: ingressStatusReceived, ReceivedAt: r.gw.now(),
				MentionOnlyLane: &MentionOnlyLaneIntent{AppID: switchboardApp, BotUserID: companyMOBotUserID, Run: "an earlier run", NothingPosted: true}}); err != nil {
				t.Fatal(err)
			}
			replays, err := r.gw.readLastRun(r.gw.recoverPending)
			if err != nil {
				t.Fatal(err)
			}
			r.gw.openBarrier()
			r.gw.replayMentionOnly(replays)
		}},
		{"the copy of the tag came during the start", func(r *outsideRoom) {
			admitCompanyRoomAppMention(t, r.companyHarness, first)
			r.gw.openBarrier()
			admitCompanyRoomMessage(t, r.companyHarness, first)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTwoRoadsRoom(t, mentionOnlyBinding{SessionID: "gc-busy", Handle: "busy"})
			release := make(chan struct{})
			behind := r.gc.server.Config.Handler
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if strings.Contains(req.URL.Path, "/session/gc-busy/") {
					<-release
				}
				behind.ServeHTTP(w, req)
			}))
			t.Cleanup(front.Close)
			defer r.wait()
			defer close(release)
			r.gw.cfg.gcAPIBase = front.URL
			r.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) { // nothing is cached after a start
				time.Sleep(200 * time.Millisecond)
				return map[string]bool{botRiley: true}, true
			}
			r.gw.barrier.Store(false)
			tc.start(r)
			inTime(t, "riley's first line", func() bool { return len(r.rileyLines()) == 1 })
			admitCompanyRoomMessage(t, r.companyHarness, humanMessage(limitTS(1), "<@"+companyMOBotUserID+"> SECOND"))
			inTime(t, "riley's second line, while the other session is busy", func() bool { return len(r.rileyLines()) == 2 })
		})
	}
}

// TestLineThatWaitsKeepsItsPlace: the gateway has no turn for a line yet, so the
// lane waits with it for riley's session. A newer line does not go ahead of it, and
// a session with one road alone does not wait.
func TestLineThatWaitsKeepsItsPlace(t *testing.T) {
	r := newTwoRoadsRoom(t, outsiderBinding())
	for range cap(r.gw.cfg.dispatchSem) {
		r.gw.cfg.dispatchSem <- struct{}{}
	}
	first := humanMessage(limitTS(0), "<@"+botRiley+"> <@"+companyMOBotUserID+"> FIRST")
	admitCompanyRoomMessage(t, r.companyHarness, first)
	inTime(t, "the line of a session with one road", func() bool { return outsiderPostCount(r.gc) == 1 })
	if got := r.rileyLines(); len(got) != 0 {
		t.Fatalf("riley has %v before the gateway chose", got)
	}
	for range cap(r.gw.cfg.dispatchSem) {
		<-r.gw.cfg.dispatchSem
	}
	admitCompanyRoomMessage(t, r.companyHarness, humanMessage(limitTS(1), "<@"+companyMOBotUserID+"> SECOND"))
	time.Sleep(500 * time.Millisecond) // the second line would be there by now
	if got := r.rileyLines(); len(got) != 0 {
		t.Fatalf("riley has %v, and the first line still waits", got)
	}
	r.gw.deliverReceipt(limitOrigin(first.TS)) // the sweep, which finds a free slot
	r.wait()
	if got := r.rileyLines(); len(got) != 2 || got[0] != "FIRST" {
		t.Errorf("riley's lines = %v, want both in their order:\n%s", got, r.logs())
	}
}

// TestSkippedCopyHoldsNoNewerLine: another copy of the line has reached the session
// while this one waited. This copy posts nothing, and leaves nothing behind that a
// newer line of the session would wait for.
func TestSkippedCopyHoldsNoNewerLine(t *testing.T) {
	laneDoesNotWait(t)
	r := newTwoRoadsRoom(t)
	ts := limitTS(0)
	r.gw.cfg.mentionOnlyOrder.set("gc-riley", ts, true) // as the wait does
	claim := mentionOnlyDeliveryClaimKey("gc-riley", testChannelID, ts)
	r.gw.cfg.channelClaims.begin(claim)
	r.gw.cfg.channelClaims.commit(claim)
	admitCompanyRoomAppMention(t, r.companyHarness, lineForThree(ts))
	r.wait()
	if holds, _ := r.gw.cfg.mentionOnlyOrder.older("gc-riley", limitTS(1)); holds || len(r.gc.sessionCalls()) != 0 {
		t.Errorf("a newer line waits = %t, posts = %+v, want neither", holds, r.gc.sessionCalls())
	}
}

// TestLineTheGatewayHasHoldsNoNewerLine: the gateway took the line after the start
// had put it on the order record, and before the lane came to it.
func TestLineTheGatewayHasHoldsNoNewerLine(t *testing.T) {
	r := newTwoRoadsRoom(t)
	r.gw.mentionOnlyLaneStart = func() bool { return false }
	ev := lineForThree(limitTS(0))
	admitCompanyRoomMessage(t, r.companyHarness, ev)
	r.wantOnce(1)
	r.gw.cfg.mentionOnlyOrder.set("gc-riley", ev.TS, true) // as the start does
	targets := []mentionOnlyTarget{{binding: r.gw.cfg.mentionOnly.ForChannel(testChannelID)[0], reason: mentionOnlyReasonBotMention}}
	r.gw.runMentionOnlyTargets(limitOrigin(ev.TS), ev, "", targets, false)
	if holds, _ := r.gw.cfg.mentionOnlyOrder.older("gc-riley", limitTS(1)); holds {
		t.Error("a newer line waits for one that the gateway gave")
	}
	r.wantOnce(1)
}

// TestClaimTheGatewayGivesBackIsTheLanes: the gateway takes the claim of the line
// and cannot write its targets. The lane finds the claim free, and not after the
// gateway has written them.
func TestClaimTheGatewayGivesBackIsTheLanes(t *testing.T) {
	for _, ours := range []bool{false, true} {
		r := newTwoRoadsRoom(t)
		dir := r.gw.dirStore.Snapshot()
		room, _ := dir.RoomByChannel(testTeamID, testChannelID)
		riley, _ := dir.AgentByName("riley")
		receipt := &IngressReceipt{Origin: limitOrigin(limitTS(0))}
		kept, settle := r.gw.takeFromMentionOnly(receipt, room, []WakeTarget{{Agent: *riley}})
		if len(kept) != 1 {
			t.Fatalf("kept = %+v, want riley's wake", kept)
		}
		settle(ours)
		settle(false) // the way out of the worker, which must undo nothing
		if again, _ := r.gw.takeFromMentionOnly(receipt, room, kept); (len(again) == 1) == ours {
			t.Errorf("ours=%t: the claim is free = %t", ours, len(again) == 1)
		}
	}
}

// slackPosts is a stand-in for Slack that keeps what was posted.
type slackPosts struct {
	mu   sync.Mutex
	seen []recordedSlackPost
}

func (s *slackPosts) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasSuffix(req.URL.Path, "/chat.postMessage") {
		post := recordedSlackPost{auth: req.Header.Get("Authorization")}
		_ = json.NewDecoder(req.Body).Decode(&post.req)
		s.seen = append(s.seen, post)
	}
	if len(s.seen) == 0 {
		_, _ = fmt.Fprint(w, `{"ok":true,"messages":[]}`)
		return
	}
	// The answer to the post, and to the look for it that follows.
	last := s.seen[len(s.seen)-1].req
	_, _ = fmt.Fprintf(w, `{"ok":true,"ts":"1700000000.900000","messages":[{"ts":"1700000000.900000","thread_ts":%q,"text":%q}]}`, last.ThreadTS, last.Text)
}

// answer runs the reply command of a reminder as riley's session, with the real
// programs. The adapter's own handlers stand behind it, and Slack is a stand-in.
func (r *outsideRoom) answer(reminder string) (posts []recordedSlackPost, output string, err error) {
	r.t.Helper()
	at := strings.LastIndex(reminder, "\nReply: ")
	if at < 0 {
		r.t.Fatalf("the reminder has no reply line:\n%s", reminder)
	}
	line, _, _ := strings.Cut(reminder[at+len("\nReply: "):], "\n")
	line = strings.TrimSuffix(line, " --body-file <file>")
	if strings.HasPrefix(line, "--turn-ref ") {
		line = "gc slack reply-current " + line
	}
	words := strings.Fields(line)
	program := map[string]string{"reply-current": "slack_chat_reply_current.py", "publish-to-channel": "slack_chat_publish_to_channel.py"}[words[2]]

	slack := &slackPosts{}
	slackSrv := httptest.NewServer(slack)
	defer slackSrv.Close()
	withSlackAPIStub(r.t, slackSrv)
	cfg := r.gw.cfg
	cfg.companyGateway, cfg.slackBotToken = r.gw, "xoxb-switchboard"
	cfg.companySecretsDir = writeSecretsTokens(r.t, map[string]string{"riley": "xoxb-riley"})
	cfg.gcAPIBase = newSessionInfoGCStub(r.t, map[string]map[string]string{"gc-riley": {"id": "gc-riley", "session_name": "riley-main"}}).URL
	routes := http.NewServeMux()
	routes.HandleFunc("/publish", handlePublish(cfg, nil, nil, newPublishDedupCache(publishDedupTTL)))
	routes.HandleFunc("GET /mention-only", handleMentionOnlyList(cfg.mentionOnly))
	adapter := httptest.NewServer(routes)
	defer adapter.Close()

	state := filepath.Dir(r.dirPath)
	cmd := exec.Command("python3", append([]string{filepath.Join("..", "scripts", program), "--body", "done"}, words[3:]...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + state, "PYTHONDONTWRITEBYTECODE=1",
		"GC_CITY_NAME=test-city", "GC_CITY_PATH=" + state, "GC_API_BASE_URL=" + adapter.URL,
		"SLACK_ADAPTER_PUBLISH_URL=" + adapter.URL + "/publish", "SLACK_API_BASE_URL=" + slackSrv.URL,
		"GC_SESSION_ID=gc-riley", "GC_SESSION_NAME=riley-main", "SLACK_WORKSPACE_ID=" + testTeamID,
		"GC_SLACK_ADAPTER_ENV=" + filepath.Join(state, "no-env"),
		"SLACK_COMPANY_DIRECTORY_PATH=" + r.dirPath, "SLACK_COMPANY_BINDINGS_PATH=" + r.bindPath,
		"SLACK_COMPANY_SECRETS_DIR=" + cfg.companySecretsDir,
		"SLACK_COMPANY_TURNS_DIR=" + r.turnsDir, "SLACK_COMPANY_INTENTS_DIR=" + r.intentsDir,
		"SLACK_COMPANY_DELEGATIONS_DIR=" + r.delegationsDir, "SLACK_COMPANY_LOCKS_DIR=" + r.locksDir,
		"SLACK_COMPANY_INGRESS_DIR=" + r.ingressDir,
	}
	out, err := cmd.CombinedOutput()
	slack.mu.Lock()
	defer slack.mu.Unlock()
	return slack.seen, string(out), err
}

// TestSeatOnTwoRoadsAnswersItsOneCopy: riley is bound for direct messages alone, so
// no binding of the room lets its session answer there. A person tags riley and the
// switchboard. The session gets the line once, and the reply command of that copy
// puts the answer under the line, from riley's own app.
func TestSeatOnTwoRoadsAnswersItsOneCopy(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to run the real reply command")
	}
	ev := humanMessage(limitTS(0), "<@"+botRiley+"> <@"+companyMOBotUserID+"> look")
	for _, tc := range []struct {
		name string
		give func(*outsideRoom)
	}{
		{"both roads side by side", func(r *outsideRoom) {
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			admitCompanyRoomAppMention(t, r.companyHarness, ev)
		}},
		{"a restart after the gateway's road", func(r *outsideRoom) {
			r.gw.mentionOnlyLaneStart = func() bool { return false }
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			r.wait()
			r.restart()
			r.gw.replayMentionOnlyPending()
			admitCompanyRoomAppMention(t, r.companyHarness, ev)
		}},
		{"a restart after the lane's road", func(r *outsideRoom) {
			laneDoesNotWait(t)
			for range cap(r.gw.cfg.dispatchSem) { // the gateway has no turn before the restart
				r.gw.cfg.dispatchSem <- struct{}{}
			}
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			r.wait()
			for range cap(r.gw.cfg.dispatchSem) {
				<-r.gw.cfg.dispatchSem
			}
			r.restart()
			r.gw.deliverReceipt(limitOrigin(ev.TS))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTwoRoadsRoom(t)
			tc.give(r)
			r.wait()
			copies := r.gc.sessionCalls()
			if len(copies) != 1 {
				t.Fatalf("riley's session has %d copies, want one: %+v", len(copies), copies)
			}
			posts, out, err := r.answer(copies[0].body)
			if err != nil || len(posts) != 1 {
				t.Fatalf("the reply command of the one copy ends with %v and %d posts:\n%s\nthe copy:\n%s", err, len(posts), out, copies[0].body)
			}
			if got := posts[0]; got.auth != "Bearer xoxb-riley" || got.req.Channel != testChannelID || got.req.ThreadTS != ev.TS || got.req.Text != "done" {
				t.Errorf("the answer is %+v, want riley's own below %s", got, ev.TS)
			}
		})
	}
}
