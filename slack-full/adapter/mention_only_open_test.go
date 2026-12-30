package main

import (
	"encoding/json"
	"net/http"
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
	// Two lanes of one second write the same message, and a miss outlives its lane.
	mentionOnlyFailures.mu.Lock()
	mentionOnlyFailures.m = make(map[string]map[string]bool)
	mentionOnlyFailures.mu.Unlock()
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

func (l *openLane) target(session string) mentionOnlyTarget {
	return mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: session}, reason: mentionOnlyReasonBotMention}
}

// A post's age counts from the post, not from the look before it, which can
// take a minute: gc's own limit runs from there.
func TestMentionOnlySecondPostKeepsItsOwnAge(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "timeout|" })
	l.gc.drop = func(int) bool { return true }
	l.gc.onLook = func() { l.clock.sleep(l.cfg, 85*time.Second) }
	in := l.line("order twelve more")
	o := l.first(in)
	for i := 0; i < 12 && len(o.uncertain) == 1; i++ {
		if posts, _ := l.gc.counts(); posts == 2 {
			break
		}
		l.clock.sleep(l.cfg, 30*time.Second)
		o = deliverMentionOnlyOutcomes(l.cfg, o.uncertain, in, l.lane)
	}
	if posts, _ := l.gc.counts(); posts != 2 || len(o.uncertain) != 1 {
		t.Fatalf("posts=%d open=%d, want a second post with no known end", posts, len(o.uncertain))
	}
	if got, want := o.uncertain[0].open.postedAt, l.gc.postedAt[1]; !got.Equal(want) {
		t.Fatalf("the lane dates the second post %s, gc got it %s", got.Format(time.TimeOnly), want.Format(time.TimeOnly))
	}
}

// Every end without a delivery is told about, also when gc rejects the line.
func TestMentionOnlyRejectedLineIsToldAbout(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.status = func(int) int { return http.StatusNotFound }
	o := l.say("are you there?")
	if posts, _ := l.gc.counts(); len(o.failed) != 1 || posts != 1+len(companyMentionOnlyRetryBackoff) {
		t.Fatalf("failed=%d posts=%d, want 1 and the bounded retries", len(o.failed), posts)
	}
	if sent := l.mails.all(); len(sent) != 2 || !strings.Contains(sent[1].Body, "not posted again") {
		t.Fatalf("mails = %+v, want the two that say it is not posted again", sent)
	}
}

// One session's slow answer does not hold up the next try for another.
func TestMentionOnlyTargetsGoAtTheirOwnPace(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "one")
	l := newOpenLane(t, func(_ int, session, _ string) string { return "" })
	tries := 0
	landed := make(chan struct{})
	l.gc.refuse = func(_ int, session, _ string) string {
		if session != "one" {
			return ""
		}
		if tries++; tries <= 3 {
			return refused
		}
		close(landed)
		return ""
	}
	l.gc.blocked = map[string]bool{"two": true}
	l.lane.confirm = (&companyGateway{cfg: l.cfg, asyncResultTimeout: 20 * time.Second}).confirmMentionOnlyAsync
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMentionOnlyLane(l.cfg, l.lane, []mentionOnlyTarget{l.target("one"), l.target("two")}, l.line("line"), nil)
	}()
	select {
	case <-landed:
	case <-time.After(15 * time.Second):
		t.Fatal("the refused line waited for the other session's answer")
	}
	l.gc.mu.Lock()
	l.gc.blocked = nil
	l.gc.mu.Unlock()
	<-done
}

// A line's reminder is recognized by its message, whatever names were looked
// up when it was written.
func TestMentionOnlyMatch(t *testing.T) {
	in := externalInboundMessage{ProviderMessageID: "100.000100", Text: "hello", Conversation: conversationRef{ConversationID: "C1"}, Actor: externalActor{ID: "U1", DisplayName: "A Name"}}
	stood := formatMentionOnlyReminder(config{}, in, "", "")
	in.Actor.DisplayName = ""
	now := formatMentionOnlyReminder(config{}, in, "", "")
	stands := func(in externalInboundMessage, text string) bool {
		stands, may := mentionOnlyMatch(in).in(text)
		return stands || may
	}
	if stood == now || !stands(in, "before\n"+markLateCopy(in.ProviderMessageID, stood, true, false, time.Now())) {
		t.Error("the same message under another name is not recognized")
	}
	for name, change := range map[string]func(*externalInboundMessage){
		"message": func(m *externalInboundMessage) { m.ProviderMessageID = "100.000101" },
		"channel": func(m *externalInboundMessage) { m.Conversation.ConversationID = "C2" },
	} {
		other := in
		change(&other)
		if stands(other, stood) {
			t.Errorf("another %s passes for this one", name)
		}
	}
}

// Once a post had no known end, a later refusal can speak of that very paste.
func TestMentionOnlyRefusalAfterAnUnknownEndLeadsToALook(t *testing.T) {
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return "nudge: preserved draft deferred delivery: own paste is younger than recovery age"
	})
	in := l.line("order twelve more")
	o := l.first(in)
	for i := 0; i < 16 && len(o.uncertain) == 1; i++ {
		l.clock.sleep(l.cfg, 30*time.Second)
		o = deliverMentionOnlyOutcomes(l.cfg, o.uncertain, in, l.lane)
		if posts, _ := l.gc.counts(); posts == 2 {
			l.gc.entries["mayor-session"] = append(l.gc.entries["mayor-session"], pasteEntry{l.clock.now(), l.gc.posts[0]})
		}
	}
	if posts, _ := l.gc.counts(); posts != 2 || len(o.delivered) != 1 {
		t.Fatalf("posts=%d delivered=%d, want 2 and 1: the first paste was submitted after all", posts, len(o.delivered))
	}
}

// The first post can land just after the look that led to the second one. The
// look after that one still counts it: a line is looked for from its first post
// on, not from its last.
func TestMentionOnlyFirstPostThatLandsDuringALookIsFound(t *testing.T) {
	l := newOpenLane(t, nil)
	l.gc.refuse = func(n int, _, _ string) string {
		switch n {
		case 1:
			return "timeout|"
		case 2: // the look before this post took a minute, and the first one landed meanwhile
			l.gc.entries["mayor-session"] = []pasteEntry{{l.clock.now().Add(-50 * time.Second), l.gc.posts[0]}}
			return "nudge: preserved draft deferred delivery: own paste is younger than recovery age"
		}
		return ""
	}
	o := l.say("order twelve more")
	if posts, _ := l.gc.counts(); posts != 2 || len(o.delivered) != 1 {
		t.Fatalf("posts=%d delivered=%d, want 2 and 1: the first post landed", posts, len(o.delivered))
	}
}

// The mention copy of a message can post the line before the message copy has a
// receipt: Slack brings that one again a minute later when it met a start. A
// look after a restart still finds the line.
func TestMentionOnlyCopyFromBeforeTheReceiptIsFound(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	in := l.line("order twelve more")
	l.clock.sleep(l.cfg, 5*time.Second)
	l.gc.entries["mayor-session"] = []pasteEntry{{l.clock.now(), formatMentionOnlyReminder(l.cfg, in, "", "")}}
	l.clock.sleep(l.cfg, time.Minute)
	target := l.target("mayor-session")
	target.replayed, target.cameIn = true, l.clock.now()
	l.clock.sleep(l.cfg, time.Minute)
	o := retryMentionOnlyFailed(l.cfg, l.lane, deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{target}, in, l.lane), in)
	if posts, _ := l.gc.counts(); posts != 0 || len(o.delivered) != 1 {
		t.Fatalf("posts=%d delivered=%d, want 0 and 1: it stands in the session", posts, len(o.delivered))
	}
}

// A line that an earlier run left keeps its age. Older than ten minutes, it is
// still looked for as long as a new one before it is given up: a look proves
// nothing for an idle session before gc is done with the last post, and nothing
// for a busy one before eight minutes.
func TestMentionOnlyOldLineGetsItsLooks(t *testing.T) {
	for name, tc := range map[string]struct {
		landsAfter      time.Duration // seen in the transcript this long after the start
		posts, minutes  int
		busy, delivered bool
	}{
		"not there, the session is idle":             {posts: 1, delivered: true, minutes: 5},
		"read at the end of a long turn":             {landsAfter: 6 * time.Minute, busy: true, delivered: true, minutes: 9},
		"not seen, the session is busy all the time": {landsAfter: time.Hour, busy: true, minutes: 9},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			in := l.line("order twelve more")
			l.clock.sleep(l.cfg, 12*time.Minute)
			start := l.clock.now()
			l.gc.working = tc.busy
			l.gc.onLook = func() {
				if tc.landsAfter > 0 && l.gc.working && l.clock.now().Sub(start) >= tc.landsAfter {
					l.gc.mu.Lock()
					l.gc.working = false
					l.gc.entries["mayor-session"] = []pasteEntry{{l.clock.now(), formatMentionOnlyReminder(l.cfg, in, "", "")}}
					l.gc.mu.Unlock()
				}
			}
			target := l.target("mayor-session")
			target.replayed, target.cameIn = true, in.ReceivedAt
			o := retryMentionOnlyFailed(l.cfg, l.lane, deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{target}, in, l.lane), in)
			posts, _ := l.gc.counts()
			if took := l.clock.now().Sub(start); posts != tc.posts || (len(o.delivered) == 1) != tc.delivered || took > time.Duration(tc.minutes)*time.Minute {
				t.Fatalf("posts=%d delivered=%d ended=%d after %s, want %d posts, delivered %v, within %d minutes",
					posts, len(o.delivered), len(o.ended), took, tc.posts, tc.delivered, tc.minutes)
			}
		})
	}
}

// An earlier run may have written the line in the minimal form, which names no
// message. Then not finding it proves nothing.
func TestMentionOnlyReplayMindsTheMinimalForm(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	in := l.line("order twelve more")
	in.ReplyToMessageID = "100.000001"
	l.gc.entries["mayor-session"] = []pasteEntry{{l.clock.now(), "<system-reminder>\nsomebody: order twelve more\nreply-to 100.000001\n</system-reminder>"}}
	l.clock.sleep(l.cfg, time.Minute)
	target := l.target("mayor-session")
	target.replayed, target.cameIn = true, in.ReceivedAt
	o := retryMentionOnlyFailed(l.cfg, l.lane, deliverMentionOnlyOutcomes(l.cfg, []mentionOnlyTarget{target}, in, l.lane), in)
	if posts, _ := l.gc.counts(); posts != 0 || len(o.ended) != 1 {
		t.Fatalf("posts=%d ended=%d, want 0 and 1", posts, len(o.ended))
	}
}

// A line that another run of the adapter left pending may have been posted.
func TestMentionOnlyPendingOfAnotherRunIsLookedFor(t *testing.T) {
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, "http://127.0.0.1:1", &df, &bf, 4)
	origin := baseOrigin()
	raw, _ := json.Marshal(humanMessage(origin.TS, "hi"))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusReceived, MentionOnlyPending: []MentionOnlyPendingTarget{
		{SessionID: "older"}, {SessionID: "other-run", Run: "x"}, {SessionID: "this-run", Run: adapterRun}, {SessionID: "not-there", Run: "x", NotThere: true}}}
	if created, _, err := h.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	var targets []mentionOnlyTarget
	for _, s := range []string{"older", "other-run", "this-run", "not-there", "new"} {
		targets = append(targets, mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: s}})
	}
	for _, target := range h.gw.mentionOnlyAlreadyReached(origin, targets) {
		s := target.binding.SessionID
		if want := s == "older" || s == "other-run"; target.replayed != want {
			t.Errorf("%s: replayed = %v, want %v", s, target.replayed, want)
		}
	}
	// The write before the first post leaves the entry to the earlier run, so
	// that a twin of the event that reads it meanwhile looks too.
	h.gw.recordMentionOnlyOutcome(origin, nil, h.gw.mentionOnlyAlreadyReached(origin, targets), false, false)
	for _, target := range h.gw.mentionOnlyAlreadyReached(origin, targets) {
		if target.binding.SessionID == "other-run" && !target.replayed {
			t.Error("a twin takes a line of the earlier run for one of this run")
		}
	}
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
			if len(sent) != 2 || sent[1].To != "mayor-session" || sent[1].Wake || sent[0].To != "second-reader" || !sent[0].Wake {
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
			target := mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: "mayor-session"}, reason: mentionOnlyReasonBotMention, replayed: true, cameIn: in.ReceivedAt}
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
