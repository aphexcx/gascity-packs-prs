package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The notice (gp-y1sa D): when what a gap in live delivery left cannot all
// be read, the operator is told, in one alert per probe, which channels and
// which stretch of time; a remembered thread's replies the window or the cap
// left unread also go to the inbound dead letter, one record per thread. The
// stall alarm and the recovery line name, in words, the replies the probe can
// never recover. Nothing of it fires when everything was read.

// noticeMarker opens the one alert a probe posts about what it could not read.
const noticeMarker = "could not read everything"

// settledAlerts waits for the asynchronous alert posts of a probe to land and
// returns them all.
func settledAlerts(alerts *alertRecorder) []string {
	time.Sleep(150 * time.Millisecond)
	return alerts.all()
}

func noticesIn(texts []string) []string {
	var out []string
	for _, a := range texts {
		if strings.Contains(a, noticeMarker) {
			out = append(out, a)
		}
	}
	return out
}

// The socket was down three hours: the reconnect probe reads the remembered
// thread from its cursor, replays the reply above the backfill window's floor,
// and names the reply below it (the window left it unread) in the alert and
// the dead letter. The same alert names the channel's own history between its
// watermark and the floor, which no probe read (D4).
func TestRememberedThreadNoticeNamesRepliesTheWindowLeftUnread(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver
	alerts := &alertRecorder{}
	l.alert = alerts.post

	parentTS := tsAt(base, -72*time.Hour)
	r0 := rememberedReply(tsAt(base, -time.Minute), parentTS, "an earlier answer")
	noteLiveThreadReply(t, l, "EvR0", "C1", parentTS, r0.TS, r0.Text)
	lost := rememberedReply(tsAt(base, 5*time.Minute), parentTS, "written early in the outage")
	kept := rememberedReply(tsAt(base, 2*time.Hour+55*time.Minute), parentTS, "written late in the outage")
	hist.threads["C1|"+parentTS] = []slackHistoryMessage{r0, lost, kept}

	clock.t = base.Add(3 * time.Hour)
	floor := base.Add(2 * time.Hour).Format(time.RFC3339)
	l.probe(context.Background(), probeModeReconnect, "socket reconnect")

	counts, _ := deliveredByTS(rec.all())
	if counts[kept.TS] != 1 {
		t.Fatalf("the reply above the window's floor was delivered %d times, want once", counts[kept.TS])
	}
	if counts[lost.TS] != 0 {
		t.Fatalf("the reply below the window's floor was replayed %d times, want never (the operator's window)", counts[lost.TS])
	}
	notices := noticesIn(settledAlerts(alerts))
	if len(notices) != 1 {
		t.Fatalf("notices = %q, want exactly one alert", notices)
	}
	n := notices[0]
	for _, want := range []string{
		"<#C1> thread " + parentTS,
		// from the thread's cursor (the reply that arrived live) to the floor
		"replies from " + base.Add(-time.Minute).Format(time.RFC3339) + " to " + floor,
		"older than the backfill window (1h0m0s)",
		// from the last live event, when the transport was last known to
		// deliver, to the floor
		"<#C1> channel history from " + base.Format(time.RFC3339) + " to " + floor,
	} {
		if !strings.Contains(n, want) {
			t.Fatalf("the notice lacks %q:\n%s", want, n)
		}
	}
	var found bool
	for _, r := range readDeadLetter(t, cfg) {
		if r.Inbound.ProviderMessageID == parentTS && strings.Contains(r.Reason, "older than the backfill window") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no dead-letter record names the thread %s and the window: %+v", parentTS, readDeadLetter(t, cfg))
	}
}

// 500 remembered threads, all owed when live delivery returns after a
// confirmed outage, and then a live reply joins a 501st. "Owed" says only that
// nobody has looked yet, so the cap forgets none of them before its read
// (gp-57rt3): it used to raise an alarm for a thread that held nothing. The
// read decides. A thread with nothing new ends quietly, an unread reply is
// delivered, and a read that keeps failing raises the alarm. Past twice the cap
// the least recently active one goes, named as never read. A thread the cap
// forgets while nothing is owed is forgotten quietly.
func TestTheCapKeepsAThreadThatIsOwedARead(t *testing.T) {
	setup := func(t *testing.T) (*inboundLiveness, *fakeHistory, *fakeClock, *alertRecorder, config, time.Time, []string, *deliveryRecorder) {
		base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		clock := &fakeClock{t: base.Add(-20 * time.Minute)}
		hist := newFakeHistory()
		cfg := rememberedTestConfig(t)
		l := newTestLiveness(t, cfg, hist, clock)
		rec := &deliveryRecorder{status: http.StatusOK}
		l.deliver = rec.deliver
		alerts := &alertRecorder{}
		l.alert = alerts.post
		var parents []string
		for k := 0; k < 500; k++ {
			clock.advance(time.Second)
			parentTS := tsAt(base, -72*time.Hour+time.Duration(k)*time.Second)
			joined := rememberedReply(slackTSFromTime(clock.now()), parentTS, fmt.Sprintf("joined %d", k))
			hist.threads["C1|"+parentTS] = []slackHistoryMessage{joined}
			noteLiveThreadReply(t, l, fmt.Sprintf("EvJ%d", k), "C1", parentTS, joined.TS, joined.Text)
			parents = append(parents, parentTS)
		}
		return l, hist, clock, alerts, cfg, base, parents, rec
	}
	remembered := func(l *inboundLiveness) int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.channels["C1"].Remembered)
	}

	for _, oldest := range []string{"nothing new", "an unread reply", "a read that fails"} {
		t.Run(oldest, func(t *testing.T) {
			l, hist, clock, alerts, cfg, base, parents, rec := setup(t)
			hist.byChan["C1"] = []slackHistoryMessage{histMsg(tsAt(base, 3*time.Minute), "U1", "a top-level line nobody received")}
			unread := rememberedReply(tsAt(base, 4*time.Minute), parents[0], "written in the outage")
			switch oldest {
			case "an unread reply":
				hist.threads["C1|"+parents[0]] = append(hist.threads["C1|"+parents[0]], unread)
			case "a read that fails":
				hist.errs["C1|"+parents[0]] = errors.New("conversations.replies not ok: thread_not_found")
			}
			clock.t = base.Add(12 * time.Minute)
			l.tick(context.Background()) // confirms the outage
			clock.advance(time.Minute)
			newParent := tsAt(base, -71*time.Hour)
			joined := rememberedReply(slackTSFromTime(clock.now()), newParent, "joins a 501st thread")
			hist.threads["C1|"+newParent] = []slackHistoryMessage{joined}
			noteLiveThreadReply(t, l, "EvJ500", "C1", newParent, joined.TS, joined.Text) // live delivery is back
			for i := 0; i < 40; i++ {
				clock.advance(150 * time.Second)
				l.tick(context.Background())
			}

			want := map[string]int{"an unread reply": 1}[oldest]
			if counts, _ := deliveredByTS(rec.all()); counts[unread.TS] != want {
				t.Errorf("the reply written in the outage was delivered %d times, want %d", counts[unread.TS], want)
			}
			notices, records := noticesIn(settledAlerts(alerts)), readDeadLetter(t, cfg)
			if oldest != "a read that fails" {
				if len(notices) != 0 || len(records) != 0 {
					t.Errorf("notices = %q, dead letters = %+v, want none", notices, records)
				}
			} else if len(notices) != 1 || !strings.Contains(notices[0], "thread "+parents[0]+": its read failed 10 times") || len(records) != 1 {
				t.Errorf("notices = %q, dead letters = %+v, want one that names the failed reads of %s", notices, records, parents[0])
			}
			if got := remembered(l); got != 500 {
				t.Errorf("%d threads remembered once every one was read, want 500", got)
			}
		})
	}

	t.Run("past the hard limit", func(t *testing.T) {
		l, _, clock, alerts, cfg, base, parents, _ := setup(t)
		l.mu.Lock()
		ch := l.channels["C1"]
		for k := 500; k < 1000; k++ {
			ch.Remembered = append(ch.Remembered, livenessRememberedThread{ParentTS: tsAt(base, -72*time.Hour+time.Duration(k)*time.Second),
				Cursor: tsAt(base, 0), ActiveAt: clock.now().Add(time.Duration(k) * time.Millisecond)})
		}
		l.markRememberedOwedLocked()
		l.mu.Unlock()
		clock.advance(time.Minute)
		l.rememberPublished("C1", tsAt(base, -time.Hour), "")
		if got := remembered(l); got != 1000 {
			t.Fatalf("%d threads remembered, want 1000", got)
		}
		l.probe(context.Background(), probeModeRetry, "held replay retry")
		notices := noticesIn(settledAlerts(alerts))
		if len(notices) != 1 || !strings.Contains(notices[0], "<#C1> thread "+parents[0]+": forgotten") {
			t.Errorf("notices = %q, want one that names the forgotten thread %s", notices, parents[0])
		}
		if records := readDeadLetter(t, cfg); len(records) != 1 || records[0].Inbound.ProviderMessageID != parents[0] {
			t.Errorf("dead letters = %+v, want one for %s", records, parents[0])
		}
	})

	t.Run("not_owed", func(t *testing.T) {
		l, hist, clock, alerts, cfg, base, _, _ := setup(t)
		clock.advance(time.Second)
		newParent := tsAt(base, -71*time.Hour)
		joined := rememberedReply(slackTSFromTime(clock.now()), newParent, "joins a 501st thread")
		hist.threads["C1|"+newParent] = []slackHistoryMessage{joined}
		noteLiveThreadReply(t, l, "EvJ500", "C1", newParent, joined.TS, joined.Text)
		clock.t = base.Add(5 * time.Minute)
		l.probe(context.Background(), probeModeRetry, "held replay retry")
		if notices := noticesIn(settledAlerts(alerts)); len(notices) != 0 {
			t.Fatalf("notices = %q, want none: nothing was owed when the cap forgot a thread", notices)
		}
		if recs := readDeadLetter(t, cfg); len(recs) != 0 {
			t.Fatalf("dead-letter records = %+v, want none", recs)
		}
	})
}

// The bound with a window shorter than the round it sets: 45 owed threads at
// 20 a probe, a five-minute backfill window. The replies of the threads read
// in the first two reading probes reach gc; the five threads the bound left
// for a third probe have replies the floor passed meanwhile, and the notice
// names those five and no other. With a one-hour window the same outage
// leaves nothing unread and no notice.
func TestRememberedThreadNoticeFiresWhenTheBoundLeavesRepliesToTheWindow(t *testing.T) {
	run := func(t *testing.T, window time.Duration) (map[string]int, []string, map[string]string, [][]string, []string) {
		base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		clock := &fakeClock{t: base}
		hist := newFakeHistory()
		cfg := rememberedTestConfig(t)
		cfg.backfillMaxWindow = window
		l := newTestLiveness(t, cfg, hist, clock)
		rec := &deliveryRecorder{status: http.StatusOK}
		l.deliver = rec.deliver
		alerts := &alertRecorder{}
		l.alert = alerts.post
		late := map[string]string{} // channel|parent -> its late reply ts
		for k := 0; k < 45; k++ {
			channel := "C1"
			if k%2 == 1 {
				channel = "C2"
			}
			clock.t = base.Add(time.Duration(k) * time.Second)
			parentTS := tsAt(base, -72*time.Hour+time.Duration(k)*time.Second)
			joined := rememberedReply(slackTSFromTime(clock.now()), parentTS, fmt.Sprintf("joined %d", k))
			answer := rememberedReply(tsAt(base, 13*time.Minute+time.Duration(k)*time.Second), parentTS, fmt.Sprintf("late answer %d", k))
			hist.threads[channel+"|"+parentTS] = []slackHistoryMessage{joined, answer}
			noteLiveThreadReply(t, l, fmt.Sprintf("EvJ%d", k), channel, parentTS, joined.TS, joined.Text)
			late[channel+"|"+parentTS] = answer.TS
		}
		hist.byChan["C1"] = []slackHistoryMessage{histMsg(tsAt(base, 10*time.Minute+30*time.Second), "U1", "a top-level line nobody received")}
		var perProbe [][]string
		clock.t = base.Add(11 * time.Minute)
		for i := 0; i < 4; i++ {
			if i > 0 {
				clock.advance(3 * time.Minute)
			}
			m := hist.mark()
			l.tick(context.Background())
			perProbe = append(perProbe, hist.repliesSince(m))
		}
		counts, _ := deliveredByTS(rec.all())
		var parents []string
		for key := range late {
			parents = append(parents, key)
		}
		return counts, noticesIn(settledAlerts(alerts)), late, perProbe, parents
	}

	t.Run("five_minute_window", func(t *testing.T) {
		counts, notices, late, perProbe, keys := run(t, 5*time.Minute)
		var reading [][]string
		for _, calls := range perProbe {
			if len(calls) > 0 {
				reading = append(reading, calls)
			}
		}
		if len(reading) < 2 {
			t.Fatalf("reading probes = %d (replies calls per probe %v), want at least two", len(reading), perProbe)
		}
		early := map[string]bool{}
		for _, calls := range reading[:2] {
			for _, c := range calls {
				early[threadOfCall(c)] = true
			}
		}
		var left []string
		for _, key := range keys {
			if early[key] {
				if counts[late[key]] != 1 {
					t.Fatalf("thread %s, read early, delivered its late answer %d times, want once", key, counts[late[key]])
				}
				continue
			}
			left = append(left, key)
		}
		if len(left) != 5 {
			t.Fatalf("threads the bound left past two reading probes = %d, want 5", len(left))
		}
		var all string
		for _, n := range notices {
			all += n + "\n"
		}
		for _, key := range left {
			parent := key[strings.Index(key, "|")+1:]
			channel := key[:strings.Index(key, "|")]
			if counts[late[key]] != 0 {
				t.Fatalf("thread %s's answer below the floor was replayed", key)
			}
			if !strings.Contains(all, "<#"+channel+"> thread "+parent) {
				t.Fatalf("no notice names thread %s, whose answer the floor passed while the bound kept it waiting; notices:\n%s", key, all)
			}
		}
		for key := range early {
			parent := key[strings.Index(key, "|")+1:]
			if strings.Contains(all, "thread "+parent) {
				t.Fatalf("a notice names thread %s, which was read in time:\n%s", key, all)
			}
		}
	})

	t.Run("one_hour_window", func(t *testing.T) {
		counts, notices, late, _, _ := run(t, time.Hour)
		for key, ts := range late {
			if counts[ts] != 1 {
				t.Fatalf("thread %s's late answer delivered %d times, want once", key, counts[ts])
			}
		}
		if len(notices) != 0 {
			t.Fatalf("notices = %q, want none: everything was read", notices)
		}
	})
}

// A clean outage: the remembered thread is read through above the floor and
// its replies reach gc. No notice, no dead letter.
func TestRememberedThreadNoNoticeWhenEverythingWasRead(t *testing.T) {
	o := newRememberedOutage(t)
	o.probes(3)
	if notices := noticesIn(settledAlerts(o.alerts)); len(notices) != 0 {
		t.Fatalf("notices = %q, want none", notices)
	}
	if recs := readDeadLetter(t, o.cfg); len(recs) != 0 {
		t.Fatalf("dead-letter records = %+v, want none", recs)
	}
}

// The stall alarm says, in words, which replies the probe can never recover:
// those in threads no session took part in under parents beyond its reach,
// and those in threads idle longer than the seven days a thread is
// remembered. The recovery line says it again with the channels and the
// stretch of time live delivery was down. Neither sentence appears without a
// stall.
func TestStallNoticesNameTheRepliesTheProbeCannotRecover(t *testing.T) {
	t.Run("alarm_and_recovery", func(t *testing.T) {
		o := newRememberedOutage(t)
		o.probes(1)
		var alarm string
		awaitCondition(t, func() bool {
			for _, a := range o.alerts.all() {
				if strings.Contains(a, "INBOUND LIVENESS ALARM") {
					alarm = a
					return true
				}
			}
			return false
		}, "the stall alarm")
		for _, want := range []string{"threads no session took part in", "idle longer than 7 days"} {
			if !strings.Contains(alarm, want) {
				t.Fatalf("the alarm lacks %q:\n%s", want, alarm)
			}
		}
		o.clock.t = o.base.Add(20 * time.Minute)
		noteLiveTopLevel(t, o.l, "EvBack", "C1", tsAt(o.base, 20*time.Minute), "live delivery is back")
		var recovered string
		awaitCondition(t, func() bool {
			for _, a := range o.alerts.all() {
				if strings.Contains(a, "RECOVERED") {
					recovered = a
					return true
				}
			}
			return false
		}, "the recovery line")
		for _, want := range []string{
			"threads no session took part in",
			"idle longer than 7 days",
			"<#C1>",
			"from " + o.base.Format(time.RFC3339) + " to " + o.base.Add(20*time.Minute).Format(time.RFC3339),
		} {
			if !strings.Contains(recovered, want) {
				t.Fatalf("the recovery line lacks %q:\n%s", want, recovered)
			}
		}
	})

	t.Run("no_stall", func(t *testing.T) {
		o := newRememberedOutage(t)
		o.hist.byChan["C1"] = []slackHistoryMessage{o.parent} // nothing missed: no stall
		o.clock.t = o.base.Add(5 * time.Minute)
		o.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
		for _, a := range settledAlerts(o.alerts) {
			if strings.Contains(a, "threads no session took part in") {
				t.Fatalf("an alert names the unrecoverable replies without a stall:\n%s", a)
			}
		}
	})
}
