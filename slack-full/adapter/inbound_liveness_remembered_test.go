package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Remembered threads (gp-y1sa): while live delivery is down, the probe's
// thread listing reads only the newest page of channel history, so a reply
// under an older parent was never seen and nothing said so. The adapter now
// remembers the threads a session took part in, each with a cursor, and a
// probe that covers a gap reads each one's replies above its cursor, at most
// 20 a probe across every channel, the least recently read first.
//
// These tests drive the surfaces main already has (noteInboundEnvelope, tick,
// probe, the counting fake fetcher), so they compile against main's code and
// fail there by behavior.

// rememberedTestConfig is livenessTestConfig with a dead-letter dir and a
// city of no one's.
func rememberedTestConfig(t *testing.T) config {
	t.Helper()
	cfg := livenessTestConfig(t)
	cfg.cityName = "examplecity"
	cfg.provider = "slack"
	cfg.inboundDeadLetterDir = filepath.Join(t.TempDir(), "inbound_dead_letter")
	return cfg
}

// noteLiveThreadReply notes one live human reply in a thread, the way the
// events handler does: it is how a thread becomes one the session took part
// in.
func noteLiveThreadReply(t *testing.T, l *inboundLiveness, eventID, channel, threadTS, ts, text string) inboundOriginSource {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "message", "channel": channel, "user": "U2", "ts": ts, "text": text, "thread_ts": threadTS})
	env := slackEventEnvelope{Type: "event_callback", TeamID: "T1", APIAppID: "A1", EventID: eventID, Event: raw,
		Authorizations: []slackEventAuthorization{{UserID: "UBOT", IsBot: true}}}
	return l.noteInboundEnvelope(env, "")
}

// noteLiveTopLevel notes one live top-level human message.
func noteLiveTopLevel(t *testing.T, l *inboundLiveness, eventID, channel, ts, text string) inboundOriginSource {
	t.Helper()
	return l.noteInboundEnvelope(liveMessageEnvelope(t, eventID, channel, ts, "U2", text), "")
}

// rememberedReply is a reply history message under parentTS.
func rememberedReply(ts, parentTS, text string) slackHistoryMessage {
	m := histMsg(ts, "U2", text)
	m.ThreadTS = parentTS
	m.Raw, _ = json.Marshal(map[string]any{"type": "message", "ts": ts, "user": "U2", "text": text, "thread_ts": parentTS})
	return m
}

// oldParent is a parent posted long before the listing's reach, with its
// replies' bookkeeping.
func oldParent(ts string, latest string, n int) slackHistoryMessage {
	p := histMsg(ts, "U1", "an old thread")
	p.ReplyCount = n
	p.LatestReply = latest
	return p
}

func (f *fakeHistory) mark() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// repliesSince lists the conversations.replies calls made since mark.
func (f *fakeHistory) repliesSince(mark int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls[mark:] {
		if strings.HasPrefix(c, "replies:") {
			out = append(out, c)
		}
	}
	return out
}

// threadOfCall is the "channel|parent" a replies call read.
func threadOfCall(call string) string {
	parts := strings.Split(call, ":")
	if len(parts) < 3 {
		return call
	}
	return parts[1] + "|" + parts[2]
}

// deliveredByTS counts the replayed envelopes per message ts, in the order
// they were delivered.
func deliveredByTS(envs []slackEventEnvelope) (map[string]int, []string) {
	counts := map[string]int{}
	var order []string
	for _, env := range envs {
		var inner map[string]any
		_ = json.Unmarshal(env.Event, &inner)
		ts, _ := inner["ts"].(string)
		counts[ts]++
		order = append(order, ts)
	}
	return counts, order
}

// rememberedOutage is one remembered thread under a parent three days old,
// a live delivery outage that a missed top-level message confirms, and two
// replies a founder writes into the thread during it.
type rememberedOutage struct {
	base     time.Time
	clock    *fakeClock
	hist     *fakeHistory
	l        *inboundLiveness
	rec      *deliveryRecorder
	alerts   *alertRecorder
	cfg      config
	parent   slackHistoryMessage
	r0       slackHistoryMessage // the live reply that made the thread the session's
	r1, r2   slackHistoryMessage // written during the outage
	missedTL slackHistoryMessage // the top-level message that confirms the outage
}

func newRememberedOutage(t *testing.T) *rememberedOutage {
	t.Helper()
	o := &rememberedOutage{base: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	o.clock = &fakeClock{t: o.base}
	o.hist = newFakeHistory()
	o.cfg = rememberedTestConfig(t)
	o.l = newTestLiveness(t, o.cfg, o.hist, o.clock)
	o.rec = &deliveryRecorder{status: http.StatusOK}
	o.l.deliver = o.rec.deliver
	o.alerts = &alertRecorder{}
	o.l.alert = o.alerts.post

	o.r0 = rememberedReply(tsAt(o.base, -time.Minute), "", "an earlier answer")
	o.parent = oldParent(tsAt(o.base, -72*time.Hour), o.r0.TS, 1)
	o.r0 = rememberedReply(o.r0.TS, o.parent.TS, "an earlier answer")
	o.hist.byChan["C1"] = []slackHistoryMessage{o.parent}
	o.hist.threads["C1|"+o.parent.TS] = []slackHistoryMessage{o.r0}
	if got := noteLiveThreadReply(t, o.l, "EvR0", "C1", o.parent.TS, o.r0.TS, o.r0.Text); got != inboundOriginLive {
		t.Fatalf("the live reply that joins the thread = %v, want live", got)
	}

	// Live delivery stops. A top-level message and two replies in the old
	// thread are written and never arrive.
	o.missedTL = histMsg(tsAt(o.base, 3*time.Minute), "U1", "a top-level line nobody received")
	o.r1 = rememberedReply(tsAt(o.base, 5*time.Minute), o.parent.TS, "first answer in the old thread")
	o.r2 = rememberedReply(tsAt(o.base, 6*time.Minute), o.parent.TS, "second answer in the old thread")
	o.hist.byChan["C1"] = []slackHistoryMessage{o.parent, o.missedTL}
	o.hist.threads["C1|"+o.parent.TS] = []slackHistoryMessage{o.r0, o.r1, o.r2}
	o.parent.LatestReply, o.parent.ReplyCount = o.r2.TS, 3
	o.hist.byChan["C1"][0] = o.parent
	return o
}

// probes runs n watchdog ticks three minutes apart, starting 12 minutes
// after the last live event.
func (o *rememberedOutage) probes(n int) {
	o.clock.t = o.base.Add(12 * time.Minute)
	for i := 0; i < n; i++ {
		if i > 0 {
			o.clock.advance(3 * time.Minute)
		}
		o.l.tick(context.Background())
	}
}

// A reply written during an outage into a thread the session took part in,
// under a parent three days old, reaches gc once, in order, after the probe.
func TestRememberedThreadReplyUnderAnOldParentIsDeliveredOnceAfterAnOutage(t *testing.T) {
	o := newRememberedOutage(t)
	o.probes(3)

	counts, order := deliveredByTS(o.rec.all())
	if counts[o.missedTL.TS] != 1 {
		t.Fatalf("the missed top-level line was delivered %d times, want once (the outage is confirmed by it)", counts[o.missedTL.TS])
	}
	for _, r := range []slackHistoryMessage{o.r1, o.r2} {
		if counts[r.TS] != 1 {
			t.Fatalf("reply %s (%q) under the three-day-old parent was delivered %d times after the outage, want once; delivered=%v", r.TS, r.Text, counts[r.TS], order)
		}
	}
	at := map[string]int{}
	for i, ts := range order {
		at[ts] = i
	}
	if at[o.r1.TS] > at[o.r2.TS] {
		t.Fatalf("replies delivered out of order: %v", order)
	}
	if counts[o.r0.TS] != 0 {
		t.Fatalf("the reply that arrived live before the outage was replayed %d times, want never", counts[o.r0.TS])
	}
}

// The live event for a reply the probe delivered, arriving when live
// delivery returns, is dropped: gc gets the reply once.
func TestRememberedThreadReplyIsNotDeliveredAgainWhenItsLiveEventArrives(t *testing.T) {
	o := newRememberedOutage(t)
	o.probes(2)

	counts, _ := deliveredByTS(o.rec.all())
	if counts[o.r1.TS] != 1 {
		t.Fatalf("reply %s delivered %d times by the probe, want once", o.r1.TS, counts[o.r1.TS])
	}
	o.clock.advance(time.Minute)
	if got := noteLiveThreadReply(t, o.l, "EvR1late", "C1", o.parent.TS, o.r1.TS, o.r1.Text); got != inboundOriginBackfilled {
		t.Fatalf("the late live event for a reply the probe delivered = %v, want backfilled (dropped by the caller)", got)
	}
	o.clock.advance(3 * time.Minute)
	o.l.tick(context.Background())
	counts, _ = deliveredByTS(o.rec.all())
	if counts[o.r1.TS] != 1 {
		t.Fatalf("reply %s delivered %d times in all, want once", o.r1.TS, counts[o.r1.TS])
	}
}

// 45 remembered threads in two channels, each under an old parent, each with
// a reply written during the outage: no probe reads more than 20 of them,
// none twice, the least recently read go first, and every reply reaches gc
// once.
func TestRememberedThreadReadsPerProbeAreBoundedAcrossChannels(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base.Add(-10 * time.Minute)}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver

	const n = 45
	type thread struct {
		channel string
		parent  string
		late    slackHistoryMessage
	}
	var threads []thread
	for k := 0; k < n; k++ {
		channel := "C1"
		if k%2 == 1 {
			channel = "C2"
		}
		clock.advance(time.Second)
		parentTS := tsAt(base, -72*time.Hour+time.Duration(k)*time.Second)
		joined := rememberedReply(slackTSFromTime(clock.now()), parentTS, fmt.Sprintf("joined %d", k))
		late := rememberedReply(tsAt(base, 5*time.Minute+time.Duration(k)*time.Second), parentTS, fmt.Sprintf("late answer %d", k))
		hist.threads[channel+"|"+parentTS] = []slackHistoryMessage{joined, late}
		if got := noteLiveThreadReply(t, l, fmt.Sprintf("EvJ%d", k), channel, parentTS, joined.TS, joined.Text); got != inboundOriginLive {
			t.Fatalf("thread %d join = %v", k, got)
		}
		threads = append(threads, thread{channel: channel, parent: parentTS, late: late})
	}
	// The last live event was at base-10m+45s. The outage is confirmed by a
	// missed top-level line.
	missed := histMsg(tsAt(base, 3*time.Minute), "U1", "a top-level line nobody received")
	hist.byChan["C1"] = []slackHistoryMessage{missed}

	var perProbe [][]string
	clock.t = base.Add(12 * time.Minute)
	for i := 0; i < 5; i++ {
		if i > 0 {
			clock.advance(3 * time.Minute)
		}
		m := hist.mark()
		l.tick(context.Background())
		perProbe = append(perProbe, hist.repliesSince(m))
	}

	var reading [][]string // the probes that read remembered threads
	for i, calls := range perProbe {
		if len(calls) > 20 {
			t.Fatalf("probe %d made %d replies calls, want at most 20: %v", i+1, len(calls), calls)
		}
		seen := map[string]bool{}
		for _, c := range calls {
			if seen[threadOfCall(c)] {
				t.Fatalf("probe %d read %s twice: %v", i+1, threadOfCall(c), calls)
			}
			seen[threadOfCall(c)] = true
		}
		if len(calls) > 0 {
			reading = append(reading, calls)
		}
	}
	if len(reading) < 3 {
		t.Fatalf("probes that read remembered threads = %d, want at least 3 (45 threads at 20 a probe); replies calls per probe = %v", len(reading), perProbe)
	}
	if len(reading[0]) != 20 || len(reading[1]) != 20 {
		t.Fatalf("the first two reading probes made %d and %d replies calls, want 20 each (the bound, with 45 owed)", len(reading[0]), len(reading[1]))
	}
	first := map[string]bool{}
	for _, c := range reading[0] {
		first[threadOfCall(c)] = true
	}
	for _, c := range reading[1] {
		if first[threadOfCall(c)] {
			t.Fatalf("the second reading probe read %s again before 25 threads never read: least recently read must go first", threadOfCall(c))
		}
	}
	readByThree := map[string]bool{}
	for _, calls := range reading[:3] {
		for _, c := range calls {
			readByThree[threadOfCall(c)] = true
		}
	}
	for _, th := range threads {
		if !readByThree[th.channel+"|"+th.parent] {
			t.Fatalf("thread %s|%s not read within three reading probes", th.channel, th.parent)
		}
	}
	counts, _ := deliveredByTS(rec.all())
	for _, th := range threads {
		if counts[th.late.TS] != 1 {
			t.Fatalf("the late answer in %s|%s was delivered %d times, want once", th.channel, th.parent, counts[th.late.TS])
		}
	}
}

// Only a probe that covers a gap pays for remembered threads: a quiet
// watchdog probe while nothing was missed makes no replies call, a socket
// reconnect reads each remembered thread once (a thread whose parent is on
// the history page read, with nothing past its cursor, at no cost), and a
// probe after that, with nothing owed, makes none.
func TestRememberedThreadsAreReadOnlyByAProbeThatCoversAGap(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: base.Add(-time.Minute)}
	hist := newFakeHistory()
	cfg := rememberedTestConfig(t)
	l := newTestLiveness(t, cfg, hist, clock)
	rec := &deliveryRecorder{status: http.StatusOK}
	l.deliver = rec.deliver

	oldTS := tsAt(base, -72*time.Hour)
	oldReply := rememberedReply(tsAt(base, -time.Minute), oldTS, "in the old thread")
	hist.threads["C1|"+oldTS] = []slackHistoryMessage{oldReply}
	recentReply := rememberedReply(tsAt(base, -30*time.Second), "", "in the recent thread")
	recent := oldParent(tsAt(base, -30*time.Minute), recentReply.TS, 1)
	recent.Text = "a recent thread"
	recentReply = rememberedReply(recentReply.TS, recent.TS, recentReply.Text)
	hist.threads["C1|"+recent.TS] = []slackHistoryMessage{recentReply}
	hist.byChan["C1"] = []slackHistoryMessage{recent}

	noteLiveThreadReply(t, l, "EvOld", "C1", oldTS, oldReply.TS, oldReply.Text)
	clock.t = base
	noteLiveThreadReply(t, l, "EvRecent", "C1", recent.TS, recentReply.TS, recentReply.Text)

	// A quiet stretch: no event for 12 minutes, and nothing missed.
	clock.t = base.Add(12 * time.Minute)
	m := hist.mark()
	l.tick(context.Background())
	if got := hist.repliesSince(m); len(got) != 0 {
		t.Fatalf("a quiet watchdog probe (nothing missed, no stall) made replies calls %v, want none", got)
	}

	// The socket reconnects: a gap the probe must cover.
	clock.advance(time.Minute)
	m = hist.mark()
	l.probe(context.Background(), probeModeReconnect, "socket reconnect")
	got := hist.repliesSince(m)
	if len(got) != 1 || threadOfCall(got[0]) != "C1|"+oldTS {
		t.Fatalf("the reconnect probe's replies calls = %v, want exactly one, for the old thread (the recent thread's parent is on the page with nothing past its cursor)", got)
	}

	// Nothing is owed after it: the next probes read no thread.
	for i := 0; i < 2; i++ {
		clock.advance(3 * time.Minute)
		m = hist.mark()
		l.tick(context.Background())
		if got := hist.repliesSince(m); len(got) != 0 {
			t.Fatalf("probe %d after the reconnect read made replies calls %v, want none (nothing owed)", i+1, got)
		}
	}
	if n := len(rec.all()); n != 0 {
		t.Fatalf("deliveries = %d, want none (nothing was missed)", n)
	}
}
