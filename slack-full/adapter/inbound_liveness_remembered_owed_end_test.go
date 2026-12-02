package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An owed thread has an end (gp-34qs, order 2). A remembered thread whose read
// can never succeed — its first message deleted, or its channel no longer
// readable by the bot — used to stay owed for good, hold a retry probe running
// every two minutes, and say nothing; twenty of them on one channel held every
// remembered read of every probe. Now a skipped channel's picks go to the back
// of the queue as a failed read's do, and after ten failed reads in a row the
// thread stops being owed and is named once.
//
// These tests drive the surfaces round 1 already has, so they compile at round
// 1's head and fail there by behavior.

// rememberedFleet is remembered threads under three-day-old parents on pinned
// channels, each joined by one live reply before base; live traffic, when a
// run asks for it, arrives on liveOn.
type rememberedFleet struct {
	base   time.Time
	clock  *fakeClock
	hist   *fakeHistory
	cfg    config
	l      *inboundLiveness
	rec    *deliveryRecorder
	alerts *alertRecorder
	liveOn string
	// parents and chans: the threads newRememberedFleet joined, by index
	parents []string
	chans   []string
}

// newRememberedFleet joins n threads spread over channels, one second apart
// from base-30m, and notes one live top-level line on liveOn at base.
func newRememberedFleet(t *testing.T, n int, channels []string, liveOn string) *rememberedFleet {
	t.Helper()
	f := &rememberedFleet{base: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), liveOn: liveOn}
	f.clock = &fakeClock{t: f.base.Add(-30 * time.Minute)}
	f.hist = newFakeHistory()
	f.cfg = rememberedTestConfig(t)
	f.cfg.livenessChannels = channels
	f.l = newTestLiveness(t, f.cfg, f.hist, f.clock)
	f.cfg.inboundLiveness = f.l
	f.rec = &deliveryRecorder{status: http.StatusOK}
	f.l.deliver = f.rec.deliver
	f.alerts = &alertRecorder{}
	f.l.alert = f.alerts.post
	for k := 0; k < n; k++ {
		ch := channels[k%len(channels)]
		f.parents = append(f.parents, f.join(t, ch, tsAt(f.base, -72*time.Hour+time.Duration(k)*time.Second)))
		f.chans = append(f.chans, ch)
	}
	f.clock.t = f.base
	noteLiveTopLevel(t, f.l, "EvBase", liveOn, tsAt(f.base, 0), "live traffic at base")
	return f
}

// join makes the thread under parent on channel one a session took part in:
// one live reply, a second after the clock's time.
func (f *rememberedFleet) join(t *testing.T, channel, parent string) string {
	t.Helper()
	f.clock.advance(time.Second)
	r := rememberedReply(slackTSFromTime(f.clock.now()), parent, "joined")
	f.hist.mu.Lock()
	f.hist.threads[channel+"|"+parent] = append(f.hist.threads[channel+"|"+parent], r)
	f.hist.mu.Unlock()
	if got := noteLiveThreadReply(t, f.l, "EvJoin-"+channel+"-"+parent, channel, parent, r.TS, r.Text); got != inboundOriginLive {
		t.Fatalf("the reply joining %s|%s = %v, want live", channel, parent, got)
	}
	return parent
}

// write adds a human reply that never arrives live to a thread's history.
func (f *rememberedFleet) write(channel, parent string, at time.Duration, text string) slackHistoryMessage {
	m := rememberedReply(tsAt(f.base, at), parent, text)
	f.hist.mu.Lock()
	f.hist.threads[channel+"|"+parent] = append(f.hist.threads[channel+"|"+parent], m)
	f.hist.mu.Unlock()
	return m
}

func (f *rememberedFleet) owed() (owed, total int) {
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	for _, ch := range f.l.channels {
		for _, e := range ch.Remembered {
			total++
			if e.Owed {
				owed++
			}
		}
	}
	return owed, total
}

// run ticks every 30 seconds from base+from to base+to, as the watchdog's
// ticker does; with live set, one live top-level line a minute on liveOn keeps
// the watchdog idle (a healthy day). It returns the offsets the probes ran at.
func (f *rememberedFleet) run(t *testing.T, from, to time.Duration, live bool) []time.Duration {
	t.Helper()
	var ran []time.Duration
	for at := from; at <= to; at += 30 * time.Second {
		f.clock.t = f.base.Add(at)
		if live && at%time.Minute == 0 {
			noteLiveTopLevel(t, f.l, fmt.Sprintf("EvLive%s", at), f.liveOn, tsAt(f.base, at), "live traffic")
		}
		before := f.l.probesTotal.Load()
		f.l.tick(context.Background())
		if f.l.probesTotal.Load() != before {
			ran = append(ran, at)
		}
	}
	return ran
}

func (f *rememberedFleet) delivered(m slackHistoryMessage) int {
	counts, _ := deliveredByTS(f.rec.all())
	return counts[m.TS]
}

// threadReads counts the conversations.replies calls that read channel|parent.
func (f *rememberedFleet) threadReads(channel, parent string) int {
	n := 0
	for _, c := range f.hist.repliesSince(0) {
		if threadOfCall(c) == channel+"|"+parent {
			n++
		}
	}
	return n
}

// noticeLinesNaming counts the notice lines, across every alert posted, that
// name the thread under parent.
func noticeLinesNaming(alerts []string, parent string) int {
	n := 0
	for _, notice := range noticesIn(alerts) {
		for _, line := range strings.Split(notice, "\n") {
			if strings.Contains(line, "thread "+parent) {
				n++
			}
		}
	}
	return n
}

// deadLetterRecordsFor reads channel's inbound dead letter and counts the
// records for the thread under parent.
func deadLetterRecordsFor(t *testing.T, cfg config, channel, parent string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.inboundDeadLetterDir, channel+".jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), `"reply_to_message_id":"`+parent+`"`)
}

// The bot is removed from a watched channel that holds twenty remembered
// threads; a founder's answer in a thread on another channel is written in a
// socket gap. The reconnect probe picks the twenty threads on the channel it
// cannot read (they sort first); their picks go to the back, so the next
// probe reads the other channel's thread and the answer reaches gc once.
func TestAChannelWhoseHistoryReadFailsDoesNotHoldBackTheOtherChannels(t *testing.T) {
	f := newRememberedFleet(t, 0, []string{"C0", "C9"}, "C9")
	for k := 0; k < 20; k++ {
		f.join(t, "C0", tsAt(f.base, -72*time.Hour+time.Duration(k)*time.Second))
	}
	mine := f.join(t, "C9", tsAt(f.base, -80*time.Hour))
	f.clock.t = f.base
	f.hist.mu.Lock()
	f.hist.errs["C0"] = errors.New("conversations.history not ok: not_in_channel")
	f.hist.mu.Unlock()
	answer := f.write("C9", mine, 30*time.Second, "a founder's answer in the socket gap")

	f.clock.t = f.base.Add(time.Minute)
	f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	ran := f.run(t, 90*time.Second, 6*time.Minute, true)
	if n := f.delivered(answer); n != 1 {
		owed, total := f.owed()
		t.Fatalf("the answer in the thread on the readable channel was delivered %d times in the probes after the reconnect (%v), want once; reads of its thread=%d; owed=%d of %d",
			n, ran, f.threadReads("C9", mine), owed, total)
	}
}

// A remembered thread whose read fails for ever — its first message deleted
// (the replies read fails), or the bot removed from its channel (the history
// read fails) — stops being owed within ten failed reads, is named once in the
// notice and the dead letter, and the retry probes stop.
func TestARememberedThreadWhoseReadAlwaysFailsHasAnEnd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel string
		errKey  func(parent string) string
		err     string
	}{
		{"its first message deleted", "C1", func(p string) string { return "C1|" + p }, "conversations.replies not ok: thread_not_found"},
		{"the bot removed from its channel", "C2", func(string) string { return "C2" }, "conversations.history not ok: not_in_channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRememberedFleet(t, 0, []string{"C1", "C2"}, "C1")
			parent := f.join(t, tc.channel, tsAt(f.base, -72*time.Hour))
			f.clock.t = f.base
			f.hist.mu.Lock()
			f.hist.errs[tc.errKey(parent)] = errors.New(tc.err)
			f.hist.mu.Unlock()

			f.clock.t = f.base.Add(time.Second)
			f.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
			ran := f.run(t, 30*time.Second, 3*time.Hour, true)

			if owed, total := f.owed(); owed != 0 {
				t.Errorf("owed three hours after the reconnect = %d of %d, want 0: the debt has no end", owed, total)
			}
			if tc.channel == "C1" {
				if n := f.threadReads("C1", parent); n > 10 {
					t.Errorf("reads of the thread whose first message was deleted = %d, want at most 10", n)
				}
			}
			var late []time.Duration
			for _, at := range ran {
				if at > 45*time.Minute {
					late = append(late, at)
				}
			}
			if len(late) != 0 {
				t.Errorf("probes after +45m = %d (of %d after the reconnect; the first at +%s), want 0: the retry probes did not stop", len(late), len(ran), late[0])
			}
			alerts := settledAlerts(f.alerts)
			if n := noticeLinesNaming(alerts, parent); n != 1 {
				t.Errorf("notice lines naming thread %s = %d, want 1: %q", parent, n, alerts)
			}
			if n := deadLetterRecordsFor(t, f.cfg, tc.channel, parent); n != 1 {
				t.Errorf("dead-letter records for thread %s = %d, want 1", parent, n)
			}
		})
	}
}
