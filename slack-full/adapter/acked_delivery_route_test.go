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
// direct one by its own route with its tag. (A direct line sent while the
// target is stopped is acked by the other session's rendering of the room's
// copy: 159's G1, parked. So the target starts before the direct line here.)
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
