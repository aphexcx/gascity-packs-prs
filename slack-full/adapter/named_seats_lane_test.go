package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// What the lane does with a named seat's copy while something about it is open
// (named_seat_lane.go, gp-1gnsw).

// nameSeatsInGroup gives the adapter of the group rig two seats outside the group.
// With forget it is an adapter that started anew: it does not know who is in it.
func nameSeatsInGroup(t *testing.T, s *seatGroupRig, forget bool) {
	t.Helper()
	city := newSeatCity(t, s.gc.server.Config.Handler, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk"}, "ci-riley": {alias: "riley", name: "riley-main"}})
	city.rooms[sbAgentGroup] = "somebody-else"
	cfg := s.cfg
	cfg.gcAPIBase, cfg.handlePrefix, cfg.channelClaims = city.url, "@", newEventDedupCache(time.Minute)
	var err error
	if cfg.identities, err = newIdentityRegistry(""); err != nil {
		t.Fatal(err)
	}
	if err := cfg.identities.Set("ci-planner", identityRecord{Username: "Quill"}); err != nil {
		t.Fatal(err)
	}
	s.l.deliver = deliverViaHandler(handleSlackEvents(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil))
	if forget {
		s.h.gw.mpimMembersMu.Lock()
		s.h.gw.mpimMembers = nil
		s.h.gw.mpimMembersMu.Unlock()
	}
}

// recoverGroupLine has the watchdog read a missed line of the group, and gives the
// number of session posts before it.
func recoverGroupLine(t *testing.T, s *seatGroupRig, text string) (before int) {
	t.Helper()
	s.hist.mu.Lock()
	s.hist.byChan[sbAgentGroup] = []slackHistoryMessage{histMsg(s.ts(2), sbFounder, text)}
	s.hist.mu.Unlock()
	before = len(s.gc.sessionCalls())
	s.clock.advance(12 * time.Minute)
	s.l.tick(context.Background())
	if got := s.l.backfilledTotal.Load(); got != 1 {
		t.Fatalf("backfilled = %d, want the one line", got)
	}
	return before
}

func quickLane(t *testing.T) {
	t.Helper()
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
}

// Slack does not say whether ollie's app is in the group. Nobody outside hears of the
// line until it does, and then by its answer.
func TestNamedSeat_AGroupWhoseOwnerNobodyKnowsHoldsTheCopy(t *testing.T) {
	quickLane(t)
	for name, member := range map[string]bool{"ollie's app is in it": true, "it is not": false} {
		t.Run(name, func(t *testing.T) {
			s := newSeatGroupRig(t)
			nameSeatsInGroup(t, s, true)
			probe := newFakeMembership(t)
			probe.fail.Store(true)
			if member {
				probe.set(sbOllieToken, sbAgentGroup)
			}
			before := recoverGroupLine(t, s, "tell @Quill about it")
			time.Sleep(200 * time.Millisecond)
			if calls := s.gc.sessionCalls()[before:]; len(calls) != 0 {
				t.Fatalf("a copy went out while nobody knew whose the group is: %+v", calls)
			}
			probe.fail.Store(false)
			if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
				t.Fatal("a lane did not end")
			}
			if calls := s.gc.sessionCalls()[before:]; (len(calls) == 0) != member {
				t.Fatalf("copies once Slack said it: %+v", calls)
			}
		})
	}
}

// What a conversation is outlives a restart. A private channel's line that comes back
// from the history names its seats as a live one does.
func TestRecoveredLine_SaysWhatItsConversationIs(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	cfg := config{accountID: testTeamID, livenessStatePath: filepath.Join(t.TempDir(), "liveness.json")}
	l := newTestLiveness(t, cfg, newFakeHistory(), clock)
	for channel, kind := range map[string]string{"G0PRIVATE1": "group", "G0PEOPLE01": "mpim", "C0PEOPLE02": "mpim"} {
		raw, err := json.Marshal(sbMessage(channel, kind, sbFounder, tsAt(clock.now(), 0), "hello"))
		if err != nil {
			t.Fatal(err)
		}
		l.noteInboundEnvelope(slackEventEnvelope{Type: "event_callback", TeamID: testTeamID, EventID: "Ev" + channel, Event: raw}, "")
	}
	l.saveState()
	l = newTestLiveness(t, cfg, newFakeHistory(), clock)
	for channel, want := range map[string]struct {
		kind  string
		whose groupKind
	}{
		"G0PRIVATE1": {"group", noGroup}, "G0PEOPLE01": {"mpim", groupOfPeople}, "C0PEOPLE02": {"mpim", groupOfPeople},
		"G0NEVER001": {kindUnknown, groupOfPeople},
	} {
		env, err := l.synthesizeEnvelope(missedMessage{channel: channel, msg: histMsg("100.000001", sbFounder, "Quill, look")})
		if err != nil {
			t.Fatal(err)
		}
		var ev slackMessageEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Kind != want.kind || ev.ChannelType != channelTypeFromID(channel) {
			t.Errorf("%s: kind %q on the road of a %q, want %q and the road by the id", channel, ev.Kind, ev.ChannelType, want.kind)
		}
		if got := groupOf(config{inboundLiveness: l}, ev); got != want.whose {
			t.Errorf("%s: group kind %d, want %d", channel, got, want.whose)
		}
	}
}

func receiptOf(t *testing.T, s *seatRoomRun, ts string) *IngressReceipt {
	t.Helper()
	r, err := s.h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts})
	if err != nil || r == nil {
		t.Fatalf("receipt: %v %v", r, err)
	}
	return r
}

func noAmbient(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].AmbientWake = nil }

// The lane itself wrote what it owes, and the handle is gone at the next start. A newer
// line for the seat waits for the owed one.
func TestNamedSeat_TheReceiptAloneFindsTheSeat(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"s1": {alias: "planner", name: "planner-desk"}}, nil, nil, noAmbient)
	cfg := &s.h.gw.cfg
	var draining atomic.Bool
	cfg.draining, cfg.mentionOnlyOrder = &draining, &mentionOnlyOrder{}
	if err := cfg.handleAliases.Set("ops", "s1"); err != nil {
		t.Fatal(err)
	}
	s.set(func(c *seatCity) { c.silent = true })
	first := humanMessage("1700000000.009580", "please ask @ops first")
	admitCompanyRoomMessage(t, s.h, first)
	time.Sleep(100 * time.Millisecond)
	draining.Store(true)
	s.h.wait()
	if r := receiptOf(t, s, first.TS); len(r.MentionOnlyPending) != 1 || r.MentionOnlyPending[0].NamedAs != "s1" || r.MentionOnlyLane != nil {
		t.Fatalf("the receipt owes %+v (intent %v), want one copy to the session that the handle named", r.MentionOnlyPending, r.MentionOnlyLane)
	}

	// The next start.
	draining.Store(false)
	for handle, session := range map[string]string{"ops": "", "planner": "s1"} {
		if err := cfg.handleAliases.Set(handle, session); err != nil {
			t.Fatal(err)
		}
	}
	cfg.channelClaims, cfg.mentionOnlyOrder = newEventDedupCache(time.Minute), &mentionOnlyOrder{}
	replays, err := s.h.gw.mentionOnlyReplays()
	if err != nil {
		t.Fatal(err)
	}
	s.set(func(c *seatCity) { c.silent = false })
	admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009581", "please ask @planner second"))
	time.Sleep(100 * time.Millisecond)
	s.h.gw.replayMentionOnly(replays)
	s.h.wait()
	lane, _ := mentionOnlyInjections(s.gc.sessionCalls())
	if got := lane["planner"]; len(got) != 2 || !strings.Contains(got[0], "first") || !strings.Contains(got[1], "second") {
		t.Fatalf("copies to planner, in their order:\n%s", strings.Join(got, "\n---\n"))
	}
}

// An owed copy that nobody can post any more does not vanish: it stands on the receipt,
// and a mail names the line. One that is older than a day woke nobody before either, and
// is not told about at a start.
func TestMentionOnlyReplay_WhatNobodyCanPostIsSetAside(t *testing.T) {
	for _, c := range []struct {
		name  string
		age   time.Duration
		mails bool
	}{{"the registration is gone", time.Minute, true}, {"older than a day", 25 * time.Hour, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRoomRun(t, nil, nil, nil, nil)
			var mails atomic.Int32
			s.h.gw.sendLateNotice = func(context.Context, lateNotice) error { mails.Add(1); return nil }
			ev := humanMessage("1700000000.009590", "look at this")
			admitCompanyRoomMessage(t, s.h, ev)
			s.h.wait()
			if err := s.h.gw.commitReceipt(receiptOf(t, s, ev.TS), func(cur *IngressReceipt) {
				cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "gone", Reason: mentionOnlyReasonOwnThread, NotThere: true}}
			}); err != nil {
				t.Fatal(err)
			}
			later := time.Now().Add(c.age)
			s.h.gw.now = func() time.Time { return later }
			for range 2 {
				s.h.gw.replayMentionOnlyPending()
				s.h.wait()
				dispatchInflightWG.Wait()
			}
			r := receiptOf(t, s, ev.TS)
			if len(r.MentionOnlyPending) != 0 || len(r.MentionOnlySetAside) != 1 || r.MentionOnlySetAside[0].SessionID != "gone" || r.MentionOnlySetAside[0].SetAside == "" {
				t.Fatalf("pending %+v, set aside %+v", r.MentionOnlyPending, r.MentionOnlySetAside)
			}
			if (mails.Load() > 0) != c.mails {
				t.Errorf("%d mails, want some: %v", mails.Load(), c.mails)
			}
		})
	}
}

// gc never says whose the name is. After a day the line ends where a person sees it.
func TestNamedSeat_ANameThatNobodyCanPlaceEndsInTheOpen(t *testing.T) {
	s := newSeatRoomRun(t, nil, nil, nil, noAmbient)
	var mails atomic.Int32
	s.h.gw.sendLateNotice = func(context.Context, lateNotice) error { mails.Add(1); return nil }
	if err := s.h.gw.cfg.handleAliases.Set("ops", "s1"); err != nil {
		t.Fatal(err)
	}
	s.set(func(c *seatCity) { c.silent = true })
	var ahead atomic.Int64
	mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	t.Cleanup(func() { mentionOnlyNow = time.Now })
	ev := humanMessage("1700000000.009600", "please ask @ops")
	admitCompanyRoomMessage(t, s.h, ev)
	for _, later := range []time.Duration{companyUnreadAge + time.Minute, companyMentionOnlyReplayMaxAge + time.Hour} {
		time.Sleep(200 * time.Millisecond)
		ahead.Store(int64(later))
	}
	s.h.wait()
	dispatchInflightWG.Wait()
	if r := receiptOf(t, s, ev.TS); len(r.MentionOnlyPending) != 0 || len(r.MentionOnlySetAside) != 1 || r.MentionOnlySetAside[0].NamedAs != "s1" {
		t.Fatalf("pending %+v, set aside %+v, want the copy for s1 set aside", r.MentionOnlyPending, r.MentionOnlySetAside)
	}
	if mails.Load() < 2 || len(s.posts()) != 0 {
		t.Errorf("%d mails and posts %v, want a mail that it is late, one that it ended, and no post", mails.Load(), s.posts())
	}
}

// gc keeps a group for the room, and the seat takes part in it. gc drops a group's line
// whose target is no handle of the group, and a display name is none. A handle stays.
func TestNamedSeat_AGroupsCopySaysWhoIsMeantAndIsNotDropped(t *testing.T) {
	for text, target := range map[string]string{"@Planner status": "", "@quill status": "quill", "please ask Planner about the status": ""} {
		s := newSeatRun(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, map[string]identityRecord{"ci-1": {Username: "Planner"}}, nil)
		if err := s.cfg.mentionOnly.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-1", SessionName: "quill", Handle: "quill"}); err != nil {
			t.Fatal(err)
		}
		s.rooms, s.groups = map[string]string{}, map[string]string{seatRoom: "ci-1"}
		wantCopies(t, text, s.tell(t, text))
		room := s.roomCopies()
		if len(room) != 1 || room[0].ExplicitTarget != target || !strings.Contains(room[0].Text, targetedNote+"@quill") || !strings.Contains(room[0].Text, "status") {
			t.Errorf("%q: the room's copy is %+v, want the target %q", text, room, target)
		}
	}
}

// gc tells every reader of a room whose handle is not the line's target not to answer.
// So the target stays empty where others read the room too, and where gc did not say
// what it calls the seat.
func TestNamedSeat_TheRoomsTargetSilencesNobody(t *testing.T) {
	for name, tune := range map[string]func(*seatRun){
		"others take part in the room": func(s *seatRun) { s.groups = map[string]string{seatRoom: "ci-other"} },
		"gc does not say who it is":    func(s *seatRun) { s.silent = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatRun(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, nil, map[string]string{"ops": "quill-main"})
			s.rooms[seatRoom] = "quill-main"
			tune(s)
			text := "please ask @ops"
			wantCopies(t, text, s.tell(t, text))
			if room := s.roomCopies(); len(room) != 1 || room[0].ExplicitTarget != "" || !strings.Contains(room[0].Text, targetedNote+"@") {
				t.Errorf("the room's copy is %+v, want no target and the note", room)
			}
		})
	}
}

// A copy that waited goes to another session than the one it waited under. The seat's
// newer lines do not wait for it any more when it is delivered.
func TestNamedSeat_ACopyThatWaitedHoldsNoLaterLine(t *testing.T) {
	for name, c := range map[string]struct {
		sessions map[string]citySession
		text     string
		to       string
		then     string // whose lines came next
	}{
		"a member's room session is another one": {map[string]citySession{"ci-dm": {alias: "riley-dm", name: "riley-dm-1"}}, "please ask Robin", "riley-main", "riley-dm"},
		"the seat's session is being replaced":   {map[string]citySession{"ci-dm": {alias: "planner", name: "planner-desk", closed: true}}, "please ask Robin", "planner", "ci-dm"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatRoomRun(t, c.sessions, map[string]identityRecord{"ci-dm": {Username: "Robin", Alias: c.sessions["ci-dm"].alias, SessionName: c.sessions["ci-dm"].name}},
				[]DMBinding{{Agent: "riley", Session: "riley-dm"}}, noAmbient)
			order := &mentionOnlyOrder{}
			s.h.gw.cfg.mentionOnlyOrder = order
			s.set(func(c *seatCity) { c.silent = true })
			ev := humanMessage("1700000000.009610", c.text)
			admitCompanyRoomMessage(t, s.h, ev)
			if !eventually(func() bool { holds, _ := order.older("ci-dm", "1700000000.009611"); return holds }) {
				t.Fatal("the copy that waits does not hold a newer line")
			}
			s.set(func(c *seatCity) { c.silent = false })
			s.h.wait()
			wantPosts(t, c.text, s.posts(), c.to)
			for _, name := range []string{"ci-dm", c.to, c.then} {
				if holds, _ := order.older(name, "1700000000.009611"); holds {
					t.Errorf("the delivered copy still holds newer lines for %s", name)
				}
			}
		})
	}
}

// What only one room or one group leaves open does not keep the seat from its lines
// elsewhere for a day.
func TestNamedSeat_ACopyThatWaitsLongHoldsNobodyUp(t *testing.T) {
	quickLane(t)
	s := newSeatRun(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, map[string]identityRecord{"ci-1": {Username: "Quill"}}, nil)
	order := &mentionOnlyOrder{}
	s.cfg.mentionOnlyOrder, s.roomsUnread = order, true
	var ahead atomic.Int64
	mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	t.Cleanup(func() { mentionOnlyNow = time.Now })
	s.start(t, "please ask Quill")
	holds := func() bool { holds, _ := order.older("quill", "100.000902"); return holds }
	if !eventually(holds) {
		t.Fatal("the copy that waits does not hold a newer line")
	}
	ahead.Store(int64(companyUnreadAge + time.Second))
	if !eventually(func() bool { return !holds() }) {
		t.Error("the copy still holds newer lines after it was told about")
	}
	s.set(func(c *seatCity) { c.roomsUnread = false })
	if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
		t.Fatal("a lane did not end")
	}
	wantCopies(t, "please ask Quill", s.copies(), "quill")
}

// The seat's copy waits for the room's own, also when the line mentions the bot or
// answers in the seat's thread. So the room's does not wait for the seat's.
func TestNamedSeat_TheRoomsCopyAndTheSeatsDoNotWaitForEachOther(t *testing.T) {
	quickLane(t)
	s := newSeatRun(t, map[string]citySession{"ci-mayor": {alias: "mayor", name: "mayor"}}, map[string]identityRecord{"ci-mayor": {Username: "Morgan"}}, nil)
	s.rooms, s.defaultSeat = map[string]string{}, "mayor"
	begun := time.Now()
	s.start(t, "<@"+testBotUserID+"> Morgan, look at this")
	if took := time.Since(begun); took > mentionOnlyConfirmHold/2 {
		t.Errorf("the room's copy took %s", took)
	}
	if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
		t.Fatal("a lane did not end")
	}
	wantCopies(t, "Morgan", s.copies())
}

// Slack's own word for a live line's channel counts more than an answer from the time
// when nobody knew what the channel is.
func TestGroupOf_SlacksWordForALiveLineCounts(t *testing.T) {
	g := &companyGateway{}
	g.noteMpimMember("C_CHANNEL", "A0AAAAAA1", true)
	for want, ev := range map[groupKind][]slackMessageEvent{
		noGroup:     {{Type: "message", ChannelType: "channel"}, {Type: "message", ChannelType: "group"}, {Type: "message", ChannelType: "channel", Kind: "channel"}},
		groupOfSeat: {{Type: "message", ChannelType: "mpim"}, {Type: "app_mention"}, {Type: "message", ChannelType: "group", Kind: kindUnknown}, {Type: "message", ChannelType: "group", Kind: "mpim"}},
	} {
		for _, e := range ev {
			e.Channel = "C_CHANNEL"
			if got := groupOf(config{companyGateway: g}, e); got != want {
				t.Errorf("%+v is of kind %d, want %d", e, got, want)
			}
		}
	}
}
