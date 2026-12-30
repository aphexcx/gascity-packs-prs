package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A seat's text reaches Slack as written, so a tag of another seat in a
// company-room reply is live. The router is unchanged; these tests pin what
// such a tag does.

// TestCompanyLiveSeatTagsWakeEachOtherInTurn: a reply that tags the other seat
// wakes that seat as peer_input, three times in a row. The fourth wakes nobody:
// its receipt ends with its own reason, and one log line names the thread and
// both seats. The posting seat is never woken by its own reply.
func TestCompanyLiveSeatTagsWakeEachOtherInTurn(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
		"B0RILEY": {UserID: botRiley, AppID: "A0AAAAAA2"},
	}}
	h.openBarrier()
	logs, restore := captureLog(t)
	defer restore()

	turns := []struct{ bot, user, app, tag, ts, woken string }{
		{"B0OLLIE", botOllie, "A0AAAAAA1", botRiley, "1700000000.091000", "riley"},
		{"B0RILEY", botRiley, "A0AAAAAA2", botOllie, "1700000000.091100", "ollie"},
		{"B0OLLIE", botOllie, "A0AAAAAA1", botRiley, "1700000000.091200", "riley"},
		{"B0RILEY", botRiley, "A0AAAAAA2", botOllie, "1700000000.091300", ""},
	}
	for i, turn := range turns {
		ev := botEvent(turn.bot, turn.user, turn.app, turn.ts, humanRootTS, "<@"+turn.tag+"> your turn", nil)
		if _, handled := h.admitViaHandler(t, ev, 0); !handled {
			t.Fatalf("turn %d not handled", i)
		}
		h.wait()
		calls := gc.sessionCalls()
		if turn.woken == "" {
			if len(calls) != i {
				t.Fatalf("turn %d calls = %+v, want no new delivery", i, calls)
			}
			r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: turn.ts})
			if r == nil || r.Status != ingressStatusNoDelivery || r.Reason != wakeReasonPeerTurnLimit || len(r.Targets) != 0 {
				t.Fatalf("turn %d receipt = %+v, want no_delivery, %s, no target", i, r, wakeReasonPeerTurnLimit)
			}
			if n := strings.Count(logs(), "peer turn limit"); n != 1 {
				t.Fatalf("turn %d wrote %d lines about the limit, want one:\n%s", i, n, logs())
			}
			for _, want := range []string{testChannelID + "/" + humanRootTS, "author=riley", "not_woken=ollie"} {
				if !strings.Contains(logs(), want) {
					t.Errorf("the log line does not name %q:\n%s", want, logs())
				}
			}
			continue
		}
		if len(calls) != i+1 || !strings.Contains(calls[i].path, "/session/"+turn.woken+"-main/messages") {
			t.Fatalf("turn %d calls = %+v, want one new delivery to %s-main", i, calls, turn.woken)
		}
		r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: turn.ts})
		if r == nil || len(r.Targets) != 1 {
			t.Fatalf("turn %d receipt = %+v, want one target", i, r)
		}
		for _, td := range r.Targets {
			if td.Agent != turn.woken || td.Kind != wakeKindPeerInput {
				t.Errorf("turn %d target = %+v, want %s as peer_input", i, td, turn.woken)
			}
		}
	}
}

// TestCompanyLiveTagOfAnotherCitysAgent: an agent this city's directory does
// not list is nobody here. A seat's tag of it wakes no session of this city,
// and that agent's own tag of a seat wakes nobody either, so the two cannot
// wake each other in turn through this adapter.
func TestCompanyLiveTagOfAnotherCitysAgent(t *testing.T) {
	const otherCityBot = "U0OTHERCITY"
	dir := routingDirectory(t)
	// The city's own switchboard app is no directory agent either.
	for _, tagged := range []string{otherCityBot, selfSwitchboard} {
		out := ComputeWakeSet(dir, CompanyMessage{
			TeamID: testTeam, ChannelID: testChannel, BotID: "B0OLLIE", UserID: botOllie, ResolvedBotUserID: botOllie,
			Text: "<@" + tagged + "> can you look",
		}, selfSwitchboard)
		if len(out.Wakes) != 0 || out.Reason != wakeReasonCompanyBotNoMention {
			t.Errorf("tag of %s: wakes=%v reason=%q, want none, %s", tagged, wakeNames(out), out.Reason, wakeReasonCompanyBotNoMention)
		}
	}
	back := ComputeWakeSet(dir, CompanyMessage{
		TeamID: testTeam, ChannelID: testChannel, BotID: "B0OTHER", UserID: otherCityBot,
		Text: "<@" + botOllie + "> done",
	}, selfSwitchboard)
	if len(back.Wakes) != 0 || back.Reason != wakeReasonUnknownBot {
		t.Errorf("tag by another city's agent: wakes=%v reason=%q, want none, %s", wakeNames(back), back.Reason, wakeReasonUnknownBot)
	}
}

// TestDelegationBodyTagIsNotADelegation: a delegation's body can tag a third
// seat. Only the agent the delegation names is asked to do the work; the third
// seat is woken by an ordinary tag. As a delegate it would do the work too, and
// its reply would be refused, because the record expects another responder.
func TestDelegationBodyTagIsNotADelegation(t *testing.T) {
	ollie := &CompanyAgent{Name: "ollie", BotUserID: botOllie}
	riley := WakeTarget{Agent: CompanyAgent{Name: "riley", BotUserID: botRiley}, Kind: wakeKindPeerDelegation}
	casey := WakeTarget{Agent: CompanyAgent{Name: "casey", BotUserID: "U0AAAAAA3"}, Kind: wakeKindPeerDelegation}
	post := func(target string) CompanyMessage {
		return CompanyMessage{
			TeamID: testTeamID, ChannelID: testChannelID, TS: delegationTS, ThreadTS: humanRootTS,
			Text:     "<@" + botRiley + "> please review, <@U0AAAAAA3> wrote it",
			Metadata: json.RawMessage(`{"event_type":"gc_delegation","event_payload":{"v":1,"nonce":"n","root_ts":"` + humanRootTS + `","requester":"ollie"` + target + `}}`),
		}
	}
	for _, tc := range []struct {
		name, target, casey string
	}{
		{"named target", `,"target":"riley"`, wakeKindPeerInput},
		// A post that names no target keeps the old reading for everyone.
		{"no target in the metadata", ``, wakeKindPeerDelegation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, park, err := peerTestEnv(t).resolvePeerWakes(post(tc.target), ollie, []WakeTarget{riley, casey})
			if err != nil || park != "" || len(out) != 2 {
				t.Fatalf("out=%+v park=%q err=%v, want both seats woken", out, park, err)
			}
			if out[0].Kind != wakeKindPeerDelegation || out[0].DelegationKey == "" {
				t.Errorf("the delegate woke as %+v, want peer_delegation with its record", out[0])
			}
			if out[1].Kind != tc.casey || (out[1].DelegationKey != "") != (tc.casey == wakeKindPeerDelegation) {
				t.Errorf("the seat tagged in the body woke as %+v, want %s", out[1], tc.casey)
			}
		})
	}
}

// TestResultBodyTagDoesNotHoldUpTheRequester: a result's body can tag a third
// seat. That seat may have a delegation of its own to the same responder still
// in flight in the thread; that must not park the result the requester waits for.
func TestResultBodyTagDoesNotHoldUpTheRequester(t *testing.T) {
	const botCasey = "U0AAAAAA3"
	env := peerTestEnv(t)
	key := writeRecord(t, env, pendingRecord(delegationTS))
	intent, err := companyMarshalIntent(&companyIntentRecord{
		SchemaVersion: 1, Nonce: "gcs-casey000000000000", Status: companyIntentStatusPosted,
		TeamID: testTeam, ChannelID: testChannel, HumanRootTS: humanRootTS,
		SourceAgent: "casey", SourceBotUserID: botCasey, TargetAgent: "riley", TargetBotUserID: botRiley,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.intentsDir, "gcs-casey000000000000.json"), intent, 0o600); err != nil {
		t.Fatal(err)
	}
	riley, wakes := peerAgents(t)
	wakes = append(wakes, WakeTarget{Agent: CompanyAgent{Name: "casey", BotUserID: botCasey}, Kind: wakeKindPeerDelegation})
	msg := resultMessage(fixtureNonce, delegationTS)
	msg.Text += ", cc <@" + botCasey + ">"

	out, park, err := env.resolvePeerWakes(msg, riley, wakes)
	if err != nil || park != "" || len(out) != 2 {
		t.Fatalf("out=%+v park=%q err=%v, want both seats woken", out, park, err)
	}
	if out[0].Kind != wakeKindPeerResult || out[0].DelegationKey != key || out[0].Snapshot == nil {
		t.Errorf("the requester woke as %+v, want peer_result with record %s", out[0], key)
	}
	if out[1].Kind != wakeKindPeerInput || out[1].DelegationKey != "" {
		t.Errorf("the seat tagged in the body woke as %+v, want peer_input", out[1])
	}
}
