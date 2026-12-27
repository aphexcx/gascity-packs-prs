package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// With acknowledged delivery on, the ledger keeps a copy of a guaranteed line until its
// target has it. A line that its sender deleted in Slack since then goes to no
// conversation any more, from that copy or from one that the ledger handed on.

const deletedFile = "file:///example/order.pdf"

// deletionEvents are the two events by which Slack says that a message is gone. One
// with replies leaves a placeholder in its place, and Slack calls that a change.
var deletionEvents = map[string]func(channel, ts string) string{
	"deleted": func(channel, ts string) string {
		return fmt.Sprintf(`{"type":"message","subtype":"message_deleted","channel":%q,"ts":"1767348100.000900","deleted_ts":%q}`, channel, ts)
	},
	"deleted, and it had replies": func(channel, ts string) string {
		return fmt.Sprintf(`{"type":"message","subtype":"message_changed","hidden":true,"channel":%q,"ts":"1767348100.000900",
			"message":{"type":"message","subtype":"tombstone","user":"USLACKBOT","hidden":true,"text":"This message was deleted.","ts":%q,"thread_ts":%q,"reply_count":1}}`, channel, ts, ts)
	},
}

func slackSays(cfg config, event string) {
	processSlackEvent(cfg, nil, nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", Event: json.RawMessage(event)}, func() {})
}

func (r *seatRig) deletes() { slackSays(r.cfg, deletionEvents["deleted"](seatDM, seatLineTS)) }

// withFile gives the stored copy an attachment too.
func (r *seatRig) withFile() {
	m := r.cfg.ackedDelivery
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Entries[r.id].ReplayInbound.Attachments = []externalAttachment{{URL: deletedFile, MIMEType: "application/pdf"}}
}

// keptIn names the files of the city that still hold the line's text or its attachment.
func keptIn(t *testing.T, city string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(city, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), answeredLine) || strings.Contains(string(b), deletedFile) {
			names = append(names, filepath.Base(path))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// The ways on which the ledger comes to give the line to a next conversation. On each
// one the line goes there once when nobody deletes it, and to nobody when its sender
// does. gc can have taken the first post, or kept the line for the next tool call: then
// the ledger waits for half an hour.
func TestAckedLineThatItsSenderDeletedGoesToNoConversation(t *testing.T) {
	const other = "1767348000.000200"
	for road, tc := range map[string]struct {
		given       bool // a tool hook gave it to the conversation on its way out
		incarnation string
	}{
		"it went with the last conversation, new incarnation":  {true, "inc-after"},
		"it went with the last conversation, same incarnation": {true, "inc-before"},
		"no conversation showed it, new incarnation":           {false, "inc-after"},
	} {
		for _, receipt := range []string{tookThePost, keptByGC} {
			events := map[string]string{"nobody deletes it": "", "it is deleted": deletionEvents["deleted"](seatDM, seatLineTS)}
			if receipt == tookThePost && !tc.given { // the rest is the same on every road
				tombstone := deletionEvents["deleted, and it had replies"](seatDM, seatLineTS)
				events["it is deleted, and it had replies"] = tombstone
				events["it is deleted after its session ended"] = events["it is deleted"]
				events["it is changed"] = strings.Replace(tombstone, "tombstone", "", 1)
				events["another line is deleted"] = deletionEvents["deleted"](seatDM, other)
				events["a line of another channel is deleted"] = deletionEvents["deleted"]("DTEST02", seatLineTS)
			}
			for says, event := range events {
				t.Run(fmt.Sprintf("%s/gc kept it=%t/%s", road, receipt == keptByGC, says), func(t *testing.T) {
					r := newSeatRig(t, receipt)
					r.withFile()
					mails := 0
					r.obs.notify = func(_ context.Context, rows []inboundJournalRecord) error { mails += len(rows); return nil }
					if tc.given {
						r.leavesWith()
					} else {
						r.passes(2, 5*time.Second)
					}
					late := says == "it is deleted after its session ended"
					if event != "" && !late {
						slackSays(r.cfg, event)
					}
					r.now = r.now.Add(5 * time.Second)
					r.goes(seatBefore, seatAfter, tc.incarnation)
					if late {
						slackSays(r.cfg, event)
					}
					r.passes(6, 5*time.Second)
					r.passes(12, 5*time.Minute)
					copies := r.copies()
					if !strings.HasPrefix(says, "it is deleted") {
						if len(copies) != 1 || !strings.Contains(copies[0], answeredLine) {
							t.Errorf("an hour later the next conversation was given the line %d times (%d by the carry), want once; the row is %q", len(copies), r.carried(), r.state())
						}
						if mails == 0 { // no transcript here ever shows it
							t.Error("nobody was told that nobody has read the line")
						}
						return
					}
					if len(copies) != 0 {
						t.Errorf("the next conversation was given %q, want nothing of a deleted line", copies)
					}
					if mails != 0 {
						t.Errorf("%d mails ask for somebody to read the deleted line, want none", mails)
					}
					if e := ackedEntry(r.cfg.ackedDelivery, r.id); e.State != "acked" || e.AckKind != "deleted" {
						t.Errorf("the row is %q by %q, want acked by deleted", e.State, e.AckKind)
					}
					if kept := keptIn(t, r.cfg.cityPath); len(kept) != 0 {
						t.Errorf("the adapter keeps the deleted line in %v", kept)
					}
				})
			}
		}
	}
}

// The deletion can come while the ledger's own copy is on its way to gc. That one is out.
// Nothing that is left of it afterwards holds the line, so no later conversation gets it.
func TestAckedLineThatItsSenderDeletedWhileItsCopyWentOut(t *testing.T) {
	const third = "conversation-3"
	queued := strings.Replace(keptByGC, "ir-tool-call", "ir-replay", 1)
	taken := `{"delivery":{"receipt_id":"ir-replay","status":"delivered","members":[{"session_id":"` + seatBead + `","status":"delivered"}]}}`
	for _, incarnation := range []string{"inc-before", "inc-after"} { // to the target alone, or to the room
		for name, answer := range map[string]string{"gc takes it": taken, "gc keeps it": queued, "gc gives no count": `{"delivery":{"receipt_id":"ir-replay","status":"pending"}}`, "gc gives no answer": ""} {
			t.Run(incarnation+"/"+name, func(t *testing.T) {
				r := newSeatRig(t, tookThePost)
				r.withFile()
				r.leavesWith()
				r.goes(seatBefore, seatAfter, incarnation)
				inner := r.gc.inner
				r.gc.inner = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method != http.MethodPost {
						inner.ServeHTTP(w, req)
						return
					}
					inner.ServeHTTP(httptest.NewRecorder(), req)
					r.deletes()
					if answer == "" {
						http.Error(w, "no answer in time", http.StatusGatewayTimeout)
						return
					}
					fmt.Fprint(w, answer)
				})
				r.passes(6, 5*time.Second)
				if n := len(r.copies()); n != 1 {
					t.Fatalf("%d copies, want the one that was on its way", n)
				}
				if kept := keptIn(t, r.cfg.cityPath); len(kept) != 0 {
					t.Errorf("the adapter keeps the deleted line in %v", kept)
				}
				r.asksToLeave(seatAfter)
				r.now = r.now.Add(5 * time.Second)
				r.goes(seatAfter, third, "inc-third")
				r.passes(6, 5*time.Second)
				r.passes(12, 5*time.Minute)
				if copies := r.copies(); len(copies) != 1 {
					t.Errorf("later conversations were given %q, want nothing of a deleted line", copies[1:])
				}
			})
		}
	}
}

// A drain posts its lines one after the other. One that is deleted while those before it
// go out is not posted any more, although the drain chose it.
func TestAckedLineThatItsSenderDeletedDuringADrain(t *testing.T) {
	const second = "1767348000.000300"
	r := newSeatRig(t, tookThePost)
	ackedLiveDispatch(t, r.cfg, externalInboundMessage{
		ProviderMessageID: second, Conversation: conversationRef{Provider: "slack", ConversationID: seatDM, Kind: "dm"},
		Actor: externalActor{ID: "UEXAMPLE1", DisplayName: "Example Person"}, Text: "and two spare ones",
		DedupKey: "slack-" + second, ReceivedAt: r.now, injectionStartedAt: r.now,
	})
	r.goes(seatBefore, seatAfter, "inc-after")
	inner := r.gc.inner
	r.gc.inner = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		inner.ServeHTTP(w, req)
		if req.Method == http.MethodPost {
			slackSays(r.cfg, deletionEvents["deleted"](seatDM, second))
		}
	})
	mailed := map[string]bool{}
	r.obs.notify = func(_ context.Context, rows []inboundJournalRecord) error {
		for _, row := range rows {
			mailed[row.MessageTS] = true
		}
		return nil
	}
	r.passes(6, 5*time.Second)
	r.passes(4, time.Minute)
	if !mailed[seatLineTS] || mailed[second] {
		t.Errorf("mails about unread lines name %v, want the first line and not the deleted one", mailed)
	}
	if posts := r.city.extmsgPosts[2:]; len(posts) != 1 || posts[0].ProviderMessageID != seatLineTS {
		t.Errorf("the new incarnation was given %+v, want the first line alone", posts)
	}
}

// A line that the hold loop took over from the ledger is the hold loop's: after the
// deletion its next post is the notice, for each session of the room. The ledger adds
// nothing to that.
func TestAckedLineThatItsSenderDeletedAndTheHoldLoop(t *testing.T) {
	const line = "a line for the room's session"
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted=%t", deleted), func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, "s1", "s2")
			m, id := rig.ledgerLine()
			rig.drains(m, "next", 5*time.Second, 10*time.Second, 5*time.Second)
			if deleted {
				cfg := rig.cfg
				cfg.ackedDelivery = m
				slackSays(cfg, deletionEvents["deleted"]("C1", rig.ts))
			}
			rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "failed", 0)))
			rig.mu.Lock() // gc delivers the second post
			rig.answer = strings.Replace(quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)), "ir-quick", "ir-again", 1)
			rig.mu.Unlock()
			rig.drains(m, "next", 15*time.Second, 65*time.Second, 10*time.Second)
			rig.drains(m, "later", 2*time.Minute, 50*time.Minute, 4*time.Minute)
			if got, want := rig.given(), "2 posts to the room, 0 copies to s1, 0 to s2"; deleted && got != want {
				t.Errorf("after the deletion: %s, want %s: the first post and the notice", got, want)
			}
			var texts []string
			for _, post := range rig.posted[1:] {
				texts = append(texts, post.Text)
			}
			for _, copies := range rig.direct {
				texts = append(texts, copies...)
			}
			if len(texts) == 0 {
				t.Fatal("no session was given anything, so this shows nothing")
			}
			for _, text := range texts {
				if strings.Contains(text, line) == deleted {
					t.Errorf("after deleted=%t a session was given %q", deleted, text)
				}
			}
			if kind := ackedEntry(m, id).AckKind; (kind == "deleted") != deleted {
				t.Errorf("the row was ended by %q", kind)
			}
		})
	}
}

// A deleted line is settled: the carry of the observer stands down for the ledger's
// target, and the row is open no longer, neither in the status nor for the alarm.
func TestAckedLineThatItsSenderDeletedIsSettled(t *testing.T) {
	r := newSeatRig(t, keptByGC)
	r.passes(1, 10*time.Minute)
	m := r.cfg.ackedDelivery
	if _, late := m.OverdueForNeverSilent(r.now); len(late) != 1 {
		t.Fatalf("%d lines are overdue, want this one", len(late))
	}
	flips := make(chan bool, 4)
	m.onHealthFlip = func(context.Context) { flips <- true }
	r.deletes()
	select {
	case <-flips:
	case <-time.After(10 * time.Second):
		t.Error("nobody was told that no line is overdue any more")
	}
	if status, late := m.OverdueForNeverSilent(r.now); len(late) != 0 || status.UnackedCount != 0 {
		t.Errorf("%d lines are overdue and %d open, want none", len(late), status.UnackedCount)
	}
	row := inboundJournalRecord{Channel: seatDM, MessageTS: seatLineTS, IncarnationKey: "inc-before"}
	if !m.coversHandoff(row, seatBead) || m.coversHandoff(row, "session-of-another-seat") {
		t.Errorf("the ledger speaks for the target=%t and for the room's other session=%t, want the target only", m.coversHandoff(row, seatBead), m.coversHandoff(row, "session-of-another-seat"))
	}
	// A new process reads the same from the file.
	m.mu.Lock()
	m.state = ackedDeliveryState{}
	err := m.loadLedger()
	m.mu.Unlock()
	if e := ackedEntry(m, r.id); err != nil || e.State != "acked" || e.AckKind != "deleted" || e.ReplayInbound != nil || e.ReplayParts != nil {
		t.Errorf("the file says %q by %q (%v), want acked by deleted and no copy", e.State, e.AckKind, err)
	}
}

// liveSeat is the seat of the rig on the live road: an event from Slack, the ledger,
// gc. Slack serves the thread of its lines.
func liveSeat(t *testing.T, bot string) (*seatRig, func(ts, thread, text string)) {
	t.Helper()
	r := newSeatRig(t, tookThePost)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(req.URL.Path, "/conversations.replies") {
			fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1767340000.000100","thread_ts":"1767340000.000100","user":"UEXAMPLE2","text":"the parts list is ready"},
				{"ts":"1767340100.000100","thread_ts":"1767340000.000100","user":"UEXAMPLE2","text":"the bolts are short"}]}`)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(slack.Close)
	old := slackAPIBase
	slackAPIBase = slack.URL
	t.Cleanup(func() { slackAPIBase = old })
	r.cfg.slackBotToken = "test-credential"
	r.cfg.threadContextCache = newThreadContextCache()
	r.cfg.busyReaction, r.cfg.busyMarks = "hourglass", newBusyReactionRegistry()
	r.cfg.ackedDelivery.policy.snap.priorityUsers["UEXAMPLE1"] = true
	kind := "app_mention" // which gets an hourglass
	if bot != "" {
		kind = "message"
	}
	return r, func(ts, thread, text string) {
		slackSays(r.cfg, fmt.Sprintf(`{"type":%q,"channel":%q,"channel_type":"im","user":"UEXAMPLE1","bot_id":%q,"ts":%q,"thread_ts":%q,"text":%q}`, kind, seatDM, bot, ts, thread, text))
	}
}

// The deletion can also come before the line's first post: while the adapter still
// reads the thread, or while the ledger asks for the session. Then nobody gets the line,
// the ledger keeps no copy, and the next line of the thread has all that this one would
// have brought along. A person's line that came through a bot has a road of its own.
func TestAckedLineThatItsSenderDeletedBeforeItsFirstPost(t *testing.T) {
	const thread, before, gone, next, bot = "1767340000.000100", "1767348150.000100", "1767348200.000100", "1767348300.000100", "B0EXAMPLE9"
	for name, tc := range map[string]struct {
		during string // the ledger's request that the deletion comes with, "" = before the line
		silent bool   // and that request gets no answer
		bot    string
	}{
		"before the ledger has it":                           {}, // Slack's two events can cross
		"while the ledger asks for the session":              {during: "/session/mayor"},
		"while the ledger asks, without an answer":           {during: "/session/mayor", silent: true},
		"by a bot, before the ledger has it":                 {bot: bot},
		"by a bot, while the ledger asks, without an answer": {during: "/session/mayor", silent: true, bot: bot},
	} {
		t.Run(name, func(t *testing.T) {
			r, says := liveSeat(t, tc.bot)
			m, event, once := r.cfg.ackedDelivery, deletionEvents["deleted"](seatDM, gone), false
			added, _ := r.cfg.busyMarks.markBoth(seatDM, thread, before) // a line that somebody works on
			close(added)
			if tc.during == "" {
				slackSays(r.cfg, event)
			} else {
				if tc.silent {
					m.mu.Lock()
					m.state.Incarnations = map[string]*incarnationTrack{} // nothing is known of it
					m.mu.Unlock()
				}
				m.httpClient = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, tc.during) && !once {
						once = true
						slackSays(r.cfg, event)
						if tc.silent {
							return nil, fmt.Errorf("no answer in time")
						}
					}
					return http.DefaultTransport.RoundTrip(req)
				})}
			}
			says(gone, thread, answeredLine+" at once")
			says(gone, thread, answeredLine+" at once") // Slack tells of a mention twice
			if copies := r.copies(); len(copies) != 0 {
				t.Fatalf("the session was given %q, want nothing of a deleted line", copies)
			}
			m.mu.Lock()
			for _, e := range m.state.Entries {
				if e.MessageTS == gone && (e.State != "acked" || e.ReplayInbound != nil) {
					t.Errorf("the ledger still owes the deleted line: %q", e.State)
				}
			}
			m.mu.Unlock()
			if tc.during != "" && !once {
				t.Fatal("the ledger never asked, so the deletion never came")
			}
			if marked, _ := r.cfg.busyMarks.pending(seatDM, thread); marked != before {
				t.Errorf("the thread's hourglass is on %q, want it on the line before, %s", marked, before)
			}
			says(next, thread, "only ten more, please")
			copies := r.copies()
			if len(copies) != 1 || !strings.Contains(copies[0], "only ten more") || strings.Contains(copies[0], answeredLine) {
				t.Fatalf("the next line of the thread came as %q, want it once and without the deleted one", copies)
			}
			if tc.bot == "" && (!strings.Contains(copies[0], "the bolts are short") || !strings.Contains(copies[0], replyHelpMarker)) {
				t.Errorf("the next line came without the thread's earlier lines, or without the channel's help: %q", copies[0])
			}
		})
	}
}

// Without the ledger, a buffered line with replies is replaced by the notice as well.
func TestBufferedLineWithRepliesThatItsSenderDeleted(t *testing.T) {
	stub := &gcRouterStub{}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	cfg := coalescingTestConfig(srv.URL, time.Hour)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, humanEnvelope(t, "Ev1", "C1", seatLineTS, answeredLine), func() {})
	slackSays(cfg, deletionEvents["deleted, and it had replies"]("C1", seatLineTS))
	cfg.coalescer.flushAheadOf("C1", "")
	if got := stub.snapshotInbounds(); len(got) != 1 || !strings.Contains(got[0].Text, deletedBySenderNotice) || strings.Contains(got[0].Text, answeredLine) {
		t.Errorf("the channel was given %+v, want the notice alone", got)
	}
}

// A burst of lines in a room goes out as one post, under the number of its newest line,
// and the handoff carry keeps that one post. A deletion takes its own line out of the
// carry and no other one: the notice stands where the line stood, and its file goes.

var burstLines = []struct{ user, words, file string }{
	{"UEXAMPLE1", "the parts list is ready", "parts.pdf"},
	{"UEXAMPLE2", "the paint is still wet", "paint.pdf"},
	{"UEXAMPLE3", "the glue has arrived", "glue.pdf"},
}

const (
	beforeThePost  = "before the post"
	whileOnItsWay  = "while the post is on its way"
	whileGCHoldsIt = "while gc holds the post"
	afterGCTookIt  = "after gc took the post"
)

type burst struct {
	mode  string
	lines int   // so many of burstLines
	gone  []int // these are deleted
	when  string
	event string       // of deletionEvents
	dress func(config) // changes what waits for the post

	refused int           // so many posts gc does not take before that one
	restart bool          // the adapter starts anew while gc holds the post
	age     time.Duration // of the first line
}

// carried plays the burst and the handoff after it. It returns the post that gc took, the
// carry of it, and what the session's next conversation is given. That one shows it and
// ends its turn: then the post is settled, or open says what is still owed.
func (b burst) carried(t *testing.T) (posted externalInboundMessage, carry inboundHandoffCarry, given, open string) {
	t.Helper()
	testAllowAnyURL(t)
	t.Setenv("SLACK_INGESTION_OBSERVER_DISABLED", "")
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "a file") }))
	t.Cleanup(files.Close)
	now := time.Now().UTC()
	first := now.Add(-max(b.age, 20*time.Second))
	number := func(i int) string { return slackTSFromTime(first.Add(time.Duration(i) * time.Second)) }
	city := newFakeHandoffCity(seatBead, seatBefore, func() time.Time { return now })
	city.autoAppendNewConv = false
	city.appendEntry(seatBefore, fakeUserEntry(seatBefore, "first", now.Add(-time.Hour), "a long job"))
	if b.when == whileGCHoldsIt {
		city.inboundReceipts[number(b.lines-1)] = `{"delivery":{"receipt_id":"ir-burst","status":"pending"}}`
	}
	var cfg config
	deletes := func(when string) {
		for _, i := range b.gone {
			if when == b.when {
				slackSays(cfg, deletionEvents[b.event]("C1", number(i)))
			}
		}
	}
	inner := city.handler()
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/extmsg/inbound") {
			deletes(whileOnItsWay)
			if b.refused > 0 {
				b.refused--
				http.Error(w, "a file too many", http.StatusUnprocessableEntity)
				return
			}
		}
		inner.ServeHTTP(w, req)
	}))
	t.Cleanup(gc.Close)
	cfg = recoveryTestConfig(t, gc.URL)
	cfg.injectionMode, cfg.inboundFileStore = b.mode, t.TempDir()
	delivers := cfg
	cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(delivers, channel, batch)
	}
	for i, line := range burstLines[:b.lines] {
		event := mustMarshalRaw(slackMessageEvent{Type: "message", Channel: "C1", User: line.user, TS: number(i), Text: line.words,
			Files: []slackFile{{ID: fmt.Sprintf("FEXAMPLE%d", i), Name: line.file, URLPrivate: files.URL + "/" + line.file, MIMEType: "application/pdf"}}})
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", EventID: fmt.Sprintf("Ev%d", i), Event: event}, func() {})
	}
	if b.dress != nil {
		b.dress(cfg)
	}
	deletes(beforeThePost)
	cfg.coalescer.flushAheadOf("C1", "")
	if b.restart {
		if err := installInboundRecovery(&cfg); err != nil {
			t.Fatal(err)
		}
	}
	r := cfg.inboundRecovery
	r.now = func() time.Time { return now }
	if b.when == whileGCHoldsIt {
		if len(r.state.HandoffCarry) != 0 {
			t.Fatal("a post that gc holds already has a carry")
		}
		deletes(whileGCHoldsIt)
		r.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
			return receiptPollConcluded, recoveryReceipt(id, seatBead, true).withDirectMember(seatBead), nil
		}
		now = now.Add(time.Minute)
		r.tick(false)
	}
	if len(city.extmsgPosts) != 1 || len(r.state.HandoffCarry) != 1 {
		t.Fatalf("%d posts and %d carries, want one of each", len(city.extmsgPosts), len(r.state.HandoffCarry))
	}
	deletes(afterGCTookIt)
	for _, carry = range r.state.HandoffCarry {
	}

	// The session hands off before it has shown the post.
	mails := 0
	obs := &ingestionObserver{cfg: cfg, now: func() time.Time { return now }, notify: func(_ context.Context, rows []inboundJournalRecord) error { mails += len(rows); return nil }}
	obs.fetch = obs.fetchTranscript
	looks := func(pause time.Duration) {
		now = now.Add(pause)
		if err := obs.step(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	looks(5 * time.Second)
	city.setActiveConv(seatAfter)
	city.appendEntry(seatAfter, fakeUserEntry(seatAfter, "next", now, "what is open"))
	looks(5 * time.Second)
	if len(city.sessionDirectPosts) != 1 {
		t.Fatalf("the next conversation was given %q, want the post once", city.sessionDirectPosts)
	}
	given = city.sessionDirectPosts[0]
	city.appendEntry(seatAfter, fakeUserEntry(seatAfter, "shown", now, given))
	city.appendEntry(seatAfter, fakeAssistantEntry(seatAfter, "done", now, "end_turn"))
	for range 8 {
		looks(time.Minute)
	}
	if n := len(r.state.HandoffCarry); n+mails > 0 {
		open = fmt.Sprintf("%d carries and %d mails that nobody has read it", n, mails)
	}
	return city.extmsgPosts[0], carry, given, open
}

// check holds the carry against the post: all of it stands there as it was posted, but
// for the notice in the place of each deleted line.
func (b burst) check(t *testing.T) {
	t.Helper()
	posted, carry, given, open := b.carried(t)
	if open != "" {
		t.Errorf("after the next conversation showed what it was given there are %s", open)
	}
	stored := string(mustMarshalRaw(carry))
	for i, line := range burstLines[:b.lines] {
		for _, of := range []string{line.words, line.file} {
			if want := !slices.Contains(b.gone, i); strings.Contains(stored, of) != want || strings.Contains(given, of) != want {
				t.Errorf("%q is in the carry: %t, and in what the next conversation is given: %t, want %t", of, strings.Contains(stored, of), strings.Contains(given, of), want)
			}
		}
	}
	var want []externalAttachment
	for _, a := range posted.Attachments {
		if !slices.ContainsFunc(b.gone, func(i int) bool { return strings.Contains(a.URL, burstLines[i].file) }) {
			want = append(want, a)
		}
	}
	if !slices.Equal(carry.Inbound.Attachments, want) {
		t.Errorf("the carry has the attachments %+v, want %+v", carry.Inbound.Attachments, want)
	}
	pieces, rest := strings.Split(carry.Inbound.Text, deletedBySenderNotice), posted.Text
	if len(pieces) != len(b.gone)+1 {
		t.Fatalf("the carry has %d notices for the deletion of %v: %q", len(pieces)-1, b.gone, carry.Inbound.Text)
	}
	for i, piece := range pieces {
		at := strings.Index(rest, piece)
		if i == len(pieces)-1 && strings.HasSuffix(rest, piece) {
			at = len(rest) - len(piece)
		}
		if at < 0 || (i == 0 && at != 0) {
			t.Fatalf("%q of the carry is not as it was posted: %q", piece, posted.Text)
		}
		if i > 0 { // what the notice stands for
			if stood, words := rest[:at], burstLines[b.gone[i-1]].words; stood != deletedBySenderNotice && (!strings.Contains(stood, words) || strings.Contains(stood, "UEXAMPLE")) {
				t.Errorf("the notice stands for %q, want the words %q and no name", stood, words)
			}
		}
		rest = rest[at+len(piece):]
	}
	if rest != "" {
		t.Errorf("the end of the post is not in the carry: %q", rest)
	}
}

func TestDeletionTakesItsOwnLineOutOfACarriedPost(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, when := range []string{beforeThePost, whileOnItsWay, whileGCHoldsIt} {
			for event := range deletionEvents {
				for name, gone := range map[string][]int{"the newest line": {1}, "an older line": {0}, "both lines": {0, 1}} {
					t.Run(fmt.Sprintf("%s/%s/%s/%s", mode, when, name, event), func(t *testing.T) {
						burst{mode: mode, lines: 2, gone: gone, when: when, event: event}.check(t)
					})
				}
			}
			t.Run(mode+"/"+when+"/nobody deletes anything", func(t *testing.T) {
				burst{mode: mode, lines: 2, when: when}.check(t)
			})
		}
	}
}

// One line alone is the whole post: the notice alone is left of it.
func TestDeletionOfALineThatWasPostedAlone(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for event := range deletionEvents {
			t.Run(mode+"/"+event, func(t *testing.T) {
				_, carry, given, _ := burst{mode: mode, lines: 1, gone: []int{0}, when: whileOnItsWay, event: event}.carried(t)
				if carry.Inbound.Text != deletedBySenderNotice || carry.Inbound.Attachments != nil || !strings.Contains(given, deletedBySenderNotice) {
					t.Errorf("the carry is %+v and gives %q, want the notice alone", carry.Inbound, given)
				}
			})
		}
	}
}

// What rides in the post beside its buffered lines stays too: a bot's line that waited for
// a post, and the paths of files that gc refused.
func TestDeletionLeavesWhatRidesBesideTheLines(t *testing.T) {
	const bot, file, path = "the van is late", "file:///example/route.pdf", "file:///example/refused.pdf"
	for _, mode := range []string{"full", "minimal"} {
		for i, name := range []string{"an older line", "the newest line"} {
			b := burst{mode: mode, lines: 2, gone: []int{i}, when: whileOnItsWay, event: "deleted"}
			rider := b
			rider.dress = func(cfg config) {
				cfg.peerContext.add(peerContextItem{Label: "Example Bot", ActorID: "BEXAMPLE1", Channel: "C1", TS: "1767340000.000100", Text: bot,
					inbound: externalInboundMessage{Attachments: []externalAttachment{{URL: file, MIMEType: "application/pdf"}}, trustedFilePaths: []string{path}}})
			}
			t.Run(mode+"/a bot's line/"+name, func(t *testing.T) {
				rider.check(t)
				posted, carry, given, _ := rider.carried(t)
				if n := len(carry.Inbound.Attachments); n != 2 || carry.Inbound.Attachments[1].URL != file || !slices.Equal(carry.TrustedFilePaths, []string{path}) || !strings.Contains(given, bot) || !strings.Contains(posted.Text, bot) {
					t.Errorf("the carry has %+v and %v and gives %q, want the bot's line and its files", carry.Inbound.Attachments, carry.TrustedFilePaths, given)
				}
			})
			t.Run(mode+"/a bot's line that gc refuses/"+name, func(t *testing.T) {
				b := rider
				b.refused = 1
				b.check(t)
				if posted, _, given, _ := b.carried(t); strings.Contains(posted.Text, bot) || !strings.Contains(given, "[1 omitted") {
					t.Errorf("gc took %q and the next conversation is given %q, want the word of the line that waits", posted.Text, given)
				}
			})
			t.Run(mode+"/a word that goes out redacted/"+name, func(t *testing.T) {
				b := b
				b.dress = func(cfg config) {
					for i := range cfg.coalescer.pending["C1"] {
						p := &cfg.coalescer.pending["C1"][i]
						p.inbound.Text, p.body = p.inbound.Text+"\nBearer test-credential", p.body+"\nBearer test-credential"
					}
				}
				b.check(t)
				if _, carry, _, _ := b.carried(t); strings.Count(carry.Inbound.Text, "[REDACTED:") != 1 {
					t.Errorf("the carry is %q, want the other line's word redacted as in the post", carry.Inbound.Text)
				}
			})
			t.Run(mode+"/refused files/"+name, func(t *testing.T) {
				b := b
				b.dress = func(cfg config) {
					for i, p := range cfg.coalescer.pending["C1"] {
						cfg.coalescer.pending["C1"][i] = withholdAttachments(p, permanent422())
					}
				}
				b.check(t)
				_, carry, given, _ := b.carried(t)
				if left := burstLines[1-i].file; len(carry.TrustedFilePaths) != 1 || !strings.Contains(carry.TrustedFilePaths[0], left) || !strings.Contains(given, left) {
					t.Errorf("the carry has the paths %v and gives %q, want %s alone", carry.TrustedFilePaths, given, left)
				}
			})
		}
	}
}

// The lines need not be alike: three of them, old ones that carry a mark, replies of a
// thread, and a reaction that waited for the post and gives it its number.
func TestDeletionOfALineBetweenOthers(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for i := range burstLines {
			for _, when := range []string{whileOnItsWay, whileGCHoldsIt} {
				t.Run(fmt.Sprintf("%s/%s/line %d", mode, when, i), func(t *testing.T) {
					burst{mode: mode, lines: 3, gone: []int{i}, when: when, event: "deleted", age: 20 * time.Minute, dress: func(cfg config) {
						for i := range cfg.coalescer.pending["C1"] {
							p := &cfg.coalescer.pending["C1"][i]
							p.inbound.ReplyToMessageID, p.threadAnchor = "1767340000.000100", formatThreadReplyAnchor("1767340000.000100", "Example Person", "the order")
						}
						if when == whileOnItsWay {
							cfg.coalescer.admitReaction("C1", pendingChannelInbound{inbound: externalInboundMessage{ProviderMessageID: slackTSFromTime(time.Now()), Conversation: conversationRef{Provider: "slack", ConversationID: "C1"},
								Actor: externalActor{ID: "UEXAMPLE4", DisplayName: reactionActorPrefix + "UEXAMPLE4", IsBot: true}, Text: "thumbsup on the order"}}, false)
						}
					}}.check(t)
				})
			}
		}
	}
}

// The minimal form of a burst, to the letter.
func TestTheMinimalFormOfABurst(t *testing.T) {
	stub := &gcRouterStub{}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	cfg := coalescingTestConfig(srv.URL, time.Hour)
	cfg.injectionMode = "minimal"
	first, second := slackTSFromTime(time.Now().Add(-2*time.Second)), slackTSFromTime(time.Now())
	if err := deliverCoalescedBatch(cfg, "C1", []pendingChannelInbound{testPending("C1", first, "one"), testPending("C1", second, "two")}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[C1; Example (U1); ts=%[1]s]\none\nContext: gc slack read --conversation-id C1 --thread-ts %[1]s\n\n"+
		"[C1; Example (U1); ts=%[2]s]\ntwo\nContext: gc slack read --conversation-id C1 --thread-ts %[2]s", first, second)
	if got := stub.snapshotInbounds(); len(got) != 1 || got[0].Text != want {
		t.Errorf("gc was given %+v, want one post %q", got, want)
	}
}

// After a restart the adapter does not know the lines of a post that gc still holds. A
// deletion takes nothing out of its carry then: the other lines are nobody's to delete.
func TestDeletionAfterARestartLeavesAHeldPostWhole(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for i, name := range []string{"an older line", "the newest line"} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				posted, carry, given, _ := burst{mode: mode, lines: 2, gone: []int{i}, when: whileGCHoldsIt, event: "deleted", restart: true}.carried(t)
				if carry.Inbound.Text != posted.Text || !slices.Equal(carry.Inbound.Attachments, posted.Attachments) || !strings.Contains(given, burstLines[1-i].words) {
					t.Errorf("the carry is %+v and gives %q, want the post as it was: %q", carry.Inbound, given, posted.Text)
				}
			})
		}
	}
}

// A deletion that comes after the carry is stored still puts the notice in the place of the
// whole post when it was the newest line. The other line is lost to the next conversation
// then, so the mail that nobody has read it has to come.
func TestDeletionAfterTheCarryIsStoredKeepsTheMail(t *testing.T) {
	_, carry, _, open := burst{mode: "full", lines: 2, gone: []int{1}, when: afterGCTookIt, event: "deleted"}.carried(t)
	if carry.Inbound.Text != deletedBySenderNotice || !strings.HasSuffix(open, " 1 mails that nobody has read it") {
		t.Errorf("the carry is %q and what is open is %q, want the notice alone and one mail", carry.Inbound.Text, open)
	}
}

// The look for a carried copy needs a carry. Without one there is no text to look for, and
// a reminder with another text does not prove the line, however it ends.
func TestALineWithoutACarryIsNotProvenByAnotherText(t *testing.T) {
	now := time.Now().UTC()
	ts := slackTSFromTime(now)
	row := inboundJournalRecord{ProofKind: "extmsg", Channel: "C1", MessageTS: ts, TargetSessions: []string{seatBead}, PayloadSHA256: lineDigest("a line"), DeliveredAt: now}
	other := fakeUserEntry(seatBefore, "other", now, channelReminder(extmsgEnvelopeLong, "C1", "another text (human): ", ts, ""))
	r := recoveryTestConfig(t, "http://unused.invalid").inboundRecovery
	if proof := r.carryProof([]json.RawMessage{other}, row); proof != nil {
		t.Errorf("the line is proven by %+v, want no proof", proof)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
