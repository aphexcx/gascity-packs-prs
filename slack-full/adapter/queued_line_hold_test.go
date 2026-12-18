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

// gp-oq5a: when gc answers a Slack line "pending, nothing landed: queued for
// the replacement session; do not resend", it delivers the line later, at
// that session's next safe boundary. The ingestion observer follows such a
// line for ingestionQueuedWindow (gp-ffcs). The hold loop used to turn the
// same answer into a dead letter and a "could not be delivered" mail within
// seconds: 31 queued lines in December, all mailed, all delivered. These
// tests drive the production hold loop and the observer together on one fake
// clock, stepping both every 5 s as they run live.

// queuedLineRig is one adapter: the coalescer's live POST path, the hold loop
// and the observer, against a fake gc whose answers each test picks.
type queuedLineRig struct {
	t     *testing.T
	start time.Time
	now   time.Time
	cfg   config
	o     *ingestionObserver
	ts    string

	mu       sync.Mutex
	posted   []externalInboundMessage
	answer   string // the delivery block gc gives the POST
	poll     string // the delivery block a concluded poll gives; "" = the POST's
	landedAt time.Time

	lossMails   atomic.Int32
	lossMailAt  []time.Time
	unseenMails int
}

func gcQueuedAnswer(id string, expected int) string {
	return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","delivered_bytes":0,"expected_bytes":%d,`+
		`"members":[{"session_id":"s1","status":"pending","delivered_bytes":0,"expected_bytes":%d,`+
		`"error":"queued for the replacement session; do not resend"}]}`, id, expected, expected)
}

func newQueuedLineRig(t *testing.T, answer string) *queuedLineRig {
	t.Helper()
	rig := &queuedLineRig{t: t, answer: answer, ts: "1700000100.000100"}
	rig.start = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	rig.now = rig.start
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/extmsg/inbound") && r.Method == http.MethodPost:
			var env struct {
				Message externalInboundMessage `json:"message"`
			}
			_ = json.NewDecoder(r.Body).Decode(&env)
			rig.posted = append(rig.posted, env.Message)
			fmt.Fprintf(w, `{"delivery":%s}`, rig.answer)
		case strings.Contains(r.URL.Path, "/extmsg/inbound/receipts/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			block := rig.poll
			if block == "" {
				block = rig.answer
			}
			fmt.Fprintf(w, `{"receipt_id":%q,"state":"concluded","delivery":%s}`, id, block)
		case strings.Contains(r.URL.Path, "/extmsg/bindings"):
			_, _ = w.Write([]byte(`{"items": []}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	rig.cfg = recoveryTestConfig(t, srv.URL)
	rig.cfg.inboundJournal.now = func() time.Time { return rig.now }
	rig.wire(false)
	return rig
}

// wire attaches the clock, the mail counters and a fresh observer to the
// current hold loop. A restart calls it after installInboundRecovery.
func (rig *queuedLineRig) wire(startup bool) {
	r := rig.cfg.inboundRecovery
	r.now = func() time.Time { return rig.now }
	alerts := newDeadLetterAlerts(rig.t.TempDir())
	alerts.send = func(_ string, body string) (operatorMailReceipt, error) {
		if !strings.Contains(body, rig.ts) {
			rig.t.Errorf("loss mail does not name the line: %s", body)
		}
		rig.mu.Lock()
		rig.lossMailAt = append(rig.lossMailAt, rig.now)
		rig.mu.Unlock()
		rig.lossMails.Add(1)
		return operatorMailReceipt{ID: "mail", Notified: true}, nil
	}
	rig.t.Cleanup(alerts.wait)
	r.deadLetterAlerts = alerts
	rig.o = &ingestionObserver{cfg: rig.cfg, now: func() time.Time { return rig.now },
		fetch: func(_ context.Context, session string) ([]json.RawMessage, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if rig.landedAt.IsZero() || rig.now.Before(rig.landedAt) || len(rig.posted) == 0 {
				return nil, nil
			}
			// gc renders the line it took and drains it in its deferred block.
			got := rig.posted[0]
			mine := gcExtmsgReminder("C1", got.ProviderMessageID, "Example Person", got.Text)
			other := gcExtmsgReminder("C2", "1700000000.000100", "Someone Else", "an earlier line elsewhere")
			return []json.RawMessage{hookEntry(rig.t, "hook-drain", rig.landedAt, gcDeferredBlock(other, mine))}, nil
		},
		notify: func(_ context.Context, rows []inboundJournalRecord) error {
			rig.unseenMails++
			return nil
		}}
	if startup {
		r.tick(true)
	}
}

// examplePending is a room line from an invented person.
func examplePending(channel, ts, text string) pendingChannelInbound {
	return pendingChannelInbound{inbound: externalInboundMessage{ProviderMessageID: ts,
		Conversation: conversationRef{ConversationID: channel, Provider: "slack"},
		Actor:        externalActor{ID: "U1", DisplayName: "Example Person"}, Text: text, DedupKey: "slack-" + ts}}
}

// send brings the line in through the coalescer's live POST path.
func (rig *queuedLineRig) send() {
	rig.cfg.coalescer.enqueue("C1", examplePending("C1", rig.ts, "a line for the room's session"))
	rig.cfg.coalescer.flushAheadOf("C1", "")
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if len(rig.posted) != 1 {
		rig.t.Fatalf("the live path posted %d times, want once", len(rig.posted))
	}
}

// run steps the hold loop and the observer every 5 s until until.
func (rig *queuedLineRig) run(until time.Time, each func()) {
	for ; !rig.now.After(until); rig.now = rig.now.Add(5 * time.Second) {
		rig.cfg.inboundRecovery.tick(false)
		if err := rig.o.step(context.Background()); err != nil {
			rig.t.Fatal(err)
		}
		rig.cfg.inboundRecovery.deadLetterAlerts.wait()
		if each != nil {
			each()
		}
	}
}

func (rig *queuedLineRig) deadLetterRows() int {
	files, _ := filepath.Glob(filepath.Join(rig.cfg.inboundDeadLetterDir, "*.jsonl"))
	n := 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			rig.t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var rec inboundDeadLetterRecord
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Inbound.ProviderMessageID == rig.ts && rec.ReplayedAt.IsZero() {
				n++
			}
		}
	}
	return n
}

func (rig *queuedLineRig) journalStatus() string {
	status := ""
	for _, row := range ingestionJournalRows(rig.t, rig.cfg.inboundJournal) {
		if row.Phase == "ingestion" || row.Phase == "ingestion_alert" {
			status = row.Status
		}
	}
	return status
}

// A queued line its session shows inside the bound: the journal ends
// ingested, and the line gets no dead letter and no loss mail.
func TestQueuedLineProvenInsideTheBoundGetsNoDeadLetterOrMail(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-q1", 120))
	rig.landedAt = rig.start.Add(4*time.Minute + 15*time.Second)
	rig.send()
	rig.run(rig.start.Add(ingestionQueuedWindow+time.Minute), func() {
		if n := rig.lossMails.Load(); n != 0 {
			t.Fatalf("loss mail %d at %v after the POST, for a line gc delivered at %v", n, rig.now.Sub(rig.start), rig.landedAt.Sub(rig.start))
		}
	})
	if got := rig.journalStatus(); got != "ingested" {
		t.Fatalf("journal ends %q, want ingested", got)
	}
	if n := rig.deadLetterRows(); n != 0 || rig.unseenMails != 0 {
		t.Fatalf("a proven line left %d dead-letter rows and %d unseen mails, want none", n, rig.unseenMails)
	}
	if c := rig.cfg.inboundRecovery.counts()["C1"]; c != (inboundRecoveryCounts{}) {
		t.Fatalf("the proven line still counts in the hold: %+v", c)
	}
}

// A queued line its session never shows: one dead-letter row and one loss
// mail, both at the observer's queued window, none before, and no second
// mail from the observer.
func TestQueuedLineNeverProvenGetsOneMailAtTheBound(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-q2", 120))
	rig.send()
	bound := rig.start.Add(ingestionQueuedWindow)
	rig.run(bound.Add(time.Minute), func() {
		if rig.now.Before(bound) && (rig.lossMails.Load() != 0 || rig.deadLetterRows() != 0) {
			t.Fatalf("dead letter or loss mail at %v after the POST, before the %v window ended", rig.now.Sub(rig.start), ingestionQueuedWindow)
		}
	})
	if n := rig.lossMails.Load(); n != 1 {
		t.Fatalf("loss mails = %d, want exactly 1", n)
	}
	if at := rig.lossMailAt[0].Sub(rig.start); at < ingestionQueuedWindow || at > ingestionQueuedWindow+15*time.Second {
		t.Fatalf("loss mail %v after the POST, want at the %v window", at, ingestionQueuedWindow)
	}
	if n := rig.deadLetterRows(); n != 1 {
		t.Fatalf("dead-letter rows = %d, want 1", n)
	}
	if rig.unseenMails != 0 {
		t.Fatalf("the observer also mailed %d time(s): a real loss raises one mail", rig.unseenMails)
	}
}

// A restart inside the window keeps the line followed: no immediate dead
// letter at startup, and the same outcome as without the restart.
func TestQueuedLineHandoffSurvivesARestart(t *testing.T) {
	for _, proven := range []bool{true, false} {
		t.Run(fmt.Sprintf("proven=%v", proven), func(t *testing.T) {
			rig := newQueuedLineRig(t, gcQueuedAnswer("ir-q3", 120))
			if proven {
				rig.landedAt = rig.start.Add(20 * time.Minute)
			}
			rig.send()
			rig.run(rig.start.Add(12*time.Minute), nil)
			if n := rig.lossMails.Load(); n != 0 || rig.deadLetterRows() != 0 {
				t.Fatalf("before the restart: %d loss mails, %d dead-letter rows, want none", n, rig.deadLetterRows())
			}
			// The adapter restarts: a new hold loop from its state file and
			// a new observer from the journal.
			if err := installInboundRecovery(&rig.cfg); err != nil {
				t.Fatal(err)
			}
			rig.wire(true)
			rig.cfg.inboundRecovery.deadLetterAlerts.wait()
			if n := rig.lossMails.Load(); n != 0 || rig.deadLetterRows() != 0 {
				t.Fatalf("the restart dead-lettered the line at once: %d mails, %d rows", n, rig.deadLetterRows())
			}
			bound := rig.start.Add(ingestionQueuedWindow)
			rig.run(bound.Add(time.Minute), nil)
			if proven {
				if got := rig.journalStatus(); got != "ingested" || rig.lossMails.Load() != 0 || rig.deadLetterRows() != 0 || rig.unseenMails != 0 {
					t.Fatalf("proven after a restart: journal %q, %d loss mails, %d dead-letter rows, %d unseen mails; want ingested and nothing else",
						got, rig.lossMails.Load(), rig.deadLetterRows(), rig.unseenMails)
				}
				return
			}
			if n := rig.lossMails.Load(); n != 1 || rig.deadLetterRows() != 1 || rig.unseenMails != 0 {
				t.Fatalf("never proven, restarted: %d loss mails, %d dead-letter rows, %d unseen mails; want 1, 1, 0", n, rig.deadLetterRows(), rig.unseenMails)
			}
			if at := rig.lossMailAt[0].Sub(rig.start); at < ingestionQueuedWindow || at > ingestionQueuedWindow+15*time.Second {
				t.Fatalf("loss mail %v after the POST, want at the %v window", at, ingestionQueuedWindow)
			}
		})
	}
}

// Guard: an answer that is not gc's queue keeps the hold loop's own loss, as
// on main. A pending member with part of its payload landed is parked as
// "verify by hand" at the first poll; a held line whose poll concludes
// no_route is dead-lettered at the hold's own bound. One mail each, and the
// observer follows neither.
func TestNonQueuedAnswersKeepTheHoldLoopsLoss(t *testing.T) {
	for _, tc := range []struct {
		name         string
		answer, poll string
		mailFrom     time.Duration
		mailBy       time.Duration
	}{
		{name: "partial landing",
			answer: `{"receipt_id":"ir-p","status":"pending","delivered_bytes":40,"expected_bytes":120,` +
				`"members":[{"session_id":"s1","status":"pending","delivered_bytes":40,"expected_bytes":120}]}`,
			mailFrom: 0, mailBy: 15 * time.Second},
		{name: "no route",
			answer:   `{"receipt_id":"ir-n","status":"pending"}`,
			poll:     `{"receipt_id":"ir-n","status":"no_route"}`,
			mailFrom: 30 * time.Minute, mailBy: 30*time.Minute + 15*time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newQueuedLineRig(t, tc.answer)
			rig.poll = tc.poll
			rig.send()
			rig.run(rig.start.Add(ingestionQueuedWindow+time.Minute), nil)
			if n := rig.lossMails.Load(); n != 1 || rig.deadLetterRows() != 1 {
				t.Fatalf("%d loss mails and %d dead-letter rows, want main's one of each", n, rig.deadLetterRows())
			}
			if at := rig.lossMailAt[0].Sub(rig.start); at < tc.mailFrom || at > tc.mailBy {
				t.Fatalf("loss mail %v after the POST, want between %v and %v as on main", at, tc.mailFrom, tc.mailBy)
			}
			if rig.unseenMails != 0 || rig.journalStatus() != "" {
				t.Fatalf("the observer followed a line that was not queued: %d mails, journal %q", rig.unseenMails, rig.journalStatus())
			}
		})
	}
}

// Round one's MINOR 4 (gp-ffcs gate r1): a receipt first recorded pending
// with nothing landed, then concluded failed for the same member. The failed
// conclusion establishes non-delivery and hands the line back to the hold
// loop, so the provisional observation must not raise its own unseen alarm
// at the end of the queued window.
func TestFailedConclusionRetiresTheQueuedObservation(t *testing.T) {
	at := time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC)
	now := at
	j := &inboundJournal{dir: t.TempDir(), now: func() time.Time { return now }}
	cfg := config{inboundJournal: j}
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000200.000200", Text: "a line gc first queued"}
	j.record(cfg, line, queuedForReplacementReceipt("ir-f", "s1", 90))
	now = at.Add(5 * time.Second)
	failed := deliveryReceipt{present: true, id: "ir-f", status: "failed",
		delivered: 0, deliveredOK: true, deliveredUnit: "bytes", expected: 90, expectedOK: true, expectedUnit: "bytes",
		members: []deliveryReceiptMember{{SessionID: "s1", Status: "failed",
			Delivered: 0, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"}}}
	j.record(cfg, line, failed, "concluded")
	var alarms []inboundJournalRecord
	o := &ingestionObserver{cfg: cfg, now: func() time.Time { return now },
		fetch: func(context.Context, string) ([]json.RawMessage, error) { return nil, nil },
		notify: func(_ context.Context, rows []inboundJournalRecord) error {
			alarms = append(alarms, rows...)
			return nil
		}}
	for ; !now.After(at.Add(ingestionQueuedWindow + time.Minute)); now = now.Add(5 * time.Second) {
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(alarms) != 0 {
		t.Fatalf("a member gc concluded failed still raised %d unseen alarm(s) from its provisional queued row", len(alarms))
	}
}
