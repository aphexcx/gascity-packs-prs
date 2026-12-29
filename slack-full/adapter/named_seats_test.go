package main

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A person's line that names a seat reaches that seat, whatever the room is bound
// to (gp-tbsgf). The city of these tests: a room that gc gives to the default seat
// "mayor"; a front desk with an app of its own; a back office that only posts by
// that app; a planner that posts by the shared app.

const (
	namedRoom       = "C_NAMED"
	namedFrontName  = "Robin, Front Desk Lead"
	namedBackName   = "Robin, Back Office Lead"
	namedPlanner    = "Quill, City Planner"
	namedDefault    = "Morgan, City Mayor"
	namedRequest    = " give me a status update on the first batch"
	namedMessageTS  = "100.000901"
	namedLookupPath = "/bead/"
)

type namedLine struct {
	text        string
	eventType   string // "" means message
	channel     string // "" means namedRoom
	channelType string
	thread      string
	posters     []string     // sessions that posted in the thread
	roomAgent   string       // the agent gc gives the room to, "" means mayor
	silentGC    bool         // gc answers no question about a session
	silent      *atomic.Bool // the same, for as long as it is set
	cityDown    bool         // gc is up and the city is not yet
	dmCity      string       // the city of the front desk's direct messages, "" means this one
	subtype     string
	handles     []namedHandle // what gc keeps of "gc slack bind-room"
	tune        func(*config)
}

// namedCity is gc's alias and name of each session. The names do not tell a closed
// one from a live one: gc calls a session without a name "s-" and its id, and a
// closed one of a pool keeps the names it had. ci-lane is a worker that posts under
// the back office's display name; ci-gone is on record nowhere in gc any more.
var namedCity = map[string][2]string{
	"ci-front": {"boxes-intake", "front-desk"}, "ci-front-old": {"", ""},
	"ci-back": {"back", "back-office"}, "ci-planner": {"planner", "planner"}, "ci-mayor": {"mayor", "mayor"},
	"ci-adhoc": {"", "s-ci-adhoc"}, "ci-pool-old": {"", "worker-ci-pool-old"},
	"ci-lane": {"rig/worker-b", "worker-b-ci-lane"}, "ci-lane-old": {"rig/worker-c", "worker-c-ci-lane-old"},
}

func namedState(id string) string {
	if strings.HasSuffix(id, "-old") {
		return "closed"
	}
	return "open"
}

func namedTestConfig(t *testing.T, line *namedLine) (config, *mentionOnlyGCStub) {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &mentionOnlyGCStub{}
	base := gc.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch {
		case r.Method != http.MethodGet || strings.Contains(r.URL.Path, "/events/"):
			base(w, r)
		case strings.Contains(r.URL.Path, "/extmsg/bindings"):
			agent := line.roomAgent
			if agent == "" {
				agent = "mayor"
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("conversation_id") == "" {
				_, _ = fmt.Fprint(w, `{"items":[],"total":0}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"items":[{"Status":"active","SessionID":"","AgentName":%q,"Conversation":{"provider":"slack","conversation_id":%q}}],"total":1}`, agent, namedRoom)
		case line.cityDown:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"status":404,"code":"city-not-found","detail":"not_found: city not found or not running: test-city"}`)
		case strings.HasSuffix(r.URL.Path, "/beads"):
			_, _ = fmt.Fprint(w, gcBeadPage(line.handles, r))
		case strings.HasSuffix(r.URL.Path, "/extmsg/groups") && slices.ContainsFunc(line.handles, func(h namedHandle) bool { return h.room == r.URL.Query().Get("conversation_id") }):
			_, _ = fmt.Fprintf(w, `{"ID":%q}`, "grp-"+r.URL.Query().Get("conversation_id"))
		case line.silentGC || (line.silent != nil && line.silent.Load()):
			w.WriteHeader(http.StatusBadGateway)
		case strings.Contains(r.URL.Path, namedLookupPath):
			names, ok := namedCity[last]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"issue_type":"session","status":%q,"metadata":{"alias":%q,"session_name":%q}}`, last, namedState(last), names[0], names[1])
		case strings.Contains(r.URL.Path, "/session/"):
			for id, names := range namedCity {
				if last == id || last == names[0] || last == names[1] {
					_, _ = fmt.Fprintf(w, `{"id":%q,"state":%q,"alias":%q,"session_name":%q}`, id, namedState(id), names[0], cmp.Or(names[1], "s-"+id))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			base(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := mentionOnlyTestConfig(t, srv.URL)
	cfg.busyReaction = "" // its goroutine outlives the line, and Slack's stand-in changes
	reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mo.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Set("C_ELSEWHERE", mentionOnlyBinding{SessionID: "ci-mayor", SessionName: "mayor", Handle: "mayor"}); err != nil {
		t.Fatal(err)
	}
	cfg.mentionOnly, cfg.bindingCheck = reg, newBindingCheckCache()
	df := standardSeatDirectory()
	bf := companyBindingsFile{SchemaVersion: 1, Bindings: []CompanyBinding{{Room: "example-room", Agent: "boxes-intake", Session: "front-desk"}},
		PostsOnly: []PostsOnlyRow{{Agent: "boxes-intake", Session: "back-office"}}}
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "front-desk", City: line.dmCity}}}
	fix := newSeatPublishFixture(t, srv.URL, &df, &bf, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
	cfg.companyGateway, cfg.companySecretsDir = fix.cfg.companyGateway, fix.secrets
	if cfg.identities, err = newIdentityRegistry(filepath.Join(t.TempDir(), "identities.json")); err != nil {
		t.Fatal(err)
	}
	for id, name := range map[string]string{"ci-front": namedFrontName, "ci-front-old": namedFrontName, "ci-back": namedBackName, "ci-planner": namedPlanner, "ci-mayor": namedDefault,
		"ci-adhoc": "Wren", "ci-pool-old": namedPlanner, "ci-lane": namedBackName, "ci-lane-old": "Finch", "ci-gone": "Finch"} {
		if err := cfg.identities.Set(id, identityRecord{Username: name}); err != nil {
			t.Fatal(err)
		}
	}
	cfg.identities.remember(gcSessionIdentityRecord{ID: "ci-lane-old", Alias: "rig/worker-c", Name: "worker-c-ci-lane-old"})
	cfg.handleAliases = newTestHandleAliasRegistry(t)
	if err := cfg.handleAliases.Set("ops", "ci-planner"); err != nil {
		t.Fatal(err)
	}
	if cfg.roomHandles = new(roomHandles); !line.cityDown {
		if err := cfg.roomHandles.refresh(cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range line.posters {
		cfg.ownThreads.record(namedRoom, line.thread, p)
	}
	if line.tune != nil {
		line.tune(&cfg)
	}
	return cfg, gc
}

func (l namedLine) envelope(t *testing.T, eventID string) slackEventEnvelope {
	t.Helper()
	kind, channel := l.eventType, l.channel
	if kind == "" {
		kind = "message"
	}
	if channel == "" {
		channel = namedRoom
	}
	env := botMentionEnvelope(t, kind, eventID, channel, namedMessageTS, l.thread, l.text, true)
	for field, value := range map[string]string{"channel_type": l.channelType, "subtype": l.subtype} {
		if value != "" {
			env.Event = []byte(strings.Replace(string(env.Event), `{`, fmt.Sprintf(`{%q:%q,`, field, value), 1))
		}
	}
	return env
}

// namedSessions gives the sessions of the city that a run's direct copies went to.
func namedSessions(gc *mentionOnlyGCStub) (got []string) {
	_, injected := gc.snapshot()
	for _, j := range injected {
		who := j.sessionID
		for id, names := range namedCity {
			if j.sessionID == names[0] || j.sessionID == names[1] {
				who = id
			}
		}
		got = append(got, who)
	}
	slices.Sort(got)
	return got
}

func tellNamed(t *testing.T, line namedLine) (sessions []string, roomCopies int) {
	t.Helper()
	cfg, gc := namedTestConfig(t, &line)
	processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, "Ev-named"), func() {})
	if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
		t.Fatal("a dispatch did not end")
	}
	in, _ := gc.snapshot()
	return namedSessions(gc), len(in)
}

// The line that failed, in the shape Slack sent it: the main app's copy, which
// opens with the mention of a seat's own app.
func TestNamedSeat_TagOfTheSeatsOwnAppReachesTheSeat(t *testing.T) {
	got, room := tellNamed(t, namedLine{text: "<@" + seatTestBoxesBotUser + ">" + namedRequest})
	if !slices.Equal(got, []string{"ci-front"}) || room != 1 {
		t.Fatalf("direct copies = %v, room copies = %d; want one to the seat whose app was mentioned, and the room's own", got, room)
	}
}

// The same line with the name typed, title and all.
func TestNamedSeat_TypedDisplayNameReachesTheSeat(t *testing.T) {
	got, room := tellNamed(t, namedLine{text: "@" + namedFrontName + namedRequest})
	if !slices.Equal(got, []string{"ci-front"}) || room != 1 {
		t.Fatalf("direct copies = %v, room copies = %d; want one to the seat of that name, and the room's own", got, room)
	}
}

// Who gets a copy of its own, by the words of the line.
func TestNamedSeat_OneRuleForEveryName(t *testing.T) {
	front, back, planner, mayor := []string{"ci-front"}, []string{"ci-back"}, []string{"ci-planner"}, []string{"ci-mayor"}
	bot := "<@" + seatTestBoxesBotUser + ">"
	for name, c := range map[string]struct {
		line namedLine
		want []string
	}{
		"a mention in the middle":                 {namedLine{text: "could " + bot + " look at this"}, front},
		"a mention and the name":                  {namedLine{text: bot + " Robin, look at this"}, front},
		"the name and the title without a comma":  {namedLine{text: "@Robin Front Desk Lead look at this"}, front},
		"the name alone":                          {namedLine{text: "@Robin look at this"}, front},
		"the name alone, small":                   {namedLine{text: "@robin: look at this"}, front},
		"the name without a sign":                 {namedLine{text: "I think Robin knows."}, front},
		"bold":                                    {namedLine{text: "*@Robin* _look_"}, front},
		"slanted":                                 {namedLine{text: "_@Robin_ look"}, front},
		"a posts-only seat by its whole name":     {namedLine{text: "@Robin, Back Office Lead look at this"}, back},
		"two seats":                               {namedLine{text: "@Robin and @Quill, look at this"}, []string{"ci-front", "ci-planner"}},
		"one seat twice":                          {namedLine{text: "@Quill, City Planner? Quill?"}, planner},
		"a handle alias in the middle":            {namedLine{text: "please ask @ops about it"}, planner},
		"the handle of a binding elsewhere":       {namedLine{text: "@mayor look at this", roomAgent: "boxes-intake"}, mayor},
		"a directory agent's name":                {namedLine{text: "@boxes-intake look at this"}, front},
		"a group direct message with a sign":      {namedLine{text: "@Robin look at this", channelType: "mpim"}, front},
		"a private channel":                       {namedLine{text: "Robin, look at this", channelType: "group"}, front},
		"a thread reply also sent to the channel": {namedLine{text: "Robin, look at this", thread: "100.000100", subtype: "thread_broadcast"}, front},
		"a thread the seat posted in":             {namedLine{text: "Robin, look at this", thread: "100.000100", posters: []string{"ci-front"}}, front},
		"the seat that gc gives the room to":      {namedLine{text: "@Morgan, City Mayor look at this"}, nil},
		"gc gives the room to the mentioned seat": {namedLine{text: bot + " look at this", roomAgent: "boxes-intake"}, nil},
		"nobody is named":                         {namedLine{text: "look at this"}, nil},
		"a longer word":                           {namedLine{text: "Robinson looked at this"}, nil},
		"the possessive":                          {namedLine{text: "Robin's numbers look good"}, nil},
		"a small word":                            {namedLine{text: "a robin sat on the roof"}, nil},
		"an address":                              {namedLine{text: "write to desk@Robin or desk@robin.example"}, nil},
		"the label of a person or a link":         {namedLine{text: "<@U_PERSON|Robin> and <https://robin.example|Robin>"}, nil},
		"a handle without its sign":               {namedLine{text: "ops is down, the mayor knows, boxes-intake too"}, nil},
		"a direct message":                        {namedLine{text: "tell @Robin about it", channel: "D_NAMED", channelType: "im"}, nil},
		"a group direct message without a sign":   {namedLine{text: "Robin is slow today", channelType: "mpim"}, nil},
		"a mention in a group with the main app alone": {namedLine{text: bot + " look at this", channelType: "mpim", tune: func(c *config) {
			c.companyGateway.noteMpimMember(namedRoom, seatTestBoxesAppID, false)
		}}, front},
		"a mention in a group that the seat's app is in": {namedLine{text: bot + " look at this", tune: func(c *config) {
			c.companyGateway.noteMpimMember(namedRoom, seatTestBoxesAppID, true)
		}}, nil},
		"a worker posts under a name of its own": {namedLine{text: "@Robin, Back Office Lead look", tune: func(c *config) {
			_, _ = c.identities.Delete("ci-back")
		}}, []string{"ci-lane"}},
		"a closed worker's name is not the next worker's":                         {namedLine{text: "@Finch look at this"}, nil},
		"a seat without a lasting name":                                           {namedLine{text: "@Wren look at this"}, []string{"ci-adhoc"}},
		"gc gives the room to the mentioned seat and is silent about its session": {namedLine{text: bot + " look at this", roomAgent: "boxes-intake", silentGC: true}, nil},
		"the seat lives in another city":                                          {namedLine{text: bot + " and @boxes-intake, look at this", dmCity: "other-city"}, nil},
		"an app_mention of a channel":                                             {namedLine{text: bot + " look at this", eventType: "app_mention"}, front},
		"somebody else's app":                                                     {namedLine{text: "<@U_OTHERBOT> look at this"}, nil},
		"a name with a sign that Slack escapes": {namedLine{text: "could the R&amp;D Desk look at this", tune: func(c *config) {
			_ = c.identities.Set("ci-planner", identityRecord{Username: "R&D Desk"})
		}}, planner},
		"a name that two seats share": {namedLine{text: "@Quill look at this", roomAgent: "nobody", tune: func(c *config) {
			_ = c.identities.Set("ci-mayor", identityRecord{Username: "Quill, City Mayor"})
		}}, []string{"ci-mayor", "ci-planner"}},
		"this city takes no handles": {namedLine{text: "@ops look at this", tune: func(c *config) { c.handlePrefix = "" }}, nil},
		"the seat's session was replaced and has not registered its name": {namedLine{text: "@Quill look at this", tune: func(c *config) {
			_, _ = c.identities.Delete("ci-planner")
			_ = c.identities.Set("ci-planner-gone", identityRecord{Username: namedPlanner, Alias: "planner", SessionName: "planner"})
		}}, planner},
	} {
		t.Run(name, func(t *testing.T) {
			got, room := tellNamed(t, c.line)
			if !slices.Equal(got, c.want) {
				t.Errorf("%q went to %v, want %v", c.line.text, got, c.want)
			}
			if room != 1 {
				t.Errorf("%q: %d room copies, want the one that was always sent", c.line.text, room)
			}
		})
	}
}

// Slack sends a mention twice: the main app's copy, and the copy of the app that
// was mentioned. Neither order, nor a gc that answers for one copy alone, wakes the
// seat twice.
func TestNamedSeat_TwoCopiesOfAMentionWakeItOnce(t *testing.T) {
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
	for _, order := range [][2]string{{"message", "app_mention"}, {"app_mention", "message"}} {
		for _, silent := range []int{-1, 0, 1} {
			for _, listens := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s first, gc silent for copy %d, listens %v", order[0], silent, listens), func(t *testing.T) {
					line := namedLine{text: "<@" + seatTestBoxesBotUser + "> Robin," + namedRequest, silent: &atomic.Bool{}}
					cfg, gc := namedTestConfig(t, &line)
					if listens {
						if err := cfg.mentionOnly.Set(namedRoom, mentionOnlyBinding{SessionID: "ci-front", SessionName: "front-desk"}); err != nil {
							t.Fatal(err)
						}
					}
					for i, kind := range order {
						line.silent.Store(i == silent)
						line.eventType = kind
						processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, "Ev-"+kind), func() {})
						if i == 0 && i != silent {
							awaitWaitGroup(&dispatchInflightWG, 10*time.Second)
						}
					}
					line.silent.Store(false)
					if !awaitWaitGroup(&dispatchInflightWG, 10*time.Second) {
						t.Fatal("a lane did not end")
					}
					if got := namedSessions(gc); !slices.Equal(got, []string{"ci-front"}) {
						t.Fatalf("direct copies = %v, want one", got)
					}
				})
			}
		}
	}
}

// A thread reply that is also sent to the channel and mentions the main app comes as a
// thread_broadcast and as an app_mention, in either order. It is one line for everybody.
func TestNamedSeat_ABroadcastThatMentionsTheAppIsOneLine(t *testing.T) {
	for _, order := range [][2]string{{"message", "app_mention"}, {"app_mention", "message"}} {
		line := namedLine{text: "<@" + testBotUserID + "> ask Quill", thread: "100.000100"}
		cfg, gc := namedTestConfig(t, &line)
		for _, kind := range order {
			line.eventType, line.subtype = kind, map[string]string{"message": "thread_broadcast"}[kind]
			processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, "Ev-"+kind), func() {})
			awaitWaitGroup(&dispatchInflightWG, 10*time.Second)
		}
		in, _ := gc.snapshot()
		if got := namedSessions(gc); !slices.Equal(got, []string{"ci-planner"}) || len(in) != 1 {
			t.Errorf("%s first: direct copies = %v, room copies = %d; want one of each", order[0], got, len(in))
		}
	}
}

// A handle that opens the line has a road of its own; the seat gets no second copy.
func TestNamedSeat_HandleAddressIsOneCopy(t *testing.T) {
	got, _ := tellNamed(t, namedLine{text: "@ops: look at this, Quill"})
	if !slices.Equal(got, []string{"ci-planner"}) {
		t.Fatalf("direct copies = %v, want the handle address's alone", got)
	}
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
	for id, name := range map[string]string{"ci-pool-old": namedPlanner, "ci-gone": "Finch"} {
		line := namedLine{cityDown: true}
		cfg, _ := namedTestConfig(t, &line)
		knows := func() bool {
			return slices.ContainsFunc(namesOfSeats(cfg, nil, nil), func(n seatName) bool { return n.ref.session == id })
		}
		ask := map[string]func(){
			"a line": func() {
				liveSeats(cfg, nil, seatsNamed(cfg, nil, nil, slackMessageEvent{User: "U1", Text: "@" + name}, true))
			},
			"the start": func() { learnSeats(cfg) },
		}
		for how, asks := range ask {
			if err := cfg.identities.Set(id, identityRecord{Username: name}); err != nil {
				t.Fatal(err)
			}
			line.cityDown = true
			if asks(); !knows() {
				t.Errorf("%s, %s: a city that is not up yet ended the session", id, how)
			}
			line.cityDown = false
			if asks(); knows() {
				t.Errorf("%s, %s: the next line asks gc about the ended session again", id, how)
			}
			if _, kept := cfg.identities.Get(id); !kept {
				t.Errorf("%s, %s: the display name is gone from the store", id, how)
			}
		}
	}
}

// A seat that is slow to take its copy does not hold up the room's, whether the room
// gets the line at once or from its buffer.
func TestNamedSeat_ASlowSeatDoesNotHoldTheRoomsCopy(t *testing.T) {
	for _, text := range []string{"@Quill look at this", "could Quill look at this"} {
		line := namedLine{text: text}
		cfg, gc := namedTestConfig(t, &line)
		gate := make(chan struct{})
		gc.streamGate = gate
		cfg.coalescer = newInboundCoalescer(time.Hour, nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, "Ev-slow"), func() {})
		}()
		select {
		case <-done:
		case <-time.After(mentionOnlyConfirmHold / 2):
			t.Errorf("%q: the room's copy waits for the seat", text)
		}
		close(gate)
		<-done
		dispatchInflightWG.Wait()
		if in, _ := gc.snapshot(); len(in) != 1 && !cfg.coalescer.pendingContains(namedRoom, namedMessageTS) {
			t.Errorf("%q: the room has no copy", text)
		}
		if got := namedSessions(gc); !slices.Equal(got, []string{"ci-planner"}) {
			t.Errorf("%q: direct copies = %v, want one to the planner", text, got)
		}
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

// ---- directory rooms ----
//
// The room lists ollie, who hears every line, and riley, who hears what mentions
// it. The planner and the back office are no members.

func namedRoomHarness(t *testing.T, tune func(*companyDirectoryFile, *companyBindingsFile)) (*companyHarness, *fakeGC, *seatCity) {
	t.Helper()
	gc := newFakeGC(t)
	df, bf := baseDirectoryFile(), baseBindingsFile()
	bf.PostsOnly = []PostsOnlyRow{{Agent: "riley", Session: "back-office"}}
	if tune != nil {
		tune(&df, &bf)
	}
	city := newSeatCity(t, gc.server.Config.Handler, map[string]citySession{"ci-ollie": {alias: "ollie", name: "ollie-main"}, "ci-riley": {alias: "riley", name: "riley-main"},
		"ci-back": {alias: "back", name: "back-office"}, "ci-planner": {alias: "planner", name: "planner-desk"}})
	h := newCompanyHarness(t, city.url, &df, &bf, 4)
	h.openBarrier()
	withMentionOnlyLane(t, h)
	ids, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for id, rec := range map[string]identityRecord{
		"ci-ollie":   {Username: "Ollie, Night Watch", Alias: "ollie", SessionName: "ollie-main"},
		"ci-riley":   {Username: namedFrontName, Alias: "riley", SessionName: "riley-main"},
		"ci-back":    {Username: namedBackName, Alias: "back", SessionName: "back-office"},
		"ci-planner": {Username: namedPlanner, Alias: "planner", SessionName: "planner-desk"},
	} {
		if err := ids.Set(id, rec); err != nil {
			t.Fatal(err)
		}
	}
	h.gw.cfg.identities = ids
	return h, gc, city
}

// roomOutcome says how the room's members were woken, and which sessions got a
// copy beside the room.
func roomOutcome(t *testing.T, h *companyHarness, gc *fakeGC, ts string) (wakes, copies []string) {
	t.Helper()
	r, err := h.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts})
	if err != nil || r == nil {
		t.Fatalf("receipt: %v %v", r, err)
	}
	for _, td := range r.Targets {
		wakes = append(wakes, td.Agent+" "+td.Kind)
	}
	lane, _ := mentionOnlyInjections(gc.sessionCalls())
	for session, bodies := range lane {
		for range bodies {
			copies = append(copies, session)
		}
	}
	slices.Sort(wakes)
	slices.Sort(copies)
	return wakes, copies
}

func TestNamedSeat_InADirectoryRoom(t *testing.T) {
	notEligible := func(df *companyDirectoryFile, _ *companyBindingsFile) { df.Rooms[0].MentionWake = []string{"ollie"} }
	elsewhere := func(_ *companyDirectoryFile, bf *companyBindingsFile) { bf.Bindings[1].City = "other-city" }
	for name, c := range map[string]struct {
		text          string
		tune          func(*companyDirectoryFile, *companyBindingsFile)
		wakes, copies []string
	}{
		"nobody is named":                     {text: "look at this", wakes: []string{"ollie ambient"}},
		"a member that hears every line":      {text: "@Ollie, Night Watch look at this", wakes: []string{"ollie targeted"}},
		"a member that hears mentions":        {text: "Robin, look at this", wakes: []string{"ollie ambient", "riley targeted"}},
		"a member by its directory name":      {text: "@riley look at this", wakes: []string{"ollie ambient", "riley targeted"}},
		"a member the row keeps from waking":  {text: "@Robin look at this", tune: notEligible, wakes: []string{"ollie ambient"}},
		"a mention and a name":                {text: "<@U0AAAAAA1> ask Robin", wakes: []string{"ollie targeted", "riley targeted"}},
		"a mention alone":                     {text: "<@U0AAAAAA2> look at this", wakes: []string{"riley targeted"}},
		"a seat that is no member":            {text: "@Quill, City Planner look at this", wakes: []string{"ollie ambient"}, copies: []string{"planner"}},
		"a mention, and a seat not a member":  {text: "<@U0AAAAAA2> ask Quill", wakes: []string{"riley targeted"}, copies: []string{"planner"}},
		"a posts-only seat by its whole name": {text: "@Robin, Back Office Lead look", wakes: []string{"ollie ambient"}, copies: []string{"back"}},
		"a member's namesake in another city": {text: "@Robin, Front Desk Lead look", tune: elsewhere, wakes: []string{"ollie ambient"}, copies: []string{"riley"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, gc, _ := namedRoomHarness(t, c.tune)
			ev := humanMessage("1700000000.009100", c.text)
			admitCompanyRoomMessage(t, h, ev)
			h.wait()
			wakes, copies := roomOutcome(t, h, gc, ev.TS)
			if !slices.Equal(wakes, c.wakes) || !slices.Equal(copies, c.copies) {
				t.Errorf("%q: the room woke %v and copies went to %v; want %v and %v", c.text, wakes, copies, c.wakes, c.copies)
			}
		})
	}
}

// The agent's direct messages go to one session and the room's lines to another. A
// line of the room is the second one's.
func TestNamedSeat_AMembersOtherSessionGetsNoCopy(t *testing.T) {
	h, gc, city := namedRoomHarness(t, func(_ *companyDirectoryFile, bf *companyBindingsFile) { bf.Bindings[1].Session = "teams.riley" })
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-dm"}}})
	if err := h.gw.cfg.identities.Set("ci-riley", identityRecord{Username: namedFrontName, Alias: "riley", SessionName: "teams__riley"}); err != nil {
		t.Fatal(err)
	}
	city.sessions["ci-riley"] = citySession{alias: "riley", name: "teams__riley"}
	for i, text := range []string{"@riley look at this", "@Robin look at this"} {
		ev := humanMessage(fmt.Sprintf("1700000000.00930%d", i), text)
		admitCompanyRoomMessage(t, h, ev)
		h.wait()
		wakes, copies := roomOutcome(t, h, gc, ev.TS)
		if !slices.Equal(wakes, []string{"ollie ambient", "riley targeted"}) || len(copies) != 0 {
			t.Errorf("%q: the room woke %v and copies went to %v; want ollie and riley, and no copy", text, wakes, copies)
		}
	}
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
		h, gc, _ := namedRoomHarness(t, func(df *companyDirectoryFile, _ *companyBindingsFile) {
			df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
		})
		h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "quinn", Session: "quinn-dm"}}})
		var calls int32
		h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": c.quinnIn}, c.answered, &calls)
		ev := humanMessage("1700000000.009400", "<@U0AAAAAA3> ask Robin")
		admitCompanyRoomMessage(t, h, ev)
		h.wait()
		if wakes, copies := roomOutcome(t, h, gc, ev.TS); !slices.Equal(wakes, c.want) || len(copies) != 0 {
			t.Errorf("quinn in the room %v, Slack answered %v: woke %v, copies %v; want %v", c.quinnIn, c.answered, wakes, copies, c.want)
		}
	}
}

// Slack has its answer before the copy for a seat outside the room is posted. A
// restart in between, before or after the seat was chosen, loses nothing.
func TestNamedSeat_OutsideTheDirectoryRoomSurvivesARestart(t *testing.T) {
	for _, chosen := range []bool{false, true} {
		t.Run(fmt.Sprintf("chosen %v", chosen), func(t *testing.T) {
			h, gc, _ := namedRoomHarness(t, nil)
			ev := humanMessage("1700000000.009200", "@Quill look at this")
			h.gw.mentionOnlyLaneStart = func() bool { return false }
			admitCompanyRoomMessage(t, h, ev)
			h.wait()
			origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ev.TS}
			if chosen {
				r, err := h.gw.store().Get(origin)
				if err != nil || r == nil {
					t.Fatalf("receipt: %v %v", r, err)
				}
				if err := h.gw.commitReceipt(r, func(cur *IngressReceipt) {
					cur.MentionOnlyLane = nil
					cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "planner", Reason: mentionOnlyReasonNamed, NotThere: true}}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, copies := roomOutcome(t, h, gc, ev.TS); len(copies) != 0 {
				t.Fatalf("copies before the restart: %v", copies)
			}
			h.gw.mentionOnlyLaneStart = nil
			h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
			for range 2 {
				h.gw.replayMentionOnlyPending()
				h.wait()
			}
			if _, copies := roomOutcome(t, h, gc, ev.TS); !slices.Equal(copies, []string{"planner"}) {
				t.Fatalf("copies after two starts: %v, want one to the planner", copies)
			}
		})
	}
}
