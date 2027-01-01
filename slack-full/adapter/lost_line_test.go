package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gc's "delivered" says that a line's text went to a session's pane. These tests
// are about a line of which the session then shows nothing (gp-ylvkc).

const (
	lostSession = "sess-lost-1"
	lostConv    = "conv-lost-1"
	lostRoom    = "CTEST01"
	lostTS      = "1768645200.000100" // 2026-01-17T10:20:00Z
	lostWords   = "nine green lanterns go to the east gate"
	lostSender  = "Person One"
)

type lostLineRig struct {
	t     *testing.T
	base  time.Time
	now   time.Time
	city  *fakeHandoffCity
	cfg   config
	obs   *ingestionObserver
	queue []json.RawMessage // of the session's own file
	mails func() string
	form  string
	ts    string
	words string
	posts int // to the room, which gets no line again
}

// newLostLineRig posts one line that gc calls delivered, to a session that is at
// work in a turn. form is the way it goes: "room", "handle" or "ledger".
func newLostLineRig(t *testing.T, form string) *lostLineRig {
	t.Helper()
	r := newLostLineRigAt(t, form, time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
	r.post(lostWords, nil)
	return r
}

// newLostLineRigAt has posted nothing yet.
func newLostLineRigAt(t *testing.T, form string, base time.Time, ts string) *lostLineRig {
	t.Helper()
	r := &lostLineRig{t: t, base: base, now: base, form: form, ts: ts, words: lostWords, posts: 1}
	r.city = newFakeHandoffCity(lostSession, lostConv, func() time.Time { return r.now })
	r.city.autoAppendNewConv = false
	r.city.pane = emptyInputLine
	r.entry(fakeUserEntry(lostConv, "first", base.Add(-10*time.Minute), "an earlier prompt"))
	r.entry(fakeUserEntry(lostConv, "turn", base.Add(-500*time.Millisecond), "the prompt that began this turn"))
	r.entry(fakeAssistantEntry(lostConv, "at-work", base.Add(3*time.Second), "tool_use"))
	r.mails = r.catchMail()
	if form == "ledger" {
		r.cfg, r.obs, _ = newAckedHandoffHarness(t, r.city, &r.now, "inc-1")
		r.cfg.ackedDelivery.cfg.claudeProjectsDir = filepath.Join(r.cfg.cityPath, "projects")
	} else {
		r.cfg, r.obs, _ = newHandoffTestHarness(t, r.city, &r.now)
	}
	r.cfg.claudeProjectsDir = filepath.Join(r.cfg.cityPath, "projects")
	r.obs.cfg = r.cfg
	r.obs.notify = r.obs.mailUnseen
	r.queued("enqueue", "an earlier prompt", base.Add(-10*time.Minute))
	return r
}

func (r *lostLineRig) message(words string) externalInboundMessage {
	return externalInboundMessage{ProviderMessageID: r.ts, Conversation: conversationRef{Provider: "slack", ConversationID: lostRoom, Kind: "room"},
		Actor: externalActor{ID: "UTEST1", DisplayName: lostSender}, Text: words, DedupKey: "slack-" + r.ts, ReceivedAt: r.now, injectionStartedAt: r.now}
}

func (r *lostLineRig) post(words string, windows []injectionWindow) {
	r.t.Helper()
	msg := r.message(words)
	msg.injectionWindows = windows
	switch r.form {
	case "handle":
		if _, ok := dispatchToAliasedSession(r.cfg, lostSession, msg, "one"); !ok {
			r.t.Fatal("gc did not take the line")
		}
		r.city.mu.Lock()
		r.city.sessionDirectPosts = nil // only second copies are counted
		r.city.mu.Unlock()
	case "ledger":
		ackedLiveDispatch(r.t, r.cfg, msg)
	default:
		if _, err := postInboundWithReceipt(r.cfg, msg); err != nil {
			r.t.Fatal(err)
		}
	}
}

// catchMail puts a stand-in for gc on the path, and returns what reads the mails.
func (r *lostLineRig) catchMail() func() string {
	dir := r.t.TempDir()
	file := filepath.Join(dir, "mails")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"" + file + "\"\nprintf '%s\\n' '{\"id\":\"example-mail\",\"notified\":true}'\n"
	if err := os.WriteFile(filepath.Join(dir, "gc"), []byte(script), 0o700); err != nil {
		r.t.Fatal(err)
	}
	r.t.Setenv("PATH", dir+":/usr/bin:/bin")
	return func() string {
		b, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			r.t.Fatal(err)
		}
		return string(b)
	}
}

func (r *lostLineRig) entry(raw json.RawMessage) { r.city.appendEntry(r.city.activeConv, raw) }

// queued writes a record of Claude Code's own input queue into the conversation's
// file. gc's transcript does not have these. A record without a text is one of a
// line that waits until the turn ends.
func (r *lostLineRig) queued(operation, text string, at time.Time) {
	r.t.Helper()
	record := map[string]any{"type": "queue-operation", "operation": operation, "sessionId": lostConv, "timestamp": at.Format(time.RFC3339Nano)}
	if text != "" {
		record["content"] = text
	}
	r.queue = append(r.queue, mustMarshalRaw(record))
	keepRaw(r.t, r.cfg.claudeProjectsDir, r.queue)
}

// text is the line's reminder as gc gives it to the session.
func (r *lostLineRig) text() string {
	if r.form == "handle" {
		return renderAliasDispatch(r.cfg, r.message(r.words), "one")
	}
	r.city.mu.Lock()
	defer r.city.mu.Unlock()
	return fakeExtmsgReminder(lostRoom, lostSender, r.city.extmsgPosts[0].Text, r.ts, "")
}

// until lets the adapter look every five seconds up to an age of the line, and less
// often in the middle of a long wait.
func (r *lostLineRig) until(age time.Duration) {
	r.t.Helper()
	for end := r.base.Add(age); r.now.Before(end); {
		step := ingestionPollInterval
		if r.now.Sub(r.base) > 2*ingestionWindow+time.Minute && end.Sub(r.now) > time.Minute {
			step = 20 * time.Second
		}
		if r.now = r.now.Add(step); r.now.After(end) {
			r.now = end
		}
		if err := r.obs.step(context.Background()); err != nil {
			r.t.Fatalf("a look at %s: %v", r.now.Sub(r.base), err)
		}
	}
}

// restart is an adapter that starts anew and has only its records.
func (r *lostLineRig) restart() {
	r.t.Helper()
	cfg := r.cfg
	cfg.coalescer = newInboundCoalescer(time.Second, nil)
	cfg.inboundJournal = &inboundJournal{dir: r.cfg.inboundJournal.dir, now: r.cfg.inboundJournal.now}
	if err := installInboundRecovery(&cfg); err != nil {
		r.t.Fatal(err)
	}
	cfg.inboundRecovery.now = func() time.Time { return r.now }
	r.cfg = cfg
	r.obs = &ingestionObserver{cfg: cfg, now: func() time.Time { return r.now }}
	r.obs.fetch, r.obs.notify = r.obs.fetchTranscript, r.obs.mailUnseen
}

// copies are the second copies that went out, all of them to this session alone.
func (r *lostLineRig) copies() []string {
	r.t.Helper()
	r.city.mu.Lock()
	defer r.city.mu.Unlock()
	if len(r.city.extmsgPosts) > r.posts {
		r.t.Fatalf("the room got %d posts, want %d", len(r.city.extmsgPosts), r.posts)
	}
	return append([]string(nil), r.city.sessionDirectPosts...)
}

func (r *lostLineRig) mustHaveSent(n int) {
	r.t.Helper()
	got := r.copies()
	if len(got) != n {
		r.t.Fatalf("%s after the hand-off %d second copies went out, want %d", r.now.Sub(r.base), len(got), n)
	}
	for _, text := range got {
		if strings.Count(text, r.words) != 1 {
			r.t.Fatalf("a second copy does not have the words once: %q", text)
		}
	}
}

// rows are the line's journal rows, read as anybody reads them.
func (r *lostLineRig) rows() (rows []map[string]any) {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.cfg.inboundJournal.dir, "*.jsonl"))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				r.t.Fatal(err)
			}
			if strings.Contains(line, lostWords) || strings.Contains(line, olderWords) {
				r.t.Fatal("the journal holds the words of a line")
			}
			if row["message_ts"] == r.ts && row["session_act"] == nil {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

func (r *lostLineRig) last(status string) map[string]any {
	r.t.Helper()
	rows := r.rows()
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i]["status"] == status {
			return rows[i]
		}
	}
	return nil
}

func (r *lostLineRig) mustSay(status, reason string) {
	r.t.Helper()
	row := r.last(status)
	if got, _ := row["reason"].(string); row == nil || !strings.Contains(got, reason) {
		r.t.Fatalf("%s after the hand-off the journal's last %q row says %q, want %q", r.now.Sub(r.base), status, got, reason)
	}
}

func (r *lostLineRig) inGCQueue(session string) {
	r.t.Helper()
	b, err := json.Marshal(map[string]any{"pending": []map[string]string{{"session_id": session, "message": r.text()}}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.gcQueueFile(b)
}

func (r *lostLineRig) gcQueueFile(b []byte) {
	r.t.Helper()
	dir := filepath.Join(r.cfg.cityPath, ".gc", "nudges")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// Number 1. gc says "delivered", and nothing of the line ever stands in the session.
// Its words come by themselves, three minutes and one look after the hand-off.
func TestLostLineIsSentAgain(t *testing.T) {
	for _, form := range []string{"room", "handle", "ledger"} {
		for _, state := range []string{"in a long turn", "idle", "read a later line", "adapter restarted"} {
			if form == "ledger" && state == "adapter restarted" {
				continue // the ledger's own tests start it anew
			}
			t.Run(form+"/"+state, func(t *testing.T) {
				r := newLostLineRig(t, form)
				switch state {
				case "idle":
					r.entry(fakeAssistantEntry(lostConv, "done", r.base.Add(20*time.Second), "end_turn"))
				case "read a later line":
					r.queued("enqueue", "a later line", r.base.Add(30*time.Second))
					r.queued("remove", "a later line", r.base.Add(40*time.Second))
					r.entry(fakeQueuedCommandEntry(lostConv, "later", r.base.Add(30*time.Second), "a later line"))
				}
				r.until(time.Minute)
				if state == "adapter restarted" {
					r.restart()
				}
				r.until(ingestionWindow - time.Second)
				r.mustHaveSent(0)
				r.until(ingestionWindow + ingestionPollInterval)
				r.mustHaveSent(1)
				if got := r.copies()[0]; !strings.Contains(got, lateLineTwice) {
					t.Errorf("the second copy does not say that it may be a repeat: %q", got)
				}
				if r.last("sent_again") == nil {
					t.Error("the journal has no row of the second copy")
				}

				// The session reads it, and that ends the line.
				r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, r.copies()[0]))
				r.until(2 * ingestionWindow)
				if row := r.last("ingested"); row == nil || row["text_unseen"] != nil {
					t.Errorf("the line that the session read is not on record as read: %v", row)
				}
				if form == "ledger" {
					for _, e := range r.cfg.ackedDelivery.state.Entries {
						if e.State != "acked" {
							t.Errorf("the ledger holds the line that the session read as %q", e.State)
						}
					}
				}
				r.until(30 * time.Minute)
				r.mustHaveSent(1)
				if got := r.mails(); got != "" {
					t.Errorf("a mail went out about a line that arrived: %s", got)
				}
			})
		}
	}
}

// Number 2, and the busy session of number 5. While the first copy stands somewhere
// with its own words there is no second one, however long that takes. The journal and
// the mail say where it is.
func TestLostLineThatWaitsWithItsWordsIsNotSentAgain(t *testing.T) {
	for _, form := range []string{"room", "handle"} {
		for place, tc := range map[string]struct {
			put    func(r *lostLineRig)
			reason string
		}{
			"the session's own queue": {func(r *lostLineRig) { r.queued("enqueue", r.text(), r.base.Add(2*time.Second)) }, "the session's own input queue"},
			"the same, and the paste lost a character": {func(r *lostLineRig) {
				r.queued("enqueue", strings.Replace(r.text(), "green lanterns", "greenlanterns", 1), r.base.Add(2*time.Second))
			}, "the session's own input queue"},
			"gc's queue":         {func(r *lostLineRig) { r.inGCQueue(lostSession) }, "gc's queue"},
			"the next tool call": {func(r *lostLineRig) { putBeforeToolCall(r.t, r.cfg.cityPath, lostSession, r.text()) }, "next tool call"},
		} {
			t.Run(form+"/"+place, func(t *testing.T) {
				r := newLostLineRig(t, form)
				tc.put(r)
				r.until(ingestionWindow + ingestionPollInterval)
				r.mustSay("delivered_unseen", tc.reason)
				mail := r.mails()
				if !strings.Contains(mail, tc.reason) || strings.Contains(mail, lostWords) {
					t.Errorf("the mail does not say why the line waits, or holds its words: %q", mail)
				}
				r.until(80 * time.Minute)
				r.mustHaveSent(0)
				r.entry(fakeQueuedCommandEntry(lostConv, "at-last", r.now, r.text()))
				r.until(81 * time.Minute)
				if row := r.last("ingested"); row == nil || row["text_unseen"] != nil || row["late"] != true {
					t.Errorf("the line that came late is not on record so: %v", row)
				}
				if r.mails() != mail {
					t.Errorf("more than one mail about one line: %q", r.mails())
				}
			})
		}
	}
}

// The session has the line's words in a text that does not prove the line: gc's block of
// several items of which nobody can say where they end, or another watch's own report.
// The adapter does not call the line read, and does not send its words again.
func TestLostLineWhoseWordsTheSessionHasIsNotSentAgain(t *testing.T) {
	for _, form := range []string{"room", "handle"} {
		for name, text := range map[string]func(r *lostLineRig) string{
			"a block that cannot be counted": func(r *lostLineRig) string {
				item := strings.TrimSuffix(strings.TrimPrefix(r.text(), "<system-reminder>\n"), "\n</system-reminder>")
				return "<system-reminder>\nYou have 2 deferred reminders that were queued until a safe boundary:\n\n- [session] " + item +
					"\n\n- [mail] a list:\n\n- [milk] two bottles\n\nHandle them after this turn.\n</system-reminder>"
			},
			"a paste that lost a character": func(r *lostLineRig) string {
				return strings.Replace(r.text(), "green lanterns", "greenlanterns", 1)
			},
			"another watch": func(*lostLineRig) string { return "unanswered: " + lostTS + " " + lostSender + ": " + lostWords },
		} {
			t.Run(form+"/"+name, func(t *testing.T) {
				r := newLostLineRig(t, form)
				r.until(time.Minute)
				r.entry(fakeQueuedCommandEntry(lostConv, "other-text", r.now, text(r)))
				r.until(ingestionWindow + ingestionPollInterval)
				if r.last("ingested") == nil { // handles are read there by a rule of their own
					r.mustSay("delivered_unseen", "has its words")
				}
				r.until(40 * time.Minute)
				r.mustHaveSent(0)
			})
		}
	}
	for name, text := range map[string]string{"only its id": "about " + lostTS, "only its words": "you wrote: " + lostWords} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.entry(fakeQueuedCommandEntry(lostConv, "other-text", r.now, text))
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustHaveSent(1)
		})
	}
}

// What waits for another session of the room says nothing about this one's copy.
func TestLostLineIsNotHeldByAnotherSessionsCopy(t *testing.T) {
	for _, place := range []string{"gc's queue", "the next tool call"} {
		t.Run(place, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			if place == "gc's queue" {
				r.inGCQueue("sess-other")
			} else {
				putBeforeToolCall(t, r.cfg.cityPath, "sess-other", r.text())
			}
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustHaveSent(1)
		})
	}
}

// Number 2, where the first copy can still arrive: Claude Code keeps a line that was
// typed in the first moment of a turn until the turn ends, and its queue's record has
// no text of it. The second copy says so, and neither copy brings a third.
func TestLostLinesSecondCopySaysThatTheFirstCanStillCome(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.queued("enqueue", "", r.base.Add(-400*time.Millisecond))
	r.until(ingestionWindow + ingestionPollInterval)
	r.mustHaveSent(1)
	copied := r.copies()[0]
	if !strings.Contains(copied, "The first copy can still come: it is this same message.") {
		t.Fatalf("the second copy does not say that the first can still come: %q", copied)
	}
	r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, copied))
	r.until(11 * time.Minute)
	r.queued("dequeue", "", r.now)
	r.entry(fakeUserEntry(lostConv, "first-copy", r.now, r.text()))
	r.until(40 * time.Minute)
	r.mustHaveSent(1)
	if got := r.mails(); got != "" {
		t.Errorf("a mail went out about a line that arrived: %s", got)
	}
}

// Where nobody can tell whether the first copy waits, the adapter holds the line, says
// so, and sends the second copy half an hour after the hand-off.
func TestLostLineThatNobodyCanLookForIsHeldForHalfAnHour(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *lostLineRig)
		reason string
	}{
		"the session's queue has no record": {func(r *lostLineRig) {
			if err := os.RemoveAll(r.cfg.claudeProjectsDir); err != nil {
				r.t.Fatal(err)
			}
		}, "own input queue cannot be read"},
		"a pasted text stands in the input line": {func(r *lostLineRig) {
			r.city.pane = strings.Replace(emptyInputLine, "❯ ", "❯ [Pasted text #1 +20 lines]", 1)
		}, "input line"},
		"gc's queue cannot be read": {func(r *lostLineRig) { r.gcQueueFile([]byte("{")) }, "gc's queue cannot be read"},
		"the conversation is on its way out": {func(r *lostLineRig) {
			for _, e := range fakeHandoffRequestEntries(lostConv, r.base.Add(10*time.Second)) {
				r.entry(e)
			}
		}, "on its way out"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			tc.change(r)
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustSay("delivered_unseen", tc.reason)
			if got := r.mails(); !strings.Contains(got, tc.reason) {
				t.Errorf("the mail does not say why the line is held: %q", got)
			}
			r.until(ingestionQueuedWindow - time.Second)
			r.mustHaveSent(0)
			r.until(ingestionQueuedWindow + time.Minute)
			r.mustHaveSent(1)
		})
	}
}

// What held a line is gone from the pane, and the line did not come: it is sent at the
// next look, not after half an hour.
func TestLostLineIsSentWhenWhatHeldItIsGone(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.city.pane = strings.Replace(emptyInputLine, "❯ ", "❯ [Pasted text #1 +20 lines]", 1)
	r.until(10 * time.Minute)
	r.mustHaveSent(0)
	r.city.pane = emptyInputLine
	r.until(11 * time.Minute)
	r.mustHaveSent(1)
}

// The first copy comes while the adapter looks where it is.
func TestLostLineThatComesDuringTheLookIsNotSentAgain(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(ingestionWindow - time.Second)
	fetch, reads := r.obs.fetch, 0
	r.obs.fetch = func(ctx context.Context, session string) ([]json.RawMessage, error) {
		if reads++; reads == 2 {
			r.entry(fakeQueuedCommandEntry(lostConv, "just-now", r.now, r.text()))
		}
		return fetch(ctx, session)
	}
	r.until(2 * ingestionWindow)
	r.mustHaveSent(0)
	if r.last("ingested") == nil {
		t.Error("the line that came is not on record as read")
	}
}

// Number 4. A second copy that the session does not show either is the last one, and
// the mail and the journal say so. One whose post had no answer counts as sent: gc goes
// on with a post that its caller gave up on.
func TestLostLineIsGivenUpWithItsReason(t *testing.T) {
	for _, answer := range []string{"", "no answer"} {
		t.Run(fmt.Sprintf("answer=%q", answer), func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.city.directAnswer = func(int) string { return answer }
			r.until(2*ingestionWindow - time.Second)
			r.mustHaveSent(1)
			if got := r.mails(); got != "" {
				t.Fatalf("a mail went out before the second copy's time was over: %s", got)
			}
			r.until(2*ingestionWindow + 2*ingestionPollInterval)
			r.mustSay("delivered_unseen", "a second copy")
			if got := r.mails(); !strings.Contains(got, "a second copy") {
				t.Errorf("the mail does not say why the line was given up: %q", got)
			}
			r.until(ingestionLateWindow - time.Minute)
			r.mustHaveSent(1)
		})
	}
}

// A second copy that gc did not take is no copy. It goes out again at the pace of the
// hold queue, and the journal says so.
func TestLostLinesSecondCopyThatGCRefusesGoesOutLater(t *testing.T) {
	for name, answer := range map[string]string{
		"an error": "refused",
		"a failed receipt": fmt.Sprintf(`{"delivery":{"receipt_id":"rcpt-failed","status":"failed","members":[{"session_id":%q,"status":"failed"}]}}`,
			lostSession),
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.city.directAnswer = func(n int) string {
				if n <= 5 {
					return answer
				}
				return ""
			}
			r.until(ingestionWindow + ingestionPollInterval)
			if got := len(r.copies()); got != 1 {
				t.Fatalf("%d tries at once, want 1", got)
			}
			r.mustSay("delivered_unseen", "gc did not take")
			// After 20 seconds, one minute, two and five, and not at every look.
			r.until(15 * time.Minute)
			if got := len(r.copies()); got != 5 {
				t.Fatalf("%d tries in the first quarter of an hour, want 5", got)
			}
			r.until(25 * time.Minute)
			if got := len(r.copies()); got != 6 {
				t.Fatalf("%d tries, want 6: five that gc refused and one that it took", got)
			}
			r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, r.copies()[5]))
			r.until(50 * time.Minute)
			if got := len(r.copies()); got != 6 {
				t.Fatalf("%d tries, want none after gc took it", got)
			}
			if r.last("ingested") == nil {
				t.Error("the copy that the session read is not on record")
			}
		})
	}
}

// Number 3. The session's own reaction or reply settles a line, and the journal keeps
// that its text was not seen, until it is.
func TestLostLineThatWasAnsweredKeepsThatItsTextWasNotSeen(t *testing.T) {
	for _, kind := range []string{"reaction", "reply"} {
		for _, comes := range []bool{false, true} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/text comes=%t/restart=%t", kind, comes, restart), func(t *testing.T) {
					r := newLostLineRig(t, "room")
					r.until(140 * time.Second)
					act := ingestionSessionAct{Kind: kind, Source: "session_react", Channel: lostRoom, MessageTS: lostTS, SessionID: lostSession, Emoji: "mag", Timestamp: r.now}
					if kind == "reply" {
						act.Source, act.Emoji, act.ThreadTS, act.MessageTS = "session_publish", "", lostTS, "1768645354.000100"
					}
					r.cfg.inboundJournal.recordSessionAct(act)
					r.until(150 * time.Second)
					if row := r.last("ingested"); row == nil || row["text_unseen"] != "extmsg" || row["proof_kind"] != kind {
						t.Fatalf("the answered line's row = %v, want one that says its text was not seen", row)
					}
					if restart {
						r.restart()
					}
					r.until(11 * time.Minute)
					if comes {
						r.entry(fakeUserEntry(lostConv, "first-copy", r.now, r.text()))
					}
					r.until(ingestionLateWindow + time.Minute)
					r.mustHaveSent(0)
					if got := r.mails(); got != "" {
						t.Errorf("a mail went out about an answered line: %s", got)
					}
					if unseen := r.last("ingested")["text_unseen"]; comes != (unseen == nil) {
						t.Errorf("text comes=%t, and the last row says text_unseen=%v", comes, unseen)
					}
					reads := r.reads()
					r.until(ingestionLateWindow + 10*time.Minute)
					if r.reads() != reads {
						t.Error("the adapter still looks for a line whose time is over")
					}
				})
			}
		}
	}
}

func (r *lostLineRig) reads() int {
	r.city.mu.Lock()
	defer r.city.mu.Unlock()
	return r.city.transcriptReads
}

// The text of an answered line came, and the session handed off before the next look.
func TestLostLineThatWasAnsweredIsFoundInTheConversationThatEnded(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(30 * time.Second)
	r.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: lostRoom, MessageTS: lostTS, SessionID: lostSession, Emoji: "mag", Timestamp: r.now})
	r.until(5 * time.Minute)
	r.queue = append(r.queue, fakeUserEntry(lostConv, "first-copy", r.now, r.text()))
	keepRaw(t, r.cfg.claudeProjectsDir, r.queue)
	r.city.setActiveConv("conv-lost-2")
	r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now, "a new start"))
	r.until(8 * time.Minute)
	if row := r.last("ingested"); row == nil || row["text_unseen"] != nil {
		t.Errorf("the line that the ended conversation read counts as lost: %v", row)
	}
}

// The look for an answered line's text is a slow one: many lines are answered first.
func TestLostLineLookForAnAnsweredOneIsSlow(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: lostRoom, MessageTS: lostTS, SessionID: lostSession, Emoji: "mag", Timestamp: r.now})
	r.until(time.Minute)
	before := r.reads()
	r.until(31 * time.Minute)
	if got := r.reads() - before; got < 20 || got > 40 {
		t.Errorf("%d looks in half an hour, want about one a minute", got)
	}
}

// Number 5. A session that was replaced after the second copy went out, and showed
// neither, gives the line to the next conversation once.
func TestLostLineGoesToTheNextConversationOnce(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(4 * time.Minute)
	r.mustHaveSent(1)
	r.city.setActiveConv("conv-lost-2")
	r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now, "a new start"))
	r.until(5 * time.Minute)
	r.mustHaveSent(2)
	r.until(30 * time.Minute)
	r.mustHaveSent(2)
}

// Number 5. Two lines that went out as one text come again as one, each with its mark,
// and not at all when that text arrived.
func TestLostLinesOfOnePostAreSentAgainAsOne(t *testing.T) {
	const first = "1768645190.000100"
	words := "[" + first + "] Person Two: one more thing\n[" + lostTS + "] " + lostSender + ": " + lostWords
	windows := []injectionWindow{{MessageTS: first, Known: true}, {MessageTS: lostTS, Known: true}}
	for _, arrived := range []bool{false, true} {
		t.Run(fmt.Sprintf("arrived=%t", arrived), func(t *testing.T) {
			r := newLostLineRig(t, "room")
			// Without the rig's own line.
			r.city.mu.Lock()
			r.city.extmsgPosts = nil
			r.city.mu.Unlock()
			r.cfg.inboundJournal.dir = filepath.Join(t.TempDir(), "journal")
			r.cfg.inboundRecovery.state.HandoffCarry = map[string]inboundHandoffCarry{}
			r.post(words, windows)
			if arrived {
				r.entry(fakeQueuedCommandEntry(lostConv, "both", r.now, r.text()))
			}
			r.until(20 * time.Minute)
			if arrived {
				r.mustHaveSent(0)
				return
			}
			r.mustHaveSent(1)
			if got := r.copies()[0]; !strings.Contains(got, "one more thing") {
				t.Errorf("the second copy lacks one of its two lines: %q", got)
			}
		})
	}
}

// One message can go to a session as the room's line and by its handle. When the session
// was shown one of them, it has the words. When it shows neither, it gets them once.
func TestLostLineThatWentInTwoFormsIsSentAgainOnce(t *testing.T) {
	for _, shown := range []bool{false, true} {
		t.Run(fmt.Sprintf("one is shown=%t", shown), func(t *testing.T) {
			r := newLostLineRig(t, "room")
			if shown {
				r.entry(fakeQueuedCommandEntry(lostConv, "the-room's", r.now, r.text()))
			}
			r.form = "handle"
			r.post(lostWords, nil)
			r.until(20 * time.Minute)
			if shown {
				r.mustHaveSent(0)
				return
			}
			r.mustHaveSent(1)
		})
	}
}

// A line whose sender deleted it goes out as the notice of that.
func TestLostLineThatWasDeletedIsNotSentAgainWithItsWords(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(time.Minute)
	r.cfg.inboundRecovery.redact(lostRoom, lostTS)
	r.until(4 * time.Minute)
	got := r.copies()
	if len(got) != 1 || strings.Contains(got[0], lostWords) || !strings.Contains(got[0], deletedBySenderNotice) {
		t.Fatalf("a deleted line's second copy = %q, want its notice", got)
	}
}

// A line that the hold queue still sends is the hold queue's.
func TestLostLineThatTheHoldQueueSendsIsNotSentBeside(t *testing.T) {
	r := newLostLineRig(t, "room")
	if err := r.cfg.inboundRecovery.hold(pendingChannelInbound{inbound: r.message(lostWords)}, deliveryReceipt{}, true); err != nil {
		t.Fatal(err)
	}
	r.until(20 * time.Minute)
	r.mustHaveSent(0)
	r.mustSay("delivered_unseen", "the hold queue")
}

// With the ledger of acknowledged delivery on, a line that it still owes the session
// is the ledger's to send.
func TestLostLineThatTheLedgerOwesIsNotSentBeside(t *testing.T) {
	r := newLostLineRig(t, "ledger")
	m := r.cfg.ackedDelivery
	m.mu.Lock()
	for _, e := range m.state.Entries {
		e.Attempts, e.State = nil, "pending" // the ledger could not record its first post
	}
	m.mu.Unlock()
	r.until(20 * time.Minute)
	r.mustHaveSent(0)
}
