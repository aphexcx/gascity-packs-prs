package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// watchFor stops a lane that is still at work after limit, so that a line
// without an end fails a test and does not hang it.
func (l *openLane) watchFor(limit time.Duration) (stopped func() bool) {
	begun := l.clock.now()
	l.cfg.draining = &atomic.Bool{}
	move := mentionOnlySleep
	mentionOnlySleep = func(cfg config, d time.Duration) bool {
		if l.clock.now().Sub(begun) > limit {
			l.cfg.draining.Store(true)
		}
		return move(cfg, d)
	}
	return l.cfg.draining.Load
}

func (l *openLane) lastPost(since time.Time) time.Duration {
	l.gc.mu.Lock()
	defer l.gc.mu.Unlock()
	if len(l.gc.postedAt) == 0 {
		return -1
	}
	return l.gc.postedAt[len(l.gc.postedAt)-1].Sub(since)
}

// endMails counts the mails to the reader that say a line has ended.
func (l *openLane) endMails() (n int) {
	for _, m := range l.mails.all() {
		if strings.HasSuffix(m.Key, ":ended") && m.To == "second-reader" {
			n++
		}
	}
	return n
}

// A line whose posts all end unknown, and which is never in the session, is not
// posted for ever: a person's line ends after a day and a bot's after ten
// minutes, and somebody is told once (gp-df84w). The pause between two posts
// grows with the line's age, because each of them can hold gc for minutes.
func TestMentionOnlyLineWithNoKnownEndHasAnEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		person   bool
		from, to time.Duration // when it ends
		posts    int           // at most
		mails    int
	}{
		"a person's line": {person: true, from: 24 * time.Hour, to: 24*time.Hour + 30*time.Minute, posts: 25, mails: 1},
		"a bot's line":    {from: companyLateLineAge, to: 20 * time.Minute, posts: 3},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "timeout|" })
			l.gc.gateway = func(int) bool { return true }
			l.lane.person = tc.person
			stopped, begun := l.watchFor(48*time.Hour), l.clock.now()
			o := l.say("order twelve more")
			posts, _ := l.gc.counts()
			if stopped() || len(o.ended) != 1 {
				t.Fatalf("ended=%d after %d posts, still at work after %s", len(o.ended), posts, l.clock.now().Sub(begun))
			}
			if took := l.clock.now().Sub(begun); took < tc.from || took > tc.to {
				t.Errorf("ended after %s, want between %s and %s", took, tc.from, tc.to)
			}
			if posts > tc.posts {
				t.Errorf("%d posts, want %d at most", posts, tc.posts)
			}
			if tc.person && l.lastPost(begun) < 12*time.Hour {
				t.Errorf("last post after %s, want tries over the whole day", l.lastPost(begun))
			}
			if got := l.endMails(); got != tc.mails {
				t.Errorf("%d mails about the end, want %d", got, tc.mails)
			}
		})
	}
}

// The pause after a post late in the line's day does not put the end off.
func TestMentionOnlyLatePostDoesNotPutOffTheEnd(t *testing.T) {
	for _, late := range []time.Duration{20 * time.Hour, 23*time.Hour + 30*time.Minute, 23*time.Hour + 54*time.Minute} {
		t.Run(late.String(), func(t *testing.T) {
			l := newOpenLane(t, nil)
			begun := l.clock.now()
			l.gc.refuse = func(n int, _, _ string) string {
				if n == 1 {
					l.clock.sleep(l.cfg, late) // gc refuses it until then
					return refusedHooksRunning
				}
				return "timeout|"
			}
			l.gc.gateway = func(n int) bool { return n > 1 }
			var looks atomic.Int32
			l.gc.onLook = func() { looks.Add(1) }
			stopped := l.watchFor(48 * time.Hour)
			o := l.say("order twelve more")
			took, posts := l.clock.now().Sub(begun), l.lastPost(begun)
			if stopped() || len(o.ended) != 1 || posts < late {
				t.Fatalf("ended=%d after %s, the last post after %s", len(o.ended), took, posts)
			}
			if took < 24*time.Hour || took > 24*time.Hour+30*time.Minute {
				t.Errorf("ended after %s, want it at the end of its day", took)
			}
			if n := looks.Load(); n > 40 {
				t.Errorf("%d reads of the transcript, want a pause between two looks", n)
			}
		})
	}
}

// The pause between two posts does not put off a line that can land.
func TestMentionOnlyLineLandsWhenGCWorksAgain(t *testing.T) {
	l := newOpenLane(t, nil)
	begun := l.clock.now()
	down := func() bool { return l.clock.now().Sub(begun) < 2*time.Hour }
	l.gc.refuse = func(int, string, string) string {
		if down() {
			return "timeout|"
		}
		return ""
	}
	l.gc.gateway = func(int) bool { return down() }
	stopped := l.watchFor(48 * time.Hour)
	o := l.say("order twelve more")
	if _, landed := l.gc.counts(); stopped() || len(o.delivered) != 1 || landed != 1 {
		t.Fatalf("delivered=%d landed=%d, want the line once", len(o.delivered), landed)
	}
	if took := l.clock.now().Sub(begun); took > 3*time.Hour {
		t.Errorf("landed after %s although gc works again after two hours", took)
	}
}

// A look that shows nothing, in the pause before the next post, does not end a
// line that an earlier look found nowhere: its day is not over.
func TestMentionOnlyLineSurvivesALookThatShowsNothing(t *testing.T) {
	l := newOpenLane(t, nil)
	begun := l.clock.now()
	since := func() time.Duration { return l.clock.now().Sub(begun) }
	down := func() bool { return since() < 3*time.Hour }
	l.gc.refuse = func(int, string, string) string {
		if down() {
			return "timeout|"
		}
		return ""
	}
	l.gc.gateway = func(int) bool { return down() }
	blind := 0
	l.gc.onLook = func() {
		l.gc.mu.Lock()
		defer l.gc.mu.Unlock()
		if l.gc.transcript = ""; since() > time.Hour && since() < 90*time.Minute {
			l.gc.transcript = "unreadable"
			blind++
		}
	}
	stopped := l.watchFor(48 * time.Hour)
	o := l.say("order twelve more")
	if _, landed := l.gc.counts(); stopped() || blind == 0 || landed != 1 || len(o.delivered) != 1 {
		t.Fatalf("after %s and %d looks that show nothing: landed=%d delivered=%d ended=%d, want the line once", since(), blind, landed, len(o.delivered), len(o.ended))
	}
}

// gc can say that it will never take a line for a session: it is closed, its
// name fits several, or there is none of that name. The line ends there and
// somebody is told once. No copy of the event posts it again (gp-df84w).
func TestMentionOnlyLineThatGCNeverTakesEndsAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		detail string
		failed string
	}{
		"closed":                   {status: http.StatusConflict, detail: `conflict: session is closed: gc-1`},
		"ambiguous":                {status: http.StatusConflict, detail: `ambiguous: ambiguous session identifier: "mayor" matches 2 sessions: a, b`},
		"unknown":                  {status: http.StatusNotFound, detail: `session "mayor-session" not found and not a configured named session`},
		"closed after gc took it":  {failed: "session is closed: gc-1"},
		"closed while gc sends it": {failed: "sending message to session: session is closed: gc-1"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return tc.failed })
			if tc.status != 0 {
				l.gc.status = func(int) int { return tc.status }
				l.gc.conflict = `{"title":"-","detail":` + quoteJSON(tc.detail) + `}`
			}
			in := l.line("are you there?")
			o := retryMentionOnlyFailed(l.cfg, l.lane, l.first(in), in)
			if posts, _ := l.gc.counts(); posts != 1 || len(o.ended) != 1 || len(o.failed) != 0 {
				t.Fatalf("posts=%d ended=%d failed=%d, want one post and the end", posts, len(o.ended), len(o.failed))
			}
			if got := l.endMails(); got != 1 {
				t.Errorf("%d mails about the end, want 1", got)
			}
			if twin := l.first(in); len(twin.settled) != 1 {
				t.Errorf("the event's other copy = %+v, want it skipped", twin)
			}
			if posts, _ := l.gc.counts(); posts != 1 {
				t.Errorf("%d posts after the event's other copy, want 1", posts)
			}
		})
	}
}

// gc answers 404 as well while the city does not run, as during its restart.
// That passes.
func TestMentionOnlyLineWaitsForACityThatStarts(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.conflict = `{"status":404,"title":"Not Found","detail":"not_found: city not found or not running: test-city"}`
	l.gc.status = func(n int) int {
		if n <= 8 {
			return http.StatusNotFound
		}
		return 0
	}
	stopped := l.watchFor(48 * time.Hour)
	o := l.say("are you there?")
	if _, landed := l.gc.counts(); stopped() || len(o.delivered) != 1 || landed != 1 {
		t.Fatalf("delivered=%d failed=%d landed=%d, want the line once", len(o.delivered), len(o.failed), landed)
	}
}

// On a company room's receipt such a line is done with: the next start does not
// take it up, and company-status does not list it.
func TestMentionOnlyLineThatGCNeverTakesLeavesTheRecord(t *testing.T) {
	gc, srv := newPasteGC(t, func(_ int, session, _ string) string {
		if session == "outsider-session" {
			return "session is closed: gc-1"
		}
		return ""
	})
	clock := virtualLaneClock(t)
	gc.now, gc.start = clock.now, clock.now()
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, srv.URL, &df, &bf, 4)
	withMentionOnlyLane(t, h, outsiderBinding())
	h.gw.now, h.gw.cfg.cityPath, h.gw.cfg.mentionOnlyOrder = clock.now, t.TempDir(), &mentionOnlyOrder{}
	h.openBarrier()
	posts := func() (n int) {
		gc.mu.Lock()
		defer gc.mu.Unlock()
		for _, session := range gc.sessions {
			if session == "outsider-session" {
				n++
			}
		}
		return n
	}
	ts := slackTSFromTime(clock.now())
	admitCompanyRoomMessage(t, h, humanMessage(ts, "<@"+companyMOBotUserID+"> are you there?"))
	h.wait()
	r, err := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts})
	if err != nil || r == nil {
		t.Fatalf("receipt = %+v, %v", r, err)
	}
	if posts() != 1 || len(r.MentionOnlyPending) != 0 {
		t.Fatalf("posts=%d pending=%+v, want one post and nothing pending", posts(), r.MentionOnlyPending)
	}
	h.gw.cfg.channelClaims, h.gw.cfg.mentionOnlyOrder = newEventDedupCache(time.Minute), &mentionOnlyOrder{}
	h.gw.replayMentionOnlyPending()
	h.wait()
	if posts() != 1 {
		t.Errorf("%d posts after a restart, want 1", posts())
	}
}

// A line that waited behind an older one until its own day was over still gets
// its tries, as on the company road: at least one, and ten minutes of them when
// gc refuses it (gp-df84w).
func TestMentionOnlyLineBehindAnOlderOneIsTriedBeforeItEnds(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	for name, tc := range map[string]struct {
		refusals int // of its own posts
		lands    bool
	}{
		"the session takes it":            {lands: true},
		"the session takes it a bit late": {refusals: 5, lands: true},
		"the session goes on refusing":    {refusals: 1 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(n int, _, _ string) string {
				if n <= tc.refusals {
					return refused
				}
				return ""
			})
			begun := l.clock.now()
			older := slackTSFromTime(begun.Add(-time.Second))
			l.cfg.mentionOnlyOrder.set("mayor-session", older, true)
			stopped := l.watchFor(48 * time.Hour)
			move := mentionOnlySleep
			mentionOnlySleep = func(cfg config, d time.Duration) bool {
				if l.clock.now().Sub(begun) > 24*time.Hour+5*time.Minute { // the older line ends
					l.cfg.mentionOnlyOrder.set("mayor-session", older, false)
				}
				return move(cfg, d)
			}
			o := l.say("line two")
			posts, landed := l.gc.counts()
			if stopped() || posts == 0 || (landed == 1) != tc.lands || (len(o.delivered) == 1) != tc.lands {
				t.Fatalf("posts=%d landed=%d delivered=%d ended=%d, want lands=%t", posts, landed, len(o.delivered), len(o.ended), tc.lands)
			}
			if took := l.lastPost(begun); !tc.lands && (took < 24*time.Hour+14*time.Minute || took > 25*time.Hour) {
				t.Errorf("last try after %s, want ten minutes of tries once the older line is gone", took)
			}
		})
	}
}
