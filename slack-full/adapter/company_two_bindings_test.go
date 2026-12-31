package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// company_two_bindings_test.go: the session of an agent that the roster lacks can get
// an untagged reply on two roads, from the gateway by the agent's direct-message
// binding, and from the mention-only lane. It gets the reply once.

// twoBindingsHarness is unlistedRileyHarness in which riley's session, bound for direct
// messages under its name, is registered mention-only in the room under its id. gone:
// gc knows no session under that id any more. Every look takes ten seconds.
func twoBindingsHarness(t *testing.T, gc *fakeGC, withAmbient, gone bool) *companyHarness {
	t.Helper()
	h, connect := unlistedRileyHarness(t, gc.server.URL, withAmbient)
	connect()
	h.useInProcess(gc)
	client := gc.inProcess()
	if there := client.Transport; gone {
		client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/session/gc-riley") {
				return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Request: r,
					Body: io.NopCloser(strings.NewReader(`{"code":"session-not-found","detail":"not found"}`))}, nil
			}
			return there.RoundTrip(r)
		})
	}
	forward := gcForwardClient
	gcForwardClient = client
	t.Cleanup(func() { gcForwardClient = forward })
	withMentionOnlyLane(t, h, mentionOnlyBinding{SessionID: "gc-riley", SessionName: "riley-main", Handle: "riley"})
	h.gw.cfg.mentionOnlyOrder = &mentionOnlyOrder{}
	h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
		time.Sleep(10 * time.Second)
		return map[string]bool{botRiley: true}, true
	}
	return h
}

// arrivals counts the lines that each session has got, by either road.
func arrivals(gc *fakeGC) (ollie, riley int) {
	for _, c := range gc.sessionCalls() {
		switch {
		case strings.Contains(c.path, "/session/riley-main/"), strings.Contains(c.path, "/session/gc-riley/"):
			riley++
		case strings.Contains(c.path, "/session/ollie-main/"):
			ollie++
		}
	}
	return ollie, riley
}

// sweepsFor lets d pass with the sweeps that come in that time.
func (h *companyHarness) sweepsFor(d time.Duration) {
	ctx, stop := context.WithTimeout(context.Background(), d)
	defer stop()
	h.gw.runSweep(ctx)
	h.wait()
}

// The roster lacks riley, and riley's session has two bindings. It has written in the
// thread, so an untagged reply has two roads to it, and comes by one.
func TestQuickReplyReachesASessionWithTwoBindingsOnce(t *testing.T) {
	const (
		root  = "1700000001.170000"
		post  = "1700000002.170000"
		reply = "1700000003.170000"
	)
	for _, withAmbient := range []bool{false, true} {
		name := "nobody else reads"
		if withAmbient {
			name = "a configured reader"
		}
		for _, tc := range []struct {
			name     string
			after    time.Duration // when the reply is written; the look takes ten seconds
			gone     bool          // gc knows no session under the id that the lane has
			noThread bool          // the lane does not know that the session wrote here
			laneOut  bool          // the lane runs only when Slack sends the reply again
			absent   bool          // the member list lacks riley
			mute     bool          // Slack never says who wrote the post
		}{
			{name: "during the look", after: time.Second},
			{name: "after the look", after: 20 * time.Second},
			{name: "the session of the lane is gone, during the look", after: time.Second, gone: true},
			{name: "the session of the lane is gone, after the look", after: 20 * time.Second, gone: true},
			{name: "the lane has no part in it", after: time.Second, noThread: true},
			{name: "the lane comes after the gateway", after: time.Second, laneOut: true},
			{name: "the gateway does not wake the agent", after: time.Second, absent: true},
			{name: "the wait for the post comes to its end", after: time.Second, mute: true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				gc := newFakeGC(t)
				synctest.Test(t, func(t *testing.T) {
					h := twoBindingsHarness(t, gc, withAmbient, tc.gone)
					if !tc.noThread {
						h.gw.cfg.ownThreads.record(testChannelID, root, "gc-riley")
					}
					if tc.absent {
						h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) { return map[string]bool{}, true }
					}
					if tc.mute {
						h.gw.authors = fakeAuthorResolver{transient: map[string]bool{"B0RILEY": true}}
					}
					if tc.laneOut {
						h.gw.mentionOnlyLaneStart = func() bool { return false }
					}
					admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
					time.Sleep(tc.after)
					synctest.Wait()
					ev := replyIn(root, reply, "any update?")
					admitCompanyRoomMessage(t, h, ev)
					h.sweepsFor(6*time.Minute + time.Second)
					if tc.laneOut { // and the adapter has begun anew, so that only the receipt knows
						h.gw.mentionOnlyLaneStart = nil
						h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
						admitCompanyRoomMessage(t, h, ev)
						h.wait()
					}
					if ollie, riley := arrivals(gc); riley != 1 || ollie != len(readersOf(withAmbient)) {
						t.Errorf("the reply arrived %d times at riley and %d times at ollie, want once and %d times", riley, ollie, len(readersOf(withAmbient)))
					}
					if holds, _ := h.gw.cfg.mentionOnlyOrder.older("gc-riley", "1700000009.170000"); holds {
						t.Error("a newer line of the session waits for this one, which is done")
					}
				})
			})
		}
	}
}

// The adapter stops while the lane lets the gateway go first. The line is posted by
// neither, is kept as one that nobody posted, and comes once after the next start.
func TestTwoRoadsAndAStop(t *testing.T) {
	const (
		root  = "1700000001.190000"
		post  = "1700000002.190000"
		reply = "1700000003.190000"
	)
	gc := newFakeGC(t)
	synctest.Test(t, func(t *testing.T) {
		h := twoBindingsHarness(t, gc, false, false)
		h.gw.cfg.ownThreads.record(testChannelID, root, "gc-riley")
		h.gw.cfg.draining = &atomic.Bool{}
		admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
		time.Sleep(time.Second)
		synctest.Wait()
		admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
		time.Sleep(time.Second)
		h.gw.cfg.draining.Store(true)
		h.wait()
		_, r := h.turns(t, reply)
		if _, riley := arrivals(gc); riley != 0 || len(r.MentionOnlyPending) != 1 || !r.MentionOnlyPending[0].NotThere {
			t.Fatalf("at the stop riley has %d lines, and the receipt keeps %+v; want none, and one that nobody posted", riley, r.MentionOnlyPending)
		}
		if err := h.gw.commitReceipt(r, func(cur *IngressReceipt) { cur.MentionOnlyPending[0].Run = "an earlier run" }); err != nil {
			t.Fatal(err)
		}
		h.gw.cfg.draining.Store(false)
		h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
		replays, err := h.gw.readLastRun(h.gw.recoverPending)
		if err != nil {
			t.Fatal(err)
		}
		h.gw.replayMentionOnly(replays)
		h.sweepsFor(3 * time.Minute)
		_, r = h.turns(t, reply)
		if _, riley := arrivals(gc); riley != 1 || len(r.MentionOnlyPending) != 0 {
			t.Errorf("after the start riley has %d lines, and the receipt keeps %+v; want one line and nothing kept", riley, r.MentionOnlyPending)
		}
	})
}

// The gateway gave the line, and the lane had it on record from an earlier run. The lane
// posts nothing, and leaves nothing on record that a newer line or a start would find.
func TestLaneIsDoneWithALineThatTheGatewayGave(t *testing.T) {
	const ts = "1700000001.195000"
	gc := newFakeGC(t)
	h := twoBindingsHarness(t, gc, false, false)
	r := &IngressReceipt{Origin: roomOrigin(ts), Status: ingressStatusDelivered,
		Targets:            map[string]TargetDelivery{companyBoundTargetKeyPrefix + "riley-main": {Session: "riley-main", Status: companyTargetDelivered}},
		MentionOnlyPending: []MentionOnlyPendingTarget{{SessionID: "gc-riley", Run: "an earlier run"}}}
	if _, _, err := h.receipts.Admit(r); err != nil {
		t.Fatal(err)
	}
	h.gw.cfg.mentionOnlyOrder.set("gc-riley", ts, true) // as the start does
	targets := []mentionOnlyTarget{{binding: h.gw.cfg.mentionOnly.ForChannel(testChannelID)[0], reason: mentionOnlyReasonBotMention}}
	h.gw.runMentionOnlyTargets(r.Origin, humanMessage(ts, "any update?"), "", targets, false)
	_, r = h.turns(t, ts)
	holds, _ := h.gw.cfg.mentionOnlyOrder.older("gc-riley", "1700000009.195000")
	if _, riley := arrivals(gc); riley != 0 || holds || len(r.MentionOnlyPending) != 0 {
		t.Errorf("riley got %d lines, a newer line waits: %t, on record: %+v; want none, false and nothing", riley, holds, r.MentionOnlyPending)
	}
}

// Who has the claim of a line for riley's session has the line.
func TestGatewayTakesALineFromTheLane(t *testing.T) {
	origin := roomOrigin("1700000001.200000")
	claim := mentionOnlyDeliveryClaimKey("gc-riley", origin.ChannelID, origin.TS)
	for _, tc := range []struct {
		name   string
		change func(h *companyHarness, r *IngressReceipt)
		ours   bool
	}{
		{name: "nobody has it", ours: true, change: func(*companyHarness, *IngressReceipt) {}},
		{name: "the lane is posting it", change: func(h *companyHarness, _ *IngressReceipt) { h.gw.cfg.channelClaims.begin(claim) }},
		{name: "the lane has posted it", change: func(_ *companyHarness, r *IngressReceipt) { r.MentionOnlyDelivered = []string{"riley-main"} }},
		{name: "an earlier run may have posted it", change: func(_ *companyHarness, r *IngressReceipt) {
			r.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "riley-main", Run: "an earlier run"}}
		}},
		{name: "an earlier run did not post it", ours: true, change: func(_ *companyHarness, r *IngressReceipt) {
			r.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "riley-main", Run: "an earlier run", NotThere: true}}
		}},
		{name: "this run left it", ours: true, change: func(_ *companyHarness, r *IngressReceipt) {
			r.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "riley-main", Run: adapterRun}}
		}},
		{name: "the seat's session is one of another city", ours: true, change: func(h *companyHarness, _ *IngressReceipt) {
			h.gw.cfg.channelClaims.begin(claim)
			h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-main", City: "two"}}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := twoBindingsHarness(t, newFakeGC(t), false, false)
			dir := h.gw.dirStore.Snapshot()
			room, _ := dir.RoomByChannel(testTeamID, testChannelID)
			riley, _ := dir.AgentByName("riley")
			r := &IngressReceipt{Origin: origin}
			tc.change(h, r)
			wakes := []WakeTarget{{Agent: *riley}}
			kept, settle := h.gw.takeFromMentionOnly(r, room, wakes)
			if len(kept) == 1 != tc.ours {
				t.Fatalf("the gateway has %d wakes, want the line its own: %t", len(kept), tc.ours)
			}
			if !tc.ours || tc.name != "nobody has it" {
				return
			}
			settle(false) // the targets could not be written
			if kept, settle = h.gw.takeFromMentionOnly(r, room, wakes); len(kept) != 1 {
				t.Fatal("the claim that the gateway gave back is not free")
			}
			settle(true)
			settle(false) // the worker's way out undoes nothing
			if !h.gw.cfg.channelClaims.committed(claim) {
				t.Error("the line has its targets, and its claim is not closed")
			}
		})
	}
}
