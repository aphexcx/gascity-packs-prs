package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Three looks end a held line by what its sessions show: the observer's, the one
// at a reaction or a reply, and the one after gc's last word. A line that was for
// two sessions ends when both have it. One session's copy used to end it for
// both, and the miss of the other one went by without a word (gp-xfnj3).
func TestALineForTwoSessionsEndsWhenBothHaveIt(t *testing.T) {
	const observer, act, lastWord = "the observer", "a reaction", "gc's last word"
	for _, tc := range []struct {
		name           string
		shown, reacted []string
		ends           []string // the looks that end the line
	}{
		{name: "nobody has it"},
		{name: "the first has it", shown: []string{"s1"}},
		{name: "the second has it", shown: []string{"s2"}},
		{name: "both have it", shown: []string{"s1", "s2"}, ends: []string{observer, lastWord}},
		{name: "one reacted", reacted: []string{"s2"}},
		{name: "one has it and reacted", shown: []string{"s1"}, reacted: []string{"s1"}},
		{name: "one has it, the other reacted", shown: []string{"s1"}, reacted: []string{"s2"}, ends: []string{observer, lastWord}},
		{name: "both reacted", reacted: []string{"s1", "s2"}, ends: []string{observer, act, lastWord}},
	} {
		for _, look := range []string{observer, act, lastWord} {
			for _, dead := range []bool{false, true} {
				if dead && look == lastWord {
					continue // it only looks at a line that is still held
				}
				name := tc.name + ", " + look
				if dead {
					name += ", after the line was given up"
				}
				t.Run(name, func(t *testing.T) {
					start := time.Now().UTC().Truncate(time.Second)
					line := slackTSFromTime(start)
					cfg := twoSessionRoom(t, func(session string) map[string]string {
						if slices.Contains(tc.shown, session) {
							return map[string]string{line: "a line"}
						}
						return nil
					})
					r := cfg.inboundRecovery
					r.now = func() time.Time { return start.Add(time.Minute) }
					msg := testPending("C1", line, "a line").inbound
					e := inboundRecoveryEntry{Inbound: msg, HeldAt: start, UncertainSince: start, TargetSessions: []string{"s1", "s2"}, OriginalReceiptID: "r1"}
					if dead {
						e.DeadLetteredAt = start.Add(30 * time.Second)
					}
					r.state.Entries[recoveryKey(msg)] = e
					if look != act {
						cfg.inboundJournal.onSessionAct = nil
					}
					for _, session := range tc.reacted {
						cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: line, SessionID: session, Emoji: "eyes"})
					}
					switch look {
					case observer:
						observeOnce(t, cfg, r.now())
					case lastWord:
						if proof := r.verifyProof(t.Context(), e); proof != nil {
							r.settleEntryBySessionProof(recoveryKey(msg), proof)
						}
					}
					want := slices.Contains(tc.ends, look)
					if got := !r.state.Entries[recoveryKey(msg)].DeliveredAt.IsZero(); got != want {
						t.Errorf("the line ended as arrived = %t, want %t", got, want)
					}
					if look != observer {
						return
					}
					var recorded []string
					files, _ := filepath.Glob(filepath.Join(cfg.inboundJournal.dir, "*.jsonl"))
					for _, file := range files {
						raw, err := os.ReadFile(file)
						if err != nil {
							t.Fatal(err)
						}
						for _, row := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
							var rec inboundJournalRecord
							if json.Unmarshal([]byte(row), &rec) == nil && rec.Phase == "ingestion" && rec.Status == "ingested" {
								recorded = append(recorded, rec.TargetSessions...)
							}
						}
					}
					slices.Sort(recorded)
					if want && !reflect.DeepEqual(recorded, []string{"s1", "s2"}) {
						t.Errorf("sessions on record with the line = %q, want both", recorded)
					}
				})
			}
		}
	}
}

// A person deletes a message while the adapter holds it. The next post carries
// the notice of the deletion, and the session has to get it, also when it has the
// old text: that copy landed without gc saying so. The adapter used to find the
// old text, end the line as arrived and never post the notice again (gp-xfnj3).
func TestADeletionBetweenTwoPostsReachesTheSession(t *testing.T) {
	const slow, noRoute = "", `{"delivery":{"receipt_id":"r2","status":"no_route"}}`
	const noRouteToS1 = `{"target_session_id":"s1","delivery":{"receipt_id":"r2","status":"no_route"}}`
	const landed = `{"delivery":{"receipt_id":"r3","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}}`
	const never = 1000
	for _, tc := range []struct {
		name        string
		answer      string // gc's answer to the notice
		landsAt     int    // the post of the notice from which gc delivers it
		says        bool   // gc says so
		oldTextGone bool   // the first copy never landed
		thread      bool   // the line is a reply in a thread
		during      string // the deletion comes while the second post is out, and this is gc's answer to that post
		posts       int    // of the notice, at least
		lost        bool
	}{
		{name: "no route, then gc delivers it", answer: noRoute, landsAt: 3, says: true, posts: 3},
		{name: "no answer, then gc delivers it", answer: slow, landsAt: 3, says: true, posts: 3},
		{name: "no answer, and it landed", answer: slow, landsAt: 1, posts: 1},
		{name: "no answer, and only the notice landed", answer: slow, landsAt: 1, oldTextGone: true, posts: 1},
		{name: "no route up to the end", answer: noRoute, landsAt: never, posts: 3, lost: true},
		{name: "no answer up to the end", answer: slow, landsAt: never, posts: 3, lost: true},
		{name: "in a thread, no answer, and it landed", answer: slow, landsAt: 1, thread: true, posts: 1},
		{name: "in a thread, no answer, and only the notice landed", answer: slow, landsAt: 1, thread: true, oldTextGone: true, posts: 1},
		{name: "in a thread, no route up to the end", answer: noRoute, landsAt: never, thread: true, posts: 3, lost: true},
		{name: "deleted during a post, no route", answer: noRoute, landsAt: 3, says: true, during: noRoute, posts: 3},
		{name: "deleted during a post, no route to a named session", answer: noRoute, landsAt: 3, says: true, during: noRouteToS1, posts: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			line, now := slackTSFromTime(start), start
			var shown []json.RawMessage
			show := func(msg externalInboundMessage) {
				shown = append(shown, fakeUserEntry("conversation-1", "u-"+now.String(), now.Add(time.Second), channelReminder(extmsgEnvelopeShort, "C1", msg.Text, msg.ProviderMessageID, msg.ReplyToMessageID)))
			}
			posts, notices := 0, 0
			var cfg config
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/transcript") {
					json.NewEncoder(w).Encode(map[string]any{"id": "s1", "format": "raw", "messages": shown})
					return
				}
				body, _ := io.ReadAll(req.Body)
				var env struct {
					Message externalInboundMessage `json:"message"`
				}
				if err := json.Unmarshal(body, &env); err != nil || env.Message.ProviderMessageID == "" {
					return
				}
				if posts++; posts == 1 {
					if !tc.oldTextGone {
						show(env.Message)
					}
					io.WriteString(w, `{"delivery":{"receipt_id":"r1","status":"failed"}}`)
					return
				}
				if posts == 2 && tc.during != "" {
					cfg.coalescer.markDeleted("C1", line)
					io.WriteString(w, tc.during)
					return
				}
				if !strings.Contains(env.Message.Text, deletedBySenderNotice) {
					t.Errorf("post %d carries %q, want the notice", posts, env.Message.Text)
				}
				answer := tc.answer
				if notices++; notices >= tc.landsAt {
					show(env.Message)
					if tc.says {
						answer = landed
					}
				}
				if answer == slow {
					http.Error(w, "too slow", http.StatusGatewayTimeout)
					return
				}
				io.WriteString(w, answer)
			}))
			defer srv.Close()
			cfg = recoveryTestConfig(t, srv.URL)
			cfg.replyHelp.first("C1") // an earlier line carried the channel's one reply how-to
			knowSessions(t, cfg, "C1", "s1")
			r := cfg.inboundRecovery
			r.now, r.bound = func() time.Time { return now }, 6*time.Minute
			r.path, r.recordNotice = "", nil // no state file and no mail: the walk is long enough
			p := testPending("C1", line, "a line")
			if tc.thread {
				p.inbound.ReplyToMessageID = slackTSFromTime(start.Add(-time.Hour))
			}
			err := deliverCoalescedBatch(cfg, "C1", []pendingChannelInbound{p})
			if err == nil {
				t.Fatal("the first copy was vouched for")
			}
			cfg.coalescer.charge("C1", p, err)
			now = now.Add(2 * time.Second)
			if tc.during == "" {
				cfg.coalescer.markDeleted("C1", line)
			}
			for now.Sub(start) < 8*time.Minute {
				now = now.Add(20 * time.Second)
				r.tick(false)
			}
			e := r.state.Entries["C1|"+line]
			if notices < tc.posts || e.DeliveredAt.IsZero() != tc.lost || e.DeadLetteredAt.IsZero() == tc.lost {
				t.Errorf("the notice went out %d times, arrived=%t, given up=%t; want it %d times at least, lost=%t",
					notices, !e.DeliveredAt.IsZero(), !e.DeadLetteredAt.IsZero(), tc.posts, tc.lost)
			}
		})
	}
}

// The other looks go by the same rule: as long as the notice will be posted, the
// old text does not end the line. Where no post follows any more, because gc's
// answer to the old copy is still out or is never coming, the old text shows that
// the line had arrived before its sender deleted it.
func TestTheOldTextOfADeletedLineEndsItOnlyWhenNoPostFollows(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	line := slackTSFromTime(start)
	for name, tc := range map[string]struct {
		change func(e *inboundRecoveryEntry)
		shows  string
		ends   bool
	}{
		"given up, a replay posts the notice": {func(e *inboundRecoveryEntry) { e.DeadLetteredAt = start }, "a line", false},
		"given up, and the notice is there":   {func(e *inboundRecoveryEntry) { e.DeadLetteredAt = start }, deletedBySenderNotice, true},
		"gc's answer to the old copy is out": {func(e *inboundRecoveryEntry) {
			e.PendingReceipt, e.PendingReceiptID = true, "r1"
		}, "a line", true},
		"gc's last word was unclear": {func(e *inboundRecoveryEntry) { e.UncertainSince = start }, "a line", true},
		"given up, to be verified by hand": {func(e *inboundRecoveryEntry) {
			e.DeadLetteredAt, e.ReplayBlockedReason = start, "verify by hand: delivery proof unavailable"
		}, "a line", true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := twoSessionRoom(t, func(string) map[string]string { return map[string]string{line: tc.shows} })
			r := cfg.inboundRecovery
			r.now = func() time.Time { return start.Add(time.Minute) }
			msg := testPending("C1", line, "a line").inbound
			e := inboundRecoveryEntry{Inbound: msg, HeldAt: start, TargetSessions: []string{"s1"}}
			e.submitted(captureRecoverySubmission(msg))
			tc.change(&e)
			r.state.Entries[recoveryKey(msg)] = e
			r.redact("C1", line)
			observeOnce(t, cfg, r.now())
			if got := !r.state.Entries[recoveryKey(msg)].DeliveredAt.IsZero(); got != tc.ends {
				t.Errorf("the line ended as arrived = %t, want %t", got, tc.ends)
			}
		})
	}
}

// An outage ends with an answer of gc, whatever gc says and whichever line it
// says it of. When gc is gone again right after it, that is another outage: the
// operator hears of it at its second failure, and its first pause is the short
// one again. The lines that waited behind the answered one used to go on with
// the old count and the old mail, and an answer that did not land the line did
// not end the outage at all (gp-xfnj3).
func TestAnAnswerOfGCEndsTheOutageForTheWholeBatch(t *testing.T) {
	const window = 8 * time.Second
	for name, tc := range map[string]struct {
		answer error
		alone  bool // the answered line was the only one, and another comes later
		plain  bool // it goes out as every batch does, not alone after a refusal
	}{
		"gc delivers the line before":                       {answer: nil},
		"gc takes the line before and does not land it":     {answer: &unvouchedDeliveryError{receipt: recoveryReceipt("r1", "s1", false)}},
		"gc refuses the line before":                        {answer: permanent422()},
		"gc delivers the only line":                         {answer: nil, alone: true},
		"gc takes the only line and does not land it":       {answer: &unvouchedDeliveryError{receipt: recoveryReceipt("r1", "s1", false)}, alone: true},
		"gc refuses the only line and nothing is behind it": {answer: permanent422(), alone: true},
		"gc takes a plain batch and does not land it":       {answer: &unvouchedDeliveryError{receipt: recoveryReceipt("r1", "s1", false)}, alone: true, plain: true},
		"gc refuses a plain batch":                          {answer: permanent422(), alone: true, plain: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newInboundCoalescer(window, nil)
			c.recovery, _ = round2Recovery(t)
			c.recovery.coalescer = c
			c.deadLetter = func(string, []pendingChannelInbound, error) bool { return true }
			mails := make(chan string, 20)
			c.stalled = func(_ string, _ int, oldest string) error { mails <- oldest; return nil }
			told := func(due int) (oldest []string) {
				for {
					wait := 50 * time.Millisecond // for one too many
					if len(oldest) < due {
						wait = 10 * time.Second
					}
					select {
					case ts := <-mails:
						oldest = append(oldest, ts)
					case <-time.After(wait):
						return oldest
					}
				}
			}
			t.Cleanup(func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.disarmLocked("C1")
			})
			bot := func(ts string) pendingChannelInbound { // a person's line shortens the pause
				p := testPending("C1", ts, "a line")
				p.inbound.Actor.IsBot = true
				return p
			}
			// The first line was in a batch that gc refused, so it goes out alone.
			first, second := bot("100.000001"), bot("100.000002")
			first.isolate = !tc.plain
			batch := []pendingChannelInbound{first}
			if !tc.alone {
				batch = append(batch, second)
			}
			up := false
			c.deliver = func(_ string, lines []pendingChannelInbound) error {
				if up && lines[0].inbound.ProviderMessageID == "100.000001" {
					return tc.answer
				}
				return errGCDown
			}
			flush := func() {
				t.Helper()
				c.mu.Lock()
				lines := c.detachLocked("C1")
				c.mu.Unlock()
				defer c.endDelivery()
				c.post("C1", lines)
			}
			c.restore("C1", batch)
			for range 6 {
				flush()
			}
			if got := told(1); len(got) != 1 {
				t.Fatalf("mails in the first outage = %q, want one", got)
			}
			up = true
			flush()
			if tc.alone {
				c.restore("C1", []pendingChannelInbound{second})
				flush()
			}
			c.mu.Lock()
			failures, pause := c.transientFailures["C1"], time.Until(c.due["C1"])
			c.mu.Unlock()
			if failures != 1 || pause > window {
				t.Errorf("after the first failure of the second outage: %d failures, next try in %s, want 1 and %s", failures, pause, window)
			}
			if got := told(0); len(got) != 0 {
				t.Errorf("mails after the first failure of the second outage = %q, want none", got)
			}
			flush()
			if got := told(1); !reflect.DeepEqual(got, []string{"100.000002"}) {
				t.Errorf("mails after the second failure of the second outage = %q, want one, of the line that waits", got)
			}
		})
	}
}

// A hold notice whose mail did not go waits for the next try. The loss mail makes
// it old news, as an outcome does (gp-xfnj3).
func TestAHoldNoticeThatWaitsEndsWithTheLoss(t *testing.T) {
	r, now := round2Recovery(t)
	ts := slackTSFromTime(*now)
	alerts, losses := pendingHoldAlerts(t, ts)
	r.deadLetterAlerts = alerts
	r.recordNotice = func(string, holdNoticeReport) error { return context10s }
	round2Hold(t, r, ts)
	for i := 0; i < 32; i++ {
		*now = now.Add(time.Minute)
		r.tick(false)
	}
	alerts.wait()
	if losses.Load() != 1 {
		t.Fatalf("%d loss mails, want one", losses.Load())
	}
	var phases []string
	r.recordNotice = func(_ string, report holdNoticeReport) error {
		phases = append(phases, report.Phase)
		return nil
	}
	*now = now.Add(20 * time.Minute)
	r.updateNotices()
	if len(phases) != 0 {
		t.Errorf("notices after the loss mail = %q, want none", phases)
	}
	if left := len(r.state.Notices["C1"].Reports); left != 0 {
		t.Errorf("%d notices still wait", left)
	}
	// The next hold of the channel is news again.
	round2Hold(t, r, slackTSFromTime(*now))
	*now = now.Add(2 * time.Minute)
	r.updateNotices()
	if !reflect.DeepEqual(phases, []string{"held"}) {
		t.Errorf("notices of the next hold = %q, want one", phases)
	}
}

// A stall mail speaks for the lines that waited then. A line that gc holds later,
// while those are still held, was in no mail: it gets the hold notice, once
// (gp-xfnj3).
func TestALineThatJoinsAToldHoldGetsItsNotice(t *testing.T) {
	told := &stallRun{}
	told.told.Store(true)
	for name, room := range map[string]bool{"operator mail alone": false, "with a notice in the room": true} {
		t.Run(name, func(t *testing.T) {
			r, now := round2Recovery(t)
			var reports []holdNoticeReport
			r.recordNotice = func(_ string, report holdNoticeReport) error {
				reports = append(reports, report)
				return nil
			}
			if room {
				r.notice = func(string, string, string, string) (string, error) { return "900.000001", nil }
			}
			hold := func(run *stallRun) string {
				t.Helper()
				p := testPending("C1", slackTSFromTime(*now), "a line")
				p.stall = run
				if err := r.hold(p, recoveryReceipt("original", "s1", false), false); err != nil {
					t.Fatal(err)
				}
				return p.inbound.ProviderMessageID
			}
			pass := func(d time.Duration) {
				*now = now.Add(d)
				r.updateNotices()
			}
			first := hold(told)
			pass(2 * time.Minute)
			if len(reports) != 0 {
				t.Fatalf("notices of a line that a stall mail spoke for = %+v, want none", reports)
			}
			joined := hold(nil)
			pass(30 * time.Second)
			if len(reports) != 0 {
				t.Fatalf("notices half a minute after the second line came = %+v, want none yet", reports)
			}
			// The state file carries what was told over a restart.
			raw, err := json.Marshal(r.state)
			if err != nil {
				t.Fatal(err)
			}
			r.state = inboundRecoveryState{}
			if err := json.Unmarshal(raw, &r.state); err != nil {
				t.Fatal(err)
			}
			pass(time.Minute)
			if len(reports) != 1 || reports[0].Phase != "held" || reports[0].MessageTS != joined {
				t.Fatalf("notices once the second line is held for a minute = %+v, want one, of %s", reports, joined)
			}
			hold(nil)
			pass(2 * time.Minute)
			if len(reports) != 1 {
				t.Errorf("notices after a third line = %+v, want no other one", reports)
			}
			for _, ts := range []string{first, joined} {
				if _, err := r.acknowledge("C1", ts); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// gc says "no route" and names the session it could not reach. The first copy
// can still have landed there: the look at the transcripts goes on, as after a
// "no route" that names nobody (gp-xfnj3).
func TestANamedNoRouteDoesNotEndTheLook(t *testing.T) {
	for _, tc := range []struct {
		name    string
		known   []string
		named   string
		has     []string
		arrived bool
		atOnce  bool // the copy is there before gc's first answer
		reacts  bool // the first session that has it reacts to it
		closed  bool // after its mail the loss is closed by the named session, the only one that anybody knows of
	}{
		{name: "the session has it a minute later", known: []string{"s1"}, named: "s1", has: []string{"s1"}, arrived: true},
		{name: "no session has it", known: []string{"s1"}, named: "s1"},
		{name: "one of two sessions has it", known: []string{"s1", "s2"}, named: "s1", has: []string{"s1"}},
		{name: "one of two sessions has it and reacts", known: []string{"s1", "s2"}, named: "s1", has: []string{"s1"}, reacts: true},
		{name: "a session outside the list was named", known: []string{"s1"}, named: "s2", has: []string{"s1"}},
		{name: "a session outside the list was named, and the other one has it at once", known: []string{"s1"}, named: "s2", has: []string{"s1"}, atOnce: true},
		{name: "no session is known", named: "s1", has: []string{"s1"}, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			line, now := slackTSFromTime(start), start.Add(20*time.Second)
			shownAfter := time.Minute
			if tc.atOnce {
				shownAfter = time.Second
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				session, ok := strings.CutSuffix(req.URL.Path, "/transcript")
				if !ok {
					io.WriteString(w, `{"target_session_id":"`+tc.named+`","delivery":{"receipt_id":"r1","status":"no_route"}}`)
					return
				}
				session = session[strings.LastIndex(session, "/")+1:]
				messages := []json.RawMessage{}
				if slices.Contains(tc.has, session) && now.Sub(start) >= shownAfter {
					messages = append(messages, fakeUserEntry("conversation-1", "u1", start.Add(shownAfter), channelReminder(extmsgEnvelopeShort, "C1", "a line", line, "")))
				}
				json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "messages": messages})
			}))
			defer srv.Close()
			cfg := recoveryTestConfig(t, srv.URL)
			knowSessions(t, cfg, "C1", tc.known...)
			r := cfg.inboundRecovery
			r.now = func() time.Time { return now }
			r.path, r.recordNotice = "", nil // no state file and no mail: the walk is long enough
			alerts, mails := pendingHoldAlerts(t, line)
			r.deadLetterAlerts = alerts
			if err := r.hold(testPending("C1", line, "a line"), deliveryReceipt{}, true); err != nil {
				t.Fatal(err)
			}
			for now.Sub(start) < 32*time.Minute {
				now = now.Add(20 * time.Second)
				r.tick(false)
				if tc.reacts && now.Sub(start) == 2*time.Minute {
					cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: line, SessionID: tc.has[0], Emoji: "eyes", Timestamp: now})
				}
			}
			alerts.wait()
			ended := func() bool { return !r.state.Entries["C1|"+line].DeliveredAt.IsZero() }
			if ended() != tc.arrived || (mails.Load() == 0) != tc.arrived {
				t.Errorf("arrived=%t with %d loss mails, want arrived=%t", ended(), mails.Load(), tc.arrived)
			}
			observeOnce(t, cfg, now)
			if want := tc.arrived || tc.closed; ended() != want {
				t.Errorf("after a pass of the observer the line ended as arrived = %t, want %t", ended(), want)
			}
		})
	}
}

// A line that went into gc's queue for two sessions and was given up counts its
// sessions one by one: each one's reaction stands for that session, and the line
// ends with the last of them.
func TestALineGivenUpByItsHandOffCountsEachReaction(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAndDeliveredAnswer("ir-room", 90))
	rig.send()
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	rig.cfg.inboundRecovery.tick(false)
	rig.cfg.inboundRecovery.deadLetterAlerts.wait()
	entry := func() inboundRecoveryEntry {
		return rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
	}
	if e := entry(); e.QueuedHandoff == nil || e.DeadLetteredAt.IsZero() {
		t.Fatalf("the line was not given up as a hand-off: %+v", e)
	}
	for i, session := range []string{"s1", "s2"} {
		rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: rig.ts, SessionID: session, Emoji: "eyes"})
		if got, want := !entry().DeliveredAt.IsZero(), i == 1; got != want {
			t.Fatalf("after the reaction of %s the line ended as arrived = %t, want %t", session, got, want)
		}
	}
}

// When a delivery takes longer than 15 seconds, gc answers "pending" with the one
// session that the channel is bound to, and lists nobody. The line is for the
// channel's other sessions too: the copy of the named one must not end it before
// gc has said what became of the others.
func TestTheSessionThatASlowAnswerNamesDoesNotEndTheLineForTheOthers(t *testing.T) {
	const slow = `{"receipt_id":"ir-room","status":"pending"},"target_session_id":"s1"`
	for name, tc := range map[string]struct {
		known []string
		open  bool // the line waits for gc's conclusion
		never bool // which does not come
		fails bool // and says that nobody got it, as do the answers after it
	}{
		"a channel with two sessions":             {[]string{"s1", "s2"}, true, false, false},
		"a channel with two, and gc says no more": {[]string{"s1", "s2"}, true, true, false},
		"a channel with two, and gc gives up":     {[]string{"s1", "s2"}, true, false, true},
		"a channel with one":                      {[]string{"s1"}, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, slow, tc.known...)
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
			rig.send()
			rig.walk(0, 30*time.Second, 5*time.Second)
			if open := rig.entry().DeliveredAt.IsZero(); open != tc.open {
				t.Fatalf("half a minute after s1 showed the line it is open = %t, want %t", open, tc.open)
			}
			if !tc.open {
				return
			}
			if tc.fails {
				const failed = `{"receipt_id":"ir-room","status":"failed","members":[{"session_id":"s1","status":"failed"},{"session_id":"s2","status":"failed"}]}`
				rig.conclude("concluded", failed)
				rig.mu.Lock()
				rig.answer = failed
				rig.mu.Unlock()
				rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: rig.ts, SessionID: "s1", Emoji: "eyes"})
			}
			if tc.never || tc.fails {
				rig.walk(time.Minute, 40*time.Minute, time.Minute)
				rig.cfg.inboundRecovery.deadLetterAlerts.wait()
				if e := rig.entry(); !e.DeliveredAt.IsZero() || rig.lossMails.Load() != 1 {
					t.Errorf("delivered at %s with %d loss mails, want it given up with one: s2 never showed it", e.DeliveredAt, rig.lossMails.Load())
				}
				return
			}
			rig.conclude("concluded", `{"receipt_id":"ir-room","status":"partial","members":[`+quickMember("s1", "delivered", 90)+`,{"session_id":"s2","status":"failed"}]}`)
			rig.walk(35*time.Second, 2*time.Minute, 5*time.Second)
			if copies := len(rig.direct["s2"]); copies != 1 || rig.postCount() != 1 {
				t.Errorf("s2 got %d copies and the channel %d posts, want one each", copies, rig.postCount())
			}
		})
	}
}

// At the end of the hold the adapter looks for the line once more. A copy that
// went to one session by itself has to be in that one alone, also when gc's answer
// lists the room's others. A line of the channel has to be in every session that
// gc's conclusion lists, and without a conclusion in every one known of the channel.
func TestTheLastLookAsksEverySessionTheLineWasFor(t *testing.T) {
	both := []deliveryReceiptMember{{SessionID: "s1", Status: "failed"}, {SessionID: "s2", Status: "failed"}}
	for name, tc := range map[string]struct {
		alias   string
		state   receiptPollState
		members []deliveryReceiptMember
		want    []string
	}{
		"a direct copy":                             {"s2", receiptPollConcluded, both, []string{"s2"}},
		"a conclusion lists two of three":           {"", receiptPollConcluded, both, []string{"s1", "s2"}},
		"no conclusion, and nobody is listed":       {"", receiptPollPending, nil, []string{"s1", "s2", "s3"}},
		"no conclusion, and one of three is listed": {"", receiptPollPending, both[:1], []string{"s1", "s2", "s3"}},
		"no conclusion, and a new one is listed":    {"", receiptPollPending, []deliveryReceiptMember{{SessionID: "s4", Status: "pending"}}, []string{"s1", "s4", "s2", "s3"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, now := round2Recovery(t)
			r.gated = true
			r.knownSessions = func(string) []string { return []string{"s1", "s2", "s3"} }
			r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
				return tc.state, deliveryReceipt{present: true, id: "r1", status: "failed", postStatus: 200, members: tc.members}, nil
			}
			var asked []string
			r.verifyProof = func(_ context.Context, e inboundRecoveryEntry) *ingestionEvidence {
				asked = e.TargetSessions
				return nil
			}
			msg := testPending("C1", slackTSFromTime(*now), "a line").inbound
			e := inboundRecoveryEntry{Inbound: msg, TargetSessions: []string{"s1"}, HeldAt: *now, PendingSince: *now, PendingReceipt: true, PendingReceiptID: "r1", OriginalReceiptID: "r0", Attempts: 1}
			key := recoveryKey(msg)
			if tc.alias != "" {
				key += "|alias:" + tc.alias
				e.RoomRetry, e.AliasSessionID, e.AliasBody, e.TargetSessions = true, tc.alias, "a line", []string{tc.alias}
			}
			r.state.Entries[key] = e
			*now = now.Add(r.bound)
			r.tick(false)
			if !reflect.DeepEqual(asked, tc.want) {
				t.Errorf("sessions that had to show the line = %q, want %q", asked, tc.want)
			}
		})
	}
}
