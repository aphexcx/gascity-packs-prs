package main

import (
	"net/http"
	"os"
	"path/filepath"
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
	h.say(t, "line two")
	h.sweepAfter(30 * time.Second)
	if posts, _ := gc.counts(); posts != 3 {
		t.Fatalf("%d posts, want line one twice and line two once", posts)
	}

	h.reopen(t, srv.URL, 4)
	h.gw.now, h.gw.after = h.now, noTimer
	if err := h.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	h.wait()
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

// A try that found no session is repeated by the sweep, at the sweep's pace: a
// timer of a second would use up the line's tries while its session starts.
func TestATryWithoutASessionIsRepeatedByTheSweep(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.record = func(string) int { return http.StatusNotFound }
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.verifySessions = true
	h.gw.after = func(time.Duration, func()) func() bool {
		t.Error("a timer was set for it")
		return func() bool { return true }
	}
	origin := h.say(t, "line one")
	h.sweepAfter(time.Minute)
	r, _ := h.receipts.Get(origin)
	for _, td := range r.Targets {
		if td.Attempts != 2 {
			t.Errorf("%d tries after the first sweep, want 2", td.Attempts)
		}
	}
}

// failViews lets every write of a target's view fail, and no other one.
func (h *personRetryHarness) failViews(t *testing.T) (mend func()) {
	var next, broken bool
	mode := func(m os.FileMode) {
		if err := os.Chmod(h.ingressDir, m); err != nil {
			t.Error(err)
		}
	}
	h.gw.contextRead = func(TargetDelivery) (companySessionContextRead, error) {
		next = true // the view is what the adapter writes after this read
		return companySessionContextRead{ID: "gc-1", SessionKey: "k", Epoch: "0"}, nil
	}
	h.gw.beforeReceiptUpdate = func() {
		if broken {
			mode(0o700)
			broken = false
		}
		if next {
			mode(0o500)
			next, broken = false, true
		}
	}
	return func() {
		h.gw.contextRead = func(TargetDelivery) (companySessionContextRead, error) {
			return companySessionContextRead{ID: "gc-1", SessionKey: "k", Epoch: "0"}, nil
		}
	}
}

// Nothing was posted when the turn, or the view of its reminder, could not be
// recorded. That is as safe as a refusal of gc's, and does not use up the line's
// tries either.
func TestALineWhoseTurnCannotBeRecordedIsTriedUntilItCan(t *testing.T) {
	for _, s := range personSurfaces {
		for what, fail := range map[string]func(h *personRetryHarness, t *testing.T) (mend func()){
			"turn": func(h *personRetryHarness, _ *testing.T) func() {
				dir := h.gw.turnsDir
				h.gw.turnsDir = ""
				return func() { h.gw.turnsDir = dir }
			},
			"view": (*personRetryHarness).failViews,
		} {
			t.Run(s.name+"/"+what, func(t *testing.T) {
				gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
				h := openPersonSurface(t, s, gc, srv.URL)
				mend := fail(h, t)
				ts := slackTSFromTime(h.now())
				h.sayOn(t, s, "line one")
				for i := 0; i < companyMaxDeliveryAttempts+2; i++ {
					h.sweepAfter(30 * time.Second)
				}
				tries := 0
				for _, channel := range []string{testChannelID, testDMChannel, testMpimChannel} {
					if r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: channel, TS: ts}); r != nil {
						for _, td := range r.Targets {
							tries = td.Attempts
						}
					}
				}
				if posts, _ := gc.counts(); tries <= companyMaxDeliveryAttempts || posts != 0 {
					t.Fatalf("%d tries and %d posts, want more tries than the %d of other lines, and no post", tries, posts, companyMaxDeliveryAttempts)
				}
				mend()
				h.sweepAfter(30 * time.Second)
				if landed := gc.landedLines("line one"); len(landed) != 1 {
					t.Fatalf("line one landed %d times, want once", len(landed))
				}
			})
		}
	}
}

// A line that is a day old when its tries begin, because an operator posts it
// again, is not given up over the first turn that cannot be recorded.
func TestAnOldLineIsNotGivenUpOverOneUnrecordedTurn(t *testing.T) {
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
	h.advance(companyLateNoticeMaxAge)
	r, _ := h.receipts.Get(origin)
	if _, err := h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID, IncludeFailed: true}); err != nil {
		t.Fatal(err)
	}
	dir := h.gw.turnsDir
	h.gw.turnsDir = ""
	h.gw.triggerDelivery(origin)
	h.wait()
	h.gw.turnsDir = dir
	h.sweepAfter(time.Minute)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// Only a person's line has a place that others wait behind.
func TestACompanyBotsLineKeepsNoPlace(t *testing.T) {
	for kind, want := range map[string]bool{wakeKindTargeted: true, wakeKindPeerInput: false} {
		td := (&companyGateway{}).leaveTarget(&IngressReceipt{}, TargetDelivery{Session: "ollie-main", Kind: kind, Status: companyTargetPending, Attempts: 1}, time.Now())
		if td.hasPlace() != want {
			t.Errorf("%s: %t, want %t", kind, td.hasPlace(), want)
		}
	}
}

// openTwoSeats is a room whose lines go to ollie and to riley, in that order, and
// without timers.
func openTwoSeats(t *testing.T, gc *pasteGC, url string) *personRetryHarness {
	t.Helper()
	df, bf := baseDirectoryFile(), baseBindingsFile()
	df.Rooms[0].AmbientWake = []string{"ollie", "riley"}
	return openPersonSurface(t, personSurface{open: func(t *testing.T) *companyHarness { return newCompanyHarness(t, url, &df, &bf, 4) }}, gc, url)
}

// newerHeld reports whether a line that comes now would wait at a session.
func (h *personRetryHarness) newerHeld(session string) bool {
	newer := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now().Add(time.Second))}}
	return h.gw.olderLineHeld(newer, TargetDelivery{Session: session})
}

// The pass of a message to two seats goes on while one of them is slow. What it
// knows of the other counts at once: a line without a session has its place, also
// in the session it moves to.
func TestAPlaceCountsWhileAnotherSeatIsSlow(t *testing.T) {
	room := personSurfaces[0]
	for _, atPost := range []bool{true, false} {
		for name, tc := range map[string]struct {
			refused bool // before that, gc refused the line at ollie
			moved   bool // ollie's binding names another session since
			fault   func(h *personRetryHarness, gc *pasteGC)
			session string
		}{
			"no session": {false, false, func(h *personRetryHarness, gc *pasteGC) {
				h.gw.verifySessions = true
				gc.record = func(session string) int {
					if session == "riley-main" {
						return http.StatusOK
					}
					return http.StatusNotFound
				}
			}, "ollie-main"},
			"no session at the post": {false, false, func(_ *personRetryHarness, gc *pasteGC) {
				gc.status = func(n int) int {
					if gc.sessions[n-1] == "ollie-main" {
						return http.StatusNotFound
					}
					return 0
				}
			}, "ollie-main"},
			"another session": {true, true, func(_ *personRetryHarness, gc *pasteGC) {
				gc.status = func(n int) int {
					if gc.sessions[n-1] == "ollie-main" {
						return http.StatusNotFound
					}
					return 0
				}
			}, "ollie-live"},
		} {
			when := "while gc has riley's post"
			if atPost {
				when = "while gc takes riley's post"
			}
			t.Run(name+"/"+when, func(t *testing.T) {
				var h *personRetryHarness
				looks, armed := 0, !tc.refused
				look := func() {
					if armed {
						looks++
						if !h.newerHeld(tc.session) {
							t.Errorf("line one has no place at %s", tc.session)
						}
						if tc.moved && h.newerHeld("ollie-main") {
							t.Error("line one still has its place in the session it left")
						}
					}
				}
				gc, srv := newPasteGC(t, func(_ int, session, _ string) string {
					if session == "riley-main" && atPost {
						look()
					}
					return ""
				})
				gc.onStream = func(n int) {
					gc.mu.Lock()
					riley := gc.sessions[n-1] == "riley-main"
					gc.mu.Unlock()
					if riley && !atPost {
						look()
					}
				}
				h = openTwoSeats(t, gc, srv.URL)
				if tc.refused {
					gc.status = func(int) int { return http.StatusConflict }
				} else {
					tc.fault(h, gc)
				}
				h.sayOn(t, room, "line one")
				if tc.refused {
					tc.fault(h, gc)
					if tc.moved {
						reloadRoomBindings(t, h.companyHarness, companyBindingsFile{SchemaVersion: 1, Bindings: []CompanyBinding{
							{Room: "orchestrator-team", Agent: "ollie", Session: "ollie-live"},
							{Room: "orchestrator-team", Agent: "riley", Session: "riley-main"},
						}})
					}
					armed = true
					h.sweepAfter(time.Minute)
				}
				if looks == 0 {
					t.Fatal("riley got no post in that pass")
				}
			})
		}
	}
}

// A group message goes through a loop of its own, and can name several seats.
func TestAPlaceCountsWhileAnotherSeatOfAGroupIsSlow(t *testing.T) {
	var h *personRetryHarness
	looks := 0
	gc, srv := newPasteGC(t, func(_ int, session, _ string) string {
		if session == "riley" {
			looks++
			if !h.newerHeld("ollie") {
				t.Error("line one has no place at ollie")
			}
		}
		return ""
	})
	gc.status = func(n int) int {
		if gc.sessions[n-1] == "ollie" {
			return http.StatusNotFound
		}
		return 0
	}
	group := personSurfaces[2]
	h = openPersonSurface(t, group, gc, srv.URL)
	h.gw.dmBindStore = loadDMBindingsStore(t, h.companyHarness, dmBindingsFile{SchemaVersion: 1,
		DMBindings: []DMBinding{{Agent: "ollie", Session: "ollie"}, {Agent: "riley", Session: "riley"}}})
	if err := os.WriteFile(filepath.Join(h.gw.secretsDir, "bot-token-riley.txt"), []byte("xoxb-riley"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.sayOn(t, group, "<@U0AAAAAA2> line one")
	if looks != 1 {
		t.Fatalf("riley got %d posts, want 1", looks)
	}
}

// The same when the pass finds no session at the last seat it looks at, and then
// waits for the first.
func TestAPlaceAtTheLastSeatCountsWhileTheFirstIsSlow(t *testing.T) {
	var h *personRetryHarness
	looks := 0
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.status = func(n int) int {
		if gc.sessions[n-1] == "riley-main" {
			return http.StatusNotFound
		}
		return 0
	}
	gc.onStream = func(int) {
		looks++
		if !h.newerHeld("riley-main") {
			t.Error("line one has no place at riley-main")
		}
	}
	h = openTwoSeats(t, gc, srv.URL)
	h.sayOn(t, personSurfaces[0], "line one")
	if looks != 1 {
		t.Fatalf("%d waits for a result, want ollie's alone", looks)
	}
}

// Line one waited, and lands at ollie. The newer lines there do not wait for the
// slow seat of line one.
func TestALineThatLandedHoldsNothingWhileAnotherSeatIsSlow(t *testing.T) {
	var h *personRetryHarness
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.status = func(n int) int { // both seats refuse the first post
		if n <= 2 {
			return http.StatusConflict
		}
		return 0
	}
	free := false
	gc.onStream = func(n int) {
		gc.mu.Lock()
		slow := n > 2 && gc.sessions[n-1] == "riley-main"
		gc.mu.Unlock()
		for began := time.Now(); slow && !free && time.Since(began) < 15*time.Second; time.Sleep(20 * time.Millisecond) {
			free = !h.newerHeld("ollie-main")
		}
	}
	h = openTwoSeats(t, gc, srv.URL)
	h.sayOn(t, personSurfaces[0], "line one")
	if !h.newerHeld("ollie-main") {
		t.Fatal("a refused line holds nothing")
	}
	h.sweepAfter(time.Minute)
	if !free {
		t.Fatal("line one had landed at ollie, and held the newer lines there until riley had it too")
	}
	if _, landed := gc.counts(); landed != 2 {
		t.Fatalf("%d copies landed, want one at each seat", landed)
	}
}

// The pass ends its wait for a slow seat when it is time to look again for the
// session of the other: that one can be up long before.
func TestASeatWithoutASessionDoesNotWaitForASlowSeat(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.status = func(n int) int {
		if gc.sessions[n-1] == "ollie-main" && n <= 2 {
			return http.StatusNotFound
		}
		return 0
	}
	gc.blocked = map[string]bool{"riley-main": true}
	h := openTwoSeats(t, gc, srv.URL)
	h.gw.sweepInterval, h.gw.asyncResultTimeout = time.Second, 20*time.Second
	began := time.Now()
	h.sayOn(t, personSurfaces[0], "line one")
	if waited := time.Since(began); waited > 15*time.Second {
		t.Errorf("the pass waited %s for riley", waited.Round(time.Second))
	}
	h.advance(time.Minute)
	h.gw.sweepOnce()
	h.wait()
	if _, landed := gc.counts(); landed != 2 {
		t.Fatalf("%d copies landed, want one at each seat", landed)
	}
}

// Every try without a session counts. The timers of the other seat's part do not
// make them come faster than the sweep.
func TestAnotherSeatsTimerUsesUpNoTries(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	gc.status = func(n int) int {
		if gc.sessions[n-1] == "riley-main" {
			return http.StatusNotFound
		}
		return 0
	}
	h := openTwoSeats(t, gc, srv.URL)
	h.sayOn(t, personSurfaces[0], "line one")
	for i := 0; i < 8; i++ { // ollie's part is due every 30 seconds
		h.sweepAfter(30 * time.Second)
	}
	riley := 0
	for _, session := range gc.sessions {
		if session == "riley-main" {
			riley++
		}
	}
	if riley != 5 {
		t.Fatalf("%d tries at riley in four minutes, want one now and one each minute", riley)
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

// A receipt can be parked for a while, as when its room is out of the directory.
// Its line holds nothing then, and has its place again afterwards.
func TestAParkedLineFindsItsPlaceAgain(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	gc.status = func(int) int { return http.StatusNotFound }
	origin := h.say(t, "line one")
	newer := &IngressReceipt{Origin: ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now().Add(time.Second))}}
	for _, status := range []string{ingressStatusRouting, ingressStatusReceived, ingressStatusRouting} {
		r, _ := h.receipts.Get(origin)
		r.Status = status
		if err := h.receipts.Update(r); err != nil {
			t.Fatal(err)
		}
		if held := h.gw.olderLineHeld(newer, TargetDelivery{Session: "ollie-main"}); held != (status == ingressStatusRouting) {
			t.Fatalf("status %q: line one holds a newer one: %t", status, held)
		}
	}
}
