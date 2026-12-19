package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// gp-5a92 (packs PR 163 round 5): the handoff carry meets main's queued-line
// follow (gp-oq5a). These tests run both with the production hold loop and
// the ingestion observer, stepped every 5 s on one fake clock, against one
// fake session bead whose transcript switches from an ending conversation to
// its successor. Every post gc receives is counted by channel and ts.

// joinRig is one adapter with the carry and the queued-line follow both live.
type joinRig struct {
	t                    *testing.T
	base, now            time.Time
	city                 *fakeHandoffCity
	cfg                  config
	obs                  *ingestionObserver
	sessionBead, convNew string
	channel, ts          string

	mu           sync.Mutex
	posts        []string // every POST gc received, by path
	lossMailAt   []time.Time
	unseenAlarms int
	// answerCarry, when set, answers a post to the session's messages
	// endpoint in place of the fake city (gp-p9s4); it reports whether it did.
	answerCarry func(w http.ResponseWriter, r *http.Request) bool
	// intercept, when set, answers any request first, for a session the
	// fake city does not serve (gp-hsf0); it reports whether it did.
	intercept func(w http.ResponseWriter, r *http.Request) bool
}

func newJoinRig(t *testing.T, sessionBead, convOld, convNew, channel, ts string) *joinRig {
	t.Helper()
	t.Setenv("SLACK_INBOUND_HOLD_NOTICE", "off")
	t.Setenv("SLACK_INGESTION_OBSERVER_DISABLED", "")
	rig := &joinRig{t: t, sessionBead: sessionBead, convNew: convNew, channel: channel, ts: ts}
	rig.base = time.Date(2026, 1, 20, 9, 0, 0, 0, time.UTC)
	rig.now = rig.base
	rig.city = newFakeHandoffCity(sessionBead, convOld, func() time.Time { return rig.now })
	inner := rig.city.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var answer func(http.ResponseWriter, *http.Request) bool
		if r.Method != http.MethodGet {
			rig.mu.Lock()
			rig.posts = append(rig.posts, r.URL.Path)
			answer = rig.answerCarry
			rig.mu.Unlock()
		}
		rig.mu.Lock()
		intercept := rig.intercept
		rig.mu.Unlock()
		if intercept != nil && intercept(w, r) {
			return
		}
		if answer != nil && strings.HasSuffix(r.URL.Path, "/session/"+sessionBead+"/messages") && answer(w, r) {
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	j := &inboundJournal{dir: filepath.Join(dir, "journal"), now: func() time.Time { return rig.now }}
	rig.cfg = config{
		cityPath:             dir,
		cityName:             "test-city",
		provider:             "slack",
		gcAPIBase:            srv.URL,
		deliveryReceiptGate:  true,
		inboundDeadLetterDir: filepath.Join(dir, "dead-letter"),
		inboundJournal:       j,
		coalescer:            newInboundCoalescer(time.Second, nil),
		deliveredIDs:         newDeliveredIDs(),
		channelClaims:        newEventDedupCache(eventDedupTTL),
		peerContext:          newPeerContextBuffer(),
		replyHelp:            newOncePerChannel(),
		postFailures:         newRepeatedFailureLog(),
	}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatalf("installInboundRecovery: %v", err)
	}
	r := rig.cfg.inboundRecovery
	r.now = func() time.Time { return rig.now }
	alerts := newDeadLetterAlerts(t.TempDir())
	alerts.send = func(_ string, body string) (operatorMailReceipt, error) {
		if !strings.Contains(body, ts) {
			t.Errorf("loss mail does not name the line: %s", body)
		}
		rig.mu.Lock()
		rig.lossMailAt = append(rig.lossMailAt, rig.now)
		rig.mu.Unlock()
		return operatorMailReceipt{ID: "mail", Notified: true}, nil
	}
	t.Cleanup(alerts.wait)
	r.deadLetterAlerts = alerts
	rig.obs = &ingestionObserver{cfg: rig.cfg, now: func() time.Time { return rig.now },
		notify: func(_ context.Context, rows []inboundJournalRecord) error {
			rig.mu.Lock()
			rig.unseenAlarms++
			rig.mu.Unlock()
			return nil
		}}
	rig.obs.fetch = rig.obs.fetchTranscript

	// The ending conversation: it booted, finished a turn, then asked gc for
	// a restart.
	rig.city.appendEntry(convOld, fakeUserEntry(convOld, "join-old-boot", rig.base.Add(-10*time.Minute), "mayor boot prompt"))
	rig.city.appendEntry(convOld, fakeAssistantEntry(convOld, "join-old-done", rig.base.Add(-9*time.Minute), "end_turn"))
	for _, e := range fakeHandoffRequestEntries(convOld, rig.base.Add(-2*time.Second)) {
		rig.city.appendEntry(convOld, e)
	}
	return rig
}

// line fills in the rest of a line whose text the test gives.
func (rig *joinRig) line(msg externalInboundMessage) externalInboundMessage {
	msg.ProviderMessageID = rig.ts
	msg.Conversation = conversationRef{Provider: "slack", ConversationID: rig.channel, Kind: "dm"}
	msg.Actor = externalActor{ID: "UEXAMPLE5", DisplayName: "Person Five"}
	msg.DedupKey = "slack-" + rig.ts
	msg.ReceivedAt, msg.injectionStartedAt = rig.now, rig.now
	return msg
}

// send posts the line as the live path does and holds it when gc did not
// vouch that it reached the session.
func (rig *joinRig) send(msg externalInboundMessage) {
	rig.t.Helper()
	receipt, err := postInboundWithReceipt(rig.cfg, msg)
	if err != nil {
		rig.t.Fatalf("post: %v", err)
	}
	if receipt.verdict(true) == receiptVouched {
		return
	}
	if err := rig.cfg.inboundRecovery.hold(pendingChannelInbound{inbound: msg}, receipt, true); err != nil {
		rig.t.Fatalf("hold: %v", err)
	}
}

// gcDrain is gc's queue drain of this line, as its prompt hook prints it.
func (rig *joinRig) gcDrain(uuid string, at time.Time) json.RawMessage {
	rig.city.mu.Lock()
	posted := rig.city.extmsgPosts[0]
	rig.city.mu.Unlock()
	mine := gcExtmsgReminder(rig.channel, posted.ProviderMessageID, "Person Five", posted.Text)
	return hookEntry(rig.t, uuid, at, gcDeferredBlock(mine))
}

// run steps the hold loop and the observer every 5 s up to until; at calls
// each due event once, on the first step at or after its time.
func (rig *joinRig) run(until time.Time, at map[time.Duration]func()) {
	rig.t.Helper()
	done := map[time.Duration]bool{}
	for ; !rig.now.After(until); rig.now = rig.now.Add(5 * time.Second) {
		for offset, event := range at {
			if !done[offset] && !rig.now.Before(rig.base.Add(offset)) {
				done[offset] = true
				event()
			}
		}
		rig.cfg.inboundRecovery.tick(false)
		if err := rig.obs.step(context.Background()); err != nil {
			rig.t.Fatal(err)
		}
		rig.cfg.inboundRecovery.deadLetterAlerts.wait()
	}
}

// startSuccessor switches the transcript gc serves to the successor, which
// shows its first prompt.
func (rig *joinRig) startSuccessor() {
	rig.city.setActiveConv(rig.convNew)
	rig.city.appendEntry(rig.convNew, fakeUserEntry(rig.convNew, "join-new-boot", rig.now, "new mayor startup prompt"))
}

// counts are the line's posts by road and its copies in the successor.
type joinCounts struct {
	extmsg, carry, otherPosts, successor, deadLetters, lossMails, unseen int
}

func (rig *joinRig) counts() joinCounts {
	rig.t.Helper()
	var c joinCounts
	rig.city.mu.Lock()
	for _, p := range rig.city.extmsgPosts {
		if p.ProviderMessageID == rig.ts && p.Conversation.ConversationID == rig.channel {
			c.extmsg++
		}
	}
	for _, body := range rig.city.sessionDirectPosts {
		if strings.Contains(body, rig.ts) && strings.Contains(body, "slack/"+rig.channel+":") {
			c.carry++
		}
	}
	for _, raw := range rig.city.transcripts[rig.convNew] {
		if strings.Contains(string(raw), rig.ts) {
			c.successor++
		}
	}
	rig.city.mu.Unlock()
	rig.mu.Lock()
	for _, path := range rig.posts {
		if !strings.HasSuffix(path, "/extmsg/inbound") && !strings.HasSuffix(path, "/session/"+rig.sessionBead+"/messages") {
			c.otherPosts++
		}
	}
	c.lossMails, c.unseen = len(rig.lossMailAt), rig.unseenAlarms
	rig.mu.Unlock()
	files, _ := filepath.Glob(filepath.Join(rig.cfg.inboundDeadLetterDir, "*.jsonl"))
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			rig.t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var rec inboundDeadLetterRecord
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Inbound.ProviderMessageID == rig.ts && rec.ReplayedAt.IsZero() {
				c.deadLetters++
			}
		}
	}
	return c
}

func (rig *joinRig) settled(msg externalInboundMessage) bool {
	r := rig.cfg.inboundRecovery
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.state.Entries[recoveryKey(msg)]
	return ok && !e.DeliveredAt.IsZero()
}

func (rig *joinRig) report(name string, c joinCounts) {
	rig.t.Logf("COUNTS %s: extmsg=%d carry=%d other_posts=%d successor=%d dead_letters=%d loss_mails=%d unseen=%d",
		name, c.extmsg, c.carry, c.otherPosts, c.successor, c.deadLetters, c.lossMails, c.unseen)
}

// gcQueueAnswer is gc's queue answer for the session: pending, nothing
// landed, "do not resend" (gp-ffcs).
func gcQueueAnswer(id, session string) string {
	return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","delivered_bytes":0,"expected_bytes":160,`+
		`"members":[{"session_id":%q,"status":"pending","delivered_bytes":0,"expected_bytes":160,`+
		`"error":"queued for the replacement session; do not resend"}]}`, id, session)
}

// (a) A line gc answered with its queue for the ending conversation at a
// handoff, never ingested there, reaches the successor exactly once: by gc's
// own queue drain, never also by the carry. Once its successor shows it,
// main's queued-line follow settles it with no loss mail and no alarm.
func TestHandoffJoinQueuedLineReachesTheSuccessorOnce(t *testing.T) {
	const (
		sessionBead = "sess-mayor-join-a"
		convOld     = "conv-old-join-a"
		convNew     = "conv-new-join-a"
		channel     = "DTEST05"
		msgTS       = "1700001100.000100"
		msgText     = "please confirm the deploy before handing off"
	)
	rig := newJoinRig(t, sessionBead, convOld, convNew, channel, msgTS)
	rig.city.inboundReceipts[msgTS] = `{"delivery":` + gcQueueAnswer("rcpt-join-a", sessionBead) + `}`
	rig.city.pollResponses["rcpt-join-a"] = `{"receipt_id":"rcpt-join-a","state":"pending","delivery":` + gcQueueAnswer("rcpt-join-a", sessionBead) + `}`
	msg := rig.line(externalInboundMessage{Text: msgText})
	rig.send(msg)

	rig.run(rig.base.Add(41*time.Minute), map[time.Duration]func(){
		30 * time.Second: rig.startSuccessor,
		70 * time.Second: func() { rig.city.appendEntry(convNew, rig.gcDrain("join-a-drain", rig.now)) },
	})

	c := rig.counts()
	rig.report("a", c)
	if c.extmsg != 1 || c.carry != 0 || c.otherPosts != 0 {
		t.Fatalf("gc received the line %d times by the live POST and %d by the carry (%d other posts), want 1, 0 and 0", c.extmsg, c.carry, c.otherPosts)
	}
	if c.successor != 1 {
		t.Fatalf("the successor holds the line %d times, want exactly 1", c.successor)
	}
	if c.lossMails != 0 || c.deadLetters != 0 || c.unseen != 0 {
		t.Fatalf("a line its successor showed got %d loss mails, %d dead-letter rows and %d unseen alarms, want none", c.lossMails, c.deadLetters, c.unseen)
	}
	if !rig.settled(msg) {
		t.Fatal("the hold loop did not settle the line its successor showed")
	}
	if _, ok := journalHasStatus(t, rig.cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatal("the journal never recorded the line ingested")
	}
}

// (b) A line the ending conversation took by gc's queued hook output (main's
// proof form, gp-ffcs) is never carried: the carry's proof check reads that
// form, so the successor gets no second copy.
func TestHandoffJoinLineTakenByQueuedHookIsNotCarried(t *testing.T) {
	const (
		sessionBead = "sess-mayor-join-b"
		convOld     = "conv-old-join-b"
		convNew     = "conv-new-join-b"
		channel     = "DTEST05"
		msgTS       = "1700001200.000100"
		msgText     = "check release status after restart"
	)
	rig := newJoinRig(t, sessionBead, convOld, convNew, channel, msgTS)
	msg := rig.line(externalInboundMessage{Text: msgText}) // gc answers delivered: the carry keeps the line
	rig.send(msg)

	rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
		5 * time.Second:  func() { rig.city.appendEntry(convOld, rig.gcDrain("join-b-drain", rig.now)) },
		30 * time.Second: rig.startSuccessor,
	})

	c := rig.counts()
	rig.report("b", c)
	if c.extmsg != 1 || c.carry != 0 || c.otherPosts != 0 || c.successor != 0 {
		t.Fatalf("the line was carried: live %d, carry %d, other posts %d, copies in the successor %d; want 1, 0, 0, 0", c.extmsg, c.carry, c.otherPosts, c.successor)
	}
	if c.lossMails != 0 || c.deadLetters != 0 || c.unseen != 0 {
		t.Fatalf("a line its session took got %d loss mails, %d dead-letter rows and %d unseen alarms, want none", c.lossMails, c.deadLetters, c.unseen)
	}
	if _, ok := journalHasStatus(t, rig.cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatal("the journal never recorded the line ingested by the ending conversation")
	}
}

// (c) A quiet session stays quiet across a handoff: its one line was taken
// before the handoff, and neither feature loses, carries, wakes, pastes or
// mails anything.
func TestHandoffJoinQuietSessionStaysQuiet(t *testing.T) {
	const (
		sessionBead = "sess-mayor-join-c"
		convOld     = "conv-old-join-c"
		convNew     = "conv-new-join-c"
		channel     = "DTEST05"
		msgTS       = "1700001300.000100"
		msgText     = "regular update in a living session"
	)
	rig := newJoinRig(t, sessionBead, convOld, convNew, channel, msgTS)
	msg := rig.line(externalInboundMessage{Text: msgText})
	rig.send(msg)
	rig.city.appendEntry(convOld, fakeUserEntry(convOld, "join-c-taken", rig.base.Add(2*time.Second),
		fakeExtmsgReminder(channel, "Person Five", msgText, msgTS, "")))

	rig.run(rig.base.Add(41*time.Minute), map[time.Duration]func(){
		30 * time.Second: rig.startSuccessor,
	})

	c := rig.counts()
	rig.report("c", c)
	if c.extmsg != 1 || c.carry != 0 || c.otherPosts != 0 || c.successor != 0 {
		t.Fatalf("a quiet session saw traffic: live %d, carry %d, other posts %d, copies in the successor %d; want 1, 0, 0, 0", c.extmsg, c.carry, c.otherPosts, c.successor)
	}
	if c.lossMails != 0 || c.deadLetters != 0 || c.unseen != 0 {
		t.Fatalf("a quiet session got %d loss mails, %d dead-letter rows and %d unseen alarms, want none", c.lossMails, c.deadLetters, c.unseen)
	}
	if _, ok := journalHasStatus(t, rig.cfg.inboundJournal, channel, msgTS, "ingested"); !ok {
		t.Fatal("the journal never recorded the line ingested")
	}
}

// (d) A line whose receipt is still pending when its session hands off
// (gc answers pending and concludes pending, or concludes no_route; the ending
// conversation never takes it; the receipt never concludes delivered) is not
// dead-lettered in seconds. It waits for its own proof, reaches the successor
// once by gc's own queue, and is dead-lettered, with one loss mail, only when
// no proof of it has come by the window's end.
func TestHandoffJoinPendingAtHandoffWaitsForItsOwnProof(t *testing.T) {
	pendingAnswer := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"}]}`, id, session)
	}
	for _, tc := range []struct {
		name, poll string
		proof      bool
		// mailFrom and mailBy bound the one loss mail when no proof comes.
		mailFrom, mailBy time.Duration
		until            time.Duration
	}{
		{name: "concluded pending, shown in the successor", poll: "pending", proof: true, until: 35 * time.Minute},
		{name: "concluded pending, never shown", poll: "pending", mailFrom: 3 * time.Minute, mailBy: 3*time.Minute + 20*time.Second, until: 10 * time.Minute},
		{name: "concluded no_route, shown in the successor", poll: "no_route", proof: true, until: 35 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const (
				sessionBead = "sess-mayor-join-d"
				convOld     = "conv-old-join-d"
				convNew     = "conv-new-join-d"
				channel     = "DTEST05"
				msgTS       = "1700001400.000100"
				msgText     = "first dm during handoff restart"
			)
			rig := newJoinRig(t, sessionBead, convOld, convNew, channel, msgTS)
			rig.city.inboundReceipts[msgTS] = `{"delivery":` + pendingAnswer("rcpt-join-d", sessionBead) + `}`
			concluded := pendingAnswer("rcpt-join-d", sessionBead)
			if tc.poll == "no_route" {
				concluded = `{"receipt_id":"rcpt-join-d","status":"no_route"}`
			}
			rig.city.pollResponses["rcpt-join-d"] = `{"receipt_id":"rcpt-join-d","state":"concluded","delivery":` + concluded + `}`
			msg := rig.line(externalInboundMessage{Text: msgText})
			rig.send(msg)

			events := map[time.Duration]func(){30 * time.Second: rig.startSuccessor}
			if tc.proof {
				events[50*time.Second] = func() { rig.city.appendEntry(convNew, rig.gcDrain("join-d-drain", rig.now)) }
			}
			var earlyDeadLetters int
			events[45*time.Second] = func() { earlyDeadLetters = rig.counts().deadLetters }
			rig.run(rig.base.Add(tc.until), events)

			c := rig.counts()
			rig.report("d "+tc.name, c)
			if earlyDeadLetters != 0 {
				t.Fatalf("dead-lettered %d time(s) within 45 s of the POST, want none while it waits for its own proof", earlyDeadLetters)
			}
			if c.extmsg != 1 || c.carry != 0 || c.otherPosts != 0 {
				t.Fatalf("gc received the line %d times by the live POST and %d by the carry (%d other posts), want 1, 0 and 0", c.extmsg, c.carry, c.otherPosts)
			}
			if tc.proof {
				if c.successor != 1 {
					t.Fatalf("the successor holds the line %d times, want exactly 1", c.successor)
				}
				if c.lossMails != 0 || c.deadLetters != 0 {
					t.Fatalf("a line its successor showed got %d loss mails and %d dead-letter rows, want none", c.lossMails, c.deadLetters)
				}
				if !rig.settled(msg) {
					t.Fatal("the hold loop did not settle the line its successor showed")
				}
				return
			}
			if c.lossMails != 1 || c.deadLetters != 1 {
				t.Fatalf("a line never shown got %d loss mails and %d dead-letter rows, want one of each", c.lossMails, c.deadLetters)
			}
			if at := rig.lossMailAt[0].Sub(rig.base); at < tc.mailFrom || at > tc.mailBy {
				t.Fatalf("loss mail %v after the POST, want between %v and %v", at, tc.mailFrom, tc.mailBy)
			}
		})
	}
}
