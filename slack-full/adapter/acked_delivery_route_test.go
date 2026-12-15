package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// pollRouteUntil polls cond every 100 ms until it holds or timeout passes,
// and reports whether it held; the caller prints the state either way.
func pollRouteUntil(timeout time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(timeout); ; time.Sleep(100 * time.Millisecond) {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// mentionOnlyRecordsOf reads the adapter's mention-only delivery log for the
// target and returns how many records it holds for ts and how many of those
// are provisional.
func mentionOnlyRecordsOf(adapter *runningAdapterProc, ts string) (total, provisional int) {
	_, body, _ := adapter.getInternal("/mention-only/deliveries?session_id=session-example&ts=" + ts)
	var doc struct {
		Items []mentionOnlyDelivery `json:"items"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return 0, 0
	}
	for _, d := range doc.Items {
		total++
		if d.Provisional {
			provisional++
		}
	}
	return total, provisional
}

func ackedRouteRow(e map[string]any) string {
	if e == nil {
		return "no row"
	}
	return fmt.Sprintf("seq=%v state=%v route=%v retry_count=%v attempts=%d", e["slack_seq"], e["state"], e["route"], e["retry_count"], len(ackedRouteAttemptReceipts(e)))
}

// T4 (gp-prdt): gc answers a post to the session's own route with 202
// accepted and reports the request's outcome later, as every city's gc does.
// A session-route hand-off is recorded, and the line's mention-only delivery
// record confirmed, only when gc reports the request delivered. gc fails the
// first request: the row stays owed and goes again within the same
// incarnation. gc holds the second for the busy session: until the idle
// boundary the record stays provisional and the row holds no attempt. Then
// the session has the line once. Both callers: the live hand-off and the
// drain.
func TestAckedDeliverySessionRouteHandOffOnlyOnDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		stoppedFirst bool
	}{
		{name: "live", stoppedFirst: false},
		{name: "drain", stoppedFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := t.TempDir()
			writeGuaranteedPolicy(t, cityDir, map[string]any{
				"priority_users": []string{"U0EXAMPLE1"},
				"target_session": "session-example",
			})
			writeMentionOnlyBindingsFile(t, cityDir, map[string][]map[string]string{
				"C0MENTION1": {{"session_id": "session-example", "handle": "mayor"}},
			})
			gcMock := newMockAckedGC(t)
			gcMock.mu.Lock()
			gcMock.noRoute = map[string]bool{"C0MENTION1": true}
			gcMock.sessionAsync = true
			gcMock.sessionFailNext = 1
			gcMock.sessionBusy = make(chan struct{})
			if tc.stoppedFirst {
				gcMock.running = false
				gcMock.state = "asleep"
			}
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, nil)
			ts1 := fmt.Sprintf("%d.000881", time.Now().Unix())
			adapter.sendSignedEvent(t, "EvSRD-"+tc.name, slackMessageEvent{Type: "app_mention", ChannelType: "channel", Channel: "C0MENTION1", User: "U0EXAMPLE1", TS: ts1, Text: "<@U0BOTSELF> SESSION_ROUTE_LINE"})
			incarnation := "tok-incarnation-1"
			if tc.stoppedFirst {
				waitAckedUntil(t, 8*time.Second, "the row held pending while the target is stopped", func() bool {
					return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 1
				})
				incarnation = "tok-session-route-next"
				gcMock.mu.Lock()
				gcMock.running = true
				gcMock.state = "awake"
				gcMock.instanceToken = incarnation
				gcMock.generation = 2
				gcMock.mu.Unlock()
			}

			resent := pollRouteUntil(10*time.Second, func() bool { return gcMock.sessionPostCount() >= 2 })
			// The second request is held while the session is busy: one
			// second of it, and nothing may count it delivered meanwhile.
			time.Sleep(time.Second)
			busyRow := ackedRouteEntry(t, cityDir, ts1)
			busyTotal, busyProvisional := mentionOnlyRecordsOf(adapter, ts1)
			busyGot := len(gcMock.deliveriesOfTS(ts1))
			busyPosts := gcMock.sessionPostCount()

			gcMock.releaseSessionBusy()
			acked := pollRouteUntil(10*time.Second, func() bool {
				e := ackedRouteEntry(t, cityDir, ts1)
				return e != nil && e["state"] == "acked"
			})
			got := gcMock.deliveriesOfTS(ts1)
			row := ackedRouteEntry(t, cityDir, ts1)
			total, provisional := mentionOnlyRecordsOf(adapter, ts1)
			t.Logf("T4 %s | gc failed the first request and holds the next for the busy session: posts=%d | row %s | delivery records for the line=%d provisional=%d | the session received the line %d time(s) | after the idle boundary: posts=%d | row %s | records=%d provisional=%d | the session received %v in %v",
				tc.name, busyPosts, ackedRouteRow(busyRow), busyTotal, busyProvisional, busyGot,
				gcMock.sessionPostCount(), ackedRouteRow(row), total, provisional, ackedRouteDescribe(got), func() []string {
					var incs []string
					for _, d := range got {
						incs = append(incs, d.Incarnation)
					}
					return incs
				}())

			if !resent {
				t.Errorf("gc reported the first request failed, and the row was not sent again within the incarnation (posts=%d in 10 s)", busyPosts)
			}
			if busyRow == nil {
				t.Fatalf("no ledger row for the line")
			}
			if n := len(ackedRouteAttemptReceipts(busyRow)); n > 0 || busyRow["state"] == "in_flight" || busyRow["state"] == "acked" {
				t.Errorf("before gc reported a request delivered the row is %v with %d hand-off(s) recorded", busyRow["state"], n)
			}
			if busyTotal == 0 || busyProvisional != busyTotal {
				t.Errorf("before gc reported a request delivered the line's delivery record is confirmed (records=%d, provisional=%d)", busyTotal, busyProvisional)
			}
			if busyGot != 0 {
				t.Errorf("the busy session received the line %d time(s) before its idle boundary", busyGot)
			}
			if !acked {
				t.Errorf("the row is %v after the idle boundary, want acked", row["state"])
			}
			if len(got) != 1 || got[0].Route != "session" || got[0].DeliveryID == "" || got[0].Incarnation != incarnation {
				t.Errorf("the session received %v, want the line once, by its own route with the acked-delivery tag, in incarnation %s", ackedRouteDescribe(got), incarnation)
			}
			if n := len(ackedRouteAttemptReceipts(row)); n != 1 {
				t.Errorf("the row holds %d hand-off(s), want the one gc reported delivered", n)
			}
			if total == 0 || provisional != 0 {
				t.Errorf("after gc reported the request delivered the line's delivery record is not confirmed (records=%d, provisional=%d)", total, provisional)
			}
			assertZeroMessageText(t, cityDir, []string{"SESSION_ROUTE_LINE"})
		})
	}
}

// T5 (gp-prdt): a priority user's line in a conversation gc binds to no
// session is answered no_route on the live path, and the same person's next
// line to the same target follows 150 ms after the adapter wrote the first
// ahead. The first goes to the target's own route at once, in its place: the
// session receives the two in order, once each. The poll is 5 s, so no drain
// carries the first meanwhile.
func TestAckedDeliveryNoRouteLiveGoesAtOnceInOrder(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.mu.Lock()
	gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
	gcMock.sessionAsync = true
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s",
	})
	// The steady state: the adapter's first tick has drained the running
	// incarnation, so a live line runs no barrier drain of its own.
	waitAckedUntil(t, 8*time.Second, "the running incarnation marked drained", func() bool {
		doc := readLedgerMap(t, cityDir)
		incs, _ := doc["incarnations"].(map[string]any)
		for _, raw := range incs {
			tr, _ := raw.(map[string]any)
			if d, _ := tr["drained_incarnation"].(string); d != "" {
				return true
			}
		}
		return false
	})
	sec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000891", sec)
	ts2 := fmt.Sprintf("%d.000892", sec)
	sent := time.Now()
	adapter.sendSignedEvent(t, "EvNRO-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts1, Text: "NOROUTE_ORDER_ONE"})
	waitAckedUntil(t, 8*time.Second, "the first line written ahead", func() bool { return ackedRouteEntry(t, cityDir, ts1) != nil })
	time.Sleep(150 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvNRO-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "NOROUTE_ORDER_TWO"})

	pollRouteUntil(9*time.Second, func() bool {
		return len(gcMock.deliveriesOfTS(ts1)) > 0 && len(gcMock.deliveriesOfTS(ts2)) > 0
	})
	// Past the next poll tick, so a second copy a drain still owed would
	// have landed.
	time.Sleep(time.Until(sent.Add(7 * time.Second)))
	var seq []string
	var both []ackedDeliveredItem
	for _, d := range gcMock.allDeliveries() {
		if d.MessageTS == ts1 || d.MessageTS == ts2 {
			both = append(both, d)
			seq = append(seq, fmt.Sprintf("%s/%s at %.1fs", d.MessageTS[len(d.MessageTS)-6:], d.Route, d.At.Sub(sent).Seconds()))
		}
	}
	t.Logf("T5 no_route live line, then a live DM 150 ms later | the session received %v | row 1: %s | row 2: %s | gc answered no_route %d time(s)",
		seq, ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)), len(gcMock.noRouteReceiptSet()))
	if got := strings.Join(ackedDeliveredTSSuffixes(both), ","); got != "000891,000892" {
		t.Errorf("the session received [%s], want [000891,000892]: each once, the line answered no_route in its place", got)
	}
	for _, d := range both {
		if d.MessageTS == ts1 && (d.Route != "session" || d.DeliveryID == "") {
			t.Errorf("the line answered no_route reached the session as %s/%q, want by its own route with the acked-delivery tag", d.Route, d.DeliveryID)
		}
	}
	if !pollRouteUntil(12*time.Second, func() bool { return ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 2 }) {
		t.Errorf("the two rows are %v, want both acked", ledgerEntriesByState(readLedgerMap(t, cityDir)))
		return
	}
	assertZeroMessageText(t, cityDir, []string{"NOROUTE_ORDER_ONE", "NOROUTE_ORDER_TWO"})
}

// T3b (gp-prdt, read finding 5): T3 in a room whose gc route DELIVERS, to
// one other session. Here only the route set at admission reaches the
// target: the room's route answers delivered, so no no_route answer moves
// the row. An owed line, then, once the target runs again, the direct line
// and a live line; the target receives the three once each, in order, the
// direct one by its own route with its tag. (Until gp-2nw3 round 5 a direct
// line sent while the target was stopped was acked by the other session's
// rendering of the room's copy, 159's G1; the rule is now
// TestAckedDeliveryTranscriptAcksOnlyTheRowsOwnHandOff's. The target still
// starts before the direct line here.)
func TestAckedDeliveryDirectRouteInARoomBoundToAnotherSession(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		channel string
		setup   func(t *testing.T, cityDir string)
		event   func(ts string) slackMessageEvent
		marker  string
	}{
		{
			name:    "mention_only_room",
			channel: "C0MENTION2",
			setup: func(t *testing.T, cityDir string) {
				writeMentionOnlyBindingsFile(t, cityDir, map[string][]map[string]string{
					"C0MENTION2": {{"session_id": "session-example", "handle": "mayor"}},
				})
			},
			event: func(ts string) slackMessageEvent {
				return slackMessageEvent{Type: "app_mention", ChannelType: "channel", Channel: "C0MENTION2", User: "U0EXAMPLE1", TS: ts, Text: "<@U0BOTSELF> T3B_MENTION_LINE"}
			},
			marker: "T3B_MENTION_LINE",
		},
		{
			name:    "alias_to_another_session",
			channel: "C0ALIAS2",
			setup: func(t *testing.T, cityDir string) {
				writeHandleAliasFile(t, cityDir, map[string]string{"helper": "session-example"})
			},
			event: func(ts string) slackMessageEvent {
				return slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0ALIAS2", User: "U0EXAMPLE1", TS: ts, Text: "@helper: T3B_ALIAS_LINE"}
			},
			marker: "T3B_ALIAS_LINE",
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
			gcMock.roomSession = map[string]string{tc.channel: "session-other"}
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
				"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s",
			})
			sec := time.Now().Unix()
			ts1 := fmt.Sprintf("%d.000901", sec)
			ts2 := fmt.Sprintf("%d.000902", sec)
			ts3 := fmt.Sprintf("%d.000903", sec)
			adapter.sendSignedEvent(t, "EvRB-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "T3B_OWED_DM"})
			waitAckedUntil(t, 8*time.Second, "the DM held pending while the target is stopped", func() bool {
				return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 1
			})

			gcMock.mu.Lock()
			gcMock.running = true
			gcMock.state = "awake"
			gcMock.instanceToken = "tok-room-next"
			gcMock.generation = 2
			gcMock.mu.Unlock()
			adapter.sendSignedEvent(t, "EvRB-2", tc.event(ts2))
			time.Sleep(150 * time.Millisecond)
			adapter.sendSignedEvent(t, "EvRB-3", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: "T3B_LIVE_DM"})

			pollRouteUntil(10*time.Second, func() bool { return len(gcMock.deliveriesFor("tok-room-next")) >= 3 })
			// Two more seconds, so a second copy still on its way lands.
			time.Sleep(2 * time.Second)
			acked := pollRouteUntil(12*time.Second, func() bool {
				return ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 3
			})
			got := gcMock.deliveriesFor("tok-room-next")
			gcMock.mu.Lock()
			other := append([]string(nil), gcMock.roomSessionGot...)
			gcMock.mu.Unlock()
			e2 := ackedRouteEntry(t, cityDir, ts2)
			t.Logf("T3b %s | the target's new incarnation received %v (want 000901/inbound, 000902/session/tagged, 000903/inbound) | the room's other session rendered %d line(s) | direct row %s",
				tc.name, ackedRouteDescribe(got), len(other), ackedRouteRow(e2))
			if !acked {
				t.Errorf("the three rows are %v, want all acked", ledgerEntriesByState(readLedgerMap(t, cityDir)))
			}
			if strings.Join(ackedDeliveredTSSuffixes(got), ",") != "000901,000902,000903" {
				t.Errorf("the target received %v, want [000901 000902 000903] once each and in order", ackedDeliveredTSSuffixes(got))
			}
			for _, d := range got {
				if d.MessageTS == ts2 && (d.Route != "session" || d.DeliveryID == "") {
					t.Errorf("the direct line reached the target as %s/%q, want by its own route with the acked-delivery tag", d.Route, d.DeliveryID)
				}
			}
			if acked {
				assertZeroMessageText(t, cityDir, []string{"T3B_OWED_DM", tc.marker, "T3B_LIVE_DM"})
			}
		})
	}
}

// ackedOrderCity is a city whose policy target, session-example, is bound
// mention-only in C0MENTION1, a room gc binds to no session (as in T4).
func ackedOrderCity(t *testing.T) string {
	t.Helper()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	writeMentionOnlyBindingsFile(t, cityDir, map[string][]map[string]string{
		"C0MENTION1": {{"session_id": "session-example", "handle": "mayor"}},
	})
	return cityDir
}

// newOrderGC is the fake gc for the order tests: the session's own route
// answers 202 and reports later, the mention-only room has no gc route.
func newOrderGC(t *testing.T) *mockAckedGC {
	t.Helper()
	m := newMockAckedGC(t)
	m.mu.Lock()
	m.noRoute = map[string]bool{"C0MENTION1": true}
	m.sessionAsync = true
	m.mu.Unlock()
	return m
}

func ackedOrderMention(ts, marker string) slackMessageEvent {
	return slackMessageEvent{Type: "app_mention", ChannelType: "channel", Channel: "C0MENTION1", User: "U0EXAMPLE1", TS: ts, Text: "<@U0BOTSELF> " + marker}
}

func ackedOrderDM(ts, marker string) slackMessageEvent {
	return slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts, Text: marker}
}

// waitAckedIncarnationDrained waits for the adapter's first tick to mark the
// running incarnation drained: the steady state, in which a live line runs
// no barrier drain of its own.
func waitAckedIncarnationDrained(t *testing.T, cityDir string) {
	t.Helper()
	waitAckedUntil(t, 8*time.Second, "the running incarnation marked drained", func() bool {
		doc := readLedgerMap(t, cityDir)
		incs, _ := doc["incarnations"].(map[string]any)
		for _, raw := range incs {
			tr, _ := raw.(map[string]any)
			if d, _ := tr["drained_incarnation"].(string); d != "" {
				return true
			}
		}
		return false
	})
}

// ackedOrderGot returns the deliveries of the given lines, in the order the
// fake gc delivered them, with each one described as ts/route/incarnation
// and its time after sent.
func ackedOrderGot(m *mockAckedGC, sent time.Time, tss ...string) (got []ackedDeliveredItem, described []string) {
	for _, d := range m.allDeliveries() {
		for _, ts := range tss {
			if d.MessageTS == ts {
				got = append(got, d)
				described = append(described, fmt.Sprintf("%s/%s/%s at %.1fs", ts[len(ts)-6:], d.Route, d.Incarnation, d.At.Sub(sent).Seconds()))
			}
		}
	}
	return got, described
}

// ackedOrderPostedTS is the Slack ts each post to the session's own route
// carried, as suffixes.
func ackedOrderPostedTS(m *mockAckedGC) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.sessionPostTS))
	for _, ts := range m.sessionPostTS {
		if len(ts) >= 6 {
			ts = ts[len(ts)-6:]
		}
		out = append(out, ts)
	}
	return out
}

func ackedOrderIncarnations(items []ackedDeliveredItem) []string {
	out := make([]string, 0, len(items))
	for _, d := range items {
		out = append(out, d.Incarnation)
	}
	return out
}

// The one order rule (gp-4sje): a row is handed to an incarnation of its
// target only when every earlier row of that target has a concluded
// hand-off to it, whatever the earlier row's state: written ahead, under a
// dispatch claim, or accepted by gc for later and not reported on yet. The
// drain stops at its first unconcluded row and the live path waits behind
// it. Three ways a later line passed a row gc had accepted and not reported
// on: the target's next incarnation starts while it awaits and a live line
// follows; gc fails the earlier request after a later live line; gc fails
// one request of several the drain posted back to back. In each the target
// receives the lines in order, once each.
func TestAckedDeliveryOneOrderRuleWhileARequestAwaitsGC(t *testing.T) {
	t.Parallel()

	t.Run("next_incarnation_then_a_live_line", func(t *testing.T) {
		t.Parallel()
		cityDir := ackedOrderCity(t)
		gcMock := newOrderGC(t)
		gcMock.mu.Lock()
		gcMock.sessionBusy = make(chan struct{})
		gcMock.mu.Unlock()
		slackMock := newMockAckedSlack(t)
		adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s"})
		waitAckedIncarnationDrained(t, cityDir)
		sec := time.Now().Unix()
		ts1 := fmt.Sprintf("%d.000711", sec)
		ts2 := fmt.Sprintf("%d.000712", sec)
		sent := time.Now()
		adapter.sendSignedEvent(t, "EvOR-A1", ackedOrderMention(ts1, "ORDER_RULE_AWAITED"))
		posted := pollRouteUntil(8*time.Second, func() bool { return gcMock.sessionPostCount() >= 1 })
		time.Sleep(300 * time.Millisecond)
		row1Held := ackedRouteRow(ackedRouteEntry(t, cityDir, ts1))
		// The busy incarnation is replaced by its next one, which is idle,
		// and a live line follows while gc has not reported on the first.
		gcMock.mu.Lock()
		gcMock.instanceToken = "tok-order-next"
		gcMock.generation = 2
		gcMock.sessionBusy = nil
		gcMock.mu.Unlock()
		adapter.sendSignedEvent(t, "EvOR-A2", ackedOrderDM(ts2, "ORDER_RULE_LIVE_DM"))
		time.Sleep(3 * time.Second)
		_, before := ackedOrderGot(gcMock, sent, ts1, ts2)
		// gc reports the request it held for the old incarnation failed.
		failed := gcMock.failHeldRequest(1)
		pollRouteUntil(20*time.Second, func() bool {
			return len(gcMock.deliveriesOfTS(ts1)) > 0 && len(gcMock.deliveriesOfTS(ts2)) > 0
		})
		// Two more seconds, so a second copy on its way lands.
		time.Sleep(2 * time.Second)
		got, described := ackedOrderGot(gcMock, sent, ts1, ts2)
		t.Logf("ORDER-RULE next_incarnation | line 1 posted: %v, held then: %s | before gc reported on it the target received %v | gc failed request 1: %v | then the target received %v | posts to the own route %v | rows: [1: %s] [2: %s]",
			posted, row1Held, before, failed, described, ackedOrderPostedTS(gcMock),
			ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)))
		if got := strings.Join(ackedDeliveredTSSuffixes(got), ","); got != "000711,000712" {
			t.Errorf("the target received [%s], want [000711,000712]: in order, once each", got)
		}
		for _, inc := range ackedOrderIncarnations(got) {
			if inc != "tok-order-next" {
				t.Errorf("a line reached incarnation %s, want the next incarnation only (gc failed the old request)", inc)
			}
		}
	})

	t.Run("failed_after_a_later_live_line", func(t *testing.T) {
		t.Parallel()
		cityDir := ackedOrderCity(t)
		gcMock := newOrderGC(t)
		gcMock.mu.Lock()
		gcMock.sessionBusy = make(chan struct{})
		gcMock.mu.Unlock()
		slackMock := newMockAckedSlack(t)
		adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"})
		waitAckedIncarnationDrained(t, cityDir)
		sec := time.Now().Unix()
		ts1 := fmt.Sprintf("%d.000701", sec)
		ts2 := fmt.Sprintf("%d.000702", sec)
		sent := time.Now()
		adapter.sendSignedEvent(t, "EvOR-B1", ackedOrderMention(ts1, "ORDER_RULE_FIRST"))
		pollRouteUntil(8*time.Second, func() bool { return gcMock.sessionPostCount() >= 1 })
		time.Sleep(300 * time.Millisecond)
		adapter.sendSignedEvent(t, "EvOR-B2", ackedOrderMention(ts2, "ORDER_RULE_SECOND"))
		time.Sleep(1500 * time.Millisecond)
		postedBefore := ackedOrderPostedTS(gcMock)
		held := gcMock.heldRequests()
		rowsBefore := fmt.Sprintf("[1: %s] [2: %s]", ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)))
		// gc gives the first request up while the second line waits.
		gcMock.failHeldRequest(1)
		resent := pollRouteUntil(10*time.Second, func() bool { return gcMock.sessionPostCount() > len(postedBefore) })
		time.Sleep(500 * time.Millisecond)
		postedAfterFail := ackedOrderPostedTS(gcMock)
		gcMock.releaseSessionBusy()
		pollRouteUntil(15*time.Second, func() bool {
			return len(gcMock.deliveriesOfTS(ts1)) > 0 && len(gcMock.deliveriesOfTS(ts2)) > 0
		})
		time.Sleep(3 * time.Second)
		got, described := ackedOrderGot(gcMock, sent, ts1, ts2)
		t.Logf("ORDER-RULE failed_after_a_later_line | while line 1 awaited gc: posts %v, gc holds %d, rows %s | gc failed request 1, sent again: %v, posts %v | after the idle boundary the target received %v | posts %v | rows: [1: %s] [2: %s]",
			postedBefore, held, rowsBefore, resent, postedAfterFail, described, ackedOrderPostedTS(gcMock),
			ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)))
		if strings.Join(postedBefore, ",") != "000701" {
			t.Errorf("while gc had not reported on line 1 the own route was posted %v, want [000701] alone: the later line waits behind it", postedBefore)
		}
		if n := len(postedBefore); len(postedAfterFail) <= n || postedAfterFail[n] != "000701" {
			t.Errorf("after gc failed request 1 the own route was posted %v, want line 1 again first", postedAfterFail)
		}
		if got := strings.Join(ackedDeliveredTSSuffixes(got), ","); got != "000701,000702" {
			t.Errorf("the target received [%s], want [000701,000702]: in order, once each", got)
		}
	})

	t.Run("drain_one_of_three_failed", func(t *testing.T) {
		t.Parallel()
		cityDir := ackedOrderCity(t)
		gcMock := newOrderGC(t)
		gcMock.mu.Lock()
		gcMock.running = false
		gcMock.state = "asleep"
		gcMock.mu.Unlock()
		slackMock := newMockAckedSlack(t)
		adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"})
		sec := time.Now().Unix()
		ts1 := fmt.Sprintf("%d.000721", sec)
		ts2 := fmt.Sprintf("%d.000722", sec)
		ts3 := fmt.Sprintf("%d.000723", sec)
		for i, ev := range []slackMessageEvent{
			ackedOrderMention(ts1, "ORDER_RULE_DRAIN_ONE"),
			ackedOrderDM(ts2, "ORDER_RULE_DRAIN_TWO"),
			ackedOrderMention(ts3, "ORDER_RULE_DRAIN_THREE"),
		} {
			adapter.sendSignedEvent(t, fmt.Sprintf("EvOR-C%d", i+1), ev)
			want := i + 1
			waitAckedUntil(t, 8*time.Second, "the line held pending while the target is stopped", func() bool {
				return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == want
			})
		}
		// The target's next incarnation starts, busy: the drain hands the
		// three owed lines to it.
		sent := time.Now()
		gcMock.mu.Lock()
		gcMock.running = true
		gcMock.state = "awake"
		gcMock.instanceToken = "tok-drain-next"
		gcMock.generation = 2
		gcMock.sessionBusy = make(chan struct{})
		gcMock.mu.Unlock()
		pollRouteUntil(10*time.Second, func() bool { return gcMock.sessionPostCount() >= 1 })
		time.Sleep(1500 * time.Millisecond)
		postedBefore := ackedOrderPostedTS(gcMock)
		_, before := ackedOrderGot(gcMock, sent, ts1, ts2, ts3)
		// gc gives the first request up; the others wait.
		gcMock.failHeldRequest(1)
		resent := pollRouteUntil(10*time.Second, func() bool { return gcMock.sessionPostCount() > len(postedBefore) })
		time.Sleep(500 * time.Millisecond)
		gcMock.releaseSessionBusy()
		pollRouteUntil(20*time.Second, func() bool {
			return len(gcMock.deliveriesFor("tok-drain-next")) >= 3
		})
		time.Sleep(3 * time.Second)
		got, described := ackedOrderGot(gcMock, sent, ts1, ts2, ts3)
		t.Logf("ORDER-RULE drain_one_of_three_failed | while line 1 awaited gc: posts %v, the target received %v | gc failed request 1, sent again: %v | after the idle boundary the target received %v | posts %v | rows: [1: %s] [2: %s] [3: %s]",
			postedBefore, before, resent, described, ackedOrderPostedTS(gcMock),
			ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts3)))
		if strings.Join(postedBefore, ",") != "000721" || len(before) != 0 {
			t.Errorf("while gc had not reported on line 1 the own route was posted %v and the target received %v, want [000721] posted and nothing received: the drain stops at the row gc has not reported on", postedBefore, before)
		}
		if got := strings.Join(ackedDeliveredTSSuffixes(got), ","); got != "000721,000722,000723" {
			t.Errorf("the target received [%s], want [000721,000722,000723]: in order, once each", got)
		}
	})
}

// A post gc accepted for later is written on its row (gp-4sje): an adapter
// killed and restarted while gc holds the request confirms that request on
// gc's event stream before it posts the row again. While gc may still hold
// it, the row is not posted a second time; a report gc made while the
// adapter was down is read on restart; a request gc no longer holds (gc
// restarted and lost it, so no report comes within gc's own bound) leaves
// the row owed, and it goes again. The session receives the line once.
func TestAckedDeliveryAcceptedRequestOutlivesAnAdapterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// whileDown is what gc does while the adapter is down.
		whileDown func(m *mockAckedGC)
		// release ends the busy turn after the restart.
		release   bool
		env       map[string]string
		wantPosts int
	}{
		{name: "gc_still_holds_it", whileDown: func(*mockAckedGC) {}, release: true, wantPosts: 1},
		{name: "gc_reported_while_the_adapter_was_down", whileDown: func(m *mockAckedGC) { m.releaseSessionBusy() }, wantPosts: 1},
		{name: "gc_lost_it", whileDown: func(m *mockAckedGC) { m.loseHeldRequests() },
			env: map[string]string{"TEST_ACKED_GC_REQUEST_BOUND": "8s"}, wantPosts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := ackedOrderCity(t)
			gcMock := newOrderGC(t)
			gcMock.mu.Lock()
			gcMock.sessionBusy = make(chan struct{})
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			env := map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"}
			for k, v := range tc.env {
				env[k] = v
			}
			adapter1 := startRouteAdapter(t, cityDir, gcMock, slackMock, env)
			waitAckedIncarnationDrained(t, cityDir)
			ts1 := fmt.Sprintf("%d.000731", time.Now().Unix())
			sent := time.Now()
			adapter1.sendSignedEvent(t, "EvAR-"+tc.name, ackedOrderMention(ts1, "ACCEPTED_ACROSS_RESTART"))
			posted := pollRouteUntil(8*time.Second, func() bool { return gcMock.sessionPostCount() >= 1 })
			// gc holds the request: killed once the adapter has had it, which
			// is when its row holds the accepted request (a kill between gc's
			// 202 and that save is the one moment a restart posts again).
			pollRouteUntil(8*time.Second, func() bool {
				e := ackedRouteEntry(t, cityDir, ts1)
				return e != nil && e["accepted_request"] != nil
			})
			rowBefore := ackedRouteEntry(t, cityDir, ts1)
			adapter1.killSIGKILL(t)
			tc.whileDown(gcMock)
			startRouteAdapter(t, cityDir, gcMock, slackMock, env)
			time.Sleep(3 * time.Second)
			postsAfterRestart := gcMock.sessionPostCount()
			heldAfterRestart := gcMock.heldRequests()
			rowAfter := ackedRouteRow(ackedRouteEntry(t, cityDir, ts1))
			if tc.release {
				gcMock.releaseSessionBusy()
			}
			acked := pollRouteUntil(20*time.Second, func() bool {
				e := ackedRouteEntry(t, cityDir, ts1)
				return len(gcMock.deliveriesOfTS(ts1)) > 0 && e != nil && e["state"] == "acked"
			})
			time.Sleep(3 * time.Second)
			_, described := ackedOrderGot(gcMock, sent, ts1)
			row := ackedRouteEntry(t, cityDir, ts1)
			t.Logf("ACCEPTED-RESTART %s | posted before the kill: %v, row: %s, accepted request on the row: %v | 3 s after the restart: posts=%d, gc holds %d, row: %s | the session received the line %d time(s) %v | posts=%d | row: %s",
				tc.name, posted, ackedRouteRow(rowBefore), rowBefore["accepted_request"] != nil, postsAfterRestart, heldAfterRestart, rowAfter,
				len(described), described, gcMock.sessionPostCount(), ackedRouteRow(row))
			if rowBefore["accepted_request"] == nil {
				t.Errorf("the row gc accepted a post for does not hold the accepted request: %s", ackedRouteRow(rowBefore))
			}
			if postsAfterRestart != 1 {
				t.Errorf("3 s after the restart the own route was posted %d time(s), want 1: a request gc may still hold is not posted again", postsAfterRestart)
			}
			if len(described) != 1 {
				t.Errorf("the session received the line %d time(s) %v, want once", len(described), described)
			}
			if n := gcMock.sessionPostCount(); n != tc.wantPosts {
				t.Errorf("the own route was posted %d time(s), want %d", n, tc.wantPosts)
			}
			if !acked {
				t.Errorf("the row is %s, want acked", ackedRouteRow(row))
			}
		})
	}
}

// A request gc accepted and then failed is posted again on the row's own
// retry ladder (gp-4sje, read r2 finding 3), not at every poll: gc fails
// every request for 12 s from the first post, with a 1 s poll. Each post
// comes at least its ladder step (1, 2, 5, 10 s) after the one before, so
// four posts in that time where the poll would make twelve. Once gc stops
// failing, the session receives the line once.
func TestAckedDeliveryFailedRequestGoesAgainOnItsLadder(t *testing.T) {
	t.Parallel()
	cityDir := ackedOrderCity(t)
	gcMock := newOrderGC(t)
	gcMock.mu.Lock()
	gcMock.sessionFailNext = 1000
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"})
	waitAckedIncarnationDrained(t, cityDir)
	ts1 := fmt.Sprintf("%d.000741", time.Now().Unix())
	sent := time.Now()
	adapter.sendSignedEvent(t, "EvLadder-1", ackedOrderMention(ts1, "LADDER_LINE"))
	if !pollRouteUntil(15*time.Second, func() bool { return gcMock.sessionPostCount() >= 1 }) {
		t.Fatalf("the line was not posted to the session's own route within 15 s")
	}
	first := gcMock.sessionPostTimes()[0]
	time.Sleep(time.Until(first.Add(12 * time.Second)))
	var times []time.Time
	for _, p := range gcMock.sessionPostTimes() {
		if p.Before(first.Add(12 * time.Second)) {
			times = append(times, p)
		}
	}
	gcMock.mu.Lock()
	gcMock.sessionFailNext = 0
	gcMock.mu.Unlock()
	rowFailing := ackedRouteRow(ackedRouteEntry(t, cityDir, ts1))
	pollRouteUntil(40*time.Second, func() bool { return len(gcMock.deliveriesOfTS(ts1)) > 0 })
	time.Sleep(2 * time.Second)
	var at []string
	for _, p := range times {
		at = append(at, fmt.Sprintf("%.1fs", p.Sub(sent).Seconds()))
	}
	t.Logf("LADDER gc fails every request for 12 s from the first post, poll 1 s | posts at %v | row: %s | once gc stops failing the session received the line %d time(s) | row: %s",
		at, rowFailing, len(gcMock.deliveriesOfTS(ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)))
	if len(times) < 2 || len(times) > 5 {
		t.Errorf("in 12 s of failed requests the own route was posted %d time(s) at %v, want 2 to 5 (the ladder's 1, 2, 5, 10 s)", len(times), at)
	}
	ladder := []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}
	for i := 1; i < len(times) && i <= len(ladder); i++ {
		if gap := times[i].Sub(times[i-1]); gap < ladder[i-1]-300*time.Millisecond {
			t.Errorf("post %d came %.1fs after the one before, want at least the ladder's %s", i+1, gap.Seconds(), ladder[i-1])
		}
	}
	if n := len(gcMock.deliveriesOfTS(ts1)); n != 1 {
		t.Errorf("once gc stopped failing the session received the line %d time(s), want once", n)
	}
}

// The one order rule carries a live line behind an earlier line's hand-off
// that is still in flight (gp-4sje, read r2 finding 4): T5's sequence, with
// the session's own route slow to answer. The no_route line moves to the
// target's own route, which takes 800 ms to answer, or 7 s, longer than the
// harness's 5 s drain gate; the DM written 150 ms after the first waits
// behind it, and at the gate's bound is left to the drain, which hands it
// over after the first. Red with the rule planted out, at no load.
func TestAckedDeliveryLiveLineWaitsBehindASlowEarlierHandOff(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{800 * time.Millisecond, 7 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			cityDir := t.TempDir()
			writeGuaranteedPolicy(t, cityDir, map[string]any{
				"priority_users": []string{"U0EXAMPLE1"},
				"target_session": "session-example",
			})
			gcMock := newMockAckedGC(t)
			gcMock.mu.Lock()
			gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
			gcMock.sessionAsync = true
			gcMock.sessionPostDelay = delay
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s"})
			waitAckedIncarnationDrained(t, cityDir)
			sec := time.Now().Unix()
			ts1 := fmt.Sprintf("%d.000751", sec)
			ts2 := fmt.Sprintf("%d.000752", sec)
			sent := time.Now()
			adapter.sendSignedEvent(t, "EvSlow-1"+delay.String(), slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts1, Text: "SLOW_ROUTE_ONE"})
			waitAckedUntil(t, 8*time.Second, "the first line written ahead", func() bool { return ackedRouteEntry(t, cityDir, ts1) != nil })
			time.Sleep(150 * time.Millisecond)
			adapter.sendSignedEvent(t, "EvSlow-2"+delay.String(), ackedOrderDM(ts2, "SLOW_ROUTE_TWO"))
			pollRouteUntil(delay+12*time.Second, func() bool {
				return len(gcMock.deliveriesOfTS(ts1)) > 0 && len(gcMock.deliveriesOfTS(ts2)) > 0
			})
			time.Sleep(2 * time.Second)
			got, described := ackedOrderGot(gcMock, sent, ts1, ts2)
			t.Logf("SLOW-ROUTE the own route answers in %s; a no_route live line, then a live DM 150 ms later | the session received %v | rows: [1: %s] [2: %s]",
				delay, described, ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)), ackedRouteRow(ackedRouteEntry(t, cityDir, ts2)))
			if got := strings.Join(ackedDeliveredTSSuffixes(got), ","); got != "000751,000752" {
				t.Errorf("the session received [%s], want [000751,000752]: in order, once each", got)
			}
		})
	}
}

// ackedRouteAcceptedAt is the time gc accepted the request written on row e.
func ackedRouteAcceptedAt(t *testing.T, e map[string]any) time.Time {
	t.Helper()
	a, _ := e["accepted_request"].(map[string]any)
	raw, _ := a["accepted_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("the row's accepted request has no accepted_at: %v (%s)", err, ackedRouteRow(e))
	}
	return at
}

// A live line that waited in order is handed over for the target as it is
// after the wait (gp-2nw3, read r3 finding 1). gc accepted line A for the
// busy incarnation and has not reported on it; a live DM, B, waits behind A.
// While B waits, the target is replaced by its next incarnation, which is
// mid-turn (a room-route line shows in its transcript only as queued, so the
// transcript does not acknowledge it), and gc fails A's request or reports
// it delivered. The next incarnation's drain hands A and then B to it. B's
// waiter, woken when A concludes, must not post B a second time, or ahead of
// A. B reaches the target once, after A, and after A in the next incarnation
// when that incarnation is handed A; when gc failed A, the next incarnation
// receives A and then B, once each. The same when gc's session read fails
// as B's waiter wakes: a target the waiter cannot read again is not taken
// to run the incarnation it waited for.
func TestAckedDeliveryTargetReplacedWhileALiveLineWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// answer is gc's answer on A's request, given as the next
		// incarnation takes over.
		answer func(m *mockAckedGC)
		failed bool
		// readsDown: gc's session read fails from the replacement until
		// this long after gc answers, so the waiter cannot read the
		// target again when it wakes.
		readsDown time.Duration
	}{
		{name: "gc_failed_the_earlier_request", failed: true, answer: func(m *mockAckedGC) {
			m.mu.Lock()
			m.sessionBusy = nil
			m.mu.Unlock()
			m.failHeldRequest(1)
		}},
		{name: "gc_delivered_the_earlier_request", answer: func(m *mockAckedGC) { m.releaseSessionBusy() }},
		{name: "gc_delivered_while_gc_session_reads_fail", answer: func(m *mockAckedGC) { m.releaseSessionBusy() }, readsDown: 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := ackedOrderCity(t)
			gcMock := newOrderGC(t)
			gcMock.mu.Lock()
			gcMock.sessionBusy = make(chan struct{})
			gcMock.busyQueueOnly = true
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"})
			waitAckedIncarnationDrained(t, cityDir)
			sec := time.Now().Unix()
			tsA := fmt.Sprintf("%d.000901", sec)
			tsB := fmt.Sprintf("%d.000902", sec)
			sent := time.Now()
			adapter.sendSignedEvent(t, "EvRW-A-"+tc.name, ackedOrderMention(tsA, "REPLACED_WHILE_WAITING_A"))
			waitAckedUntil(t, 8*time.Second, "gc's accepted request written on line A's row", func() bool {
				e := ackedRouteEntry(t, cityDir, tsA)
				return e != nil && e["accepted_request"] != nil
			})
			adapter.sendSignedEvent(t, "EvRW-B-"+tc.name, ackedOrderDM(tsB, "REPLACED_WHILE_WAITING_B"))
			time.Sleep(700 * time.Millisecond)
			_, before := ackedOrderGot(gcMock, sent, tsA, tsB)
			// The target is replaced while B waits (the harness's drain gate
			// is 5 s), and gc answers on A's request.
			const next = "tok-replaced-next"
			gcMock.mu.Lock()
			gcMock.instanceToken = next
			gcMock.generation = 2
			gcMock.sessionReadsDown = tc.readsDown > 0
			gcMock.mu.Unlock()
			tc.answer(gcMock)
			if tc.readsDown > 0 {
				time.Sleep(tc.readsDown)
				gcMock.mu.Lock()
				gcMock.sessionReadsDown = false
				gcMock.mu.Unlock()
			}
			pollRouteUntil(10*time.Second, func() bool { return len(gcMock.deliveriesOfTS(tsB)) > 0 })
			// Past B's wait bound, so a second copy on its way lands.
			time.Sleep(7 * time.Second)
			got, described := ackedOrderGot(gcMock, sent, tsA, tsB)
			var toNext []ackedDeliveredItem
			for _, d := range got {
				if d.Incarnation == next {
					toNext = append(toNext, d)
				}
			}
			t.Logf("REPLACED-WHILE-WAITING %s | before the replacement the target had received %v | then it received %v | the next incarnation received %v | posts to the own route %v | rows: [A: %s] [B: %s]",
				tc.name, before, described, ackedDeliveredTSSuffixes(toNext), ackedOrderPostedTS(gcMock),
				ackedRouteRow(ackedRouteEntry(t, cityDir, tsA)), ackedRouteRow(ackedRouteEntry(t, cityDir, tsB)))
			if len(before) != 0 {
				t.Errorf("before the replacement the target received %v, want nothing: B waits behind A", before)
			}
			if n := len(gcMock.deliveriesOfTS(tsB)); n != 1 {
				t.Errorf("B reached the target %d time(s), want once", n)
			}
			firstA := -1
			for i, d := range got {
				if d.MessageTS == tsA && firstA < 0 {
					firstA = i
				}
				if d.MessageTS == tsB && (firstA < 0 || firstA > i) {
					t.Errorf("B reached the target ahead of A: %v", described)
				}
			}
			// When the next incarnation is handed A, B comes after it there.
			nextA := -1
			for i, d := range toNext {
				if d.MessageTS == tsA {
					nextA = i
					break
				}
			}
			for i, d := range toNext {
				if d.MessageTS == tsB && nextA > i {
					t.Errorf("the next incarnation received B ahead of A: %v", ackedDeliveredTSSuffixes(toNext))
				}
			}
			if tc.failed {
				if got := strings.Join(ackedDeliveredTSSuffixes(toNext), ","); got != "000901,000902" {
					t.Errorf("the next incarnation received [%s], want [000901,000902]: A then B, once each", got)
				}
			}
		})
	}
}

// A request a restarted adapter resumes keeps, in the line's mention-only
// delivery record, the time gc accepted it (gp-2nw3, read r3 finding 3). A
// listed person's mention in a public room is accepted by gc for the busy
// session; 1.5 s later someone's private DM reaches the session by gc's room
// route; the adapter is killed and restarted while gc holds the mention;
// then the idle boundary. The record carries the request's accepted_at,
// older than the DM, so the pack's reply-current, which takes the newest
// inbound (find_latest_inbound_for_session), picks the private DM and not
// the public room.
func TestAckedDeliveryResumedRecordKeepsTheAcceptedTime(t *testing.T) {
	t.Parallel()
	cityDir := ackedOrderCity(t)
	gcMock := newOrderGC(t)
	gcMock.mu.Lock()
	gcMock.sessionBusy = make(chan struct{})
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	env := map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"}
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, env)
	waitAckedIncarnationDrained(t, cityDir)
	sec := time.Now().Unix()
	tsA := fmt.Sprintf("%d.000921", sec)
	tsDM := fmt.Sprintf("%d.000922", sec)
	adapter.sendSignedEvent(t, "EvRR-1", ackedOrderMention(tsA, "RESUMED_RECORD_MENTION"))
	waitAckedUntil(t, 8*time.Second, "gc's accepted request written on the mention's row", func() bool {
		e := ackedRouteEntry(t, cityDir, tsA)
		return e != nil && e["accepted_request"] != nil
	})
	acceptedAt := ackedRouteAcceptedAt(t, ackedRouteEntry(t, cityDir, tsA))
	time.Sleep(1500 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvRR-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0OTHER001", TS: tsDM, Text: "RESUMED_RECORD_PRIVATE_DM"})
	waitAckedUntil(t, 8*time.Second, "the private DM delivered", func() bool { return len(gcMock.deliveriesOfTS(tsDM)) > 0 })
	dmAt := gcMock.deliveriesOfTS(tsDM)[0].At
	time.Sleep(1500 * time.Millisecond)
	adapter.killSIGKILL(t)
	adapter = startRouteAdapter(t, cityDir, gcMock, slackMock, env)
	time.Sleep(time.Second)
	gcMock.releaseSessionBusy()
	waitAckedUntil(t, 10*time.Second, "the mention acked", func() bool {
		e := ackedRouteEntry(t, cityDir, tsA)
		return e != nil && e["state"] == "acked"
	})
	time.Sleep(time.Second)
	_, body, _ := adapter.getInternal("/mention-only/deliveries?session_id=session-example")
	var doc struct {
		Items []mentionOnlyDelivery `json:"items"`
	}
	_ = json.Unmarshal(body, &doc)
	var rec *mentionOnlyDelivery
	for i := range doc.Items {
		if doc.Items[i].TS == tsA {
			rec = &doc.Items[i]
		}
	}
	if rec == nil {
		t.Fatalf("no mention-only record for the mention after the restart: %s", body)
	}
	facts, _ := json.Marshal(map[string]any{
		"dm_event": map[string]any{"ts": dmAt.UTC().Format(time.RFC3339Nano), "conversation_id": "D0EXAMPLE1"},
		"record":   map[string]any{"channel_id": rec.ChannelID, "ts": rec.TS, "received_at": rec.ReceivedAt.UTC().Format(time.RFC3339Nano), "provisional": rec.Provisional},
	})
	t.Logf("RESUMED-RECORD gc accepted the mention at %s | the private DM reached the session at %s | after the restart the record reads received_at=%s provisional=%v | the session received the mention %d time(s) | FACTS %s",
		acceptedAt.Format("15:04:05.000000"), dmAt.UTC().Format("15:04:05.000000"), rec.ReceivedAt.UTC().Format("15:04:05.000000"), rec.Provisional, len(gcMock.deliveriesOfTS(tsA)), facts)
	if !rec.ReceivedAt.Equal(acceptedAt) {
		t.Errorf("the resumed record's received_at is %s, want the time gc accepted the request, %s", rec.ReceivedAt.UTC().Format(time.RFC3339Nano), acceptedAt.Format(time.RFC3339Nano))
	}
	if !rec.ReceivedAt.Before(dmAt) {
		t.Errorf("the resumed record (%s) is newer than the private DM (%s): reply-current would pick the public room", rec.ReceivedAt.UTC().Format(time.RFC3339Nano), dmAt.UTC().Format(time.RFC3339Nano))
	}
	if rec.Provisional {
		t.Errorf("the record is still provisional after gc reported the mention delivered")
	}
	if n := len(gcMock.deliveriesOfTS(tsA)); n != 1 {
		t.Errorf("the session received the mention %d time(s), want once", n)
	}
}

// A restarted adapter asks gc before it calls a request lost (gp-2nw3, read
// r3 finding 2). gc accepted the line for the busy session, the adapter was
// killed, and gc delivered the line and reported it while the adapter was
// down. The adapter starts again after the request's bound (4 s in the
// child) has passed. It reads gc's stream from the request's own cursor,
// whatever the clock says, finds gc's report and does not post the line
// again. While gc's stream does not answer, it posts nothing and reads again
// on its ladder. When gc answers and has no report (gc restarted and lost
// the request), the line goes again, once. The session receives the line
// once.
func TestAckedDeliveryRestartPastTheBoundAsksGCFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// whileDown is what gc does with the held request while the
		// adapter is down.
		whileDown func(m *mockAckedGC)
		// streamDown is how long gc's events stream does not answer after
		// the restart.
		streamDown time.Duration
		wantPosts  int
	}{
		{name: "gc_answers_at_the_restart", whileDown: func(m *mockAckedGC) { m.releaseSessionBusy() }, wantPosts: 1},
		{name: "gc_stream_unreachable_at_the_restart", whileDown: func(m *mockAckedGC) { m.releaseSessionBusy() }, streamDown: 6 * time.Second, wantPosts: 1},
		{name: "gc_lost_it", whileDown: func(m *mockAckedGC) { m.loseHeldRequests() }, wantPosts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := ackedOrderCity(t)
			gcMock := newOrderGC(t)
			gcMock.mu.Lock()
			gcMock.sessionBusy = make(chan struct{})
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			env := map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s", "TEST_ACKED_GC_REQUEST_BOUND": "4s"}
			adapter1 := startRouteAdapter(t, cityDir, gcMock, slackMock, env)
			waitAckedIncarnationDrained(t, cityDir)
			ts1 := fmt.Sprintf("%d.000911", time.Now().Unix())
			sent := time.Now()
			adapter1.sendSignedEvent(t, "EvPB-"+tc.name, ackedOrderMention(ts1, "PAST_THE_BOUND"))
			waitAckedUntil(t, 8*time.Second, "gc's accepted request written on the row", func() bool {
				e := ackedRouteEntry(t, cityDir, ts1)
				return e != nil && e["accepted_request"] != nil
			})
			acceptedAt := ackedRouteAcceptedAt(t, ackedRouteEntry(t, cityDir, ts1))
			adapter1.killSIGKILL(t)
			tc.whileDown(gcMock)
			if tc.streamDown > 0 {
				gcMock.mu.Lock()
				gcMock.eventsUnavailable = true
				gcMock.mu.Unlock()
			}
			// The adapter starts again 6 s after the accept, past the bound.
			time.Sleep(time.Until(acceptedAt.Add(6 * time.Second)))
			startRouteAdapter(t, cityDir, gcMock, slackMock, env)
			restartedAfter := time.Since(acceptedAt)
			postsWhileDown := -1
			if tc.streamDown > 0 {
				time.Sleep(tc.streamDown)
				postsWhileDown = gcMock.sessionPostCount()
				gcMock.mu.Lock()
				gcMock.eventsUnavailable = false
				gcMock.mu.Unlock()
			}
			acked := pollRouteUntil(20*time.Second, func() bool {
				e := ackedRouteEntry(t, cityDir, ts1)
				return e != nil && e["state"] == "acked"
			})
			time.Sleep(4 * time.Second)
			_, described := ackedOrderGot(gcMock, sent, ts1)
			t.Logf("PAST-THE-BOUND %s | bound 4 s, the adapter restarted %.1fs after the accept | posts while gc's stream did not answer: %d (-1: it answered) | the session received the line %d time(s) %v | posts to the own route=%d | row: %s",
				tc.name, restartedAfter.Seconds(), postsWhileDown, len(described), described, gcMock.sessionPostCount(), ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)))
			if tc.streamDown > 0 && postsWhileDown != 1 {
				t.Errorf("while gc's stream did not answer the own route was posted %d time(s), want 1 (the first post alone): a request gc may have delivered is not posted again", postsWhileDown)
			}
			if n := gcMock.sessionPostCount(); n != tc.wantPosts {
				t.Errorf("the own route was posted %d time(s), want %d", n, tc.wantPosts)
			}
			if len(described) != 1 {
				t.Errorf("the session received the line %d time(s) %v, want once", len(described), described)
			}
			if !acked {
				t.Errorf("the row is %s, want acked", ackedRouteRow(ackedRouteEntry(t, cityDir, ts1)))
			}
		})
	}
}

// The drain reads the target again before each row it hands over (gp-2nw3).
// Two owed DMs, X then Y, wait while the target is stopped; the target
// starts, and the poll's drain posts X. gc holds that post while the target
// is replaced by its next incarnation, then lets it go. The next
// incarnation is mid-turn, so its transcript shows a room-route line only
// as queued and acknowledges nothing. The drain must not go on to post Y
// for the incarnation it read before X: Y reaches the target once, after
// X. (X's own post, made while the first incarnation ran and let go into
// the next, is the at-least-once case of a post gc carries across a
// replacement; it is logged, not asserted.)
func TestAckedDeliveryDrainReadsTheTargetBeforeEachRow(t *testing.T) {
	t.Parallel()
	cityDir := ackedOrderCity(t)
	gcMock := newOrderGC(t)
	gcMock.mu.Lock()
	gcMock.running = false
	gcMock.state = "asleep"
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "1s"})
	sec := time.Now().Unix()
	tsX := fmt.Sprintf("%d.000931", sec)
	tsY := fmt.Sprintf("%d.000932", sec)
	for i, ev := range []slackMessageEvent{ackedOrderDM(tsX, "DRAIN_READS_X"), ackedOrderDM(tsY, "DRAIN_READS_Y")} {
		adapter.sendSignedEvent(t, fmt.Sprintf("EvDR-%d", i+1), ev)
		want := i + 1
		waitAckedUntil(t, 8*time.Second, "the line held pending while the target is stopped", func() bool {
			return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == want
		})
	}
	// The target starts; the drain's first post (X) is held by gc.
	sent := time.Now()
	gcMock.mu.Lock()
	gcMock.drainHoldCh = make(chan struct{})
	gcMock.drainStartedCh = make(chan struct{}, 1)
	gcMock.drainHolding = true
	gcMock.busyQueueOnly = true
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-drain-reads-first"
	gcMock.generation = 2
	gcMock.mu.Unlock()
	select {
	case <-gcMock.drainStartedCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("the drain did not post X within 10 s of the target's start")
	}
	// The target is replaced while gc holds X's post, then gc lets it go.
	const next = "tok-drain-reads-next"
	gcMock.mu.Lock()
	gcMock.instanceToken = next
	gcMock.generation = 3
	gcMock.drainHolding = false
	close(gcMock.drainHoldCh)
	gcMock.mu.Unlock()
	pollRouteUntil(10*time.Second, func() bool { return len(gcMock.deliveriesOfTS(tsY)) > 0 })
	time.Sleep(4 * time.Second)
	got, described := ackedOrderGot(gcMock, sent, tsX, tsY)
	t.Logf("DRAIN-READS the target replaced while gc held the drain's post of X | the target received %v | rows: [X: %s] [Y: %s]",
		described, ackedRouteRow(ackedRouteEntry(t, cityDir, tsX)), ackedRouteRow(ackedRouteEntry(t, cityDir, tsY)))
	if n := len(gcMock.deliveriesOfTS(tsY)); n != 1 {
		t.Errorf("Y reached the target %d time(s), want once", n)
	}
	firstX := -1
	for i, d := range got {
		if d.MessageTS == tsX && firstX < 0 {
			firstX = i
		}
		if d.MessageTS == tsY && (firstX < 0 || firstX > i) {
			t.Errorf("Y reached the target ahead of X: %v", described)
		}
	}
}

// The one rule of whose transcript acknowledges a row (gp-2nw3 round 5, the
// delta gate r4's MAJOR 1): a transcript that shows the row's own hand-off.
// The target's own transcript does, under any name gc gives the target. For
// a row the room's route hands over, the room's channel copy (proof kind
// extmsg) does too, in the transcript of whichever session gc binds the room
// to: that copy is the row's hand-off. Any other copy of the line in another
// session does not: the room audience's copy of a line handed to the target
// by its own route, and a mention-only twin's copy of any line. Acknowledging
// the row on one of those dropped a line the drain still owed the target.
func TestAckedDeliveryTranscriptAcksOnlyTheRowsOwnHandOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		route     string
		session   string
		proofKind string
		want      bool
	}{
		{"session_route/the_room_copy_in_the_rooms_session", ackedRouteSession, "session-other", "extmsg", false},
		{"session_route/a_mention_only_twins_copy", ackedRouteSession, "session-twin", "session", false},
		{"session_route/a_record_naming_no_session", ackedRouteSession, "", "session", false},
		{"session_route/the_targets_own_copy", ackedRouteSession, "session-example", "session", true},
		{"session_route/the_target_by_its_alias", ackedRouteSession, "mayor", "session", true},
		{"session_route/the_target_by_its_session_name", ackedRouteSession, "mayor-example", "session", true},
		{"session_route/the_room_copy_in_the_target", ackedRouteSession, "session-example", "extmsg", true},
		{"room_route/the_room_copy_in_the_rooms_session", ackedRouteRoom, "session-other", "extmsg", true},
		{"room_route/the_room_copy_in_the_target", ackedRouteRoom, "session-example", "extmsg", true},
		{"room_route/a_mention_only_twins_copy", ackedRouteRoom, "session-twin", "session", false},
		{"room_route/the_targets_own_direct_copy", ackedRouteRoom, "session-example", "session", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, err := newAckedDeliveryManager(config{cityPath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			const channel, ts = "C0EXAMPLE1", "1234.5678"
			m.state.Incarnations["session-example"] = &incarnationTrack{
				CanonicalID: "session-example", Alias: "mayor", SessionName: "mayor-example",
				BaseIncarnation: "tok-incarnation-1", EffectiveKey: "tok-incarnation-1", Running: true,
			}
			id := ackedDeliveryID(channel, ts, "")
			m.state.Entries[id] = &ackedDeliveryEntry{
				DeliveryID: id, Channel: channel, MessageTS: ts, SlackSeq: 1, TargetSession: "session-example",
				State: "pending", Route: tc.route, CreatedAt: time.Now().UTC(), ReplayInbound: &externalInboundMessage{},
			}
			ackTranscriptProof(m, channel, ts, tc.session, tc.proofKind)
			if got := m.state.Entries[id].State == "acked"; got != tc.want {
				t.Errorf("a %q transcript showing the line (proof kind %s) acknowledged the target's %q-route row: %t, want %t",
					tc.session, tc.proofKind, tc.route, got, tc.want)
			}
		})
	}
}

// ackTranscriptProof is the ingestion observer's call when it finds a
// journal record's line in session's transcript.
func ackTranscriptProof(m *ackedDeliveryManager, channel, ts, session, proofKind string) {
	m.AckFromTranscript(context.Background(), channel, ts, session, proofKind, &ingestionEvidence{SessionID: session, Kind: "user"})
}

// ackedJournalIngested reports whether the ingestion observer has found the
// line (channel, ts) in session's transcript: the journal holds a record of
// the line for that session marked ingested.
func ackedJournalIngested(t *testing.T, cityDir, channel, ts, session string) bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(cityDir, ".gc", "slack", "inbound-journal", "*.jsonl"))
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			var r inboundJournalRecord
			if json.Unmarshal([]byte(line), &r) != nil {
				continue
			}
			if r.Channel == channel && r.MessageTS == ts && r.Status == "ingested" &&
				(r.CanonicalSessionID == session || slices.Contains(r.TargetSessions, session)) {
				return true
			}
		}
	}
	return false
}

// A line handed to its target by the target's own route reaches the live
// session once when the target is replaced while busy (gp-2nw3 round 5, the
// delta gate r4's MAJOR 1, from the Neon delta read r4's reproduction). gc
// binds the line's room to another session, which gets the room's copy. gc
// accepted line A for the busy target and holds it; line B waits behind A;
// the target is replaced by its next incarnation, busy at once, and gc lets
// A go into the old one. B's waiter leaves B to the drain, and the ingestion
// observer finds the room's copy of B in the other session's transcript. B's
// row stays owed to the target, and once the next incarnation is idle the
// drain hands B to it after A, once. The same for an alias line, and for gc's
// session read failing from before B arrives until the other session has
// shown it (the gate's own sequence).
func TestAckedDeliveryTargetReplacedWhileBusyGetsTheLineOnce(t *testing.T) {
	t.Parallel()
	const next = "tok-replaced-busy"
	mention := func(channel, marker string) func(ts string) slackMessageEvent {
		return func(ts string) slackMessageEvent {
			return slackMessageEvent{Type: "app_mention", ChannelType: "channel", Channel: channel, User: "U0EXAMPLE1", TS: ts, Text: "<@U0BOTSELF> " + marker}
		}
	}
	for _, tc := range []struct {
		name    string
		channel string
		event   func(ts string) slackMessageEvent
		// replaced: A is held for the busy target and the target is
		// replaced while B waits. Otherwise gc's session read fails.
		replaced bool
	}{
		{name: "mention_only_replaced_while_busy", channel: "C0MENTION1", replaced: true, event: mention("C0MENTION1", "REPLACED_BUSY_MENTION_B")},
		{name: "alias_replaced_while_busy", channel: "C0ALIAS1", replaced: true, event: func(ts string) slackMessageEvent {
			return slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0ALIAS1", User: "U0EXAMPLE1", TS: ts, Text: "@helper: REPLACED_BUSY_ALIAS_B"}
		}},
		{name: "mention_only_session_reads_fail", channel: "C0MENTION1", event: mention("C0MENTION1", "READS_FAIL_MENTION_B")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := t.TempDir()
			writeGuaranteedPolicy(t, cityDir, map[string]any{
				"priority_users": []string{"U0EXAMPLE1"},
				"target_session": "session-example",
			})
			writeMentionOnlyBindingsFile(t, cityDir, map[string][]map[string]string{
				"C0MENTION1": {{"session_id": "session-example", "handle": "mayor"}},
				"C0MENTION2": {{"session_id": "session-example", "handle": "mayor"}},
			})
			writeHandleAliasFile(t, cityDir, map[string]string{"helper": "session-example"})
			gcMock := newMockAckedGC(t)
			gcMock.mu.Lock()
			gcMock.noRoute = map[string]bool{"C0MENTION2": true}
			gcMock.roomSession = map[string]string{tc.channel: "session-other"}
			gcMock.sessionAsync = true
			gcMock.mu.Unlock()
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "500ms"})
			waitAckedIncarnationDrained(t, cityDir)
			sec := time.Now().Unix()
			tsA := fmt.Sprintf("%d.000951", sec)
			tsB := fmt.Sprintf("%d.000952", sec)
			if tc.replaced {
				gcMock.mu.Lock()
				gcMock.sessionBusy = make(chan struct{})
				gcMock.mu.Unlock()
				adapter.sendSignedEvent(t, "EvRB5-A-"+tc.name, mention("C0MENTION2", "REPLACED_BUSY_HELD_A")(tsA))
				waitAckedUntil(t, 20*time.Second, "gc's accepted request written on line A's row", func() bool {
					e := ackedRouteEntry(t, cityDir, tsA)
					return e != nil && e["accepted_request"] != nil
				})
			} else {
				gcMock.mu.Lock()
				gcMock.sessionReadsDown = true
				gcMock.mu.Unlock()
			}
			adapter.sendSignedEvent(t, "EvRB5-B-"+tc.name, tc.event(tsB))
			if tc.replaced {
				time.Sleep(700 * time.Millisecond)
				// The target is replaced while B waits, its next incarnation
				// busy at once, and gc lets A go into the old one, unrendered.
				gcMock.mu.Lock()
				oldBusy := gcMock.sessionBusy
				gcMock.instanceToken = next
				gcMock.generation = 2
				gcMock.sessionBusy = make(chan struct{})
				now := time.Now().UTC()
				for i := range gcMock.sessionQueued {
					gcMock.sessionQueued[i].At = now
				}
				gcMock.deliveries = append(gcMock.deliveries, gcMock.sessionQueued...)
				gcMock.sessionQueued, gcMock.sessionQueuedTr, gcMock.sessionQueuedReq = nil, nil, nil
				close(oldBusy)
				gcMock.mu.Unlock()
			}
			waitAckedUntil(t, 25*time.Second, "the observer finding the room's copy of B in the other session", func() bool {
				return ackedJournalIngested(t, cityDir, tc.channel, tsB, "session-other")
			})
			shown := ackedRouteEntry(t, cityDir, tsB)
			if tc.replaced {
				gcMock.releaseSessionBusy()
			} else {
				gcMock.mu.Lock()
				gcMock.sessionReadsDown = false
				gcMock.mu.Unlock()
			}
			pollRouteUntil(20*time.Second, func() bool { return len(gcMock.deliveriesOfTS(tsB)) > 0 })
			// Two more seconds, so a second copy on its way lands.
			time.Sleep(2 * time.Second)
			got := gcMock.deliveriesOfTS(tsB)
			gcMock.mu.Lock()
			other := append([]string(nil), gcMock.roomSessionGot...)
			gcMock.mu.Unlock()
			want := "tok-incarnation-1"
			if tc.replaced {
				want = next
			}
			t.Logf("REPLACED-WHILE-BUSY %s | the other session rendered %d room copy(ies) | B's row once the other session showed B: %s | the target received B %d time(s), incarnations %v (want once, %s) | B's row at the end: %s",
				tc.name, len(other), ackedRouteRow(shown), len(got), ackedOrderIncarnations(got), want, ackedRouteRow(ackedRouteEntry(t, cityDir, tsB)))
			if shown == nil || shown["state"] == "acked" {
				t.Errorf("once the other session showed B, B's row was %s, want still owed to the target", ackedRouteRow(shown))
			}
			if len(got) != 1 {
				t.Errorf("the target received B %d time(s), want once", len(got))
			}
			for _, d := range got {
				if d.Incarnation != want {
					t.Errorf("B reached incarnation %s, want the live one, %s", d.Incarnation, want)
				}
			}
		})
	}
}

// A guaranteed room line the live path leaves to the drain takes the busy
// reaction as a line posted live does (gp-2nw3 round 5, the delta gate r4's
// MAJOR 2, from the Neon delta read r4's reproduction). A thread's root,
// delivered and unanswered, wears the busy reaction (hourglass). A reply in
// that thread for the same target, which takes the reaction over from the
// root, waits behind line A, which gc holds for the busy target; then the
// target is replaced and gc lets A go, so the reply's waiter leaves the
// reply to the drain. The reply gets the reaction and the root's is removed:
// no hourglass is left on the root. (The session's answer clears the reply's
// own, as for a line posted live; this harness's Slack fake serves no
// readback, so /publish here never reaches that step.) The same when gc's
// session read fails as the reply arrives (the gate's own sequence), and
// when the target has stopped, so the reply waits for its next start.
func TestAckedDeliveryLineLeftToTheDrainTakesTheBusyReaction(t *testing.T) {
	t.Parallel()
	const (
		replaced = "replaced_while_busy"
		reads    = "session_reads_fail"
		stopped  = "target_stopped"
	)
	for _, tc := range []struct{ name string }{{replaced}, {reads}, {stopped}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := ackedOrderCity(t)
			gcMock := newOrderGC(t)
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock, map[string]string{
				"BUSY_REACTION":                      "hourglass",
				"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "500ms",
			})
			waitAckedIncarnationDrained(t, cityDir)
			sec := time.Now().Unix()
			tsRoot := fmt.Sprintf("%d.000561", sec)
			tsA := fmt.Sprintf("%d.000562", sec)
			tsReply := fmt.Sprintf("%d.000563", sec)
			adapter.sendSignedEvent(t, "EvBR5-ROOT-"+tc.name, slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: tsRoot, Text: "@mayor: BUSY_REACTION_ROOT"})
			waitAckedUntil(t, 20*time.Second, "the root delivered and given the busy reaction", func() bool {
				return len(gcMock.deliveriesOfTS(tsRoot)) > 0 && slackMock.reactionCalls("reactions.add", tsRoot) > 0
			})
			switch tc.name {
			case replaced:
				gcMock.mu.Lock()
				gcMock.sessionBusy = make(chan struct{})
				gcMock.mu.Unlock()
				adapter.sendSignedEvent(t, "EvBR5-A-"+tc.name, ackedOrderMention(tsA, "BUSY_REACTION_HELD_A"))
				waitAckedUntil(t, 20*time.Second, "gc's accepted request written on line A's row", func() bool {
					e := ackedRouteEntry(t, cityDir, tsA)
					return e != nil && e["accepted_request"] != nil
				})
			case reads:
				gcMock.mu.Lock()
				gcMock.sessionReadsDown = true
				gcMock.mu.Unlock()
			case stopped:
				gcMock.mu.Lock()
				gcMock.running = false
				gcMock.state = "asleep"
				gcMock.mu.Unlock()
			}
			adapter.sendSignedEvent(t, "EvBR5-REPLY-"+tc.name, slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: tsReply, ThreadTS: tsRoot, Text: "@mayor: BUSY_REACTION_REPLY"})
			time.Sleep(700 * time.Millisecond)
			gcMock.mu.Lock()
			switch tc.name {
			case replaced:
				gcMock.instanceToken = "tok-replaced-busy-reaction"
				gcMock.generation = 2
			case reads:
				gcMock.sessionReadsDown = false
			case stopped:
				gcMock.running = true
				gcMock.state = "awake"
				gcMock.instanceToken = "tok-started-busy-reaction"
				gcMock.generation = 2
			}
			gcMock.mu.Unlock()
			if tc.name == replaced {
				gcMock.releaseSessionBusy()
			}
			waitAckedUntil(t, 20*time.Second, "the drain delivering the reply", func() bool {
				return len(gcMock.deliveriesOfTS(tsReply)) > 0
			})
			pollRouteUntil(10*time.Second, func() bool {
				return slackMock.reactionCalls("reactions.add", tsReply) > 0 && slackMock.reactionCalls("reactions.remove", tsRoot) > 0
			})
			// One more second, so a second call on its way lands.
			time.Sleep(time.Second)
			rootAdd, rootRemove := slackMock.reactionCalls("reactions.add", tsRoot), slackMock.reactionCalls("reactions.remove", tsRoot)
			replyAdd, replyRemove := slackMock.reactionCalls("reactions.add", tsReply), slackMock.reactionCalls("reactions.remove", tsReply)
			t.Logf("BUSY-REACTION %s | the reply reached the target %d time(s) | root: %d add, %d remove (want 1 and 1) | reply: %d add, %d remove (want 1 and 0)",
				tc.name, len(gcMock.deliveriesOfTS(tsReply)), rootAdd, rootRemove, replyAdd, replyRemove)
			if replyAdd != 1 {
				t.Errorf("the reply left to the drain got %d busy reaction(s), want 1: the reaction follows the line", replyAdd)
			}
			if rootAdd != 1 || rootRemove != 1 {
				t.Errorf("the root it took the reaction over from: %d add, %d remove, want 1 and 1: no hourglass is left on it", rootAdd, rootRemove)
			}
			if replyRemove != 0 {
				t.Errorf("the reply's reaction was removed %d time(s) before the session answered, want 0", replyRemove)
			}
		})
	}
}
