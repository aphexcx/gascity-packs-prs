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
