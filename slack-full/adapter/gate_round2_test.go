package main

import (
	"strings"
	"testing"
	"time"
)

// gp-hsf0 (packs PR 200 round 2): the Codex gate's four MAJORs, each a
// sequence of its own. Every text below is made of invented phrases.

// MAJOR 3: a line of gc's queue block starts an item only when it is the head
// gc prints for one of its own queued sources. gc's formatNudgeInjectOutput
// prints "- [source] message" for each item, and the sources gc queues are
// session, order, mail, sling and wait (gascity cmd/gc at integration
// a25b145d: cmd_nudge.go, cmd_session.go, cmd_sling.go, cmd_wait.go). A
// sender's bracket label in any case, a checklist row of any mark, and a row
// that ends at "] " are part of their item. A quoted head of gc's own form
// still adds a head, and the block stays unproven: a sender's text can leave
// a line unproven, never prove one.
func TestQueuedBlockDistinguishesGcSourcesFromSenderLabels(t *testing.T) {
	at := time.Date(2026, 1, 24, 9, 0, 0, 0, time.UTC)
	const (
		channel = "DTEST14"
		ts      = "1700010000.000100"
		otherTS = "1700010001.000100"
		text    = "check release status after restart"
	)
	rows := text + "\n- [todo] ring the brass bell twice at noon\n- [ext] the walnut cart needs a new wheel\n" +
		"- [ ] seven paper boats\n- [x] copper kites\n- [X] plum lanterns\n- [-] the mill\n- [later] \n" +
		"- [queue] the bell again\n- [session-hold] the cart again"
	record := func(text string) inboundJournalRecord {
		return inboundJournalRecord{Phase: "accepted", TS: at, DeliveredAt: at, Provider: "slack", Channel: channel, MessageTS: ts,
			ReceiptID: "rcpt-sources", Status: "delivered", TargetSessions: []string{"sess-sources"}, ProofKind: "extmsg",
			PayloadSHA256: ingestionDigest(text)}
	}
	plain, listed := record(text), record(rows)
	mine := gcExtmsgReminder(channel, ts, "Person Five", text)
	mineLower := gcExtmsgReminder(channel, ts, "[ext] Person Five", text)
	mineListed := gcExtmsgReminder(channel, ts, "Person Five", rows)
	other := gcExtmsgReminder(channel, otherTS, "Person Seven", "seven paper boats sail past the mill")
	gcItems := [][2]string{
		{"mail", "You have mail from mayor"},
		{"sling", "the walnut cart needs a new wheel"},
		{"wait", "the wait on the brass bell is ready"},
		{"order", "run the nightly sweep of the mill"},
	}

	for _, tc := range []struct {
		name  string
		r     inboundJournalRecord
		block string
		want  bool
	}{
		{"the sender's display name starts with a lowercase bracket label", plain, gcQueueBlock([2]string{"session", mineLower}), true},
		{"the line's text holds lowercase labels, checklist marks, a row ending at the bracket and gc's request words", listed,
			gcQueueBlock([2]string{"session", mineListed}), true},
		{"another line of the block holds them", plain,
			gcQueueBlock([2]string{"session", gcExtmsgReminder(channel, otherTS, "[ext] Person Seven", rows)}, [2]string{"session", mine}), true},
		{"each of gc's queued sources, then the line", plain, gcQueueBlock(append(gcItems, [2]string{"session", mine})...), true},
		{"the line between gc's order and wait nudges", listed,
			gcQueueBlock(gcItems[3], [2]string{"session", mineListed}, gcItems[2]), true},
		// A head of gc's own form inside a sender's text is ambiguous: the
		// block stays unproven, as main's TestQueuedBlockProvesOnlyAnItemItCanDelimit.
		{"the line's text holds a head of gc's mail form", record(text + "\n- [mail] You have mail from mayor"),
			gcQueueBlock([2]string{"session", gcExtmsgReminder(channel, ts, "Person Five", text+"\n- [mail] You have mail from mayor")}), false},
		{"another line quoting the line's whole item, beside gc's order nudge", plain,
			gcQueueBlock([2]string{"session", gcExtmsgReminder(channel, otherTS, "Person Seven", "look:\n- [session] "+ingestionSanitize(mine))}, gcItems[3]), false},
		{"an order nudge quoting the line's whole item, then another line", plain,
			gcQueueBlock([2]string{"order", "run the nightly sweep of the mill:\n- [session] " + ingestionSanitize(mine)}, [2]string{"session", other}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ingestionProof(hookEntry(t, "hook-sources", at.Add(time.Second), tc.block), tc.r) != nil
			if got != tc.want {
				t.Fatalf("proof = %t, want %t", got, tc.want)
			}
		})
	}

	// The gate's live sequence: the C02 cell with a lowercase label, and a
	// line whose text holds checklist rows of lowercase words. Unproven, the
	// line was carried into the successor again.
	for i, tc := range []struct{ name, actor, text string }{
		{"C02 with a lowercase label", "[ext] Person Five", text},
		{"a line with lowercase checklist words", "Person Five", "check release status after restart\n- [todo] ring the brass bell twice at noon\n- [later] "},
	} {
		t.Run("live "+tc.name, func(t *testing.T) {
			rig, _, _, _ := headsRig(t, 60+i)
			msg := rig.line(externalInboundMessage{Text: tc.text})
			msg.Actor.DisplayName = tc.actor
			rig.send(msg)
			rig.run(rig.base.Add(35*time.Minute), map[time.Duration]func(){
				5 * time.Second:  headsDrain(rig, "sources-live", tc.actor),
				30 * time.Second: rig.startSuccessor,
			})
			c := rig.counts()
			rig.report(tc.name, c)
			if c.extmsg != 1 || c.otherPosts != 0 || c.carry != 0 || c.successor != 0 {
				t.Fatalf("live posts %d, other posts %d, carries %d, copies in the successor %d; want 1, 0, 0, 0",
					c.extmsg, c.otherPosts, c.carry, c.successor)
			}
			if c.deadLetters != 0 || c.lossMails != 0 || c.unseen != 0 {
				t.Fatalf("dead-letter rows %d, loss mails %d, unseen alarms %d; want none", c.deadLetters, c.lossMails, c.unseen)
			}
			if _, ok := journalHasStatus(t, rig.cfg.inboundJournal, rig.channel, rig.ts, "ingested"); !ok {
				t.Fatal("the journal never recorded the line ingested")
			}
		})
	}
	_ = strings.Contains
}
