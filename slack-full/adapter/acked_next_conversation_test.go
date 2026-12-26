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
// its way out belongs to the session's next conversation, once.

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
		"the copy came and went between two looks": {func(r *seatRig) {
			r.passes(1, 5*time.Second)
			r.asksToLeave(seatBefore)
			r.now = r.now.Add(time.Second)
			r.given(seatBefore)
			r.now = r.now.Add(time.Second)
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
		"gc was done with the first copy": {before: quickConclusion("delivered", quickMember("s1", "delivered", 90))},
		"the hold loop sends its own":     {after: quickConclusion("pending", quickMember("s1", "failed", 0))},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, "s1")
			rig.landedFor = map[string]time.Time{}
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
			if e := ackedEntry(m, id); len(rig.direct["s1"]) != 1 || e.Left != nil {
				t.Errorf("%d copies, and the row says %+v of the conversation before, want one copy and nothing", len(rig.direct["s1"]), e.Left)
			}
		})
	}
}
