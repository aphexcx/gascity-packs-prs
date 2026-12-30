package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// company_seat_channel_test.go: a seat's regular Slack app hears every channel
// it is invited into (gp-rhakg). A line by a person wakes that seat's one
// dm_bindings session on the app's own token, with no directory row for the
// channel, and the seat's copy never touches the switchboard's road.

const (
	// seatOpenChannel is a channel no directory row names.
	seatOpenChannel = "C0SEATOPEN"
	seatOpenGroup   = "G0SEATOPEN"
	sageAppID       = "A0AAAAAA3"
	sageBotUserID   = "U0AAAAAA3"
	seatHumanUser   = "U0HUMAN01"
)

// setupSeatChannel is setupDM plus a third seat, sage, who is registered and
// bound but listed in no room, and a riley binding, so three seats can hear.
func setupSeatChannel(t *testing.T) (*companyHarness, *fakeGC, *dmSpy) {
	t.Helper()
	h, gc, spy := setupDM(t)
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "sage", AppID: sageAppID, BotUserID: sageBotUserID})
	if err := os.WriteFile(h.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatalf("write directory: %v", err)
	}
	if err := h.dirStore.Load(h.dirPath); err != nil {
		t.Fatalf("directory reload: %v", err)
	}
	apps := baseAgentAppsFile()
	apps.AgentApps = append(apps.AgentApps, AgentApp{TeamID: testTeamID, APIAppID: sageAppID, SigningSecret: "sage-secret"})
	h.gw.agentApps = loadAgentAppsStore(t, h, apps)
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
		SchemaVersion: 1,
		DMBindings: []DMBinding{
			{Agent: "ollie", Session: "ollie"},
			{Agent: "riley", Session: "riley"},
			{Agent: "sage", Session: "sage"},
		},
	})
	for agent, token := range map[string]string{"riley": "xoxb-riley", "sage": "xoxb-sage"} {
		p := filepath.Join(h.gw.secretsDir, "bot-token-"+agent+".txt")
		if err := os.WriteFile(p, []byte(token), 0o600); err != nil {
			t.Fatalf("write %s token: %v", agent, err)
		}
	}
	return h, gc, spy
}

func seatLine(channel, ts, text string) slackMessageEvent {
	return slackMessageEvent{User: seatHumanUser, Channel: channel, TS: ts, Text: text, ChannelType: "channel"}
}

// sendSeatEvent hands one app's copy of a raw inner event to the gateway.
func sendSeatEvent(t *testing.T, h *companyHarness, appID string, event any) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	env := slackEventEnvelope{Type: "event_callback", TeamID: testTeamID, APIAppID: appID, EventID: "Ev-" + appID, Event: raw}
	w := httptest.NewRecorder()
	handled := h.gw.tryHandleEvent(w, httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, h.gw.agentAppsSnapshot())
	return w, handled
}

// mustOwn asserts the gateway answered 200 itself: handled=false means the
// event would go on to the switchboard's old path.
func mustOwn(t *testing.T, w *httptest.ResponseRecorder, handled bool) {
	t.Helper()
	if !handled {
		t.Fatal("a seat app's channel event fell through to the old path")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

func sendSeatLine(t *testing.T, h *companyHarness, appID string, ev slackMessageEvent) {
	t.Helper()
	ev.Type = "message"
	w, handled := sendSeatEvent(t, h, appID, ev)
	mustOwn(t, w, handled)
	h.wait()
}

// wokenSessions lists the sessions gc was asked to deliver to, sorted.
func wokenSessions(gc *fakeGC) []string {
	out := []string{}
	for _, c := range gc.sessionCalls() {
		_, rest, _ := strings.Cut(c.path, "/session/")
		out = append(out, strings.TrimSuffix(rest, "/messages"))
	}
	sort.Strings(out)
	return out
}

func wantWoken(t *testing.T, gc *fakeGC, want ...string) {
	t.Helper()
	if got := strings.Join(wokenSessions(gc), ","); got != strings.Join(want, ",") {
		t.Fatalf("woken sessions = [%s], want [%s]", got, strings.Join(want, ","))
	}
}

func allReceipts(t *testing.T, h *companyHarness) []*IngressReceipt {
	t.Helper()
	list, err := h.gw.store().List()
	if err != nil {
		t.Fatalf("list receipts: %v", err)
	}
	return list
}

// ---- item 1: any channel, one session ---------------------------------------

func TestSeatChannelPersonLineWakesTheSeatsOneSession(t *testing.T) {
	for _, tc := range []struct{ name, channel, kind, text string }{
		{"public channel, untagged", seatOpenChannel, "channel", "is the report ready?"},
		{"private channel, untagged", seatOpenGroup, "group", "is the report ready?"},
		{"public channel, tagged", seatOpenChannel, "channel", "<@U0AAAAAA1> is the report ready?"},
		{"public channel, another person tagged", seatOpenChannel, "channel", "<@U0HUMAN02> is the report ready?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			ev := seatLine(tc.channel, "1700000000.004100", tc.text)
			ev.ChannelType = tc.kind
			sendSeatLine(t, h, ollieAppID, ev)
			wantWoken(t, gc, "ollie")
			// Slack redelivers what it thinks was not acknowledged.
			sendSeatLine(t, h, ollieAppID, ev)
			wantWoken(t, gc, "ollie")
			if n := gc.inboundCalls(); n != 0 {
				t.Errorf("old-path inbound calls = %d, want 0", n)
			}
		})
	}
}

// The direct-message allowlist decides who may write to a seat in private. It
// says nothing about a channel the seat was invited into, where people from
// another workspace may write too.
func TestSeatChannelIgnoresTheDirectMessageAllowlist(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	df := baseDirectoryFile()
	df.DMAllowedHumans = &[]string{"U0SOMEONE"}
	if err := os.WriteFile(h.dirPath, marshalDirectory(t, df), 0o600); err != nil {
		t.Fatalf("write directory: %v", err)
	}
	if err := h.dirStore.Load(h.dirPath); err != nil {
		t.Fatalf("directory reload: %v", err)
	}
	ev := seatLine(seatOpenChannel, "1700000000.004110", "hello from the other company")
	ev.User = "U0OUTSIDE1"
	sendSeatLine(t, h, ollieAppID, ev)
	wantWoken(t, gc, "ollie")
}

func TestSeatChannelBotLinesWakeNobody(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*slackMessageEvent)
	}{
		{"the seat's own post", func(ev *slackMessageEvent) { ev.User, ev.BotID, ev.AppID = "U0AAAAAA1", "B0AAAAAA1", ollieAppID }},
		{"another bot", func(ev *slackMessageEvent) { ev.User, ev.BotID = "U0OTHERBOT", "B0OTHERBOT" }},
		{"a bot_message with no user", func(ev *slackMessageEvent) { ev.User, ev.BotID, ev.Subtype = "", "B0OTHERBOT", "bot_message" }},
		{"another seat's post without a bot id", func(ev *slackMessageEvent) { ev.User = "U0AAAAAA2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			ev := seatLine(seatOpenChannel, "1700000000.004120", "<@U0AAAAAA1> on it")
			tc.edit(&ev)
			sendSeatLine(t, h, ollieAppID, ev)
			wantWoken(t, gc)
		})
	}
}

func TestSeatChannelJoinsAndEditsMakeNoReceipt(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	for _, subtype := range []string{"channel_join", "message_changed", "message_deleted", "channel_topic"} {
		ev := seatLine(seatOpenChannel, "1700000000.004130", "x")
		ev.Subtype = subtype
		sendSeatLine(t, h, ollieAppID, ev)
	}
	wantWoken(t, gc)
	if n := len(allReceipts(t, h)); n != 0 {
		t.Errorf("receipts = %d, want 0", n)
	}
}

// A process that stops between the acknowledgment and the delivery still owes
// the line: the next start delivers it, once.
func TestSeatChannelLineSurvivesARestart(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	apps, binds, secrets := h.gw.agentApps, h.gw.dmBindStore, h.gw.secretsDir
	for i := 0; i < cap(h.gw.cfg.dispatchSem); i++ {
		h.gw.cfg.dispatchSem <- struct{}{} // no free slot: acknowledged, not delivered
	}
	sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, "1700000000.004140", "hello"))
	wantWoken(t, gc)

	h.reopen(t, gc.server.URL, 8)
	setFixedClock(h)
	h.gw.agentApps, h.gw.dmBindStore, h.gw.secretsDir = apps, binds, secrets
	h.gw.hydrateDM = func(string, CompanyMessage) companyHydration {
		return companyHydration{ContextStatus: companyContextUnavailable}
	}
	h.openBarrier()
	for i := 0; i < 2; i++ {
		if err := h.gw.recoverPending(); err != nil {
			t.Fatalf("recoverPending: %v", err)
		}
		h.wait()
	}
	wantWoken(t, gc, "ollie")
}

// ---- item 2: the seat's copy stays on the seat's road ------------------------

func TestSeatChannelTwoSeatsEachWakeOnce(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	ev := seatLine(seatOpenChannel, "1700000000.004200", "good morning")
	for _, app := range []string{ollieAppID, rileyAppID, ollieAppID, rileyAppID} {
		sendSeatLine(t, h, app, ev)
	}
	wantWoken(t, gc, "ollie", "riley")
}

// sage's app sits in a directory room whose row does not list her. The row alone
// says who is woken there, whichever app brought the line and however often: she
// hears no line of the room, one that tags only riley least of all.
func TestSeatChannelUnlistedSeatsCopyFollowsTheRow(t *testing.T) {
	copies := map[string][]string{
		"her copy alone":               {sageAppID},
		"her copy first":               {sageAppID, switchAppID},
		"the switchboard's copy first": {switchAppID, sageAppID},
		"riley's copy first":           {rileyAppID, sageAppID, switchAppID},
		"every copy twice":             {sageAppID, switchAppID, rileyAppID, sageAppID, switchAppID, rileyAppID},
	}
	for _, line := range []struct {
		name, text string
		want       []string
	}{
		{"a tag of a listed seat", "<@U0AAAAAA2> please look", []string{"riley-main"}},
		{"no tag", "hello team", []string{"ollie-main"}},
		{"a tag of a person", "<@U0HUMAN02> please look", []string{"ollie-main"}},
		// Nobody says here that her bot is a live member of the room.
		{"a tag of herself", driftMention(sageBotUserID), nil},
	} {
		for name, apps := range copies {
			t.Run(line.name+", "+name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				for _, app := range apps {
					sendSeatLine(t, h, app, seatLine(testChannelID, "1700000000.004215", line.text))
				}
				wantWoken(t, gc, line.want...)
				if n := len(allReceipts(t, h)); n != 1 {
					t.Errorf("receipts = %d, want the room's one", n)
				}
			})
		}
	}
}

// A room whose row lists the seat decides alone when that seat wakes: never
// twice, and never where the row keeps it quiet.
func TestSeatChannelRoomMemberIsLeftToTheRoomsRow(t *testing.T) {
	for _, tc := range []struct {
		name, app, text string
		want            []string
	}{
		{"ambient member", ollieAppID, "hello team", []string{"ollie-main"}},
		{"member the row keeps quiet", rileyAppID, "hello team", []string{"ollie-main"}},
		{"tagged member", rileyAppID, "<@U0AAAAAA2> hello", []string{"riley-main"}},
	} {
		for _, seatFirst := range []bool{true, false} {
			name := tc.name + ", switchboard first"
			apps := []string{switchAppID, tc.app}
			if seatFirst {
				name = tc.name + ", seat first"
				apps = []string{tc.app, switchAppID}
			}
			t.Run(name, func(t *testing.T) {
				h, gc, _ := setupSeatChannel(t)
				for _, app := range apps {
					sendSeatLine(t, h, app, seatLine(testChannelID, "1700000000.004220", tc.text))
				}
				wantWoken(t, gc, tc.want...)
			})
		}
	}
}

// The message copy carries the tag, so the app_mention twin is dropped. With
// SLACK_APP_ID unset the mention-only lane takes every copy as the
// switchboard's: a seat's twin must not read as a tag of the switchboard.
func TestSeatChannelAppMentionIsAcknowledgedAndDropped(t *testing.T) {
	for _, channel := range []string{seatOpenChannel, testChannelID} {
		t.Run(channel, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			withMentionOnlyLane(t, h, outsiderBinding())
			h.gw.cfg.slackAppID = ""
			h.gw.cfg.companySelfBotUserID = ""
			ev := seatLine(channel, "1700000000.004230", "<@"+sageBotUserID+"> are you there?")
			ev.Type, ev.ChannelType = "app_mention", ""
			w, handled := sendSeatEvent(t, h, sageAppID, ev)
			mustOwn(t, w, handled)
			h.wait()
			wantWoken(t, gc)
			if n := len(allReceipts(t, h)); n != 0 {
				t.Errorf("receipts = %d, want 0", n)
			}
		})
	}
}

// A seat's message copy in a directory room must not run the room's
// mention-only lane either: only the switchboard's copy does.
func TestSeatChannelMessageDoesNotRunTheMentionOnlyLane(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	withMentionOnlyLane(t, h, outsiderBinding())
	var probes int32 // the row omits sage: her tag wakes her by the live member list
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{sageBotUserID: true}, true, &probes)
	h.gw.cfg.slackAppID = ""
	h.gw.cfg.companySelfBotUserID = ""
	raw, err := json.Marshal(slackMessageEvent{Type: "message", User: seatHumanUser, Channel: testChannelID,
		TS: "1700000000.004240", Text: "<@" + sageBotUserID + "> are you there?", ChannelType: "channel"})
	if err != nil {
		t.Fatal(err)
	}
	env := slackEventEnvelope{Type: "event_callback", TeamID: testTeamID, APIAppID: sageAppID, EventID: "Ev-lane", Event: raw,
		Authorizations: []slackEventAuthorization{{UserID: sageBotUserID, IsBot: true}}}
	w := httptest.NewRecorder()
	handled := h.gw.tryHandleEvent(w, httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, h.gw.agentAppsSnapshot())
	mustOwn(t, w, handled)
	h.wait()
	wantWoken(t, gc, "sage")
}

// slack-full/manifest/app.json subscribes a regular app to reactions. The
// switchboard forwards those; a seat's copy would forward each one again.
func TestSeatChannelReactionIsAcknowledgedAndDropped(t *testing.T) {
	for _, kind := range []string{"reaction_added", "reaction_removed"} {
		t.Run(kind, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			event := map[string]any{
				"type": kind, "user": seatHumanUser, "reaction": "eyes", "event_ts": "1700000000.004250",
				"item": map[string]any{"type": "message", "channel": seatOpenChannel, "ts": "1700000000.004249"},
			}
			w, handled := sendSeatEvent(t, h, ollieAppID, event)
			mustOwn(t, w, handled)
			h.wait()
			wantWoken(t, gc)
			// The switchboard's own copy keeps the road it has.
			if _, handled := sendSeatEvent(t, h, switchAppID, event); handled {
				t.Error("the switchboard's reaction copy no longer reaches the old path")
			}
		})
	}
}

// The switchboard is never a seat, even when agent_apps.json lists its app id.
func TestSeatChannelSwitchboardAppIsNeverASeat(t *testing.T) {
	h, gc, _ := setupSeatChannel(t)
	h.gw.cfg.slackAppID = ollieAppID
	ev := seatLine(seatOpenChannel, "1700000000.004260", "hello")
	ev.Type = "message"
	if _, handled := sendSeatEvent(t, h, ollieAppID, ev); handled {
		t.Fatal("the switchboard's own copy was taken for a seat's")
	}
	h.wait()
	wantWoken(t, gc)
}

// ---- item 3, the adapter's own calls: the seat's token or none ---------------

func TestSeatChannelUsesOnlyTheSeatsToken(t *testing.T) {
	h, gc, spy := setupSeatChannel(t)
	h.gw.visibleAcks = true
	sendSeatLine(t, h, sageAppID, seatLine(seatOpenChannel, "1700000000.004300", "hello"))
	wantWoken(t, gc, "sage")
	hydrate, react, _ := spy.tokens()
	if len(hydrate) != 1 || len(react) == 0 {
		t.Fatalf("context reads = %v, reaction marks = %v, want one read and some marks", hydrate, react)
	}
	for _, tok := range append(hydrate, react...) {
		if tok != "xoxb-sage" {
			t.Errorf("a Slack call used %q, want the seat's own token", tok)
		}
	}
}

func TestSeatChannelFailureReplyUsesTheSeatsToken(t *testing.T) {
	h, gc, spy := setupSeatChannel(t)
	h.gw.visibleAcks = true
	gc.respStatus = func(int) int { return http.StatusBadRequest } // a definite refusal
	sendSeatLine(t, h, sageAppID, seatLine(seatOpenChannel, "1700000000.004310", "hello"))
	_, _, reply := spy.tokens()
	if len(reply) != 1 || reply[0] != "xoxb-sage" {
		t.Fatalf("failure reply tokens = %v, want one on the seat's own token", reply)
	}
}

func TestSeatChannelMissingTokenDeliversWithoutContext(t *testing.T) {
	h, gc, spy := setupSeatChannel(t)
	h.gw.visibleAcks = true
	if err := os.Remove(filepath.Join(h.gw.secretsDir, "bot-token-sage.txt")); err != nil {
		t.Fatalf("remove token: %v", err)
	}
	before := h.gw.dmTokenMissing.Load()
	sendSeatLine(t, h, sageAppID, seatLine(seatOpenChannel, "1700000000.004320", "hello"))
	wantWoken(t, gc, "sage")
	if !strings.Contains(gc.sessionCalls()[0].body, "[channel context unavailable") {
		t.Errorf("the reminder does not say the context is missing: %q", gc.sessionCalls()[0].body)
	}
	hydrate, react, reply := spy.tokens()
	if n := len(hydrate) + len(react) + len(reply); n != 0 {
		t.Errorf("Slack calls without a seat token = %d (%v %v %v), want 0", n, hydrate, react, reply)
	}
	if h.gw.dmTokenMissing.Load() == before {
		t.Error("the missing token was not counted")
	}
}

// ---- item 4, the turn the answer is routed by --------------------------------

// A channel answer goes into the line's thread. The reminder says where the
// line was written, and does not call a channel line a private message.
func TestSeatChannelReminderNamesTheChannelAndTheThread(t *testing.T) {
	for _, tc := range []struct{ name, thread, wantRoot string }{
		{"top-level line", "", "1700000000.004400"},
		{"line in a thread", "1700000000.004001", "1700000000.004001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, _ := setupSeatChannel(t)
			h.gw.now = func() time.Time { return time.Unix(1700000100, 0) }
			ev := seatLine(seatOpenChannel, "1700000000.004400", "hello")
			ev.ThreadTS = tc.thread
			sendSeatLine(t, h, ollieAppID, ev)
			wantWoken(t, gc, "ollie")
			body := gc.sessionCalls()[0].body
			for _, want := range []string{seatOpenChannel, tc.wantRoot, companyReminderTrustLine, companySurfaceSeatChannel.note, "--turn-ref gct-"} {
				if !strings.Contains(body, want) {
					t.Errorf("reminder lacks %q: %q", want, body)
				}
			}
			if strings.Contains(body, "direct message") {
				t.Errorf("reminder calls a channel line a direct message: %q", body)
			}
		})
	}
}

func TestSeatChannelHealthzCountsOnlyOnceASeatHears(t *testing.T) {
	h, _, _ := setupSeatChannel(t)
	h.gw.sweepOnce()
	if d := h.gw.healthzDetail(); strings.Contains(d, "seat_channel") {
		t.Errorf("healthz names seat channels before any seat heard one: %q", d)
	}
	sendSeatLine(t, h, ollieAppID, seatLine(seatOpenChannel, "1700000000.004500", "hello"))
	sendSeatLine(t, h, rileyAppID, seatLine(testChannelID, "1700000000.004501", "hello"))
	h.gw.sweepOnce()
	h.wait()
	d := h.gw.healthzDetail()
	for _, want := range []string{"company_seat_channel_receipts_delivered=1\n", "company_seat_channel_receipts_failed=0\n"} {
		if !strings.Contains(d, want) {
			t.Errorf("healthz lacks %q: %q", want, d)
		}
	}
}

// ---- a seat's copy writes inside the receipt folder only ---------------------

// filesUnder reads every file under root but those of the named folders in it.
func filesUnder(t *testing.T, root string, but ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains(but, p) {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The body of a seat's line is kept in a file named after the line's team,
// channel and time, all from Slack's event. A body whose receipt is gone is
// replaced there. Neither write may leave the folder, whatever the event says.
func TestSeatChannelBodyFileStaysInItsFolder(t *testing.T) {
	for _, tc := range []struct{ name, team, channel, ts string }{
		{"plain", testTeamID, seatOpenChannel, "1700000000.008000"},
		{"channel climbs", testTeamID, "../../../victim", "1700000000.008000"},
		{"channel is absolute", testTeamID, "ROOT/victim", "1700000000.008000"},
		{"time climbs", testTeamID, seatOpenChannel, "../../../victim"},
		{"time is absolute", testTeamID, seatOpenChannel, "ROOT/victim"},
		{"team climbs", "../../../victim", seatOpenChannel, "1700000000.008000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := setupSeatChannel(t)
			root := filepath.Dir(h.ingressDir)
			channel, ts := strings.ReplaceAll(tc.channel, "ROOT", root), strings.ReplaceAll(tc.ts, "ROOT", root)
			// Folders a climbing name could step through, were it used raw.
			for _, step := range []string{"in-" + testTeamID + "-..", "in-" + testTeamID + "-" + seatOpenChannel + "-..", "in-.."} {
				if err := os.MkdirAll(filepath.Join(h.ingressDir, "bodies", step), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			outside := func() map[string]string { return filesUnder(t, root, h.ingressDir, h.turnsDir, h.locksDir) }
			before := outside()
			send := func(text string) {
				ev := seatLine(channel, ts, text)
				ev.Type = "message"
				raw, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				env := slackEventEnvelope{Type: "event_callback", TeamID: tc.team, APIAppID: ollieAppID, EventID: "Ev-" + text, Event: raw}
				h.gw.tryHandleEvent(w, httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, h.gw.agentAppsSnapshot())
				h.wait()
				if after := outside(); !maps.Equal(before, after) {
					t.Fatalf("files outside the receipt folder changed:\nbefore %v\nafter  %v", before, after)
				}
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
			}
			send("first")
			receipts := allReceipts(t, h)
			if len(receipts) != 1 {
				t.Fatalf("%d receipts, want 1", len(receipts))
			}
			if err := os.Remove(h.gw.store().pathForID(receipts[0].ID)); err != nil {
				t.Fatal(err)
			}
			send("second") // the body is there, its receipt is not: replaced
			bodies := filesUnder(t, filepath.Join(h.ingressDir, "bodies"))
			if len(bodies) != 1 {
				t.Fatalf("%d body files, want the one replaced", len(bodies))
			}
			for path, body := range bodies {
				if !strings.Contains(body, "second") {
					t.Errorf("%s was not replaced: %s", path, body)
				}
			}
		})
	}
}
