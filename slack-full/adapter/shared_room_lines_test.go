package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// gp-ffcs: a count of one room shared with a customer called 13 lines
// "never delivered" because no journal record carried their own message ts.
// Read one by one, 8 were channel_join notices (dropped on purpose), 3 rode a
// later line's coalesced window and were ingested, and 2 were held lines whose
// dead-letter redrive gc answered "pending: queued for the replacement
// session; do not resend". gc then delivered those 2 in its deferred-reminder
// block, but the journal kept them pending: the observer neither followed a
// pending receipt with nothing landed nor read gc's deferred block. These
// tests pin each path: the two guards hold the paths that never dropped a
// line, and the held-redrive pair is the fix.

// gcExtmsgReminder renders a Slack line the way gc's
// formatExtmsgNotifyReminder does for a top-level message.
func gcExtmsgReminder(channel, ts, actor, text string) string {
	return fmt.Sprintf("<system-reminder>\nNew message in shared conversation slack/%s:\n\n- %s (human): %s\n\nMessage id: %s\n\nTo reply in Slack, write your response to a file and run:\n  gc slack reply-current --conversation-id %s --body-file <path>\n</system-reminder>", channel, actor, text, ts, channel)
}

// gcDeferredBlock renders queued reminders the way gc's
// formatNudgeInjectOutput drains them at a session's next safe boundary.
func gcDeferredBlock(reminders ...string) string {
	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	if len(reminders) == 1 {
		b.WriteString("You have a deferred reminder that was queued until a safe boundary:\n\n")
	} else {
		fmt.Fprintf(&b, "You have %d deferred reminders that were queued until a safe boundary:\n\n", len(reminders))
	}
	for _, r := range reminders {
		fmt.Fprintf(&b, "- [session] %s\n", ingestionSanitize(r))
	}
	b.WriteString("\nHandle them after this turn.\n</system-reminder>\n")
	return b.String()
}

// gcToolContext renders the messages that gc's tool hook gives a session during
// its turn (ConsumeToolContext).
func gcToolContext(reminders ...string) string {
	head := "While you were working, a message arrived. Read it now. If it wants an answer from you, answer before you go on with this turn.\n\n"
	if len(reminders) > 1 {
		head = fmt.Sprintf("While you were working, %d messages arrived. Read them now. Where one wants an answer from you, answer before you go on with this turn.\n\n", len(reminders))
	}
	return head + strings.Join(reminders, "\n") + "\n"
}

// toolHookEntry is a transcript row for the text that a tool hook gave the
// session, as Claude Code 2.1.358 writes it.
func toolHookEntry(t *testing.T, uuid string, at time.Time, event, text string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "attachment", "uuid": uuid, "timestamp": at, "isSidechain": false,
		"attachment": map[string]any{"type": "hook_additional_context", "hookName": event + ":Bash", "hookEvent": event,
			"toolUseID": "toolu_1", "content": []string{text}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// hookEntry is a transcript row for gc's UserPromptSubmit hook output.
func hookEntry(t *testing.T, uuid string, at time.Time, content string) json.RawMessage {
	t.Helper()
	return hookEventEntry(t, uuid, at, "UserPromptSubmit", "Current time: Fri 2026-01-02 03:25Z UTC\n"+content)
}

// hookEventEntry is a transcript row for any hook's recorded output.
func hookEventEntry(t *testing.T, uuid string, at time.Time, event, content string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "attachment", "uuid": uuid, "timestamp": at,
		"attachment": map[string]any{"type": "hook_success", "hookName": event, "hookEvent": event,
			"content": content, "exitCode": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func queuedForReplacementReceipt(id, session string, expected int) deliveryReceipt {
	return deliveryReceipt{present: true, id: id, status: "pending",
		delivered: 0, deliveredOK: true, deliveredUnit: "bytes", expected: expected, expectedOK: true, expectedUnit: "bytes",
		members: []deliveryReceiptMember{{SessionID: session, Status: "pending",
			Delivered: 0, DeliveredOK: true, DeliveredUnit: "bytes", Expected: expected, ExpectedOK: true, ExpectedUnit: "bytes",
			Error: "queued for the replacement session; do not resend"}}}
}

// A held line whose dead-letter redrive gc queued for the replacement
// session must end ingested on the session's own proof, or in one unseen
// alarm. Before gp-ffcs it ended in neither: the journal said pending forever.
// The observer runs every 5 s, as it does live, so an alarm raised before a
// late queued delivery would show here.
func TestHeldLineRedriveStaysPendingEndsIngestedOrAlarmed(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed=%v", landed), func(t *testing.T) {
			redriveAt := time.Date(2026, 1, 2, 3, 21, 7, 0, time.UTC)
			now := redriveAt
			j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
			cfg := config{inboundJournal: j}
			line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
				Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000000.000200", Text: "a held line from the room"}

			// The live POST, 47 minutes earlier: gc held it behind an
			// unreadable composer. The hold loop owns it, not the observer.
			now = redriveAt.Add(-47 * time.Minute)
			j.record(cfg, line, deliveryReceipt{present: true, id: "ir-held", status: "held",
				delivered: 0, deliveredOK: true, deliveredUnit: "bytes", expected: 271, expectedOK: true, expectedUnit: "bytes",
				members: []deliveryReceiptMember{{SessionID: "s1", Status: "held", Delivered: 0, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 271, ExpectedOK: true, ExpectedUnit: "bytes"}}})

			// The dead-letter redrive: gc queued it for the replacement
			// session and concluded the receipt at pending.
			now = redriveAt
			redrive := line
			redrive.Text = "[delivered late: dead-lettered at 2026-01-02T03:04:05Z]\n" + line.Text
			queued := queuedForReplacementReceipt("ir-redrive", "s1", 327)
			j.record(cfg, redrive, queued)
			now = redriveAt.Add(4 * time.Second)
			j.record(cfg, redrive, queued, "concluded")

			// gc drains the queue into the replacement session 4m15s later,
			// together with a line from another room.
			landedAt := redriveAt.Add(4*time.Minute + 15*time.Second)
			other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "an earlier line elsewhere")
			mine := gcExtmsgReminder("C1", line.ProviderMessageID, "Example Person", redrive.Text)
			drain := hookEntry(t, "hook-1", landedAt, gcDeferredBlock(other, mine))
			var alarms []inboundJournalRecord
			alarmAt := time.Time{}
			o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
				fetch: func(_ context.Context, session string) ([]json.RawMessage, error) {
					if session != "s1" {
						t.Errorf("observer read session %q, want s1", session)
					}
					if landed && !now.Before(landedAt) {
						return []json.RawMessage{drain}, nil
					}
					return nil, nil
				},
				notify: func(_ context.Context, batch []inboundJournalRecord) error {
					if alarmAt.IsZero() {
						alarmAt = now
					}
					alarms = append(alarms, batch...)
					return nil
				}}
			for now = redriveAt.Add(4 * time.Second); !now.After(redriveAt.Add(ingestionQueuedWindow + time.Minute)); now = now.Add(5 * time.Second) {
				if err := o.step(context.Background()); err != nil {
					t.Fatal(err)
				}
			}

			final := map[string]string{}
			for _, row := range ingestionJournalRows(t, j) {
				if row.Phase == "ingestion" {
					final[row.ReceiptID] = row.Status
				}
			}
			if _, ok := final["ir-held"]; ok {
				t.Fatalf("the held live POST is the hold loop's, not the observer's: %v", final)
			}
			if landed {
				if final["ir-redrive"] != "ingested" || len(alarms) != 0 {
					t.Fatalf("queued redrive delivered in gc's deferred block 4m15s later: want ingested and no alarm, got states=%v alarms=%d first at %v", final, len(alarms), alarmAt.Sub(redriveAt))
				}
				return
			}
			if final["ir-redrive"] != "delivered_unseen" || len(alarms) != 1 || alarms[0].ReceiptID != "ir-redrive" || alarms[0].MessageTS != line.ProviderMessageID {
				t.Fatalf("queued redrive never delivered: want one unseen alarm for it, got states=%v alarms=%+v", final, alarms)
			}
			if wait := alarmAt.Sub(redriveAt); wait < ingestionQueuedWindow || wait > ingestionQueuedWindow+10*time.Second {
				t.Fatalf("unseen alarm %v after the redrive, want at the %v queued window", wait, ingestionQueuedWindow)
			}
		})
	}
}

// The queued window applies to the queued session alone: in one receipt a
// delivered member keeps the 3-minute window. A direct session send answered
// pending with nothing landed is not followed, since gc's queue renders it in
// a form no session-digest proof can match.
func TestQueuedWindowIsPerSessionAndDirectSendsStayWithTheHold(t *testing.T) {
	j := &inboundJournal{dir: t.TempDir()}
	cfg := config{inboundJournal: j}
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1"}, ProviderMessageID: "1700000000.000300", Text: "a fanned-out line"}
	mixed := queuedForReplacementReceipt("ir-mixed", "s-queued", 40)
	mixed.members = append(mixed.members, deliveryReceiptMember{SessionID: "s-live", Status: "delivered",
		Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 40, ExpectedOK: true, ExpectedUnit: "bytes"})
	j.record(cfg, line, mixed)
	direct := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1"}, ProviderMessageID: "1700000000.000400", Text: "an alias line"}
	j.recordDirect(cfg, direct, queuedForReplacementReceipt("ir-direct", "s-alias", 30), "s-alias", "a direct body")

	o := &ingestionObserver{cfg: cfg}
	rows, err := o.pending()
	if err != nil {
		t.Fatal(err)
	}
	windows := map[string]time.Duration{}
	for _, row := range rows {
		windows[row.ReceiptID+"/"+row.TargetSessions[0]] = ingestionWindowFor(row)
	}
	want := map[string]time.Duration{"ir-mixed/s-queued": ingestionQueuedWindow, "ir-mixed/s-live": ingestionWindow}
	if len(windows) != len(want) || windows["ir-mixed/s-queued"] != want["ir-mixed/s-queued"] || windows["ir-mixed/s-live"] != want["ir-mixed/s-live"] {
		t.Fatalf("observed rows and windows = %v, want %v (no direct send)", windows, want)
	}
}

// gc's deferred-reminder block is model input, so it proves ingestion; the
// same text quoted anywhere else, a block naming another line, a partial body
// or another room's line does not. Hook output only counts in gc's queued form,
// from a hook whose output the model sees.
func TestIngestionProofReadsGcDeferredReminderBlock(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 21, 7, 0, time.UTC)
	payload := "[delivered late: dead-lettered at 2026-01-02T03:04:05Z]\na held line from the room"
	r := inboundJournalRecord{Phase: "concluded", TS: at, DeliveredAt: at, Provider: "slack", Channel: "C1", MessageTS: "1700000000.000200",
		ReceiptID: "ir-redrive", Status: "pending", TargetSessions: []string{"s1"}, HandoffSessions: []string{"s1"},
		ProofKind: "extmsg", PayloadSHA256: ingestionDigest(payload)}
	other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "an earlier line elsewhere")
	mine := gcExtmsgReminder("C1", r.MessageTS, "Example Person", payload)
	landedAt := at.Add(4*time.Minute + 15*time.Second)
	block := gcDeferredBlock(other, mine)
	// Claude Code keeps a preview of a long hook output; the closing tag
	// can fall past the cut. Round 2 refuses a cut block even after the
	// whole of an item: it cannot show its item count, so a forged item
	// before the cut would read as real
	// (TestQueuedBlockProvesOnlyAnItemItCanDelimit).
	preview := func(cutAfter string) string {
		full := gcDeferredBlock(mine, other)
		i := strings.Index(full, cutAfter)
		return "<persisted-output>\nOutput too large (31.2KB). Full output saved to: /tmp/hook-output.txt\n\nPreview (first 2KB):\n" + full[:i+len(cutAfter)] + "\n...\n</persisted-output>"
	}

	for name, raw := range map[string]json.RawMessage{
		"single":             hookEntry(t, "hook-single", landedAt, gcDeferredBlock(mine)),
		"second of two":      hookEntry(t, "hook-second", landedAt, block),
		"first of two":       hookEntry(t, "hook-first", landedAt, gcDeferredBlock(mine, other)),
		"session start hook": hookEventEntry(t, "hook-start", landedAt, "SessionStart", block),
		"between tool calls": toolHookEntry(t, "tool-1", landedAt, "PostToolUse", gcToolContext(mine)),
		"behind another one": toolHookEntry(t, "tool-2", landedAt, "PostToolUse", gcToolContext(other, mine)),
		"at the turn's end":  toolHookEntry(t, "tool-3", landedAt, "Stop", gcToolContext(mine, other)),
		"user input": func() json.RawMessage {
			// A runtime that drains the queue into a user turn.
			b, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u-1", "timestamp": landedAt,
				"message": map[string]any{"role": "user", "content": block}})
			return b
		}(),
	} {
		if ingestionProof(raw, r) == nil {
			t.Errorf("%s: gc's deferred block did not prove ingestion", name)
		}
	}
	for name, raw := range map[string]json.RawMessage{
		"tool result": func() json.RawMessage {
			b, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u-2", "timestamp": landedAt,
				"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "content": block}}}})
			return b
		}(),
		"assistant quote": func() json.RawMessage {
			b, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": "a-1", "timestamp": landedAt,
				"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": block}}}})
			return b
		}(),
		"a hook the model does not see":  hookEventEntry(t, "hook-tool", landedAt, "PostToolUse", block),
		"a tool hook that is not gc's":   toolHookEntry(t, "tool-4", landedAt, "PostToolUse", mine),
		"another line between calls":     toolHookEntry(t, "tool-5", landedAt, "PostToolUse", gcToolContext(other)),
		"a quote between calls":          toolHookEntry(t, "tool-6", landedAt, "PostToolUse", gcToolContext(gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", ingestionSanitize(gcToolContext(mine))))),
		"a count that is not gc's":       toolHookEntry(t, "tool-7", landedAt, "PostToolUse", strings.Replace(gcToolContext(mine), "a message", "3 messages", 1)),
		"preview cut inside my item":     hookEventEntry(t, "hook-cut", landedAt, "UserPromptSubmit", preview("- Example Person (human): [delivered late")),
		"hook with the direct form only": hookEntry(t, "hook-direct", landedAt, mine),
		"another line only":              hookEntry(t, "hook-other", landedAt, gcDeferredBlock(other)),
		"partial body":                   hookEntry(t, "hook-partial", landedAt, gcDeferredBlock(gcExtmsgReminder("C1", r.MessageTS, "Example Person", "a held line from the room"))),
		"other room same ts":             hookEntry(t, "hook-room", landedAt, gcDeferredBlock(gcExtmsgReminder("C9", r.MessageTS, "Example Person", payload))),
		"before the redrive":             hookEntry(t, "hook-early", at.Add(-time.Minute), block),
		"not at the start of a bulleted line": hookEntry(t, "hook-inline", landedAt,
			"<system-reminder>\nYou have a deferred reminder that was queued until a safe boundary:\n\nquoted [note] "+ingestionSanitize(mine)+"\n\nHandle them after this turn.\n</system-reminder>\n"),
		"items without gc's queue preamble": hookEntry(t, "hook-mail", landedAt,
			"<system-reminder>\nUnread mail:\n\n- [mail] "+ingestionSanitize(mine)+"\n</system-reminder>\n"),
	} {
		if ingestionProof(raw, r) != nil {
			t.Errorf("%s: accepted as proof of ingestion", name)
		}
	}
}

// Guard (the 12/15 burst): five people joined the room inside 49 seconds,
// four inside 300 ms. Those were channel_join notices, which the subtype gate
// drops on purpose; a burst of real lines from several people in one second
// reaches gc whole, every line named in the journal's window.
func TestBurstFromSeveralPeopleInOneSecondReachesGcWhole(t *testing.T) {
	var mu sync.Mutex
	var inbounds []externalInboundMessage
	gcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/extmsg/inbound") {
			if strings.Contains(r.URL.Path, "/extmsg/bindings") {
				_, _ = w.Write([]byte(`{"items": []}`))
				return
			}
			http.NotFound(w, r)
			return
		}
		var env struct {
			Message externalInboundMessage `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		mu.Lock()
		inbounds = append(inbounds, env.Message)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"delivery": map[string]any{
			"id": "ir-burst", "status": "delivered", "delivered": 1, "expected": 1,
			"members": []map[string]any{{"session_id": "s1", "status": "delivered", "delivered": 1, "expected": 1}},
		}})
	}))
	t.Cleanup(gcSrv.Close)

	// An hour-long window: nothing flushes until the test flushes it, so
	// the asserts below read a journal the flush has finished writing
	// (gp-ffcs gate r1 NOTE 5; gp-oq5a).
	cfg := coalescingTestConfig(gcSrv.URL, time.Hour)
	cfg.inboundJournal = &inboundJournal{dir: t.TempDir()}
	deliverCfg := cfg
	cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(deliverCfg, channel, batch)
	}
	aliasReg := newTestHandleAliasRegistry(t)
	send := func(ev slackMessageEvent, id string) {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		processSlackEvent(cfg, aliasReg, nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: id, Event: raw}, func() {})
	}
	lines := []slackMessageEvent{
		{Type: "message", Channel: "C1", User: "U_A", TS: "1700000016.100001", Text: "line from the first person"},
		{Type: "message", Channel: "C1", User: "U_B", TS: "1700000017.100002", Text: "line from the second person"},
		{Type: "message", Channel: "C1", User: "U_C", TS: "1700000017.100003", Text: "line from the third person"},
		{Type: "message", Channel: "C1", User: "U_D", TS: "1700000017.100004", Text: "line from the fourth person"},
	}
	for i, ev := range lines {
		join := slackMessageEvent{Type: "message", Subtype: "channel_join", Channel: "C1", User: fmt.Sprintf("U_J%d", i),
			TS: fmt.Sprintf("1700000016.%06d", 100+i), Text: fmt.Sprintf("<@U_J%d> has joined the channel", i)}
		send(join, fmt.Sprintf("Ev-join-%d", i))
		send(ev, fmt.Sprintf("Ev-line-%d", i))
	}
	cfg.coalescer.flushAll()
	mu.Lock()
	got := append([]externalInboundMessage(nil), inbounds...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("burst forwarded %d times, want once", len(got))
	}
	for _, ev := range lines {
		if !strings.Contains(got[0].Text, ev.Text) {
			t.Errorf("burst lost a line from %s:\n%s", ev.User, got[0].Text)
		}
	}
	if strings.Contains(got[0].Text, "has joined the channel") {
		t.Errorf("a join notice reached gc as a line:\n%s", got[0].Text)
	}
	rows := ingestionJournalRows(t, cfg.inboundJournal)
	if len(rows) != 1 || rows[0].Status != "delivered" || rows[0].MessageTS != lines[3].TS {
		t.Fatalf("journal rows = %+v, want one delivered record for the newest line", rows)
	}
	named := map[string]bool{}
	for _, w := range rows[0].Windows {
		named[w.MessageTS] = true
	}
	for _, ev := range lines {
		if !named[ev.TS] {
			t.Errorf("journal window misses line %s: %+v", ev.TS, rows[0].Windows)
		}
	}
}

// Guard (12/15, 3 of the 13): lines folded into a later line's window count
// as delivered. The journal names each in the record's windows, the
// session's proof of the batch marks the record ingested, and never-silent
// tracks every folded line, not just the newest.
func TestLineFoldedIntoLaterWindowCountsAsDelivered(t *testing.T) {
	at := time.Date(2026, 1, 2, 4, 21, 3, 0, time.UTC)
	now := at
	j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
	cfg := config{inboundJournal: j}
	folded := []string{"1700000052.200001", "1700000055.200002"}
	newest := "1700000059.200003"
	batch := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: newest,
		Text: "[3 messages in C1, coalesced]\nfirst\nsecond\nthird"}
	for _, ts := range append(append([]string(nil), folded...), newest) {
		batch.injectionWindows = append(batch.injectionWindows, injectionWindow{MessageTS: ts, Known: true})
	}
	members := neverSilentMembers(batch)
	if len(members) != 3 {
		t.Fatalf("never-silent tracks %d of the batch's 3 lines: %v", len(members), members)
	}
	j.record(cfg, batch, deliveryReceipt{present: true, id: "ir-batch", status: "delivered",
		delivered: 10, deliveredOK: true, deliveredUnit: "bytes", expected: 10, expectedOK: true, expectedUnit: "bytes",
		members: []deliveryReceiptMember{{SessionID: "s1", Status: "delivered", Delivered: 10, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 10, ExpectedOK: true, ExpectedUnit: "bytes"}}})
	user, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u-batch", "timestamp": at.Add(3 * time.Second),
		"message": map[string]any{"role": "user", "content": gcExtmsgReminder("C1", newest, "Example Person", batch.Text)}})
	now = at.Add(33 * time.Second)
	o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
		fetch:  func(context.Context, string) ([]json.RawMessage, error) { return []json.RawMessage{user}, nil },
		notify: func(context.Context, []inboundJournalRecord) error { t.Fatal("folded batch alarmed"); return nil }}
	if err := o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ingested *inboundJournalRecord
	for _, row := range ingestionJournalRows(t, j) {
		if row.Phase == "ingestion" && row.Status == "ingested" {
			row := row
			ingested = &row
		}
	}
	if ingested == nil {
		t.Fatal("the batch was never marked ingested")
	}
	named := map[string]bool{}
	for _, w := range ingested.Windows {
		named[w.MessageTS] = true
	}
	for _, ts := range folded {
		if !named[ts] {
			t.Errorf("ingested record does not name folded line %s: %+v", ts, ingested.Windows)
		}
	}
}
