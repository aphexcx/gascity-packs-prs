package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHandoffCity models a single session bead whose underlying conversation
// switches from an ending conversation to a fresh successor conversation across
// a handoff, while serving /extmsg/inbound, /extmsg/receipts/{id},
// /session/{id}/transcript, and /session/{id}/messages.
type fakeHandoffCity struct {
	mu                  sync.Mutex
	sessionBead         string
	activeConv          string
	transcripts         map[string][]json.RawMessage
	inboundReceipts     map[string]string
	pollResponses       map[string]string
	extmsgPosts         []externalInboundMessage
	sessionDirectPosts  []string
	newConvDeliveries   map[string]int
	nextEntrySeq        int
	clock               func() time.Time
	autoAppendNewConv   bool
	pane                string             // the end of the session's pane, as gc shows it
	directAnswer        func(n int) string // to the nth direct post: "" the usual receipt, "refused", "no answer", or a body
	transcriptReads     int
}

func newFakeHandoffCity(sessionBead, initialConv string, clock func() time.Time) *fakeHandoffCity {
	return &fakeHandoffCity{
		sessionBead:       sessionBead,
		activeConv:        initialConv,
		transcripts:       map[string][]json.RawMessage{},
		inboundReceipts:   map[string]string{},
		pollResponses:     map[string]string{},
		newConvDeliveries: map[string]int{},
		clock:             clock,
		autoAppendNewConv: true,
	}
}

func (f *fakeHandoffCity) appendEntry(conv string, raw json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transcripts[conv] = append(f.transcripts[conv], raw)
}

func (f *fakeHandoffCity) setActiveConv(conv string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.activeConv = conv
}

func (f *fakeHandoffCity) deliveriesFor(conv, needle string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, raw := range f.transcripts[conv] {
		if strings.Contains(string(raw), needle) {
			n++
		}
	}
	return n
}

func (f *fakeHandoffCity) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/extmsg/inbound"):
			var req struct {
				Message externalInboundMessage `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.extmsgPosts = append(f.extmsgPosts, req.Message)
			body := f.inboundReceipts[req.Message.ProviderMessageID]
			if body == "" {
				body = fmt.Sprintf(`{"delivery":{"receipt_id":"rcpt-ext-%d","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`, len(f.extmsgPosts), f.sessionBead)
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)

		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/extmsg/inbound/receipts/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			f.mu.Lock()
			body := f.pollResponses[id]
			f.mu.Unlock()
			if body == "" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/session/"+f.sessionBead+"/messages"):
			var req gcSessionMessageRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.sessionDirectPosts = append(f.sessionDirectPosts, req.Message)
			answer := ""
			if f.directAnswer != nil {
				answer = f.directAnswer(len(f.sessionDirectPosts))
			}
			switch answer {
			case "":
			case "refused":
				f.mu.Unlock()
				http.Error(w, `{"detail":"conflict: a prompt waits for its answer"}`, http.StatusConflict)
				return
			case "no answer":
				f.mu.Unlock()
				panic(http.ErrAbortHandler) // the connection closes
			default:
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, answer)
				return
			}
			conv := f.activeConv
			f.nextEntrySeq++
			entryID := fmt.Sprintf("direct-%s-%d", conv, f.nextEntrySeq)
			if f.autoAppendNewConv {
				entry := mustMarshalRaw(map[string]any{
					"type":        "user",
					"uuid":        entryID,
					"sessionId":   conv,
					"isSidechain": false,
					"timestamp":   f.clock().UTC().Format(time.RFC3339Nano),
					"message": map[string]any{
						"role":    "user",
						"content": req.Message,
					},
				})
				f.transcripts[conv] = append(f.transcripts[conv], entry)
			}
			receipt := fmt.Sprintf(`{"delivery":{"receipt_id":"rcpt-dir-%d","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`, f.nextEntrySeq, f.sessionBead)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, receipt)

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/"+f.sessionBead+"/transcript"):
			f.mu.Lock()
			f.transcriptReads++
			conv := f.activeConv
			msgs := append([]json.RawMessage(nil), f.transcripts[conv]...)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"id":         f.sessionBead,
				"format":     "raw",
				"messages":   msgs,
				"pagination": map[string]any{"has_older_messages": false},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/"+f.sessionBead):
			w.Header().Set("Content-Type", "application/json")
			f.mu.Lock()
			pane := f.pane
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"id": f.sessionBead, "alias": "mayor", "session_name": "mayor", "last_output": pane})

		default:
			http.NotFound(w, r)
		}
	})
}

func mustMarshalRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func fakeExtmsgReminder(channel, actorName, text, msgTS, threadTS string) string {
	footer := "\n\nMessage id: " + msgTS
	if threadTS != "" {
		footer += " (in thread " + threadTS + ")"
	}
	replyTo := threadTS
	if replyTo == "" {
		replyTo = msgTS
	}
	return "<system-reminder>\nNew message in shared conversation slack/" + channel + ":\n\n- " + actorName + " (human): " + text + footer + "\n\nReply: gc slack reply-current --conversation-id " + channel + " --reply-to " + replyTo + " --body-file <file>\n</system-reminder>"
}

func fakeDeferredHookSuccess(conv, uuid string, at time.Time, channel, actorName, text, msgTS, threadTS string) json.RawMessage {
	footer := "\n\nMessage id: " + msgTS
	if threadTS != "" {
		footer += " (in thread " + threadTS + ")"
	}
	replyTo := threadTS
	if replyTo == "" {
		replyTo = msgTS
	}
	content := "Current time: test\n<system-reminder>\nYou have 1 deferred reminder that was queued until a safe boundary:\n\n- [session] \nNew message in shared conversation slack/" + channel + ":\n\n- " + actorName + " (human): " + text + footer + "\n\nReply: gc slack reply-current --conversation-id " + channel + " --reply-to " + replyTo + " --body-file <file>\n\nHandle them after this turn.\n</system-reminder>"
	return mustMarshalRaw(map[string]any{
		"type":        "attachment",
		"uuid":        uuid,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.UTC().Format(time.RFC3339Nano),
		"attachment": map[string]any{
			"type":      "hook_success",
			"hookName":  "UserPromptSubmit",
			"hookEvent": "UserPromptSubmit",
			"content":   content,
			"stdout":    content + "\n",
			"exitCode":  0,
		},
	})
}

func fakeQueuedCommandEntry(conv, uuid string, at time.Time, rendered string) json.RawMessage {
	return mustMarshalRaw(map[string]any{
		"type":        "attachment",
		"uuid":        uuid,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.UTC().Format(time.RFC3339Nano),
		"attachment": map[string]any{
			"type":   "queued_command",
			"prompt": rendered,
		},
		"rendered": []map[string]any{
			{"content": rendered},
		},
	})
}

func fakeUserEntry(conv, uuid string, at time.Time, content string) json.RawMessage {
	return mustMarshalRaw(map[string]any{
		"type":        "user",
		"uuid":        uuid,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	})
}

func fakeHandoffRequestEntries(conv string, at time.Time) []json.RawMessage {
	toolUse := mustMarshalRaw(map[string]any{
		"type":        "assistant",
		"uuid":        "handoff-call-" + conv,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{
			"role":        "assistant",
			"stop_reason": "tool_use",
			"content": []map[string]any{
				{
					"type": "tool_use",
					"id":   "toolu_handoff_1",
					"name": "Bash",
					"input": map[string]any{
						"command": "gc handoff \"handoff subject\" \"handoff body\"",
					},
				},
			},
		},
	})
	toolResult := mustMarshalRaw(map[string]any{
		"type":        "user",
		"uuid":        "handoff-res-" + conv,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.Add(5 * time.Second).UTC().Format(time.RFC3339Nano),
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{
					"type":        "tool_result",
					"tool_use_id": "toolu_handoff_1",
					"content":     "Handoff: sent mail mail-handoff-1, requesting restart...",
					"is_error":    false,
				},
			},
		},
	})
	return []json.RawMessage{toolUse, toolResult}
}

func fakeAssistantEntry(conv, uuid string, at time.Time, stopReason string) json.RawMessage {
	content := []map[string]any{{"type": "text", "text": "handling message"}}
	if stopReason == "tool_use" {
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    "toolu_react_cut",
			"name":  "Bash",
			"input": map[string]any{"command": "gc slack react --emoji eyes"},
		})
	}
	return mustMarshalRaw(map[string]any{
		"type":        "assistant",
		"uuid":        uuid,
		"sessionId":   conv,
		"isSidechain": false,
		"timestamp":   at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{
			"role":        "assistant",
			"stop_reason": stopReason,
			"content":     content,
		},
	})
}

func fakeCostStateExit(conv string) json.RawMessage {
	return mustMarshalRaw(map[string]any{
		"type":      "cost-state",
		"sessionId": conv,
	})
}

func newHandoffTestHarness(t *testing.T, city *fakeHandoffCity, now *time.Time) (config, *ingestionObserver, *httptest.Server) {
	t.Helper()
	t.Setenv("SLACK_INBOUND_HOLD_NOTICE", "off")
	t.Setenv("SLACK_INGESTION_OBSERVER_DISABLED", "")
	srv := httptest.NewServer(city.handler())
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	j := &inboundJournal{
		dir: filepath.Join(dir, "journal"),
		now: func() time.Time { return *now },
	}
	cfg := config{
		cityPath:             dir,
		cityName:             "test-city",
		provider:             "slack",
		gcAPIBase:            srv.URL,
		deliveryReceiptGate:  true,
		inboundDeadLetterDir: filepath.Join(dir, "dead-letter"),
		inboundJournal:       j,
		coalescer:            newInboundCoalescer(time.Second, nil),
		deliveredIDs:         newDeliveredIDs(),
		channelClaims:        newEventDedupCache(eventDedupTTL),
		peerContext:          newPeerContextBuffer(),
		replyHelp:            newOncePerChannel(),
		postFailures:         newRepeatedFailureLog(),
	}
	if err := installInboundRecovery(&cfg); err != nil {
		t.Fatalf("installInboundRecovery: %v", err)
	}
	cfg.inboundRecovery.now = func() time.Time { return *now }

	obs := &ingestionObserver{
		cfg:    cfg,
		now:    func() time.Time { return *now },
		notify: func(context.Context, []inboundJournalRecord) error { return nil },
	}
	obs.fetch = obs.fetchTranscript
	return cfg, obs, srv
}

func journalHasStatus(t *testing.T, j *inboundJournal, channel, ts, status string) (inboundJournalRecord, bool) {
	t.Helper()
	for _, row := range ingestionJournalRows(t, j) {
		if row.Channel == channel && row.MessageTS == ts && row.Status == status {
			return row, true
		}
	}
	return inboundJournalRecord{}, false
}

// TestHandoffReplaySequenceRows708To713 replays the measured handoff incident
// sequence (rows 708-713) with invented IDs and two fake conversations on one
// session bead:
//   - Message A (a founder's DM): accepted as "delivered" while the old
//     conversation is mid-handoff, absorbed as a queued_command whose follow-up
//     tool_use is cut off by restart -> must NOT be marked ingested in the old
//     conversation and MUST reach the new conversation exactly once.
//   - Message B (a first DM from a person): accepted as "pending" moments
//     before the old conversation exits, concludes "pending" without byte proof
//     5s later, then arrives in the new conversation via deferred-reminder
//     hook_success and receives a reaction -> must NEVER be dead-lettered and
//     must settle cleanly as arrived without duplicate POSTs.
func TestHandoffReplaySequenceRows708To713(t *testing.T) {
	base := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-1"
		convOld     = "conv-old-1"
		convNew     = "conv-new-2"
		chanFounder = "DTEST01"
		threadA     = "1700000010.000100"
		msgATS      = "1700000100.000100"
		msgAText    = "is the map status check live yet?"
		chanPerson  = "DTEST02"
		msgBTS      = "1700000120.000200"
		msgBText    = "copper kites and plum lanterns arrive by tuesday"
	)

	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.inboundReceipts[msgATS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-handoff-a","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		sessionBead,
	)
	city.inboundReceipts[msgBTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-handoff-b","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)
	city.pollResponses["rcpt-handoff-b"] = fmt.Sprintf(
		`{"receipt_id":"rcpt-handoff-b","state":"concluded","delivery":{"receipt_id":"rcpt-handoff-b","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)

	// Old conversation is already alive and starts a handoff.
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start", base.Add(-10*time.Minute), "mayor boot prompt"))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-boot-done", base.Add(-9*time.Minute), "end_turn"))
	for _, e := range fakeHandoffRequestEntries(convOld, base.Add(-2*time.Second)) {
		city.appendEntry(convOld, e)
	}

	cfg, obs, _ := newHandoffTestHarness(t, city, &now)

	// Row 708: Message A accepted as delivered into the ending conversation.
	msgA := externalInboundMessage{
		ProviderMessageID: msgATS,
		ReplyToMessageID:  threadA,
		Conversation:      conversationRef{Provider: "slack", ConversationID: chanFounder, Kind: "dm"},
		Actor:             externalActor{ID: "UEXAMPLE1", DisplayName: "Founder One"},
		Text:              msgAText,
		DedupKey:          "slack-" + msgATS,
		ReceivedAt:        now,
		injectionStartedAt: now,
	}
	rcptA, err := postInboundWithReceipt(cfg, msgA)
	if err != nil {
		t.Fatalf("post msgA: %v", err)
	}
	if rcptA.verdict(cfg.deliveryReceiptGate) != receiptVouched {
		t.Fatalf("msgA verdict = %v, want receiptVouched", rcptA.verdict(cfg.deliveryReceiptGate))
	}

	// Old conversation absorbs Message A as a queued_command (input-creation
	// timestamp slightly before handoff return), emits an incomplete tool_use
	// cut off by restart, and never completes end_turn.
	renderedA := fakeExtmsgReminder(chanFounder, "Founder One", msgAText, msgATS, threadA)
	city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-a", now.Add(-500*time.Millisecond), renderedA))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-cut-react", now.Add(19*time.Second), "tool_use"))

	// Row 709-710 timing: observer polls while old conversation is still active.
	now = base.Add(14 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (old conv): %v", err)
	}
	if row, ok := journalHasStatus(t, cfg.inboundJournal, chanFounder, msgATS, "ingested"); ok {
		t.Fatalf("message A falsely marked ingested from queued_command in ending conversation: %+v", row)
	}

	// Row 711: Message B accepted as pending right as old conversation exits.
	now = base.Add(22 * time.Second)
	city.appendEntry(convOld, fakeCostStateExit(convOld))
	msgB := externalInboundMessage{
		ProviderMessageID: msgBTS,
		Conversation:      conversationRef{Provider: "slack", ConversationID: chanPerson, Kind: "dm"},
		Actor:             externalActor{ID: "UEXAMPLE2", DisplayName: "Person Two"},
		Text:              msgBText,
		DedupKey:          "slack-" + msgBTS,
		ReceivedAt:        now,
		injectionStartedAt: now,
	}
	rcptB, err := postInboundWithReceipt(cfg, msgB)
	if err != nil {
		t.Fatalf("post msgB: %v", err)
	}
	if rcptB.verdict(cfg.deliveryReceiptGate) != receiptHeld {
		t.Fatalf("msgB verdict = %v, want receiptHeld", rcptB.verdict(cfg.deliveryReceiptGate))
	}
	if err := cfg.inboundRecovery.hold(pendingChannelInbound{inbound: msgB}, rcptB, true); err != nil {
		t.Fatalf("hold msgB: %v", err)
	}

	// Row 712 (t+5s): receipt poll returns concluded + still pending.
	now = base.Add(27 * time.Second)
	cfg.inboundRecovery.tick(false)
	keyB := recoveryKey(msgB)
	gotB := cfg.inboundRecovery.state.Entries[keyB]
	if !gotB.DeadLetteredAt.IsZero() || gotB.ReplayBlockedReason != "" {
		t.Fatalf("message B was prematurely dead-lettered at concluded-pending: dead_at=%v blocked=%q", gotB.DeadLetteredAt, gotB.ReplayBlockedReason)
	}
	if gotB.Attempts != 0 {
		t.Fatalf("message B should not have been re-posted while uncertain: attempts=%d", gotB.Attempts)
	}
	if deadCounts := cfg.inboundRecovery.counts()[chanPerson]; deadCounts.Dead != 0 || deadCounts.ByHand != 0 {
		t.Fatalf("message B created false dead-letter counts: %+v", deadCounts)
	}

	// Handoff finishes: new conversation starts at t+49s with its first prompt
	// and receives Message B via UserPromptSubmit hook_success deferred reminder.
	now = base.Add(49 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot-prompt", now, "new mayor startup prompt"))
	city.appendEntry(convNew, fakeDeferredHookSuccess(convNew, "new-hook-b", now.Add(2*time.Second), chanPerson, "Person Two", msgBText, msgBTS, ""))

	// Observer runs on the new conversation:
	//  - Message A must be delivered to convNew.
	//  - Message B must be settled as arrived (never dead-lettered).
	now = base.Add(55 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (new conv #1): %v", err)
	}

	// Second and third observer passes must prove Message A ingested in convNew
	// and never deliver it a second time.
	now = base.Add(60 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (new conv #2): %v", err)
	}
	now = base.Add(65 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (new conv #3): %v", err)
	}

	if got := city.deliveriesFor(convNew, msgATS); got != 1 {
		t.Fatalf("message A deliveries in new conversation = %d, want exactly 1", got)
	}
	rowA, ok := journalHasStatus(t, cfg.inboundJournal, chanFounder, msgATS, "ingested")
	if !ok {
		t.Fatalf("message A was never marked ingested after reaching new conversation")
	}
	if rowA.Evidence == nil || !strings.HasPrefix(rowA.Evidence.EntryID, "direct-"+convNew+"-") {
		t.Fatalf("message A ingestion evidence did not come from new conversation: %+v", rowA.Evidence)
	}

	// Row 713: new conversation also reacts to Message B.
	now = base.Add(70 * time.Second)
	cfg.inboundJournal.recordSessionAct(ingestionSessionAct{
		Kind:      "reaction",
		Source:    "session_react",
		Channel:   chanPerson,
		MessageTS: msgBTS,
		SessionID: sessionBead,
		Emoji:     "eyes",
		Timestamp: now,
	})
	cfg.inboundRecovery.tick(false)

	gotB = cfg.inboundRecovery.state.Entries[keyB]
	if gotB.DeliveredAt.IsZero() {
		t.Fatalf("message B was not settled as arrived after appearing in new conversation: %+v", gotB)
	}
	if !gotB.DeadLetteredAt.IsZero() || gotB.ReplayBlockedReason != "" {
		t.Fatalf("message B must never be dead-lettered when it reached new conversation: dead_at=%v blocked=%q", gotB.DeadLetteredAt, gotB.ReplayBlockedReason)
	}
	if _, err := os.Stat(filepath.Join(cfg.inboundDeadLetterDir, chanPerson+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("unexpected dead-letter file created for arrived message B (err=%v)", err)
	}
	if alarms := cfg.inboundRecovery.deadLetterAlarmSet(now); len(alarms) != 0 {
		t.Fatalf("unexpected dead-letter alarms for arrived message B: %+v", alarms)
	}
}

// TestHandoffConcludedPendingArrivingInNewConvNotDeadLettered isolates rows
// 711-713 (Message B): a pending receipt that concludes still-pending during
// handoff and then arrives in the new conversation via deferred-reminder
// hook_success must never be dead-lettered and must settle without re-posting.
func TestHandoffConcludedPendingArrivingInNewConvNotDeadLettered(t *testing.T) {
	base := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-b"
		convOld     = "conv-old-b"
		convNew     = "conv-new-b"
		channel     = "DTEST02"
		msgTS       = "1700000150.000200"
		msgText     = "first dm during handoff restart"
	)

	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-b-only","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)
	city.pollResponses["rcpt-b-only"] = fmt.Sprintf(
		`{"receipt_id":"rcpt-b-only","state":"concluded","delivery":{"receipt_id":"rcpt-b-only","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
		sessionBead,
	)
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start", base.Add(-10*time.Minute), "boot"))
	city.appendEntry(convOld, fakeCostStateExit(convOld))

	cfg, obs, _ := newHandoffTestHarness(t, city, &now)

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
		t.Fatalf("post msgB: %v", err)
	}
	if err := cfg.inboundRecovery.hold(pendingChannelInbound{inbound: msg}, rcpt, true); err != nil {
		t.Fatalf("hold msgB: %v", err)
	}

	// Row 712 (t+5s): receipt poll concludes still pending.
	now = base.Add(5 * time.Second)
	cfg.inboundRecovery.tick(false)
	key := recoveryKey(msg)
	got := cfg.inboundRecovery.state.Entries[key]
	if !got.DeadLetteredAt.IsZero() || got.ReplayBlockedReason != "" {
		t.Fatalf("message B was prematurely dead-lettered at concluded-pending: dead_at=%v blocked=%q attempts=%d", got.DeadLetteredAt, got.ReplayBlockedReason, got.Attempts)
	}

	// New conversation boots and drains deferred reminder (hook_success).
	now = base.Add(49 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot", now.Add(-5*time.Second), "startup"))
	city.appendEntry(convNew, fakeDeferredHookSuccess(convNew, "new-hook-b", now, channel, "Person Two", msgText, msgTS, ""))

	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step: %v", err)
	}
	got = cfg.inboundRecovery.state.Entries[key]
	if got.DeliveredAt.IsZero() {
		t.Fatalf("message B not settled after appearing in new conversation transcript: %+v", got)
	}
	if !got.DeadLetteredAt.IsZero() || got.ReplayBlockedReason != "" {
		t.Fatalf("message B dead-lettered despite arrival: dead_at=%v blocked=%q", got.DeadLetteredAt, got.ReplayBlockedReason)
	}
	if got.Attempts != 0 {
		t.Fatalf("message B unexpectedly re-posted: attempts=%d", got.Attempts)
	}
	if _, err := os.Stat(filepath.Join(cfg.inboundDeadLetterDir, channel+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("unexpected dead-letter file exists for arrived message B (err=%v)", err)
	}
}

// TestHandoffQueuedCommandRunToCompletionCountsAsIngested verifies the second
// half of requirement 3a: if the ending conversation actually runs the
// queued_command to turn completion (end_turn), it counts as ingested and is
// NOT re-delivered to the new conversation.
func TestHandoffQueuedCommandRunToCompletionCountsAsIngested(t *testing.T) {
	base := time.Date(2026, 1, 15, 13, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-2"
		convOld     = "conv-old-2"
		convNew     = "conv-new-3"
		channel     = "DTEST01"
		msgTS       = "1700000200.000100"
		msgText     = "please confirm the deploy before handing off"
	)

	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-run-1","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		sessionBead,
	)
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start", base.Add(-5*time.Minute), "boot prompt"))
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
	city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-run", now.Add(time.Second), rendered))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-completed-turn", now.Add(4*time.Second), "end_turn"))
	city.appendEntry(convOld, fakeCostStateExit(convOld))

	now = base.Add(10 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (old conv): %v", err)
	}
	if _, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatalf("queued_command run to end_turn in ending conversation was not marked ingested")
	}

	// Switch to new conversation: must not duplicate.
	now = base.Add(30 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot", now, "new startup prompt"))
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (new conv): %v", err)
	}
	if got := city.deliveriesFor(convNew, msgTS); got != 0 {
		t.Fatalf("message already completed in old conversation was re-delivered to new conversation (%d times)", got)
	}
}

// TestHandoffAcceptedBetweenOldExitAndNewFirstPrompt verifies requirement 3a
// when a message is accepted after the old conversation exits and before the
// new conversation receives its first prompt.
func TestHandoffAcceptedBetweenOldExitAndNewFirstPrompt(t *testing.T) {
	base := time.Date(2026, 1, 15, 14, 0, 0, 0, time.UTC)
	now := base

	const (
		sessionBead = "sess-mayor-3"
		convOld     = "conv-old-3"
		convNew     = "conv-new-4"
		channel     = "DTEST01"
		msgTS       = "1700000300.000100"
		msgText     = "check release status after restart"
	)

	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.inboundReceipts[msgTS] = fmt.Sprintf(
		`{"delivery":{"receipt_id":"rcpt-gap-1","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		sessionBead,
	)
	// Old conversation already exited before message arrives.
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start", base.Add(-10*time.Minute), "boot"))
	city.appendEntry(convOld, fakeCostStateExit(convOld))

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

	// New conversation starts booting with no first prompt yet: do not deliver yet.
	now = base.Add(10 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, mustMarshalRaw(map[string]any{
		"type":      "system",
		"uuid":      "sys-init",
		"sessionId": convNew,
		"timestamp": now.UTC().Format(time.RFC3339Nano),
	}))
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (booting): %v", err)
	}
	if got := city.deliveriesFor(convNew, msgTS); got != 0 {
		t.Fatalf("delivered before new conversation received first prompt: got %d", got)
	}

	// First prompt arrives in convNew -> carry delivers exactly once.
	now = base.Add(20 * time.Second)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-first-prompt", now, "new conversation first prompt"))
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (ready #1): %v", err)
	}
	now = base.Add(25 * time.Second)
	if err := obs.step(context.Background()); err != nil {
		t.Fatalf("obs.step (ready #2): %v", err)
	}
	if got := city.deliveriesFor(convNew, msgTS); got != 1 {
		t.Fatalf("deliveries in new conversation = %d, want 1", got)
	}
	if _, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatalf("message delivered to new conversation was not marked ingested")
	}
}

// TestHandoffAlreadyDeadLetteredClearedOnProof verifies the second half of
// requirement 3b: an entry already dead-lettered as "verify by hand: delivery
// proof unavailable" is cleared/marked arrived when either transcript proof or
// session_act proof shows up, and remains cleared across recovery reload.
func TestHandoffAlreadyDeadLetteredClearedOnProof(t *testing.T) {
	for _, proofMode := range []string{"transcript_hook_success", "session_act_reaction"} {
		t.Run(proofMode, func(t *testing.T) {
			base := time.Date(2026, 1, 15, 15, 0, 0, 0, time.UTC)
			now := base

			const (
				sessionBead = "sess-mayor-4"
				convNew     = "conv-new-5"
				channel     = "DTEST02"
				msgTS       = "1700000400.000200"
				msgText     = "arrived after being dead-lettered"
			)

			city := newFakeHandoffCity(sessionBead, convNew, func() time.Time { return now })
			city.inboundReceipts[msgTS] = fmt.Sprintf(
				`{"delivery":{"receipt_id":"rcpt-dl-1","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
				sessionBead,
			)
			city.pollResponses["rcpt-dl-1"] = fmt.Sprintf(
				`{"receipt_id":"rcpt-dl-1","state":"concluded","delivery":{"receipt_id":"rcpt-dl-1","status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`,
				sessionBead,
			)

			cfg, obs, _ := newHandoffTestHarness(t, city, &now)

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
			if err := cfg.inboundRecovery.hold(pendingChannelInbound{inbound: msg}, rcpt, true); err != nil {
				t.Fatalf("hold msg: %v", err)
			}

			// First poll sees concluded-pending; advance past grace window so it
			// legitimately retires to dead letter with "verify by hand".
			now = base.Add(6 * time.Second)
			cfg.inboundRecovery.tick(false)
			now = base.Add(4 * time.Minute)
			cfg.inboundRecovery.tick(false)

			key := recoveryKey(msg)
			dl := cfg.inboundRecovery.state.Entries[key]
			if dl.DeadLetteredAt.IsZero() || dl.ReplayBlockedReason == "" {
				t.Fatalf("expected entry to be dead-lettered after grace window expiry: %+v", dl)
			}
			if counts := cfg.inboundRecovery.counts()[channel]; counts.ByHand != 1 {
				t.Fatalf("expected ByHand=1 before proof arrives, got %+v", counts)
			}

			// Now proof arrives in the new conversation.
			now = base.Add(5 * time.Minute)
			switch proofMode {
			case "transcript_hook_success":
				city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot", now.Add(-10*time.Second), "startup"))
				city.appendEntry(convNew, fakeDeferredHookSuccess(convNew, "new-hook-dl", now, channel, "Person Two", msgText, msgTS, ""))
				if err := obs.step(context.Background()); err != nil {
					t.Fatalf("obs.step: %v", err)
				}
			case "session_act_reaction":
				cfg.inboundJournal.recordSessionAct(ingestionSessionAct{
					Kind:      "reaction",
					Source:    "session_react",
					Channel:   channel,
					MessageTS: msgTS,
					SessionID: sessionBead,
					Emoji:     "eyes",
					Timestamp: now,
				})
				if err := obs.step(context.Background()); err != nil {
					t.Fatalf("obs.step: %v", err)
				}
			}

			got := cfg.inboundRecovery.state.Entries[key]
			if got.DeliveredAt.IsZero() {
				t.Fatalf("already dead-lettered entry was not marked arrived on %s proof: %+v", proofMode, got)
			}
			if got.ReplayBlockedReason != "" {
				t.Fatalf("already dead-lettered entry kept ReplayBlockedReason=%q after %s proof", got.ReplayBlockedReason, proofMode)
			}
			if counts := cfg.inboundRecovery.counts()[channel]; counts.ByHand != 0 || counts.Dead != 0 || counts.Held != 0 {
				t.Fatalf("dead-letter counts not cleared after %s proof: %+v", proofMode, counts)
			}
			if alarms := cfg.inboundRecovery.deadLetterAlarmSet(now); len(alarms) != 0 {
				t.Fatalf("dead-letter alarms not cleared after %s proof: %+v", proofMode, alarms)
			}

			// Reload recovery from disk + dead-letter history to prove persistence.
			reloaded, err := newInboundRecovery(cfg.inboundRecovery.path, cfg.inboundDeadLetterDir)
			if err != nil {
				t.Fatalf("reload recovery: %v", err)
			}
			if err := reloaded.importDeadLetters(); err != nil {
				t.Fatalf("reload importDeadLetters: %v", err)
			}
			gotReload := reloaded.state.Entries[key]
			if gotReload.DeliveredAt.IsZero() || gotReload.ReplayBlockedReason != "" {
				t.Fatalf("cleared dead-letter state did not survive reload: %+v", gotReload)
			}
			if counts := reloaded.counts()[channel]; counts.ByHand != 0 || counts.Dead != 0 {
				t.Fatalf("reloaded dead-letter counts not zero: %+v", counts)
			}
		})
	}
}

// TestLivingConversationIngestedNotDeliveredAgain verifies requirement 3c:
// a message delivered and ingested in a living conversation (either as a user
// prompt or a queued_command with no handoff/restart) is never delivered again.
func TestLivingConversationIngestedNotDeliveredAgain(t *testing.T) {
	for _, entryKind := range []string{"user", "queued_command"} {
		t.Run(entryKind, func(t *testing.T) {
			base := time.Date(2026, 1, 15, 16, 0, 0, 0, time.UTC)
			now := base

			const (
				sessionBead = "sess-mayor-live"
				convLive    = "conv-live-1"
				convLater   = "conv-later-2"
				channel     = "DTEST03"
				msgTS       = "1700000500.000100"
				msgText     = "regular update in a living session"
			)

			city := newFakeHandoffCity(sessionBead, convLive, func() time.Time { return now })
			city.inboundReceipts[msgTS] = fmt.Sprintf(
				`{"delivery":{"receipt_id":"rcpt-live-1","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
				sessionBead,
			)
			city.appendEntry(convLive, fakeUserEntry(convLive, "live-boot", base.Add(-15*time.Minute), "living boot prompt"))
			city.appendEntry(convLive, fakeAssistantEntry(convLive, "live-boot-done", base.Add(-14*time.Minute), "end_turn"))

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

			rendered := fakeExtmsgReminder(channel, "Sender Three", msgText, msgTS, "")
			if entryKind == "user" {
				city.appendEntry(convLive, fakeUserEntry(convLive, "live-user-msg", now.Add(time.Second), rendered))
			} else {
				city.appendEntry(convLive, fakeQueuedCommandEntry(convLive, "live-queued-msg", now.Add(time.Second), rendered))
			}

			now = base.Add(5 * time.Second)
			if err := obs.step(context.Background()); err != nil {
				t.Fatalf("obs.step #1: %v", err)
			}
			if _, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
				t.Fatalf("message in living conversation (%s) was not marked ingested", entryKind)
			}

			// Repeated observer passes and even a subsequent handoff must not redeliver.
			now = base.Add(15 * time.Second)
			if err := obs.step(context.Background()); err != nil {
				t.Fatalf("obs.step #2: %v", err)
			}
			now = base.Add(60 * time.Second)
			city.setActiveConv(convLater)
			city.appendEntry(convLater, fakeUserEntry(convLater, "later-boot", now, "later startup prompt"))
			if err := obs.step(context.Background()); err != nil {
				t.Fatalf("obs.step #3 (after later handoff): %v", err)
			}

			city.mu.Lock()
			extPosts := len(city.extmsgPosts)
			dirPosts := len(city.sessionDirectPosts)
			city.mu.Unlock()
			if extPosts != 1 || dirPosts != 0 {
				t.Fatalf("living conversation message delivered more than once: extmsgPosts=%d sessionDirectPosts=%d", extPosts, dirPosts)
			}
		})
	}
}

func TestHandoffTranscriptAnalysisAndDeferredHookGuards(t *testing.T) {
	base := time.Date(2026, 1, 15, 17, 0, 0, 0, time.UTC)

	t.Run("commandRequestsRestart", func(t *testing.T) {
		cases := []struct {
			cmd  string
			want bool
		}{
			{`gc handoff "subj" "body"`, true},
			{`cd /tmp && wc -c < f && /usr/local/bin/gc handoff "a" "b" | tail -4`, true},
			{`FOO=1 gc session restart`, true},
			{`echo "gc handoff"`, false},
			{`rg "gc handoff" README.md`, false},
			{`gc mail send mayor -s "handoff" -m "gc handoff"`, false},
		}
		for _, tc := range cases {
			if got := commandRequestsRestart(tc.cmd); got != tc.want {
				t.Errorf("commandRequestsRestart(%q) = %v, want %v", tc.cmd, got, tc.want)
			}
		}
	})

	t.Run("failed_handoff_does_not_mark_conversation_ending", func(t *testing.T) {
		const conv = "conv-live-failed-handoff"
		r := ingestionTestRecord("1700000600.000100", base, "message after failed handoff")
		rendered := fakeExtmsgReminder(r.Channel, "Sender", "message after failed handoff", r.MessageTS, r.ThreadTS)
		msgs := []json.RawMessage{
			mustMarshalRaw(map[string]any{
				"type":      "assistant",
				"uuid":      "call-fail",
				"sessionId": conv,
				"timestamp": base.Add(-10 * time.Second).UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role":        "assistant",
					"stop_reason": "tool_use",
					"content": []map[string]any{
						{"type": "tool_use", "id": "toolu_fail", "name": "Bash", "input": map[string]any{"command": `gc handoff "too long"`}},
					},
				},
			}),
			mustMarshalRaw(map[string]any{
				"type":      "user",
				"uuid":      "res-fail",
				"sessionId": conv,
				"timestamp": base.Add(-9 * time.Second).UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role": "user",
					"content": []map[string]any{
						{"type": "tool_result", "tool_use_id": "toolu_fail", "content": "error: subject too long", "is_error": true},
					},
				},
			}),
			fakeQueuedCommandEntry(conv, "q-after-fail", base.Add(time.Second), rendered),
		}
		if proof := ingestionTranscriptProof(msgs, r); proof == nil {
			t.Fatal("failed gc handoff falsely poisoned living conversation queued_command proof")
		}
	})

	// A line that a tool hook gave to a conversation on its way out counts like
	// one that was typed during its turn: only when that turn was finished.
	t.Run("tool_hook_in_an_ending_conversation", func(t *testing.T) {
		const toolConv = "conv-tool-hook"
		r := ingestionTestRecord("1700000602.000100", base, "pebbles counted under the cedar bridge")
		handOver := gcToolContext(ingestionTestReminder(r, "pebbles counted under the cedar bridge"))
		var given map[string]any
		if err := json.Unmarshal(toolHookEntry(t, "given", base.Add(time.Second), "PostToolUse", handOver), &given); err != nil {
			t.Fatal(err)
		}
		given["sessionId"] = toolConv
		msgs := []json.RawMessage{fakeUserEntry(toolConv, "start", base.Add(-time.Minute), "boot prompt")}
		msgs = append(msgs, mustMarshalRaw(given))
		if ingestionTranscriptProof(msgs, r) == nil {
			t.Fatal("a living conversation was given the line")
		}
		ending := append(msgs[:1:1], fakeHandoffRequestEntries(toolConv, base.Add(-2*time.Second))...)
		ending = append(ending, msgs[1])
		if proof := ingestionTranscriptProof(ending, r); proof != nil {
			t.Fatalf("counted before the ending conversation finished its turn: %+v", proof)
		}
		ending = append(ending, fakeAssistantEntry(toolConv, "finished", base.Add(4*time.Second), "end_turn"))
		if ingestionTranscriptProof(ending, r) == nil {
			t.Fatal("the ending conversation finished its turn with the line")
		}
	})

	t.Run("deferred_hook_rejects_spoof_and_nonzero_exit", func(t *testing.T) {
		r := ingestionTestRecord("1700000601.000100", base, "real deferred body")
		// Quoted inside a normal user message must NOT match deferred hook format.
		deferredContent := "Current time: test\n<system-reminder>\nYou have 1 deferred reminder that was queued until a safe boundary:\n\n- [session] \nNew message in shared conversation slack/" + r.Channel + ":\n\n- Sender (human): real deferred body\n\nMessage id: " + r.MessageTS + " (in thread " + r.ThreadTS + ")\n\nReply: gc slack reply-current --conversation-id " + r.Channel + " --reply-to " + r.ThreadTS + " --body-file <file>\n\nHandle them after this turn.\n</system-reminder>"
		spoofUser := fakeUserEntry("conv-x", "u-spoof", base.Add(time.Second), deferredContent)
		if proof := ingestionProof(spoofUser, r); proof != nil {
			t.Fatalf("user entry spoofing deferred reminder matched: %+v", proof)
		}
		// Non-zero exitCode hook_success must NOT match.
		failedHook := mustMarshalRaw(map[string]any{
			"type":      "attachment",
			"uuid":      "h-fail",
			"sessionId": "conv-x",
			"timestamp": base.Add(time.Second).UTC().Format(time.RFC3339Nano),
			"attachment": map[string]any{
				"type":      "hook_success",
				"hookName":  "UserPromptSubmit",
				"hookEvent": "UserPromptSubmit",
				"content":   deferredContent,
				"exitCode":  1,
			},
		})
		if proof := ingestionProof(failedHook, r); proof != nil {
			t.Fatalf("non-zero exitCode hook_success matched: %+v", proof)
		}
		// Valid hook_success with exitCode 0 matches exact SHA.
		okHook := fakeDeferredHookSuccess("conv-x", "h-ok", base.Add(time.Second), r.Channel, "Sender", "real deferred body", r.MessageTS, r.ThreadTS)
		if proof := ingestionProof(okHook, r); proof == nil || proof.EntryID != "h-ok" {
			t.Fatalf("valid hook_success did not match: %+v", proof)
		}
		// Wrong payload digest must NOT match.
		wrongBody := fakeDeferredHookSuccess("conv-x", "h-wrong", base.Add(time.Second), r.Channel, "Sender", "different body", r.MessageTS, r.ThreadTS)
		if proof := ingestionProof(wrongBody, r); proof != nil {
			t.Fatalf("mismatched body in hook_success matched: %+v", proof)
		}
	})
}

