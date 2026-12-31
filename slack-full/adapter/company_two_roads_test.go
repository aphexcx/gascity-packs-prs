package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// company_two_roads_test.go: two roads can lead one line to a seat that the
// roster lacks: the gateway's, because Slack has the seat in the channel, and the
// mention-only lane's, because its session is registered for the switchboard's tag
// there. The session gets the line once.

// newTwoRoadsRoom is a room whose roster has ollie alone. Riley is in the channel,
// bound for direct messages, and its session is registered mention-only.
func newTwoRoadsRoom(t *testing.T) *outsideRoom {
	t.Helper()
	r := newLiveMemberRoom(t, map[string]bool{botRiley: true})
	withMentionOnlyLane(t, r.companyHarness, mentionOnlyBinding{SessionID: "gc-riley", SessionName: "riley-main", Handle: "riley"})
	logs, restore := captureLog(t)
	t.Cleanup(restore)
	r.logs = logs
	return r
}

// lineForThree tags a member, the seat that the roster lacks, and the switchboard.
func lineForThree(ts string) slackMessageEvent {
	return humanMessage(ts, "<@"+botOllie+"> <@"+botRiley+"> <@"+companyMOBotUserID+"> look")
}

// wantOnce asserts that the sessions of ollie and of riley have got n lines each.
func (r *outsideRoom) wantOnce(n int) {
	r.t.Helper()
	r.wait()
	ollie, riley := 0, 0
	for _, c := range r.gc.sessionCalls() {
		switch {
		case strings.Contains(c.path, "/session/ollie-main/"):
			ollie++
		case strings.Contains(c.path, "/session/riley-main/"), strings.Contains(c.path, "/session/gc-riley/"):
			riley++
		}
	}
	if ollie != n || riley != n {
		r.t.Fatalf("lines at ollie = %d, at riley = %d, want %d each:\n%s", ollie, riley, n, r.logs())
	}
}

// restart forgets what the process knew, and keeps the receipts.
func (r *outsideRoom) restart() {
	r.gw.mentionOnlyLaneStart = nil
	r.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
	r.gw.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
}

func TestLineWithTwoRoadsReachesASessionOnce(t *testing.T) {
	ev := lineForThree(limitTS(0))
	t.Run("side by side", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		for n := range 10 {
			ev := lineForThree(limitTS(n))
			admitCompanyRoomMessage(t, r.companyHarness, ev)
			admitCompanyRoomAppMention(t, r.companyHarness, ev)
			r.wantOnce(n + 1)
		}
	})
	t.Run("the lane first", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		admitCompanyRoomAppMention(t, r.companyHarness, ev)
		r.wait()
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		if got := r.receipt(ev.TS); len(got.Targets) != 1 || len(got.MentionOnlyDelivered) != 1 {
			t.Errorf("targets=%+v mention-only=%v, want ollie's alone and riley's session", got.Targets, got.MentionOnlyDelivered)
		}
	})
	t.Run("the lane first, and a restart", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		for range cap(r.gw.cfg.dispatchSem) { // the gateway has no turn before the restart
			r.gw.cfg.dispatchSem <- struct{}{}
		}
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wait()
		for range cap(r.gw.cfg.dispatchSem) {
			<-r.gw.cfg.dispatchSem
		}
		if got := r.receipt(ev.TS); got.Status != ingressStatusReceived || len(got.MentionOnlyDelivered) != 1 {
			t.Fatalf("status=%s mention-only=%v, want the lane's line alone delivered", got.Status, got.MentionOnlyDelivered)
		}
		r.restart()
		r.gw.deliverReceipt(limitOrigin(ev.TS))
		r.wantOnce(1)
	})
	// The run before may have posted the line that it left open. The lane looks for
	// it before it posts again; the gateway would not.
	t.Run("the lane has it open from before a restart", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		got := &IngressReceipt{Origin: limitOrigin(ev.TS), Status: ingressStatusReceived,
			MentionOnlyPending: []MentionOnlyPendingTarget{{SessionID: "riley-main", Run: "an earlier run"}}}
		got.Event, _ = json.Marshal(ev)
		if _, _, err := r.receipts.Admit(got); err != nil {
			t.Fatal(err)
		}
		r.gw.deliverReceipt(got.Origin)
		r.wait()
		if calls := r.gc.sessionCalls(); len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie-main/") {
			t.Errorf("posts = %+v, want ollie's alone", calls)
		}
	})
	t.Run("the gateway first", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.mentionOnlyLaneStart = func() bool { return false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		r.gw.mentionOnlyLaneStart = nil
		admitCompanyRoomAppMention(t, r.companyHarness, ev)
		r.wantOnce(1)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		if got := r.receipt(ev.TS); len(got.Targets) != 2 || len(got.MentionOnlyPending) != 0 || got.MentionOnlyLane != nil {
			t.Errorf("targets=%+v pending=%+v lane=%+v, want two targets and nothing left for the lane", got.Targets, got.MentionOnlyPending, got.MentionOnlyLane)
		}
	})
	t.Run("the gateway first, and a restart", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.mentionOnlyLaneStart = func() bool { return false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
		r.restart()
		r.gw.replayMentionOnlyPending()
		r.wantOnce(1)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	// Without the switchboard's tag the lane has nothing to do, and without the
	// seat in the channel the gateway has not.
	t.Run("one road alone", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		admitCompanyRoomMessage(t, r.companyHarness, humanMessage(ev.TS, "<@"+botOllie+"> <@"+botRiley+"> look"))
		r.wantOnce(1)
		r = newTwoRoadsRoom(t)
		r.gw.channelMembersProbe = func(string) (map[string]bool, bool) { return nil, false }
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	t.Run("a line in a thread where the session wrote", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.cfg.ownThreads.record(testChannelID, limitTS(90), "gc-riley")
		ev := humanMessage(limitTS(91), "<@"+botOllie+"> <@"+botRiley+"> and now?")
		ev.ThreadTS = limitTS(90)
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wantOnce(1)
	})
	// A session of that name in another city is another session.
	t.Run("the seat is in another city", func(t *testing.T) {
		r := newTwoRoadsRoom(t)
		r.gw.cfg.companyCityAPIs = map[string]string{"two": r.gc.server.URL}
		r.gw.dmBindStore = loadDMBindingsStore(t, r.companyHarness, dmBindingsFile{
			SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-main", City: "two"}},
		})
		admitCompanyRoomMessage(t, r.companyHarness, ev)
		r.wait()
		var paths []string
		for _, c := range r.gc.sessionCalls() {
			if !strings.Contains(c.path, "ollie") {
				paths = append(paths, c.path)
			}
		}
		if len(paths) != 2 || paths[0] == paths[1] {
			t.Errorf("posts = %v, want one in each city", paths)
		}
	})
}

// TestClaimTheGatewayGivesBackIsTheLanes: the gateway takes the claim of the line
// and cannot write its targets. The lane finds the claim free, and not after the
// gateway has written them.
func TestClaimTheGatewayGivesBackIsTheLanes(t *testing.T) {
	for _, ours := range []bool{false, true} {
		r := newTwoRoadsRoom(t)
		dir := r.gw.dirStore.Snapshot()
		room, _ := dir.RoomByChannel(testTeamID, testChannelID)
		riley, _ := dir.AgentByName("riley")
		receipt := &IngressReceipt{Origin: limitOrigin(limitTS(0))}
		kept, settle := r.gw.takeFromMentionOnly(receipt, room, []WakeTarget{{Agent: *riley}})
		if len(kept) != 1 {
			t.Fatalf("kept = %+v, want riley's wake", kept)
		}
		settle(ours)
		settle(false) // the way out of the worker, which must undo nothing
		if again, _ := r.gw.takeFromMentionOnly(receipt, room, kept); (len(again) == 1) == ours {
			t.Errorf("ours=%t: the claim is free = %t", ours, len(again) == 1)
		}
	}
}
