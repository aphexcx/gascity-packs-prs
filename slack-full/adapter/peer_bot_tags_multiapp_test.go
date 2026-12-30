package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A bot's tag reaches the room's mention-only sessions whichever app's copy
// of the event arrives first (gp-00be item 4), with the thread's context
// (item 6), and a tag held over the hourly cap reaches them with the next
// admitted one (item 8). Ids and text here are invented.

const (
	multiAppSwitchboardApp  = "A0SWITCH"
	multiAppPersonaApp      = "A0PERSONA"
	multiAppPersonaBotUser  = "U0PERSONA"
	multiAppListedBotID     = "B0LISTED01"
	multiAppListedBotUserID = "U0LISTEDBOT"
	multiAppAllowlist       = `{"peers": [{"label": "partner-bot", "bot_id": "B0LISTED01"}]}`
)

func listedResolver() *stubAuthorResolver {
	return &stubAuthorResolver{
		info:    companyBotInfo{UserID: multiAppListedBotUserID, AppID: "A0LISTED", Name: "partner-bot"},
		outcome: botResolveOK,
	}
}

// appCopy is one app's copy of a bot-authored message event: the receiving
// app's id and its own bot user in authorizations.
func appCopy(t *testing.T, eventID, apiAppID, ownBotUser, channel, ts, threadTS, text, botID string) slackEventEnvelope {
	t.Helper()
	raw, err := json.Marshal(slackMessageEvent{Type: "message", Channel: channel, BotID: botID, TS: ts, ThreadTS: threadTS, Text: text})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return slackEventEnvelope{
		Type: "event_callback", EventID: eventID, APIAppID: apiAppID, Event: raw,
		Authorizations: []slackEventAuthorization{{UserID: ownBotUser, IsBot: true}},
	}
}

// multiAppConfig is laneTestConfig for a room received by a switchboard app
// and a persona app, with one listed peer.
func multiAppConfig(t *testing.T, gcURL string, alarms *botTagAlarmCapture) config {
	t.Helper()
	cfg := laneTestConfig(t, gcURL, alarms)
	cfg.peerBots = newTestPeerBotsRegistry(t, multiAppAllowlist)
	cfg.peerAuthors = listedResolver()
	cfg.slackAppID = multiAppSwitchboardApp
	return cfg
}

func (s *laneGCStub) inboundCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inbounds)
}

// The record's SEQUENCE: a listed peer tags the switchboard's bot user. The
// persona app's copy arrives first; its own bot user is not the one tagged,
// so it forwards the channel copy without the tag. The switchboard's copy
// (same channel and ts, another event id) then finds the channel copy
// delivered. The mention-only session must still get the tag, once.
func TestPeerBot_PersonaCopyFirstStillReachesMentionOnlySession(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := multiAppConfig(t, gcSrv.URL, &botTagAlarmCapture{})

	text := tagOfOurBot("please check the key")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev1", multiAppPersonaApp, multiAppPersonaBotUser, "C1", "300.004100", "", text, multiAppListedBotID), func() {})
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev2", multiAppSwitchboardApp, peerTestOwnBotUserID, "C1", "300.004100", "", text, multiAppListedBotID), func() {})
	awaitLane(t, cfg)

	if n := gc.inboundCount(); n != 1 {
		t.Fatalf("channel forwards = %d, want 1", n)
	}
	posts, _ := gc.snapshot()
	if len(posts) != 1 || posts[0].sessionID != "mayor-session" || !strings.Contains(posts[0].body, "please check the key") {
		t.Fatalf("session injections = %+v, want one carrying the tag", posts)
	}
}

// With the switchboard's bot user configured, the persona's copy sees the
// tag itself.
func TestPeerBot_ConfiguredSwitchboardIdentitySeesTagOnPersonaCopy(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := multiAppConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	cfg.companySelfBotUserID = peerTestOwnBotUserID

	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev1", multiAppPersonaApp, multiAppPersonaBotUser, "C1", "300.004200", "", tagOfOurBot("please check the key"), multiAppListedBotID), func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 || posts[0].sessionID != "mayor-session" {
		t.Fatalf("session injections = %+v, want one", posts)
	}
}

// Both copies of one unlisted bot's tag see it: they are one tag and use one
// admission of the hourly cap.
func TestPeerBot_SecondTaggedCopyDoesNotRechargeTheCap(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := multiAppConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	cfg.peerAuthors = outsideResolver()
	cfg.companySelfBotUserID = peerTestOwnBotUserID
	cfg.peerBotTags = newPeerBotTags(2, (&botTagAlarmCapture{}).send)

	text := tagOfOurBot("first")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev1", multiAppPersonaApp, multiAppPersonaBotUser, "C1", "300.004300", "", text, tagTestBotID), func() {})
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev2", multiAppSwitchboardApp, peerTestOwnBotUserID, "C1", "300.004300", "", text, tagTestBotID), func() {})
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev3", multiAppSwitchboardApp, peerTestOwnBotUserID, "C1", "300.004301", "", tagOfOurBot("second"), tagTestBotID), func() {})
	awaitLane(t, cfg)

	if n := gc.inboundCount(); n != 2 {
		t.Fatalf("channel forwards = %d, want 2: the second tag must still fit a cap of 2", n)
	}
	if n := cfg.peerContext.count("C1"); n != 0 {
		t.Fatalf("%d tag(s) held over the cap, want 0", n)
	}
	if posts, _ := gc.snapshot(); len(posts) != 2 {
		t.Fatalf("session injections = %d, want 2 (one per tag)", len(posts))
	}
}

// threadRepliesSlackStub answers conversations.replies with msgs (fail: an
// error), and every other Slack call with ok.
func threadRepliesSlackStub(t *testing.T, msgs []slackThreadMessage, fail bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/conversations.replies") {
			if fail {
				_, _ = fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(slackConversationsRepliesResp{OK: true, Messages: msgs})
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A full-mode thread reply by a listed peer that tags us: the mention-only
// session gets the thread's parent and earlier replies, as a person's tag
// gives it (slack-v0.template.md).
func TestPeerBot_ThreadTagGivesMentionOnlySessionTheThreadContext(t *testing.T) {
	withSlackAPIStub(t, threadRepliesSlackStub(t, []slackThreadMessage{
		{User: "U0PERSONA1", Text: "parent asks about the deploy window", TS: "300.005000"},
		{User: "U0PERSONA2", Text: "earlier reply about the rollback logs", TS: "300.005001"},
		{BotID: multiAppListedBotID, Text: tagOfOurBot("thread tag"), TS: "300.005002", ThreadTS: "300.005000"},
	}, false))
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := multiAppConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	cfg.threadContextCache = newThreadContextCache()

	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev1", multiAppSwitchboardApp, peerTestOwnBotUserID, "C1", "300.005002", "300.005000", tagOfOurBot("thread tag"), multiAppListedBotID), func() {})
	awaitLane(t, cfg)

	posts, _ := gc.snapshot()
	if len(posts) != 1 {
		t.Fatalf("session injections = %d, want 1", len(posts))
	}
	body := posts[0].body
	for _, want := range []string{"parent asks about the deploy window", "earlier reply about the rollback logs", "thread tag"} {
		if !strings.Contains(body, want) {
			t.Errorf("injection lacks %q:\n%s", want, body)
		}
	}
}

// The thread fetch fails: the session copy says its context is incomplete.
func TestPeerBot_ThreadTagWithFailedFetchCarriesIncompleteNotice(t *testing.T) {
	withSlackAPIStub(t, threadRepliesSlackStub(t, nil, true))
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := multiAppConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	cfg.threadContextCache = newThreadContextCache()

	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		appCopy(t, "Ev1", multiAppSwitchboardApp, peerTestOwnBotUserID, "C1", "300.005102", "300.005100", tagOfOurBot("thread tag"), multiAppListedBotID), func() {})
	awaitLane(t, cfg)

	posts, _ := gc.snapshot()
	if len(posts) != 1 || !strings.Contains(posts[0].body, strings.TrimSpace(threadContextIncompleteNotice)) {
		t.Fatalf("session injections = %+v, want one carrying the incomplete-context notice", posts)
	}
}

// Item 8, the connector's SEQUENCE: in a room with a mention-only binding,
// an unlisted bot's tag over the hourly cap is held. An hour later its next
// tag is admitted: the channel copy carries the held one, and so must the
// mention-only session's copy, in one wake.
func TestPeerBot_HeldTagReachesMentionOnlySessionWithTheNextAdmittedTag(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tags := newPeerBotTags(1, (&botTagAlarmCapture{}).send)
	tags.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	cfg.peerBotTags = tags
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	tag := func(eventID, ts, words string) {
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
			peerBotEnvelope(t, "message", eventID, "C1", ts, "", tagOfOurBot(words), tagTestBotID, ""), func() {})
		awaitLane(t, cfg)
	}
	tag("Ev1", "300.006001", "first tag")
	advance(time.Minute)
	tag("Ev2", "300.006002", "held tag over the cap")
	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("after the over-cap tag: %d injections, want 1 (no wake for a held tag)", len(posts))
	}
	advance(time.Hour)
	tag("Ev3", "300.006003", "next admitted tag")

	posts, _ := gc.snapshot()
	if len(posts) != 2 {
		t.Fatalf("injections = %d, want 2: the held tag rides the next one", len(posts))
	}
	for _, want := range []string{"held tag over the cap", "next admitted tag"} {
		if !strings.Contains(posts[1].body, want) {
			t.Errorf("second injection lacks %q:\n%s", want, posts[1].body)
		}
	}
	if gc.inboundCount() != 2 || cfg.peerContext.count("C1") != 0 {
		t.Fatalf("channel forwards = %d, held = %d; want 2 and 0", gc.inboundCount(), cfg.peerContext.count("C1"))
	}
}
