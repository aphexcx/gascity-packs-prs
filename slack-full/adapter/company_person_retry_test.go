package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Refusals as gc words them in the request.failed event of an accepted
// session.message. In the first group gc looked at the pane and stopped before
// it pasted anything.
const (
	refusedHooksRunning = `sending message to session: nudge: preserved draft deferred delivery: the pane shows a prompt's UserPromptSubmit hooks running: target "ollie-main"`
	refusedUnreadable   = `sending message to session: nudge: preserved draft deferred delivery: target "ollie-main" composer is unreadable`
	refusedOtherPaste   = "sending message to session: nudge: preserved draft deferred delivery\nnudge: draft has no matching paste provenance: target \"ollie-main\" holds a collapsed paste with a different or ambiguous shape"
)

// pasteGC accepts every session.message and settles it on the event stream.
// refuse returns gc's error message for the n-th post (from 1), or "" when the
// text lands in the session.
type pasteGC struct {
	mu     sync.Mutex
	refuse func(n int, session, body string) string
	posts  []string
	landed []string
	failed map[string]string

	// How the n-th post ends besides that: drop closes the connection without
	// an answer, gateway answers 502 in gc's place, status answers with that
	// HTTP status and takes nothing, and silent accepts and never says how it
	// ended. nil or zero: as above.
	drop    func(n int) bool
	gateway func(n int) bool
	status  func(n int) int
	silent  func(n int) bool
	// The sessions' transcripts: every landed text at the time it landed,
	// after one entry of an hour before the clock's start.
	now        func() time.Time
	transcript string // "", "unreadable" or "starts later"
	entries    map[string][]pasteEntry
	start      time.Time
}

type pasteEntry struct {
	at   time.Time
	text string
}

func newPasteGC(t *testing.T, refuse func(n int, session, body string) string) (*pasteGC, *httptest.Server) {
	t.Helper()
	gc := &pasteGC{refuse: refuse, failed: map[string]string{}, now: time.Now, entries: map[string][]pasteEntry{}}
	srv := httptest.NewServer(http.HandlerFunc(gc.serve))
	t.Cleanup(srv.Close)
	return gc, srv
}

func (gc *pasteGC) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case isDeliverPost(r):
		raw, _ := io.ReadAll(r.Body)
		var sent gcSessionMessageRequest
		_ = json.Unmarshal(raw, &sent)
		parts := strings.Split(r.URL.Path, "/")
		session := parts[len(parts)-2]
		gc.mu.Lock()
		gc.posts = append(gc.posts, sent.Message)
		n := len(gc.posts)
		id := fmt.Sprintf("req-%d", n)
		if gc.status != nil {
			if code := gc.status(n); code != 0 {
				gc.mu.Unlock()
				http.Error(w, "pending_interaction: a prompt waits for its answer", code)
				return
			}
		}
		if why := gc.refuse(n, session, sent.Message); why != "" {
			gc.failed[id] = why
		} else {
			gc.landed = append(gc.landed, sent.Message)
			gc.entries[session] = append(gc.entries[session], pasteEntry{gc.now(), sent.Message})
		}
		dropped := gc.drop != nil && gc.drop(n)
		gateway := gc.gateway != nil && gc.gateway(n)
		gc.mu.Unlock()
		if gateway {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if dropped {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"status":"accepted","request_id":%q,"event_cursor":"%d"}`, id, n)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events/stream"):
		id := "req-" + r.URL.Query().Get("after_seq")
		n, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		gc.mu.Lock()
		why, bad := gc.failed[id]
		silent := gc.silent != nil && gc.silent(n)
		gc.mu.Unlock()
		if silent {
			w.Header().Set("Content-Type", "text/event-stream")
			return
		}
		event := map[string]any{"type": companyAsyncSuccessEvent, "payload": map[string]string{"request_id": id}}
		if bad {
			code := "message_failed"
			if c, rest, ok := strings.Cut(why, "|"); ok { // "<error code>|<message>"
				code, why = c, rest
			}
			event = map[string]any{"type": companyAsyncFailureEvent, "payload": map[string]string{
				"request_id": id, "operation": companyAsyncMessageOperation, "error_code": code, "error_message": why}}
		}
		data, _ := json.Marshal(event)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/transcript"):
		gc.serveTranscript(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (gc *pasteGC) serveTranscript(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	session := parts[len(parts)-2]
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.transcript == "unreadable" {
		http.Error(w, "no transcript", http.StatusInternalServerError)
		return
	}
	entry := func(i int, at time.Time, text string) map[string]any {
		return map[string]any{"type": "user", "uuid": fmt.Sprintf("entry-%d", i), "timestamp": at.UTC().Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": text}}
	}
	answer := func(at time.Time) map[string]any {
		return map[string]any{"type": "assistant", "uuid": "answer", "timestamp": at.UTC().Format(time.RFC3339Nano),
			"message": map[string]any{"role": "assistant", "stop_reason": "end_turn"}}
	}
	first := gc.start.Add(-time.Hour)
	if gc.transcript == "starts later" {
		first = gc.now()
	}
	messages := []map[string]any{entry(0, first, "an earlier turn"), answer(first)}
	for i, e := range gc.entries[session] {
		if !e.at.Before(first) {
			messages = append(messages, entry(i+1, e.at, e.text), answer(e.at))
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "messages": messages})
}

func (gc *pasteGC) counts() (posts, landed int) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	return len(gc.posts), len(gc.landed)
}

// personRetryHarness is a company room with a clock the test moves.
type personRetryHarness struct {
	*companyHarness
	mu    sync.Mutex
	clock time.Time
}

func newPersonRetryHarness(t *testing.T, url string, gcs ...*pasteGC) *personRetryHarness {
	t.Helper()
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := &personRetryHarness{companyHarness: newCompanyHarness(t, url, &df, &bf, 4), clock: time.Now().UTC().Truncate(time.Second)}
	h.gw.now = h.now
	h.gw.cfg.cityPath = t.TempDir()
	for _, gc := range gcs {
		gc.now, gc.start = h.now, h.clock
	}
	h.openBarrier()
	return h
}

func (h *personRetryHarness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func (h *personRetryHarness) advance(d time.Duration) {
	h.mu.Lock()
	h.clock = h.clock.Add(d)
	h.mu.Unlock()
}

// say admits one line of a person, written now, and lets its first try settle.
func (h *personRetryHarness) say(t *testing.T, text string) ReceiptOrigin {
	t.Helper()
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now())}
	if w, handled := h.admitViaHandler(t, humanMessage(origin.TS, text), 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()
	return origin
}

func (h *personRetryHarness) sweepAfter(d time.Duration) {
	h.advance(d)
	h.gw.sweepOnce()
	h.wait()
}

func (h *personRetryHarness) status(t *testing.T, origin ReceiptOrigin) string {
	t.Helper()
	r, err := h.receipts.Get(origin)
	if err != nil || r == nil {
		t.Fatalf("receipt = %+v, err=%v", r, err)
	}
	return r.Status
}

// A line of a person that gc refused before it pasted anything is tried again
// until it lands, however many times that takes, and lands once.
func TestPersonLineRefusedBeforePasteIsTriedUntilItLands(t *testing.T) {
	for name, why := range map[string]string{
		"hooks running":            refusedHooksRunning,
		"composer unreadable":      refusedUnreadable,
		"another paste in the way": refusedOtherPaste,
	} {
		t.Run(name, func(t *testing.T) {
			const refusals = companyMaxDeliveryAttempts + 3 // more than the cap of other failures
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n <= refusals {
					return why
				}
				return ""
			})
			h := newPersonRetryHarness(t, srv.URL, gc)
			origin := h.say(t, "please stop the rollout")
			for i := 0; i < refusals; i++ {
				if got := h.status(t, origin); got != ingressStatusRouting {
					posts, _ := gc.counts()
					t.Fatalf("after %d refused post(s) the receipt is %q, want it still %q", posts, got, ingressStatusRouting)
				}
				h.sweepAfter(30 * time.Second)
			}
			posts, landed := gc.counts()
			if posts != refusals+1 || landed != 1 {
				t.Fatalf("posts=%d landed=%d, want %d and 1", posts, landed, refusals+1)
			}
			if got := h.status(t, origin); got != ingressStatusDelivered {
				t.Fatalf("receipt = %q, want delivered", got)
			}
			h.sweepAfter(time.Minute)
			if again, _ := gc.counts(); again != posts {
				t.Fatalf("a delivered line was posted again: %d posts, want %d", again, posts)
			}
		})
	}
}

// When the text may already be in the pane, or gc does not say, a second post
// could put the line there twice. One post, never another.
func TestPersonLineThatMayBeInThePaneIsNeverPostedAgain(t *testing.T) {
	for name, why := range map[string]string{
		"pasted, submit held for hooks": `sending message to session: nudge: preserved draft deferred delivery: the pane shows a prompt's UserPromptSubmit hooks running: the paste is in the input line and its submit is held`,
		"still in the input line":       `nudge: payload delivered to tmux but submit not confirmed: the payload is still in the input line: session "ollie-main"`,
		"entered, never seen busy":      `sending message to session: nudge: submit Enter delivered and composer drained but busy state was never observed: session "ollie-main"`,
		"earlier paste not shown":       `sending message to session: nudge: preserved draft deferred delivery: nudge: owned draft does not match the pending payload: nudge: earlier paste accepted but never shown: waiting for earlier paste to render`,
		"queue lock":                    `queueing deferred submit: locking nudge queue: timed out waiting 5s for lock`,
		"refusal quoted inside another": `nudge: partial paste delivery after ` + refusedHooksRunning + `: 100 of 200 bytes`,
		"words of a later gc":           `the pane was busy`,
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return why })
			h := newPersonRetryHarness(t, srv.URL, gc)
			origin := h.say(t, "order twelve more")
			for i := 0; i < 5; i++ {
				h.sweepAfter(6 * time.Minute)
			}
			if posts, _ := gc.counts(); posts != 1 {
				t.Fatalf("posts = %d, want 1", posts)
			}
			if got := h.status(t, origin); got != ingressStatusFailed {
				t.Fatalf("receipt = %q, want failed", got)
			}
		})
	}
}

// Two tries of a waiting line are never more than 30 seconds apart, without
// waiting for the minute's sweep.
func TestPersonLineRetryPace(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	var mu sync.Mutex
	var delays []time.Duration
	var fire func()
	h.gw.after = func(d time.Duration, f func()) func() bool {
		mu.Lock()
		defer mu.Unlock()
		delays, fire = append(delays, d), f
		return func() bool { return true }
	}
	h.say(t, "are you there?")
	for i := 0; i < 8; i++ {
		mu.Lock()
		if len(delays) != i+1 {
			mu.Unlock()
			t.Fatalf("after try %d there are %d planned tries, want one more", i+1, len(delays))
		}
		d, f := delays[i], fire
		mu.Unlock()
		if d <= 0 || d > 30*time.Second {
			t.Fatalf("try %d is planned in %s, want more than 0 and at most 30s", i+2, d)
		}
		h.advance(d)
		f()
		h.wait()
		if posts, _ := gc.counts(); posts != i+2 {
			t.Fatalf("posts = %d after planned try %d, want %d", posts, i+1, i+2)
		}
	}
}

// A newer line of the session waits for the older one that gc refused, so the
// session reads them in the order they were written.
func TestPersonLinesLandInTheirOrder(t *testing.T) {
	var mu sync.Mutex
	refusing := true
	gc, srv := newPasteGC(t, func(int, string, string) string {
		mu.Lock()
		defer mu.Unlock()
		if refusing {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	first := h.say(t, "line one")
	mu.Lock()
	refusing = false // the pane would take the second line at once
	mu.Unlock()
	h.advance(time.Second)
	second := h.say(t, "line two")
	h.advance(time.Second)
	third := h.say(t, "line three")
	if _, landed := gc.counts(); landed != 0 {
		t.Fatalf("%d newer line(s) landed before the older refused one", landed)
	}
	for i := 0; i < 4; i++ {
		h.sweepAfter(30 * time.Second)
	}
	gc.mu.Lock()
	landed := append([]string(nil), gc.landed...)
	gc.mu.Unlock()
	if len(landed) != 3 {
		t.Fatalf("landed %d line(s), want 3", len(landed))
	}
	for i, want := range []string{"line one", "line two", "line three"} {
		if !strings.Contains(landed[i], "Message text:\n"+want) {
			t.Errorf("line %d to land is not %q", i+1, want)
		}
	}
	for _, o := range []ReceiptOrigin{first, second, third} {
		if got := h.status(t, o); got != ingressStatusDelivered {
			t.Errorf("receipt %s = %q, want delivered", o.TS, got)
		}
	}
}

// An older line that may stand in the input line is never posted again. It does
// not hold the newer ones, and it ends as unknown after ten minutes.
func TestPersonLineBehindAnEndedLineIsReleased(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		switch n {
		case 1:
			return refusedHooksRunning
		case 2:
			return `nudge: payload delivered to tmux but submit not confirmed: the payload is still in the input line: session "ollie-main"`
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	older := h.say(t, "line one")
	h.advance(time.Second)
	newer := h.say(t, "line two")
	h.sweepAfter(30 * time.Second)
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, newer); got != ingressStatusDelivered {
		posts, _ := gc.counts()
		t.Fatalf("newer = %q after %d posts, want delivered", got, posts)
	}
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, older); got != ingressStatusFailed {
		t.Fatalf("older = %q, want failed", got)
	}
}

// A restart keeps the waiting line, its order and its one landing.
func TestPersonLineRetrySurvivesRestart(t *testing.T) {
	var mu sync.Mutex
	refusing := true
	gc, srv := newPasteGC(t, func(int, string, string) string {
		mu.Lock()
		defer mu.Unlock()
		if refusing {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	mu.Lock()
	refusing = false
	mu.Unlock()

	h.reopen(t, srv.URL, 4)
	h.gw.now = h.now
	if err := h.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	h.openBarrier()
	h.wait()
	for i := 0; i < 3; i++ {
		h.sweepAfter(30 * time.Second)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.landed) != 2 || !strings.Contains(gc.landed[0], "line one") || !strings.Contains(gc.landed[1], "line two") {
		t.Fatalf("landed %d line(s) after the restart, want line one, then line two, once each", len(gc.landed))
	}
}

// A copy that lands late says when it was written, before anything else, and
// that it is not a new message. A line that lands at once says nothing.
func TestPersonLineSaysWhenItWasWritten(t *testing.T) {
	for _, tc := range []struct {
		name     string
		refusals int
		step     time.Duration
		want     string
	}{
		{"at once", 0, 0, ""},
		{"a try later", 1, 20 * time.Second, "This message was written at %s, 20 seconds ago. The session could not take it until now."},
		{"minutes later", 9, 30 * time.Second, "LATE COPY, not a new message. It was written at %s, 4 minutes ago. Check whether it still holds before you act on it."},
		{"hours later", 1, 3 * time.Hour, "LATE COPY, not a new message. It was written at %s, 3 hours ago. Check whether it still holds before you act on it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n <= tc.refusals {
					return refusedHooksRunning
				}
				return ""
			})
			h := newPersonRetryHarness(t, srv.URL, gc)
			written := h.now().Format(time.RFC3339)
			h.say(t, "pause every agent")
			for i := 0; i < tc.refusals; i++ {
				h.sweepAfter(tc.step)
			}
			gc.mu.Lock()
			defer gc.mu.Unlock()
			if len(gc.landed) != 1 {
				t.Fatalf("landed = %d, want 1", len(gc.landed))
			}
			second := strings.Split(gc.landed[0], "\n")[1]
			want := tc.want
			if want == "" {
				if strings.Contains(gc.landed[0], "was written at") {
					t.Fatalf("a prompt line carries a late mark: %q", second)
				}
				return
			}
			if want = fmt.Sprintf(want, written); second != want {
				t.Fatalf("first line of the reminder:\n got %q\nwant %q", second, want)
			}
		})
	}
}

// The retry belongs to the lines of persons. A company bot's line keeps the
// one try it had.
func TestPeerLineRefusedBeforePasteKeepsOneTry(t *testing.T) {
	td := TargetDelivery{Session: "ollie-main", Kind: wakeKindPeerInput, Status: companyTargetPending, RequestID: "req-1", EventCursor: "1", Attempts: 1}
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	gc.failed["req-1"] = refusedHooksRunning
	g := &companyGateway{cfg: config{gcAPIBase: srv.URL, cityName: "test-city"}, now: time.Now}
	g.settleCompanyAsyncTarget(&td)
	if td.Status != companyTargetFailed {
		t.Fatalf("status = %q, want failed", td.Status)
	}
}
