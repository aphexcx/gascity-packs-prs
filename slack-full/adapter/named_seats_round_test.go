package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The points of the first outside read of the named seats (gp-1gnsw), each by the
// order of events that the reader gave. Every name, room and session is made up.

type citySession struct {
	alias, name string
	closed      bool
}

// seatCity is a made-up gc: it knows sessions, gives rooms to agents, and gives a
// room of nobody to its default seat with the first line that comes in there.
type seatCity struct {
	mu          sync.Mutex
	sessions    map[string]citySession
	rooms       map[string]string // channel to the agent that gc gives it to
	groups      map[string]string // channel to the session that takes part in gc's group for it
	defaultSeat string
	silent      bool // no answer about a session
	roomsUnread bool // no answer about who has a room
	base        http.Handler
	url         string
}

func newSeatCity(t *testing.T, base http.Handler, sessions map[string]citySession) *seatCity {
	t.Helper()
	c := &seatCity{sessions: sessions, rooms: map[string]string{}, base: base}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *seatCity) set(change func(*seatCity)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *seatCity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	last := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	answer := func(status int, body string, args ...any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, body, args...)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/extmsg/inbound"):
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Message externalInboundMessage `json:"message"`
		}
		_ = json.Unmarshal(raw, &in)
		if room := in.Message.Conversation.ConversationID; c.rooms[room] == "" && c.defaultSeat != "" {
			c.rooms[room] = c.defaultSeat
		}
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
	case r.Method != http.MethodGet || strings.Contains(r.URL.Path, "/events/"):
	case strings.HasSuffix(r.URL.Path, "/extmsg/bindings"):
		room := r.URL.Query().Get("conversation_id")
		switch {
		case c.roomsUnread:
			answer(http.StatusServiceUnavailable, `{}`)
		case room == "" || c.rooms[room] == "":
			answer(http.StatusOK, `{"items":[],"total":0}`)
		default:
			answer(http.StatusOK, `{"items":[{"Status":"active","SessionID":"","AgentName":%q,"Conversation":{"provider":"slack","conversation_id":%q}}],"total":1}`, c.rooms[room], room)
		}
		return
	case strings.HasSuffix(r.URL.Path, "/extmsg/groups"):
		if room := r.URL.Query().Get("conversation_id"); c.groups[room] != "" {
			answer(http.StatusOK, `{"id":%q}`, room)
			return
		}
		answer(http.StatusNotFound, `{}`)
		return
	case strings.HasSuffix(r.URL.Path, "/beads"):
		room := strings.TrimPrefix(r.URL.Query().Get("label"), "extmsg:group:participant:v1:")
		answer(http.StatusOK, `{"items":[{"status":"open","labels":["gc:extmsg-participant"],"metadata":{"group_id":%q,"session_id":%q}}]}`, room, c.groups[room])
		return
	case strings.Contains(r.URL.Path, "/bead/"), strings.Contains(r.URL.Path, "/session/"):
		if c.silent {
			answer(http.StatusServiceUnavailable, `{}`)
			return
		}
		bead := strings.Contains(r.URL.Path, "/bead/")
		for id, s := range c.sessions {
			state := "open"
			if s.closed {
				state = "closed"
			}
			switch {
			case bead && last == id:
				answer(http.StatusOK, `{"id":%q,"issue_type":"session","status":%q,"metadata":{"alias":%q,"session_name":%q}}`, id, state, s.alias, s.name)
				return
			case !bead && (last == id || !s.closed && (last == s.alias || last == s.name)):
				answer(http.StatusOK, `{"id":%q,"state":%q,"alias":%q,"session_name":%q}`, id, state, s.alias, s.name)
				return
			}
		}
		answer(http.StatusNotFound, `{}`)
		return
	}
	c.mu.Unlock()
	defer c.mu.Lock()
	c.base.ServeHTTP(w, r)
}

const seatRoom = "C_SEATROOM"

// seatRun is an adapter in front of a seatCity, for rooms that are no company room.
type seatRun struct {
	*seatCity
	gc  *mentionOnlyGCStub
	cfg config
}

func newSeatRun(t *testing.T, sessions map[string]citySession, names map[string]identityRecord, handles map[string]string) *seatRun {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	gc := &mentionOnlyGCStub{}
	s := &seatRun{gc: gc, seatCity: newSeatCity(t, gc.handler(), sessions)}
	s.rooms[seatRoom] = "somebody-else"
	s.cfg = mentionOnlyTestConfig(t, s.url)
	s.cfg.bindingCheck, s.cfg.deliveredIDs = newBindingCheckCache(), newDeliveredIDs()
	s.cfg.handleAliases = newTestHandleAliasRegistry(t)
	var err error
	if s.cfg.identities, err = newIdentityRegistry(filepath.Join(t.TempDir(), "identities.json")); err != nil {
		t.Fatal(err)
	}
	for id, rec := range names {
		if err := s.cfg.identities.Set(id, rec); err != nil {
			t.Fatal(err)
		}
	}
	for handle, session := range handles {
		if err := s.cfg.handleAliases.Set(handle, session); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// tell brings one line of a person, and gives the sessions that got a copy of
// their own once every lane is done.
func (s *seatRun) tell(t *testing.T, text string) []string {
	t.Helper()
	s.start(t, text)
	if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
		t.Fatal("a lane did not end")
	}
	return s.copies()
}

func (s *seatRun) start(t *testing.T, text string) {
	t.Helper()
	processSlackEvent(s.cfg, s.cfg.handleAliases, nil, nil, nil, nil, plainRoomEnvelope(t, "Ev-seat", seatRoom, "100.000901", "", text), func() {})
}

func (s *seatRun) copies() (to []string) {
	_, injected := s.gc.snapshot()
	for _, j := range injected {
		to = append(to, j.sessionID)
	}
	slices.Sort(to)
	return to
}

func (s *seatRun) roomCopies() []externalInboundMessage {
	in, _ := s.gc.snapshot()
	return in
}

func wantCopies(t *testing.T, text string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%q went to %v, want %v", text, got, want)
	}
}

// ---- 1: who the session is, gc says ----

// The alias "desk" went from Wren's session to Finch's, and Wren's lives on under
// another one.
func TestNamedSeat_AnAliasThatMovedTakesNoLineAlong(t *testing.T) {
	s := newSeatRun(t, map[string]citySession{"ci-a": {alias: "wren", name: "wren-main"}, "ci-b": {alias: "desk", name: "finch-main"}},
		map[string]identityRecord{"ci-a": {Username: "Wren", Alias: "desk", SessionName: "wren-main"}}, nil)
	wantCopies(t, "@Wren", s.tell(t, "please ask @Wren"), "wren")
}

// A handle that names the alias goes where the alias went.
func TestNamedSeat_AHandleOfAnAliasThatMovedGoesWithIt(t *testing.T) {
	s := newSeatRun(t, map[string]citySession{"ci-a": {alias: "wren", name: "wren-main"}, "ci-b": {alias: "desk", name: "finch-main"}},
		map[string]identityRecord{"ci-a": {Username: "Wren", Alias: "desk", SessionName: "wren-main"}}, map[string]string{"front": "desk"})
	wantCopies(t, "@front", s.tell(t, "please ask @front"), "desk")
}

// The registration of a worker that ended keeps the alias that the next worker has
// now. bind-room writes the alias as the name and the session's own name beside it.
func TestNamedSeat_AnEndedWorkersHandleIsNotTheNextWorkers(t *testing.T) {
	s := newSeatRun(t, map[string]citySession{"ci-w1": {alias: "rig/worker-b", name: "worker-b-ci-w1", closed: true}, "ci-w2": {alias: "rig/worker-b", name: "worker-b-ci-w2"}}, nil, nil)
	if err := s.cfg.mentionOnly.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-w1", SessionName: "rig/worker-b", Handle: "helper", Aliases: []string{"worker-b-ci-w1"}}); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, "@helper", s.tell(t, "please ask @helper"))
}

// A listener's registration in the room still has the alias that is Finch's now.
func TestNamedSeat_AStaleRegistrationInTheRoomTakesNoLine(t *testing.T) {
	s := newSeatRun(t, map[string]citySession{"ci-a": {alias: "wren", name: "wren-main"}, "ci-b": {alias: "desk", name: "finch-main"}},
		map[string]identityRecord{"ci-b": {Username: "Finch"}}, nil)
	if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "ci-a", SessionName: "desk", Handle: "wren"}); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, "@Finch", s.tell(t, "please ask @Finch"), "desk")
}

// ---- 2: where a name begins and ends ----

func TestNamedSeat_ANameTakesNoOtherAddress(t *testing.T) {
	sessions := map[string]citySession{"ci-1": {alias: "one", name: "one-main"}, "ci-2": {alias: "two", name: "two-main"}, "ci-3": {alias: "three", name: "three-main"}}
	for _, c := range []struct {
		name, text string
		third      string // the display name of the third seat
		second     string // of the second one
		want       []string
	}{
		{name: "two handles side by side", text: "please ask @ops @desk", third: "Ops Desk", want: []string{"one", "two"}},
		{name: "the name of two words", text: "please ask @Ops Desk", third: "Ops Desk", want: []string{"three"}},
		{name: "a mention inside", text: "Ops <@U_PERSON> Desk", third: "Ops Desk"},
		{name: "a link inside", text: "Ops <https://desk.example|here> Desk", third: "Ops Desk"},
		{name: "the end of a sentence inside", text: "we have no Ops. Desk work goes on", third: "Ops Desk"},
		{name: "a line's end inside", text: "Ops\nDesk", third: "Ops Desk"},
		{name: "a sign that tells two names apart", text: "ask the R&amp;D Desk", second: "R D Desk", third: "R&D Desk", want: []string{"three"}},
		{name: "the other one of the two", text: "ask the R D Desk", second: "R D Desk", third: "R&D Desk", want: []string{"two"}},
		{name: "a comma that tells two names apart", text: "ask Quill, Desk", second: "Quill Desk", third: "Quill, Desk", want: []string{"three"}},
		{name: "a sign at the end", text: "ask C++ about it", second: "C", third: "C++", want: []string{"three"}},
		{name: "capitals that tell two names apart", text: "ask @QUILL", second: "Quill", third: "QUILL", want: []string{"three"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			names := map[string]identityRecord{"ci-3": {Username: c.third}}
			if c.second != "" {
				names["ci-2"] = identityRecord{Username: c.second}
			}
			s := newSeatRun(t, sessions, names, map[string]string{"ops": "ci-1", "desk": "ci-2"})
			wantCopies(t, c.text, s.tell(t, c.text), c.want...)
		})
	}
}

// ---- 3: whose a group is ----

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
			nameSeatsInGroup(t, s, c.forget)
			before := recoverGroupLine(t, s, c.text)
			awaitWaitGroup(&dispatchInflightWG, 5*time.Second)
			if calls := s.gc.sessionCalls()[before:]; len(calls) != 0 {
				t.Fatalf("a session outside the group got its line: %+v", calls)
			}
		})
	}
}

// ---- 4, 5, 7, 8, 11: company rooms ----

// seatRoomRun is a company room in front of a seatCity.
type seatRoomRun struct {
	*seatCity
	h  *companyHarness
	gc *fakeGC
}

func newSeatRoomRun(t *testing.T, sessions map[string]citySession, names map[string]identityRecord, dm []DMBinding, tune func(*companyDirectoryFile, *companyBindingsFile)) *seatRoomRun {
	t.Helper()
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	gc := newFakeGC(t)
	city := newSeatCity(t, gc.server.Config.Handler, sessions)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	if tune != nil {
		tune(&df, &bf)
	}
	h := newCompanyHarness(t, city.url, &df, &bf, 4)
	h.openBarrier()
	withMentionOnlyLane(t, h)
	h.gw.cfg.handleAliases = newTestHandleAliasRegistry(t)
	ids, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for id, rec := range names {
		if err := ids.Set(id, rec); err != nil {
			t.Fatal(err)
		}
	}
	h.gw.cfg.identities = ids
	if dm != nil {
		h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: dm})
	}
	return &seatRoomRun{seatCity: city, h: h, gc: gc}
}

// posts counts the copies of a line by session, whichever road took them.
func (s *seatRoomRun) posts() map[string]int {
	n := map[string]int{}
	for _, c := range s.gc.sessionCalls() {
		n[strings.TrimSuffix(c.path[strings.Index(c.path, "/session/")+len("/session/"):], "/messages")]++
	}
	return n
}

func wantPosts(t *testing.T, text string, got map[string]int, want ...string) {
	t.Helper()
	all := map[string]int{}
	for _, s := range want {
		all[s] = 1
	}
	if fmt.Sprint(got) != fmt.Sprint(all) {
		t.Errorf("%q: copies %v, want %v", text, got, all)
	}
}

// The member's direct messages go to one session and the room's lines to another.
// The seat's display name stands on the first one.
func TestNamedSeat_AMembersLineIsItsRoomSessions(t *testing.T) {
	for _, text := range []string{"Service Desk @desk please check", "@desk Service Desk please check", "Service Desk please check", "@desk please check"} {
		s := newSeatRoomRun(t, map[string]citySession{"ci-dm": {alias: "desk-dm", name: "desk-dm-main"}, "ci-room": {alias: "desk-room", name: "desk-room-main"}},
			map[string]identityRecord{"ci-dm": {Username: "Service Desk"}}, []DMBinding{{Agent: "desk", Session: "desk-dm"}},
			func(df *companyDirectoryFile, bf *companyBindingsFile) {
				df.Agents = append(df.Agents, CompanyAgent{Name: "desk", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
				df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie", "riley", "desk"}, []string{"ollie", "riley", "desk"}
				bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "orchestrator-team", Agent: "desk", Session: "desk-room"})
			})
		admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009500", text))
		s.h.wait()
		wantPosts(t, text, s.posts(), "ollie-main", "desk-room")
	}
}

// riley sits in two rooms with a session for each, and has no direct messages.
func TestNamedSeat_AMemberWithASessionForEachRoom(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-main"}, "ci-riley2": {alias: "riley-other", name: "riley-other"}}, nil, nil,
		func(df *companyDirectoryFile, bf *companyBindingsFile) {
			df.Rooms = append(df.Rooms, CompanyRoom{Name: "other-room", TeamID: testTeamID, ChannelID: "C0OTHER01", Members: []string{"riley"}, MentionWake: []string{"riley"}})
			bf.Bindings = append(bf.Bindings, CompanyBinding{Room: "other-room", Agent: "riley", Session: "riley-other"})
		})
	text := "@riley look at this"
	admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009510", text))
	s.h.wait()
	wantPosts(t, text, s.posts(), "ollie-main", "riley-main")
}

// The room's row omits quinn, whose app sits in the room: the mention reaches quinn
// by the company road. The handle beside it names the same session.
func TestNamedSeat_AMentionAndAHandleOfOneSeatAreOneCopy(t *testing.T) {
	for _, c := range []struct {
		name   string
		in     bool // quinn's app is in the room
		answer bool // Slack says who is in the room
	}{{"in the room", true, true}, {"not in the room", false, true}, {"Slack does not say", true, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-quinn": {alias: "quinn-dm", name: "quinn-main"}}, map[string]identityRecord{"ci-quinn": {Username: "Quinn, Night Desk"}},
				[]DMBinding{{Agent: "quinn", Session: "quinn-dm"}}, func(df *companyDirectoryFile, _ *companyBindingsFile) {
					df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
				})
			var calls int32
			s.h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": c.in}, c.answer, &calls)
			for i, text := range []string{"<@U0AAAAAA3> ask @quinn", "<@U0AAAAAA3> ask Quinn"} {
				before := s.posts()["quinn-dm"]
				admitCompanyRoomMessage(t, s.h, humanMessage(fmt.Sprintf("1700000000.00952%d", i), text))
				s.h.wait()
				if got := s.posts()["quinn-dm"] - before; got != 1 {
					t.Errorf("%q: quinn got %d copies, want one", text, got)
				}
			}
		})
	}
}

// ollie hears every line of the room in a session of the second city, and riley's
// session here has the same name.
func TestNamedSeat_TwoCitiesOneSessionName(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "desk", name: "riley-main"}}, map[string]identityRecord{"ci-riley": {Username: namedFrontName}}, nil,
		func(_ *companyDirectoryFile, bf *companyBindingsFile) {
			bf.Bindings[0].Session, bf.Bindings[0].City = "desk", "second-city"
			bf.Bindings[1].Session = "desk"
		})
	s.h.gw.cfg.companyCityAPIs = map[string]string{"second-city": s.gc.server.URL}
	admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009530", "Robin, look at this"))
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

// The adapter stops with a copy owed to the session "s1", which gc calls planner. No
// display name and no registration in the room say so.
func TestNamedSeat_AnOwedCopyOutlivesARestart(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"s1": {alias: "planner", name: "planner-desk"}}, nil, nil, nil)
	if err := s.h.gw.cfg.handleAliases.Set("ops", "s1"); err != nil {
		t.Fatal(err)
	}
	ev := humanMessage("1700000000.009540", "please ask @ops")
	s.h.gw.mentionOnlyLaneStart = func() bool { return false }
	admitCompanyRoomMessage(t, s.h, ev)
	s.h.wait()
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ev.TS}
	r, err := s.h.gw.store().Get(origin)
	if err != nil || r == nil {
		t.Fatalf("receipt: %v %v", r, err)
	}
	if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
		cur.MentionOnlyLane = nil
		cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "planner", Reason: mentionOnlyReasonNamed, NotThere: true}}
	}); err != nil {
		t.Fatal(err)
	}
	s.h.gw.mentionOnlyLaneStart = nil
	s.h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
	for range 2 {
		s.h.gw.replayMentionOnlyPending()
		s.h.wait()
	}
	wantPosts(t, ev.Text, s.posts(), "ollie-main", "planner")
}

// gc does not answer for a moment. The seat has no name that anybody wrote down.
func TestNamedSeat_AMomentWithoutGCLosesNoLine(t *testing.T) {
	sessions := map[string]citySession{"ci-live": {name: "s-ci-live"}, "ci-new": {alias: "planner", name: "planner-desk"}}
	t.Run("a room of gc's", func(t *testing.T) {
		s := newSeatRun(t, sessions, map[string]identityRecord{"ci-new": {Username: "Quill"}}, map[string]string{"ops": "ci-live"})
		s.silent = true
		s.start(t, "please ask @ops and Quill")
		time.Sleep(100 * time.Millisecond)
		s.set(func(c *seatCity) { c.silent = false })
		if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
			t.Fatal("a lane did not end")
		}
		wantCopies(t, "please ask @ops and Quill", s.copies(), "ci-live", "planner")
	})
	t.Run("a company room", func(t *testing.T) {
		s := newSeatRoomRun(t, sessions, nil, nil, func(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].AmbientWake = nil })
		if err := s.h.gw.cfg.handleAliases.Set("ops", "ci-live"); err != nil {
			t.Fatal(err)
		}
		s.silent = true
		admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009550", "please ask @ops"))
		time.Sleep(200 * time.Millisecond)
		s.set(func(c *seatCity) { c.silent = false })
		s.h.wait()
		wantPosts(t, "please ask @ops", s.posts(), "ci-live")
	})
	t.Run("a member of a company room", func(t *testing.T) {
		s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley-main", name: "riley-1"}}, map[string]identityRecord{"ci-riley": {Username: "Robin"}}, nil,
			func(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].AmbientWake = nil })
		s.silent = true
		admitCompanyRoomMessage(t, s.h, humanMessage("1700000000.009560", "please ask Robin"))
		time.Sleep(200 * time.Millisecond)
		s.set(func(c *seatCity) { c.silent = false })
		s.h.wait()
		wantPosts(t, "please ask Robin", s.posts(), "riley-main")
	})
}

// Two seats have the name while gc is out, and one of them only posts by the other's
// app. Who goes first is settled when gc is back, in either kind of room.
func TestNamedSeat_WhoGoesFirstIsSettledWhenGCIsBack(t *testing.T) {
	h, gc, city := namedRoomHarness(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
		df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie"}, []string{"ollie"}
		bf.Bindings = bf.Bindings[:1]
	})
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-main"}}})
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	city.set(func(c *seatCity) { c.silent = true })
	ev := humanMessage("1700000000.009570", "please ask Robin")
	admitCompanyRoomMessage(t, h, ev)
	time.Sleep(200 * time.Millisecond)
	city.set(func(c *seatCity) { c.silent = false })
	h.wait()
	if _, copies := roomOutcome(t, h, gc, ev.TS); !slices.Equal(copies, []string{"riley"}) {
		t.Fatalf("copies went to %v, want riley alone: the back office only posts by its app", copies)
	}
}

// ---- 6: a room that is nobody's yet ----

func TestNamedSeat_TheDefaultSeatInANewRoomGetsOneCopy(t *testing.T) {
	sessions := map[string]citySession{"ci-mayor": {alias: "mayor", name: "mayor"}, "ci-planner": {alias: "planner", name: "planner-desk"}}
	names := map[string]identityRecord{"ci-mayor": {Username: "Morgan"}, "ci-planner": {Username: "Quill"}}
	for _, c := range []struct {
		name, text string
		room       string // the agent gc gives the room to before the line comes
		def        string
		unread     bool
		window     time.Duration // lines wait this long for company
		want       []string
	}{
		{name: "the first line names the default seat", text: "please ask Morgan", def: "mayor"},
		{name: "the first line goes by the buffer", text: "please ask Morgan", def: "mayor", window: 150 * time.Millisecond},
		{name: "the first line names somebody else", text: "please ask Quill", def: "mayor", want: []string{"planner"}},
		{name: "a city without a default seat", text: "please ask Quill", want: []string{"planner"}},
		{name: "gc does not say who has the room", text: "please ask Morgan", room: "mayor", unread: true},
		{name: "gc does not say that another seat has it", text: "please ask Quill", room: "mayor", unread: true, want: []string{"planner"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRun(t, sessions, names, nil)
			s.rooms = map[string]string{seatRoom: c.room}
			s.defaultSeat, s.roomsUnread = c.def, c.unread
			if c.window > 0 {
				cfg := s.cfg
				s.cfg.coalescer = newInboundCoalescer(c.window, nil)
				s.cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
					return deliverCoalescedBatch(cfg, channel, batch)
				}
			}
			s.start(t, c.text)
			time.Sleep(100 * time.Millisecond)
			s.set(func(city *seatCity) { city.roomsUnread = false })
			if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
				t.Fatal("a lane did not end")
			}
			wantCopies(t, c.text, s.copies(), c.want...)
			if !eventually(func() bool { return len(s.roomCopies()) == 1 }) {
				t.Errorf("%d room copies, want one", len(s.roomCopies()))
			}
		})
	}
}

// ---- 12: what the seat reads ----

func TestNamedSeat_TheCopyHasTheWholeLineAndSaysWhoIsMeant(t *testing.T) {
	for _, minimal := range []bool{false, true} {
		for _, text := range []string{"@Planner", "@Planner status", "please ask Planner"} {
			t.Run(fmt.Sprintf("%s, minimal %v", text, minimal), func(t *testing.T) {
				s := newSeatRun(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, map[string]identityRecord{"ci-1": {Username: "Planner"}}, nil)
				if minimal {
					s.cfg.injectionMode = "minimal"
				}
				wantCopies(t, text, s.tell(t, text), "quill")
				_, injected := s.gc.snapshot()
				if len(injected) != 1 {
					t.Fatalf("%d copies", len(injected))
				}
				if body := injected[0].body; !strings.Contains(body, text) || !strings.Contains(strings.ToLower(body), "targeted") {
					t.Errorf("the copy lacks the line or does not say that it is for its reader:\n%s", body)
				}
			})
		}
	}
}

// gc gives the room to the seat: it has one copy, the room's, and that one says it.
func TestNamedSeat_TheRoomsOwnCopySaysWhoIsMeant(t *testing.T) {
	for _, minimal := range []bool{false, true} {
		for _, text := range []string{"@Planner", "@Planner status", "please ask Planner"} {
			t.Run(fmt.Sprintf("%s, minimal %v", text, minimal), func(t *testing.T) {
				s := newSeatRun(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, map[string]identityRecord{"ci-1": {Username: "Planner"}}, nil)
				if minimal {
					s.cfg.injectionMode = "minimal"
				}
				s.rooms[seatRoom] = "quill"
				wantCopies(t, text, s.tell(t, text))
				room := s.roomCopies()
				if len(room) != 1 {
					t.Fatalf("%d room copies", len(room))
				}
				if room[0].ExplicitTarget != "quill" || !strings.Contains(room[0].Text, text) || !strings.Contains(strings.ToLower(room[0].Text), "targeted") {
					t.Errorf("the room's copy has target %q and the text\n%s", room[0].ExplicitTarget, room[0].Text)
				}
			})
		}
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
