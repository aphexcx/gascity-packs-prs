package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Named seats in directory rooms and in group direct messages (gp-tbsgf, gp-1gnsw,
// gp-e4bit). A member is woken by the room's own road, at the session that the room's row
// names; any other seat has a copy of its own, posted to gc's id of its session.

// ---- directory rooms ----
//
// The room lists ollie, who hears every line, and riley, who hears what mentions
// it. The planner and the back office are no members.

// seatRoomRun is a directory room in front of a seatCity.
type seatRoomRun struct {
	*seatCity
	h  *companyHarness
	gc *fakeGC
}

func quickLane(t *testing.T) {
	t.Helper()
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
}

func newSeatRoomRun(t *testing.T, sessions map[string]citySession, names map[string]string, dm []DMBinding, tune func(*companyDirectoryFile, *companyBindingsFile)) *seatRoomRun {
	t.Helper()
	quickLane(t)
	gc := newFakeGC(t)
	city := newSeatCity(t, gc.server.Config.Handler, sessions)
	for id, s := range map[string]citySession{"ci-ollie": {alias: "ollie", name: "ollie-main", lasting: "ollie"}, "ci-riley": {alias: "riley", name: "riley-main", lasting: "riley"}} {
		if _, there := sessions[id]; !there && city.free(s) {
			city.sessions[id] = s
		}
	}
	df, bf := baseDirectoryFile(), baseBindingsFile()
	if tune != nil {
		tune(&df, &bf)
	}
	h := newCompanyHarness(t, city.url, &df, &bf, 4)
	h.openBarrier()
	withMentionOnlyLane(t, h)
	h.gw.cfg.handleAliases, h.gw.cfg.mentionOnlyOrder = newTestHandleAliasRegistry(t), &mentionOnlyOrder{}
	ids, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for id, name := range names {
		if err := ids.Set(id, identityRecord{Username: name}); err != nil {
			t.Fatal(err)
		}
	}
	h.gw.cfg.identities = ids
	if dm != nil {
		h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: dm})
	}
	return &seatRoomRun{seatCity: city, h: h, gc: gc}
}

// free reports that no session of the city has the names of s.
func (c *seatCity) free(s citySession) bool {
	for _, o := range c.sessions {
		if o.alias == s.alias || o.name == s.name || o.alias == s.name || o.name == s.alias {
			return false
		}
	}
	return true
}

func (s *seatRoomRun) say(t *testing.T, ts, text string) {
	t.Helper()
	admitCompanyRoomMessage(t, s.h, humanMessage(ts, text))
}

// counts are the copies of all lines by session, as the posts spell it, whichever road
// took them.
func (s *seatRoomRun) counts() map[string]int {
	n := map[string]int{}
	for _, to := range s.posts("") {
		n[to]++
	}
	return n
}

func (s *seatRoomRun) receipt(t *testing.T, ts string) *IngressReceipt {
	t.Helper()
	r, err := s.h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts})
	if err != nil || r == nil {
		t.Fatalf("receipt: %v %v", r, err)
	}
	return r
}

// ends says how the room woke its members, and what became of the names of the line.
func (s *seatRoomRun) ends(t *testing.T, ts string) (wakes, rows []string) {
	t.Helper()
	r := s.receipt(t, ts)
	for _, td := range r.Targets {
		wakes = append(wakes, td.Agent+" "+td.Kind)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var v recordView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	slices.Sort(wakes)
	return wakes, v.ends(t)
}

func wantPosts(t *testing.T, text string, got map[string]int, want ...string) {
	t.Helper()
	all := map[string]int{}
	for _, s := range want {
		all[s]++
	}
	if fmt.Sprint(got) != fmt.Sprint(all) {
		t.Errorf("%q: copies %v, want %v", text, got, all)
	}
}

func namedRoomRun(t *testing.T, tune func(*companyDirectoryFile, *companyBindingsFile)) *seatRoomRun {
	t.Helper()
	return newSeatRoomRun(t, map[string]citySession{"ci-back": {alias: "back", name: "back-office", lasting: "back"}, "ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}},
		map[string]string{"ci-ollie": "Ollie, Night Watch", "ci-riley": namedFrontName, "ci-back": namedBackName, "ci-planner": namedPlanner}, nil,
		func(df *companyDirectoryFile, bf *companyBindingsFile) {
			bf.PostsOnly = []PostsOnlyRow{{Agent: "riley", Session: "back-office"}}
			if tune != nil {
				tune(df, bf)
			}
		})
}

func TestNamedSeat_InADirectoryRoom(t *testing.T) {
	notEligible := func(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].MentionWake = []string{"ollie"} }
	elsewhere := func(_ *companyDirectoryFile, bf *companyBindingsFile) { bf.Bindings[1].City = "other-city" }
	const ollie, riley = "ci-ollie delivered", "ci-riley delivered"
	for name, c := range map[string]struct {
		text   string
		tune   func(*companyDirectoryFile, *companyBindingsFile)
		wakes  []string
		copies []string // beside the room
		rows   []string
	}{
		"nobody is named":                     {text: "look at this", wakes: []string{"ollie ambient"}},
		"a member that hears every line":      {text: "@Ollie, Night Watch look at this", wakes: []string{"ollie targeted"}, rows: []string{ollie}},
		"a member that hears mentions":        {text: "Robin, look at this", wakes: []string{"ollie ambient", "riley targeted"}, rows: []string{riley}},
		"a member by its directory name":      {text: "@riley look at this", wakes: []string{"ollie ambient", "riley targeted"}},
		"a member the row keeps from waking":  {text: "@Robin look at this", tune: notEligible, wakes: []string{"ollie ambient"}, rows: []string{"word not_meant"}},
		"a mention and a name":                {text: "<@U0AAAAAA1> ask Robin", wakes: []string{"ollie targeted", "riley targeted"}, rows: []string{riley}},
		"a mention alone":                     {text: "<@U0AAAAAA2> look at this", wakes: []string{"riley targeted"}},
		"a seat that is no member":            {text: "@Quill, City Planner look at this", wakes: []string{"ollie ambient"}, copies: []string{"ci-planner"}, rows: []string{"ci-planner delivered"}},
		"a mention, and a seat not a member":  {text: "<@U0AAAAAA2> ask Quill", wakes: []string{"riley targeted"}, copies: []string{"ci-planner"}, rows: []string{"ci-planner delivered"}},
		"a posts-only seat by its whole name": {text: "@Robin, Back Office Lead look", wakes: []string{"ollie ambient"}, copies: []string{"ci-back"}, rows: []string{"ci-back delivered"}},
		"a far member and its namesake here":  {text: "<@U0AAAAAA2> ask Robin, Front Desk Lead", tune: elsewhere, wakes: []string{"riley targeted"}, copies: []string{"ci-riley"}, rows: []string{riley}},
		"a member's namesake in another city": {text: "@Robin, Front Desk Lead look", tune: elsewhere, wakes: []string{"ollie ambient"}, copies: []string{"ci-riley"}, rows: []string{riley}},
	} {
		t.Run(name, func(t *testing.T) {
			s := namedRoomRun(t, c.tune)
			s.h.gw.cfg.companyCityAPIs = map[string]string{"other-city": s.gc.server.URL}
			s.say(t, "1700000000.009100", c.text)
			s.h.wait()
			wakes, rows := s.ends(t, "1700000000.009100")
			var copies []string
			for _, to := range s.posts("") {
				if strings.HasPrefix(to, "ci-") {
					copies = append(copies, to)
				}
			}
			if !slices.Equal(wakes, c.wakes) || !slices.Equal(copies, c.copies) || !slices.Equal(rows, c.rows) {
				t.Errorf("%q: the room woke %v, copies went to %v, the record says %q; want %v, %v and %q", c.text, wakes, copies, rows, c.wakes, c.copies, c.rows)
			}
		})
	}
}

// The agent's direct messages go to one session and the room's lines to another. A
// line of the room is the second one's, by the room's own road.
func TestNamedSeat_AMembersOtherSessionGetsNoCopy(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-room": {alias: "riley", name: "teams__riley"}, "ci-dm": {alias: "riley-dm", name: "riley-dm-1"}},
		map[string]string{"ci-dm": namedFrontName}, []DMBinding{{Agent: "riley", Session: "riley-dm"}},
		func(_ *companyDirectoryFile, bf *companyBindingsFile) { bf.Bindings[1].Session = "teams__riley" })
	for i, text := range []string{"@riley look at this", "@Robin look at this"} {
		ts := fmt.Sprintf("1700000000.00930%d", i)
		s.say(t, ts, text)
		s.h.wait()
		wakes, rows := s.ends(t, ts)
		if !slices.Equal(wakes, []string{"ollie ambient", "riley targeted"}) {
			t.Errorf("%q: the room woke %v, want ollie and riley", text, wakes)
		}
		if want := [][]string{nil, {"ci-room delivered"}}[i]; !slices.Equal(rows, want) {
			t.Errorf("%q: the record says %q, want %q", text, rows, want)
		}
	}
	wantPosts(t, "both lines", s.counts(), "ollie-main", "teams__riley", "ollie-main", "teams__riley")
}

// The room's row is out of date: quinn's app sits in the room. A name beside the
// mention takes nothing from quinn, and is not lost when Slack does not say who is
// in the room.
func TestNamedSeat_BesideAMentionThatTheRowOmits(t *testing.T) {
	for _, c := range []struct {
		quinnIn, answered bool
		want              []string
	}{
		{true, true, []string{"quinn targeted", "riley targeted"}}, {false, true, []string{"riley targeted"}}, {true, false, []string{"riley targeted"}},
	} {
		s := newSeatRoomRun(t, map[string]citySession{"ci-quinn": {alias: "quinn-dm", name: "quinn-main"}}, map[string]string{"ci-riley": namedFrontName},
			[]DMBinding{{Agent: "quinn", Session: "quinn-dm"}}, func(df *companyDirectoryFile, _ *companyBindingsFile) {
				df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			})
		var calls int32
		s.h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": c.quinnIn}, c.answered, &calls)
		s.say(t, "1700000000.009400", "<@U0AAAAAA3> ask Robin")
		s.h.wait()
		wakes, rows := s.ends(t, "1700000000.009400")
		if !slices.Equal(wakes, c.want) || !slices.Equal(rows, []string{"ci-riley delivered"}) {
			t.Errorf("quinn in the room %v, Slack answered %v: woke %v, the record says %q; want %v and riley's copy delivered", c.quinnIn, c.answered, wakes, rows, c.want)
		}
	}
}

// The member's direct messages go to one session and the room's lines to another.
// The seat's display name stands on the first one.
func TestNamedSeat_AMembersLineIsItsRoomSessions(t *testing.T) {
	for _, text := range []string{"Service Desk @desk please check", "@desk Service Desk please check", "Service Desk please check", "@desk please check"} {
		s := newSeatRoomRun(t, map[string]citySession{"ci-dm": {alias: "desk-dm", name: "desk-dm-main"}, "ci-room": {alias: "desk-room", name: "desk-room-main"}},
			map[string]string{"ci-dm": "Service Desk"}, []DMBinding{{Agent: "desk", Session: "desk-dm"}},
			func(df *companyDirectoryFile, bf *companyBindingsFile) {
				df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
				df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie", "riley", "desk"}, []string{"ollie", "riley", "desk"}
				bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "desk", Session: "desk-room"})
			})
		s.say(t, "1700000000.009500", text)
		s.h.wait()
		wantPosts(t, text, s.counts(), "ollie-main", "desk-room")
		s.ends(t, "1700000000.009500")
	}
}

// riley sits in two rooms with a session for each, and has no direct messages. And a
// session of another member can be spelled like riley's name in the directory: the name
// is riley's, and nobody goes from its spelling back to a session.
func TestNamedSeat_AMemberWithASessionForEachRoom(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-main"}, "ci-riley2": {alias: "riley-other", name: "riley-other"}}, nil, nil,
		func(df *companyDirectoryFile, bf *companyBindingsFile) {
			df.Rooms = append(df.Rooms, CompanyRoom{Name: "other-room", TeamID: testTeamID, ChannelID: "C0OTHER01", Members: []string{"riley"}, MentionWake: []string{"riley"}})
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "other-room", Agent: "riley", Session: "riley-other"})
		})
	text := "@riley look at this"
	s.say(t, "1700000000.009510", text)
	s.h.wait()
	wantPosts(t, text, s.counts(), "ollie-main", "riley-main")

	s = newSeatRoomRun(t, map[string]citySession{"ci-r": {alias: "riley-room", name: "riley-room-1"}, "ci-n": {alias: "riley", name: "review-1"}}, nil, nil,
		func(df *companyDirectoryFile, bf *companyBindingsFile) {
			df.Agents = append(df.Agents, CompanyAgent{Name: "review", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
			df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie", "riley", "review"}, []string{"ollie", "riley", "review"}
			bf.Bindings[1].Session = "riley-room"
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "review", Session: "riley"})
		})
	s.say(t, "1700000000.009511", text)
	s.h.wait()
	wantPosts(t, "a session of another member spelled like the name", s.counts(), "ollie-main", "riley-room")
}

// The room's row omits quinn, whose app sits in the room: the mention reaches quinn
// by the company road. The handle beside it names the same session.
func TestNamedSeat_AMentionAndAHandleOfOneSeatAreOneCopy(t *testing.T) {
	quinn := func(df *companyDirectoryFile, _ *companyBindingsFile) {
		df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
	}
	run := func(t *testing.T, in, answer bool) *seatRoomRun {
		s := newSeatRoomRun(t, map[string]citySession{"ci-quinn": {alias: "quinn-dm", name: "quinn-main"}}, map[string]string{"ci-quinn": "Quinn, Night Desk"},
			[]DMBinding{{Agent: "quinn", Session: "quinn-dm"}}, quinn)
		var calls int32
		s.h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": in}, answer, &calls)
		return s
	}
	copies := func(s *seatRoomRun) int { return s.counts()["quinn-dm"] + s.counts()["ci-quinn"] }
	for _, c := range []struct {
		name   string
		in     bool // quinn's app is in the room
		answer bool // Slack says who is in the room
	}{{"in the room", true, true}, {"not in the room", false, true}, {"Slack does not say", true, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := run(t, c.in, c.answer)
			for i, text := range []string{"<@U0AAAAAA3> ask @quinn", "<@U0AAAAAA3> ask Quinn"} {
				before, ts := copies(s), fmt.Sprintf("1700000000.00952%d", i)
				s.say(t, ts, text)
				s.h.wait()
				if got := copies(s) - before; got != 1 {
					t.Errorf("%q: quinn got %d copies, want one", text, got)
				}
				if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{"ci-quinn delivered"}) {
					t.Errorf("%q: the record says %q", text, rows)
				}
			}
		})
	}
	// The room has no worker free and chooses only after ten minutes. Until then the copy
	// waits, however late: without the room's word quinn could get the line twice.
	t.Run("the room chooses after ten minutes", func(t *testing.T) {
		s := run(t, true, true)
		var ahead atomic.Int64
		mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		t.Cleanup(func() { mentionOnlyNow = time.Now })
		for range cap(s.h.gw.cfg.dispatchSem) {
			s.h.gw.cfg.dispatchSem <- struct{}{}
		}
		s.say(t, "1700000000.009529", "<@U0AAAAAA3> ask @quinn")
		ahead.Store(int64(companyLateLineAge + time.Minute))
		time.Sleep(300 * time.Millisecond)
		if n := copies(s); n != 0 {
			t.Errorf("%d copies before the room has chosen", n)
		}
		for range cap(s.h.gw.cfg.dispatchSem) {
			<-s.h.gw.cfg.dispatchSem
		}
		s.h.gw.triggerDelivery(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1700000000.009529"})
		s.h.wait()
		if n := copies(s); n != 1 {
			t.Errorf("quinn got %d copies, want one", n)
		}
	})
}

// ollie hears every line of the room in a session of the second city, and riley's
// session here has the same name.
func TestNamedSeat_TwoCitiesOneSessionName(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "desk", name: "riley-main"}}, map[string]string{"ci-riley": namedFrontName}, nil,
		func(_ *companyDirectoryFile, bf *companyBindingsFile) {
			bf.Bindings[0].Session, bf.Bindings[0].City = "desk", "second-city"
			bf.Bindings[1].Session = "desk"
		})
	s.h.gw.cfg.companyCityAPIs = map[string]string{"second-city": s.gc.server.URL}
	s.say(t, "1700000000.009530", "Robin, look at this")
	s.h.wait()
	var paths []string
	keys := map[string]bool{}
	for _, c := range s.gc.sessionCalls() {
		paths = append(paths, c.path)
		keys[c.idemKey] = true
	}
	slices.Sort(paths)
	want := []string{"/v0/city/second-city/session/desk/messages", "/v0/city/test-city/session/desk/messages"}
	if !slices.Equal(paths, want) || len(keys) != 2 {
		t.Fatalf("copies %v with %d keys, want %v and a key for each", paths, len(keys), want)
	}
}

// Either wake can come first: a name, a mention, a reader of the thread.
func TestCompanyTargets_TwoCitiesOneSessionNameInBothOrders(t *testing.T) {
	s := newSeatRoomRun(t, nil, nil, nil, func(_ *companyDirectoryFile, bf *companyBindingsFile) {
		bf.Bindings[0].Session, bf.Bindings[0].City = "desk", "second-city"
		bf.Bindings[1].Session, bf.Bindings[1].City = "desk", "test-city"
	})
	dir := s.h.dirStore.Snapshot()
	room, _ := dir.RoomByChannel(testTeamID, testChannelID)
	ollie, _ := dir.AgentByName("ollie")
	riley, _ := dir.AgentByName("riley")
	wakes := []frozenWake{{Agent: *ollie, Kind: wakeKindAmbient}, {Agent: *riley, Kind: wakeKindTargeted}}
	for range 2 {
		r := &IngressReceipt{ID: "rcpt"}
		s.h.gw.ensureTargets(r, room, wakes, s.h.bindStore.Snapshot(), time.Now())
		got := map[string]bool{}
		for _, td := range r.Targets {
			got[td.Agent+" "+td.City+" "+td.IdempotencyKey] = true
		}
		if len(r.Targets) != 2 || len(got) != 2 {
			t.Errorf("targets of %s first: %+v, want one for each city", wakes[0].Agent.Name, r.Targets)
		}
		slices.Reverse(wakes)
	}
}

// The binding of a target moves to the session of the same name in another city, or
// comes home from there. It is another destination, under a key of its own.
func TestCompanyTargets_AMovedCityIsAnotherDestination(t *testing.T) {
	s := newSeatRoomRun(t, nil, nil, nil, func(_ *companyDirectoryFile, bf *companyBindingsFile) {
		bf.Bindings[0].Session, bf.Bindings[0].City = "desk", "second-city"
		bf.Bindings[1].Session, bf.Bindings[1].City = "desk", "test-city"
	})
	room, _ := s.h.dirStore.Snapshot().RoomByChannel(testTeamID, testChannelID)
	for _, c := range []struct{ agent, was, city string }{{"ollie", "", "second-city"}, {"riley", "second-city", "test-city"}} {
		far := s.h.gw.farCity(c.was)
		key, idem := companyTargetIdentity("rcpt", far, "desk")
		td := TargetDelivery{Session: "desk", City: c.was, Agent: c.agent, IdempotencyKey: idem, Status: companyTargetPending}
		heal := s.h.gw.healSessionMissing(&IngressReceipt{ID: "rcpt"}, room, key, td, false)
		wantKey, wantIdem := companyTargetIdentity("rcpt", s.h.gw.farCity(c.city), "desk")
		if !heal.rekeyed || heal.oldKey != key || heal.newKey != wantKey || heal.td.City != c.city || heal.td.IdempotencyKey != wantIdem || wantIdem == idem {
			t.Errorf("%s from %q to %q: %+v, want the key %q and %q", c.agent, c.was, c.city, heal, wantKey, wantIdem)
		}
		// The city's own name for itself is no other city.
		home := TargetDelivery{Session: "desk", City: "", Agent: "riley", Status: companyTargetPending}
		if again := s.h.gw.healSessionMissing(&IngressReceipt{ID: "rcpt"}, room, "k", home, false); again.rekeyed {
			t.Errorf("a target of this city moved to this city: %+v", again)
		}
	}
}

// again is the next start of the adapter: the same records, and nothing in memory.
func (s *seatRoomRun) again(t *testing.T, tune func(cfg *config)) {
	t.Helper()
	was := s.h.gw
	run := adapterRun
	adapterRun = "a run after " + run
	s.h.reopen(t, s.url, 4)
	cfg := &s.h.gw.cfg
	cfg.mentionOnly, cfg.ownThreads, cfg.mentionOnlyDeliveries, cfg.handlePrefix = was.cfg.mentionOnly, was.cfg.ownThreads, newMentionOnlyDeliveryLog(), "@"
	cfg.handleAliases, cfg.identities = was.cfg.handleAliases, was.cfg.identities
	cfg.channelClaims, cfg.mentionOnlyOrder, cfg.draining = newEventDedupCache(time.Minute), &mentionOnlyOrder{}, &atomic.Bool{}
	s.h.gw.dmBindStore, s.h.gw.sendLateNotice = was.dmBindStore, was.sendLateNotice
	if tune != nil {
		tune(cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); adapterRun = run })
	s.h.gw.startRecovery(ctx)
}

// Slack has its answer before the copy for a seat outside the room is posted. A restart in
// between, before or after gc said whose the name is, loses nothing. When the handle's
// alias has moved by then, a copy that was owed stays with its session.
func TestNamedSeat_OutsideTheDirectoryRoomSurvivesARestart(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held %v", held), func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, nil, nil, nil)
			if err := s.h.gw.cfg.handleAliases.Set("plans", "planner"); err != nil {
				t.Fatal(err)
			}
			s.h.gw.cfg.draining = &atomic.Bool{}
			if s.silent = !held; held { // the room's road has no worker, so that the copy waits
				for range cap(s.h.gw.cfg.dispatchSem) {
					s.h.gw.cfg.dispatchSem <- struct{}{}
				}
			}
			const ts = "1700000000.009200"
			s.say(t, ts, "@plans look at this")
			if held && !eventually(func() bool {
				r := s.receipt(t, ts)
				return len(r.SeatRows) == 1 && r.SeatRows[0].Session == "ci-planner"
			}) {
				t.Fatalf("the copy is not held: %+v", s.receipt(t, ts).SeatRows)
			}
			s.h.gw.cfg.draining.Store(true)
			s.h.wait()
			if n := s.counts()["ci-planner"]; n != 0 {
				t.Fatalf("%d copies before the restart", n)
			}
			s.set(func(c *seatCity) {
				c.silent = false
				c.sessions["ci-planner"] = citySession{alias: "elsewhere", name: "planner-desk", lasting: "planner"}
				c.sessions["ci-next"] = citySession{alias: "planner", name: "next-main"}
			})
			want := map[bool]string{true: "ci-planner", false: "ci-next"}[held]
			for range 2 {
				s.again(t, nil)
				if !eventually(func() bool { return !s.receipt(t, ts).owesSeats() }) {
					t.Fatalf("still owed: %+v", s.receipt(t, ts).SeatRows)
				}
				s.h.wait()
			}
			if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{want + " delivered"}) || s.counts()["ci-planner"]+s.counts()["ci-next"] != 1 {
				t.Fatalf("after two starts the record says %q and the copies are %v, want one to %s", rows, s.counts(), want)
			}
		})
	}
}

// The adapter stops with a name asked, and at the next start the handle is on record no
// more. The name is never posted to: the row is set aside, and somebody is told.
func TestNamedSeat_AnOwedCopyOutlivesARestart(t *testing.T) {
	for _, gone := range []bool{false, true} {
		s := newSeatRoomRun(t, map[string]citySession{"s1": {alias: "planner", name: "planner-desk"}}, nil, nil, nil)
		var mails atomic.Int32
		s.h.gw.sendLateNotice = func(_ context.Context, n lateNotice) error {
			if n.Wake {
				mails.Add(1)
			}
			return nil
		}
		if err := s.h.gw.cfg.handleAliases.Set("ops", "s1"); err != nil {
			t.Fatal(err)
		}
		s.h.gw.cfg.draining, s.silent = &atomic.Bool{}, true
		const ts = "1700000000.009540"
		s.say(t, ts, "please ask @ops")
		time.Sleep(50 * time.Millisecond)
		s.h.gw.cfg.draining.Store(true)
		s.h.wait()
		s.set(func(c *seatCity) { c.silent = false })
		want, copies := "s1 delivered", 1
		if gone {
			if err := s.h.gw.cfg.handleAliases.Set("ops", ""); err != nil {
				t.Fatal(err)
			}
			want, copies = "word no_id", 0
		}
		s.again(t, nil)
		if !eventually(func() bool { return !s.receipt(t, ts).owesSeats() }) {
			t.Fatalf("still owed: %+v", s.receipt(t, ts).SeatRows)
		}
		s.h.wait()
		if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{want}) || s.counts()["s1"] != copies || (mails.Load() > 0) != gone {
			t.Errorf("handle gone %v: the record says %q, copies %v, %d mails; want %q", gone, rows, s.counts(), mails.Load(), want)
		}
	}
}

// The lane itself wrote what it owes, and the handle is gone at the next start. The copy
// has its id: it is delivered, and a newer line for the seat waits for it.
func TestNamedSeat_TheReceiptAloneFindsTheSeat(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"s1": {alias: "planner", name: "planner-desk"}}, nil, nil, noAmbient)
	if err := s.h.gw.cfg.handleAliases.Set("ops", "s1"); err != nil {
		t.Fatal(err)
	}
	s.h.gw.cfg.draining = &atomic.Bool{}
	for range cap(s.h.gw.cfg.dispatchSem) {
		s.h.gw.cfg.dispatchSem <- struct{}{}
	}
	s.say(t, "1700000000.009580", "please ask @ops first")
	if !eventually(func() bool {
		r := s.receipt(t, "1700000000.009580")
		return len(r.SeatRows) == 1 && r.SeatRows[0].Session == "s1"
	}) {
		t.Fatalf("the record owes %+v, want one copy to s1", s.receipt(t, "1700000000.009580").SeatRows)
	}
	s.h.gw.cfg.draining.Store(true)
	s.h.wait()
	for handle, session := range map[string]string{"ops": "", "planner": "s1"} {
		if err := s.h.gw.cfg.handleAliases.Set(handle, session); err != nil {
			t.Fatal(err)
		}
	}
	s.silentOn["s1"] = true
	s.again(t, nil)
	if !eventually(func() bool { return s.h.gw.barrier.Load() }) {
		t.Fatal("the start is not through")
	}
	s.say(t, "1700000000.009581", "please ask @planner second")
	time.Sleep(100 * time.Millisecond)
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	if !eventually(func() bool { return len(s.posts("")) == 2 }) {
		t.Fatalf("posts: %q", s.posted)
	}
	s.h.wait()
	if !strings.Contains(s.posted[0][1], "first") || !strings.Contains(s.posted[1][1], "second") || s.counts()["s1"] != 2 {
		t.Fatalf("the seat read: %q", s.posted)
	}
}

func noAmbient(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].AmbientWake = nil }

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
			s.say(t, "1700000000.009590", "look at this")
			s.h.wait()
			if err := s.h.gw.commitReceipt(s.receipt(t, "1700000000.009590"), func(cur *IngressReceipt) {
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
			r := s.receipt(t, "1700000000.009590")
			if len(r.MentionOnlyPending) != 0 || len(r.MentionOnlySetAside) != 1 || r.MentionOnlySetAside[0].SessionID != "gone" || r.MentionOnlySetAside[0].SetAside == "" {
				t.Fatalf("pending %+v, set aside %+v", r.MentionOnlyPending, r.MentionOnlySetAside)
			}
			if (mails.Load() > 0) != c.mails {
				t.Errorf("%d mails, want some: %v", mails.Load(), c.mails)
			}
		})
	}
}

// gc does not answer when the room chooses whom it wakes. A seat outside the room gets its
// copy later, and a member is woken later by the room's own road.
func TestNamedSeat_AMomentWithoutGCLosesNoLineInARoom(t *testing.T) {
	for _, c := range []struct{ name, text, to, row string }{
		{"a seat outside", "please ask @ops", "ci-live", "ci-live delivered"},
		{"a member", "please ask Robin", "riley-main", "ci-riley delivered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-live": {name: "s-ci-live"}, "ci-riley": {alias: "riley-main", name: "riley-1"}}, map[string]string{"ci-riley": "Robin"}, nil, noAmbient)
			if err := s.h.gw.cfg.handleAliases.Set("ops", "ci-live"); err != nil {
				t.Fatal(err)
			}
			s.silent = true
			const ts = "1700000000.009550"
			s.say(t, ts, c.text)
			if !eventually(func() bool { return isTerminalStatus(s.receipt(t, ts).Status) }) {
				t.Fatal("the room did not choose while gc is silent")
			}
			s.set(func(c *seatCity) { c.silent = false })
			s.h.wait()
			wantPosts(t, c.text, s.counts(), c.to)
			if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{c.row}) {
				t.Errorf("the record says %q, want %q", rows, c.row)
			}
		})
	}
}

// Two seats have the name while gc is out for one of them, and one of them only posts by
// the other's app. Who goes first is settled when gc has said it of both.
func TestNamedSeat_WhoGoesFirstIsSettledWhenGCIsBack(t *testing.T) {
	for _, silent := range []string{"ci-riley", "ci-back"} {
		s := namedRoomRun(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
			df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie"}, []string{"ollie"}
			bf.Bindings = bf.Bindings[:1]
		})
		s.silentOn[silent] = true
		const ts = "1700000000.009570"
		s.say(t, ts, "please ask Robin")
		time.Sleep(150 * time.Millisecond)
		if n := len(s.posts("")) - s.counts()["ollie-main"]; n != 0 {
			t.Errorf("%d copies while gc is silent about %s", n, silent)
		}
		s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
		s.h.wait()
		wantPosts(t, "please ask Robin", s.counts(), "ollie-main", "ci-riley")
		if _, rows := s.ends(t, ts); !slices.Equal(rows, []string{"ci-riley delivered"}) {
			t.Errorf("the record says %q: the back office only posts by riley's app", rows)
		}
	}
}

// ---- group direct messages ----

// nameSeatsInGroup gives the adapter of the group rig two seats outside the group.
// With forget it is an adapter that started anew: it does not know who is in it.
func nameSeatsInGroup(t *testing.T, s *seatGroupRig, forget bool) *seatCity {
	t.Helper()
	city := newSeatCity(t, s.gc.server.Config.Handler, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk"}, "ci-riley": {alias: "riley", name: "riley-main"}})
	city.rooms[sbAgentGroup] = "somebody-else"
	cfg := s.cfg
	cfg.gcAPIBase, cfg.handlePrefix, cfg.channelClaims, cfg.inboundLiveness, cfg.draining = city.url, "@", newEventDedupCache(time.Minute), s.l, &atomic.Bool{}
	var err error
	if cfg.identities, err = newIdentityRegistry(""); err != nil {
		t.Fatal(err)
	}
	if err := cfg.identities.Set("ci-planner", identityRecord{Username: "Quill"}); err != nil {
		t.Fatal(err)
	}
	s.l.deliver = deliverViaHandler(handleSlackEvents(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil))
	t.Cleanup(func() { cfg.draining.Store(true); dispatchInflightWG.Wait() })
	if forget {
		s.h.gw.mpimMembersMu.Lock()
		s.h.gw.mpimMembers = nil
		s.h.gw.mpimMembersMu.Unlock()
	}
	return city
}

// recoverGroupLine has the watchdog read a missed line of the group.
func recoverGroupLine(t *testing.T, s *seatGroupRig, text string) {
	t.Helper()
	s.hist.mu.Lock()
	s.hist.byChan[sbAgentGroup] = []slackHistoryMessage{histMsg(s.ts(2), sbFounder, text)}
	s.hist.mu.Unlock()
	s.clock.advance(12 * time.Minute)
	s.l.tick(context.Background())
	if got := s.l.backfilledTotal.Load(); got != 1 {
		t.Fatalf("backfilled = %d, want the one line", got)
	}
}

// After a restart nobody has said whether ollie's app is in the group. The name in the
// recovered line stays asked, and no question goes to Slack for it. The next live line of
// the group says it.
func TestNamedSeat_AGroupWhoseOwnerNobodyKnowsHoldsTheCopy(t *testing.T) {
	quickLane(t)
	for name, c := range map[string]struct {
		text   string
		member bool
		want   []string
	}{
		"ollie's app is in it":      {"tell @Quill about it", true, nil},
		"it is not":                 {"tell @Quill about it", false, []string{"ci-planner"}},
		"it is not, a name in talk": {"Quill is slow today", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatGroupRig(t)
			city := nameSeatsInGroup(t, s, true)
			probe := newFakeMembership(t)
			recoverGroupLine(t, s, c.text)
			time.Sleep(200 * time.Millisecond)
			if to := city.posts(""); len(to) != 0 {
				t.Fatalf("a copy went to %v while nobody knew whose the group is", to)
			}
			if n := len(probe.callList()); n != 0 {
				t.Errorf("%d questions to Slack for a name", n)
			}
			for _, app := range s.h.gw.agentAppsSnapshot().AppIDs() { // one that is not there says nothing about the next
				s.h.gw.noteMpimMember(sbAgentGroup, app, c.member && app == ollieAppID)
			}
			if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
				t.Fatal("a lane did not end")
			}
			if to := city.posts(""); !slices.Equal(to, c.want) {
				t.Fatalf("copies went to %v, want %v", to, c.want)
			}
		})
	}
}

// The adapter missed a line of a group that ollie's own app is in, and reads it back
// from Slack after a restart: the history does not say what kind of conversation it is.
func TestNamedSeat_ARecoveredGroupLineStaysInTheGroup(t *testing.T) {
	for name, c := range map[string]struct {
		text   string
		forget bool // the adapter started anew: it does not know who is in the group
	}{
		"nobody knows who is in the group":        {"Quill is slow today", true},
		"with a sign, nobody knows who is in it":  {"tell @Quill about it", true},
		"a seat's own app is known to be in it":   {"tell @Quill about it", false},
		"the mention of an app that is not there": {"<@U0AAAAAA2> look at this", true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatGroupRig(t)
			city := nameSeatsInGroup(t, s, c.forget)
			recoverGroupLine(t, s, c.text)
			time.Sleep(200 * time.Millisecond)
			if to := city.posts(""); len(to) != 0 {
				t.Fatalf("a session outside the group got its line: %v", to)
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
