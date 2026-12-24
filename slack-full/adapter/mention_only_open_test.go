package main

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// laneClock replaces the lane's clock and its waits: a wait takes no time and
// moves the clock, so ten minutes of retries pass at once.
type laneClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *laneClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *laneClock) sleep(cfg config, d time.Duration) bool {
	if cfg.draining != nil && cfg.draining.Load() {
		return false
	}
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	return true
}

func virtualLaneClock(t *testing.T) *laneClock {
	t.Helper()
	c := &laneClock{at: time.Now().UTC().Truncate(time.Second)}
	prevNow, prevSleep := mentionOnlyNow, mentionOnlySleep
	mentionOnlyNow, mentionOnlySleep = c.now, c.sleep
	t.Cleanup(func() { mentionOnlyNow, mentionOnlySleep = prevNow, prevSleep })
	return c
}

// openLane runs lines of a person through the mention-only lane against a
// pasteGC, on a virtual clock.
type openLane struct {
	cfg   config
	gc    *pasteGC
	clock *laneClock
	lane  mentionOnlyLane
	mails *noticeSpy
}

func newOpenLane(t *testing.T, refuse func(n int, session, body string) string) *openLane {
	t.Helper()
	gc, srv := newPasteGC(t, refuse)
	clock := virtualLaneClock(t)
	gc.now, gc.start = clock.now, clock.now()
	cfg := mentionOnlyTestConfig(t, srv.URL)
	cfg.cityPath = t.TempDir()
	cfg.mentionOnlyOrder = &mentionOnlyOrder{}
	mails := &noticeSpy{}
	cfg.companyGateway = &companyGateway{cfg: cfg, sendLateNotice: mails.send, now: clock.now}
	cfg.companyGateway.cfg.companyLateLineReaders = map[string]string{"mayor": "second-reader", "*": "nobody"}
	lane := mentionOnlyLaneFor(cfg, "test:", nil)
	lane.person = true
	return &openLane{cfg: cfg, gc: gc, clock: clock, lane: lane, mails: mails}
}

func (l *openLane) line(text string) externalInboundMessage {
	return externalInboundMessage{ProviderMessageID: slackTSFromTime(l.clock.now()), Text: text, ReceivedAt: l.clock.now(),
		Conversation: conversationRef{ConversationID: "C1"}, Actor: externalActor{ID: "U1"}}
}

func (l *openLane) first(in externalInboundMessage) mentionOnlyOutcomes {
	return deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "mayor-session", SessionName: "mayor"},
		reason: mentionOnlyReasonBotMention}}, in, l.lane)
}

func (l *openLane) say(text string) mentionOnlyOutcomes {
	in := l.line(text)
	return retryMentionOnlyFailed(l.cfg, l.lane, l.first(in), in)
}

// The mention-only road keeps the rules of the company road: refused before
// the paste, the line is tried until it lands, says that it is late, and lands
// once.
func TestMentionOnlyLineRefusedBeforePasteIsTriedUntilItLands(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	const refusals = 12 // about five minutes, far past the three retries of old
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n <= refusals {
			return refused
		}
		return ""
	})
	o := l.say("please stop the rollout")
	posts, landed := l.gc.counts()
	if len(o.delivered) != 1 || posts != refusals+1 || landed != 1 {
		t.Fatalf("delivered=%d posts=%d landed=%d, want 1, %d and 1", len(o.delivered), posts, landed, refusals+1)
	}
	if !strings.HasPrefix(l.gc.landed[0], "<system-reminder>\nLATE COPY, not a new message. It was written at ") {
		t.Fatalf("the late copy does not say so: %q", l.gc.landed[0][:120])
	}
	if strings.Contains(l.gc.posts[0], "was written at") {
		t.Fatal("the first copy calls itself late")
	}
}

// After a post with no known end the lane looks into the session first.
func TestMentionOnlyLineWithUnknownEnd(t *testing.T) {
	ends := map[string]func(gc *pasteGC){
		"no answer to the post":    func(gc *pasteGC) { gc.drop = func(n int) bool { return n == 1 } },
		"a gateway's 502":          func(gc *pasteGC) { gc.gateway = func(n int) bool { return n == 1 } },
		"accepted, no result ever": func(gc *pasteGC) { gc.silent = func(n int) bool { return n == 1 } },
	}
	for name, arm := range ends {
		t.Run(name+", landed", func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			arm(l.gc)
			o := l.say("order twelve more")
			if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 1 || landed != 1 {
				t.Fatalf("delivered=%d posts=%d landed=%d, want 1, 1 and 1", len(o.delivered), posts, landed)
			}
		})
		t.Run(name+", did not land", func(t *testing.T) {
			l := newOpenLane(t, func(n int, _, _ string) string {
				if n == 1 {
					return "timeout|session.message timed out after 4m0s"
				}
				return ""
			})
			arm(l.gc)
			start := l.clock.now()
			o := l.say("order twelve more")
			if posts, landed := l.gc.counts(); len(o.delivered) != 1 || posts != 2 || landed != 1 {
				t.Fatalf("delivered=%d posts=%d landed=%d, want 1, 2 and 1", len(o.delivered), posts, landed)
			}
			if waited := l.clock.now().Sub(start); waited < companyPostSettled {
				t.Fatalf("posted again after %s, while gc could still deliver the first post", waited)
			}
		})
	}
}

// Without proof, and when gc says the text may stand in the input line, there
// is never a second post. The lane gives up after ten minutes and says so once.
func TestMentionOnlyLineThatMayHaveLandedIsNotPostedAgain(t *testing.T) {
	for name, arm := range map[string]func(l *openLane){
		"may stand in the input line": func(l *openLane) { l.gc.refuse = func(int, string, string) string { return refusedForGood } },
		"transcript unreadable": func(l *openLane) {
			l.gc.drop = func(n int) bool { return n == 1 }
			l.gc.transcript = "unreadable"
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "timeout|" })
			arm(l)
			start := l.clock.now()
			o := l.say("order twelve more")
			if posts, _ := l.gc.counts(); posts != 1 || len(o.ended) != 1 {
				t.Fatalf("posts=%d ended=%d, want 1 and 1", posts, len(o.ended))
			}
			if waited := l.clock.now().Sub(start); waited < companyLateLineAge || waited > companyLateLineAge+time.Minute {
				t.Fatalf("gave up after %s, want ten minutes", waited)
			}
			sent := l.mails.all()
			if len(sent) != 2 || sent[0].To != "mayor-session" || sent[0].Wake || sent[1].To != "second-reader" || !sent[1].Wake {
				t.Fatalf("mails = %+v, want one without a wake to the session and one with a wake to its reader", sent)
			}
		})
	}
}

// A line that is still tried after ten minutes is told about once.
func TestMentionOnlyLateLineIsToldAboutOnce(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n <= 40 {
			return refused
		}
		return ""
	})
	if o := l.say("are you there?"); len(o.delivered) != 1 {
		t.Fatalf("outcomes = %+v, want it delivered in the end", o)
	}
	if sent := l.mails.all(); len(sent) != 2 || !strings.Contains(sent[1].Body, "goes on posting it until it lands") {
		t.Fatalf("%d mails, want 2 that say the adapter goes on", len(sent))
	}
}

// A newer line of the session waits for the older one.
func TestMentionOnlyLinesLandInTheirOrder(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	var refusing atomic.Bool
	refusing.Store(true)
	l := newOpenLane(t, func(int, string, string) string {
		if refusing.Load() {
			return refused
		}
		return ""
	})
	older := l.line("line one")
	first := l.first(older)
	refusing.Store(false) // the pane would take the newer line at once
	l.clock.sleep(l.cfg, time.Second)
	newer := l.line("line two")
	second := l.first(newer)
	if _, landed := l.gc.counts(); landed != 0 {
		t.Fatal("the newer line landed before the older refused one")
	}
	if o := retryMentionOnlyFailed(l.cfg, l.lane, first, older); len(o.delivered) != 1 {
		t.Fatalf("older: %+v", o)
	}
	if o := retryMentionOnlyFailed(l.cfg, l.lane, second, newer); len(o.delivered) != 1 {
		t.Fatalf("newer: %+v", o)
	}
	if !strings.Contains(l.gc.landed[0], "line one") || !strings.Contains(l.gc.landed[1], "line two") {
		t.Fatal("the lines did not land in the order they were written")
	}
}

// A company bot's line gives up after ten minutes, as it gave up before, and
// nobody is mailed.
func TestMentionOnlyBotLineGivesUp(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	l := newOpenLane(t, func(int, string, string) string { return refused })
	l.lane.person = false
	lost := 0
	l.lane.onLost = func(mentionOnlyTarget) { lost++ }
	o := l.say("a bot's line")
	if len(o.ended) != 1 || lost != 1 || len(l.mails.all()) != 0 {
		t.Fatalf("ended=%d lost=%d mails=%d, want 1, 1 and 0", len(o.ended), lost, len(l.mails.all()))
	}
	if got := l.cfg.mentionOnlyDeliveries.forSession("mayor-session"); len(got) != 0 {
		t.Fatalf("a line that never landed is on record as a place to reply to: %+v", got)
	}
}

// Shutdown leaves an open line open: it is not concluded, so the receipt keeps
// it for the next start.
func TestMentionOnlyShutdownKeepsAnOpenLine(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "mayor-session")
	l := newOpenLane(t, func(int, string, string) string { return refused })
	l.cfg.draining = &atomic.Bool{}
	in := l.line("are you there?")
	o := l.first(in)
	l.cfg.draining.Store(true)
	twin := make(chan mentionOnlyOutcomes, 1)
	go func() { twin <- l.first(in) }() // waits for the claim of the open line
	time.Sleep(20 * time.Millisecond)
	if o = retryMentionOnlyFailed(l.cfg, l.lane, o, in); len(o.uncertain) != 1 || len(o.ended) != 0 {
		t.Fatalf("open=%d ended=%d, want 1 and 0", len(o.uncertain), len(o.ended))
	}
	select {
	case o := <-twin:
		if posts, _ := l.gc.counts(); len(o.uncertain) != 1 || posts != 1 {
			t.Fatalf("twin: open=%d posts=%d, want 1 and only the first copy's post", len(o.uncertain), posts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the twin still waits for the claim of a line that shutdown cut off")
	}
}

// The start after a shutdown looks for the line before it posts it again.
func TestMentionOnlyReplayLooksBeforeItPosts(t *testing.T) {
	for name, landed := range map[string]bool{"landed": true, "did not land": false} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			in := l.line("order twelve more")
			if landed { // by the process before this one
				l.gc.entries["mayor-session"] = append(l.gc.entries["mayor-session"],
					pasteEntry{l.clock.now(), formatMentionOnlyReminder(l.cfg, in, mentionOnlyReasonBotMention, "")})
			}
			l.clock.sleep(l.cfg, time.Minute)
			target := mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: "mayor-session"}, reason: mentionOnlyReasonBotMention, replayed: true}
			o := deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{target}, in, l.lane)
			o = retryMentionOnlyFailed(l.cfg, l.lane, o, in)
			want := 1
			if landed {
				want = 0
			}
			if posts, _ := l.gc.counts(); len(o.delivered) != 1 || posts != want {
				t.Fatalf("delivered=%d posts=%d, want 1 and %d", len(o.delivered), posts, want)
			}
		})
	}
}
