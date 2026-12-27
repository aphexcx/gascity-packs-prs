package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// With acknowledged delivery on, a line that a tool hook gave to a conversation on
// its way out belongs to the session's next conversation, once. When the one that
// left answered it in Slack, it belongs to nobody any more.

const (
	seatBead   = "session-of-the-seat"
	seatBefore = "conversation-before"
	seatAfter  = "conversation-after"
	seatDM     = "DTEST01"
	seatLineTS = "1767348000.000100"

	// gc took the post: it can be carried to the next conversation. Or gc keeps the
	// line for the session's next tool call, and nothing can be carried.
	tookThePost = ""
	keptByGC    = `{"delivery":{"receipt_id":"ir-tool-call","status":"pending","members":[{"session_id":"` + seatBead + `","status":"pending","delivered_bytes":0,"expected_bytes":120,"error":"waits for the session's next tool call; do not resend"}]}}`
)

// seatRig is one seat with acknowledged delivery on, and one line for it.
type seatRig struct {
	t    *testing.T
	now  time.Time
	city *fakeHandoffCity
	gc   *ackedHandoffGC
	cfg  config
	obs  *ingestionObserver
	id   string
	sent int // the replies that Slack took

	unread   bool // gc cannot serve the transcript
	noAnswer bool // gc takes a post, and its answer is lost
}

func newSeatRig(t *testing.T, receipt string) *seatRig {
	t.Helper()
	r := &seatRig{t: t, now: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}
	r.city = newFakeHandoffCity(seatBead, seatBefore, func() time.Time { return r.now })
	r.city.autoAppendNewConv = false
	if receipt != "" {
		r.city.inboundReceipts[seatLineTS] = receipt
	}
	r.city.appendEntry(seatBefore, fakeUserEntry(seatBefore, "first", r.now.Add(-time.Hour), "a long job"))
	r.cfg, r.obs, r.gc = newAckedHandoffHarness(t, r.city, &r.now, "inc-before")
	inner := r.gc.inner
	r.gc.inner = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case r.unread && strings.HasSuffix(req.URL.Path, "/transcript"):
			http.Error(w, "not now", http.StatusServiceUnavailable)
		case r.noAnswer && req.Method == http.MethodPost:
			inner.ServeHTTP(httptest.NewRecorder(), req)
			http.Error(w, "no answer in time", http.StatusGatewayTimeout)
		default:
			inner.ServeHTTP(w, req)
		}
	})
	r.cfg.claudeProjectsDir = t.TempDir()
	r.cfg.ackedDelivery.cfg.claudeProjectsDir = r.cfg.claudeProjectsDir
	r.obs.cfg = r.cfg
	r.id = ackedLiveDispatch(t, r.cfg, externalInboundMessage{
		ProviderMessageID: seatLineTS, Conversation: conversationRef{Provider: "slack", ConversationID: seatDM, Kind: "dm"},
		Actor: externalActor{ID: "UEXAMPLE1", DisplayName: "Example Person"}, Text: answeredLine,
		DedupKey: "slack-" + seatLineTS, ReceivedAt: r.now, injectionStartedAt: r.now,
	})
	return r
}

func (r *seatRig) add(conv string, entries ...json.RawMessage) {
	for _, e := range entries {
		r.city.appendEntry(conv, inConversation(r.t, conv, e))
	}
}

// asksToLeave is the command with which the present conversation ends itself.
func (r *seatRig) asksToLeave(conv string) {
	r.add(conv, fakeHandoffRequestEntries(conv, r.now)...)
}

// copies are the texts of the line that gc was given after the first one: the
// ledger's posts to the room, and those to the session alone, by either road.
func (r *seatRig) copies() (texts []string) {
	r.city.mu.Lock()
	defer r.city.mu.Unlock()
	for _, p := range r.city.extmsgPosts[1:] {
		texts = append(texts, fakeExtmsgReminder(seatDM, "Example Person", p.Text, seatLineTS, ""))
	}
	return append(texts, r.city.sessionDirectPosts...)
}

// carried counts the copies that the handoff carry gave.
func (r *seatRig) carried() (n int) {
	for _, row := range ingestionJournalRows(r.t, r.cfg.inboundJournal) {
		if row.MessageTS == seatLineTS && row.Status == "handoff_redelivered" {
			n++
		}
	}
	return n
}

// given is the entry of a tool hook that gives a conversation the last copy.
func (r *seatRig) given(conv string) {
	text := fakeExtmsgReminder(seatDM, "Example Person", r.city.extmsgPosts[0].Text, seatLineTS, "")
	if later := r.copies(); len(later) > 0 {
		text = later[len(later)-1]
	}
	r.add(conv, toolHookEntry(r.t, fmt.Sprintf("given-%s-%d", conv, len(r.copies())), r.now, "PostToolUse", gcToolContext(text)))
}

// passes are n looks of the poll and of the observer, with a pause before each.
func (r *seatRig) passes(n int, pause time.Duration) {
	r.t.Helper()
	for i := 0; i < n; i++ {
		r.now = r.now.Add(pause)
		r.cfg.ackedDelivery.tick(context.Background())
		if err := r.obs.step(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
}

// goes is the end of a conversation: its file stays, and gc serves the next one.
func (r *seatRig) goes(conv, next, incarnation string) {
	r.city.mu.Lock()
	kept := append([]json.RawMessage(nil), r.city.transcripts[conv]...)
	r.city.mu.Unlock()
	keepRaw(r.t, r.cfg.claudeProjectsDir, kept)
	r.gc.setIncarnation(incarnation)
	r.city.setActiveConv(next)
	r.add(next, fakeUserEntry(next, "first-"+next, r.now, "what is open"))
}

// replies makes a reply in the line's thread as the pack's command does: through the
// adapter's publish route, and without an incarnation key.
func (r *seatRig) replies(session string) { r.t.Helper(); r.repliesIn(session, seatLineTS, "") }

func (r *seatRig) repliesIn(session, thread, incarnation string) {
	r.t.Helper()
	r.sent++
	ts := fmt.Sprintf("%d.%06d", r.now.Unix(), r.sent)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/chat.postMessage" {
			fmt.Fprintf(w, `{"ok":true,"ts":%q,"channel":%q}`, ts, seatDM)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"messages":[{"ts":%q,"thread_ts":%q,"text":"twelve are ordered"}]}`, ts, thread)
	}))
	defer slack.Close()
	old := slackAPIBase
	slackAPIBase = slack.URL
	defer func() { slackAPIBase = old }()
	cfg := r.cfg
	cfg.slackBotToken = "test-credential"
	body := fmt.Sprintf(`{"session_id":%q,"conversation":{"provider":"slack","conversation_id":%q,"kind":"dm"},"text":"twelve are ordered","reply_to_message_id":%q,"incarnation_key":%q}`, session, seatDM, thread, incarnation)
	w := httptest.NewRecorder()
	handlePublish(cfg, nil, nil, newPublishDedupCache(publishDedupTTL))(w, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(body)))
	var receipt publishReceipt
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil || !receipt.Delivered || receipt.MessageID != ts {
		r.t.Fatalf("publish: %s", w.Body)
	}
}

// ranReply is that command and its receipt in the conversation's own entries.
func (r *seatRig) ranReply(conv string) {
	for i, e := range ranEntries("gc slack reply-current --conversation-id "+seatDM+" --reply-to "+seatLineTS+" --body-file answer.md", slackReceipt) {
		e["uuid"], e["timestamp"] = fmt.Sprintf("reply-%s-%d", conv, i), r.now
		r.add(conv, mustMarshalRaw(e))
	}
}

func (r *seatRig) state() string { return ackedEntry(r.cfg.ackedDelivery, r.id).State }

// leavesWith plays the line's way to a conversation on its way out, which does not
// end its turn any more.
func (r *seatRig) leavesWith() {
	r.t.Helper()
	r.asksToLeave(seatBefore)
	r.now = r.now.Add(5 * time.Second)
	r.given(seatBefore)
	r.passes(2, 5*time.Second)
	if n := len(r.copies()); n != 0 {
		r.t.Fatalf("%d copies beside the one in the conversation on its way out, want none", n)
	}
}

// T1 and T1b. One copy goes to the next conversation, whether the incarnation changes
// with it or not, and whether gc took the first post or kept it.
func TestAckedLineReachesTheNextConversationOnce(t *testing.T) {
	for _, receipt := range []string{tookThePost, keptByGC} {
		for _, inc := range []string{"inc-before", "inc-after"} {
			t.Run(fmt.Sprintf("gc kept it=%t/%s", receipt == keptByGC, inc), func(t *testing.T) {
				r := newSeatRig(t, receipt)
				r.leavesWith()
				r.now = r.now.Add(5 * time.Second)
				r.goes(seatBefore, seatAfter, inc)
				r.passes(6, 5*time.Second)
				if n := len(r.copies()); receipt == tookThePost && n != 1 {
					t.Errorf("half a minute later the next conversation was given the line %d times (%d by the carry), want once", n, r.carried())
				}
				r.passes(12, 5*time.Minute)
				copies := r.copies()
				if len(copies) != 1 || !strings.Contains(copies[0], answeredLine) {
					t.Fatalf("an hour later the next conversation was given the line %d times (%d by the carry), want once; the row is %q", len(copies), r.carried(), r.state())
				}
				r.add(seatAfter, fakeUserEntry(seatAfter, "the-line", r.now, copies[0]))
				r.passes(3, 5*time.Second)
				if n := len(r.copies()); n != 1 || r.state() != "acked" {
					t.Errorf("once it stands there: %d copies and the row is %q, want one and acked", n, r.state())
				}
			})
		}
	}
}

// The ways on which the ledger can lose sight of who has a copy. Each ends with the
// line in the present conversation once.
func TestAckedLineIsGivenOnceInEveryOrder(t *testing.T) {
	const third = "conversation-3"
	soon := func(r *seatRig) { r.passes(4, 5*time.Second) }
	for name, tc := range map[string]struct {
		play func(r *seatRig)
		want int // copies in all
	}{
		"each conversation leaves with its copy": {func(r *seatRig) {
			r.leavesWith()
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
			r.asksToLeave(seatAfter)
			r.given(seatAfter)
			soon(r)
			r.goes(seatAfter, third, "inc-before")
			soon(r)
		}, 2},
		"the new incarnation is known after its conversation": {func(r *seatRig) {
			r.leavesWith()
			r.goes(seatBefore, seatAfter, "inc-before")
			r.passes(1, 5*time.Second)
			r.gc.setIncarnation("inc-after")
			soon(r)
		}, 1},
		"a drain of the old incarnation sees the next conversation": {func(r *seatRig) {
			r.leavesWith()
			r.goes(seatBefore, seatAfter, "inc-before")
			r.now = r.now.Add(5 * time.Second)
			r.cfg.ackedDelivery.drainForIncarnation(context.Background(), seatBead, "inc-before", "poll")
			r.gc.setIncarnation("inc-after")
			soon(r)
		}, 1},
		"the transcript cannot be read while the copy still stands there": {func(r *seatRig) {
			r.leavesWith()
			r.unread = true
			soon(r)
			r.cfg.ackedDelivery.drainForIncarnation(context.Background(), seatBead, "inc-before", "poll")
			if n := len(r.copies()); n != 0 {
				r.t.Errorf("%d copies beside the one that stands there, want none", n)
			}
			r.unread = false
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
		}, 1},
		"the copy came and went between two looks": {func(r *seatRig) {
			r.passes(1, 5*time.Second)
			r.asksToLeave(seatBefore)
			r.now = r.now.Add(time.Second)
			r.given(seatBefore)
			r.now = r.now.Add(time.Second)
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
		}, 1},
		"the same, and the conversation said a closing word": {func(r *seatRig) {
			r.passes(1, 5*time.Second)
			r.asksToLeave(seatBefore)
			r.now = r.now.Add(time.Second)
			r.given(seatBefore)
			r.now = r.now.Add(time.Second)
			r.add(seatBefore, fakeAssistantEntry(seatBefore, "closing-word", r.now, "end_turn"))
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
		}, 1},
		"the transcript cannot be read as the new incarnation starts": {func(r *seatRig) {
			r.asksToLeave(seatBefore)
			r.given(seatBefore)
			r.unread = true
			r.gc.setIncarnation("inc-after")
			soon(r)
			r.unread = false
			soon(r)
			r.goes(seatBefore, seatAfter, "inc-after")
			soon(r)
		}, 1},
		"gc's answer to the second copy is lost": {func(r *seatRig) {
			r.leavesWith()
			r.goes(seatBefore, seatAfter, "inc-before")
			r.passes(1, 5*time.Second)
			r.noAnswer = true
			r.passes(1, 5*time.Second)
			r.noAnswer = false
			r.add(seatAfter, fakeUserEntry(seatAfter, "the-line", r.now, r.copies()[0]))
			soon(r)
		}, 1},
		"the session acks it before its transcript shows it": {func(r *seatRig) {
			r.leavesWith()
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
			if _, err := r.cfg.ackedDelivery.AckExplicit(context.Background(), r.id, seatBead, "inc-before"); err != nil {
				r.t.Fatal(err)
			}
			soon(r)
		}, 1},
		"the adapter starts anew in between": {func(r *seatRig) {
			r.leavesWith()
			m := r.cfg.ackedDelivery
			m.mu.Lock()
			m.state = ackedDeliveryState{}
			err := m.loadLedger()
			m.mu.Unlock()
			if err != nil {
				r.t.Fatal(err)
			}
			r.goes(seatBefore, seatAfter, "inc-before")
			soon(r)
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSeatRig(t, tookThePost)
			tc.play(r)
			copies := r.copies()
			if len(copies) != tc.want {
				t.Fatalf("%d copies (%d by the carry), want %d", len(copies), r.carried(), tc.want)
			}
			r.passes(8, 5*time.Minute)
			r.add(r.city.activeConv, fakeUserEntry(r.city.activeConv, "in-the-end", r.now, copies[len(copies)-1]))
			r.passes(2, 5*time.Second)
			if n := len(r.copies()); n != tc.want || r.state() != "acked" {
				t.Errorf("in the end %d copies and the row is %q, want %d and acked", n, r.state(), tc.want)
			}
		})
	}
}

// A conversation on its way out can still finish a turn after the line. The poll acks it
// then, and the carry stays what it was for such a row.
func TestCarryOfALineThatTheLeavingConversationFinished(t *testing.T) {
	r := newSeatRig(t, tookThePost)
	r.leavesWith()
	r.add(seatBefore, fakeAssistantEntry(seatBefore, "closing-word", r.now, "end_turn"))
	r.now = r.now.Add(5 * time.Second)
	r.cfg.ackedDelivery.tick(context.Background())
	row := inboundJournalRecord{Channel: seatDM, MessageTS: seatLineTS, IncarnationKey: "inc-before"}
	if r.state() != "acked" || r.cfg.ackedDelivery.coversHandoff(row, seatBead) {
		t.Errorf("the row is %q and the ledger speaks for it=%t, want acked and not", r.state(), r.cfg.ackedDelivery.coversHandoff(row, seatBead))
	}
}

// The copy for the next conversation of the same incarnation goes to the target alone:
// a room's other sessions have theirs.
func TestAckedLineAgainGoesToTheTargetAlone(t *testing.T) {
	r := newSeatRig(t, tookThePost)
	r.leavesWith()
	r.goes(seatBefore, seatAfter, "inc-before")
	r.passes(4, 5*time.Second)
	if room, alone := len(r.city.extmsgPosts), len(r.city.sessionDirectPosts); room != 1 || alone != 1 {
		t.Errorf("%d posts to the room and %d to the target alone, want the first one and one", room, alone)
	}
	row := inboundJournalRecord{Channel: seatDM, MessageTS: seatLineTS, IncarnationKey: "inc-before"}
	if _, err := r.cfg.ackedDelivery.AckExplicit(context.Background(), r.id, seatBead, "inc-before"); err != nil {
		t.Fatal(err)
	}
	if m := r.cfg.ackedDelivery; !m.coversHandoff(row, seatBead) || m.coversHandoff(row, "session-of-another-seat") {
		t.Errorf("the ledger speaks for the target=%t and for the room's other session=%t, want the target only", m.coversHandoff(row, seatBead), m.coversHandoff(row, "session-of-another-seat"))
	}
}

// The hold loop can owe the target a copy too, when gc's answer had no count. The next
// conversation of the same incarnation gets that one, or the ledger's, and not both.
func TestAckedLineAgainAndTheHoldLoop(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after string // gc's last word on the first copy, and when it comes
	}{
		"gc was done with the first copy": {before: quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90))},
		"the hold loop sends its own":     {after: quickConclusion("pending", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90))},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, "s1", "s2")
			rig.landedFor = map[string]time.Time{"s2": rig.start.Add(40 * time.Second)}
			m, id := rig.ledgerLine()
			if tc.before != "" {
				rig.conclude("concluded", tc.before)
			}
			rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
			m.mu.Lock()
			m.state.Entries[id].Left = &ackedLeftCopy{Conversation: "conversation-before", GivenAt: rig.now, Next: rig.now}
			m.mu.Unlock()
			drain := func() { m.drainForIncarnation(t.Context(), "s1", "first", "poll") }
			drain()
			if tc.after != "" {
				rig.conclude("concluded", tc.after)
			}
			for _, at := range []time.Duration{30 * time.Second, time.Minute, 4 * time.Minute, 40 * time.Minute} {
				rig.walk(at, at+20*time.Second, 10*time.Second)
				drain()
			}
			if e := ackedEntry(m, id); len(rig.direct["s1"]) != 1 || rig.postCount() != 1 || e.Left != nil {
				t.Errorf("%d copies and %d posts to the room, and the row says %+v of the conversation before, want one, the first and nothing", len(rig.direct["s1"]), rig.postCount(), e.Left)
			}
		})
	}
}

// T2. The conversation on its way out answered the line with the pack's command. No
// conversation is given it again, neither at once nor when gc's queue is past.
func TestAckedLineThatTheLeavingConversationAnswered(t *testing.T) {
	for _, receipt := range []string{keptByGC, tookThePost} {
		for _, inc := range []string{"inc-after", "inc-before"} {
			t.Run(fmt.Sprintf("gc kept it=%t/%s", receipt == keptByGC, inc), func(t *testing.T) {
				r := newSeatRig(t, receipt)
				r.leavesWith()
				r.now = r.now.Add(5 * time.Second)
				r.replies(seatBead)
				r.ranReply(seatBefore)
				r.now = r.now.Add(5 * time.Second)
				r.goes(seatBefore, seatAfter, inc)
				if _, err := r.cfg.ackedDelivery.HandleSessionStart(context.Background(), seatBead, inc); err != nil {
					t.Fatal(err)
				}
				r.passes(6, 5*time.Second)
				if n := len(r.copies()); n != 0 || r.state() != "acked" {
					t.Errorf("at once: %d copies and the row is %q, want none and acked", n, r.state())
				}
				r.passes(12, 5*time.Minute)
				if n := len(r.copies()); n != 0 || r.state() != "acked" {
					t.Errorf("an hour later: %d copies and the row is %q, want none and acked", n, r.state())
				}
			})
		}
	}
}

// What ends such a line and what does not. Where it does not, the next conversation
// gets the line once.
func TestWhatAnswersALineThatAConversationTookAlong(t *testing.T) {
	const otherThread = "1767340000.000100"
	leave := func(r *seatRig, inc string) {
		r.now = r.now.Add(5 * time.Second)
		r.goes(seatBefore, seatAfter, inc)
	}
	// betweenLooks is the whole way of the line after the poll's last look.
	betweenLooks := func(r *seatRig, answers bool) {
		r.cfg.ackedDelivery.tick(context.Background()) // the observer never looks at this conversation
		r.asksToLeave(seatBefore)
		r.now = r.now.Add(time.Second)
		r.given(seatBefore)
		if r.now = r.now.Add(2 * time.Second); answers {
			r.ranReply(seatBefore)
		}
	}
	for name, tc := range map[string]struct {
		play func(r *seatRig, inc string)
		ends bool
	}{
		"the reply is on record only": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.replies(seatBead)
			leave(r, inc)
		}, true},
		"the reply is on record only, and no transcript at first": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.replies(seatBead)
			leave(r, inc)
			r.unread = true
			r.passes(2, 5*time.Second)
			r.unread = false
		}, true},
		"the reply is on record, and the poll sees it before the end": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.now = r.now.Add(5 * time.Second)
			r.replies(seatBead)
			r.passes(1, 5*time.Second)
			if r.state() != "acked" {
				r.t.Errorf("the row is %q after the reply, want acked", r.state())
			}
			leave(r, inc)
		}, true},
		"the answer is in the conversation's file only": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.ranReply(seatBefore)
			leave(r, inc)
		}, true},
		"given and answered between two looks": {func(r *seatRig, inc string) {
			betweenLooks(r, true)
			leave(r, inc)
		}, true},
		"given and answered between two looks, and no transcript at first": {func(r *seatRig, inc string) {
			betweenLooks(r, true)
			leave(r, inc)
			r.unread = true
			r.passes(2, 5*time.Second)
			r.unread = false
		}, true},
		"given between two looks and not answered": {func(r *seatRig, inc string) {
			betweenLooks(r, false)
			leave(r, inc)
		}, false},
		"a reply from before it was given the line": {func(r *seatRig, inc string) {
			r.asksToLeave(seatBefore)
			r.now = r.now.Add(5 * time.Second)
			r.replies(seatBead) // to a line before it in the thread
			r.now = r.now.Add(5 * time.Second)
			r.given(seatBefore)
			r.passes(2, 5*time.Second)
			leave(r, inc)
		}, false},
		"a reply in another thread": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.repliesIn(seatBead, otherThread, "")
			leave(r, inc)
		}, false},
		"a reply that names another incarnation": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.repliesIn(seatBead, seatLineTS, "inc-of-a-sweep")
			leave(r, inc)
		}, false},
		"a reaction": {func(r *seatRig, inc string) {
			r.leavesWith()
			r.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: seatDM,
				MessageTS: seatLineTS, SessionID: seatBead, Emoji: "eyes", Timestamp: r.now})
			leave(r, inc)
		}, false},
	} {
		for _, receipt := range []string{tookThePost, keptByGC} {
			for _, inc := range []string{"inc-before", "inc-after"} {
				t.Run(fmt.Sprintf("%s/gc kept it=%t/%s", name, receipt == keptByGC, inc), func(t *testing.T) {
					r := newSeatRig(t, receipt)
					tc.play(r, inc)
					r.passes(4, 5*time.Second)
					if tc.ends && r.state() != "acked" {
						t.Errorf("20 seconds into the next conversation the row is %q, want acked", r.state())
					}
					r.passes(8, 5*time.Minute)
					want := 1
					if tc.ends {
						want = 0
					}
					if n := len(r.copies()); n != want {
						t.Errorf("the next conversation was given the line %d times (%d by the carry), want %d; the row is %q", n, r.carried(), want, r.state())
					}
				})
			}
		}
	}
}

// The next conversation replies in the thread before it is given the line, which gc's
// queue holds back for half an hour. That reply answers something else.
func TestReplyOfTheNextConversationDoesNotEndTheLine(t *testing.T) {
	r := newSeatRig(t, keptByGC)
	r.leavesWith()
	r.now = r.now.Add(5 * time.Second)
	r.goes(seatBefore, seatAfter, "inc-after")
	r.passes(2, 5*time.Second)
	r.replies(seatBead)
	r.passes(8, 5*time.Minute)
	if n := len(r.copies()); n != 1 || r.state() == "acked" {
		t.Errorf("%d copies and the row is %q, want one and an open row", n, r.state())
	}

	// The same while gc serves no transcript.
	for _, inc := range []string{"inc-after", "inc-before"} {
		r = newSeatRig(t, keptByGC)
		r.leavesWith()
		r.goes(seatBefore, seatAfter, inc)
		r.unread = true
		r.passes(1, 5*time.Second)
		r.now = r.now.Add(30 * time.Second)
		r.replies(seatBead)
		r.passes(2, 5*time.Second)
		if r.state() == "acked" {
			t.Errorf("%s: a reply of the next conversation ended the row, and gc served no transcript", inc)
		}
		r.unread = false
		r.passes(8, 5*time.Minute)
		if n := len(r.copies()); n != 1 {
			t.Errorf("%s: %d copies once gc serves the next conversation, want one", inc, n)
		}
	}

	// The same while gc still serves the transcript of the one before.
	r = newSeatRig(t, tookThePost)
	r.leavesWith()
	r.gc.setIncarnation("inc-after")
	began := r.now.Add(time.Second)
	r.now = r.now.Add(5 * time.Second)
	r.replies(seatBead)
	r.passes(2, 5*time.Second)
	if r.state() == "acked" {
		t.Error("a reply of the new incarnation ended the row")
	}
	now := r.now
	r.now = began
	r.goes(seatBefore, seatAfter, "inc-after")
	r.now = now
	r.passes(4, 5*time.Second)
	if n := len(r.copies()); n != 1 {
		t.Errorf("%d copies once gc serves the next conversation, want one", n)
	}
}

// T2c. The same reply by another session ends nothing: the next conversation gets the
// line, once.
func TestAckedLineThatAnotherSessionAnswered(t *testing.T) {
	r := newSeatRig(t, keptByGC)
	r.leavesWith()
	r.now = r.now.Add(5 * time.Second)
	r.replies("session-of-another-seat")
	r.passes(1, 5*time.Second)
	if r.state() == "acked" {
		t.Fatal("another session's reply ended the row")
	}
	r.goes(seatBefore, seatAfter, "inc-after")
	r.passes(12, 5*time.Minute)
	if n := len(r.copies()); n != 1 {
		t.Errorf("the next conversation was given the line %d times, want once", n)
	}
}

// The ledger says of a copy that it may be the second one when an earlier conversation
// was given the line, by a post on record or as a look saw it. The first copy of a line
// that waited for its session is only late.
func TestTheLedgerSaysWhichCopyMayBeTheSecond(t *testing.T) {
	for name, tc := range map[string]struct {
		given  func(e *ackedDeliveryEntry)
		second bool
	}{
		"nobody was given the line":           {func(e *ackedDeliveryEntry) { e.Attempts = nil }, false},
		"an earlier incarnation was given it": {func(*ackedDeliveryEntry) {}, true},
		"a look saw it, and gc's answer is lost": {func(e *ackedDeliveryEntry) {
			e.Attempts, e.Left = nil, &ackedLeftCopy{Conversation: seatBefore, GivenAt: e.CreatedAt, Next: e.CreatedAt}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSeatRig(t, tookThePost)
			m := r.cfg.ackedDelivery
			m.mu.Lock()
			tc.given(m.state.Entries[r.id])
			m.mu.Unlock()
			r.goes(seatBefore, seatAfter, "inc-after")
			m.drainForIncarnation(context.Background(), seatBead, "inc-after", "poll")
			copies := r.copies()
			if len(copies) != 1 || strings.Contains(copies[0], lateLineTwice) != tc.second || strings.Contains(copies[0], lateLineAdvice) == tc.second {
				t.Errorf("the ledger's copies are %q, want one that may be the second: %t", copies, tc.second)
			}
		})
	}
}
