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

// fakeAckedGC answers the acknowledged-delivery manager's calls: the session
// probe and its bead, the room POST a drain makes, and a session transcript.
type fakeAckedGC struct {
	mu          sync.Mutex
	now         func() time.Time
	sessions    map[string]map[string]any // probe answer by the name asked
	tokens      map[string]string         // instance token by canonical id
	probeFails  map[string]int            // failing probes left by name
	posts       []time.Time
	direct      map[string][]time.Time
	transcript  map[string][]json.RawMessage // by canonical id
	olderPages  string
	postAnswer  string
	onFirstPost func()
}

func newFakeAckedGC(t *testing.T) (*fakeAckedGC, string) {
	g := &fakeAckedGC{sessions: map[string]map[string]any{}, tokens: map[string]string{},
		probeFails: map[string]int{}, transcript: map[string][]json.RawMessage{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		const base = "/v0/city/test-city/"
		path := strings.TrimPrefix(r.URL.Path, base)
		switch {
		case path == "extmsg/inbound" && r.Method == http.MethodPost:
			g.posts = append(g.posts, g.now())
			if len(g.posts) == 1 && g.onFirstPost != nil {
				g.onFirstPost()
			}
			if g.postAnswer != "" {
				fmt.Fprintf(w, `{"delivery":%s}`, g.postAnswer)
				return
			}
			fmt.Fprintf(w, `{"delivery":{"receipt_id":"ir-drain-%d","status":"delivered","delivered_bytes":10,"expected_bytes":10,`+
				`"members":[{"session_id":"s-any","status":"delivered","delivered_bytes":10,"expected_bytes":10}]}}`, len(g.posts))
		case strings.HasSuffix(path, "/messages") && r.Method == http.MethodPost:
			if g.direct == nil {
				g.direct = make(map[string][]time.Time)
			}
			parts := strings.Split(path, "/")
			id := parts[len(parts)-2]
			g.direct[id] = append(g.direct[id], g.now())
			fmt.Fprintf(w, `{"delivery":{"receipt_id":"ir-target","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`, id)
		case strings.HasPrefix(path, "bead/"):
			id := strings.TrimPrefix(path, "bead/")
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"instance_token": g.tokens[id]}})
		case strings.HasPrefix(path, "session/") && strings.HasSuffix(path, "/transcript"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "session/"), "/transcript")
			before := r.URL.Query().Get("before")
			if g.olderPages == "unavailable" && before != "" {
				http.Error(w, "older page unavailable", http.StatusServiceUnavailable)
				return
			}
			messages := g.transcript[id]
			if before != "" {
				messages = nil // proof exists only on the first page
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "format": "raw", "messages": messages,
				"pagination": map[string]any{"has_older_messages": g.olderPages != "", "truncated_before_message": before + "x"}})
		case strings.HasPrefix(path, "session/"):
			name := strings.TrimPrefix(path, "session/")
			if g.probeFails[name] > 0 {
				g.probeFails[name]--
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			info, ok := g.sessions[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(info)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return g, srv.URL
}

func (g *fakeAckedGC) postTimes() []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Time(nil), g.posts...)
}

func newTestAckedManager(t *testing.T, gcURL, target string, now *time.Time) *ackedDeliveryManager {
	t.Helper()
	policy := filepath.Join(t.TempDir(), "guaranteed-delivery.json")
	if err := os.WriteFile(policy, []byte(fmt.Sprintf(`{"target_session":%q}`, target)), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := newAckedDeliveryManager(config{cityPath: t.TempDir(), guaranteedDeliveryPath: policy,
		gcAPIBase: gcURL, cityName: "test-city", provider: "slack", deliveryReceiptGate: true})
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return *now }
	return m
}

func ackedEntry(m *ackedDeliveryManager, id string) ackedDeliveryEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.state.Entries[id]
}

// Round two's MAJOR 1 (gp-ffcs gate r2), in its own sequence: a room bound to
// A and B, A the guaranteed target. gc delivers the line to B and queues it
// for A's replacement session ("do not resend"). When A's next incarnation
// starts, gc drains its queue into it, so a drain repost inside gc's queued
// window would hand A a second copy and B a duplicate through the room. The
// drain leaves the line to gc's queue for ingestionQueuedWindow. A's own proof
// acknowledges it; with no proof by the window's end, it is replayed once.
func TestAckedDrainLeavesAQueuedLineToGcsQueue(t *testing.T) {
	for _, proven := range []bool{true, false} {
		t.Run(fmt.Sprintf("proven=%v", proven), func(t *testing.T) {
			at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
			now := at
			g, url := newFakeAckedGC(t)
			g.now = func() time.Time { return now }
			g.sessions["s-a"] = map[string]any{"id": "s-a", "running": true, "state": "active", "activity": "idle"}
			g.tokens["s-a"] = "inc-1"
			m := newTestAckedManager(t, url, "s-a", &now)
			line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
				Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000300.000300", Text: "a priority line for the shared room"}
			id, tagged, _, err := m.Admit(line, nil, "U1", "priority", "", "")
			if err != nil {
				t.Fatal(err)
			}
			// The live POST: B took the line whole, gc queued A's copy.
			shared := queuedForReplacementReceipt("ir-shared", "s-a", 90)
			shared.members = append(shared.members, deliveredReceipt("", "s-b", 90).members...)
			m.RecordDispatchResult(id, "s-a", "inc-1", true, shared, nil)
			m.tick(context.Background()) // A's incarnation inc-1 is known and drained.
			if len(g.postTimes()) != 0 {
				t.Fatal("setup posted")
			}

			// A's replacement session starts two minutes later. gc drains its
			// queue into it at its first prompt, half a minute after that.
			now = at.Add(2 * time.Minute)
			g.mu.Lock()
			g.tokens["s-a"] = "inc-2"
			g.mu.Unlock()
			drainedAt := at.Add(2*time.Minute + 30*time.Second)
			// Every tick writes the ledger with fsync, so the test steps 30 s
			// where the live poll steps 5 s.
			for ; !now.After(at.Add(ingestionQueuedWindow + 2*time.Minute)); now = now.Add(30 * time.Second) {
				if proven && !now.Before(drainedAt) {
					g.mu.Lock()
					g.transcript["s-a"] = []json.RawMessage{hookEntry(t, "hook-a", drainedAt,
						gcDeferredBlock(gcExtmsgReminder("C1", tagged.ProviderMessageID, "Example Person", redactInboundMessage(tagged).Text)))}
					g.mu.Unlock()
				}
				m.tick(context.Background())
			}
			posts := g.postTimes()
			if proven {
				if e := ackedEntry(m, id); len(posts) != 0 || e.State != "acked" || e.AckKind != "rendered_transcript" {
					t.Fatalf("gc's queue delivered the line to A: posts=%d state=%s ack=%s, want no repost and acked from A's transcript", len(posts), e.State, e.AckKind)
				}
				return
			}
			if len(posts) != 1 {
				t.Fatalf("drain posted %d times, want once after gc's queued window", len(posts))
			}
			if wait := posts[0].Sub(at); wait < ingestionQueuedWindow {
				t.Fatalf("drain reposted %v after gc queued the line, inside its %v window", wait, ingestionQueuedWindow)
			}
		})
	}
}

// Guard: gc's queue answer for another member of the room says nothing of the
// target's own copy. When the target took the line whole and its new
// incarnation starts before its transcript shows it, the drain replays it at
// once, as on main.
func TestAckedDrainHoldsOnlyTheTargetsOwnQueuedCopy(t *testing.T) {
	at := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	now := at
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	g.sessions["s-a"] = map[string]any{"id": "s-a", "running": true, "state": "active", "activity": "idle"}
	g.tokens["s-a"] = "inc-1"
	m := newTestAckedManager(t, url, "s-a", &now)
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000350.000350", Text: "a priority line the target took whole"}
	id, _, _, err := m.Admit(line, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	shared := deliveredReceipt("ir-whole", "s-a", 90)
	shared.status = "pending"
	shared.members = append(shared.members, queuedForReplacementReceipt("", "s-b", 90).members...)
	m.RecordDispatchResult(id, "s-a", "inc-1", true, shared, nil)
	m.tick(context.Background())
	now = at.Add(2 * time.Minute)
	g.mu.Lock()
	g.tokens["s-a"] = "inc-2"
	g.mu.Unlock()
	m.tick(context.Background())
	if posts := g.postTimes(); len(posts) != 1 || posts[0].Sub(at) != 2*time.Minute {
		t.Fatalf("the target's new incarnation got %d replays (%v), want one at once, as on main", len(posts), posts)
	}
}

// Round two's MAJOR 3 (gp-ffcs gate r2): a named target whose first probe
// failed. The live POST reached its canonical session, whose transcript then
// shows the line, but the ledger still names the alias, so the observer's
// proof is refused. When the next poll resolves the alias, the drain must
// read the transcript before it replays, not after.
func TestAckedDrainVerifiesTheTranscriptBeforeReplay(t *testing.T) {
	t.Run("complete", func(t *testing.T) { checkPreReplayProof(t, "") })
	t.Run("older page unavailable", func(t *testing.T) { checkPreReplayProof(t, "unavailable") })
	t.Run("page budget exhausted", func(t *testing.T) { checkPreReplayProof(t, "unbounded") })
}

func checkPreReplayProof(t *testing.T, olderPages string) {
	at := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	now := at
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	g.sessions["worker"] = map[string]any{"id": "canon-1", "alias": "worker", "session_name": "worker-session", "running": true, "state": "active", "activity": "idle"}
	g.tokens["canon-1"] = "inc-1"
	g.probeFails["worker"] = 1
	m := newTestAckedManager(t, url, "worker", &now)
	line := externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: "C1", Kind: "room"},
		Actor: externalActor{ID: "U1", DisplayName: "Example Person"}, ProviderMessageID: "1700000400.000400", Text: "a priority line for a named target"}
	id, tagged, _, err := m.Admit(line, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	inc, running, canonical, probeOK, _ := m.PrepareLiveDispatch(context.Background(), "worker", id)
	if probeOK || canonical != "worker" {
		t.Fatalf("setup: the first probe should fail and leave the alias, got canonical=%q probeOK=%v", canonical, probeOK)
	}
	m.RecordDispatchResult(id, canonical, inc, running, deliveredReceipt("ir-live", "canon-1", 60), nil)

	// The canonical session shows the line; the observer's proof names it.
	rendered := userTextEntry(t, "u-live", at.Add(3*time.Second), gcExtmsgReminder("C1", tagged.ProviderMessageID, "Example Person", redactInboundMessage(tagged).Text))
	g.mu.Lock()
	g.transcript["canon-1"] = []json.RawMessage{rendered}
	g.olderPages = olderPages
	g.mu.Unlock()
	now = at.Add(10 * time.Second)
	m.AckFromTranscript(context.Background(), "C1", line.ProviderMessageID, "canon-1", &ingestionEvidence{SessionID: "canon-1", EntryID: "u-live", Timestamp: at.Add(3 * time.Second), Kind: "user"})
	if e := ackedEntry(m, id); e.State == "acked" {
		t.Fatalf("setup: the observer's proof should be refused while the ledger names the alias")
	}

	for now = at.Add(15 * time.Second); !now.After(at.Add(2 * time.Minute)); now = now.Add(5 * time.Second) {
		m.tick(context.Background())
	}
	if posts := g.postTimes(); len(posts) != 0 {
		t.Fatalf("the drain reposted a line the session's transcript already shows (%d posts)", len(posts))
	}
	if e := ackedEntry(m, id); e.State != "acked" || e.AckKind != "rendered_transcript" {
		t.Fatalf("entry state=%s ack=%s, want acked from the transcript", e.State, e.AckKind)
	}
}
