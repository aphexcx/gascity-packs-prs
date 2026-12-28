package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Findings of the change's own review, round 1 (gp-00be).

// B1: the company gateway takes its copy of cfg in main. The receipt
// follow-up must be on cfg before that copy, or the company lane's held
// injection is noted to nothing and its record never settles.
func TestMainBuildsReceiptFollowUpsBeforeTheGatewayCopiesCfg(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(source)
	build := "cfg.receiptFollowUps = receiptFollowUpsFor(cfg)"
	gateway := "companyGW := newCompanyGateway(cfg,"
	if strings.Count(s, build) != 1 || strings.Count(s, gateway) != 1 {
		t.Fatalf("main.go must build the follow-ups once and the gateway once (%d, %d)", strings.Count(s, build), strings.Count(s, gateway))
	}
	if strings.Index(s, build) > strings.Index(s, gateway) {
		t.Fatal("main.go builds cfg.receiptFollowUps after newCompanyGateway copied cfg: the company lane's held injections are never followed")
	}
}

// B1, the lane itself: a company room's held injection is followed to gc's
// conclusion, and a loss removes the destination and marks the message.
func TestCompanyMentionOnly_PendingReceiptFollowedToItsEnd(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "failed")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", "failed")}},
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	g := &companyGateway{cfg: cfg}
	ts := "300.007100"
	targets := []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "mayor-session"}, reason: mentionOnlyReasonBotMention}}
	g.runMentionOnlyTargets(ReceiptOrigin{ChannelID: "C1", TS: ts},
		slackMessageEvent{Channel: "C1", TS: ts, User: "U0HUMAN01", Text: "<@" + testBotUserID + "> please look"}, "", targets, false)
	awaitLane(t, cfg)

	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", ts); ok {
		t.Fatalf("record after a concluded failure = %+v; want none", d)
	}
	if _, polls := gc.snapshot(); polls["r1"] == 0 {
		t.Fatal("the company lane's held receipt was never followed")
	}
	if n := warningsAdded(rr, "C1", ts); n != 1 {
		t.Errorf("⚠️ added %d time(s), want 1", n)
	}
}

// M1: gc's synchronous receipt says the copy did not land; the in-place
// re-dispatch is then accepted (202) and its result never arrives in the
// four immediate waits. It is re-confirmed, not posted a third time.
func TestMentionOnly_InPlaceRedispatchAcceptedUnconfirmedIsNotRepostedAgain(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies: []gcReply{syncReceipt("r1", "failed"),
			{http.StatusAccepted, `{"status":"accepted","request_id":"req-2","event_cursor":"2"}`}},
		streamDown: companyMentionOnlyConfirmRetries + 1,
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	shortRetryLadder(t)

	text := "<@" + testBotUserID + "> can you take this?"
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		botMentionEnvelope(t, "message", "Ev1", "C1", "300.007200", "", text, true), func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 2 {
		t.Fatalf("POSTs = %d, want 2: the accepted re-dispatch is asked about again, not posted again", len(posts))
	}
	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.007200"); !ok || d.Provisional {
		t.Fatalf("record = %+v (found %v), want it confirmed", d, ok)
	}
}

// M2: another copy of the origin reached the session first, without the
// held tags this copy carried. They are held again for the next
// injection instead of vanishing.
func TestPeerBot_HeldTagsSurviveAnInjectionSettledByAnotherCopy(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	held := peerContextItem{Label: "unlisted bot x", ActorID: "U0HELDBOT", Channel: "C1", TS: "300.007300", Text: "held words"}
	cfg.peerBotTags.holdForSessions(held, tagTestBotID)
	ts := "300.007301"
	key := mentionOnlyDeliveryClaimKey("mayor-session", "C1", ts)
	if proceed, _ := cfg.channelClaims.begin(key); !proceed {
		t.Fatal("fresh claim must proceed")
	}
	cfg.channelClaims.commit(key) // the other copy delivered

	in := externalInboundMessage{ProviderMessageID: ts, Conversation: conversationRef{ConversationID: "C1"},
		Actor: externalActor{ID: "U0X", DisplayName: "x", IsBot: true}, Text: "new words"}
	deliverBotTagToMentionOnly(cfg, in, nil, "", true, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 0 {
		t.Fatalf("POSTs = %d, want 0 (settled on the other copy's claim)", len(posts))
	}
	if got := cfg.peerBotTags.takeHeldForSessions("C1"); len(got) != 1 || got[0].item.TS != "300.007300" {
		t.Fatalf("held tags after a settled injection = %+v, want the held one kept", got)
	}
}

// One app already settled the first session. Only that session still
// needs the held context on the next admitted tag.
func TestPeerBot_HeldTagsFollowEachSession(t *testing.T) {
	t.Run("unchanged", func(t *testing.T) { checkHeldSession(t, "mayor-session") })
	t.Run("rebound", func(t *testing.T) {
		checkHeldSession(t, "resolved-session",
			mentionOnlyBinding{SessionID: "resolved-session", SessionName: "mayor-session", Handle: "mayor"})
	})
	t.Run("reassigned name", func(t *testing.T) {
		checkHeldSession(t, "mayor-session",
			mentionOnlyBinding{SessionID: "mayor-session", SessionName: "new-name", Handle: "new-name"},
			mentionOnlyBinding{SessionID: "other-session", SessionName: "mayor", Handle: "mayor"})
	})
}

func checkHeldSession(t *testing.T, nextID string, rebind ...mentionOnlyBinding) {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	if err := cfg.mentionOnly.Set("C1", mentionOnlyBinding{SessionID: "other-session", SessionName: "other", Handle: "other"}); err != nil {
		t.Fatal(err)
	}
	held := peerContextItem{Label: "bot", Channel: "C1", TS: "300.001000", Text: "held words"}
	cfg.peerBotTags.holdForSessions(held, tagTestBotID)
	key := mentionOnlyDeliveryClaimKey("mayor-session", "C1", "300.002000")
	if proceed, _ := cfg.channelClaims.begin(key); !proceed {
		t.Fatal("fresh claim must proceed")
	}
	cfg.channelClaims.commit(key)
	for i, ts := range []string{"300.002000", "300.003000"} {
		if i == 1 {
			for _, binding := range rebind {
				if err := cfg.mentionOnly.Set("C1", binding); err != nil {
					t.Fatal(err)
				}
			}
		}
		in := externalInboundMessage{ProviderMessageID: ts, Conversation: conversationRef{ConversationID: "C1"},
			Actor: externalActor{ID: "U0X", DisplayName: "x", IsBot: true}, Text: "new words"}
		deliverBotTagToMentionOnly(cfg, in, nil, "", true, func() {})
		awaitLane(t, cfg)
	}
	posts, _ := gc.snapshot()
	counts := map[string]int{}
	for _, p := range posts {
		if strings.Contains(p.body, held.Text) {
			counts[p.sessionID]++
		}
	}
	if len(posts) != 3 || counts[nextID] != 1 || counts["other-session"] != 1 {
		t.Fatalf("%d posts, held context per session = %v, want three posts and one copy each", len(posts), counts)
	}
}

// M3: a tag that arrives while an alarm is in flight is not in that alarm.
// After a restart the resent alarm must pay off only what it counted.
func TestPeerBotTags_ResumedAlarmPaysOffOnlyWhatItCounted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peer_bot_tag_alarms.json")
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	before := tagsWithClock(path, (&alarmRecorder{}).send, &now) // stays in flight
	before.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	before.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.3"}, tagTestBotID, tagTestLabel)

	rec := &alarmRecorder{deliver: yes()}
	after := tagsWithClock(path, rec.send, &now)
	after.resume()
	now = now.Add(time.Hour)
	after.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.4"}, tagTestBotID, tagTestLabel)
	got := rec.snapshot()
	if len(got) != 2 || got[0].Held != 1 || got[1].Held != 2 {
		t.Fatalf("alarms = %+v, want the resent one (Held=1) then one counting 100.3 and 100.4", got)
	}
}
