package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// gp-dqk1w, the first review round of the change. Each test below is a
// sequence the review gave, run with SLACK_ACKED_DELIVERY on:
//
//  1. an own-route copy names its conversation as the target's current one;
//  2. an own-route copy gc accepted for later is proved by its rendered
//     reminder in the target's transcript;
//  3. a line and its same-ts twin give the target one copy, whichever lane
//     carries it, also for rows an earlier adapter admitted and after a
//     rename of the target;
//  5. a lane's copy of a guaranteed line does not overtake earlier lines;
//  6. a line gc refuses for good does not hold back later lines;
//  7. a line held in order holds no dispatch slot;
//  8. a line left to the drain settles its busy marks.

// ledgerEventHarness is processSlackEvent in this process over routeFakeGC:
// the ledger for target s-a with U_ALICE (botMentionEnvelope's author) a
// priority user, the mention-only room C0MENTION1 bound to s-a, busy
// reactions on, and Slack a recording stub.
type ledgerEventHarness struct {
	cfg       config
	m         *ackedDeliveryManager
	g         *routeFakeGC
	reactions *reactionRecorder
}

func newLedgerEventHarness(t *testing.T, setup func(g *routeFakeGC), adjust func(cfg *config)) *ledgerEventHarness {
	t.Helper()
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	g, url := newRouteFakeGC(t)
	if setup != nil {
		g.set(setup)
	}
	cfg := mentionOnlyTestConfig(t, url)
	if err := cfg.mentionOnly.Set("C0MENTION1", mentionOnlyBinding{SessionID: "s-a", SessionName: "worker-s", Handle: "worker"}); err != nil {
		t.Fatal(err)
	}
	cityDir := t.TempDir()
	policy := filepath.Join(cityDir, "guaranteed-delivery.json")
	if err := os.WriteFile(policy, []byte(`{"priority_users":["U_ALICE"],"override_mention_only":true,"target_session":"s-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.cityPath = cityDir
	cfg.guaranteedDeliveryPath = policy
	cfg.deliveryReceiptGate = true
	cfg.ackedDeliveryPollInterval = 20 * time.Millisecond
	cfg.ackedDeliveryDrainGate = 2 * time.Second
	draining := new(atomic.Bool)
	cfg.draining = draining
	if adjust != nil {
		adjust(&cfg)
	}
	m, err := newAckedDeliveryManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ackedDelivery = m
	m.cfg = cfg
	t.Cleanup(func() {
		draining.Store(true)
		time.Sleep(100 * time.Millisecond)
	})
	return &ledgerEventHarness{cfg: cfg, m: m, g: g, reactions: reactions}
}

func (h *ledgerEventHarness) event(t *testing.T, env slackEventEnvelope) {
	t.Helper()
	processSlackEvent(h.cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
}

// ownPostsOf is gc's own-route posts of Slack ts.
func ownPostsOf(g *routeFakeGC, ts string) []routeFakePost {
	posts, _, _ := g.snapshot()
	var out []routeFakePost
	for _, p := range posts {
		if p.route == "own" && p.ts == ts {
			out = append(out, p)
		}
	}
	return out
}

// Finding 1: after the ledger hands a line to its target by the target's own
// route, that line's conversation is the target's current one. The pack
// scripts (reply-current, upload --thread-current, an implicit reaction) read
// gc's extmsg.inbound events and the adapter's delivery log; an own-route
// copy made neither, so they acted in the target's earlier conversation.
func TestAckedOwnRouteCopyIsTheTargetsCurrentConversation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		async, fail bool
	}{
		{"delivered", false, false},
		{"accepted_then_delivered", true, false},
		{"accepted_then_failed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, url := newRouteFakeGC(t)
			g.set(func(g *routeFakeGC) {
				g.noRoute["C0NOROUTE1"] = true
				g.async, g.holdReports = tc.async, tc.async
				if tc.fail {
					g.failReq = 1
				}
			})
			m := newRouteTestManager(t, url, t.TempDir())
			deliveries := newMentionOnlyDeliveryLog()
			m.cfg.mentionOnlyDeliveries = deliveries
			const ts, thread = "1700000702.000702", "1700000701.000701"
			line := routeLine("C0NOROUTE1", ts, "CURRENT_CONVERSATION")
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
			confirmed := func(name string) *mentionOnlyDelivery {
				for _, d := range deliveries.forSession(name) {
					if !d.Provisional {
						return &d
					}
				}
				return nil
			}
			if tc.async {
				if d := confirmed("s-a"); d != nil && d.TS == ts {
					t.Errorf("the line is the target's current conversation before gc reports on the post: %+v", *d)
				}
				g.releaseReports()
				routeWait(t, 3*time.Second, "gc's report concluded", func() bool { return routeRow(t, m, id)["accepted_request"] == nil })
			}
			for _, name := range []string{"s-a", "worker", "worker-s"} {
				d := confirmed(name)
				t.Logf("name %s: newest confirmed record %+v (all %+v)", name, d, deliveries.forSession(name))
				if tc.fail {
					if d != nil && d.TS == ts {
						t.Errorf("name %s: a copy gc reported failed is the target's current conversation", name)
					}
					continue
				}
				if d == nil || d.ChannelID != "C0NOROUTE1" || d.TS != ts || d.ThreadTS != thread {
					t.Errorf("name %s: the target's current conversation is %+v, want C0NOROUTE1 ts %s in thread %s", name, d, ts, thread)
				}
			}
		})
	}
}

// Finding 2: a copy by the target's own route that gc accepted for later and
// then reported delivered, rendered in the target's transcript as posted, is
// acknowledged from the transcript; the target's next process gets no
// second copy.
func TestAckedOwnRouteCopyIsProvedByItsRenderedReminder(t *testing.T) {
	ctx := context.Background()
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.noRoute["C0NOROUTE1"] = true; g.async = true; g.renderOwn = true })
	m := newRouteTestManager(t, url, t.TempDir())
	const ts = "1700000721.000721"
	id, _ := routeAdmit(t, m, "C0NOROUTE1", ts, "RENDERED_OWN_ROUTE")
	inc, running, canonical, _, leave := m.PrepareLiveDispatch(ctx, "s-a", id)
	if leave || !m.AcquireDispatchClaim(id) {
		t.Fatalf("setup: the line should go now (leave=%v)", leave)
	}
	m.RecordDispatchResult(id, canonical, inc, running, deliveryReceipt{present: true, id: "room-live", status: "no_route"}, nil)
	m.ReleaseDispatchClaim(id)
	routeWait(t, 3*time.Second, "gc's report", func() bool { return len(routeAttempts(routeRow(t, m, id))) == 1 })
	m.tick(ctx) // the ledger reads the transcript, no explicit ack
	g.set(func(g *routeFakeGC) { g.token = "inc-2" })
	m.tick(ctx) // the target's next process
	row := routeRow(t, m, id)
	own := ownPostsOf(g, ts)
	t.Logf("own-route posts=%v row state=%v ack_kind=%v attempts=%v", own, row["state"], row["ack_kind"], routeAttempts(row))
	if len(own) != 1 {
		t.Errorf("the target got %d own-route copies, want 1: the rendered reminder is the first copy's proof", len(own))
	}
	if row["state"] != "acked" || row["ack_kind"] != "rendered_transcript" {
		t.Errorf("row state=%v ack_kind=%v, want acked from the rendered transcript", row["state"], row["ack_kind"])
	}
}

// Finding 3: a Slack message and its same-ts app_mention twin. The first
// envelope carries no bot authorization, so no lane is chosen and the ledger
// sends its own-route copy; the twin then runs the mention-only lane for the
// same target. The target gets one copy.
func TestAckedLineAndItsTwinGiveTheTargetOneCopy(t *testing.T) {
	h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.noRoute["C0MENTION1"] = true }, nil)
	const ts = "1700000731.000731"
	text := "<@" + testBotUserID + "> TWIN_ONE_COPY"
	h.event(t, botMentionEnvelope(t, "message", "EvTwin-1", "C0MENTION1", ts, "", text, false))
	h.event(t, botMentionEnvelope(t, "app_mention", "EvTwin-2", "C0MENTION1", ts, "", text, true))
	time.Sleep(500 * time.Millisecond) // the lane's own goroutine
	own := ownPostsOf(h.g, ts)
	t.Logf("copies to the target by its own route: %v", own)
	if len(own) != 1 {
		t.Errorf("the target received %d copies of one Slack message, want 1", len(own))
	}
}

// writeLedger writes the ledger an earlier adapter left in cityDir.
func writeLedger(t *testing.T, cityDir string, ledger map[string]any) {
	t.Helper()
	raw, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	dir := companyStateDirDefault(cityDir, ackedDeliveryEventsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ackedDeliveryLedgerFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Finding 3, the rows an adapter before this change admitted: they name no
// lane. A line such an adapter handed to its target by the alias leg or the
// mention-only lane, in a room gc binds no session to, gets no second copy
// from the ledger after the upgrade.
func TestAckedRowFromBeforeTheLaneRecordGetsNoSecondCopy(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, channel, target, text string }{
		{"alias_leg", "C0NOROUTE1", "helper", "ADMITTED_BEFORE_THE_LANE_RECORD"},
		{"mention_only_lane", "C0MENTION1", "", "<@" + testBotUserID + "> ADMITTED_BEFORE_THE_LANE_RECORD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cityDir := t.TempDir()
			g, url := newRouteFakeGC(t)
			g.set(func(g *routeFakeGC) { g.noRoute[tc.channel] = true })
			ts := "1700000741.000741"
			line := routeLine(tc.channel, ts, tc.text)
			line.ExplicitTarget = tc.target
			id := ackedDeliveryID(tc.channel, ts, tc.target)
			line.Text = appendAckedDeliveryTag(line.Text, id)
			writeLedger(t, cityDir, map[string]any{
				"next_seq": 1,
				"entries": map[string]any{id: map[string]any{
					"delivery_id": id, "channel": tc.channel, "message_ts": ts, "slack_seq": 1, "author_id": "U0EXAMPLE1",
					"priority_class": "priority_user", "target_session": "s-a", "state": "pending", "created_at": time.Now().UTC(),
					"replay_inbound": redactInboundMessage(line),
				}},
			})
			m := newRouteTestManager(t, url, cityDir)
			aliases := newTestHandleAliasRegistry(t)
			if err := aliases.Set("helper", "s-a"); err != nil {
				t.Fatal(err)
			}
			m.cfg.handleAliases = aliases
			mo, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mention_only.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := mo.Set("C0MENTION1", mentionOnlyBinding{SessionID: "s-a", SessionName: "worker-s", Handle: "worker"}); err != nil {
				t.Fatal(err)
			}
			m.cfg.mentionOnly = mo
			m.tick(ctx)
			m.tick(ctx)
			row := routeRow(t, m, id)
			own := ownPostsOf(g, ts)
			t.Logf("own-route copies=%v row route=%v attempts=%v", own, row["route"], routeAttempts(row))
			if len(own) != 0 {
				t.Errorf("the ledger sent %d own-route copies of a line a lane carried to the target, want 0", len(own))
			}
		})
	}
}

// Finding 3, a rename: the lane's name for the target, saved at admission, is
// one gc no longer reports for it. The row still counts as the lane's.
func TestAckedLaneNameSavedBeforeARenameStillMatchesTheTarget(t *testing.T) {
	ctx := context.Background()
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.running = false; g.noRoute["C0NOROUTE1"] = true })
	m := newRouteTestManager(t, url, t.TempDir())
	m.tick(ctx) // the ledger knows the target as s-a, worker, worker-s
	const ts = "1700000751.000751"
	id, _, _, err := m.Admit(routeLine("C0NOROUTE1", ts, "LANE_BEFORE_A_RENAME"), nil, "U0EXAMPLE1", "priority_user", "", "", "worker")
	if err != nil {
		t.Fatal(err)
	}
	g.set(func(g *routeFakeGC) { g.alias = "worker-2"; g.running = true; g.token = "inc-2" })
	m.tick(ctx)
	m.tick(ctx)
	row := routeRow(t, m, id)
	own := ownPostsOf(g, ts)
	t.Logf("own-route copies=%v row route=%v lanes=%v", own, row["route"], row["lane_sessions"])
	if len(own) != 0 {
		t.Errorf("after the target's rename the ledger sent %d own-route copies of a lane's line, want 0", len(own))
	}
}

// Finding 5: a line owed while the target was stopped; the target starts, and
// before any poll a guaranteed bot mention arrives through a mention-only
// room. The lane's copy of the later line does not reach the target before
// the earlier line.
func TestAckedLaneCopyGoesAfterEarlierLines(t *testing.T) {
	h := newLedgerEventHarness(t, func(g *routeFakeGC) { g.running = false; g.noRoute["C0MENTION1"] = true }, nil)
	const tsA, tsB = "1700000761.000761", "1700000762.000762"
	h.event(t, botMentionEnvelope(t, "message", "EvLaneOrd-A", "C0ORDER1", tsA, "", "LANE_ORDER_ONE", true))
	h.g.set(func(g *routeFakeGC) { g.running = true; g.token = "inc-2" })
	h.event(t, botMentionEnvelope(t, "message", "EvLaneOrd-B", "C0MENTION1", tsB, "", "<@"+testBotUserID+"> LANE_ORDER_TWO", true))
	routeWait(t, 5*time.Second, "both lines at the target", func() bool { _, received, _ := h.g.snapshot(); return len(received) >= 2 })
	time.Sleep(200 * time.Millisecond)
	_, received, _ := h.g.snapshot()
	t.Logf("the target received %v", routeSuffixes(received))
	if got := strings.Join(routeSuffixes(received), ","); got != "000761,000762" {
		t.Errorf("the target received %q, want 000761,000762 once each and in order", got)
	}
}

// Finding 6: gc refuses one line's payload for good (413). A later line to
// the same target is not held behind it, by the drain or on the live path.
func TestAckedRefusedLineDoesNotHoldBackLaterLines(t *testing.T) {
	ctx := context.Background()
	const tsA, tsB = "1700000771.000771", "1700000772.000772"
	t.Run("drain", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.running = false; g.refuse[tsA] = 413 })
		m := newRouteTestManager(t, url, t.TempDir())
		idA, _ := routeAdmit(t, m, "C0ORDER1", tsA, "REFUSED_FOR_GOOD")
		idB, _ := routeAdmit(t, m, "C0ORDER1", tsB, "AFTER_THE_REFUSED")
		m.tick(ctx)
		g.set(func(g *routeFakeGC) { g.running = true; g.token = "inc-2" })
		for i := 0; i < 3; i++ {
			m.tick(ctx)
			time.Sleep(30 * time.Millisecond)
		}
		_, received, _ := g.snapshot()
		t.Logf("received=%v A=%v B=%v", routeSuffixes(received), routeRow(t, m, idA)["state"], routeAttempts(routeRow(t, m, idB)))
		if got := strings.Join(routeSuffixes(received), ","); got != "000772" {
			t.Errorf("the target received %q, want the later line 000772 once", got)
		}
		if routeRow(t, m, idA)["state"] == "acked" {
			t.Errorf("the refused line is acked; it stays owed for the overdue alarm")
		}
	})
	t.Run("live", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.refuse[tsA] = 413 })
		m := newRouteTestManager(t, url, t.TempDir())
		idA, taggedA := routeAdmit(t, m, "C0ORDER1", tsA, "REFUSED_FOR_GOOD")
		inc, run, can, _, leave := m.PrepareLiveDispatch(ctx, "s-a", idA)
		if leave {
			t.Fatal("setup: the first line should go now")
		}
		routeLivePost(t, m, idA, taggedA, inc, can, run)
		idB, taggedB := routeAdmit(t, m, "C0ORDER1", tsB, "AFTER_THE_REFUSED")
		start := time.Now()
		inc, run, can, _, leave = m.PrepareLiveDispatch(ctx, "s-a", idB)
		if !leave {
			routeLivePost(t, m, idB, taggedB, inc, can, run)
		}
		_, received, _ := g.snapshot()
		t.Logf("leaveB=%v after %v received=%v", leave, time.Since(start).Round(time.Millisecond), routeSuffixes(received))
		if got := strings.Join(routeSuffixes(received), ","); got != "000772" {
			t.Errorf("the target received %q live, want the later line 000772", got)
		}
	})
}

// Finding 7: with one dispatch slot, a line whose target is waiting on gc's
// report for an earlier line must not hold the slot: another message
// arriving meanwhile is admitted, not dropped before its ledger row.
func TestAckedLineHeldInOrderHoldsNoDispatchSlot(t *testing.T) {
	h := newLedgerEventHarness(t, func(g *routeFakeGC) {
		g.noRoute["C0NOROUTE1"] = true
		g.async, g.holdReports = true, true
	}, func(cfg *config) {
		cfg.dispatchSem = make(chan struct{}, 1)
		cfg.ackedDeliveryDrainGate = slotGate
	})
	send := func(env slackEventEnvelope) bool {
		release, _, ok := h.cfg.acquireDispatchSlot()
		if !ok {
			return false
		}
		go processSlackEvent(h.cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, release)
		return true
	}
	const tsA, tsB, tsC = "1700000781.000781", "1700000782.000782", "1700000783.000783"
	if !send(botMentionEnvelope(t, "message", "EvSlot-A", "C0NOROUTE1", tsA, "", "SLOT_ONE", true)) {
		t.Fatal("setup: no slot for the first line")
	}
	routeWait(t, 3*time.Second, "gc's 202 for the first line", func() bool { return len(ownPostsOf(h.g, tsA)) == 1 })
	routeWait(t, 3*time.Second, "the first line's slot back", func() bool { return len(h.cfg.dispatchSem) == 0 })
	if !send(botMentionEnvelope(t, "message", "EvSlot-B", "C0NOROUTE1", tsB, "", "SLOT_TWO", true)) {
		t.Fatal("setup: no slot for the second line")
	}
	admittedC := false
	for start := time.Now(); !admittedC && time.Since(start) < slotWait; time.Sleep(20 * time.Millisecond) {
		admittedC = send(botMentionEnvelope(t, "message", "EvSlot-C", "C0ORDER1", tsC, "", "SLOT_THREE", true))
	}
	t.Logf("third message got a dispatch slot: %v", admittedC)
	if !admittedC {
		t.Errorf("a message arriving while the second line waits in order found no dispatch slot: Slack got 200 and the message was dropped before admission")
	}
}

// Finding 8: a bot-mentioned thread root's busy reaction is up while gc has
// not reported on its copy. A second bot mention in the thread takes the busy
// mark and is left to the drain. When the thread is answered, the root's
// reaction comes off.
func TestAckedLineLeftToTheDrainSettlesItsBusyMarks(t *testing.T) {
	h := newLedgerEventHarness(t, func(g *routeFakeGC) {
		g.noRoute["C0NOROUTE1"] = true
		g.async, g.holdReports = true, true
	}, nil)
	const root, second = "1700000791.000791", "1700000792.000792"
	h.event(t, botMentionEnvelope(t, "message", "EvBusy-1", "C0NOROUTE1", root, "", "<@"+testBotUserID+"> BUSY_ROOT", true))
	if got := h.reactions.await(t, 2*time.Second); got.op != "add" || got.timestamp != root {
		t.Fatalf("setup: first reaction %+v, want the root's busy add", got)
	}
	h.event(t, botMentionEnvelope(t, "message", "EvBusy-2", "C0NOROUTE1", second, root, "<@"+testBotUserID+"> BUSY_SECOND", true))
	// The thread is answered.
	clearBusyReactionBefore(h.cfg, "C0NOROUTE1", root, "1700000799.000799")
	removed := false
	var calls []recordedReaction
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !removed; time.Sleep(50 * time.Millisecond) {
		h.reactions.mu.Lock()
		calls = slices.Clone(h.reactions.calls)
		h.reactions.mu.Unlock()
		for _, c := range calls {
			if c.op == "remove" && c.timestamp == root {
				removed = true
			}
		}
	}
	t.Logf("reaction calls: %+v", calls)
	if !removed {
		t.Errorf("the thread was answered and the root's busy reaction stayed: %+v", calls)
	}
}
