package main

import (
	"net/http"
	"strings"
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

// The tag can reach a live member before the next directory import. Its
// authenticated reply must then count just as it would on the saved roster.
func TestCompanyThreadParticipantLiveMembership(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		text, file, onRoster, wantTurn          bool
		withAmbient                             bool
		absentAtPost, absentAtReply, probeFails bool
	}{
		{name: "listed text", text: true, onRoster: true, wantTurn: true},
		{name: "listed file", file: true, onRoster: true, wantTurn: true},
		{name: "live text", text: true, wantTurn: true},
		{name: "live file", file: true, wantTurn: true},
		{name: "live text and file", text: true, file: true, wantTurn: true},
		{name: "live alongside ambient reader", text: true, withAmbient: true, wantTurn: true},
		{name: "tag alone"},
		{name: "left before post", text: true, absentAtPost: true},
		{name: "left before reply", text: true, absentAtReply: true},
		{name: "membership unavailable", text: true, probeFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t)
			df, bf := baseDirectoryFile(), baseBindingsFile()
			room := &df.Rooms[0]
			if !tc.withAmbient {
				room.AmbientWake = nil
			}
			agent, session := df.Agents[1], bf.Bindings[1].Session
			if !tc.onRoster {
				room.Members, room.MentionWake = room.Members[:1], room.MentionWake[:1]
				bf.Bindings = bf.Bindings[:1]
			}
			h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
			authenticateRileyBot(h)
			h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
				SchemaVersion: 1,
				DMBindings:    []DMBinding{{Agent: agent.Name, Session: session}},
			})
			clk := &selfHealClock{t: time.Now()}
			h.gw.now = clk.now
			member, available := true, true
			h.gw.channelMembersProbe = func(channel string) (map[string]bool, bool) {
				if tc.onRoster || channel != room.ChannelID {
					t.Errorf("unexpected membership lookup for %q", channel)
				}
				return map[string]bool{agent.BotUserID: member}, available
			}
			h.openBarrier()
			send := func(ev slackMessageEvent) {
				t.Helper()
				admitCompanyRoomMessage(t, h, ev)
				h.wait()
			}
			const root = "1700000000.040000"
			send(humanMessage(root, driftMention(agent.BotUserID)))
			if calls := gc.sessionCalls(); len(calls) != 1 || !callTargets(calls)[agent.Name] {
				t.Fatal("tagged parent did not reach the agent exactly once")
			}
			clk.advance(companyChannelMembersTTL + time.Second)
			member = !tc.absentAtPost
			if tc.text {
				post := rileyThreadPost("1700000001.040000", root, "checking")
				post.User = ""
				send(post)
			}
			if tc.file {
				post := rileyThreadPost("1700000002.040000", root, "attachment")
				post.Subtype = "file_share"
				post.Files = []slackFile{{Name: "example.txt"}}
				send(post)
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
			calls := gc.sessionCalls()
			if !tc.wantTurn {
				if len(r.Targets) != 0 || len(calls) != 1 {
					t.Fatalf("unexpected follow-up: targets=%v calls=%d", r.Targets, len(calls)-1)
				}
				return
			}
			target := r.Targets[companyBoundTargetKeyPrefix+session]
			want := 1
			if tc.withAmbient {
				want++
				if r.Targets[companyBoundTargetKeyPrefix+bf.Bindings[0].Session].Kind != wakeKindAmbient {
					t.Fatal("configured ambient reader lost its turn")
				}
			}
			if len(r.Targets) != want || target.Kind != wakeKindThreadAmbient || target.Agent != agent.Name || len(calls) != 1+want {
				t.Fatalf("want one thread_ambient follow-up, got targets=%v calls=%d", r.Targets, len(calls)-1)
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
