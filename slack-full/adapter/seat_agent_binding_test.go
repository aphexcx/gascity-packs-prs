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
	rows     []CompanyBinding // extra company rows beside the two seats' own
	posters  []string         // sessions on the thread's own_threads row
	agent    string           // agent the room is bound to in gc
	status   string           // binding status, "" means active
	roomCode int              // status code of the by-room query, 0 means 200
}

// runAgentBoundReply sends one untagged human reply through the legacy lane
// and returns the room copies posted to gc and the sessions injected directly.
func runAgentBoundReply(t *testing.T, c agentBoundCase) (roomCopies int, direct []string, cfg config) {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	records := map[string]string{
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
	cfg.mentionOnly = reg
	cfg.bindingCheck = newBindingCheckCache()
	df := standardSeatDirectory()
	bf := companyBindingsFile{SchemaVersion: 1, Bindings: c.rows}
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	fix := newSeatPublishFixture(t, srv.URL, &df, &bf, &dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
	cfg.companyGateway = fix.cfg.companyGateway
	cfg.companySecretsDir = fix.secrets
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
		"binding not active":     {posters: []string{"ci-front"}, agent: "boxes-intake", status: "removed"},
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

func TestPostsOnlyRow_NamesTheSeatAndNeverWakesIt(t *testing.T) {
	df := standardSeatDirectory()
	room := df.Rooms[0].Name
	row := CompanyBinding{Room: room, Agent: "boxes-intake", Session: "back-desk", PostsOnly: true}
	_, direct, cfg := runAgentBoundReply(t, agentBoundCase{rows: []CompanyBinding{row}, posters: []string{"ci-back"}, agent: "boxes-intake"})
	if len(direct) != 0 {
		t.Fatalf("direct copies = %v, want none for a posts-only session", direct)
	}
	seat, ok := resolvePublishSeat(cfg, "ci-back")
	if !ok || seat.Agent.Name != "boxes-intake" || seat.BotToken != seatTestBoxesToken {
		t.Fatalf("seat = %+v ok=%v, want the posts-only session to post as boxes-intake", seat.Agent, ok)
	}
	if s, bound := cfg.companyGateway.bindStore.Snapshot().SessionFor(room, "boxes-intake"); bound {
		t.Fatalf("a posts-only row is the room's wake target (%s), want none", s)
	}
}

// Two desks share one agent and its app: the front desk gets the room through
// gc's agent binding, the back desk only posts as the agent. Whoever posted in
// the thread, an untagged reply is one copy, the front desk's own.
func TestSharedSeat_UntaggedReplyIsOneCopy(t *testing.T) {
	postsOnly := []CompanyBinding{{Room: standardSeatDirectory().Rooms[0].Name, Agent: "boxes-intake", Session: "back-desk", PostsOnly: true}}
	for name, c := range map[string]agentBoundCase{
		"front desk posted, no posts-only row": {posters: []string{"ci-front"}, agent: "boxes-intake"},
		"back desk posted":                     {rows: postsOnly, posters: []string{"ci-back"}, agent: "boxes-intake"},
		"both desks posted":                    {rows: postsOnly, posters: []string{"ci-front", "ci-back"}, agent: "boxes-intake"},
	} {
		t.Run(name, func(t *testing.T) {
			copies, direct, _ := runAgentBoundReply(t, c)
			if copies+len(direct) != 1 || copies != 1 {
				t.Fatalf("room copies = %d, direct copies = %v; want one copy in all, through gc", copies, direct)
			}
		})
	}
}

// A session that also holds an ordinary row keeps its thread wakes: posts-only
// describes a session with no other row.
func TestPostsOnlyRow_BesideAnOrdinaryRowKeepsTheWake(t *testing.T) {
	row := CompanyBinding{Room: standardSeatDirectory().Rooms[0].Name, Agent: "boxes-intake", Session: "boxes-intake", PostsOnly: true}
	_, direct, _ := runAgentBoundReply(t, agentBoundCase{rows: []CompanyBinding{row}, posters: []string{"ci-front"}, agent: "someone-else"})
	if len(direct) != 1 || direct[0] != "ci-front" {
		t.Fatalf("direct copies = %v, want one to ci-front", direct)
	}
}
