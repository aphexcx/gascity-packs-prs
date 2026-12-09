package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestHandoffCarryPostsOncePerConversation pins the per-conversation guard on
// a carried line: when the paste does not show up in the new conversation's
// transcript, later observer passes must not post it to that conversation
// again. A third conversation is still owed its own post.
func TestHandoffCarryPostsOncePerConversation(t *testing.T) {
	base := time.Date(2026, 1, 16, 9, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-pin-b"
		convOld     = "conv-old-pin-b"
		convNew     = "conv-new-pin-b"
		convThird   = "conv-third-pin-b"
		channel     = "DTEST01"
		msgTS       = "1700000700.000100"
		msgText     = "seven paper boats sail past the mill"
	)

	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	// The carried paste never surfaces in a transcript, so no pass proves it.
	city.autoAppendNewConv = false
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-pin-b","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		sessionBead,
	)
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start", base.Add(-10*time.Minute), "mayor boot prompt"))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-boot-done", base.Add(-9*time.Minute), "end_turn"))
	for _, e := range fakeHandoffRequestEntries(convOld, base.Add(-2*time.Second)) {
		city.appendEntry(convOld, e)
	}

	cfg, obs, _ := newHandoffTestHarness(t, city, &now)

	msg := externalInboundMessage{
		ProviderMessageID:  msgTS,
		Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
		Actor:              externalActor{ID: "UEXAMPLE1", DisplayName: "Founder One"},
		Text:               msgText,
		DedupKey:           "slack-" + msgTS,
		ReceivedAt:         now,
		injectionStartedAt: now,
	}
	if _, err := postInboundWithReceipt(cfg, msg); err != nil {
		t.Fatalf("post msg: %v", err)
	}
	rendered := fakeExtmsgReminder(channel, "Founder One", msgText, msgTS, "")
	city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-pin-b", now.Add(time.Second), rendered))

	now = base.Add(5 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (old conv): %v", err)
	}
	if row, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); ok {
		t.Fatalf("line marked ingested in the ending conversation: %+v", row)
	}

	posts := func() int {
		city.mu.Lock()
		defer city.mu.Unlock()
		n := 0
		for _, body := range city.sessionDirectPosts {
			if strings.Contains(body, msgTS) {
				n++
			}
		}
		return n
	}
	redelivered := func() int {
		n := 0
		for _, row := range ingestionJournalRows(t, cfg.inboundJournal) {
			if row.MessageTS == msgTS && row.Status == "handoff_redelivered" {
				n++
			}
		}
		return n
	}

	now = base.Add(30 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot-pin-b", now, "new mayor startup prompt"))
	for i := 1; i <= 4; i++ {
		now = base.Add(30*time.Second + time.Duration(i)*5*time.Second)
		if err := obs.step(context.Background()); err != nil {
			t.Fatalf("obs.step (new conv #%d): %v", i, err)
		}
	}
	if got := posts(); got != 1 {
		t.Fatalf("carried line posted %d times to one conversation over 4 passes, want 1", got)
	}
	if got := redelivered(); got != 1 {
		t.Fatalf("handoff_redelivered rows after the second conversation = %d, want 1", got)
	}

	now = base.Add(90 * time.Second)
	city.setActiveConv(convThird)
	city.appendEntry(convThird, fakeUserEntry(convThird, "third-boot-pin-b", now, "later startup prompt"))
	for i := 1; i <= 2; i++ {
		now = base.Add(90*time.Second + time.Duration(i)*5*time.Second)
		if err := obs.step(context.Background()); err != nil {
			t.Fatalf("obs.step (third conv #%d): %v", i, err)
		}
	}
	if got := posts(); got != 2 {
		t.Fatalf("carried line posts after a third conversation = %d, want 2 (one per conversation)", got)
	}
}

// TestRecoveryEntrySettledOnlyByItsOwnProof pins that a held line is settled
// as arrived only by proof of that line: an act of the same session on
// another message, a transcript line of another message, or that line seen
// by the recovery tick's own check never settle it. Each case ends with the
// line's own proof, which does settle it.
func TestRecoveryEntrySettledOnlyByItsOwnProof(t *testing.T) {
	const (
		sessionBead = "sess-mayor-pin-d"
		conv        = "conv-live-pin-d"
		channel     = "DTEST02"
		msgTS       = "1700000800.000200"
		msgText     = "the walnut cart needs a new wheel"
		otherTS     = "1700000801.000200"
		otherText   = "a different note about the orchard gate"
	)

	setup := func(t *testing.T, now *time.Time) (*fakeHandoffCity, config, *ingestionObserver, string) {
		t.Helper()
		base := *now
		city := newFakeHandoffCity(sessionBead, conv, func() time.Time { return *now })
		city.inboundReceipts[msgTS] = fmt.Sprintf(
			`{"delivery":{"receipt_id":"rcpt-pin-d","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
			sessionBead,
		)
		city.pollResponses["rcpt-pin-d"] = fmt.Sprintf(
			`{"receipt_id":"rcpt-pin-d","state":"concluded","delivery":{"receipt_id":"rcpt-pin-d","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
			sessionBead,
		)
		city.appendEntry(conv, fakeUserEntry(conv, "live-boot-pin-d", base.Add(-10*time.Minute), "living boot prompt"))
		city.appendEntry(conv, fakeAssistantEntry(conv, "live-boot-done-pin-d", base.Add(-9*time.Minute), "end_turn"))
		cfg, obs, _ := newHandoffTestHarness(t, city, now)
		msg := externalInboundMessage{
			ProviderMessageID:  msgTS,
			Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
			Actor:              externalActor{ID: "UEXAMPLE2", DisplayName: "Person Two"},
			Text:               msgText,
			DedupKey:           "slack-" + msgTS,
			ReceivedAt:         base,
			injectionStartedAt: base,
		}
		rcpt, err := postInboundWithReceipt(cfg, msg)
		if err != nil {
			t.Fatalf("post msg: %v", err)
		}
		if err := cfg.inboundRecovery.hold(pendingChannelInbound{inbound: msg}, rcpt, true); err != nil {
			t.Fatalf("hold msg: %v", err)
		}
		*now = base.Add(5 * time.Second)
		cfg.inboundRecovery.tick(false)
		key := recoveryKey(msg)
		e := cfg.inboundRecovery.state.Entries[key]
		if e.UncertainSince.IsZero() || !e.DeliveredAt.IsZero() || !e.DeadLetteredAt.IsZero() {
			t.Fatalf("setup: entry should be uncertain and neither arrived nor dead-lettered: %+v", e)
		}
		return city, cfg, obs, key
	}
	arrived := func(cfg config, key string) bool {
		cfg.inboundRecovery.mu.Lock()
		defer cfg.inboundRecovery.mu.Unlock()
		return !cfg.inboundRecovery.state.Entries[key].DeliveredAt.IsZero()
	}
	react := func(cfg config, ts, session string, at time.Time) {
		cfg.inboundJournal.recordSessionAct(ingestionSessionAct{
			Kind:      "reaction",
			Source:    "session_react",
			Channel:   channel,
			MessageTS: ts,
			SessionID: session,
			Emoji:     "eyes",
			Timestamp: at,
		})
	}

	t.Run("session_act_on_another_message", func(t *testing.T) {
		now := time.Date(2026, 1, 16, 10, 0, 0, 0, time.UTC)
		_, cfg, _, key := setup(t, &now)
		now = now.Add(15 * time.Second)
		react(cfg, otherTS, sessionBead, now)
		if arrived(cfg, key) {
			t.Fatal("the session's reaction to another message settled this line")
		}
		react(cfg, msgTS, "sess-someone-else", now)
		if arrived(cfg, key) {
			t.Fatal("another session's reaction to this message settled this line")
		}
		react(cfg, msgTS, sessionBead, now)
		if !arrived(cfg, key) {
			t.Fatal("control: the session's reaction to this message did not settle it")
		}
	})

	t.Run("transcript_line_of_another_message", func(t *testing.T) {
		now := time.Date(2026, 1, 16, 11, 0, 0, 0, time.UTC)
		city, cfg, obs, key := setup(t, &now)
		now = now.Add(15 * time.Second)
		city.appendEntry(conv, fakeDeferredHookSuccess(conv, "hook-other-pin-d", now, channel, "Person Two", otherText, otherTS, ""))
		if err := obs.step(context.Background()); err != nil {
			t.Fatalf("obs.step: %v", err)
		}
		if arrived(cfg, key) {
			t.Fatal("another message's line in the session's transcript settled this line")
		}
		now = now.Add(5 * time.Second)
		city.appendEntry(conv, fakeDeferredHookSuccess(conv, "hook-own-pin-d", now, channel, "Person Two", msgText, msgTS, ""))
		if err := obs.step(context.Background()); err != nil {
			t.Fatalf("obs.step: %v", err)
		}
		if !arrived(cfg, key) {
			t.Fatal("control: this line's own transcript entry did not settle it")
		}
	})

	t.Run("recovery_tick_sees_another_message", func(t *testing.T) {
		now := time.Date(2026, 1, 16, 12, 0, 0, 0, time.UTC)
		start := now
		city, cfg, _, key := setup(t, &now)
		city.appendEntry(conv, fakeDeferredHookSuccess(conv, "hook-other-pin-d", start.Add(10*time.Second), channel, "Person Two", otherText, otherTS, ""))
		now = start.Add(20 * time.Second)
		cfg.inboundRecovery.tick(false)
		if arrived(cfg, key) {
			t.Fatal("the recovery tick settled this line on another message's transcript line")
		}
		city.appendEntry(conv, fakeDeferredHookSuccess(conv, "hook-own-pin-d", start.Add(25*time.Second), channel, "Person Two", msgText, msgTS, ""))
		now = start.Add(40 * time.Second)
		cfg.inboundRecovery.tick(false)
		if !arrived(cfg, key) {
			t.Fatal("control: the recovery tick did not settle this line on its own transcript entry")
		}
	})
}

// TestHandoffCarryForgottenAtIngestion pins that a carried line's copy leaves
// the recovery state, text and all, at the observer pass that proves the line
// in its own conversation, not two hours later.
func TestHandoffCarryForgottenAtIngestion(t *testing.T) {
	base := time.Date(2026, 1, 16, 13, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-pin-e"
		conv        = "conv-live-pin-e"
		channel     = "DTEST03"
		msgTS       = "1700000900.000100"
		msgText     = "ring the brass bell twice at noon"
	)

	city := newFakeHandoffCity(sessionBead, conv, func() time.Time { return now })
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-pin-e","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		sessionBead,
	)
	city.appendEntry(conv, fakeUserEntry(conv, "live-boot-pin-e", base.Add(-15*time.Minute), "living boot prompt"))
	city.appendEntry(conv, fakeAssistantEntry(conv, "live-boot-done-pin-e", base.Add(-14*time.Minute), "end_turn"))

	cfg, obs, _ := newHandoffTestHarness(t, city, &now)

	msg := externalInboundMessage{
		ProviderMessageID:  msgTS,
		Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
		Actor:              externalActor{ID: "UEXAMPLE3", DisplayName: "Sender Three"},
		Text:               msgText,
		DedupKey:           "slack-" + msgTS,
		ReceivedAt:         now,
		injectionStartedAt: now,
	}
	if _, err := postInboundWithReceipt(cfg, msg); err != nil {
		t.Fatalf("post msg: %v", err)
	}

	carries := func() int {
		cfg.inboundRecovery.mu.Lock()
		defer cfg.inboundRecovery.mu.Unlock()
		return len(cfg.inboundRecovery.state.HandoffCarry)
	}
	stateHoldsText := func() bool {
		data, err := os.ReadFile(cfg.inboundRecovery.path)
		if err != nil {
			t.Fatalf("read recovery state: %v", err)
		}
		return strings.Contains(string(data), msgText)
	}
	if carries() != 1 || !stateHoldsText() {
		t.Fatalf("setup: delivery should leave one carry with its text on disk: carries=%d text=%t", carries(), stateHoldsText())
	}

	rendered := fakeExtmsgReminder(channel, "Sender Three", msgText, msgTS, "")
	city.appendEntry(conv, fakeUserEntry(conv, "live-user-pin-e", now.Add(time.Second), rendered))
	now = base.Add(5 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step: %v", err)
	}
	if _, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatal("line in its own living conversation was not marked ingested")
	}
	if got := carries(); got != 0 {
		t.Fatalf("carry kept after the line was proven ingested: carries=%d, want 0", got)
	}
	if stateHoldsText() {
		t.Fatal("recovery state on disk still holds the line's text after it was proven ingested")
	}
}

// TestRetireAndSessionProofSettleAreOneStep pins that retire's check that a
// line has arrived, its dead-letter write and its saved state are one step
// against a settle by session proof. A session act that proves the line while
// retire is between its check and its write must leave either no dead letter
// or a dead letter followed by its completion row, never a dead letter alone
// for a line that arrived.
func TestRetireAndSessionProofSettleAreOneStep(t *testing.T) {
	base := time.Date(2026, 1, 16, 14, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-pin-race"
		conv        = "conv-live-pin-race"
		channel     = "DTEST02"
		msgTS       = "1700001000.000200"
		msgText     = "pebbles counted under the cedar bridge"
	)

	city := newFakeHandoffCity(sessionBead, conv, func() time.Time { return now })
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-pin-race","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)
	city.pollResponses["rcpt-pin-race"] = fmt.Sprintf(
		`{"receipt_id":"rcpt-pin-race","state":"concluded","delivery":{"receipt_id":"rcpt-pin-race","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)
	city.appendEntry(conv, fakeUserEntry(conv, "live-boot-pin-race", base.Add(-10*time.Minute), "living boot prompt"))
	city.appendEntry(conv, fakeAssistantEntry(conv, "live-boot-done-pin-race", base.Add(-9*time.Minute), "end_turn"))

	cfg, _, _ := newHandoffTestHarness(t, city, &now)
	r := cfg.inboundRecovery

	msg := externalInboundMessage{
		ProviderMessageID:  msgTS,
		Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
		Actor:              externalActor{ID: "UEXAMPLE2", DisplayName: "Person Two"},
		Text:               msgText,
		DedupKey:           "slack-" + msgTS,
		ReceivedAt:         now,
		injectionStartedAt: now,
	}
	rcpt, err := postInboundWithReceipt(cfg, msg)
	if err != nil {
		t.Fatalf("post msg: %v", err)
	}
	if err := r.hold(pendingChannelInbound{inbound: msg}, rcpt, true); err != nil {
		t.Fatalf("hold msg: %v", err)
	}
	now = base.Add(6 * time.Second)
	r.tick(false)
	key := recoveryKey(msg)
	if e := r.state.Entries[key]; e.UncertainSince.IsZero() || !e.DeadLetteredAt.IsZero() {
		t.Fatalf("setup: entry should be uncertain and not dead-lettered: %+v", e)
	}

	// retire reads the clock after its arrived check and before its
	// dead-letter write. At that first read, the session's reaction to this
	// line lands from another goroutine, as a Slack event would. The clock
	// waits up to a second for that settle; a settle that has to wait for
	// retire to finish is the order this test asks for.
	clock := r.now
	var fired atomic.Bool
	settled := make(chan struct{})
	r.now = func() time.Time {
		if replayCalledFromRetire() && fired.CompareAndSwap(false, true) {
			go func() {
				defer close(settled)
				cfg.inboundJournal.recordSessionAct(ingestionSessionAct{
					Kind:      "reaction",
					Source:    "session_react",
					Channel:   channel,
					MessageTS: msgTS,
					SessionID: sessionBead,
					Emoji:     "eyes",
					Timestamp: clock(),
				})
			}()
			select {
			case <-settled:
			case <-time.After(time.Second):
			}
		}
		return clock()
	}

	now = base.Add(4 * time.Minute)
	r.tick(false)
	if !fired.Load() {
		t.Fatal("setup: retire never ran at the end of the 3-minute wait")
	}
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatal("the session act's settle never finished")
	}

	r.mu.Lock()
	e := r.state.Entries[key]
	r.mu.Unlock()
	if e.DeliveredAt.IsZero() {
		t.Fatalf("line proven by the session's reaction is not marked arrived: %+v", e)
	}
	dead, done := 0, 0
	for _, rec := range readDeadLetterRecords(t, cfg.inboundDeadLetterDir) {
		if rec.Inbound.ProviderMessageID != msgTS {
			continue
		}
		if rec.ReplayedAt.IsZero() {
			dead++
		} else {
			done++
		}
	}
	if dead != done {
		t.Fatalf("dead-letter rows for a line that arrived: dead=%d completion=%d; a dead letter needs its completion row", dead, done)
	}

	reloaded, err := newInboundRecovery(r.path, cfg.inboundDeadLetterDir)
	if err != nil {
		t.Fatalf("reload recovery: %v", err)
	}
	if err := reloaded.importDeadLetters(); err != nil {
		t.Fatalf("reload importDeadLetters: %v", err)
	}
	if counts := reloaded.counts()[channel]; counts.ByHand != 0 || counts.Dead != 0 || counts.Held != 0 {
		t.Fatalf("after a reload the arrived line still counts as held or dead-lettered: %+v", counts)
	}
}

// replayCalledFromRetire reports whether the function that called the clock
// is inboundRecovery.retire.
func replayCalledFromRetire() bool {
	pcs := make([]uintptr, 4)
	// Skip runtime.Callers, this function and the clock that called it.
	n := runtime.Callers(3, pcs)
	frame, _ := runtime.CallersFrames(pcs[:n]).Next()
	return strings.HasSuffix(frame.Function, ".(*inboundRecovery).retire")
}
