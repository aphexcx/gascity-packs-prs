package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const refusedForGood = `nudge: payload delivered to tmux but submit not confirmed: the payload is still in the input line: session "ollie-main"`

// unknownEnds are the ways a post can end without anyone knowing whether the
// line landed. arm sets the first post up to end that way.
var unknownEnds = map[string]func(gc *pasteGC){
	"no answer to the post":     func(gc *pasteGC) { gc.drop = func(n int) bool { return n == 1 } },
	"accepted, no result ever":  func(gc *pasteGC) { gc.silent = func(n int) bool { return n == 1 } },
	"gc's own limit ran out":    func(gc *pasteGC) { gc.failed["req-1"] = "timeout|session.message timed out after 4m0s" },
	"gc failed inside the send": func(gc *pasteGC) { gc.failed["req-1"] = "internal_error|panic: test" },
	"a gateway's 502":           func(gc *pasteGC) { gc.gateway = func(n int) bool { return n == 1 } },
}

// A post whose end nobody knows is never followed by a blind second one: when
// the line stands in the session's transcript it is delivered, once.
func TestLineWithUnknownEndThatLandedIsNotPostedAgain(t *testing.T) {
	for name, arm := range unknownEnds {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			h := newPersonRetryHarness(t, srv.URL, gc)
			arm(gc)
			origin := h.say(t, "order twelve more")
			for i := 0; i < 8; i++ {
				h.sweepAfter(150 * time.Second)
			}
			posts, landed := gc.counts()
			if posts != 1 || landed != 1 {
				t.Fatalf("posts=%d landed=%d, want 1 and 1", posts, landed)
			}
			if got := h.status(t, origin); got != ingressStatusDelivered {
				t.Fatalf("receipt = %q, want delivered", got)
			}
		})
	}
}

// When the transcript shows that the line did not land, and gc can no longer
// deliver the first post, the line gets another try and says that it is late.
func TestLineWithUnknownEndThatDidNotLandIsTriedAgain(t *testing.T) {
	for name, arm := range unknownEnds {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n == 1 {
					return "timeout|session.message timed out after 4m0s"
				}
				return ""
			})
			h := newPersonRetryHarness(t, srv.URL, gc)
			arm(gc)
			origin := h.say(t, "order twelve more")
			for i := 0; i < 4; i++ { // four minutes: gc may still deliver the first post
				h.sweepAfter(time.Minute)
			}
			if posts, _ := gc.counts(); posts != 1 {
				t.Fatalf("posts = %d within gc's own limit, want 1", posts)
			}
			for i := 0; i < 3; i++ {
				h.sweepAfter(time.Minute)
			}
			posts, landed := gc.counts()
			if posts != 2 || landed != 1 {
				t.Fatalf("posts=%d landed=%d after gc's limit, want 2 and 1", posts, landed)
			}
			if got := h.status(t, origin); got != ingressStatusDelivered {
				t.Fatalf("receipt = %q, want delivered", got)
			}
			if !strings.HasPrefix(gc.landed[0], "<system-reminder>\nLATE COPY, not a new message. It was written at ") {
				t.Fatalf("the second try does not say it is late: %q", strings.SplitN(gc.landed[0], "\n", 3)[1])
			}
		})
	}
}

// A transcript that cannot be read, or that begins after the post, proves
// nothing. The line is not posted again, and after ten minutes it stands on
// the record as unknown and holds no newer line back.
func TestLineWithUnknownEndAndNoProofIsNotPostedAgain(t *testing.T) {
	// posts and end of line one, and of line two: gc calls it a success, and it
	// is typed at once, but where no transcript can be read nobody may say that
	// a turn was given it (gp-stu6i).
	for transcript, want := range map[string]struct {
		posts        int
		older, newer string
	}{
		"unreadable": {2, ingressStatusFailed, ingressStatusRouting},
	} {
		t.Run(transcript, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n == 1 {
					return "timeout|"
				}
				return ""
			})
			gc.drop = func(n int) bool { return n == 1 }
			gc.transcript = transcript
			h := newPersonRetryHarness(t, srv.URL, gc)
			older := h.say(t, "line one")
			h.advance(time.Second)
			newer := h.say(t, "line two")
			for i := 0; i < 9; i++ {
				h.sweepAfter(time.Minute)
				if posts, _ := gc.counts(); posts != 1 {
					t.Fatalf("posts = %d, want 1: nobody knows yet where line one is", posts)
				}
			}
			for i := 0; i < 3; i++ {
				h.sweepAfter(time.Minute)
			}
			r, _ := h.receipts.Get(older)
			if r.Status != want.older {
				t.Fatalf("older = %q, want %s", r.Status, want.older)
			}
			for _, td := range r.Targets {
				if !strings.HasPrefix(td.Detail, "unknown: ") {
					t.Fatalf("detail = %q, want it to say unknown", td.Detail)
				}
			}
			if got := h.status(t, newer); got != want.newer {
				t.Fatalf("newer = %q, want %s", got, want.newer)
			}
			if posts, landed := gc.counts(); posts != want.posts || landed != 1 {
				t.Fatalf("posts=%d landed=%d, want one post for each line and only the newer one landed", posts, landed)
			}
		})
	}
}

// A transcript that begins after the post belongs to the next conversation of the
// session. When it began after gc's own limit, a post with no known end went to the
// one before it, and the line is posted to the new one at once. When it began
// earlier, the post can stand in its queue: the line waits for the end of a turn, is
// kept meanwhile, and is posted then. Both copies say that there may be another.
func TestLineWithUnknownEndGoesToTheNextConversationOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		after  time.Duration
		atOnce bool
	}{"after gc's limit": {6 * time.Minute, true}, "within gc's limit": {time.Minute, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gc, srv := newPasteGC(t, func(n int, _, _ string) string { return map[bool]string{true: "timeout|"}[n == 1] })
			gc.drop = func(n int) bool { return n == 1 }
			h := newPersonRetryHarness(t, srv.URL, gc)
			gc.typedAway(2)
			gc.gone = true
			origin := h.say(t, "order twelve more")
			h.advance(tc.after)
			gc.handoff(h.now())
			for i := 0; i < 30; i++ {
				h.sweepAfter(time.Minute)
			}
			if posts, _ := gc.counts(); (posts == 2) != tc.atOnce || posts > 2 {
				t.Fatalf("posts = %d behind the first turn, want the second one at once: %t", posts, tc.atOnce)
			}
			if got := h.status(t, origin); got != ingressStatusRouting {
				t.Fatalf("receipt = %q, want routing: nobody read it yet, and it is not given up", got)
			}
			gc.endTurn(h.now())
			for i := 0; i < 4; i++ {
				h.sweepAfter(time.Minute)
			}
			posts, _ := gc.counts()
			if !tc.atOnce && posts != 2 {
				t.Fatalf("posts = %d after the turn ended, want 2", posts)
			}
			if !strings.Contains(gc.posts[1], "You may have this already") {
				t.Fatalf("the second copy does not say that there may be another: %q", strings.SplitN(gc.posts[1], "\n", 3)[1])
			}
		})
	}
}

// A line that is late already gets the same looks after a post with no known end
// as a new one: a session in the middle of a turn shows a typed line only when
// the turn ends, so nothing is said about it before eight minutes.
func TestLateLineIsLookedForInABusySession(t *testing.T) {
	const refusals = 30 // a quarter of an hour
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n <= refusals {
			return refusedHooksRunning
		}
		return "timeout|"
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "order twelve more")
	for i := 0; i < refusals; i++ {
		h.sweepAfter(30 * time.Second)
	}
	posts, _ := gc.counts()
	gc.mu.Lock()
	gc.working = true
	gc.mu.Unlock()
	for i := 0; i < 14; i++ {
		if i == 7 { // the turn ends, and the session reads the line
			gc.mu.Lock()
			gc.working, gc.entries["ollie-main"] = false, []pasteEntry{{h.now(), gc.posts[posts-1]}}
			gc.mu.Unlock()
		}
		h.sweepAfter(time.Minute)
	}
	if again, _ := gc.counts(); posts != refusals+1 || again != posts {
		t.Fatalf("posts=%d and then %d, want %d and no more", posts, again, refusals+1)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// A newer line waits until the older one's place is known, so the session
// reads them in order.
func TestNewerLineWaitsForAnUnknownEnd(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n == 1 {
			return "timeout|"
		}
		return ""
	})
	gc.drop = func(n int) bool { return n == 1 }
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	for i := 0; i < 8; i++ {
		h.sweepAfter(time.Minute)
	}
	if len(gc.landed) != 2 || !strings.Contains(gc.landed[0], "line one") || !strings.Contains(gc.landed[1], "line two") {
		t.Fatalf("landed %d line(s), want line one, then line two", len(gc.landed))
	}
}

// Go's transport sends a request that carries an Idempotency-Key a second time
// by itself when a used connection closes without an answer. gc does not know
// the key for this call, so that would be a second copy in the session.
func TestPostIsNotResentByTheTransport(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	gc.drop = func(n int) bool { return n == 2 }
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.say(t, "line one") // leaves a connection open for the next post
	h.advance(time.Second)
	h.say(t, "line two")
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("gc got %d posts for two lines, want 2", posts)
	}
}

// A crash between the post and its answer leaves an unknown end too. The next
// start looks into the transcript before it posts.
func TestCrashAfterThePostDoesNotPostAgain(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	var atPost map[string]TargetDelivery
	gc.drop = func(n int) bool {
		if r, err := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now())}); err == nil && r != nil {
			atPost = r.Targets
		}
		return false
	}
	origin := h.say(t, "order twelve more")
	// The process died while gc had the post: what is on disk is what it had
	// written by then.
	r, _ := h.receipts.Get(origin)
	r.Status, r.Targets = ingressStatusRouting, atPost
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
	h.reopen(t, srv.URL, 4)
	h.gw.now = h.now
	if err := h.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	h.openBarrier()
	h.wait()
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posts = %d after the crash, want 1", posts)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// A pending line that an older adapter posted without an answer carries only
// its error text. It is looked for before it is posted.
func TestPendingLineOfAnOlderAdapterIsLookedForFirst(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "order twelve more")
	r, _ := h.receipts.Get(origin)
	for key, td := range r.Targets {
		r.Targets[key] = TargetDelivery{Session: td.Session, Kind: td.Kind, Agent: td.Agent, IdempotencyKey: td.IdempotencyKey,
			Status: companyTargetPending, Attempts: 3, UpdatedAt: h.now(),
			Detail: `POST: Post "http://127.0.0.1:1/v0": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`}
	}
	r.Status = ingressStatusRouting
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posts = %d, want the one of the older adapter", posts)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// While gc certainly does not take the line it is safe to post again, so the
// line is tried at the same pace as a refused one and lands soon after.
func TestLineGCDidNotTakeIsTriedUntilItLands(t *testing.T) {
	for name, code := range map[string]int{
		"unavailable":               http.StatusServiceUnavailable,
		"too many requests":         http.StatusTooManyRequests,
		"a prompt open in the pane": http.StatusConflict,
	} {
		t.Run(name, func(t *testing.T) {
			refusals := 2
			if code == http.StatusServiceUnavailable {
				refusals = companyMaxDeliveryAttempts + 2 // more than the cap of other failures
			}
			gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
			gc.status = func(n int) int {
				if n <= refusals {
					return code
				}
				return 0
			}
			h := newPersonRetryHarness(t, srv.URL, gc)
			origin := h.say(t, "are you there?")
			for i := 0; i < refusals; i++ {
				h.sweepAfter(30 * time.Second)
			}
			posts, landed := gc.counts()
			if posts != refusals+1 || landed != 1 {
				t.Fatalf("posts=%d landed=%d, want %d and 1", posts, landed, refusals+1)
			}
			if got := h.status(t, origin); got != ingressStatusDelivered {
				t.Fatalf("receipt = %q, want delivered", got)
			}
		})
	}
}

// The same with no gc behind the port at all.
func TestLineIsTriedWhileGCIsDown(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	live := h.gw.cfg.gcAPIBase
	h.gw.cfg.gcAPIBase = "http://127.0.0.1:1"
	origin := h.say(t, "are you there?")
	h.sweepAfter(30 * time.Second)
	h.gw.cfg.gcAPIBase = live
	h.sweepAfter(30 * time.Second)
	if posts, landed := gc.counts(); posts != 1 || landed != 1 {
		t.Fatalf("posts=%d landed=%d half a minute after gc came back, want 1 and 1", posts, landed)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// gc said the text may stand in the input line, and then it was submitted
// after all: the line is delivered, not failed.
func TestLineReportedInThePaneThatLandedIsDelivered(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedForGood })
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "order twelve more")
	gc.mu.Lock()
	gc.entries["ollie-main"] = append(gc.entries["ollie-main"], pasteEntry{h.now().Add(10 * time.Second), gc.posts[0]})
	gc.mu.Unlock()
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
	if posts, _ := gc.counts(); posts != 1 {
		t.Fatalf("posts = %d, want 1", posts)
	}
}

// A company bot's line is posted again after an unanswered post, as before,
// but not when the transcript shows that it landed.
func TestPeerLineWithUnknownEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		landed bool
		posts  int
	}{"landed": {true, 1}, "did not land": {false, 2}} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n == 1 && !tc.landed {
					return "timeout|"
				}
				return ""
			})
			gc.drop = func(n int) bool { return n == 1 }
			h := newPersonRetryHarness(t, srv.URL, gc)
			origin := h.say(t, "order twelve more")
			h.makePeerLine(t, origin, gc)
			for i := 0; i < 7; i++ {
				h.sweepAfter(time.Minute)
			}
			if posts, landed := gc.counts(); posts != tc.posts || landed != 1 {
				t.Fatalf("posts=%d landed=%d, want %d and 1", posts, landed, tc.posts)
			}
			if got := h.status(t, origin); got != ingressStatusDelivered {
				t.Fatalf("receipt = %q, want delivered", got)
			}
		})
	}
}
