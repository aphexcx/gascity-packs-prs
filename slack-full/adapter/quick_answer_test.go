package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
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

// restart is a new process: what the hold loop and the journal know comes from
// their files.
func (rig *queuedLineRig) restart() {
	rig.t.Helper()
	rig.cfg.inboundJournal = &inboundJournal{dir: rig.cfg.inboundJournal.dir, now: rig.cfg.inboundJournal.now}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		rig.t.Fatal(err)
	}
	rig.wire(true)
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
		known      []string
		at         time.Duration // when gc's answer changes, 0 = never
		state      string
		conclusion string
		s1Shown    time.Duration // when s1's transcript shows the line, 0 = after a second
		shown      time.Duration // when s2's does
		answers    bool          // s2 answers the line in Slack
		again      int           // copies sent to s2 alone
		unseen     int           // mails that s2 did not show it
		lost       int           // loss mails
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
		"gc lost the receipt, s2 answers in Slack": {known: []string{"s1", "s2"}, at: time.Minute, state: "unknown", shown: never, answers: true,
			conclusion: "null"},
		"gc needs ten minutes, and both show it after that": {at: 10 * time.Minute, state: "concluded", s1Shown: 10*time.Minute + 30*time.Second, shown: 10*time.Minute + 30*time.Second,
			conclusion: quickConclusion("delivered", s1, quickMember("s2", "delivered", 90))},
		"both cut short, only s1 shows the whole": {at: time.Minute, state: "concluded", s1Shown: 2 * time.Minute, shown: never, lost: 1,
			conclusion: quickConclusion("pending", quickMember("s1", "pending", 20), quickMember("s2", "pending", 20))},
		"both cut short, and both show the whole": {at: time.Minute, state: "concluded", s1Shown: 2 * time.Minute, shown: 3 * time.Minute,
			conclusion: quickConclusion("pending", quickMember("s1", "pending", 20), quickMember("s2", "pending", 20))},
		"gc never concludes, s2 has it":      {known: []string{"s1", "s2"}, shown: 32 * time.Minute},
		"gc never concludes, s2 has nothing": {known: []string{"s1", "s2"}, shown: never, lost: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, tc.known...)
			s1Shown := max(tc.s1Shown, time.Second)
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(s1Shown)}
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
			if e := rig.entry(); !e.DeliveredAt.IsZero() || !e.DeadLetteredAt.IsZero() || slices.Contains(e.QueuedHandoff.Proven, "s1") != (s1Shown < before) {
				t.Fatalf("before gc's conclusion: delivered %s, dead %s, proven %q, want the line open and s1 proven once it shows it", e.DeliveredAt, e.DeadLetteredAt, e.QueuedHandoff.Proven)
			}
			react := func(session string) {
				rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: rig.ts, SessionID: session, Emoji: "eyes"})
			}
			if s1Shown < before {
				react("s1") // which says nothing about s2
			}
			if tc.answers {
				react("s2")
			}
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
			reason := roomUntoldReason
			if strings.Contains(name, "in the queue") {
				reason = queuedUnseenReason
			}
			for _, body := range rig.lossBodies {
				if !strings.Contains(body, reason) {
					t.Errorf("the loss mail does not say %q: %s", reason, body)
				}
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

// The same line for s2, "was given it and never shows it", with a transcript of s2 that can
// be read: s2 gets one second copy, as after a conclusion that needed no quick answer.
func TestASessionThatOnlyTheConclusionNamesGetsItsSecondCopy(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			rig := quickRoom(t, quickAnswer)
			rig.cfg.claudeProjectsDir = t.TempDir()
			rig.o.cfg = rig.cfg
			rig.talk = map[string][]json.RawMessage{}
			for _, session := range []string{"s1", "s2"} {
				conv := "conv-" + session
				rig.talk[session] = []json.RawMessage{
					fakeUserEntry(conv, "first", rig.start.Add(-10*time.Minute), "an earlier prompt"),
					fakeAssistantEntry(conv, "at-work", rig.start.Add(-time.Minute), "tool_use")}
				keepRaw(t, rig.cfg.claudeProjectsDir, []json.RawMessage{mustMarshalRaw(map[string]any{
					"type": "queue-operation", "operation": "enqueue", "sessionId": conv, "timestamp": rig.start.Add(-10 * time.Minute), "content": "an earlier prompt"})})
			}
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
			rig.send()
			rig.walk(0, 55*time.Second, 5*time.Second)
			rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
			rig.walk(time.Minute, 2*time.Minute, 5*time.Second)
			if restart {
				rig.restart()
			}
			rig.walk(2*time.Minute, 3*time.Minute+50*time.Second, 5*time.Second)
			if len(rig.direct) != 0 {
				t.Fatalf("copies %q before the three minutes after the conclusion were over", rig.direct)
			}
			rig.walk(3*time.Minute+55*time.Second, 40*time.Minute, 20*time.Second)
			if len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != 1 || !strings.Contains(rig.direct["s2"][0], "a line for the room's session") {
				t.Errorf("copies %q, want one of the line for s2 and none for s1", rig.direct)
			}
		})
	}
}

// The hold loop keeps the lines of a post apart too: one that is deleted after the
// conclusion is not in the second copy, and the line beside it is.
func TestAFoldedPostThatOnlyTheConclusionNamesLosesItsDeletedLine(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			rig := quickRoom(t, quickAnswer)
			rig.talk = map[string][]json.RawMessage{"s2": {fakeUserEntry("conv-s2", "first", rig.start.Add(-10*time.Minute), "an earlier prompt")}}
			rig.landedFor = map[string]time.Time{}
			older := "1700000099.000100"
			rig.cfg.coalescer.enqueue("C1", examplePending("C1", older, "the blue ladder stands behind the mill"))
			rig.send()
			if restart {
				rig.restart()
			}
			rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
			rig.walk(5*time.Second, time.Minute, 5*time.Second)
			rig.cfg.coalescer.markDeleted("C1", older)
			rig.walk(time.Minute, 45*time.Minute, 30*time.Second)
			if got := rig.direct["s2"]; len(got) != 1 || !strings.Contains(got[0], "a line for the room's session") || strings.Contains(got[0], "blue ladder") {
				t.Errorf("copies for s2 %q, want one of the line that was not deleted", got)
			}
		})
	}
}

// atWork gives sessions a transcript that can be read, and a queue without their line.
func (rig *queuedLineRig) atWork(sessions ...string) {
	rig.t.Helper()
	rig.cfg.claudeProjectsDir = rig.t.TempDir()
	rig.o.cfg = rig.cfg
	rig.talk = map[string][]json.RawMessage{}
	for _, session := range sessions {
		conv := "conv-" + session
		rig.talk[session] = []json.RawMessage{
			fakeUserEntry(conv, "first", rig.start.Add(-10*time.Minute), "an earlier prompt"),
			fakeAssistantEntry(conv, "at-work", rig.start.Add(-time.Minute), "tool_use")}
		rig.inQueue(session, "an earlier prompt", rig.start.Add(-10*time.Minute))
	}
}

func (rig *queuedLineRig) inQueue(session, text string, at time.Time) {
	rig.t.Helper()
	keepRaw(rig.t, rig.cfg.claudeProjectsDir, []json.RawMessage{mustMarshalRaw(map[string]any{
		"type": "queue-operation", "operation": "enqueue", "sessionId": "conv-" + session, "timestamp": at, "content": text})})
}

// gc's quick answer names s1 while the line is not typed yet. The three minutes of s1 run
// from gc's word that it typed it, and that is the hour that the mail calls the hand-off.
func TestALineThatGCTypesLateHasItsThreeMinutes(t *testing.T) {
	for _, at := range []time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute} {
		for _, shown := range []bool{false, true} {
			t.Run(fmt.Sprintf("typed after %s/shown=%t", at, shown), func(t *testing.T) {
				rig := quickRoom(t, quickAnswer)
				rig.atWork("s1")
				rig.landedFor = map[string]time.Time{}
				rig.send()
				rig.walk(0, at-5*time.Second, 5*time.Second)
				rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)))
				rig.walk(at, at+15*time.Second, 5*time.Second)
				if shown {
					rig.landedFor["s1"] = rig.start.Add(at + 20*time.Second)
				}
				rig.walk(at+20*time.Second, at+ingestionWindow-5*time.Second, 5*time.Second)
				if len(rig.direct["s1"]) != 0 || rig.unseenMails != 0 {
					t.Fatalf("%d copies and %d mails before the three minutes were over", len(rig.direct["s1"]), rig.unseenMails)
				}
				rig.walk(at+ingestionWindow, at+20*time.Minute, 5*time.Second)
				if want := map[bool]int{false: 1, true: 0}[shown]; len(rig.direct["s1"]) != want || rig.unseenMails != want {
					t.Fatalf("%d copies and %d mails, want %d", len(rig.direct["s1"]), rig.unseenMails, want)
				}
				hour := rig.start.Add(at).Format(time.RFC3339)
				if !shown && !strings.Contains(whyUnseen(rig.unseenRows, 1<<16), "handed off at "+hour) {
					t.Errorf("the mail does not call %s the hand-off: %s", hour, whyUnseen(rig.unseenRows, 1<<16))
				}
			})
		}
	}
}

// The session began its conversation between gc's quick answer and its conclusion. It is
// the one that was given the line, and no next one.
func TestAConversationThatBeganBeforeTheLineWasTypedIsNoNextOne(t *testing.T) {
	rig := quickRoom(t, quickAnswer)
	rig.atWork("s1")
	rig.talk["s1"] = nil
	rig.landedFor = map[string]time.Time{}
	rig.send()
	rig.walk(0, 15*time.Second, 5*time.Second)
	rig.talk["s1"] = []json.RawMessage{fakeUserEntry("conv-s1", "boot", rig.start.Add(20*time.Second), "a new start"),
		fakeAssistantEntry("conv-s1", "at-work", rig.start.Add(22*time.Second), "tool_use")}
	rig.inQueue("s1", gcExtmsgReminder("C1", rig.ts, "Example Person", rig.posted[0].Text), rig.start.Add(50*time.Second))
	rig.walk(20*time.Second, 55*time.Second, 5*time.Second)
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)))
	rig.walk(time.Minute, 10*time.Minute, 5*time.Second)
	if got := rig.direct["s1"]; len(got) != 0 {
		t.Fatalf("copies %q beside the first one, which waits in the session's queue", got)
	}
}

// One line, two sessions of the room: s1 has it in its queue, s2 lost it. The mail about
// s1 says nothing of s2, so that one is told when its line is given up, and once.
func TestEverySessionThatLosesALineIsTold(t *testing.T) {
	both := `{"receipt_id":"ir-two","status":"delivered","delivered_bytes":180,"expected_bytes":180,"members":[` +
		quickMember("s1", "delivered", 90) + `,` + quickMember("s2", "delivered", 90) + `]}`
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			rig := newQueuedLineRig(t, both)
			rig.atWork("s1", "s2")
			rig.landedFor = map[string]time.Time{}
			rig.send()
			rig.inQueue("s1", gcExtmsgReminder("C1", rig.ts, "Example Person", rig.posted[0].Text), rig.start.Add(2*time.Second))
			rig.walk(0, 4*time.Minute, 5*time.Second)
			if restart {
				rig.restart()
			}
			rig.walk(4*time.Minute, 10*time.Minute, 5*time.Second)
			rig.landedFor["s1"] = rig.now // the turn ends, and s1 reads it
			rig.walk(10*time.Minute, 150*time.Minute, 30*time.Second)
			if len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != 1 {
				t.Errorf("copies for s1 %d and for s2 %d, want none and one", len(rig.direct["s1"]), len(rig.direct["s2"]))
			}
			var told []string
			for _, row := range rig.unseenRows {
				for _, reason := range reasonsOf(row) {
					told = append(told, reason.session+": "+reason.why)
				}
			}
			if want := []string{"s1: " + whySessionQueue, "s2: " + whyGivenUp}; !reflect.DeepEqual(told, want) {
				t.Errorf("mails say %q, want %q", told, want)
			}
		})
	}
}

// A line is deleted before gc concludes. The hold loop still has it as it was posted, and
// its words are not in a second copy.
func TestALineDeletedBeforeTheConclusionDoesNotGoOutAgain(t *testing.T) {
	const older, olderText = "1700000099.000100", "the blue ladder stands behind the mill"
	for name, tc := range map[string]struct {
		folded, newest bool
	}{"the older of two": {folded: true}, "the newer of two": {folded: true, newest: true}, "one alone": {newest: true}} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", name, restart), func(t *testing.T) {
				rig := quickRoom(t, quickAnswer)
				rig.atWork("s1")
				rig.landedFor = map[string]time.Time{}
				if tc.folded {
					rig.cfg.coalescer.enqueue("C1", examplePending("C1", older, olderText))
				}
				rig.send()
				rig.walk(0, 30*time.Second, 5*time.Second)
				gone, words, left := older, olderText, "a line for the room's session"
				if tc.newest {
					gone, words, left = rig.ts, left, olderText
				}
				rig.cfg.coalescer.markDeleted("C1", gone)
				if restart {
					rig.cfg.coalescer.deleted = nil // a new process does not know of it
					rig.restart()
				}
				rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)))
				rig.walk(35*time.Second, 10*time.Minute, 5*time.Second)
				got := rig.direct["s1"]
				if len(got) != 1 || strings.Contains(got[0], words) || strings.Contains(got[0], left) != tc.folded {
					t.Errorf("copies %q, want one without %q", got, words)
				}
			})
		}
	}
}

// Where nobody was left out the line ends as early as before, with the proof. An
// answer that counts bytes comes after the delivery and names everybody, so not
// even the receipt is read again, and a session that left the channel since is
// not waited for. After a quick answer one look at the receipt comes first.
func TestALineEndsWithItsProofWhenNobodyWasLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		state  string
		poll   string
		known  []string
		looks  int
	}{
		"a gc that answers in full":                 {gcQueuedAnswer("ir-quick", 90), "concluded", "", nil, 0},
		"a gc that answers in full, then restarted": {gcQueuedAnswer("ir-quick", 90), "unknown", "null", []string{"s1", "one that left"}, 0},
		"a quick answer, gc has concluded":          {quickAnswer, "concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)), nil, 1},
		"a quick answer, the receipt is lost":       {quickAnswer, "unknown", "null", []string{"s1"}, 1},
		"nobody knows the channel's sessions":       {quickAnswer, "unknown", "null", nil, 1},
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
			if e := rig.entry(); e.DeliveredAt.IsZero() || rig.pollCount() != tc.looks {
				t.Fatalf("delivered at %s after %d looks at the receipt, want the end after %d", e.DeliveredAt, rig.pollCount(), tc.looks)
			}
			rig.walk(5*time.Second, 5*time.Minute, 20*time.Second)
			if rig.pollCount() != tc.looks || rig.postCount() != 1 || len(rig.direct) != 0 || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
				t.Errorf("looks %d, posts %d, copies %v, %d loss mails, %d unseen mails, want no more looks and one post", rig.pollCount(), rig.postCount(), rig.direct, rig.lossMails.Load(), rig.unseenMails)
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
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.restart()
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

// A conclusion that was read counts also when its row cannot be written to the
// journal: the proof of all the sessions it names ends the line in the end.
func TestAConclusionThatCannotBeWrittenStillCounts(t *testing.T) {
	rig := quickRoom(t, quickAnswer)
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
	r := rig.cfg.inboundRecovery
	r.journal = func(inboundRecoveryEntry, deliveryReceipt) (inboundJournalRecord, error) {
		return inboundJournalRecord{ReceiptID: "ir-quick"}, os.ErrPermission
	}
	r.reappend = func(inboundJournalRecord) error { return os.ErrPermission }
	rig.send()
	rig.now = rig.start.Add(activeReceiptInterval)
	r.tick(false)
	for _, session := range []string{"s1", "s2"} {
		if !rig.entry().DeliveredAt.IsZero() {
			t.Fatalf("the line ended before %s had it", session)
		}
		r.queuedVerdict("ir-quick", originKey("C1", rig.ts), session, true)
	}
	rig.now = rig.now.Add(ingestionWindow + queuedHandoffGrace)
	r.tick(false)
	r.deadLetterAlerts.wait()
	if rig.entry().DeliveredAt.IsZero() || rig.lossMails.Load() != 0 {
		t.Errorf("delivered at %s with %d loss mails, want the end by the proof of both", rig.entry().DeliveredAt, rig.lossMails.Load())
	}
}

// State of an older version names no session of a paste in progress, only that
// there is one. The end of the polls does not end the wait for it.
func TestAnOlderPasteIsStillWaitedForAtTheHoldBound(t *testing.T) {
	h := recoveryQueuedHandoff{Sessions: []string{"s1", "s2"}, PartialPaste: true}
	if missed := h.conclude(deliveryReceipt{}, nil, time.Now()); !h.PartialPaste || len(missed) != 0 || len(h.Sessions) != 2 {
		t.Errorf("paste in progress %t, missed %q, sessions %q, want nothing changed", h.PartialPaste, missed, h.Sessions)
	}
}

// A gc that starts again can say "unknown" of a receipt until it has read its
// store. Nothing hangs on that answer before the named session has the line: the
// conclusion that comes after it still counts.
func TestAReceiptThatGCDoesNotKnowYetIsReadAgain(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.conclude("unknown", "null")
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(20 * time.Second), "s2": rig.start.Add(40 * time.Second)}
	rig.send()
	rig.walk(0, 10*time.Second, 5*time.Second)
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.walk(15*time.Second, 70*time.Second, 5*time.Second)
	if len(rig.direct["s2"]) != 1 || rig.entry().DeliveredAt.IsZero() {
		t.Errorf("%d copies to s2, delivered at %s, want one copy and the line at its end", len(rig.direct["s2"]), rig.entry().DeliveredAt)
	}
}

// A line can be given up, with its one mail, before gc concludes: by the
// observer's verdict, or by the backstop when the observer is silent. The polls
// need not see that coming. A late proof of s1 does not close the loss for s2,
// whom nobody has asked yet.
func TestALateProofOfOneSessionDoesNotCloseTheLossOfAnother(t *testing.T) {
	for name, tc := range map[string]struct {
		bound  time.Duration
		last   time.Duration // the last look at the receipt before the line is given up
		end    time.Duration // when it is given up
		silent bool          // the observer is, until then
	}{
		"a poll is due with the verdict":               {bound: 2 * time.Hour, last: 29 * time.Minute, end: 30 * time.Minute},
		"no poll is due with the verdict":              {bound: 2 * time.Hour, last: 30*time.Minute - 2*time.Second, end: 30 * time.Minute},
		"no poll is due, right before the usual bound": {bound: 30*time.Minute + 2*time.Second, last: 30*time.Minute - 2*time.Second, end: 30 * time.Minute},
		"the observer is silent":                       {bound: 2 * time.Hour, last: 39 * time.Minute, end: 40 * time.Minute, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, "s1", "s2")
			r := rig.cfg.inboundRecovery
			r.bound = tc.bound
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(42 * time.Minute)}
			rig.send()
			pass := func(at time.Duration) {
				rig.now = rig.start.Add(at)
				if !tc.silent || at > tc.end {
					if err := rig.o.step(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				r.tick(false)
				r.deadLetterAlerts.wait()
			}
			for at := 5 * time.Second; at < tc.last; at += 3 * time.Minute {
				pass(at)
			}
			pass(tc.last)
			pass(tc.end)
			if e := rig.entry(); rig.lossMails.Load() != 1 || e.DeadLetteredAt.IsZero() || !reflect.DeepEqual(e.TargetSessions, []string{"s1", "s2"}) {
				t.Errorf("%d loss mails, given up at %s for %q, want one mail and the loss of both", rig.lossMails.Load(), e.DeadLetteredAt, e.TargetSessions)
			}
			for at := 41 * time.Minute; at < 50*time.Minute; at += 2 * time.Minute {
				pass(at)
			}
			if e := rig.entry(); !e.DeliveredAt.IsZero() || !slices.Contains(e.QueuedHandoff.Proven, "s1") {
				t.Fatalf("delivered at %s, proven %q, want s1 proven and the loss open for s2", e.DeliveredAt, e.QueuedHandoff.Proven)
			}
			rig.landedFor["s2"] = rig.now.Add(time.Minute)
			pass(52 * time.Minute)
			pass(54 * time.Minute)
			if rig.entry().DeliveredAt.IsZero() || rig.lossMails.Load() != 1 || rig.unseenMails != 0 || len(rig.direct) != 0 {
				t.Errorf("delivered at %s with %d loss mails, %d unseen mails and copies %v, want the loss closed by the proof of both", rig.entry().DeliveredAt, rig.lossMails.Load(), rig.unseenMails, rig.direct)
			}
		})
	}
}

// A loss is not extended to a session that came to the channel after gc's last
// word, and that of a copy for one session to nobody.
func TestALossIsForTheSessionsThatTheLineWasFor(t *testing.T) {
	t.Run("s2 came after gc's last word", func(t *testing.T) {
		rig := quickRoom(t, quickAnswer, "s1", "s2")
		rig.landedFor = map[string]time.Time{"s1": rig.start.Add(42 * time.Minute)}
		rig.send()
		rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "pending", 0)))
		rig.walk(5*time.Second, 5*time.Second, time.Second)
		if err := rig.cfg.inboundJournal.append(inboundJournalRecord{Phase: "accepted", Status: "delivered", Channel: "C1",
			MessageTS: "1700000200.000100", ProofKind: "extmsg", TargetSessions: []string{"s1", "s2"}}); err != nil {
			t.Fatal(err) // s2 comes to the channel with a newer line
		}
		rig.walk(time.Minute, 40*time.Minute, 3*time.Minute)
		if rig.lossMails.Load() != 1 || !rig.entry().DeliveredAt.IsZero() {
			t.Fatalf("%d loss mails, delivered at %s, want the one mail", rig.lossMails.Load(), rig.entry().DeliveredAt)
		}
		rig.walk(43*time.Minute, 45*time.Minute, time.Minute)
		if e := rig.entry(); e.DeliveredAt.IsZero() || !reflect.DeepEqual(e.TargetSessions, []string{"s1"}) {
			t.Errorf("delivered at %s, lost for %q, want the loss of s1 closed by its proof", e.DeliveredAt, e.TargetSessions)
		}
	})
	t.Run("a copy for s2", func(t *testing.T) {
		rig := quickRoom(t, quickAnswer, "s1", "s2")
		rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s1", "s2").Replace(quickAnswer)
		rig.cfg.inboundRecovery.bound = 2 * time.Hour
		rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second)}
		rig.send()
		rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
		rig.walk(5*time.Second, 5*time.Second, time.Second)
		rig.conclude("pending", "") // the copy is out, and gc never concludes it
		rig.walk(10*time.Second, 10*time.Second, time.Second)
		rig.walk(time.Minute, 40*time.Minute, 3*time.Minute)
		h := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s2"].QueuedHandoff
		if rig.lossMails.Load() != 1 || !reflect.DeepEqual(h.Sessions, []string{"s2"}) {
			t.Errorf("%d loss mails for %q, want one for s2", rig.lossMails.Load(), h.Sessions)
		}
	})
}

// gc's quick answer can still name a session that was replaced since: it comes
// from a list in memory. The conclusion names the one that took its place, and
// then nobody waits for the old one any more, also after a restart. When a row
// of the conclusion names nobody, the old one may be the one it speaks of.
func TestAReplacedSessionIsNotReportedAsUnseen(t *testing.T) {
	s1, s2 := quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)
	for name, tc := range map[string]struct {
		conclusion string
		lost       int
	}{
		"the conclusion names everybody": {conclusion: quickConclusion("delivered", s1, s2)},
		"a row names nobody":             {conclusion: quickConclusion("pending", s1, `{"status":"failed"}`), lost: 1},
		"it has no rows":                 {conclusion: quickConclusion("pending"), lost: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, strings.Replace(quickAnswer, `"s1"`, `"s1-old"`, 1), "s1", "s2")
			rig.landedFor = map[string]time.Time{"s1": rig.start.Add(20 * time.Second), "s2": rig.start.Add(20 * time.Second)}
			rig.send()
			rig.conclude("concluded", tc.conclusion)
			rig.walk(5*time.Second, time.Minute, 5*time.Second)
			rig.restart()
			rig.walk(2*time.Minute, 38*time.Minute, 4*time.Minute)
			if rig.unseenMails != 0 || int(rig.lossMails.Load()) != tc.lost || rig.entry().DeliveredAt.IsZero() != (tc.lost > 0) {
				t.Errorf("%d unseen mails for %v, %d loss mails, delivered at %s, want no unseen mail and %d loss mails", rig.unseenMails, rig.unseenRows, rig.lossMails.Load(), rig.entry().DeliveredAt, tc.lost)
			}
		})
	}
}

// A copy for one session is followed under the id it was sent to, whatever id
// gc's conclusion gives.
func TestACopyIsFollowedUnderTheIDItWasSentTo(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s1", "s2").Replace(quickAnswer)
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "delivered", 90), quickMember("s2", "failed", 0)))
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(time.Second), "s2": rig.start.Add(20 * time.Minute)}
	rig.send()
	rig.now = rig.start.Add(5 * time.Second)
	rig.cfg.inboundRecovery.tick(false)
	rig.mu.Lock()
	rig.directQueue = strings.NewReplacer("ir-quick", "ir-direct", "s2", "s2-new").Replace(quickConclusion("delivered", quickMember("s2", "delivered", 90)))
	rig.mu.Unlock()
	rig.walk(10*time.Second, 30*time.Second, 5*time.Second)
	rig.walk(time.Minute, 45*time.Minute, 4*time.Minute)
	e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s2"]
	if len(rig.direct["s2"]) != 1 || e.DeliveredAt.IsZero() || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
		t.Errorf("%d copies to s2, delivered at %s, %d loss mails, %d unseen mails, want one copy that ended with its proof", len(rig.direct["s2"]), e.DeliveredAt, rig.lossMails.Load(), rig.unseenMails)
	}
}

// The ledger of acknowledged delivery reads no receipt again. After a quick
// answer the hold loop has the line, for every session of the room, and the
// ledger waits for the acknowledgement of its target, s1.
func TestAcknowledgedDeliveryAfterAQuickAnswer(t *testing.T) {
	const never = time.Duration(0)
	s1, s2 := quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)
	s2Failed := quickMember("s2", "failed", 0)
	for name, tc := range map[string]struct {
		answer     string // "" = the quick answer that names s1
		state      string // "" = concluded
		conclusion string
		s1, s2     time.Duration  // when each one shows the line
		posts      int            // to the room
		direct     map[string]int // copies to one session
		unseen     int
		lost       int
	}{
		"s2 failed": {conclusion: quickConclusion("pending", s1, s2Failed),
			s1: time.Second, s2: 2 * time.Minute, posts: 1, direct: map[string]int{"s2": 1}},
		"s2 failed, and the target is slow": {conclusion: quickConclusion("pending", quickMember("s1", "pending", 0), s2Failed),
			s1: 20 * time.Minute, s2: 2 * time.Minute, posts: 1, direct: map[string]int{"s2": 1}},
		"the answer names nobody, s2 failed": {answer: `{"receipt_id":"ir-quick","status":"pending","delivered_bytes":0,"expected_bytes":0}`,
			conclusion: quickConclusion("pending", s1, s2Failed),
			s1:         time.Second, s2: 2 * time.Minute, posts: 1, direct: map[string]int{"s2": 1}},
		"s2 has it": {conclusion: quickConclusion("delivered", s1, s2),
			s1: time.Second, s2: 30 * time.Second, posts: 1},
		"s2 was given it and never shows it": {conclusion: quickConclusion("delivered", s1, s2),
			s1: time.Second, s2: never, posts: 1, unseen: 1},
		"s2 left the channel": {conclusion: quickConclusion("delivered", s1),
			s1: time.Second, s2: never, posts: 1},
		"gc lost the receipt, s2 has nothing": {state: "unknown", conclusion: "null",
			s1: time.Second, s2: never, posts: 1, lost: 1},
		"the target failed": {conclusion: quickConclusion("pending", quickMember("s1", "failed", 0), s2),
			s1: 2 * time.Minute, s2: 30 * time.Second, posts: 1, direct: map[string]int{"s1": 1}},
		"both failed": {conclusion: quickConclusion("failed", quickMember("s1", "failed", 0), s2Failed),
			s1: 2 * time.Minute, s2: 2 * time.Minute, posts: 2},
		"the target never shows it": {conclusion: quickConclusion("pending", quickMember("s1", "pending", 0), s2),
			s1: never, s2: 30 * time.Second, posts: 1, direct: map[string]int{"s1": 1}, lost: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.answer == "" {
				tc.answer = quickAnswer
			}
			if tc.state == "" {
				tc.state = "concluded"
			}
			rig := quickRoom(t, tc.answer, "s1", "s2")
			rig.landedFor = map[string]time.Time{}
			for session, at := range map[string]time.Duration{"s1": tc.s1, "s2": tc.s2} {
				if at != never {
					rig.landedFor[session] = rig.start.Add(at)
				}
			}
			m, id := rig.ledgerLine()
			rig.walk(5*time.Second, 25*time.Second, 5*time.Second)
			m.drainForIncarnation(t.Context(), "s1", "next", "poll")
			if rig.postCount() != 1 || len(rig.direct) != 0 {
				t.Fatalf("%d posts and copies %v before gc's conclusion, want the one post", rig.postCount(), rig.direct)
			}
			rig.conclude(tc.state, tc.conclusion)
			rig.mu.Lock()
			rig.answer = strings.Replace(quickConclusion("delivered", s1, s2), "ir-quick", "ir-again", 1) // to a second post
			rig.mu.Unlock()
			rig.walk(30*time.Second, 3*time.Minute, 10*time.Second)
			rig.walk(5*time.Minute, 45*time.Minute, 4*time.Minute)
			m.drainForIncarnation(t.Context(), "s1", "next", "poll")
			rig.mu.Lock()
			defer rig.mu.Unlock()
			for _, session := range []string{"s1", "s2"} {
				if len(rig.direct[session]) != tc.direct[session] {
					t.Errorf("%d copies to %s, want %d", len(rig.direct[session]), session, tc.direct[session])
				}
			}
			if len(rig.posted) != tc.posts || rig.unseenMails != tc.unseen || int(rig.lossMails.Load()) != tc.lost {
				t.Errorf("%d room posts, %d unseen mails, %d loss mails, want %d, %d and %d", len(rig.posted), rig.unseenMails, rig.lossMails.Load(), tc.posts, tc.unseen, tc.lost)
			}
			if acked := ackedEntry(m, id).State == "acked"; acked != (tc.s1 != never) {
				t.Errorf("acknowledged %t, want it once the target shows the line", acked)
			}
		})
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
	rig.walk(25*time.Second, 25*time.Second, 5*time.Second)
	rig.conclude("pending", "") // the copy is out, and gc has not concluded it
	rig.landedFor["s2"] = rig.now.Add(20 * time.Second)
	rig.walk(30*time.Second, 90*time.Second, 5*time.Second)
	e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s2"]
	if len(rig.direct["s2"]) != 1 || e.DeliveredAt.IsZero() || rig.lossMails.Load() != 0 {
		t.Errorf("%d copies to s2, delivered at %s, %d loss mails, want one copy that ended with its proof", len(rig.direct["s2"]), e.DeliveredAt, rig.lossMails.Load())
	}
}

// The ledger's own replay goes to its target alone. A quick answer to it is no
// answer for the room: the hold loop follows it as a copy for that one session.
func TestTheLedgersDirectReplayIsNoLineOfTheRoom(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.directQueue = strings.Replace(quickAnswer, "ir-quick", "ir-direct", 1)
	m := newTestAckedManager(t, rig.cfg.gcAPIBase, "s1", &rig.now)
	m.cfg.inboundRecovery = rig.cfg.inboundRecovery
	id, _, _, err := m.Admit(examplePending("C1", rig.ts, "a line for the room's session").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	split := queuedForReplacementReceipt("ir-room", "s1", 90)
	split.members[0].Status, split.members[0].Delivered = "delivered", 90
	split.members = append(split.members, deliveryReceiptMember{SessionID: "s2", Status: "failed"})
	m.RecordDispatchResult(id, "s1", "first", true, split, nil)
	m.drainForIncarnation(t.Context(), "s1", "next", "poll")
	entries := rig.cfg.inboundRecovery.state.Entries
	_, held := entries[originKey("C1", rig.ts)]
	if own := entries[originKey("C1", rig.ts)+"|alias:s1"]; held || len(rig.direct["s1"]) != 1 || !own.RoomRetry || !own.observingQueue() {
		t.Errorf("the hold loop has the room's line: %t, copies to s1 %d, its own copy followed %t, want one copy that is followed as s1's own", held, len(rig.direct["s1"]), own.observingQueue())
	}
	// Once that copy has arrived nothing holds back the next incarnation.
	rig.conclude("concluded", directAnswer(quickConclusion("delivered", quickMember("s1", "delivered", 90))))
	rig.mu.Lock()
	rig.directQueue = ""
	rig.mu.Unlock()
	rig.walk(5*time.Second, 15*time.Second, 5*time.Second)
	rig.now = rig.start.Add(time.Minute)
	if n := m.drainForIncarnation(t.Context(), "s1", "third", "poll"); n != 1 {
		t.Errorf("%d copies for the next incarnation, want one: the replay went to the last one", n)
	}
}

// gc can answer the same post twice with one receipt. Every id that it queued
// the line for ends with the conclusion.
func TestAConclusionEndsTheOldIDsOfEveryAnswer(t *testing.T) {
	rig := quickRoom(t, quickAnswer)
	msg := examplePending("C1", rig.ts, "a line").inbound
	for _, session := range []string{"s1-old", "s1"} {
		rig.cfg.inboundJournal.record(rig.cfg, msg, queuedForReplacementReceipt("ir-quick", session, 90))
	}
	last := queuedForReplacementReceipt("ir-quick", "s1", 90)
	rig.cfg.inboundJournal.record(rig.cfg, msg, last, "concluded")
	rows, err := rig.o.pending()
	if err != nil || len(rows) != 1 || rows[slices.Collect(maps.Keys(rows))[0]].TargetSessions[0] != "s1" {
		t.Errorf("the observer follows %v (%v), want s1 alone", rows, err)
	}
}

// ledgerLine posts the rig's line as acknowledged delivery does, for the target
// s1.
func (rig *queuedLineRig) ledgerLine() (*ackedDeliveryManager, string) {
	rig.t.Helper()
	m := newTestAckedManager(rig.t, rig.cfg.gcAPIBase, "s1", &rig.now)
	m.cfg.inboundRecovery, m.cfg.inboundJournal = rig.cfg.inboundRecovery, rig.cfg.inboundJournal
	rig.o.cfg.ackedDelivery = m
	id, tagged, _, err := m.Admit(examplePending("C1", rig.ts, "a line for the room's session").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		rig.t.Fatal(err)
	}
	tagged.ackedIncarnationKey = "first"
	receipt, err := postInboundWithReceipt(rig.cfg, tagged)
	m.RecordDispatchResult(id, "s1", tagged.ackedIncarnationKey, true, receipt, err)
	return m, id
}

// The target can lose a line in a restart before it read it. Its next
// incarnation gets the line from the ledger as soon as nobody else owes it one:
// neither gc, whose last word is that the target was given it, nor the hold loop.
func TestTheTargetsNextIncarnationGetsALineThatTheLastOneLost(t *testing.T) {
	const noRows = `{"receipt_id":"ir-quick","status":"pending","delivered_bytes":0,"expected_bytes":0}`
	s1, s2 := quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)
	for name, tc := range map[string]struct {
		answer     string
		conclusion string
		at         time.Duration // when the next incarnation gets it
		copies     int           // for s1 in the end
		own        string        // gc's answer to a copy for s1 alone, "" = delivered
	}{
		// The room's line has ended with s2's proof, and gc still owes s1 the copy.
		"the hold loop's copy is in gc's queue": {answer: quickAnswer, conclusion: quickConclusion("pending", quickMember("s1", "failed", 0), s2), at: 30 * time.Minute, copies: 2,
			own: strings.Replace(quickConclusion("pending", quickMember("s1", "pending", 0)), "ir-quick", "ir-direct", 1)},
		"gc said nothing in 15 seconds": {answer: noRows, conclusion: quickConclusion("delivered", s1, s2), at: 2 * time.Minute, copies: 1},
		"the quick answer named it":     {answer: quickAnswer, conclusion: quickConclusion("delivered", s1, s2), at: 2 * time.Minute, copies: 1},
		"s2's copy is in gc's queue":    {answer: quickAnswer, conclusion: quickConclusion("pending", s1, quickMember("s2", "pending", 0)), at: 2 * time.Minute, copies: 1},
		"no rows, s2 in gc's queue":     {answer: noRows, conclusion: quickConclusion("pending", s1, quickMember("s2", "pending", 0)), at: 2 * time.Minute, copies: 1},
		"the hold loop's copy was lost": {answer: quickAnswer, conclusion: quickConclusion("pending", quickMember("s1", "failed", 0), s2), at: 2 * time.Minute, copies: 2},
		"its copy is in gc's queue":     {answer: quickAnswer, conclusion: quickConclusion("pending", quickMember("s1", "pending", 0), s2), at: 30 * time.Minute, copies: 1},
		"gc is still at it":             {answer: quickAnswer, at: 30 * time.Minute, copies: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, tc.answer, "s1", "s2")
			rig.directQueue = tc.own
			rig.landedFor = map[string]time.Time{"s2": rig.start.Add(40 * time.Second)}
			m, id := rig.ledgerLine()
			rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
			if tc.conclusion != "" {
				rig.conclude("concluded", tc.conclusion)
			}
			rig.walk(30*time.Second, 110*time.Second, 20*time.Second)
			var got time.Duration
			for _, minute := range []time.Duration{2, 3, 10, 29, 30} {
				rig.now = rig.start.Add(minute * time.Minute)
				if got == 0 && m.drainForIncarnation(t.Context(), "s1", "next", "poll") > 0 {
					got = minute * time.Minute
					rig.landedFor["s1"] = rig.now.Add(10 * time.Second) // it reads what it is given
					rig.walk(got+20*time.Second, got+20*time.Second, time.Minute)
				}
			}
			if got != tc.at || rig.postCount() != 1 || len(rig.direct["s1"]) != tc.copies || ackedEntry(m, id).State != "acked" {
				t.Errorf("the next incarnation got it after %s (%d posts, %d copies, %s), want after %s, one post and %d copies", got, rig.postCount(), len(rig.direct["s1"]), ackedEntry(m, id).State, tc.at, tc.copies)
			}
			rig.walk(got+time.Minute, got+7*time.Minute, 3*time.Minute)
			if tc.at < ingestionQueuedWindow && (rig.unseenMails != 0 || rig.lossMails.Load() != 0) {
				t.Errorf("%d unseen mails for %v and %d loss mails, want none", rig.unseenMails, rig.unseenRows, rig.lossMails.Load())
			}
		})
	}
}

// The ledger's replay does not carry the lines of other bots that rode along with
// the room's post. Its proof says nothing of them.
func TestTheProofOfAReplaySpeaksOfItsOwnLineOnly(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1")
	rig.landedFor = map[string]time.Time{}
	m, _ := rig.ledgerLine()
	r := rig.cfg.inboundRecovery
	rider := examplePending("C1", "1700000099.000100", "a line that rode along")
	if err := r.hold(rider, queuedForReplacementReceipt("ir-quick", "s1", 90), false); err != nil {
		t.Fatal(err)
	}
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90)))
	rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
	m.drainForIncarnation(t.Context(), "s1", "next", "poll")
	rig.landedFor["s1"] = rig.now
	rig.walk(30*time.Second, 50*time.Second, 10*time.Second)
	own, other := rig.entry(), r.state.Entries[recoveryKey(rider.inbound)]
	if own.DeliveredAt.IsZero() || len(rig.direct["s1"]) != 1 {
		t.Errorf("the line ended at %s after %d replays, want its end with the proof of the one", own.DeliveredAt, len(rig.direct["s1"]))
	}
	if !other.DeliveredAt.IsZero() || len(other.QueuedHandoff.Proven) != 0 {
		t.Errorf("the line that rode along ended at %s, proven for %q, want it open", other.DeliveredAt, other.QueuedHandoff.Proven)
	}
	// The hold loop reads the journal by the receipt, which is that of both lines.
	if index, err := rig.cfg.inboundJournal.queuedProven(); err != nil || index["ir-quick"]["s1"] {
		t.Errorf("the journal proves the whole post for s1 (%v), want the one line", err)
	}
}

// Nor does it say anything of another session, which was served and never shows
// the line.
func TestTheProofOfAReplaySpeaksOfItsTargetOnly(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{}
	m, _ := rig.ledgerLine()
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
	m.drainForIncarnation(t.Context(), "s1", "next", "poll")
	rig.landedFor["s1"] = rig.now
	rig.walk(30*time.Second, 50*time.Second, 10*time.Second)
	rig.walk(4*time.Minute, 5*time.Minute, 30*time.Second)
	if rig.unseenMails != 1 || !reflect.DeepEqual(rig.unseenRows[0].TargetSessions, []string{"s2"}) || rig.lossMails.Load() != 0 {
		t.Errorf("%d unseen mails and %d loss mails, want one unseen mail that names s2", rig.unseenMails, rig.lossMails.Load())
	}
}

// No other copy ends the wait for the one before it. A post to the room can have
// carried lines of other bots that nobody else follows once gc called it served,
// and a direct copy that is not the ledger's has a text of its own.
func TestOnlyTheLedgersDirectReplayEndsTheWaitForTheCopyBeforeIt(t *testing.T) {
	for name, direct := range map[string]bool{"the ledger's second post to the room": false, "a direct copy that is not the ledger's": true} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, quickAnswer)
			j, msg := rig.cfg.inboundJournal, examplePending("C1", rig.ts, "a line, and one of another bot").inbound
			if !direct {
				msg.ackedIncarnationKey = "first"
			}
			j.record(rig.cfg, msg, deliveredReceipt("ir-one", "s1", 90))
			msg.Text = "the line alone"
			body := formatRoomReminder(config{}, msg, "room")
			shown := userTextEntry(t, "second", rig.start.Add(time.Second), body)
			if direct {
				j.recordDirect(rig.cfg, msg, deliveredReceipt("ir-two", "s1", 90), "s1", body)
			} else {
				msg.ackedIncarnationKey = "next"
				j.record(rig.cfg, msg, deliveredReceipt("ir-two", "s1", 90))
				shown = hookEntry(t, "second", rig.start.Add(time.Second), gcDeferredBlock(gcExtmsgReminder("C1", rig.ts, "Example Person", msg.Text)))
			}
			rig.o.fetch = func(context.Context, string) ([]json.RawMessage, error) { return []json.RawMessage{shown}, nil }
			for _, at := range []time.Duration{10 * time.Second, 20 * time.Second, 4 * time.Minute} {
				rig.now = rig.start.Add(at)
				if err := rig.o.step(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if rig.unseenMails != 1 || len(rig.unseenRows) != 1 || rig.unseenRows[0].ReceiptID != "ir-one" {
				t.Errorf("%d unseen mails for %d rows, want one, for the first copy", rig.unseenMails, len(rig.unseenRows))
			}
		})
	}
}
