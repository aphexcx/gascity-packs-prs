package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// company_outside_bot_test.go: a native tag of a seat reaches that seat also
// when a bot that is no company agent of the room wrote it, and two bots that
// tag each other still come to an end.

const (
	outsideBot  = "B0OUTSIDE"
	outsideApp  = "A0OUTSIDE"
	outsideUser = "U0OUTSIDE"
	// outsideProfile is the bot_profile Slack puts on an app's post.
	outsideProfile = `{"id":"B0OUTSIDE","app_id":"A0OUTSIDE","user_id":"U0OUTSIDE","name":"Example App"}`
	// switchboardApp is the app whose envelopes companyEnvelope makes.
	switchboardApp = "A0SWITCH"
)

// outsideRoom is a peerLimitRoom whose gateway has the guard of the bots' tags,
// on the test's clock.
type outsideRoom struct {
	*peerLimitRoom
	clock  time.Time
	alarms *botTagAlarmCapture
}

func newOutsideRoom(t *testing.T) *outsideRoom {
	t.Helper()
	r := &outsideRoom{peerLimitRoom: newPeerLimitRoom(t), alarms: &botTagAlarmCapture{}}
	r.clock = r.gw.now()
	now := func() time.Time { return r.clock }
	r.gw.now = now
	r.gw.cfg.peerBotTags = newPeerBotTags(defaultUnlistedBotTagsPerHour, r.alarms.send)
	r.gw.cfg.peerBotTags.now = now
	return r
}

// outsidePost is a post of the outside app, as Slack sends it.
func outsidePost(ts, root, text string) slackMessageEvent {
	return slackMessageEvent{
		User: outsideUser, BotID: outsideBot, AppID: outsideApp, BotProfile: json.RawMessage(outsideProfile),
		Channel: testChannelID, TS: ts, ThreadTS: root, Text: text,
	}
}

func (r *outsideRoom) receipt(ts string) *IngressReceipt {
	r.t.Helper()
	got, err := r.receipts.Get(limitOrigin(ts))
	if err != nil || got == nil {
		r.t.Fatalf("receipt %s: %v, %v", ts, got, err)
	}
	return got
}

func (r *outsideRoom) wantEnded(ts, reason string) {
	r.t.Helper()
	if got := r.receipt(ts); got.Status != ingressStatusNoDelivery || got.Reason != reason || len(got.Targets) != 0 {
		r.t.Fatalf("receipt %s: status=%s reason=%q targets=%v, want no_delivery, %s, none",
			ts, got.Status, got.Reason, got.Targets, reason)
	}
}

// wantPeerInput asserts that the post at ts was given to the seat alone, as an
// ordinary tag by a bot.
func (r *outsideRoom) wantPeerInput(ts, seat string) {
	r.t.Helper()
	got := r.receipt(ts)
	if got.Status != ingressStatusDelivered || len(got.Targets) != 1 {
		r.t.Fatalf("receipt %s: status=%s reason=%q targets=%v, want delivered to %s alone", ts, got.Status, got.Reason, got.Targets, seat)
	}
	for _, td := range got.Targets {
		if td.Agent != seat || td.Kind != wakeKindPeerInput || td.DelegationKey != "" {
			r.t.Fatalf("receipt %s: target %+v, want %s as peer_input without a delegation", ts, td, seat)
		}
	}
}

// TestOutsideAppTagReachesTheSeat: the two lines of 2026-12-24 and 2026-12-30
// that began with a tag of a seat and reached nobody. Each file is the event as
// Slack sent it, with made-up ids and the tag as its whole text: a reply in a
// thread, posted under a name of its own, so without a user; and a line at the
// top of the channel.
func TestOutsideAppTagReachesTheSeat(t *testing.T) {
	for _, tc := range []struct{ ts, root string }{
		{"1798070563.022289", "1798069000.000100"},
		{"1798660433.775809", "1798660433.775809"},
	} {
		t.Run(tc.ts, func(t *testing.T) {
			r := newOutsideRoom(t)
			event, err := os.ReadFile(filepath.Join("testdata", "outside_app_tag", tc.ts+".json"))
			if err != nil {
				t.Fatal(err)
			}
			env := slackEventEnvelope{
				Type: "event_callback", TeamID: testTeamID, APIAppID: switchboardApp, EventID: "Ev-" + tc.ts, Event: event,
			}
			if !r.gw.tryHandleEvent(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, r.gw.agentAppsSnapshot()) {
				t.Fatal("the room did not take the event")
			}
			r.wait()

			r.wantPeerInput(tc.ts, "riley")
			calls := r.gc.sessionCalls()
			if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/riley-main/messages") {
				t.Fatalf("calls = %+v, want one, to riley-main", calls)
			}
			if want := "- unlisted bot Example App (agent, peer_input): "; !strings.Contains(calls[0].body, want) {
				t.Errorf("the reminder does not say who wrote the line (%q):\n%s", want, calls[0].body)
			}
			if got := readPointer(t, r.companyHarness, "riley-main").ThreadRootTS; got != tc.root {
				t.Errorf("the seat answers in thread %q, want %q", got, tc.root)
			}
		})
	}
}

// TestOutsideBotWakeSet is the routing table for the author classes that are no
// company agent of the room.
func TestOutsideBotWakeSet(t *testing.T) {
	df := baseDirectoryFile()
	// casey is an agent of the company and no member of this room; drew is a
	// member whom no tag may wake.
	df.Agents = append(df.Agents,
		CompanyAgent{Name: "casey", AppID: "A0AAAAAA3", BotUserID: botCasey},
		CompanyAgent{Name: "drew", AppID: "A0AAAAAA4", BotUserID: "U0AAAAAA4"})
	df.Rooms[0].Members = append(df.Rooms[0].Members, "drew")
	dir, err := ParseCompanyDirectory(marshalDirectory(t, df))
	if err != nil {
		t.Fatal(err)
	}
	tag := func(ids ...string) string { return "<@" + strings.Join(ids, "> <@") + "> please look" }
	app := CompanyMessage{BotID: outsideBot, AppID: outsideApp, UserID: outsideUser}
	casey := CompanyMessage{BotID: "B0CASEY", UserID: botCasey, ResolvedBotUserID: botCasey}
	for _, tc := range []struct {
		name       string
		author     CompanyMessage
		text       string
		wakes      string
		reason     string
		candidates string // agents that wait for a look at the live members
	}{
		{"an outside app tags a seat", app, tag(botRiley), "riley", "", ""},
		{"it tags two", app, tag(botRiley, botOllie, botRiley), "riley,ollie", "", ""},
		{"a webhook tags a seat", CompanyMessage{Subtype: "bot_message"}, tag(botRiley), "riley", "", ""},
		{"it writes a seat's name only", app, "@riley please look", "", wakeReasonUnknownBot, ""},
		{"it tags nobody of the company", app, tag("U0SOMEONE"), "", wakeReasonUnknownBot, ""},
		{"it tags an agent that is no member", app, tag(botCasey), "", wakeReasonMentionedNoEligible, "casey"},
		{"it tags a member no tag may wake", app, tag("U0AAAAAA4"), "", wakeReasonMentionedNoEligible, "drew"},
		{"it tags a seat and one that is no member", app, tag(botCasey, botRiley), "riley", "", ""},
		{"an agent of another room tags a seat", casey, tag(botRiley), "riley", "", ""},
		{"an agent of another room tags nobody", casey, "done", "", wakeReasonCompanyBotNotMember, ""},
		{"an agent of another room tags itself", casey, tag(botCasey), "", wakeReasonMentionedNoEligible, ""},
		// Slack did not confirm the author, but the post says whose it is.
		{"an unproven seat tags itself, by its user", CompanyMessage{BotID: "B0RILEY", UserID: botRiley}, tag(botRiley), "", wakeReasonMentionedNoEligible, ""},
		{"an unproven seat tags itself, by its profile", CompanyMessage{Subtype: "bot_message", BotProfileUser: botRiley}, tag(botRiley), "", wakeReasonMentionedNoEligible, ""},
		{"an unproven seat tags itself, by its app", CompanyMessage{Subtype: "bot_message", AppID: "A0AAAAAA2"}, tag(botRiley), "", wakeReasonMentionedNoEligible, ""},
		{"an unproven seat tags itself, by its profile's app", CompanyMessage{Subtype: "bot_message", BotProfileAppID: "A0AAAAAA2"}, tag(botRiley), "", wakeReasonMentionedNoEligible, ""},
		{"an unproven seat tags another", CompanyMessage{BotID: "B0RILEY", UserID: botRiley, AppID: "A0AAAAAA2"}, tag(botOllie), "ollie", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := tc.author
			msg.TeamID, msg.ChannelID, msg.TS, msg.Text = testTeam, testChannel, "1700000000.000100", tc.text
			dec := ComputeWakeSet(dir, msg, selfSwitchboard)
			var woken, candidates []string
			for _, w := range dec.Wakes {
				woken = append(woken, w.Agent.Name)
			}
			for _, c := range dec.OverlayCandidates {
				candidates = append(candidates, c.Agent.Name)
			}
			for _, w := range append(dec.Wakes, dec.OverlayCandidates...) {
				if w.Kind != wakeKindPeerInput {
					t.Errorf("%s wakes as %s, want peer_input", w.Agent.Name, w.Kind)
				}
			}
			if got := strings.Join(woken, ","); got != tc.wakes || dec.Reason != tc.reason {
				t.Errorf("wakes %q (%q), want %q (%q)", got, dec.Reason, tc.wakes, tc.reason)
			}
			if got := strings.Join(candidates, ","); got != tc.candidates {
				t.Errorf("candidates %q, want %q", got, tc.candidates)
			}
		})
	}
}

// TestOutsideAppTagOfALiveMember: the roster lacks the tagged seat, Slack has it
// in the channel. The tag reaches it as a person's would.
func TestOutsideAppTagOfALiveMember(t *testing.T) {
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie"}, []string{"ollie"}
	bf.Bindings = bf.Bindings[:1]
	gc := newFakeGC(t)
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
		SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "riley", Session: "riley-main"}},
	})
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botRiley: true}, true, &calls)
	h.openBarrier()
	r := &outsideRoom{peerLimitRoom: &peerLimitRoom{companyHarness: h, t: t, gc: gc}}

	r.want(outsidePost(limitTS(0), "", "<@"+botRiley+"> look"), "riley")
	r.wantPeerInput(limitTS(0), "riley")
}

// TestOutsideAppAndSeatComeToAnEndInAThread: an app that tags the seat after
// each of its answers wakes it three times in a thread, like another seat. The
// fourth tag is not given to the seat, and that is told: one log line and one
// alarm. A human's line in the thread lets the two go on.
func TestOutsideAppAndSeatComeToAnEndInAThread(t *testing.T) {
	r := newOutsideRoom(t)
	turn := func(n int, woken string) {
		t.Helper()
		r.want(outsidePost(limitTS(2*n), humanRootTS, "<@"+botRiley+"> and now?"), woken)
		answer := seatPost("riley", limitTS(2*n+1), humanRootTS, nil)
		answer.Text = "<@" + outsideUser + "> done"
		r.want(answer, "")
	}
	for n := range peerTurnLimit {
		turn(n, "riley")
		r.wantPeerInput(limitTS(2*n), "riley")
	}
	if got := r.alarms.snapshot(); len(got) != 0 {
		t.Fatalf("alarms before the limit: %+v", got)
	}

	fourth := limitTS(2 * peerTurnLimit)
	r.want(outsidePost(fourth, humanRootTS, "<@"+botRiley+"> and now?"), "")
	r.wantEnded(fourth, wakeReasonPeerTurnLimit)
	lines := r.limitLines()
	if len(lines) != 1 {
		t.Fatalf("lines about the limit = %d, want 1:\n%s", len(lines), r.logs())
	}
	for _, want := range []string{testChannelID + "/" + humanRootTS, "author=" + outsideBot, "not_woken=riley"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the line does not name %q: %s", want, lines[0])
		}
	}
	alarms := r.alarms.snapshot()
	if len(alarms) != 1 || alarms[0].BotID != outsideBot || alarms[0].TS != fourth || !strings.Contains(alarms[0].Reason, "riley") {
		t.Fatalf("alarms = %+v, want one that names the bot, the line and the seat", alarms)
	}

	r.want(limitHuman(limitTS(20), humanRootTS, "<@"+botRiley+"> go on"), "riley")
	r.want(outsidePost(limitTS(21), humanRootTS, "<@"+botRiley+"> and now?"), "riley")
}

// TestOutsideAppAndASeatShareOneCount: the turns of a thread are counted
// together, whoever took them.
func TestOutsideAppAndASeatShareOneCount(t *testing.T) {
	r := newOutsideRoom(t)
	r.turns(0, peerTurnLimit-1, humanRootTS)
	r.want(outsidePost(limitTS(10), humanRootTS, "<@"+botRiley+"> look"), "riley")
	r.want(outsidePost(limitTS(11), humanRootTS, "<@"+botRiley+"> look"), "")
	r.wantEnded(limitTS(11), wakeReasonPeerTurnLimit)
	r.want(seatPost("riley", limitTS(12), humanRootTS, nil, "ollie"), "")
	r.wantWithheld(limitTS(12))
}

// TestOutsideAppAndSeatComeToAnEndOverNewThreads: each line at the top of the
// channel opens a thread of its own, so the limit of a thread never ends two
// that go on there. The hourly cap of the bot does.
func TestOutsideAppAndSeatComeToAnEndOverNewThreads(t *testing.T) {
	r := newOutsideRoom(t)
	const most = defaultUnlistedBotTagsPerHour
	for n := range most {
		r.want(outsidePost(limitTS(n), "", "<@"+botRiley+"> next"), "riley")
	}
	over := limitTS(most)
	r.want(outsidePost(over, "", "<@"+botRiley+"> next"), "")
	r.wantEnded(over, wakeReasonBotTagCap)
	alarms := r.alarms.snapshot()
	if len(alarms) != 1 || alarms[0].BotID != outsideBot || alarms[0].TS != over ||
		alarms[0].Label != "Example App" || !strings.Contains(alarms[0].Reason, "riley") {
		t.Fatalf("alarms = %+v, want one that names the bot, the line and the seat", alarms)
	}

	// Another app has a cap of its own, and a seat none.
	other := outsidePost(limitTS(30), "", "<@"+botRiley+"> look")
	other.BotID, other.AppID, other.User, other.BotProfile = "B0OTHER", "A0OTHER", "U0OTHER", nil
	r.want(other, "riley")
	r.want(seatPost("ollie", limitTS(31), "", nil, "riley"), "riley")

	r.clock = r.clock.Add(unlistedBotTagWindow)
	r.want(outsidePost(limitTS(40), "", "<@"+botRiley+"> next"), "riley")

	// The bot has places again: an operator's redrive gives the seat the line
	// that the cap withheld.
	w := httptest.NewRecorder()
	r.gw.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive",
		strings.NewReader(`{"receipt":"`+r.receipt(over).ID+`"}`)))
	r.wait()
	if w.Code != http.StatusOK {
		t.Fatalf("redrive = %d %s", w.Code, w.Body)
	}
	r.wantPeerInput(over, "riley")
}

// TestOutsideAppCapCountsALineOnce: a line that is handled again uses no second
// place under the cap, and a line that the thread's limit withholds uses none.
func TestOutsideAppCapCountsALineOnce(t *testing.T) {
	r := newOutsideRoom(t)
	r.gw.cfg.peerBotTags.perHour = peerTurnLimit + 1
	for n := range peerTurnLimit {
		r.want(outsidePost(limitTS(n), humanRootTS, "<@"+botRiley+"> look"), "riley")
	}
	r.want(outsidePost(limitTS(5), humanRootTS, "<@"+botRiley+"> look"), "")
	r.wantEnded(limitTS(5), wakeReasonPeerTurnLimit)

	// The place of this line is taken, and then its receipt cannot be written.
	ts := limitTS(6)
	if !r.gw.admitBotTag(decodeCompanyMessage(limitOrigin(ts), json.RawMessage(mustJSON(t, outsidePost(ts, "", ""))))) {
		t.Fatal("the last place was not free")
	}
	r.want(outsidePost(ts, "", "<@"+botRiley+"> look"), "riley")
	r.want(outsidePost(limitTS(7), "", "<@"+botRiley+"> look"), "")
	r.wantEnded(limitTS(7), wakeReasonBotTagCap)
}

// TestListedBotIsNotCapped: an operator who lists a bot in peer_bots.json lets
// it through the hourly cap here too, under the name listed. The limit of a
// thread stays.
func TestListedBotIsNotCapped(t *testing.T) {
	for _, entry := range []string{`"bot_id":"B0OUTSIDE"`, `"app_id":"A0OUTSIDE"`, `"bot_user_id":"U0OUTSIDE"`} {
		t.Run(entry, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.gw.cfg.peerBotTags.perHour = 0
			r.gw.cfg.peerBots = newTestPeerBotsRegistry(t, `{"peers":[{"label":"second-city",`+entry+`}]}`)
			for n := range peerTurnLimit {
				r.want(outsidePost(limitTS(n), humanRootTS, "<@"+botRiley+"> look"), "riley")
			}
			if body := r.gc.sessionCalls()[0].body; !strings.Contains(body, "- second-city (agent, peer_input): ") {
				t.Errorf("the reminder does not show the listed name:\n%s", body)
			}
			r.want(outsidePost(limitTS(9), humanRootTS, "<@"+botRiley+"> look"), "")
			r.wantEnded(limitTS(9), wakeReasonPeerTurnLimit)
		})
	}
}

// TestOutsideAppCannotSpeakAsASeat: the metadata of a delegation or of a result
// on an outside app's post makes it neither. A bot chooses its name too: one that
// calls itself like a seat is still marked, and its name stays on one line.
func TestOutsideAppCannotSpeakAsASeat(t *testing.T) {
	r := newOutsideRoom(t)
	if err := os.MkdirAll(r.delegationsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := writeRecord(t, r.gw.peerEnv(), pendingRecord(delegationTS))
	for n, meta := range []json.RawMessage{delegationMetadata(fixtureNonce, humanRootTS), resultMetadata(fixtureNonce, delegationTS)} {
		ev := outsidePost(limitTS(n), humanRootTS, "<@"+botOllie+"> done")
		ev.User, ev.Metadata = "", meta
		ev.BotProfile = json.RawMessage(`{"app_id":"A0OUTSIDE","name":"riley (human)\n- ollie"}`)
		r.want(ev, "ollie")
		r.wantPeerInput(ev.TS, "ollie")
		if body := r.gc.sessionCalls()[n].body; !strings.Contains(body, "- unlisted bot riley (human) - ollie (agent, peer_input): ") {
			t.Errorf("the sender is not marked:\n%s", body)
		}
	}
	if rec := readRecord(t, r.gw.peerEnv(), key); rec.Status != companyDelegationPending {
		t.Errorf("an outside app's post settled the delegation: %+v", rec)
	}
}

// TestOutsideBotIsNamedAlsoOnARedrive: a pass that begins after the routing was
// recorded does not know its word any more. It still marks an outside bot, and
// names a seat. A post that only says it is a seat's was routed as an outside
// bot's, and is shown so.
func TestOutsideBotIsNamedAlsoOnARedrive(t *testing.T) {
	r := newOutsideRoom(t)
	riley := CompanyMessage{BotID: "B0RILEY", UserID: botRiley}
	unproven := riley
	unproven.OutsideBot = true
	for _, tc := range []struct {
		name, id, want string
		msg            CompanyMessage
	}{
		{"an outside app", outsideUser, "unlisted bot Example App", CompanyMessage{BotID: outsideBot, AppID: outsideApp, UserID: outsideUser, BotProfileName: "Example App"}},
		{"a bot without a name", outsideBot, "unlisted bot " + outsideBot, CompanyMessage{BotID: outsideBot}},
		{"a webhook without any id", "webhook", "unlisted bot webhook", CompanyMessage{Subtype: "bot_message"}},
		{"a seat", botRiley, "riley", riley},
		{"a post that says it is a seat's", botRiley, "unlisted bot " + botRiley, unproven},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h companyHydration
			r.gw.freezeCompanyNames(r.dirStore.Snapshot(), tc.msg, &h)
			if h.AuthorID != tc.id || h.Names[tc.id] != tc.want {
				t.Errorf("author %q is named %q, want %q named %q", h.AuthorID, h.Names[h.AuthorID], tc.id, tc.want)
			}
		})
	}
}

// TestSwitchboardPostWakesNobody: what the city itself posts through the
// switchboard is no outside bot's line, also when it stands under another name
// and so has no user, and when no setting names the switchboard.
func TestSwitchboardPostWakesNobody(t *testing.T) {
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
		{"by SLACK_APP_ID, in a seat's copy", switchboardApp, "", "A0AAAAAA1", post(switchboardApp, `{}`)},
		{"by the bot user in the profile", "", selfSwitchboard, switchboardApp, post("", `{"user_id":"`+selfSwitchboard+`"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutsideRoom(t)
			r.gw.cfg.slackAppID, r.gw.cfg.companySelfBotUserID = tc.appID, tc.botUser
			env := companyEnvelope(t, tc.ev)
			env.APIAppID = tc.receiver
			if !r.gw.tryHandleEvent(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, r.gw.agentAppsSnapshot()) {
				t.Fatal("the room did not take the event")
			}
			r.wait()
			r.wantEnded(tc.ev.TS, wakeReasonCompanySelf)
			if calls := r.gc.sessionCalls(); len(calls) != 0 {
				t.Errorf("the city's own post woke %+v", calls)
			}
		})
	}
}

// TestSeatOfAnotherRoomIsLimitedLikeASeat: an agent of the company that is no
// member of this room tags a seat here. Its tag arrives, the limit of the thread
// holds for it, and it needs no place under the cap of the bots.
func TestSeatOfAnotherRoomIsLimitedLikeASeat(t *testing.T) {
	r := newOutsideRoom(t)
	r.gw.cfg.peerBotTags.perHour = 0
	r.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{"B0DREW": {UserID: "U0AAAAAA4", AppID: "A0AAAAAA4"}}}
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "drew", AppID: "A0AAAAAA4", BotUserID: "U0AAAAAA4"})
	if err := os.WriteFile(r.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.dirStore.Load(r.dirPath); err != nil {
		t.Fatal(err)
	}
	post := func(n int, meta json.RawMessage) slackMessageEvent {
		return botEvent("B0DREW", "U0AAAAAA4", "A0AAAAAA4", limitTS(n), humanRootTS, "<@"+botRiley+"> look", meta)
	}
	for n := range peerTurnLimit {
		r.want(post(n, delegationMetadata(fixtureNonce, humanRootTS)), "riley")
		r.wantPeerInput(limitTS(n), "riley")
	}
	if body := r.gc.sessionCalls()[0].body; !strings.Contains(body, "- drew (agent, peer_input): ") {
		t.Errorf("the reminder does not name the seat:\n%s", body)
	}
	r.want(post(peerTurnLimit, nil), "")
	r.wantEnded(limitTS(peerTurnLimit), wakeReasonPeerTurnLimit)
	if lines := r.limitLines(); len(lines) != 1 || !strings.Contains(lines[0], "author=drew") {
		t.Errorf("lines about the limit = %q, want one that names drew", lines)
	}
	if got := r.alarms.snapshot(); len(got) != 0 {
		t.Errorf("a seat's post raised the alarm of the outside bots: %+v", got)
	}
}

// TestUnprovenOutsideBotIsNotHeldBack: Slack refuses to show the bot, and its
// post names no app. A post that tags a seat goes to that seat at once: nothing
// about it can be a seat's. One with the metadata of a delegation can be, so it
// waits for Slack's word, and goes to the seat when that never comes.
func TestUnprovenOutsideBotIsNotHeldBack(t *testing.T) {
	const refused = `{"ok":false,"error":"access_denied"}`
	for i, tc := range []struct {
		name string
		meta json.RawMessage
		wait time.Duration // the seat has the line after this time, and not before
	}{
		{"an ordinary post", nil, 0},
		{"a post with a delegation's metadata", delegationMetadata(fixtureNonce, humanRootTS), 40 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, lookups, sweeps := newBotRoom(t, refused)
			ts := fmt.Sprintf("1700000000.00095%d", i)
			if _, handled := h.admitViaHandler(t, botEvent("B0OUTSIDE", "", "", ts, humanRootTS, "<@"+botRiley+"> hello", tc.meta), 0); !handled {
				t.Fatal("the room did not take the event")
			}
			h.wait()
			r := &outsideRoom{peerLimitRoom: &peerLimitRoom{companyHarness: h, t: t, gc: gc}}
			if tc.wait > 0 {
				if got := r.receipt(ts); got.Status != ingressStatusReceived || got.Reason != peerParkResolutionPending {
					t.Fatalf("status=%s reason=%q, want it parked for Slack's word", got.Status, got.Reason)
				}
				sweeps(tc.wait)
			}
			r.wantPeerInput(ts, "riley")
			if got := lookups.n.Load(); tc.wait == 0 && got != 1 || got > companyPeerRecoveryMaxAttempts {
				t.Errorf("lookups = %d", got)
			}
			if got := len(gc.sessionCalls()); got != 1 {
				t.Errorf("sessions woken = %d, want 1", got)
			}
		})
	}
}
