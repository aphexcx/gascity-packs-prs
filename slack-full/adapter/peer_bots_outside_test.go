package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A bot of another company in a room shared with it (Slack Connect).
// bots.info answers bot_not_found for it, because its app is not installed in
// this workspace, so nothing but the event says who wrote. Such a post is
// admitted only when one peer_bots.json entry names its app_id and its bot_id
// (or bot_user_id), and only under the hourly cap.

const (
	outsideTestChannel = "C0SHARED01"
	outsideTestApp     = "A0OUTSIDE1"
	outsideTestBot     = "B0OUTSIDE1"
	outsideTestUser    = "U0OUTSIDE1"
	outsideTestOwnApp  = "A0OWNAPP01"
	outsideTestLabel   = "partner-assistant"
	outsideTestWords   = "the partner's words"
)

// outsideTestList is a peer_bots.json of one entry with the given ids.
func outsideTestList(ids string) string {
	return fmt.Sprintf(`{"peers": [{"label": %q, %s}]}`, outsideTestLabel, ids)
}

const (
	outsideTestIDsAppBot  = `"app_id": "A0OUTSIDE1", "bot_id": "B0OUTSIDE1"`
	outsideTestIDsAppUser = `"app_id": "A0OUTSIDE1", "bot_user_id": "U0OUTSIDE1"`
	outsideTestIDsAll     = `"app_id": "A0OUTSIDE1", "bot_id": "B0OUTSIDE1", "bot_user_id": "U0OUTSIDE1"`
)

// outsidePost is a line as Slack sends it to this workspace's app: the ids at
// the top level and again in bot_profile, and the envelope's shared-room flag.
type outsidePost struct {
	event  map[string]any
	shared bool
	apiApp string
	own    string
}

func newOutsidePost(eventType, ts, text string) *outsidePost {
	return &outsidePost{
		event: map[string]any{
			"type": eventType, "channel": outsideTestChannel, "channel_type": "group", "ts": ts, "text": text,
			"user": outsideTestUser, "bot_id": outsideTestBot, "app_id": outsideTestApp,
			"bot_profile": map[string]any{"id": outsideTestBot, "app_id": outsideTestApp, "user_id": outsideTestUser, "name": "Partner"},
		},
		shared: true, apiApp: outsideTestOwnApp, own: peerTestOwnBotUserID,
	}
}

func (p *outsidePost) profile() map[string]any { return p.event["bot_profile"].(map[string]any) }

func (p *outsidePost) deliver(t *testing.T, cfg config, eventID string) {
	t.Helper()
	raw, err := json.Marshal(p.event)
	if err != nil {
		t.Fatal(err)
	}
	env := slackEventEnvelope{Type: "event_callback", EventID: eventID, APIAppID: p.apiApp, Event: raw, IsExtSharedChannel: p.shared}
	if p.own != "" {
		env.Authorizations = []slackEventAuthorization{{UserID: p.own, IsBot: true}}
	}
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
}

// outsideHarness is an adapter whose bots.info knows no such bot.
type outsideHarness struct {
	cfg     config
	capture *inboundCapture
	alarms  *botTagAlarmCapture
	now     time.Time
}

func newOutsideHarness(t *testing.T, list string, perHour int) *outsideHarness {
	t.Helper()
	h := &outsideHarness{capture: &inboundCapture{}, alarms: &botTagAlarmCapture{}, now: time.Unix(1_700_000_000, 0)}
	gcStub := httptest.NewServer(h.capture.handler())
	t.Cleanup(gcStub.Close)
	h.cfg = peerTestConfig(gcStub.URL, newTestPeerBotsRegistry(t, list), &stubAuthorResolver{outcome: botResolveUnknown})
	h.cfg.slackAppID = outsideTestOwnApp
	h.cfg.deliveredIDs = newDeliveredIDs()
	h.cfg.peerBotTags = newPeerBotTags(perHour, h.alarms.send)
	h.cfg.peerBotTags.now = func() time.Time { return h.now }
	return h
}

// Listed with both ids, unknown to bots.info, in a shared room: one inbound,
// under the list's label. The app_mention twin and a second copy of the event
// add nothing.
func TestPeerBot_OutsideCompanyBotListedWithBothIDsIsDeliveredOnce(t *testing.T) {
	noUser := func(p *outsidePost) { delete(p.event, "user"); p.event["subtype"] = "bot_message" }
	for _, tc := range []struct {
		name, ids string
		shape     func(*outsidePost)
		wantActor string
	}{
		{"app and bot", outsideTestIDsAppBot, nil, outsideTestUser},
		{"app and bot user", outsideTestIDsAppUser, nil, outsideTestUser},
		{"all three", outsideTestIDsAll, nil, outsideTestUser},
		{"no top-level user", outsideTestIDsAll, noUser, outsideTestUser},
		{"no top-level user, listed by app and bot user", outsideTestIDsAppUser, noUser, outsideTestUser},
		{"app id in bot_profile only", outsideTestIDsAll, func(p *outsidePost) { delete(p.event, "app_id") }, outsideTestUser},
		{"no bot_profile", outsideTestIDsAll, func(p *outsidePost) { delete(p.event, "bot_profile") }, outsideTestUser},
		{"no user anywhere", outsideTestIDsAppBot, func(p *outsidePost) { noUser(p); delete(p.event, "bot_profile") }, outsideTestBot},
		{"no user anywhere, all three listed", outsideTestIDsAll, func(p *outsidePost) { noUser(p); delete(p.event, "bot_profile") }, outsideTestBot},
		{"a file share", outsideTestIDsAll, func(p *outsidePost) { p.event["subtype"] = "file_share"; delete(p.event, "app_id") }, outsideTestUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			h := newOutsideHarness(t, outsideTestList(tc.ids), defaultUnlistedBotTagsPerHour)
			for i, eventType := range []string{"message", "app_mention", "message"} {
				p := newOutsidePost(eventType, "100.2", tagOfOurBot(outsideTestWords))
				if tc.shape != nil {
					tc.shape(p)
				}
				p.deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
			}
			got := h.capture.snapshot()
			if len(got) != 1 {
				t.Fatalf("%d inbounds, want 1:\n%s", len(got), logs)
			}
			if m := got[0]; !m.Actor.IsBot || m.Actor.DisplayName != outsideTestLabel || m.Actor.ID != tc.wantActor || !strings.Contains(m.Text, outsideTestWords) {
				t.Errorf("inbound = %+v", m)
			}
			if strings.Contains(got[0].Text, unlistedBotTagMarker) {
				t.Errorf("a listed bot is marked as one outside peer_bots.json:\n%s", got[0].Text)
			}
			if a := h.alarms.snapshot(); len(a) != 0 {
				t.Errorf("a delivered line raised %d alarm(s)", len(a))
			}
		})
	}
}

// Every other shape is dropped, leaves one line a bot an hour that names the
// reason and the ids the event declared, and never the text.
func TestPeerBot_OutsideCompanyBotDrops(t *testing.T) {
	otherPeer := `{"peers": [{"label": "someone else", "app_id": "A0ELSE0001", "bot_id": "B0ELSE0001"}]}`
	all := outsideTestList(outsideTestIDsAll)
	for _, tc := range []struct {
		name, list string
		shape      func(*outsidePost)
		config     func(*testing.T, *outsideHarness)
		want       string
	}{
		{name: "a room of our own", list: all, shape: func(p *outsidePost) { p.shared = false }, want: "unknown to this workspace"},
		{name: "unlisted", list: otherPeer, want: "unlisted bot of another company"},
		{name: "no list at all", list: `{"peers": []}`, want: "unlisted bot of another company"},
		{name: "app id only", list: outsideTestList(`"app_id": "A0OUTSIDE1"`), want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "bot id only", list: outsideTestList(`"bot_id": "B0OUTSIDE1"`), want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "bot user id only", list: outsideTestList(`"bot_user_id": "U0OUTSIDE1"`), want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "bot and bot user, no app", list: outsideTestList(`"bot_id": "B0OUTSIDE1", "bot_user_id": "U0OUTSIDE1"`), want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "two entries with one id each", list: `{"peers": [{"label": "one", "app_id": "A0OUTSIDE1"}, {"label": "two", "bot_id": "B0OUTSIDE1"}]}`, want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "the event declares no app id", list: all, shape: func(p *outsidePost) { delete(p.event, "app_id"); delete(p.profile(), "app_id") }, want: "not matched by app_id and bot_id or bot_user_id"},
		{name: "the entry's bot id differs", list: outsideTestList(`"app_id": "A0OUTSIDE1", "bot_id": "B0STALE001"`), want: "contradicted"},
		{name: "the entry's bot user differs", list: outsideTestList(`"app_id": "A0OUTSIDE1", "bot_id": "B0OUTSIDE1", "bot_user_id": "U0STALE001"`), want: "contradicted"},
		{name: "the entry's app differs", list: outsideTestList(`"app_id": "A0STALE001", "bot_id": "B0OUTSIDE1", "bot_user_id": "U0OUTSIDE1"`), want: "contradicted"},
		{name: "two app ids", list: all, shape: func(p *outsidePost) { p.profile()["app_id"] = "A0ELSE0001" }, want: "contradicted"},
		{name: "two bot ids", list: all, shape: func(p *outsidePost) { p.profile()["id"] = "B0ELSE0001" }, want: "contradicted"},
		{name: "a person dressed as the bot", list: outsideTestList(outsideTestIDsAppBot), shape: func(p *outsidePost) { p.event["user"] = "U0PERSON01" }, want: "contradicted"},
		{name: "a person dressed as the bot, no profile user", list: outsideTestList(outsideTestIDsAppBot),
			shape: func(p *outsidePost) { p.event["user"] = "U0PERSON01"; delete(p.profile(), "user_id") }, want: "names a user"},
		{name: "a person dressed as the bot, all three listed", list: all,
			shape: func(p *outsidePost) { p.event["user"] = "U0PERSON01"; delete(p.event, "bot_profile") }, want: "contradicted"},
		{name: "our own app listed by mistake", list: outsideTestList(`"app_id": "A0OWNAPP01", "bot_id": "B0OUTSIDE1"`),
			shape: func(p *outsidePost) { p.event["app_id"] = outsideTestOwnApp; p.profile()["app_id"] = outsideTestOwnApp }, want: "own post"},
		{name: "our own app in bot_profile only", list: all,
			shape: func(p *outsidePost) { p.profile()["app_id"] = outsideTestOwnApp }, want: "contradicted"},
		{name: "the receiving app's own post", list: all,
			shape: func(p *outsidePost) { p.apiApp = outsideTestApp }, want: "own post"},
		{name: "our own bot user listed by mistake", list: outsideTestList(`"app_id": "A0OUTSIDE1", "bot_user_id": "U0SELFBOT"`),
			shape: func(p *outsidePost) {
				p.event["user"] = peerTestOwnBotUserID
				p.profile()["user_id"] = peerTestOwnBotUserID
			}, want: "own post"},
		{name: "our own bot user in bot_profile only", list: outsideTestList(`"app_id": "A0OUTSIDE1", "bot_user_id": "U0SELFBOT"`),
			shape: func(p *outsidePost) { delete(p.event, "user"); p.profile()["user_id"] = peerTestOwnBotUserID }, want: "own post"},
		{name: "a directory agent's app listed by mistake", list: outsideTestList(`"app_id": "` + seatTestBoxesAppID + `", "bot_id": "B0OUTSIDE1"`),
			shape: func(p *outsidePost) {
				p.event["app_id"] = seatTestBoxesAppID
				p.profile()["app_id"] = seatTestBoxesAppID
			}, config: withOutsideTestDirectory, want: "own post"},
		{name: "a directory agent's bot user in bot_profile only", list: outsideTestList(`"app_id": "A0OUTSIDE1", "bot_user_id": "` + seatTestBoxesBotUser + `"`),
			shape: func(p *outsidePost) { delete(p.event, "user"); p.profile()["user_id"] = seatTestBoxesBotUser }, config: withOutsideTestDirectory, want: "own post"},
		{name: "a bot deleted from this workspace", list: all,
			config: func(_ *testing.T, h *outsideHarness) {
				h.cfg.peerAuthors = &stubAuthorResolver{info: companyBotInfo{Deleted: true}, outcome: botResolveUnknown}
			}, want: "deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			h := newOutsideHarness(t, tc.list, defaultUnlistedBotTagsPerHour)
			if tc.config != nil {
				tc.config(t, h)
			}
			for i := 0; i < 2; i++ {
				p := newOutsidePost("message", fmt.Sprintf("100.%d", i), outsideTestWords)
				if tc.shape != nil {
					tc.shape(p)
				}
				p.deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
			}
			if n := len(h.capture.snapshot()); n != 0 {
				t.Fatalf("%d inbounds, want 0", n)
			}
			if n := h.cfg.peerContext.count(outsideTestChannel); n != 0 {
				t.Fatalf("%d lines held for a later delivery, want 0", n)
			}
			got := logs.String()
			if countLines(got, "peer-bot: ") != 1 || countLines(got, tc.want) != 1 {
				t.Errorf("want one line naming %q:\n%s", tc.want, got)
			}
			for _, field := range []string{`chan="C0SHARED01"`, `ts="100.0"`, `bot_id="B0OUTSIDE1"`, "app_id=", "bot_user_id=", "dropped"} {
				if !strings.Contains(got, field) {
					t.Errorf("the line lacks %s:\n%s", field, got)
				}
			}
			if strings.Contains(got, outsideTestWords) {
				t.Errorf("the line carries the message text:\n%s", got)
			}
		})
	}
}

func withOutsideTestDirectory(t *testing.T, h *outsideHarness) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "company_directory.json")
	if err := os.WriteFile(path, marshalDirectory(t, standardSeatDirectory()), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &companyDirectoryStore{}
	if err := store.Load(path); err != nil {
		t.Fatal(err)
	}
	h.cfg.companyGateway = newCompanyGateway(h.cfg, store, &companyBindingsStore{}, nil)
}

// With no identity of our own to compare, nothing proves the author is not us.
func TestPeerBot_OutsideCompanyBotNotProvenNotSelfIsDropped(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll), defaultUnlistedBotTagsPerHour)
	h.cfg.slackAppID = ""
	p := newOutsidePost("message", "100.1", outsideTestWords)
	p.apiApp, p.own = "", ""
	p.deliver(t, h.cfg, "Ev1")
	if n := len(h.capture.snapshot()); n != 0 {
		t.Fatalf("%d inbounds, want 0", n)
	}
	if countLines(logs.String(), "cannot prove bot_id="+outsideTestBot+" is not self") != 1 {
		t.Errorf("no line for the unproven author:\n%s", logs)
	}
}

// bots.info not answering is not "unknown": the post is dropped, with a line,
// however the bot is listed.
func TestPeerBot_OutsideCompanyBotTransientFailureStaysDropped(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll), defaultUnlistedBotTagsPerHour)
	h.cfg.peerAuthors = &stubAuthorResolver{outcome: botResolveTransient}
	newOutsidePost("message", "100.1", outsideTestWords).deliver(t, h.cfg, "Ev1")
	if n := len(h.capture.snapshot()); n != 0 {
		t.Fatalf("%d inbounds, want 0", n)
	}
	if countLines(logs.String(), "transient failure for bot_id="+outsideTestBot) != 1 {
		t.Errorf("no line for the transient failure:\n%s", logs)
	}
}

// Two assistants that hear each other's every line must not answer each other
// without end: each line of an outside bot, tag or not, takes one place of the
// hourly cap. Over it the line is held for the channel's next delivery and
// wakes nobody.
func TestPeerBot_OutsideCompanyBotLinesCountAgainstTheHourlyCap(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll+`, "lines_per_hour": 2`), defaultUnlistedBotTagsPerHour)
	send := func(n int, text string) {
		t.Helper()
		newOutsidePost("message", fmt.Sprintf("100.%d", n), text).deliver(t, h.cfg, fmt.Sprintf("Ev%d", n))
	}
	send(1, "first")
	send(2, tagOfOurBot("second"))
	send(3, "third")
	send(4, "fourth")
	send(5, tagOfOurBot("fifth"))

	if n := len(h.capture.snapshot()); n != 2 {
		t.Fatalf("%d inbounds, want the cap of 2", n)
	}
	if n := h.cfg.peerContext.count(outsideTestChannel); n != 3 {
		t.Fatalf("%d lines held, want 3", n)
	}
	got := logs.String()
	if n := countLines(got, "bot of another company over the hourly cap"); n != 1 {
		t.Errorf("held untagged lines logged %d times, want one an hour:\n%s", n, got)
	}
	if n := countLines(got, "tag of our bot user held over the hourly cap"); n != 1 {
		t.Errorf("the held tag logged %d times, want 1:\n%s", n, got)
	}
	if a := h.alarms.snapshot(); len(a) != 1 || a[0].BotID != outsideTestBot || a[0].Admitted != 2 || a[0].Cap != 2 {
		t.Errorf("alarms = %+v, want one for the held tag with the cap's count", a)
	}

	h.now = h.now.Add(time.Hour)
	send(6, "sixth")
	inbounds := h.capture.snapshot()
	if len(inbounds) != 3 {
		t.Fatalf("%d inbounds after the hour, want 3", len(inbounds))
	}
	for _, words := range []string{"third", "fourth", "fifth", "sixth"} {
		if !strings.Contains(inbounds[2].Text, words) {
			t.Errorf("the next delivery lacks %q:\n%s", words, inbounds[2].Text)
		}
	}
}

// The two caps are apart: a listed bot of another company is heard as often
// as its own entry says, whatever unlisted bots may do, and the other way
// round.
func TestPeerBot_OutsideCompanyBotCapIsItsOwnSetting(t *testing.T) {
	outside := &stubAuthorResolver{outcome: botResolveUnknown}
	known := &stubAuthorResolver{info: companyBotInfo{UserID: outsideTestUser, AppID: outsideTestApp}, outcome: botResolveOK}
	for _, tc := range []struct {
		name, list  string
		author      companyAuthorResolver
		unlistedCap int
		want        int
	}{
		{"the default, unlisted tags off", outsideTestList(outsideTestIDsAll), outside, 0, defaultOutsideBotLinesPerHour},
		{"the default, unlisted tags raised", outsideTestList(outsideTestIDsAll), outside, 50, defaultOutsideBotLinesPerHour},
		{"raised for this bot", outsideTestList(outsideTestIDsAll + `, "lines_per_hour": 9`), outside, 6, 9},
		{"none for this bot", outsideTestList(outsideTestIDsAll + `, "lines_per_hour": 0`), outside, 6, 0},
		{"an unlisted bot beside a raised entry", `{"peers": [{"label": "else", "app_id": "A0ELSE0001", "bot_id": "B0ELSE0001", "lines_per_hour": 50}]}`, known, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			h := newOutsideHarness(t, tc.list, tc.unlistedCap)
			h.cfg.peerAuthors = tc.author
			for i := 0; i < 12; i++ {
				newOutsidePost("message", fmt.Sprintf("100.%02d", i), tagOfOurBot("hello")).deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
			}
			if n := len(h.capture.snapshot()); n != tc.want {
				t.Fatalf("%d of 12 lines delivered, want %d", n, tc.want)
			}
		})
	}
}

// Two of our apps receive one line. The copy that does not see the tag comes
// first and is held over the cap; the tagged copy still leaves the tag's line
// and alarm, and owes the room's mention-only sessions their copy.
func TestPeerBot_OutsideCompanyBotTagHeldFromAnUntaggedCopyIsNotSilent(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll+`, "lines_per_hour": 0`), defaultUnlistedBotTagsPerHour)
	reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mo.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Set(outsideTestChannel, mentionOnlyBinding{SessionID: "s-1", SessionName: "helper", Handle: "helper"}); err != nil {
		t.Fatal(err)
	}
	h.cfg.mentionOnly = reg
	other := newOutsidePost("message", "100.1", tagOfOurBot("please look"))
	other.apiApp, other.own = "A0OWNAPP02", "U0OWNBOT02"
	other.deliver(t, h.cfg, "Ev1")
	newOutsidePost("message", "100.1", tagOfOurBot("please look")).deliver(t, h.cfg, "Ev2")

	if n := len(h.capture.snapshot()); n != 0 {
		t.Fatalf("%d inbounds, want 0", n)
	}
	if n := h.cfg.peerContext.count(outsideTestChannel); n != 1 {
		t.Errorf("%d lines held, want 1", n)
	}
	if n := countLines(logs.String(), "tag of our bot user held over the hourly cap"); n != 1 {
		t.Errorf("the held tag logged %d times, want 1:\n%s", n, logs)
	}
	if n := len(h.alarms.snapshot()); n != 1 {
		t.Errorf("%d alarms, want 1", n)
	}
	if n := len(h.cfg.peerBotTags.takeHeldForSessions(outsideTestChannel)); n != 1 {
		t.Errorf("%d tags held for the mention-only session, want 1", n)
	}
}

// A bot this workspace knows is a listed peer as before: no cap.
func TestPeerBot_KnownListedPeerIsNotCapped(t *testing.T) {
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll+`, "lines_per_hour": 1`), 1)
	h.cfg.peerAuthors = &stubAuthorResolver{info: companyBotInfo{UserID: outsideTestUser, AppID: outsideTestApp}, outcome: botResolveOK}
	for i := 0; i < 3; i++ {
		newOutsidePost("message", fmt.Sprintf("100.%d", i), "hello").deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
	}
	if n := len(h.capture.snapshot()); n != 3 {
		t.Fatalf("%d inbounds, want 3", n)
	}
}

// A dropped tag keeps its own line and alarm, and the hourly line gives the
// ids an operator needs for the list.
func TestPeerBot_OutsideCompanyBotDroppedTagNamesTheIDs(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, `{"peers": []}`, defaultUnlistedBotTagsPerHour)
	for i := 0; i < 2; i++ {
		newOutsidePost("message", fmt.Sprintf("100.%d", i), tagOfOurBot("hello")).deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
	}
	if n := len(h.capture.snapshot()); n != 0 {
		t.Fatalf("%d inbounds, want 0", n)
	}
	got := logs.String()
	if n := countLines(got, "tag of our bot user dropped (unlisted bot of another company)"); n != 2 {
		t.Errorf("dropped tags logged %d times, want 2:\n%s", n, got)
	}
	ids := `bot_id="B0OUTSIDE1" app_id="A0OUTSIDE1" bot_user_id="U0OUTSIDE1"`
	if n := countLines(got, ids); n != 1 {
		t.Errorf("the ids to list are named %d times, want once an hour:\n%s", n, got)
	}
	if a := h.alarms.snapshot(); len(a) != 1 {
		t.Errorf("%d alarms, want 1", len(a))
	}
}

// The road starts at Slack's own answer: bot_not_found opens it, a bot
// deleted from this workspace does not.
func TestPeerBot_OutsideCompanyBotThroughBotsInfo(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		want         int
	}{
		{"not found", `{"ok": false, "error": "bot_not_found"}`, 1},
		{"deleted here", `{"ok": true, "bot": {"id": "B0OUTSIDE1", "app_id": "A0OUTSIDE1", "user_id": "U0OUTSIDE1", "deleted": true}}`, 0},
		{"our token fails", `{"ok": false, "error": "invalid_auth"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.answer))
			}))
			t.Cleanup(slack.Close)
			prev := slackAPIBase
			slackAPIBase = slack.URL
			t.Cleanup(func() { slackAPIBase = prev })
			h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll), defaultUnlistedBotTagsPerHour)
			h.cfg.peerAuthors = newBotInfoResolver("xoxb-test")
			// Twice: the cached answer must decide like the fresh one.
			for i := 0; i < 2; i++ {
				newOutsidePost("message", fmt.Sprintf("100.%d", i), "hello").deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
			}
			if n := len(h.capture.snapshot()); n != 2*tc.want {
				t.Fatalf("%d inbounds, want %d", n, 2*tc.want)
			}
		})
	}
}

// Every drop on the bot road leaves its line, the ones that were silent too.
func TestPeerBot_NoSilentDrop(t *testing.T) {
	known := &stubAuthorResolver{info: companyBotInfo{UserID: outsideTestUser, AppID: outsideTestApp}, outcome: botResolveOK}
	for _, tc := range []struct {
		name  string
		shape func(*outsidePost)
		auth  companyAuthorResolver
		want  string
	}{
		{"own app", func(p *outsidePost) { p.event["app_id"] = outsideTestOwnApp }, known, "own post"},
		{"own app by resolution", func(p *outsidePost) { delete(p.event, "app_id"); delete(p.event, "bot_profile") },
			&stubAuthorResolver{info: companyBotInfo{AppID: outsideTestOwnApp}, outcome: botResolveOK}, "own post"},
		{"own bot user by resolution", func(p *outsidePost) {},
			&stubAuthorResolver{info: companyBotInfo{AppID: outsideTestApp, UserID: peerTestOwnBotUserID}, outcome: botResolveOK}, "own post"},
		{"no text", func(p *outsidePost) { p.event["text"] = " " }, known, "no text or file"},
		{"no timestamp", func(p *outsidePost) { delete(p.event, "ts") }, known, "incomplete event"},
		{"no bot id", func(p *outsidePost) { delete(p.event, "bot_id"); p.event["subtype"] = "bot_message" }, known, "author cannot be resolved"},
		{"no resolver", func(p *outsidePost) {}, nil, "author cannot be resolved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll), defaultUnlistedBotTagsPerHour)
			h.cfg.peerAuthors = tc.auth
			for i := 0; i < 2; i++ {
				p := newOutsidePost("message", "100.1", outsideTestWords)
				tc.shape(p)
				p.deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
			}
			if n := len(h.capture.snapshot()); n != 0 {
				t.Fatalf("%d inbounds, want 0", n)
			}
			if got := logs.String(); countLines(got, "peer-bot: "+tc.want) != 1 {
				t.Errorf("want one line an hour naming %q:\n%s", tc.want, got)
			}
		})
	}
}

// A second reason inside the hour is a second line: an operator who fixes the
// list and tries again sees why the next post is still dropped.
func TestPeerBot_AnotherReasonInsideTheHourIsLogged(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, `{"peers": []}`, defaultUnlistedBotTagsPerHour)
	newOutsidePost("message", "100.1", "hello").deliver(t, h.cfg, "Ev1")
	h.cfg.peerBots.Commit(&peerBotsSnapshot{peers: []peerBotEntry{{Label: outsideTestLabel, AppID: outsideTestApp}}})
	newOutsidePost("message", "100.2", "hello").deliver(t, h.cfg, "Ev2")
	got := logs.String()
	if countLines(got, "unlisted bot of another company") != 1 || countLines(got, "not matched by app_id and bot_id or bot_user_id") != 1 {
		t.Fatalf("want one line for each reason:\n%s", got)
	}
}

// Two bots whose posts carry no bot id are two bots in the log too.
func TestPeerBot_DropsWithoutBotIDAreToldApart(t *testing.T) {
	logs := captureLogs(t)
	h := newOutsideHarness(t, `{"peers": []}`, defaultUnlistedBotTagsPerHour)
	for i, app := range []string{"A0OUTSIDE1", "A0OUTSIDE2", "A0OUTSIDE1"} {
		p := newOutsidePost("message", fmt.Sprintf("100.%d", i), "hello")
		delete(p.event, "bot_id")
		delete(p.event, "user")
		p.event["subtype"], p.event["app_id"] = "bot_message", app
		p.deliver(t, h.cfg, fmt.Sprintf("Ev%d", i))
	}
	got := logs.String()
	if countLines(got, `app_id="A0OUTSIDE1"`) != 1 || countLines(got, `app_id="A0OUTSIDE2"`) != 1 {
		t.Fatalf("want one line for each app:\n%s", got)
	}
}

// The alarm mail's advice is right for a bot that is listed and over the cap.
func TestPeerBot_OutsideCompanyBotAlarmNamesTheCap(t *testing.T) {
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll+`, "lines_per_hour": 0`), defaultUnlistedBotTagsPerHour)
	newOutsidePost("message", "100.1", tagOfOurBot("hello")).deliver(t, h.cfg, "Ev1")
	alarms := h.alarms.snapshot()
	if len(alarms) != 1 {
		t.Fatalf("%d alarms, want 1", len(alarms))
	}
	_, body := botTagAlarmText(alarms[0])
	for _, want := range []string{
		"held over the hourly cap",
		"lines of this bot admitted under its hourly cap in the last hour: 0 of 0",
		"It keeps a cap when listed: lines_per_hour in its entry",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the mail lacks %q:\n%s", want, body)
		}
	}
}

// outsideLane is a room with a mention-only session, received by two of our
// apps: the switchboard, whose bot user is tagged, and a second app that does
// not know the tag is ours.
type outsideLane struct {
	cfg    config
	gc     *laneGCStub
	alarms *botTagAlarmCapture
	mu     sync.Mutex
	now    time.Time
}

func newOutsideLane(t *testing.T, perHour int) *outsideLane {
	t.Helper()
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	l := &outsideLane{gc: &laneGCStub{}, alarms: &botTagAlarmCapture{}, now: time.Unix(1_700_000_000, 0)}
	gcSrv := httptest.NewServer(l.gc.handler())
	t.Cleanup(gcSrv.Close)
	l.cfg = laneTestConfig(t, gcSrv.URL, l.alarms)
	l.cfg.slackAppID = outsideTestOwnApp
	l.cfg.peerAuthors = &stubAuthorResolver{outcome: botResolveUnknown}
	l.cfg.peerBots = newTestPeerBotsRegistry(t, outsideTestList(fmt.Sprintf(`%s, "lines_per_hour": %d`, outsideTestIDsAll, perHour)))
	l.cfg.peerBotTags.now = func() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.now }
	return l
}

func (l *outsideLane) advance(d time.Duration) { l.mu.Lock(); l.now = l.now.Add(d); l.mu.Unlock() }

// secondApp and switchboard deliver that app's copy of the tag at ts.
func (l *outsideLane) secondApp(t *testing.T, ts, words string) {
	t.Helper()
	p := newOutsidePost("message", ts, tagOfOurBot(words))
	p.event["channel"], p.apiApp, p.own = "C1", "A0OWNAPP02", "U0OWNBOT02"
	p.deliver(t, l.cfg, "Ev-second-"+ts)
	awaitLane(t, l.cfg)
}

func (l *outsideLane) switchboard(t *testing.T, ts, words string) {
	t.Helper()
	p := newOutsidePost("message", ts, tagOfOurBot(words))
	p.event["channel"] = "C1"
	p.deliver(t, l.cfg, "Ev-switchboard-"+ts)
	awaitLane(t, l.cfg)
}

// A tag held over the cap rides a person's message in the channel between the
// two apps' copies. The mention-only session never sees that channel copy:
// the tag stays owed to it, with its line and its alarm, once, whichever
// app's copy came first.
func TestPeerBot_OutsideCompanyBotTagThatRodeTheChannelIsStillOwed(t *testing.T) {
	for _, secondAppFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("second app first=%t", secondAppFirst), func(t *testing.T) {
			logs := captureLogs(t)
			l := newOutsideLane(t, 0)
			first, second := l.switchboard, l.secondApp
			if secondAppFirst {
				first, second = second, first
			}
			first(t, "300.000001", "held words")
			processSlackEvent(l.cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, humanEnvelope(t, "Ev-human", "C1", "300.000002", "a person writes"), func() {})
			awaitLane(t, l.cfg)
			if n := l.cfg.peerContext.count("C1"); n != 0 {
				t.Fatalf("%d lines still held, want the line to have ridden the person's message", n)
			}
			second(t, "300.000001", "held words")
			l.switchboard(t, "300.000001", "held words")

			if n := countLines(logs.String(), "tag of our bot user held over the hourly cap"); n != 1 {
				t.Errorf("the tag logged %d times, want 1", n)
			}
			if n := len(l.alarms.snapshot()); n != 1 {
				t.Errorf("%d alarms, want 1", n)
			}
			if held := l.cfg.peerBotTags.takeHeldForSessions("C1"); len(held) != 1 || held[0].item.TS != "300.000001" {
				t.Errorf("held for the mention-only session = %+v, want the one tag", held)
			}
		})
	}
}

// A tag held over the cap rides the session's next tag, whichever app's copy
// of that next tag comes first.
func TestPeerBot_HeldTagRidesTheNextTagWhicheverCopyIsFirst(t *testing.T) {
	for _, secondAppFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("second app first=%t", secondAppFirst), func(t *testing.T) {
			l := newOutsideLane(t, 1)
			both := func(ts, words string) {
				if secondAppFirst {
					l.secondApp(t, ts, words)
					l.switchboard(t, ts, words)
				} else {
					l.switchboard(t, ts, words)
					l.secondApp(t, ts, words)
				}
			}
			both("300.000001", "first words")
			l.advance(time.Minute)
			both("300.000002", "held words")
			l.advance(time.Hour)
			both("300.000003", "next words")

			posts, _ := l.gc.snapshot()
			if len(posts) != 2 {
				t.Fatalf("%d injections, want 2: one for each admitted tag", len(posts))
			}
			for _, want := range []string{"held words", "next words"} {
				if n := strings.Count(posts[1].body, want); n != 1 {
					t.Errorf("the second injection has %q %d times, want once:\n%s", want, n, posts[1].body)
				}
			}
			if held := l.cfg.peerBotTags.takeHeldForSessions("C1"); len(held) != 0 {
				t.Errorf("still held for the session: %+v", held)
			}
			if n := l.gc.inboundCount(); n != 2 {
				t.Errorf("%d channel deliveries, want 2", n)
			}
		})
	}
}

// A line over the cap wakes nobody, so it must not push out the messages
// people wrote that still wait in the channel's buffer. A line under the cap
// delivers them first, as before.
func TestPeerBot_LineOverTheCapLeavesBufferedMessagesAlone(t *testing.T) {
	outside := &stubAuthorResolver{outcome: botResolveUnknown}
	known := &stubAuthorResolver{info: companyBotInfo{UserID: outsideTestUser, AppID: outsideTestApp}, outcome: botResolveOK}
	for _, tc := range []struct {
		name, list  string
		author      companyAuthorResolver
		unlistedCap int
		text        string
		want        int
	}{
		{"outside bot, no lines", outsideTestList(outsideTestIDsAll + `, "lines_per_hour": 0`), outside, 6, "hello", 0},
		{"outside bot's tag, no lines", outsideTestList(outsideTestIDsAll + `, "lines_per_hour": 0`), outside, 6, tagOfOurBot("hello"), 0},
		{"unlisted bot's tag over the cap", `{"peers": []}`, known, 0, tagOfOurBot("hello"), 0},
		{"outside bot under the cap", outsideTestList(outsideTestIDsAll), outside, 0, "hello", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			h := newOutsideHarness(t, tc.list, tc.unlistedCap)
			h.cfg.peerAuthors = tc.author
			h.cfg.coalescer = newInboundCoalescer(time.Hour, nil)
			h.cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
				return deliverCoalescedBatch(h.cfg, channel, batch)
			}
			defer h.cfg.coalescer.flushAll()
			h.cfg.coalescer.enqueue(outsideTestChannel, testPending(outsideTestChannel, "100.000001", "a person writes"))
			newOutsidePost("message", "100.000002", tc.text).deliver(t, h.cfg, "Ev1")
			if n := len(h.capture.snapshot()); n != tc.want {
				t.Fatalf("%d deliveries, want %d", n, tc.want)
			}
			if waits := h.cfg.coalescer.pendingContains(outsideTestChannel, "100.000001"); waits != (tc.want == 0) {
				t.Errorf("the person's message waits = %t", waits)
			}
		})
	}
}

// The alarm mail names a cap only for a tag the cap held back, and the cap
// that held it: a dropped tag has none, whatever the bot's entry once said.
func TestPeerBot_AlarmNamesACapOnlyWhenTheCapHeldTheTag(t *testing.T) {
	const capLine = "admitted under its hourly cap"
	captureLogs(t)
	h := newOutsideHarness(t, outsideTestList(outsideTestIDsAll+`, "lines_per_hour": 9`), 4)
	newOutsidePost("message", "100.1", tagOfOurBot("hello")).deliver(t, h.cfg, "Ev1")
	h.cfg.peerBots.Commit(&peerBotsSnapshot{})
	newOutsidePost("message", "100.2", tagOfOurBot("hello")).deliver(t, h.cfg, "Ev2")
	alarms := h.alarms.snapshot()
	if len(alarms) != 1 {
		t.Fatalf("%d alarms, want 1", len(alarms))
	}
	if _, body := botTagAlarmText(alarms[0]); strings.Contains(body, capLine) || !strings.Contains(body, "a bot of another company not at all") {
		t.Errorf("the mail for a dropped tag:\n%s", body)
	}

	h = newOutsideHarness(t, `{"peers": []}`, 0)
	h.cfg.peerAuthors = &stubAuthorResolver{info: companyBotInfo{UserID: outsideTestUser, AppID: outsideTestApp}, outcome: botResolveOK}
	newOutsidePost("message", "100.1", tagOfOurBot("hello")).deliver(t, h.cfg, "Ev1")
	if alarms = h.alarms.snapshot(); len(alarms) != 1 {
		t.Fatalf("%d alarms, want 1", len(alarms))
	}
	if _, body := botTagAlarmText(alarms[0]); !strings.Contains(body, capLine+" in the last hour: 0 of 0") {
		t.Errorf("the mail for a held tag lacks its cap:\n%s", body)
	}
}
