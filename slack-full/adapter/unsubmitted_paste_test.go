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
	"sync/atomic"
	"testing"
	"time"
)

func unsubmittedPasteDeadLetters(t *testing.T, deadDir, channel string) []inboundDeadLetterRecord {
	t.Helper()
	path := filepath.Join(deadDir, safePathComponent(channel)+".jsonl")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read dead letters %s: %v", path, err)
	}
	var out []inboundDeadLetterRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec inboundDeadLetterRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode dead letter: %v", err)
		}
		out = append(out, rec)
	}
	return out
}

func setupUnsubmittedPasteEnv(t *testing.T, serverURL string, clock *time.Time) (config, *atomic.Int32, *deadLetterAlarm) {
	t.Helper()
	cfg := recoveryTestConfig(t, serverURL)
	var mails atomic.Int32
	cfg.deadLetterAlerts = &deadLetterAlerts{
		inFlight: make(map[string]*deadLetterMail),
		send: func(key, body string) (operatorMailReceipt, error) {
			mails.Add(1)
			return operatorMailReceipt{ID: "mail-fake-1", Notified: true}, nil
		},
	}
	cfg.inboundRecovery.deadLetterAlerts = cfg.deadLetterAlerts
	cfg.inboundRecovery.now = func() time.Time { return *clock }
	cfg.inboundJournal.now = func() time.Time { return *clock }
	alarm := newDeadLetterAlarm(cfg)
	alarm.now = func() time.Time { return *clock }
	alarm.operator = ""
	// Stub gc binary for alarm local mail to also count into mails via file marker.
	markerDir := t.TempDir()
	alarmBin := filepath.Join(markerDir, "gc-alarm")
	alarmLog := filepath.Join(markerDir, "alarm.mails")
	script := fmt.Sprintf("#!/bin/sh\necho sent >> %q\nprintf '{\"ok\":true,\"notified\":true}\\n'\n", alarmLog)
	if err := os.WriteFile(alarmBin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	alarm.bin = alarmBin
	cfg.deadLetterAlerts.alarm = alarm
	t.Cleanup(func() {
		cfg.deadLetterAlerts.wait()
	})
	return cfg, &mails, alarm
}

func countAlarmFileMails(t *testing.T, alarm *deadLetterAlarm) int {
	t.Helper()
	logPath := filepath.Join(filepath.Dir(alarm.bin), "alarm.mails")
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read alarm log: %v", err)
	}
	return len(strings.Fields(string(data)))
}

// Replay test (a): a paste whose Enter never lands is detected within a stated
// bound and dead-lettered with ONE mail to the mayor (never silently settled,
// never blindly re-pasted, never double-mailed).
func TestUnsubmittedPaste_DetectedAndDeadLetteredWithOneMail(t *testing.T) {
	t.Run("delivered_receipt_paste_unsubmitted", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			posts.Add(1)
			fmt.Fprint(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-a1","status":"delivered","delivered_bytes":420,"expected_bytes":420,"members":[{"session_id":"sess-fake-mayor","status":"delivered","delivered_bytes":420,"expected_bytes":420}]}}`)
		}))
		defer srv.Close()

		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, srv.URL, &now)
		msg := externalInboundMessage{
			Conversation:      conversationRef{Provider: "slack", ConversationID: "D0FAKE0001"},
			ProviderMessageID: "1700000101.000100",
			ReplyToMessageID:  "1700000100.000100",
			Actor:             externalActor{ID: "U0FAKE01", DisplayName: "Synthetic Sender"},
			Text:              "synthetic paste whose submit never lands",
		}
		receipt, err := postInboundWithReceipt(cfg, msg)
		if err != nil || receipt.verdict(true) != receiptVouched {
			t.Fatalf("postInboundWithReceipt: receipt=%+v err=%v", receipt, err)
		}

		// Advance past the ingestion proof bound with an empty session transcript.
		now = now.Add(ingestionWindow + time.Second)
		var observerMails atomic.Int32
		o := &ingestionObserver{
			cfg: cfg,
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return nil, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				observerMails.Add(1)
				return nil
			},
		}
		if err := o.step(context.Background()); err != nil {
			t.Fatalf("observer step 1: %v", err)
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())
		if err := o.step(context.Background()); err != nil {
			t.Fatalf("observer step 2: %v", err)
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0001")
		if len(dead) != 1 || dead[0].Inbound.ProviderMessageID != msg.ProviderMessageID {
			t.Fatalf("dead letters = %d (%+v), want 1 for %s", len(dead), dead, msg.ProviderMessageID)
		}
		if dead[0].ReplayBlockedReason == "" {
			t.Fatalf("dead letter ReplayBlockedReason empty; must not auto-repaste onto occupied composer")
		}
		totalMails := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load())
		if totalMails != 1 {
			t.Fatalf("total mayor mails = %d (dl=%d alarm=%d observer=%d), want exactly 1",
				totalMails, dlMails.Load(), countAlarmFileMails(t, alarm), observerMails.Load())
		}
		if posts.Load() != 1 {
			t.Fatalf("extmsg POSTs = %d, want 1 (never blindly re-paste)", posts.Load())
		}
	})

	t.Run("terminal_not_submitted_receipt", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 10, 10, 0, 0, time.UTC)
		raw := []byte(`{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-b1","status":"pending","terminal":true,"delivered_bytes":420,"expected_bytes":420,"members":[{"session_id":"sess-fake-mayor","status":"pending","terminal":true,"delivered_bytes":420,"expected_bytes":420,"error":"pasted into the input line but not submitted: the runtime read it still sitting there; one Enter on the session's pane submits it, do not redeliver"}]}}`)
		parsed := parseDeliveryReceipt(raw)
		if parsed.landedUnconfirmed() {
			t.Fatalf("terminal not-submitted receipt classified as landedUnconfirmed=true; must not resolve quietly")
		}

		// 1) Verify receiptFollowUps dead-letters immediately with 0 re-posts.
		poll := newScriptedPoll()
		poll.on("rcpt-fake-b1", receiptPollAnswer{state: receiptPollConcluded, receipt: parsed})
		h := &followUpHarness{}
		f := testFollowUps(poll.poll, nil)
		f.deadline = 5 * time.Second
		h.held(f, "rcpt-fake-b1")
		if !f.wait(2 * time.Second) {
			t.Fatal("follow-up did not finish promptly on terminal hold")
		}
		reposts, followUpDead := h.snapshot()
		if reposts != 0 {
			t.Fatalf("follow-up re-posted %d time(s), want 0", reposts)
		}
		if len(followUpDead) != 1 {
			t.Fatalf("follow-up dead letters = %d (%v), want 1", len(followUpDead), followUpDead)
		}

		// 2) Verify inboundRecovery retires to dead letter with ONE mail and 0 re-posts.
		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, "http://unused.invalid", &now)
		r := cfg.inboundRecovery
		var sends atomic.Int32
		r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
			sends.Add(1)
			return deliveryReceipt{}, nil
		}
		r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
			return receiptPollConcluded, parsed, nil
		}
		p := testPending("D0FAKE0001", "1700000102.000100", "synthetic paste left in composer")
		initial := deliveryReceipt{present: true, id: "rcpt-fake-b1", status: "pending", targetSessionID: "sess-fake-mayor"}
		if err := r.hold(p, initial, true); err != nil {
			t.Fatal(err)
		}
		now = now.Add(6 * time.Second)
		r.tick(false)
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		e := r.state.Entries["D0FAKE0001|1700000102.000100"]
		if !e.DeliveredAt.IsZero() {
			t.Fatalf("terminal not-submitted entry marked DeliveredAt=%v, want zero", e.DeliveredAt)
		}
		if e.DeadLetteredAt.IsZero() {
			t.Fatalf("terminal not-submitted entry was not dead-lettered: %+v", e)
		}
		if sends.Load() != 0 {
			t.Fatalf("recovery re-posted %d time(s), want 0", sends.Load())
		}
		dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0001")
		if len(dead) != 1 {
			t.Fatalf("dead letters = %d, want 1", len(dead))
		}
		totalMails := int(dlMails.Load()) + countAlarmFileMails(t, alarm)
		if totalMails != 1 {
			t.Fatalf("total mayor mails = %d (dl=%d alarm=%d), want 1", totalMails, dlMails.Load(), countAlarmFileMails(t, alarm))
		}
	})
}

// Replay test (b): a receipt that concludes pending with whole bytes (non-terminal
// landedUnconfirmed) and has no ingestion proof within the bound is never left
// silent: dead letter plus ONE mail, zero duplicate re-posts.
func TestConcludedPendingWithoutIngestion_NeverLeftSilent(t *testing.T) {
	now := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, "http://unused.invalid", &now)
	r := cfg.inboundRecovery
	var sends atomic.Int32
	r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
		sends.Add(1)
		return deliveryReceipt{}, nil
	}
	concludedPending := parseDeliveryReceipt([]byte(`{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-p1","status":"pending","delivered_bytes":350,"expected_bytes":350,"members":[{"session_id":"sess-fake-mayor","status":"pending","delivered_bytes":350,"expected_bytes":350,"error":"pasted whole; submit not confirmed (busy state never observed)"}]}}`))
	r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
		return receiptPollConcluded, concludedPending, nil
	}
	p := testPending("D0FAKE0002", "1700000201.000100", "synthetic pending paste without submit")
	p.inbound.ReplyToMessageID = "1700000200.000100"
	initial := deliveryReceipt{present: true, id: "rcpt-fake-p1", status: "pending", targetSessionID: "sess-fake-mayor"}
	initial.submission = captureRecoverySubmission(p.inbound)
	if err := r.hold(p, initial, true); err != nil {
		t.Fatal(err)
	}
	cfg.inboundJournal.record(cfg, p.inbound, initial)

	// Conclude as pending (whole bytes, submit unconfirmed) at t+5s.
	now = now.Add(6 * time.Second)
	r.tick(false)
	if sends.Load() != 0 {
		t.Fatalf("re-posted concluded pending delivery %d time(s), want 0", sends.Load())
	}

	// Still no transcript ingestion after the observation bound.
	now = now.Add(ingestionWindow + time.Second)
	var observerMails atomic.Int32
	o := &ingestionObserver{
		cfg: cfg,
		now: func() time.Time { return now },
		fetch: func(context.Context, string) ([]json.RawMessage, error) {
			return nil, nil
		},
		notify: func(context.Context, []inboundJournalRecord) error {
			observerMails.Add(1)
			return nil
		},
	}
	if err := o.step(context.Background()); err != nil {
		t.Fatalf("observer step: %v", err)
	}
	cfg.deadLetterAlerts.wait()
	alarm.pass(context.Background())

	dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0002")
	if len(dead) != 1 || dead[0].Inbound.ProviderMessageID != "1700000201.000100" {
		t.Fatalf("dead letters = %d (%+v), want 1 for concluded pending without ingestion", len(dead), dead)
	}
	totalMails := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load())
	if totalMails != 1 {
		t.Fatalf("total mayor mails = %d (dl=%d alarm=%d observer=%d), want exactly 1",
			totalMails, dlMails.Load(), countAlarmFileMails(t, alarm), observerMails.Load())
	}
	if counts := r.counts()["D0FAKE0002"]; counts.ByHand != 1 {
		t.Fatalf("recovery counts = %+v, want ByHand=1 so gc slack status surfaces it", counts)
	}
}

// Replay test (c): deliveries behind an unsubmitted paste are not lost and
// arrive in strict FIFO order once the stuck input line clears.
func TestUnsubmittedPaste_FollowersQueuedAndDeliveredInOrderOnceCleared(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	inputLine := "" // fake session composer
	var delivered []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Message externalInboundMessage `json:"message"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		ts := body.Message.ProviderMessageID
		if inputLine != "" {
			fmt.Fprintf(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-held-%s","status":"held","delivered_bytes":0,"expected_bytes":300,"members":[{"session_id":"sess-fake-mayor","status":"held","delivered_bytes":0,"expected_bytes":300,"held":{"state":"own_paste","since":%q,"age_ms":5000}}]}}`,
				ts, now.UTC().Format(time.RFC3339))
			return
		}
		if ts == "1700000301.000100" {
			// M1 pastes into the fake input line and its Enter never lands.
			inputLine = "[Pasted text #1 +12 lines]"
			fmt.Fprint(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-m1","status":"pending","terminal":true,"delivered_bytes":300,"expected_bytes":300,"members":[{"session_id":"sess-fake-mayor","status":"pending","terminal":true,"delivered_bytes":300,"expected_bytes":300,"error":"pasted into the input line but not submitted: the runtime read it still sitting there; one Enter on the session's pane submits it, do not redeliver"}]}}`)
			return
		}
		delivered = append(delivered, ts)
		fmt.Fprintf(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-ok-%s","status":"delivered","delivered_bytes":300,"expected_bytes":300,"members":[{"session_id":"sess-fake-mayor","status":"delivered","delivered_bytes":300,"expected_bytes":300}]}}`, ts)
	}))
	defer srv.Close()

	cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, srv.URL, &now)
	r := cfg.inboundRecovery

	sendMsg := func(ts, text string) {
		msg := externalInboundMessage{
			Conversation:      conversationRef{Provider: "slack", ConversationID: "D0FAKE0003"},
			ProviderMessageID: ts,
			ReplyToMessageID:  "1700000300.000100",
			Actor:             externalActor{ID: "U0FAKE01", DisplayName: "Synthetic Sender"},
			Text:              text,
		}
		receipt, err := postInboundWithReceipt(cfg, msg)
		if err != nil {
			t.Fatalf("post %s: %v", ts, err)
		}
		if v := receipt.verdict(true); v == receiptHeld || v == receiptUnconfirmed {
			if err := r.hold(pendingChannelInbound{inbound: msg}, receipt, true); err != nil {
				t.Fatalf("hold %s: %v", ts, err)
			}
		}
	}

	// M1 sticks in the fake input line; M2 and M3 arrive behind it.
	sendMsg("1700000301.000100", "synthetic message one")
	now = now.Add(time.Second)
	sendMsg("1700000302.000100", "synthetic follower two")
	now = now.Add(time.Second)
	sendMsg("1700000303.000100", "synthetic follower three")

	// Tick while input line is still occupied: M1 dead-letters with 1 mail, M2/M3 stay held.
	now = now.Add(10 * time.Second)
	r.tick(false)
	cfg.deadLetterAlerts.wait()
	alarm.pass(context.Background())

	dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0003")
	if len(dead) != 1 || dead[0].Inbound.ProviderMessageID != "1700000301.000100" {
		t.Fatalf("dead letters = %d (%+v), want 1 for stuck M1", len(dead), dead)
	}
	if totalMails := int(dlMails.Load()) + countAlarmFileMails(t, alarm); totalMails != 1 {
		t.Fatalf("mayor mails = %d, want 1 for stuck M1", totalMails)
	}

	// Clear the fake input line and advance past retry backoff; M2 and M3 must arrive in order.
	mu.Lock()
	inputLine = ""
	mu.Unlock()
	for i := 0; i < 4; i++ {
		now = now.Add(time.Minute)
		r.tick(false)
	}

	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	want := []string{"1700000302.000100", "1700000303.000100"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("followers delivered = %v, want %v in strict order", got, want)
	}
	if deadAfter := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0003"); len(deadAfter) != 1 {
		t.Fatalf("followers unexpectedly dead-lettered: %+v", deadAfter)
	}
}

// Replay test (d): a line already submitted and ingested in the transcript is
// never submitted twice, never re-posted, never dead-lettered, and never mailed.
func TestSubmittedAndIngested_NeverSubmittedTwice(t *testing.T) {
	t.Run("delivered_receipt_ingested", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			posts.Add(1)
			fmt.Fprint(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-d1","status":"delivered","delivered_bytes":250,"expected_bytes":250,"members":[{"session_id":"sess-fake-mayor","status":"delivered","delivered_bytes":250,"expected_bytes":250}]}}`)
		}))
		defer srv.Close()

		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, srv.URL, &now)
		msg := externalInboundMessage{
			Conversation:      conversationRef{Provider: "slack", ConversationID: "D0FAKE0004"},
			ProviderMessageID: "1700000401.000100",
			ReplyToMessageID:  "1700000400.000100",
			Actor:             externalActor{ID: "U0FAKE01", DisplayName: "Synthetic Sender"},
			Text:              "synthetic already submitted line",
		}
		if _, err := postInboundWithReceipt(cfg, msg); err != nil {
			t.Fatal(err)
		}

		ref := inboundJournalRecord{
			Channel: "D0FAKE0004", ThreadTS: "1700000400.000100", MessageTS: "1700000401.000100",
			DeliveredAt: now, ProofKind: "extmsg", PayloadSHA256: ingestionDigest(msg.Text),
			TargetSessions: []string{"sess-fake-mayor"},
		}
		transcriptEntry := ingestionTestEntry(t, ref, msg.Text, "user")

		now = now.Add(ingestionWindow + time.Second)
		var observerMails, submitRetries atomic.Int32
		o := &ingestionObserver{
			cfg: cfg,
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return []json.RawMessage{transcriptEntry}, nil
			},
			sessionIdle: func(context.Context, string) (bool, error) {
				return true, nil
			},
			submitRetry: func(context.Context, string, inboundJournalRecord) (bool, error) {
				submitRetries.Add(1)
				return true, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				observerMails.Add(1)
				return nil
			},
		}
		for i := 0; i < 2; i++ {
			if err := o.step(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		if posts.Load() != 1 {
			t.Fatalf("POSTs = %d, want 1 (never duplicate an ingested line)", posts.Load())
		}
		if submitRetries.Load() != 0 {
			t.Fatalf("submitRetries = %d, want 0 (never submit an ingested line twice)", submitRetries.Load())
		}
		if dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0004"); len(dead) != 0 {
			t.Fatalf("dead letters = %+v, want 0", dead)
		}
		if total := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load()); total != 0 {
			t.Fatalf("mails = %d, want 0", total)
		}
		ingested := false
		for _, row := range ingestionJournalRows(t, cfg.inboundJournal) {
			if row.Status == "ingested" && row.Evidence != nil && row.Evidence.Kind == "user" {
				ingested = true
			}
		}
		if !ingested {
			t.Fatal("expected journal status=ingested from user transcript entry")
		}
	})

	t.Run("concluded_pending_fast_turn_ingested", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 13, 10, 0, 0, time.UTC)
		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, "http://unused.invalid", &now)
		r := cfg.inboundRecovery
		var sends atomic.Int32
		r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
			sends.Add(1)
			return deliveryReceipt{}, nil
		}
		concludedPending := parseDeliveryReceipt([]byte(`{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-d2","status":"pending","delivered_bytes":250,"expected_bytes":250,"members":[{"session_id":"sess-fake-mayor","status":"pending","delivered_bytes":250,"expected_bytes":250,"error":"pasted whole; submit not confirmed"}]}}`))
		r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
			return receiptPollConcluded, concludedPending, nil
		}
		p := testPending("D0FAKE0004", "1700000402.000100", "synthetic fast turn line")
		p.inbound.ReplyToMessageID = "1700000400.000100"
		initial := deliveryReceipt{present: true, id: "rcpt-fake-d2", status: "pending", targetSessionID: "sess-fake-mayor"}
		initial.submission = captureRecoverySubmission(p.inbound)
		if err := r.hold(p, initial, true); err != nil {
			t.Fatal(err)
		}
		cfg.inboundJournal.record(cfg, p.inbound, initial)

		now = now.Add(6 * time.Second)
		r.tick(false)
		ref := inboundJournalRecord{
			Channel: "D0FAKE0004", ThreadTS: "1700000400.000100", MessageTS: "1700000402.000100",
			DeliveredAt: now, ProofKind: "extmsg", PayloadSHA256: ingestionDigest(p.inbound.Text),
			TargetSessions: []string{"sess-fake-mayor"},
		}
		transcriptEntry := ingestionTestEntry(t, ref, p.inbound.Text, "user")

		now = now.Add(ingestionWindow + time.Second)
		var observerMails, submitRetries atomic.Int32
		o := &ingestionObserver{
			cfg: cfg,
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return []json.RawMessage{transcriptEntry}, nil
			},
			sessionIdle: func(context.Context, string) (bool, error) { return true, nil },
			submitRetry: func(context.Context, string, inboundJournalRecord) (bool, error) {
				submitRetries.Add(1)
				return true, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				observerMails.Add(1)
				return nil
			},
		}
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		if sends.Load() != 0 || submitRetries.Load() != 0 {
			t.Fatalf("sends=%d submitRetries=%d, want 0", sends.Load(), submitRetries.Load())
		}
		if dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0004"); len(dead) != 0 {
			t.Fatalf("dead letters = %+v, want 0", dead)
		}
		if total := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load()); total != 0 {
			t.Fatalf("mails = %d, want 0", total)
		}
		r.mu.Lock()
		remainingWatches := len(r.state.UnconfirmedSubmits)
		r.mu.Unlock()
		if remainingWatches != 0 {
			t.Fatalf("remaining unconfirmed-submit watches = %d, want 0 after transcript ingestion", remainingWatches)
		}
	})
}

// Replay test (a, idle-boundary submit retry): when a submit-only retry hook is
// wired, the observer waits for an idle boundary, retries submit at most once
// (persisted across restarts), clears on transcript proof, or dead-letters with
// ONE mail if the paste still does not enter the transcript.
func TestUnsubmittedPaste_IdleBoundarySubmitRetryOnceThenDeadLetter(t *testing.T) {
	t.Run("waits_while_busy_then_retries_once_at_idle_and_ingests", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			fmt.Fprint(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-r1","status":"delivered","delivered_bytes":320,"expected_bytes":320,"members":[{"session_id":"sess-fake-mayor","status":"delivered","delivered_bytes":320,"expected_bytes":320}]}}`)
		}))
		defer srv.Close()

		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, srv.URL, &now)
		msg := externalInboundMessage{
			Conversation:      conversationRef{Provider: "slack", ConversationID: "D0FAKE0006"},
			ProviderMessageID: "1700000601.000100",
			ReplyToMessageID:  "1700000600.000100",
			Actor:             externalActor{ID: "U0FAKE01", DisplayName: "Synthetic Sender"},
			Text:              "synthetic paste recovered by idle submit retry",
		}
		if _, err := postInboundWithReceipt(cfg, msg); err != nil {
			t.Fatal(err)
		}

		isIdle := false
		submitted := false
		var retries, observerMails atomic.Int32
		o := &ingestionObserver{
			cfg: cfg,
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				if !submitted {
					return nil, nil
				}
				ref := inboundJournalRecord{
					Channel: "D0FAKE0006", ThreadTS: "1700000600.000100", MessageTS: "1700000601.000100",
					DeliveredAt: now, ProofKind: "extmsg", PayloadSHA256: ingestionDigest(msg.Text),
					TargetSessions: []string{"sess-fake-mayor"},
				}
				return []json.RawMessage{ingestionTestEntry(t, ref, msg.Text, "user")}, nil
			},
			sessionIdle: func(context.Context, string) (bool, error) { return isIdle, nil },
			submitRetry: func(context.Context, string, inboundJournalRecord) (bool, error) {
				retries.Add(1)
				submitted = true
				return true, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				observerMails.Add(1)
				return nil
			},
		}

		// Past observation bound, but session is busy: must NOT retry yet.
		now = now.Add(ingestionWindow + 5*time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if retries.Load() != 0 {
			t.Fatalf("submit retries while busy = %d, want 0", retries.Load())
		}

		// Session reaches idle boundary: must retry submit exactly once.
		isIdle = true
		now = now.Add(5 * time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if retries.Load() != 1 {
			t.Fatalf("submit retries at idle = %d, want 1", retries.Load())
		}

		// Transcript now shows the submitted user turn: settles ingested, 0 dead letters, 0 mails.
		now = now.Add(5 * time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		if retries.Load() != 1 {
			t.Fatalf("total submit retries = %d, want 1", retries.Load())
		}
		if dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0006"); len(dead) != 0 {
			t.Fatalf("dead letters = %+v, want 0 after successful retry", dead)
		}
		if total := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load()); total != 0 {
			t.Fatalf("mails = %d, want 0 after successful retry", total)
		}
	})

	t.Run("retries_once_across_restart_then_dead_letters_with_one_mail", func(t *testing.T) {
		now := time.Date(2026, 12, 1, 15, 20, 0, 0, time.UTC)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			fmt.Fprint(w, `{"TargetSessionID":"sess-fake-mayor","delivery":{"receipt_id":"rcpt-fake-r2","status":"delivered","delivered_bytes":320,"expected_bytes":320,"members":[{"session_id":"sess-fake-mayor","status":"delivered","delivered_bytes":320,"expected_bytes":320}]}}`)
		}))
		defer srv.Close()

		cfg, dlMails, alarm := setupUnsubmittedPasteEnv(t, srv.URL, &now)
		msg := externalInboundMessage{
			Conversation:      conversationRef{Provider: "slack", ConversationID: "D0FAKE0006"},
			ProviderMessageID: "1700000602.000100",
			ReplyToMessageID:  "1700000600.000100",
			Actor:             externalActor{ID: "U0FAKE01", DisplayName: "Synthetic Sender"},
			Text:              "synthetic paste that stays unsubmitted after one retry",
		}
		if _, err := postInboundWithReceipt(cfg, msg); err != nil {
			t.Fatal(err)
		}

		var retries, observerMails atomic.Int32
		newObs := func() *ingestionObserver {
			return &ingestionObserver{
				cfg:         cfg,
				now:         func() time.Time { return now },
				fetch:       func(context.Context, string) ([]json.RawMessage, error) { return nil, nil },
				sessionIdle: func(context.Context, string) (bool, error) { return true, nil },
				submitRetry: func(context.Context, string, inboundJournalRecord) (bool, error) {
					retries.Add(1)
					return true, nil
				},
				notify: func(context.Context, []inboundJournalRecord) error {
					observerMails.Add(1)
					return nil
				},
			}
		}

		// First observer fires the single submit retry at idle.
		now = now.Add(ingestionWindow + time.Second)
		if err := newObs().step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if retries.Load() != 1 {
			t.Fatalf("submit retries after first pass = %d, want 1", retries.Load())
		}

		// Simulate adapter restart (brand-new journal + observer on same dir) inside verify window:
		// must NOT retry a second time.
		cfg.inboundJournal = &inboundJournal{dir: cfg.inboundJournal.dir, now: func() time.Time { return now }}
		now = now.Add(10 * time.Second)
		if err := newObs().step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if retries.Load() != 1 {
			t.Fatalf("submit retries after restart = %d, want 1 (never retry twice)", retries.Load())
		}
		if dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0006"); len(dead) != 0 {
			t.Fatalf("dead-lettered early before verify window elapsed: %+v", dead)
		}

		// Advance past retryVerifyWindow: dead-letters with ONE mail and still 1 retry total.
		now = now.Add(submitRetryVerifyWindow + time.Second)
		if err := newObs().step(context.Background()); err != nil {
			t.Fatal(err)
		}
		cfg.deadLetterAlerts.wait()
		alarm.pass(context.Background())

		if retries.Load() != 1 {
			t.Fatalf("final submit retries = %d, want 1", retries.Load())
		}
		dead := unsubmittedPasteDeadLetters(t, cfg.inboundDeadLetterDir, "D0FAKE0006")
		if len(dead) != 1 || dead[0].Inbound.ProviderMessageID != msg.ProviderMessageID {
			t.Fatalf("dead letters = %d (%+v), want 1", len(dead), dead)
		}
		totalMails := int(dlMails.Load()) + countAlarmFileMails(t, alarm) + int(observerMails.Load())
		if totalMails != 1 {
			t.Fatalf("total mayor mails = %d (dl=%d alarm=%d observer=%d), want 1",
				totalMails, dlMails.Load(), countAlarmFileMails(t, alarm), observerMails.Load())
		}
	})
}

// Replay test (e): a reaction made by the session after a hand read (or while
// the adapter's paste sits unconsumed in the queue, or after a concluded pending
// receipt) is NOT, by itself, evidence that the adapter delivered.
func TestHandReadReaction_NotAdapterDeliveryProof(t *testing.T) {
	t.Run("hand_read_tool_result_and_unconsumed_queue", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
		now := at
		j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
		r := ingestionTestRecord("1700000501.000100", at, "synthetic founder line found by hand")
		r.Channel, r.ThreadTS, r.ReceiptID = "D0FAKE0005", "1700000500.000100", "rcpt-fake-e1"
		r.TargetSessions, r.HandoffSessions = []string{"sess-fake-mayor"}, []string{"sess-fake-mayor"}
		r.Windows = []injectionWindow{{MessageTS: r.MessageTS, ThreadTS: r.ThreadTS}}
		if err := j.append(r); err != nil {
			t.Fatal(err)
		}

		// Transcript has: (1) unconsumed queue-operation enqueue, (2) a manual
		// Slack read tool_result containing the ts at t+60s — NO user or queued_command.
		queueOp := ingestionTestEntry(t, r, "synthetic founder line found by hand", "queue-operation")
		handRead, err := json.Marshal(map[string]any{
			"uuid":      "entry-hand-read",
			"timestamp": at.Add(60 * time.Second),
			"type":      "user",
			"message": map[string]any{
				"role": "user",
				"content": []map[string]string{{
					"type":    "tool_result",
					"content": `{"ok":true,"messages":[{"ts":"1700000501.000100","text":"synthetic readback"}]}`,
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Session reacts at t+90s AFTER the hand read.
		now = at.Add(90 * time.Second)
		j.recordSessionAct(ingestionSessionAct{
			Kind: "reaction", Source: "session_react",
			Channel: r.Channel, MessageTS: r.MessageTS, Emoji: "eyes", SessionID: "sess-fake-mayor",
		})

		alerts := 0
		o := &ingestionObserver{
			cfg: config{inboundJournal: j},
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return []json.RawMessage{queueOp, handRead}, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				alerts++
				return nil
			},
		}

		// Poll at t+92s (inside ingestionWindow): must NOT mark status=ingested / proof_kind=reaction.
		now = at.Add(92 * time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, row := range ingestionJournalRows(t, j) {
			if row.Status == "ingested" || row.ProofKind == "reaction" {
				t.Fatalf("hand-read reaction falsely proved adapter delivery: %+v", row)
			}
		}

		// Advance past ingestionWindow: must become delivered_unseen (proof_kind extmsg) and alert.
		now = at.Add(ingestionWindow + time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if alerts != 1 {
			t.Fatalf("alerts = %d, want 1 delivered_unseen alert", alerts)
		}
		sawUnseen := false
		for _, row := range ingestionJournalRows(t, j) {
			if row.Status == "ingested" || row.ProofKind == "reaction" {
				t.Fatalf("hand-read reaction falsely closed delivery: %+v", row)
			}
			if row.Status == "delivered_unseen" && row.ProofKind == "extmsg" {
				sawUnseen = true
			}
		}
		if !sawUnseen {
			t.Fatal("expected status=delivered_unseen with proof_kind=extmsg")
		}
	})

	t.Run("concluded_pending_reaction_not_adapter_proof", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 14, 10, 0, 0, time.UTC)
		now := at
		j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
		r := ingestionTestRecord("1700000502.000100", at, "synthetic pending line")
		r.Channel, r.ThreadTS, r.ReceiptID = "D0FAKE0005", "1700000500.000100", "rcpt-fake-e2"
		r.Phase, r.Status = "concluded", "pending"
		r.TargetSessions, r.HandoffSessions = []string{"sess-fake-mayor"}, []string{"sess-fake-mayor"}
		r.Windows = []injectionWindow{{MessageTS: r.MessageTS, ThreadTS: r.ThreadTS}}
		if err := j.append(r); err != nil {
			t.Fatal(err)
		}

		now = at.Add(60 * time.Second)
		j.recordSessionAct(ingestionSessionAct{
			Kind: "reaction", Source: "session_react",
			Channel: r.Channel, MessageTS: r.MessageTS, Emoji: "eyes", SessionID: "sess-fake-mayor",
		})
		now = at.Add(ingestionWindow + time.Second)
		alerts := 0
		o := &ingestionObserver{
			cfg: config{inboundJournal: j},
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return nil, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				alerts++
				return nil
			},
		}
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if alerts != 1 {
			t.Fatalf("alerts = %d, want 1 for concluded pending with reaction only", alerts)
		}
		for _, row := range ingestionJournalRows(t, j) {
			if row.Status == "ingested" {
				t.Fatalf("bare reaction falsely proved concluded pending paste was submitted: %+v", row)
			}
		}
	})

	t.Run("hand_read_tool_result_only_without_queue_op", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 14, 20, 0, 0, time.UTC)
		now := at
		j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
		r := ingestionTestRecord("1700000503.000100", at, "synthetic line found via tool read only")
		r.Channel, r.ThreadTS, r.ReceiptID = "D0FAKE0005", "1700000500.000100", "rcpt-fake-e3"
		r.TargetSessions, r.HandoffSessions = []string{"sess-fake-mayor"}, []string{"sess-fake-mayor"}
		r.Windows = []injectionWindow{{MessageTS: r.MessageTS, ThreadTS: r.ThreadTS}}
		if err := j.append(r); err != nil {
			t.Fatal(err)
		}

		handRead, err := json.Marshal(map[string]any{
			"uuid":      "entry-hand-read-only",
			"timestamp": at.Add(45 * time.Second),
			"type":      "user",
			"message": map[string]any{
				"role": "user",
				"content": []map[string]string{{
					"type":    "tool_result",
					"content": `{"ok":true,"messages":[{"ts":"1700000503.000100"}]}`,
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		now = at.Add(75 * time.Second)
		j.recordSessionAct(ingestionSessionAct{
			Kind: "reaction", Source: "session_react",
			Channel: r.Channel, MessageTS: r.MessageTS, Emoji: "eyes", SessionID: "sess-fake-mayor",
		})

		alerts := 0
		o := &ingestionObserver{
			cfg: config{inboundJournal: j},
			now: func() time.Time { return now },
			fetch: func(context.Context, string) ([]json.RawMessage, error) {
				return []json.RawMessage{handRead}, nil
			},
			notify: func(context.Context, []inboundJournalRecord) error {
				alerts++
				return nil
			},
		}
		now = at.Add(ingestionWindow + time.Second)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if alerts != 1 {
			t.Fatalf("alerts = %d, want 1 when reaction follows a hand-read tool_result", alerts)
		}
		for _, row := range ingestionJournalRows(t, j) {
			if row.Status == "ingested" || row.ProofKind == "reaction" {
				t.Fatalf("hand-read reaction without queue-op falsely closed delivery: %+v", row)
			}
		}
	})
}
