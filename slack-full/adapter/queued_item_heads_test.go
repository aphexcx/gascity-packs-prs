package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// gp-p9s4 (packs PR 163 follow-up): a line of gc's queue block counts as an
// item start only when it is gc's own item head. A checklist row in a line's
// text, in another line of the same block, or a sender's display name that
// starts with a bracket no longer leaves the block unproven. Unproven, a line
// its session took was pasted into the successor again at the next handoff,
// or dead-lettered and mailed as lost although it arrived. Every text below
// is made of phrases from handoffReplayInventedTexts.

// headsChecklistText is a line whose text holds two checklist rows.
const headsChecklistText = "check release status after restart\n- [ ] ring the brass bell twice at noon\n- [x] the walnut cart needs a new wheel"

// gcQueueBlock renders gc's queue drain of items, each a source and its
// message, the way formatNudgeInjectOutput prints them; a reminder message
// has its tags stripped.
func gcQueueBlock(items ...[2]string) string {
	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	if len(items) == 1 {
		b.WriteString("You have a deferred reminder that was queued until a safe boundary:\n\n")
	} else {
		fmt.Fprintf(&b, "You have %d deferred reminders that were queued until a safe boundary:\n\n", len(items))
	}
	for _, item := range items {
		fmt.Fprintf(&b, "- [%s] %s\n", item[0], ingestionSanitize(item[1]))
	}
	b.WriteString("\nHandle them after this turn.\n</system-reminder>\n")
	return b.String()
}

// The item head gc prints: "- [source] " ending there for a reminder, or
// followed by a plain nudge's text behind gc's source word. A block that
// mixes gc's plain nudges with Slack lines is delimited as before; a quoted
// whole item still adds a head and still leaves the block unproven.
func TestQueuedBlockCountsOnlyGcItemHeads(t *testing.T) {
	at := time.Date(2026, 1, 22, 9, 0, 0, 0, time.UTC)
	const (
		channel = "DTEST08"
		ts      = "1700005000.000100"
		otherTS = "1700005001.000100"
	)
	record := func(text string) inboundJournalRecord {
		return inboundJournalRecord{Phase: "accepted", TS: at, DeliveredAt: at, Provider: "slack", Channel: channel, MessageTS: ts,
			ReceiptID: "rcpt-heads", Status: "delivered", TargetSessions: []string{"sess-heads"}, ProofKind: "extmsg",
			PayloadSHA256: ingestionDigest(text)}
	}
	plain := record("check release status after restart")
	listed := record(headsChecklistText)
	mine := gcExtmsgReminder(channel, ts, "Person Five", "check release status after restart")
	mineListed := gcExtmsgReminder(channel, ts, "Person Five", headsChecklistText)
	mineBracket := gcExtmsgReminder(channel, ts, "[Ext] Person Five", "check release status after restart")
	otherListed := gcExtmsgReminder(channel, otherTS, "Person Seven", headsChecklistText)
	other := gcExtmsgReminder(channel, otherTS, "Person Seven", "seven paper boats sail past the mill")
	mail := [2]string{"mail", "You have mail from mayor"}
	sling := [2]string{"sling", "the walnut cart needs a new wheel"}

	for _, tc := range []struct {
		name  string
		r     inboundJournalRecord
		block string
		want  bool
	}{
		{"the line's text holds checklist rows", listed, gcQueueBlock([2]string{"session", mineListed}), true},
		{"another line of the block holds checklist rows", plain, gcQueueBlock([2]string{"session", otherListed}, [2]string{"session", mine}), true},
		{"the sender's display name starts with a bracket", plain, gcQueueBlock([2]string{"session", mineBracket}), true},
		{"a mail nudge, then the line", plain, gcQueueBlock(mail, [2]string{"session", mine}), true},
		{"a mail nudge, then the line with checklist rows", listed, gcQueueBlock(mail, [2]string{"session", mineListed}), true},
		{"the line, then a sling nudge", plain, gcQueueBlock([2]string{"session", mine}, sling), true},
		// A plain nudge whose text ends with a quoted whole item of the line:
		// counting only heads that end at "] " would read the quote as the
		// line's own item. gc's source word counts the nudge's head too.
		{"another line, then a sling nudge ending with the line's whole item quoted", plain,
			gcQueueBlock([2]string{"session", other}, [2]string{"sling", "the walnut cart needs a new wheel:\n- [session] " + ingestionSanitize(mine)}), false},
		{"a sling nudge quoting the line's whole item, then another line", plain,
			gcQueueBlock([2]string{"sling", "the walnut cart needs a new wheel:\n- [session] " + ingestionSanitize(mine)}, [2]string{"session", other}), false},
		{"another line quoting the line's whole item", plain,
			gcQueueBlock([2]string{"session", gcExtmsgReminder(channel, otherTS, "Person Seven", "look:\n- [session] "+ingestionSanitize(mine))}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ingestionProof(hookEntry(t, "hook-heads", at.Add(time.Second), tc.block), tc.r) != nil
			if got != tc.want {
				t.Fatalf("proof = %t, want %t", got, tc.want)
			}
		})
	}
}

// headsRig is one join rig per cell, each with its own session bead and ts.
func headsRig(t *testing.T, n int) (*joinRig, string, string, string) {
	t.Helper()
	bead := fmt.Sprintf("sess-mayor-heads-%d", n)
	convOld := fmt.Sprintf("conv-old-heads-%d", n)
	convNew := fmt.Sprintf("conv-new-heads-%d", n)
	ts := fmt.Sprintf("17000050%02d.000100", n)
	return newJoinRig(t, bead, convOld, convNew, "DTEST08", ts), bead, convOld, convNew
}

// headsDrain is gc's queue drain of the rig's line, with the sender's name as
// given and other reminders before it.
func headsDrain(rig *joinRig, uuid, actor string, before ...string) func() {
	return func() {
		rig.city.mu.Lock()
		posted := rig.city.extmsgPosts[0]
		rig.city.mu.Unlock()
		items := append(before, gcExtmsgReminder(rig.channel, posted.ProviderMessageID, actor, posted.Text))
		var block [][2]string
		for _, r := range items {
			block = append(block, [2]string{"session", r})
		}
		conv := rig.convNew
		if !rig.successorStarted() {
			conv = rig.oldConv()
		}
		rig.city.appendEntry(conv, hookEntry(rig.t, uuid, rig.now, gcQueueBlock(block...)))
	}
}

func (rig *joinRig) successorStarted() bool {
	rig.city.mu.Lock()
	defer rig.city.mu.Unlock()
	return rig.city.activeConv == rig.convNew
}

func (rig *joinRig) oldConv() string {
	rig.city.mu.Lock()
	defer rig.city.mu.Unlock()
	return rig.city.activeConv
}

// The reader's cells of the join read r5 (b1, b4c, b5c, h7c, a1c, C02): each
// is a line its session took through gc's queue block. Before the fix every
// one was left unproven: carried into the successor again (b1, b4c, b5c,
// C02), or dead-lettered and mailed as lost (h7c, a1c).
func TestQueuedBlockWithChecklistOrBracketProvesTheLine(t *testing.T) {
	pending := func(id, session string) string {
		return fmt.Sprintf(`{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"}]}`, id, session)
	}
	type want struct{ carry, successor, deadLetters, lossMails, unseen int }
	n := 0
	for _, tc := range []struct {
		name string
		run  func(t *testing.T) (*joinRig, externalInboundMessage)
		want want
	}{
		{"b1 vouched checklist line, taken in the ending conversation by gc's block", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, _, _, _ := headsRig(t, n)
			msg := rig.line(externalInboundMessage{Text: headsChecklistText})
			rig.send(msg)
			rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
				5 * time.Second:  headsDrain(rig, "heads-b1", "Person Five"),
				30 * time.Second: rig.startSuccessor,
			})
			return rig, msg
		}, want{}},
		{"b4c vouched plain line, taken in one block with another line holding checklist rows", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, _, _, _ := headsRig(t, n)
			msg := rig.line(externalInboundMessage{Text: "check release status after restart"})
			rig.send(msg)
			other := gcExtmsgReminder(rig.channel, "1700005099.000100", "Person Eight", headsChecklistText)
			rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
				5 * time.Second:  headsDrain(rig, "heads-b4c", "Person Five", other),
				30 * time.Second: rig.startSuccessor,
			})
			return rig, msg
		}, want{}},
		{"b5c vouched checklist line, taken by gc's block in a living conversation, handoff 20 minutes later", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, _, convOld, _ := headsRig(t, n)
			// The conversation is living: drop the rig's handoff request.
			rig.city.mu.Lock()
			rig.city.transcripts[convOld] = rig.city.transcripts[convOld][:2]
			rig.city.mu.Unlock()
			msg := rig.line(externalInboundMessage{Text: headsChecklistText})
			rig.send(msg)
			rig.run(rig.base.Add(60*time.Minute), map[time.Duration]func(){
				5 * time.Second: headsDrain(rig, "heads-b5c", "Person Five"),
				10 * time.Second: func() {
					rig.city.appendEntry(convOld, fakeAssistantEntry(convOld, "heads-b5c-done", rig.now, "end_turn"))
				},
				20 * time.Minute: func() {
					for _, e := range fakeHandoffRequestEntries(convOld, rig.now) {
						rig.city.appendEntry(convOld, e)
					}
				},
				20*time.Minute + 30*time.Second: rig.startSuccessor,
			})
			return rig, msg
		}, want{}},
		{"C02 vouched line whose sender's display name starts with a bracket, taken by gc's block", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, _, _, _ := headsRig(t, n)
			msg := rig.line(externalInboundMessage{Text: "check release status after restart"})
			msg.Actor.DisplayName = "[Ext] Person Five"
			rig.send(msg)
			rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
				5 * time.Second:  headsDrain(rig, "heads-c02", "[Ext] Person Five"),
				30 * time.Second: rig.startSuccessor,
			})
			return rig, msg
		}, want{}},
		{"h7c pending at the handoff with no counts, gc drains the checklist line in the successor at 50 s", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, bead, _, _ := headsRig(t, n)
			id := "rcpt-heads-h7c"
			rig.city.inboundReceipts[rig.ts] = `{"delivery":` + pending(id, bead) + `}`
			rig.city.pollResponses[id] = `{"receipt_id":"` + id + `","state":"concluded","delivery":` + pending(id, bead) + `}`
			msg := rig.line(externalInboundMessage{Text: headsChecklistText})
			rig.send(msg)
			rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
				30 * time.Second: rig.startSuccessor,
				50 * time.Second: headsDrain(rig, "heads-h7c", "Person Five"),
			})
			return rig, msg
		}, want{successor: 1}},
		{"a1c queued by gc, the checklist line drained once in the successor at 70 s", func(t *testing.T) (*joinRig, externalInboundMessage) {
			n++
			rig, bead, _, _ := headsRig(t, n)
			id := "rcpt-heads-a1c"
			rig.city.inboundReceipts[rig.ts] = `{"delivery":` + gcQueueAnswer(id, bead) + `}`
			rig.city.pollResponses[id] = `{"receipt_id":"` + id + `","state":"pending","delivery":` + gcQueueAnswer(id, bead) + `}`
			msg := rig.line(externalInboundMessage{Text: headsChecklistText})
			rig.send(msg)
			rig.run(rig.base.Add(41*time.Minute), map[time.Duration]func(){
				30 * time.Second: rig.startSuccessor,
				70 * time.Second: headsDrain(rig, "heads-a1c", "Person Five"),
			})
			return rig, msg
		}, want{successor: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, msg := tc.run(t)
			c := rig.counts()
			rig.report(tc.name, c)
			if c.extmsg != 1 || c.otherPosts != 0 {
				t.Fatalf("gc received the line %d times by the live POST (%d other posts), want 1 and 0", c.extmsg, c.otherPosts)
			}
			got := want{c.carry, c.successor, c.deadLetters, c.lossMails, c.unseen}
			if got != tc.want {
				t.Fatalf("carry %d, copies in the successor %d, dead-letter rows %d, loss mails %d, unseen alarms %d; want %d, %d, %d, %d, %d",
					got.carry, got.successor, got.deadLetters, got.lossMails, got.unseen,
					tc.want.carry, tc.want.successor, tc.want.deadLetters, tc.want.lossMails, tc.want.unseen)
			}
			// h7c settles by the hold loop's own check of its session's proof,
			// which writes no observer row; every other cell has one.
			if _, ok := journalHasStatus(t, rig.cfg.inboundJournal, rig.channel, rig.ts, "ingested"); !ok && !strings.HasPrefix(tc.name, "h7c ") {
				t.Fatal("the journal never recorded the line ingested")
			}
			if tc.want.successor > 0 && !rig.settled(msg) {
				t.Fatal("the hold loop did not settle the line its successor showed")
			}
		})
	}
}
