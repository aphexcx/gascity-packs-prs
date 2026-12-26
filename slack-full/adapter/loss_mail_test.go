package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A hold notice nobody could send waits in a queue. When the mail command works
// again, only what is still news is sent (gp-57rt3): it used to send every
// notice of the day, one after the other, for lines that were long over.
func TestAHoldNoticeThatWaitedTooLongIsNotSent(t *testing.T) {
	for _, tc := range []struct {
		name         string
		written      time.Duration // before the hold
		over         bool          // the line's outcome is known
		answered     bool
		mailWorksIn  time.Duration
		wantedPhases []string
	}{
		{name: "the hold is news", mailWorksIn: 10 * time.Minute, wantedPhases: []string{"held"}},
		{name: "the hold is over", over: true, mailWorksIn: time.Hour, wantedPhases: []string{"outcome"}},
		{name: "a day later", over: true, mailWorksIn: 24 * time.Hour},
		{name: "a line that was old before", written: 3 * time.Hour, mailWorksIn: 10 * time.Minute},
		{name: "a line that was answered", answered: true, mailWorksIn: 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, now := round2Recovery(t)
			ts := slackTSFromTime(now.Add(-tc.written))
			r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) { return deliveryReceipt{}, errGCDown }
			r.recordNotice = func(string, holdNoticeReport) error { return context10s }
			round2Hold(t, r, ts)
			*now = now.Add(time.Minute)
			r.updateNotices()
			if tc.over {
				if _, err := r.acknowledge("C1", ts); err != nil {
					t.Fatal(err)
				}
				r.updateNotices()
			}
			var phases []string
			r.recordNotice = func(_ string, report holdNoticeReport) error {
				phases = append(phases, report.Phase)
				return nil
			}
			r.answered = func(msg externalInboundMessage, sessions []string) bool {
				return tc.answered && msg.ProviderMessageID == ts && reflect.DeepEqual(sessions, []string{"s1"})
			}
			*now = now.Add(tc.mailWorksIn)
			r.updateNotices()
			r.updateNotices()
			if !reflect.DeepEqual(phases, tc.wantedPhases) {
				t.Errorf("notices sent = %q, want %q", phases, tc.wantedPhases)
			}
			if left := len(r.state.Notices["C1"].Reports); left != 0 {
				t.Errorf("%d notices still wait", left)
			}
		})
	}
}

var context10s = errors.New("context deadline exceeded")

// One line gives one mail for each change of its state: held, then lost. The
// outcome of a hold that ended in a loss is the loss mail.
func TestALostLineIsMailedOnce(t *testing.T) {
	r, now := round2Recovery(t)
	ts := slackTSFromTime(*now)
	alerts, losses := pendingHoldAlerts(t, ts)
	r.deadLetterAlerts = alerts
	var phases []string
	r.recordNotice = func(_ string, report holdNoticeReport) error {
		phases = append(phases, report.Phase)
		return nil
	}
	round2Hold(t, r, ts)
	for i := 0; i < 40; i++ {
		*now = now.Add(time.Minute)
		r.tick(false)
	}
	alerts.wait()
	if !reflect.DeepEqual(phases, []string{"held"}) || losses.Load() != 1 {
		t.Errorf("hold notices = %q and %d loss mails, want one held notice and one loss mail", phases, losses.Load())
	}
}

// Two senders mail the same loss: the one that writes the dead letter and the
// alarm that looks for losses nobody was told about. The first can be accepted
// without its answer coming back, so both use one key.
func TestBothSendersOfALossMailUseOneKey(t *testing.T) {
	for _, replies := range []bool{false, true} {
		t.Run(fmt.Sprintf("replies=%t", replies), func(t *testing.T) {
			f := newAlarmFixture(t, false)
			e := f.add("C1", "100.1")
			if replies {
				e.Inbound.ReplyToMessageID = "99.1"
				e.Inbound.ProviderMessageID = "99.1"
				e.Inbound.DedupKey = "slack-thread-99.1-99.5"
			}
			f.mode("local", "lost")
			path := filepath.Join(f.cfg.inboundRecovery.deadDir, safePathComponent("C1")+".jsonl")
			f.cfg.deadLetterAlerts.notify(path, e.Inbound, "gc refused it")
			f.cfg.deadLetterAlerts.wait()
			f.mode("local", "ok")
			f.put("line", e)
			f.pass()
			if got := strings.Fields(f.file("local.mails")); len(got) != 1 {
				t.Errorf("mails in the box = %q, want one", got)
			}
		})
	}
}

// A line that its session plainly answered in Slack raises no loss mail: the
// session reacted to it or replied to it. A post elsewhere in its thread says
// nothing about it, because the session may never have seen the line. Another
// session's answer does not speak for the one that lost its copy.
func TestAnAnsweredLineRaisesNoLossMail(t *testing.T) {
	const line, root = "1799000100.000100", "1799000000.000100"
	reply := func(session, channel, thread string) *ingestionSessionAct {
		return &ingestionSessionAct{Kind: "reply", Source: "session_publish", Channel: channel, ThreadTS: thread, MessageTS: "1799000200.000100", SessionID: session}
	}
	reaction := func(session, ts string) *ingestionSessionAct {
		return &ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: ts, SessionID: session, Emoji: "eyes"}
	}
	for _, tc := range []struct {
		name   string
		act    *ingestionSessionAct
		alias  string   // the lost copy was for this session alone
		known  []string // the channel's sessions
		silent bool
	}{
		{name: "nothing", known: []string{"s1"}},
		{name: "a reaction to it", act: reaction("s1", line), known: []string{"s1"}, silent: true},
		{name: "a reaction to another line", act: reaction("s1", root), known: []string{"s1"}},
		{name: "a reply to it", act: reply("s1", "C1", line), known: []string{"s1"}, silent: true},
		{name: "a reply in another channel", act: reply("s1", "C2", line), known: []string{"s1"}},
		{name: "a post in its thread", act: reply("s1", "C1", root), known: []string{"s1"}},
		{name: "another session's reaction", act: reaction("s1", line), known: []string{"s2"}},
		{name: "a reaction of one of two sessions", act: reaction("s1", line), known: []string{"s1", "s2"}},
		{name: "a reaction while no session is known", act: reaction("s1", line)},
		{name: "the room's reaction to a lost alias copy", act: reaction("s1", line), known: []string{"s1"}, alias: "s2"},
		{name: "its own reaction to a lost alias copy", act: reaction("s2", line), known: []string{"s1"}, alias: "s2", silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := recoveryTestConfig(t, "http://unused.invalid")
			r := cfg.inboundRecovery
			knowSessions(t, cfg, "C1", tc.known...)
			if tc.act != nil {
				cfg.inboundJournal.recordSessionAct(*tc.act)
			}
			r.findPosted = nil
			now := time.Unix(1799000300, 0)
			r.now = func() time.Time { return now }
			alerts, mails := pendingHoldAlerts(t, line)
			r.deadLetterAlerts = alerts
			p := testPending("C1", line, "a line")
			p.inbound.ReplyToMessageID = root
			e := inboundRecoveryEntry{Inbound: p.inbound, HeldAt: now, AliasSessionID: tc.alias, Reason: "unvouched delivery held for 30m0s"}
			r.retire("line", e)
			alerts.wait()
			alarmed := len(r.deadLetterAlarmSet(now))
			if want := map[bool]int{true: 0, false: 1}[tc.silent]; int(mails.Load()) != want || alarmed != want {
				t.Errorf("%d loss mails and %d alarms, want %d each", mails.Load(), alarmed, want)
			}
			if got := r.counts()["C1"].Dead; got != 1 {
				t.Errorf("dead letters in the status = %d, want 1: it stays on record", got)
			}
		})
	}
}

// knowSessions records an earlier delivery of a channel, which names its
// sessions.
func knowSessions(t *testing.T, cfg config, channel string, sessions ...string) {
	t.Helper()
	if len(sessions) == 0 {
		return
	}
	if err := cfg.inboundJournal.append(inboundJournalRecord{Phase: "accepted", Status: "delivered", Channel: channel, MessageTS: "1798999000.000100", ProofKind: "extmsg", TargetSessions: sessions}); err != nil {
		t.Fatal(err)
	}
}

// The alarm goes on trying to mail a loss until the line is twelve hours old.
// Unread replies of a thread have no time of their own, so their alarm keeps
// the row's day.
func TestTheLossAlarmEndsWithTheLinesAge(t *testing.T) {
	r, now := round2Recovery(t)
	add := func(age time.Duration, mutate func(*externalInboundMessage)) string {
		msg := testPending("C1", slackTSFromTime(now.Add(-age)), "a line").inbound
		if mutate != nil {
			mutate(&msg)
		}
		r.state.Entries[recoveryKey(msg)] = inboundRecoveryEntry{Inbound: msg, HeldAt: now.Add(-time.Hour), DeadLetteredAt: now.Add(-time.Hour)}
		return recoveryKey(msg)
	}
	young, old := add(11*time.Hour, nil), add(13*time.Hour, nil)
	replies := add(72*time.Hour, func(msg *externalInboundMessage) {
		msg.ReplyToMessageID = msg.ProviderMessageID
		msg.DedupKey = "slack-thread-" + msg.ProviderMessageID + "-" + slackTSFromTime(now.Add(-time.Hour))
	})
	set := r.deadLetterAlarmSet(*now)
	for key, want := range map[string]bool{young: true, old: false, replies: true} {
		if _, got := set[key]; got != want {
			t.Errorf("alarm for %s = %t, want %t", key, got, want)
		}
	}
}

// gc can deliver a line after the adapter's post ran out of time. It then
// answers the next post with "no route", or not at all, and names no session.
// The adapter used to try for half an hour, hold every newer line back and call
// the line lost. Now it looks into the transcripts of the channel's sessions:
// when gc says "no route", and before it gives the line up. All of them must
// have the line, or one session's copy would hide another one's loss.
func TestALineTheSessionHasIsNotGivenUp(t *testing.T) {
	for _, tc := range []struct {
		name    string
		known   []string
		has     string        // the session whose transcript shows the line
		copyAge time.Duration // the copy that landed was a later try, with its mark
		noRoute bool
		newerGC bool          // it answers with the receipt of the post that landed
		settled time.Duration // 0 = lost
		// the transcript has gc's long labels, as before envelope_format
		longLabels bool
	}{
		{name: "gc says that the first post landed", known: []string{"s1"}, has: "s1", newerGC: true, settled: time.Minute},
		{name: "no route, and the session has it", known: []string{"s1"}, has: "s1", noRoute: true, settled: time.Minute},
		{name: "no answer, and the session has it", known: []string{"s1"}, has: "s1", settled: 31 * time.Minute},
		{name: "the session has a late copy", known: []string{"s1"}, has: "s1", copyAge: 12 * time.Minute, settled: 31 * time.Minute},
		{name: "the session has a late copy under the long labels", known: []string{"s1"}, has: "s1", copyAge: 12 * time.Minute, settled: 31 * time.Minute, longLabels: true},
		{name: "no route, and the session does not have it", known: []string{"s1"}, noRoute: true},
		{name: "one of two sessions has it", known: []string{"s1", "s2"}, has: "s2", noRoute: true},
		{name: "no session is known", has: "s1", noRoute: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			root, line, newer := slackTSFromTime(start.Add(-time.Hour)), slackTSFromTime(start), slackTSFromTime(start.Add(time.Second))
			now := start.Add(20 * time.Second)
			var newerAt time.Duration
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if session, ok := strings.CutSuffix(req.URL.Path, "/transcript"); ok {
					session = path.Base(session)
					messages := []any{}
					if session == tc.has && now.Sub(start) > tc.copyAge {
						text := channelReminder(extmsgEnvelope{short: !tc.longLabels}, "D1", markLateLine(line, "a line", start.Add(tc.copyAge)), line, root)
						messages = append(messages, map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1",
							"timestamp": start.Add(tc.copyAge + 5*time.Second), "message": map[string]any{"role": "user", "content": text}})
					}
					json.NewEncoder(w).Encode(map[string]any{"id": session, "format": "raw", "messages": messages})
					return
				}
				body, _ := io.ReadAll(req.Body)
				switch {
				case strings.Contains(string(body), newer):
					if newerAt == 0 {
						newerAt = now.Sub(start)
					}
					fmt.Fprint(w, `{"delivery":{"receipt_id":"r9","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}}`)
				case tc.noRoute:
					fmt.Fprint(w, `{"delivery":{"receipt_id":"r1","status":"no_route"}}`)
				case tc.newerGC:
					fmt.Fprint(w, `{"delivery":{"receipt_id":"r0","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}}`)
				default:
					http.Error(w, "too slow", http.StatusGatewayTimeout)
				}
			}))
			defer srv.Close()
			cfg := recoveryTestConfig(t, srv.URL)
			knowSessions(t, cfg, "D1", tc.known...)
			r := cfg.inboundRecovery
			r.now = func() time.Time { return now }
			alerts, mails := pendingHoldAlerts(t, line)
			r.deadLetterAlerts = alerts
			for _, ts := range []string{line, newer} {
				p := testPending("D1", ts, "a line")
				p.inbound.ReplyToMessageID = root
				if err := r.hold(p, deliveryReceipt{}, true); err != nil {
					t.Fatal(err)
				}
			}
			for now.Sub(start) < 32*time.Minute {
				now = now.Add(5 * time.Second)
				r.tick(false)
			}
			alerts.wait()
			e := r.state.Entries["D1|"+line]
			if lost := tc.settled == 0; lost != e.DeliveredAt.IsZero() || lost != (mails.Load() == 1) {
				t.Errorf("delivered=%t with %d loss mails, want lost=%t", !e.DeliveredAt.IsZero(), mails.Load(), lost)
			}
			if want := max(tc.settled, map[bool]time.Duration{true: 31 * time.Minute}[tc.settled == 0]); newerAt == 0 || newerAt > want {
				t.Errorf("the newer line went out after %s, want within %s", newerAt, want)
			}
		})
	}
}

// A line whose delivery is only unproven may be there. Its mail says so.
func TestAnUnprovenLossSaysThatTheLineMayHaveArrived(t *testing.T) {
	for reason, want := range map[string]bool{
		"verify by hand: delivery proof unavailable": true,
		queuedUnseenReason:                           true,
		roomMemberBoundReason:                        true,
		"422 Unprocessable Entity":                   false,
	} {
		var body string
		alerts := newDeadLetterAlerts(t.TempDir())
		alerts.send = func(_, got string) (operatorMailReceipt, error) {
			body = got
			return operatorMailReceipt{ID: "mail"}, nil
		}
		alerts.notify("dead/C1.jsonl", testPending("C1", "100.1", "a line").inbound, reason)
		alerts.wait()
		if got := strings.Contains(body, "may have arrived"); got != want {
			t.Errorf("reason %q: the mail says that the line may have arrived = %t, want %t", reason, got, want)
		}
	}
}
