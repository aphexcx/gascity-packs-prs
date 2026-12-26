package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Acknowledged delivery and the hold loop both send a line to the ledger's
// target. These tests walk with the ledger's own drain in every step, as its
// poll runs live (gp-r8qa5, the last read of 279).

// landsNext is gc's answer to a direct send after the first one, which has a
// receipt of its own.
const landsNext = `{"receipt_id":"ir-z","status":"delivered","members":[{"session_id":"s1","status":"delivered"}]}`

const quickNoRows = `{"receipt_id":"ir-quick","status":"pending","delivered_bytes":0,"expected_bytes":0}`

func directAnswer(block string) string {
	return strings.NewReplacer("ir-quick", "ir-direct", `"s2"`, `"s1"`).Replace(block)
}

// drains walks as walk does, and the ledger's drain for s1 goes first. As its poll
// does live, it then looks for another target, which has no line of its own.
func (rig *queuedLineRig) drains(m *ackedDeliveryManager, incarnation string, from, to, step time.Duration) {
	for d := from; d <= to; d += step {
		rig.now = rig.start.Add(d)
		m.drainForIncarnation(rig.t.Context(), "s1", incarnation, "poll")
		m.hasDuePendingForIncarnation("z9", "of-z9")
		m.drainForIncarnation(rig.t.Context(), "z9", "of-z9", "poll")
		rig.run(rig.now, nil)
	}
}

func (rig *queuedLineRig) given() string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return fmt.Sprintf("%d posts to the room, %d copies to s1, %d to s2", len(rig.posted), len(rig.direct["s1"]), len(rig.direct["s2"]))
}

// s1 restarts while its line is still on the way. Whatever the hold loop then
// brings to the new incarnation is its copy, and the ledger sends no other one.
func TestARestartDuringTheDeliveryGivesOneCopy(t *testing.T) {
	s1, s2 := quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)
	failed1, failed2 := quickMember("s1", "failed", 0), quickMember("s2", "failed", 0)
	for name, tc := range map[string]struct {
		answer     string
		conclusion string
		shown      time.Duration // when the new s1 shows its copy
		want       string
	}{
		"gc failed for s1, and the hold loop sends its copy": {quickAnswer, quickConclusion("partial", failed1, s2), 8 * time.Minute,
			"1 posts to the room, 1 copies to s1, 0 to s2"},
		"gc failed for both, and the hold loop posts again": {quickAnswer, quickConclusion("failed", failed1, failed2), 8 * time.Minute,
			"2 posts to the room, 0 copies to s1, 0 to s2"},
		"gc's first delivery ends late, in the new one": {quickAnswer, quickConclusion("delivered", s1, s2), 2 * time.Minute,
			"1 posts to the room, 0 copies to s1, 0 to s2"},
		"the same after 15 seconds without rows": {quickNoRows, quickConclusion("delivered", s1, s2), 2 * time.Minute,
			"1 posts to the room, 0 copies to s1, 0 to s2"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := quickRoom(t, tc.answer, "s1", "s2")
			rig.landedFor = map[string]time.Time{"s2": rig.start.Add(40 * time.Second), "s1": rig.start.Add(tc.shown)}
			m, id := rig.ledgerLine()
			rig.drains(m, "next", 10*time.Second, 20*time.Second, 5*time.Second)
			rig.conclude("concluded", tc.conclusion)
			rig.mu.Lock()
			rig.answer = strings.Replace(quickConclusion("delivered", s1, s2), "ir-quick", "ir-again", 1) // to a second post
			rig.mu.Unlock()
			rig.drains(m, "next", 25*time.Second, 85*time.Second, 10*time.Second)
			rig.drains(m, "next", 2*time.Minute, 12*time.Minute, time.Minute)
			if got := rig.given(); got != tc.want || ackedEntry(m, id).State != "acked" {
				t.Errorf("%s, the ledger says %s, want %s and the acknowledgement", got, ackedEntry(m, id).State, tc.want)
			}
		})
	}
}

// Nobody can tell which incarnation got a delivery that ended after the restart.
// When the new one has not shown the line three minutes later, it gets a copy, and
// one mail says that nobody had seen the line until then.
func TestADeliveryThatTheLastIncarnationTookIsReplaced(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(40 * time.Second)}
	m, id := rig.ledgerLine()
	rig.drains(m, "next", 10*time.Second, 20*time.Second, 5*time.Second)
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
	rig.drains(m, "next", 25*time.Second, 3*time.Minute, 15*time.Second)
	if got := rig.given(); got != "1 posts to the room, 0 copies to s1, 0 to s2" {
		t.Fatalf("within the three minutes: %s, want no copy yet", got)
	}
	rig.landedFor["s1"] = rig.now.Add(time.Minute)
	rig.drains(m, "next", 195*time.Second, 6*time.Minute, 15*time.Second)
	if got := rig.given(); got != "1 posts to the room, 1 copies to s1, 0 to s2" || ackedEntry(m, id).State != "acked" {
		t.Errorf("%s, the ledger says %s, want one copy, acknowledged", got, ackedEntry(m, id).State)
	}
	if rig.unseenMails != 1 || rig.lossMails.Load() != 0 {
		t.Errorf("%d unseen and %d loss mails, want the one about the three minutes", rig.unseenMails, rig.lossMails.Load())
	}
}

// The three minutes count from gc's last word also for a copy of its own, and not
// from gc's first answer to it.
func TestTheThreeMinutesOfACopyCountFromItsLastWord(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.mu.Lock()
	rig.directQueue = directAnswer(quickAnswer)
	rig.mu.Unlock()
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 5*time.Second, time.Second) // the hold loop's copy goes out
	rig.conclude("pending", "")
	rig.drains(m, "next", 10*time.Second, 4*time.Minute, 10*time.Second)
	rig.mu.Lock()
	rig.directQueue = directAnswer(quickConclusion("delivered", quickMember("s1", "delivered", 90)))
	rig.mu.Unlock()
	rig.conclude("concluded", "")
	rig.drains(m, "next", 245*time.Second, 7*time.Minute, 15*time.Second)
	if got := rig.given(); got != "1 posts to the room, 1 copies to s1, 0 to s2" {
		t.Fatalf("within three minutes of the last word: %s, want no other copy", got)
	}
	rig.drains(m, "next", 430*time.Second, 440*time.Second, 10*time.Second)
	if got := rig.given(); got != "1 posts to the room, 2 copies to s1, 0 to s2" {
		t.Errorf("after them: %s, want the ledger's copy", got)
	}
}

// The wait of one incarnation says nothing of the next one: that one began after
// gc's last word, so the copy went to another, and it gets the line at once.
func TestASecondRestartAfterTheLastWordDoesNotWait(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.drains(m, "next", 10*time.Second, 20*time.Second, 5*time.Second)
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
	rig.drains(m, "next", 25*time.Second, 35*time.Second, 5*time.Second)
	rig.now = rig.start.Add(45 * time.Second)
	if n := m.drainForIncarnation(t.Context(), "s1", "third", "poll"); n != 1 {
		t.Errorf("the third incarnation got %d copies (%s), want its one at once", n, rig.given())
	}
}

// replayed brings the ledger to its direct replay: gc served s1, which restarted
// two minutes after the post without having read the line.
func (rig *queuedLineRig) replayed(answer string) (*ackedDeliveryManager, string) {
	rig.t.Helper()
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, id := rig.ledgerLine()
	rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
	rig.conclude("concluded", quickConclusion("delivered", quickMember("s1", "delivered", 90), quickMember("s2", "delivered", 90)))
	rig.walk(30*time.Second, 50*time.Second, 10*time.Second)
	rig.mu.Lock()
	rig.directQueue = answer
	rig.mu.Unlock()
	rig.now = rig.start.Add(2 * time.Minute)
	if n := m.drainForIncarnation(rig.t.Context(), "s1", "next", "poll"); n != 1 {
		rig.t.Fatalf("the ledger replayed %d lines, want the one", n)
	}
	return m, id
}

// gc can answer the ledger's direct replay with pending as well, in each form it
// has. The copy is then followed to its end like any other.
func TestAReplayThatGCAnswersWithPendingIsFollowed(t *testing.T) {
	for name, answer := range map[string]string{
		"no rows after 15 seconds": directAnswer(quickNoRows),
		"a quick answer":           directAnswer(quickAnswer),
		"in gc's queue":            gcQueuedAnswer("ir-direct", 90),
	} {
		t.Run(name+", and s1 reads it", func(t *testing.T) {
			rig := quickRoom(t, quickAnswer, "s1", "s2")
			m, id := rig.replayed(answer)
			rig.conclude("pending", "") // gc is still at it when s1 has read it
			rig.landedFor["s1"] = rig.now.Add(10 * time.Second)
			rig.drains(m, "next", 125*time.Second, 145*time.Second, 5*time.Second)
			if state := ackedEntry(m, id).State; state != "acked" {
				t.Errorf("the ledger says %s after s1 showed the replay, want it acknowledged", state)
			}
			rig.drains(m, "next", 3*time.Minute, 5*time.Minute, time.Minute)
			rig.drains(m, "third", 6*time.Minute, 38*time.Minute, 8*time.Minute)
			if got := rig.given(); got != "1 posts to the room, 1 copies to s1, 0 to s2" || rig.unseenMails != 0 || rig.lossMails.Load() != 0 {
				t.Errorf("%s, %d unseen and %d loss mails, want the one replay and no mail", got, rig.unseenMails, rig.lossMails.Load())
			}
		})
		for rows, failed := range map[string]string{"": quickConclusion("failed", quickMember("s1", "failed", 0)), " without a row": `{"receipt_id":"ir-quick","status":"failed"}`} {
			t.Run(name+", and gc's send fails"+rows, func(t *testing.T) {
				rig := quickRoom(t, quickAnswer, "s1", "s2")
				m, id := rig.replayed(answer)
				rig.mu.Lock()
				rig.directPoll, rig.directQueue = directAnswer(failed), landsNext
				rig.mu.Unlock()
				rig.landedFor["s1"] = rig.now.Add(2 * time.Minute)
				rig.drains(m, "next", 125*time.Second, 6*time.Minute, 20*time.Second)
				if got := rig.given(); got != "1 posts to the room, 2 copies to s1, 0 to s2" || ackedEntry(m, id).State != "acked" || rig.lossMails.Load() != 0 {
					t.Errorf("%s, the ledger says %s, %d loss mails, want another copy after the lost one", got, ackedEntry(m, id).State, rig.lossMails.Load())
				}
			})
		}
	}
}

// The ledger reads the target's transcript before it replays, and it knows a
// direct copy there: the observer need not have looked in between.
func TestTheLedgerKnowsADirectCopyInTheTranscript(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.transcripts = true
	m, id := rig.replayed("")
	rig.landedFor["s1"] = rig.now.Add(time.Second)
	rig.now = rig.now.Add(time.Minute)
	m.drainForIncarnation(t.Context(), "s1", "third", "poll")
	if got := rig.given(); got != "1 posts to the room, 1 copies to s1, 0 to s2" || ackedEntry(m, id).State != "acked" {
		t.Errorf("%s, the ledger says %s, want no second copy", got, ackedEntry(m, id).State)
	}

	// The same for the copy that the hold loop sent after gc failed for s1.
	rig = quickRoom(t, quickAnswer, "s1", "s2")
	rig.transcripts = true
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, id = rig.ledgerLine()
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 15*time.Second, 5*time.Second)
	rig.landedFor["s1"] = rig.now
	rig.now = rig.now.Add(time.Minute)
	m.drainForIncarnation(t.Context(), "s1", "next", "poll")
	if got := rig.given(); got != "1 posts to the room, 1 copies to s1, 0 to s2" || ackedEntry(m, id).State != "acked" {
		t.Errorf("%s, the ledger says %s, want the hold loop's copy acknowledged", got, ackedEntry(m, id).State)
	}
}

// The new s1 can answer the replay in Slack, or show it in the very pass that
// ends the wait for the first copy. Neither gives a mail about that one.
func TestTheProofOfAReplayCountsInTheSamePass(t *testing.T) {
	t.Run("a reaction, while the transcript is not there", func(t *testing.T) {
		rig := quickRoom(t, quickAnswer, "s1", "s2")
		rig.replayed(landsNext) // its receipt sorts behind ir-quick
		rig.now = rig.now.Add(10 * time.Second)
		rig.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: "C1", MessageTS: rig.ts, SessionID: "s1", Emoji: "eyes"})
		rig.walk(135*time.Second, 6*time.Minute, 45*time.Second)
		if rig.unseenMails != 0 {
			t.Errorf("%d unseen mails for %v, want none", rig.unseenMails, rig.unseenRows)
		}
	})
	t.Run("the pass of the deadline", func(t *testing.T) {
		rig := quickRoom(t, quickAnswer, "s1", "s2")
		rig.replayed(landsNext) // its receipt sorts behind ir-quick
		rig.landedFor["s1"] = rig.now.Add(time.Second)
		rig.walk(6*time.Minute, 6*time.Minute, time.Minute)
		if rig.unseenMails != 0 {
			t.Errorf("%d unseen mails for %v, want none", rig.unseenMails, rig.unseenRows)
		}
	})
}

// The target's acknowledgement does not take from s2 the carry over a handoff:
// the ledger's replay went to s1 alone.
func TestTheTargetsAcknowledgementLeavesTheOthersTheirCarry(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	m, id := rig.replayed("")
	if _, err := m.AckExplicit(t.Context(), id, "s1", "next"); err != nil {
		t.Fatal(err)
	}
	row := inboundJournalRecord{Channel: "C1", MessageTS: rig.ts, IncarnationKey: "first"}
	if m.coversHandoff(row, "s2") || !m.coversHandoff(row, "s1") {
		t.Errorf("the ledger covers a handoff of s2 %t and of s1 %t, want only s1", m.coversHandoff(row, "s2"), m.coversHandoff(row, "s1"))
	}
}

// A line that was given up while its replay was on the way is no loss any more
// once the replay is read. And the hold loop has the verdict before the journal
// has the row: a crash between the two loses nothing.
func TestAReplayClosesTheLossOfTheCopyBeforeIt(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.conclude("concluded", quickConclusion("pending", quickMember("s1", "pending", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
	rig.drains(m, "next", time.Minute, 31*time.Minute, 5*time.Minute)
	rig.drains(m, "next", 32*time.Minute, 32*time.Minute, time.Minute)
	if e := rig.entry(); rig.lossMails.Load() != 1 || e.DeadLetteredAt.IsZero() || len(rig.direct["s1"]) != 1 {
		t.Fatalf("%d loss mails, given up at %s, %s, want the loss and the replay", rig.lossMails.Load(), e.DeadLetteredAt, rig.given())
	}
	rig.landedFor["s1"] = rig.now.Add(time.Second)
	rig.drains(m, "next", 33*time.Minute, 35*time.Minute, time.Minute)
	if e := rig.entry(); e.DeliveredAt.IsZero() || rig.lossMails.Load() != 1 {
		t.Errorf("delivered at %s after %d loss mails, want the loss closed by the proof of the replay", e.DeliveredAt, rig.lossMails.Load())
	}
}

// gc's last word on a copy for one session can come without rows.
func TestAConclusionWithoutRowsSpeaksForTheOneSession(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	rig.directQueue = directAnswer(quickAnswer)
	m, _ := rig.ledgerLine()
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 5*time.Second, 5*time.Second)
	rig.mu.Lock()
	rig.directQueue = `{"receipt_id":"ir-direct","status":"delivered","delivered_bytes":90,"expected_bytes":90}`
	rig.mu.Unlock()
	rig.walk(10*time.Second, 25*time.Second, 5*time.Second)
	rig.now = rig.start.Add(2 * time.Minute)
	if n := m.drainForIncarnation(t.Context(), "s1", "next", "poll"); n != 1 {
		t.Errorf("the next incarnation got %d copies (%s), want one: the hold loop's went to the last one", n, rig.given())
	}
}

// The hold loop's copy for the new incarnation is an attempt of the ledger for it:
// its reaction acknowledges the line.
func TestTheAttemptOfAHoldLoopCopyIsNoted(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.drains(m, "next", 10*time.Second, 10*time.Second, time.Second)
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.drains(m, "next", 15*time.Second, 25*time.Second, 5*time.Second)
	if rig.given() != "1 posts to the room, 1 copies to s1, 0 to s2" || !m.AckFromSessionAct(t.Context(), "C1", rig.ts, "", "s1", "next", "reaction") {
		t.Errorf("%s, and the reaction of the new s1 did not acknowledge the line", rig.given())
	}
}

// gc can hold the replay in its queue for thirty minutes of its own. Another
// restart in that time does not get a second copy.
func TestTheWindowOfAReplayStartsWithTheReplay(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	m, _ := rig.replayed(gcQueuedAnswer("ir-direct", 90))
	rig.drains(m, "next", 10*time.Minute, 28*time.Minute, 6*time.Minute)
	rig.now = rig.start.Add(31 * time.Minute)
	if n := m.drainForIncarnation(t.Context(), "s1", "third", "poll"); n != 0 {
		t.Errorf("%d copies for the third incarnation (%s), want none while gc has the replay in its queue", n, rig.given())
	}
}

// The hold loop's own copy for s1 has ended when the ledger replays. The replay is
// followed all the same: gc's send fails, and s1 gets another one.
func TestAReplayTakesThePlaceOfACopyThatEnded(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 25*time.Second, 10*time.Second)
	rig.mu.Lock()
	rig.directQueue = directAnswer(quickAnswer)
	rig.mu.Unlock()
	rig.now = rig.start.Add(2 * time.Minute)
	if n := m.drainForIncarnation(t.Context(), "s1", "next", "poll"); n != 1 {
		t.Fatalf("%d replays (%s), want one", n, rig.given())
	}
	rig.conclude("concluded", directAnswer(quickConclusion("failed", quickMember("s1", "failed", 0))))
	rig.mu.Lock()
	rig.directQueue = ""
	rig.mu.Unlock()
	rig.drains(m, "next", 125*time.Second, 145*time.Second, 10*time.Second)
	if got := rig.given(); got != "1 posts to the room, 3 copies to s1, 0 to s2" {
		t.Errorf("%s, want the hold loop's copy, the replay, and the one after it failed", got)
	}
}

// The hold loop does not read the proof of a replay back from the journal. So it
// hears of it first: a crash before the row is written loses nothing.
func TestTheHoldLoopHearsOfAReplayBeforeTheJournal(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{}
	rig.ledgerLine()
	j := rig.cfg.inboundJournal
	if err := j.append(inboundJournalRecord{Phase: "ingestion", Status: "ingested", Channel: "C1", MessageTS: rig.ts, ReceiptID: "ir-direct", PayloadSHA256: "a-digest",
		ProofKind: "session", IncarnationKey: "next", TargetSessions: []string{"s1"}, HandoffSessions: []string{"s1"}, DeliveredAt: rig.now}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	for _, file := range files {
		if err := os.Chmod(file, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.o.step(t.Context()); err == nil {
		t.Fatal("the journal took the row, want it to fail")
	}
	if proven := rig.entry().QueuedHandoff.Proven; !slices.Contains(proven, "s1") {
		t.Errorf("the hold loop has the proof of %q, want s1", proven)
	}
}

// The hold loop gave up its own copy for s1, with a mail. The ledger's replay does
// not take that loss from the list before s1 has read it.
func TestAReplayLeavesALossOpenUntilItIsRead(t *testing.T) {
	rig := quickRoom(t, quickAnswer, "s1", "s2")
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(20 * time.Second)}
	m, _ := rig.ledgerLine()
	rig.mu.Lock()
	rig.directQueue = gcQueuedAnswer("ir-direct", 90)
	rig.mu.Unlock()
	rig.conclude("concluded", quickConclusion("partial", quickMember("s1", "failed", 0), quickMember("s2", "delivered", 90)))
	rig.walk(5*time.Second, 15*time.Second, 5*time.Second)
	rig.walk(5*time.Minute, 40*time.Minute, 5*time.Minute)
	own := func() inboundRecoveryEntry {
		return rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s1"]
	}
	if own().DeadLetteredAt.IsZero() || rig.lossMails.Load() != 1 {
		t.Fatalf("given up at %s with %d loss mails, want the one loss", own().DeadLetteredAt, rig.lossMails.Load())
	}
	rig.mu.Lock()
	rig.directQueue = gcQueuedAnswer("ir-z", 90)
	rig.mu.Unlock()
	rig.now = rig.start.Add(41 * time.Minute)
	if n := m.drainForIncarnation(t.Context(), "s1", "next", "poll"); n != 1 || own().DeadLetteredAt.IsZero() || !own().DeliveredAt.IsZero() {
		t.Fatalf("%d replays, the loss given up at %s and closed at %s, want one replay and the loss open", n, own().DeadLetteredAt, own().DeliveredAt)
	}
	rig.landedFor["s1"] = rig.now
	rig.walk(42*time.Minute, 43*time.Minute, 30*time.Second)
	if own().DeliveredAt.IsZero() || rig.lossMails.Load() != 1 {
		t.Errorf("closed at %s with %d loss mails, want the loss closed by the replay", own().DeliveredAt, rig.lossMails.Load())
	}
}
