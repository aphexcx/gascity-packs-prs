package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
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
			r.answered = func(channel, line string) bool { return tc.answered && channel == "C1" && line == ts }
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

// A line that was plainly answered in Slack raises no loss mail: a session
// reacted to it or replied to it. A post elsewhere in its thread says nothing
// about it, because the session may never have seen the line.
func TestAnAnsweredLineRaisesNoLossMail(t *testing.T) {
	const line, root = "1799000100.000100", "1799000000.000100"
	reply := func(channel, thread, ts string) ingestionSessionAct {
		return ingestionSessionAct{Kind: "reply", Source: "session_publish", Channel: channel, ThreadTS: thread, MessageTS: ts, SessionID: "s1"}
	}
	reaction := func(ts string) ingestionSessionAct {
		return ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: ts, SessionID: "s1", Emoji: "eyes"}
	}
	for _, tc := range []struct {
		name   string
		act    *ingestionSessionAct
		silent bool
	}{
		{name: "nothing"},
		{name: "a reaction to it", act: ptrTo(reaction(line)), silent: true},
		{name: "a reaction to another line", act: ptrTo(reaction(root))},
		{name: "a reply to it", act: ptrTo(reply("C1", line, "1799000200.000100")), silent: true},
		{name: "a reply in another channel", act: ptrTo(reply("C2", line, "1799000200.000100"))},
		{name: "a post in its thread", act: ptrTo(reply("C1", root, "1799000200.000100"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := recoveryTestConfig(t, "http://unused.invalid")
			if tc.act != nil {
				cfg.inboundJournal.recordSessionAct(*tc.act)
			}
			r := cfg.inboundRecovery
			now := time.Unix(1799000300, 0)
			r.now = func() time.Time { return now }
			alerts, mails := pendingHoldAlerts(t, line)
			alerts.recovery = r
			p := testPending("C1", line, "a line")
			p.inbound.ReplyToMessageID = root
			alerts.notify("dead/C1.jsonl", p.inbound, "gc refused it")
			alerts.wait()
			r.state.Entries[recoveryKey(p.inbound)] = inboundRecoveryEntry{Inbound: p.inbound, HeldAt: now, DeadLetteredAt: now}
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

func ptrTo[T any](v T) *T { return &v }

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

// gc can deliver a line after the adapter's post ran out of time. The adapter
// then does not know the session, and it used to call the line lost, also when
// the session had answered in its thread. Before it gives such a line up, it
// looks into the transcript of every session that posted there since.
func TestALineTheSessionHasIsNotGivenUp(t *testing.T) {
	for _, tc := range []struct {
		name          string
		landed, wrote bool
		copyAge       time.Duration // a later try landed, with its mark
		lost          bool
	}{
		{name: "the session has it and wrote in the thread", landed: true, wrote: true},
		{name: "the session has a late copy", landed: true, wrote: true, copyAge: 12 * time.Minute},
		{name: "the session wrote but does not have it", wrote: true, lost: true},
		{name: "nobody wrote", landed: true, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().UTC().Truncate(time.Second)
			root, line := slackTSFromTime(start.Add(-time.Hour)), slackTSFromTime(start)
			var looks atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if !strings.HasSuffix(req.URL.Path, "/session/s1/transcript") {
					http.Error(w, "too slow", http.StatusGatewayTimeout)
					return
				}
				looks.Add(1)
				messages := []any{}
				if tc.landed {
					text := "<system-reminder>\nNew message in shared conversation slack/D1:\n\n- Example (human): " + markLateLine(line, "a line", start.Add(tc.copyAge)) + "\n\nMessage id: " + line + " (in thread " + root + ")\n\nReply here\n</system-reminder>"
					messages = append(messages, map[string]any{"type": "user", "uuid": "u1", "sessionId": "conversation-1",
						"timestamp": start.Add(tc.copyAge + 5*time.Second), "message": map[string]any{"role": "user", "content": text}})
				}
				json.NewEncoder(w).Encode(map[string]any{"id": "s1", "format": "raw", "messages": messages})
			}))
			defer srv.Close()
			cfg := recoveryTestConfig(t, srv.URL)
			r := cfg.inboundRecovery
			now := start.Add(20 * time.Second)
			r.now = func() time.Time { return now }
			alerts, mails := pendingHoldAlerts(t, line)
			r.deadLetterAlerts = alerts
			p := testPending("D1", line, "a line")
			p.inbound.ReplyToMessageID = root
			if err := r.hold(p, deliveryReceipt{}, true); err != nil {
				t.Fatal(err)
			}
			if tc.wrote {
				cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reply", Source: "session_publish", Channel: "D1",
					ThreadTS: root, MessageTS: slackTSFromTime(start.Add(2 * time.Minute)), SessionID: "s1", Timestamp: start.Add(2 * time.Minute)})
			}
			now = start.Add(31 * time.Minute)
			r.tick(false)
			alerts.wait()
			c := r.counts()["D1"]
			if tc.lost && (c.Dead != 1 || mails.Load() != 1) || !tc.lost && (c != (inboundRecoveryCounts{}) || mails.Load() != 0) {
				t.Errorf("counts = %+v with %d loss mails, want lost=%t", c, mails.Load(), tc.lost)
			}
			if want := map[bool]int32{true: 1, false: 0}[tc.wrote]; looks.Load() != want {
				t.Errorf("%d looks into the transcript, want %d", looks.Load(), want)
			}
		})
	}
}

// A line whose delivery is only unproven may be there. Its mail says so.
func TestAnUnprovenLossSaysThatTheLineMayHaveArrived(t *testing.T) {
	for reason, want := range map[string]bool{
		"verify by hand: delivery proof unavailable": true,
		queuedUnseenReason:                           true,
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
