package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// "gc slack bind-room" gives a session a handle in one room. In every other room the
// handle reaches the session too (gp-gjlfz). The city is the one of named_seats_test.go.

// namedHandle is a handle that a session has in the gc group of a room.
type namedHandle struct {
	room, handle, session, name string

	program, workspace, city, status string // "" means the adapter's own, and open
}

// gcBeadPage answers gc's list route for the groups and participants of handles, two
// rows to a page.
func gcBeadPage(handles []namedHandle, r *http.Request) string {
	var rows []string
	row := func(id, label, status string, meta map[string]string) {
		m, _ := json.Marshal(meta)
		rows = append(rows, fmt.Sprintf(`{"id":%q,"status":%q,"labels":[%q],"metadata":%s}`, id, status, label, m))
	}
	for i, h := range handles {
		group := "grp-" + h.room + h.program + h.workspace + h.city
		switch r.URL.Query().Get("label") {
		case "gc:extmsg-group":
			row(group, "gc:extmsg-group", "open", map[string]string{"provider": cmp.Or(h.program, "slack"), "account_id": cmp.Or(h.workspace, "T1"),
				"scope_id": cmp.Or(h.city, "test-city"), "conversation_id": h.room})
		case "gc:extmsg-participant", "extmsg:group:participant:v1:" + group:
			row(fmt.Sprintf("part-%d", i), "gc:extmsg-participant", cmp.Or(h.status, "open"),
				map[string]string{"group_id": group, "handle": h.handle, "session_id": h.session, "session_name": h.name})
		}
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	rows, next := rows[min(from, len(rows)):], ""
	if len(rows) > 2 {
		rows, next = rows[:2], strconv.Itoa(from+2)
	}
	return fmt.Sprintf(`{"items":[%s],"next_cursor":%q}`, strings.Join(rows, ","), next)
}

func TestNamedSeat_HandleOfAnotherRoom(t *testing.T) {
	planning := namedHandle{room: "C_PLANS", handle: "planning", session: "ci-planner", name: "planner"}
	lead := func(room, session, name string) namedHandle {
		return namedHandle{room: room, handle: "lead", session: session, name: name}
	}
	ops := func(room string) []namedHandle {
		return []namedHandle{{room: room, handle: "ops", session: "ci-front", name: "front-desk"}}
	}
	forMentions := func(room, session, name string) func(*config) {
		return func(c *config) {
			_ = c.mentionOnly.Set(room, mentionOnlyBinding{SessionID: session, SessionName: name, Handle: "lead"})
		}
	}
	planner, both := []string{"ci-planner"}, []string{"ci-front", "ci-planner"}
	for name, c := range map[string]struct {
		line namedLine
		want []string
	}{
		"in the middle of the line":  {namedLine{text: "please ask @planning", handles: []namedHandle{planning}}, planner},
		"at its start":               {namedLine{text: "@planning: look at this", handles: []namedHandle{planning}}, planner},
		"in other letters":           {namedLine{text: "@Planning look at this", handles: []namedHandle{planning}}, planner},
		"without its sign":           {namedLine{text: "planning is hard", handles: []namedHandle{planning}}, nil},
		"beside the display name":    {namedLine{text: "@planning: Quill, look", handles: []namedHandle{planning}}, planner},
		"in a group direct message":  {namedLine{text: "ask @planning", channelType: "mpim", handles: []namedHandle{planning}}, planner},
		"this city takes no handles": {namedLine{text: "ask @planning", handles: []namedHandle{planning}, tune: func(c *config) { c.handlePrefix = "" }}, nil},
		"on the second page of gc's list": {namedLine{text: "ask @planning",
			handles: []namedHandle{lead("C_A", "ci-front", "front-desk"), lead("C_B", "ci-front", "front-desk"), planning}}, planner},

		"two rooms gave it to two seats": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead("C_A", "ci-planner", "planner"), lead("C_B", "ci-front", "front-desk")}}, both},
		"two rooms gave it, one to a session that is named after its id": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead("C_A", "ci-adhoc", "s-ci-adhoc"), lead("C_B", "ci-front", "front-desk")}}, []string{"ci-adhoc", "ci-front"}},
		"two rooms gave it, one to a seat that only posts": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead("C_A", "ci-back", "back-office"), lead("C_B", "ci-front", "front-desk")}}, []string{"ci-back", "ci-front"}},
		"it is an alias too, of a session that is named after its id": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead("C_B", "ci-front", "front-desk")}, tune: func(c *config) { _ = c.handleAliases.Set("lead", "ci-adhoc") }}, []string{"ci-adhoc", "ci-front"}},
		"it is an alias too, and both have the session before": {namedLine{text: "ask @lead", tune: func(c *config) {
			_ = c.handleAliases.Set("lead", "ci-planner-gone")
			forMentions("C_B", "ci-planner-gone", "planner")(c)
		}}, planner},
		"the line's own room gave it too": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead(namedRoom, "ci-planner", "planner"), lead("C_B", "ci-front", "front-desk")}}, nil},
		"the line's own room gave it for mentions alone": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead("C_B", "ci-front", "front-desk")}, tune: forMentions(namedRoom, "ci-planner", "planner")}, planner},
		"another room gave it for mentions alone": {namedLine{text: "ask @lead",
			handles: []namedHandle{lead(namedRoom, "ci-planner", "planner")}, tune: forMentions("C_B", "ci-front", "front-desk")}, nil},
		"it is a handle alias too":                       {namedLine{text: "ask @ops", handles: ops("C_B")}, both},
		"it is a handle alias too, in the handle's room": {namedLine{text: "ask @ops", handles: ops(namedRoom)}, planner},

		"the session was replaced": {namedLine{text: "ask @planning",
			handles: []namedHandle{{room: "C_PLANS", handle: "planning", session: "ci-planner-gone", name: "planner"}}}, planner},
		"a worker that has ended":        {namedLine{text: "ask @lead", handles: []namedHandle{lead("C_A", "ci-pool-old", "worker-ci-pool-old")}}, nil},
		"given to a session by its name": {namedLine{text: "ask @lead", handles: []namedHandle{lead("C_A", "planner", "planner")}}, planner},
		"a room of another chat program, workspace or city, or a handle taken away": {namedLine{text: "ask @lead", handles: []namedHandle{
			{room: "C_A", handle: "lead", session: "ci-front", name: "front-desk", program: "gchat"},
			{room: "C_A", handle: "lead", session: "ci-front", name: "front-desk", workspace: "T2"},
			{room: "C_A", handle: "lead", session: "ci-front", name: "front-desk", city: "other-city"},
			{room: "C_A", handle: "lead", session: "ci-front", name: "front-desk", status: "closed"}}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, room := tellNamed(t, c.line)
			if !slices.Equal(got, c.want) || room != 1 {
				t.Errorf("%q went to %v and %d times to the room, want %v and once", c.line.text, got, room, c.want)
			}
		})
	}
}

// gc's group of a room routes a line by the handle that opens it. The seat reads the
// room's own copy there, and gc still hears whom the line is for. Where the seat sits
// under another handle, gc hears of none: it would drop the line.
func TestNamedSeat_TheRoomsOwnHandleStaysTheTarget(t *testing.T) {
	in := func(room, handle, session, name string) namedHandle {
		return namedHandle{room: room, handle: handle, session: session, name: name}
	}
	for name, c := range map[string]struct {
		text   string
		sits   string // the seat's handle in the line's room
		target string
	}{
		"by the room's own handle":             {"@planning: look at this", "planning", "planning"},
		"by it, and by the display name":       {"@planning: Quill, look at this", "planning", "planning"},
		"by it, where it is a display name":    {"@Quill: look at this", "quill", "Quill"},
		"by the handle that another room gave": {"@planning: look at this", "lead", ""},
	} {
		line := namedLine{text: c.text, handles: []namedHandle{in(namedRoom, "desk", "ci-front", "front-desk"), in(namedRoom, c.sits, "ci-planner", "planner"),
			in("C_PLANS", "planning", "ci-planner", "planner")}}
		cfg, gc := namedTestConfig(t, &line)
		processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, "Ev-named"), func() {})
		awaitWaitGroup(&dispatchInflightWG, 10*time.Second)
		room, _ := gc.snapshot()
		if len(room) != 1 || room[0].ExplicitTarget != c.target || !strings.Contains(room[0].Text, "look at this") || len(namedSessions(gc)) != 0 {
			t.Errorf("%s: the room got %+v and direct copies went to %v; want one with the target %q, and none", name, room, namedSessions(gc), c.target)
		}
	}
}

// A session has the same handle in most of its rooms. gc is asked about it once.
func TestNamedSeat_OneHandleOfManyRoomsIsOneQuestion(t *testing.T) {
	cfg := config{handlePrefix: "@", roomHandles: &roomHandles{}}
	for _, room := range []string{"C_A", "C_B", "C_C"} {
		cfg.roomHandles.list = append(cfg.roomHandles.list, roomHandle{Room: room, Handle: "planning", SessionID: "ci-planner", SessionName: "planner"})
	}
	if refs := seatsNamed(cfg, nil, nil, slackMessageEvent{User: "U1", Channel: "C_OTHER", Text: "ask @planning"}, true); len(refs) != 1 {
		t.Fatalf("%d refs, want one: %+v", len(refs), refs)
	}
}

// gc's list can change between Slack's two copies: it was not there yet, or gc put the
// session's id in place of the name that bind-room got. The seat is woken once.
func TestNamedSeat_TheListChangesBetweenTwoCopies(t *testing.T) {
	list := func(session string) *roomHandles {
		return &roomHandles{list: []roomHandle{{Room: "C_PLANS", Handle: "planning", SessionID: session, SessionName: "planner"}}}
	}
	for text, lists := range map[string][]*roomHandles{
		"@planning: Quill, look at this": {nil, list("ci-planner")},
		"ask @planning":                  {list("planner"), list("ci-planner")},
	} {
		line := namedLine{text: text}
		cfg, gc := namedTestConfig(t, &line)
		for i, l := range lists {
			cfg.roomHandles = l
			processSlackEvent(cfg, cfg.handleAliases, nil, nil, nil, nil, line.envelope(t, fmt.Sprintf("Ev-%d", i)), func() {})
			awaitWaitGroup(&dispatchInflightWG, 10*time.Second)
		}
		if got := namedSessions(gc); !slices.Equal(got, []string{"ci-planner"}) {
			t.Errorf("%q: direct copies = %v, want one", text, got)
		}
	}
}

// The list follows gc: a handle that was taken away is gone at the next look. While gc
// gives no answer, or one it calls incomplete, no handle is lost, by a restart neither.
func TestRoomHandles_FollowGC(t *testing.T) {
	all := []namedHandle{{room: "C_A", handle: "lead", session: "ci-back"}, {room: "C_A", handle: "planning", session: "ci-planner"}, {room: "C_B", handle: "lead", session: "ci-planner"}}
	var answer string
	var handles []namedHandle
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, groups := gcBeadPage(handles, r), r.URL.Query().Get("label") == "gc:extmsg-group"
		switch {
		case answer == "nothing", answer == "no participants" && !groups:
			w.WriteHeader(http.StatusServiceUnavailable)
			page = `{"status":503,"title":"Service Unavailable"}`
		case answer == "a part of the groups" && groups, answer == "a part of the participants" && !groups:
			page = strings.Replace(page, `{`, `{"partial":true,`, 1)
		case answer == "pages without end":
			page = strings.Replace(page, `"next_cursor":""`, `"next_cursor":"0"`, 1)
		}
		_, _ = fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)
	cfg := config{gcAPIBase: srv.URL, cityName: "test-city", provider: "slack", accountID: "T1"}
	everything := []string{"C_A lead ci-back", "C_A planning ci-planner", "C_B lead ci-planner"}
	path := filepath.Join(t.TempDir(), "slack", "room_handles.json")
	h := newRoomHandles(path)
	for i, step := range []struct {
		answer string
		gc     []namedHandle
		failed bool
		want   []string
	}{
		{"nothing", all, true, nil},
		{"all", all, false, everything},
		{"nothing", nil, true, everything},
		{"no participants", all[:1], true, everything},
		{"a part of the groups", nil, false, everything},
		{"a part of the participants", []namedHandle{{room: "C_A", handle: "lead", session: "ci-mayor"}}, false, []string{"C_A lead ci-mayor", "C_A planning ci-planner", "C_B lead ci-planner"}},
		{"pages without end", all[:1], false, everything},
		{"all", all[1:2], false, everything[1:2]},
		{"all", nil, false, nil},
	} {
		answer, handles = step.answer, step.gc
		if err := h.refresh(cfg); (err != nil) != step.failed {
			t.Fatalf("step %d, gc gives %s: error %v", i, step.answer, err)
		}
		var got []string
		for _, r := range h.all() {
			got = append(got, r.Room+" "+r.Handle+" "+r.SessionID)
		}
		if !slices.Equal(got, step.want) {
			t.Fatalf("step %d, gc gives %s: %q, want %q", i, step.answer, got, step.want)
		}
		if again := newRoomHandles(path); !slices.Equal(again.all(), h.all()) {
			t.Fatalf("step %d, after a restart: %+v, want %+v", i, again.all(), h.all())
		}
	}
	if err := os.WriteFile(path, []byte(`[{"room":"C_A","handle":"lead"},`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := newRoomHandles(path).all(); len(got) != 0 {
		t.Fatalf("a file cut in the middle gave %+v", got)
	}
}

// The adapter looks at once and then every minute. Until gc gave its first answer it
// looks sooner.
func TestRoomHandles_KeepLooking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, looks := time.Now(), []time.Duration(nil)
		ctx, stop := context.WithCancel(context.Background())
		followRoomHandles(ctx, func() error {
			looks = append(looks, time.Since(start))
			switch len(looks) {
			case 1, 3:
				return errors.New("the city is not up")
			case 4:
				stop()
			}
			return nil
		})
		want := []time.Duration{0, roomHandlesRetry, roomHandlesRetry + roomHandlesEvery, roomHandlesRetry + 2*roomHandlesEvery}
		if !slices.Equal(looks, want) {
			t.Fatalf("looks at %v, want %v", looks, want)
		}
	})
}

func TestNamedSeat_HandleOfAnotherRoomInADirectoryRoom(t *testing.T) {
	for text, want := range map[string][2][]string{
		"ask @night":    {{"ollie ambient", "riley targeted"}, nil},
		"ask @planning": {{"ollie ambient"}, {"planner"}},
	} {
		h, gc, _ := namedRoomHarness(t, nil)
		h.gw.cfg.roomHandles = &roomHandles{list: []roomHandle{
			{Room: "C_PLANS", Handle: "night", SessionID: "ci-riley", SessionName: "riley-main"},
			{Room: "C_PLANS", Handle: "planning", SessionID: "ci-planner", SessionName: "planner-desk"},
		}}
		ev := humanMessage("1700000000.009500", text)
		admitCompanyRoomMessage(t, h, ev)
		h.wait()
		if wakes, copies := roomOutcome(t, h, gc, ev.TS); !slices.Equal(wakes, want[0]) || !slices.Equal(copies, want[1]) {
			t.Errorf("%q: the room woke %v and copies went to %v; want %v and %v", text, wakes, copies, want[0], want[1])
		}
	}
}

// The adapter as it runs: main follows gc's list, and a new start has it before gc
// answers again.
func TestRoomHandles_TheAdapterAsItRuns(t *testing.T) {
	t.Parallel()
	handles := []namedHandle{{room: "C0PLANS", handle: "planning", session: "session-example", name: "mayor-example"}}
	told := make(chan string, 64)
	var silent atomic.Bool
	gc := newMockAckedGC(t)
	gc.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/beads") && silent.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasSuffix(r.URL.Path, "/beads"):
			_, _ = fmt.Fprint(w, strings.ReplaceAll(gcBeadPage(handles, r), `"T1"`, `"T01234567"`))
		case strings.HasSuffix(r.URL.Path, "/extmsg/bindings"):
			_, _ = fmt.Fprint(w, `{"items":[]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			body, _ := io.ReadAll(r.Body)
			select {
			case told <- r.URL.Path + " " + string(body):
			default:
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			gc.serve(w, r)
		}
	}))
	t.Cleanup(gc.server.Close)
	cityDir, slack := t.TempDir(), newMockAckedSlack(t)
	for i, text := range []string{"please ask @planning", "please ask @planning again"} {
		silent.Store(i > 0)
		adapter := startRealAdapter(t, cityDir, gc, slack, map[string]string{"SLACK_ACKED_DELIVERY": "off"})
		waitAckedUntil(t, 10*time.Second, "the list on disk", func() bool {
			_, err := os.Stat(filepath.Join(cityDir, ".gc", "slack", "room_handles.json"))
			return err == nil
		})
		adapter.sendSignedEvent(t, fmt.Sprintf("Ev-%d", i), slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0OTHER", User: "U0PERSON",
			TS: fmt.Sprintf("%d.00090%d", time.Now().Unix(), i), Text: text})
		waitAckedUntil(t, 10*time.Second, "the seat's copy of "+text, func() bool {
			for {
				select {
				case post := <-told:
					if strings.Contains(post, "/session/mayor/messages") && strings.Contains(post, text+"\\n") {
						return true
					}
				default:
					return false
				}
			}
		})
		adapter.killSIGKILL(t)
	}
}
