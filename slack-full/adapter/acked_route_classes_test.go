package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gp-dqk1w, the second review round of the change. Each point is tested as a
// class, a table of the ways it can happen, with SLACK_ACKED_DELIVERY on:
//
//  1. whatever first proves the target has a line makes the line's
//     conversation the target's current one, and nothing later takes it back;
//  2. a line and its twin give the target one copy across a restart;
//  3. a lane's copy waits for its turn behind every earlier line;
//  4. no wait for another line, target or drain holds a dispatch slot;
//  5. a row that names no lanes is left to a lane only when a lane could
//     have carried its line;
//  6. gc's 202 alone is no delivery, whatever it says;
//  7. a line whose hand-off failed is not posted before its retry time.

// --- the three pack commands ---------------------------------------------------

// packCommandHost is gc and the adapter as the pack's scripts call them for
// session s-a: s-a's last inbound through gc was in the bound room
// C0BOUNDROOM, and the adapter's delivery log is deliveries.
type packCommandHost struct {
	url string
	mu  sync.Mutex
	// acts is where each command acted: "conversation thread-or-message".
	acts []string
}

const (
	packBoundRoom   = "C0BOUNDROOM"
	packBoundThread = "1700000600.000600"
	packBoundTS     = "1700000601.000601"
)

func newPackCommandHost(t *testing.T, deliveries *mentionOnlyDeliveryLog) *packCommandHost {
	t.Helper()
	h := &packCommandHost{}
	bound := map[string]string{"provider": "slack", "account_id": "T0TESTWS", "scope_id": "test-city", "conversation_id": packBoundRoom, "kind": "room"}
	inboundAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	items := func(w http.ResponseWriter, v ...any) {
		if v == nil {
			v = []any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": v, "total": len(v)})
	}
	mux := http.NewServeMux()
	const city = "/v0/city/test-city"
	mux.HandleFunc("GET "+city+"/sessions", func(w http.ResponseWriter, _ *http.Request) {
		items(w, map[string]string{"id": "s-a", "alias": "worker", "session_name": "worker-s"})
	})
	mux.HandleFunc("GET "+city+"/events", func(w http.ResponseWriter, _ *http.Request) {
		items(w, map[string]any{"type": "extmsg.inbound", "ts": inboundAt, "payload": map[string]string{
			"provider": "slack", "conversation_id": packBoundRoom, "target_session": "s-a"}})
	})
	mux.HandleFunc("GET "+city+"/extmsg/bindings", func(w http.ResponseWriter, _ *http.Request) {
		items(w, map[string]any{"Status": "active", "Conversation": bound})
	})
	mux.HandleFunc("GET "+city+"/extmsg/transcript", func(w http.ResponseWriter, _ *http.Request) {
		items(w, map[string]any{"Kind": "inbound", "ProviderMessageID": packBoundTS, "ReplyToMessageID": packBoundThread, "Conversation": bound})
	})
	mux.HandleFunc("GET "+city+"/svc/slack/mention-only/deliveries", handleMentionOnlyDeliveries(deliveries))
	act := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Conversation struct {
				ID string `json:"conversation_id"`
			} `json:"conversation"`
			ReplyTo   string `json:"reply_to_message_id"`
			MessageID string `json:"message_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.mu.Lock()
		h.acts = append(h.acts, req.Conversation.ID+" "+req.ReplyTo+req.MessageID)
		h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"delivered": true, "ok": true, "message_id": "9.000", "file_id": "F1",
			"Receipt": map[string]any{"Delivered": true, "MessageID": "9.000"}})
	}
	for _, path := range []string{"/extmsg/outbound", "/extmsg/outbound-file", "/svc/slack/publish", "/svc/slack/publish-file", "/svc/slack/react"} {
		mux.HandleFunc("POST "+city+path, act)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

// where runs the pack's reply-current and upload with the current thread and
// an implicit reaction, as session s-a, and returns where each one acted.
func (h *packCommandHost) where(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range []struct {
		name, script string
		args         []string
	}{
		{"reply", "slack_chat_reply_current.py", []string{"--body", "fixture", "--thread-current"}},
		{"upload", "slack_chat_upload.py", []string{"--file", file, "--thread-current"}},
		{"reaction", "slack_chat_react.py", []string{"--emoji", "eyes"}},
	} {
		cmd := exec.Command("python3", append([]string{"-B", filepath.Join("..", "scripts", c.script), "--session", "s-a"}, c.args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GC_CITY_NAME=test-city", "GC_CITY_PATH=" + dir,
			"GC_API_BASE_URL=" + h.url, "SLACK_WORKSPACE_ID=T0TESTWS", "GC_SESSION_ID=s-a"}
		out, err := cmd.CombinedOutput()
		h.mu.Lock()
		acts := h.acts
		h.acts = nil
		h.mu.Unlock()
		if err != nil || len(acts) != 1 {
			t.Fatalf("%s: err=%v acts=%v output:\n%s", c.name, err, acts, out)
		}
		got[c.name] = acts[0]
	}
	return got
}

// wantWhere fails unless all three commands acted on line ts of thread in
// channel: the reply and the file in its thread, the reaction on the line.
func (h *packCommandHost) wantWhere(t *testing.T, channel, ts, thread string) {
	t.Helper()
	want := map[string]string{"reply": channel + " " + thread, "upload": channel + " " + thread, "reaction": channel + " " + ts}
	got := h.where(t)
	t.Logf("the commands acted at %v", got)
	for name, place := range want {
		if got[name] != place {
			t.Errorf("%s acted at %q, want %q", name, got[name], place)
		}
	}
}

// --- 1. every proof ------------------------------------------------------------

// proveOwnRoute hands a line of thread in C0NOROUTE1 to s-a by its own route,
// live, and returns its row.
func proveOwnRoute(t *testing.T, m *ackedDeliveryManager, channel, ts, thread, text string) string {
	t.Helper()
	ctx := context.Background()
	line := routeLine(channel, ts, text)
	line.ReplyToMessageID = thread
	id, _, _, err := m.Admit(line, nil, "U0EXAMPLE1", "priority_user", "", "")
	if err != nil {
		t.Fatal(err)
	}
	inc, running, canonical, _, leave := m.PrepareLiveDispatch(ctx, "s-a", id)
	if leave || !m.AcquireDispatchClaim(id) {
		t.Fatalf("setup: the line should go now (leave=%v)", leave)
	}
	m.RecordDispatchResult(id, canonical, inc, running, deliveryReceipt{present: true, id: "room-live", status: "no_route"}, nil)
	m.ReleaseDispatchClaim(id)
	return id
}

// Point 1. gc's delivered report, the line rendered in the target's
// transcript and an explicit ack come in every order, for a synchronous
// answer and for a 202. The first of them makes the line's conversation the
// target's current one; none that comes later, not even gc reporting the
// post failed, takes it back. All three pack commands act there.
func TestAckedAnyProofMakesTheLineTheCurrentConversation(t *testing.T) {
	const channel, ts, thread = "C0NOROUTE1", "1700000702.000702", "1700000701.000701"
	accepted := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"status":"accepted","request_id":"req-1","event_cursor":"1"}`)
	}
	for _, tc := range []struct {
		name string
		// answer is gc's answer to the post; "202" answers are reported on by
		// the "report" and "failed" steps.
		answer string
		// during is the proof that lands before gc has answered the post.
		during string
		proofs []string
	}{
		{name: "202_report_transcript_ack", answer: "202", proofs: []string{"report", "transcript", "ack"}},
		{name: "202_report_ack_transcript", answer: "202", proofs: []string{"report", "ack", "transcript"}},
		{name: "202_transcript_report_ack", answer: "202", proofs: []string{"transcript", "report", "ack"}},
		{name: "202_transcript_ack_report", answer: "202", proofs: []string{"transcript", "ack", "report"}},
		{name: "202_ack_report_transcript", answer: "202", proofs: []string{"ack", "report", "transcript"}},
		{name: "202_ack_transcript_report", answer: "202", proofs: []string{"ack", "transcript", "report"}},
		{name: "202_transcript_then_failed", answer: "202", proofs: []string{"transcript", "failed"}},
		{name: "202_ack_then_failed", answer: "202", proofs: []string{"ack", "failed"}},
		{name: "202_transcript_before_the_answer", answer: "202", during: "transcript", proofs: []string{"report"}},
		{name: "sync_transcript_ack", answer: "200", proofs: []string{"transcript", "ack"}},
		{name: "sync_ack_transcript", answer: "200", proofs: []string{"ack", "transcript"}},
		{name: "sync_transcript_before_the_answer", answer: "200", during: "transcript"},
		{name: "sync_queued_then_transcript", answer: "queued", proofs: []string{"transcript"}},
		{name: "sync_queued_then_ack", answer: "queued", proofs: []string{"ack"}},
		{name: "answer_lost_after_the_transcript", answer: "500", during: "transcript"},
		{name: "answer_lost_after_the_ack", answer: "500", during: "ack"},
		{name: "answer_lost_then_transcript", answer: "500", proofs: []string{"transcript"}},
		{name: "answer_lost_then_ack", answer: "500", proofs: []string{"ack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			g, url := newRouteFakeGC(t)
			m := newRouteTestManager(t, url, t.TempDir())
			deliveries := newMentionOnlyDeliveryLog()
			m.cfg.mentionOnlyDeliveries = deliveries
			id := ackedDeliveryID(channel, ts, "")
			prove := func(proof string) {
				switch proof {
				case "report", "failed":
					if proof == "failed" {
						g.set(func(g *routeFakeGC) { g.reqFailed[1] = true })
					}
					g.releaseReports()
					routeWait(t, 3*time.Second, "gc's report read", func() bool { return routeRow(t, m, id)["accepted_request"] == nil })
					time.Sleep(50 * time.Millisecond)
				case "transcript":
					m.verifyRenderedTranscripts(ctx, "s-a", "inc-1")
				case "ack":
					if _, err := m.AckExplicit(ctx, id, "s-a", "inc-1"); err != nil {
						t.Error(err)
					}
				}
			}
			g.set(func(g *routeFakeGC) {
				g.noRoute[channel] = true
				g.renderOwn, g.holdReports = true, true
				if tc.during != "" {
					g.ownRendered = func() { prove(tc.during) }
				}
				g.ownAnswer = func(w http.ResponseWriter) {
					switch tc.answer {
					case "202":
						accepted(w)
					case "500":
						http.Error(w, "the answer is lost", http.StatusInternalServerError)
					case "queued":
						fmt.Fprint(w, `{"delivery":{"receipt_id":"own-1","status":"pending","members":[{"session_id":"s-a","status":"pending"}]}}`)
					default:
						fmt.Fprint(w, `{"delivery":{"receipt_id":"own-1","status":"delivered","members":[{"session_id":"s-a","status":"delivered"}]}}`)
					}
				}
			})
			proveOwnRoute(t, m, channel, ts, thread, "CURRENT_CONVERSATION")
			for i, proof := range tc.proofs {
				prove(proof)
				if records := deliveries.forSession("s-a"); len(records) != 1 || records[0].Provisional {
					t.Errorf("after proof %d (%s) the delivery log holds %+v, want the line, confirmed", i+1, proof, records)
				}
			}
			newPackCommandHost(t, deliveries).wantWhere(t, channel, ts, thread)
		})
	}
}

// Point 1, the record's place: an earlier own-route line is proved only
// after the session received, and gc confirmed, a later one. The later line
// stays the current conversation.
func TestAckedLateProofDoesNotOutrankANewerLine(t *testing.T) {
	for _, proof := range []string{"transcript", "ack"} {
		t.Run(proof, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			g, url := newRouteFakeGC(t)
			g.set(func(g *routeFakeGC) {
				g.noRoute["C0NOROUTE1"], g.noRoute["C0NOROUTE2"] = true, true
				g.async, g.failReq, g.failCode = true, 1, "timeout"
			})
			m := newRouteTestManager(t, url, t.TempDir())
			deliveries := newMentionOnlyDeliveryLog()
			m.cfg.mentionOnlyDeliveries = deliveries
			clock := stoppedClock(m)
			older := proveOwnRoute(t, m, "C0NOROUTE1", "1700000703.000703", "1700000701.000701", "OLDER_LINE")
			routeWait(t, 3*time.Second, "gc keeping the older line queued", func() bool { return routeRow(t, m, older)["accepted_request"] == nil })
			g.set(func(g *routeFakeGC) { g.async, g.renderOwn = false, true })
			clock(10 * time.Second)
			proveOwnRoute(t, m, "C0NOROUTE2", "1700000705.000705", "1700000704.000704", "NEWER_LINE")
			clock(10 * time.Second)
			if proof == "ack" {
				if _, err := m.AckExplicit(ctx, older, "s-a", "inc-1"); err != nil {
					t.Fatal(err)
				}
			} else {
				g.set(func(g *routeFakeGC) {
					m.mu.Lock()
					line := *m.state.Entries[older].ReplayInbound
					m.mu.Unlock()
					g.renderLocked(formatRoomReminder(m.cfg, m.replayMessage(older, line, "inc-1"), "room"))
				})
				m.verifyRenderedTranscripts(ctx, "s-a", "inc-1")
			}
			if state := routeRow(t, m, older)["state"]; state != "acked" {
				t.Fatalf("setup: the older line is %v, want acked", state)
			}
			newPackCommandHost(t, deliveries).wantWhere(t, "C0NOROUTE2", "1700000705.000705", "1700000704.000704")
		})
	}
}

// Point 1, the adapter restarted, for a line the mention-only lane carried:
// the ledger knows its target has it, so its conversation is current again,
// whether the proof came before the restart or after it.
func TestAckedLaneConversationOutlivesTheAdapter(t *testing.T) {
	const ts = "1700000707.000707"
	for _, proof := range []string{"before_the_restart", "after_the_restart"} {
		t.Run(proof, func(t *testing.T) {
			h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.noRoute["C0MENTION1"] = true }, nil)
			h.event(t, botMentionEnvelope(t, "message", "EvLaneOutlive", "C0MENTION1", ts, "", "<@"+testBotUserID+"> LANE_OUTLIVES", true))
			if len(ownPostsOf(h.g, ts)) != 1 {
				t.Fatal("setup: the lane should have made its copy")
			}
			ack := func() {
				if _, err := h.m.AckExplicit(context.Background(), ackedDeliveryID("C0MENTION1", ts, ""), "s-a", "inc-1"); err != nil {
					t.Fatal(err)
				}
			}
			if proof == "before_the_restart" {
				ack()
			}
			h.restart(t)
			if proof == "after_the_restart" {
				ack()
			}
			newPackCommandHost(t, h.cfg.mentionOnlyDeliveries).wantWhere(t, "C0MENTION1", ts, ts)
		})
	}
}

// Point 1, the adapter restarted: the delivery log is in memory, and the
// ledger's rows fill it again, so a line proved before the restart is still
// the target's current conversation after it.
func TestAckedOwnRouteConversationOutlivesTheAdapter(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{"priority_users": []string{"U0EXAMPLE1"}, "target_session": "session-example"})
	gcMock := newMockAckedGC(t)
	gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock)
	ts := fmt.Sprintf("%d.000706", time.Now().Unix())
	adapter.sendSignedEvent(t, "EvOutlive-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts, Text: "OUTLIVES_THE_ADAPTER"})
	routeWait(t, max(15*time.Second, ackedWaitFloor), "the row acked", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 1
	})
	records := func(p *runningAdapterProc) []mentionOnlyDelivery {
		code, body, err := p.getInternal("/mention-only/deliveries?session_id=session-example")
		var res struct {
			Items []mentionOnlyDelivery `json:"items"`
		}
		if err != nil || code != http.StatusOK || json.Unmarshal(body, &res) != nil {
			t.Fatalf("read the delivery log: code=%d err=%v body=%s", code, err, body)
		}
		return res.Items
	}
	before := records(adapter)
	adapter.killSIGKILL(t)
	after := records(startRouteAdapter(t, cityDir, gcMock, slackMock))
	t.Logf("before the restart %+v\nafter it %+v", before, after)
	if len(before) != 1 || before[0].Provisional {
		t.Fatalf("setup: the delivery log before the restart is %+v, want the line, confirmed", before)
	}
	if len(after) != 1 || after[0].Provisional || after[0].TS != ts || !after[0].ReceivedAt.Equal(before[0].ReceivedAt) {
		t.Errorf("the delivery log after the restart is %+v, want the line as before it", after)
	}
}

// --- 2. twins across a restart ---------------------------------------------------

// restart is the adapter restarted over the same city: a new ledger manager
// on the saved ledger, and every in-memory claim and log empty.
func (h *ledgerEventHarness) restart(t *testing.T) {
	t.Helper()
	h.cfg.draining.Store(true) // the stopped adapter's workers
	time.Sleep(50 * time.Millisecond)
	h.cfg.draining = new(atomic.Bool)
	h.cfg.channelClaims = newEventDedupCache(eventDedupTTL)
	h.cfg.eventDedup = newEventDedupCache(eventDedupTTL)
	h.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
	h.cfg.busyMarks = newBusyReactionRegistry()
	h.cfg.ackedDelivery = nil
	m, err := newAckedDeliveryManager(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	h.cfg.ackedDelivery = m
	m.cfg = h.cfg
	m.fillDeliveryLog() // as main does
	draining := h.cfg.draining
	t.Cleanup(func() { draining.Store(true) })
}

// holdMentionOnly shortens how long an event waits for the mention-only lane.
func holdMentionOnly(t *testing.T, d time.Duration) {
	t.Helper()
	prev := mentionOnlyConfirmHold
	mentionOnlyConfirmHold = d
	t.Cleanup(func() { mentionOnlyConfirmHold = prev })
}

// Point 2. The adapter restarts between the two envelopes of one Slack
// message. The first envelope's copy, whoever made it, is the only one the
// target gets: the row is acked, or handed over and not acked, or awaiting
// gc's report, or kept in gc's queue.
func TestAckedTwinAfterARestartGetsNoSecondCopy(t *testing.T) {
	holdMentionOnly(t, 50*time.Millisecond)
	mention := "<@" + testBotUserID + "> TWIN_ACROSS_A_RESTART"
	for _, first := range []struct {
		name, channel, text string
		firstType, twinType string
		firstAuth           bool
	}{
		// No bot authorization on the first envelope: the ledger's own copy.
		{"ledger_copy_first", "C0MENTION1", mention, "message", "app_mention", false},
		// The mention-only lane's copy.
		{"lane_copy_first", "C0MENTION1", mention, "app_mention", "message", true},
		// The alias leg's copy.
		{"alias_copy_first", "C0NOROUTE1", "@helper: TWIN_ACROSS_A_RESTART", "message", "message", true},
	} {
		for _, state := range []string{"acked", "handed_over", "awaiting_report", "queued"} {
			t.Run(first.name+"_"+state, func(t *testing.T) {
				h := newLedgerEventHarness(t, func(g *routeFakeGC) {
					g.noRoute["C0MENTION1"], g.noRoute["C0NOROUTE1"] = true, true
					g.async, g.holdReports = state == "awaiting_report" || state == "queued", state == "awaiting_report"
					if state == "queued" {
						g.failReq, g.failCode = 1, "timeout"
					}
				}, nil)
				const ts = "1700000731.000731"
				send := func(eventType, eventID string, auth bool) {
					aliases := newTestHandleAliasRegistry(t)
					if err := aliases.Set("helper", "s-a"); err != nil {
						t.Fatal(err)
					}
					h.cfg.handleAliases = aliases
					processSlackEvent(h.cfg, aliases, nil, nil, nil, nil, botMentionEnvelope(t, eventType, eventID, first.channel, ts, "", first.text, auth), func() {})
				}
				send(first.firstType, "EvTwin-1", first.firstAuth)
				routeWait(t, 3*time.Second, "the first copy", func() bool { return len(ownPostsOf(h.g, ts)) == 1 })
				var id string
				routeWait(t, 3*time.Second, "the row", func() bool {
					h.m.mu.Lock()
					defer h.m.mu.Unlock()
					for k := range h.m.state.Entries {
						id = k
					}
					return id != ""
				})
				time.Sleep(150 * time.Millisecond)
				if state == "acked" {
					if _, err := h.m.AckExplicit(context.Background(), id, "s-a", "inc-1"); err != nil {
						t.Fatal(err)
					}
				}
				before := routeRow(t, h.m, id)
				h.restart(t)
				send(first.twinType, "EvTwin-2", true)
				time.Sleep(300 * time.Millisecond)
				h.m.tick(context.Background())
				own := ownPostsOf(h.g, ts)
				t.Logf("row before the restart: state=%v route=%v attempts=%v accepted=%v; copies %v", before["state"], before["route"], routeAttempts(before), before["accepted_request"] != nil, own)
				if len(own) != 1 {
					t.Errorf("the target received %d copies of one Slack message across a restart, want 1", len(own))
				}
			})
		}
	}
}

// --- 3. a lane's turn, 4. the slot -------------------------------------------------

// slotEvent runs env as the Slack handler does: it takes a dispatch slot, or
// drops the event when none is free, and reports which.
func (h *ledgerEventHarness) slotEvent(t *testing.T, aliases *handleAliasRegistry, env slackEventEnvelope) bool {
	t.Helper()
	release, _, ok := h.cfg.acquireDispatchSlot()
	if ok {
		go processSlackEvent(h.cfg, aliases, nil, nil, nil, nil, env, release)
	}
	return ok
}

// reachesMeanwhile sends env, a line for another session, again until it finds
// a dispatch slot, and reports whether it did and whether gc then got it for
// its session, each within slotWait. The caller keeps the earlier line of s-a
// stuck throughout, so a slot held on that line's account never comes back.
func (h *ledgerEventHarness) reachesMeanwhile(t *testing.T, aliases *handleAliasRegistry, env slackEventEnvelope, ts string) (slot, reached bool) {
	t.Helper()
	start := time.Now()
	for !slot && time.Since(start) < slotWait {
		if slot = h.slotEvent(t, aliases, env); !slot {
			time.Sleep(20 * time.Millisecond)
		}
	}
	slotAfter := time.Since(start)
	for slot && !reached && time.Since(start) < slotAfter+slotWait {
		_, received, _ := h.g.snapshot()
		if reached = slices.Contains(received, ts); !reached {
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Logf("a line for another session: slot=%v after %v, received=%v after %v", slot, slotAfter.Round(time.Millisecond), reached, time.Since(start).Round(time.Millisecond))
	return slot, reached
}

// slotWait is ample for a free slot on a slow disk (every step of a line syncs
// the ledger, and one sync can take a second), and well inside slotGate, the
// drain gate these tests run with. A passing test waits for neither.
const (
	slotWait = 15 * time.Second
	slotGate = 60 * time.Second
)

// runLedger runs m's loop until the test ends.
func runLedger(t *testing.T, m *ackedDeliveryManager) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
}

// laneWait is one way an earlier line of s-a is not handed over yet.
type laneWait struct {
	name string
	// start leaves line tsA to s-a unhanded and returns what lets it go.
	start func(t *testing.T, h *ledgerEventHarness, tsA string) (conclude func())
}

func laneWaits() []laneWait {
	ctx := context.Background()
	return []laneWait{
		{"awaiting_its_report", func(t *testing.T, h *ledgerEventHarness, tsA string) func() {
			h.g.set(func(g *routeFakeGC) { g.async, g.holdReports = true, true })
			h.event(t, botMentionEnvelope(t, "message", "EvTurn-A", "C0NOROUTE1", tsA, "", "TURN_ONE", true))
			if routeRow(t, h.m, ackedDeliveryID("C0NOROUTE1", tsA, ""))["accepted_request"] == nil {
				t.Fatal("setup: the first line should await gc's report")
			}
			return func() { h.g.releaseReports() }
		}},
		{"waiting_for_its_retry", func(t *testing.T, h *ledgerEventHarness, tsA string) func() {
			h.g.set(func(g *routeFakeGC) { g.refuse[tsA] = http.StatusServiceUnavailable })
			h.event(t, botMentionEnvelope(t, "message", "EvTurn-A", "C0ORDER1", tsA, "", "TURN_ONE", true))
			if retryAt(h.m, ackedDeliveryID("C0ORDER1", tsA, "")).IsZero() {
				t.Fatal("setup: the first line should wait for its retry")
			}
			return func() { h.g.set(func(g *routeFakeGC) { delete(g.refuse, tsA) }) }
		}},
		{"under_another_sender", func(t *testing.T, h *ledgerEventHarness, tsA string) func() {
			id, tagged := routeAdmit(t, h.m, "C0ORDER1", tsA, "TURN_ONE")
			inc, run, can, _, leave := h.m.PrepareLiveDispatch(ctx, "s-a", id)
			if leave || !h.m.AcquireDispatchClaim(id) {
				t.Fatal("setup: the first line should go now")
			}
			return func() {
				tagged.ackedIncarnationKey = inc
				receipt, err := postInboundWithReceipt(h.m.cfg, tagged)
				h.m.RecordDispatchResult(id, can, inc, run, receipt, err)
				h.m.ReleaseDispatchClaim(id)
			}
		}},
		{"in_an_open_drain", func(t *testing.T, h *ledgerEventHarness, tsA string) func() {
			h.g.set(func(g *routeFakeGC) { g.running = false })
			h.event(t, botMentionEnvelope(t, "message", "EvTurn-A", "C0ORDER1", tsA, "", "TURN_ONE", true))
			started, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			h.g.set(func(g *routeFakeGC) {
				g.running, g.token = true, "inc-2"
				g.onPost = func(_, ts string) {
					if ts == tsA {
						once.Do(func() { close(started); <-resume })
					}
				}
			})
			go h.m.tick(ctx)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("setup: the drain posted nothing")
			}
			return sync.OnceFunc(func() { close(resume) })
		}},
	}
}

// ownPosted reports whether gc got an own-route post of ts.
func ownPosted(g *routeFakeGC, ts string) bool { return len(ownPostsOf(g, ts)) > 0 }

// Points 3 and 4, together: B, a guaranteed line a lane carries to s-a,
// arrives while the earlier line A is not handed over, on the only dispatch
// slot. B's copy waits until A is handed over, and its wait holds no slot: a
// message C for another session finds the slot and reaches that session while
// A still waits.
func TestAckedLaneCopyWaitsForItsTurnOffTheSlot(t *testing.T) {
	const tsA, tsB, tsC, tsD = "1700000781.000781", "1700000782.000782", "1700000783.000783", "1700000784.000784"
	for _, lane := range []struct{ name, channel, text string }{
		{"mention_only", "C0MENTION1", "<@" + testBotUserID + "> TURN_TWO"},
		{"alias", "C0NOROUTE1", "@helper: TURN_TWO"},
	} {
		for _, wait := range laneWaits() {
			t.Run(lane.name+"_"+wait.name, func(t *testing.T) {
				h := newLedgerEventHarness(t, func(g *routeFakeGC) {
					g.noRoute["C0MENTION1"], g.noRoute["C0NOROUTE1"] = true, true
				}, func(cfg *config) {
					cfg.dispatchSem = make(chan struct{}, 1)
					cfg.ackedDeliveryPollInterval = time.Second // the real retry backoff
					cfg.ackedDeliveryDrainGate = slotGate
				})
				aliases := newTestHandleAliasRegistry(t)
				if err := aliases.Set("helper", "s-a"); err != nil {
					t.Fatal(err)
				}
				conclude := wait.start(t, h, tsA)
				runLedger(t, h.m)
				t.Cleanup(conclude)
				if !h.slotEvent(t, aliases, botMentionEnvelope(t, "message", "EvTurn-B", lane.channel, tsB, "", lane.text, true)) {
					t.Fatal("setup: no slot for the second line")
				}
				// C, not a guaranteed line, for the session bound to C0OTHER1.
				raw, _ := json.Marshal(slackMessageEvent{Type: "message", Channel: "C0OTHER1", User: "U_OTHER", TS: tsC, Text: "TURN_OTHER_SESSION"})
				got, reached := h.reachesMeanwhile(t, aliases, slackEventEnvelope{Type: "event_callback", EventID: "EvTurn-C", Event: raw}, tsC)
				if early := ownPosted(h.g, tsB); early {
					t.Errorf("the lane posted its copy of the second line while the first was %s", wait.name)
				}
				if !got || !reached {
					t.Errorf("while the second line waited for its turn, a message for another session: slot=%v, received=%v; want both", got, reached)
				}
				// D, a later guaranteed line of s-a, does not pass the lane's
				// waiting copy either.
				later := false
				for start := time.Now(); !later && time.Since(start) < slotWait; time.Sleep(20 * time.Millisecond) {
					later = h.slotEvent(t, aliases, botMentionEnvelope(t, "message", "EvTurn-D", "C0ORDER1", tsD, "", "TURN_FOUR", true))
				}
				if !later {
					t.Error("no slot for a later line")
				}
				time.Sleep(100 * time.Millisecond)
				h.g.set(func(g *routeFakeGC) { g.async = false })
				conclude()
				routeWait(t, 2*slotWait, "every line at its session", func() bool { _, received, _ := h.g.snapshot(); return len(received) >= 4 })
				time.Sleep(200 * time.Millisecond)
				_, received, _ := h.g.snapshot()
				toTarget := slices.DeleteFunc(slices.Clone(received), func(ts string) bool { return ts == tsC })
				t.Logf("s-a received %v", routeSuffixes(toTarget))
				if want := []string{tsA, tsB, tsD}; !slices.Equal(toTarget, want) {
					t.Errorf("s-a received %v, want %v once each and in order", routeSuffixes(toTarget), routeSuffixes(want))
				}
			})
		}
	}
}

// Point 3, what a lane does not wait for: a line gc refused for good, and
// lines owed to a target that is not running (the lane's post is what gc
// wakes it with, as before this change).
func TestAckedLaneCopyDoesNotWaitForARefusedLineOrAStoppedTarget(t *testing.T) {
	const tsA, tsB = "1700000785.000785", "1700000786.000786"
	for _, tc := range []struct {
		name  string
		setup func(g *routeFakeGC)
	}{
		{"refused_for_good", func(g *routeFakeGC) { g.refuse[tsA] = http.StatusRequestEntityTooLarge }},
		{"target_stopped", func(g *routeFakeGC) { g.running = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.noRoute["C0MENTION1"] = true; tc.setup(g) }, nil)
			h.event(t, botMentionEnvelope(t, "message", "EvFree-A", "C0ORDER1", tsA, "", "FREE_ONE", true))
			h.event(t, botMentionEnvelope(t, "message", "EvFree-B", "C0MENTION1", tsB, "", "<@"+testBotUserID+"> FREE_TWO", true))
			routeWait(t, 2*time.Second, "the lane's copy", func() bool { return ownPosted(h.g, tsB) })
		})
	}
}

// Point 4, the live path itself: no line waits on a drain or posts another
// line while it holds the event's slot. The only slot is free again, and a
// guaranteed line for another session reaches it, while the drain of s-a
// (or a post of an earlier line of s-a) is stuck.
func TestAckedLiveLineHoldsNoSlotOnAnotherLinesAccount(t *testing.T) {
	const tsA, tsB, tsC = "1700000761.000761", "1700000762.000762", "1700000763.000763"
	for _, tc := range []struct {
		name string
		// second is the line that arrives behind the stuck one.
		second func(t *testing.T) slackEventEnvelope
		// drainFirst: a drain already holds s-a's gate when it arrives.
		// Otherwise only the earlier line is owed.
		drainFirst bool
	}{
		{"behind_an_open_drain", func(t *testing.T) slackEventEnvelope {
			return botMentionEnvelope(t, "message", "EvSlot-B", "C0ORDER1", tsB, "", "SLOT_TWO", true)
		}, true},
		{"behind_an_owed_line", func(t *testing.T) slackEventEnvelope {
			return botMentionEnvelope(t, "message", "EvSlot-B", "C0ORDER1", tsB, "", "SLOT_TWO", true)
		}, false},
		{"bot_shaped_post", func(t *testing.T) slackEventEnvelope {
			raw, _ := json.Marshal(slackMessageEvent{Type: "message", Channel: "C0ORDER1", User: "U_ALICE", BotID: "B0EXAMPLE1", AppID: "A0OTHERAPP", TS: tsB, Text: "SLOT_TWO"})
			return slackEventEnvelope{Type: "event_callback", EventID: "EvSlot-B", Event: raw}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.running = false; g.others = []string{"s-b"} }, func(cfg *config) {
				cfg.dispatchSem = make(chan struct{}, 1)
				cfg.ackedDeliveryDrainGate = slotGate
				policy := `{"priority_users":["U_ALICE"],"override_mention_only":true,"allow_priority_user_bot_posts":true,"target_session":"s-a","channel_targets":{"C0OTHER1":"s-b"}}`
				if err := os.WriteFile(cfg.guaranteedDeliveryPath, []byte(policy), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			h.event(t, botMentionEnvelope(t, "message", "EvSlot-A", "C0ORDER1", tsA, "", "SLOT_ONE", true))
			started, resume := make(chan struct{}, 8), make(chan struct{})
			h.g.set(func(g *routeFakeGC) {
				g.running, g.token = true, "inc-2"
				g.onPost = func(_, ts string) {
					if ts == tsA {
						started <- struct{}{}
						<-resume
					}
				}
			})
			resumeOnce := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(resumeOnce)
			if tc.drainFirst {
				go h.m.tick(context.Background())
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("setup: the drain posted nothing")
				}
			}
			aliases := newTestHandleAliasRegistry(t)
			if !h.slotEvent(t, aliases, tc.second(t)) {
				t.Fatal("setup: no slot for the second line")
			}
			got, reached := h.reachesMeanwhile(t, aliases, botMentionEnvelope(t, "message", "EvSlot-C", "C0OTHER1", tsC, "", "SLOT_THREE", true), tsC)
			if !got || !reached {
				t.Errorf("while the first line's post is stuck, a line for another session: slot=%v, received=%v; want both", got, reached)
			}
			resumeOnce()
			routeWait(t, 2*slotWait, "both lines at s-a", func() bool {
				h.m.tick(context.Background())
				_, received, _ := h.g.snapshot()
				return slices.Contains(received, tsA) && slices.Contains(received, tsB)
			})
			_, received, _ := h.g.snapshot()
			if slices.Index(received, tsA) > slices.Index(received, tsB) || len(received) != 3 {
				t.Errorf("gc received %v, want each line once and the first before the second", routeSuffixes(received))
			}
		})
	}
}

// --- 5. rows that name no lanes ------------------------------------------------------

// Point 5. A row an adapter before the lane record admitted. A lane carried
// its line only if the line addressed the lane's session: tagged the bot,
// named its handle or its alias, or replied in a thread it posted in. Such a
// row is left owed to that lane; every other one gets the ledger's one copy.
func TestAckedRowWithNoLaneRecordIsLeftOnlyToALaneThatCouldCarryIt(t *testing.T) {
	const ts, thread = "1700000741.000741", "1700000740.000740"
	for _, tc := range []struct {
		name, channel, text, handle, thread string
		posters                             []string // the thread's sessions on record
		botID                               string   // SLACK_SWITCHBOARD_BOT_USER_ID
		wantCopies                          int
	}{
		{name: "mention_room_tags_nobody", channel: "C0MENTION1", text: "PRIORITY_TAGS_NOBODY", wantCopies: 1},
		{name: "mention_room_tags_the_bot", channel: "C0MENTION1", text: "<@" + testBotUserID + "> OLD_LINE", botID: testBotUserID},
		{name: "mention_room_tags_the_bot_id_unknown", channel: "C0MENTION1", text: "<@" + testBotUserID + "> OLD_LINE"},
		{name: "mention_room_tags_a_colleague", channel: "C0MENTION1", text: "<@U0COLLEAGUE> OLD_LINE", botID: testBotUserID, wantCopies: 1},
		{name: "mention_room_names_the_handle", channel: "C0MENTION1", text: "OLD_LINE", handle: "worker"},
		{name: "mention_room_names_another_handle", channel: "C0MENTION1", text: "OLD_LINE", handle: "someone", wantCopies: 1},
		{name: "mention_room_thread_of_the_target", channel: "C0MENTION1", text: "OLD_LINE", thread: thread, posters: []string{"s-a"}},
		{name: "mention_room_thread_of_another", channel: "C0MENTION1", text: "OLD_LINE", thread: thread, posters: []string{"s-z"}, wantCopies: 1},
		{name: "mention_room_thread_unknown", channel: "C0MENTION1", text: "OLD_LINE", thread: thread},
		{name: "alias", channel: "C0NOROUTE1", text: "OLD_LINE", handle: "helper"},
		{name: "handle_with_no_alias", channel: "C0NOROUTE1", text: "OLD_LINE", handle: "someone", wantCopies: 1},
		{name: "no_lane_in_the_room", channel: "C0NOROUTE1", text: "<@" + testBotUserID + "> OLD_LINE", wantCopies: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.noRoute["C0MENTION1"], g.noRoute["C0NOROUTE1"] = true, true },
				func(cfg *config) {
					cfg.companySelfBotUserID = tc.botID
					aliases := newTestHandleAliasRegistry(t)
					if err := aliases.Set("helper", "s-a"); err != nil {
						t.Fatal(err)
					}
					cfg.handleAliases = aliases
					for _, s := range tc.posters {
						cfg.ownThreads.record(tc.channel, thread, s)
					}
					line := routeLine(tc.channel, ts, tc.text)
					line.ExplicitTarget, line.ReplyToMessageID = tc.handle, tc.thread
					id := ackedDeliveryID(tc.channel, ts, tc.handle)
					line.Text = appendAckedDeliveryTag(line.Text, id)
					writeLedger(t, cfg.cityPath, map[string]any{"next_seq": 1, "entries": map[string]any{id: map[string]any{
						"delivery_id": id, "channel": tc.channel, "message_ts": ts, "thread_ts": tc.thread, "slack_seq": 1, "author_id": "U_ALICE",
						"priority_class": "priority_user", "target_session": "s-a", "state": "pending", "created_at": time.Now().UTC(),
						"replay_inbound": redactInboundMessage(line),
					}}})
				})
			for i := 0; i < 3; i++ {
				h.m.tick(ctx)
				time.Sleep(30 * time.Millisecond)
			}
			row := routeRow(t, h.m, ackedDeliveryID(tc.channel, ts, tc.handle))
			copies := len(ownPostsOf(h.g, ts))
			t.Logf("copies=%d route=%v attempts=%v", copies, row["route"], routeAttempts(row))
			if copies != tc.wantCopies {
				t.Errorf("the ledger sent %d copies, want %d", copies, tc.wantCopies)
			}
			if tc.wantCopies == 0 && row["state"] == "acked" {
				t.Error("the row left to a lane is acked, want it owed")
			}
		})
	}
}

// --- 6. a 202 -------------------------------------------------------------------------

// Point 6. gc answers an own-route post 202. None of its shapes is a
// delivery: the line is not the target's current conversation, the row is
// not handed over, and it is not posted again in a loop. A usable request id
// is kept, whatever the event cursor looks like, and gc's report on it
// settles the row; without one the row is left to gc's queue and its
// transcript proof.
func TestAckedAcceptanceAloneIsNoDelivery(t *testing.T) {
	const channel, ts = "C0NOROUTE1", "1700000721.000721"
	for _, tc := range []struct {
		name, body string
		cut        bool // the body ends before its announced length
		named      bool // the 202 names a request gc reports on
	}{
		{name: "good_id_and_cursor", body: `{"status":"accepted","request_id":"req-1","event_cursor":"1"}`, named: true},
		{name: "malformed_cursor", body: `{"status":"accepted","request_id":"req-1","event_cursor":"bad"}`, named: true},
		{name: "numeric_cursor", body: `{"status":"accepted","request_id":"req-1","event_cursor":7}`, named: true},
		{name: "no_cursor", body: `{"status":"accepted","request_id":"req-1"}`, named: true},
		{name: "no_status", body: `{"request_id":"req-1","event_cursor":"1"}`, named: true},
		{name: "no_request_id", body: `{"status":"accepted","event_cursor":"1"}`},
		{name: "unusable_request_id", body: `{"status":"accepted","request_id":"req 1","event_cursor":"1"}`},
		{name: "empty_receipt", body: `{"status":"accepted","delivery":{}}`},
		{name: "not_json", body: `accepted`},
		{name: "empty_body", body: ""},
		{name: "unreadable_body", body: `{"status":"accepted"`, cut: true},
	} {
		for _, path := range []string{"live", "drain"} {
			t.Run(tc.name+"_"+path, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				g, url := newRouteFakeGC(t)
				answer := func(w http.ResponseWriter) {
					if tc.cut {
						w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)+64))
					}
					w.WriteHeader(http.StatusAccepted)
					_, _ = io.WriteString(w, tc.body)
				}
				g.set(func(g *routeFakeGC) {
					g.noRoute[channel], g.holdReports = true, true
					g.ownAnswer = answer
				})
				// The stream reports on request 1 whatever cursor it is read
				// from.
				front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/events/stream") {
						q := r.URL.Query()
						q.Set("after_seq", "1")
						r.URL.RawQuery = q.Encode()
					}
					g.serve(w, r)
				}))
				t.Cleanup(front.Close)
				t.Cleanup(g.releaseReports)
				m := newRouteTestManager(t, front.URL, t.TempDir())
				_ = url
				deliveries := newMentionOnlyDeliveryLog()
				m.cfg.mentionOnlyDeliveries = deliveries
				var id string
				if path == "live" {
					id = proveOwnRoute(t, m, channel, ts, "", "ACCEPTED_ONLY")
				} else {
					id, _ = routeAdmit(t, m, channel, ts, "ACCEPTED_ONLY")
				}
				for i := 0; i < 4; i++ {
					m.tick(ctx)
					time.Sleep(30 * time.Millisecond)
				}
				row := routeRow(t, m, id)
				records := deliveries.forSession("s-a")
				posts := len(ownPostsOf(g, ts))
				t.Logf("posts=%d attempts=%v accepted=%v queued_at=%v log=%+v", posts, routeAttempts(row), row["accepted_request"], row["queued_at"], records)
				if len(records) != 1 || !records[0].Provisional {
					t.Errorf("the delivery log holds %+v on gc's acceptance alone, want the line, provisional", records)
				}
				if a := routeAttempts(row); len(a) != 0 {
					t.Errorf("the row is handed over on gc's acceptance alone: %v", a)
				}
				if posts != 1 {
					t.Errorf("the line was posted %d times, want once", posts)
				}
				if (row["accepted_request"] != nil) != tc.named {
					t.Errorf("accepted request %v, want one: %v", row["accepted_request"], tc.named)
				}
				if tc.named {
					g.releaseReports()
					routeWait(t, 3*time.Second, "the hand-off on gc's report", func() bool { return len(routeAttempts(routeRow(t, m, id))) == 1 })
				} else if _, err := m.AckExplicit(ctx, id, "s-a", "inc-1"); err != nil {
					t.Fatal(err)
				}
				if records := deliveries.forSession("s-a"); len(records) != 1 || records[0].Provisional {
					t.Errorf("after the line is proved the delivery log holds %+v, want the line, confirmed", records)
				}
			})
		}
	}
}

// --- 7. the retry time ------------------------------------------------------------------

// retryAt is when row id's failed hand-off may be tried again.
func retryAt(m *ackedDeliveryManager, id string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Entries[id].NextRetryAt
}

// stoppedClock stops m's clock and returns what moves it on.
func stoppedClock(m *ackedDeliveryManager) (advance func(time.Duration)) {
	now := new(atomic.Int64)
	now.Store(time.Now().UnixNano())
	m.now = func() time.Time { return time.Unix(0, now.Load()).UTC() }
	return func(d time.Duration) { now.Add(int64(d)) }
}

// Point 7. The hand-off of line A failed. A is not posted again before its
// retry time, whatever wakes the drain, and the later line B, which is due,
// waits behind it; then both go, in order.
func TestAckedFailedLineIsNotPostedBeforeItsRetryTime(t *testing.T) {
	ctx := context.Background()
	const a, b = "1700000771.000771", "1700000772.000772"
	for _, tc := range []struct {
		name string
		// fail makes A's hand-off fail once.
		fail func(t *testing.T, g *routeFakeGC, m *ackedDeliveryManager, idA string, taggedA externalInboundMessage)
		// wake is what runs the drain before A's time.
		wake func(t *testing.T, m *ackedDeliveryManager)
	}{
		{"live_503_wakes_the_drain", func(t *testing.T, _ *routeFakeGC, m *ackedDeliveryManager, idA string, taggedA externalInboundMessage) {
			inc, run, can, _, leave := m.PrepareLiveDispatch(ctx, "s-a", idA)
			if leave {
				t.Fatal("setup: the first line should go now")
			}
			routeLivePost(t, m, idA, taggedA, inc, can, run)
		}, func(t *testing.T, m *ackedDeliveryManager) {
			select {
			case <-m.drainNow:
			default:
			}
			m.tick(ctx)
		}},
		{"drain_503_then_a_poll", func(_ *testing.T, _ *routeFakeGC, m *ackedDeliveryManager, _ string, _ externalInboundMessage) {
			m.tick(ctx)
		},
			func(_ *testing.T, m *ackedDeliveryManager) { m.tick(ctx) }},
		{"drain_503_then_the_session_start_hook", func(_ *testing.T, _ *routeFakeGC, m *ackedDeliveryManager, _ string, _ externalInboundMessage) {
			m.tick(ctx)
		},
			func(t *testing.T, m *ackedDeliveryManager) {
				if _, err := m.HandleSessionStart(ctx, "s-a", "inc-1"); err != nil {
					t.Error(err)
				}
			}},
		{"accepted_then_reported_failed", func(t *testing.T, g *routeFakeGC, m *ackedDeliveryManager, idA string, _ externalInboundMessage) {
			g.set(func(g *routeFakeGC) {
				delete(g.refuse, a)
				g.noRoute["C0ORDER1"], g.async, g.failReq = true, true, 1
			})
			m.tick(ctx)
			routeWait(t, 3*time.Second, "gc's failed report", func() bool { return !retryAt(m, idA).IsZero() })
			g.set(func(g *routeFakeGC) { g.async = false })
		}, func(_ *testing.T, m *ackedDeliveryManager) { m.tick(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, url := newRouteFakeGC(t)
			g.set(func(g *routeFakeGC) { g.refuse[a] = http.StatusServiceUnavailable })
			m := newRouteTestManager(t, url, t.TempDir())
			m.pollInterval = 5 * time.Second // the real retry backoff
			clock := stoppedClock(m)
			idA, taggedA := routeAdmit(t, m, "C0ORDER1", a, "RETRY_ONE")
			routeAdmit(t, m, "C0ORDER1", b, "RETRY_TWO")
			tc.fail(t, g, m, idA, taggedA)
			due := retryAt(m, idA)
			if due.IsZero() {
				t.Fatal("setup: the first line should wait for its retry")
			}
			posted := func() (n int) {
				posts, _, _ := g.snapshot()
				for _, p := range posts {
					if p.ts == a {
						n++
					}
				}
				return n
			}
			before := posted()
			g.set(func(g *routeFakeGC) { delete(g.refuse, a) })
			tc.wake(t, m)
			after := posted()
			_, received, _ := g.snapshot()
			t.Logf("posts of the first line %d, after the wake %d, %v before its retry time; received %v", before, after, due.Sub(m.now()), routeSuffixes(received))
			if after != before || len(received) != 0 {
				t.Errorf("before the first line's retry time: %d more posts of it, the target received %v; want nothing", after-before, routeSuffixes(received))
			}
			clock(due.Sub(m.now()))
			m.tick(ctx)
			if _, received, _ := g.snapshot(); strings.Join(routeSuffixes(received), ",") != "000771,000772" {
				t.Errorf("after the retry time the target received %v, want 000771,000772", routeSuffixes(received))
			}
		})
	}
}

// Point 7, a replaced target: the retry time is that of the process whose
// hand-off failed. The target's next process gets the line, and the later one,
// at its start.
func TestAckedFailedLineGoesToTheNextProcessAtItsStart(t *testing.T) {
	ctx := context.Background()
	const a, b = "1700000774.000774", "1700000775.000775"
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.refuse[a] = http.StatusServiceUnavailable })
	m := newRouteTestManager(t, url, t.TempDir())
	m.pollInterval = 5 * time.Second
	stoppedClock(m)
	idA, _ := routeAdmit(t, m, "C0ORDER1", a, "FAILED_BEFORE_THE_REPLACEMENT")
	routeAdmit(t, m, "C0ORDER1", b, "AFTER_IT")
	m.tick(ctx)
	if !m.now().Before(retryAt(m, idA)) {
		t.Fatal("setup: the first line should wait for its retry")
	}
	g.set(func(g *routeFakeGC) { delete(g.refuse, a); g.token = "inc-2" })
	n, err := m.HandleSessionStart(ctx, "s-a", "inc-2")
	_, received, _ := g.snapshot()
	if want := []string{a, b}; n != 2 || err != nil || !slices.Equal(received, want) {
		t.Errorf("the session start handed over %d lines (err %v), the target received %v, want %v", n, err, routeSuffixes(received), routeSuffixes(want))
	}
}

// Point 7, the other side: a line that arrived while the target was stopped
// has not failed and has no retry time. It goes the moment the target starts.
func TestAckedLineOwedToAStoppedTargetGoesAtItsStart(t *testing.T) {
	ctx := context.Background()
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.running = false })
	m := newRouteTestManager(t, url, t.TempDir())
	m.pollInterval = 5 * time.Second
	const ts = "1700000773.000773"
	id, _ := routeAdmit(t, m, "C0ORDER1", ts, "OWED_WHILE_STOPPED")
	inc, running, canonical, probeOK, _ := m.PrepareLiveDispatch(ctx, "s-a", id)
	if !probeOK || running {
		t.Fatalf("setup: the target should be stopped (inc=%q running=%v)", inc, running)
	}
	m.RecordDispatchResult(id, canonical, "", false, deliveryReceipt{}, nil)
	g.set(func(g *routeFakeGC) { g.running, g.token = true, "inc-2" })
	n, err := m.HandleSessionStart(ctx, "s-a", "inc-2")
	if n != 1 || err != nil {
		t.Errorf("the session start handed over %d lines (err %v), want the one owed", n, errors.Join(err))
	}
}

// --- what the lanes' turn brings with it -----------------------------------------------------

// shorten sets a package duration for one test.
func shorten[T any](t *testing.T, v *T, to T) {
	t.Helper()
	prev := *v
	*v = to
	t.Cleanup(func() { *v = prev })
}

// laneBehind is A, a line of s-a gc has not reported on, and B, a guaranteed
// line whose mention-only copy comes behind A.
func laneBehind(t *testing.T, tsA, tsB string) *ledgerEventHarness {
	t.Helper()
	h := newLedgerEventHarness(t, func(g *routeFakeGC) {
		g.noRoute["C0MENTION1"], g.noRoute["C0NOROUTE1"] = true, true
		g.async, g.holdReports = true, true
	}, nil)
	h.event(t, botMentionEnvelope(t, "message", "EvWaits-A", "C0NOROUTE1", tsA, "", "WAITS_ONE", true))
	h.g.set(func(g *routeFakeGC) { g.async = false })
	h.event(t, botMentionEnvelope(t, "message", "EvWaits-B", "C0MENTION1", tsB, "", "<@"+testBotUserID+"> WAITS_TWO", true))
	return h
}

// waitingLane is laneBehind once B's copy is seen to wait.
func waitingLane(t *testing.T, tsA, tsB string) *ledgerEventHarness {
	t.Helper()
	h := laneBehind(t, tsA, tsB)
	time.Sleep(200 * time.Millisecond)
	if ownPosted(h.g, tsB) {
		t.Fatal("setup: the lane's copy did not wait for its turn")
	}
	return h
}

// The wait for a turn ends: at its bound, and when the adapter stops, the
// lane posts its copy ahead of the earlier line and says so in the log.
func TestAckedLaneTurnEndsAtItsBoundAndWhenTheAdapterStops(t *testing.T) {
	const tsA, tsB = "1700000811.000811", "1700000812.000812"
	for _, tc := range []struct {
		name string
		end  func(h *ledgerEventHarness)
		says string
	}{
		{"bound", nil, "still not handed over after 700ms — the lane's copy goes now, ahead of it"},
		{"adapter_stops", func(h *ledgerEventHarness) { h.cfg.draining.Store(true) }, "the adapter is stopping while an earlier line is not handed over — the lane's copy goes now, ahead of it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs, restore := captureLog(t)
			t.Cleanup(restore)
			if tc.end == nil {
				shorten(t, &ackedLaneTurnBound, 700*time.Millisecond)
				h := laneBehind(t, tsA, tsB)
				routeWait(t, 10*time.Second, "the lane's copy", func() bool { return ownPosted(h.g, tsB) })
			} else {
				h := waitingLane(t, tsA, tsB)
				tc.end(h)
				routeWait(t, 10*time.Second, "the lane's copy", func() bool { return ownPosted(h.g, tsB) })
			}
			dispatchInflightWG.Wait()
			if out := logs(); !strings.Contains(out, tc.says) {
				t.Errorf("the log does not say why the copy went ahead (%q):\n%s", tc.says, out)
			}
		})
	}
}

// The adapter dies while a lane's copy waits for its turn. No lane carries
// the line any more: after the restart the ledger hands it to its target
// itself, once and in its place, also when gc binds other sessions to the
// room, whose own copy (made before the restart or after it) never was the
// target's.
func TestAckedLineOfALaneThatDiedWaitingIsHandedOver(t *testing.T) {
	const tsA, tsB = "1700000821.000821", "1700000822.000822"
	for _, tc := range []struct {
		name               string
		others, roomPosted bool // the room has other sessions; they have their copy
	}{
		{"room_unbound", false, false},
		{"other_sessions_without_their_copy", true, false},
		{"other_sessions_with_their_copy", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := waitingLane(t, tsA, tsB)
			id := ackedDeliveryID("C0MENTION1", tsB, "")
			routeWait(t, 3*time.Second, "the waiting line's row", func() bool {
				h.m.mu.Lock()
				defer h.m.mu.Unlock()
				return h.m.state.Entries[id] != nil
			})
			if tc.roomPosted {
				h.m.recordDispatchResult(id, "s-a", "inc-1", true, deliveredReceipt("room-others", "s-x", 10), nil)
			}
			// The ledger as the killed adapter left it, opened by the next
			// one. The killed adapter's own lane never posts.
			ledger, err := os.ReadFile(h.m.ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			cityDir := t.TempDir()
			dir := companyStateDirDefault(cityDir, ackedDeliveryEventsDirName)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ackedDeliveryLedgerFileName), ledger, 0o600); err != nil {
				t.Fatal(err)
			}
			h.g.releaseReports()
			next, url := newRouteFakeGC(t)
			next.set(func(g *routeFakeGC) { g.noRoute["C0MENTION1"], g.noRoute["C0NOROUTE1"] = !tc.others, true })
			m := newRouteTestManager(t, url, cityDir)
			m.cfg.mentionOnly = h.cfg.mentionOnly
			runLedger(t, m)
			routeWait(t, 5*time.Second, "the line at its target", func() bool { return ownPosted(next, tsB) })
			time.Sleep(150 * time.Millisecond) // several polls
			posts, _, _ := next.snapshot()
			room, own := 0, 0
			for _, p := range posts {
				if p.ts == tsB && p.route == "own" {
					own++
				} else if p.ts == tsB {
					room++
				}
			}
			wantRoom := 1
			if tc.roomPosted {
				wantRoom = 0
			}
			if own != 1 || room != wantRoom {
				t.Errorf("after the restart: %d copies to the target and %d posts to the room (%v), want 1 and %d", own, room, posts, wantRoom)
			}
			if a := routeAttempts(routeRow(t, m, id)); len(a) != 1 {
				t.Errorf("the row's hand-offs are %v, want the one to its target", a)
			}
		})
	}
}

// A mention-only copy fails and the lane waits to retry it. It keeps its
// place: a later line of the same session goes after the retry.
func TestAckedLaterLineWaitsForALanesRetry(t *testing.T) {
	shorten(t, &companyMentionOnlyRetryBackoff, []time.Duration{4 * time.Second, time.Second})
	h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.noRoute["C0MENTION1"] = true }, nil)
	runLedger(t, h.m)
	const tsA, tsB = "1700000831.000831", "1700000832.000832"
	h.g.set(func(g *routeFakeGC) {
		g.ownAnswer = func(w http.ResponseWriter) { http.Error(w, "not now", http.StatusServiceUnavailable) }
	})
	h.event(t, botMentionEnvelope(t, "message", "EvLaneRetry-A", "C0MENTION1", tsA, "", "<@"+testBotUserID+"> LANE_RETRY_ONE", true))
	if len(ownPostsOf(h.g, tsA)) != 1 {
		t.Fatal("setup: the lane should have posted once and failed")
	}
	h.g.set(func(g *routeFakeGC) { g.ownAnswer = nil })
	h.event(t, botMentionEnvelope(t, "message", "EvLaneRetry-B", "C0ORDER1", tsB, "", "LANE_RETRY_TWO", true))
	routeWait(t, 2*slotWait, "both lines at the target", func() bool { _, received, _ := h.g.snapshot(); return len(received) >= 2 })
	dispatchInflightWG.Wait()
	_, received, _ := h.g.snapshot()
	if want := []string{tsA, tsB}; !slices.Equal(received, want) {
		t.Errorf("the target received %v, want %v once each and in order", routeSuffixes(received), routeSuffixes(want))
	}
}

// The room's binding names the target by its session name, and the lane's
// claim on a reply in a thread names it by its canonical id. The ledger's
// copy and the lane's are still one copy, whichever comes first.
func TestAckedClaimsMeetAcrossTheTargetsNames(t *testing.T) {
	const ts, thread = "1700000841.000841", "1700000840.000840"
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.noRoute["C0MENTION2"] = true })
	m := newRouteTestManager(t, url, t.TempDir())
	reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mention_only.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Set("C0MENTION2", mentionOnlyBinding{SessionID: "worker-s"}); err != nil {
		t.Fatal(err)
	}
	m.cfg.mentionOnly = reg
	m.cfg.channelClaims = newEventDedupCache(eventDedupTTL)
	m.tick(context.Background()) // the ledger learns the target's names
	lane := mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: "worker-s"}, claimSessionID: "s-a"}
	if proceed, _ := m.cfg.channelClaims.begin(lane.claimKey("C0MENTION2", ts)); !proceed {
		t.Fatal("setup: the lane's claim is taken")
	}
	line := routeLine("C0MENTION2", ts, "ONE_COPY_ACROSS_NAMES")
	line.ReplyToMessageID = thread
	if _, _, _, err := m.Admit(line, nil, "U0EXAMPLE1", "priority_user", "", ""); err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	if n := len(ownPostsOf(g, ts)); n != 0 {
		t.Errorf("the ledger sent %d copies while the lane holds the target's, want 0", n)
	}
}

// The target's transcript proves a mention-only copy before gc reports the
// post failed. The session has the line: the lane posts no second copy, and
// the line stays the session's current conversation.
func TestAckedProofOutlivesALanesFailedReport(t *testing.T) {
	holdMentionOnly(t, 50*time.Millisecond)
	shorten(t, &companyMentionOnlyRetryBackoff, []time.Duration{50 * time.Millisecond})
	h := newLedgerEventHarness(t, func(g *routeFakeGC) {
		g.noRoute["C0MENTION1"] = true
		g.async, g.holdReports = true, true
	}, nil)
	const ts = "1700000851.000851"
	h.event(t, botMentionEnvelope(t, "message", "EvLaneProof", "C0MENTION1", ts, "", "<@"+testBotUserID+"> LANE_PROOF", true))
	id := ackedDeliveryID("C0MENTION1", ts, "")
	if _, err := h.m.AckExplicit(context.Background(), id, "s-a", "inc-1"); err != nil {
		t.Fatal(err)
	}
	h.g.set(func(g *routeFakeGC) { g.reqFailed[1] = true })
	h.g.releaseReports()
	dispatchInflightWG.Wait()
	records := h.cfg.mentionOnlyDeliveries.forSession("s-a")
	if n := len(ownPostsOf(h.g, ts)); n != 1 || len(records) != 1 || records[0].Provisional {
		t.Errorf("copies=%d log=%+v, want the one copy and its confirmed record", n, records)
	}
}

// At start the ledger's rows fill the delivery log: each own-route copy that
// stands, at the place of its post, newest first; none that failed.
func TestAckedDeliveryLogIsFilledFromTheLedger(t *testing.T) {
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.noRoute["C0NOROUTE1"] = true })
	cityDir := t.TempDir()
	m := newRouteTestManager(t, url, cityDir)
	m.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
	clock := stoppedClock(m)
	proved := proveOwnRoute(t, m, "C0NOROUTE1", "1700000861.000861", "", "FILL_PROVED")
	clock(time.Second)
	g.set(func(g *routeFakeGC) { g.async, g.failReq, g.failCode = true, 1, "timeout" })
	queued := proveOwnRoute(t, m, "C0NOROUTE1", "1700000862.000862", "", "FILL_QUEUED")
	routeWait(t, 3*time.Second, "gc keeping the second line queued", func() bool { return routeRow(t, m, queued)["accepted_request"] == nil })
	clock(time.Second)
	g.set(func(g *routeFakeGC) {
		g.ownAnswer = func(w http.ResponseWriter) { http.Error(w, "not now", http.StatusServiceUnavailable) }
	})
	proveOwnRoute(t, m, "C0NOROUTE1", "1700000863.000863", "", "FILL_FAILED")
	before := m.cfg.mentionOnlyDeliveries.forSession("worker")
	next := newRouteTestManager(t, url, cityDir)
	next.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
	next.fillDeliveryLog()
	after := next.cfg.mentionOnlyDeliveries.forSession("worker")
	t.Logf("proved=%s queued=%s\nbefore %+v\nafter  %+v", proved, queued, before, after)
	if len(after) != 2 || after[0].TS != "1700000862.000862" || !after[0].Provisional || after[1].TS != "1700000861.000861" || after[1].Provisional {
		t.Errorf("the log filled from the ledger is %+v, want the queued line, provisional, then the proved one", after)
	}
	if !slices.EqualFunc(before, after, func(a, b mentionOnlyDelivery) bool {
		return a.TS == b.TS && a.Provisional == b.Provisional && a.ReceivedAt.Equal(b.ReceivedAt)
	}) {
		t.Error("the filled log differs from the one before the restart")
	}
}
