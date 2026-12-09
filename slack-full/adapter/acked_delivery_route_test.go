package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gp-67i4: a guaranteed row is handed over only by an answer that reached its
// target. gc's no_route answer (no session bound to the conversation) is not
// one, and a row whose target the room's route cannot reach (a mention-only
// binding, an alias to another session, a conversation with no binding) is
// handed to the target by the target's own message route, live and on
// replay, once and in order with the target's other owed rows.

func ackedRouteEntry(t *testing.T, cityDir, ts string) map[string]any {
	t.Helper()
	doc := readLedgerMap(t, cityDir)
	if doc == nil {
		return nil
	}
	entries, _ := doc["entries"].(map[string]any)
	for _, raw := range entries {
		e, _ := raw.(map[string]any)
		if e["message_ts"] == ts {
			return e
		}
	}
	return nil
}

func ackedRouteAttemptReceipts(e map[string]any) []string {
	attempts, _ := e["attempts"].([]any)
	out := make([]string, 0, len(attempts))
	for _, raw := range attempts {
		a, _ := raw.(map[string]any)
		id, _ := a["receipt_id"].(string)
		out = append(out, id)
	}
	return out
}

func (m *mockAckedGC) noRouteReceiptSet() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]bool, len(m.noRouteReceipts))
	for _, id := range m.noRouteReceipts {
		out[id] = true
	}
	return out
}

func (m *mockAckedGC) deliveriesOfTS(ts string) []ackedDeliveredItem {
	var out []ackedDeliveredItem
	for _, d := range m.allDeliveries() {
		if d.MessageTS == ts {
			out = append(out, d)
		}
	}
	return out
}

// startRouteAdapter is startRealAdapter for these tests. The adapter runs as
// a child process, so a -race report from the code under test lands in the
// child's log; that fails the test.
func startRouteAdapter(t *testing.T, cityDir string, gcMock *mockAckedGC, slackMock *mockAckedSlack, extraEnv map[string]string) *runningAdapterProc {
	t.Helper()
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, extraEnv)
	t.Cleanup(func() {
		if log := adapter.logBuf.String(); strings.Contains(log, "WARNING: DATA RACE") {
			t.Errorf("the adapter child reported a data race:\n%s", log)
		}
	})
	return adapter
}

func ackedRouteHealthz(adapter *runningAdapterProc) string {
	_, body, _ := adapter.getInternal("/healthz")
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "acked_delivery=") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func ackedRouteDescribe(items []ackedDeliveredItem) []string {
	out := make([]string, 0, len(items))
	for _, d := range items {
		suffix := d.MessageTS
		if len(suffix) >= 6 {
			suffix = suffix[len(suffix)-6:]
		}
		tagged := "untagged"
		if d.DeliveryID != "" {
			tagged = "tagged"
		}
		out = append(out, suffix+"/"+d.Route+"/"+tagged)
	}
	return out
}

func writeMentionOnlyBindingsFile(t *testing.T, cityDir string, channels map[string][]map[string]string) {
	t.Helper()
	dir := filepath.Join(cityDir, ".gc", "slack")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"version": 1, "channels": channels})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mention_only_bindings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeHandleAliasFile(t *testing.T, cityDir string, aliases map[string]string) {
	t.Helper()
	dir := filepath.Join(cityDir, ".gc", "slack")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(aliases)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "handle-aliases.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// T1: the live hand-off of a priority user's line in a conversation gc has no
// route for is answered no_route. That answer is not recorded as a hand-off;
// the row reaches its target once by the target's own route, and the alarm,
// if it opens, clears.
func TestAckedDeliveryNoRouteLiveIsNotAHandOff(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_BOUND": "2s",
	})
	ts1 := fmt.Sprintf("%d.000851", time.Now().Unix())
	adapter.sendSignedEvent(t, "EvNRL-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts1, Text: "NOROUTE_LIVE_ONE"})

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if e := ackedRouteEntry(t, cityDir, ts1); e != nil && e["state"] == "acked" && ackedRouteHealthz(adapter) == "acked_delivery=ok" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	e := ackedRouteEntry(t, cityDir, ts1)
	if e == nil {
		t.Fatalf("no ledger row for the priority user's line")
	}
	noRoute := gcMock.noRouteReceiptSet()
	receipts := ackedRouteAttemptReceipts(e)
	got := gcMock.deliveriesOfTS(ts1)
	hz := ackedRouteHealthz(adapter)
	t.Logf("T1 no_route live | row state=%v route=%v attempt receipts=%v | gc answered no_route %d time(s) | the session received the line %d time(s): %v | %s",
		e["state"], e["route"], receipts, len(noRoute), len(got), ackedRouteDescribe(got), hz)
	for _, id := range receipts {
		if noRoute[id] {
			t.Errorf("a no_route answer (%s) is recorded as a hand-off to the target", id)
		}
	}
	if len(got) != 1 {
		t.Errorf("the session received the line %d time(s), want exactly once", len(got))
	} else if got[0].DeliveryID == "" {
		t.Errorf("the line reached the session without its acked-delivery tag: %v", ackedRouteDescribe(got))
	}
	if e["state"] != "acked" {
		t.Errorf("the row is %v, want acked", e["state"])
	}
	if hz != "acked_delivery=ok" {
		t.Errorf("the alarm did not clear: %q", hz)
	}
	assertZeroMessageText(t, cityDir, []string{"NOROUTE_LIVE_ONE"})
}

// T2: two rows are owed while the target is stopped; the target starts with a
// new incarnation and the replay by the room's route is answered no_route.
// Neither row is marked handed over to that incarnation by that answer; both
// reach it by the target's own route, once each and in order.
func TestAckedDeliveryNoRouteDrainIsNotAHandOff(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.mu.Lock()
	gcMock.running = false
	gcMock.state = "asleep"
	gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_BOUND": "3s",
	})
	sec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000861", sec)
	ts2 := fmt.Sprintf("%d.000862", sec)
	adapter.sendSignedEvent(t, "EvNRD-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts1, Text: "NOROUTE_DRAIN_ONE"})
	time.Sleep(150 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvNRD-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts2, Text: "NOROUTE_DRAIN_TWO"})
	waitAckedUntil(t, 8*time.Second, "2 rows held pending while the target is stopped", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
	})

	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-noroute-next"
	gcMock.generation = 2
	gcMock.mu.Unlock()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	noRoute := gcMock.noRouteReceiptSet()
	got := gcMock.deliveriesFor("tok-noroute-next")
	var rows []string
	for _, ts := range []string{ts1, ts2} {
		e := ackedRouteEntry(t, cityDir, ts)
		if e == nil {
			t.Fatalf("no ledger row for ts %s", ts)
		}
		receipts := ackedRouteAttemptReceipts(e)
		rows = append(rows, fmt.Sprintf("%s state=%v route=%v receipts=%v", ts[len(ts)-6:], e["state"], e["route"], receipts))
		for _, id := range receipts {
			if noRoute[id] {
				t.Errorf("row %s: a no_route answer (%s) is recorded as a hand-off to the new incarnation", ts[len(ts)-6:], id)
			}
		}
		if e["state"] != "acked" {
			t.Errorf("row %s is %v, want acked", ts[len(ts)-6:], e["state"])
		}
	}
	t.Logf("T2 no_route drain | %s | gc answered no_route %d time(s) | the new incarnation received %v | %s",
		strings.Join(rows, " | "), len(noRoute), ackedRouteDescribe(got), ackedRouteHealthz(adapter))
	if strings.Join(ackedDeliveredTSSuffixes(got), ",") != "000861,000862" {
		t.Errorf("the new incarnation received %v, want [000861 000862] once each and in order", ackedDeliveredTSSuffixes(got))
	}
	assertZeroMessageText(t, cityDir, []string{"NOROUTE_DRAIN_ONE", "NOROUTE_DRAIN_TWO"})
}

// T3: a guaranteed line whose target the room's route cannot reach, sent while
// the target is stopped, behind an older owed line. The target starts with a
// new incarnation and a third line arrives at once. The new incarnation
// receives the three lines once each, in order, the middle one by its own
// message route; the live lane's late retry (2 s and 12 s after its first
// failure) adds no second copy.
func TestAckedDeliveryDirectRouteReplayOnceInOrder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		channel string
		setup   func(t *testing.T, cityDir string)
		event   func(ts string) slackMessageEvent
		marker  string
	}{
		{
			// A room bound mention-only to the target (no gc binding, so its
			// room route answers no_route); the line tags the bot.
			name:    "mention_only_room",
			channel: "C0MENTION1",
			setup: func(t *testing.T, cityDir string) {
				writeMentionOnlyBindingsFile(t, cityDir, map[string][]map[string]string{
					"C0MENTION1": {{"session_id": "session-example", "handle": "mayor"}},
				})
			},
			event: func(ts string) slackMessageEvent {
				return slackMessageEvent{Type: "app_mention", ChannelType: "channel", Channel: "C0MENTION1", User: "U0EXAMPLE1", TS: ts, Text: "<@U0BOTSELF> T3_MENTION_LINE"}
			},
			marker: "T3_MENTION_LINE",
		},
		{
			// A cross-channel alias whose target is not the room's session
			// (the room has none); the alias leg is the live route.
			name:    "alias_to_another_session",
			channel: "C0ALIAS1",
			setup: func(t *testing.T, cityDir string) {
				writeHandleAliasFile(t, cityDir, map[string]string{"helper": "session-example"})
			},
			event: func(ts string) slackMessageEvent {
				return slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0ALIAS1", User: "U0EXAMPLE1", TS: ts, Text: "@helper: T3_ALIAS_LINE"}
			},
			marker: "T3_ALIAS_LINE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := t.TempDir()
			writeGuaranteedPolicy(t, cityDir, map[string]any{
				"priority_users": []string{"U0EXAMPLE1"},
				"target_session": "session-example",
			})
			tc.setup(t, cityDir)
			gcMock := newMockAckedGC(t)
			gcMock.mu.Lock()
			gcMock.running = false
			gcMock.state = "asleep"
			gcMock.noRoute = map[string]bool{tc.channel: true}
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
				"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s",
			})
			sec := time.Now().Unix()
			ts1 := fmt.Sprintf("%d.000871", sec)
			ts2 := fmt.Sprintf("%d.000872", sec)
			ts3 := fmt.Sprintf("%d.000873", sec)
			adapter.sendSignedEvent(t, "EvDR-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "T3_OWED_DM"})
			time.Sleep(150 * time.Millisecond)
			adapter.sendSignedEvent(t, "EvDR-2", tc.event(ts2))
			sentDirect := time.Now()
			waitAckedUntil(t, 8*time.Second, "2 rows held pending while the target is stopped", func() bool {
				return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
			})

			gcMock.mu.Lock()
			gcMock.running = true
			gcMock.state = "awake"
			gcMock.instanceToken = "tok-direct-next"
			gcMock.generation = 2
			gcMock.mu.Unlock()
			adapter.sendSignedEvent(t, "EvDR-3", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: "T3_LIVE_DM"})

			// Past the live lane's second in-place retry, so a copy it still
			// owed would have landed.
			time.Sleep(time.Until(sentDirect.Add(13 * time.Second)))
			for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				if e := ackedRouteEntry(t, cityDir, ts2); e != nil && e["state"] == "acked" {
					break
				}
			}
			got := gcMock.deliveriesFor("tok-direct-next")
			e2 := ackedRouteEntry(t, cityDir, ts2)
			if e2 == nil {
				t.Fatalf("no ledger row for the line sent by the direct route")
			}
			gcMock.mu.Lock()
			refusals := gcMock.sessionMessageRejects
			gcMock.mu.Unlock()
			t.Logf("T3 %s | the new incarnation received %v (want 000871/inbound, 000872/session/tagged, 000873/inbound) | direct row state=%v route=%v receipts=%v | session-route refusals while stopped=%d",
				tc.name, ackedRouteDescribe(got), e2["state"], e2["route"], ackedRouteAttemptReceipts(e2), refusals)
			if e2["state"] != "acked" {
				t.Errorf("the line sent by the direct route is %v, want acked", e2["state"])
			}
			if strings.Join(ackedDeliveredTSSuffixes(got), ",") != "000871,000872,000873" {
				t.Errorf("the new incarnation received %v, want [000871 000872 000873] once each and in order", ackedDeliveredTSSuffixes(got))
			}
			for _, d := range got {
				if d.MessageTS == ts2 && (d.Route != "session" || d.DeliveryID == "") {
					t.Errorf("the line reached the session as %s/%s, want by its own route with the acked-delivery tag", d.Route, d.DeliveryID)
				}
			}
			for _, id := range ackedRouteAttemptReceipts(e2) {
				if gcMock.noRouteReceiptSet()[id] {
					t.Errorf("a no_route answer (%s) is recorded as a hand-off", id)
				}
			}
			assertZeroMessageText(t, cityDir, []string{"T3_OWED_DM", tc.marker, "T3_LIVE_DM"})
		})
	}
}
