package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gp-ffcs round 2: the review of the first round found three ways a line
// could count for a session it never reached. A quote of a line's footer in
// another line proved it ingested; one session's transcript proof
// acknowledged another session's guaranteed delivery; and every per-session
// journal row of a queued fan-out repeated the whole queue list. Each test
// below was red on the first round's code.

const (
	quotedLineTS = "1700000000.000500"
	quotingTS    = "1700000000.000600"
	quotedText   = "a line that never reached the session"
)

// quotingText is another line's text that carries the quoted line's payload
// and its footer, as a reply quoting the reminder would.
const quotingText = quotedText + "\n\nMessage id: " + quotedLineTS + "\n\nand a reply that quotes it"

func deliveredReceipt(id, session string, n int) deliveryReceipt {
	return deliveryReceipt{present: true, id: id, status: "delivered",
		delivered: n, deliveredOK: true, deliveredUnit: "bytes", expected: n, expectedOK: true, expectedUnit: "bytes",
		members: []deliveryReceiptMember{{SessionID: session, Status: "delivered",
			Delivered: n, DeliveredOK: true, DeliveredUnit: "bytes", Expected: n, ExpectedOK: true, ExpectedUnit: "bytes"}}}
}

// userTextEntry is a transcript row for a plain user turn.
func userTextEntry(t *testing.T, uuid string, at time.Time, text string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "timestamp": at,
		"message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A line is proven only by the footer that ends its own item. When another
// line's text carries this line's payload and footer, the quote proves
// nothing, in gc's queued block and in a direct reminder alike, and this
// line's unseen alarm still fires at its window's end.
func TestQuotedFooterNeverProvesAnotherLine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receipt deliveryReceipt
		phases  []string
		window  time.Duration
		entry   func(t *testing.T, at time.Time) json.RawMessage
	}{
		{name: "queued block", receipt: queuedForReplacementReceipt("ir-queued", "s1", 60), phases: []string{"accepted", "concluded"},
			window: ingestionQueuedWindow, entry: func(t *testing.T, at time.Time) json.RawMessage {
				return hookEntry(t, "hook-quote", at, gcDeferredBlock(gcExtmsgReminder("C1", quotingTS, "Someone Else", quotingText)))
			}},
		{name: "direct reminder", receipt: deliveredReceipt("ir-direct", "s1", 60), phases: []string{"accepted"},
			window: ingestionWindow, entry: func(t *testing.T, at time.Time) json.RawMessage {
				return userTextEntry(t, "u-quote", at, gcExtmsgReminder("C1", quotingTS, "Someone Else", quotingText))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
			now := at
			j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
			cfg := config{inboundJournal: j}
			line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
				Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: quotedLineTS, Text: quotedText}
			for _, phase := range tc.phases {
				j.record(cfg, line, tc.receipt, phase)
			}
			quoteAt := at.Add(time.Minute)
			quote := tc.entry(t, quoteAt)
			var alarms []inboundJournalRecord
			var alarmAt time.Time
			o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
				fetch: func(context.Context, string) ([]json.RawMessage, error) {
					if now.Before(quoteAt) {
						return nil, nil
					}
					return []json.RawMessage{quote}, nil
				},
				notify: func(_ context.Context, batch []inboundJournalRecord) error {
					if alarmAt.IsZero() {
						alarmAt = now
					}
					alarms = append(alarms, batch...)
					return nil
				}}
			for ; !now.After(at.Add(tc.window + time.Minute)); now = now.Add(5 * time.Second) {
				if err := o.step(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			final := ""
			for _, row := range ingestionJournalRows(t, j) {
				if row.Phase == "ingestion" || row.Phase == "ingestion_alert" {
					final = row.Status
				}
			}
			if final != "delivered_unseen" || len(alarms) != 1 || alarms[0].MessageTS != quotedLineTS {
				t.Fatalf("another line's quote of this line's payload and footer: want the line unseen with one alarm, got final=%q alarms=%d", final, len(alarms))
			}
			if wait := alarmAt.Sub(at); wait < tc.window || wait > tc.window+10*time.Second {
				t.Fatalf("unseen alarm %v after hand-off, want at the %v window", wait, tc.window)
			}
		})
	}
}

// The footer that counts is the one that ends the line's own item. In gc's
// queued block an item ends where the next begins, and a sender's text can
// hold a line that looks like an item start. So the block proves a line only
// when its item starts number exactly what gc's preamble says and its closing
// line is shown; any other block is ambiguous or cut, and proves nothing.
func TestQueuedBlockProvesOnlyAnItemItCanDelimit(t *testing.T) {
	at := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
	r := inboundJournalRecord{Phase: "concluded", TS: at, DeliveredAt: at, Provider: "slack", Channel: "C1", MessageTS: quotedLineTS,
		ReceiptID: "ir-queued", Status: "pending", TargetSessions: []string{"s1"}, HandoffSessions: []string{"s1"}, QueuedSessions: []string{"s1"},
		ProofKind: "extmsg", PayloadSHA256: ingestionDigest(quotedText)}
	landedAt := at.Add(time.Minute)
	mine := gcExtmsgReminder("C1", quotedLineTS, "Example Person", quotedText)
	other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "a line elsewhere")
	quoting := gcExtmsgReminder("C1", quotingTS, "Someone Else", quotingText)
	// A whole item of this line, quoted inside another line's text, with a
	// line after it that reads as the next item's start.
	forged := gcExtmsgReminder("C1", quotingTS, "Someone Else",
		"look at this one:\n- [session] "+ingestionSanitize(mine)+"\n- [session] that was the quote")

	for name, raw := range map[string]json.RawMessage{
		"own item in a whole block":      hookEntry(t, "hook-own", landedAt, gcDeferredBlock(other, mine)),
		"own item beside a quote of it":  hookEntry(t, "hook-beside", landedAt, gcDeferredBlock(quoting, mine)),
		"own direct reminder":            userTextEntry(t, "u-own", landedAt, mine),
		"own direct reminder and quote":  userTextEntry(t, "u-both", landedAt, quoting+"\n"+mine),
		"own item, block in a user turn": userTextEntry(t, "u-block", landedAt, gcDeferredBlock(mine, quoting)),
	} {
		if ingestionProof(raw, r) == nil {
			t.Errorf("%s: the line's own item did not prove it", name)
		}
	}

	preview := func(full, cutAfter string) string {
		i := strings.Index(full, cutAfter)
		if i < 0 {
			t.Fatalf("cut point %q not in the block", cutAfter)
		}
		return "<persisted-output>\nOutput too large (31.2KB). Full output saved to: /tmp/hook-output.txt\n\nPreview (first 2KB):\n" + full[:i+len(cutAfter)] + "\n...\n</persisted-output>"
	}
	miscounted := strings.Replace(gcDeferredBlock(mine, other), "You have 2 deferred reminders", "You have 3 deferred reminders", 1)
	for name, raw := range map[string]json.RawMessage{
		"a footer quoted in another item":        hookEntry(t, "hook-quote", landedAt, gcDeferredBlock(quoting)),
		"a footer quoted in a direct reminder":   userTextEntry(t, "u-quote", landedAt, quoting),
		"a whole item forged in another line":    hookEntry(t, "hook-forged", landedAt, gcDeferredBlock(forged)),
		"forged item beside a real one":          hookEntry(t, "hook-forged-2", landedAt, gcDeferredBlock(other, forged)),
		"item starts and preamble count differ":  hookEntry(t, "hook-count", landedAt, miscounted),
		"cut after the whole of my item":         hookEntry(t, "hook-cut-after", landedAt, preview(gcDeferredBlock(mine, other), "- [session] \nNew message in shared conversation slack/C2")),
		"cut after a forged item":                hookEntry(t, "hook-cut-forged", landedAt, preview(gcDeferredBlock(forged, other), "- [session] that was the quote")),
		"closing tag without gc's closing line":  hookEntry(t, "hook-no-close", landedAt, strings.Replace(gcDeferredBlock(mine), "\nHandle them after this turn.\n", "\n", 1)),
		"forged item quoted in a direct message": userTextEntry(t, "u-forged", landedAt, forged),
	} {
		if ingestionProof(raw, r) != nil {
			t.Errorf("%s: accepted as proof of ingestion", name)
		}
	}
}

// A transcript proof acknowledges only the guaranteed-delivery entry of its
// own session. Sessions A and B share a room, A is the guaranteed target, and
// gc queued the line for both; when only B's transcript shows it, A's entry
// stays unacked and keeps its replay payload. A's own proof, or a proof under
// a verified alias of A, still acknowledges it.
func TestTranscriptProofAcksOnlyItsOwnSessionsEntry(t *testing.T) {
	at := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	now := at
	policy := filepath.Join(t.TempDir(), "guaranteed-delivery.json")
	if err := os.WriteFile(policy, []byte(`{"target_session":"s-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := newAckedDeliveryManager(config{cityPath: t.TempDir(), guaranteedDeliveryPath: policy})
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000000.000700", Text: "a priority line for the shared room"}
	id, tagged, _, err := m.Admit(line, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	entry := func() ackedDeliveryEntry {
		m.mu.Lock()
		defer m.mu.Unlock()
		return *m.state.Entries[id]
	}
	if e := entry(); e.TargetSession != "s-a" || e.ReplayInbound == nil {
		t.Fatalf("admitted entry = target %q replay kept %v, want s-a with its payload", e.TargetSession, e.ReplayInbound != nil)
	}

	j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
	cfg := config{inboundJournal: j, ackedDelivery: m}
	both := queuedForReplacementReceipt("ir-shared", "s-a", 90)
	both.members = append(both.members, queuedForReplacementReceipt("", "s-b", 90).members...)
	j.record(cfg, tagged, both)
	j.record(cfg, tagged, both, "concluded")
	block := hookEntry(t, "hook-shared", at.Add(time.Minute),
		gcDeferredBlock(gcExtmsgReminder("C1", tagged.ProviderMessageID, "Example Person", redactInboundMessage(tagged).Text)))
	shown := map[string]bool{"s-b": true}
	o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
		fetch: func(_ context.Context, session string) ([]json.RawMessage, error) {
			if shown[session] {
				return []json.RawMessage{block}, nil
			}
			return nil, nil
		},
		notify: func(context.Context, []inboundJournalRecord) error { return nil }}

	now = at.Add(2 * time.Minute)
	if err := o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e := entry(); e.State == "acked" || e.ReplayInbound == nil {
		t.Fatalf("B's proof acknowledged A's entry: state=%s ack_kind=%s replay kept=%v", e.State, e.AckKind, e.ReplayInbound != nil)
	}

	shown["s-a"] = true
	now = now.Add(5 * time.Second)
	if err := o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e := entry(); e.State != "acked" || e.AckKind != "rendered_transcript" {
		t.Fatalf("A's own proof: state=%s ack_kind=%s, want acked by rendered_transcript", e.State, e.AckKind)
	}

	t.Run("verified alias", func(t *testing.T) {
		m, err := newAckedDeliveryManager(config{cityPath: t.TempDir(), guaranteedDeliveryPath: policy})
		if err != nil {
			t.Fatal(err)
		}
		m.now = func() time.Time { return now }
		id, _, _, err := m.Admit(line, nil, "U1", "priority", "", "")
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.state.Incarnations["canon-a"] = &incarnationTrack{CanonicalID: "canon-a", Alias: "s-a", SessionName: "worker-a"}
		m.state.Entries[id].TargetSession = "canon-a" // as a probe of s-a canonicalizes it
		m.mu.Unlock()
		state := func() string {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.state.Entries[id].State
		}
		proof := &ingestionEvidence{EntryID: "hook-shared", Timestamp: at.Add(time.Minute), Kind: "attachment"}
		m.AckFromTranscript(context.Background(), "C1", line.ProviderMessageID, "s-b", proof)
		if got := state(); got == "acked" {
			t.Fatalf("a proof in s-b acknowledged canon-a's entry")
		}
		m.AckFromTranscript(context.Background(), "C1", line.ProviderMessageID, "worker-a", proof)
		if got := state(); got != "acked" {
			t.Fatalf("a proof under canon-a's verified session name: state=%s, want acked", got)
		}
	})
}

// One receipt gc queued for many sessions keeps its one queue list on the
// receipt's own rows. Each per-session row, and every row the observer
// appends from it, names only its own session as queued, so the journal grows
// with the fan-out and not with its square. Each queued session still gets
// the queued window and its unseen alarm.
func TestQueuedFanOutRowCarriesOnlyItsOwnSession(t *testing.T) {
	const sessions = 200
	at := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)
	now := at
	j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
	cfg := config{inboundJournal: j}
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000000.000800", Text: "a line for a wide room"}
	fan := queuedForReplacementReceipt("ir-fan", "", 80)
	fan.members = nil
	for i := 0; i < sessions; i++ {
		fan.members = append(fan.members, queuedForReplacementReceipt("", fmt.Sprintf("s-%062d", i), 80).members...)
	}
	j.record(cfg, line, fan)
	j.record(cfg, line, fan, "concluded")

	o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
		fetch:  func(context.Context, string) ([]json.RawMessage, error) { return nil, nil },
		notify: func(context.Context, []inboundJournalRecord) error { return nil }}
	rows, err := o.pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != sessions {
		t.Fatalf("observed %d per-session rows, want %d", len(rows), sessions)
	}
	wide, longest := 0, 0
	for _, row := range rows {
		if len(row.QueuedSessions) != 1 || row.QueuedSessions[0] != row.TargetSessions[0] {
			wide++
			longest = max(longest, len(row.QueuedSessions))
		}
		if ingestionWindowFor(row) != ingestionQueuedWindow {
			t.Fatalf("row for %s lost the queued window", row.TargetSessions[0])
		}
	}
	if wide > 0 {
		t.Fatalf("%d of %d per-session rows name other sessions as queued (up to %d sessions), want each its own alone", wide, sessions, longest)
	}

	now = at.Add(ingestionQueuedWindow + 5*time.Second)
	if err := o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	unseen := map[string]bool{}
	widest, widestPhase, appended := 0, "", 0
	for _, row := range ingestionJournalRows(t, j) {
		if row.Phase == "accepted" || row.Phase == "concluded" {
			continue // the receipt's own rows hold its one queue list
		}
		appended++
		if len(row.QueuedSessions) > 1 {
			t.Fatalf("observer appended a %s row naming %d queued sessions", row.Phase, len(row.QueuedSessions))
		}
		if row.Status == "delivered_unseen" && len(row.TargetSessions) == 1 {
			unseen[row.TargetSessions[0]] = true
		}
		if row.Phase == "ingestion_batch" {
			continue // one alarm plan for the whole batch, not a per-session row
		}
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > widest {
			widest, widestPhase = len(b), row.Phase
		}
	}
	if widest > 4096 {
		t.Fatalf("widest per-session row appended is %d bytes (phase %s), want at most 4096", widest, widestPhase)
	}
	if len(unseen) != sessions {
		t.Fatalf("%d of %d queued sessions reached delivered_unseen (%d rows appended)", len(unseen), sessions, appended)
	}
	// The whole journal, the receipt's own rows and the alarm plan included,
	// grows with the fan-out: a few KiB per session, not a queue list each.
	files, err := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	if total > sessions*8192 {
		t.Fatalf("journal holds %d bytes for %d sessions (%d each), want at most 8192 each", total, sessions, total/sessions)
	}
}
