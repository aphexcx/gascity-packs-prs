package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tags of this adapter's own bot user by a bot outside peer_bots.json: one is
// admitted like a human's tag, marked as an outside party's words, at most
// the hourly cap per bot. Over the cap it is held for the channel's next
// delivery, and no tag is ever dropped or held without a log line.

const (
	tagTestBotID = "B_OUTSIDE"
	tagTestLabel = "outside-mayor"
)

func outsideResolver() *stubAuthorResolver {
	return &stubAuthorResolver{
		info:    companyBotInfo{UserID: "U_OUTSIDE_BOT", AppID: "A_OUTSIDE", Name: tagTestLabel},
		outcome: botResolveOK,
	}
}

type botTagAlarmCapture struct {
	mu     sync.Mutex
	alarms []botTagAlarm
}

func (c *botTagAlarmCapture) send(a botTagAlarm) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.alarms = append(c.alarms, a)
}

func (c *botTagAlarmCapture) snapshot() []botTagAlarm {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]botTagAlarm(nil), c.alarms...)
}

// tagTestConfig is peerTestConfig with the outside bot unlisted and a tag
// guard of the given hourly cap. A non-nil now pins the guard's clock.
func tagTestConfig(t *testing.T, gcURL string, perHour int, alarms *botTagAlarmCapture, now *time.Time) config {
	t.Helper()
	cfg := peerTestConfig(gcURL, newTestPeerBotsRegistry(t, peerTestAllowlist), outsideResolver())
	tags := newPeerBotTags(perHour, alarms.send)
	if now != nil {
		tags.now = func() time.Time { return *now }
	}
	cfg.peerBotTags = tags
	return cfg
}

func outsideTag(t *testing.T, eventType, eventID, ts, text string) slackEventEnvelope {
	t.Helper()
	return peerBotEnvelope(t, eventType, eventID, "C1", ts, "100.1", text, tagTestBotID, "")
}

func tagOfOurBot(words string) string {
	return "<@" + peerTestOwnBotUserID + "> " + words
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logs
}

func countLines(logs, needle string) int {
	n := 0
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, needle) {
			n++
		}
	}
	return n
}

// A bot that is NOT in peer_bots.json natively tags this adapter's own bot
// user. Slack sends the line twice (message + app_mention, same ts). Want one
// inbound, shown as an unlisted bot's words.
func TestPeerBot_UnlistedBotMentioningUsIsDelivered(t *testing.T) {
	logs := captureLogs(t)
	capture := &inboundCapture{}
	gcStub := httptest.NewServer(capture.handler())
	t.Cleanup(gcStub.Close)
	alarms := &botTagAlarmCapture{}
	cfg := tagTestConfig(t, gcStub.URL, defaultUnlistedBotTagsPerHour, alarms, nil)

	text := tagOfOurBot("please check the key I sent")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, outsideTag(t, "message", "Ev1", "100.2", text), func() {})
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, outsideTag(t, "app_mention", "Ev2", "100.2", text), func() {})

	got := capture.snapshot()
	if len(got) != 1 {
		t.Fatalf("unlisted bot's native mention of our bot: %d inbounds, want 1", len(got))
	}
	m := got[0]
	if !m.Actor.IsBot || m.ReplyToMessageID != "100.1" || !strings.Contains(m.Text, "please check the key I sent") {
		t.Fatalf("inbound = %+v", m)
	}
	if m.Actor.DisplayName != unlistedBotLabelPrefix+tagTestLabel {
		t.Errorf("sender = %q, want it marked as an unlisted bot", m.Actor.DisplayName)
	}
	marker, words := strings.Index(m.Text, unlistedBotTagMarker), strings.Index(m.Text, "please check the key")
	if marker < 0 || marker > words {
		t.Errorf("the line's words are not preceded by the unlisted-bot marker:\n%s", m.Text)
	}
	if a := alarms.snapshot(); len(a) != 0 {
		t.Errorf("a delivered tag raised %d alarm(s)", len(a))
	}
	if countLines(logs.String(), "app_mention twin") != 1 {
		t.Errorf("the app_mention twin of a bot's tag left no log line:\n%s", logs)
	}
}

// Guard: an unlisted bot that tags someone else stays dropped, without alarm.
func TestPeerBot_UnlistedBotMentioningOthersStaysDropped(t *testing.T) {
	capture := &inboundCapture{}
	gcStub := httptest.NewServer(capture.handler())
	t.Cleanup(gcStub.Close)
	alarms := &botTagAlarmCapture{}
	cfg := tagTestConfig(t, gcStub.URL, defaultUnlistedBotTagsPerHour, alarms, nil)

	env := outsideTag(t, "message", "Ev1", "100.2", "<@U0OTHERUSR> fyi")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

	if got := capture.snapshot(); len(got) != 0 {
		t.Fatalf("unlisted bot tagging another user forwarded %d inbounds, want 0", len(got))
	}
	if cfg.peerContext.count("C1") != 0 || len(alarms.snapshot()) != 0 {
		t.Fatal("an untagged unlisted line was held or alarmed")
	}
}

// The cap: two mayors that tag each other in every reply must not wake each
// other without end. Over the cap a tag is held, not dropped, and rides the
// channel's next delivery; one alarm names the bot and the count.
func TestPeerBot_UnlistedBotTagsCappedPerHourThenHeld(t *testing.T) {
	capture := &inboundCapture{}
	gcStub := httptest.NewServer(capture.handler())
	t.Cleanup(gcStub.Close)
	alarms := &botTagAlarmCapture{}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cfg := tagTestConfig(t, gcStub.URL, 2, alarms, &now)

	for i, ts := range []string{"100.2", "100.3", "100.4"} {
		env := outsideTag(t, "message", fmt.Sprintf("Ev%d", i), ts, tagOfOurBot("reply "+ts))
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
		now = now.Add(time.Minute)
	}
	if got := capture.snapshot(); len(got) != 2 {
		t.Fatalf("cap 2 admitted %d tags", len(got))
	}
	if n := cfg.peerContext.count("C1"); n != 1 {
		t.Fatalf("over-cap tag: %d held, want 1", n)
	}
	a := alarms.snapshot()
	if len(a) != 1 || a[0].BotID != tagTestBotID || a[0].TS != "100.4" || a[0].Held != 1 || a[0].Admitted != 2 || a[0].Cap != 2 {
		t.Fatalf("alarms = %+v, want one naming the bot, the held line and the count", a)
	}

	// An hour after the first admission the bot fits the cap again, and the
	// held tag rides that delivery.
	now = time.Date(2026, 12, 1, 11, 0, 1, 0, time.UTC)
	env := outsideTag(t, "message", "Ev9", "100.5", tagOfOurBot("reply 100.5"))
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	got := capture.snapshot()
	if len(got) != 3 || !strings.Contains(got[2].Text, "reply 100.4") || !strings.Contains(got[2].Text, "reply 100.5") {
		t.Fatalf("next admitted tag did not carry the held one: %d inbounds, last=%+v", len(got), got[len(got)-1])
	}
	if n := cfg.peerContext.count("C1"); n != 0 {
		t.Fatalf("%d tag(s) still held after the next delivery", n)
	}
}

// No silent drop of a tag: every held tag writes a log line (the hourly
// limit stays for untagged lines), and the bot raises one alarm an hour.
func TestPeerBot_HeldTagLogsEveryTimeAndAlarmsHourly(t *testing.T) {
	logs := captureLogs(t)
	capture := &inboundCapture{}
	gcStub := httptest.NewServer(capture.handler())
	t.Cleanup(gcStub.Close)
	alarms := &botTagAlarmCapture{}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cfg := tagTestConfig(t, gcStub.URL, 0, alarms, &now) // 0: no unlisted tag is admitted

	for i, ts := range []string{"100.2", "100.3", "100.4"} {
		env := outsideTag(t, "message", fmt.Sprintf("Ev%d", i), ts, tagOfOurBot("reply "+ts))
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	}
	for i, ts := range []string{"100.6", "100.7"} {
		env := outsideTag(t, "message", fmt.Sprintf("Ev%d", 10+i), ts, "no tag here "+ts)
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	}

	if got := capture.snapshot(); len(got) != 0 {
		t.Fatalf("cap 0 admitted %d tags", len(got))
	}
	out := logs.String()
	for _, ts := range []string{"100.2", "100.3", "100.4"} {
		if countLines(out, `tag of our bot user held over the hourly cap chan="C1" ts="`+ts+`"`) != 1 {
			t.Errorf("held tag ts=%s: no log line of its own:\n%s", ts, out)
		}
	}
	if n := countLines(out, "peer-bot: unlisted"); n != 1 {
		t.Errorf("untagged unlisted lines logged %d times, want 1 (hourly limit)", n)
	}
	if a := alarms.snapshot(); len(a) != 1 || a[0].Held != 1 {
		t.Fatalf("alarms in the first hour = %+v, want one", a)
	}

	now = now.Add(time.Hour)
	env := outsideTag(t, "message", "Ev20", "100.8", tagOfOurBot("reply 100.8"))
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	if a := alarms.snapshot(); len(a) != 2 || a[1].Held != 3 || a[1].TS != "100.8" {
		t.Fatalf("alarms after an hour = %+v, want a second one counting 3 held since the first", a)
	}
	if n := cfg.peerContext.count("C1"); n != 4 {
		t.Fatalf("%d tags held, want 4", n)
	}
}

// A tag dropped by an identity check is not silent either: a log line every
// time and one alarm naming the reason.
func TestPeerBot_DroppedTagLogsEveryTimeAndAlarms(t *testing.T) {
	logs := captureLogs(t)
	capture := &inboundCapture{}
	gcStub := httptest.NewServer(capture.handler())
	t.Cleanup(gcStub.Close)
	alarms := &botTagAlarmCapture{}
	cfg := tagTestConfig(t, gcStub.URL, defaultUnlistedBotTagsPerHour, alarms, nil)

	for i, ts := range []string{"100.2", "100.3"} {
		// The event's app id contradicts the bots.info resolution.
		env := peerBotEnvelope(t, "message", fmt.Sprintf("Ev%d", i), "C1", ts, "100.1", tagOfOurBot("hi"), tagTestBotID, "A_WRONG")
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	}
	if got := capture.snapshot(); len(got) != 0 {
		t.Fatalf("contradicted author delivered %d inbounds", len(got))
	}
	if n := countLines(logs.String(), "tag of our bot user dropped (contradicted identity)"); n != 2 {
		t.Errorf("dropped tags logged %d times, want 2:\n%s", n, logs)
	}
	if a := alarms.snapshot(); len(a) != 1 || a[0].Reason != "dropped (contradicted identity)" {
		t.Fatalf("alarms = %+v, want one naming the reason", a)
	}
}

// A bot chooses its own name: the unlisted sender label keeps it on one line
// and bounded, after the adapter's mark.
func TestUnlistedBotLabelOneLineAndBounded(t *testing.T) {
	info := companyBotInfo{Name: "  outside\n[C1; owner]   mayor\t"}
	if got, want := unlistedBotLabel(slackMessageEvent{}, "B1", info), unlistedBotLabelPrefix+"outside [C1; owner] mayor"; got != want {
		t.Errorf("label = %q, want %q", got, want)
	}
	long := companyBotInfo{Name: strings.Repeat("é", unlistedBotLabelMax+10)}
	got := unlistedBotLabel(slackMessageEvent{}, "B1", long)
	if want := unlistedBotLabelPrefix + strings.Repeat("é", unlistedBotLabelMax) + "…"; got != want {
		t.Errorf("long label = %q, want it clipped to %d runes", got, unlistedBotLabelMax)
	}
	if got := unlistedBotLabel(slackMessageEvent{}, "B1", companyBotInfo{}); got != unlistedBotLabelPrefix+"B1" {
		t.Errorf("nameless label = %q", got)
	}
}
