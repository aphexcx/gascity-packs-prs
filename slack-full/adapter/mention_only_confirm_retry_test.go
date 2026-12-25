package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// gc accepted a mention-only injection (202) and the event stream could not
// say how it ended. The request may still deliver, and gc's session message
// carries no replay key, so a second POST can give the session the line
// twice (gp-00be item 2). The lane asks about the accepted request again and
// posts again only after gc says it failed.

func (s *laneGCStub) streamCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams
}

// The record's SEQUENCE: gc accepts the injection; the event stream answers
// 503 to the four immediate waits, then carries the request's delivered
// result. One POST, one confirmed record.
func TestMentionOnly_InterruptedConfirmationReconfirmsNotReposts(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{streamDown: companyMentionOnlyConfirmRetries + 1}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	shortRetryLadder(t)

	text := "<@" + testBotUserID + "> can you take this?"
	env := botMentionEnvelope(t, "message", "Ev1", "C1", "300.002100", "", text, true)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1: an accepted request is re-confirmed, not posted again", len(posts))
	}
	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.002100")
	if !ok || d.Provisional {
		t.Fatalf("record = %+v (found %v), want it confirmed once gc's result arrived", d, ok)
	}
	if n := warningsAdded(rr, "C1", "300.002100"); n != 0 {
		t.Errorf("⚠️ added %d time(s) to a delivered injection", n)
	}
}

// A four-minute timeout ends gc's wait, but a late delivery is possible.
func TestMentionOnly_SessionTimeoutDoesNotRepost(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	event := strings.Replace(streamFailed(1), `"message_failed"`, `"timeout"`, 1)
	event = strings.Replace(event, "nudge: preserved draft deferred delivery: target \\\"s\\\" composer is unreadable", "session.message timed out after 4m0s", 1)
	gc := &laneGCStub{streamReplies: []gcReply{{http.StatusOK, event}}}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	shortRetryLadder(t)
	ts := "300.009100"
	env := botMentionEnvelope(t, "message", "Ev1", "C1", ts, "", "<@"+testBotUserID+"> please check", true)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Errorf("POSTs = %d, want only the accepted request", len(posts))
	}
	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", ts); !ok || !d.Provisional {
		t.Fatalf("timed-out request should remain provisional, found=%v record=%+v", ok, d)
	}
}

// gc concludes the accepted request failed: that is definite, and the next
// rung posts once.
func TestMentionOnly_DefiniteFailureAfterAcceptanceRepostsOnce(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{streamFail: map[int]bool{1: true}}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	shortRetryLadder(t)

	text := "<@" + testBotUserID + "> can you take this?"
	env := botMentionEnvelope(t, "message", "Ev1", "C1", "300.002200", "", text, true)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 2 {
		t.Fatalf("POSTs = %d, want 2: one after gc's failed result", len(posts))
	}
	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.002200")
	if !ok || d.Provisional {
		t.Fatalf("record = %+v (found %v), want it confirmed", d, ok)
	}
}

// D2: a 202 whose body names no request has nothing to ask about. gc took
// the injection, so it is not posted again; the ⚠️ and the bot's alarm say
// the state is unknown, and the record stays provisional.
func TestPeerBot_UndecodableAcceptanceIsNotReposted(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{postReplies: []gcReply{{http.StatusAccepted, "not json"}}}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)
	shortRetryLadder(t)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.002300", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1", len(posts))
	}
	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.002300"); !ok || !d.Provisional {
		t.Fatalf("record = %+v (found %v), want it provisional", d, ok)
	}
	if n := warningsAdded(rr, "C1", "300.002300"); n != 1 {
		t.Errorf("⚠️ added %d time(s), want 1", n)
	}
	if n := lostAlarms(alarms); n != 1 {
		t.Errorf("lost-tag alarms = %d, want 1: %+v", n, alarms.snapshot())
	}
}

// The stream never answers: after ten minutes the injection is still
// unknown. No second copy; ⚠️, one alarm, a provisional record.
func TestPeerBot_UnconfirmedAtLadderEndIsNotRepostedAndAlarms(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{streamDownAlways: true}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)
	shortRetryLadder(t)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.002400", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1", len(posts))
	}
	if rounds := gc.streamCount() / (companyMentionOnlyConfirmRetries + 1); rounds < 20 {
		t.Errorf("gc was asked in %d rounds, want one at least every 30 seconds for ten minutes", rounds)
	}
	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.002400"); !ok || !d.Provisional {
		t.Fatalf("record = %+v (found %v), want it provisional", d, ok)
	}
	if n := warningsAdded(rr, "C1", "300.002400"); n != 1 {
		t.Errorf("⚠️ added %d time(s), want 1", n)
	}
	if n := lostAlarms(alarms); n != 1 {
		t.Errorf("lost-tag alarms = %d, want 1: %+v", n, alarms.snapshot())
	}
}

// D4: while an accepted request is unconfirmed its claim stays held, so the
// app_mention twin waits for the answer instead of posting a second copy.
func TestMentionOnly_TwinWaitsWhileAcceptanceUnconfirmed(t *testing.T) {
	logs := captureLogs(t)
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{streamDown: companyMentionOnlyConfirmRetries + 1}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{300 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })

	text := "<@" + testBotUserID + "> can you take this?"
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		botMentionEnvelope(t, "message", "Ev1", "C1", "300.002500", "", text, true), func() {})
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil,
		botMentionEnvelope(t, "app_mention", "Ev2", "C1", "300.002500", "", text, true), func() {})
	awaitLane(t, cfg)

	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1: the twin must wait on the held claim", len(posts))
	}
	if !strings.Contains(logs.String(), "ts=300.002500 already delivered by same-ts twin — skipped") {
		t.Errorf("the twin did not settle on the confirmed claim:\n%s", logs)
	}
}
