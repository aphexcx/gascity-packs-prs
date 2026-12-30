package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// restartedLane is a company room with a mention-only session. Its receipts hold
// what an earlier run of the adapter left.
type restartedLane struct {
	*companyHarness
	gc    *pasteGC
	clock *laneClock
}

// laneWait is a line that waits for a moment of the lane's clock.
type laneWait struct {
	until time.Time
	order *mentionOnlyOrder
	over  chan struct{}
}

// lines counts the lines on record, once for each session that is to get them.
func (m *mentionOnlyOrder) lines() (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, open := range m.open {
		n += len(open)
	}
	return n
}

func newRestartedLane(t *testing.T, refuse func(n int, session, body string) string) *restartedLane {
	t.Helper()
	gc, srv := newPasteGC(t, refuse)
	clock := virtualLaneClock(t)
	// Several lines wait side by side, so no wait moves the clock. It runs by
	// itself while gc has nothing to answer and every line on record waits: a second
	// in three milliseconds, so that a test can follow, and never past the first
	// moment that one of them waits for. That line is at work from then on, and the
	// clock stands still until it waits again or is off the record, however slow
	// the machine is. A line that waits off the record, as one past its ten minutes
	// does, would let the clock run beside one at work: a test that has such a line
	// keeps gc busy meanwhile.
	var mu sync.Mutex
	waits := map[*laneWait]bool{}
	mentionOnlySleep = func(cfg config, d time.Duration) bool {
		w := &laneWait{until: clock.now().Add(d), order: cfg.mentionOnlyOrder, over: make(chan struct{})}
		mu.Lock()
		waits[w] = true
		mu.Unlock()
		for !cfg.draining.Load() {
			select {
			case <-w.over:
				return !cfg.draining.Load()
			case <-time.After(time.Millisecond):
			}
		}
		mu.Lock()
		delete(waits, w)
		mu.Unlock()
		return false
	}
	tick := func() {
		mu.Lock()
		defer mu.Unlock()
		var first *laneWait
		for w := range waits {
			if first == nil || w.until.Before(first.until) {
				first = w
			}
		}
		if first == nil || gc.open.Load() > 0 || len(waits) < first.order.lines() {
			return
		}
		clock.sleep(config{}, min(time.Second, max(0, first.until.Sub(clock.now()))))
		for w := range waits {
			if !w.until.After(clock.now()) {
				delete(waits, w)
				close(w.over)
			}
		}
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Millisecond):
				tick()
			}
		}
	}()
	gc.now, gc.start = clock.now, clock.now()
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, srv.URL, &df, &bf, 4)
	withMentionOnlyLane(t, h, outsiderBinding())
	h.gw.now, h.gw.cfg.cityPath, h.gw.cfg.mentionOnlyOrder = clock.now, t.TempDir(), &mentionOnlyOrder{}
	h.gw.cfg.draining = &atomic.Bool{}
	return &restartedLane{companyHarness: h, gc: gc, clock: clock}
}

// left puts a line on record as the earlier run left it, and says when it came in.
func (l *restartedLane) left(t *testing.T, text string, change func(*IngressReceipt)) time.Time {
	t.Helper()
	l.clock.sleep(l.gw.cfg, time.Second)
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(l.clock.now())}
	raw, _ := json.Marshal(humanMessage(origin.TS, text))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusDelivered, ReceivedAt: l.clock.now()}
	change(r)
	if created, _, err := l.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	return r.ReceivedAt
}

func pendingEntry(notThere bool) func(*IngressReceipt) {
	return func(r *IngressReceipt) {
		r.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "outsider-session", Reason: mentionOnlyReasonBotMention, NotThere: notThere, Run: "earlier"}}
	}
}

// start runs the adapter's own start until its admission barrier is open.
func (l *restartedLane) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); l.gw.cfg.draining.Store(true); l.wait() })
	l.gw.startRecovery(ctx)
	within(t, l.gw.barrier.Load)
}

// replayMentionOnlyPending does what a start does for the mention-only road.
func (g *companyGateway) replayMentionOnlyPending() {
	replays, err := g.mentionOnlyReplays()
	if err != nil {
		panic(err)
	}
	g.replayMentionOnly(replays)
}

// landedLines waits until n lines stand in the session and names them.
func (l *restartedLane) landedLines(n int) (lines []string) {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		l.gc.mu.Lock()
		entries := slices.Clone(l.gc.entries["outsider-session"])
		l.gc.mu.Unlock()
		if len(entries) >= n {
			for _, e := range entries {
				for _, line := range []string{"line one", "line two", "line three"} {
					if strings.Contains(e.text, line) {
						lines = append(lines, line)
					}
				}
			}
			return lines
		}
	}
	return []string{"nothing in a minute"}
}

// The lines that wait on the mention-only road keep their order over a restart:
// all of them are on record before one is posted and before a new line comes in
// (gp-pxpqs).
func TestMentionOnlyLinesKeepTheirOrderOverARestart(t *testing.T) {
	slowRefusal := func(gc **pasteGC) func(int, string, string) string {
		refused := false
		return func(_ int, session, body string) string {
			if session != "outsider-session" || !strings.Contains(body, "line one") || refused {
				return ""
			}
			refused = true
			(*gc).mu.Unlock() // gc takes other posts meanwhile
			time.Sleep(200 * time.Millisecond)
			(*gc).mu.Lock()
			return strings.ReplaceAll(refusedHooksRunning, "ollie-main", session)
		}
	}
	unfinished := func(r *IngressReceipt) {
		pendingEntry(true)(r)
		r.MentionOnlyLane = &MentionOnlyLaneIntent{BotUserID: companyMOBotUserID}
	}
	cutOff := func(r *IngressReceipt) { r.MentionOnlyLane = &MentionOnlyLaneIntent{BotUserID: companyMOBotUserID} }
	// The text selects nobody, and the older line is owed to that session by its id.
	notSelected := func(r *IngressReceipt) {
		unfinished(r)
		r.Event, _ = json.Marshal(humanMessage(r.Origin.TS, "line one"))
	}
	const early, late = "before the start", "after the start"
	for name, tc := range map[string]struct {
		one, two func(*IngressReceipt)
		live     string // when line three comes in, in place of line two
	}{
		"nobody knows whether the older one landed":     {one: pendingEntry(false), two: pendingEntry(true)},
		"gc refused both before the restart":            {one: pendingEntry(true), two: pendingEntry(true)},
		"the older one's selection was not finished":    {one: unfinished, two: pendingEntry(true)},
		"the older one's text selects nobody now":       {one: notSelected, two: pendingEntry(true)},
		"the older one's lane was cut off at its start": {one: cutOff, two: pendingEntry(true)},
		"both lanes were cut off at their start":        {one: cutOff, two: cutOff},
		"a new line comes in right after the start":     {one: pendingEntry(true), live: late},
		"a mention comes in before the start":           {one: pendingEntry(true), live: early},
	} {
		t.Run(name, func(t *testing.T) {
			var gc *pasteGC
			l := newRestartedLane(t, slowRefusal(&gc))
			gc = l.gc
			gc.onLook = func() { time.Sleep(200 * time.Millisecond) }
			l.left(t, "<@"+companyMOBotUserID+"> line one", tc.one)
			want := []string{"line one", "line two"}
			if tc.live == "" {
				l.left(t, "<@"+companyMOBotUserID+"> line two", tc.two)
			} else {
				want[1] = "line three"
			}
			l.clock.sleep(l.gw.cfg, time.Second)
			three := humanMessage(slackTSFromTime(l.clock.now()), "<@"+companyMOBotUserID+"> line three")
			if tc.live == early { // such a copy passes no barrier
				admitCompanyRoomAppMention(t, l.companyHarness, three)
				time.Sleep(50 * time.Millisecond)
			}
			l.start(t)
			if tc.live == late {
				admitCompanyRoomMessage(t, l.companyHarness, three)
			}
			if got := l.landedLines(2); !slices.Equal(got, want) {
				t.Fatalf("landed: %q, want %q", got, want)
			}
		})
	}
}

// outsiderPosts counts the posts to the mention-only session.
func (l *restartedLane) outsiderPosts() (n int) {
	l.gc.mu.Lock()
	defer l.gc.mu.Unlock()
	for _, session := range l.gc.sessions {
		if session == "outsider-session" {
			n++
		}
	}
	return n
}

// The mention copy of a message can post the line before the message has a
// receipt. When the adapter stops then, the receipt says only that the lane was
// not finished. The next start looks for the line before it posts it (gp-df84w).
func TestMentionOnlyLineOfAnUnfinishedLaneIsLookedFor(t *testing.T) {
	for name, tc := range map[string]struct {
		landed, twin bool
		posts        int
	}{
		"it landed":                      {landed: true},
		"it did not land":                {posts: 1},
		"it landed, a copy comes in too": {landed: true, twin: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newRestartedLane(t, func(int, string, string) string { return "" })
			var ev slackMessageEvent
			var origin ReceiptOrigin
			l.left(t, "<@"+companyMOBotUserID+"> line one", func(r *IngressReceipt) {
				r.MentionOnlyLane = &MentionOnlyLaneIntent{BotUserID: companyMOBotUserID, Run: "earlier"}
				_ = json.Unmarshal(r.Event, &ev)
				origin = r.Origin
			})
			if tc.landed {
				l.gc.mu.Lock()
				l.gc.entries["outsider-session"] = []pasteEntry{{l.clock.now(), formatMentionOnlyReminder(l.gw.cfg, externalInboundMessage{ProviderMessageID: ev.TS, Text: "line one",
					Conversation: conversationRef{ConversationID: testChannelID}, Actor: externalActor{ID: ev.User}}, mentionOnlyReasonBotMention, "")}}
				l.gc.mu.Unlock()
			}
			l.clock.sleep(l.gw.cfg, time.Minute)
			l.start(t)
			if tc.twin {
				admitCompanyRoomAppMention(t, l.companyHarness, ev)
			}
			var r *IngressReceipt
			for deadline := time.Now().Add(20 * time.Second); r == nil || len(r.MentionOnlyDelivered) != 1; time.Sleep(10 * time.Millisecond) {
				if r, _ = l.receipts.Get(origin); time.Now().After(deadline) {
					t.Fatalf("not delivered: %+v", r)
				}
			}
			if posts := l.outsiderPosts(); posts != tc.posts || len(r.MentionOnlyPending) != 0 || r.MentionOnlyLane != nil {
				t.Fatalf("posts=%d pending=%+v lane=%+v, want %d posts and nothing left", posts, r.MentionOnlyPending, r.MentionOnlyLane, tc.posts)
			}
		})
	}
}

// Mentions that come in while the adapter starts are posted after the lines of the
// last run, however long the start takes, and in the order they were written. When
// the adapter stops before that, they are not posted at all: the message's own
// copy was refused, so Slack sends it again (gp-df84w).
func TestMentionWaitsForTheStart(t *testing.T) {
	for name, tc := range map[string]struct {
		noStore, stops, nothingLeft bool
	}{
		"the start takes long":                     {},
		"the last run left nothing":                {nothingLeft: true},
		"the receipts cannot be read at first":     {noStore: true},
		"the adapter stops first":                  {stops: true},
		"the adapter stops first, no receipts yet": {stops: true, noStore: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newRestartedLane(t, func(int, string, string) string { return "" })
			want := []string{"line two", "line three"}
			if !tc.nothingLeft {
				l.left(t, "<@"+companyMOBotUserID+"> line one", pendingEntry(true))
				want = slices.Insert(want, 0, "line one")
			}
			l.clock.sleep(l.gw.cfg, time.Second)
			if tc.noStore {
				l.gw.receipts.Store(nil)
			}
			two, three := slackTSFromTime(l.clock.now()), slackTSFromTime(l.clock.now().Add(time.Second))
			l.clock.sleep(l.gw.cfg, 2*time.Second)
			// Slack brings the newer one first.
			admitCompanyRoomAppMention(t, l.companyHarness, humanMessage(three, "<@"+companyMOBotUserID+"> line three"))
			time.Sleep(33 * time.Millisecond)
			admitCompanyRoomAppMention(t, l.companyHarness, humanMessage(two, "<@"+companyMOBotUserID+"> line two"))
			time.Sleep(300 * time.Millisecond)
			if tc.stops {
				l.gw.cfg.draining.Store(true)
				l.wait()
			}
			if posts := l.outsiderPosts(); posts != 0 {
				t.Fatalf("%d posts before the start is through, want none", posts)
			}
			l.gw.startMu.Lock()
			waiting := map[string][]string{}
			for _, line := range l.gw.startQueue {
				waiting[line.ev.TS] = line.held
			}
			l.gw.startMu.Unlock()
			if who := []string{"outsider-session"}; !slices.Equal(waiting[two], who) || !slices.Equal(waiting[three], who) {
				t.Errorf("waiting for the start: %v, want both mentions for %v", waiting, who)
			}
			if tc.stops {
				return
			}
			l.gw.receipts.Store(l.receipts)
			l.start(t)
			if got := l.landedLines(len(want)); !slices.Equal(got, want) {
				t.Fatalf("landed: %q, want %q", got, want)
			}
		})
	}
}

// The mentions that wait go on record when the start is through, in the same
// moment, and not before.
func TestStartQueueGoesOnRecordWithTheStart(t *testing.T) {
	order := &mentionOnlyOrder{}
	g := &companyGateway{cfg: config{mentionOnlyOrder: order}}
	line := mentionOnlyReplay{ev: slackMessageEvent{TS: "100.000100"}, held: []string{"one", "two"}}
	if !g.enterStartQueue(line) || order.olderOpen("one", "101.000100") {
		t.Fatal("want the mention to wait, and nothing on record yet")
	}
	g.openBarrier()
	if !g.barrier.Load() || !order.olderOpen("one", "101.000100") || !order.olderOpen("two", "101.000100") {
		t.Error("the start is through and the mention is not on record for both sessions")
	}
	if g.enterStartQueue(line) {
		t.Error("a mention still waits after the start")
	}
}

// A start that does not get through holds no line of a channel that is no company
// room: that road does not wait for it.
func TestWaitingMentionHoldsNoOtherChannel(t *testing.T) {
	l := newRestartedLane(t, func(int, string, string) string { return "" })
	l.gw.receipts.Store(nil)
	admitCompanyRoomAppMention(t, l.companyHarness, humanMessage(slackTSFromTime(l.clock.now()), "<@"+companyMOBotUserID+"> line one"))
	l.clock.sleep(l.gw.cfg, 5*time.Second)
	in := externalInboundMessage{ProviderMessageID: slackTSFromTime(l.clock.now()), Text: "line two", ReceivedAt: l.clock.now(),
		Conversation: conversationRef{ConversationID: "C0PLAIN"}, Actor: externalActor{ID: "U1"}}
	lane := mentionOnlyLaneFor(l.gw.cfg, "mention-only:", nil)
	lane.person = true
	o := deliverMentionOnlyOutcomes(l.gw.cfg, []mentionOnlyTarget{{binding: outsiderBinding(), reason: mentionOnlyReasonBotMention}}, in, lane)
	if posts := l.outsiderPosts(); posts != 1 || len(o.delivered) != 1 {
		t.Errorf("posts=%d delivered=%d, want line two at once", posts, len(o.delivered))
	}
	l.gw.cfg.draining.Store(true)
	l.wait()
}

// A waiting mention holds no line for a session that has it already, although
// another session refuses it.
func TestWaitingMentionLetsASessionGoThatHasIt(t *testing.T) {
	l := newRestartedLane(t, func(_ int, session, _ string) string {
		if session == "second-session" {
			return strings.ReplaceAll(refusedHooksRunning, "ollie-main", session)
		}
		return ""
	})
	if err := l.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: "second-session", SessionName: "second", Handle: "second"}); err != nil {
		t.Fatal(err)
	}
	var one string
	l.left(t, "<@"+companyMOBotUserID+"> line one", func(r *IngressReceipt) {
		r.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: "second-session", Reason: mentionOnlyReasonBotMention, NotThere: true, Run: "earlier"}}
		r.MentionOnlyDelivered = []string{"outsider-session"}
		one = r.Origin.TS
	})
	admitCompanyRoomAppMention(t, l.companyHarness, humanMessage(one, "<@"+companyMOBotUserID+"> line one"))
	time.Sleep(50 * time.Millisecond)
	l.start(t)
	l.clock.sleep(l.gw.cfg, time.Second)
	admitCompanyRoomMessage(t, l.companyHarness, humanMessage(slackTSFromTime(l.clock.now()), "<@"+companyMOBotUserID+"> line two"))
	if got := l.landedLines(1); !slices.Equal(got, []string{"line two"}) {
		t.Errorf("landed: %q, want line two", got)
	}
}

// The five minutes after which somebody is told about a line run from the time it
// came in. A restart does not begin them again.
func TestMentionOnlyLateLineKeepsItsAgeOverARestart(t *testing.T) {
	refused := strings.ReplaceAll(refusedHooksRunning, "ollie-main", "outsider-session")
	l := newRestartedLane(t, func(int, string, string) string { return refused })
	mailed := make(chan time.Time, 1) // when the first mail went out, by the lane's clock
	l.gw.sendLateNotice = func(context.Context, lateNotice) error {
		select {
		case mailed <- l.clock.now():
		default:
		}
		return nil
	}
	came := l.left(t, "line one", pendingEntry(true))
	l.clock.sleep(l.gw.cfg, 4*time.Minute)
	l.start(t)
	within(t, func() bool { return len(mailed) > 0 || l.clock.now().Sub(came) > 30*time.Minute })
	if len(mailed) == 0 {
		t.Fatal("nobody was told in half an hour")
	}
	// Begun again at the start, they would end after nine.
	if told := (<-mailed).Sub(came); told < companyUnreadAge || told > 8*time.Minute+30*time.Second {
		t.Fatalf("told after %s, want five minutes", told)
	}
}

// A line on record that the start does not take up again holds no newer line.
func TestMentionOnlyLineNotTakenUpAgainHoldsNothing(t *testing.T) {
	for name, one := range map[string]func(*IngressReceipt){
		"the session has it already": func(r *IngressReceipt) {
			pendingEntry(true)(r)
			r.MentionOnlyDelivered = []string{"outsider"}
		},
		"the session has it already, another one refuses it": func(r *IngressReceipt) {
			pendingEntry(true)(r)
			r.MentionOnlyPending = append(r.MentionOnlyPending, MentionOnlyPendingTarget{SessionID: "second-session", Reason: mentionOnlyReasonBotMention, NotThere: true, Run: "earlier"})
			r.MentionOnlyDelivered = []string{"outsider"}
		},
		"the lane was cut off and chooses another session, which refuses it": func(r *IngressReceipt) {
			r.MentionOnlyLane = &MentionOnlyLaneIntent{BotUserID: companyMOBotUserID}
			r.Event, _ = json.Marshal(humanMessage(r.Origin.TS, "@second: line one"))
		},
		"nobody knows where it is, for ten minutes": func(r *IngressReceipt) {
			pendingEntry(false)(r)
			r.ReceivedAt = r.ReceivedAt.Add(-companyLateLineAge)
			r.Origin.TS = slackTSFromTime(r.ReceivedAt)
			r.Event, _ = json.Marshal(humanMessage(r.Origin.TS, "line one"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newRestartedLane(t, func(_ int, session, _ string) string {
				if session == "second-session" {
					return strings.ReplaceAll(refusedHooksRunning, "ollie-main", session)
				}
				return ""
			})
			if err := l.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: "second-session", SessionName: "second", Handle: "second"}); err != nil {
				t.Fatal(err)
			}
			l.gc.transcript = "unreadable"
			// The clock stands still while gc works, so a look at line one lasts
			// until line two has landed, however slow the machine is.
			l.gc.onLook = func() {
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					l.gc.mu.Lock()
					landed := len(l.gc.entries["outsider-session"]) > 0
					l.gc.mu.Unlock()
					if landed {
						return
					}
				}
			}
			l.left(t, "line one", one)
			l.left(t, "<@"+companyMOBotUserID+"> line two", pendingEntry(true))
			began := l.clock.now()
			l.start(t)
			if got := l.landedLines(1); !slices.Equal(got, []string{"line two"}) {
				t.Fatalf("landed: %q, want line two", got)
			}
			l.gc.mu.Lock()
			defer l.gc.mu.Unlock()
			// Held back, it would wait for a day, and in the last case for the
			// eight minutes after which line one is given up.
			if waited := l.gc.entries["outsider-session"][0].at.Sub(began); waited > 6*time.Minute {
				t.Fatalf("line two waited %s", waited)
			}
		})
	}
}
