package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// A gc that answers a post after 250 ms names only the sessions it has resolved
// so far, each as pending with nothing counted. What became of the others stands
// in its conclusion alone (gp-7n73c).
const quickAnswer = `{"receipt_id":"ir-quick","status":"pending","delivered_bytes":0,"expected_bytes":0,"members":[` +
	`{"session_id":"s1","status":"pending","queued_at":"2026-01-02T10:00:00Z","delivered_bytes":0,"expected_bytes":0,"digest":""}]}`

func quickConclusion(status string, members ...string) string {
	return fmt.Sprintf(`{"receipt_id":"ir-quick","status":%q,"members":[%s]}`, status, strings.Join(members, ","))
}

func quickMember(session, status string, delivered int) string {
	return fmt.Sprintf(`{"session_id":%q,"status":%q,"delivered_bytes":%d,"expected_bytes":90}`, session, status, delivered)
}

// quickRoom is a channel whose sessions the journal knows from an older line.
func quickRoom(t *testing.T, answer string, known ...string) *queuedLineRig {
	t.Helper()
	rig := newQueuedLineRig(t, answer)
	rig.pollState = "pending"
	if len(known) > 0 {
		if err := rig.cfg.inboundJournal.append(inboundJournalRecord{Phase: "accepted", Status: "delivered", Channel: "C1",
			MessageTS: "1700000000.000100", ProofKind: "extmsg", TargetSessions: known}); err != nil {
			t.Fatal(err)
		}
	}
	return rig
}

// walk steps like run, in seconds after the post, and slower where nothing is due.
func (rig *queuedLineRig) walk(from, to, step time.Duration) {
	for d := from; d <= to; d += step {
		rig.now = rig.start.Add(d)
		rig.run(rig.now, nil)
	}
}

func (rig *queuedLineRig) conclude(state, block string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.pollState, rig.poll = state, block
}

func (rig *queuedLineRig) entry() inboundRecoveryEntry {
	return rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
}

// The whole road: the quick answer names s1, whose transcript shows the line
// after a second, long before gc says what became of s2. The line must not end
// before that, and whoever did not get it is served or named in one mail.
func TestALineWaitsForTheSessionsThatTheQuickAnswerLeftOut(t *testing.T) {
	const never = time.Duration(0)
	s1 := quickMember("s1", "delivered", 90)
	for name, tc := range map[string]struct {
		known       []string
		at          time.Duration // when gc's answer changes, 0 = never
		state       string
		conclusion  string
		shown       time.Duration // when s2's transcript shows the line
		again       int           // copies sent to s2 alone
		unseen      int           // mails that s2 did not show it
		lost        int           // loss mails
		wantUnknown bool          // no conclusion that could make the list of sessions
	}{
		"s2 failed": {at: time.Minute, state: "concluded", again: 1, shown: 2 * time.Minute,
			conclusion: quickConclusion("pending", s1, quickMember("s2", "failed", 0))},
		"s2 cut short": {at: time.Minute, state: "concluded", again: 1, shown: 2 * time.Minute,
			conclusion: quickConclusion("pending", s1, quickMember("s2", "partial", 20))},
		"both failed, although s1 shows it": {at: time.Minute, state: "concluded", again: 1, shown: 2 * time.Minute,
			conclusion: quickConclusion("failed", quickMember("s1", "failed", 0), quickMember("s2", "failed", 0))},
		"s2 has it": {at: time.Minute, state: "concluded", shown: 50 * time.Second,
			conclusion: quickConclusion("delivered", s1, quickMember("s2", "delivered", 90))},
		"s2 was given it and never shows it": {at: time.Minute, state: "concluded", shown: never, unseen: 1,
			conclusion: quickConclusion("delivered", s1, quickMember("s2", "delivered", 90))},
		"s2 was given it after twenty minutes": {at: 20 * time.Minute, state: "concluded", shown: 21 * time.Minute,
			conclusion: quickConclusion("delivered", s1, quickMember("s2", "delivered", 90))},
		"s2 has it in the queue": {at: time.Minute, state: "concluded", shown: 25 * time.Minute,
			conclusion: quickConclusion("pending", s1, quickMember("s2", "pending", 0))},
		"s2 has it in the queue and never shows it": {at: time.Minute, state: "concluded", shown: never, lost: 1,
			conclusion: quickConclusion("pending", s1, quickMember("s2", "pending", 0))},
		"s2 has it in the queue after twenty minutes": {at: 20 * time.Minute, state: "concluded", shown: 45 * time.Minute,
			conclusion: quickConclusion("pending", s1, quickMember("s2", "pending", 0))},
		"gc cannot tell for s2, who has it": {at: time.Minute, state: "concluded", shown: 2 * time.Minute,
			conclusion: quickConclusion("pending", s1, `{"session_id":"s2","status":"pending"}`)},
		"gc cannot tell for s2, who never shows it": {at: time.Minute, state: "concluded", shown: never, lost: 1,
			conclusion: quickConclusion("pending", s1, `{"session_id":"s2","status":"pending"}`)},
		"gc failed before it had a list, s2 has nothing": {known: []string{"s1", "s2"}, at: time.Minute, state: "concluded", shown: never, lost: 1,
			conclusion: quickConclusion("failed", `{"status":"failed"}`)},
		"gc lost the receipt, s2 has it": {known: []string{"s1", "s2"}, at: time.Minute, state: "unknown", shown: 2 * time.Minute,
			conclusion: "null"},
		"gc lost the receipt, s2 has nothing": {known: []string{"s1", "s2"}, at: time.Minute, state: "unknown", shown: never, lost: 1,
			conclusion: "null"},
		"gc never concludes, s2 has it":      {known: []string{"s1", "s2"}, shown: 32 * time.Minute},
		"gc never concludes, s2 has nothing": {known: []string{"s1", "s2"}, shown: never, lost: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, tc.known...)
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
			if tc.shown != never {
				rig.landedFor["s2"] = rig.start.Add(tc.shown)
			}
			rig.send()
			before := 40 * time.Second
			if tc.at > 0 {
				before = tc.at - 5*time.Second
			}
			rig.walk(0, 15*time.Second, 5*time.Second)
			rig.walk(15*time.Second, before, max(20*time.Second, before/8))
			if e := rig.entry(); !e.DeliveredAt.IsZero() || !e.DeadLetteredAt.IsZero() || !slices.Contains(e.QueuedHandoff.Proven, "s1") {
				t.Fatalf("before gc's conclusion: delivered %s, dead %s, want the line open and s1 proven", e.DeliveredAt, e.DeadLetteredAt)
			}
			// s1 even answers in Slack. That says nothing about s2.
			rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: rig.ts, SessionID: "s1", Emoji: "eyes"})
			if tc.at > 0 {
				rig.conclude(tc.state, tc.conclusion)
			}
			rig.walk(before+5*time.Second, before+15*time.Second, 5*time.Second)
			if got := rig.cfg.inboundJournal.sessionsOf("C1"); !reflect.DeepEqual(got, []string{"s1", "s2"}) {
				t.Errorf("sessions of the channel = %q, want both", got)
			}
			rig.walk(before+time.Minute, before+5*time.Minute, time.Minute)
			rig.walk(before+10*time.Minute, before+75*time.Minute, 5*time.Minute)
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if len(rig.posted) != 1 || len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != tc.again {
				t.Errorf("room posts %d, copies to s1 %d and to s2 %d, want 1, 0 and %d", len(rig.posted), len(rig.direct["s1"]), len(rig.direct["s2"]), tc.again)
			}
			if rig.unseenMails != tc.unseen || int(rig.lossMails.Load()) != tc.lost || rig.deadLetterRows() != tc.lost {
				t.Errorf("%d unseen mails, %d loss mails, %d dead letters, want %d, %d and %d", rig.unseenMails, rig.lossMails.Load(), rig.deadLetterRows(), tc.unseen, tc.lost, tc.lost)
			}
			for _, row := range rig.unseenRows {
				if !reflect.DeepEqual(row.TargetSessions, []string{"s2"}) {
					t.Errorf("the unseen mail names %q, want s2 only", row.TargetSessions)
				}
			}
			if ended := !rig.entry().DeliveredAt.IsZero(); ended != (tc.lost == 0) {
				t.Errorf("the line ended as arrived: %t, with %d loss mails", ended, tc.lost)
			}
		})
	}
}

// Where nobody was left out the line ends as early as before: with the proof,
// after one more look at the receipt and no copy. A second line in the channel
// does not wait for it.
func TestALineEndsWithItsProofWhenNobodyWasLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		state  string
		poll   string
		known  []string
	}{
		"a gc that answers in full":           {gcQueuedAnswer("ir-quick", 90), "concluded", "", nil},
		"a quick answer, gc has concluded":    {quickAnswer, "concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)), nil},
		"a quick answer, the receipt is lost": {quickAnswer, "unknown", "null", []string{"s1"}},
		"nobody knows the channel's sessions": {quickAnswer, "unknown", "null", nil},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, tc.answer, tc.known...)
			rig.conclude(tc.state, tc.poll)
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
			rig.send()
			rig.now = rig.start.Add(2 * time.Second)
			if err := rig.o.step(context.Background()); err != nil {
				t.Fatal(err)
			}
			rig.cfg.inboundRecovery.tick(false)
			if e := rig.entry(); e.DeliveredAt.IsZero() || rig.pollCount() != 1 {
				t.Fatalf("delivered at %s after %d looks at the receipt, want the end with the first look", e.DeliveredAt, rig.pollCount())
			}
			rig.walk(5*time.Second, 5*time.Minute, 20*time.Second)
			if rig.pollCount() != 1 || rig.postCount() != 1 || len(rig.direct) != 0 || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
				t.Errorf("looks %d, posts %d, copies %v, %d loss mails, %d unseen mails, want one look and one post", rig.pollCount(), rig.postCount(), rig.direct, rig.lossMails.Load(), rig.unseenMails)
			}
		})
	}
}

// While gc works on the receipt the line is asked for every five seconds, not
// with every pass, and also after a restart. It holds up nothing.
func TestAWaitForGCsConclusionHoldsUpNothing(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
	rig.send()
	rig.walk(0, 12*time.Second, time.Second)
	if n := rig.pollCount(); n < 2 || n > 4 {
		t.Errorf("%d looks at the receipt in twelve seconds, want one every five", n)
	}
	newer := examplePending("C1", "1700000200.000100", "a newer line")
	if err := rig.cfg.inboundRecovery.hold(newer, deliveryReceipt{}, false); err != nil {
		t.Fatal(err)
	}
	rig.walk(20*time.Second, 80*time.Second, 20*time.Second)
	if rig.postCount() < 2 || !rig.entry().DeliveredAt.IsZero() {
		t.Errorf("%d posts, the first line ended %t, want the newer line posted while the first one waits", rig.postCount(), !rig.entry().DeliveredAt.IsZero())
	}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.wire(true)
	rig.landedFor["s2"] = rig.now.Add(20 * time.Second)
	rig.walk(100*time.Second, 3*time.Minute, 20*time.Second)
	copies := 0
	for _, text := range rig.direct["s2"] {
		if strings.Contains(text, rig.ts) {
			copies++
		}
	}
	if copies != 1 || len(rig.direct["s1"]) != 0 || rig.entry().DeliveredAt.IsZero() {
		t.Errorf("after a restart: %d copies for s2 and %d for s1, delivered at %s, want one, none and the line at its end", copies, len(rig.direct["s1"]), rig.entry().DeliveredAt)
	}
}

// The proof can come while the receipt is being read. A conclusion that says
// "failed" of everybody then sends the room no second copy: s1 has the line, and
// only s2 gets one.
func TestAProofThatOvertakesTheConclusionStopsTheRoomsSecondCopy(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.conclude("concluded", quickConclusion("failed", quickMember("s1", "failed", 0), quickMember("s2", "failed", 0)))
	rig.landedFor = map[string]time.Time{}
	rig.send()
	r := rig.cfg.inboundRecovery
	read := r.poll
	r.poll = func(ctx context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		r.queuedVerdict("ir-quick", originKey("C1", rig.ts), "s1", true)
		return read(ctx, id)
	}
	rig.now = rig.start.Add(5 * time.Second)
	r.tick(false)
	if rig.postCount() != 1 || !rig.entry().observingQueue() {
		t.Fatalf("%d posts, want the line to stay with the observer", rig.postCount())
	}
	rig.landedFor["s2"] = rig.start.Add(20 * time.Second)
	rig.walk(10*time.Second, time.Minute, 5*time.Second)
	if rig.postCount() != 1 || len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != 1 || rig.entry().DeliveredAt.IsZero() {
		t.Errorf("%d posts, copies %v, delivered at %s, want one copy for s2 and the line at its end", rig.postCount(), rig.direct, rig.entry().DeliveredAt)
	}
}

// The answer to a copy for one session speaks of that session only. Its proof
// ends it, whatever gc still says of the receipt.
func TestACopyForOneSessionEndsWithItsProof(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s1", "s2").Replace(quickAnswer)
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
	rig.send()
	rig.walk(0, 20*time.Second, 5*time.Second)
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.walk(25*time.Second, 35*time.Second, 5*time.Second)
	rig.conclude("pending", "")
	rig.landedFor["s2"] = rig.now.Add(20 * time.Second)
	rig.walk(40*time.Second, 90*time.Second, 5*time.Second)
	e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s2"]
	if len(rig.direct["s2"]) != 1 || e.DeliveredAt.IsZero() || rig.lossMails.Load() != 0 {
		t.Errorf("%d copies to s2, delivered at %s, %d loss mails, want one copy that ended with its proof", len(rig.direct["s2"]), e.DeliveredAt, rig.lossMails.Load())
	}
}
