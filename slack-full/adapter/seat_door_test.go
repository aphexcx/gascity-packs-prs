package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A named seat is known by its session's id and by nothing else, a name is read anew at every
// try, and "cannot tell" is an answer of its own (gp-h9smd). These tests bring events in and
// look at what goes out, at the mails and at the record on the disk.

// seatSelector names one registration of a word in a command.
func seatSelector(word int, session string) string { return fmt.Sprintf("w%d:%s", word, session) }

// owedView is what a record owes: copies by a session's id, and words of the line that gc has
// not placed yet.
type owedView struct {
	Rows  []rowView `json:"seat_rows"`
	Asked []struct {
		At int `json:"at"`
	} `json:"seat_asked"`
	Done []rowView `json:"seat_rows_done"`
}

func owedBy(t *testing.T, raw []byte) (held []string, asked int, done []string) {
	t.Helper()
	var v owedView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, r := range v.Rows {
		if r.Session == "" { // as the adapter before this one wrote a question
			asked++
			continue
		}
		held = append(held, r.Session+" "+r.Held)
	}
	for _, r := range v.Done {
		if r.Session != "" {
			done = append(done, strings.TrimSpace(r.Session+" "+strings.TrimPrefix(r.End+" "+r.Why, "set_aside ")))
		}
	}
	slices.Sort(held)
	slices.Sort(done)
	return held, asked + len(v.Asked), done
}

func (s *seatLane) owes(t *testing.T, ts string) (held []string, asked int, done []string) {
	t.Helper()
	r, err := s.cfg.companyGateway.store().Get(ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})
	if err != nil || r == nil {
		return nil, 0, nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return owedBy(t, raw)
}

func (s *seatLane) asks(t *testing.T, ts string, n int) func() bool {
	return func() bool { _, asked, _ := s.owes(t, ts); return asked == n }
}

func (s *seatLane) through(t *testing.T, ts string) func() bool {
	return func() bool { held, asked, _ := s.owes(t, ts); return len(held)+asked == 0 }
}

func (s *seatLane) handle(t *testing.T, handle, session string) {
	t.Helper()
	if err := s.cfg.handleAliases.Set(handle, session); err != nil {
		t.Fatal(err)
	}
}

// ofKind notes what kind of conversation the channel is, as a live message of it does.
func (s *seatLane) ofKind(kind string) {
	s.cfg.inboundLiveness.mu.Lock()
	defer s.cfg.inboundLiveness.mu.Unlock()
	s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: kind}
}

// notice brings Slack's notice that a line was edited. tune changes it first.
func (s *seatLane) notice(t *testing.T, ts, text string, tune func(notice, message map[string]any)) {
	t.Helper()
	s.lines++
	now := s.clock.now().Unix()
	message := map[string]any{"type": "message", "user": "U_PERSON", "text": text, "ts": ts, "edited": map[string]any{"user": "U_PERSON", "ts": fmt.Sprintf("%d.000000", now)}}
	notice := map[string]any{"type": "message", "subtype": "message_changed", "hidden": true, "channel": seatRoom, "channel_type": "channel",
		"ts": fmt.Sprintf("%d.%06d", now, 900+s.lines), "message": message, "previous_message": map[string]any{"type": "message", "user": "U_PERSON", "text": "words of before", "ts": ts}}
	if tune != nil {
		tune(notice, message)
	}
	raw, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	s.bring(slackEventEnvelope{Type: "event_callback", TeamID: "T1", EventID: fmt.Sprintf("Ev-notice-%d", s.lines), Event: raw})
}

// slackWithout is Slack's history with one line that cannot be read for a while.
type slackWithout struct {
	*fakeHistory
	mu     sync.Mutex
	hidden string // the line's ts
	all    bool
	reads  int
}

func (h *slackWithout) history(ctx context.Context, channel, oldest, latest string, limit int) ([]slackHistoryMessage, bool, error) {
	h.mu.Lock()
	hidden, all := h.hidden, h.all
	h.reads++
	h.mu.Unlock()
	if all {
		return nil, false, errors.New("conversations.history not ok: ratelimited (example)")
	}
	if hidden != "" && (oldest == "" || compareSlackTS(hidden, oldest) > 0) && (latest == "" || compareSlackTS(hidden, latest) < 0) {
		return nil, false, errors.New("conversations.history not ok: ratelimited (example)")
	}
	return h.fakeHistory.history(ctx, channel, oldest, latest, limit)
}

// hideAll hides every line.
func (h *slackWithout) hideAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.all = true
}

func (h *slackWithout) hide(ts string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hidden = ts
}

func (s *seatLane) slackWithout() *slackWithout {
	h := &slackWithout{fakeHistory: s.hist}
	s.cfg.inboundLiveness.fetch = h
	return h
}

func (s *seatLane) stopped(t *testing.T) {
	t.Helper()
	s.stop()
	s.clock.pass(2 * time.Second)
}

// ---- 1: the sign of an address, edited away or put there ----

func TestSeatDoor_AnEditedSignIsReadAnew(t *testing.T) {
	for name, c := range map[string]struct {
		first, then string
		to          []string
	}{
		"the sign is taken away": {"please ask @Desk about the oranges", "please ask Desk about the lemons", nil},
		"the sign is put there":  {"please ask Desk about the oranges", "please ask @Desk about the lemons", []string{"ci-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planner(), nil)
			s.identify(t, map[string]string{"ci-1": "Desk"})
			ts := fmt.Sprintf("%d.000001", s.clock.now().Unix())
			s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", c.first))
			s.bring(plainRoomEnvelope(t, "Ev-1", seatRoom, ts, "", c.first)) // it does not say what kind of conversation it is
			s.lines = 1
			s.soon(t, "the word is asked", s.asks(t, ts, 1))
			s.stopped(t)
			s.ofKind("mpim") // a group of people
			s.edit(ts, c.then)
			s.again(t)
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if to := s.posts(""); !slices.Equal(to, c.to) || len(s.posts(oranges)) != 0 {
				t.Errorf("%q went to %v, want %v", c.then, to, c.to)
			}
		})
	}
}

// ---- 2: the same event at a start, and a handle that moved ----

func TestSeatDoor_AnEventAtAStartReadsTheHandleAnew(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.silent = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the word is asked", s.asks(t, ts, 1))
	s.stopped(t)
	s.handle(t, "ops", "ci-2")
	s.set(func(c *seatCity) { c.silent = false })
	s.onStart = func() {
		s.bring(inChannel(plainRoomEnvelope(t, "Ev-redelivered", seatRoom, ts, "", orangesLine), "channel"))
	}
	s.again(t)
	s.soon(t, "nothing of the line is open", s.through(t, ts))
	s.quiet(t)
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-2"}) {
		t.Errorf("posted to %v; the handle is ci-2's when gc answers", to)
	}
}

// The handle moves in a running adapter, before gc has answered.
func TestSeatDoor_AHandleThatMovesBeforeTheAnswer(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
	s.silentOn["ci-1"] = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the word is asked", s.asks(t, ts, 1))
	s.handle(t, "ops", "ci-2")
	s.soon(t, "the line is through", s.through(t, ts))
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.quiet(t)
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-2"}) {
		t.Errorf("posted to %v, want ci-2, who has the handle at this moment", to)
	}
}

// One of two names is answered, and then its handle moves. The word has its answer: the new
// holder gets nothing.
func TestSeatDoor_AnAnsweredWordIsNotReadAgain(t *testing.T) {
	s := newSeatLane(t, planners(map[string]citySession{"ci-2": finch["ci-2"], "ci-3": {alias: "wren", name: "wren-main", lasting: "wren"}}), map[string]string{"ops": "ci-1", "desk": "ci-3"})
	s.silentOn["ci-3"] = true
	ts := s.tell(t, "please ask @ops and @desk about the oranges")
	s.soon(t, "the first has it and the second is asked", func() bool {
		_, asked, done := s.owes(t, ts)
		return asked == 1 && slices.Equal(done, []string{"ci-1 delivered"})
	})
	s.handle(t, "ops", "ci-2")
	s.pass(2 * time.Minute)
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.quiet(t)
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1", "ci-3"}) {
		t.Errorf("posted to %v, want ci-1 and ci-3", to)
	}
}

// A name that no registration has any more, while it is asked, ends with its reason in sight.
func TestSeatDoor_ARemovedNameEndsInSight(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.silent = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the word is asked", s.asks(t, ts, 1))
	s.handle(t, "ops", "")
	s.soon(t, "the word is set aside", s.through(t, ts))
	s.soon(t, "somebody is told", func() bool { return s.told() > 0 })
	if n, sign := s.told(), s.signs(ts); n != 1 || sign == 0 || len(s.posts("")) != 0 {
		t.Errorf("%d mails, %d signs, posts %v; want one mail and the sign", n, sign, s.posts(""))
	}
}

// ---- 3: which registration fits ----

func TestSeatDoor_TheSignsRankBeforeTheCase(t *testing.T) {
	for _, c := range []struct {
		text  string
		names []string
		want  []string
	}{
		{"ask @desk*night about it", []string{"Desk*Night", "Desk Night"}, []string{"Desk*Night"}},
		{"ask @Desk*Night about it", []string{"Desk*Night", "Desk Night"}, []string{"Desk*Night"}},
		{"ask @desk night about it", []string{"Desk*Night", "Desk Night"}, []string{"Desk Night"}},
		{"ask @robin front lead about it", []string{"Robin, Front Lead", "Robin Front Lead"}, []string{"Robin Front Lead"}},
		{"ask @Desk about it", []string{"Desk", "@Desk"}, []string{"@Desk"}},
		{"ask @desk about it", []string{"Desk", "@Desk"}, []string{"@Desk"}},
		{"ask @desk about it", []string{"desk", "@Desk"}, []string{"@Desk"}},
		{"ask @Desk about it", []string{"Desk", "desk"}, []string{"Desk"}},
		{"ask @DESK about it", []string{"Desk", "desk"}, []string{"Desk", "desk"}},
	} {
		ids, err := newIdentityRegistry("")
		if err != nil {
			t.Fatal(err)
		}
		for i, name := range c.names {
			if err := ids.Set(fmt.Sprintf("ci-%d", i+1), identityRecord{Username: name}); err != nil {
				t.Fatal(err)
			}
		}
		var who []string
		for _, n := range seatsNamed(config{identities: ids, handlePrefix: "@"}, nil, nil, slackMessageEvent{User: "U_PERSON", Text: c.text}, false) {
			who = append(who, c.names[int(n.Record[len(n.Record)-1]-'1')])
		}
		if slices.Sort(who); !slices.Equal(who, c.want) {
			t.Errorf("%q with the seats %q names %q, want %q", c.text, c.names, who, c.want)
		}
	}
}

// ---- 5: an app whose sign-in cannot be read ----

func TestSeatDoor_AnAppWithoutASignInIsNotAbsent(t *testing.T) {
	s := newSeatGroupRig(t)
	g := s.h.gw
	dir, joined := g.dirStore.Snapshot(), 0
	var unread, read []string
	for _, id := range g.agentAppsSnapshot().AppIDs() {
		agent, ok := dir.AgentByAppID(id)
		if !ok {
			continue
		}
		joined++
		if token, err := g.ownerTokenFor(agent.Name); err != nil || token == "" {
			unread = append(unread, id)
		} else {
			read = append(read, id)
		}
	}
	if joined < 2 || len(unread) == 0 || len(read) == 0 {
		t.Fatalf("the rig has the apps %v with a sign-in and %v without; the test needs both", read, unread)
	}
	g.mpimMembersMu.Lock()
	g.mpimMembers = nil
	g.mpimMembersMu.Unlock()
	for _, id := range read {
		g.noteMpimMember("G_HALF", id, false)
	}
	cfg := s.cfg
	cfg.companyGateway = g
	for name, ev := range map[string]slackMessageEvent{
		"a line read back":           {Type: "message", Channel: "G_HALF", Kind: "mpim"},
		"a line of an unknown group": {Type: "message", Channel: "G_HALF", Kind: kindUnknown},
		"a live line":                {Type: "message", Channel: "G_HALF", ChannelType: "mpim"},
	} {
		if got := groupOf(cfg, ev); got != groupUnread {
			t.Errorf("%s: the group is %d, and nobody could ask for one of the apps", name, got)
		}
	}
	for _, id := range unread {
		g.noteMpimMember("G_HALF", id, true)
	}
	if got := groupOf(cfg, slackMessageEvent{Type: "message", Channel: "G_HALF", Kind: "mpim"}); got != groupOfSeat {
		t.Errorf("the app is known to be in it, and the group is %d", got)
	}
}

// ---- 6: a transcript that begins after the line came in ----

func TestSeatDoor_AShortTranscriptIsNoProof(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.gc.mu.Lock()
	s.gc.silent = func(int) bool { return true } // gc takes the post, and never says how it ended
	s.gc.mu.Unlock()
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is posted", s.heldAs(t, ts, "ci-1", "posted"))
	s.stop()
	s.clock.pass(3 * time.Minute)
	s.gc.handoff(s.clock.now()) // the session reads the line, and goes on in its next conversation
	s.clock.pass(3 * time.Minute)
	s.gc.mu.Lock()
	s.gc.silent = nil
	s.gc.entries["ci-1"] = append(s.gc.entries["ci-1"], pasteEntry{s.clock.now(), "something else"})
	s.gc.mu.Unlock()
	s.end("ci-1")
	s.set(func(c *seatCity) { c.sessions["ci-3"] = planner()["ci-1"] })
	s.again(t)
	s.soon(t, "the next session has the line", s.isDelivered(t, ts, "ci-3"))
	s.mu.Lock()
	text := s.posted[len(s.posted)-1][1]
	s.mu.Unlock()
	if !strings.Contains(text, lateLineTwice) {
		t.Errorf("the next session is not told that the one before may have read the line: %q", text)
	}
	if over := s.record(t, ts).done("set_aside"); len(over) != 1 || !strings.Contains(over[0].Detail, "nobody could") {
		t.Errorf("set aside %+v, want the word that nobody could look", over)
	}
}

// ---- 7: a batch that somebody quotes ----

// The seat reads the room, and the room's copy of the line T landed nowhere. The next message
// quotes a batch of two lines, T and itself, whole and in order. That is no delivery of T.
func TestSeatDoor_AQuotedBatchIsNoDelivery(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.rooms[seatRoom], s.deaf = "planner", true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the row is held as typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.clock.pass(time.Minute)
	next := fmt.Sprintf("%d.000777", s.clock.now().Unix())
	line := func(ts, text string) externalInboundMessage {
		return externalInboundMessage{ProviderMessageID: ts, Text: text, Actor: externalActor{ID: "U_PERSON", DisplayName: "A Person"},
			Conversation: conversationRef{Provider: "slack", ConversationID: seatRoom, Kind: "room"}}
	}
	quote := formatCoalescedBlock(config{}, seatRoom, []pendingChannelInbound{{inbound: line(ts, orangesLine)}, {inbound: line(next, "and more")}})
	text := reminderOpen + extmsgEnvelopeShort.header("slack", seatRoom) + "U_PERSON (human): look what I found:\n" + quote + extmsgEnvelopeShort.footer(next, "") + "\n\nReply: example\n" + reminderClose
	s.gc.mu.Lock()
	s.gc.entries["ci-1"] = append(s.gc.entries["ci-1"], pasteEntry{s.clock.now(), text})
	s.gc.mu.Unlock()
	s.pass(4 * time.Minute)
	if held, _, done := s.owes(t, ts); len(done) != 0 || len(held) != 1 {
		t.Errorf("a quotation ended the debt: held %v, done %v", held, done)
	}
}

// ---- 8: a start, a moved handle and a newer line ----

func TestSeatDoor_AtAStartANewerLineWaitsForOneNotReadYet(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.silentOn["ci-1"], s.roomsUnread = true, true
	first := s.tell(t, "please ask @ops about the oranges first")
	s.soon(t, "the older word is asked", s.asks(t, first, 1))
	s.clock.pass(2 * time.Second)
	second := s.tell(t, "please ask @finch about the lemons second")
	s.soon(t, "the newer copy is held", s.heldAs(t, second, "ci-2", "not_posted"))
	s.stopped(t)
	s.handle(t, "ops", "ci-2")
	s.set(func(c *seatCity) { c.silentOn, c.roomsUnread = map[string]bool{}, false })
	slack := s.slackWithout()
	slack.hide(first)
	s.again(t)
	s.pass(2 * time.Minute)
	if s.goesOut("second") {
		t.Errorf("the newer line went to %v, and the older one can be the same seat's", s.posts("second"))
	}
	slack.hide("")
	s.soon(t, "both are through", func() bool { return s.through(t, first)() && s.through(t, second)() })
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.posted) != 2 || !strings.Contains(s.posted[0][1], "first") {
		t.Errorf("the seat read:\n%q", s.posted)
	}
}

// The wait for such a line has an end: five minutes after the newer copy was ready it goes out.
func TestSeatDoor_ALineNobodyCanReadHoldsFiveMinutes(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.silentOn["ci-1"] = true
	first := s.tell(t, "please ask @ops about the oranges first")
	s.soon(t, "the older word is asked", s.asks(t, first, 1))
	s.stopped(t)
	s.slackWithout().hide(first)
	s.again(t)
	second := s.tell(t, "please ask @finch about the lemons second")
	began := s.clock.now()
	s.pass(4 * time.Minute)
	if s.goesOut("second") {
		t.Errorf("after less than five minutes the newer line went to %v", s.posts("second"))
	}
	s.soonIn(t, "the newer line is through", s.isDelivered(t, second, "ci-2"), 500*time.Millisecond)
	if took := s.clock.now().Sub(began); took > time.Hour { // the exact limit: TestSeatOrder_AWaitEndsAfterFiveMinutes
		t.Errorf("it waited %s", took)
	}
}

// ---- 9: a look-up that fails ----

// An older line's word is asked. gc does not say whose the name of the room's row is, and it
// would take a post. Nobody can say then that the two are not one seat: the newer line waits,
// five minutes at most.
func TestSeatDoor_AFailedLookUpIsNoNo(t *testing.T) {
	const older, newer = "1700000000.009850", "1700000000.009860"
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-1", lasting: "riley"}}, map[string]string{"ci-riley": "Robin"}, nil, noAmbient)
	s.h.gw.cfg.deliveredIDs, s.h.gw.cfg.bindingCheck = newDeliveredIDs(), newBindingCheckCache()
	var ahead atomic.Int64
	s.h.gw.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	s.silentOn["ci-riley"], s.silentOn["riley-main"] = true, true
	cfg := s.h.gw.cfg
	cfg.companyGateway = s.h.gw
	env := inChannel(plainRoomEnvelope(t, "Ev-"+older, seatRoom, older, "", "please ask Robin about the first thing"), "channel")
	cfg.companyGateway.admitSeats(cfg, env)
	go processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, env, func() {})
	if !inTime(func() bool {
		r, _ := s.h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: seatRoom, TS: older})
		return r != nil && r.owesSeats()
	}) {
		t.Fatal("the older line's word is not asked")
	}
	s.say(t, newer, "<@U0AAAAAA2> and now the second thing")
	if s.goesOut("second thing") {
		t.Errorf("the newer line went to %v while nobody could say whose it is", s.posts("second thing"))
	}
	ahead.Store(int64(companyUnreadAge + 2*time.Minute))
	if !inTime(func() bool { s.h.gw.sweepOnce(); return len(s.posts("second thing")) == 1 }) {
		t.Error("after five minutes the newer line still waits")
	}
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
}

// ---- 10: a target that main wrote for another city ----

func TestSeatDoor_ARedriveGoesByDestinations(t *testing.T) {
	const ts = "1700000000.009871"
	setup := func(t *testing.T, remote string) (*seatRoomRun, *IngressReceipt) {
		t.Helper()
		s := newSeatRoomRun(t, nil, nil, nil, func(df *companyDirectoryFile, bf *companyBindingsFile) {
			for i, name := range []string{"one", "two"} {
				df.Agents = append(df.Agents, CompanyAgent{Name: name, AppID: fmt.Sprintf("A0AAAAAA%d", i+3), BotUserID: fmt.Sprintf("U0AAAAAA%d", i+3)})
			}
			df.Rooms[0].Members = []string{"ollie", "riley", "one", "two"}
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "one", Session: "desk"}, CompanyBinding{Room: "orchestrator-team", Agent: "two", Session: "desk", City: "second-city"})
		})
		s.say(t, ts, "look at this")
		s.h.wait()
		r := s.receipt(t, ts)
		if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
			cur.Status = ingressStatusFailed
			cur.Targets = map[string]TargetDelivery{
				companyUnboundTargetKeyPrefix + "one": {Kind: wakeKindTargeted, Status: companyTargetFailed, Agent: "one"},
				// main keyed it by the session as the row spells it, whatever its city
				companyBoundTargetKeyPrefix + "desk": {Session: "desk", City: "second-city", Kind: wakeKindTargeted, Status: remote, Agent: "two", IdempotencyKey: companyIdempotencyKey(cur.ID, "desk")},
			}
		}); err != nil {
			t.Fatal(err)
		}
		return s, r
	}
	for _, c := range []struct {
		name, remote string
		targets      []string
		want         []string
	}{
		{"both are reset", companyTargetFailed, nil, []string{"one pending /desk", "two pending second-city/desk"}},
		{"the other city's was delivered", companyTargetDelivered, []string{"one"}, []string{"one pending /desk", "two delivered second-city/desk"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, r := setup(t, c.remote)
			out, err := s.h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID, Targets: c.targets})
			var got []string
			for key, td := range s.receipt(t, ts).Targets {
				got = append(got, strings.TrimSpace(td.Agent+" "+td.Status+" "+td.City+"/"+td.Session))
				if want, _ := companyTargetIdentity(r.ID, s.h.gw.farCity(td.City), td.Session); key != want {
					t.Errorf("the target of %s stands under %q, want %q", td.Agent, key, want)
				}
				if td.Agent == "two" && td.IdempotencyKey != companyIdempotencyKey(r.ID, "desk") {
					t.Errorf("the other city's target has the repeat key %q, want the one it was written with", td.IdempotencyKey)
				}
			}
			if slices.Sort(got); !slices.Equal(got, c.want) || err != nil {
				t.Errorf("the record says %q (%+v, %v), want %q", got, out, err, c.want)
			}
		})
	}
}

// ---- 11: a person takes one registration away ----

func TestSeatDoor_AnEndedQuestionBlocksNobody(t *testing.T) {
	s := newSeatLane(t, planners(finch), nil)
	s.identify(t, map[string]string{"ci-1": "Quill", "ci-2": "Quill"})
	s.silentOn["ci-1"] = true
	ts := s.tell(t, "please ask Quill about the oranges")
	s.pass(time.Minute)
	if to := s.posts(""); len(to) != 0 {
		t.Fatalf("posted to %v while gc is silent about one of two", to)
	}
	w := httptest.NewRecorder()
	s.cfg.companyGateway.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(fmt.Sprintf(`{"receipt":%q,"question":%q}`, s.record(t, ts).ID, seatSelector(2, "ci-1")))))
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	s.soon(t, "the other one has the line", s.through(t, ts))
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.quiet(t)
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-2"}) {
		t.Errorf("posted to %v, want ci-2", to)
	}
}

// ---- 13: every end in sight ----

func signedLines(channel, ts string) int {
	mentionOnlyFailures.mu.Lock()
	defer mentionOnlyFailures.mu.Unlock()
	return len(mentionOnlyFailures.m[channel+"|"+ts])
}

func TestSeatDoor_EveryEndHasItsSignAndItsMail(t *testing.T) {
	t.Run("a listener's owed copy without a registration", func(t *testing.T) {
		s := newSeatRoomRun(t, nil, nil, nil, noAmbient)
		mails := &noticeSpy{}
		s.h.gw.sendLateNotice = mails.send
		const ts = "1700000000.009881"
		s.say(t, ts, "look at this")
		s.h.wait()
		if err := s.h.gw.commitReceipt(s.receipt(t, ts), func(cur *IngressReceipt) {
			cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "gone", Reason: mentionOnlyReasonOwnThread, NotThere: true}}
		}); err != nil {
			t.Fatal(err)
		}
		s.h.gw.replayMentionOnlyPending()
		s.h.wait()
		dispatchInflightWG.Wait()
		if len(mails.all()) == 0 || signedLines(testChannelID, ts) == 0 {
			t.Errorf("%d mails, %d signs; want both", len(mails.all()), signedLines(testChannelID, ts))
		}
	})
	t.Run("a named member without a session for the room", func(t *testing.T) {
		s, mails := deskRoom(t, "", true)
		const ts = "1700000000.009882"
		s.say(t, ts, "@desk please check")
		s.h.wait()
		dispatchInflightWG.Wait()
		if to := s.posts("please check"); len(to) != 0 {
			t.Errorf("posted to %v", to)
		}
		if len(mails.all()) == 0 || signedLines(testChannelID, ts) == 0 {
			t.Errorf("%d mails, %d signs; want both", len(mails.all()), signedLines(testChannelID, ts))
		}
	})
}

// ---- 15: a listener's owed copy whose handle changed ----

func TestSeatDoor_AListenersOwedCopyGoesOnInThisRun(t *testing.T) {
	for name, c := range map[string]struct {
		session string // as the registration and the entry spell it
		to      []string
		aside   bool
	}{
		"it bears an id":        {"ci-ear", []string{"ci-ear"}, false},
		"it bears a name alone": {"ear", nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-ear": {alias: "ear", name: "ear-main", lasting: "ear"}, "ci-other": {alias: "other", name: "other-main", lasting: "other"}}, nil, nil, noAmbient)
			mails := &noticeSpy{}
			s.h.gw.sendLateNotice = mails.send
			const ts = "1700000000.009883"
			s.say(t, ts, "@listener look at this")
			s.h.wait()
			for _, b := range []mentionOnlyBinding{{SessionID: c.session, Handle: "lookout"}, {SessionID: "ci-other", Handle: "other"}} {
				if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, b); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.h.gw.commitReceipt(s.receipt(t, ts), func(cur *IngressReceipt) {
				cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: c.session, Reason: mentionOnlyReasonHandle, NotThere: true}}
				cur.MentionOnlyLane = &MentionOnlyLaneIntent{}
			}); err != nil {
				t.Fatal(err)
			}
			s.h.gw.replayMentionOnlyPending()
			s.h.wait()
			dispatchInflightWG.Wait()
			r := s.receipt(t, ts)
			if to := s.posts("look at this"); !slices.Equal(to, c.to) || len(r.MentionOnlyPending) != 0 {
				t.Errorf("posted to %v, pending %+v; want %v and nothing left for another start", to, r.MentionOnlyPending, c.to)
			}
			if aside := len(r.MentionOnlySetAside) == 1 && len(mails.all()) > 0 && signedLines(testChannelID, ts) > 0; aside != c.aside {
				t.Errorf("set aside %+v, %d mails, %d signs; want them: %v", r.MentionOnlySetAside, len(mails.all()), signedLines(testChannelID, ts), c.aside)
			}
		})
	}
}

// ---- 16: a start that fails and is made again ----

func TestSeatDoor_AFailedStartLeavesNoPlace(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-1", lasting: "riley"}}, nil, nil, noAmbient)
	g := s.h.gw
	older := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: seatRoom, TS: "1700000000.009890"}, Kind: receiptKindSeats, Status: ingressStatusNoDelivery, ReceivedAt: time.Now().UTC(),
		SeatRows: []SeatRow{{Session: "ci-riley", Held: seatNotPosted, Names: []SeatAsk{{Record: "ci-riley", Name: "ops"}}}}}
	if _, _, err := g.store().Admit(older); err != nil {
		t.Fatal(err)
	}
	if _, err := g.seatRowsAtStart(); err != nil { // the first try, whose next step fails
		t.Fatal(err)
	}
	if err := g.commitReceipt(older, func(cur *IngressReceipt) {
		cur.endSeatRow("ci-riley", seatSetAside, seatWhyPerson, "by a command", time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.seatRowsAtStart(); err != nil {
		t.Fatal(err)
	}
	s.say(t, "1700000000.009891", "<@U0AAAAAA2> and now the second thing")
	if !inTime(func() bool { return len(s.posts("second thing")) == 1 }) {
		t.Error("the newer line waits for a copy that nobody owes")
	}
}

// ---- 17: how long an older line holds a newer one ----

func TestSeatDoor_ARefusedLineHoldsFiveMinutes(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.gc.refuse = func(_ int, _, text string) string {
		if strings.Contains(text, oranges) {
			return refusedHooksRunning
		}
		return ""
	}
	first := s.tell(t, orangesLine)
	s.soon(t, "gc refuses the older copy", s.heldAs(t, first, "ci-1", "refused"))
	s.clock.pass(2 * time.Second)
	began := s.clock.now()
	second := s.tell(t, "please ask @ops about the lemons")
	s.pass(3 * time.Minute)
	if s.goesOut("lemons") {
		t.Errorf("after three minutes the newer line went to %v", s.posts("lemons"))
	}
	s.pass(4 * time.Minute)
	s.soonIn(t, "the newer line is through", s.isDelivered(t, second, "ci-1"), 500*time.Millisecond)
	if took := s.clock.now().Sub(began); took > time.Hour { // the exact limit: TestSeatOrder_AWaitEndsAfterFiveMinutes
		t.Errorf("the newer line waited %s", took)
	}
	if held, _, _ := s.owes(t, first); !slices.Equal(held, []string{"ci-1 refused"}) {
		t.Errorf("the older debt is %v, want it held with its own tries", held)
	}
}

// ---- 18: a record that cannot be read for a moment ----

// failedReads makes the line's record unreadable, and readable again the moment the adapter
// says that it could not read it: one read fails, and the next one does not.
type failedReads struct {
	mu    sync.Mutex
	path  string
	after io.Writer
	n     int
}

func (f *failedReads) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(string(p), "record cannot be read") && f.path != "" {
		_ = os.Chmod(f.path, 0o600)
		f.path, f.n = "", f.n+1
	}
	return f.after.Write(p)
}

func TestSeatDoor_AFailedReadOfTheRecordPostsNothing(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stopped(t)
	const now = "please ask @finch about the lemons"
	s.edit(ts, now)
	s.set(func(c *seatCity) { c.roomsUnread = false })
	files, _ := filepath.Glob(filepath.Join(s.dir, "receipts", "in-*.json"))
	if len(files) != 1 {
		t.Fatalf("the records are %v", files)
	}
	reads := &failedReads{path: files[0], after: log.Writer()}
	log.SetOutput(reads)
	t.Cleanup(func() { log.SetOutput(reads.after) })
	s.cfg.draining = &atomic.Bool{}
	s.cfg.channelClaims, s.cfg.mentionOnlyOrder, s.cfg.deliveredIDs = newEventDedupCache(time.Minute), &mentionOnlyOrder{}, newDeliveredIDs()
	s.start(t)
	s.cfg.companyGateway.seatPlaces.Store(false) // the event's keeper waits here
	s.hist.mu.Lock()
	m := s.hist.byChan[seatRoom][0]
	s.hist.mu.Unlock()
	env, err := s.cfg.inboundLiveness.synthesizeEnvelope(missedMessage{channel: seatRoom, teamID: "T1", msg: m})
	if err != nil {
		t.Fatal(err)
	}
	s.bring(env)
	if err := os.Chmod(files[0], 0); err != nil {
		t.Fatal(err)
	}
	s.cfg.companyGateway.seatPlaces.Store(true)
	s.soon(t, "nothing of the line is open", s.through(t, ts))
	s.quiet(t)
	reads.mu.Lock()
	failed := reads.n
	reads.mu.Unlock()
	if failed != 1 {
		t.Fatalf("%d reads failed; the test needs one", failed)
	}
	if to, _, done := s.owes(t, ts); len(to) != 0 || !slices.Equal(s.posts(""), []string{"ci-2"}) || !slices.Equal(done, []string{"ci-1 by_a_person", "ci-2 delivered"}) {
		t.Errorf("posted to %v, the record says %v; the text of today names ci-2 alone", s.posts(""), done)
	}
}

// ---- 19: a directory that cannot be read ----

func TestSeatDoor_AnUnreadDirectoryIsNotEmpty(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-dm": {alias: "desk-dm", name: "desk-dm-main", lasting: "desk-dm"}}, nil,
		[]DMBinding{{Agent: "desk", Session: "desk-dm"}}, func(df *companyDirectoryFile, _ *companyBindingsFile) {
			df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			df.Rooms[0].AmbientWake = nil
		})
	mails := &noticeSpy{}
	s.h.gw.sendLateNotice = mails.send
	s.silent, s.h.gw.cfg.draining = true, &atomic.Bool{}
	const ts = "1700000000.009895"
	s.say(t, ts, "@desk please check")
	owes := func() (int, []string) {
		raw, err := json.Marshal(s.receipt(t, ts))
		if err != nil {
			t.Fatal(err)
		}
		held, asked, done := owedBy(t, raw)
		return len(held) + asked, done
	}
	if !inTime(func() bool { n, _ := owes(); return n == 1 }) {
		t.Fatal("the word is not asked")
	}
	s.h.gw.cfg.draining.Store(true)
	s.h.wait()
	whole, err := os.ReadFile(s.h.dirPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.h.dirPath, []byte(`{"schema_version": `), 0o600); err != nil {
		t.Fatal(err)
	}
	s.set(func(c *seatCity) { c.silent = false })
	s.h.unread = true
	s.again(t, nil)
	if s.goesOut("please check") {
		t.Errorf("without a directory the line went to %v", s.posts("please check"))
	}
	if n, _ := owes(); n != 1 || len(mails.all()) != 0 {
		t.Fatalf("the directory cannot be read: %d words are open, %d mails; want the word asked still", n, len(mails.all()))
	}
	if err := os.WriteFile(s.h.dirPath, whole, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.h.dirStore.StageReload(s.h.dirPath); err != nil {
		t.Fatal(err)
	}
	if !inTime(func() bool { n, _ := owes(); return n == 0 }) {
		t.Fatal("the directory is back, and the word stays open")
	}
	s.h.wait()
	if _, done := owes(); !slices.Equal(done, []string{"ci-dm delivered"}) {
		t.Errorf("the record says %v, want ci-dm", done)
	}
}

// ---- Slack's notice of an edit, in a running adapter ----

func TestSeatDoor_ANoticeOfAnEditIsRead(t *testing.T) {
	const first, then = orangesLine, "please ask @finch about the lemons"
	for name, c := range map[string]struct {
		history string // what Slack's history says after the edit
		tune    func(notice, message map[string]any)
		want    []string
	}{
		"whole":                      {then, nil, []string{"ci-1 by_a_person", "ci-2 delivered"}},
		"without a text":             {then, func(_, m map[string]any) { delete(m, "text") }, []string{"ci-1 by_a_person", "ci-2 delivered"}},
		"without a time":             {then, func(_, m map[string]any) { delete(m, "edited") }, []string{"ci-1 by_a_person", "ci-2 delivered"}},
		"with a time that is none":   {then, func(_, m map[string]any) { m["edited"] = map[string]any{"ts": "yesterday"} }, []string{"ci-1 by_a_person", "ci-2 delivered"}},
		"without the message":        {then, func(n, _ map[string]any) { delete(n, "message") }, nil},
		"a preview, the text is old": {first, func(_, m map[string]any) { delete(m, "edited"); m["text"] = first }, []string{"ci-1 delivered"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
			s.sawLive()
			s.roomsUnread = true
			ts := s.tell(t, first)
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			s.clock.pass(10 * time.Second)
			if c.history != first {
				s.edit(ts, c.history)
			}
			s.notice(t, ts, then, c.tune)
			s.set(func(c *seatCity) { c.roomsUnread = false })
			if c.want == nil { // nothing in it says which line it is about
				s.quiet(t)
				return
			}
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if _, _, done := s.owes(t, ts); !slices.Equal(done, c.want) {
				t.Errorf("the record says %q, want %q; posts %v", done, c.want, s.posts(""))
			}
			if to := s.posts(oranges); c.history != first && len(to) != 0 {
				t.Errorf("the text that was edited away went to %v", to)
			}
		})
	}
}

// Slack cannot be read, and the notice does not say which of two texts is the newer. Nobody
// gets either, and somebody is told.
func TestSeatDoor_WithoutAnOrderOfTheTextsNobodyGetsOne(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	slack := s.slackWithout()
	slack.hide(ts)
	const then = "please ask @finch about the lemons"
	s.edit(ts, then)
	s.notice(t, ts, then, func(_, m map[string]any) { delete(m, "edited") })
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.pass(7 * time.Minute)
	if s.goesOut("") {
		t.Errorf("a text went to %v", s.posts(""))
	}
	s.soon(t, "somebody is told", func() bool { return s.told() == 1 && s.signs(ts) > 0 })
	slack.hide("")
	s.soon(t, "nothing of the line is open", s.through(t, ts))
	if to := s.posts(""); !slices.Equal(to, []string{"ci-2"}) {
		t.Errorf("posted to %v", to)
	}
}

// The line was edited before, so the record has the time of that edit. Slack cannot be read
// now. Of two texts the times say then which one is the newer, whichever comes first. Without
// them, or without a text, nobody can tell.
func TestSeatDoor_TheTimesOfTwoEditsOrderTheTexts(t *testing.T) {
	const second, third = "please ask @finch about the lemons", "please ask @ops about the limes"
	at := func(edited string) func(_, m map[string]any) {
		return func(_, m map[string]any) { m["edited"] = map[string]any{"ts": edited} }
	}
	for name, c := range map[string]struct {
		known   string // the text on record, with its time
		text    string // of the notice
		later   bool   // its time is after the one on record, else before
		tune    func(notice, message map[string]any)
		restart bool     // the adapter starts again before Slack can be read, and Slack is behind
		blind   []string // whom a text went to while Slack could not be read
		to      []string // and after it could
	}{
		"the newer one":              {known: second, text: third, later: true, blind: []string{"ci-1"}, to: []string{"ci-1"}},
		"the older one comes late":   {known: third, text: second, blind: []string{"ci-1"}, to: []string{"ci-1"}},
		"without a text":             {known: second, text: third, later: true, tune: func(_, m map[string]any) { delete(m, "text") }, to: []string{"ci-1"}},
		"without a time":             {known: second, text: third, later: true, tune: func(_, m map[string]any) { delete(m, "edited") }, to: []string{"ci-1"}},
		"Slack is behind the notice": {known: second, text: third, later: true, restart: true, to: []string{"ci-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
			s.sawLive()
			s.roomsUnread = true
			ts := s.tell(t, "please ask @ops about the oranges first")
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			s.clock.pass(time.Minute)
			s.edit(ts, c.known) // it is read again: the record has no time of an edit yet
			known := s.clock.now().Unix()
			s.notice(t, ts, c.known, nil)
			holder := map[string]string{second: "ci-2", third: "ci-1"}[c.known]
			s.soon(t, "the record has the edit and its time", func() bool {
				return s.heldAs(t, ts, holder, "not_posted")() && strings.Contains(s.onDisk(t), fmt.Sprintf(`%d.000000`, known))
			})
			slack := s.slackWithout()
			slack.hide(ts)
			s.clock.pass(time.Minute)
			tune := at(fmt.Sprintf("%d.000000", known-30))
			if c.later {
				tune = at(fmt.Sprintf("%d.000000", known+30))
			}
			s.notice(t, ts, c.text, func(n, m map[string]any) {
				tune(n, m)
				if c.tune != nil {
					c.tune(n, m)
				}
			})
			if c.restart {
				s.soon(t, "the record has the newer text", s.heldAs(t, ts, "ci-1", "not_posted"))
				s.stopped(t)
				slack.hide("")
				s.again(t)
			}
			s.set(func(c *seatCity) { c.roomsUnread = false })
			s.pass(3 * time.Minute)
			if len(c.blind) > 0 {
				s.soon(t, "nothing of the line is open", s.through(t, ts))
			}
			if s.goesOut(""); !slices.Equal(s.posts(""), c.blind) {
				t.Fatalf("while nobody could read Slack %q went to %v, want %v", c.text, s.posts(""), c.blind)
			}
			if c.later {
				s.edit(ts, third)
			}
			slack.hide("")
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if to := s.posts(""); !slices.Equal(to, c.to) || len(s.posts("limes")) != 1 {
				t.Errorf("posted to %v, want the limes to %v alone", to, c.to)
			}
		})
	}
}

// What kind of conversation the line stands in is not known when it comes, and it is a group
// of people: a name without its sign is not for the seat there.
func TestSeatDoor_AGroupThatIsKnownLater(t *testing.T) {
	for text, to := range map[string][]string{"please ask Desk about the oranges": nil, "please ask @Desk about the oranges": {"ci-1"}} {
		s := newSeatLane(t, planner(), nil)
		s.identify(t, map[string]string{"ci-1": "Desk"})
		ts := fmt.Sprintf("%d.000001", s.clock.now().Unix())
		s.lines = 1
		s.bring(plainRoomEnvelope(t, "Ev-1", seatRoom, ts, "", text))
		s.soon(t, "the word is asked", s.asks(t, ts, 1))
		s.ofKind("mpim")
		s.soon(t, "nothing of the line is open", s.through(t, ts))
		s.quiet(t)
		if got := s.posts(""); !slices.Equal(got, to) || s.told() != 0 {
			t.Errorf("%q went to %v with %d mails, want %v", text, got, s.told(), to)
		}
		s.stop()
	}
}

// A line that is through is not worked on again when somebody edits it, and Slack is not asked.
func TestSeatDoor_AnEditOfAFinishedLineChangesNothing(t *testing.T) {
	spy := watchLog(t)
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	slack := s.slackWithout()
	ts := s.tell(t, orangesLine)
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	const then = "please ask @finch about the lemons"
	s.edit(ts, then)
	s.notice(t, ts, then, nil)
	s.pass(time.Minute)
	if to := s.posts("lemons"); len(to) != 0 || slack.reads != 0 {
		t.Errorf("posted to %v, and Slack was read %d times", to, slack.reads)
	}
	if read := spy.with("edit notice"); len(read) != 0 {
		t.Errorf("the notice was read all the same: %q", read)
	}
}

// A line that somebody deletes in a running adapter is a text that is gone.
func TestSeatDoor_ADeletedLineIsGone(t *testing.T) {
	for _, tombstone := range []bool{false, true} { // of a line with replies Slack leaves a stone
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.roomsUnread = true
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
		s.hist.mu.Lock()
		s.hist.byChan[seatRoom] = nil
		s.hist.mu.Unlock()
		if tombstone {
			s.notice(t, ts, "This message was deleted.", func(_, m map[string]any) { m["subtype"], m["user"] = "tombstone", "USLACKBOT"; delete(m, "edited") })
		} else {
			s.notice(t, ts, "", func(n, _ map[string]any) {
				n["subtype"], n["deleted_ts"] = "message_deleted", ts
				delete(n, "message")
			})
		}
		s.set(func(c *seatCity) { c.roomsUnread = false })
		s.soon(t, "nothing of the line is open", s.through(t, ts))
		s.quiet(t)
		if _, _, done := s.owes(t, ts); !slices.Equal(done, []string{"ci-1 by_a_person"}) || len(s.posts("")) != 0 || s.told() != 0 {
			t.Errorf("tombstone %v: the record says %q, posts %v, %d mails", tombstone, done, s.posts(""), s.told())
		}
	}
}

// logSpy keeps what the adapter logs.
type logSpy struct {
	mu    sync.Mutex
	lines []string
	after io.Writer
}

func (l *logSpy) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	return l.after.Write(p)
}

func watchLog(t *testing.T) *logSpy {
	t.Helper()
	spy := &logSpy{after: log.Writer()}
	log.SetOutput(spy)
	t.Cleanup(func() { log.SetOutput(spy.after) })
	return spy
}

func (l *logSpy) with(word string) (out []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, word) {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

// For each notice that it reads the adapter logs what the notice has, one line, and never a
// word of the text: not of the new one, and not of the one before.
func TestSeatDoor_TheLogHasTheShapeOfANoticeAlone(t *testing.T) {
	const secret = "please ask @finch about the marmalade"
	for name, c := range map[string]struct {
		tune func(notice, message map[string]any)
		want string
	}{
		"whole":                    {nil, "text=yes edited_ts=yes"},
		"without a text":           {func(_, m map[string]any) { delete(m, "text") }, "text=no edited_ts=yes"},
		"with a text of spaces":    {func(_, m map[string]any) { m["text"] = "  " }, "text=no edited_ts=yes"},
		"without a time":           {func(_, m map[string]any) { delete(m, "edited") }, "text=yes edited_ts=no"},
		"with a time that is none": {func(_, m map[string]any) { m["edited"] = map[string]any{"ts": "marmalade"} }, "text=yes edited_ts=no"},
		"with a time of a number":  {func(_, m map[string]any) { m["edited"] = map[string]any{"ts": 17} }, "text=yes edited_ts=no"},
		"with a text of a number":  {func(_, m map[string]any) { m["text"] = 17 }, "text=no edited_ts=yes"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
			s.roomsUnread = true
			ts := s.tell(t, orangesLine)
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			spy := watchLog(t)
			s.edit(ts, secret)
			s.notice(t, ts, secret, func(n, m map[string]any) {
				n["previous_message"].(map[string]any)["text"] = "words about marmalade"
				if c.tune != nil {
					c.tune(n, m)
				}
			})
			s.pass(30 * time.Second)
			lines := spy.with("edit notice")
			if len(lines) != 1 || !strings.HasSuffix(lines[0], fmt.Sprintf("named seat: edit notice chan=%s ts=%s %s", seatRoom, ts, c.want)) {
				t.Errorf("the log has %q, want one line that ends in %q", lines, c.want)
			}
			if words := spy.with("marmalade"); len(words) != 0 {
				t.Errorf("the log has words of the text: %q", words)
			}
		})
	}
}

// ---- one mail for one cause ----

// gc is silent. Three lines name a seat, one after the other. Each has its sign, and there is
// one mail, which names all that waited then. When gc is back and falls silent again, that is
// a new cause.
func TestSeatDoor_OneMailForOneCause(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.silent = true
	var lines []string
	for i := range 3 {
		ts := s.tell(t, fmt.Sprintf("please ask @ops about the oranges, part %d", i))
		lines = append(lines, ts)
		s.soonIn(t, "the line waits for gc", func() bool { return s.record(t, ts).Open != "" }, 100*time.Millisecond)
	}
	s.pass(9 * time.Minute)
	s.soon(t, "every line has its sign", func() bool { return s.signs(lines[0]) > 0 && s.signs(lines[1]) > 0 && s.signs(lines[2]) > 0 })
	if n := s.told(); n != 1 {
		t.Fatalf("%d mails for one cause", n)
	}
	mail := s.mails.all()[0]
	for _, ts := range lines {
		if !strings.Contains(mail.Body, ts) {
			t.Errorf("the mail does not name the line %s:\n%s", ts, mail.Body)
		}
	}
	if strings.Contains(mail.Body+mail.Subject, "oranges") {
		t.Errorf("the mail has the line's words:\n%s", mail.Body)
	}
	late := s.tell(t, "please ask @ops about the oranges, part 4")
	s.pass(7 * time.Minute)
	s.soon(t, "a later line has its sign", func() bool { return s.signs(late) > 0 })
	if n := s.told(); n != 1 {
		t.Errorf("%d mails, and the cause lasts", n)
	}
	s.set(func(c *seatCity) { c.silent = false })
	s.quiet(t)
	for _, ts := range append(lines, late) {
		if s.signs(ts) != 0 || !s.through(t, ts)() {
			t.Errorf("the line %s: %d signs, through %v", ts, s.signs(ts), s.through(t, ts)())
		}
	}
	s.set(func(c *seatCity) { c.silent = true })
	s.tell(t, "please ask @ops about the oranges, part 5")
	s.pass(7 * time.Minute)
	s.soon(t, "the next time is told anew", func() bool { return s.told() == 2 })
}

// After a day the lines are set aside. The cause had its mail, which said so, and there is no
// mail for each line then either.
func TestSeatDoor_ADayWithoutGCIsStillOneMail(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.silent = true
	lines := []string{s.tell(t, orangesLine), s.tell(t, "please ask @ops about the lemons")}
	s.pass(7 * time.Minute)
	for range 26 {
		s.clock.pass(time.Hour)
		time.Sleep(10 * time.Millisecond)
	}
	s.quiet(t)
	for _, ts := range lines {
		if s.signs(ts) == 0 || !s.through(t, ts)() {
			t.Errorf("the line %s: %d signs, through %v; want it set aside with its sign", ts, s.signs(ts), s.through(t, ts)())
		}
	}
	if n := s.told(); n != 1 || len(s.posts("")) != 0 {
		t.Errorf("%d mails for one cause, posts %v", n, s.posts(""))
	}
	if body := s.mails.all()[0].Body; !strings.Contains(body, "a day") {
		t.Errorf("the mail does not say what happens after a day:\n%s", body)
	}
}

// ---- "cannot tell" posts nothing and warns ----

func TestSeatDoor_CannotTellPostsNothingAndWarns(t *testing.T) {
	for name, c := range map[string]struct {
		before func(t *testing.T, s *seatLane)                                 // the line comes in
		start  func(t *testing.T, s *seatLane, ts string, slack *slackWithout) // before the next start, nil without one
		after  func(t *testing.T, s *seatLane, slack *slackWithout)            // the answer comes
	}{
		"gc is silent": {before: func(_ *testing.T, s *seatLane) { s.silent = true },
			after: func(_ *testing.T, s *seatLane, _ *slackWithout) { s.set(func(c *seatCity) { c.silent = false }) }},
		"gc is silent, also at the next start": {before: func(_ *testing.T, s *seatLane) { s.silent = true },
			start: func(*testing.T, *seatLane, string, *slackWithout) {},
			after: func(_ *testing.T, s *seatLane, _ *slackWithout) { s.set(func(c *seatCity) { c.silent = false }) }},
		"gc does not say who reads the room": {before: func(_ *testing.T, s *seatLane) { s.roomsUnread = true },
			after: func(_ *testing.T, s *seatLane, _ *slackWithout) { s.set(func(c *seatCity) { c.roomsUnread = false }) }},
		"Slack cannot be read at the next start": {before: func(_ *testing.T, s *seatLane) { s.silent = true },
			start: func(_ *testing.T, s *seatLane, ts string, slack *slackWithout) {
				slack.hide(ts)
				s.set(func(c *seatCity) { c.silent = false })
			},
			after: func(_ *testing.T, _ *seatLane, slack *slackWithout) { slack.hide("") }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			s.sawLive()
			slack := s.slackWithout()
			c.before(t, s)
			ts := s.tell(t, orangesLine)
			if c.start != nil {
				s.soon(t, "the word is asked", s.asks(t, ts, 1))
				s.stopped(t)
				c.start(t, s, ts, slack)
				s.again(t)
			}
			s.pass(3 * time.Minute)
			if s.told() != 0 || s.signs(ts) != 0 {
				t.Errorf("before five minutes: %d mails, %d signs", s.told(), s.signs(ts))
			}
			s.pass(4 * time.Minute)
			s.soon(t, "the line has its sign and somebody is told", func() bool { return s.signs(ts) > 0 && s.told() == 1 })
			if to := s.posts(""); len(to) != 0 {
				t.Errorf("the line went to %v", to)
			}
			c.after(t, s, slack)
			s.soon(t, "the seat has the line", s.through(t, ts))
			s.quiet(t)
			if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1"}) || s.signs(ts) != 0 || s.told() != 1 {
				t.Errorf("posted to %v, %d signs, %d mails", to, s.signs(ts), s.told())
			}
		})
	}
}

// ---- one door ----

// Every way a line comes in gives the same copies: the event, its redelivery, a read of the
// missed lines, the start's read of the records, a notice and a sweep, one after the other and
// all of them at once.
func TestSeatDoor_EveryEntryGivesTheSameCopies(t *testing.T) {
	event := func(t *testing.T, s *seatLane, ts string) {
		s.bring(inChannel(plainRoomEnvelope(t, "Ev-again-"+fmt.Sprint(s.clock.now().UnixNano()), seatRoom, ts, "", orangesLine), "channel"))
	}
	entries := map[string]func(t *testing.T, s *seatLane, ts string){
		"redelivery": event,
		"a read of missed lines": func(t *testing.T, s *seatLane, ts string) {
			env, err := s.cfg.inboundLiveness.synthesizeEnvelope(missedMessage{channel: seatRoom, teamID: "T1", msg: histMsg(ts, "U_PERSON", orangesLine)})
			if err != nil {
				t.Fatal(err)
			}
			s.bring(env)
		},
		"the start": func(t *testing.T, s *seatLane, _ string) { s.stop(); s.again(t) },
		"a notice":  func(t *testing.T, s *seatLane, ts string) { s.notice(t, ts, orangesLine, nil) },
		"the sweep": func(_ *testing.T, s *seatLane, _ string) { s.pass(2 * time.Minute); s.cfg.companyGateway.sweepOnce() },
	}
	entries["all of them"] = func(t *testing.T, s *seatLane, ts string) {
		for _, name := range []string{"redelivery", "a notice", "the start", "a read of missed lines", "the sweep", "redelivery"} {
			entries[name](t, s, ts)
		}
	}
	for name, enter := range entries {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
			s.sawLive()
			s.silent = true
			ts := s.tell(t, orangesLine)
			s.soon(t, "the word is asked", s.asks(t, ts, 1))
			s.handle(t, "ops", "ci-2")
			keeper := func() *seatLine {
				g := s.cfg.companyGateway
				g.seatMu.Lock()
				defer g.seatMu.Unlock()
				return g.seatLines[receiptID(ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})]
			}
			has := keeper()
			enter(t, s, ts)
			if now := keeper(); has == nil || (now != has && name != "the start" && name != "all of them") {
				t.Errorf("the line has another keeper now, beside the first one")
			}
			s.set(func(c *seatCity) { c.silent = false })
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if to := s.posts(oranges); !slices.Equal(to, []string{"ci-2"}) {
				t.Errorf("posted to %v, want ci-2 once", to)
			}
			if raw := s.onDisk(t); strings.Contains(raw, "oranges") {
				t.Errorf("the record has the line's words:\n%s", raw)
			}
		})
	}
}

// While a word is asked the record has its position, a fingerprint of the text and no name.
func TestSeatDoor_TheRecordOfAQuestionHasNoName(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "planner"})
	s.silent = true
	ts := s.tell(t, orangesLine)
	s.pass(6 * time.Minute)
	s.soon(t, "the word is asked, and the line has its sign", func() bool { return s.asks(t, ts, 1)() && s.signs(ts) > 0 })
	raw := s.onDisk(t)
	for _, word := range []string{"ops", "planner", "@", "oranges", "ci-1"} {
		if strings.Contains(raw, word) {
			t.Errorf("the record has %q:\n%s", word, raw)
		}
	}
}
