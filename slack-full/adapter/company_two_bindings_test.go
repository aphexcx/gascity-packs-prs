package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// company_two_bindings_test.go: an untagged reply has two roads to the session of an
// agent that the roster lacks: from the gateway by the agent's direct-message binding,
// and from the mention-only lane. It may come by both. What these tests forbid is that
// one road stops the other and the reply comes by neither.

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
// thread, so an untagged reply has two roads to it. One of them can be closed, and then
// the other brings the reply.
func TestReplyReachesASessionWithTwoBindings(t *testing.T) {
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
			absent   bool          // the member list lacks riley
			mute     bool          // Slack never says who wrote the post
		}{
			{name: "during the look", after: time.Second},
			{name: "after the look", after: 20 * time.Second},
			{name: "the session of the lane is gone, during the look", after: time.Second, gone: true},
			{name: "the session of the lane is gone, after the look", after: 20 * time.Second, gone: true},
			{name: "the lane has no part in it", after: time.Second, noThread: true},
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
					admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
					time.Sleep(tc.after)
					synctest.Wait()
					admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
					h.sweepsFor(6*time.Minute + time.Second)
					if ollie, riley := arrivals(gc); riley == 0 || ollie != len(readersOf(withAmbient)) {
						t.Errorf("the reply arrived %d times at riley and %d times at ollie, want it at riley and %d times at ollie", riley, ollie, len(readersOf(withAmbient)))
					}
					if holds, _ := h.gw.cfg.mentionOnlyOrder.older("gc-riley", "1700000009.170000"); holds {
						t.Error("a newer line of the session waits for this one, which is done")
					}
				})
			})
		}
	}
}

// The room's configured reader runs in another gc city, in a session that has the name
// of riley's. They are two sessions, and each gets the reply.
func TestSameSessionNameInTwoCities(t *testing.T) {
	const (
		root  = "1700000001.180000"
		post  = "1700000002.180000"
		reply = "1700000003.180000"
	)
	for name, after := range map[string]time.Duration{"during the look": time.Second, "after the look": 20 * time.Second} {
		t.Run(name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h := twoBindingsHarness(t, gc, true, false)
				bf := baseBindingsFile()
				bf.Bindings = []CompanyBinding{{Room: bf.Bindings[0].Room, Agent: "ollie", Session: "riley-main", City: "two"}}
				if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := h.bindStore.Load(h.bindPath, h.dirStore.Snapshot()); err != nil {
					t.Fatal(err)
				}
				h.gw.cfg.companyCityAPIs = map[string]string{"two": gc.server.URL}
				h.gw.cfg.ownThreads.record(testChannelID, root, "gc-riley")
				admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
				time.Sleep(after)
				synctest.Wait()
				admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
				h.sweepsFor(3 * time.Minute)
				there, here := 0, 0
				for _, c := range gc.sessionCalls() {
					if strings.Contains(c.path, "/city/two/session/riley-main/") {
						there++
					} else {
						here++
					}
				}
				if there != 1 || here == 0 {
					t.Errorf("the reply arrived %d times in the other city and %d times in this one, want once there and here too", there, here)
				}
			})
		})
	}
}

// The session that the lane has is gone, and the look that finds riley in the room takes
// longer than any wait of the lane. The reply comes to the session that riley runs now.
func TestLaneWhoseSessionIsGoneStopsNobody(t *testing.T) {
	const (
		root  = "1700000001.185000"
		post  = "1700000002.185000"
		reply = "1700000003.185000"
	)
	gc := newFakeGC(t)
	synctest.Test(t, func(t *testing.T) {
		h := twoBindingsHarness(t, gc, false, true)
		h.gw.cfg.ownThreads.record(testChannelID, root, "gc-riley")
		admitCompanyRoomMessage(t, h, rileyThreadPost(post, root, "on it"))
		h.wait()
		time.Sleep(companyChannelMembersTTL) // the list from the post's look is too old now
		h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
			time.Sleep(40 * time.Second)
			return map[string]bool{botRiley: true}, true
		}
		admitCompanyRoomMessage(t, h, replyIn(root, reply, "any update?"))
		h.sweepsFor(3 * time.Minute)
		_, r := h.turns(t, reply)
		if _, riley := arrivals(gc); riley == 0 {
			t.Errorf("the reply did not arrive (%s %s)", r.Status, r.Reason)
		}
	})
}
