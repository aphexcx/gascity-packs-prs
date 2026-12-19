package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// gp-p9s4 (packs PR 163 follow-up): tests of the carry after the join.

// TestHandoffCarryStandsDownAfterTheDrainsPostLands pins round 4's stand-down
// (postedToAnotherIncarnation) again, after round 5 moved the class test's
// cases 06 to 08 to the road where the drain reads the ending conversation
// first. Here the drain's post lands: the new incarnation's first
// conversation takes the line as a queued command, asks for a restart, and
// the poll acks the line off that ending conversation. The successor that
// follows must not get the line again: the ledger records the drain's post
// to the new incarnation, so the live row's carry stands down. Without the
// stand-down the carry pastes the line into each later conversation.
func TestHandoffCarryStandsDownAfterTheDrainsPostLands(t *testing.T) {
	const (
		sessionBead = "sess-mayor-standdown"
		convOld     = "conv-old-standdown"
		convMid     = "conv-mid-standdown"
		convNew     = "conv-new-standdown"
		channel     = "DTEST09"
		msgTS       = "1700006000.000100"
		msgText     = "first dm during handoff restart"
	)
	ctx := context.Background()
	base := time.Date(2026, 1, 23, 11, 0, 0, 0, time.UTC)
	now := base
	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.autoAppendNewConv = false
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start-sd", base.Add(-10*time.Minute), "mayor boot prompt"))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-boot-done-sd", base.Add(-9*time.Minute), "end_turn"))
	for _, e := range fakeHandoffRequestEntries(convOld, base.Add(-2*time.Second)) {
		city.appendEntry(convOld, e)
	}
	cfg, obs, fakeGC := newAckedHandoffHarness(t, city, &now, "inc-old")
	m := cfg.ackedDelivery
	pass := func() {
		m.tick(ctx)
		if err := obs.step(ctx); err != nil {
			t.Fatalf("obs.step: %v", err)
		}
	}
	posts := func() (drain, carry int) {
		city.mu.Lock()
		defer city.mu.Unlock()
		for _, p := range city.extmsgPosts {
			if p.ProviderMessageID == msgTS && p.Conversation.ConversationID == channel {
				drain++
			}
		}
		for _, body := range city.sessionDirectPosts {
			if strings.Contains(body, msgTS) && strings.Contains(body, "slack/"+channel+":") {
				carry++
			}
		}
		return drain, carry
	}

	m.tick(ctx)
	msg := externalInboundMessage{
		ProviderMessageID:  msgTS,
		Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
		Actor:              externalActor{ID: "UEXAMPLE9", DisplayName: "Founder Nine"},
		Text:               msgText,
		DedupKey:           "slack-" + msgTS,
		ReceivedAt:         now,
		injectionStartedAt: now,
	}
	id := ackedLiveDispatch(t, cfg, msg)
	rendered := strings.Replace(fakeExtmsgReminder(channel, "Founder Nine", msgText, msgTS, ""), msgText, msgText+"\n"+ackedDeliveryTag(id), 1)
	city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-sd", now.Add(time.Second), rendered))
	now = base.Add(5 * time.Second)
	fakeGC.setStopped(true)
	pass()
	liveDrain, liveCarry := posts()

	// The new incarnation starts; its first conversation takes the drained
	// line as a queued command and then asks for a restart.
	now = base.Add(30 * time.Second)
	fakeGC.setIncarnation("inc-new")
	fakeGC.setStopped(false)
	city.setActiveConv(convMid)
	city.appendEntry(convMid, fakeUserEntry(convMid, "mid-boot-sd", now, "new mayor startup prompt"))
	if _, err := m.HandleSessionStart(ctx, sessionBead, "inc-new"); err != nil {
		t.Fatalf("HandleSessionStart: %v", err)
	}
	city.appendEntry(convMid, fakeQueuedCommandEntry(convMid, "mid-queued-sd", now.Add(time.Second), rendered))
	for _, e := range fakeHandoffRequestEntries(convMid, now.Add(1500*time.Millisecond)) {
		city.appendEntry(convMid, e)
	}
	now = base.Add(32 * time.Second)
	pass()
	m.mu.Lock()
	state := m.state.Entries[id].State
	m.mu.Unlock()
	if state != "acked" {
		t.Fatalf("the poll left the line %q, want acked off the ending conversation", state)
	}
	switchDrain, switchCarry := posts()

	// The successor of that ending conversation starts.
	now = base.Add(34 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot-sd", now, "new mayor startup prompt"))
	for i := 1; i <= 6; i++ {
		now = base.Add(34*time.Second + time.Duration(i)*5*time.Second)
		pass()
	}
	drain, carry := posts()
	t.Logf("COUNTS drain=%d carry=%d after_final_switch_drain=%d after_final_switch_carry=%d",
		drain-liveDrain, carry-liveCarry, drain-switchDrain, carry-switchCarry)
	if drain-liveDrain != 1 || carry-liveCarry != 0 {
		t.Fatalf("after the live post: %d drain posts and %d carries, want 1 and 0 (one copy, the drain's)", drain-liveDrain, carry-liveCarry)
	}
	if drain != switchDrain || carry != switchCarry {
		t.Fatalf("the successor of the ending conversation got %d drain posts and %d carries, want none", drain-switchDrain, carry-switchCarry)
	}
}
