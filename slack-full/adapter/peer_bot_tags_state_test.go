package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tag alarm's quiet hour, its count and its dedup identity survive a
// restart (gp-00be item 3), and one tag is counted once however many ways it
// failed (item 5).

// alarmRecorder records alarms; deliver says how each send ends, and a nil
// deliver leaves every send in flight.
type alarmRecorder struct {
	mu      sync.Mutex
	alarms  []botTagAlarm
	deliver *bool
}

func (r *alarmRecorder) send(a botTagAlarm, done func(bool)) {
	r.mu.Lock()
	r.alarms = append(r.alarms, a)
	deliver := r.deliver
	r.mu.Unlock()
	if deliver != nil {
		done(*deliver)
	}
}

func (r *alarmRecorder) snapshot() []botTagAlarm {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]botTagAlarm(nil), r.alarms...)
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

// tagsWithClock is a guard whose state lives at path, on a pinned clock.
func tagsWithClock(path string, send botTagAlarmSend, now *time.Time) *peerBotTags {
	tags := loadPeerBotTags(path, 0, send, func() time.Time { return *now })
	return tags
}

// The record's SEQUENCE: a tag at 10:05 alarms the mayor and the mail is
// delivered. The adapter restarts normally. The same bot's next tag at 10:10
// is inside the quiet hour: no mail, and it is counted for the next alarm.
func TestPeerBotTags_RestartKeepsQuietHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peer_bot_tag_alarms.json")
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: yes()}

	before := tagsWithClock(path, rec.send, &now)
	before.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)

	now = now.Add(5 * time.Minute)
	after := tagsWithClock(path, rec.send, &now) // the restart
	after.resume()
	after.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.3"}, tagTestBotID, tagTestLabel)
	if got := rec.snapshot(); len(got) != 1 {
		t.Fatalf("alarms = %d, want 1: the restart must keep the bot's quiet hour", len(got))
	}

	now = now.Add(time.Hour)
	after.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.4"}, tagTestBotID, tagTestLabel)
	got := rec.snapshot()
	if len(got) != 2 || got[1].Held != 2 {
		t.Fatalf("alarms = %+v, want a second one an hour later counting the 2 tags since the first", got)
	}
}

// The send is in flight when the adapter stops. After the restart the alarm
// is sent again with the same dedup key, so gc's --dedup collapses a send
// that landed but read as failed.
func TestPeerBotTags_RestartResendsInFlightAlarmWithItsKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peer_bot_tag_alarms.json")
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	inFlight := &alarmRecorder{} // never reports

	before := tagsWithClock(path, inFlight.send, &now)
	before.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	first := inFlight.snapshot()
	if len(first) != 1 || first[0].Key == "" {
		t.Fatalf("first alarm = %+v, want one with a dedup key", first)
	}

	now = now.Add(2 * time.Minute)
	rec := &alarmRecorder{deliver: yes()}
	after := tagsWithClock(path, rec.send, &now)
	after.resume()
	got := rec.snapshot()
	if len(got) != 1 || got[0].Key != first[0].Key || got[0].Held != 1 || got[0].TS != "100.2" {
		t.Fatalf("resumed alarms = %+v, want the in-flight one again with key %q", got, first[0].Key)
	}
	after.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.3"}, tagTestBotID, tagTestLabel)
	if n := len(rec.snapshot()); n != 1 {
		t.Fatalf("alarms after the resumed one was delivered = %d, want 1 (quiet hour)", n)
	}
}

// A send that fails keeps its identity: the next alarm for the bot reuses
// the key, so a failed attempt that in fact landed is not doubled.
func TestPeerBotTags_FailedSendKeepsItsKey(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: no()}
	tags := tagsWithClock(filepath.Join(t.TempDir(), "state.json"), rec.send, &now)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	now = now.Add(time.Minute)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.3"}, tagTestBotID, tagTestLabel)
	got := rec.snapshot()
	if len(got) != 2 || got[0].Key == "" || got[1].Key != got[0].Key || got[1].Held != 2 {
		t.Fatalf("alarms = %+v, want the retry to reuse the first key and count both tags", got)
	}
}

// An unreadable state file is named in the log and the adapter starts with
// empty state; it does not stop.
func TestPeerBotTags_StateFileUnreadableStartsEmptyAndSaysSo(t *testing.T) {
	logs := captureLogs(t)
	path := filepath.Join(t.TempDir(), "peer_bot_tag_alarms.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: yes()}
	tags := tagsWithClock(path, rec.send, &now)
	tags.resume()
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	if n := len(rec.snapshot()); n != 1 {
		t.Fatalf("alarms = %d, want 1 from empty state", n)
	}
	if !strings.Contains(logs.String(), "peer-bot: tag alarm state "+path+" unreadable") {
		t.Errorf("the unreadable state file was not named in the log:\n%s", logs)
	}
}

// An empty path keeps the state in memory only, as before.
func TestPeerBotTags_EmptyPathKeepsStateInMemory(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: yes()}
	tags := tagsWithClock("", rec.send, &now)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 || len(rec.snapshot()) != 1 {
		t.Fatalf("empty path: files %v, alarms %d", entries, len(rec.snapshot()))
	}
}

// Item 5: the channel forward of one tag fails and its mention-only session
// is lost too. That is one tag: Held counts it once, and the alarm names
// both reasons.
func TestPeerBotTags_OneTagCountedOnceAcrossChannelAndSessionFailures(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: no()}
	tags := tagsWithClock("", rec.send, &now)
	msg := slackMessageEvent{Channel: "C1", TS: "100.2"}
	tags.notDelivered("queued after a failed forward", msg, tagTestBotID, tagTestLabel)
	tags.notDelivered("lost for a mention-only session", msg, tagTestBotID, tagTestLabel)
	got := rec.snapshot()
	if len(got) != 2 {
		t.Fatalf("alarms = %+v, want 2 (the first send failed)", got)
	}
	last := got[1]
	if last.Held != 1 || !strings.Contains(last.Reason, "queued after a failed forward") || !strings.Contains(last.Reason, "lost for a mention-only session") {
		t.Fatalf("second alarm = %+v, want Held=1 naming both reasons", last)
	}
}

// SLACK_PEER_BOT_TAG_STATE_PATH: under the city by default, overridable,
// and set-but-empty keeps the state in memory only (D3).
func TestPeerBotTagStatePathConfig(t *testing.T) {
	env := baseSlackEnv()
	env["GC_CITY_PATH"] = "/city"
	lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
	cfg, err := loadConfigFromLookup(lookup)
	if err != nil {
		t.Fatalf("loadConfigFromLookup: %v", err)
	}
	if want := "/city/.gc/slack/peer_bot_tag_alarms.json"; cfg.peerBotTagStatePath != want {
		t.Fatalf("default peerBotTagStatePath = %q, want %q", cfg.peerBotTagStatePath, want)
	}
	env["SLACK_PEER_BOT_TAG_STATE_PATH"] = "/elsewhere/tags.json"
	if cfg, err = loadConfigFromLookup(lookup); err != nil || cfg.peerBotTagStatePath != "/elsewhere/tags.json" {
		t.Fatalf("override: %q, %v", cfg.peerBotTagStatePath, err)
	}
	env["SLACK_PEER_BOT_TAG_STATE_PATH"] = ""
	if cfg, err = loadConfigFromLookup(lookup); err != nil || cfg.peerBotTagStatePath != "" {
		t.Fatalf("set-but-empty: %q, %v; want persistence off", cfg.peerBotTagStatePath, err)
	}
}
