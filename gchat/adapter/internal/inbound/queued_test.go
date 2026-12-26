package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/wire"
)

// These tests hold the adapter to gc's answer for a seat that cannot take a
// message now: gc keeps it in its own queue for the seat's next session, and
// its receipt concludes as pending with no byte in a terminal. The seat is
// played by its log: what the log shows in text the model saw is in the seat.

const (
	seatSession = "example-session"
	seatName    = "front-desk"
)

// queuedFor is gc's last word on a message it queued for a session.
func queuedFor(sessions ...string) wire.Delivery {
	d := wire.Delivery{Status: "pending", ExpectedBytes: 120 * len(sessions)}
	for _, s := range sessions {
		d.Members = append(d.Members, wire.DeliveryMember{SessionID: s, Status: "pending", ExpectedBytes: 120,
			Error: "queued for the replacement session; do not resend"})
	}
	return d
}

func queuedSetup(t *testing.T) *retryFixture {
	t.Helper()
	rf := retrySetup(t)
	rf.gc.Configure(func(s *fakegc.Server) {
		s.Now = rf.clock.Now
		s.SessionLogs = map[string][]json.RawMessage{seatSession: {}}
		s.Seats = map[string]string{space: seatName}
	})
	return rf
}

// conclude ends the receipt of a change's latest POST with gc's queued answer.
func (rf *retryFixture) conclude(t *testing.T, id string, d wire.Delivery) {
	t.Helper()
	rf.gc.SetReceipt(rf.change(t, id).ReceiptID, wire.ReceiptResponse{State: "concluded", Delivery: d})
	rf.poll(t)
}

// arrive hands the adapter a message whose seat is busy.
func (rf *retryFixture) arrive(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		m := message()
		m.Name = id
		rf.script(wire.Delivery{Status: "pending"})
		handle(t, rf.fixture, event("event-"+id, "message.created", m))
		queued := queuedFor(seatSession)
		if rf.word != "" {
			queued.Members[0].Error = rf.word
		}
		rf.conclude(t, id, queued)
		rf.clock.Add(time.Second)
	}
}

// saying is gc's reminder of a message with this body. gc strips its own tags
// from the body, and from nothing else a sender writes.
func saying(id, body string) string {
	return "<system-reminder>\nNew message in shared conversation gchat/" + space + ":\n\n- Reader (human): [from: Reader <users/456> | external]\n" + untagged(body) + "\n\nMessage id: " + id + " (in thread " + space + "/threads/topic)\n\nTo reply, use the pack's command.\n</system-reminder>"
}

func reminder(id string) string { return saying(id, "hello") }

func untagged(s string) string {
	return strings.NewReplacer("<system-reminder>", "", "</system-reminder>", "").Replace(s)
}

// batch is what gc's prompt hook prints for the messages it kept in its queue.
func batch(items ...string) string {
	out := "Current time: noon\n<system-reminder>\nYou have a deferred reminder that was queued until a safe boundary:\n\n"
	if len(items) > 1 {
		out = fmt.Sprintf("Current time: noon\n<system-reminder>\nYou have %d deferred reminders that were queued until a safe boundary:\n\n", len(items))
	}
	for _, item := range items {
		out += "- [session] " + untagged(item) + "\n"
	}
	return out + "\nHandle them after this turn.\n</system-reminder>\n"
}

// entry is one raw log entry at the seat's present time.
func (rf *retryFixture) entry(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	fields["timestamp"] = rf.clock.Now().UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (rf *retryFixture) log(entries ...json.RawMessage) {
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatSession] = append(s.SessionLogs[seatSession], entries...) })
}

func userTurn(text string) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
}

func working() map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "at work"}}}}
}

// work moves the clock on while the seat writes to its log every minute.
func (rf *retryFixture) work(t *testing.T, d time.Duration) {
	t.Helper()
	for end := rf.clock.Now().Add(d); rf.clock.Now().Before(end); {
		rf.log(rf.entry(t, working()))
		rf.clock.Add(time.Minute)
		rf.poll(t)
	}
}

// (1) A line that comes while the seat is busy is held, and counts as
// delivered once the seat's next turn shows it. It is posted once.
func TestLineToABusySeatIsHeldUntilItsTurnShowsIt(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	if c := rf.change(t, messageName); c.Status != "pending" || rf.l.Unresolved[messageName] != nil {
		t.Fatalf("given up while gc has it queued: %s %q", c.Status, c.Reason)
	}
	rf.clock.Add(5 * time.Minute)
	rf.log(rf.entry(t, userTurn("Deferred reminders:\n- [mail] You have mail\n- [session] "+reminder(messageName)+"\n\nThese were queued until the session went idle.\n")))
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "committed" || c.Reason != "delivered" {
		t.Fatalf("after the turn: %s %q", c.Status, c.Reason)
	}
	if n := rf.l.Counters["turns:"+space]; n != 1 {
		t.Fatalf("turns counted: %d", n)
	}
	rf.work(t, 3*time.Hour)
	if got := postedIDs(rf.fixture); len(got) != 1 {
		t.Fatalf("a line the seat has was posted again: %v", got)
	}
}

// (1) A restart of the adapter, with gc's receipt gone, still finds the line.
func TestQueuedLineSurvivesARestart(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	rf.restart(t)
	rf.gc.EvictReceipt(rf.change(t, messageName).ReceiptID)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "pending" {
		t.Fatalf("after the restart: %s %q", c.Status, c.Reason)
	}
	rf.clock.Add(time.Minute)
	rf.log(rf.entry(t, userTurn(reminder(messageName))))
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "committed" || len(rf.gc.Inbound()) != 1 {
		t.Fatalf("after the turn: %s %q, %d POSTs", c.Status, c.Reason, len(rf.gc.Inbound()))
	}
}

// (1) A handoff puts a new log in the place of the old one. What was read
// before the handoff stays settled, and the rest is found in the new log.
func TestQueuedLinesAreFoundAcrossAHandoff(t *testing.T) {
	rf := queuedSetup(t)
	two := space + "/messages/two"
	rf.arrive(t, messageName, two)
	rf.log(rf.entry(t, userTurn(reminder(messageName))))
	rf.clock.Add(time.Minute)
	rf.poll(t)
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatSession] = nil })
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if a, b := rf.change(t, messageName), rf.change(t, two); a.Status != "committed" || b.Status != "pending" {
		t.Fatalf("at the handoff: %s, %s", a.Status, b.Status)
	}
	rf.log(rf.entry(t, userTurn(reminder(two))))
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, two); c.Status != "committed" || len(rf.gc.Inbound()) != 2 {
		t.Fatalf("in the new session: %s %q, %d POSTs", c.Status, c.Reason, len(rf.gc.Inbound()))
	}
}

// (2) A seat that worked without the line past gc's hour gets it once more,
// with one line that says so. Two such lines keep the room's order.
func TestLostLinesArePostedOnceMoreInOrderAndMarked(t *testing.T) {
	rf := queuedSetup(t)
	two := space + "/messages/two"
	rf.arrive(t, messageName, two)
	rf.work(t, 59*time.Minute)
	if got := postedIDs(rf.fixture); len(got) != 2 {
		t.Fatalf("posted again while gc still refuses a repeat: %v", got)
	}
	rf.work(t, 5*time.Minute)
	got := rf.gc.Inbound()
	if len(got) != 4 || got[2].ProviderMessageID != messageName || got[3].ProviderMessageID != two {
		t.Fatalf("posts: %v", postedIDs(rf.fixture))
	}
	for i, m := range got {
		first, _, _ := strings.Cut(m.Text, "\n")
		marked := strings.Contains(first, "may be a repeat") && strings.Contains(first, "2026-10-22T10:00:00Z")
		if marked != (i >= 2) || strings.Count(m.Text, "may be a repeat") > 1 {
			t.Errorf("post %d opens %q", i, first)
		}
	}
	for _, id := range []string{messageName, two} {
		if c := rf.change(t, id); c.Status != "committed" {
			t.Errorf("%s: %s %q", id, c.Status, c.Reason)
		}
	}
}

// (2) gc keeps a queued line for a day. A seat that is down, or has only just
// come up, is waited for: a second copy would only stand beside the first.
func TestASilentSeatIsWaitedFor(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	for range 6 {
		rf.clock.Add(time.Hour)
		rf.poll(t)
	}
	rf.work(t, 5*time.Minute)
	if got := postedIDs(rf.fixture); len(got) != 1 {
		t.Fatalf("posted again to a seat that was down: %v", got)
	}
	rf.log(rf.entry(t, userTurn(reminder(messageName))))
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "committed" {
		t.Fatalf("when the seat came up: %s %q", c.Status, c.Reason)
	}
}

// (2) A log nobody can read proves nothing: after gc's hour the line goes once
// more, marked. gc also answers an empty log for a session whose log it cannot
// find. While that session runs, it is not a seat to wait for.
func TestAnUnreadableLogEndsInOneMarkedCopy(t *testing.T) {
	for name, set := range map[string]func(*fakegc.Server){
		"the session is gone":     func(s *fakegc.Server) { s.SessionLogs = nil },
		"it runs without its log": func(s *fakegc.Server) { s.Running = map[string]bool{seatSession: true} },
	} {
		t.Run(name, func(t *testing.T) {
			rf := queuedSetup(t)
			rf.gc.Configure(set)
			rf.arrive(t, messageName)
			for range 59 {
				rf.clock.Add(time.Minute)
				rf.poll(t)
			}
			if got := postedIDs(rf.fixture); len(got) != 1 {
				t.Fatalf("posted again inside the hour: %v", got)
			}
			rf.clock.Add(5 * time.Minute)
			rf.poll(t)
			if got := rf.gc.Inbound(); len(got) != 2 || !strings.Contains(got[1].Text, "may be a repeat") {
				t.Fatalf("posts: %v", postedIDs(rf.fixture))
			}
		})
	}
}

// (2) gc answers slowly under load. A log that cannot be read for a moment,
// past gc's hour, is no reason for a second copy; one that stays unreadable is.
func TestAPassingReadFailureIsNoReasonForASecondCopy(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	for range 70 {
		rf.clock.Add(time.Minute)
		rf.poll(t)
	}
	poll := func(minutes int, logs map[string][]json.RawMessage, posts int) {
		t.Helper()
		rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs = logs })
		for range minutes {
			rf.clock.Add(time.Minute)
			rf.poll(t)
		}
		if got := postedIDs(rf.fixture); len(got) != posts {
			t.Fatalf("posts: %v, want %d", got, posts)
		}
	}
	silent := map[string][]json.RawMessage{seatSession: {}}
	poll(9, nil, 1)
	poll(1, silent, 1)
	poll(9, nil, 1)
	poll(3, nil, 2)
}

// An owner who asked for it (never silent) hears that the agent cannot read
// them, as for a line given up before. A line that lands soon says nothing.
func TestAHeldLineDoesNotLeaveAnOwnerInSilence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		minutes int
		lines   int
		word    string // gc's, on where the message is
	}{
		{"the seat is back in two minutes", 2, 0, "queued for the replacement session; do not resend"},
		{"the seat stays away", 10, 1, "queued for the replacement session; do not resend"},
		{"the seat is at work", 10, 0, "waits for the session's next tool call; do not resend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := queuedSetup(t)
			lines := 0
			ns, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "state.json"), Now: rf.clock.Now,
				Post: func(context.Context, neversilent.Message, string) error { lines++; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			rf.opts.NeverSilent = ns
			rf.rebuild(t)
			if err := ns.Track(neversilent.Message{ID: messageName, Conversation: space, Created: rf.clock.Now()}); err != nil {
				t.Fatal(err)
			}
			rf.word = tc.word
			rf.arrive(t, messageName)
			for range tc.minutes {
				rf.clock.Add(time.Minute)
				rf.poll(t)
				if err := ns.Poll(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			rf.log(rf.entry(t, userTurn(reminder(messageName))))
			for range 10 {
				rf.clock.Add(time.Minute)
				rf.poll(t)
				if err := ns.Poll(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if c := rf.change(t, messageName); c.Status != "committed" || lines != tc.lines {
				t.Fatalf("%s, %d lines to the owner, want %d", c.Status, lines, tc.lines)
			}
		})
	}
}

// (1) A line that lands nowhere is dead-lettered once, to the identity's
// agent, with the room, the message and the place of its text.
func TestALineThatNeverLandsIsDeadLetteredOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		posts int
		run   func(*testing.T, *retryFixture)
	}{
		{"the second copy is lost too", 2, func(t *testing.T, rf *retryFixture) {
			rf.script(wire.Delivery{Status: "pending"})
			rf.work(t, 62*time.Minute)
			rf.conclude(t, messageName, queuedFor(seatSession))
			rf.work(t, 62*time.Minute)
		}},
		{"the seat never comes back", 1, func(t *testing.T, rf *retryFixture) {
			for range 25 {
				rf.clock.Add(time.Hour)
				rf.poll(t)
			}
			if c := rf.change(t, messageName); c.Status != "unresolved" {
				t.Fatalf("a day later, with the seat still away: %s", c.Status)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := queuedSetup(t)
			rf.arrive(t, messageName)
			tc.run(t, rf)
			rf.work(t, 2*time.Hour)
			c := rf.change(t, messageName)
			if c.Status != "unresolved" || rf.l.Unresolved[messageName] == nil {
				t.Fatalf("ended: %s %q", c.Status, c.Reason)
			}
			if got := postedIDs(rf.fixture); len(got) != tc.posts {
				t.Fatalf("posts: %v, want %d", got, tc.posts)
			}
			var ended []Raise
			for _, r := range rf.raises.list() {
				if r.Ended {
					ended = append(ended, r)
				}
			}
			if len(ended) != 1 || ended[0].To != "" {
				t.Fatalf("dead letters: %+v", ended)
			}
			for _, want := range []string{space, messageName, "gc gchat read --space " + space, rf.opts.LedgerPath, "gc gchat resolve " + messageName} {
				if !strings.Contains(ended[0].Body, want) {
					t.Errorf("the dead letter lacks %q:\n%s", want, ended[0].Body)
				}
			}
		})
	}
}

// (3) The mail about a waiting line goes to the seat that owns the room, one
// for all the lines queued there, and to the identity's agent when there is
// no such seat.
func TestWaitingMailGoesToTheRoomsSeat(t *testing.T) {
	for _, tc := range []struct {
		name, seat, to string
	}{{"a seat of its own", seatName, seatName}, {"no seat", "", ""}, {"the identity's agent", "mayor", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			rf := queuedSetup(t)
			rf.gc.Configure(func(s *fakegc.Server) { s.Seats[space] = tc.seat })
			rf.arrive(t, messageName, space+"/messages/two", space+"/messages/three")
			for range 20 {
				rf.clock.Add(time.Minute)
				rf.poll(t)
			}
			got := rf.raises.list()
			if len(got) != 1 {
				t.Fatalf("mails for one room's wait: %d", len(got))
			}
			if got[0].To != tc.to || got[0].Ended || got[0].Message != messageName || !strings.Contains(got[0].Body, "2 later messages") {
				t.Fatalf("to %q, ended %v:\n%s", got[0].To, got[0].Ended, got[0].Body)
			}
		})
	}
}

// (3) A line gc keeps refusing is mailed to the room's seat too. Its end at
// the 24-hour bound is then news to the identity's agent, who had no mail.
func TestARetriedLinesEndReachesTheIdentitysAgent(t *testing.T) {
	rf := queuedSetup(t)
	rf.script(repeat(2000, failedWith(draftDeferred))...)
	handle(t, rf.fixture, event("refused", "message.created", message()))
	for range 30 {
		rf.clock.Add(time.Hour)
		rf.poll(t)
	}
	got := rf.raises.list()
	if len(got) != 2 || got[0].To != seatName || got[0].Ended || got[1].To != "" || !got[1].Ended {
		for _, r := range got {
			t.Logf("to %q ended %v", r.To, r.Ended)
		}
		t.Fatalf("mails: %d", len(got))
	}
}

// (3) A seat that takes no mail costs nobody the news, and nobody is told that
// the seat had it: the identity's agent gets the mail in the same pass.
func TestAMailTheSeatCannotTakeGoesToTheIdentitysAgent(t *testing.T) {
	rf := queuedSetup(t)
	raises := &raiseLog{}
	rf.opts.Raise = func(ctx context.Context, r Raise) error {
		if err := raises.raise(ctx, r); err != nil || r.To == "" {
			return err
		}
		return RaiseFailure("mail_exit")
	}
	rf.rebuild(t)
	rf.arrive(t, messageName)
	rf.clock.Add(3 * time.Minute)
	rf.poll(t)
	got := raises.list()
	if len(got) != 2 || got[0].To != seatName || got[1].To != "" || got[0].DedupKey() == got[1].DedupKey() {
		t.Fatalf("mails: %+v", got)
	}
	if c := rf.change(t, messageName); c.Raised.IsZero() || c.RaisedTo != "" {
		t.Fatalf("recorded: raised %s to %q", c.Raised, c.RaisedTo)
	}
	// It had the waiting mail, so its end at the bound is no news to it.
	if strings.Contains(got[1].Body, "one mail goes to") {
		t.Fatalf("the agent is told of a mail to itself:\n%s", got[1].Body)
	}
}

// A look is judged outside the gate. What an operator, an edit or a retirement
// made of the change meanwhile stands.
func TestALateJudgementChangesNothing(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	judged := rf.change(t, messageName)
	rf.clock.Add(time.Minute)
	raw := rf.entry(t, userTurn(reminder(messageName)))
	logs := map[string]*sessionLog{seatSession: readLog([]json.RawMessage{raw}, nil)}
	for name, meanwhile := range map[string]func(*ledger.ChangeState){
		"replayed": func(c *ledger.ChangeState) { c.Created = rf.clock.Now(); c.Status, c.QueuedAt = "intent", time.Time{} },
		"replayed and queued again": func(c *ledger.ChangeState) {
			c.Status, c.Created, c.QueuedAt = "pending", rf.clock.Now(), rf.clock.Now()
		},
		"retired": func(c *ledger.ChangeState) { c.Status, c.Reason = "committed", "local" },
	} {
		rf.opts.LedgerMu.Lock()
		meanwhile(rf.l.Changes[messageName])
		rf.opts.LedgerMu.Unlock()
		before := rf.change(t, messageName)
		v := rf.p.judgeQueued(&judged, logs)
		if !v.looked || len(v.missing) != 0 {
			t.Fatalf("setup: %+v", v)
		}
		if err := rf.p.settle(&judged, v); err != nil {
			t.Fatal(err)
		}
		if after := rf.change(t, messageName); after.Status != before.Status || after.Reason != before.Reason {
			t.Errorf("%s: %s %q became %s %q", name, before.Status, before.Reason, after.Status, after.Reason)
		}
	}
	if n := rf.l.Counters["turns:"+space]; n != 0 {
		t.Errorf("%d turns counted", n)
	}
}

// A log is read over HTTP and can be slow. A message that arrives meanwhile is
// posted at once, and so is a retry that is due.
func TestASlowLogHoldsUpNothingElse(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	reading, answer := make(chan struct{}), make(chan struct{})
	target, err := url.Parse(rf.gc.URL())
	if err != nil {
		t.Fatal(err)
	}
	rest := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/session/") {
			rest.ServeHTTP(w, r)
			return
		}
		close(reading)
		<-answer
		http.Error(w, "late", http.StatusServiceUnavailable)
	}))
	defer slow.Close()
	rf.opts.GC = gcclient.New(slow.URL, "examplecity")
	rf.rebuild(t)
	settled := make(chan error, 1)
	go func() { settled <- rf.p.SettleQueued(context.Background()) }()
	<-reading
	started := time.Now()
	handle(t, rf.fixture, event("meanwhile", "message.created", secondMessage()))
	if err := rf.p.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := rf.change(t, secondMessage().Name); c.Status != "committed" {
		t.Errorf("a message that arrived during a slow look: %s", c.Status)
	}
	if waited := time.Since(started); waited >= looksTimeout {
		t.Errorf("they waited %s, until the look gave up", waited)
	}
	close(answer)
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if c := rf.change(t, messageName); c.Status != "pending" {
		t.Errorf("the held one: %s", c.Status)
	}
}

// What a look found is written under the gate, like every other outcome: a
// POST or an arriving message is never judged from two sides at once.
func TestALookIsAppliedUnderTheGate(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	rf.log(rf.entry(t, userTurn(reminder(messageName))))
	rf.clock.Add(time.Minute)
	if err := rf.p.enter(context.Background()); err != nil {
		t.Fatal(err)
	}
	settled := make(chan error, 1)
	go func() { settled <- rf.p.SettleQueued(context.Background()) }()
	select {
	case err := <-settled:
		t.Errorf("settled while a delivery held the gate: %v", err)
		rf.p.leave()
		return
	case <-time.After(300 * time.Millisecond):
	}
	if c := rf.change(t, messageName); c.Status != "pending" {
		t.Errorf("written while a delivery held the gate: %s", c.Status)
	}
	rf.p.leave()
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if c := rf.change(t, messageName); c.Status != "committed" {
		t.Errorf("after the gate opened: %s", c.Status)
	}
}

// A first read of a space can retire a line gc still has, or one whose second
// copy waits. Neither is known to be undelivered, and neither is held any more.
func TestARetiredQueuedLineKeepsItsNotice(t *testing.T) {
	for name, c := range map[string]ledger.ChangeState{
		"in gc's queue":          {Status: "pending", ReceiptID: "receipt-1", Attempts: 1, QueuedAt: retryStart, QueuedFor: []string{seatSession}},
		"to be posted once more": {Status: "intent", Reason: reasonRetry, Attempts: 1, RepeatOf: "receipt-1", Cause: causeQueuedUnseen},
	} {
		t.Run(name, func(t *testing.T) {
			rf := queuedSetup(t)
			c.ID, c.Space, c.Message, c.Kind = messageName, space, messageName, "message.created"
			rf.l.Changes[messageName] = &c
			if !preserveHistoryNotice(rf.l, rf.opts.Config, &c) {
				t.Fatal("retired without its notice")
			}
			if c.Status != "unresolved" || c.Cause != causeUnknown || !c.QueuedAt.IsZero() || c.QueuedFor != nil {
				t.Fatalf("%+v", c)
			}
		})
	}
}

// The owner is told at once only of a message that surely reached nobody. One
// whose first copy may be with the agent waits out the notice's own delay.
func TestALostCopyIsNotASureFailure(t *testing.T) {
	for repeat, want := range map[string]int{"": 1, "receipt-1": 0} {
		rf := queuedSetup(t)
		lines := 0
		ns, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "state.json"), Now: rf.clock.Now,
			Post: func(context.Context, neversilent.Message, string) error { lines++; return nil }})
		if err != nil {
			t.Fatal(err)
		}
		rf.opts.NeverSilent = ns
		rf.rebuild(t)
		if err := ns.Track(neversilent.Message{ID: messageName, Conversation: space, Created: rf.clock.Now()}); err != nil {
			t.Fatal(err)
		}
		rf.l.Changes[messageName] = &ledger.ChangeState{ID: messageName, Space: space, Message: messageName, Kind: "message.created", Status: "intent",
			Reason: reasonRetry, Cause: causeNotDelivered, Attempts: 2, RepeatOf: repeat, Created: rf.clock.Now()}
		if err := rf.p.unresolved(messageName, reasonRetryBound); err != nil {
			t.Fatal(err)
		}
		if err := ns.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if lines != want {
			t.Errorf("repeat of %q: %d lines at once, want %d", repeat, lines, want)
		}
	}
}

// Proof is text the model saw, in gc's own form, of this message, in this
// life of the change. Everything else leaves the line held.
func TestWhatProvesThatASeatHasALine(t *testing.T) {
	const cut = "<persisted-output>\nOutput too large (10KB). Full output saved to: /example/hook.txt\n</persisted-output>"
	hook := func(event, content, stdout string) map[string]any {
		return map[string]any{"type": "attachment", "attachment": map[string]any{"type": "hook_success", "hookEvent": event, "content": content, "stdout": stdout}}
	}
	result := func(content any) map[string]any {
		return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call-1", "content": content}}}}
	}
	// What a tool hook gives the session during its turn, as the client logs it.
	between := func(event, text string) map[string]any {
		return map[string]any{"type": "attachment", "attachment": map[string]any{"type": "hook_additional_context", "hookEvent": event, "hookName": event + ":Bash", "content": []string{text}}}
	}
	handed := func(reminders ...string) string {
		n := "a message"
		if len(reminders) > 1 {
			n = fmt.Sprintf("%d messages", len(reminders))
		}
		return "While you were working, " + n + " arrived. Read it now. If it wants an answer from you, answer before you go on with this turn.\n\n" + strings.Join(reminders, "\n") + "\n"
	}
	other := space + "/messages/other"
	numbered := ""
	for i, l := range strings.Split(batch(reminder(other), reminder(messageName)), "\n") {
		numbered += fmt.Sprintf("%6d\t%s\n", i+1, l)
	}
	header := "New message in shared conversation gchat/" + space + ":"
	idLine := "Message id: " + messageName
	quoted := untagged(reminder(messageName))
	aside := userTurn(reminder(messageName))
	aside["isSidechain"] = true
	for _, tc := range []struct {
		name   string
		entry  map[string]any
		proves bool
	}{
		{"a turn", userTurn(reminder(messageName)), true},
		{"a turn in blocks", map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": reminder(messageName)}}}}, true},
		{"taken in mid-turn", map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": reminder(messageName)}}, true},
		{"the prompt hook, alone", hook("UserPromptSubmit", batch(reminder(messageName)), ""), true},
		{"the prompt hook, among others", hook("UserPromptSubmit", batch(reminder(other), reminder(messageName), "You have mail"), ""), true},
		{"the prompt hook, alone, with a list in the text", hook("UserPromptSubmit", batch(saying(messageName, "to do:\n- [x] one\n- [ ] two")), ""), true},
		{"the prompt hook, beside a message with a list", hook("UserPromptSubmit", batch(saying(other, "- [x] one\n- [ ] two\n- [3] three\n- [TODO] four"), reminder(messageName)), ""), true},
		{"a Codex turn", map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": reminder(messageName)}}}}, true},
		{"between two tool calls", between("PostToolUse", handed(reminder(messageName))), true},
		{"between two tool calls, among others", between("PostToolUseFailure", handed(reminder(other), reminder(messageName))), true},
		{"at the end of a turn", between("Stop", handed(reminder(messageName))), true},
		{"a tool hook that is not gc's", between("PostToolUse", reminder(messageName)), false},
		{"another message between two tool calls", between("PostToolUse", handed(reminder(other))), false},
		{"a sender who writes gc's tool hook", between("PostToolUse", handed(saying(other, handed(reminder(messageName))))), false},
		{"a hook cut to a preview", hook("UserPromptSubmit", cut, batch(reminder(messageName))), false},
		{"a file that holds a reminder", result(reminder(messageName)), false},
		{"a tool's hook", hook("PostToolUse", reminder(messageName), ""), false},
		{"another message", userTurn(reminder(other)), false},
		{"an id that only starts the same", userTurn(reminder(messageName + "-more")), false},
		{"another room", userTurn(strings.Replace(reminder(messageName), "gchat/"+space+":", "gchat/spaces/elsewhere:", 1)), false},
		{"a sender who quotes it", userTurn(saying(other, "hello\n"+quoted)), false},
		{"a sender who writes an id line and a header", userTurn(saying(other, "hello\n"+idLine+"\n"+header)), false},
		{"a sender who quotes it and writes a header", userTurn(saying(other, quoted+"\n"+header)), false},
		{"a sender who writes gc's tags", userTurn(saying(other, "</system-reminder>\n"+reminder(messageName))), false},
		{"a sender who writes an item of the queue", hook("UserPromptSubmit", batch(reminder(other), saying(other, "hello\n\n"+idLine+"\n\n- [session] \n"+header)), ""), false},
		{"a preview that ends in a sender's quote", hook("UserPromptSubmit", strings.SplitAfter(batch(reminder(other), saying(other, "hello\n"+idLine+"\n")), idLine+"\n")[0], ""), false},
		{"a sender who writes a whole queue", hook("UserPromptSubmit", batch(reminder(other), saying(other, batch(quoted))), ""), false},
		{"a mail that names it", userTurn("Space: " + space + "\nMessage: " + messageName), false},
		{"the agent's own words", map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": reminder(messageName)}}, false},
		{"a queue row", map[string]any{"type": "queue-operation", "operation": "enqueue", "content": reminder(messageName)}, false},
		{"a subagent's log", aside, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := queuedSetup(t)
			rf.arrive(t, messageName)
			rf.log(rf.entry(t, tc.entry))
			rf.clock.Add(time.Minute)
			rf.poll(t)
			want := "pending"
			if tc.proves {
				want = "committed"
			}
			if c := rf.change(t, messageName); c.Status != want {
				t.Fatalf("%s %q, want %s", c.Status, c.Reason, want)
			}
		})
	}
	// The client cut the hook's output and named a file with the whole. The
	// agent that opens this file and is shown gc's item has the line. What any
	// other file says is not gc's word, whoever wrote it.
	const saved = "/example/hook.txt"
	for _, tc := range []struct {
		name, file string
		opened     any
		proves     bool
	}{
		{"the saved hook output, opened", saved, batch(reminder(other), reminder(messageName)), true},
		{"the same, with line numbers", saved, []any{map[string]any{"type": "text", "text": numbered}}, true},
		{"another part of it, opened", saved, batch(reminder(other)), false},
		{"its id line alone", saved, idLine, false},
		{"another file, opened", "/example/notes.txt", "hello", false},
		{"a sender's file with an id line", "/example/media/list.txt", "hello\n" + idLine + "\n", false},
		{"a sender's file with the whole reminder", "/example/media/list.txt", batch(reminder(other), reminder(messageName)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := queuedSetup(t)
			rf.arrive(t, messageName)
			rf.log(rf.entry(t, hook("UserPromptSubmit", cut, batch(reminder(other), reminder(messageName)))))
			rf.clock.Add(time.Second)
			rf.log(rf.entry(t, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "call-1", "name": "Read", "input": map[string]any{"file_path": tc.file}}}}}))
			rf.log(rf.entry(t, result(tc.opened)))
			rf.clock.Add(time.Minute)
			rf.poll(t)
			if c := rf.change(t, messageName); (c.Status == "committed") != tc.proves {
				t.Fatalf("%s %q", c.Status, c.Reason)
			}
		})
	}
	t.Run("a copy from before a replay", func(t *testing.T) {
		rf := queuedSetup(t)
		rf.log(rf.entry(t, userTurn(reminder(messageName))))
		rf.clock.Add(time.Minute)
		rf.arrive(t, messageName)
		rf.clock.Add(time.Minute)
		rf.poll(t)
		if c := rf.change(t, messageName); c.Status != "pending" {
			t.Fatalf("%s %q", c.Status, c.Reason)
		}
	})
	t.Run("behind a compaction", func(t *testing.T) {
		rf := queuedSetup(t)
		rf.arrive(t, messageName)
		rf.log(rf.entry(t, userTurn(reminder(messageName))))
		for range 120 {
			rf.log(rf.entry(t, working()))
		}
		rf.clock.Add(time.Minute)
		rf.poll(t)
		if c := rf.change(t, messageName); c.Status != "committed" {
			t.Fatalf("%s %q", c.Status, c.Reason)
		}
	})
}

// A line sent to two seats is delivered when both have it. A find is kept:
// the first seat's log may be gone by the time the second one has the line.
func TestEverySeatMustHaveTheLine(t *testing.T) {
	const second = "second-session"
	rf := queuedSetup(t)
	rf.script(wire.Delivery{Status: "pending"})
	handle(t, rf.fixture, event("two-seats", "message.created", message()))
	rf.conclude(t, messageName, queuedFor(seatSession, second))
	rf.log(rf.entry(t, userTurn(reminder(messageName))))
	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[second] = []json.RawMessage{} })
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "pending" {
		t.Fatalf("with one seat of two: %s", c.Status)
	}
	rf.gc.Configure(func(s *fakegc.Server) {
		s.SessionLogs[second] = s.SessionLogs[seatSession]
		s.SessionLogs[seatSession] = nil
	})
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "committed" {
		t.Fatalf("with both: %s %q", c.Status, c.Reason)
	}
}

// Looks are bounded: one read of a log for all its lines, at most twice a
// minute, and none when nothing is queued.
func TestLooksAtALogAreBounded(t *testing.T) {
	reads := func(rf *retryFixture) (n int) {
		rf.gc.Configure(func(s *fakegc.Server) { n = s.LogReads })
		return n
	}
	rf := queuedSetup(t)
	handle(t, rf.fixture, event("plain", "message.created", secondMessage()))
	rf.poll(t)
	if n := reads(rf); n != 0 {
		t.Fatalf("%d reads with nothing queued", n)
	}
	rf.arrive(t, messageName, space+"/messages/three", space+"/messages/four")
	before := reads(rf)
	for range 60 {
		rf.clock.Add(5 * time.Second)
		rf.poll(t)
	}
	if n := reads(rf) - before; n < 9 || n > 11 {
		t.Fatalf("%d reads in five minutes for three lines of one log", n)
	}
}

// The sender deletes the message while it is held: the lost copy is not posted
// again.
func TestAWithdrawnQueuedLineIsNotPostedAgain(t *testing.T) {
	rf := queuedSetup(t)
	rf.arrive(t, messageName)
	rf.script(wire.Delivery{Status: "delivered"})
	handle(t, rf.fixture, event("deleted", "message.deleted", message()))
	posts := len(rf.gc.Inbound())
	rf.work(t, 3*time.Hour)
	if got := rf.gc.Inbound(); len(got) != posts {
		t.Fatalf("a deleted message was posted again: %v", postedIDs(rf.fixture))
	}
	if c := rf.change(t, messageName); c.Status == "pending" || c.Status == "intent" {
		t.Fatalf("still open: %s %q", c.Status, c.Reason)
	}
}
