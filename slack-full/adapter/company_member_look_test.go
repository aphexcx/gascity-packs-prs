package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// company_member_look_test.go: what goes on beside a look at Slack's member list
// that takes long. A line in another channel needs a place to work in, a second look
// at the same channel can end first, and a person can answer a post before the look
// for that post has ended. All of it runs on a test clock.

// inProcess serves the fake gc without a socket: one would stop the test clock.
func (f *fakeGC) inProcess() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body == nil {
			r.Body = http.NoBody
		}
		w := httptest.NewRecorder()
		f.server.Config.Handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}
}

// useInProcess sends everything that the gateway tells gc through gc's handler.
func (h *companyHarness) useInProcess(gc *fakeGC) {
	client := gc.inProcess()
	h.gw.deliverClient, h.gw.postClient, h.gw.eventClient = client, client, client
}

// slowMemberList is Slack with a member list of many good pages, each of which takes
// a while. Riley's bot stands on the last one.
func slowMemberList(t *testing.T, pages int, each time.Duration) *http.Client {
	return &http.Client{Timeout: companyDeliverTimeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/conversations.members") {
			t.Errorf("unexpected Slack call %s", r.URL.Path)
		}
		select {
		case <-time.After(each):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		body := fmt.Sprintf(`{"ok":true,"members":["U0OTHER%02d"],"response_metadata":{"next_cursor":"%d"}}`, page, page+1)
		if page == pages-1 {
			body = `{"ok":true,"members":["` + botRiley + `"]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
}

// onePlaceHarness is unlistedRileyHarness with one place for work, and the way for a
// person's line in an ordinary channel of the same adapter.
func onePlaceHarness(t *testing.T, gc *fakeGC, withAmbient bool) (h *companyHarness, elsewhere func(ts string)) {
	t.Helper()
	h, connect := unlistedRileyHarness(t, gc.server.URL, withAmbient)
	h.reopen(t, gc.server.URL, 1)
	connect()
	h.useInProcess(gc)
	forward := gcForwardClient
	gcForwardClient = gc.inProcess()
	t.Cleanup(func() { gcForwardClient = forward })

	cfg := h.gw.cfg
	cfg.slackSigningKey, cfg.companyGateway, cfg.eventWG = "test-signing-secret", h.gw, &sync.WaitGroup{}
	handler := handleSlackEvents(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil)
	return h, func(ts string) {
		t.Helper()
		event, _ := json.Marshal(slackMessageEvent{Type: "message", User: "Uhuman", Channel: "C0OTHER", TS: ts, Text: "hello"})
		body, _ := json.Marshal(slackEventEnvelope{Type: "event_callback", TeamID: testTeamID, EventID: "Ev-" + ts, Event: event})
		before, begun := gc.inboundCalls(), time.Now()
		w := httptest.NewRecorder()
		handler(w, signedSlackEventRequest(t, cfg.slackSigningKey, body))
		cfg.eventWG.Wait()
		if got := gc.inboundCalls() - before; got != 1 || w.Code != http.StatusOK {
			t.Errorf("the line in the other channel was answered %d and arrived %d times, want 200 and once", w.Code, got)
		}
		if took := time.Since(begun); took > time.Second {
			t.Errorf("the line in the other channel waited %s", took)
		}
	}
}

// turns are the agents that a message has woken, with the kind of each wake.
func (h *companyHarness) turns(t *testing.T, ts string) (woken []string, r *IngressReceipt) {
	t.Helper()
	r, err := h.receipts.Get(roomOrigin(ts))
	if err != nil || r == nil {
		t.Fatalf("missing receipt of %s: %v", ts, err)
	}
	for _, td := range r.Targets {
		if td.Status == companyTargetDelivered {
			woken = append(woken, td.Agent+" "+td.Kind)
		}
	}
	slices.Sort(woken)
	return woken, r
}

// With one place for all work, a line that a person writes in another channel
// arrives while the adapter reads a long member list, whatever that look is for.
func TestLongMemberListLeavesThePlaceToOtherLines(t *testing.T) {
	const root = "1700000000.070000"
	for _, tc := range []struct {
		name                          string
		tag, post, chain, withAmbient bool
		at                            time.Duration // when the other line is written
		want                          []string
	}{
		{name: "a tag", tag: true, at: 18 * time.Second, want: []string{"riley " + wakeKindTargeted}},
		{name: "a tag that a replay chain delivers", tag: true, chain: true, at: 18 * time.Second, want: []string{"riley " + wakeKindTargeted}},
		{name: "a lone participant", at: 18 * time.Second, want: []string{"riley " + wakeKindThreadAmbient}},
		{name: "a participant beside a configured reader", withAmbient: true, at: 10 * time.Second, want: []string{"ollie " + wakeKindAmbient}},
		{name: "the agent's own post", post: true, at: 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, elsewhere := onePlaceHarness(t, gc, tc.withAmbient)
				h.gw.slackToken, h.gw.slackClient = "test-token", slowMemberList(t, 20, time.Second)

				msg := humanMessage(root, driftMention(botRiley))
				if !tc.tag {
					msg = rileyThreadPost("1700000001.070000", root, "on it")
				}
				if !tc.tag && !tc.post {
					admitCompanyRoomMessage(t, h, msg)
					h.wait()
					msg = humanMessage("1700000002.070000", "any update?")
					msg.ThreadTS = root
				}
				if tc.chain {
					h.gw.cfg.dispatchSem <- struct{}{} // the message finds no place at first
				}
				admitCompanyRoomMessage(t, h, msg)
				if tc.chain {
					<-h.gw.cfg.dispatchSem
					h.gw.triggerChain(replayChain{Origins: []ReceiptOrigin{roomOrigin(msg.TS)}})
				}
				time.Sleep(tc.at)
				synctest.Wait()
				if _, r := h.turns(t, msg.TS); isTerminalStatus(r.Status) {
					t.Fatalf("the look has ended before the other line is written: %s", r.Status)
				}
				elsewhere("1700000009.070000")

				h.wait()
				got, r := h.turns(t, msg.TS)
				if !slices.Equal(got, tc.want) {
					t.Errorf("turns = %v (%s %s), want %v", got, r.Status, r.Reason, tc.want)
				}
				calls := len(gc.sessionCalls())
				h.gw.sweepOnce()
				h.wait()
				if after := len(gc.sessionCalls()); calls != len(tc.want) || after != calls {
					t.Errorf("%d session calls, and %d after a sweep, want %d", calls, after, len(tc.want))
				}
			})
		})
	}
}

// The looks have as many places of their own as the adapter has for all work. A
// message whose look finds none keeps its receipt, and a sweep brings its turn.
func TestLooksAtMemberListsAreBounded(t *testing.T) {
	gc := newFakeGC(t)
	synctest.Test(t, func(t *testing.T) {
		h, elsewhere := onePlaceHarness(t, gc, false)
		var mu sync.Mutex
		running, most, looks := 0, 0, 0
		h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
			mu.Lock()
			running, looks = running+1, looks+1
			most = max(most, running)
			mu.Unlock()
			time.Sleep(20 * time.Second)
			mu.Lock()
			running--
			mu.Unlock()
			return map[string]bool{botRiley: true}, true
		}
		tags := []string{"1700000000.080000", "1700000001.080000", "1700000002.080000"}
		for _, ts := range tags {
			admitCompanyRoomMessage(t, h, humanMessage(ts, driftMention(botRiley)))
			time.Sleep(time.Second)
			synctest.Wait()
		}
		elsewhere("1700000009.080000")
		h.wait()
		if most != 1 {
			t.Errorf("%d looks at once, want 1", most)
		}
		for _, ts := range tags[1:] {
			if got, r := h.turns(t, ts); r.Status != ingressStatusReceived {
				t.Errorf("%s has %s %v before a sweep, want it kept as it came", ts, r.Status, got)
			}
		}
		for range tags[1:] { // one place, so one of them with each sweep
			h.gw.sweepOnce()
			h.wait()
		}
		for _, ts := range tags {
			if got, r := h.turns(t, ts); !slices.Equal(got, []string{"riley " + wakeKindTargeted}) {
				t.Errorf("turns of %s = %v (%s %s), want riley's", ts, got, r.Status, r.Reason)
			}
		}
		if calls := gc.sessionCalls(); len(calls) != len(tags) || looks != 1 {
			t.Errorf("%d session calls after %d looks, want %d after 1", len(calls), looks, len(tags))
		}
	})
}

// Two looks at one channel at once: the one that began first ends last, with a list
// from before riley came in. The newer list stays, for five minutes from its start.
func TestNewerMemberListStays(t *testing.T) {
	gc := newFakeGC(t)
	synctest.Test(t, func(t *testing.T) {
		h, connect := unlistedRileyHarness(t, gc.server.URL, false)
		connect()
		h.useInProcess(gc)
		looks := 0
		h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
			looks++ // no two looks begin at the same moment
			if looks == 1 {
				time.Sleep(10 * time.Second)
				return map[string]bool{botOllie: true}, true
			}
			time.Sleep(2 * time.Second)
			return map[string]bool{botRiley: true}, true
		}
		tag := func(n int, wantLooks int) {
			t.Helper()
			ts := fmt.Sprintf("170000000%d.090000", n)
			admitCompanyRoomMessage(t, h, humanMessage(ts, driftMention(botRiley)))
			h.wait()
			if got, r := h.turns(t, ts); !slices.Equal(got, []string{"riley " + wakeKindTargeted}) || looks != wantLooks {
				t.Errorf("turns of tag %d = %v (%s %s) after %d looks, want riley's after %d", n, got, r.Status, r.Reason, looks, wantLooks)
			}
		}
		first := "1700000000.090000"
		admitCompanyRoomMessage(t, h, humanMessage(first, driftMention(botRiley)))
		time.Sleep(time.Second)
		synctest.Wait()
		newer := time.Now()
		tag(1, 2) // waits for both looks
		if got, r := h.turns(t, first); !slices.Equal(got, []string{"riley " + wakeKindTargeted}) {
			t.Errorf("turns of the first tag = %v (%s %s), want riley's by the newer list", got, r.Status, r.Reason)
		}
		tag(2, 2)
		time.Sleep(time.Until(newer.Add(companyChannelMembersTTL - time.Second)))
		tag(3, 2)
		time.Sleep(time.Until(newer.Add(companyChannelMembersTTL)))
		tag(4, 3)
	})
}

// Two looks at one channel at once, each for a tag of riley. A look goes by its own
// list, but by the list of one that began after it when that list is there already.
func TestWhichListALookGets(t *testing.T) {
	type look struct {
		took time.Duration
		list map[string]bool // none: the look fails
	}
	with, without := map[string]bool{botRiley: true}, map[string]bool{botOllie: true}
	for _, tc := range []struct {
		name          string
		gap           time.Duration // between the beginnings
		looks         [2]look
		first, second bool // whether that tag wakes riley
	}{
		{name: "the older look ends first and gets its own list", gap: time.Second,
			looks: [2]look{{2 * time.Second, without}, {10 * time.Second, with}}, first: false, second: true},
		{name: "the older look fails and gets the newer list", gap: time.Second,
			looks: [2]look{{10 * time.Second, nil}, {2 * time.Second, with}}, first: true, second: true},
		{name: "both begin at the same moment, and each gets its own list",
			looks: [2]look{{2 * time.Second, without}, {10 * time.Second, with}}, first: false, second: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, false)
				connect()
				h.useInProcess(gc)
				begun := 0 // a look begins only when the one before it waits for Slack
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					look := tc.looks[begun]
					begun++
					time.Sleep(look.took)
					return look.list, look.list != nil
				}
				tag := func(ts string) {
					t.Helper()
					admitCompanyRoomMessage(t, h, humanMessage(ts, driftMention(botRiley)))
					synctest.Wait()
				}
				tag("1700000000.180000")
				time.Sleep(tc.gap)
				tag("1700000001.180000")
				h.wait()
				tag("1700000002.180000") // goes by the list that stays, without a look
				h.wait()
				for ts, want := range map[string]bool{"1700000000.180000": tc.first, "1700000001.180000": tc.second, "1700000002.180000": true} {
					if got, r := h.turns(t, ts); len(got) == 1 != want {
						t.Errorf("turns of %s = %v (%s %s), want one: %t", ts, got, r.Status, r.Reason, want)
					}
				}
				if begun != 2 {
					t.Errorf("%d looks, want 2", begun)
				}
			})
		})
	}
}

// A person answers a post of an agent that the roster lacks, while the adapter still
// asks Slack whether that agent is in the room.
func TestReplyDuringTheLookForThePostAboveIt(t *testing.T) {
	const (
		root  = "1700000000.100000"
		post  = "1700000001.100000"
		reply = "1700000002.100000"
	)
	riley := []string{"riley " + wakeKindThreadAmbient}
	for _, tc := range []struct {
		name                 string
		withAmbient, waiting bool
		places               int
		absent               bool // the list lacks riley until the reply is decided
		want, later          []string
	}{
		{name: "alone", places: 4, want: riley, later: riley},
		{name: "beside a configured reader", places: 4, withAmbient: true,
			want: []string{"ollie " + wakeKindAmbient, riley[0]}, later: []string{"ollie " + wakeKindAmbient, riley[0]}},
		{name: "the post has no place for its look yet", places: 1, waiting: true, want: riley, later: riley},
		{name: "the list lacks the agent", places: 4, absent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, tc.withAmbient)
				h.reopen(t, gc.server.URL, tc.places)
				connect()
				h.useInProcess(gc)
				members := map[string]bool{botRiley: !tc.absent}
				h.gw.channelMembersProbe = func(context.Context, string) (map[string]bool, bool) {
					answer := members
					time.Sleep(10 * time.Second)
					return answer, true
				}
				begin := func(ev slackMessageEvent) {
					t.Helper()
					admitCompanyRoomMessage(t, h, ev)
					time.Sleep(time.Second)
					synctest.Wait()
				}
				settle := func() {
					t.Helper()
					h.wait()
					for range 3 {
						h.gw.sweepOnce()
						h.wait()
					}
				}
				answer := func(ts string) slackMessageEvent {
					ev := humanMessage(ts, "any update?")
					ev.ThreadTS = root
					return ev
				}
				if tc.waiting {
					begin(humanMessage("1700000000.000100", driftMention(botRiley)))
				}
				begin(rileyThreadPost(post, root, "on it"))
				if _, r := h.turns(t, post); isTerminalStatus(r.Status) {
					t.Fatalf("the post is decided before the reply is written: %s", r.Status)
				}
				begin(answer(reply))
				settle()
				if got, r := h.turns(t, reply); !slices.Equal(got, tc.want) {
					t.Errorf("turns of the quick reply = %v (%s %s), want %v", got, r.Status, r.Reason, tc.want)
				}
				if _, r := h.turns(t, post); (r.ThreadParticipantAgent == "riley") == tc.absent {
					t.Errorf("the post counts for %q", r.ThreadParticipantAgent)
				}

				// By now riley is in the room in every case. A post that did not
				// count at its time does not count later either.
				members = map[string]bool{botRiley: true}
				time.Sleep(companyChannelMembersTTL)
				begin(answer("1700000003.100000"))
				settle()
				if got, r := h.turns(t, "1700000003.100000"); !slices.Equal(got, tc.later) {
					t.Errorf("turns of a later reply = %v (%s %s), want %v", got, r.Status, r.Reason, tc.later)
				}
			})
		})
	}
}
