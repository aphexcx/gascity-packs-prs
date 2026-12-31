package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// company_outside_sender_test.go: the one hourly limit of every author that is no
// member seat, and whom the adapter takes the author of a post for.

// list puts one entry into peer_bots.json, under the label second-city.
func (r *outsideRoom) list(ids string) {
	r.t.Helper()
	r.gw.cfg.peerBots = newTestPeerBotsRegistry(r.t, `{"peers":[{"label":"second-city",`+ids+`}]}`)
}

// knowBot makes Slack's bots.info answer for one more bot.
func (r *outsideRoom) knowBot(id, user, app string) {
	r.gw.authors.(fakeAuthorResolver).byBot[id] = companyBotInfo{UserID: user, AppID: app}
}

// addDrew makes drew an agent of the company that is no member of the room.
func (r *outsideRoom) addDrew() {
	r.t.Helper()
	r.knowBot("B0DREW", "U0AAAAAA4", "A0AAAAAA4")
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "drew", AppID: "A0AAAAAA4", BotUserID: "U0AAAAAA4"})
	if err := os.WriteFile(r.dirPath, marshalDirectory(r.t, df), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := r.dirStore.Load(r.dirPath); err != nil {
		r.t.Fatal(err)
	}
}

func drewPost(ts, root string) slackMessageEvent {
	return botEvent("B0DREW", "U0AAAAAA4", "A0AAAAAA4", ts, root, "<@"+botRiley+"> look", nil)
}

// barePost is a post of the outside app of which Slack sends the bot id alone.
func barePost(ts, root string) slackMessageEvent {
	return botEvent(outsideBot, "", "", ts, root, "<@"+botRiley+"> look", nil)
}

// copyBy admits the copy of ev that came to the given app.
func (r *outsideRoom) copyBy(app string, ev slackMessageEvent) {
	r.t.Helper()
	env := companyEnvelope(r.t, ev)
	env.APIAppID = app
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
	if !r.gw.tryHandleEvent(httptest.NewRecorder(), req, env, r.gw.agentAppsSnapshot()) {
		r.t.Fatal("the room did not take the event")
	}
	r.wait()
}

// TestEveryAuthorThatIsNoMemberSeatHasOneHourlyLimit: each line at the top of the
// channel opens a thread of its own, so the limit of a thread never ends two bots
// that go on there. The hourly limit does, whoever the author is: an app, one that
// peer_bots.json lists, or an agent of the company that is no member of the room.
// Past it the tag is told, by a log line and a mail. A member seat has no such
// limit.
func TestEveryAuthorThatIsNoMemberSeatHasOneHourlyLimit(t *testing.T) {
	app := func(ts string) slackMessageEvent { return outsidePost(ts, "", "<@"+botRiley+"> next") }
	drew := func(ts string) slackMessageEvent { return drewPost(ts, "") }
	for _, tc := range []struct {
		name, id, label string
		limit           int // the real one once, and a small one where that says as much
		prepare         func(*outsideRoom)
		post            func(ts string) slackMessageEvent
	}{
		{"an app", outsideBot, "unlisted bot Example App", outsideTagsPerHour, func(*outsideRoom) {}, app},
		{"a listed app", outsideBot, "second-city", 5, func(r *outsideRoom) { r.list(`"bot_id":"B0OUTSIDE"`) }, app},
		{"an agent that is no member of the room", "drew", "drew", 5, (*outsideRoom).addDrew, drew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.gw.cfg.seatTags.perHour = tc.limit
			tc.prepare(r)
			for n := range tc.limit {
				r.want(tc.post(limitTS(n)), "riley")
			}
			if got := r.alarms.snapshot(); len(got) != 0 {
				t.Fatalf("alarms before the limit: %+v", got)
			}
			over := limitTS(tc.limit)
			r.want(tc.post(over), "")
			r.wantEnded(over, wakeReasonHourlyTagLimit)
			alarms := r.alarms.snapshot()
			if len(alarms) != 1 {
				t.Fatalf("alarms = %+v, want one", alarms)
			}
			if a := alarms[0]; a.BotID != tc.id || a.Label != tc.label || a.TS != over || !strings.Contains(a.Reason, "riley") ||
				a.Admitted != tc.limit || a.Cap != tc.limit {
				t.Errorf("the alarm does not name the author, the line, the seat and the count: %+v", a)
			}
			if line := "author=" + tc.id + " not_woken=riley"; strings.Count(r.logs(), line) != 1 {
				t.Errorf("want one log line with %q:\n%s", line, r.logs())
			}

			// Another app has a limit of its own, and a member seat none.
			other := outsidePost(limitTS(100), "", "<@"+botRiley+"> look")
			other.BotID, other.AppID, other.User, other.BotProfile = "B0OTHER", "A0OTHER", "U0OTHER", nil
			r.want(other, "riley")
			for n := range tc.limit + 1 {
				r.want(seatPost("ollie", limitTS(200+n), "", nil, "riley"), "riley")
			}

			r.clock = r.clock.Add(unlistedBotTagWindow)
			r.want(tc.post(limitTS(300)), "riley")

			// The author has places again: an operator's redrive gives the seat the
			// line that the limit withheld.
			w := httptest.NewRecorder()
			r.gw.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive",
				strings.NewReader(`{"receipt":"`+r.receipt(over).ID+`"}`)))
			r.wait()
			if w.Code != http.StatusOK {
				t.Fatalf("redrive = %d %s", w.Code, w.Body)
			}
			r.wantPeerInput(over, "riley")
		})
	}
}

// TestHourlyLimitCountsALineOnce: a line that is handled again uses no second
// place under the hourly limit, and a line that the thread's limit withholds uses
// none.
func TestHourlyLimitCountsALineOnce(t *testing.T) {
	r := newOutsideRoom(t)
	r.gw.cfg.seatTags.perHour = peerTurnLimit + 1
	for n := range peerTurnLimit {
		r.want(barePost(limitTS(n), humanRootTS), "riley")
	}
	r.want(barePost(limitTS(5), humanRootTS), "")
	r.wantEnded(limitTS(5), wakeReasonPeerTurnLimit)

	// The place of this line is taken, and then its receipt cannot be written.
	if !r.gw.cfg.seatTags.admit(outsideBot, testChannelID, limitTS(6)) {
		t.Fatal("the last place was not free")
	}
	r.want(barePost(limitTS(6), ""), "riley")
	r.want(barePost(limitTS(7), ""), "")
	r.wantEnded(limitTS(7), wakeReasonHourlyTagLimit)
}

// TestListedBotIsKnownWhateverIDSlackSends: peer_bots.json names an app by one of
// its ids, and Slack can send the bot id alone. The app is shown under its label
// all the same, and all its lines are in one count.
func TestListedBotIsKnownWhateverIDSlackSends(t *testing.T) {
	for _, ids := range []string{`"bot_id":"B0OUTSIDE"`, `"app_id":"A0OUTSIDE"`, `"bot_user_id":"U0OUTSIDE"`} {
		t.Run(ids, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.knowBot(outsideBot, outsideUser, outsideApp)
			r.list(ids)
			r.gw.cfg.seatTags.perHour = 3
			r.want(outsidePost(limitTS(0), "", "<@"+botRiley+"> look"), "riley")
			r.want(barePost(limitTS(1), ""), "riley")
			noUser := outsidePost(limitTS(2), "", "<@"+botRiley+"> look") // as under another name
			noUser.User, noUser.BotProfile = "", nil
			r.want(noUser, "riley")
			for n, call := range r.gc.sessionCalls() {
				if !strings.Contains(call.body, "- second-city (agent, peer_input): ") {
					t.Errorf("line %d is not shown under the listed name:\n%s", n, call.body)
				}
			}
			r.want(barePost(limitTS(3), ""), "")
			r.wantEnded(limitTS(3), wakeReasonHourlyTagLimit)
			if got := r.alarms.snapshot(); len(got) != 1 || got[0].Label != "second-city" {
				t.Errorf("alarms = %+v, want one that names second-city", got)
			}
		})
	}
	t.Run("two bots of one listed app are one author", func(t *testing.T) {
		r := newOutsideRoom(t)
		r.list(`"app_id":"A0OUTSIDE"`)
		r.gw.cfg.seatTags.perHour = 1
		r.want(outsidePost(limitTS(0), "", "<@"+botRiley+"> look"), "riley")
		hook := outsidePost(limitTS(1), "", "<@"+botRiley+"> look")
		hook.BotID = "B0HOOK"
		r.want(hook, "")
		r.wantEnded(limitTS(1), wakeReasonHourlyTagLimit)
	})
	t.Run("the limit of a thread holds for it", func(t *testing.T) {
		r := newOutsideRoom(t)
		r.list(`"bot_id":"B0OUTSIDE"`)
		for n := range peerTurnLimit {
			r.want(barePost(limitTS(n), humanRootTS), "riley")
		}
		r.want(barePost(limitTS(9), humanRootTS), "")
		r.wantEnded(limitTS(9), wakeReasonPeerTurnLimit)
	})
}

// TestListedNameNeedsIDsThatAgree: an app does not get a listed name when the ids
// of its post, of Slack's answer and of the entry contradict each other.
func TestListedNameNeedsIDsThatAgree(t *testing.T) {
	post := func(user, app string) slackMessageEvent {
		return botEvent(outsideBot, user, app, limitTS(0), "", "<@"+botRiley+"> look", nil)
	}
	for _, tc := range []struct {
		name, ids string
		ev        slackMessageEvent
	}{
		{"the post names another app than Slack does", `"bot_user_id":"U0OUTSIDE"`, post("", "A0OTHER")},
		{"the post names another user than Slack does", `"app_id":"A0OUTSIDE"`, post("U0OTHER", "")},
		{"the entry names another bot", `"app_id":"A0OUTSIDE","bot_id":"B0OTHER"`, post("", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.knowBot(outsideBot, outsideUser, outsideApp)
			r.list(tc.ids)
			r.want(tc.ev, "riley")
			if body := r.gc.sessionCalls()[0].body; strings.Contains(body, "second-city") || !strings.Contains(body, "- unlisted bot ") {
				t.Errorf("the sender is not marked as unlisted:\n%s", body)
			}
		})
	}
}

// TestSwitchboardPostWakesNobody: what the city itself posts through the
// switchboard is no outside bot's line, also when it stands under another name
// and so has no user, and when no setting names the switchboard.
func TestSwitchboardPostWakesNobody(t *testing.T) {
	const seatApp = "A0AAAAAA1"
	post := func(app, profile string) slackMessageEvent {
		ev := botEvent("B0SWITCH", "", app, limitTS(0), "", "<@"+botRiley+"> look", nil)
		ev.BotProfile = json.RawMessage(profile)
		return ev
	}
	for _, tc := range []struct {
		name, appID, botUser string // SLACK_APP_ID, SLACK_SWITCHBOARD_BOT_USER_ID
		receiver             string // the app whose copy of the event came
		ev                   slackMessageEvent
	}{
		{"by the receiving app", "", "", switchboardApp, post(switchboardApp, `{}`)},
		{"by the receiving app in the profile", "", "", switchboardApp, post("", `{"app_id":"`+switchboardApp+`"}`)},
		{"by SLACK_APP_ID, in a seat's copy", switchboardApp, "", seatApp, post(switchboardApp, `{}`)},
		{"by the bot user in the profile", "", selfSwitchboard, switchboardApp, post("", `{"user_id":"`+selfSwitchboard+`"}`)},
		{"by SLACK_APP_ID, from the bot id alone", switchboardApp, "", seatApp, post("", `{}`)},
		{"by the bot user, looked up by the bot id", "", selfSwitchboard, seatApp, post(switchboardApp, `{}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.knowBot("B0SWITCH", selfSwitchboard, switchboardApp)
			r.gw.cfg.slackAppID, r.gw.cfg.companySelfBotUserID = tc.appID, tc.botUser
			r.copyBy(tc.receiver, tc.ev)
			r.wantEnded(tc.ev.TS, wakeReasonCompanySelf)
			if calls := r.gc.sessionCalls(); len(calls) != 0 {
				t.Errorf("the city's own post woke %+v", calls)
			}
		})
	}
	// No setting names it, and an agent's app gets the room's events too. An app
	// that got one itself and is no agent's is the switchboard.
	t.Run("in a seat's copy, by an earlier copy of its own", func(t *testing.T) {
		r := newOutsideRoom(t)
		r.copyBy(switchboardApp, limitHuman(limitTS(50), "", "<@"+botOllie+"> hello"))
		ev := post(switchboardApp, `{}`)
		r.copyBy(seatApp, ev)
		r.wantEnded(ev.TS, wakeReasonCompanySelf)
		r.copyBy(seatApp, outsidePost(limitTS(51), "", "<@"+botRiley+"> look"))
		r.wantPeerInput(limitTS(51), "riley")
	})
}

// TestOwnCopyOfAnotherAppIsNotTheSwitchboards: an app of the city that is neither
// the switchboard nor a directory agent gets the room's events too, its own posts
// among them. Its tag of a seat reaches the seat whichever app's copy comes first,
// and so does an agent's in its own copy.
func TestOwnCopyOfAnotherAppIsNotTheSwitchboards(t *testing.T) {
	const persona, seatApp = "A0PERSONA", "A0AAAAAA1"
	byApp := botEvent("B0PERSONA", "U0PERSONA", persona, limitTS(0), "", "<@"+botRiley+"> look", nil)
	byProfile := botEvent("B0PERSONA", "", "", limitTS(0), "", "<@"+botRiley+"> look", nil)
	byProfile.BotProfile = json.RawMessage(`{"app_id":"` + persona + `","user_id":"U0PERSONA"}`)
	for _, tc := range []struct {
		name  string
		ev    slackMessageEvent
		first string
	}{
		{"its own copy first", byApp, persona},
		{"its own copy first, the app in the profile", byProfile, persona},
		{"the switchboard's copy first", byApp, switchboardApp},
		{"an agent's own copy first", seatPost("ollie", limitTS(0), "", nil, "riley"), seatApp},
	} {
		for _, known := range []struct {
			name    string
			prepare func(*outsideRoom)
		}{
			{"SLACK_APP_ID names the switchboard", func(r *outsideRoom) { r.gw.cfg.slackAppID = switchboardApp }},
			{"SLACK_SWITCHBOARD_BOT_USER_ID names it", func(r *outsideRoom) { r.gw.cfg.companySelfBotUserID = selfSwitchboard }},
			{"agent_apps.json has the other app", func(r *outsideRoom) {
				r.gw.agentApps = loadAgentAppsStore(r.t, r.companyHarness, agentAppsFile{SchemaVersion: 1,
					AgentApps: []AgentApp{{TeamID: testTeamID, APIAppID: persona, SigningSecret: "made-up"}}})
			}},
		} {
			t.Run(tc.name+"/"+known.name, func(t *testing.T) {
				r := newOutsideRoom(t)
				known.prepare(r)
				r.copyBy(tc.first, tc.ev)
				r.copyBy(switchboardApp, tc.ev)
				r.wantPeerInput(tc.ev.TS, "riley")
				if calls := r.gc.sessionCalls(); len(calls) != 1 {
					t.Errorf("sessions woken = %d, want 1", len(calls))
				}
			})
		}
	}
}

// TestSeatOfAnotherRoomIsNamedAndTold: an agent of the company that is no member
// of this room tags a seat here. Its tag arrives under its own name. The limit of
// the thread holds for it, and what that withholds is told like an outside app's.
func TestSeatOfAnotherRoomIsNamedAndTold(t *testing.T) {
	r := newOutsideRoom(t)
	r.addDrew()
	for n := range peerTurnLimit {
		ev := drewPost(limitTS(n), humanRootTS)
		ev.Metadata = delegationMetadata(fixtureNonce, humanRootTS)
		r.want(ev, "riley")
		r.wantPeerInput(ev.TS, "riley")
	}
	if body := r.gc.sessionCalls()[0].body; !strings.Contains(body, "- drew (agent, peer_input): ") {
		t.Errorf("the reminder does not name the seat:\n%s", body)
	}
	over := limitTS(peerTurnLimit)
	r.want(drewPost(over, humanRootTS), "")
	r.wantEnded(over, wakeReasonPeerTurnLimit)
	if lines := r.limitLines(); len(lines) != 1 || !strings.Contains(lines[0], "author=drew") {
		t.Errorf("lines about the limit = %q, want one that names drew", lines)
	}
	if got := r.alarms.snapshot(); len(got) != 1 || got[0].BotID != "drew" || got[0].TS != over {
		t.Errorf("alarms = %+v, want one that names drew and the line", got)
	}
}

// TestSeatTagAlarmSaysWhatHoldsForASeat: the mail about a tag withheld from a seat
// names the author, the line and the count, and speaks of no held line and no
// listing, which change nothing here.
func TestSeatTagAlarmSaysWhatHoldsForASeat(t *testing.T) {
	subject, body := seatTagAlarmText(botTagAlarm{BotID: outsideBot, Label: "second-city", Reason: "not given to riley",
		Channel: testChannelID, TS: limitTS(1), Held: 4, Admitted: 7, Cap: outsideTagsPerHour})
	if !strings.Contains(subject, "second-city") || !strings.Contains(subject, outsideBot) {
		t.Errorf("the subject does not name the author: %q", subject)
	}
	for _, want := range []string{"not given to riley", testChannelID, limitTS(1), "since its last alarm: 4\n", "7 of 30", "gc slack company-redrive"} {
		if !strings.Contains(body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"peer_bots.json", "SLACK_UNLISTED_BOT_TAGS_PER_HOUR", "Held lines"} {
		if strings.Contains(body, not) {
			t.Errorf("the mail speaks of %q:\n%s", not, body)
		}
	}
}
