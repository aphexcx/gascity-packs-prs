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

// hookEntry is a transcript row for gc's UserPromptSubmit hook output.
func hookEntry(t *testing.T, uuid string, at time.Time, content string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "attachment", "uuid": uuid, "timestamp": at,
		"attachment": map[string]any{"type": "hook_success", "hookName": "UserPromptSubmit", "hookEvent": "UserPromptSubmit",
			"content": "Current time: Fri 2026-01-02 03:25Z UTC\n" + content, "exitCode": 0},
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
			var transcript []json.RawMessage
			if landed {
				other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "an earlier line elsewhere")
				mine := gcExtmsgReminder("C1", line.ProviderMessageID, "Example Person", redrive.Text)
				transcript = append(transcript, hookEntry(t, "hook-1", redriveAt.Add(4*time.Minute+15*time.Second), gcDeferredBlock(other, mine)))
			}
			var alarms []inboundJournalRecord
			o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
				fetch: func(_ context.Context, session string) ([]json.RawMessage, error) {
					if session != "s1" {
						t.Errorf("observer read session %q, want s1", session)
					}
					return transcript, nil
				},
				notify: func(_ context.Context, batch []inboundJournalRecord) error {
					alarms = append(alarms, batch...)
					return nil
				}}
			now = redriveAt.Add(5 * time.Minute)
			for pass := 0; pass < 2; pass++ {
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
					t.Fatalf("queued redrive delivered in gc's deferred block: want ingested and no alarm, got states=%v alarms=%d", final, len(alarms))
				}
				return
			}
			if final["ir-redrive"] != "delivered_unseen" || len(alarms) != 1 || alarms[0].ReceiptID != "ir-redrive" || alarms[0].MessageTS != line.ProviderMessageID {
				t.Fatalf("queued redrive never delivered: want one unseen alarm for it, got states=%v alarms=%+v", final, alarms)
			}
		})
	}
}

// gc's deferred-reminder block is model input, so it proves ingestion; the
// same text quoted anywhere else, a block naming another line, a partial body
// or another room's line does not. Hook output only counts in gc's queued form.
func TestIngestionProofReadsGcDeferredReminderBlock(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 21, 7, 0, time.UTC)
	payload := "[delivered late: dead-lettered at 2026-01-02T03:04:05Z]\na held line from the room"
	r := inboundJournalRecord{Phase: "concluded", TS: at, DeliveredAt: at, Provider: "slack", Channel: "C1", MessageTS: "1700000000.000200",
		ReceiptID: "ir-redrive", Status: "pending", TargetSessions: []string{"s1"}, HandoffSessions: []string{"s1"},
		ProofKind: "extmsg", PayloadSHA256: ingestionDigest(payload)}
	other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "an earlier line elsewhere")
	mine := gcExtmsgReminder("C1", r.MessageTS, "Example Person", payload)
	landedAt := at.Add(4*time.Minute + 15*time.Second)

	for name, block := range map[string]string{
		"single":        gcDeferredBlock(mine),
		"second of two": gcDeferredBlock(other, mine),
		"first of two":  gcDeferredBlock(mine, other),
	} {
		if ingestionProof(hookEntry(t, "hook-"+name, landedAt, block), r) == nil {
			t.Errorf("%s: gc's deferred block did not prove ingestion", name)
		}
	}
	block := gcDeferredBlock(other, mine)
	// The same block as a user turn (a runtime that drains into input) counts.
	user, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u-1", "timestamp": landedAt,
		"message": map[string]any{"role": "user", "content": block}})
	if ingestionProof(user, r) == nil {
		t.Error("deferred block as user input did not prove ingestion")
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

	cfg := coalescingTestConfig(gcSrv.URL, 60*time.Millisecond)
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
	waitFor(t, "the burst's flush", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(inbounds) == 1
	})
	time.Sleep(150 * time.Millisecond)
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
