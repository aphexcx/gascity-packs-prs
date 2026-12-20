package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slack-go/slack/socketmode"
)

// company_switchboard_test.go — company mode beside a Socket Mode switchboard
// with agent identity apps on HTTP (gp-va02):
//
//  1. Liveness and the backfill keep the switchboard's identity: an agent
//     app's event changes neither the remembered app id nor the watched
//     channels, and a backfilled switchboard DM reaches the legacy path, never
//     an agent's DM gate.
//  2. A switchboard group DM falls through to the legacy room path unless a
//     registered agent app is a member of that group.
//  3. A socket envelope for an imported company room takes company admission:
//     one receipt, the app_mention twin absorbed, a redelivery absorbed, and a
//     503 at the barrier left un-acked.

const (
	sbEnvSecret   = "env-secret"
	sbBotUser     = "U0SWITCHBOT"
	sbFounder     = "U0FOUNDER1"
	sbFounderDM   = "D0FOUNDER1"
	sbGroup       = "G0MAYORGRP"
	sbAgentGroup  = "G0AGENTGRP"
	sbOllieToken  = "xoxb-ollie"
	sbRileyToken  = "xoxb-riley"
	sbOllieBotUID = "U0AAAAAA1"
)

// switchboardRig is the real events handler over a company harness, with a
// socket runner for the switchboard's copies and HMAC for everyone else's.
type switchboardRig struct {
	cfg    config
	events http.HandlerFunc
	runner *socketModeRunner
	acker  *recordingAcker
}

func newSwitchboardRig(t *testing.T, h *companyHarness, gcURL string, l *inboundLiveness, slackAppID string) *switchboardRig {
	t.Helper()
	cfg := config{
		gcAPIBase:       gcURL,
		cityName:        "test-city",
		provider:        "slack",
		accountID:       testTeamID,
		slackSigningKey: sbEnvSecret,
		slackAppID:      slackAppID,
		slackAppToken:   "xapp-1-test",
		socketMode:      socketModePolicyOn,
		dispatchSem:     make(chan struct{}, 8),
		companyGateway:  h.gw,
		eventWG:         &sync.WaitGroup{},
		eventDedup:      newEventDedupCache(eventDedupTTL),
		inboundLiveness: l,
	}
	h.gw.cfg.dispatchSem = cfg.dispatchSem
	events := handleSlackEvents(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil)
	return &switchboardRig{cfg: cfg, events: events, runner: newSocketModeRunner(cfg, events, nil, l), acker: &recordingAcker{}}
}

func sbEnvelope(t *testing.T, appID, eventID, botUser string, event map[string]any) []byte {
	t.Helper()
	env := map[string]any{
		"type":       "event_callback",
		"team_id":    testTeamID,
		"api_app_id": appID,
		"event_id":   eventID,
		"event":      event,
	}
	if botUser != "" {
		env["authorizations"] = []map[string]any{{"team_id": testTeamID, "user_id": botUser, "is_bot": true}}
	}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func sbMessage(channel, channelType, user, ts, text string) map[string]any {
	return map[string]any{"type": "message", "channel": channel, "channel_type": channelType, "user": user, "ts": ts, "text": text}
}

// eventually polls cond for up to 2 s, for asynchronous deliveries.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// socket runs one envelope down the switchboard's socket and waits for the
// legacy goroutines it started.
func (s *switchboardRig) socket(t *testing.T, envelopeID string, body []byte, retry int) socketEnvelopeOutcome {
	t.Helper()
	req := socketmode.Request{Type: socketmode.RequestTypeEventsAPI, EnvelopeID: envelopeID, Payload: body, RetryAttempt: retry}
	if retry > 0 {
		req.RetryReason = "timeout"
	}
	out := s.runner.handleEnvelope(context.Background(), s.acker, req)
	s.cfg.eventWG.Wait()
	return out
}

// signed posts one envelope over HTTP, signed with secret (an agent app's DM).
func (s *switchboardRig) signed(t *testing.T, secret string, body []byte) int {
	t.Helper()
	w := httptest.NewRecorder()
	s.events(w, signedSlackEventRequest(t, secret, body))
	s.cfg.eventWG.Wait()
	return w.Code
}

// ---- item 1: liveness and backfill keep the switchboard's identity ---------

// A founder DMs the mayor over the switchboard's socket, an agent app's DM
// arrives over HTTP, then the socket drops and the founder's next DM is only
// in history. The agent's DM changes neither the remembered identity nor the
// watched channels, and the backfilled founder DM reaches the legacy path
// (the mayor), not the agent's DM-bound session.
func TestLivenessKeepsSwitchboardIdentityBesideAgentApp(t *testing.T) {
	for _, tc := range []struct {
		name       string
		slackAppID string
	}{
		{name: "SocketOwnApp"},
		{name: "PinnedSLACK_APP_ID", slackAppID: switchAppID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _ := setupDM(t)
			base := time.Now()
			clock := &fakeClock{t: base}
			hist := newFakeHistory()
			lcfg := config{accountID: testTeamID, slackAppID: tc.slackAppID, livenessStallAfter: 10 * time.Minute, backfillMaxWindow: time.Hour}
			l := newTestLiveness(t, lcfg, hist, clock)
			rig := newSwitchboardRig(t, h, gc.server.URL, l, tc.slackAppID)
			l.deliver = deliverViaHandler(rig.events)

			first := sbEnvelope(t, switchAppID, "EvFounder1", sbBotUser, sbMessage(sbFounderDM, "im", sbFounder, tsAt(base, time.Minute), "first line"))
			if out := rig.socket(t, "env-f1", first, 0); !out.acked || out.status != http.StatusOK {
				t.Fatalf("founder DM over the socket: %+v, want acked 200", out)
			}
			waitUntil(t, func() bool { return gc.inboundCalls() == 1 })

			agent := sbEnvelope(t, ollieAppID, "EvAgentDM1", sbOllieBotUID, sbMessage(testDMChannel, "im", sbFounder, tsAt(base, 90*time.Second), "hello ollie"))
			if code := rig.signed(t, "ollie-secret", agent); code != http.StatusOK {
				t.Fatalf("agent DM status = %d, want 200", code)
			}
			h.wait()
			if got := len(gc.sessionCalls()); got != 1 {
				t.Fatalf("agent DM deliveries = %d, want 1", got)
			}

			l.mu.Lock()
			app, bot := l.apiAppID, l.botUserID
			_, agentChannel := l.channels[testDMChannel]
			_, founderChannel := l.channels[sbFounderDM]
			l.mu.Unlock()
			if app != switchAppID || bot != sbBotUser {
				t.Errorf("remembered identity after the agent DM = (%q, %q), want the switchboard's (%q, %q)", app, bot, switchAppID, sbBotUser)
			}
			if agentChannel {
				t.Errorf("the agent app's DM channel %s joined the watched channels; the switchboard's token cannot read it", testDMChannel)
			}
			if !founderChannel {
				t.Fatalf("the switchboard's DM channel %s is not watched", sbFounderDM)
			}

			// The socket drops; the founder's next DM is only in history.
			hist.byChan[sbFounderDM] = []slackHistoryMessage{histMsg(tsAt(base, 2*time.Minute), sbFounder, "are you there?")}
			clock.advance(12 * time.Minute)
			l.tick(context.Background())
			rig.cfg.eventWG.Wait()
			h.wait()

			if got := l.backfilledTotal.Load(); got != 1 {
				t.Fatalf("backfilled = %d, want 1", got)
			}
			if !eventually(func() bool { return gc.inboundCalls() == 2 }) {
				t.Errorf("legacy deliveries = %d, want 2 (the backfilled founder DM never reached the mayor)", gc.inboundCalls())
			}
			if got := len(gc.sessionCalls()); got != 1 {
				t.Errorf("deliveries to the agent's DM-bound session = %d, want 1 (the backfilled founder DM went to the agent)", got)
			}
			if r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: sbFounderDM, TS: tsAt(base, 2*time.Minute)}); r != nil {
				t.Errorf("the backfilled founder DM was admitted as an agent DM: owner=%q", r.OwnerAppID)
			}
		})
	}
}

// With SLACK_APP_ID pinned, an HTTP envelope from another unregistered app is
// not the switchboard's either: it moves neither the identity nor the channels.
func TestLivenessIgnoresOtherAppsWhenSLACKAPPIDPinned(t *testing.T) {
	h, gc, _ := setupDM(t)
	base := time.Now()
	clock := &fakeClock{t: base}
	l := newTestLiveness(t, config{accountID: testTeamID, slackAppID: switchAppID, livenessStallAfter: 10 * time.Minute, backfillMaxWindow: time.Hour}, newFakeHistory(), clock)
	rig := newSwitchboardRig(t, h, gc.server.URL, l, switchAppID)

	own := sbEnvelope(t, switchAppID, "EvOwn", sbBotUser, sbMessage("C0LEGACY01", "channel", sbFounder, tsAt(base, time.Minute), "own"))
	if code := rig.signed(t, sbEnvSecret, own); code != http.StatusOK {
		t.Fatalf("own envelope status = %d", code)
	}
	other := sbEnvelope(t, "A0OTHERAPP", "EvOther", "U0OTHERBOT", sbMessage("C0OTHER001", "channel", sbFounder, tsAt(base, 2*time.Minute), "other"))
	if code := rig.signed(t, sbEnvSecret, other); code != http.StatusOK {
		t.Fatalf("other envelope status = %d", code)
	}
	l.mu.Lock()
	app, bot := l.apiAppID, l.botUserID
	_, otherChannel := l.channels["C0OTHER001"]
	l.mu.Unlock()
	if app != switchAppID || bot != sbBotUser || otherChannel {
		t.Errorf("identity = (%q, %q), other channel watched = %v; want the switchboard's identity and no other channel", app, bot, otherChannel)
	}
}

// ---- item 2: the mayor's group DMs survive a company directory ------------

// fakeMembership answers conversations.history per (token, channel) the way
// Slack does for a bot: ok for a member, channel_not_found otherwise, and a
// scripted failure.
type fakeMembership struct {
	mu      sync.Mutex
	members map[string]map[string]bool // token -> channel -> member
	fail    atomic.Bool
	calls   []string
}

func newFakeMembership(t *testing.T) *fakeMembership {
	t.Helper()
	f := &fakeMembership{members: map[string]map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		channel := r.URL.Query().Get("channel")
		if r.URL.Path != "/conversations.history" {
			_, _ = w.Write([]byte(`{"ok":false,"error":"unknown_method"}`))
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, token+"|"+channel+"|"+r.URL.Query().Get("limit"))
		member := f.members[token][channel]
		f.mu.Unlock()
		switch {
		case f.fail.Load():
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
		case member:
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"type":"message","ts":"1.000001","user":"U0X","text":"not read"}],"has_more":true}`))
		default:
			_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	prev := slackAPIBase
	slackAPIBase = srv.URL
	t.Cleanup(func() { slackAPIBase = prev })
	return f
}

func (f *fakeMembership) set(token, channel string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.members[token] == nil {
		f.members[token] = map[string]bool{}
	}
	f.members[token][channel] = true
}

func (f *fakeMembership) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func groupMsg(channel, ts, text string) map[string]any {
	return sbMessage(channel, "mpim", sbFounder, ts, text)
}

// A rooms-only directory (no agent app registered, so none can hold a copy
// of any group DM): the switchboard's group DM reaches the legacy room path.
func TestMpimSwitchboardCopyBesideRoomsOnlyDirectoryReachesLegacy(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 8)
	h.openBarrier()
	probe := newFakeMembership(t)
	rig := newSwitchboardRig(t, h, gc.server.URL, nil, "")

	ts := "1700000000.002001"
	out := rig.socket(t, "env-g1", sbEnvelope(t, switchAppID, "EvGroup1", sbBotUser, groupMsg(sbGroup, ts, "mayor, a word")), 0)
	if !out.acked || out.status != http.StatusOK {
		t.Fatalf("group DM over the socket: %+v, want acked 200", out)
	}
	if !eventually(func() bool { return gc.inboundCalls() == 1 }) {
		t.Errorf("legacy deliveries = %d, want 1 (the mayor's group DM was dropped)", gc.inboundCalls())
	}
	if r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: sbGroup, TS: ts}); r != nil {
		t.Errorf("the switchboard's group DM created a company receipt %+v", r)
	}
	if calls := probe.callList(); len(calls) != 0 {
		t.Errorf("membership reads = %v, want none (no agent app can hold a copy)", calls)
	}
}

// Registered agent apps beside the switchboard, but none is in this group:
// one membership read per agent app that holds a token (riley has none), then
// the group DM reaches the legacy room path, and the next one needs no read.
func TestMpimSwitchboardCopyWithoutAgentMemberReachesLegacy(t *testing.T) {
	h, gc, _, _ := setupMpim(t)
	probe := newFakeMembership(t)
	probe.set(sbOllieToken, sbAgentGroup) // ollie is in another group only
	rig := newSwitchboardRig(t, h, gc.server.URL, nil, "")

	for i, ts := range []string{"1700000000.002101", "1700000000.002102"} {
		out := rig.socket(t, "env-"+ts, sbEnvelope(t, switchAppID, "Ev"+ts, sbBotUser, groupMsg(sbGroup, ts, "mayor only")), 0)
		if !out.acked || out.status != http.StatusOK {
			t.Fatalf("group DM %d over the socket: %+v, want acked 200", i, out)
		}
		want := i + 1
		if !eventually(func() bool { return gc.inboundCalls() == want }) {
			t.Errorf("after group DM %d: legacy deliveries = %d, want %d (the mayor's group DM was dropped)", i, gc.inboundCalls(), want)
		}
		if r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: sbGroup, TS: ts}); r != nil {
			t.Errorf("group DM %d created a company receipt", i)
		}
	}
	if got := len(gc.sessionCalls()); got != 0 {
		t.Errorf("company deliveries = %d, want 0", got)
	}
	calls := probe.callList()
	if len(calls) != 1 || calls[0] != sbOllieToken+"|"+sbGroup+"|1" {
		t.Errorf("membership reads = %v, want one read of %s with ollie's token, limit 1", calls, sbGroup)
	}
}

// Agent apps in the group: the switchboard's copy is absorbed (no receipt, no
// legacy), the member apps' copies admit once, and each mentioned agent gets
// one delivery — whichever copy arrives first.
func TestMpimSwitchboardCopyWithAgentMemberAbsorbedOneDeliveryPerTarget(t *testing.T) {
	for _, order := range []string{"SwitchboardFirst", "AgentFirst"} {
		t.Run(order, func(t *testing.T) {
			h, gc, _, _ := setupMpim(t)
			if err := os.WriteFile(filepath.Join(h.gw.secretsDir, "bot-token-riley.txt"), []byte(sbRileyToken), 0o600); err != nil {
				t.Fatal(err)
			}
			probe := newFakeMembership(t)
			probe.set(sbOllieToken, sbAgentGroup)
			probe.set(sbRileyToken, sbAgentGroup)
			rig := newSwitchboardRig(t, h, gc.server.URL, nil, "")

			ts := "1700000000.002201"
			ev := groupMsg(sbAgentGroup, ts, "<@U0AAAAAA1> <@U0AAAAAA2> both of you")
			sb := func() {
				out := rig.socket(t, "env-"+order, sbEnvelope(t, switchAppID, "EvSB"+order, sbBotUser, ev), 0)
				if !out.acked || out.status != http.StatusOK {
					t.Fatalf("switchboard copy: %+v, want acked 200", out)
				}
			}
			agents := func() {
				if code := rig.signed(t, "riley-secret", sbEnvelope(t, rileyAppID, "EvRiley"+order, "U0AAAAAA2", ev)); code != http.StatusOK {
					t.Fatalf("riley copy status = %d", code)
				}
				if code := rig.signed(t, "ollie-secret", sbEnvelope(t, ollieAppID, "EvOllie"+order, sbOllieBotUID, ev)); code != http.StatusOK {
					t.Fatalf("ollie copy status = %d", code)
				}
			}
			if order == "SwitchboardFirst" {
				sb()
				agents()
			} else {
				agents()
				sb()
			}
			h.wait()
			rig.cfg.eventWG.Wait()

			mr, err := h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: sbAgentGroup, TS: ts})
			if err != nil || mr == nil {
				t.Fatalf("group receipt = %v, %v; want one", mr, err)
			}
			if mr.OwnerAppID != rileyAppID {
				t.Errorf("admission owner = %q, want riley (first member copy)", mr.OwnerAppID)
			}
			// ollie is homed, riley is not: one delivery, to ollie's session.
			calls := gc.sessionCalls()
			if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie/") {
				t.Errorf("deliveries = %+v, want exactly one to ollie", calls)
			}
			if got := gc.inboundCalls(); got != 0 {
				t.Errorf("legacy deliveries = %d, want 0 (the switchboard's copy must be absorbed)", got)
			}
			if order == "AgentFirst" {
				if calls := probe.callList(); len(calls) != 0 {
					t.Errorf("membership reads = %v, want none (the member copies already proved membership)", calls)
				}
			}
		})
	}
}

// A membership read that fails decides nothing: the switchboard's copy is
// refused 503 (left un-acked on the socket, so Slack redelivers), never
// dropped and never delivered twice; the redelivery after Slack recovers
// reaches the legacy room path once.
func TestMpimSwitchboardCopyMembershipReadFailureRetries(t *testing.T) {
	h, gc, _, _ := setupMpim(t)
	probe := newFakeMembership(t)
	probe.fail.Store(true)
	rig := newSwitchboardRig(t, h, gc.server.URL, nil, "")

	ts := "1700000000.002301"
	body := sbEnvelope(t, switchAppID, "EvRetry", sbBotUser, groupMsg(sbGroup, ts, "mayor?"))
	out := rig.socket(t, "env-r0", body, 0)
	if out.acked || out.status != http.StatusServiceUnavailable {
		t.Fatalf("group DM while Slack fails: %+v, want un-acked 503", out)
	}
	if got := gc.inboundCalls(); got != 0 {
		t.Fatalf("legacy deliveries while undecided = %d, want 0", got)
	}

	probe.fail.Store(false)
	out = rig.socket(t, "env-r1", body, 1)
	if !out.acked || out.status != http.StatusOK {
		t.Fatalf("redelivery: %+v, want acked 200", out)
	}
	eventually(func() bool { return gc.inboundCalls() == 1 })
	time.Sleep(100 * time.Millisecond)
	if got := gc.inboundCalls(); got != 1 {
		t.Errorf("legacy deliveries = %d, want 1", got)
	}
}

// ---- item 3: company rooms on a Socket Mode switchboard -------------------

// A socket envelope for an imported room takes company admission exactly as
// an HTTP one: one receipt and one delivery to the bound session; its
// app_mention twin creates nothing; a redelivery (retry_attempt) is absorbed;
// and a 503 at the startup barrier leaves the envelope un-acked until Slack
// redelivers it.
func TestSocketCompanyRoomAdmission(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 8)
	rig := newSwitchboardRig(t, h, gc.server.URL, nil, "")

	// Barrier closed (startup recovery not done): 503, un-acked, no receipt.
	ts := "1700000000.003001"
	msg := sbMessage(testChannelID, "channel", "U0HUMAN01", ts, "hello team")
	body := sbEnvelope(t, switchAppID, "EvRoom1", sbBotUser, msg)
	out := rig.socket(t, "env-room-0", body, 0)
	if out.acked || out.status != http.StatusServiceUnavailable {
		t.Fatalf("room envelope at a closed barrier: %+v, want un-acked 503", out)
	}
	if got := rig.runner.envelopesUnacked.Load(); got != 1 {
		t.Errorf("envelopesUnacked = %d, want 1", got)
	}
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts}
	if r, _ := h.receipts.Get(origin); r != nil {
		t.Fatalf("receipt at a closed barrier: %+v", r)
	}

	// Slack redelivers once the barrier is open: one receipt, one delivery.
	h.openBarrier()
	out = rig.socket(t, "env-room-1", body, 1)
	if !out.acked || out.status != http.StatusOK {
		t.Fatalf("redelivered room envelope: %+v, want acked 200", out)
	}
	h.wait()
	r, _ := h.receipts.Get(origin)
	if r == nil || r.RetryNum != 1 {
		t.Fatalf("receipt = %+v, want one admitted from retry_attempt 1", r)
	}
	calls := gc.sessionCalls()
	if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie-main/") {
		t.Fatalf("deliveries = %+v, want one to the bound session ollie-main", calls)
	}

	// The app_mention twin: acked, no receipt of its own, no delivery.
	mention := map[string]any{"type": "app_mention", "channel": testChannelID, "user": "U0HUMAN01", "ts": ts, "text": "<@" + sbBotUser + "> hello team"}
	out = rig.socket(t, "env-room-2", sbEnvelope(t, switchAppID, "EvRoom1Mention", sbBotUser, mention), 0)
	if !out.acked || out.status != http.StatusOK {
		t.Fatalf("app_mention twin: %+v, want acked 200", out)
	}
	// A further redelivery of the message: absorbed.
	out = rig.socket(t, "env-room-3", body, 2)
	if !out.acked || out.status != http.StatusOK {
		t.Fatalf("second redelivery: %+v, want acked 200", out)
	}
	h.wait()
	if got := len(gc.sessionCalls()); got != 1 {
		t.Errorf("deliveries after the twin and a redelivery = %d, want 1", got)
	}
	if got := gc.inboundCalls(); got != 0 {
		t.Errorf("legacy deliveries = %d, want 0", got)
	}
	if r2, _ := h.receipts.Get(origin); r2 == nil || r2.ID != r.ID || r2.EventID != "EvRoom1" {
		t.Errorf("receipt after the twin = %+v, want the original", r2)
	}
	if acks := rig.acker.acks(); len(acks) != 3 {
		t.Errorf("acks = %d, want 3 (every envelope but the 503)", len(acks))
	}
}

// ---- the backfill beside a seat app's group DM -----------------------------

// seatGroupRig is a group DM of a founder, the switchboard's bot and ollie's
// own app (a registered agent app joined to the directory agent ollie, its
// token held), on the real events handler with the liveness tracker on a
// fake clock and a fake history. Line one reaches both apps live: the
// switchboard's copy over the socket (absorbed beside a member agent app) and
// ollie's over HTTP (one delivery to ollie's session). The group is then one
// of the switchboard's watched channels.
type seatGroupRig struct {
	*switchboardRig
	h     *companyHarness
	gc    *fakeGC
	l     *inboundLiveness
	lcfg  config
	clock *fakeClock
	hist  *fakeHistory
	base  time.Time
}

const seatLineTwo = "<@U0AAAAAA1> line two"

func newSeatGroupRig(t *testing.T) *seatGroupRig {
	t.Helper()
	h, gc, _, _ := setupMpim(t)
	probe := newFakeMembership(t)
	probe.set(sbOllieToken, sbAgentGroup)
	base := time.Now()
	clock := &fakeClock{t: base}
	hist := newFakeHistory()
	lcfg := config{accountID: testTeamID, livenessStallAfter: 10 * time.Minute, backfillMaxWindow: time.Hour, livenessStatePath: filepath.Join(t.TempDir(), "inbound_liveness.json")}
	l := newTestLiveness(t, lcfg, hist, clock)
	rig := newSwitchboardRig(t, h, gc.server.URL, l, "")
	l.deliver = deliverViaHandler(rig.events)
	s := &seatGroupRig{switchboardRig: rig, h: h, gc: gc, l: l, lcfg: lcfg, clock: clock, hist: hist, base: base}

	one := groupMsg(sbAgentGroup, s.ts(1), "<@U0AAAAAA1> line one")
	if out := rig.socket(t, "env-seat-1", sbEnvelope(t, switchAppID, "EvSeatSB1", sbBotUser, one), 0); !out.acked || out.status != http.StatusOK {
		t.Fatalf("line one over the socket: %+v, want acked 200", out)
	}
	if code := rig.signed(t, "ollie-secret", sbEnvelope(t, ollieAppID, "EvSeatOllie1", sbOllieBotUID, one)); code != http.StatusOK {
		t.Fatalf("ollie's copy of line one: status %d", code)
	}
	h.wait()
	if got, legacy := len(gc.sessionCalls()), gc.inboundCalls(); got != 1 || legacy != 0 {
		t.Fatalf("line one: seat deliveries %d, legacy %d; want 1 and 0", got, legacy)
	}
	l.mu.Lock()
	_, watched := l.channels[sbAgentGroup]
	l.mu.Unlock()
	if !watched {
		t.Fatalf("the group %s is not watched after the switchboard's own copy", sbAgentGroup)
	}
	return s
}

// ts is line n's ts: n minutes after the start.
func (s *seatGroupRig) ts(n int) string { return tsAt(s.base, time.Duration(n)*time.Minute) }

// ollieLineTwo delivers ollie's own copy of line two over HTTP.
func (s *seatGroupRig) ollieLineTwo(t *testing.T, eventID string) {
	t.Helper()
	ev := groupMsg(sbAgentGroup, s.ts(2), seatLineTwo)
	if code := s.signed(t, "ollie-secret", sbEnvelope(t, ollieAppID, eventID, sbOllieBotUID, ev)); code != http.StatusOK {
		t.Fatalf("ollie's copy of line two: status %d", code)
	}
	s.h.wait()
}

// historyHolds puts lines one and two in the group's history: what the
// switchboard's token reads at the next probe.
func (s *seatGroupRig) historyHolds() {
	s.hist.mu.Lock()
	s.hist.byChan[sbAgentGroup] = []slackHistoryMessage{histMsg(s.ts(1), sbFounder, "<@U0AAAAAA1> line one"), histMsg(s.ts(2), sbFounder, seatLineTwo)}
	s.hist.mu.Unlock()
}

// tick advances the clock and runs the watchdog, then waits for what it
// started.
func (s *seatGroupRig) tick(d time.Duration) {
	s.clock.advance(d)
	s.l.tick(context.Background())
	s.cfg.eventWG.Wait()
	s.h.wait()
}

func (s *seatGroupRig) pending() []string {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	ch := s.l.channels[sbAgentGroup]
	if ch == nil {
		return nil
	}
	return append([]string(nil), ch.PendingTS...)
}

// After the switchboard misses a line of a group DM that holds a seat's own
// app, the line is delivered once: the seat's copy delivers it and the
// backfill does not hand it to the legacy room path as well, after a failed
// replay and across a restart too; when the replay comes first, the seat's
// late copy is dropped. The seat app's copy moves neither the switchboard's
// identity, its live clock nor its watched channels.
func TestBackfillBesideSeatAppGroupLine(t *testing.T) {
	t.Run("SeatCopyThenProbe", func(t *testing.T) {
		s := newSeatGroupRig(t)
		s.l.mu.Lock()
		lastLive := s.l.lastInboundAt
		s.l.mu.Unlock()

		// The switchboard's copy of line two never arrives; ollie's does.
		s.clock.advance(time.Minute)
		s.ollieLineTwo(t, "EvSeatOllie2")
		if got := len(s.gc.sessionCalls()); got != 2 {
			t.Fatalf("seat deliveries after ollie's copy of line two = %d, want 2", got)
		}
		// A line of a group the switchboard is not in.
		other := groupMsg("G0SEATONLY", tsAt(s.base, 150*time.Second), "seats only")
		if code := s.signed(t, "ollie-secret", sbEnvelope(t, ollieAppID, "EvSeatOnly", sbOllieBotUID, other)); code != http.StatusOK {
			t.Fatalf("ollie's line in another group: status %d", code)
		}
		s.h.wait()
		s.l.mu.Lock()
		app, bot, live := s.l.apiAppID, s.l.botUserID, s.l.lastInboundAt
		_, seatOnly := s.l.channels["G0SEATONLY"]
		s.l.mu.Unlock()
		if app != switchAppID || bot != sbBotUser {
			t.Errorf("remembered identity after ollie's group lines = (%q, %q), want the switchboard's (%q, %q)", app, bot, switchAppID, sbBotUser)
		}
		if !live.Equal(lastLive) {
			t.Errorf("the live clock moved on ollie's copy: %s, want %s", live, lastLive)
		}
		if seatOnly {
			t.Error("ollie's group G0SEATONLY joined the watched channels; the switchboard's token cannot read it")
		}

		s.historyHolds()
		s.tick(12 * time.Minute)
		if got := s.l.backfilledTotal.Load(); got != 0 {
			t.Errorf("backfilled = %d, want 0 (ollie's copy already delivered line two)", got)
		}
		time.Sleep(100 * time.Millisecond)
		if got := s.gc.inboundCalls(); got != 0 {
			t.Errorf("legacy deliveries = %d, want 0 (line two was replayed to the legacy room path as well)", got)
		}
		if got := len(s.gc.sessionCalls()); got != 2 {
			t.Errorf("seat deliveries = %d, want 2 (one per line)", got)
		}
	})

	t.Run("ProbeThenLateSeatCopy", func(t *testing.T) {
		s := newSeatGroupRig(t)
		// Neither copy of line two arrives before the probe (an adapter
		// restart: Slack retries ollie's copy later).
		s.historyHolds()
		s.tick(12 * time.Minute)
		if got := s.l.backfilledTotal.Load(); got != 1 {
			t.Fatalf("backfilled = %d, want 1 (no copy of line two had arrived)", got)
		}
		if !eventually(func() bool { return s.gc.inboundCalls() == 1 }) {
			t.Fatalf("legacy deliveries = %d, want 1 (the replay of line two)", s.gc.inboundCalls())
		}
		// Slack's retry of ollie's copy lands after the replay: dropped as
		// already delivered, as the switchboard's own late copy is. The line
		// went once, by the legacy room path.
		s.ollieLineTwo(t, "EvSeatOllie2Late")
		time.Sleep(100 * time.Millisecond)
		if seat, legacy := len(s.gc.sessionCalls())-1, s.gc.inboundCalls(); seat != 0 || legacy != 1 {
			t.Errorf("deliveries of line two: seat %d, legacy %d; want 0 and 1 (exactly once, by the replay)", seat, legacy)
		}
	})

	t.Run("SeatCopyThenRestart", func(t *testing.T) {
		s := newSeatGroupRig(t)
		s.clock.advance(time.Minute)
		s.ollieLineTwo(t, "EvSeatOllie2BeforeRestart")
		s.l.saveState()

		// The adapter restarts before any probe: a new tracker from the
		// state file, and its startup probe.
		s.historyHolds()
		s.clock.advance(time.Minute)
		l2 := newTestLiveness(t, s.lcfg, s.hist, s.clock)
		rig2 := newSwitchboardRig(t, s.h, s.gc.server.URL, l2, "")
		l2.deliver = deliverViaHandler(rig2.events)
		l2.probe(context.Background(), probeModeReconnect, "startup (persisted watermarks)")
		rig2.cfg.eventWG.Wait()
		s.h.wait()
		if got := l2.backfilledTotal.Load(); got != 0 {
			t.Errorf("backfilled after the restart = %d, want 0 (ollie's copy already delivered line two)", got)
		}
		time.Sleep(100 * time.Millisecond)
		if got := s.gc.inboundCalls(); got != 0 {
			t.Errorf("legacy deliveries = %d, want 0 (line two was replayed to the legacy room path after the restart)", got)
		}
		if got := len(s.gc.sessionCalls()); got != 2 {
			t.Errorf("seat deliveries = %d, want 2 (one per line)", got)
		}
	})

	t.Run("FailedReplayThenSeatCopy", func(t *testing.T) {
		s := newSeatGroupRig(t)
		real := s.l.deliver
		var fail atomic.Bool
		fail.Store(true)
		s.l.deliver = func(ctx context.Context, env slackEventEnvelope) backfillDelivery {
			if fail.Load() {
				return backfillDelivery{status: http.StatusServiceUnavailable}
			}
			return real(ctx, env)
		}
		s.historyHolds()
		s.tick(12 * time.Minute)
		if p := s.pending(); len(p) != 1 || p[0] != s.ts(2) {
			t.Fatalf("held replays after the failed replay = %v, want line two's %s", p, s.ts(2))
		}
		fail.Store(false)

		// Ollie's copy of line two lands: the line is delivered, and the
		// replay held for it is released.
		s.ollieLineTwo(t, "EvSeatOllie2AfterFail")
		if got := len(s.gc.sessionCalls()); got != 2 {
			t.Fatalf("seat deliveries after ollie's copy of line two = %d, want 2", got)
		}
		if p := s.pending(); len(p) != 0 {
			t.Errorf("held replays after ollie's copy landed = %v, want none", p)
		}
		s.tick(3 * time.Minute)
		time.Sleep(100 * time.Millisecond)
		if got := s.gc.inboundCalls(); got != 0 {
			t.Errorf("legacy deliveries = %d, want 0 (the held replay of line two went out after ollie's copy delivered it)", got)
		}
		if p := s.pending(); len(p) != 0 {
			t.Errorf("held replays after the retry probe = %v, want none", p)
		}
	})
}

// Guards: a missed group-DM line beside which the switchboard's own copy is
// not absorbed is still replayed to the legacy room path once: a group with
// no agent app in it; a group whose registered agent app joins no directory
// agent (its copy admits nothing); and a group whose agent app joins one but
// has no bot token (the switchboard's copy goes to legacy beside it, so the
// replay does too).
func TestBackfillReplaysGroupLineNoSeatAppDelivered(t *testing.T) {
	for _, tc := range []struct {
		name     string
		appID    string // "" = no agent app copy at all
		secret   string
		botUser  string
		register bool // add the app to the registry (not a directory agent)
	}{
		{name: "NoAgentAppInGroup"},
		{name: "UnjoinedAgentApp", appID: "A0AAAAAA9", secret: "unjoined-secret", botUser: "U0AAAAAA9", register: true},
		{name: "TokenlessAgentApp", appID: rileyAppID, secret: "riley-secret", botUser: "U0AAAAAA2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _, _ := setupMpim(t)
			if tc.register {
				f := baseAgentAppsFile()
				f.AgentApps = append(f.AgentApps, AgentApp{TeamID: testTeamID, APIAppID: tc.appID, SigningSecret: tc.secret})
				h.gw.agentApps = loadAgentAppsStore(t, h, f)
			}
			probe := newFakeMembership(t)
			probe.set(sbOllieToken, sbAgentGroup) // ollie is in another group only
			base := time.Now()
			clock := &fakeClock{t: base}
			hist := newFakeHistory()
			l := newTestLiveness(t, config{accountID: testTeamID, livenessStallAfter: 10 * time.Minute, backfillMaxWindow: time.Hour}, hist, clock)
			rig := newSwitchboardRig(t, h, gc.server.URL, l, "")
			l.deliver = deliverViaHandler(rig.events)

			one := groupMsg(sbGroup, tsAt(base, time.Minute), "line one")
			if out := rig.socket(t, "env-g-1", sbEnvelope(t, switchAppID, "EvGSB1", sbBotUser, one), 0); !out.acked || out.status != http.StatusOK {
				t.Fatalf("line one over the socket: %+v, want acked 200", out)
			}
			if !eventually(func() bool { return gc.inboundCalls() == 1 }) {
				t.Fatalf("legacy deliveries after line one = %d, want 1", gc.inboundCalls())
			}
			two := groupMsg(sbGroup, tsAt(base, 2*time.Minute), "line two")
			if tc.appID != "" {
				for i, ev := range []map[string]any{one, two} {
					if code := rig.signed(t, tc.secret, sbEnvelope(t, tc.appID, "EvAgent"+string(rune('1'+i)), tc.botUser, ev)); code != http.StatusOK {
						t.Fatalf("the agent app's copy of line %d: status %d", i+1, code)
					}
				}
				h.wait()
			}

			// The switchboard's copy of line two never arrives.
			hist.byChan[sbGroup] = []slackHistoryMessage{histMsg(tsAt(base, time.Minute), sbFounder, "line one"), histMsg(tsAt(base, 2*time.Minute), sbFounder, "line two")}
			clock.advance(12 * time.Minute)
			l.tick(context.Background())
			rig.cfg.eventWG.Wait()
			h.wait()
			if got := l.backfilledTotal.Load(); got != 1 {
				t.Errorf("backfilled = %d, want 1", got)
			}
			if !eventually(func() bool { return gc.inboundCalls() == 2 }) {
				t.Errorf("legacy deliveries = %d, want 2 (line two was not replayed)", gc.inboundCalls())
			}
			time.Sleep(100 * time.Millisecond)
			if got := gc.inboundCalls(); got != 2 {
				t.Errorf("legacy deliveries = %d, want 2 (one per line)", got)
			}
			if got := len(gc.sessionCalls()); got != 0 {
				t.Errorf("seat deliveries = %d, want 0", got)
			}
		})
	}
}
