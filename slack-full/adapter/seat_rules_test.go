package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The rules of a named seat's owed copy that the first outside reads found broken
// (gp-9k3hg), one test or more for each.

func planners(more map[string]citySession) map[string]citySession {
	all := planner()
	for id, s := range more {
		all[id] = s
	}
	return all
}

var finch = map[string]citySession{"ci-2": {alias: "finch", name: "finch-main", lasting: "finch"}}

// ---- a member of a directory room ----

// deskRoom is a directory room with a member "desk" whose direct messages go to ci-dm, under
// the seat's display name. row is the member's row for the room, "" for none.
func deskRoom(t *testing.T, row string, wakes bool) (*seatRoomRun, *noticeSpy) {
	t.Helper()
	s := newSeatRoomRun(t, map[string]citySession{"ci-dm": {alias: "desk-dm", name: "desk-dm-main"}}, map[string]string{"ci-dm": "Service Desk"},
		[]DMBinding{{Agent: "desk", Session: "desk-dm"}}, func(df *companyDirectoryFile, bf *companyBindingsFile) {
			df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			df.Rooms[0].Members, df.Rooms[0].AmbientWake = []string{"ollie", "riley", "desk"}, nil
			if wakes {
				df.Rooms[0].MentionWake = []string{"ollie", "riley", "desk"}
			}
			if row != "" {
				bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "desk", Session: row})
			}
		})
	mails := &noticeSpy{}
	s.h.gw.sendLateNotice = mails.send
	return s, mails
}

// The member's row for the room is missing, or names a session that gc does not have. The
// line stays the room's: the member's session for direct messages does not get it, the
// room's own road has the member on its record, and somebody can see that it did not arrive.
func TestNamedSeat_AMemberWithoutARoomSessionIsNotSentElsewhere(t *testing.T) {
	for _, c := range []struct {
		name, row string
		wakes     bool
		targets   []string
		why       string
		told      bool
	}{
		{"no row", "", true, []string{"desk targeted failed "}, "refused_for_good", true},
		{"a row that names nobody", "desk-gone", true, []string{"desk targeted delivered desk-gone"}, "not_meant", false},
		{"no row, and the room lets no name wake the member", "", false, nil, "not_meant", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, mails := deskRoom(t, c.row, c.wakes)
			s.refusesStarts = true
			const ts = "1700000000.009800"
			s.say(t, ts, "Service Desk please check")
			s.h.wait()
			dispatchInflightWG.Wait()
			if to := s.posts("please check"); slices.Contains(to, "ci-dm") || slices.Contains(to, "desk-dm") {
				t.Errorf("the room's line went to the member's session for direct messages: %v", to)
			}
			var targets []string
			for _, td := range s.receipt(t, ts).Targets {
				targets = append(targets, td.Agent+" "+td.Kind+" "+td.Status+" "+td.Session)
			}
			if !slices.Equal(targets, c.targets) {
				t.Errorf("the room's road has %q, want %q", targets, c.targets)
			}
			if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{"word " + c.why}) {
				t.Errorf("the record says %q, want %q", rows, c.why)
			}
			if told := len(mails.all()) > 0; told != c.told {
				t.Errorf("%d mails, want some: %v", len(mails.all()), c.told)
			}
		})
	}
}

// The name of a member's session for direct messages is asked, and the next start has no
// directory: its file is gone for the moment. Nobody knows then that the session is a
// member's. The question stays open, and the line goes to nobody.
func TestNamedSeat_WithoutADirectoryARoomsLineGoesNowhereElse(t *testing.T) {
	s, _ := deskRoom(t, "desk-room", true)
	s.silent, s.h.gw.cfg.draining = true, &atomic.Bool{}
	const ts = "1700000000.009810"
	s.say(t, ts, "Service Desk please check")
	if !inTime(func() bool { return len(s.receipt(t, ts).SeatAsked) == 1 && s.receipt(t, ts).SeatOpen != "" }) {
		t.Fatal("the name is not asked")
	}
	s.h.gw.cfg.draining.Store(true)
	s.h.wait()
	if err := os.Remove(s.h.dirPath); err != nil {
		t.Fatal(err)
	}
	s.set(func(c *seatCity) { c.silent = false })
	s.again(t, nil)
	if s.goesOut("please check") {
		t.Errorf("without a directory the line went to %v", s.posts("please check"))
	}
	if r := s.receipt(t, ts); len(r.SeatAsked) != 1 || len(r.SeatRows)+len(r.SeatRowsDone) != 0 {
		t.Errorf("the record has %+v, %+v and %+v, want the word asked still", r.SeatAsked, r.SeatRows, r.SeatRowsDone)
	}
	s.h.gw.cfg.draining.Store(true)
}

// ---- the signs of a name ----

// Each of the signs that end a sentence can belong to a name. Then the name has it, and
// without it the line names somebody else or nobody. Behind a name that has none it is prose.
func TestNamedSeat_ASignThatBelongsToANameIsPartOfIt(t *testing.T) {
	named := func(t *testing.T, text string, names ...string) (who []string) {
		t.Helper()
		ids, err := newIdentityRegistry("")
		if err != nil {
			t.Fatal(err)
		}
		for i, name := range names {
			if err := ids.Set(fmt.Sprintf("ci-%d", i+1), identityRecord{Username: name}); err != nil {
				t.Fatal(err)
			}
		}
		for _, n := range seatsNamed(config{identities: ids, handlePrefix: "@"}, nil, nil, slackMessageEvent{User: "U_PERSON", Text: text}, false) {
			who = append(who, names[int(n.Record[len(n.Record)-1]-'1')])
		}
		slices.Sort(who)
		return who
	}
	type test struct {
		text  string
		names []string
		want  []string
	}
	var tests []test
	for _, sign := range []string{".", ",", "!", "?"} {
		behind, before := "Desk"+sign, sign+"Desk"
		for _, at := range []string{"", "@"} {
			tests = append(tests,
				test{"ask " + at + "Desk about it", []string{"Desk", behind}, []string{"Desk"}},
				test{"ask " + at + behind + " about it", []string{"Desk", behind}, []string{behind}},
				test{"ask " + at + "Desk about it", []string{behind}, nil},
				test{"ask " + at + behind + " about it", []string{"Desk"}, []string{"Desk"}},
				test{"ask " + at + behind + sign, []string{behind}, []string{behind}},
				test{"ask " + at + "Desk", []string{before}, nil},
				test{"ask " + at + before, []string{"Desk", before}, []string{before}})
		}
	}
	tests = append(tests,
		// Slack's marks for bold and the like stand around words. In a registered name they are its own.
		test{"ask Desk *Night* about it", []string{"Desk Night"}, []string{"Desk Night"}},
		test{"ask Desk Night about it", []string{"Desk *Night*"}, nil},
		test{"ask Desk Night about it", []string{"Desk *Night"}, nil},
		test{"ask Desk *Night* about it", []string{"Desk Night", "Desk *Night*"}, []string{"Desk *Night*"}},
		// The comma before a title may be left out. No other one may, and none may be put in.
		test{"ask Robin Front Lead about it", []string{"Robin, Front Lead"}, []string{"Robin, Front Lead"}},
		test{"at the Desk, Night work goes on", []string{"Desk Night"}, nil},
		test{"ask Robin Front Lead about it", []string{"Robin, Front, Lead"}, []string{"Robin, Front, Lead"}}, // by its first part
		test{"ask Robin, Front Lead now", []string{"Robin, Front, Lead", "Robin, Front Lead"}, []string{"Robin, Front Lead"}},
		test{"ask Robin", []string{"Robin,"}, nil})
	for _, c := range tests {
		if got := named(t, c.text, c.names...); !slices.Equal(got, c.want) {
			t.Errorf("%q with the seats %q names %q, want %q", c.text, c.names, got, c.want)
		}
	}
}

// Two live seats whose names differ by such a sign: the line reaches the one it names.
func TestNamedSeat_TwoSeatsThatASignTellsApart(t *testing.T) {
	s := newSeatLane(t, planners(finch), nil)
	s.identify(t, map[string]string{"ci-1": "Desk", "ci-2": "Desk!"})
	to, rows := s.copies(t, "please ask Desk about the oranges")
	wantNamed(t, "please ask Desk about the oranges", to, []string{"ci-1"}, rows, []string{"ci-1 delivered"})
}

// ---- a line that was edited before the next start ----

// sawLive notes the kind of the channel, as a live message of it does: the next start knows it.
func (s *seatLane) sawLive() {
	s.cfg.inboundLiveness.mu.Lock()
	defer s.cfg.inboundLiveness.mu.Unlock()
	s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: "channel"}
}

// edit changes a line in Slack's history, as its sender does.
func (s *seatLane) edit(ts, text string) {
	s.hist.mu.Lock()
	defer s.hist.mu.Unlock()
	for i, m := range s.hist.byChan[seatRoom] {
		if m.TS != ts {
			continue
		}
		m.Text = text
		m.Raw, _ = json.Marshal(map[string]any{"type": "message", "ts": ts, "user": m.User, "text": text,
			"edited": map[string]string{"user": m.User, "ts": fmt.Sprintf("%d.000000", s.clock.now().Unix())}})
		s.hist.byChan[seatRoom][i] = m
	}
}

// The next start reads the line again from Slack, and its sender has changed it. No word of
// the new text goes out for the old one's sake: the copy that waited is set aside, and the
// names of the new text are asked like those of a new line.
func TestSeatRow_ALineEditedBeforeTheNextStartIsReadAnew(t *testing.T) {
	for _, c := range []struct {
		name, text string
		to         []string
		rows       []string
	}{
		{"it names another seat", "please ask @finch about the lemons", []string{"ci-2"}, []string{"ci-1 by_a_person", "ci-2 delivered"}},
		{"it names nobody", "never mind the lemons", nil, []string{"ci-1 by_a_person"}},
		{"it names the same seat", "please ask @ops about the lemons", []string{"ci-1"}, []string{"ci-1 by_a_person", "ci-1 delivered"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
			s.sawLive()
			s.roomsUnread = true
			ts := s.tell(t, orangesLine)
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			s.stop()
			s.edit(ts, c.text)
			s.set(func(c *seatCity) { c.roomsUnread = false })
			s.again(t)
			s.soon(t, "the old copy is set aside", func() bool { return len(s.record(t, ts).done("set_aside")) == 1 })
			s.quiet(t)
			v := s.record(t, ts)
			if to, rows := s.posts("lemons"), v.ends(t); !slices.Equal(to, c.to) || !slices.Equal(rows, c.rows) || len(s.posts(oranges)) != 0 {
				t.Errorf("the new text went to %v, the record says %q; want %v and %q", to, rows, c.to, c.rows)
			}
			if d := v.done("set_aside")[0].Detail; !strings.Contains(d, "edited") {
				t.Errorf("the record does not say that the line was edited: %q", d)
			}
			if raw := s.onDisk(t); strings.Contains(raw, "oranges") || strings.Contains(raw, "lemons") {
				t.Errorf("the record holds the line's words: %s", raw)
			}
		})
	}
	// A copy that gc typed already is looked for, and the new text is not sent after it.
	t.Run("the copy is typed", func(t *testing.T) {
		s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
		s.sawLive()
		s.gc.typedAway(1)
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
		s.stop()
		s.edit(ts, "please ask @ops about the lemons")
		s.again(t)
		s.pass(3 * time.Minute)
		s.gc.readQueue(s.clock.now())
		s.soon(t, "the look finds the first text", s.isDelivered(t, ts, "ci-1"))
		s.quiet(t)
		if to := s.posts("lemons"); len(to) != 0 {
			t.Errorf("the new text went to %v beside the copy that was typed", to)
		}
	})
	// The session of such a copy ended. The seat's next session gets the text of today only
	// when that names the seat.
	t.Run("the session of a typed copy ended", func(t *testing.T) {
		s := newSeatLane(t, planners(finch), map[string]string{"ops": "planner", "finch": "ci-2"})
		s.sawLive()
		s.gc.typedAway(1)
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
		s.stop()
		s.edit(ts, "please ask @finch about the lemons")
		s.end("ci-1")
		s.set(func(c *seatCity) { c.sessions["ci-3"] = planner()["ci-1"] })
		s.again(t)
		s.soon(t, "every row ends", func() bool { v := s.record(t, ts); return len(v.Rows) == 0 && len(v.Done) == 2 })
		s.quiet(t)
		if to := s.posts("lemons"); !slices.Equal(to, []string{"ci-2"}) {
			t.Errorf("the new text went to %v, want ci-2 alone", to)
		}
	})
}

// The same edited line comes back by itself, as the adapter reads the lines again that it may
// have missed, before the start has taken up the record. Its new text goes to nobody for the
// old one's sake either.
func TestSeatRow_AnEditedLineThatComesBackIsReadAnew(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.edit(ts, "please ask @finch about the lemons")
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.onStart = func() {
		s.hist.mu.Lock()
		m := s.hist.byChan[seatRoom][0]
		s.hist.mu.Unlock()
		env, err := s.cfg.inboundLiveness.synthesizeEnvelope(missedMessage{channel: seatRoom, teamID: "T1", msg: m})
		if err != nil {
			t.Fatal(err)
		}
		s.bring(env)
	}
	s.again(t)
	s.quietAfter(t, ts)
	if to, rows := s.posts("lemons"), s.record(t, ts).ends(t); !slices.Equal(to, []string{"ci-2"}) || !slices.Equal(rows, []string{"ci-1 by_a_person", "ci-2 delivered"}) {
		t.Errorf("the new text went to %v, the record says %q", to, rows)
	}
}

// The start has read the edited line, and then Slack brings the first text once more: it never
// got its answer for that. The text that the sender took back goes to nobody.
func TestSeatRow_TheOlderTextThatComesLateGoesToNobody(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
	s.sawLive()
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.edit(ts, "please ask @finch about the lemons")
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.again(t)
	s.soon(t, "the new text's seat has it", func() bool { return len(s.posts("lemons")) == 1 && len(s.record(t, ts).Rows) == 0 })
	s.quiet(t)
	s.bring(inChannel(plainRoomEnvelope(t, "Ev-late-"+ts, seatRoom, ts, "", orangesLine), "channel"))
	s.quiet(t)
	if to, rows := s.posts(oranges), s.record(t, ts).ends(t); len(to) != 0 || !slices.Equal(rows, []string{"ci-1 by_a_person", "ci-2 delivered"}) {
		t.Errorf("the first text went to %v, the record says %q", to, rows)
	}
}

// The copy is typed, the sender edits the line, and the new text names the seat still. The
// session ends without having read the first text. The seat's next one gets the text of today.
func TestSeatRow_AnEditedLineThatNamesTheSeatStillHasASuccessor(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.stop()
	s.edit(ts, "please ask @ops about the lemons")
	s.again(t)
	s.soon(t, "the new text's name is ci-1's too", func() bool {
		r, err := s.cfg.companyGateway.store().Get(ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})
		return err == nil && r != nil && r.SeatEdited != "" && s.heldAs(t, ts, "ci-1", "typed")()
	})
	s.end("ci-1")
	s.set(func(c *seatCity) { c.sessions["ci-3"] = planner()["ci-1"] })
	s.soon(t, "the next session has the line", s.isDelivered(t, ts, "ci-3"))
	if to := s.posts("lemons"); !slices.Equal(to, []string{"ci-3"}) {
		t.Errorf("the new text went to %v", to)
	}
}

// ---- the log that a reply is found by ----

// A named seat's copy is found by the session's id and by none of its names: whoever has the
// alias next finds no room there that somebody else was written to in.
func TestSeatRow_TheReplyLogKnowsTheIDAlone(t *testing.T) {
	check := func(t *testing.T, s *seatLane) {
		t.Helper()
		for _, name := range []string{"planner", "planner-desk"} {
			if d := s.cfg.mentionOnlyDeliveries.forSession(name); len(d) != 0 {
				t.Errorf("under the name %s stands %+v", name, d)
			}
		}
		if d := s.cfg.mentionOnlyDeliveries.forSession("ci-1"); len(d) != 1 || d[0].SessionID != "ci-1" || d[0].Provisional {
			t.Errorf("under the id stands %+v, want the one copy, confirmed", d)
		}
	}
	t.Run("its own copy", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		ts := s.tell(t, orangesLine)
		s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
		check(t, s)
	})
	t.Run("a copy that the next start looks for", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.gc.typedAway(1)
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
		s.stop()
		s.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
		s.again(t)
		s.gc.readQueue(s.clock.now())
		s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
		check(t, s)
	})
	t.Run("the room's copy", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.rooms[seatRoom] = "planner"
		ts := s.tell(t, orangesLine)
		s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
		check(t, s)
	})
	t.Run("a mail still says the seat's name", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.cfg.companyLateLineReaders = map[string]string{"planner": "planners-reader", "*": "mayor"}
		s.start(t)
		s.gc.typedAway(1)
		s.tell(t, orangesLine)
		s.soon(t, "somebody is told", func() bool { return s.told() == 1 })
		if to := s.mails.all()[0].To; to != "planners-reader" {
			t.Errorf("the mail went to %q, want the reader of the seat's name", to)
		}
	})
}

// ---- half an answer about a group ----

// Two registered apps could be in the group. Slack said of one that it is not, and nothing of
// the other. Nobody knows then whose the group is, also when that answer was forgotten.
func TestGroupOf_HalfAnAnswerIsNone(t *testing.T) {
	s := newSeatGroupRig(t)
	g := s.h.gw
	if err := os.WriteFile(filepath.Join(g.secretsDir, "bot-token-riley.txt"), []byte("xoxb-riley"), 0o600); err != nil {
		t.Fatal(err)
	}
	apps := g.agentAppsSnapshot().AppIDs()
	dir := g.dirStore.Snapshot()
	var could []string
	for _, id := range apps {
		if agent, ok := dir.AgentByAppID(id); ok {
			if token, err := g.ownerTokenFor(agent.Name); err == nil && token != "" {
				could = append(could, id)
			}
		}
	}
	if len(could) < 2 {
		t.Fatalf("the rig has the apps %v, and %v could be in a group; the test needs two", apps, could)
	}
	cfg := s.cfg
	cfg.companyGateway = g
	forget := func() {
		g.mpimMembersMu.Lock()
		defer g.mpimMembersMu.Unlock()
		g.mpimMembers = nil
	}
	none := &companyGateway{dirStore: g.dirStore, secretsDir: g.secretsDir}
	if got := groupOf(config{companyGateway: none}, slackMessageEvent{Type: "message", Channel: "G_HALF", Kind: kindUnknown}); got != groupUnread {
		t.Errorf("no app is registered and nobody saw the conversation: it is %d", got)
	}
	for _, kind := range []string{"mpim", kindUnknown} {
		ev := slackMessageEvent{Type: "message", Channel: "G_HALF", Kind: kind}
		forget()
		if got := groupOf(cfg, ev); got != groupUnread {
			t.Errorf("%s: nobody was asked, and the group is %d", kind, got)
		}
		for i, id := range could {
			g.noteMpimMember("G_HALF", id, false)
			want := groupUnread
			if i == len(could)-1 {
				want = groupOfPeople
			}
			if got := groupOf(cfg, ev); got != want {
				t.Errorf("%s: %d of %d apps are not in it, and the group is %d, want %d", kind, i+1, len(could), got, want)
			}
		}
		g.mpimMembersMu.Lock()
		delete(g.mpimMembers, "G_HALF|"+could[0])
		g.mpimMembersMu.Unlock()
		if got := groupOf(cfg, ev); got != groupUnread {
			t.Errorf("%s: one answer is forgotten, and the group is %d", kind, got)
		}
		g.noteMpimMember("G_HALF", could[0], true)
		if got := groupOf(cfg, ev); got != groupOfSeat {
			t.Errorf("%s: an app is in it, and the group is %d", kind, got)
		}
	}
}

// ---- two roads of one event ----

// One line opens with a seat's handle and mentions the main app, which chooses a listener,
// another seat. The listener's copy is through long before the handle's. That says nothing
// about the handle's: the first seat gets the line once.
func TestSeatRow_AListenersEndIsNotTheHandlesEnd(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
	if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "finch"}); err != nil {
		t.Fatal(err)
	}
	ts := s.tell(t, "@ops: <@"+testBotUserID+"> please check, it is about the oranges")
	s.soon(t, "the first seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	if one, two := s.given("ci-1", oranges), s.given("ci-2", oranges); one != 1 || two != 1 {
		t.Errorf("the named seat was given the line %d times and the listener %d times, want once each; posts %v", one, two, s.posts(oranges))
	}
}

// ---- a name that a line says many times ----

// A line says a name twelve times. Each word is asked, and the seat gets the line once.
func TestSeatRow_ManyTimesOneNameIsOneCopy(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.silent = true
	ts := s.tell(t, "please "+strings.Repeat("@ops ", 12)+"about the oranges")
	s.soon(t, "the words are asked", func() bool { return len(s.record(t, ts).Asked) == 12 })
	s.set(func(c *seatCity) { c.silent = false })
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	if n := s.given("ci-1", oranges); n != 1 {
		t.Errorf("the seat was given the line %d times", n)
	}
	if n := len(s.cfg.companyGateway.olderOwing(ReceiptOrigin{TS: "9999999999.000001"})); n > 1 {
		t.Errorf("the line stands in %d places", n)
	}
}

// ---- the last look into a session that has ended ----

// The adapter stops with a copy that gc typed. The session reads it and ends, and the seat has
// the next one. The next start looks into the old session's transcript before it hands the
// debt over.
func TestSeatRow_TheNextStartLooksIntoTheEndedSessionFirst(t *testing.T) {
	typed := func(t *testing.T) (s *seatLane, ts string) {
		t.Helper()
		s = newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.gc.typedAway(1)
		ts = s.tell(t, orangesLine)
		s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
		s.stop()
		return s, ts
	}
	next := func(s *seatLane) {
		s.end("ci-1")
		s.set(func(c *seatCity) { c.sessions["ci-3"] = planner()["ci-1"] })
	}
	t.Run("the transcript has the line", func(t *testing.T) {
		s, ts := typed(t)
		s.clock.pass(20 * time.Second)
		s.gc.readQueue(s.clock.now())
		next(s)
		s.again(t)
		s.soon(t, "the look ends the row", s.isDelivered(t, ts, "ci-1"))
		s.quiet(t)
		if to := s.posts(oranges); len(to) != 1 {
			t.Errorf("posted to %v, and the first session had read it", to)
		}
	})
	t.Run("the transcript cannot be read at first", func(t *testing.T) {
		s, ts := typed(t)
		s.clock.pass(20 * time.Second)
		s.gc.readQueue(s.clock.now())
		next(s)
		s.gc.mu.Lock()
		s.gc.transcript = "unreadable"
		s.gc.mu.Unlock()
		s.again(t)
		s.pass(2 * time.Minute)
		if to := s.posts(oranges); len(to) != 1 {
			t.Fatalf("posted to %v while nobody could look", to)
		}
		s.gc.mu.Lock()
		s.gc.transcript = ""
		s.gc.mu.Unlock()
		s.soon(t, "the look ends the row", s.isDelivered(t, ts, "ci-1"))
	})
	t.Run("the transcript can never be read", func(t *testing.T) {
		s, ts := typed(t)
		next(s)
		s.gc.mu.Lock()
		s.gc.transcript = "unreadable"
		s.gc.mu.Unlock()
		s.again(t)
		// Each try to read it takes the adapter some seconds of real time.
		for deadline := time.Now().Add(40 * time.Second); !slices.Contains(s.posts(oranges), "ci-3"); s.pass(30 * time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("the debt did not go on: %+v", s.record(t, ts))
			}
		}
		if over := s.record(t, ts).done("set_aside"); len(over) != 1 || over[0].Why != "handed_over" || !strings.Contains(over[0].Detail, "nobody could") {
			t.Errorf("set aside %+v, want it handed over and the word that nobody could look", over)
		}
		s.mu.Lock()
		text := s.posted[len(s.posted)-1][1]
		s.mu.Unlock()
		if !strings.Contains(text, lateLineTwice) {
			t.Errorf("the next session is not told that the one before may have read it: %q", text)
		}
	})
	t.Run("the transcript does not have it", func(t *testing.T) {
		s, ts := typed(t)
		next(s)
		s.gc.mu.Lock() // what stands in the input line of a session that is over is read by nobody
		s.gc.pane = strings.Replace(emptyInputLine, "❯ ", "❯ half a sentence", 1)
		s.gc.mu.Unlock()
		s.again(t)
		s.soon(t, "the next session has the line", s.isDelivered(t, ts, "ci-3"))
		if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1", "ci-3"}) {
			t.Errorf("posted to %v", to)
		}
		if over := s.record(t, ts).done("set_aside"); len(over) != 1 || strings.Contains(over[0].Detail, "nobody could") {
			t.Errorf("set aside %+v; the transcript is whole and does not have the line", over)
		}
	})
}

// ---- a quotation of the line ----

// A message that quotes an older batch is not that batch. The text of a batch alone never
// proves that a line was in it, since all of that text can be quoted: the adapter's own note
// does, for the batch whose newest line it names.
func TestSeatLineMatch_AQuotationIsNotTheLine(t *testing.T) {
	const old, first, second, newest = "1700000000.000200", "1700000000.000300", "1700000000.000400", "1700000000.000500"
	line := func(ts, text string) externalInboundMessage {
		return externalInboundMessage{ProviderMessageID: ts, Text: text, Actor: externalActor{ID: "U_PERSON", DisplayName: "A Person"},
			Conversation: conversationRef{Provider: "slack", ConversationID: seatRoom, Kind: "room"}}
	}
	reminder := func(in externalInboundMessage) string {
		return reminderOpen + extmsgEnvelopeShort.header("slack", seatRoom) + in.Actor.ID + " (human): " + in.Text + extmsgEnvelopeShort.footer(in.ProviderMessageID, "") + "\n\nReply: example\n" + reminderClose
	}
	batch := func(before string, lines ...externalInboundMessage) string {
		var p []pendingChannelInbound
		for _, l := range lines {
			p = append(p, pendingChannelInbound{inbound: l})
		}
		last := lines[len(lines)-1]
		last.Text = before + formatCoalescedBlock(config{}, seatRoom, p)
		return reminder(last)
	}
	quote := formatCoalescedBlock(config{}, seatRoom, []pendingChannelInbound{{inbound: line(old, "please ask @ops")}, {inbound: line(first, "and more")}})
	quoteOfOne := "\n\n[" + old + "] A Person: please ask @ops"
	const typed = "1700000000.000450" // nobody wrote a line then: a person typed the mark
	head := batchHead.FindString(quote) + "example]"
	for _, c := range []struct {
		name, text string
		ts         string
		is, may    bool
	}{
		{"a message that quotes a batch", reminder(line(newest, "look what stood there:\n"+quote)), old, false, false},
		{"a message that begins with the quotation", reminder(line(newest, quote)), old, false, false},
		{"a message that quotes a line of a batch", reminder(line(newest, "it said:"+quoteOfOne)), old, false, false},
		{"a batch whose first message quotes one line", batch("", line(second, "it said:"+quoteOfOne), line(newest, "yes")), old, false, true},
		{"a batch whose first message quotes a batch", batch("", line(second, "look:\n"+quote), line(newest, "yes")), old, false, true},
		{"the first message of that batch", batch("", line(second, "look:\n"+quote), line(newest, "yes")), second, false, true},
		{"a batch behind other words that quote one", batch("[peer] look:\n"+quote+"\n\n", line(second, "no"), line(newest, "yes")), old, false, true},
		{"a batch with a mark that somebody typed", batch("", line(second, "it said:\n\n["+typed+"] A Person: yes"), line(newest, "yes")), typed, false, true},
		{"a batch behind a typed head that counts it all", batch(strings.Replace(head, "[2 ", "[3 ", 1)+quoteOfOne+"\n\n", line(second, "no"), line(newest, "yes")), old, false, true},
		{"a true batch", batch("", line(old, "please ask @ops"), line(newest, "yes")), old, false, true},
		{"the newest of a true batch", batch("", line(old, "please ask @ops"), line(newest, "yes")), newest, true, false},
		{"a true batch behind other words", batch("[peer] one more thing\n\n", line(old, "please ask @ops"), line(newest, "yes")), old, false, true},
		{"another line than those of a true batch", batch("", line(old, "please ask @ops"), line(newest, "yes")), first, false, false},
	} {
		if is, may := seatLineMatch(line(c.ts, ""), func() string { return "" }).in(c.text); is != c.is || may != c.may {
			t.Errorf("%s: is %v, may be %v; want %v and %v\n%s", c.name, is, may, c.is, c.may, c.text)
		}
		if is, _ := seatLineMatch(line(c.ts, ""), func() string { return "1700000000.000999" }).in(c.text); is != c.is {
			t.Errorf("%s: with a note of another batch it is %v", c.name, is)
		}
		// With the note of this very batch every line that has its mark in it was there.
		if is, _ := seatLineMatch(line(c.ts, ""), func() string { return newest }).in(c.text); is != (c.is || c.may) {
			t.Errorf("%s: with the batch's note it is %v, want %v", c.name, is, c.is || c.may)
		}
	}
}

// ---- what a start may post ----

// The next start looks for a copy that gc typed or that was posted, and never posts it again:
// not when the session has begun its next conversation, and not when the transcript goes on
// without the line. Somebody is told, and after a day the copy is set aside.
func TestSeatRow_AStartNeverPostsATypedOrPostedCopyAgain(t *testing.T) {
	for _, held := range []string{"typed", "posted"} {
		for name, then := range map[string]func(s *seatLane){
			"the session's next conversation":         func(s *seatLane) { s.gc.handoff(s.clock.now()) },
			"the same conversation, without the line": func(s *seatLane) { s.gc.mu.Lock(); s.gc.queued, s.gc.working = nil, false; s.gc.mu.Unlock() },
		} {
			t.Run(held+", "+name, func(t *testing.T) {
				s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
				s.gc.typedAway(1)
				if held == "posted" {
					s.gc.mu.Lock()
					s.gc.silent = func(int) bool { return true }
					s.gc.mu.Unlock()
				}
				ts := s.tell(t, orangesLine)
				s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", held))
				s.stop()
				s.clock.pass(30 * time.Second)
				then(s)
				s.gc.mu.Lock()
				s.gc.silent = nil
				s.gc.mu.Unlock()
				s.again(t)
				for range 8 {
					s.pass(3 * time.Minute)
					s.gc.endTurn(s.clock.now())
				}
				s.soon(t, "somebody is told", func() bool { return s.told() == 1 })
				if to := s.posts(oranges); len(to) != 1 {
					t.Errorf("the start posted it again: %v", to)
				}
				if v := s.record(t, ts); len(v.Rows) != 1 {
					t.Errorf("after 24 minutes the record has %+v; want the row held", v)
				}
				if body := s.mails.all()[0].Body; !strings.Contains(body, "does not post it again") {
					t.Errorf("the mail says %q", body)
				}
				s.clock.pass(10 * time.Second)
				newer := s.tell(t, "please ask @ops about the lemons")
				s.soon(t, "the seat's next line does not wait for it", s.isDelivered(t, newer, "ci-1"))
			})
		}
	}
}

// The seat reads the room, and nobody could look whether the room's copy arrived. Its own copy
// never went out. The start after the next one still posts it, when the look finds nothing.
func TestSeatRow_ACopyThatOnlyWaitedForALookIsNotPosted(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.rooms[seatRoom], s.deaf, s.roomsUnread = "planner", true, true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.gc.mu.Lock()
	s.gc.transcript = "starts later" // it does not reach back to the line
	s.gc.mu.Unlock()
	s.again(t)
	s.pass(3 * time.Minute)
	if v := s.record(t, ts); len(v.Rows) != 1 || v.Rows[0].Held != "not_posted" || len(s.posts(oranges)) != 0 {
		t.Fatalf("nobody could look: %+v, posts %v; want the row as not posted", v, s.posts(oranges))
	}
	s.stop()
	s.gc.mu.Lock()
	s.gc.transcript = ""
	s.gc.mu.Unlock()
	s.again(t)
	s.soon(t, "the look finds nothing and the copy goes out", s.isDelivered(t, ts, "ci-1"))
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1"}) {
		t.Errorf("posted to %v", to)
	}
}

// The conversation that a copy was typed into is over, and the next one has just begun. The
// copy is not posted into it after a restart, and so no newer line waits for that.
func TestSeatRow_ACopyThatIsOnlyLookedForHoldsNoNewerLine(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.stop()
	s.clock.pass(30 * time.Second)
	s.gc.handoff(s.clock.now())
	s.again(t)
	s.pass(time.Minute)
	began := s.clock.now()
	newer := s.tell(t, "please ask @ops about the lemons")
	s.soonIn(t, "the newer line is through", s.isDelivered(t, newer, "ci-1"), 50*time.Millisecond)
	if took := s.clock.now().Sub(began); took > 4*time.Minute {
		t.Errorf("the newer line waited %s", took)
	}
	if v := s.record(t, ts); len(v.Rows) != 1 {
		t.Errorf("the older copy: %+v, want it held still", v)
	}
}

// gc takes a post and does not vouch that it reached the session. The seat's copy is looked for
// then, and not posted a second time at once.
func TestSeatRow_AnUnvouchedPostIsLookedForFirst(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.cfg.deliveryReceiptGate = true
	s.start(t)
	s.gc.mu.Lock()
	s.gc.transcript = "unreadable"
	s.gc.mu.Unlock()
	s.answers = `{"delivery":{"receipt_id":"rcpt-1","status":"failed","members":[{"session_id":"ci-1","status":"failed"}]}}`
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is posted", func() bool { return len(s.posts(oranges)) > 0 && s.heldAs(t, ts, "ci-1", "posted")() })
	time.Sleep(500 * time.Millisecond)
	if to := s.posts(oranges); len(to) != 1 {
		t.Errorf("posted %d times before anybody looked", len(to))
	}
}

// ---- one order for each seat, over all roads ----

// inTime waits for something that is to happen, also on a slow machine.
func inTime(done func() bool) bool {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return true
		}
	}
	return false
}

// goesOut waits a moment for a post that is not to come, and says whether it came.
func (c *seatCity) goesOut(text string) bool {
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if len(c.posts(text)) > 0 {
			return true
		}
	}
	return false
}

// An older line names the member of a directory room in another channel, and its copy waits.
// The member's next line in the room waits behind it, for five minutes at most. And the other
// way round: a copy waits behind an older line of the room.
func TestSeatRow_TheRoomsRoadAndTheSeatsCopiesKeepOneOrder(t *testing.T) {
	const older, newer = "1700000000.009850", "1700000000.009860"
	run := func(t *testing.T) *seatRoomRun {
		t.Helper()
		s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-1", lasting: "riley"}}, map[string]string{"ci-riley": "Robin"}, nil, noAmbient)
		s.h.gw.cfg.deliveredIDs, s.h.gw.cfg.bindingCheck = newDeliveredIDs(), newBindingCheckCache()
		return s
	}
	elsewhere := func(t *testing.T, s *seatRoomRun, ts, text string) {
		t.Helper()
		cfg := s.h.gw.cfg
		cfg.companyGateway = s.h.gw
		env := inChannel(plainRoomEnvelope(t, "Ev-"+ts, seatRoom, ts, "", text), "channel")
		cfg.companyGateway.admitSeats(cfg, env)
		go processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, env, func() {})
	}
	t.Run("the room's line waits", func(t *testing.T) {
		s := run(t)
		s.rooms[seatRoom], s.roomsUnread = "somebody-else", true
		elsewhere(t, s, older, "please ask Robin about the first thing")
		if !inTime(func() bool {
			r, _ := s.h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: seatRoom, TS: older})
			return r != nil && len(r.SeatRows) == 1 && r.SeatRows[0].Session == "ci-riley"
		}) {
			t.Fatal("the older line's copy is not held")
		}
		s.say(t, newer, "<@U0AAAAAA2> and now the second thing")
		if s.goesOut("second thing") {
			t.Errorf("the newer line went to %v before the older one", s.posts("second thing"))
		}
		s.set(func(c *seatCity) { c.roomsUnread = false })
		if !inTime(func() bool { s.h.gw.sweepOnce(); return len(s.posts("second thing")) == 1 }) {
			t.Fatal("the room's line never went out")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if first := s.posted[0][1]; !strings.Contains(first, "first thing") {
			t.Errorf("the seat read first: %q", first)
		}
	})
	// The older line's name is only asked, by the session's id. The room's row has its alias.
	t.Run("the room's line waits for a question", func(t *testing.T) {
		s := run(t)
		s.silentOn["ci-riley"] = true
		elsewhere(t, s, older, "please ask Robin about the first thing")
		if !inTime(func() bool { return len(s.h.gw.olderOwing(ReceiptOrigin{TS: newer})) == 1 }) {
			t.Fatal("the older line has no place")
		}
		s.say(t, newer, "<@U0AAAAAA2> and now the second thing")
		if s.goesOut("second thing") {
			t.Errorf("the newer line went to %v before the older one", s.posts("second thing"))
		}
		s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
		if !inTime(func() bool { s.h.gw.sweepOnce(); return len(s.posts("second thing")) == 1 }) {
			t.Fatal("the room's line never went out")
		}
	})
	t.Run("the seat's copy waits", func(t *testing.T) {
		s := run(t)
		s.rooms[seatRoom] = "somebody-else"
		r := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: older}, Status: ingressStatusRouting, ReceivedAt: time.Now().UTC()}
		key, idem := companyTargetIdentity(receiptID(r.Origin), "", "riley-main")
		r.Targets = map[string]TargetDelivery{key: {Session: "riley-main", Agent: "riley", Kind: wakeKindTargeted, Status: companyTargetPending, IdempotencyKey: idem, Waited: true, Refusals: 1, RetryAt: time.Now().Add(time.Hour)}}
		if _, _, err := s.h.gw.store().Admit(r); err != nil {
			t.Fatal(err)
		}
		s.h.gw.noteHeldLines(r, false)
		if !s.h.gw.inIndex(heldLineSession(TargetDelivery{Session: "riley-main"}), receiptID(r.Origin)) {
			t.Fatal("the room's older line is not held")
		}
		elsewhere(t, s, newer, "please ask Robin about the second thing")
		if s.goesOut("second thing") {
			t.Errorf("the seat's copy went to %v before the room's older line", s.posts("second thing"))
		}
		if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
			td := cur.Targets[key]
			td.Status = companyTargetDelivered
			cur.Targets[key], cur.Status = td, ingressStatusDelivered
		}); err != nil {
			t.Fatal(err)
		}
		if !inTime(func() bool { return len(s.posts("second thing")) == 1 }) {
			t.Error("the copy did not go out after the older line")
		}
	})
}

// A line comes in while the start has not yet read what the last run left. The older line for
// the same seat, which stands on the disk, goes first.
func TestSeatRow_ANewLineWaitsForTheLastRunsPlaces(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	first := s.tell(t, "please ask @ops about the oranges first")
	s.soon(t, "the older copy is held", s.heldAs(t, first, "ci-1", "not_posted"))
	s.stop()
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.clock.pass(2 * time.Second)
	var second string
	s.onStart = func() { // the start has not begun to read
		second = s.tell(t, "please ask @ops about the lemons second")
		s.pass(20 * time.Second)
		if s.goesOut("second") {
			t.Error("the newer line went out before the start had read what is owed")
		}
	}
	s.again(t)
	s.soon(t, "both lines are through", func() bool {
		return len(s.record(t, second).Rows)+len(s.record(t, first).Rows) == 0 && len(s.posts("")) == 2
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.Contains(s.posted[0][1], "first") {
		t.Errorf("the seat read:\n%q", s.posted)
	}
}

// The start reads the named lines first and the lines of the company rooms after them. A new
// named line waits until it has both: when the gate opens, the room's older line has its place.
func TestSeatRow_TheGateOpensAfterEveryRoadsPlaces(t *testing.T) {
	s := newSeatRoomRun(t, nil, nil, nil, noAmbient)
	store := s.h.gw.store()
	for i := range 80 { // so that reading them takes a moment
		if _, _, err := store.Admit(&IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: seatRoom, TS: fmt.Sprintf("1700000000.%06d", i)}, Kind: receiptKindSeats, Status: ingressStatusNoDelivery, ReceivedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	r := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1700000000.009840"}, Status: ingressStatusRouting, ReceivedAt: time.Now().UTC()}
	key, idem := companyTargetIdentity(receiptID(r.Origin), "", "riley-main")
	r.Targets = map[string]TargetDelivery{key: {Session: "riley-main", Agent: "riley", Kind: wakeKindTargeted, Status: companyTargetPending, IdempotencyKey: idem, Waited: true, Refusals: 1, RetryAt: time.Now().Add(time.Hour)}}
	if _, _, err := store.Admit(r); err != nil {
		t.Fatal(err)
	}
	s.again(t, nil)
	g := s.h.gw
	for deadline := time.Now().Add(20 * time.Second); !g.seatPlaces.Load(); {
		if time.Now().After(deadline) {
			t.Fatal("the start never opened the gate")
		}
	}
	if !g.inIndex(heldLineSession(TargetDelivery{Session: "riley-main"}), receiptID(r.Origin)) {
		t.Error("the gate is open before the room's older line has its place")
	}
}

// ---- the names of a line at the next start ----

// Nobody was found for a name before the adapter stopped, and its registration changed since.
// The next start asks for the name anew, with every record that has it now.
func TestSeatRow_AnAskedNameIsLookedUpAnewAtAStart(t *testing.T) {
	t.Run("the handle is another session's now", func(t *testing.T) {
		s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
		s.sawLive()
		s.silent = true
		ts := s.tell(t, orangesLine)
		s.soon(t, "the name is asked", func() bool { return len(s.record(t, ts).Rows) == 1 })
		s.stop()
		if err := s.cfg.handleAliases.Set("ops", "ci-2"); err != nil {
			t.Fatal(err)
		}
		s.set(func(c *seatCity) { c.silent = false })
		s.again(t)
		s.quietAfter(t, ts)
		if to, rows := s.posts(oranges), s.record(t, ts).ends(t); !slices.Equal(to, []string{"ci-2"}) || !slices.Equal(rows, []string{"ci-2 delivered"}) || s.told() != 0 {
			t.Errorf("posted to %v, the record says %q, %d mails; want ci-2 alone and no mail", to, rows, s.told())
		}
	})
	t.Run("one more seat has the name", func(t *testing.T) {
		s := newSeatLane(t, planners(finch), nil)
		s.sawLive()
		s.identify(t, map[string]string{"ci-1": "Quill"})
		s.silent = true
		ts := s.tell(t, "please ask @Quill about the oranges")
		s.soon(t, "the name is asked", func() bool { return len(s.record(t, ts).Rows) == 1 })
		s.stop()
		if err := s.cfg.identities.Set("ci-2", identityRecord{Username: "Quill"}); err != nil {
			t.Fatal(err)
		}
		s.set(func(c *seatCity) { c.silent = false })
		s.again(t)
		s.quietAfter(t, ts)
		to := s.posts(oranges)
		slices.Sort(to)
		if rows := s.record(t, ts).ends(t); !slices.Equal(to, []string{"ci-1", "ci-2"}) || !slices.Equal(rows, []string{"ci-1 delivered", "ci-2 delivered"}) {
			t.Errorf("posted to %v, the record says %q; want both seats", to, rows)
		}
	})
	t.Run("a name that is settled stays settled", func(t *testing.T) {
		s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "desk": "ci-gone"})
		s.sawLive()
		s.silentOn["ci-gone"] = true
		ts := s.tell(t, "please ask @ops and @desk about the oranges")
		s.soon(t, "the first seat has it, the second name is asked", func() bool { v := s.record(t, ts); return len(v.done("delivered")) == 1 && len(v.Rows) == 1 })
		s.stop()
		if err := s.cfg.handleAliases.Set("ops", "ci-2"); err != nil {
			t.Fatal(err)
		}
		s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
		s.again(t)
		s.quietAfter(t, ts)
		if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1"}) {
			t.Errorf("posted to %v; the name was ci-1's when the line came in, and it has it", to)
		}
	})
}

// quietAfter waits until the start has taken a line up and no lane has work left.
func (s *seatLane) quietAfter(t *testing.T, ts string) {
	t.Helper()
	s.soon(t, "nothing of the line is open", func() bool { return len(s.record(t, ts).Rows) == 0 })
	s.quiet(t)
}

// ---- the commands ----

// Two agents of the room had no session when the line came. Their rows are repaired, and both
// sessions are called desk, here and in another city. A command names one of them, or is
// refused, and none takes the place of a target that is there already.
func TestCompanyTargets_ACommandSelectsByDestination(t *testing.T) {
	setup := func(t *testing.T, more ...TargetDelivery) (*seatRoomRun, *IngressReceipt) {
		t.Helper()
		s := newSeatRoomRun(t, nil, nil, nil, func(df *companyDirectoryFile, bf *companyBindingsFile) {
			for i, name := range []string{"one", "two"} {
				df.Agents = append(df.Agents, CompanyAgent{Name: name, AppID: fmt.Sprintf("A0AAAAAA%d", i+3), BotUserID: fmt.Sprintf("U0AAAAAA%d", i+3)})
			}
			df.Rooms[0].Members = []string{"ollie", "riley", "one", "two"}
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "one", Session: "desk"}, CompanyBinding{Room: "orchestrator-team", Agent: "two", Session: "desk", City: "second-city"})
		})
		const ts = "1700000000.009870"
		s.say(t, ts, "look at this")
		s.h.wait()
		r := s.receipt(t, ts)
		if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
			cur.Status, cur.Targets = ingressStatusFailed, map[string]TargetDelivery{}
			for _, agent := range []string{"one", "two"} {
				cur.Targets[companyUnboundTargetKeyPrefix+agent] = TargetDelivery{Kind: wakeKindTargeted, Status: companyTargetFailed, Agent: agent}
			}
			for _, td := range more {
				key, idem := companyTargetIdentity(cur.ID, td.City, td.Session)
				td.IdempotencyKey = idem
				cur.Targets[key] = td
			}
		}); err != nil {
			t.Fatal(err)
		}
		return s, r
	}
	state := func(r *IngressReceipt) (out []string) {
		for _, td := range r.Targets {
			out = append(out, strings.TrimSpace(td.Agent+" "+td.Status+" "+td.City+"/"+td.Session))
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		target    string
		want      []string
		ambiguous bool
	}{
		{"second-city/desk", []string{"one failed /", "two pending second-city/desk"}, false},
		{"test-city/desk", []string{"one pending /desk", "two failed /"}, false},
		{"desk", []string{"one failed /", "two failed /"}, true},
		{"one", []string{"one pending /desk", "two failed /"}, false},
		{"", []string{"one pending /desk", "two pending second-city/desk"}, false},
	} {
		s, r := setup(t)
		body := companyRedriveRequest{Receipt: r.ID}
		if c.target != "" {
			body.Targets = []string{c.target}
		}
		out, err := s.h.gw.applyRedrive(r, body)
		if got := state(s.receipt(t, r.Origin.TS)); !slices.Equal(got, c.want) || (len(out.ambiguous) > 0) != c.ambiguous || err != nil {
			t.Errorf("--target %q: the record says %q (%+v, %v), want %q", c.target, got, out, err, c.want)
		}
	}
	for _, status := range []string{companyTargetDelivered, companyTargetPending, companyTargetFailed} {
		s, r := setup(t, TargetDelivery{Session: "desk", Status: status, Kind: wakeKindTargeted, Agent: "ollie", Detail: "attempts_exhausted: example", Attempts: 7})
		before := state(r)
		w := httptest.NewRecorder()
		s.h.gw.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive", strings.NewReader(fmt.Sprintf(`{"receipt":%q,"targets":["one"]}`, r.ID))))
		if got := state(s.receipt(t, r.Origin.TS)); !slices.Equal(got, before) || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "desk has a target of its own there, which is "+status) {
			t.Errorf("a %s target has the place: HTTP %d %s, the record says %q, want a refusal that names it and %q", status, w.Code, w.Body, got, before)
		}
	}
	// Two targets that would become one are refused too.
	s, r := setup(t)
	bf := baseBindingsFile()
	bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "one", Session: "desk"}, CompanyBinding{Room: "orchestrator-team", Agent: "two", Session: "desk"})
	if err := os.WriteFile(s.h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.h.bindStore.Load(s.h.bindPath, s.h.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
	before := state(r)
	if out, err := s.h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID}); err != nil || len(out.occupied) == 0 {
		t.Errorf("two targets went to one session: %+v, %v", out, err)
	}
	if got := state(s.receipt(t, r.Origin.TS)); !slices.Equal(got, before) {
		t.Errorf("the record says %q, want %q", got, before)
	}
}

// A line says one name of two seats twice. The command that ends one word ends one, or none,
// and one that names a registration takes that alone from the word. The listing's selectors
// say which.
func TestSeatRow_ACommandEndsOneQuestionOrNone(t *testing.T) {
	s := newSeatLane(t, planners(finch), nil)
	s.identify(t, map[string]string{"ci-1": "Quill", "ci-2": "Quill"})
	s.silent = true
	ts := s.tell(t, "please ask Quill about the oranges, and Quill about the lemons")
	s.soon(t, "two words are asked", func() bool { return len(s.record(t, ts).Asked) == 2 })
	id := s.record(t, ts).ID
	end := func(body map[string]string) (int, string) {
		body["receipt"] = id
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		s.cfg.companyGateway.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(string(raw))))
		return w.Code, w.Body.String()
	}
	for _, body := range []map[string]string{{}, {"session": "ci-1", "question": "w2"}, {"question": "2"}, {"question": "-1"}, {"question": "x2"}, {"question": "m0"}, {"question": "w2:"}, {"name": "Quill"}} {
		if code, said := end(body); code != http.StatusBadRequest || len(s.record(t, ts).Asked) != 2 {
			t.Errorf("%v: HTTP %d %s, want 400", body, code, said)
		}
	}
	for _, body := range []map[string]string{{"question": "w3"}, {"question": "m1"}, {"session": "ci-1"}} {
		if code, said := end(body); code != http.StatusNotFound || len(s.record(t, ts).Asked) != 2 {
			t.Errorf("%v: HTTP %d %s, want 404", body, code, said)
		}
	}
	if code, said := end(map[string]string{"question": "w2"}); code != http.StatusOK || len(s.record(t, ts).Asked) != 1 || s.record(t, ts).Asked[0].At != 7 {
		t.Errorf("HTTP %d %s, and %+v is asked; want the other word", code, said, s.record(t, ts).Asked)
	}
	if code, said := end(map[string]string{"question": "w2"}); code != http.StatusNotFound {
		t.Errorf("the same word again: HTTP %d %s", code, said)
	}
	for _, not := range []string{"ci-1", "ci-1", "ci-2"} { // twice is once, and no registration is left after the last
		if code, said := end(map[string]string{"question": "w7:" + not}); code != http.StatusOK {
			t.Errorf("%s: HTTP %d %s", not, code, said)
		}
	}
	s.soon(t, "nothing is asked any more", func() bool { return len(s.record(t, ts).Asked) == 0 })
	s.set(func(c *seatCity) { c.silent = false })
	s.quiet(t)
	if rows := s.record(t, ts).ends(t); !slices.Equal(rows, []string{"word by_a_person", "word by_a_person"}) || len(s.posts("")) != 0 || s.told() != 0 || s.signs(ts) != 0 {
		t.Errorf("the record says %q, posts %v, %d mails, %d signs", rows, s.posts(""), s.told(), s.signs(ts))
	}
}

// ---- the listeners' owed copies at a start ----

// The last run left a listener's copy owed, and did not finish choosing among the room's
// listeners. Its registration is gone, or its session is a member of the room now. The copy
// does not vanish: the room's road has the line for the member, or it is set aside in sight.
func TestMentionOnlyReplay_NoEntryLeavesWithoutAReason(t *testing.T) {
	for _, c := range []struct {
		name    string
		lane    bool   // the choice is not finished
		session string // of the entry
		road    string // the state of the room's own target for that session, "" for none
		mails   bool
	}{
		{"gone, the choice is open", true, "gone", "", true},
		{"gone", false, "gone", "", true},
		{"a member now, and the room's road has nothing", false, "riley-main", "", true},
		{"a member now, the choice is open", true, "riley-main", "", true},
		{"a member now, and the room's road failed", false, "riley-main", companyTargetFailed, true},
		{"a member now, and the room's road has the line", false, "riley-main", companyTargetDelivered, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRoomRun(t, nil, nil, nil, noAmbient)
			mails := &noticeSpy{}
			s.h.gw.sendLateNotice = mails.send
			const ts = "1700000000.009880"
			s.say(t, ts, "look at this")
			s.h.wait()
			if c.session != "gone" {
				if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: c.session}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.h.gw.commitReceipt(s.receipt(t, ts), func(cur *IngressReceipt) {
				cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: c.session, Reason: mentionOnlyReasonOwnThread, NotThere: true}}
				if c.lane {
					cur.MentionOnlyLane = &MentionOnlyLaneIntent{}
				}
				cur.Targets = nil
				if c.road != "" {
					key, idem := companyTargetIdentity(cur.ID, "", c.session)
					cur.Targets = map[string]TargetDelivery{key: {Session: c.session, Status: c.road, Kind: wakeKindTargeted, IdempotencyKey: idem, Agent: "riley"}}
				}
			}); err != nil {
				t.Fatal(err)
			}
			for start := range 2 { // the first one does it, and the next one nothing more
				s.h.gw.replayMentionOnlyPending()
				s.h.wait()
				dispatchInflightWG.Wait()
				r := s.receipt(t, ts)
				if len(r.MentionOnlyPending) != 0 || len(r.MentionOnlySetAside) != 1 || r.MentionOnlySetAside[0].SessionID != c.session || r.MentionOnlySetAside[0].SetAside == "" {
					t.Fatalf("start %d: pending %+v, set aside %+v", start+1, r.MentionOnlyPending, r.MentionOnlySetAside)
				}
				woken := 0
				for _, m := range mails.all() {
					if m.Wake {
						woken++
					}
				}
				if (woken == 1) != c.mails || woken > 1 {
					t.Errorf("start %d: %d mails, want one: %v", start+1, woken, c.mails)
				}
			}
			if to := s.posts("look at this"); len(to) != 0 {
				t.Errorf("posted to %v", to)
			}
		})
	}
}

// ---- a channel in digest mode ----

// The seat reads a channel whose lines go out together once an hour. Its copy waits for that,
// however long after the ten minutes it is, and nobody is told: the channel is set up so. When
// the time for it has passed without the room's copy, the seat's own goes out.
func TestSeatRow_ADigestIsWaitedFor(t *testing.T) {
	run := func(t *testing.T) *seatLane {
		t.Helper()
		reg, err := newDeliveryPolicyRegistry(writeDeliveryPolicyFile(t, fmt.Sprintf(`{"channels": {%q: {"mode": "digest", "interval_minutes": 60}}}`, seatRoom)))
		if err != nil {
			t.Fatal(err)
		}
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.rooms[seatRoom] = "planner"
		s.cfg.coalescer = newInboundCoalescer(time.Hour, reg)
		s.cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
			return deliverCoalescedBatch(s.cfg, channel, batch) // of the run that flushes
		}
		s.start(t)
		return s
	}
	flush := func(s *seatLane) {
		c := s.cfg.coalescer
		c.mu.Lock()
		batch, mu, ok := c.takeLocked(seatRoom)
		c.mu.Unlock()
		if ok {
			c.deliverBatch(seatRoom, batch, mu)
		}
	}
	waits := func(t *testing.T, s *seatLane, ts string) {
		t.Helper()
		s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
		s.pass(50 * time.Minute)
		if to := s.posts(oranges); len(to) != 0 || s.told() != 0 || s.signs(ts) != 0 {
			t.Fatalf("before the digest was due: posted to %v, %d mails, %d signs", to, s.told(), s.signs(ts))
		}
	}
	t.Run("it comes", func(t *testing.T) {
		s := run(t)
		ts := s.tell(t, orangesLine)
		waits(t, s, ts)
		flush(s)
		s.soon(t, "the seat has the line by the digest", s.isDelivered(t, ts, "ci-1"))
		s.quiet(t)
		if n := s.given("ci-1", oranges); n != 1 || len(s.posts(oranges)) != 0 {
			t.Errorf("the seat was given the line %d times, with posts to %v", n, s.posts(oranges))
		}
	})
	t.Run("the adapter restarts meanwhile", func(t *testing.T) {
		s := run(t)
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
		s.stop()
		s.again(t) // the spool has put the buffer back
		waits(t, s, ts)
		flush(s)
		s.soon(t, "the seat has the line by the digest", s.isDelivered(t, ts, "ci-1"))
		if n := s.given("ci-1", oranges); n != 1 {
			t.Errorf("the seat was given the line %d times", n)
		}
	})
	t.Run("it never comes", func(t *testing.T) {
		s := run(t)
		ts := s.tell(t, orangesLine)
		waits(t, s, ts)
		c := s.cfg.coalescer
		c.mu.Lock()
		delete(c.pending, seatRoom)
		c.mu.Unlock()
		s.pass(15 * time.Minute)
		if to := s.posts(oranges); len(to) != 0 {
			t.Errorf("five minutes after it was due the copy went to %v; it has ten", to)
		}
		s.pass(10 * time.Minute)
		s.soon(t, "the seat's own copy goes out", s.isDelivered(t, ts, "ci-1"))
		if to := s.posts(oranges); !slices.Equal(to, []string{"ci-1"}) {
			t.Errorf("posted to %v", to)
		}
	})
}

// ---- the store ----

// Whatever a sender or Slack puts into the team, the channel and the time of a line, every
// write of a named seat's record stays inside the receipts folder: the admission, each move of
// a row, the claim, the command, the hand-over, an edit, the start, the listeners' set-aside,
// a refused redrive and the clean-up. What lies outside is looked at however a case ends.
func TestSeatRow_NoValueFromSlackLeadsOutOfTheStore(t *testing.T) {
	const absolute = "an absolute path" // to a place inside the test's own folder, like all the others
	for _, bad := range []string{"../../outside", "../outside.json", "..", absolute, "a/../../b", "in-x/../../y", "x\x00y", "../../../../outside", ".hidden", "C:\\outside"} {
		for _, at := range []string{"team", "channel", "ts"} {
			t.Run(at+" "+fmt.Sprintf("%.24q", bad), func(t *testing.T) {
				top := t.TempDir()
				receipts := filepath.Join(top, "a", "b", "c", "d", "receipts")
				bad := bad
				if bad == absolute {
					bad = filepath.Join(top, "outside")
				}
				if err := os.MkdirAll(receipts, 0o700); err != nil {
					t.Fatal(err)
				}
				o := ReceiptOrigin{TeamID: "T1", ChannelID: "C1", TS: "1700000000.000100"}
				switch at {
				case "team":
					o.TeamID = bad
				case "channel":
					o.ChannelID = bad
				default:
					o.TS = bad
				}
				// What a path that is joined by hand would hit, inside top.
				keep := map[string]string{}
				for _, name := range []string{"in-" + o.TeamID + "-" + o.ChannelID + "-" + o.TS, o.TeamID, o.ChannelID, o.TS} {
					for _, p := range []string{filepath.Join(receipts, name), filepath.Join(receipts, name) + ".json"} {
						if rel, err := filepath.Rel(top, p); err == nil && !strings.HasPrefix(rel, "..") && !strings.HasPrefix(p, receipts) && !strings.Contains(p, "\x00") {
							if os.MkdirAll(filepath.Dir(p), 0o700) == nil && os.WriteFile(p, []byte("keep "+p), 0o600) == nil {
								keep[p] = "keep " + p
							}
						}
					}
				}
				t.Cleanup(func() {
					if err := filepath.WalkDir(top, func(p string, d os.DirEntry, err error) error {
						if err != nil || d.IsDir() || strings.HasPrefix(p, receipts+string(filepath.Separator)) {
							return err
						}
						if raw, _ := os.ReadFile(p); keep[p] == "" || string(raw) != keep[p] {
							t.Errorf("outside the store %s was written: %q", p, raw)
						}
						delete(keep, p)
						return nil
					}); err != nil {
						t.Error(err)
					}
					for p := range keep {
						t.Errorf("%s is gone", p)
					}
				})
				store, err := NewIngressReceiptStore(receipts)
				if err != nil {
					t.Fatal(err)
				}
				cfg := config{accountID: "T1", mentionOnlyOrder: &mentionOnlyOrder{}}
				g := newCompanyGateway(cfg, &companyDirectoryStore{}, &companyBindingsStore{}, store)
				cfg.companyGateway = g
				ev := slackMessageEvent{Type: "message", Channel: o.ChannelID, TS: o.TS, User: "U_PERSON"}
				words := []SeatWord{{At: 0, Words: 1}, {At: 1, Words: 1}, {At: 2, Words: 1}, {At: 3, Words: 1}}
				env := slackEventEnvelope{TeamID: o.TeamID, EventID: "Ev"}
				r := g.admitSeatWords(cfg, env, ev, words)
				if r == nil { // an origin is refused only when a part of it is missing
					t.Fatal("the line has no record")
				}
				l := &seatLine{g: g, cfg: cfg, origin: r.Origin, since: time.Now(), kept: map[string]bool{}, posting: map[string]bool{}, news: make(chan struct{}, 1)}
				l.text = l.textOf(ev, externalInboundMessage{})
				now := time.Now()
				held := func(session string) SeatRow {
					return SeatRow{Held: seatNotPosted, Names: []SeatAsk{{Record: session, Name: "example"}}}
				}
				wrote := l.write(func(cur *IngressReceipt) {
					cur.dropWord(words[0])
					cur.dropWord(words[1])
					cur.owe("ci-1", held("ci-1"))
					cur.owe("ci-2", held("ci-2"))
				}) && l.claimRow("ci-1", 0, 0) && l.mayPost("ci-1", mentionOnlyTarget{open: &mentionOnlyOpen{}}, l.text) &&
					l.write(func(cur *IngressReceipt) { cur.handSeatOver("ci-1", "ci-9", "example", true, now) })
				l.delivered("ci-9", "")
				l.noteWaiting("ci-2", gcSessionIdentityRecord{ID: "ci-2"}, &SeatRow{Session: "ci-2"}, causeGC, "example", time.Hour, false)
				l.noteAsked(causeGC, "example")
				g.noteBatch(o.ChannelID, "1700000000.000999", []string{o.TS})
				end := func(body string) int {
					w := httptest.NewRecorder()
					g.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(fmt.Sprintf(`{"receipt":%q,%s}`, r.ID, body))))
					return w.Code
				}
				g.eventAtWork(cfg, o.TeamID, ev) // so that no keeper comes in between
				if code := []int{end(`"session":"ci-2"`), end(`"question":"w3:ci-3"`), end(`"question":"w2"`)}; !slices.Equal(code, []int{200, 200, 200}) {
					t.Errorf("the commands answer %v", code)
				}
				cur, err := store.Get(r.Origin)
				if err != nil || cur == nil || len(cur.SeatNotes) != 1 || cur.SeatBatch == "" {
					t.Fatalf("the record is %+v (%v)", cur, err)
				}
				edited := l.textOf(slackMessageEvent{Type: "message", Channel: o.ChannelID, TS: o.TS, User: "U_PERSON", Text: "another text", Edited: &slackEditStamp{TS: "1700000000.000500"}}, externalInboundMessage{})
				if !l.take(cur, edited) || !l.write(func(cur *IngressReceipt) { cur.SeatAsked = words[3:] }) {
					t.Error("an edit could not be written")
				}
				if cur, err := store.Get(r.Origin); err == nil && cur != nil {
					g.setMentionOnlyAside(cur, []MentionOnlyPendingTarget{{SessionID: "gone"}}, "example")
				}
				mentionOnlyNow = func() time.Time { return now.Add(25 * time.Hour) }
				_, serr := g.seatRowsAtStart()
				mentionOnlyNow = time.Now
				if cur, err := store.Get(r.Origin); !wrote || serr != nil || err != nil || cur == nil || cur.owesSeats() || len(cur.SeatRowsDone) != 6 || len(cur.MentionOnlySetAside) != 1 {
					t.Errorf("the paths did not all write: %v, %v, %v, %+v", wrote, serr, err, cur)
				}
				w := httptest.NewRecorder()
				g.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive", strings.NewReader(fmt.Sprintf(`{"receipt":%q}`, r.ID))))
				if w.Code != http.StatusBadRequest {
					t.Errorf("the redrive answers %d %s", w.Code, w.Body)
				}
				l.write(func(cur *IngressReceipt) { // a month passes
					cur.ReceivedAt = now.Add(-30 * 24 * time.Hour)
					for i := range cur.SeatRowsDone {
						cur.SeatRowsDone[i].EndedAt = cur.ReceivedAt
					}
				})
				_, _, removed, _, _, err := store.SweepAndPending(ingressRetentionFloor)
				if left, gerr := store.Get(r.Origin); removed != 1 || err != nil || left != nil || gerr != nil {
					t.Errorf("the clean-up took %d records (%v), and %+v is left (%v)", removed, err, left, gerr)
				}
			})
		}
	}
	for _, o := range []ReceiptOrigin{{ChannelID: "C1", TS: "1"}, {TeamID: "T1", TS: "1"}, {TeamID: "T1", ChannelID: "C1"}} {
		if err := validateOrigin(o); err == nil {
			t.Errorf("a line without a part of its origin has a record: %+v", o)
		}
	}
	// The command's receipt is a word of whoever runs it, and leads nowhere either.
	s := newSeatLane(t, planner(), nil)
	for _, id := range []string{"../../outside", "in-x/../../outside", "/etc/example", "in-\x00"} {
		raw, _ := json.Marshal(map[string]string{"receipt": id, "session": "ci-1"})
		w := httptest.NewRecorder()
		s.cfg.companyGateway.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(string(raw))))
		if w.Code != http.StatusNotFound {
			t.Errorf("receipt %q: HTTP %d %s", id, w.Code, w.Body)
		}
	}
}
