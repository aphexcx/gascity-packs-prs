package main

import (
	"net/http/httptest"
	"testing"
	"time"
)

// A mention written during a restart in a mention-only room the adapter knows
// wakes the room's session. The replay runs before the first live event, which
// is where the adapter used to learn its own bot user from: the mention came
// in as an ordinary line, woke nobody and counted as delivered.
func TestAMentionMissedDuringARestartWakesTheMentionOnlySession(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.say("CKNOWN", tsAt(now, -5*time.Minute), "U1", "<@UBOT> can you take this?")
	gc := &mentionOnlyGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)

	cfg := mentionOnlyTestConfig(t, gcSrv.URL)
	cfg.dispatchSem = make(chan struct{}, 4)
	cfg.eventDedup = newEventDedupCache(eventDedupTTL) // the replay waits for the line to reach its session
	if err := cfg.mentionOnly.Set("CKNOWN", mentionOnlyBinding{SessionID: "mayor-session", SessionName: "mayor", Handle: "mayor"}); err != nil {
		t.Fatal(err)
	}
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newSlackHistoryClient("xoxb-made-up"))
	cfg.inboundLiveness = l
	l.deliver = deliverViaHandler(handleSlackEvents(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil))
	l.probe(t.Context(), probeModeReconnect, "startup (persisted watermarks)")

	if n := l.backfilledTotal.Load(); n != 1 {
		t.Fatalf("%d lines replayed, want 1", n)
	}
	if _, woken := gc.snapshot(); len(woken) != 1 || woken[0].sessionID != "mayor-session" {
		t.Errorf("sessions woken: %+v, want mayor-session once", woken)
	}
}
