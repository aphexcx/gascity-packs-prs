package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const openGroupBody = `{"session_id":"s1","asked_in":"C1","asked_message":"100.000001","people":["U2","U3"]}`
const expectedIntro = "<@U1> asked me to join you here. I can't see the messages from your earlier group, so send me here anything from it you want me to know."
const expectedHeldIntro = "I couldn't confirm my introduction in that group. Ask me again in a minute."

// Both HTTP boundaries are real. Only the fake gc binding and Slack's own
// messages survive an adapter restart.
type groupFixture struct {
	cfg                                       config
	serve                                     http.HandlerFunc
	ask, asker, person                        map[string]any
	missingScope                              string
	infoFailure, bindFailure, bound, existing bool
	otherOwner, unknownSession                bool
	intro, introTS, opened                    string
	postReply                                 string
	permalinkLookups                          int
	writes                                    []string
}

func newGroupFixture(t *testing.T) *groupFixture {
	t.Helper()
	f := &groupFixture{
		ask:     map[string]any{"ts": "100.000001", "user": "U1"},
		asker:   map[string]any{"team_id": "T1", "id": "U1"},
		person:  map[string]any{"team_id": "T1", "id": "U2", "is_restricted": true},
		introTS: "200.000001",
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		out := map[string]any{"ok": true}
		call := strings.TrimPrefix(r.URL.Path, "/")
		switch call {
		case "users.info":
			call += "/" + q.Get("user")
		case "conversations.history":
			call += "/" + q.Get("channel")
		case "chat.getPermalink":
			f.permalinkLookups++
		}
		if call == f.missingScope {
			if call == "users.info/U2" {
				w.WriteHeader(http.StatusForbidden)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "missing_scope"})
			return
		}
		switch r.URL.Path {
		case "/auth.test":
			out["team_id"], out["user_id"] = "T1", "UBOT"
		case "/users.info":
			switch id := q.Get("user"); id {
			case "U1":
				out["user"] = f.asker
			case "USLACKBOT":
				out["user"] = map[string]any{"id": "USLACKBOT", "team_id": "T1", "is_bot": false}
			case "U2":
				if f.infoFailure {
					out["ok"] = false
				}
				out["user"] = f.person
			default:
				out["user"] = map[string]string{"id": id, "team_id": "T1"}
			}
		case "/conversations.replies":
			if q.Get("ts") != "99.000001" || q.Get("channel") != "C1" || q.Get("inclusive") != "true" ||
				q.Get("oldest") != "100.000001" || q.Get("latest") != "100.000001" {
				t.Errorf("wrong reply lookup: %v", q)
			}
			out["messages"] = []any{map[string]string{"user": "UPARENT", "ts": "99.000001"}, f.ask}
		case "/conversations.history":
			switch q.Get("channel") {
			case "C1":
				if q.Get("inclusive") != "true" || q.Get("latest") != "100.000001" || q.Get("limit") != "1" {
					t.Errorf("wrong asking message lookup: %v", q)
				}
				out["messages"] = []any{f.ask}
			case "G1":
				out["messages"] = []any{}
				if f.intro != "" && q.Get("latest") == "" {
					out["has_more"] = true
					out["messages"] = []any{
						map[string]string{"user": "U2", "ts": "400.000001"},
						map[string]string{"user": "U1", "ts": "300.000001"},
					}
				} else if f.intro != "" && q.Get("latest") == "300.000001" {
					out["messages"] = []any{map[string]string{"user": "UBOT", "text": f.intro, "ts": f.introTS}}
				} else if f.intro != "" {
					t.Errorf("expected latest to be the oldest message on page one, got %v", q)
				}
			default:
				t.Errorf("unexpected history: %v", q)
			}
		case "/conversations.open":
			var body struct{ Users string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			f.opened = body.Users
			f.writes = append(f.writes, "open")
			out["channel"] = map[string]any{"id": "G1", "is_mpim": true}
			out["already_open"] = f.existing
			f.existing = true
		case "/v0/city/box/session/s1":
			if f.unknownSession {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			out["id"], out["template"] = "s1", "mayor"
		case "/v0/city/box/extmsg/bindings":
			if q.Get("conversation_id") != "G1" || q.Get("scope_id") != "box" || q.Get("account_id") != "T1" ||
				q.Get("provider") != "slack" || q.Get("kind") != "room" {
				t.Errorf("wrong binding lookup: %v", q)
			}
			out["items"] = []any{}
			if f.otherOwner {
				out["items"] = []any{map[string]string{"Status": "active", "AgentName": "other"}}
			} else if f.bound {
				out["items"] = []any{map[string]string{"Status": "active", "AgentName": "mayor"}}
			}
		case "/v0/city/box/extmsg/bind":
			var b struct {
				Agent        string `json:"agent_name"`
				Conversation conversationRef
				Replace      bool
			}
			want := conversationRef{Provider: "slack", ScopeID: "box", AccountID: "T1", Kind: "room", ConversationID: "G1"}
			if json.NewDecoder(r.Body).Decode(&b) != nil || b.Agent != "mayor" || b.Conversation != want || b.Replace || r.Header.Get("X-GC-Request") == "" {
				t.Errorf("bad bind: %+v", b)
			}
			f.writes = append(f.writes, "bind")
			if f.bindFailure {
				w.WriteHeader(http.StatusConflict)
				return
			}
			f.bound = true
			out["ID"], out["AgentName"] = "binding", "mayor"
		case "/chat.postMessage":
			f.writes = append(f.writes, "post")
			var b struct{ Channel, Text string }
			if !f.bound || json.NewDecoder(r.Body).Decode(&b) != nil || b.Channel != "G1" {
				t.Errorf("bad or premature post: %+v", b)
			}
			f.intro = b.Text
			if f.postReply != "" {
				_, _ = w.Write([]byte(f.postReply))
				return
			}
			out["ts"] = "200.000001"
		case "/chat.getPermalink":
			if q.Get("channel") != "G1" || q.Get("message_ts") != "200.000001" {
				t.Errorf("wrong permalink: %v", q)
			}
			out["permalink"] = "https://slack/link"
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	old := slackAPIBase
	slackAPIBase = s.URL
	t.Cleanup(func() { s.Close(); slackAPIBase = old })
	f.cfg = config{cityName: "box", provider: "slack", accountID: "T1", slackBotToken: "fake", gcAPIBase: s.URL}
	f.serve = handleOpenGroup(f.cfg)
	return f
}

func (f *groupFixture) call(t *testing.T, body string) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	f.serve(w, httptest.NewRequest("POST", "/open-group", strings.NewReader(body)))
	var res map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("response %d: %v", w.Code, err)
	}
	return res
}

func TestOpenGroupRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*groupFixture)
	}{
		{"foreign_asker", func(f *groupFixture) { f.asker["team_id"] = "T2" }},
		{"guest", func(f *groupFixture) { f.asker["is_restricted"] = true }},
		{"single_channel_guest", func(f *groupFixture) { f.asker["is_ultra_restricted"] = true }},
		{"bot", func(f *groupFixture) { f.asker["is_bot"] = true }},
		{"slackbot", func(f *groupFixture) { f.ask["user"] = "USLACKBOT" }},
		{"bot_message", func(f *groupFixture) { f.ask["bot_id"] = "B1" }},
		{"deleted", func(f *groupFixture) { f.asker["deleted"] = true }},
		{"stranger", func(f *groupFixture) { f.asker["is_stranger"] = true }},
		{"missing_message", func(f *groupFixture) { f.ask["ts"] = "99.000001" }},
		{"foreign_person", func(f *groupFixture) { f.person["team_id"] = "T2" }},
		{"user_lookup_failed", func(f *groupFixture) { f.infoFailure = true }},
		{"mismatched_identity", func(f *groupFixture) { f.person["id"] = "UOTHER" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGroupFixture(t)
			tc.change(f)
			res := f.call(t, openGroupBody)
			msg, _ := res["message"].(string)
			if res["ok"] != false || msg == "" || strings.Count(msg, ".") != 1 || len(f.writes) != 0 {
				t.Fatalf("%v writes=%v", res, f.writes)
			}
		})
	}
}

func TestOpenGroupMissingScope(t *testing.T) {
	const want = "Your Slack administrator needs to grant my app one more permission by saving the updated app manifest and choosing Install App, then Reinstall, then Allow."
	for _, call := range []string{
		"conversations.history/C1", "conversations.replies", "auth.test",
		"users.info/U1", "users.info/U2", "conversations.open",
		"conversations.history/G1", "chat.postMessage",
	} {
		t.Run(call, func(t *testing.T) {
			f := newGroupFixture(t)
			f.missingScope = call
			body := openGroupBody
			var writes []string
			switch call {
			case "conversations.replies":
				body = strings.Replace(body, `"people"`, `"thread_root":"99.000001","people"`, 1)
			case "conversations.history/G1", "chat.postMessage":
				writes = []string{"open", "bind"}
			}
			res := f.call(t, body)
			if res["message"] != want || res["ok"] != false || !reflect.DeepEqual(f.writes, writes) {
				t.Fatalf("%v writes=%v", res, f.writes)
			}
			if call == "chat.postMessage" {
				// Slack explicitly rejected the post. An immediate retry is safe.
				f.missingScope = ""
				if retry := f.call(t, body); retry["ok"] != true || f.intro != expectedIntro {
					t.Fatalf("retry after rejection: %v writes=%v", retry, f.writes)
				}
			}
		})
	}
	for _, source := range []string{"posted", "found"} {
		t.Run("chat.getPermalink/"+source, func(t *testing.T) {
			f := newGroupFixture(t)
			f.missingScope = "chat.getPermalink"
			writes := []string{"open", "bind"}
			if source == "found" {
				f.intro = expectedIntro
			} else {
				writes = append(writes, "post")
			}
			res := f.call(t, openGroupBody)
			const message = "I introduced myself in the group but couldn't get the link from Slack. " + want
			if res["ok"] != false || res["message"] != message || !f.bound || f.intro != expectedIntro || !reflect.DeepEqual(f.writes, writes) {
				t.Errorf("permalink refused: %v writes=%v", res, f.writes)
			}
			// Once the link is readable, even stale history must not cause a repost.
			f.missingScope, f.intro = "", ""
			retry := f.call(t, openGroupBody)
			if retry["ok"] != true || retry["permalink"] != "https://slack/link" || !reflect.DeepEqual(f.writes, append(writes, "open")) {
				t.Fatalf("permalink retry: %v writes=%v", retry, f.writes)
			}
		})
	}
}

func TestOpenGroupLimit(t *testing.T) {
	f := newGroupFixture(t)
	atLimit := strings.Replace(openGroupBody, `"U3"`, `"U3","U4","U5","U6","U7","U8"`, 1)
	if res := f.call(t, strings.Replace(atLimit, `"U8"`, `"U8","U9"`, 1)); res["ok"] != false || len(f.writes) != 0 {
		t.Fatalf("past limit: %v writes=%v", res, f.writes)
	}
	if res := f.call(t, atLimit); res["ok"] != true {
		t.Fatalf("at limit: %v", res)
	}
}

func TestOpenGroupAuthorBindAndRetry(t *testing.T) {
	f := newGroupFixture(t)
	for i := 0; i < 2; i++ {
		if i == 1 {
			// A just-posted message may not be visible in Slack history yet.
			f.intro = ""
		}
		res := f.call(t, openGroupBody)
		if res["ok"] != true || res["conversation_id"] != "G1" || res["permalink"] != "https://slack/link" || res["existing"] != (i > 0) {
			t.Fatalf("attempt %d: %v", i, res)
		}
		if i == 0 && f.intro != expectedIntro {
			t.Fatalf("intro=%q", f.intro)
		}
	}
	if f.opened != "U1,U2,U3" || !reflect.DeepEqual(f.writes, []string{"open", "bind", "post", "open"}) {
		t.Fatalf("users=%s intro=%q writes=%v", f.opened, f.intro, f.writes)
	}
}

func TestOpenGroupPostErrors(t *testing.T) {
	for _, tc := range []struct {
		code string
		hold bool
	}{
		{"fatal_error", true},
		{"internal_error", true},
		{"not_in_channel", false},
		{"request_timeout", false},
		{"service_unavailable", false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newGroupFixture(t)
			f.postReply = `{"ok":false,"error":"` + tc.code + `"}`
			wantMessage := "I couldn't confirm my introduction in that group."
			if tc.hold {
				wantMessage = expectedHeldIntro
			}
			if res := f.call(t, openGroupBody); res["ok"] != false || res["message"] != wantMessage || f.intro != expectedIntro {
				t.Fatalf("first attempt: %v writes=%v", res, f.writes)
			}
			// The fixture records every attempt. History is still empty after
			// either a refusal or an accepted post that hasn't appeared yet.
			f.postReply, f.intro = "", ""
			res := f.call(t, openGroupBody)
			want := []string{"open", "bind", "post", "open"}
			if tc.hold {
				if res["ok"] != false || res["message"] != expectedHeldIntro {
					t.Fatalf("unconfirmed retry: %v writes=%v", res, f.writes)
				}
			} else {
				want = append(want, "post")
				if res["ok"] != true || f.intro != expectedIntro {
					t.Fatalf("retry after refusal: %v writes=%v", res, f.writes)
				}
			}
			if !reflect.DeepEqual(f.writes, want) {
				t.Fatalf("writes=%v want=%v", f.writes, want)
			}
		})
	}
}

func TestOpenGroupUnconfirmedPost(t *testing.T) {
	for _, tc := range []struct{ name, reply string }{
		{"lost_response", `{"ok":`},
		{"missing_timestamp", `{"ok":true}`},
		{"missing_error_code", `{"ok":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGroupFixture(t)
			f.postReply = tc.reply
			if res := f.call(t, openGroupBody); res["ok"] != false || res["message"] != expectedHeldIntro || f.intro != expectedIntro {
				t.Fatalf("accepted post: %v intro=%q", res, f.intro)
			}
			// The POST succeeded, but history hasn't caught up yet.
			f.postReply, f.intro = "", ""
			if res := f.call(t, openGroupBody); res["ok"] != false || res["message"] != expectedHeldIntro {
				t.Fatalf("stale history: %v writes=%v", res, f.writes)
			}
			// Once seen, the timestamp should survive another stale read.
			f.intro = expectedIntro
			for i := 0; i < 2; i++ {
				res := f.call(t, openGroupBody)
				if res["ok"] != true || res["existing"] != true || res["permalink"] != "https://slack/link" {
					t.Fatalf("retry %d: %v writes=%v", i, res, f.writes)
				}
				f.intro = ""
			}
			if !reflect.DeepEqual(f.writes, []string{"open", "bind", "post", "open", "open", "open"}) {
				t.Fatalf("writes=%v", f.writes)
			}
		})
	}
}

func TestOpenGroupUnconfirmedPostExpires(t *testing.T) {
	f := newGroupFixture(t)
	f.bound = true
	start := time.Now().Add(-50 * time.Second)
	g := groupOpener{cfg: f.cfg, recent: map[string]groupPost{"G1": {at: start}}}
	ts, _, problem := g.introduce(t.Context(), "mayor", "s1", "G1", "UBOT", "U1")
	if ts != "" || problem != expectedHeldIntro || len(f.writes) != 0 {
		t.Fatalf("inside window: ts=%q problem=%q writes=%v", ts, problem, f.writes)
	}
	// Age the marker left by the retry, so refreshing it would keep blocking.
	marker := g.recent["G1"]
	if !marker.at.Equal(start) {
		t.Errorf("retry changed marker time from %v to %v", start, marker.at)
	}
	marker.at = marker.at.Add(-11 * time.Second)
	g.recent["G1"] = marker
	ts, _, problem = g.introduce(t.Context(), "mayor", "s1", "G1", "UBOT", "U1")
	if problem != "" || ts != "200.000001" || f.intro != expectedIntro || !reflect.DeepEqual(f.writes, []string{"post"}) {
		t.Fatalf("expired attempt: ts=%q problem=%q writes=%v", ts, problem, f.writes)
	}
}

func TestOpenGroupUnconfirmedPostHoldsForFullMinute(t *testing.T) {
	f := newGroupFixture(t)
	f.bound = true
	start := time.Unix(0, 0)
	now := start
	g := groupOpener{
		cfg:    f.cfg,
		now:    func() time.Time { return now },
		recent: map[string]groupPost{"G1": {at: start}},
	}
	// The hold includes exactly one minute and expires one nanosecond later.
	for _, age := range []time.Duration{59 * time.Second, time.Minute - time.Nanosecond, time.Minute} {
		now = start.Add(age)
		ts, _, problem := g.introduce(t.Context(), "mayor", "s1", "G1", "UBOT", "U1")
		if ts != "" || problem != expectedHeldIntro || len(f.writes) != 0 {
			t.Fatalf("at %v: ts=%q problem=%q writes=%v", age, ts, problem, f.writes)
		}
	}
	age := time.Minute + time.Nanosecond
	now = start.Add(age)
	ts, _, problem := g.introduce(t.Context(), "mayor", "s1", "G1", "UBOT", "U1")
	if problem != "" || ts != f.introTS || f.intro != expectedIntro || !reflect.DeepEqual(f.writes, []string{"post"}) {
		t.Fatalf("at %v: ts=%q problem=%q writes=%v", age, ts, problem, f.writes)
	}
}

func TestOpenGroupReplyAuthorAndUniqueMembers(t *testing.T) {
	f := newGroupFixture(t)
	body := strings.Replace(openGroupBody, `"people":["U2"`, `"thread_root":"99.000001","people":["U1","UBOT","U2","U2"`, 1)
	if res := f.call(t, body); res["ok"] != true || f.opened != "U1,U2,U3" || f.intro != expectedIntro {
		t.Fatalf("%v users=%q intro=%q", res, f.opened, f.intro)
	}
}

func TestOpenGroupNoOverrideOrEmbeddedList(t *testing.T) {
	for _, body := range []string{
		strings.Replace(openGroupBody, `"people"`, `"asker":"UFAKE","people"`, 1),
		strings.Replace(openGroupBody, `"U2"`, `"U2,U4"`, 1),
	} {
		f := newGroupFixture(t)
		if res := f.call(t, body); res["ok"] != false || len(f.writes) != 0 {
			t.Fatalf("%v writes=%v", res, f.writes)
		}
	}
}

func TestOpenGroupHistoryWithoutTimestamp(t *testing.T) {
	f := newGroupFixture(t)
	f.intro, f.introTS = expectedIntro, ""
	res := f.call(t, openGroupBody)
	if res["ok"] != false || res["existing"] != true || res["message"] != "I introduced myself in the group but couldn't get the link from Slack." {
		t.Errorf("missing history timestamp: %v", res)
	}
	f.intro = ""
	retry := f.call(t, openGroupBody)
	if retry["message"] != expectedHeldIntro || !reflect.DeepEqual(f.writes, []string{"open", "bind", "open"}) {
		t.Fatalf("stale retry: %v writes=%v", retry, f.writes)
	}
}

func TestOpenGroupHistoryWithoutTimestampPreservesMarker(t *testing.T) {
	f := newGroupFixture(t)
	f.bound, f.intro, f.introTS = true, expectedIntro, ""
	start := time.Now().Add(-30 * time.Second)
	g := groupOpener{cfg: f.cfg, recent: map[string]groupPost{"G1": {at: start}}}
	res := g.open(t.Context(), openGroupRequest{
		SessionID: "s1", AskedIn: "C1", AskedMessage: "100.000001", People: []string{"U2", "U3"},
	})
	if res.OK || !res.Existing || res.Message != "I introduced myself in the group but couldn't get the link from Slack." {
		t.Errorf("missing history timestamp: %+v", res)
	}
	if f.permalinkLookups != 0 {
		t.Errorf("permalink lookups without a timestamp: %d", f.permalinkLookups)
	}
	if got := g.recent["G1"].at; !got.Equal(start) {
		t.Errorf("history match changed marker time from %v to %v", start, got)
	}
}

func TestOpenGroupRebindExistingWithoutReposting(t *testing.T) {
	f := newGroupFixture(t)
	f.intro = strings.Replace(expectedIntro, "U1", "U2", 1)
	res := f.call(t, openGroupBody)
	if res["existing"] != true || res["permalink"] != "https://slack/link" || !reflect.DeepEqual(f.writes, []string{"open", "bind"}) {
		t.Fatalf("%v writes=%v", res, f.writes)
	}
}

// A group the adapter opens holds no agent identity app, so its lines reach
// the room binding beside a company directory or registered agent apps too
// (gp-va02): the group opens and binds in every mode.
func TestOpenGroupBesideCompanyMode(t *testing.T) {
	for _, mode := range []string{"plain", "directory", "registered_app"} {
		t.Run(mode, func(t *testing.T) {
			f := newGroupFixture(t)
			gw := &companyGateway{dirStore: &companyDirectoryStore{}, agentApps: &agentAppsStore{}}
			if mode == "directory" {
				gw.dirStore.set(&CompanyDirectory{})
			} else if mode == "registered_app" {
				gw.agentApps.set(&AgentApps{byAppID: map[string]*AgentApp{"A1": {}}})
			}
			f.cfg.companyGateway = gw
			f.serve = handleOpenGroup(f.cfg)
			res := f.call(t, openGroupBody)
			if res["ok"] != true || !reflect.DeepEqual(f.writes, []string{"open", "bind", "post"}) {
				t.Fatalf("%v writes=%v", res, f.writes)
			}
		})
	}
}

func TestOpenGroupUnknownCaller(t *testing.T) {
	f := newGroupFixture(t)
	f.unknownSession = true
	if res := f.call(t, openGroupBody); res["ok"] != false || len(f.writes) != 0 {
		t.Fatalf("%v writes=%v", res, f.writes)
	}
}

func TestOpenGroupDoesNotReplaceOwner(t *testing.T) {
	f := newGroupFixture(t)
	f.otherOwner = true
	if res := f.call(t, openGroupBody); res["ok"] != false || !reflect.DeepEqual(f.writes, []string{"open"}) {
		t.Fatalf("%v writes=%v", res, f.writes)
	}
}

func TestOpenGroupBindingFailure(t *testing.T) {
	f := newGroupFixture(t)
	f.bindFailure = true
	res := f.call(t, openGroupBody)
	if res["ok"] != false || !reflect.DeepEqual(f.writes, []string{"open", "bind"}) {
		t.Fatalf("%v writes=%v", res, f.writes)
	}
}
