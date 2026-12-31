package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

// The first ladder stores mail but never reads a successful response. A
// live key then returns success without changing the mailbox, as gc does.
func TestPeerBotTags_FailedLadderDedup(t *testing.T) {
	for _, mode := range []string{"live", "restart"} {
		for _, next := range []string{"same", "later"} {
			t.Run(mode+"/"+next, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "state.json")
				now := time.Unix(1, 0) // two alarms can share a clock tick
				mailbox := map[string]string{}
				fail := true
				send := botTagAlarmSender(botTagAlarmText, func(key, _, body string) error {
					if _, exists := mailbox[key]; !exists {
						mailbox[key] = body
					}
					if fail {
						return errors.New("mail response timed out")
					}
					return nil
				}, []time.Duration{0, 0, 0})
				syncSend := func(a botTagAlarm, done func(bool)) {
					result := make(chan bool, 1)
					send(a, func(ok bool) { result <- ok })
					done(<-result)
				}
				tags := tagsWithClock(path, syncSend, &now)
				msg := slackMessageEvent{Channel: "C1", TS: "100.2"}
				tags.notDelivered("held", msg, tagTestBotID, tagTestLabel)
				if len(mailbox) != 1 || tags.bots[tagTestBotID].Pending == nil {
					t.Fatal("first ladder should store one mail and report failure")
				}
				fail = false
				if mode == "restart" {
					tags = tagsWithClock(path, syncSend, &now)
					tags.resume()
				}
				if next == "later" {
					msg = slackMessageEvent{Channel: "C2", TS: "100.3"}
				}
				tags.notDelivered("held", msg, tagTestBotID, tagTestLabel)
				if next == "same" {
					if len(mailbox) != 1 || tags.bots[tagTestBotID].held() != 0 {
						t.Fatal("retry must settle the original alarm without another mail")
					}
					return
				}
				for _, body := range mailbox {
					if strings.Contains(body, "chan=C2 ts=100.3") && strings.Contains(body, "since its last alarm: 2\n") {
						return
					}
				}
				t.Fatalf("later tag missing from %d mail(s), outstanding=%d", len(mailbox), tags.bots[tagTestBotID].held())
			})
		}
	}
}

// Retrying the same payload preserves its key even when the clock advances.
func TestPeerBotTags_FailedSendKeepsItsKey(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	rec := &alarmRecorder{deliver: no()}
	tags := tagsWithClock(filepath.Join(t.TempDir(), "state.json"), rec.send, &now)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	now = now.Add(time.Minute)
	tags.notDelivered("held over the hourly cap", slackMessageEvent{Channel: "C1", TS: "100.2"}, tagTestBotID, tagTestLabel)
	got := rec.snapshot()
	if len(got) != 2 || got[0].Key == "" || got[1] != got[0] {
		t.Fatalf("alarms = %+v, want the same alarm with the original key", got)
	}
}

func TestPeerBotTags_OverflowCountsRepeatedOriginsOnce(t *testing.T) {
	now := time.Unix(1, 0)
	path := filepath.Join(t.TempDir(), "state.json")
	tags := tagsWithClock(path, (&alarmRecorder{}).send, &now)
	state := &botTagBotState{}
	tags.bots[tagTestBotID] = state
	for i := 0; i < botTagOutstandingMax; i++ {
		state.outstandingFor("C1", fmt.Sprint(i))
	}
	first := slackMessageEvent{Channel: "C2", TS: "100.1"}
	second := slackMessageEvent{Channel: "C3", TS: first.TS}
	tags.notDelivered("held", first, tagTestBotID, tagTestLabel)
	tags.notDelivered("also lost", first, tagTestBotID, tagTestLabel)
	tags.notDelivered("held", second, tagTestBotID, tagTestLabel)
	if state.Overflow != 2 {
		t.Errorf("overflow = %d, want 2 distinct origins", state.Overflow)
	}
	// The resumed alarm pays for the first overflow origin only. Even
	// with space in Outstanding now, the second is already counted.
	tags = tagsWithClock(path, (&alarmRecorder{deliver: yes()}).send, &now)
	tags.resume()
	tags.notDelivered("also lost", second, tagTestBotID, tagTestLabel)
	if got := tags.bots[tagTestBotID].held(); got != 1 {
		t.Fatalf("outstanding after restart and repeat = %d, want 1", got)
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

// A tag that comes in the bot's quiet hour is told when that hour ends, also when
// the bot never tags again. Then all is told, and no more mail comes.
func TestPeerBotTags_TagOfTheQuietHourIsToldWhenItEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &alarmRecorder{deliver: yes()}
		tags := newPeerBotTags(0, rec.send)
		tags.alarm("withheld", "C1", "100.1", tagTestBotID, tagTestLabel)
		time.Sleep(10 * time.Minute)
		tags.alarm("withheld", "C1", "100.2", tagTestBotID, tagTestLabel)
		tags.alarm("withheld too", "C2", "100.3", tagTestBotID, tagTestLabel)
		time.Sleep(49 * time.Minute)
		synctest.Wait()
		if got := rec.snapshot(); len(got) != 1 {
			t.Fatalf("alarms within the quiet hour = %+v, want the first alone", got)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		got := rec.snapshot()
		if len(got) != 2 || got[1].Held != 2 || got[1].Channel != "C2" || got[1].TS != "100.3" ||
			got[1].Reason != "withheld too" || got[1].BotID != tagTestBotID || got[1].Label != tagTestLabel {
			t.Fatalf("alarms after the quiet hour = %+v, want a second one with both tags, the last by name", got)
		}
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if got := rec.snapshot(); len(got) != 2 {
			t.Errorf("alarms a day later = %+v, want no more", got)
		}
	})
}

// What is owed at a stop is told after the start: at the end of the quiet hour, or
// soon when that hour is over.
func TestPeerBotTags_TagOwedAtAStopIsToldAfterTheStart(t *testing.T) {
	for _, down := range []time.Duration{time.Minute, 5 * time.Hour} {
		t.Run(down.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			synctest.Test(t, func(t *testing.T) {
				before := loadPeerBotTags(path, 0, (&alarmRecorder{deliver: yes()}).send, nil)
				before.alarm("withheld", "C1", "100.1", tagTestBotID, tagTestLabel)
				before.alarm("withheld", "C1", "100.2", tagTestBotID, tagTestLabel)
				before.bots[tagTestBotID].timer.Stop() // it ends with the process
				time.Sleep(down)

				rec := &alarmRecorder{deliver: yes()}
				after := loadPeerBotTags(path, 0, rec.send, nil)
				after.resume()
				time.Sleep(botTagStartWait - time.Second)
				synctest.Wait()
				if got := rec.snapshot(); len(got) != 0 {
					t.Fatalf("alarms right after the start = %+v, want none yet", got)
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				if got := rec.snapshot(); len(got) != 1 || got[0].TS != "100.2" || got[0].Held != 1 || got[0].Label != tagTestLabel {
					t.Fatalf("alarms after the start = %+v, want one with the tag of the quiet hour", got)
				}
			})
		})
	}
}

// A mail that could not be sent is tried again an hour later with the same key,
// also when no other tag comes.
func TestPeerBotTags_FailedAlarmIsTriedAgainWithoutAnotherTag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &alarmRecorder{deliver: no()}
		tags := newPeerBotTags(0, rec.send)
		tags.alarm("withheld", "C1", "100.1", tagTestBotID, tagTestLabel)
		rec.mu.Lock()
		rec.deliver = yes()
		rec.mu.Unlock()
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if got := rec.snapshot(); len(got) != 2 || got[1] != got[0] {
			t.Fatalf("alarms = %+v, want the same alarm a second time and no third", got)
		}
	})
}

// A restart gives a bot no new places: what it was admitted in the hour still
// counts, and a line admitted before is no new one.
func TestPeerBotTags_RestartKeepsTheAdmissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	open := func() *peerBotTags {
		return loadPeerBotTags(path, 2, nil, func() time.Time { return now })
	}
	tags := open()
	if !tags.admit(tagTestBotID, "C1", "100.1") || !tags.admit(tagTestBotID, "C1", "100.2") {
		t.Fatal("the first two tags were not admitted")
	}
	now = now.Add(30 * time.Minute)
	tags = open()
	if tags.admit(tagTestBotID, "C1", "100.3") {
		t.Error("the restart gave the bot a third place in the hour")
	}
	if !tags.admit(tagTestBotID, "C1", "100.2") {
		t.Error("a line admitted before the restart was refused after it")
	}
	now = now.Add(30 * time.Minute)
	if tags = open(); !tags.admit(tagTestBotID, "C1", "100.4") {
		t.Error("the bot has no place an hour after its first two tags")
	}
}

// Two counts turn out to be one author's. They have their places in common from
// then on, also after a restart, and what each still owed is told in one mail when
// the later quiet hour ends.
func TestPeerBotTags_TwoCountsOfOneAuthorBecomeOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	synctest.Test(t, func(t *testing.T) {
		rec := &alarmRecorder{deliver: yes()}
		tags := loadPeerBotTags(path, 2, rec.send, nil)
		app, bot := tags.oneAuthor([]string{"A1"}), tags.oneAuthor([]string{"B1"})
		if app == bot || !tags.admit(app, "C1", "100.1") || !tags.admit(bot, "C1", "100.2") {
			t.Fatal("two authors that nothing connects share a count")
		}
		for i, id := range []string{app, bot, app, bot} {
			tags.alarm("withheld", "C1", fmt.Sprintf("200.%d", i), id, "name")
			time.Sleep(10 * time.Minute)
		}
		if got := rec.snapshot(); len(got) != 2 {
			t.Fatalf("alarms = %+v, want the first of each", got)
		}

		one := tags.oneAuthor([]string{"B1", "A1"})
		for _, ids := range [][]string{{"A1"}, {"B1"}, {"U1", "A1"}, {"U1"}} {
			if got := tags.oneAuthor(ids); got != one {
				t.Errorf("the count of %v is %q, want %q", ids, got, one)
			}
		}
		if tags.admit(one, "C1", "100.3") {
			t.Error("the author got a third place in the hour")
		}
		after := loadPeerBotTags(path, 2, nil, nil)
		if got := after.oneAuthor([]string{"U1"}); got != one || after.admit(got, "C1", "100.3") {
			t.Errorf("after a restart the count is %q, want %q with no place left", got, one)
		}

		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if got := rec.snapshot(); len(got) != 3 || got[2].Held != 2 {
			t.Fatalf("alarms = %+v, want one more that counts both owed tags", got)
		}
	})
}
