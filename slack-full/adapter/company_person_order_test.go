package main

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// landedLines names, in their order, the lines of a test that landed.
func (gc *pasteGC) landedLines(lines ...string) (landed []string) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for _, body := range gc.landed {
		for _, line := range lines {
			if strings.Contains(body, line) {
				landed = append(landed, line)
			}
		}
	}
	return landed
}

// personSurface is one of the three roads a person's line takes to a session.
type personSurface struct {
	name string
	open func(t *testing.T) *companyHarness
	say  func(t *testing.T, h *companyHarness, ts, text string) (code int, handled bool)
}

var personSurfaces = []personSurface{
	{"room", func(t *testing.T) *companyHarness {
		df, bf := baseDirectoryFile(), baseBindingsFile()
		return newCompanyHarness(t, "", &df, &bf, 4)
	}, func(t *testing.T, h *companyHarness, ts, text string) (int, bool) {
		w, handled := h.admitViaHandler(t, humanMessage(ts, text), 0)
		return w.Code, handled
	}},
	{"direct message", func(t *testing.T) *companyHarness {
		h, _, _ := setupDM(t)
		return h
	}, func(t *testing.T, h *companyHarness, ts, text string) (int, bool) {
		w, handled := admitDMViaHandler(t, h, dmMessage("U0HUMAN01", ts, text), ollieAppID, 0)
		return w.Code, handled
	}},
	{"group message", func(t *testing.T) *companyHarness {
		h, _, _, _ := setupMpim(t)
		return h
	}, func(t *testing.T, h *companyHarness, ts, text string) (int, bool) {
		w, handled := admitMpimViaHandler(t, h, mpimMessage("U0HUMAN01", ts, "<@U0AAAAAA1> "+text), ollieAppID, 0)
		return w.Code, handled
	}},
}

// openPersonSurface is one road with a gc and a clock of the test's own, and
// without timers: nothing happens between the steps of the test.
func openPersonSurface(t *testing.T, s personSurface, gc *pasteGC, url string) *personRetryHarness {
	t.Helper()
	h := &personRetryHarness{companyHarness: s.open(t), clock: time.Now().UTC().Truncate(time.Second)}
	h.gw.now, h.gw.after = h.now, noTimer
	h.gw.cfg.gcAPIBase, h.gw.cfg.cityPath = url, t.TempDir()
	gc.now, gc.start = h.now, h.clock
	h.openBarrier()
	return h
}

func (h *personRetryHarness) sayOn(t *testing.T, s personSurface, text string) {
	t.Helper()
	if code, handled := s.say(t, h.companyHarness, slackTSFromTime(h.now()), text); !handled || code != http.StatusOK {
		t.Fatalf("admit: handled=%v status=%d", handled, code)
	}
	h.wait()
}

// A try can end before anything is posted: there is no session, or the record of
// the turn cannot be written. The line keeps its place, and a newer one that
// comes before the next try stays behind it.
func TestALineKeepsItsPlaceOverATryWithoutAPost(t *testing.T) {
	type fault struct {
		name string
		arm  func(h *personRetryHarness, gc *pasteGC) (mend func())
	}
	record := func(code int) func(*personRetryHarness, *pasteGC) func() {
		return func(h *personRetryHarness, gc *pasteGC) func() {
			h.gw.verifySessions = true
			gc.record = func(string) int { return code }
			return func() { gc.record = func(string) int { return http.StatusOK } }
		}
	}
	faults := []fault{
		{"the session is not found", record(http.StatusNotFound)},
		{"the name fits several sessions", record(http.StatusConflict)},
		{"gc does not find it at the post", func(_ *personRetryHarness, gc *pasteGC) func() {
			gc.status = func(int) int { return http.StatusNotFound }
			return func() { gc.status = nil }
		}},
		{"the turn cannot be recorded", func(h *personRetryHarness, _ *pasteGC) func() {
			dir := h.gw.turnsDir
			h.gw.turnsDir = ""
			return func() { h.gw.turnsDir = dir }
		}},
	}
	for _, s := range personSurfaces {
		for _, f := range faults {
			for _, retry := range []bool{true, false} {
				if s.name != "room" && (!retry || f.name != "the session is not found") {
					continue // the three roads share the code: one look at each of the others
				}
				try := "first try"
				if retry {
					try = "after a refusal"
				}
				t.Run(s.name+"/"+f.name+"/"+try, func(t *testing.T) {
					gc, srv := newPasteGC(t, func(n int, _, _ string) string {
						if retry && n == 1 {
							return refusedHooksRunning
						}
						return ""
					})
					h := openPersonSurface(t, s, gc, srv.URL)
					var mend func()
					if !retry {
						mend = f.arm(h, gc)
					}
					h.sayOn(t, s, "line one")
					if retry {
						mend = f.arm(h, gc)
						h.sweepAfter(time.Minute)
					}
					if posted := gc.landedLines("line one"); len(posted) != 0 {
						t.Fatal("line one landed over the fault")
					}
					mend()
					h.advance(time.Second)
					h.sayOn(t, s, "line two")
					if landed := gc.landedLines("line one", "line two"); len(landed) != 0 {
						t.Fatalf("%v landed ahead of line one", landed)
					}
					h.sweepAfter(time.Minute)
					if got := strings.Join(gc.landedLines("line one", "line two"), ", "); got != "line one, line two" {
						t.Fatalf("a sweep later there landed: %s; want line one, line two", got)
					}
				})
			}
		}
	}
}

// The binding names another session by the time of the next try. The line keeps
// its place there too.
func TestALineKeepsItsPlaceInTheSessionItMovesTo(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedHooksRunning
		}
		return ""
	})
	room := personSurfaces[0]
	h := openPersonSurface(t, room, gc, srv.URL)
	h.sayOn(t, room, "line one")
	h.gw.verifySessions = true
	gc.record = func(session string) int {
		if session == "ollie-live" {
			return http.StatusOK
		}
		return http.StatusNotFound
	}
	reloadRoomBindings(t, h.companyHarness, roomBinding("ollie-live"))
	h.sweepAfter(time.Minute)
	h.advance(time.Second)
	h.sayOn(t, room, "line two")
	h.sweepAfter(time.Minute)
	if got := strings.Join(gc.landedLines("line one", "line two"), ", "); got != "line one, line two" {
		t.Fatalf("landed: %s; want line one, line two", got)
	}
}

// Line two waited behind line one. gc takes its first post and refuses it
// afterwards. Line three is due between the two, and stays behind it.
func TestALineThatWaitedHoldsTheNewerOnesOverItsFirstPost(t *testing.T) {
	var refusedOnce sync.Map
	gc, srv := newPasteGC(t, func(_ int, _, body string) string {
		for _, line := range []string{"line one", "line two"} {
			if strings.Contains(body, line) {
				if _, again := refusedOnce.LoadOrStore(line, true); !again {
					return refusedHooksRunning
				}
			}
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	h.advance(time.Second)
	third := h.say(t, "line three")
	between := 0
	gc.onStream = func(n int) { // gc took the n-th post, and has not said how it ended
		gc.mu.Lock()
		two := strings.Contains(gc.posts[n-1], "line two")
		gc.mu.Unlock()
		if two {
			between++
			h.gw.deliverReceipt(third)
		}
	}
	for i := 0; i < 3; i++ {
		h.sweepAfter(30 * time.Second)
	}
	if between != 2 {
		t.Fatalf("line two was posted %d times, want 2", between)
	}
	if got := strings.Join(gc.landedLines("line one", "line two", "line three"), ", "); got != "line one, line two, line three" {
		t.Fatalf("landed: %s; want line one, line two, line three", got)
	}
}

// gc refused line one, takes it once more and refuses it again afterwards. Line
// two is due between the two, and stays behind it.
func TestALineThatWasRefusedHoldsTheNewerOnesOverItsNextPost(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n <= 2 {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	h.say(t, "line one")
	h.advance(time.Second)
	second := h.say(t, "line two")
	gc.onStream = func(n int) {
		if n == 2 {
			h.gw.deliverReceipt(second)
		}
	}
	for i := 0; i < 2; i++ {
		h.sweepAfter(30 * time.Second)
	}
	if got := strings.Join(gc.landedLines("line one", "line two"), ", "); got != "line one, line two" {
		t.Fatalf("landed: %s; want line one, line two", got)
	}
}

// The adapter starts again while gc has the first post of a line that waited.
// The line holds the newer ones after the start as before it.
func TestALineThatWaitedHoldsTheNewerOnesOverARestart(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedHooksRunning
		}
		return ""
	})
	gc.silent = func(n int) bool { return n == 3 } // the first post of line two
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	h.say(t, "line one")
	h.advance(time.Second)
	second := h.say(t, "line two")
	h.sweepAfter(30 * time.Second)
	if posts, _ := gc.counts(); posts != 3 {
		t.Fatalf("%d posts, want line one twice and line two once", posts)
	}

	h.reopen(t, srv.URL, 4)
	h.gw.now, h.gw.after = h.now, noTimer
	r, err := h.receipts.Get(second)
	if err != nil || r == nil {
		t.Fatalf("receipt = %+v, err=%v", r, err)
	}
	h.gw.noteHeldLines(r, false) // as recoverPending does before it delivers
	h.openBarrier()
	h.advance(time.Second)
	h.say(t, "line three")
	if posts, _ := gc.counts(); posts != 3 {
		t.Fatalf("line three was posted while nobody knew how line two ended")
	}
}

// A line that never had to wait goes out at once, and holds nothing while gc
// works on it. That is the decision of gp-x7wbl, not an accident: see
// TargetDelivery.Waited.
func TestALineThatWentOutAtOnceHoldsNothing(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.silent = func(n int) bool { return n == 1 }
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	h.say(t, "line one")
	h.advance(time.Second)
	second := h.say(t, "line two")
	if got := h.status(t, second); got != ingressStatusDelivered {
		t.Fatalf("line two = %q, want delivered", got)
	}
}

// gc refused the line until now, and it is being posted again. The mail about it
// says that, and not that nobody knows whether it landed.
func TestMailInTheMomentOfAPostSaysWhatIsKnown(t *testing.T) {
	var h *personRetryHarness
	var first ReceiptOrigin
	spy, acks := &noticeSpy{}, &ackSpy{}
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n > 1 && len(spy.all()) == 0 {
			h.gw.tellOnce(first) // gc has the post, and the adapter has no answer yet
		}
		return refusedHooksRunning
	})
	h = newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	h.watchNotices(spy, acks)
	first = h.say(t, "line one")
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	sent := spy.all()
	if len(sent) != 2 {
		t.Fatalf("%d mails, want one to the reader and one to the session", len(sent))
	}
	if !strings.Contains(sent[0].Body, "goes on posting it until it lands") || strings.Contains(sent[0].Body, "Nobody can say") {
		t.Fatalf("the mail about a refused line:\n%s", sent[0].Body)
	}
}

// The timer of a waiting line is set anew with every pass, and the one before it
// is stopped. The line stays in the index meanwhile, or a newer one that looks in
// that moment goes ahead of it.
func TestAWaitingLineIsNeverOutOfTheIndex(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	stopped := 0
	h.gw.after = func(time.Duration, func()) func() bool {
		return func() bool { stopped++; return true }
	}
	h.say(t, "line one")
	newer := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now().Add(time.Second))}}
	looks := 0
	h.gw.after = func(time.Duration, func()) func() bool {
		looks++
		if !h.gw.olderLineHeld(newer, TargetDelivery{Session: "ollie-main"}) {
			t.Error("line one held nothing while its timer was set")
		}
		return func() bool { return true }
	}
	h.sweepAfter(time.Minute)
	if looks == 0 || stopped != 1 {
		t.Fatalf("%d new timers were set and %d old ones stopped, want one or more and 1", looks, stopped)
	}
}

// A try that ended before a post is repeated by the sweep, at the sweep's pace: a
// timer of a second would use up the line's tries while its session starts.
func TestATryWithoutAPostIsRepeatedByTheSweep(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = func(time.Duration, func()) func() bool {
		t.Error("a timer was set for it")
		return func() bool { return true }
	}
	dir := h.gw.turnsDir
	h.gw.turnsDir = ""
	origin := h.say(t, "line one")
	h.sweepAfter(time.Minute)
	r, _ := h.receipts.Get(origin)
	for _, td := range r.Targets {
		if td.Attempts != 2 {
			t.Errorf("%d tries after the first sweep, want 2", td.Attempts)
		}
	}
	h.gw.turnsDir = dir
	h.sweepAfter(time.Minute)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// What the sweep takes before a claim is stale. Only a person's line that lost its
// post keeps a place that others wait behind.
func TestTheSweepTakesALineThatKeepsItsPlace(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		td   TargetDelivery
		want bool
	}{
		"a try without a post":    {TargetDelivery{Kind: wakeKindTargeted, Attempts: 1}, true},
		"its next try is planned": {TargetDelivery{Kind: wakeKindTargeted, Attempts: 1, RetryAt: now.Add(time.Minute)}, false},
		"it has landed":           {TargetDelivery{Kind: wakeKindTargeted, Attempts: 1, Status: companyTargetDelivered}, false},
		"a company bot's":         {TargetDelivery{Kind: wakeKindPeerInput, Attempts: 1}, false},
	} {
		tc.td.Session = "ollie-main"
		if tc.td.Status == "" {
			tc.td.Status = companyTargetPending
		}
		tc.td.keepPlace()
		r := &IngressReceipt{Status: ingressStatusRouting, UpdatedAt: now, Targets: map[string]TargetDelivery{"s": tc.td}}
		if got := sweepEligible(r, now, companyStaleReclaimWindow); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// An operator posts a line again that ended. It starts anew, like one that just
// came: it does not hold the lines of today while gc has it.
func TestALinePostedAgainByAnOperatorStartsAnew(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedForGood
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	origin := h.say(t, "line one")
	for i := 0; i < 13; i++ {
		h.sweepAfter(time.Minute)
	}
	r, _ := h.receipts.Get(origin)
	if r.Status != ingressStatusFailed {
		t.Fatalf("receipt = %q, want failed", r.Status)
	}
	for key, td := range r.Targets {
		td.keepPlace()
		r.Targets[key] = td
	}
	if _, err := h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID, IncludeFailed: true}); err != nil {
		t.Fatal(err)
	}
	for _, td := range r.Targets {
		if td.Status != companyTargetPending || td.Waited {
			t.Fatalf("after the redrive: status %q, waited %t; want pending and false", td.Status, td.Waited)
		}
	}
}
