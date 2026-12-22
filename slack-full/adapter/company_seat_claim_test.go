package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// company_seat_claim_test.go: one line wakes a seat once, whichever app's copy
// comes first (gp-rhakg). The switchboard's copy can reach a seat's session on
// its own: through the roster-drift overlay of a directory room, a thread the
// seat posted in, a mention-only binding, or a handle address.

// oldPath is the switchboard's road for a channel outside the directory, wired
// to the harness's gateway and fake gc.
type oldPath struct {
	cfg     config
	aliases *handleAliasRegistry
}

func newOldPath(t *testing.T, h *companyHarness, gc *fakeGC) *oldPath {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	cfg := mentionOnlyTestConfig(t, gc.server.URL)
	cfg.accountID = testTeamID
	cfg.busyReaction = "" // its reaction runs on after the test
	cfg.bindingCheck = newBindingCheckCache()
	cfg.companyGateway = h.gw
	cfg.companySecretsDir = h.gw.secretsDir
	return &oldPath{cfg: cfg, aliases: newTestHandleAliasRegistry(t)}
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
		for _, seatFirst := range []bool{true, false} {
			name := road.name + ", switchboard first"
			if seatFirst {
				name = road.name + ", seat first"
			}
			t.Run(name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				p := newOldPath(t, h, gc)
				road.arrange(t, p)
				ev := seatLine(seatOpenChannel, claimLineTS, road.text)
				ev.ThreadTS = road.thread
				if seatFirst {
					sendSeatLine(t, h, ollieAppID, ev)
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

// A seat whose app subscribes to direct messages only never sends a copy, so
// the switchboard's roads to it stay as they were.
func TestSeatClaimLeavesASeatWithoutARegisteredAppAlone(t *testing.T) {
	for _, road := range oldPathRoads {
		t.Run(road.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			h.gw.agentApps = &agentAppsStore{}
			p := newOldPath(t, h, gc)
			road.arrange(t, p)
			p.send(t, claimLineTS, road.thread, road.text)
			wantWoken(t, gc, "ollie")
		})
	}
}

// sage's bot sits in a directory room whose row does not list her. A tag wakes
// her through the roster-drift overlay on the switchboard's copy.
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
	ev := seatLine(testChannelID, claimLineTS, "hello team")
	sendSeatLine(t, h, sageAppID, ev)
	query := "/internal/company/receipts?origin=" + testTeamID + ":" + testChannelID + ":" + claimLineTS
	if n := len(listReceiptIDs(t, h, query)); n != 1 {
		t.Fatalf("status by origin lists %d receipts of a line only the seat heard, want 1", n)
	}
	sendSeatLine(t, h, switchAppID, ev)
	ids := listReceiptIDs(t, h, query)
	if len(ids) != 2 {
		t.Fatalf("status by origin lists %d receipts of a line both apps heard, want 2", len(ids))
	}
	// An origin that names two receipts must not act on one of them in silence.
	origin := map[string]any{"origin": map[string]string{"team_id": testTeamID, "channel_id": testChannelID, "ts": claimLineTS}}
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
