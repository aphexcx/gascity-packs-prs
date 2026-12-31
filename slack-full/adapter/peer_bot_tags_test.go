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

// send records the alarm and reports it delivered.
func (c *botTagAlarmCapture) send(a botTagAlarm, done func(bool)) {
	c.mu.Lock()
	c.alarms = append(c.alarms, a)
	c.mu.Unlock()
	done(true)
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

// A failed alarm send must not use up the bot's hour: the count is kept and
// the next tag alarms again; only a delivered alarm starts the quiet hour.
func TestPeerBotTags_FailedAlarmKeepsCountAndRetries(t *testing.T) {
	var mu sync.Mutex
	var sent []botTagAlarm
	deliver := []bool{false, true, true}
	tags := newPeerBotTags(0, func(a botTagAlarm, done func(bool)) {
		mu.Lock()
		ok := deliver[len(sent)]
		sent = append(sent, a)
		mu.Unlock()
		done(ok)
	})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tags.now = func() time.Time { return now }
	msg := slackMessageEvent{Channel: "C1", TS: "100.2"}

	tags.notDelivered("held over the hourly cap", msg, tagTestBotID, tagTestLabel) // send fails
	now = now.Add(time.Minute)
	msg.TS = "100.3"
	tags.notDelivered("held over the hourly cap", msg, tagTestBotID, tagTestLabel) // retried, delivered
	now = now.Add(time.Minute)
	msg.TS = "100.4"
	tags.notDelivered("held over the hourly cap", msg, tagTestBotID, tagTestLabel) // inside the quiet hour

	if len(sent) != 2 {
		t.Fatalf("sends = %d, want 2 (a failed alarm leaves the next tag free to alarm)", len(sent))
	}
	if sent[0].Held != 1 || sent[1].Held != 2 || sent[1].TS != "100.3" {
		t.Fatalf("alarms = %+v, want the retry to carry both tags", sent)
	}
	now = now.Add(time.Hour)
	msg.TS = "100.5"
	tags.notDelivered("held over the hourly cap", msg, tagTestBotID, tagTestLabel)
	if len(sent) != 3 || sent[2].Held != 2 {
		t.Fatalf("alarm after the quiet hour = %+v, want it to count the 2 tags since the delivered one", sent)
	}
}

// While a send is in flight, later tags only add to the count.
func TestPeerBotTags_InFlightAlarmIsNotDoubled(t *testing.T) {
	var pending []func(bool)
	var sent []botTagAlarm
	tags := newPeerBotTags(0, func(a botTagAlarm, done func(bool)) {
		sent = append(sent, a)
		pending = append(pending, done)
	})
	// Three tags (one per ts: one tag counts once, gp-00be item 5).
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.3"}, tagTestBotID, tagTestLabel)
	if len(sent) != 1 {
		t.Fatalf("sends while one is in flight = %d, want 1", len(sent))
	}
	pending[0](false)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.4"}, tagTestBotID, tagTestLabel)
	if len(sent) != 2 || sent[1].Held != 3 {
		t.Fatalf("alarms = %+v, want a new send counting all 3 after the failure", sent)
	}
}

// One alarm's ladder retries with one dedup key and reports once.
func TestBotTagAlarmSenderRetriesWithOneKey(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	send := botTagAlarmSender(botTagAlarmText, func(key, subject, body string) error {
		mu.Lock()
		defer mu.Unlock()
		keys = append(keys, key)
		if !strings.Contains(subject, tagTestBotID) || !strings.Contains(body, "since its last alarm: 3") {
			t.Errorf("mail = %q / %q", subject, body)
		}
		if len(keys) < 3 {
			return fmt.Errorf("mail unavailable")
		}
		return nil
	}, []time.Duration{0, 0, 0, 0})
	outcome := make(chan bool, 2)
	send(botTagAlarm{BotID: tagTestBotID, Label: tagTestLabel, Held: 3}, func(ok bool) { outcome <- ok })
	select {
	case ok := <-outcome:
		if !ok {
			t.Fatal("ladder reported failure after a delivered attempt")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ladder never reported")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("attempt keys = %q, want 3 attempts with one key", keys)
	}
}

// A room bound mention-only: its session is not a gc member, so a bot's tag
// must reach it by injection, as a person's tag does. The lane runs
// detached: the test waits for it to end before judging (gp-00be item 7),
// so a delivery that fails after its first POST cannot pass.
func TestPeerBot_TagReachesMentionOnlySession(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &mentionOnlyGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)

	cfg := mentionOnlyTestConfig(t, gcSrv.URL)
	cfg.peerBots = newTestPeerBotsRegistry(t, peerTestAllowlist)
	cfg.peerContext = newPeerContextBuffer()
	cfg.peerAuthors = outsideResolver()
	alarms := &botTagAlarmCapture{}
	cfg.peerBotTags = newPeerBotTags(defaultUnlistedBotTagsPerHour, alarms.send)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "100.000200", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

	laneDone := make(chan struct{})
	go func() {
		dispatchInflightWG.Wait()
		close(laneDone)
	}()
	select {
	case <-laneDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the detached mention-only lane did not end")
	}
	_, injections := gc.snapshot()
	if len(injections) != 1 || injections[0].sessionID != "mayor-session" {
		t.Fatalf("injections after the lane ended = %+v, want exactly one to the mention-only session", injections)
	}
	body := injections[0].body
	if !strings.Contains(body, "please check the key") || !strings.Contains(body, unlistedBotTagMarker) {
		t.Errorf("injection does not carry the marked line:\n%s", body)
	}
	var record *mentionOnlyDelivery
	for _, d := range cfg.mentionOnlyDeliveries.forSession("mayor-session") {
		if d.ChannelID == "C1" && d.TS == "100.000200" {
			d := d
			record = &d
		}
	}
	if record == nil || record.Provisional {
		t.Fatalf("delivery record = %+v, want a confirmed one", record)
	}
	if a := alarms.snapshot(); len(a) != 0 {
		t.Errorf("a delivered tag raised %d alarm(s)", len(a))
	}
}
