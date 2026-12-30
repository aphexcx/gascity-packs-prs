package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Refusals as gc words them in the request.failed event of an accepted
// session.message. In the first group gc looked at the pane and stopped before
// it pasted anything.
const (
	refusedHooksRunning = `sending message to session: nudge: preserved draft deferred delivery: the pane shows a prompt's UserPromptSubmit hooks running: target "ollie-main"`
	refusedUnreadable   = `sending message to session: nudge: preserved draft deferred delivery: target "ollie-main" composer is unreadable`
	refusedTypedText    = "sending message to session: nudge: preserved draft deferred delivery\nnudge: draft has no matching paste provenance: target \"ollie-main\" has no matching paste provenance"
	refusedOtherPaste   = "sending message to session: nudge: preserved draft deferred delivery\nnudge: draft has no matching paste provenance: target \"ollie-main\" holds a collapsed paste with a different or ambiguous shape"
)

// Which of gc's failures say that nothing was pasted.
func TestRefusedBeforePasteSentences(t *testing.T) {
	const draft = "nudge: preserved draft deferred delivery"
	const unowned = "\nnudge: draft has no matching paste provenance"
	for sentence, want := range map[string]bool{
		refusedHooksRunning: true,
		refusedUnreadable:   true,
		refusedOtherPaste:   true,
		refusedTypedText:    true,
		draft + unowned + unowned + `: target "s" has no matching paste provenance`:                                                                           true,
		draft + unowned + `: target "s" has no matching paste provenance and more`:                                                                            false,
		`nudge lock timeout for session "s": previous nudge may be hung`:                                                                                      true,
		`sending message to session: nudge lock timeout for session "s": previous nudge may be hung`:                                                          true,
		draft + `: own paste is younger than recovery age`:                                                                                                    true,
		draft + `: earlier paste has another or unknown retry owner`:                                                                                          true,
		draft + `: nudge: draft has no matching paste provenance: earlier paste is not confirmed detached`:                                                    true,
		draft + `: nudge: owned draft does not match the pending payload: nudge: earlier paste accepted but never shown: waiting for earlier paste to render`: true,
		`composer reserved by retry owner nudge-1a2b: ` + draft:                                                                                               true,
		`nudge lock timeout for pane "s": previous nudge may be hung`:                                                                                         false,
		draft + `: own paste remains held (busy-with-draft)`:                                                                                                  true,
		draft + `: composer changed after recovery`:                                                                                                           false,
		draft + `: draft belongs to another retry owner`:                                                                                                      false,
		draft + `: target "s" is not confirmed detached for draft retry`:                                                                                      false,
		draft + `: the pane shows a prompt's UserPromptSubmit hooks running: the paste is in the input line and its submit is held`:                           false,
	} {
		if got := companyRefusedBeforePaste.MatchString("message_failed: " + sentence); got != want {
			t.Errorf("%q: %v, want %v", sentence, got, want)
		}
	}
	if !companyRefusedBeforePaste.MatchString("resolve_failed: no store") {
		t.Error("a session that could not be found took a paste")
	}
}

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
	transcript string // "", "unreadable", "none", "starts later" or "older page unreadable"
	entries    map[string][]pasteEntry
	start      time.Time
	conflict   string          // the body of a refused post; "" is a prompt that waits
	pane       string          // the end of every session's pane; "" is an empty input line
	working    bool            // the sessions are in the middle of a turn
	open       atomic.Int32    // requests gc has not answered yet
	onLook     func()          // runs when a transcript is read
	blocked    map[string]bool // sessions whose posts never get a result while the caller waits
	sessions   []string        // of the posts
	postedAt   []time.Time     // of the posts
	hooks      []hookOutput    // what every session's prompt hooks put out
	toolHooks  []hookOutput    // what its tool hooks gave it during a turn of this conversation
	leaves     time.Time       // when every session asked for its own end; zero when none did

	// A seat's record outlives its conversations. unread names the posts gc
	// calls a success and no turn was given; queued holds their texts until
	// readQueue or handoff. began is when the present conversation started, zero
	// for the first one.
	unread   func(n int) bool
	queued   map[string][]string
	began    time.Time
	gone     bool      // between two conversations: nobody is at the pane
	stopped  bool      // the session goes on and writes no transcript any more
	ended    time.Time // the end of the last turn, once endTurn wrote it
	provider string    // of every session; "" is Claude Code
	// projects, when set, is where a conversation is kept after its handoff, as
	// Claude Code keeps it. ending is what every session wrote last in it.
	projects string
	ending   []map[string]any
	// pageFrom is when the newest page of every transcript begins, with an entry
	// of its own; what is older stands on the page before. Zero: there is one page.
	pageFrom time.Time

	record   func(session string) int // the status of a session's own record; nil answers 404
	onStream func(n int)              // runs when the adapter begins to wait for the end of the n-th post
}

// codexEntries writes entries as Codex does and gc serves them: no entry names
// its conversation, and gc leaves out the ones that begin it.
func codexEntries(messages []map[string]any) (out []map[string]any) {
	for _, m := range messages {
		role, text := m["type"], "an answer"
		if role == "user" {
			text = m["message"].(map[string]any)["content"].(string)
		}
		out = append(out, map[string]any{"type": "response_item", "timestamp": m["timestamp"],
			"payload": map[string]any{"type": "message", "role": role, "content": []map[string]any{{"type": "input_text", "text": text}}}})
	}
	return out
}

// leave ends every session's conversation. Until handoff nobody is at the
// panes, and gc still calls every post a success.
func (gc *pasteGC) leave() {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	gc.gone, gc.queued = true, nil
}

// handoff ends every session's conversation, with what stood in its input
// queue, and starts the next one.
func (gc *pasteGC) handoff(at time.Time) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.projects != "" {
		for session := range gc.entries {
			keepConversation(gc.projects, append(gc.conversation(session), gc.ending...))
		}
	}
	gc.began, gc.gone, gc.stopped, gc.queued, gc.entries, gc.ending = at, false, false, nil, map[string][]pasteEntry{}, nil
	gc.toolHooks, gc.leaves = nil, time.Time{}
}

// endTurn writes the end of the running turn. What stands in the queue is not
// taken up yet.
func (gc *pasteGC) endTurn(at time.Time) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	gc.working, gc.ended = false, at
}

func (gc *pasteGC) agent() string {
	switch gc.provider {
	case "":
		return "claude-example"
	case "-": // gc names none
		return ""
	}
	return gc.provider
}

// readQueue gives the sessions what stood in their input queues.
func (gc *pasteGC) readQueue(at time.Time) {
	gc.mu.Lock()
	defer gc.mu.Unlock()
	for session, texts := range gc.queued {
		for _, text := range texts {
			gc.landed = append(gc.landed, text)
			gc.entries[session] = append(gc.entries[session], pasteEntry{at, text})
		}
	}
	gc.queued = nil
}

// hookOutput is a prompt hook's output: shown is what the session was given of
// it, and whole all of it where the transcript keeps that too.
type hookOutput struct {
	at           time.Time
	shown, whole string
}

const emptyInputLine = "an answer\n\x1b[38;5;244m────────────\x1b[39m\n❯ \n────────────\n\n  bypass permissions on"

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
	if knowsEverybody(w, r) {
		return
	}
	gc.open.Add(1)
	defer gc.open.Add(-1)
	switch {
	case isDeliverPost(r):
		raw, _ := io.ReadAll(r.Body)
		var sent gcSessionMessageRequest
		_ = json.Unmarshal(raw, &sent)
		parts := strings.Split(r.URL.Path, "/")
		session := parts[len(parts)-2]
		gc.mu.Lock()
		gc.posts, gc.sessions, gc.postedAt = append(gc.posts, sent.Message), append(gc.sessions, session), append(gc.postedAt, gc.now())
		n := len(gc.posts)
		id := fmt.Sprintf("req-%d", n)
		if gc.status != nil {
			if code := gc.status(n); code != 0 {
				gc.mu.Unlock()
				why := gc.conflict
				if why == "" {
					why = "pending_interaction: a prompt waits for its answer"
				}
				http.Error(w, why, code)
				return
			}
		}
		if why := gc.refuse(n, session, sent.Message); why != "" {
			gc.failed[id] = why
		} else if gc.gone {
			// typed at a shell
		} else if gc.unread != nil && gc.unread(n) {
			if gc.queued == nil {
				gc.queued = map[string][]string{}
			}
			gc.queued[session] = append(gc.queued[session], sent.Message)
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
		if gc.onStream != nil {
			gc.onStream(n)
		}
		gc.mu.Lock()
		why, bad := gc.failed[id]
		silent := gc.silent != nil && gc.silent(n)
		blocked := n > 0 && n <= len(gc.sessions) && gc.blocked[gc.sessions[n-1]]
		gc.mu.Unlock()
		if blocked {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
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
		if gc.onLook != nil {
			gc.onLook()
		}
		gc.serveTranscript(w, r)
	case r.Method == http.MethodGet && r.URL.Query().Get("peek") == "true":
		gc.mu.Lock()
		pane, gone := gc.pane, gc.gone
		gc.mu.Unlock()
		if gone {
			pane = "Resume this session with:\nexample --resume\n$ "
		} else if pane == "" && gc.provider == "codex" {
			pane = "an answer\n\n› Ask for something\n"
		} else if pane == "" {
			pane = emptyInputLine
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"last_output": pane})
	case isGuardGET(r) && gc.record != nil:
		w.WriteHeader(gc.record(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (gc *pasteGC) serveTranscript(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	session := parts[len(parts)-2]
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.transcript == "unreadable" || (gc.transcript == "older page unreadable" && r.URL.Query().Get("before") != "") {
		http.Error(w, "no transcript", http.StatusInternalServerError)
		return
	}
	if gc.transcript == "none" {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "provider": gc.agent(), "messages": []any{}})
		return
	}
	messages, first := gc.conversation(session), gc.beganAt()
	pages := map[string]any{}
	if !gc.pageFrom.IsZero() && gc.pageFrom.After(first) {
		var older, newest []map[string]any
		conversation := messages[0]["sessionId"]
		for _, m := range append(messages, gc.answer(gc.pageFrom)) {
			m["sessionId"] = conversation
			if at, _ := time.Parse(time.RFC3339Nano, m["timestamp"].(string)); at.Before(gc.pageFrom) {
				older = append(older, m)
			} else {
				newest = append(newest, m)
			}
		}
		if messages = older; r.URL.Query().Get("before") == "" {
			messages, pages = newest, map[string]any{"has_older_messages": true, "truncated_before_message": "the-newest-page"}
		}
	}
	if gc.provider == "codex" {
		messages = codexEntries(messages)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "provider": gc.agent(), "messages": messages, "pagination": pages})
}

// beganAt is when the present conversation began. The caller holds gc.mu.
func (gc *pasteGC) beganAt() time.Time {
	switch {
	case !gc.began.IsZero():
		return gc.began
	case gc.transcript == "starts later":
		return gc.now()
	}
	return gc.start.Add(-time.Hour)
}

// answer is an entry of the model: the end of a turn, or a tool call in the middle
// of one. The caller holds gc.mu.
func (gc *pasteGC) answer(at time.Time) map[string]any {
	stop := "end_turn"
	if gc.working {
		stop = "tool_use"
	}
	return map[string]any{"type": "assistant", "uuid": "answer", "timestamp": at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "assistant", "stop_reason": stop}}
}

// conversation is what the transcript of a session's present conversation holds.
// The caller holds gc.mu.
func (gc *pasteGC) conversation(session string) []map[string]any {
	entry := func(i int, at time.Time, text string) map[string]any {
		return map[string]any{"type": "user", "uuid": fmt.Sprintf("entry-%d", i), "timestamp": at.UTC().Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": text}}
	}
	first, conversation := gc.beganAt(), "conversation-1"
	if !gc.began.IsZero() {
		conversation = "conversation-of-" + gc.began.UTC().Format(time.RFC3339Nano)
	}
	messages := []map[string]any{entry(0, first, "an earlier turn"), gc.answer(first)}
	for i, e := range gc.entries[session] {
		if !e.at.Before(first) && !gc.stopped {
			messages = append(messages, entry(i+1, e.at, e.text), gc.answer(e.at))
		}
	}
	if !gc.leaves.IsZero() {
		for _, raw := range fakeHandoffRequestEntries(conversation, gc.leaves) {
			var e map[string]any
			if err := json.Unmarshal(raw, &e); err != nil {
				panic(err)
			}
			messages = append(messages, e)
		}
	}
	for i, h := range gc.toolHooks {
		messages = append(messages, map[string]any{"type": "attachment", "uuid": fmt.Sprintf("tool-hook-%d", i), "timestamp": h.at.UTC().Format(time.RFC3339Nano),
			"attachment": map[string]any{"type": toolContextEntry, "hookEvent": "PostToolUse", "hookName": "PostToolUse:Bash", "content": []string{h.shown}}}, gc.answer(h.at))
	}
	for i, h := range gc.hooks {
		messages = append(messages, map[string]any{"type": "attachment", "uuid": fmt.Sprintf("hook-%d", i), "timestamp": h.at.UTC().Format(time.RFC3339Nano),
			"attachment": map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "exitCode": 0, "content": h.shown, "stdout": h.whole}}, gc.answer(h.at))
	}
	if !gc.ended.IsZero() && !gc.ended.Before(first) {
		messages = append(messages, gc.answer(gc.ended))
	}
	for _, m := range messages {
		m["sessionId"] = conversation
	}
	return messages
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
	h.looks, h.gw.assumeRead = true, false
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
		"hooks running":         refusedHooksRunning,
		"typed text in the way": refusedTypedText,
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

// When gc says that it pasted the text, a second post could put the line there
// twice. One post, never another.
func TestPersonLineThatMayBeInThePaneIsNeverPostedAgain(t *testing.T) {
	for name, why := range map[string]string{
		"pasted, submit held for hooks": `sending message to session: nudge: preserved draft deferred delivery: the pane shows a prompt's UserPromptSubmit hooks running: the paste is in the input line and its submit is held`,
		"still in the input line":       `nudge: payload delivered to tmux but submit not confirmed: the payload is still in the input line: session "ollie-main"`,
		"entered, never seen busy":      `sending message to session: nudge: submit Enter delivered and composer drained but busy state was never observed: session "ollie-main"`,
		"refusal quoted inside another": `nudge: partial paste delivery after ` + refusedHooksRunning + `: 100 of 200 bytes`,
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
		if !strings.Contains(landed[i], want+extmsgEnvelopeShort.footerLabel()) {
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
	h.gw.after = noTimer // the restart ends this adapter's timers with it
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

// The session gets a new context between a refusal and the next try, as after a
// handoff. The line is rendered again for it and goes on in its place: the refusal
// left gc's request on record, and that request is over.
func TestPersonLineKeepsItsPlaceOverANewContext(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new context %t", moved), func(t *testing.T) {
			gc, srv := newPasteGC(t, func(n int, _, _ string) string {
				if n == 1 {
					return refusedHooksRunning
				}
				return ""
			})
			h := newPersonRetryHarness(t, srv.URL, gc)
			h.gw.after = noTimer
			var epoch atomic.Int32
			h.gw.contextRead = func(TargetDelivery) (companySessionContextRead, error) {
				return companySessionContextRead{ID: "gc-1", SessionKey: "k", Epoch: fmt.Sprint(epoch.Load())}, nil
			}
			origin := h.say(t, "line one")
			h.advance(time.Second)
			h.say(t, "line two")
			key := func() (string, TargetDelivery) {
				r, _ := h.receipts.Get(origin)
				for _, td := range r.Targets {
					return td.IdempotencyKey, td
				}
				return "", TargetDelivery{}
			}
			before, td := key()
			if posts, _ := gc.counts(); posts != 1 || td.RequestID == "" || !td.waiting() {
				t.Fatalf("posts=%d target=%+v, want line one refused with gc's request on record, and line two behind it", posts, td)
			}
			if moved {
				epoch.Store(1)
			}
			for i := 0; i < 2; i++ {
				h.sweepAfter(30 * time.Second)
			}
			gc.mu.Lock()
			defer gc.mu.Unlock()
			if len(gc.landed) != 2 || !strings.Contains(gc.landed[0], "line one") || !strings.Contains(gc.landed[1], "line two") {
				t.Fatalf("landed %d line(s) after a minute, want line one, then line two", len(gc.landed))
			}
			if after, _ := key(); (after != before) != moved {
				t.Errorf("the key went from %q to %q, want a new one: %t", before, after, moved)
			}
		})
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
		{"minutes later", 9, 30 * time.Second, "LATE COPY, not a new message. It was written at %s, more than 3 minutes ago. Check whether it still holds before you act on it."},
		{"hours later", 1, 3 * time.Hour, "LATE COPY, not a new message. It was written at %s, more than 3 hours ago. Check whether it still holds before you act on it."},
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
	g.settleCompanyAsyncTarget(context.Background(), &td)
	if td.Status != companyTargetFailed {
		t.Fatalf("status = %q, want failed", td.Status)
	}
}

// One seat's slow answer does not hold up the next try for another seat of the
// same message, whether gc refused that one at the post or afterwards.
func TestRefusedLineDoesNotWaitForAnotherSeat(t *testing.T) {
	for name, atPost := range map[string]bool{"refused afterwards": false, "refused at the post": true} {
		t.Run(name, func(t *testing.T) {
			refusals := 0
			gc, srv := newPasteGC(t, func(_ int, session, _ string) string {
				if session == "ollie-main" && !atPost && refusals < 2 {
					refusals++
					return refusedHooksRunning
				}
				return ""
			})
			gc.status = func(n int) int {
				if atPost && gc.sessions[n-1] == "ollie-main" && refusals < 2 {
					refusals++
					return http.StatusConflict
				}
				return 0
			}
			gc.blocked = map[string]bool{"riley-main": true}
			df, bf := baseDirectoryFile(), baseBindingsFile()
			df.Rooms[0].AmbientWake = []string{"ollie", "riley"}
			h := &personRetryHarness{companyHarness: newCompanyHarness(t, srv.URL, &df, &bf, 4), clock: time.Now().UTC().Truncate(time.Second)}
			h.gw.now, h.gw.cfg.cityPath = h.now, t.TempDir()
			h.gw.after = func(time.Duration, func()) func() bool { return func() bool { return true } }
			gc.now, gc.start = h.now, h.clock
			h.openBarrier()
			began := time.Now()
			origin := h.say(t, "please stop the rollout")
			if waited := time.Since(began); waited > 45*time.Second {
				t.Fatalf("the pass waited %s for the other seat", waited)
			}
			h.sweepAfter(30 * time.Second)
			gc.mu.Lock()
			gc.blocked = nil
			gc.mu.Unlock()
			h.sweepAfter(30 * time.Second)
			r, _ := h.receipts.Get(origin)
			if r.Status != ingressStatusDelivered || len(gc.landed) != 2 {
				t.Fatalf("receipt = %q with %d landed, want both seats to have the line once: %+v", r.Status, len(gc.landed), r.Targets)
			}
		})
	}
}

// Once a post of the line had no known end, a later refusal can speak of that
// very paste. The line is looked for before it is posted again.
func TestRefusalAfterAnUnknownEndLeadsToALook(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		switch n {
		case 1:
			return "timeout|"
		case 2:
			return "nudge: preserved draft deferred delivery: own paste is younger than recovery age"
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "order twelve more")
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
		if posts, _ := gc.counts(); posts == 2 {
			break
		}
	}
	gc.mu.Lock() // gc submits the first paste now
	gc.entries["ollie-main"] = append(gc.entries["ollie-main"], pasteEntry{h.now(), gc.posts[0]})
	gc.mu.Unlock()
	for i := 0; i < 8; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts != 2 {
		t.Fatalf("posts = %d, want 2: the first one landed after all", posts)
	}
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
}

// A line of more than ten minutes holds no newer one while it is looked for.
// Once the look found it nowhere and it waits behind an older line, it holds
// them again, and the record says so at once: the rest of the pass can take
// minutes (gp-pxpqs).
func TestLineFoundNowhereIsOnRecordAsWaitingAtOnce(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	h.say(t, "line one")
	h.advance(time.Second)
	second := h.say(t, "line two")
	h.advance(companyLateLineAge + time.Minute)
	r, _ := h.receipts.Get(second)
	for key, td := range r.Targets { // gc refused its last post in words nobody knows
		td.Attempts, td.Refusals, td.Detail = 1, 1, "message_failed: something new"
		td.FirstPostAt, td.PostedAt, td.RefusedAt = h.now().Add(-2*time.Minute), h.now().Add(-2*time.Minute), h.now().Add(-time.Minute)
		td.RetryAt = h.now().Add(-time.Second)
		r.Targets[key] = td
	}
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
	const session = "\x00ollie-main"
	if holdsNewerLines(r, session, h.now()) {
		t.Fatal("a line that is still looked for after ten minutes holds the newer ones")
	}
	for key, td := range r.Targets {
		if !h.gw.heldBack(r, key, &td, h.now()) || td.Detail != companyDetailBehindOlderLine {
			t.Fatalf("the line does not wait behind the older one: %+v", td)
		}
	}
	if r, _ = h.receipts.Get(second); !holdsNewerLines(r, session, h.now()) {
		t.Fatalf("on record it does not hold the newer lines: %+v", r.Targets)
	}
}

// While a refused line is posted once more, nobody knows yet how that post ends.
// That is no line that is looked for: also after ten minutes it holds the newer
// ones, or one of them goes ahead of it in that moment.
func TestARefusedLineHoldsTheNewerOnesWhileItIsPostedAgain(t *testing.T) {
	var h *personRetryHarness
	var first ReceiptOrigin
	var letGo []string
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n > 1 { // gc has the post, and the adapter has no answer yet
			r, err := h.receipts.Get(first)
			if err != nil || r == nil {
				t.Errorf("receipt = %+v, err=%v", r, err)
			} else if !holdsNewerLines(r, "\x00ollie-main", h.now()) {
				letGo = append(letGo, h.now().Sub(r.ReceivedAt).Round(time.Minute).String())
			}
		}
		return refusedHooksRunning
	})
	h = newPersonRetryHarness(t, srv.URL, gc)
	h.gw.after = noTimer
	first = h.say(t, "line one")
	for i := 0; i < 14; i++ {
		h.sweepAfter(time.Minute)
	}
	if posts, _ := gc.counts(); posts < 14 {
		t.Fatalf("%d posts, want one with every sweep", posts)
	}
	if len(letGo) != 0 {
		t.Errorf("while the line was posted again it held nothing, at the ages %v", letGo)
	}
}

// A line can reach its end while it waits, without another post. The receipt
// takes that end, or the line would be worked on for ever.
func TestWaitingLineTakesItsEnd(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "are you there?")
	r, _ := h.receipts.Get(origin)
	for key, td := range r.Targets { // it used up its tries, the last with no known end
		td.Attempts, td.Refusals = companyMaxDeliveryAttempts, 0
		r.Targets[key] = td
	}
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, origin); got != ingressStatusFailed {
		t.Fatalf("receipt = %q, want failed", got)
	}
}

// A line whose receipt is parked is on its way nowhere, so it holds no newer
// line, and somebody hears about it.
func TestParkedLineHoldsNothingAndIsToldAbout(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	origin := h.say(t, "line one")
	r, _ := h.receipts.Get(origin)
	if !holdsNewerLines(r, "\x00ollie-main", h.now()) {
		t.Fatal("a refused line does not hold the newer ones")
	}
	empty := baseDirectoryFile()
	empty.Rooms[0].ChannelID = "C0ELSEWHERE"
	if err := os.WriteFile(h.dirPath, marshalDirectory(t, empty), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.dirStore.StageReload(h.dirPath); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	r, _ = h.receipts.Get(origin)
	if r.Status != ingressStatusReceived || holdsNewerLines(r, "\x00ollie-main", h.now()) {
		t.Fatalf("status = %q, holds newer lines = %v, want parked and false", r.Status, holdsNewerLines(r, "\x00ollie-main", h.now()))
	}
	if n := len(spy.all()); n != 2 {
		t.Fatalf("%d mails about the parked line, want 2", n)
	}
}
