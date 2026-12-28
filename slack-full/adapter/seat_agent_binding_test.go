package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A room can be bound in gc to an AGENT, with no session on the binding. gc
// then answers a by-session bindings query with nothing, so the own-thread
// copy must also ask by room before it decides the seat is not a participant.

const (
	agentBoundRoom   = "C_AGENTBOUND"
	agentBoundThread = "100.000800"
)

type agentBoundCase struct {
	rows        []CompanyBinding // room rows, beside the front desk's DM row
	postsOnly   []PostsOnlyRow
	mentionOnly []mentionOnlyBinding // sessions registered mention-only in the room
	posters     []string             // sessions on the thread's own_threads row
	agent       string               // agent the room is bound to in gc
	status      string               // binding status, "" means active
	roomCode    int                  // status code of the by-room query, 0 means 200
	remembered  []gcSessionIdentityRecord
}

// runAgentBoundReply sends one untagged human reply through the legacy lane
// and returns the room copies posted to gc and the sessions injected directly.
func runAgentBoundReply(t *testing.T, c agentBoundCase) (roomCopies int, direct []string, cfg config) {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	records := map[string]string{
		"ci-closed":    `{"id":"ci-closed","alias":"","session_name":""}`, // gc clears the names for the successor
		"ci-front":     `{"id":"ci-front","alias":"boxes-intake","session_name":"boxes-intake"}`,
		"ci-back":      `{"id":"ci-back","alias":"back","session_name":"back-desk"}`,
		"back-desk":    `{"id":"ci-back","alias":"back","session_name":"back-desk"}`,
		"boxes-intake": `{"id":"ci-front","alias":"boxes-intake","session_name":"boxes-intake"}`,
	}
	status := c.status
	if status == "" {
		status = "active"
	}
	gc := &mentionOnlyGCStub{}
	base := gc.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/session/") {
			if body, ok := records[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]; ok {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, body)
				return
			}
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/extmsg/bindings") {
			q := r.URL.Query()
			w.Header().Set("Content-Type", "application/json")
			if q.Get("conversation_id") == "" {
				_, _ = fmt.Fprint(w, `{"items":[],"total":0}`)
				return
			}
			if c.roomCode != 0 {
				w.WriteHeader(c.roomCode)
				return
			}
			for _, key := range []string{"scope_id", "provider", "account_id"} {
				if q.Get(key) == "" {
					t.Errorf("by-room bindings query has no %s: %s", key, r.URL.RawQuery)
				}
			}
			_, _ = fmt.Fprintf(w, `{"items":[{"Status":%q,"SessionID":"","AgentName":%q,"Conversation":{"provider":"slack","conversation_id":%q}}],"total":1}`,
				status, c.agent, agentBoundRoom)
			return
		}
		base(w, r)
	}))
	t.Cleanup(srv.Close)

	cfg = mentionOnlyTestConfig(t, srv.URL)
	reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mo.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range c.mentionOnly {
		if err := reg.Set(agentBoundRoom, b); err != nil {
			t.Fatal(err)
		}
	}
	cfg.mentionOnly = reg
	cfg.bindingCheck = newBindingCheckCache()
	df := standardSeatDirectory()
	bf := companyBindingsFile{SchemaVersion: 1, Bindings: c.rows, PostsOnly: c.postsOnly}
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	fix := newSeatPublishFixture(t, srv.URL, &df, &bf, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
	cfg.companyGateway = fix.cfg.companyGateway
	cfg.companySecretsDir = fix.secrets
	cfg.sessionIdentities = newSessionIdentities()
	for _, rec := range c.remembered {
		cfg.sessionIdentities.keep(rec)
	}
	for _, p := range c.posters {
		cfg.ownThreads.record(agentBoundRoom, agentBoundThread, p)
	}
	env := plainRoomEnvelope(t, "Ev-agent-bound", agentBoundRoom, "100.000801", agentBoundThread, "an untagged reply")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	in, injected := gc.snapshot()
	for _, j := range injected {
		direct = append(direct, j.sessionID)
	}
	return len(in), direct, cfg
}

func TestSeatOwnThread_RoomBoundToTheSeatsAgentGetsOneCopy(t *testing.T) {
	copies, direct, _ := runAgentBoundReply(t, agentBoundCase{posters: []string{"ci-front"}, agent: "boxes-intake"})
	if copies != 1 || len(direct) != 0 {
		t.Fatalf("room copies = %d, direct copies = %v; want the room copy alone", copies, direct)
	}
}

func TestSeatOwnThread_OtherAgentBindingKeepsTheDirectCopy(t *testing.T) {
	for name, c := range map[string]agentBoundCase{
		"bound to another agent": {posters: []string{"ci-front"}, agent: "someone-else"},
		"binding not active":     {posters: []string{"ci-front"}, agent: "boxes-intake", status: "ended"},
		"gc cannot list by room": {posters: []string{"ci-front"}, agent: "boxes-intake", roomCode: http.StatusBadRequest},
		"by-room query fails":    {posters: []string{"ci-front"}, agent: "boxes-intake", roomCode: http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			_, direct, _ := runAgentBoundReply(t, c)
			if len(direct) != 1 || direct[0] != "ci-front" {
				t.Fatalf("direct copies = %v, want one to ci-front: a doubt must never lose the reply", direct)
			}
		})
	}
}

var backDeskPostsOnly = []PostsOnlyRow{{Agent: "boxes-intake", Session: "back-desk"}}

func TestPostsOnlyRow_NamesTheSeatAndNeverWakesIt(t *testing.T) {
	_, direct, cfg := runAgentBoundReply(t, agentBoundCase{postsOnly: backDeskPostsOnly, posters: []string{"ci-back"}, agent: "someone-else"})
	if len(direct) != 0 {
		t.Fatalf("direct copies = %v, want none for a posts-only session", direct)
	}
	seat, ok := resolvePublishSeat(cfg, "ci-back")
	if !ok || seat.Agent.Name != "boxes-intake" || seat.BotToken != seatTestBoxesToken {
		t.Fatalf("seat = %+v ok=%v, want the posts-only session to post as boxes-intake", seat.Agent, ok)
	}
}

// Two desks share one agent and its app: the front desk gets the room through
// gc's agent binding, the back desk only posts as the agent. Whoever posted in
// the thread, an untagged reply is one copy, the front desk's own.
func TestSharedSeat_UntaggedReplyIsOneCopy(t *testing.T) {
	for name, c := range map[string]agentBoundCase{
		"front desk posted, no posts-only row": {posters: []string{"ci-front"}, agent: "boxes-intake"},
		"back desk posted":                     {postsOnly: backDeskPostsOnly, posters: []string{"ci-back"}, agent: "boxes-intake"},
		"both desks posted":                    {postsOnly: backDeskPostsOnly, posters: []string{"ci-front", "ci-back"}, agent: "boxes-intake"},
	} {
		t.Run(name, func(t *testing.T) {
			copies, direct, _ := runAgentBoundReply(t, c)
			if copies != 1 || len(direct) != 0 {
				t.Fatalf("room copies = %d, direct copies = %v; want one copy in all, through gc", copies, direct)
			}
		})
	}
}

// A posts-only row adds no wake and takes none away: what else binds the
// session still wakes it.
func TestPostsOnlyRow_LeavesOtherWakesAlone(t *testing.T) {
	room := standardSeatDirectory().Rooms[0].Name
	for name, c := range map[string]agentBoundCase{
		"direct-message row": {postsOnly: []PostsOnlyRow{{Agent: "cards", Session: "boxes-intake"}}, posters: []string{"ci-front"}},
		"room row":           {rows: []CompanyBinding{{Room: room, Agent: "boxes-intake", Session: "back-desk"}}, postsOnly: backDeskPostsOnly, posters: []string{"ci-back"}},
		"mention-only":       {mentionOnly: []mentionOnlyBinding{{SessionID: "ci-back", SessionName: "back-desk", Handle: "back"}}, postsOnly: backDeskPostsOnly, posters: []string{"ci-back"}},
	} {
		t.Run(name, func(t *testing.T) {
			c.agent = "someone-else"
			_, direct, cfg := runAgentBoundReply(t, c)
			if len(direct) != 1 || direct[0] != c.posters[0] {
				t.Fatalf("direct copies = %v, want one to %s", direct, c.posters[0])
			}
			if seat, ok := resolvePublishSeat(cfg, c.posters[0]); !ok || seat.Agent.Name != "boxes-intake" {
				t.Fatalf("seat = %+v ok=%v, want boxes-intake", seat.Agent, ok)
			}
		})
	}
}

func TestParseCompanyBindings_FaultyPostsOnlyRowsNeverCostARoomItsWake(t *testing.T) {
	df := standardSeatDirectory()
	dir, err := ParseCompanyDirectory(marshalDirectory(t, df))
	if err != nil {
		t.Fatal(err)
	}
	room := df.Rooms[0].Name
	b, warnings, err := ParseCompanyBindings(marshalBindings(t, companyBindingsFile{
		SchemaVersion: 1,
		Bindings:      []CompanyBinding{{Room: room, Agent: "boxes-intake", Session: "front"}},
		PostsOnly: []PostsOnlyRow{
			{Agent: "boxes-intake", Session: "back.desk"},
			{Agent: "cards", Session: "back__desk"}, // the same session, another agent
			{Agent: "nobody", Session: "other"},
			{Agent: "boxes-intake"},
		},
	}), dir)
	if err != nil || len(warnings) != 3 {
		t.Fatalf("err = %v, warnings = %q; want no error and one warning per faulty row", err, warnings)
	}
	if s, ok := b.SessionFor(room, "boxes-intake"); !ok || s != "front" {
		t.Fatalf("room wake = %q %v, want front", s, ok)
	}
	if len(b.postsOnly) != 1 || b.postsOnly["back__desk"] != "boxes-intake" {
		t.Fatalf("posts-only = %v, want back__desk as boxes-intake alone", b.postsOnly)
	}
}

func TestParseCompanyBindings_PostsOnlyOfTheWrongTypeIsDroppedAlone(t *testing.T) {
	dir, err := ParseCompanyDirectory(marshalDirectory(t, standardSeatDirectory()))
	if err != nil {
		t.Fatal(err)
	}
	for posts, warned := range map[string]int{`null`: 0, `{}`: 1, `"back"`: 1, `[1]`: 1, `[{"agent":"boxes-intake","session":7}]`: 1} {
		raw := `{"schema_version":1,"bindings":[{"room":"example-room","agent":"boxes-intake","session":"front"}],"posts_only":` + posts + `}`
		b, warnings, err := ParseCompanyBindings([]byte(raw), dir)
		if err != nil || len(warnings) != warned || len(b.postsOnly) != 0 {
			t.Errorf("posts_only %s: err = %v, warnings = %q; want no error and %d warning(s)", posts, err, warnings, warned)
			continue
		}
		if s, ok := b.SessionFor("example-room", "boxes-intake"); !ok || s != "front" {
			t.Errorf("posts_only %s: room wake = %q %v, want front", posts, s, ok)
		}
	}
}

// A post remembers who a session is; a wake asks gc every time. The seat's
// closed session is still remembered under the name its successor now has, and
// the reply must reach the successor.
func TestSeatOwnThread_AsksGCAndNotTheMemory(t *testing.T) {
	_, direct, _ := runAgentBoundReply(t, agentBoundCase{
		posters:    []string{"ci-closed", "ci-front"},
		agent:      "someone-else",
		remembered: []gcSessionIdentityRecord{{ID: "ci-closed", Alias: "boxes-intake", Name: "boxes-intake"}},
	})
	if len(direct) != 1 || direct[0] != "ci-front" {
		t.Fatalf("direct copies = %v, want one to ci-front, the live session", direct)
	}
}
