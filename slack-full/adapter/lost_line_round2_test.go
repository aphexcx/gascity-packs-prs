package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The second copy of a line goes out only where it should, and a line that is given up
// is told (gp-fw79y). The rig is the one of lost_line_test.go.

const olderWords = "the blue ladder stands behind the mill"

func slackTSOf(at time.Time) string { return fmt.Sprintf("%d.%06d", at.Unix(), at.Nanosecond()/1000) }

// newFoldedRig posts two lines as one text, through the real coalescer: one that is four
// minutes old and is marked for it, and a fresh one, which gives the post its number.
func newFoldedRig(t *testing.T, mode string) (r *lostLineRig, older string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond) // the coalescer marks by the real clock
	r = newLostLineRigAt(t, "room", now, slackTSOf(now))
	r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
	first := r.message(olderWords)
	first.ProviderMessageID = slackTSOf(now.Add(-4 * time.Minute))
	first.Actor = externalActor{ID: "UTEST2", DisplayName: "Person Two"}
	r.fold(first, r.message(lostWords))
	text := r.text()
	mark := strings.Index(text, lateLineMark)
	if mark < 0 || mark > strings.Index(text, olderWords) || strings.Index(text, olderWords) > strings.Index(text, lostWords) {
		t.Fatalf("the post is not an older line with its mark and a fresh one: %q", text)
	}
	return r, first.ProviderMessageID
}

func (r *lostLineRig) coalescer() *inboundCoalescer {
	c := r.cfg.coalescer
	c.deliver = func(channel string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(r.cfg, channel, batch)
	}
	return c
}

func (r *lostLineRig) fold(lines ...externalInboundMessage) {
	c := r.coalescer()
	for _, line := range lines {
		c.enqueue(lostRoom, pendingChannelInbound{inbound: line})
	}
	c.flushAheadOf(lostRoom, "")
}

func (r *lostLineRig) mailCount() int { return strings.Count(r.mails(), "\n--dedup\n") }

func (r *lostLineRig) mustHaveMailed(n int) {
	r.t.Helper()
	if got := r.mailCount(); got != n {
		r.t.Fatalf("%s after the hand-off %d mails went out, want %d: %s", r.now.Sub(r.base), got, n, r.mails())
	}
}

// Number 1. The post stands on the session's queue record and nowhere else.
func TestFoldedPostThatWaitsIsNotSentAgain(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, paste := range []string{"whole", "without its line breaks"} {
			t.Run(mode+"/"+paste, func(t *testing.T) {
				r, _ := newFoldedRig(t, mode)
				text := r.text()
				if paste != "whole" {
					text = strings.ReplaceAll(text, "\n", "")
				}
				r.queued("enqueue", text, r.base.Add(2*time.Second))
				r.until(ingestionWindow + ingestionPollInterval)
				r.mustHaveSent(0)
				r.mustSay("delivered_unseen", "the session's own input queue")
				r.until(40 * time.Minute)
				r.mustHaveSent(0)
			})
		}
	}
}

func (r *lostLineRig) answered(ts string) {
	r.cfg.inboundJournal.recordSessionAct(ingestionSessionAct{Kind: "reaction", Source: "session_react", Channel: lostRoom, MessageTS: ts, SessionID: lostSession, Emoji: "mag", Timestamp: r.now})
}

// oneCopyOf is the one second copy that went out. It has some words, not the others, and
// says that it can be a repeat.
func (r *lostLineRig) oneCopyOf(ts string, words, gone []string) string {
	r.t.Helper()
	copies := r.copies()
	if len(copies) != 1 {
		r.t.Fatalf("%s after the hand-off %d second copies went out, want 1: %q", r.now.Sub(r.base), len(copies), copies)
	}
	for _, w := range words {
		if strings.Count(copies[0], w) != 1 {
			r.t.Fatalf("the second copy does not have %q once: %q", w, copies[0])
		}
	}
	for _, w := range gone {
		if strings.Contains(copies[0], w) {
			r.t.Fatalf("the second copy has %q: %q", w, copies[0])
		}
	}
	for _, want := range []string{lateLineMark, lateLineTwice + " " + lateLineFirst, "Message id: " + ts + "\n", "reply-to " + ts} {
		if !strings.Contains(copies[0], want) {
			r.t.Fatalf("the second copy does not say %q: %q", want, copies[0])
		}
	}
	return copies[0]
}

// Number 2. Of a post of two lines one was deleted or answered. Its words do not go out
// again, and the line beside it is not lost.
func TestFoldedPostGoesOutAgainWithoutTheLineThatIsOver(t *testing.T) {
	for name, tc := range map[string]struct {
		change    func(r *lostLineRig, older string)
		olderLeft bool
	}{
		"the older one was deleted":  {func(r *lostLineRig, older string) { r.cfg.coalescer.markDeleted(lostRoom, older) }, false},
		"the newer one was deleted":  {func(r *lostLineRig, _ string) { r.cfg.coalescer.markDeleted(lostRoom, r.ts) }, true},
		"the older one was answered": {func(r *lostLineRig, older string) { r.answered(older) }, false},
		"the newer one was answered": {func(r *lostLineRig, _ string) { r.answered(r.ts) }, true},
	} {
		for _, mode := range []string{"full", "minimal"} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", name, mode, restart), func(t *testing.T) {
					r, older := newFoldedRig(t, mode)
					r.until(time.Minute)
					tc.change(r, older)
					if restart {
						r.restart()
					}
					r.until(ingestionWindow + ingestionPollInterval)
					ts, left, gone := r.ts, lostWords, olderWords
					if tc.olderLeft {
						ts, left, gone = older, olderWords, lostWords
					}
					copied := r.oneCopyOf(ts, []string{left}, []string{gone, deletedBySenderNotice})
					if restart {
						r.restart()
					}
					r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, copied))
					r.until(40 * time.Minute)
					r.oneCopyOf(ts, []string{left}, []string{gone})
					if r.last("ingested") == nil {
						t.Error("the copy that the session read is not on record")
					}
					r.mustHaveMailed(0)
				})
			}
		}
	}
}

// Number 2 and number 1. The first copy still waits with all its lines.
func TestFoldedPostThatWaitsIsNotSentAgainInPart(t *testing.T) {
	for _, mode := range []string{"full", "minimal"} {
		for _, newest := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/the newest was deleted=%t", mode, newest), func(t *testing.T) {
				r, older := newFoldedRig(t, mode)
				r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
				if newest {
					older = r.ts
				}
				r.cfg.coalescer.markDeleted(lostRoom, older)
				r.until(40 * time.Minute)
				if got := r.copies(); len(got) != 0 {
					t.Fatalf("a second copy went out beside the first: %q", got)
				}
				r.mustSay("delivered_unseen", "the session's own input queue")
			})
		}
	}
}

// Number 2. Of three lines the middle one is over, and the two others go out as one post.
func TestFoldedPostOfThreeLinesKeepsTheTwoOthers(t *testing.T) {
	const third = "the brown barrel rolls to the harbour"
	for _, mode := range []string{"full", "minimal"} {
		for _, waits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/waits=%t", mode, waits), func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				r := newLostLineRigAt(t, "room", now, slackTSOf(now))
				r.cfg.injectionMode, r.obs.cfg.injectionMode = mode, mode
				first, middle := r.message(olderWords), r.message(third)
				first.ProviderMessageID, middle.ProviderMessageID = slackTSOf(now.Add(-4*time.Minute)), slackTSOf(now.Add(-time.Second))
				r.fold(first, middle, r.message(lostWords))
				if waits {
					r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
				}
				r.cfg.coalescer.markDeleted(lostRoom, middle.ProviderMessageID)
				r.until(ingestionWindow + ingestionPollInterval)
				if waits {
					if got := r.copies(); len(got) != 0 {
						t.Fatalf("a second copy went out beside the first: %q", got)
					}
					return
				}
				copied := r.oneCopyOf(r.ts, []string{olderWords, lostWords}, []string{third})
				if mode == "full" && !strings.Contains(copied, "[2 messages in ") {
					t.Errorf("the copy does not say that it has two messages: %q", copied)
				}
			})
		}
	}
}

// Number 2. Nothing is left of the post: every line was deleted or answered.
func TestFoldedPostOfWhichNothingIsLeftIsNotSentAgain(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.until(time.Minute)
	r.answered(older)
	r.cfg.coalescer.markDeleted(lostRoom, r.ts)
	r.until(40 * time.Minute)
	if got := r.copies(); len(got) != 0 {
		t.Fatalf("a second copy went out: %q", got)
	}
	r.mustSay("delivered_unseen", "answered or deleted")
}

// Number 2. Every line was deleted. A line alone goes out as the notice of that, and is
// known as read.
func TestDeletedLinesLeaveNoFalseMail(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.until(time.Minute)
	r.cfg.coalescer.markDeleted(lostRoom, older)
	r.cfg.coalescer.markDeleted(lostRoom, r.ts)
	r.restart()
	r.until(40 * time.Minute)
	if got := r.copies(); len(got) != 0 {
		t.Fatalf("a second copy of nothing went out: %q", got)
	}
	r.mustSay("delivered_unseen", "answered or deleted")

	r = newLostLineRig(t, "room")
	r.until(time.Minute)
	r.cfg.inboundRecovery.redact(lostRoom, lostTS)
	r.until(4 * time.Minute)
	if got := r.copies(); len(got) != 1 {
		t.Fatalf("%d copies of the notice, want 1", len(got))
	}
	r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, r.copies()[0]))
	r.until(40 * time.Minute)
	r.mustHaveMailed(0)
}

// Number 2. The session read the part of the post that was left, and began its next
// conversation before the adapter looked.
func TestPartOfAPostIsKnownInTheConversationThatEnded(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.until(time.Minute)
	r.cfg.coalescer.markDeleted(lostRoom, older)
	r.until(ingestionWindow + ingestionPollInterval)
	copied := r.oneCopyOf(r.ts, []string{lostWords}, []string{olderWords})
	r.queue = append(r.queue, fakeUserEntry(lostConv, "second", r.now, copied), fakeAssistantEntry(lostConv, "done", r.now.Add(time.Second), "end_turn"))
	keepRaw(t, r.cfg.claudeProjectsDir, r.queue)
	r.city.setActiveConv("conv-lost-2")
	r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now.Add(2*time.Second), "a new start"))
	r.until(20 * time.Minute)
	r.oneCopyOf(r.ts, []string{lostWords}, []string{olderWords})
	if r.last("ingested") == nil {
		t.Error("the copy that the ended conversation read is not on record")
	}
}

// Number 2. The session answers a line while the adapter looks for the first copy.
func TestLineThatIsAnsweredDuringTheLookDoesNotGoOut(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.until(ingestionWindow - time.Second)
	fetch, reads := r.obs.fetch, 0
	r.obs.fetch = func(ctx context.Context, session string) ([]json.RawMessage, error) {
		if reads++; reads == 2 {
			r.answered(older)
		}
		return fetch(ctx, session)
	}
	r.until(5 * time.Minute)
	r.oneCopyOf(r.ts, []string{lostWords}, []string{olderWords})
}

// Number 2 and number 6. What is left of the post is a reaction.
func TestFoldedPostOfWhichAReactionIsLeftIsNotSentAgain(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := newLostLineRigAt(t, "room", now, slackTSOf(now))
	line, reaction := r.message(lostWords), r.message("reacted :+1:")
	line.ProviderMessageID = slackTSOf(now.Add(-time.Second))
	reaction.Actor = externalActor{ID: "UTEST2", DisplayName: reactionActorPrefix + "Person Two", IsBot: true}
	c := r.coalescer()
	c.enqueue(lostRoom, pendingChannelInbound{inbound: line})
	c.admitReaction(lostRoom, pendingChannelInbound{inbound: reaction}, true)
	c.flushAheadOf(lostRoom, "")
	r.answered(line.ProviderMessageID)
	r.until(40 * time.Minute)
	if got := r.copies(); len(got) != 0 {
		t.Fatalf("a reaction went out alone: %q", got)
	}
	r.mustSay("delivered_unseen", "no person's line")
}

// Number 2. The next conversation of the session is given the post by the same road.
func TestFoldedPostGoesToTheNextConversationWithoutTheLineThatIsOver(t *testing.T) {
	r, older := newFoldedRig(t, "full")
	r.until(time.Minute)
	r.cfg.coalescer.markDeleted(lostRoom, older)
	r.city.setActiveConv("conv-lost-2")
	r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now, "a new start"))
	r.until(2 * time.Minute)
	if got := r.copies(); len(got) != 1 || strings.Contains(got[0], olderWords) || !strings.Contains(got[0], lostWords) {
		t.Fatalf("copies for the next conversation %q, want one of the line that is left", got)
	}
}

// Number 4. A line of one sign cannot be told from another text that names it.
func TestShortLineIsNotTakenForSeen(t *testing.T) {
	for _, words := range []string{"1", "?"} {
		for _, place := range []string{"in the session", "in the session's queue"} {
			t.Run(words+"/"+place, func(t *testing.T) {
				r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
				r.words = words
				r.post(words, nil)
				reply := fakeExtmsgReminder(lostRoom, "Person Two", "we meet at 11", "1768645240.000100", lostTS)
				r.until(time.Minute)
				if place == "in the session" {
					r.entry(fakeQueuedCommandEntry(lostConv, "a-reply", r.now, reply))
				} else {
					r.queued("enqueue", reply, r.now)
				}
				r.until(ingestionWindow + ingestionPollInterval)
				r.mustSay("delivered_unseen", "too few words")
				r.until(ingestionQueuedWindow - time.Second)
				if got := r.copies(); len(got) != 0 {
					t.Fatalf("a second copy went out while nobody could tell: %q", got)
				}
				r.until(ingestionQueuedWindow + time.Minute)
				if got := r.copies(); len(got) != 1 {
					t.Fatalf("%d second copies half an hour after the hand-off, want 1", len(got))
				}
			})
		}
		t.Run(words+"/its own record", func(t *testing.T) {
			r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
			r.words = words
			r.post(words, nil)
			r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
			r.until(40 * time.Minute)
			if got := r.copies(); len(got) != 0 {
				t.Fatalf("a second copy went out beside the first: %q", got)
			}
			r.mustSay("delivered_unseen", "the session's own input queue")
		})
	}
}

// Number 4. The words of the reminder around another line are not the line's.
func TestLostLineIsNotFoundInAReminder(t *testing.T) {
	for _, words := range []string{"New message in shared conversation", "Person Two human", "1768645200", "To reply in that channel"} {
		t.Run(words, func(t *testing.T) {
			r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
			r.words = words
			r.post(words, nil)
			msg := r.message("something else")
			msg.ProviderMessageID, msg.ReplyToMessageID = "1768645240.000100", lostTS
			r.until(time.Minute)
			r.entry(fakeQueuedCommandEntry(lostConv, "a-reply", r.now, fakeExtmsgReminder(lostRoom, "Person Two", "something else", "1768645240.000100", lostTS)))
			r.entry(fakeQueuedCommandEntry(lostConv, "a-reply-by-handle", r.now, renderAliasDispatch(r.cfg, msg, "one")))
			r.until(ingestionQueuedWindow + time.Minute)
			if got := r.copies(); len(got) != 1 {
				t.Fatalf("%d second copies, want 1: the session has another line's reminders and not this one's", len(got))
			}
		})
	}
}

// Number 4. A record of the session's queue says that a line waits only from the hand-off
// on, and only until the line left the queue.
func TestLostLineIsHeldByAWaitingRecordAlone(t *testing.T) {
	second := func(n time.Duration) func(r *lostLineRig) time.Time {
		return func(r *lostLineRig) time.Time { return r.base.Add(n * time.Second) }
	}
	type record struct {
		operation string
		text      bool
		at        func(r *lostLineRig) time.Time
	}
	for name, tc := range map[string]struct {
		records []record
		copies  int
	}{
		"it is from before the hand-off":  {[]record{{"enqueue", true, second(-600)}}, 1},
		"the line was taken out":          {[]record{{"enqueue", true, second(2)}, {"remove", true, second(5)}}, 1},
		"the queue is empty since":        {[]record{{"enqueue", true, second(2)}, {"dequeue", false, second(5)}, {"dequeue", false, second(6)}}, 1},
		"something was taken out":         {[]record{{"enqueue", true, second(2)}, {"dequeue", false, second(5)}}, 0},
		"the line was put in again":       {[]record{{"enqueue", true, second(2)}, {"remove", true, second(5)}, {"enqueue", true, second(6)}}, 0},
		"a record right before the reply": {[]record{{"enqueue", true, second(-1)}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			for _, rec := range tc.records {
				text := ""
				if rec.text {
					text = r.text()
				}
				r.queued(rec.operation, text, rec.at(r))
			}
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustHaveSent(tc.copies)
			r.until(20 * time.Minute)
			r.mustHaveSent(tc.copies)
		})
	}
}

// Number 5. The mail at three minutes said why the line is held. When it is given up later,
// one more says that, once, whenever the adapter starts anew.
func TestLostLineThatWasHeldAndIsGivenUpIsToldOnceMore(t *testing.T) {
	for _, restart := range []time.Duration{0, 9 * time.Minute, 12 * time.Minute, 20 * time.Minute} {
		t.Run(fmt.Sprintf("restart after %s", restart), func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.city.pane = strings.Replace(emptyInputLine, "❯ ", "❯ [Pasted text #1 +20 lines]", 1)
			startAt := func(age time.Duration) {
				r.until(age)
				if age == restart {
					r.restart()
				}
			}
			startAt(9 * time.Minute)
			r.until(10 * time.Minute)
			r.mustHaveSent(0)
			r.mustHaveMailed(1)
			held := r.mails()
			r.city.pane = emptyInputLine
			startAt(12 * time.Minute)
			r.mustHaveSent(1)
			startAt(20 * time.Minute)
			r.until(21 * time.Minute)
			r.mustSay("delivered_unseen", "a second copy went out")
			r.mustHaveMailed(2)
			told := strings.TrimPrefix(r.mails(), held)
			for _, want := range []string{"a second copy went out", lostTS, lostSession, "given up"} {
				if !strings.Contains(told, want) {
					t.Errorf("the second mail does not say %q: %s", want, told)
				}
			}
			r.until(3 * time.Hour)
			r.mustHaveSent(1)
			r.mustHaveMailed(2)
		})
	}
}

// Number 5. gc did not take the second mail: it goes out again, and once.
func TestLostLineIsToldAgainWhenGCDidNotTakeTheMail(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.city.pane = strings.Replace(emptyInputLine, "❯ ", "❯ [Pasted text #1 +20 lines]", 1)
	r.until(10 * time.Minute)
	r.mustHaveMailed(1)
	r.city.pane = emptyInputLine
	notify, tries := r.obs.notify, 0
	r.obs.notify = func(ctx context.Context, rows []inboundJournalRecord) error {
		if tries++; tries < 3 {
			return errors.New("gc did not answer")
		}
		return notify(ctx, rows)
	}
	for r.now.Before(r.base.Add(25 * time.Minute)) {
		r.now = r.now.Add(ingestionPollInterval)
		_ = r.obs.step(t.Context()) // says that the mail failed
	}
	r.mustHaveMailed(2)
	if tries != 3 {
		t.Errorf("%d tries, want 3: two that failed and one", tries)
	}
}

// Number 5, and the wait. A line that waits to the end of its two hours is given up for its
// age, also when the adapter did not run at that time.
func TestLostLineThatWaitsToTheEndIsToldOnceMore(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%t", stopped), func(t *testing.T) {
			r := newLostLineRig(t, "room")
			r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
			r.until(20 * time.Minute)
			r.mustHaveMailed(1)
			if stopped {
				r.now = r.base.Add(150 * time.Minute)
				r.restart()
			}
			r.until(3 * time.Hour)
			r.mustHaveSent(0)
			r.mustSay("delivered_unseen", "for its age")
			r.mustHaveMailed(2)
			if got := r.mails(); !strings.Contains(got, "for its age") {
				t.Errorf("no mail says that the line was given up for its age: %s", got)
			}
			reads := r.reads()
			r.until(3*time.Hour + 10*time.Minute)
			if r.reads() != reads {
				t.Error("the adapter still looks for a line that it gave up")
			}
		})
	}
}

// Number 5. Each reason stands beside the message and the session that it is about, and
// says since when the line waits. What does not fit is counted.
func TestUnseenMailSaysWhichReasonIsWhose(t *testing.T) {
	r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
	row := func(ts, session, reason string) inboundJournalRecord {
		rec := ingestionTestRecord(ts, r.base, "words of "+ts)
		rec.TargetSessions, rec.Reason = []string{session}, reason
		return rec
	}
	if err := r.obs.mailUnseen(t.Context(), []inboundJournalRecord{
		row("100.1", "sess-one", whyInputLine), row("100.1", "sess-two", whySessionQueue), row("100.2", "sess-one", whyGCQueue),
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"100.1", "sess-one", whyInputLine}, {"100.1", "sess-two", whySessionQueue}, {"100.2", "sess-one", whyGCQueue}} {
		if !slices.ContainsFunc(strings.Split(r.mails(), "\n"), func(line string) bool {
			return !slices.ContainsFunc(append(want, "2026-01-17T10:20:14Z"), func(part string) bool { return !strings.Contains(line, part) })
		}) {
			t.Errorf("no line of the mail has %q together: %s", want, r.mails())
		}
	}

	before := len(r.mails())
	var many []inboundJournalRecord
	for i := range 500 {
		many = append(many, row(fmt.Sprintf("1768645200.%06d", i), "sess-one", whySessionQueue))
	}
	if err := r.obs.mailUnseen(t.Context(), many); err != nil {
		t.Fatal(err)
	}
	mail := r.mails()[before:]
	said := strings.Count(mail, whySessionQueue)
	if said == 0 || said == len(many) {
		t.Fatalf("%d of %d reasons in one mail, want as many as fit", said, len(many))
	}
	if want := fmt.Sprintf("%d more", len(many)-said); !strings.Contains(mail, want) {
		t.Errorf("the mail has %d of %d reasons and does not say that %s are left out", said, len(many), want)
	}
	if len(mail) > ingestionAlertBatchBudget+1024 {
		t.Errorf("the mail has %d bytes, over its budget", len(mail))
	}
}

// The wait. The mail calls the hour of the hand-off by that name.
func TestUnseenMailSaysSinceWhenTheLineWaits(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
	r.until(ingestionWindow + ingestionPollInterval)
	if got := r.mails(); !strings.Contains(got, "handed off at 2026-01-17T10:20:14Z") {
		t.Errorf("the mail does not say when the line was handed off: %s", got)
	}
}

// Number 6. A reaction rides behind a real line. It is not sent again alone.
func TestReactionAloneIsNotSentAgain(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.posts = 2
	reaction := r.message("[1768645260.000100] reaction: Person Two: reacted :+1:")
	reaction.ProviderMessageID = "1768645260.000100"
	reaction.Actor = externalActor{ID: "UTEST2", DisplayName: reactionActorPrefix + "Person Two", IsBot: true}
	c := r.coalescer()
	if !c.admitReaction(lostRoom, pendingChannelInbound{inbound: reaction}, false) {
		t.Fatal("the reaction was not buffered")
	}
	c.deliverBufferedReactions(lostRoom)
	if len(r.city.extmsgPosts) != 2 {
		t.Fatalf("%d posts, want the line and the reaction behind it", len(r.city.extmsgPosts))
	}
	r.until(ingestionWindow + ingestionPollInterval)
	r.mustHaveSent(1) // the line's own
	r.until(40 * time.Minute)
	r.mustHaveSent(1)
	if got := r.mails(); !strings.Contains(got, "no person's line") {
		t.Errorf("no mail says why the reaction was not sent again: %s", got)
	}
}

// Number 6. Another bot's line gets no second copy either. The next conversation of the
// session gets it as before, and a reaction alone goes to no conversation.
func TestPostWithoutAPersonsLineAndTheNextConversation(t *testing.T) {
	for name, tc := range map[string]struct {
		sender string
		copies int
	}{"another bot's line": {"Example Bot", 1}, "a reaction": {reactionActorPrefix + "Person Two", 0}} {
		t.Run(name, func(t *testing.T) {
			r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
			msg := r.message(lostWords)
			msg.Actor = externalActor{ID: "UTEST3", DisplayName: tc.sender, IsBot: true}
			if _, err := postInboundWithReceipt(r.cfg, msg); err != nil {
				t.Fatal(err)
			}
			r.until(40 * time.Minute)
			r.mustHaveSent(0)
			r.mustSay("delivered_unseen", "no person's line")
			r.mustHaveMailed(1)
			r.city.setActiveConv("conv-lost-2")
			r.city.appendEntry("conv-lost-2", fakeUserEntry("conv-lost-2", "boot", r.now, "a new start"))
			r.until(60 * time.Minute)
			r.mustHaveSent(tc.copies)
		})
	}
}

// Number 6. A reaction can also be the newest part of a person's post.
func TestPostWithAPersonsLineAndAReactionIsSentAgain(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			r := newLostLineRigAt(t, "room", now, slackTSOf(now))
			line, reaction := r.message(lostWords), r.message("reacted :+1:")
			line.ProviderMessageID = slackTSOf(now.Add(-time.Second))
			reaction.Actor = externalActor{ID: "UTEST2", DisplayName: reactionActorPrefix + "Person Two", IsBot: true}
			c := r.coalescer()
			c.enqueue(lostRoom, pendingChannelInbound{inbound: line})
			c.admitReaction(lostRoom, pendingChannelInbound{inbound: reaction}, true)
			c.flushAheadOf(lostRoom, "")
			if restart {
				r.restart()
			}
			r.until(ingestionWindow + ingestionPollInterval)
			r.mustHaveSent(1)
		})
	}
}

// Number 7. The adapter was stopped before minute three and started after two hours.
func TestLostLineOfLongAgoIsNotSentAgain(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(time.Minute)
	r.now = r.base.Add(ingestionLateWindow + time.Minute)
	r.restart()
	r.until(ingestionLateWindow + 2*time.Minute)
	r.mustHaveSent(0)
	r.mustSay("delivered_unseen", "for its age")
	r.mustHaveMailed(1)
	if got := r.mails(); !strings.Contains(got, "for its age") {
		t.Errorf("the mail does not say that the line was given up for its age: %s", got)
	}
	r.until(ingestionLateWindow + time.Hour)
	r.mustHaveSent(0)
	r.mustHaveMailed(1)
}

// Number 7. A copy that goes out has its three minutes before the adapter stops looking.
func TestLostLinesLastCopyHasItsTimeToBeRead(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.city.directAnswer = func(int) string { return "refused" }
	var last time.Duration
	for r.now.Before(r.base.Add(ingestionLateWindow + 20*time.Minute)) {
		before := len(r.copies())
		r.now = r.now.Add(ingestionPollInterval)
		if err := r.obs.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(r.copies()) > before {
			last = r.now.Sub(r.base)
		}
	}
	if last == 0 || last > ingestionLateWindow-ingestionWindow {
		t.Errorf("the last copy went out after %s, want it three minutes before the end of two hours", last)
	}
	r.mustSay("delivered_unseen", "for its age")
}

// stopAtPost makes the adapter stop at its next post of a second copy. onPost sees the
// request. What stands on disk after it is all that the next adapter has.
func (r *lostLineRig) stopAtPost(onPost func(req *http.Request)) (start func()) {
	r.t.Helper()
	original := gcForwardClient
	r.t.Cleanup(func() { gcForwardClient = original })
	var disk map[string][]byte
	gcForwardClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if disk == nil {
			onPost(req)
			disk = r.disk()
		}
		return nil, io.ErrUnexpectedEOF
	})}
	return func() {
		r.t.Helper()
		if disk == nil {
			r.t.Fatalf("no second copy was on its way %s after the hand-off", r.now.Sub(r.base))
		}
		gcForwardClient = original
		if err := os.RemoveAll(r.cfg.inboundJournal.dir); err != nil {
			r.t.Fatal(err)
		}
		for name, data := range disk {
			if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
				r.t.Fatal(err)
			}
			if err := os.WriteFile(name, data, 0o600); err != nil {
				r.t.Fatal(err)
			}
		}
		r.restart()
	}
}

func (r *lostLineRig) disk() map[string][]byte {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.cfg.inboundJournal.dir, "*.jsonl"))
	if err != nil {
		r.t.Fatal(err)
	}
	disk := map[string][]byte{}
	for _, file := range append(files, r.statePath()) {
		data, err := os.ReadFile(file)
		if err != nil {
			r.t.Fatal(err)
		}
		disk[file] = data
	}
	return disk
}

func (r *lostLineRig) statePath() string { return r.cfg.inboundRecovery.path }

func reachesGC(t *testing.T) func(req *http.Request) {
	return func(req *http.Request) {
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Error(err)
			return
		}
		_ = resp.Body.Close()
	}
}

// Number 8. The adapter stops after it wrote down that it sends a second copy, and before
// gc has it. The next one does not take that copy for sent.
func TestSecondCopyThatNeverWentOutIsNotTakenForSent(t *testing.T) {
	r := newLostLineRig(t, "room")
	start := r.stopAtPost(func(*http.Request) {})
	r.until(ingestionWindow + ingestionPollInterval)
	start()
	r.mustHaveSent(0)
	r.until(3*ingestionWindow - time.Minute)
	r.mustHaveSent(1)
	r.until(30 * time.Minute)
	r.mustHaveSent(1)
	r.mustSay("delivered_unseen", "a second copy went out")
}

// Number 8. An ordinary stop ends the request, and that is no answer of gc.
func TestSecondCopyThatAStopCutOffIsNotTakenForSent(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(ingestionWindow - time.Second)
	ctx, stop := context.WithCancel(t.Context())
	original := gcForwardClient
	t.Cleanup(func() { gcForwardClient = original })
	gcForwardClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		stop()
		return nil, req.Context().Err()
	})}
	r.now = r.base.Add(ingestionWindow + time.Second)
	_ = r.obs.step(ctx) // says that it was stopped
	if ctx.Err() == nil {
		t.Fatal("no second copy was on its way")
	}
	gcForwardClient = original
	r.restart()
	r.until(3*ingestionWindow - time.Minute)
	r.mustHaveSent(1)
	if row := r.last("sent_again"); row == nil || !strings.Contains(row["reason"].(string), "the adapter stopped while") {
		t.Errorf("the journal does not say that nobody knew of the copy before: %v", row)
	}
	r.until(30 * time.Minute)
	r.mustHaveSent(1)
}

// Number 8. The copy did go out before the stop. Where the next adapter can see that, no
// other one follows.
func TestSecondCopyThatWentOutBeforeAStopIsTheLast(t *testing.T) {
	for _, sign := range []string{"the session has it", "it waits in the session's queue", "the journal has it"} {
		t.Run(sign, func(t *testing.T) {
			r := newLostLineRig(t, "room")
			reach := reachesGC(t)
			start := r.stopAtPost(func(req *http.Request) {
				reach(req)
				if sign == "the journal has it" { // and the state could not be written after the post
					row := r.lastRecord()
					row.Phase, row.Status, row.OriginalReceiptID, row.ReceiptID = "sent_again", "sent_again", row.ReceiptID, "rcpt-second"
					if err := r.cfg.inboundJournal.append(row); err != nil {
						t.Error(err)
					}
				}
			})
			r.until(ingestionWindow + ingestionPollInterval)
			start()
			r.mustHaveSent(1)
			switch copied := r.copies()[0]; sign {
			case "the session has it":
				r.entry(fakeQueuedCommandEntry(lostConv, "second", r.now, copied))
			case "it waits in the session's queue":
				r.queued("enqueue", copied, r.now)
			}
			r.until(50 * time.Minute)
			r.mustHaveSent(1)
			switch sign {
			case "the session has it":
				if r.last("ingested") == nil {
					t.Error("the copy that the session read is not on record")
				}
			case "it waits in the session's queue":
				r.mustSay("delivered_unseen", "the session's own input queue")
			default:
				r.mustSay("delivered_unseen", "a second copy went out")
			}
		})
	}
}

func (r *lostLineRig) lastRecord() inboundJournalRecord {
	r.t.Helper()
	rows, err := r.obs.pending()
	if err != nil || len(rows) != 1 {
		r.t.Fatalf("%d open lines, %v", len(rows), err)
	}
	for _, row := range rows {
		return row
	}
	return inboundJournalRecord{}
}

// Number 8. An adapter that stops at every post does not send for ever: at the end it says
// that nobody knows.
func TestSecondCopyThatNobodyKnowsOfIsTold(t *testing.T) {
	r := newLostLineRig(t, "room")
	for range maxHandoffCarryRedeliveries {
		start := r.stopAtPost(func(*http.Request) {})
		for end := r.now.Add(ingestionWindow + time.Minute); r.now.Before(end); {
			r.until(r.now.Sub(r.base) + ingestionPollInterval)
		}
		start()
	}
	r.until(40 * time.Minute)
	r.mustHaveSent(0)
	r.mustSay("delivered_unseen", "nobody knows whether")
	if got := r.mails(); !strings.Contains(got, "nobody knows whether") {
		t.Errorf("the mail does not say that nobody knows whether the copy went out: %s", got)
	}
}

// Number 8. The record cannot be written. A copy that is on no record would go out again
// after a start, so none goes out, and the adapter says so.
func TestSecondCopyThatCannotBeWrittenDownDoesNotGoOut(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.until(2 * time.Minute)
	path := r.statePath()
	noFolder := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(noFolder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfg.inboundRecovery.path = filepath.Join(noFolder, "state.json")
	r.until(4 * time.Minute)
	row, mail := r.last("delivered_unseen"), r.mails()
	r.cfg.inboundRecovery.path = path
	r.restart() // before anything else was saved
	r.until(20 * time.Minute)
	r.mustHaveSent(1)
	r.restart()
	r.until(40 * time.Minute)
	r.mustHaveSent(1)
	if row == nil || row["reason"] != whyNoRecord || !strings.Contains(mail, whyNoRecord) {
		t.Errorf("the row %v and the mail %q do not both say why the line was held", row, mail)
	}
}

// A record says that the line waits, and no turn runs any more behind which it could. The
// record is of a queue that is gone, and the line goes out again.
func TestLostLineIsNotHeldByTheQueueOfAnIdleSession(t *testing.T) {
	r := newLostLineRig(t, "room")
	r.queued("enqueue", r.text(), r.base.Add(2*time.Second))
	r.until(5 * time.Minute)
	r.mustHaveSent(0)
	r.entry(fakeAssistantEntry(lostConv, "done", r.now, "end_turn"))
	r.until(5*time.Minute + companyTurnEndGrace - ingestionPollInterval)
	r.mustHaveSent(0)
	r.until(7 * time.Minute)
	r.mustHaveSent(1)
}

// Number 2. The sender deletes the line while the adapter looks for the first copy.
func TestLineThatIsDeletedDuringTheLookDoesNotGoOut(t *testing.T) {
	for _, folded := range []bool{false, true} {
		t.Run(fmt.Sprintf("folded=%t", folded), func(t *testing.T) {
			var r *lostLineRig
			gone, words := lostTS, lostWords
			if folded {
				r, gone = newFoldedRig(t, "full")
				words = olderWords
			} else {
				r = newLostLineRig(t, "room")
			}
			r.until(ingestionWindow - time.Second)
			fetch, reads := r.obs.fetch, 0
			r.obs.fetch = func(ctx context.Context, session string) ([]json.RawMessage, error) {
				if reads++; reads == 2 {
					r.cfg.coalescer.markDeleted(lostRoom, gone)
				}
				return fetch(ctx, session)
			}
			r.until(5 * time.Minute)
			if got := r.copies(); len(got) != 1 || strings.Contains(got[0], words) {
				t.Fatalf("copies %q, want one without the deleted words", got)
			}
		})
	}
}

// Number 2. The sender deletes the line while its post is on its way to gc.
func TestLineThatIsDeletedDuringThePostDoesNotGoOutAgain(t *testing.T) {
	r := newLostLineRigAt(t, "room", time.Date(2026, 1, 17, 10, 20, 14, 0, time.UTC), lostTS)
	original := gcForwardClient
	t.Cleanup(func() { gcForwardClient = original })
	gcForwardClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		r.cfg.coalescer.markDeleted(lostRoom, lostTS)
		return http.DefaultTransport.RoundTrip(req)
	})}
	r.post(lostWords, nil)
	gcForwardClient = original
	r.until(5 * time.Minute)
	if got := r.copies(); len(got) != 1 || strings.Contains(got[0], lostWords) {
		t.Fatalf("copies %q, want the notice of the deletion alone", got)
	}
}
