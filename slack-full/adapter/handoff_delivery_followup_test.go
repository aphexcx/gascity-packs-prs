package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// gp-p9s4 (packs PR 163 follow-up): tests of the carry after the join.

// TestHandoffCarryStandsDownAfterTheDrainsPostLands pins round 4's stand-down
// (postedToAnotherIncarnation) again, after round 5 moved the class test's
// cases 06 to 08 to the road where the drain reads the ending conversation
// first. Here the drain's post lands: the new incarnation's first
// conversation takes the line as a queued command, asks for a restart, and
// the poll acks the line off that ending conversation. The successor that
// follows must not get the line again: the ledger records the drain's post
// to the new incarnation, so the live row's carry stands down. Without the
// stand-down the carry pastes the line into each later conversation.
func TestHandoffCarryStandsDownAfterTheDrainsPostLands(t *testing.T) {
	const (
		sessionBead = "sess-mayor-standdown"
		convOld     = "conv-old-standdown"
		convMid     = "conv-mid-standdown"
		convNew     = "conv-new-standdown"
		channel     = "DTEST09"
		msgTS       = "1700006000.000100"
		msgText     = "first dm during handoff restart"
	)
	ctx := context.Background()
	base := time.Date(2026, 1, 23, 11, 0, 0, 0, time.UTC)
	now := base
	city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
	city.autoAppendNewConv = false
	city.appendEntry(convOld, fakeUserEntry(convOld, "old-start-sd", base.Add(-10*time.Minute), "mayor boot prompt"))
	city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-boot-done-sd", base.Add(-9*time.Minute), "end_turn"))
	for _, e := range fakeHandoffRequestEntries(convOld, base.Add(-2*time.Second)) {
		city.appendEntry(convOld, e)
	}
	cfg, obs, fakeGC := newAckedHandoffHarness(t, city, &now, "inc-old")
	m := cfg.ackedDelivery
	pass := func() {
		m.tick(ctx)
		if err := obs.step(ctx); err != nil {
			t.Fatalf("obs.step: %v", err)
		}
	}
	posts := func() (drain, carry int) {
		city.mu.Lock()
		defer city.mu.Unlock()
		for _, p := range city.extmsgPosts {
			if p.ProviderMessageID == msgTS && p.Conversation.ConversationID == channel {
				drain++
			}
		}
		for _, body := range city.sessionDirectPosts {
			if strings.Contains(body, msgTS) && strings.Contains(body, "slack/"+channel+":") {
				carry++
			}
		}
		return drain, carry
	}

	m.tick(ctx)
	msg := externalInboundMessage{
		ProviderMessageID:  msgTS,
		Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
		Actor:              externalActor{ID: "UEXAMPLE9", DisplayName: "Founder Nine"},
		Text:               msgText,
		DedupKey:           "slack-" + msgTS,
		ReceivedAt:         now,
		injectionStartedAt: now,
	}
	id := ackedLiveDispatch(t, cfg, msg)
	rendered := strings.Replace(fakeExtmsgReminder(channel, "Founder Nine", msgText, msgTS, ""), msgText, msgText+"\n"+ackedDeliveryTag(id), 1)
	city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-sd", now.Add(time.Second), rendered))
	now = base.Add(5 * time.Second)
	fakeGC.setStopped(true)
	pass()
	liveDrain, liveCarry := posts()

	// The new incarnation starts; its first conversation takes the drained
	// line as a queued command and then asks for a restart.
	now = base.Add(30 * time.Second)
	fakeGC.setIncarnation("inc-new")
	fakeGC.setStopped(false)
	city.setActiveConv(convMid)
	city.appendEntry(convMid, fakeUserEntry(convMid, "mid-boot-sd", now, "new mayor startup prompt"))
	if _, err := m.HandleSessionStart(ctx, sessionBead, "inc-new"); err != nil {
		t.Fatalf("HandleSessionStart: %v", err)
	}
	city.appendEntry(convMid, fakeQueuedCommandEntry(convMid, "mid-queued-sd", now.Add(time.Second), rendered))
	for _, e := range fakeHandoffRequestEntries(convMid, now.Add(1500*time.Millisecond)) {
		city.appendEntry(convMid, e)
	}
	now = base.Add(32 * time.Second)
	pass()
	m.mu.Lock()
	state := m.state.Entries[id].State
	m.mu.Unlock()
	if state != "acked" {
		t.Fatalf("the poll left the line %q, want acked off the ending conversation", state)
	}
	switchDrain, switchCarry := posts()

	// The successor of that ending conversation starts.
	now = base.Add(34 * time.Second)
	city.setActiveConv(convNew)
	city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot-sd", now, "new mayor startup prompt"))
	for i := 1; i <= 6; i++ {
		now = base.Add(34*time.Second + time.Duration(i)*5*time.Second)
		pass()
	}
	drain, carry := posts()
	t.Logf("COUNTS drain=%d carry=%d after_final_switch_drain=%d after_final_switch_carry=%d",
		drain-liveDrain, carry-liveCarry, drain-switchDrain, carry-switchCarry)
	if drain-liveDrain != 1 || carry-liveCarry != 0 {
		t.Fatalf("after the live post: %d drain posts and %d carries, want 1 and 0 (one copy, the drain's)", drain-liveDrain, carry-liveCarry)
	}
	if drain != switchDrain || carry != switchCarry {
		t.Fatalf("the successor of the ending conversation got %d drain posts and %d carries, want none", drain-switchDrain, carry-switchCarry)
	}
}

// carryAnswer is gc's answer to one carry post: the receipt's delivery block,
// and whether the paste lands in the conversation gc serves.
type carryAnswer struct {
	delivery string
	lands    bool
}

// answerCarries makes gc answer the rig's carry posts in turn; a post past
// the list is answered delivered and lands.
func (rig *joinRig) answerCarries(answers ...carryAnswer) {
	n := 0
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.answerCarry = func(w http.ResponseWriter, r *http.Request) bool {
		var req gcSessionMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		rig.mu.Lock()
		i := n
		n++
		rig.mu.Unlock()
		id := fmt.Sprintf("rcpt-carry-%d", i+1)
		a := carryAnswer{delivery: fmt.Sprintf(`{"receipt_id":%q,"status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}`, id, rig.sessionBead), lands: true}
		if i < len(answers) {
			a = answers[i]
		}
		rig.city.mu.Lock()
		rig.city.sessionDirectPosts = append(rig.city.sessionDirectPosts, req.Message)
		conv := rig.city.activeConv
		rig.city.mu.Unlock()
		if a.lands {
			rig.city.appendEntry(conv, fakeUserEntry(conv, "carry-landed-"+id, rig.city.clock(), req.Message))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"delivery":`+a.delivery+`}`)
		return true
	}
}

// Codex P2 on packs 163, handoff_delivery.go:848: a carry post gc took with
// a receipt that refuses it, counts it short, or stays pending is not the
// line given. The carry posts again within its bound when gc refuses it or
// concludes the pending one refused, and stands by while gc may still
// deliver a pending one. A line the successor never shows keeps the
// observer's unseen alarm.
func TestHandoffCarryChecksItsReceipt(t *testing.T) {
	refused := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"failed","members":[{"session_id":%q,"status":"failed"}]}`, id, session)
	}
	short := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"delivered","delivered_bytes":50,"expected_bytes":160,`+
			`"members":[{"session_id":%q,"status":"delivered","delivered_bytes":50,"expected_bytes":160}]}`, id, session)
	}
	pending := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"}]}`, id, session)
	}
	delivered := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}`, id, session)
	}
	for i, tc := range []struct {
		name                     string
		answers                  func(bead string) []carryAnswer
		polls                    func(bead string) map[string]string
		wantCarry, wantSuccessor int
		wantUnseen               int
	}{
		{name: "refused, then delivered", answers: func(b string) []carryAnswer {
			return []carryAnswer{{delivery: refused("rcpt-carry-1", b)}}
		}, wantCarry: 2, wantSuccessor: 1},
		{name: "counted short, then delivered", answers: func(b string) []carryAnswer {
			return []carryAnswer{{delivery: short("rcpt-carry-1", b)}}
		}, wantCarry: 2, wantSuccessor: 1},
		{name: "pending, concluded refused, then delivered", answers: func(b string) []carryAnswer {
			return []carryAnswer{{delivery: pending("rcpt-carry-1", b)}}
		}, polls: func(b string) map[string]string {
			return map[string]string{"rcpt-carry-1": `{"receipt_id":"rcpt-carry-1","state":"concluded","delivery":` + refused("rcpt-carry-1", b) + `}`}
		}, wantCarry: 2, wantSuccessor: 1},
		{name: "pending, landed, concluded delivered", answers: func(b string) []carryAnswer {
			return []carryAnswer{{delivery: pending("rcpt-carry-1", b), lands: true}}
		}, polls: func(b string) map[string]string {
			return map[string]string{"rcpt-carry-1": `{"receipt_id":"rcpt-carry-1","state":"concluded","delivery":` + delivered("rcpt-carry-1", b) + `}`}
		}, wantCarry: 1, wantSuccessor: 1},
		{name: "refused every time", answers: func(b string) []carryAnswer {
			var out []carryAnswer
			for k := 1; k <= 5; k++ {
				out = append(out, carryAnswer{delivery: refused(fmt.Sprintf("rcpt-carry-%d", k), b)})
			}
			return out
		}, wantCarry: maxHandoffCarryRedeliveries, wantUnseen: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bead := fmt.Sprintf("sess-mayor-receipt-%d", i)
			ts := fmt.Sprintf("17000070%02d.000100", i)
			rig := newJoinRig(t, bead, "conv-old-receipt", "conv-new-receipt", "DTEST10", ts)
			rig.answerCarries(tc.answers(bead)...)
			if tc.polls != nil {
				for id, body := range tc.polls(bead) {
					rig.city.pollResponses[id] = body
				}
			}
			msg := rig.line(externalInboundMessage{Text: "check release status after restart"})
			rig.send(msg)
			rig.run(rig.base.Add(10*time.Minute), map[time.Duration]func(){30 * time.Second: rig.startSuccessor})
			c := rig.counts()
			rig.report(tc.name, c)
			if c.extmsg != 1 || c.carry != tc.wantCarry || c.successor != tc.wantSuccessor {
				t.Fatalf("live posts %d, carries %d, copies in the successor %d; want 1, %d, %d", c.extmsg, c.carry, c.successor, tc.wantCarry, tc.wantSuccessor)
			}
			if c.unseen != tc.wantUnseen || c.deadLetters != 0 || c.lossMails != 0 {
				t.Fatalf("unseen alarms %d, dead-letter rows %d, loss mails %d; want %d, 0, 0", c.unseen, c.deadLetters, c.lossMails, tc.wantUnseen)
			}
		})
	}
}
