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

// gp-idat: round two of the queued-line hand-off (gp-oq5a), on the Codex gate's
// round-one findings 1, 2b, 4 (with 4b) and 5b. Each test drives the
// production path a finding names, on invented ids and invented text.

func gcDeliveredAnswer(id string, expected int) string {
	return fmt.Sprintf(`{"receipt_id":%q,"status":"delivered","delivered_bytes":%d,"expected_bytes":%d,`+
		`"members":[{"session_id":"s1","status":"delivered","delivered_bytes":%d,"expected_bytes":%d}]}`,
		id, expected, expected, expected, expected)
}

func gcFailedAnswer(id string, expected int) string {
	return fmt.Sprintf(`{"receipt_id":%q,"status":"failed","delivered_bytes":0,"expected_bytes":%d,`+
		`"members":[{"session_id":"s1","status":"failed","delivered_bytes":0,"expected_bytes":%d}]}`,
		id, expected, expected)
}

func (rig *queuedLineRig) postCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.posted)
}

func (rig *queuedLineRig) pollCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.polls
}

// deadLetterRowsFor counts the live dead-letter rows that name one Slack line.
func deadLetterRowsFor(t *testing.T, dir, ts string) int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	n := 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var rec inboundDeadLetterRecord
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Inbound.ProviderMessageID == ts && rec.ReplayedAt.IsZero() {
				n++
			}
		}
	}
	return n
}

// unseenNames reports whether an unseen alarm the observer sent names ts.
func unseenNames(rows []inboundJournalRecord, ts string) bool {
	for _, r := range rows {
		for _, w := range ingestionAlertWindows(r) {
			if w.MessageTS == ts {
				return true
			}
		}
	}
	return false
}

// Finding 1. gc's answer to the POST is provisional: "pending, nothing landed"
// can still conclude failed, and on main the hold loop's poll learns it and
// retries the line at once. Handing the line to the observer must not stop
// those polls: a concluded failure takes main's retry, and nothing is
// dead-lettered or mailed for a line the retry delivered.
func TestQueuedAnswerWhosePollConcludesFailedIsRetried(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-r1", 120))
	rig.poll = gcFailedAnswer("ir-r1", 120)
	rig.send()
	rig.mu.Lock()
	rig.answer = gcDeliveredAnswer("ir-r1-retry", 120)
	rig.mu.Unlock()
	var retriedAt time.Time
	rig.run(rig.start.Add(ingestionQueuedWindow+time.Minute), func() {
		if retriedAt.IsZero() && rig.postCount() >= 2 {
			retriedAt = rig.now
		}
	})
	if n := rig.postCount(); n != 2 {
		t.Fatalf("POSTs = %d, want 2: the live one and main's retry after gc concluded the receipt failed (polls made: %d)", n, rig.pollCount())
	}
	if wait := retriedAt.Sub(rig.start); wait > 15*time.Second {
		t.Fatalf("retry %v after the POST, want within the hold's first polls as on main", wait)
	}
	if n := rig.lossMails.Load(); n != 0 || rig.deadLetterRows() != 0 {
		t.Fatalf("the retried line got %d loss mails and %d dead-letter rows, want none", n, rig.deadLetterRows())
	}
	if c := rig.cfg.inboundRecovery.counts()["C1"]; c != (inboundRecoveryCounts{}) {
		t.Fatalf("the retried line still counts in the hold: %+v", c)
	}
}

// Finding 1, the other side. While gc has not concluded the receipt the hand-off
// keeps polling it, never posting again; once gc concludes its queue, the line
// stays with the observer and the polls stop.
func TestQueuedAnswerKeepsPollingUntilGcConcludesItsQueue(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-r1q", 120))
	rig.pollState = "pending"
	rig.landedAt = rig.start.Add(4 * time.Minute)
	concludeAt := rig.start.Add(2 * time.Minute)
	rig.send()
	pollsAtConclusion := -1
	rig.run(rig.start.Add(ingestionQueuedWindow+time.Minute), func() {
		if pollsAtConclusion < 0 && !rig.now.Before(concludeAt) {
			rig.mu.Lock()
			rig.pollState = ""
			pollsAtConclusion = rig.polls
			rig.mu.Unlock()
		}
	})
	if pollsAtConclusion < 10 {
		t.Fatalf("%d polls in the two minutes before gc concluded, want the hold's 5 s polls", pollsAtConclusion)
	}
	if n := rig.pollCount(); n > pollsAtConclusion+2 {
		t.Fatalf("%d polls after gc concluded its queue, want the polls to stop", n-pollsAtConclusion)
	}
	if n := rig.postCount(); n != 1 {
		t.Fatalf("POSTs = %d, want 1: gc said do not resend", n)
	}
	if got := rig.journalStatus(); got != "ingested" || rig.lossMails.Load() != 0 || rig.deadLetterRows() != 0 || rig.unseenMails != 0 {
		t.Fatalf("journal %q, %d loss mails, %d dead-letter rows, %d unseen mails; want ingested and nothing else",
			got, rig.lossMails.Load(), rig.deadLetterRows(), rig.unseenMails)
	}
}

// Finding 4b. Two lines coalesced into one envelope, which gc queued. The
// session acted on the first and never showed the second. One loss mail and one
// dead-letter row name the second line, as the observer's own alarm would; the
// first line, which has its own session act, is never named lost.
func TestQueuedEnvelopeNamesOnlyTheLineWithoutProof(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-env2", 240))
	first, second := "1700000500.000100", "1700000500.000200"
	rig.ts = second
	rig.cfg.coalescer.enqueue("C1", examplePending("C1", first, "the first line of a burst"))
	rig.cfg.coalescer.enqueue("C1", examplePending("C1", second, "the second line of the burst"))
	rig.cfg.coalescer.flushAheadOf("C1", "")
	if n := rig.postCount(); n != 1 {
		t.Fatalf("setup: %d POSTs, want the two lines in one envelope", n)
	}
	actAt := rig.start.Add(2 * time.Minute)
	acted := false
	rig.run(rig.start.Add(ingestionQueuedWindow+time.Minute), func() {
		if !acted && !rig.now.Before(actAt) {
			rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react",
				Channel: "C1", MessageTS: first, Emoji: "eyes", SessionID: "s1"})
			acted = true
		}
	})
	dead := rig.cfg.inboundDeadLetterDir
	if n := rig.lossMails.Load(); n != 1 {
		t.Fatalf("loss mails = %d, want one, naming the line without proof (bodies: %q)", n, rig.lossBodies)
	}
	if body := rig.lossBodies[0]; !strings.Contains(body, second) || strings.Contains(body, first) {
		t.Fatalf("the loss mail must name %s and not %s, which its session acted on:\n%s", second, first, body)
	}
	if a, b := deadLetterRowsFor(t, dead, first), deadLetterRowsFor(t, dead, second); a != 0 || b != 1 {
		t.Fatalf("dead-letter rows: %d for the line with its act, %d for the line without; want 0 and 1", a, b)
	}
	if rig.unseenMails != 0 {
		t.Fatalf("the observer also mailed %d time(s): the hold loop's mail is the one alarm for its lines", rig.unseenMails)
	}
}

// Finding 4. A peer bot's forward failed and was buffered; a person's
// guaranteed line then carried it in one envelope, and gc queued the envelope.
// The hold loop holds only the peer's line (the acknowledged-delivery ledger
// owns the person's), so its loss mail names only the peer. The person's line
// keeps the observer's own unseen alarm, naming its own ts.
func TestQueuedPeerRiderLeavesTheHumanLineItsOwnAlarm(t *testing.T) {
	start := time.Date(2026, 1, 2, 14, 0, 0, 0, time.UTC)
	now := start
	const peerTS, humanTS = "1700000600.000100", "1700000600.000200"
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(req.URL.Path, "/extmsg/inbound/receipts/"):
			fmt.Fprintf(w, `{"receipt_id":"ir-rider","state":"concluded","delivery":%s}`, gcQueuedAnswer("ir-rider", 200))
		case strings.HasSuffix(req.URL.Path, "/extmsg/inbound") && req.Method == http.MethodPost:
			posts++
			fmt.Fprintf(w, `{"delivery":%s}`, gcQueuedAnswer("ir-rider", 200))
		case strings.Contains(req.URL.Path, "/extmsg/bindings"):
			_, _ = w.Write([]byte(`{"items": []}`))
		case strings.HasSuffix(req.URL.Path, "/session/s1"):
			_, _ = w.Write([]byte(`{"id":"s1","running":true,"state":"active","activity":"idle"}`))
		case strings.HasSuffix(req.URL.Path, "/bead/s1"):
			_, _ = w.Write([]byte(`{"metadata":{"instance_token":"inc-1"}}`))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := recoveryTestConfig(t, srv.URL)
	clock := func() time.Time { return now }
	cfg.inboundJournal.now = clock
	cfg.inboundRecovery.now = clock
	policy := filepath.Join(t.TempDir(), "guaranteed-delivery.json")
	if err := os.WriteFile(policy, []byte(`{"priority_users":["U_ALICE"],"target_session":"s1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acked, err := newAckedDeliveryManager(config{cityPath: t.TempDir(), guaranteedDeliveryPath: policy,
		gcAPIBase: srv.URL, cityName: cfg.cityName, provider: "slack", deliveryReceiptGate: true})
	if err != nil {
		t.Fatal(err)
	}
	acked.now = clock
	cfg.ackedDelivery = acked
	cfg.peerContext = newPeerContextBuffer()
	peer := examplePending("C1", peerTS, "a peer bot's forward that failed earlier").inbound
	cfg.peerContext.add(peerContextItem{Channel: "C1", TS: peerTS, Text: peer.Text, inbound: peer})

	var lossBodies []string
	alerts := newDeadLetterAlerts(t.TempDir())
	alerts.send = func(_ string, body string) (operatorMailReceipt, error) {
		mu.Lock()
		lossBodies = append(lossBodies, body)
		mu.Unlock()
		return operatorMailReceipt{ID: "mail", Notified: true}, nil
	}
	t.Cleanup(alerts.wait)
	cfg.inboundRecovery.deadLetterAlerts = alerts
	var unseen []inboundJournalRecord
	o := &ingestionObserver{cfg: cfg, now: clock,
		fetch: func(context.Context, string) ([]json.RawMessage, error) { return nil, nil },
		notify: func(_ context.Context, rows []inboundJournalRecord) error {
			unseen = append(unseen, rows...)
			return nil
		}}

	env := botMentionEnvelope(t, "message", "ev-rider", "C1", humanTS, "", "<@"+testBotUserID+"> a guaranteed line from a person", true)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	cfg.inboundRecovery.mu.Lock()
	peerHeld := cfg.inboundRecovery.state.Entries[originKey("C1", peerTS)].QueuedHandoff != nil
	_, humanHeld := cfg.inboundRecovery.state.Entries[originKey("C1", humanTS)]
	cfg.inboundRecovery.mu.Unlock()
	mu.Lock()
	n := posts
	mu.Unlock()
	if n != 1 || !peerHeld || humanHeld {
		t.Fatalf("setup: %d POSTs, peer handed off %v, person's line in the hold loop %v; want one envelope, the peer handed off, the person's line with the acked ledger", n, peerHeld, humanHeld)
	}

	for ; !now.After(start.Add(ingestionQueuedWindow + time.Minute)); now = now.Add(5 * time.Second) {
		cfg.inboundRecovery.tick(false)
		if err := o.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		alerts.wait()
	}
	if !unseenNames(unseen, humanTS) {
		t.Fatalf("the person's line %s got no unseen alarm of its own; the observer's alarms named %d row(s)", humanTS, len(unseen))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lossBodies) != 1 || !strings.Contains(lossBodies[0], peerTS) || strings.Contains(lossBodies[0], humanTS) {
		t.Fatalf("the hold loop's loss mails %q, want one naming only the peer's line %s", lossBodies, peerTS)
	}
}

// Finding 2b. A room bound to A and B, A the guaranteed target. gc queued A's
// copy and refused B's (failed, or delivered short). The line must not wait
// behind A's queue: on main the drain replays it at once and B gets its copy.
// A's transcript showing the line later must not end it first.
func TestAckedFailedSiblingIsReplayedNotHeldBehindTheTargetsQueue(t *testing.T) {
	for _, sibling := range []deliveryReceiptMember{
		{SessionID: "s-b", Status: "failed", Delivered: 0, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"},
		{SessionID: "s-b", Status: "delivered", Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"},
	} {
		t.Run(sibling.Status, func(t *testing.T) {
			at := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
			now := at
			g, url := newFakeAckedGC(t)
			g.now = func() time.Time { return now }
			g.sessions["s-a"] = map[string]any{"id": "s-a", "running": true, "state": "active", "activity": "idle"}
			g.tokens["s-a"] = "inc-1"
			m := newTestAckedManager(t, url, "s-a", &now)
			line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
				Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000700.000700", Text: "a priority line for a room of two"}
			id, tagged, _, err := m.Admit(line, nil, "U1", "priority", "", "")
			if err != nil {
				t.Fatal(err)
			}
			mixed := queuedForReplacementReceipt("ir-mixed", "s-a", 90)
			mixed.status = "partial"
			mixed.members = append(mixed.members, sibling)
			m.cfg.inboundRecovery = recoveryTestConfig(t, url).inboundRecovery
			m.cfg.inboundRecovery.now = func() time.Time { return now }
			m.RecordDispatchResult(id, "s-a", "inc-1", true, mixed, nil)
			// gc's queue hands A its copy two minutes later.
			shownAt := at.Add(2 * time.Minute)
			for ; !now.After(at.Add(5 * time.Minute)); now = now.Add(5 * time.Second) {
				if !now.Before(shownAt) {
					g.mu.Lock()
					g.transcript["s-a"] = []json.RawMessage{hookEntry(t, "hook-a", shownAt,
						gcDeferredBlock(gcExtmsgReminder("C1", tagged.ProviderMessageID, "Example Person", redactInboundMessage(tagged).Text)))}
					g.mu.Unlock()
				}
				m.tick(context.Background())
				m.cfg.inboundRecovery.tick(false)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.posts)+len(g.direct["s-a"]) != 0 || len(g.direct["s-b"]) != 1 || !g.direct["s-b"][0].Before(shownAt) {
				t.Fatalf("want only B retried before A's proof, got room=%d direct=%v", len(g.posts), g.direct)
			}
		})
	}
}

// Finding 5b. The receipt names only B, queued; the target resolved to A. gc's
// queue of B's copy says nothing of A's, so A's new incarnation gets its replay
// at once, as on main.
func TestAckedQueuedOtherMemberDoesNotHoldTheTargetsReplay(t *testing.T) {
	at := time.Date(2026, 1, 2, 15, 30, 0, 0, time.UTC)
	now := at
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	g.sessions["s-a"] = map[string]any{"id": "s-a", "running": true, "state": "active", "activity": "idle"}
	g.tokens["s-a"] = "inc-1"
	m := newTestAckedManager(t, url, "s-a", &now)
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000800.000800", Text: "a priority line the receipt does not name the target for"}
	id, _, _, err := m.Admit(line, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	m.RecordDispatchResult(id, "s-a", "inc-1", true, queuedForReplacementReceipt("ir-other", "s-b", 90), nil)
	m.tick(context.Background())
	now = at.Add(2 * time.Minute)
	g.mu.Lock()
	g.tokens["s-a"] = "inc-2"
	g.mu.Unlock()
	m.tick(context.Background())
	if posts := g.postTimes(); len(posts) != 1 || posts[0].Sub(at) != 2*time.Minute {
		t.Fatalf("A's new incarnation got %d replays (%v), want one at once, as on main", len(posts), posts)
	}
}
