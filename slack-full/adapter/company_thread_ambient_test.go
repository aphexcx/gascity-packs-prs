package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func authenticateRileyBot(h *companyHarness) {
	h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0RILEY": {UserID: botRiley, AppID: "A0AAAAAA2"},
	}}
}

func rileyThreadPost(ts, root, text string) slackMessageEvent {
	return botEvent("B0RILEY", botRiley, "A0AAAAAA2", ts, root, text, nil)
}

// unlistedRileyHarness is a room whose saved roster and bindings lack riley. Only
// the directory and a DM binding know the agent. connect puts on what a new
// gateway needs, so a test calls it again after h.reopen.
func unlistedRileyHarness(t *testing.T, gcURL string, withAmbient bool) (h *companyHarness, connect func()) {
	t.Helper()
	df, bf := baseDirectoryFile(), baseBindingsFile()
	room := &df.Rooms[0]
	if !withAmbient {
		room.AmbientWake = nil
	}
	room.Members, room.MentionWake = room.Members[:1], room.MentionWake[:1]
	bf.Bindings = bf.Bindings[:1]
	h = newCompanyHarness(t, gcURL, &df, &bf, 4)
	return h, func() {
		t.Helper()
		authenticateRileyBot(h)
		h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
			SchemaVersion: 1,
			DMBindings:    []DMBinding{{Agent: "riley", Session: "riley-main"}},
		})
		h.openBarrier()
	}
}

// The tag can reach a live member before the next directory import. Its
// authenticated post must then count just as it would on the saved roster,
// whether it answers in a thread or begins one.
func TestCompanyThreadParticipantLiveMembership(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		text, file, onRoster, wantTurn          bool
		rootPost, restart, withAmbient          bool
		absentAtPost, absentAtReply, probeFails bool
		probeFailsAtPost                        bool
	}{
		{name: "listed text", text: true, onRoster: true, wantTurn: true},
		{name: "listed file", file: true, onRoster: true, wantTurn: true},
		{name: "live text", text: true, wantTurn: true},
		{name: "live file", file: true, wantTurn: true},
		{name: "live text and file", text: true, file: true, wantTurn: true},
		{name: "live text, restart", text: true, restart: true, wantTurn: true},
		{name: "live root post", rootPost: true, wantTurn: true},
		{name: "live root post, restart", rootPost: true, restart: true, wantTurn: true},
		{name: "live alongside ambient reader", text: true, withAmbient: true, wantTurn: true},
		{name: "tag alone"},
		{name: "left before post", text: true, absentAtPost: true},
		{name: "left before root post", rootPost: true, absentAtPost: true},
		{name: "left before root post, restart", rootPost: true, restart: true, absentAtPost: true},
		{name: "left before reply", text: true, absentAtReply: true},
		{name: "left before reply, ambient reader", text: true, withAmbient: true, absentAtReply: true},
		{name: "membership unavailable", text: true, probeFails: true},
		{name: "membership unavailable, ambient reader", text: true, withAmbient: true, probeFails: true},
		{name: "membership unavailable at post", text: true, probeFailsAtPost: true, wantTurn: true},
		{name: "membership unavailable at file post", file: true, probeFailsAtPost: true, wantTurn: true},
		{name: "membership unavailable at root post, restart", rootPost: true, restart: true, probeFailsAtPost: true, wantTurn: true},
		{name: "membership unavailable at post, ambient reader", text: true, withAmbient: true, probeFailsAtPost: true, wantTurn: true},
		{name: "membership unavailable at post, left before reply", text: true, probeFailsAtPost: true, absentAtReply: true},
		{name: "membership unavailable at post and reply", text: true, probeFailsAtPost: true, probeFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			df, bf := baseDirectoryFile(), baseBindingsFile()
			agent, session := df.Agents[1], bf.Bindings[1].Session
			h, connect := unlistedRileyHarness(t, gc.server.URL, tc.withAmbient)
			if tc.onRoster {
				df.Rooms[0].AmbientWake = nil
				h = newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
			}
			clk := &selfHealClock{t: time.Now()}
			member, available := true, true
			begin := func() {
				t.Helper()
				if tc.onRoster {
					authenticateRileyBot(h)
					h.openBarrier()
				} else {
					connect()
				}
				h.gw.now = clk.now
				h.gw.channelMembersProbe = func(_ context.Context, channel string) (map[string]bool, bool) {
					if tc.onRoster || channel != testChannelID {
						t.Errorf("unexpected membership lookup for %q", channel)
					}
					if !available {
						return nil, false
					}
					return map[string]bool{agent.BotUserID: member}, true
				}
			}
			begin()
			send := func(ev slackMessageEvent) {
				t.Helper()
				admitCompanyRoomMessage(t, h, ev)
				h.wait()
			}
			const root = "1700000000.040000"
			before := 0
			if !tc.rootPost {
				send(humanMessage(root, driftMention(agent.BotUserID)))
				if calls := gc.sessionCalls(); len(calls) != 1 || !callTargets(calls)[agent.Name] {
					t.Fatal("tagged parent did not reach the agent exactly once")
				}
				before = 1
			}
			sendOwnPost := func(ev slackMessageEvent) {
				t.Helper()
				send(ev)
				if calls := gc.sessionCalls(); len(calls) != before {
					t.Fatalf("the agent's own post woke %v", callTargets(calls[before:]))
				}
			}
			clk.advance(companyChannelMembersTTL + time.Second)
			member, available = !tc.absentAtPost, !tc.probeFailsAtPost
			if tc.rootPost {
				post := rileyThreadPost(root, "", "starting a thread")
				post.User = ""
				sendOwnPost(post)
			}
			if tc.text {
				post := rileyThreadPost("1700000001.040000", root, "checking")
				post.User = ""
				sendOwnPost(post)
			}
			if tc.file {
				post := rileyThreadPost("1700000002.040000", root, "attachment")
				post.Subtype = "file_share"
				post.Files = []slackFile{{Name: "example.txt"}}
				sendOwnPost(post)
			}
			if tc.restart {
				h.reopen(t, gc.server.URL, 4)
				begin()
			}
			clk.advance(companyChannelMembersTTL + time.Second)
			member, available = !tc.absentAtReply, !tc.probeFails
			reply := humanMessage("1700000003.040000", "any update?")
			reply.ThreadTS = root
			send(reply)
			r, err := h.receipts.Get(roomOrigin(reply.TS))
			if err != nil || r == nil {
				t.Fatalf("missing follow-up receipt: %v", err)
			}
			want := 0
			if tc.withAmbient {
				want++
				if r.Targets[companyBoundTargetKeyPrefix+bf.Bindings[0].Session].Kind != wakeKindAmbient {
					t.Fatal("configured ambient reader lost its turn")
				}
			}
			target, woken := r.Targets[companyBoundTargetKeyPrefix+session]
			if tc.wantTurn {
				want++
				if target.Kind != wakeKindThreadAmbient || target.Agent != agent.Name {
					t.Fatalf("want one thread_ambient follow-up, got targets=%v", r.Targets)
				}
			}
			calls := gc.sessionCalls()[before:]
			if woken != tc.wantTurn || len(r.Targets) != want || len(calls) != want {
				t.Fatalf("agent woken=%t, want %t; targets=%v calls=%d, want %d", woken, tc.wantTurn, r.Targets, len(calls), want)
			}
			if got := callTargets(calls); got[agent.Name] != tc.wantTurn || got["ollie"] != tc.withAmbient {
				t.Fatalf("called sessions of %v, want the agent=%t, the configured reader=%t", got, tc.wantTurn, tc.withAmbient)
			}
		})
	}
}

// One failed answer of Slack's member list while an agent's post is taken in
// costs the agent nothing: the thread's next untagged reply, asked about once
// Slack answers again, reaches it. The agent does not post again and no sweep
// runs in between. Slack's definite no still wakes nobody. The requests go
// through the adapter's own reader of the list.
func TestCompanyThreadParticipantSurvivesMemberListFailure(t *testing.T) {
	const (
		member    = `{"ok":true,"members":["` + botRiley + `"]}`
		notMember = `{"ok":true,"members":["` + botOllie + `"]}`
	)
	for _, tc := range []struct {
		name    string
		answers []string // of the member list in order; "" is a 500, and the last one repeats
		turns   []bool   // whether each reply below, in order, wakes the agent
	}{
		{name: "fails once", answers: []string{"", member}, turns: []bool{true}},
		{name: "refuses once", answers: []string{`{"ok":false,"error":"internal_error"}`, member}, turns: []bool{true}},
		{name: "fails for the first reply too", answers: []string{"", "", member}, turns: []bool{false, true}},
		{name: "fails once, then not a member", answers: []string{"", notMember}, turns: []bool{false}},
		{name: "not a member at the post", answers: []string{notMember}, turns: []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Int32
			withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/conversations.members" {
					t.Errorf("unexpected Slack call %s", r.URL.Path)
				}
				answer := tc.answers[min(int(asked.Add(1)), len(tc.answers))-1]
				if answer == "" {
					w.WriteHeader(http.StatusInternalServerError)
				}
				_, _ = io.WriteString(w, answer)
			})
			gc := newFakeGC(t)
			h, connect := unlistedRileyHarness(t, gc.server.URL, false)
			connect()
			h.gw.slackToken = "test-token"
			const root = "1700000000.050000"
			admitCompanyRoomMessage(t, h, rileyThreadPost("1700000001.050000", root, "on it"))
			h.wait()
			if asked.Load() != 1 {
				t.Fatalf("member list asked %d times at the post, want 1", asked.Load())
			}
			calls := 0
			if n := len(gc.sessionCalls()); n != calls {
				t.Fatalf("the agent's own post woke %d sessions", n)
			}
			for i, turn := range tc.turns {
				reply := humanMessage(fmt.Sprintf("170000000%d.050000", i+2), "any update?")
				reply.ThreadTS = root
				admitCompanyRoomMessage(t, h, reply)
				h.wait()
				r, err := h.receipts.Get(roomOrigin(reply.TS))
				if err != nil || r == nil {
					t.Fatalf("missing follow-up receipt: %v", err)
				}
				var got, want []string
				for _, td := range r.Targets {
					got = append(got, td.Agent+" "+td.Kind)
				}
				if turn {
					want = []string{"riley " + wakeKindThreadAmbient}
					calls++
				}
				if n := len(gc.sessionCalls()); !slices.Equal(got, want) || n != calls {
					t.Fatalf("reply %d: turns = %v with %d calls so far, want %v with %d", i+1, got, n, want, calls)
				}
			}
			h.gw.sweepOnce() // nothing is left over that wakes the agent a second time
			h.wait()
			if n := len(gc.sessionCalls()); n != calls {
				t.Fatalf("a sweep woke %d more sessions", n-calls)
			}
		})
	}
}

func callTargets(calls []gcDelivery) map[string]bool {
	out := make(map[string]bool)
	for _, call := range calls {
		switch {
		case strings.Contains(call.path, "/session/ollie-main/messages"):
			out["ollie"] = true
		case strings.Contains(call.path, "/session/riley-main/messages"):
			out["riley"] = true
		}
	}
	return out
}

// Once an authenticated company agent has posted in a company-room thread,
// subsequent untagged human replies wake that agent alongside the room's normal
// ambient readers. The participation evidence is receipt-backed, so an adapter
// restart between the agent post and the human follow-up cannot forget it.
func TestCompanyThreadParticipantAmbientSurvivesRestart(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	authenticateRileyBot(h)
	h.openBarrier()

	root := "1700000000.030000"
	botTS := "1700000000.030100"
	if w, handled := h.admitViaHandler(t, rileyThreadPost(botTS, root, "I am looking into it"), 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("Riley post admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()
	botReceipt, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: botTS})
	if botReceipt == nil || botReceipt.Status != ingressStatusNoDelivery {
		t.Fatalf("Riley receipt status = %v, want no_delivery", statusOf(botReceipt))
	}

	// Rebuild the gateway over the same durable receipt store.
	h.reopen(t, gc.server.URL, 4)
	h.openBarrier()
	followup := humanMessage("1700000000.030200", "any update?")
	followup.ThreadTS = root
	if w, handled := h.admitViaHandler(t, followup, 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("follow-up admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()

	calls := gc.sessionCalls()
	got := callTargets(calls)
	if len(calls) != 2 || !got["ollie"] || !got["riley"] {
		t.Fatalf("follow-up targets = %v (%d calls), want ambient Ollie + thread participant Riley: %+v", got, len(calls), calls)
	}

	r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: followup.TS})
	foundThreadAmbient := false
	for _, td := range r.Targets {
		if td.Agent == "riley" && td.Kind == "thread_ambient" {
			foundThreadAmbient = true
		}
	}
	if !foundThreadAmbient {
		t.Fatalf("Riley target was not frozen as %q: %+v", "thread_ambient", r.Targets)
	}
}

// Native company-agent mentions stay exclusive even when another agent is a
// participant in the thread. This preserves the existing direct-addressing
// contract and prevents an explicit mention from fanning out to all readers.
func TestCompanyThreadParticipantsSuppressedByExplicitMention(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	authenticateRileyBot(h)
	h.openBarrier()

	root := "1700000000.031000"
	if _, handled := h.admitViaHandler(t, rileyThreadPost("1700000000.031100", root, "following"), 0); !handled {
		t.Fatal("Riley post not handled")
	}
	h.wait()

	followup := humanMessage("1700000000.031200", "<@"+botOllie+"> take this one")
	followup.ThreadTS = root
	if _, handled := h.admitViaHandler(t, followup, 0); !handled {
		t.Fatal("follow-up not handled")
	}
	h.wait()

	calls := gc.sessionCalls()
	got := callTargets(calls)
	if len(calls) != 1 || !got["ollie"] || got["riley"] {
		t.Fatalf("explicit mention targets = %v (%d calls), want Ollie only: %+v", got, len(calls), calls)
	}
}

// Raw user/app fields are not enrollment authority. A bot must pass the
// bots.info-backed company-author corroboration before its threaded post can
// make the corresponding agent an ambient reader.
func TestCompanyThreadParticipantRequiresAuthenticatedBot(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	h.gw.authors = fakeAuthorResolver{} // every bot_id is definitively unknown
	h.openBarrier()

	root := "1700000000.032000"
	spoof := botEvent("B0SPOOF", botRiley, "A0AAAAAA2", "1700000000.032100", root, "pretending to be Riley", nil)
	if _, handled := h.admitViaHandler(t, spoof, 0); !handled {
		t.Fatal("spoof post not handled")
	}
	h.wait()

	followup := humanMessage("1700000000.032200", "any update?")
	followup.ThreadTS = root
	if _, handled := h.admitViaHandler(t, followup, 0); !handled {
		t.Fatal("follow-up not handled")
	}
	h.wait()

	calls := gc.sessionCalls()
	got := callTargets(calls)
	if len(calls) != 1 || !got["ollie"] || got["riley"] {
		t.Fatalf("spoof-enrollment targets = %v (%d calls), want configured ambient Ollie only: %+v", got, len(calls), calls)
	}
}
