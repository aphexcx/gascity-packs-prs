package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// company_seat_claim_test.go: one line wakes a seat once, whichever app's copy
// comes first (gp-rhakg). The switchboard's copy can reach a seat's session on
// its own: through a thread the seat posted in, a mention-only binding, or a handle
// address. In a directory room either copy wakes a tagged seat that the row omits,
// by the live member list.

// oldPath is the switchboard's road for a channel outside the directory, wired
// to the harness's gateway and fake gc.
type oldPath struct {
	cfg       config
	aliases   *handleAliasRegistry
	reactions *reactionRecorder
}

func newOldPath(t *testing.T, h *companyHarness, gc *fakeGC) *oldPath {
	t.Helper()
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	cfg := mentionOnlyTestConfig(t, gc.server.URL)
	cfg.accountID = testTeamID
	cfg.busyReaction = "" // its reaction runs on after the test
	cfg.bindingCheck = newBindingCheckCache()
	cfg.companyGateway = h.gw
	cfg.companySecretsDir = h.gw.secretsDir
	return &oldPath{cfg: cfg, aliases: newTestHandleAliasRegistry(t), reactions: reactions}
}

func (p *oldPath) send(t *testing.T, ts, threadTS, text string) {
	t.Helper()
	env := plainRoomEnvelope(t, "Ev-old-"+ts, seatOpenChannel, ts, threadTS, text)
	env.TeamID = testTeamID
	processSlackEvent(p.cfg, p.aliases, nil, nil, nil, nil, env, func() {})
	dispatchInflightWG.Wait()
}

const (
	claimLineTS   = "1700000000.007100"
	claimThreadTS = "1700000000.007000"
)

// oldPathRoads are the switchboard copy's ways to ollie's session.
var oldPathRoads = []struct {
	name, thread, text string
	arrange            func(t *testing.T, p *oldPath)
}{
	{"a thread the seat posted in", claimThreadTS, "any news?", func(t *testing.T, p *oldPath) {
		p.cfg.ownThreads.record(seatOpenChannel, claimThreadTS, "ollie")
	}},
	{"a mention-only binding", "", "<@" + testBotUserID + "> any news?", func(t *testing.T, p *oldPath) {
		if err := p.cfg.mentionOnly.Set(seatOpenChannel, mentionOnlyBinding{SessionID: "ollie", Handle: "ollie"}); err != nil {
			t.Fatal(err)
		}
	}},
	{"a handle address", "", "@ollie: any news?", func(t *testing.T, p *oldPath) {
		if err := p.aliases.Set("ollie", "ollie"); err != nil {
			t.Fatal(err)
		}
	}},
}

func TestSeatClaimOldPathAndSeatCopyWakeOnce(t *testing.T) {
	for _, road := range oldPathRoads {
		for _, order := range []string{"switchboard first", "seat first", "seat first, restart between"} {
			seatFirst := order != "switchboard first"
			t.Run(road.name+", "+order, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				p := newOldPath(t, h, gc)
				road.arrange(t, p)
				ev := seatLine(seatOpenChannel, claimLineTS, road.text)
				ev.ThreadTS = road.thread
				if seatFirst {
					sendSeatLine(t, h, ollieAppID, ev)
				}
				if order == "seat first, restart between" {
					h.gw.seatLines = newSeatLineLedger() // what a restart forgets: the receipt answers
				}
				p.send(t, claimLineTS, road.thread, road.text)
				if !seatFirst {
					wantWoken(t, gc, "ollie") // the road under test does wake her
					sendSeatLine(t, h, ollieAppID, ev)
				}
				wantWoken(t, gc, "ollie")
			})
		}
	}
}

// A switchboard copy gc refused has woken nobody: the seat's own copy must.
func TestSeatClaimIsFreedWhenTheOldPathFails(t *testing.T) {
	for _, road := range oldPathRoads {
		t.Run(road.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			p := newOldPath(t, h, gc)
			road.arrange(t, p)
			// The lane retries for minutes unless the adapter is stopping: let it
			// make its one attempt.
			stopping := &atomic.Bool{}
			if road.name != "a handle address" {
				p.cfg.draining = stopping
				gc.hook = func(int) { stopping.Store(true) }
			}
			refuse := true
			gc.respStatus = func(int) int {
				if refuse {
					return http.StatusBadRequest
				}
				return http.StatusOK
			}
			p.send(t, claimLineTS, road.thread, road.text)
			refuse = false
			before := len(gc.sessionCalls())
			ev := seatLine(seatOpenChannel, claimLineTS, road.text)
			ev.ThreadTS = road.thread
			sendSeatLine(t, h, ollieAppID, ev)
			if got := len(gc.sessionCalls()) - before; got != 1 {
				t.Fatalf("the seat's own copy made %d deliveries after the switchboard's failed, want 1", got)
			}
		})
	}
}

// An app registered for direct messages only never sends a channel copy: the
// switchboard's roads to its seat stay as they were, line after line.
func TestSeatClaimLeavesASeatThatSendsNoCopyAlone(t *testing.T) {
	for _, road := range oldPathRoads {
		t.Run(road.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			p := newOldPath(t, h, gc)
			road.arrange(t, p)
			p.send(t, claimLineTS, road.thread, road.text)
			p.send(t, "1700000000.007101", road.thread, road.text)
			wantWoken(t, gc, "ollie", "ollie")
		})
	}
}

// sage's bot sits in a directory room whose row does not list her. A tag wakes
// her through the roster-drift overlay, on whichever copy comes first.
func TestSeatClaimRosterDriftOverlayAndSeatCopyWakeOnce(t *testing.T) {
	for _, seatFirst := range []bool{true, false} {
		for _, restart := range []bool{false, true} {
			name, apps := "switchboard first", []string{switchAppID, sageAppID}
			if seatFirst {
				name, apps = "seat first", []string{sageAppID, switchAppID}
			}
			if restart {
				name += ", restart between"
			}
			t.Run(name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				var probes int32
				probe := countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
				h.gw.channelMembersProbe = probe
				ev := seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID))
				sendSeatLine(t, h, apps[0], ev)
				wantWoken(t, gc, "sage")
				if restart {
					agentApps, binds, secrets := h.gw.agentApps, h.gw.dmBindStore, h.gw.secretsDir
					h.reopen(t, gc.server.URL, 8)
					setFixedClock(h)
					h.gw.agentApps, h.gw.dmBindStore, h.gw.secretsDir = agentApps, binds, secrets
					h.gw.channelMembersProbe = probe
					h.gw.hydrateDM = func(string, CompanyMessage) companyHydration {
						return companyHydration{ContextStatus: companyContextUnavailable}
					}
					h.openBarrier()
				}
				sendSeatLine(t, h, apps[1], ev)
				wantWoken(t, gc, "sage")
				for _, r := range allReceipts(t, h) {
					if !isTerminalStatus(r.Status) {
						t.Errorf("receipt %s of kind %q is left %s", r.ID, r.Kind, r.Status)
					}
				}
			})
		}
	}
}

// sage has a binding for the room and none for direct messages, and the row omits
// her. A tag wakes her through the live member list on the room's own session,
// once, whichever copy comes first: her own app's copy must not use the line up.
func TestSeatClaimOverlayOfASeatBoundToTheRoomOnly(t *testing.T) {
	for _, apps := range [][]string{{sageAppID, switchAppID}, {switchAppID, sageAppID}} {
		t.Run(apps[0]+" first", func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{
				{Agent: "ollie", Session: "ollie"}, {Agent: "riley", Session: "riley"}}})
			bf := baseBindingsFile()
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "sage", Session: "sage-room"})
			if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.bindStore.Load(h.bindPath, h.dirStore.Snapshot()); err != nil {
				t.Fatal(err)
			}
			var probes int32
			h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
			for _, app := range apps {
				sendSeatLine(t, h, app, seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID)))
			}
			wantWoken(t, gc, "sage-room")
		})
	}
}

// Both copies at the same moment: still once, and nothing is left hanging.
func TestSeatClaimHoldsUnderARace(t *testing.T) {
	for i := 0; i < 6; i++ {
		h, gc, _ := setupSeatChannel(t)
		var probes int32
		h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
		ev := seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID))
		ev.Type = "message"
		for _, app := range []string{switchAppID, sageAppID} {
			w, handled := sendSeatEvent(t, h, app, ev) // delivery runs on its own goroutine
			mustOwn(t, w, handled)
		}
		h.wait()
		h.gw.sweepOnce()
		h.wait()
		wantWoken(t, gc, "sage")
	}
}

// The seat's copy comes while the switchboard's road is still handing the line
// to gc: it waits for the outcome, and wakes the seat only if that failed.
func TestSeatClaimWaitsForARoadAtWork(t *testing.T) {
	for _, road := range oldPathRoads {
		for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
			t.Run(road.name+", "+http.StatusText(status), func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				p := newOldPath(t, h, gc)
				road.arrange(t, p)
				stopping := &atomic.Bool{}
				if road.name != "a handle address" {
					p.cfg.draining = stopping
				}
				var injections atomic.Int32
				atWork, finish := make(chan struct{}), make(chan struct{})
				isInjection := func(n int) bool {
					gc.mu.Lock()
					defer gc.mu.Unlock()
					return strings.HasSuffix(gc.calls[n].path, "/messages")
				}
				first := atomic.Int32{}
				first.Store(-1)
				gc.hook = func(n int) {
					if isInjection(n) && injections.Add(1) == 1 {
						first.Store(int32(n))
						stopping.Store(true)
						close(atWork)
						<-finish
					}
				}
				gc.respStatus = func(n int) int {
					if int32(n) == first.Load() {
						return status
					}
					return http.StatusOK
				}
				ended := make(chan struct{})
				go func() { defer close(ended); p.send(t, claimLineTS, road.thread, road.text) }()
				<-atWork
				ev := seatLine(seatOpenChannel, claimLineTS, road.text)
				ev.Type, ev.ThreadTS = "message", road.thread
				w, handled := sendSeatEvent(t, h, ollieAppID, ev)
				mustOwn(t, w, handled)
				if n := injections.Load(); n != 1 {
					t.Fatalf("%d deliveries while the first was open, want 1", n)
				}
				close(finish)
				<-ended
				h.wait()
				want := int32(1)
				if status != http.StatusOK {
					want = 2 // the refused one, then the seat's own copy
				}
				if n := injections.Load(); n != want {
					t.Fatalf("deliveries = %d, want %d", n, want)
				}
			})
		}
	}
}

// ---- the operator's commands by origin --------------------------------------

func TestSeatChannelReceiptsAreReachableByOrigin(t *testing.T) {
	h, _, _ := setupSeatChannel(t)
	ev := seatLine(seatOpenChannel, claimLineTS, "hello team")
	sendSeatLine(t, h, ollieAppID, ev)
	query := "/internal/company/receipts?origin=" + testTeamID + ":" + seatOpenChannel + ":" + claimLineTS
	if n := len(listReceiptIDs(t, h, query)); n != 1 {
		t.Fatalf("status by origin lists %d receipts of a line only the seat heard, want 1", n)
	}
	sendSeatLine(t, h, rileyAppID, ev)
	ids := listReceiptIDs(t, h, query)
	if len(ids) != 2 {
		t.Fatalf("status by origin lists %d receipts of a line two seats' apps heard, want 2", len(ids))
	}
	// An origin that names two receipts must not act on one of them in silence.
	origin := map[string]any{"origin": map[string]string{"team_id": testTeamID, "channel_id": seatOpenChannel, "ts": claimLineTS}}
	for name, handler := range map[string]http.HandlerFunc{"redact": h.gw.handleCompanyRedact, "redrive": h.gw.handleCompanyRedrive} {
		code, answer := postAdmin(t, handler, origin)
		if code != http.StatusBadRequest || !containsAll(answer, ids...) {
			t.Errorf("%s by origin = %d %s, want 400 naming both receipts", name, code, answer)
		}
	}
}

func listReceiptIDs(t *testing.T, h *companyHarness, target string) []string {
	t.Helper()
	w := httptest.NewRecorder()
	h.gw.handleCompanyReceipts(w, httptest.NewRequest(http.MethodGet, target, nil))
	var out struct {
		Receipts []struct {
			ID string `json:"id"`
		} `json:"receipts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list receipts: %d %s (%v)", w.Code, w.Body.String(), err)
	}
	ids := make([]string, 0, len(out.Receipts))
	for _, r := range out.Receipts {
		ids = append(ids, r.ID)
	}
	return ids
}

func postAdmin(t *testing.T, handler http.HandlerFunc, body any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)))
	return w.Code, w.Body.String()
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// ---- round 2 ----------------------------------------------------------------

func bindInOtherCity(t *testing.T, h *companyHarness, gc *fakeGC, agent string) {
	t.Helper()
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
		SchemaVersion: 1, DMBindings: []DMBinding{{Agent: agent, Session: agent, City: "other"}}})
	h.gw.cfg.companyCityAPIs = map[string]string{"other": gc.server.URL}
}

// The seat lives in another city. A session here that has the same name is not
// the seat: each gets the line its own road brings.
func TestSeatClaimANamesakeInThisCityIsAnotherSession(t *testing.T) {
	for _, road := range oldPathRoads {
		if road.thread != "" {
			continue // own-threads rows are matched to a seat of this city
		}
		for _, seatFirst := range []bool{true, false} {
			name := road.name + ", switchboard first"
			if seatFirst {
				name = road.name + ", seat first"
			}
			t.Run(name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				bindInOtherCity(t, h, gc, "ollie")
				p := newOldPath(t, h, gc)
				road.arrange(t, p)
				ev := seatLine(seatOpenChannel, claimLineTS, road.text)
				if seatFirst {
					sendSeatLine(t, h, ollieAppID, ev)
				}
				p.send(t, claimLineTS, "", road.text)
				if !seatFirst {
					sendSeatLine(t, h, ollieAppID, ev)
				}
				cities := map[string]int{}
				for _, c := range gc.sessionCalls() {
					cities[strings.Split(c.path, "/")[3]]++
				}
				if len(cities) != 2 || cities["other"] != 1 || cities["test-city"] != 1 {
					t.Fatalf("deliveries by city = %v, want one here and one in the other city", cities)
				}
			})
		}
	}
}

func TestSeatClaimOverlayOfASeatInAnotherCityWakesOnce(t *testing.T) {
	for _, apps := range [][]string{{switchAppID, sageAppID}, {sageAppID, switchAppID}} {
		t.Run(apps[0]+" first, restart between", func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			bindInOtherCity(t, h, gc, "sage")
			var probes int32
			h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
			ev := seatLine(testChannelID, claimLineTS, driftMention(sageBotUserID))
			sendSeatLine(t, h, apps[0], ev)
			h.gw.seatLines = newSeatLineLedger() // what a restart forgets
			sendSeatLine(t, h, apps[1], ev)
			wantWoken(t, gc, "sage")
		})
	}
}

// scriptedGC serves stub and points the gateway at it.
func scriptedGC(t *testing.T, stub *laneGCStub, h *companyHarness) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	h.gw.cfg.gcAPIBase = srv.URL
	return srv
}

func postsTo(stub *laneGCStub, session string) int {
	posts, _ := stub.snapshot()
	n := 0
	for _, p := range posts {
		if p.sessionID == session {
			n++
		}
	}
	return n
}

// In a directory room the lane is done with a session gc had no route to, and
// the receipt says so. The row omits that seat: her own app's copy is the room's
// line again and wakes nobody.
func TestSeatClaimALaneThatWokeNobodyIsNotRepeatedByTheSeatsCopy(t *testing.T) {
	h, _, _ := setupSeatChannel(t)
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "sage", AppID: sageAppID, BotUserID: sageBotUserID})
	df.Rooms[0].AmbientWake = nil // only the lane under test posts
	if err := os.WriteFile(h.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.dirStore.Load(h.dirPath); err != nil {
		t.Fatal(err)
	}
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	stub := &laneGCStub{postReplies: []gcReply{syncReceipt("r1", "no_route"), syncReceipt("r2", "delivered")}}
	scriptedGC(t, stub, h)
	withMentionOnlyLane(t, h, mentionOnlyBinding{SessionID: "sage", Handle: "sage"})
	h.gw.cfg.deliveryReceiptGate = true

	ev := seatLine(testChannelID, claimLineTS, "<@"+companyMOBotUserID+"> any news?")
	admitCompanyRoomMessage(t, h, ev)
	h.wait()
	if n := postsTo(stub, "sage"); n != 1 {
		t.Fatalf("the lane posted %d times, want the one gc had no route for", n)
	}
	sendSeatLine(t, h, sageAppID, ev)
	if n := postsTo(stub, "sage"); n != 1 {
		t.Fatalf("posts = %d, want 1: the row does not list the seat", n)
	}
}

// gc answers "pending" and says later whether the line landed. The seat's copy
// waits for that, and wakes the seat only if it did not.
func TestSeatClaimWaitsForAHeldDelivery(t *testing.T) {
	for _, tc := range []struct {
		road int
		end  string
		want int
	}{{1, "delivered", 1}, {1, "no_route", 2}, {2, "delivered", 1}, {2, "no_route", 2}} {
		t.Run(oldPathRoads[tc.road].name+", "+tc.end, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			p := newOldPath(t, h, gc)
			stub := &laneGCStub{
				postReplies: []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "delivered")},
				receiptReplies: map[string][]gcReply{"r1": {
					polledReceipt("r1", "pending", ""), polledReceipt("r1", "pending", ""), polledReceipt("r1", "concluded", tc.end)}},
			}
			srv := scriptedGC(t, stub, h)
			cfg := laneTestConfig(t, srv.URL, &botTagAlarmCapture{})
			cfg.accountID, cfg.busyReaction = testTeamID, ""
			cfg.bindingCheck, cfg.companyGateway, cfg.companySecretsDir = p.cfg.bindingCheck, h.gw, h.gw.secretsDir
			p.cfg = cfg
			oldPathRoads[tc.road].arrange(t, p)
			p.send(t, claimLineTS, "", oldPathRoads[tc.road].text)
			sendSeatEventLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, oldPathRoads[tc.road].text))
			awaitLane(t, cfg)
			h.wait()
			if n := postsTo(stub, "ollie"); n != tc.want {
				t.Fatalf("posts = %d, want %d", n, tc.want)
			}
		})
	}
}

// sendSeatEventLine hands over a seat's copy without waiting for its delivery.
func sendSeatEventLine(t *testing.T, h *companyHarness, appID string, ev slackMessageEvent) {
	t.Helper()
	ev.Type = "message"
	w, handled := sendSeatEvent(t, h, appID, ev)
	mustOwn(t, w, handled)
}

// The handle leg stands down for the seat's copy: no answer will come over the
// switchboard's road, so its hourglass goes.
func TestSeatClaimASkippedHandleAddressLeavesNoHourglass(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	p := newOldPath(t, h, gc)
	p.cfg.busyReaction = busyReactionDefault
	oldPathRoads[2].arrange(t, p)
	sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, oldPathRoads[2].text))
	p.send(t, claimLineTS, "", oldPathRoads[2].text)
	count := func(op string) int {
		p.reactions.mu.Lock()
		defer p.reactions.mu.Unlock()
		n := 0
		for _, c := range p.reactions.calls {
			if c.op == op && c.name == busyReactionDefault && c.timestamp == claimLineTS {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); count("add") != count("remove") || count("remove") == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("hourglass added %d time(s), removed %d", count("add"), count("remove"))
		}
	}
	if n := p.cfg.busyMarks.size(); n != 0 {
		t.Errorf("%d busy marks left", n)
	}
}

func TestSeatLineLedgerRemembersARoadThatWorkedLong(t *testing.T) {
	l := newSeatLineLedger()
	h, ok := l.hold("C1", "1.0", []string{"ollie"})
	if !ok {
		t.Fatal("hold refused")
	}
	h.line.at = time.Now().Add(-2 * seatLineTTL)
	l.pruned = time.Time{}
	h.leave(true)
	if woken, busy := l.take("C1", "1.0", []string{"ollie"}); !woken || busy != nil {
		t.Fatalf("take = %v, %v; want the seat known as woken", woken, busy)
	}
}

// A road that never ends must not keep a line from the seat for good.
func TestSeatLineLedgerStopsWaitingForARoadThatNeverEnds(t *testing.T) {
	l := newSeatLineLedger()
	h, _ := l.hold("C1", "1.0", []string{"ollie"})
	if _, busy := l.take("C1", "1.0", []string{"ollie"}); busy == nil {
		t.Fatal("a road at work was not waited for")
	}
	h.since = time.Now().Add(-2 * seatRoadLimit)
	if woken, busy := l.take("C1", "1.0", []string{"ollie"}); woken || busy != nil {
		t.Fatalf("take = %v, %v; want the line given to the seat", woken, busy)
	}
}

// ---- the lane of a directory room --------------------------------------------

// roomLaneRoads are the mention-only lane's ways to a seat the room omits.
var roomLaneRoads = []struct{ name, thread, text string }{
	{"a bot mention", "", "<@" + companyMOBotUserID + "> any news?"},
	{"a handle address", "", "@sage: any news?"},
	{"a thread the seat posted in", claimThreadTS, "any news?"},
}

// setupRoomLane is a directory room that omits sage, whose session has a
// mention-only binding there. The gateway is built as main.go builds it: from
// a configuration no gateway is on yet.
func setupRoomLane(t *testing.T, stub *laneGCStub) *companyHarness {
	t.Helper()
	h, _, _ := setupSeatChannel(t)
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "sage", AppID: sageAppID, BotUserID: sageBotUserID})
	df.Rooms[0].AmbientWake = nil // only the lane under test posts
	if err := os.WriteFile(h.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.dirStore.Load(h.dirPath); err != nil {
		t.Fatal(err)
	}
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	scriptedGC(t, stub, h)
	withMentionOnlyLane(t, h, mentionOnlyBinding{SessionID: "sage", Handle: "sage"})
	h.gw.cfg.ownThreads.record(testChannelID, claimThreadTS, "sage")
	h.gw.cfg.deliveryReceiptGate = true
	return h
}

func TestSeatClaimRoomLaneAndSeatCopyWakeOnce(t *testing.T) {
	for _, road := range roomLaneRoads {
		for _, seatFirst := range []bool{true, false} {
			name := road.name + ", switchboard first"
			if seatFirst {
				name = road.name + ", seat first"
			}
			t.Run(name, func(t *testing.T) {
				stub := &laneGCStub{postReplies: []gcReply{syncReceipt("r1", "delivered"), syncReceipt("r2", "delivered")}}
				h := setupRoomLane(t, stub)
				ev := seatLine(testChannelID, claimLineTS, road.text)
				ev.ThreadTS = road.thread
				if seatFirst {
					sendSeatLine(t, h, sageAppID, ev)
				}
				admitCompanyRoomMessage(t, h, ev)
				h.wait()
				if !seatFirst {
					if n := postsTo(stub, "sage"); n != 1 {
						t.Fatalf("the lane woke sage %d times, want once", n)
					}
					sendSeatLine(t, h, sageAppID, ev)
				}
				if n := postsTo(stub, "sage"); n != 1 {
					t.Fatalf("sage was woken %d times for one line, want once", n)
				}
			})
		}
	}
}

// ---- a handle address gc did not deliver --------------------------------------

// newHandleRoad is the switchboard's road for "@ollie:" as production runs it:
// receipts gated, and the hold loop owning what gc has not delivered yet. Its
// clock moves only with the returned function, which also runs one pass.
func newHandleRoad(t *testing.T, h *companyHarness, gc *fakeGC, stub *laneGCStub) (*oldPath, func(time.Duration)) {
	t.Helper()
	p := newOldPath(t, h, gc)
	cfg := recoveryTestConfig(t, scriptedGC(t, stub, h).URL)
	cfg.accountID, cfg.busyReaction = testTeamID, ""
	cfg.bindingCheck, cfg.companyGateway, cfg.companySecretsDir = p.cfg.bindingCheck, h.gw, h.gw.secretsDir
	p.cfg = cfg
	oldPathRoads[2].arrange(t, p)
	now := time.Now()
	cfg.inboundRecovery.now = func() time.Time { return now }
	return p, func(d time.Duration) {
		now = now.Add(d)
		cfg.inboundRecovery.tick(false)
	}
}

func seatReceipt(t *testing.T, h *companyHarness) *IngressReceipt {
	t.Helper()
	r, err := h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: seatOpenChannel, TS: claimLineTS, AppID: ollieAppID})
	if err != nil || r == nil {
		t.Fatalf("the seat's receipt: %v, %v", r, err)
	}
	return r
}

// gc answered 200 and had no session to deliver to: nobody has the line.
func TestSeatClaimAHandleAddressWithNoRouteLeavesTheLineToTheSeat(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	stub := &laneGCStub{postReplies: []gcReply{syncReceipt("r1", "no_route"), syncReceipt("r2", "delivered")}}
	p, _ := newHandleRoad(t, h, gc, stub)
	p.send(t, claimLineTS, "", oldPathRoads[2].text)
	if n := postsTo(stub, "ollie"); n != 1 {
		t.Fatalf("the handle address posted %d times, want the one gc had no route for", n)
	}
	sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, oldPathRoads[2].text))
	if n := postsTo(stub, "ollie"); n != 2 {
		t.Fatalf("posts = %d, want 2: the seat's own copy must wake it", n)
	}
}

// gc took a handle address and has not delivered it. The seat's copy waits for
// the end: it wakes the seat when the hold loop gives the line up, and stands
// down when the line got through after all.
func TestSeatClaimWaitsForAHeldHandleAddress(t *testing.T) {
	concluded := func(status string) map[string][]gcReply {
		return map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", status)}}
	}
	for _, tc := range []struct {
		name       string
		polls      map[string][]gcReply
		passes     int // of ten minutes; the hold loop gives up after thirty
		posts      int
		seatStatus string
	}{
		{"delivered in the end", concluded("delivered"), 1, 1, ingressStatusNoDelivery},
		{"lost, and the second try got through", concluded("failed"), 2, 2, ingressStatusNoDelivery},
		{"gc had no route in the end", concluded("no_route"), 1, 2, ingressStatusDelivered},
		{"never concluded", map[string][]gcReply{"r1": {polledReceipt("r1", "pending", "")}}, 4, 2, ingressStatusDelivered},
	} {
		for _, again := range []bool{false, true} {
			name := tc.name
			if again {
				name += ", a second switchboard copy after a restart"
			}
			t.Run(name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				stub := &laneGCStub{receiptReplies: tc.polls,
					postReplies: []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "delivered")}}
				p, pass := newHandleRoad(t, h, gc, stub)
				p.send(t, claimLineTS, "", oldPathRoads[2].text)
				if again {
					h.gw.seatLines = newSeatLineLedger()
					p.cfg.channelClaims = newEventDedupCache(eventDedupTTL)
					p.cfg.deliveredIDs = newDeliveredIDs()
					p.send(t, claimLineTS, "", oldPathRoads[2].text)
				}
				sendSeatEventLine(t, h, ollieAppID, seatLine(seatOpenChannel, claimLineTS, oldPathRoads[2].text))
				time.Sleep(50 * time.Millisecond) // time for a copy that does not wait
				if n, status := postsTo(stub, "ollie"), seatReceipt(t, h).Status; n != 1 || status != ingressStatusReceived {
					t.Fatalf("before gc's answer is known: posts = %d, the seat's copy is %s; want 1 and %s", n, status, ingressStatusReceived)
				}
				for i := 0; i < tc.passes; i++ {
					pass(10 * time.Minute)
				}
				ended := make(chan struct{})
				go func() { h.wait(); close(ended) }()
				select {
				case <-ended:
				case <-time.After(5 * time.Second):
					t.Fatal("the seat's copy still waits for a delivery that has ended")
				}
				if n, status := postsTo(stub, "ollie"), seatReceipt(t, h).Status; n != tc.posts || status != tc.seatStatus {
					t.Fatalf("posts = %d, the seat's copy is %s; want %d and %s", n, status, tc.posts, tc.seatStatus)
				}
			})
		}
	}
}
