package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A person's line that names a seat reaches that seat, whatever the room is bound
// to (gp-tbsgf, gp-e4bit). The city of these tests: a room that gc gives to the default
// seat "mayor"; a front desk with an app of its own; a back office that only posts by
// that app; a planner that posts by the shared app.

const (
	namedFrontName = "Robin, Front Desk Lead"
	namedBackName  = "Robin, Back Office Lead"
	namedPlanner   = "Quill, City Planner"
	namedDefault   = "Morgan, City Mayor"
	namedRequest   = " give me a status update on the first batch"
)

// namedCity: gc calls a session without a name "s-" and its id, and a closed worker keeps
// the names it had. ci-lane is a worker that posts under the back office's display name;
// ci-gone is on record nowhere in gc any more.
func namedCity() map[string]citySession {
	return map[string]citySession{
		"ci-front": {alias: "boxes-intake", name: "front-desk", lasting: "boxes-intake"}, "ci-front-old": {lasting: "boxes-intake", closed: true},
		"ci-back": {alias: "back", name: "back-office", lasting: "back"}, "ci-planner": {alias: "planner", name: "planner", lasting: "planner"},
		"ci-mayor": {alias: "mayor", name: "mayor", lasting: "mayor"}, "ci-adhoc": {name: "s-ci-adhoc"}, "ci-pool-old": {name: "worker-ci-pool-old", closed: true},
		"ci-lane": {alias: "rig/worker-b", name: "worker-b-ci-lane"}, "ci-lane-old": {alias: "rig/worker-c", name: "worker-c-ci-lane-old", closed: true},
	}
}

type namedLine struct {
	text        string
	eventType   string // "" means message
	channel     string // "" means seatRoom
	channelType string // "" means channel
	thread      string
	posters     []string // sessions that posted in the thread
	roomAgent   string   // the agent gc gives the room to, "" means mayor
	silentGC    bool     // gc answers no question about a session for a while
	dmCity      string   // the city of the front desk's direct messages, "" means this one
	tune        func(*testing.T, *seatLane)
}

func newNamedLane(t *testing.T, line namedLine) *seatLane {
	t.Helper()
	s := newSeatLane(t, namedCity(), map[string]string{"ops": "ci-planner"})
	s.rooms = map[string]string{seatRoom: "mayor"}
	if line.roomAgent != "" {
		s.rooms[seatRoom] = line.roomAgent
	}
	if err := s.cfg.mentionOnly.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-mayor", SessionName: "mayor", Handle: "mayor"}); err != nil {
		t.Fatal(err)
	}
	df := standardSeatDirectory()
	bf := companyBindingsFile{SchemaVersion: 1, Bindings: []CompanyBinding{{Room: "example-room", Agent: "boxes-intake", Session: "front-desk"}},
		PostsOnly: []PostsOnlyRow{{Agent: "boxes-intake", Session: "back-office"}}}
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "front-desk", City: line.dmCity}}}
	s.of = newSeatPublishFixture(t, s.url, &df, &bf, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})).cfg.companyGateway
	s.identify(t, map[string]string{"ci-front": namedFrontName, "ci-front-old": namedFrontName, "ci-back": namedBackName, "ci-planner": namedPlanner, "ci-mayor": namedDefault,
		"ci-adhoc": "Wren", "ci-pool-old": namedPlanner, "ci-lane": namedBackName, "ci-lane-old": "Finch", "ci-gone": "Finch"})
	s.start(t)
	for _, p := range line.posters {
		s.cfg.ownThreads.record(seatRoom, line.thread, p)
	}
	if line.tune != nil {
		line.tune(t, s)
	}
	return s
}

// identify registers display names.
func (s *seatLane) identify(t *testing.T, names map[string]string) {
	t.Helper()
	if s.cfg.identities == nil {
		reg, err := newIdentityRegistry(filepath.Join(t.TempDir(), "identities.json"))
		if err != nil {
			t.Fatal(err)
		}
		s.cfg.identities = reg
		s.start(t)
	}
	for id, name := range names {
		if err := s.cfg.identities.Set(id, identityRecord{Username: name}); err != nil {
			t.Fatal(err)
		}
	}
}

func (l namedLine) envelope(t *testing.T, eventID, ts string) slackEventEnvelope {
	t.Helper()
	kind, channel, channelType := l.eventType, l.channel, l.channelType
	if kind == "" {
		kind = "message"
	}
	if channel == "" {
		channel = seatRoom
	}
	if channelType == "" {
		channelType = "channel"
	}
	env := botMentionEnvelope(t, kind, eventID, channel, ts, l.thread, l.text, true)
	if kind == "app_mention" { // Slack does not say there what kind of conversation it is
		return env
	}
	return inChannel(env, channelType)
}

// tellNamed brings the line. to are the sessions that got a copy beside the room's own, as
// the posts spell them, and rows says what became of the line's names.
func tellNamed(t *testing.T, line namedLine) (to, rows []string, roomCopies int) {
	t.Helper()
	s := newNamedLane(t, line)
	ts := fmt.Sprintf("%d.000901", s.clock.now().Unix())
	if line.silentGC {
		s.set(func(c *seatCity) { c.silent = true })
	}
	s.bring(line.envelope(t, "Ev-named", ts))
	if line.silentGC {
		time.Sleep(30 * time.Millisecond)
		s.set(func(c *seatCity) { c.silent = false })
	}
	s.quiet(t)
	to = s.posts("")
	slices.Sort(to)
	return to, s.record(t, ts).ends(t), len(s.inbound)
}

func wantNamed(t *testing.T, text string, to, wantTo, rows, wantRows []string) {
	t.Helper()
	if !slices.Equal(to, wantTo) {
		t.Errorf("%q went to %v, want %v", text, to, wantTo)
	}
	if !slices.Equal(rows, wantRows) {
		t.Errorf("%q: the record says %q, want %q", text, rows, wantRows)
	}
}

// The line that failed, in the shape Slack sent it: the main app's copy, which
// opens with the mention of a seat's own app.
func TestNamedSeat_TagOfTheSeatsOwnAppReachesTheSeat(t *testing.T) {
	text := "<@" + seatTestBoxesBotUser + ">" + namedRequest
	to, rows, room := tellNamed(t, namedLine{text: text})
	wantNamed(t, text, to, []string{"ci-front"}, rows, []string{"ci-front delivered"})
	if room != 1 {
		t.Errorf("%d room copies, want the room's own", room)
	}
}

// The same line with the name typed, title and all.
func TestNamedSeat_TypedDisplayNameReachesTheSeat(t *testing.T) {
	text := "@" + namedFrontName + namedRequest
	to, rows, room := tellNamed(t, namedLine{text: text})
	wantNamed(t, text, to, []string{"ci-front"}, rows, []string{"ci-front delivered"})
	if room != 1 {
		t.Errorf("%d room copies, want the room's own", room)
	}
}

// Who gets a copy of its own, by the words of the line, and what the record says of every
// name. The other records of "Robin" and "Quill" are never meant.
func TestNamedSeat_OneRuleForEveryName(t *testing.T) {
	front, back, planner := []string{"ci-front"}, []string{"ci-back"}, []string{"ci-planner"}
	robin := []string{"ci-front delivered", "name ci-back not_meant", "name ci-lane not_meant"}
	frontOnly, plannerOnly := []string{"ci-front delivered"}, []string{"ci-planner delivered"}
	bot := "<@" + seatTestBoxesBotUser + ">"
	noted := func(member bool) func(*testing.T, *seatLane) {
		return func(_ *testing.T, s *seatLane) {
			s.cfg.companyGateway.noteMpimMember(seatRoom, seatTestBoxesAppID, member)
		}
	}
	sawLive := func(kind string) func(*testing.T, *seatLane) {
		return func(_ *testing.T, s *seatLane) {
			s.cfg.inboundLiveness.mu.Lock()
			defer s.cfg.inboundLiveness.mu.Unlock()
			s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: kind}
		}
	}
	for name, c := range map[string]struct {
		line namedLine
		to   []string
		rows []string
	}{
		"a mention in the middle":                {namedLine{text: "could " + bot + " look at this"}, front, frontOnly},
		"a mention and the name":                 {namedLine{text: bot + " Robin, look at this"}, front, robin},
		"the name and the title without a comma": {namedLine{text: "@Robin Front Desk Lead look at this"}, front, frontOnly},
		"the name alone":                         {namedLine{text: "@Robin look at this"}, front, robin},
		"the name alone, small":                  {namedLine{text: "@robin: look at this"}, front, robin},
		"the name without a sign":                {namedLine{text: "I think Robin knows."}, front, robin},
		"bold":                                   {namedLine{text: "*@Robin* _look_"}, front, robin},
		"slanted":                                {namedLine{text: "_@Robin_ look"}, front, robin},
		"a posts-only seat by its whole name":    {namedLine{text: "@Robin, Back Office Lead look at this"}, back, []string{"ci-back delivered", "name ci-lane not_meant"}},
		"two seats": {namedLine{text: "@Robin and @Quill, look at this"}, []string{"ci-front", "ci-planner"},
			[]string{"ci-front delivered", "ci-planner delivered", "name ci-back not_meant", "name ci-lane not_meant", "name ci-pool-old not_meant"}},
		"one seat twice": {namedLine{text: "@Quill, City Planner? Quill?"}, planner,
			[]string{"ci-planner delivered", "name ci-pool-old not_meant", "name ci-pool-old not_meant"}},
		"a handle alias in the middle":                   {namedLine{text: "please ask @ops about it"}, planner, plannerOnly},
		"the handle of a binding elsewhere":              {namedLine{text: "@mayor look at this", roomAgent: "boxes-intake"}, []string{"ci-mayor"}, []string{"ci-mayor delivered", "name mayor-session not_meant"}},
		"a directory agent's name":                       {namedLine{text: "@boxes-intake look at this"}, front, frontOnly},
		"a group direct message with a sign":             {namedLine{text: "@Robin look at this", channelType: "mpim"}, front, robin},
		"a private channel":                              {namedLine{text: "Robin, look at this", channelType: "group"}, front, robin},
		"a thread the seat posted in":                    {namedLine{text: "Robin, look at this", thread: "100.000100", posters: []string{"ci-front"}}, front, robin},
		"the seat that gc gives the room to":             {namedLine{text: "@Morgan, City Mayor look at this"}, nil, []string{"ci-mayor delivered"}},
		"gc gives the room to the mentioned seat":        {namedLine{text: bot + " look at this", roomAgent: "boxes-intake"}, nil, frontOnly},
		"nobody is named":                                {namedLine{text: "look at this"}, nil, nil},
		"a longer word":                                  {namedLine{text: "Robinson looked at this"}, nil, nil},
		"the possessive":                                 {namedLine{text: "Robin's numbers look good"}, nil, nil},
		"a small word":                                   {namedLine{text: "a robin sat on the roof"}, nil, nil},
		"an address":                                     {namedLine{text: "write to desk@Robin or desk@robin.example"}, nil, nil},
		"the label of a person or a link":                {namedLine{text: "<@U_PERSON|Robin> and <https://robin.example|Robin>"}, nil, nil},
		"a handle without its sign":                      {namedLine{text: "ops is down, the mayor knows, boxes-intake too"}, nil, nil},
		"a direct message":                               {namedLine{text: "tell @Robin about it", channel: "D_NAMED", channelType: "im"}, nil, nil},
		"a group direct message without a sign":          {namedLine{text: "Robin is slow today", channelType: "mpim"}, nil, nil},
		"a mention in a group with the main app alone":   {namedLine{text: bot + " look at this", channelType: "mpim", tune: noted(false)}, front, frontOnly},
		"a mention in a group that the seat's app is in": {namedLine{text: bot + " look at this", eventType: "app_mention", tune: noted(true)}, nil, nil},
		"a worker posts under a name of its own": {namedLine{text: "@Robin, Back Office Lead look", tune: func(_ *testing.T, s *seatLane) {
			_, _ = s.cfg.identities.Delete("ci-back")
		}}, []string{"ci-lane"}, []string{"ci-lane delivered"}},
		"a closed worker's name is not the next worker's":                         {namedLine{text: "@Finch look at this"}, nil, []string{"name ci-gone ended", "name ci-lane-old ended"}},
		"a seat without a lasting name":                                           {namedLine{text: "@Wren look at this"}, []string{"ci-adhoc"}, []string{"ci-adhoc delivered"}},
		"gc gives the room to the mentioned seat and is silent about its session": {namedLine{text: bot + " look at this", roomAgent: "boxes-intake", silentGC: true}, nil, frontOnly},
		"the seat lives in another city":                                          {namedLine{text: bot + " and @boxes-intake, look at this", dmCity: "other-city"}, nil, nil},
		"an app_mention of a channel":                                             {namedLine{text: bot + " look at this", eventType: "app_mention", tune: sawLive("channel")}, front, frontOnly},
		"somebody else's app":                                                     {namedLine{text: "<@U_OTHERBOT> look at this"}, nil, nil},
		"a name with a sign that Slack escapes": {namedLine{text: "could the R&amp;D Desk look at this", tune: func(_ *testing.T, s *seatLane) {
			_ = s.cfg.identities.Set("ci-planner", identityRecord{Username: "R&D Desk"})
		}}, planner, plannerOnly},
		"a name that two seats share": {namedLine{text: "@Quill look at this", roomAgent: "nobody", tune: func(_ *testing.T, s *seatLane) {
			_ = s.cfg.identities.Set("ci-mayor", identityRecord{Username: "Quill, City Mayor"})
		}}, []string{"ci-mayor", "ci-planner"}, []string{"ci-mayor delivered", "ci-planner delivered", "name ci-pool-old not_meant"}},
		"this city takes no handles": {namedLine{text: "@ops look at this", tune: func(t *testing.T, s *seatLane) { s.cfg.handlePrefix = ""; s.start(t) }}, nil, nil},
		// Not guessed from an alias that the adapter remembers: gc knows that session no more.
		"the seat's session was replaced and gc forgot it": {namedLine{text: "@Quill look at this", tune: func(_ *testing.T, s *seatLane) {
			_, _ = s.cfg.identities.Delete("ci-planner")
			_, _ = s.cfg.identities.Delete("ci-pool-old")
			_ = s.cfg.identities.Set("ci-planner-gone", identityRecord{Username: namedPlanner, Alias: "planner", SessionName: "planner"})
		}}, nil, []string{"name ci-planner-gone ended"}},
		"the seat's session was replaced and has not registered its name": {namedLine{text: "@Robin look at this", tune: func(_ *testing.T, s *seatLane) {
			for _, id := range []string{"ci-front", "ci-back", "ci-lane"} {
				_, _ = s.cfg.identities.Delete(id)
			}
		}}, front, frontOnly},
	} {
		t.Run(name, func(t *testing.T) {
			to, rows, room := tellNamed(t, c.line)
			wantNamed(t, c.line.text, to, c.to, rows, c.rows)
			if room != 1 {
				t.Errorf("%q: %d room copies, want the one that was always sent", c.line.text, room)
			}
		})
	}
}

// Slack sends a mention twice: the main app's copy, and the copy of the app that was
// mentioned. Neither order, nor a gc that is silent for one copy alone, wakes the seat
// twice: both copies have one record.
func TestNamedSeat_TwoCopiesOfAMentionWakeItOnce(t *testing.T) {
	for _, order := range [][2]string{{"message", "app_mention"}, {"app_mention", "message"}} {
		for _, silent := range []int{-1, 0, 1} {
			for _, listens := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s first, gc silent for copy %d, listens %v", order[0], silent, listens), func(t *testing.T) {
					line := namedLine{text: "<@" + seatTestBoxesBotUser + "> Robin," + namedRequest}
					s := newNamedLane(t, line)
					want := []string{"ci-front"}
					if listens {
						if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "ci-front", SessionName: "front-desk"}); err != nil {
							t.Fatal(err)
						}
					}
					ts := fmt.Sprintf("%d.000901", s.clock.now().Unix())
					for i, kind := range order {
						s.set(func(c *seatCity) { c.silent = i == silent })
						line.eventType = kind
						env := line.envelope(t, "Ev-"+kind, ts)
						s.cfg.inboundLiveness.noteInboundEnvelope(env, "")
						s.bring(env)
						time.Sleep(10 * time.Millisecond)
					}
					s.set(func(c *seatCity) { c.silent = false })
					s.quiet(t)
					if got := s.posts(""); !slices.Equal(got, want) {
						t.Fatalf("direct copies = %v, want one", got)
					}
					if rows := s.record(t, ts).ends(t); !slices.Contains(rows, "ci-front delivered") {
						t.Errorf("the record says %q, want the seat's copy delivered", rows)
					}
				})
			}
		}
	}
}

// A handle that opens the line has a road of its own; the seat gets no second copy.
func TestNamedSeat_HandleAddressIsOneCopy(t *testing.T) {
	to, rows, _ := tellNamed(t, namedLine{text: "@ops: look at this, Quill"})
	wantNamed(t, "@ops: look at this, Quill", to, []string{"ci-planner"}, rows, []string{"ci-planner delivered", "name ci-pool-old not_meant"})
}

// A display name belongs to the seat: gc's names of its session are kept beside it,
// survive a restart of the adapter, and leave the record of the session before.
func TestIdentityStore_KeepsTheSeatsNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identities.json")
	reg, err := newIdentityRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	told := make(chan string, 4)
	reg.onSet = func(session string) { told <- session }
	for _, row := range [][2]string{{"ci-1", "Robin, Trainee"}, {"ci-2", namedFrontName}} {
		id := row[0]
		if err := reg.Set(id, identityRecord{Username: row[1]}); err != nil {
			t.Fatal(err)
		}
		if got := <-told; got != id {
			t.Fatalf("onSet got %q, want %q", got, id)
		}
		reg.remember(gcSessionIdentityRecord{ID: id, Alias: "boxes-intake", Name: "front-desk"})
	}
	reg.remember(gcSessionIdentityRecord{ID: "ci-2", Alias: "boxes-intake", Name: "front-desk"})
	reg.remember(gcSessionIdentityRecord{ID: "ci-unknown", Alias: "x", Name: "y"})
	if err := reg.Set("ci-2", identityRecord{Username: namedFrontName, IconEmoji: "bell"}); err != nil {
		t.Fatal(err)
	}
	again, err := newIdentityRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]identityRecord{
		"ci-1": {Username: "Robin, Trainee"},
		"ci-2": {Username: namedFrontName, IconEmoji: "bell", Alias: "boxes-intake", SessionName: "front-desk"},
	}
	if got := again.all(); len(got) != 2 || got["ci-2"] != want["ci-2"] || got["ci-1"] != want["ci-1"] {
		t.Fatalf("store = %+v, want %+v", got, want)
	}
	if id, _, ok := again.sessionCalled([]string{"", "front-desk"}); !ok || id != "ci-2" {
		t.Fatalf("front-desk is session %q (%v), want ci-2", id, ok)
	}
}

// gc is asked once about a session that has ended and has no lasting name, whether gc
// calls it closed or knows it no more. A city that is not up yet says nothing about
// its sessions. A session can register its name again.
func TestNamedSeat_AnEndedSessionIsAskedAboutOnce(t *testing.T) {
	for id, name := range map[string]string{"ci-pool-old": "Heron", "ci-gone": "Finch"} {
		s := newSeatLane(t, namedCity(), nil)
		s.identify(t, nil)
		knows := func() bool {
			return slices.ContainsFunc(namesOfSeats(s.cfg, nil, nil), func(n seatName) bool { return n.ref.Record == id })
		}
		ask := map[string]func(){
			"a line": func() {
				s.tell(t, "@"+name+" look")
				for i := 0; i < 40; i++ { // the name of a silent city stays asked: no quiet lane
					s.clock.pass(time.Second)
					time.Sleep(2 * time.Millisecond)
				}
			},
			"the start": func() { learnSeats(s.cfg) },
		}
		for how, asks := range ask {
			if err := s.cfg.identities.Set(id, identityRecord{Username: name}); err != nil {
				t.Fatal(err)
			}
			s.set(func(c *seatCity) { c.silent = true })
			if asks(); !knows() {
				t.Errorf("%s, %s: a city that is not up yet ended the session", id, how)
			}
			s.set(func(c *seatCity) { c.silent = false })
			if asks(); knows() {
				t.Errorf("%s, %s: the next line asks gc about the ended session again", id, how)
			}
			if _, kept := s.cfg.identities.Get(id); !kept {
				t.Errorf("%s, %s: the display name is gone from the store", id, how)
			}
		}
	}
}

// A seat that is slow to take its copy does not hold up the room's, whether the room
// gets the line at once or from its buffer. Nor does a gc that is slow to say whose the
// name is.
func TestNamedSeat_ASlowSeatDoesNotHoldTheRoomsCopy(t *testing.T) {
	for _, text := range []string{"@Quill look at this", "could Quill look at this"} {
		s := newNamedLane(t, namedLine{})
		s.cfg.coalescer = newInboundCoalescer(time.Hour, nil)
		gate := make(chan struct{})
		s.onAsk = func(string) { <-gate }
		began := time.Now()
		ts := s.tell(t, text)
		if took := time.Since(began); took > 2*time.Second {
			t.Errorf("%q: the room's copy waits for the seat: %s", text, took)
		}
		if in := len(s.inbound); in != 1 && !s.cfg.coalescer.pendingContains(seatRoom, ts) {
			t.Errorf("%q: the room has no copy", text)
		}
		close(gate)
		s.quiet(t)
		wantNamed(t, text, s.posts(""), []string{"ci-planner"}, s.record(t, ts).ends(t), []string{"ci-planner delivered", "name ci-pool-old not_meant"})
	}
}

func TestLastingName(t *testing.T) {
	for _, c := range [][4]string{
		{"ci-1", "boxes", "front-desk", "boxes"}, {"ci-1", "", "front-desk", "front-desk"},
		{"ci-1", "", "worker-ci-1", ""}, {"ci-1", "rig/worker-b", "worker-b-ci-1", ""}, {"", "", "", ""},
	} {
		if got := lastingName(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("lastingName(%q, %q, %q) = %q, want %q", c[0], c[1], c[2], got, c[3])
		}
	}
}

// The alias "desk" went from Wren's session to Finch's, and Wren's lives on under another
// one: before the line, or while the copy waits.
func TestNamedSeat_AnAliasThatMovedTakesNoLineAlong(t *testing.T) {
	moved := map[string]citySession{"ci-a": {alias: "wren", name: "wren-main", lasting: "wren"}, "ci-b": {alias: "desk", name: "finch-main", lasting: "finch"}}
	s := newSeatLane(t, moved, nil)
	s.identify(t, map[string]string{"ci-a": "Wren"})
	s.cfg.identities.remember(gcSessionIdentityRecord{ID: "ci-a", Alias: "desk", Name: "wren-main"})
	to, rows := s.copies(t, "please ask @Wren")
	wantNamed(t, "@Wren", to, []string{"ci-a"}, rows, []string{"ci-a delivered"})

	s = newSeatLane(t, map[string]citySession{"ci-a": {alias: "desk", name: "wren-main", lasting: "wren"}, "ci-b": {alias: "finch", name: "finch-main", lasting: "finch"}}, map[string]string{"front": "desk"})
	s.roomsUnread = true
	ts := s.tell(t, "please ask @front")
	s.soon(t, "the copy is held for the session that has the alias", s.heldAs(t, ts, "ci-a", "not_posted"))
	s.set(func(c *seatCity) { c.sessions, c.roomsUnread = moved, false })
	s.quiet(t)
	wantNamed(t, "@front, whose alias moves during the wait", s.posts(""), []string{"ci-a"}, s.record(t, ts).ends(t), []string{"ci-a delivered"})
}

// A handle that names the alias goes where the alias went.
func TestNamedSeat_AHandleOfAnAliasThatMovedGoesWithIt(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-a": {alias: "wren", name: "wren-main"}, "ci-b": {alias: "desk", name: "finch-main"}}, map[string]string{"front": "desk"})
	s.identify(t, map[string]string{"ci-a": "Wren"})
	s.cfg.identities.remember(gcSessionIdentityRecord{ID: "ci-a", Alias: "desk", Name: "wren-main"})
	to, rows := s.copies(t, "please ask @front")
	wantNamed(t, "@front", to, []string{"ci-b"}, rows, []string{"ci-b delivered"})
}

// The registration of a worker that ended keeps the alias that the next worker has
// now. bind-room writes the alias as the name and the session's own name beside it.
func TestNamedSeat_AnEndedWorkersHandleIsNotTheNextWorkers(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-w1": {alias: "rig/worker-b", name: "worker-b-ci-w1", closed: true}, "ci-w2": {alias: "rig/worker-b", name: "worker-b-ci-w2"}}, nil)
	if err := s.cfg.mentionOnly.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-w1", SessionName: "rig/worker-b", Handle: "helper", Aliases: []string{"worker-b-ci-w1"}}); err != nil {
		t.Fatal(err)
	}
	to, rows := s.copies(t, "please ask @helper")
	wantNamed(t, "@helper", to, nil, rows, []string{"name ci-w1 ended"})
}

// A listener's registration in the room still has the alias that is Finch's now. A mention
// of the main app selects that listener, and Finch's copy does not count on it.
func TestNamedSeat_AStaleRegistrationInTheRoomTakesNoLine(t *testing.T) {
	for text, want := range map[string][]string{"please ask @Finch": {"ci-b"}, "<@" + testBotUserID + "> please ask @Finch": {"ci-a", "ci-b"}} {
		s := newSeatLane(t, map[string]citySession{"ci-a": {alias: "wren", name: "wren-main", lasting: "wren"}, "ci-b": {alias: "desk", name: "finch-main", lasting: "finch"}}, nil)
		s.identify(t, map[string]string{"ci-b": "Finch"})
		if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "ci-a", SessionName: "desk", Handle: "wren"}); err != nil {
			t.Fatal(err)
		}
		to, rows := s.copies(t, text)
		wantNamed(t, text, to, want, rows, []string{"ci-b delivered"})
	}
}

func TestNamedSeat_ANameTakesNoOtherAddress(t *testing.T) {
	sessions := func() map[string]citySession {
		return map[string]citySession{"ci-1": {alias: "one", name: "one-main"}, "ci-2": {alias: "two", name: "two-main"}, "ci-3": {alias: "three", name: "three-main"}}
	}
	for _, c := range []struct {
		name, text string
		third      string // the display name of the third seat
		second     string // of the second one
		want       []string
	}{
		{name: "two handles side by side", text: "please ask @ops @desk", third: "Ops Desk", want: []string{"ci-1", "ci-2"}},
		{name: "the name of two words", text: "please ask @Ops Desk", third: "Ops Desk", want: []string{"ci-3"}},
		{name: "a mention inside", text: "Ops <@U_PERSON> Desk", third: "Ops Desk"},
		{name: "a link inside", text: "Ops <https://desk.example|here> Desk", third: "Ops Desk"},
		{name: "the end of a sentence inside", text: "we have no Ops. Desk work goes on", third: "Ops Desk"},
		{name: "a line's end inside", text: "Ops\nDesk", third: "Ops Desk"},
		{name: "a sign that tells two names apart", text: "ask the R&amp;D Desk", second: "R D Desk", third: "R&D Desk", want: []string{"ci-3"}},
		{name: "the other one of the two", text: "ask the R D Desk", second: "R D Desk", third: "R&D Desk", want: []string{"ci-2"}},
		{name: "a comma that tells two names apart", text: "ask Quill, Desk", second: "Quill Desk", third: "Quill, Desk", want: []string{"ci-3"}},
		{name: "a sign at the end", text: "ask C++ about it", second: "C", third: "C++", want: []string{"ci-3"}},
		{name: "a sign at the end, the other way round", text: "ask C++ about it", second: "C++", third: "C", want: []string{"ci-2"}},
		{name: "the name without that sign", text: "ask C about it", second: "C", third: "C++", want: []string{"ci-2"}},
		{name: "a sign at the end of a name that nobody has", text: "ask C++ about it", second: "C"},
		{name: "a sign at the beginning", text: "please ask +Bay", second: "Bay", third: "+Bay", want: []string{"ci-3"}},
		{name: "a sign at the beginning, the other way round", text: "please ask +Bay", second: "+Bay", third: "Bay", want: []string{"ci-2"}},
		{name: "a sign at the beginning behind the address", text: "@+bay look", second: "Bay", third: "+Bay", want: []string{"ci-3"}},
		{name: "the other one without the sign", text: "@Bay look", second: "Bay", third: "+Bay", want: []string{"ci-2"}},
		{name: "signs that are around every word", text: "(Bay), \"Bay\"!", second: "Bay", third: "+Bay", want: []string{"ci-2"}},
		{name: "capitals that tell two names apart", text: "ask @QUILL", second: "Quill", third: "QUILL", want: []string{"ci-3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			names := map[string]string{"ci-3": c.third}
			if c.second != "" {
				names["ci-2"] = c.second
			}
			s := newSeatLane(t, sessions(), map[string]string{"ops": "ci-1", "desk": "ci-2"})
			s.identify(t, names)
			to, rows := s.copies(t, c.text)
			want := []string(nil)
			for _, id := range c.want {
				want = append(want, id+" delivered")
			}
			wantNamed(t, c.text, to, c.want, rows, want)
		})
	}
}

// ---- a room that is nobody's yet ----

func TestNamedSeat_TheDefaultSeatInANewRoomGetsOneCopy(t *testing.T) {
	for _, c := range []struct {
		name, text string
		room       string // the agent gc gives the room to before the line comes
		def        string
		unread     bool
		listens    bool // the seat is registered in the room, without the hold of gc's group
		window     time.Duration
		to         []string
		row        string
	}{
		{name: "the first line names the default seat", text: "please ask Morgan", def: "mayor", row: "ci-mayor delivered"},
		{name: "the first line goes by the buffer", text: "please ask Morgan", def: "mayor", window: 150 * time.Millisecond, row: "ci-mayor delivered"},
		{name: "the default seat is a listener too", text: "please ask Morgan", def: "mayor", listens: true, row: "ci-mayor delivered"},
		{name: "the first line names somebody else", text: "please ask Quill", def: "mayor", to: []string{"ci-planner"}, row: "ci-planner delivered"},
		{name: "a city without a default seat", text: "please ask Quill", to: []string{"ci-planner"}, row: "ci-planner delivered"},
		{name: "gc does not say who has the room", text: "please ask Morgan", room: "mayor", unread: true, row: "ci-mayor delivered"},
		{name: "gc does not say that another seat has it", text: "please ask Quill", room: "mayor", unread: true, to: []string{"ci-planner"}, row: "ci-planner delivered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatLane(t, map[string]citySession{"ci-mayor": {alias: "mayor", name: "mayor", lasting: "mayor"}, "ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, nil)
			s.identify(t, map[string]string{"ci-mayor": "Morgan", "ci-planner": "Quill"})
			s.rooms = map[string]string{seatRoom: c.room}
			s.defaultSeat, s.roomsUnread = c.def, c.unread
			if c.listens {
				if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "ci-mayor", SessionName: "mayor", Handle: "mayor"}); err != nil {
					t.Fatal(err)
				}
			}
			if c.window > 0 {
				cfg := s.cfg
				s.cfg.coalescer = newInboundCoalescer(c.window, nil)
				s.cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
					return deliverCoalescedBatch(cfg, channel, batch)
				}
			}
			ts := s.tell(t, c.text)
			time.Sleep(50 * time.Millisecond)
			s.set(func(city *seatCity) { city.roomsUnread = false })
			s.soonIn(t, "the row ends", func() bool { return len(s.record(t, ts).Done) == 1 }, 500*time.Millisecond)
			wantNamed(t, c.text, s.posts(""), c.to, s.record(t, ts).ends(t), []string{c.row})
			if in := len(s.inbound); in != 1 {
				t.Errorf("%d room copies, want one", in)
			}
		})
	}
}

// The room's own copy waits in a buffer for hours. After ten minutes the seat's copy goes
// out: a line is never lost to a room that may bring it.
func TestNamedSeat_ANewRoomHoldsTheCopyTenMinutesAtMost(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ops": "ci-planner"})
	s.rooms = map[string]string{}
	s.cfg.coalescer = newInboundCoalescer(time.Hour, nil) // the room's copy waits for company
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-planner", "not_posted"))
	s.pass(companyLateLineAge - s.clock.now().Sub(s.since(t, ts)) - time.Minute)
	if to := s.posts(oranges); len(to) != 0 {
		t.Fatalf("posted to %v while the room's own copy can still be the seat's", to)
	}
	s.soon(t, "the copy goes out", s.isDelivered(t, ts, "ci-planner"))
	if to := s.posts(oranges); !slices.Equal(to, []string{"ci-planner"}) || !strings.Contains(s.posted[0][1], lateLineMark) {
		t.Errorf("posted to %v:\n%q\nwant one copy, which says that it is late", to, s.posted)
	}
}

// ---- what the seat reads ----

func TestNamedSeat_TheCopyHasTheWholeLineAndSaysWhoIsMeant(t *testing.T) {
	for _, minimal := range []bool{false, true} {
		for _, text := range []string{"@Planner", "@Planner status", "please ask Planner"} {
			t.Run(fmt.Sprintf("%s, minimal %v", text, minimal), func(t *testing.T) {
				s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, nil)
				if minimal {
					s.cfg.injectionMode = "minimal"
				}
				s.identify(t, map[string]string{"ci-1": "Planner"})
				to, rows := s.copies(t, text)
				wantNamed(t, text, to, []string{"ci-1"}, rows, []string{"ci-1 delivered"})
				if body := s.posted[0][1]; !strings.Contains(body, text) || !strings.Contains(body, "this message names you") {
					t.Errorf("the copy lacks the line or does not say that it is for its reader:\n%s", body)
				}
			})
		}
	}
}

// gc gives the room to the seat: it has one copy, the room's. That one has the whole line
// and says which names it holds, which is true for every reader. This build puts no target
// on it.
func TestNamedSeat_TheRoomsOwnCopySaysWhoIsMeant(t *testing.T) {
	for _, minimal := range []bool{false, true} {
		for _, text := range []string{"@Planner", "@Planner status", "please ask Planner"} {
			t.Run(fmt.Sprintf("%s, minimal %v", text, minimal), func(t *testing.T) {
				s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, nil)
				if minimal {
					s.cfg.injectionMode = "minimal"
				}
				s.identify(t, map[string]string{"ci-1": "Planner"})
				s.rooms[seatRoom] = "quill"
				to, rows := s.copies(t, text)
				wantNamed(t, text, to, nil, rows, []string{"ci-1 delivered"})
				if room := s.inbound; len(room) != 1 || room[0].ExplicitTarget != "" || !strings.Contains(room[0].Text, text) || !strings.Contains(room[0].Text, "this message names Planner") {
					t.Errorf("the room's copies are %+v", room)
				}
			})
		}
	}
}

// gc keeps a group for the room, and the seat takes part in it. gc drops a group's line
// whose target is no handle of the group, and a display name is none. The target that a
// handle address has on main stays.
func TestNamedSeat_AGroupsCopySaysWhoIsMeantAndIsNotDropped(t *testing.T) {
	for text, target := range map[string]string{"@Planner status": "", "@quill status": "quill", "please ask Planner about the status": ""} {
		s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, nil)
		s.identify(t, map[string]string{"ci-1": "Planner"})
		if err := s.cfg.mentionOnly.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-1", SessionName: "quill", Handle: "quill"}); err != nil {
			t.Fatal(err)
		}
		s.rooms, s.groups = map[string]string{}, map[string]string{seatRoom: "quill"}
		to, rows := s.copies(t, text)
		wantNamed(t, text, to, nil, rows, []string{"ci-1 delivered"})
		if room := s.inbound; len(room) != 1 || room[0].ExplicitTarget != target || !strings.Contains(room[0].Text, "this message names") || !strings.Contains(room[0].Text, "status") {
			t.Errorf("%q: the room's copy is %+v, want the target %q", text, room, target)
		}
	}
}

// gc tells every reader of a room whose handle is not the line's target not to answer.
// So the target stays empty when a name stands in the line.
func TestNamedSeat_TheRoomsTargetSilencesNobody(t *testing.T) {
	for name, tune := range map[string]func(*seatLane){
		"others take part in the room": func(s *seatLane) { s.groups = map[string]string{seatRoom: "ci-other"} },
		"gc does not say who it is":    func(s *seatLane) { s.silent = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}, "ci-other": {alias: "other", name: "other-main"}}, map[string]string{"ops": "quill-main"})
			s.rooms[seatRoom] = "quill-main"
			tune(s)
			ts := s.tell(t, "please ask @ops")
			if room := s.inbound; len(room) != 1 || room[0].ExplicitTarget != "" || !strings.Contains(room[0].Text, "this message names @ops") {
				t.Errorf("the room's copy is %+v, want no target and the note", room)
			}
			s.set(func(c *seatCity) { c.silent = false })
			s.quiet(t)
			wantNamed(t, "please ask @ops", s.posts(""), nil, s.record(t, ts).ends(t), []string{"ci-1 delivered"})
		})
	}
}

// gc does not answer for a moment. The seat has no name that anybody wrote down.
func TestNamedSeat_AMomentWithoutGCLosesNoLine(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-live": {name: "s-ci-live"}, "ci-new": {alias: "planner", name: "planner-desk"}}, map[string]string{"ops": "ci-live"})
	s.identify(t, map[string]string{"ci-new": "Quill"})
	s.silent = true
	ts := s.tell(t, "please ask @ops and Quill")
	s.pass(time.Minute)
	if v := s.record(t, ts); len(v.Rows) != 2 || v.Rows[0].Session != "" || v.Rows[1].Session != "" {
		t.Fatalf("while gc is silent the record has %+v, want both names asked", v)
	}
	s.set(func(c *seatCity) { c.silent = false })
	s.quiet(t)
	to := s.posts("")
	slices.Sort(to)
	wantNamed(t, "please ask @ops and Quill", to, []string{"ci-live", "ci-new"}, s.record(t, ts).ends(t), []string{"ci-live delivered", "ci-new delivered"})
}

// ---- the order of a seat's lines ----

// An older line waits for one room, and the newer one comes in another. The seat reads them
// in their order, whatever name each of them has for it.
func TestNamedSeat_ALineKeepsItsPlaceBeforeNewerOnes(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ops": "ci-1", "plans": "planner"})
	s.silentOn["ci-1"] = true
	s.set(func(c *seatCity) { c.roomsUnread = true })
	first := s.tell(t, "please ask @ops first")
	s.clock.pass(2 * time.Second)
	second := s.tell(t, "please ask @plans second")
	s.pass(time.Minute)
	if to := s.posts(""); len(to) != 0 {
		t.Fatalf("posted to %v while gc is silent", to)
	}
	s.set(func(c *seatCity) { c.silentOn, c.roomsUnread = map[string]bool{}, false })
	s.quiet(t)
	s.record(t, first).ends(t)
	s.record(t, second).ends(t)
	if len(s.posted) != 2 || !strings.Contains(s.posted[0][1], "first") || !strings.Contains(s.posted[1][1], "second") {
		t.Fatalf("the seat read:\n%q", s.posted)
	}
}

// A copy that waited goes to another session than the one it waited under. The seat's
// newer lines do not wait for it any more when it is delivered.
func TestNamedSeat_ACopyThatWaitedHoldsNoLaterLine(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-old": {lasting: "planner", closed: true}}, nil)
	s.identify(t, map[string]string{"ci-old": "Robin"})
	s.silent = true
	ts := s.tell(t, "please ask Robin")
	order, later := s.cfg.mentionOnlyOrder, fmt.Sprintf("%d.000999", s.clock.now().Unix())
	holds := func(name string) bool { holds, _ := order.older(name, later); return holds }
	s.soon(t, "the copy that waits holds a newer line", func() bool { return holds("ci-old") })
	s.set(func(c *seatCity) { c.silent = false })
	s.quiet(t)
	wantNamed(t, "please ask Robin", s.posts(""), []string{"ci-started-1"}, s.record(t, ts).ends(t), []string{"ci-started-1 delivered"})
	for _, name := range []string{"ci-old", "ci-started-1", "planner"} {
		if holds(name) {
			t.Errorf("the delivered copy still holds newer lines for %s", name)
		}
	}
}

// What only one room or one group leaves open does not keep the seat from its lines
// elsewhere for a day. A person hears of it no later than of a line that gc refuses.
func TestNamedSeat_ACopyThatWaitsLongHoldsNobodyUp(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-1": {alias: "quill", name: "quill-main"}}, nil)
	s.identify(t, map[string]string{"ci-1": "Quill"})
	s.roomsUnread = true
	ts := s.tell(t, "please ask Quill")
	later := fmt.Sprintf("%d.000999", s.clock.now().Unix())
	holds := func() bool { holds, _ := s.cfg.mentionOnlyOrder.older("quill", later); return holds }
	s.soon(t, "the copy that waits holds a newer line", holds)
	s.pass(companyUnreadAge - s.clock.now().Sub(s.since(t, ts)) - 30*time.Second)
	if s.told() != 0 || !holds() {
		t.Errorf("before five minutes: %d mails, holds %v", s.told(), holds())
	}
	s.pass(90 * time.Second)
	s.soon(t, "somebody is told, and newer lines go on", func() bool { return s.told() == 1 && !holds() })
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.quiet(t)
	wantNamed(t, "please ask Quill", s.posts(""), []string{"ci-1"}, s.record(t, ts).ends(t), []string{"ci-1 delivered"})
}

// gc never says whose the name is. After five minutes a person hears of it, and after a day
// the line ends where a person sees it.
func TestNamedSeat_ANameThatNobodyCanPlaceEndsInTheOpen(t *testing.T) {
	s := newSeatLane(t, nil, map[string]string{"ops": "s1"})
	s.silent = true
	ts := s.tell(t, "please ask @ops")
	s.pass(companyUnreadAge + time.Minute)
	s.soon(t, "a mail says that it is late", func() bool { return s.told() == 1 })
	if age := s.clock.now().Sub(s.since(t, ts)); age >= companyLateLineAge {
		t.Errorf("the mail went out after %s", age)
	}
	for range 25 {
		s.clock.pass(time.Hour)
		time.Sleep(10 * time.Millisecond)
	}
	s.quiet(t)
	wantNamed(t, "please ask @ops", s.posts(""), nil, s.record(t, ts).ends(t), []string{"name s1 a_day"})
	s.soon(t, "a second mail says that it ended", func() bool { return s.told() == 2 })
}

// The seat's copy waits for the room's own, also when the line mentions the bot. The room's
// does not wait for the seat's.
func TestNamedSeat_TheRoomsCopyAndTheSeatsDoNotWaitForEachOther(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-mayor": {alias: "mayor", name: "mayor", lasting: "mayor"}}, nil)
	s.identify(t, map[string]string{"ci-mayor": "Morgan"})
	s.rooms, s.defaultSeat = map[string]string{}, "mayor"
	began := time.Now()
	text := "<@" + testBotUserID + "> Morgan, look at this"
	to, rows := s.copies(t, text)
	if took := time.Since(began); took > mentionOnlyConfirmHold/2 {
		t.Errorf("the room's copy took %s", took)
	}
	wantNamed(t, text, to, nil, rows, []string{"ci-mayor delivered"})
}
