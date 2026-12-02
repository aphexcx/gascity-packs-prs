package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A session's own post never moves a remembered thread's cursor (gp-34qs,
// order 1). A post Slack accepted proves that outbound works, not inbound: a
// founder's reply written while nothing arrives live, before a session's post
// or file post in the same thread, is still read by the probe that covers the
// gap, and reaches gc once.
//
// The rows come from the Fable read of round 1 (its three session-post tests),
// here with asserts. They drive the surfaces round 1 already has
// (recordDeliveredPublish, rememberPublished, tick, probe), so they compile
// at round 1's head and fail there by behavior.

// gapThread is one thread a session took part in, under a parent three days
// old: its only earlier reply arrived live one minute before base. Live
// delivery stops at base.
type gapThread struct {
	base   time.Time
	clock  *fakeClock
	hist   *fakeHistory
	cfg    config
	l      *inboundLiveness
	rec    *deliveryRecorder
	alerts *alertRecorder
	parent string
	thread []slackHistoryMessage
}

func newGapThread(t *testing.T) *gapThread {
	t.Helper()
	g := &gapThread{base: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	g.clock = &fakeClock{t: g.base}
	g.hist = newFakeHistory()
	g.cfg = rememberedTestConfig(t)
	g.l = newTestLiveness(t, g.cfg, g.hist, g.clock)
	g.cfg.inboundLiveness = g.l
	g.rec = &deliveryRecorder{status: http.StatusOK}
	g.l.deliver = g.rec.deliver
	g.alerts = &alertRecorder{}
	g.l.alert = g.alerts.post
	g.parent = tsAt(g.base, -72*time.Hour)
	r0 := rememberedReply(tsAt(g.base, -time.Minute), g.parent, "an earlier answer, seen live")
	g.thread = []slackHistoryMessage{r0}
	g.hist.threads["C1|"+g.parent] = g.thread
	if got := noteLiveThreadReply(t, g.l, "EvR0", "C1", g.parent, r0.TS, r0.Text); got != inboundOriginLive {
		t.Fatalf("the reply that joins the thread = %v, want live", got)
	}
	return g
}

// written adds a human reply to the thread in Slack's history at base+at. It
// is not delivered: live delivery is down when it is written.
func (g *gapThread) written(at time.Duration, text string) slackHistoryMessage {
	m := rememberedReply(tsAt(g.base, at), g.parent, text)
	g.thread = append(g.thread, m)
	g.hist.mu.Lock()
	g.hist.threads["C1|"+g.parent] = g.thread
	g.hist.mu.Unlock()
	return m
}

// sessionPost is how a session's own post reaches the tracker.
type sessionPost string

const (
	viaPublish     sessionPost = "publish"      // /publish: recordDeliveredPublish, with the post's ts
	viaPublishFile sessionPost = "publish-file" // /publish-file: rememberPublished with no ts (the local clock)
	noPost         sessionPost = "no-post"
)

// sessionPosts is a session's own post into the thread at base+at, through
// the call the handler makes once Slack accepted it. The post itself is in
// Slack's history as the bot's message.
func (g *gapThread) sessionPosts(at time.Duration, via sessionPost) {
	if via == noPost {
		return
	}
	g.clock.t = g.base.Add(at)
	ts := tsAt(g.base, at)
	post := histMsg(ts, "", "the session's own post")
	post.BotID = "B1"
	post.ThreadTS = g.parent
	if via == viaPublishFile {
		post.Subtype = "file_share"
	}
	g.thread = append(g.thread, post)
	g.hist.mu.Lock()
	g.hist.threads["C1|"+g.parent] = g.thread
	g.hist.mu.Unlock()
	switch via {
	case viaPublish:
		recordDeliveredPublish(g.cfg, "C1", g.parent, ts, "sess-1")
	case viaPublishFile:
		// main.go's /publish-file: a threaded upload has no message ts.
		g.l.rememberPublished("C1", g.parent, "")
	}
}

func (g *gapThread) tickAt(at time.Duration) {
	g.clock.t = g.base.Add(at)
	g.l.tick(context.Background())
}

func (g *gapThread) reconnectAt(at time.Duration) {
	g.clock.t = g.base.Add(at)
	g.l.probe(context.Background(), probeModeReconnect, "socket reconnect")
}

func (g *gapThread) delivered(m slackHistoryMessage) int {
	counts, _ := deliveredByTS(g.rec.all())
	return counts[m.TS]
}

var sessionPostRows = []sessionPost{noPost, viaPublish, viaPublishFile}

// A confirmed outage, the case the pull request is for. A founder answers in
// the old thread at +3m; a session posts into that thread at +5m; a top-level
// line at +6m lets the watchdog confirm the stall at +12m; the probes at +15m
// and +18m read the thread. Both answers reach gc once.
func TestASessionsPostBeforeTheAlarmDoesNotPassAReplyWrittenInTheOutage(t *testing.T) {
	for _, via := range sessionPostRows {
		t.Run(string(via), func(t *testing.T) {
			g := newGapThread(t)
			first := g.written(3*time.Minute, "a founder's answer written at +3m")
			g.sessionPosts(5*time.Minute, via)
			g.hist.mu.Lock()
			g.hist.byChan["C1"] = []slackHistoryMessage{histMsg(tsAt(g.base, 6*time.Minute), "U1", "a top-level line nobody received")}
			g.hist.mu.Unlock()
			second := g.written(7*time.Minute, "a second answer written at +7m")
			g.tickAt(12 * time.Minute)
			g.tickAt(15 * time.Minute)
			g.tickAt(18 * time.Minute)
			if n := g.delivered(first); n != 1 {
				t.Errorf("the answer written at +3m, before the session's post (%s) at +5m, was delivered %d times, want once", via, n)
			}
			if n := g.delivered(second); n != 1 {
				t.Errorf("the answer written at +7m was delivered %d times, want once", n)
			}
		})
	}
}

// Deep in a confirmed outage: the probe at +15m reads the thread and delivers
// the founder's first answer; the founder adds a line at +15m30s; the session
// answers the first one in the thread at +16m (it received it from the probe a
// minute before). The probes after it read the thread again and deliver the
// second line once.
func TestASessionsAnswerBetweenTwoProbesDoesNotPassTheNextReply(t *testing.T) {
	for _, via := range sessionPostRows {
		t.Run(string(via), func(t *testing.T) {
			g := newGapThread(t)
			first := g.written(4*time.Minute, "the founder's first answer")
			g.hist.mu.Lock()
			g.hist.byChan["C1"] = []slackHistoryMessage{histMsg(tsAt(g.base, 3*time.Minute), "U1", "a top-level line nobody received")}
			g.hist.mu.Unlock()
			g.tickAt(12 * time.Minute) // the alarm
			g.tickAt(15 * time.Minute) // reads the thread
			if n := g.delivered(first); n != 1 {
				t.Fatalf("the first answer was delivered %d times by +15m, want once", n)
			}
			second := g.written(15*time.Minute+30*time.Second, "the founder's second line, 30 seconds after the probe")
			g.sessionPosts(16*time.Minute, via)
			g.tickAt(18 * time.Minute)
			g.tickAt(21 * time.Minute)
			g.tickAt(24 * time.Minute)
			if n := g.delivered(second); n != 1 {
				t.Errorf("the line written at +15m30s, before the session's post (%s) at +16m, was delivered %d times, want once", via, n)
			}
		})
	}
}

// A gap no alarm confirms: a founder's answer at +5m, a session's post at +8m,
// two quiet watchdog probes, then the socket reconnects. At +25m the reconnect
// probe delivers the answer once; five hours on it is older than the backfill
// window and is NAMED, in the notice and the dead letter, never passed in
// silence.
func TestASessionsPostInAnUnconfirmedGapDoesNotPassTheReply(t *testing.T) {
	for _, via := range sessionPostRows {
		for _, reconnect := range []time.Duration{25 * time.Minute, 5 * time.Hour} {
			t.Run(string(via)+"/reconnect-at-"+reconnect.String(), func(t *testing.T) {
				g := newGapThread(t)
				answer := g.written(5*time.Minute, "a founder's answer written while delivery was down")
				g.sessionPosts(8*time.Minute, via)
				g.tickAt(12 * time.Minute)
				g.tickAt(15 * time.Minute)
				g.reconnectAt(reconnect)
				g.tickAt(reconnect + 3*time.Minute)
				if reconnect < time.Hour {
					if n := g.delivered(answer); n != 1 {
						t.Errorf("the answer written at +5m, before the session's post (%s) at +8m, was delivered %d times after the reconnect, want once", via, n)
					}
					return
				}
				if n := g.delivered(answer); n != 0 {
					t.Errorf("the answer older than the backfill window was replayed %d times, want 0 (named instead)", n)
				}
				named := 0
				for _, notice := range noticesIn(settledAlerts(g.alerts)) {
					for _, line := range strings.Split(notice, "\n") {
						if strings.Contains(line, "thread "+g.parent) {
							named++
						}
					}
				}
				if named != 1 {
					t.Errorf("notice lines naming thread %s = %d, want 1 (the answer older than the window, after the session's post (%s)): %q", g.parent, named, via, settledAlerts(g.alerts))
				}
				dead := 0
				for _, rec := range readDeadLetter(t, g.cfg) {
					if rec.Inbound.ReplyToMessageID == g.parent {
						dead++
					}
				}
				if dead != 1 {
					t.Errorf("dead-letter records for thread %s = %d, want 1", g.parent, dead)
				}
			})
		}
	}
}
