package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
}

// fanoutPeer is session B of a fanout, which the fake city does not serve: it
// answers B's direct posts delivered, lands them in B's transcript, and
// serves that transcript.
type fanoutPeer struct {
	mu         sync.Mutex
	id         string
	transcript []json.RawMessage
	direct     []string
}

func (p *fanoutPeer) serve(rig *joinRig) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.intercept = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/session/"+p.id+"/messages"):
			var req gcSessionMessageRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return true
			}
			p.mu.Lock()
			p.direct = append(p.direct, req.Message)
			n := len(p.direct)
			p.mu.Unlock()
			p.show(fakeUserEntry("conv-peer", fmt.Sprintf("peer-direct-%d", n), rig.city.clock(), req.Message))
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"delivery":{"receipt_id":"rcpt-peer-%d","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`, n, p.id)
			return true
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/"+p.id+"/transcript"):
			p.mu.Lock()
			msgs := append([]json.RawMessage(nil), p.transcript...)
			p.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": p.id, "format": "raw", "messages": msgs,
				"pagination": map[string]any{"has_older_messages": false}})
			return true
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/"+p.id):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":%q,"alias":"peer","session_name":"peer"}`, p.id)
			return true
		}
		return false
	}
}

func (p *fanoutPeer) show(entry json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.transcript = append(p.transcript, entry)
}

func (p *fanoutPeer) directPosts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.direct)
}

// MAJOR 1: a held fanout keeps each session's proof as the session shows the
// line, and a retry goes only to the sessions without one. Session A took the
// line and showed it; session B's member was pending with no counts. When gc
// concludes B failed or short, B gets its own direct retry and A is never
// posted the line again. When A hands off before B shows the line, A's kept
// proof still counts, across an adapter restart: no loss mail for a line
// both sessions took. Copies are counted per session: every room POST lands
// in A; B takes a room POST only when gc's answer to it says so.
func TestHeldFanoutPreservesPerSessionProofAcrossRetriesAndHandoffs(t *testing.T) {
	const text = "check release status after restart"
	for i, tc := range []struct {
		name string
		// concludeB is B's member in gc's conclusion of the first POST at
		// 20 s; empty leaves the receipt pending.
		concludeB string
		handoff   bool
		// bShowsAt is when B's transcript shows the first POST's copy.
		bShowsAt               time.Duration
		wantA, wantB, wantDirB int
		// wantLoss is the loss mails: one only when B truly lacks the line.
		wantLoss int
	}{
		{name: "B concluded failed after A showed the line", concludeB: `"status":"failed"`, wantA: 1, wantB: 1, wantDirB: 1},
		{name: "B concluded short after A showed the line", concludeB: `"status":"delivered","delivered_bytes":40,"expected_bytes":160`, wantA: 1, wantB: 1, wantDirB: 1},
		{name: "A hands off, then B shows the line, with a restart between", handoff: true, bShowsAt: 40 * time.Second, wantA: 1, wantB: 1},
		{name: "A hands off, and B never takes the line", handoff: true, wantA: 1, wantB: 0, wantLoss: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bead := fmt.Sprintf("sess-mayor-perproof-%d", i)
			peer := &fanoutPeer{id: fmt.Sprintf("sess-peer-perproof-%d", i)}
			convOld := fmt.Sprintf("conv-old-perproof-%d", i)
			ts := fmt.Sprintf("17000110%02d.000100", i)
			rig := newJoinRig(t, bead, convOld, fmt.Sprintf("conv-new-perproof-%d", i), "DTEST15", ts)
			peer.serve(rig)
			if !tc.handoff {
				// A living conversation: drop the rig's handoff request.
				rig.city.mu.Lock()
				rig.city.transcripts[convOld] = rig.city.transcripts[convOld][:2]
				rig.city.mu.Unlock()
			}
			fanout := func(id, status, b string) string {
				return fmt.Sprintf(`{"receipt_id":%q,"status":%q,"members":[{"session_id":%q,"status":"delivered"},{"session_id":%q,%s}]}`,
					id, status, bead, peer.id, b)
			}
			rig.city.inboundReceipts[ts] = `{"delivery":` + fanout("rcpt-perproof-1", "pending", `"status":"pending"`) + `}`
			rig.city.pollResponses["rcpt-perproof-1"] = `{"receipt_id":"rcpt-perproof-1","state":"pending"}`
			msg := rig.line(externalInboundMessage{Text: text})
			rig.send(msg)
			// A later room POST lands in both sessions.
			rig.city.inboundReceipts[ts] = `{"delivery":` + fanout("rcpt-perproof-2", "delivered", `"status":"delivered"`) + `}`
			reminder := fakeExtmsgReminder("DTEST15", "Person Five", text, ts, "")
			events := map[time.Duration]func(){
				5 * time.Second: func() {
					rig.city.appendEntry(convOld, fakeUserEntry(convOld, "perproof-taken", rig.now, reminder))
				},
			}
			if tc.concludeB != "" {
				events[20*time.Second] = func() {
					rig.city.mu.Lock()
					defer rig.city.mu.Unlock()
					rig.city.pollResponses["rcpt-perproof-1"] = `{"receipt_id":"rcpt-perproof-1","state":"concluded","delivery":` +
						fanout("rcpt-perproof-1", "partial", tc.concludeB) + `}`
				}
			}
			if tc.handoff {
				events[10*time.Second] = rig.startSuccessor
				events[20*time.Second] = rig.restartRecovery
			}
			if tc.bShowsAt > 0 {
				events[tc.bShowsAt] = func() { peer.show(fakeUserEntry("conv-peer", "peer-taken", rig.now, reminder)) }
			}
			rig.run(rig.base.Add(35*time.Minute), events)

			c := rig.counts()
			rig.report(tc.name, c)
			copiesA := c.extmsg + c.carry
			copiesB := c.extmsg - 1 + peer.directPosts()
			if tc.bShowsAt > 0 {
				copiesB++ // the first POST, which B showed
			}
			t.Logf("COPIES A=%d B=%d (room POSTs %d, B direct %d)", copiesA, copiesB, c.extmsg, peer.directPosts())
			if copiesA != tc.wantA || copiesB != tc.wantB || peer.directPosts() != tc.wantDirB {
				t.Fatalf("copies in A %d, in B %d, B's direct retries %d; want %d, %d, %d (room POSTs %d, carries %d)",
					copiesA, copiesB, peer.directPosts(), tc.wantA, tc.wantB, tc.wantDirB, c.extmsg, c.carry)
			}
			if c.successor != 0 || c.otherPosts != peer.directPosts() {
				t.Fatalf("copies in A's successor %d, other posts %d; want 0 and B's %d direct retries", c.successor, c.otherPosts, peer.directPosts())
			}
			if c.deadLetters != tc.wantLoss || c.lossMails != tc.wantLoss {
				t.Fatalf("dead-letter rows %d, loss mails %d; want %d each", c.deadLetters, c.lossMails, tc.wantLoss)
			}
			if rig.settled(msg) != (tc.wantLoss == 0) {
				t.Fatalf("settled = %t, want %t", rig.settled(msg), tc.wantLoss == 0)
			}
		})
	}
}

// MAJOR 4: a carry post gc answered with its queue (pending, nothing landed,
// "do not resend") stays gc's to deliver after gc concludes it with the same
// queued answer, across an adapter restart and another handoff: gc drains
// that queued copy into whatever conversation the session has next, so the
// carry never posts the line again. Only gc's definite refusal of it gives
// the line back to the carry (TestHandoffCarryChecksItsReceipt).
func TestQueuedCarrySurvivesAnotherHandoffWithoutRepost(t *testing.T) {
	const (
		bead    = "sess-mayor-queuedcarry"
		convOld = "conv-old-queuedcarry"
		convNew = "conv-new-queuedcarry"
		convC   = "conv-third-queuedcarry"
		channel = "DTEST16"
		ts      = "1700012000.000100"
	)
	queued := `{"receipt_id":"rcpt-carry-1","status":"pending","delivered_bytes":0,"expected_bytes":160,` +
		`"members":[{"session_id":"` + bead + `","status":"pending","delivered_bytes":0,"expected_bytes":160,` +
		`"error":"queued for the replacement session; do not resend"}]}`
	rig := newJoinRig(t, bead, convOld, convNew, channel, ts)
	rig.answerCarries(carryAnswer{delivery: queued})
	rig.city.pollResponses["rcpt-carry-1"] = `{"receipt_id":"rcpt-carry-1","state":"concluded","delivery":` + queued + `}`
	msg := rig.line(externalInboundMessage{Text: "check release status after restart"})
	rig.send(msg)
	rig.run(rig.base.Add(10*time.Minute), map[time.Duration]func(){
		30 * time.Second: rig.startSuccessor,
		90 * time.Second: rig.restartRecovery,
		// The session hands off again before gc drains its queue.
		120 * time.Second: func() {
			rig.city.setActiveConv(convC)
			rig.city.appendEntry(convC, fakeUserEntry(convC, "third-boot", rig.now, "new mayor startup prompt"))
		},
		// gc drains the queued carry into the conversation the session has now.
		150 * time.Second: func() {
			rig.city.mu.Lock()
			body := rig.city.sessionDirectPosts[0]
			rig.city.mu.Unlock()
			rig.city.appendEntry(convC, hookEntry(t, "third-drain", rig.now, gcDeferredBlock(body)))
		},
	})
	c := rig.counts()
	rig.report("queued carry", c)
	inC := rig.city.deliveriesFor(convC, ts)
	t.Logf("COPIES in the third conversation %d", inC)
	if c.extmsg != 1 || c.carry != 1 {
		t.Fatalf("live posts %d, carries %d; want 1 and 1: gc owns the queued carry", c.extmsg, c.carry)
	}
	if inC != 1 || c.successor != 0 {
		t.Fatalf("copies in the third conversation %d, in the second %d; want 1 (gc's drain) and 0", inC, c.successor)
	}
	if c.deadLetters != 0 || c.lossMails != 0 {
		t.Fatalf("dead-letter rows %d, loss mails %d; want none", c.deadLetters, c.lossMails)
	}
}

// MAJOR 2: a sender's deletion of one member of a coalesced batch redacts
// that member's text alone, in the carry and in a pending submission alike,
// across a restart. The batch is posted as one envelope (deliverCoalescedBatch)
// to an ending conversation that never ingests it, and its carry reaches the
// successor with the undeleted member's text once and never the deleted
// text. In order A the deletion comes after the carry exists (or while the
// envelope's POST is in flight); in order B gc answers the POST pending, the
// deletion comes, and gc then concludes it delivered, so the carry is made
// from the held submission. An older member whose text imitates the newer
// member's line moves nothing: member boundaries are recorded, never read
// out of sender text. The journal's concluded rows keep the payload digest
// of the bytes gc took.
func TestHandoffBatchDeletionPreservesOnlyUndeletedMembers(t *testing.T) {
	const (
		channel = "DTEST17"
		olderTS = "1700013000.000100"
		newerTS = "1700013001.000100"
		older   = "copper kites and plum lanterns arrive by tuesday"
		newer   = "seven paper boats sail past the mill"
	)
	spoof := older + "\n\n[" + newerTS + "] Person Two: " + newer
	for i, tc := range []struct {
		name               string
		pending, inFlight  bool
		restart            bool
		olderText, deleted string
	}{
		{name: "A: the older member deleted after the carry exists", olderText: older, deleted: olderTS},
		{name: "A: the older member deleted, then a restart", olderText: older, deleted: olderTS, restart: true},
		{name: "A: the newer member deleted, then a restart", olderText: older, deleted: newerTS, restart: true},
		{name: "A: the older member deleted while the envelope's POST is in flight", olderText: older, deleted: olderTS, inFlight: true},
		{name: "B: pending, the older member deleted, then concluded delivered", olderText: older, deleted: olderTS, pending: true},
		{name: "B: pending, the older member deleted, a restart, then concluded delivered", olderText: older, deleted: olderTS, pending: true, restart: true},
		{name: "B: the deleted older text imitates the newer member's line, with a restart", olderText: spoof, deleted: olderTS, pending: true, restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bead := fmt.Sprintf("sess-mayor-batchdel-%d", i)
			rig := newJoinRig(t, bead, fmt.Sprintf("conv-old-batchdel-%d", i), fmt.Sprintf("conv-new-batchdel-%d", i), channel, newerTS)
			receiptID := fmt.Sprintf("rcpt-batchdel-%d", i)
			if tc.pending {
				rig.city.inboundReceipts[newerTS] = fmt.Sprintf(`{"delivery":{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`, receiptID, bead)
			} else {
				rig.city.inboundReceipts[newerTS] = fmt.Sprintf(`{"delivery":{"receipt_id":%q,"status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`, receiptID, bead)
			}
			if tc.inFlight {
				rig.mu.Lock()
				rig.intercept = func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/extmsg/inbound") {
						rig.cfg.coalescer.markDeleted(channel, tc.deleted)
					}
					return false
				}
				rig.mu.Unlock()
			}
			member := func(ts, id, name, text string) pendingChannelInbound {
				return pendingChannelInbound{inbound: externalInboundMessage{
					ProviderMessageID: ts, Text: text, DedupKey: "slack-" + ts,
					Conversation: conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
					Actor:        externalActor{ID: id, DisplayName: name},
					ReceivedAt:   rig.now, injectionStartedAt: rig.now,
				}}
			}
			deliverCfg := rig.cfg
			rig.cfg.coalescer.deliver = func(ch string, b []pendingChannelInbound) error { return deliverCoalescedBatch(deliverCfg, ch, b) }
			olderMember := member(olderTS, "UEXAMPLE1", "Person One", tc.olderText)
			olderMember.inbound.Attachments = []externalAttachment{{ProviderID: "F0EXAMPLE1", URL: "https://files.example.invalid/older-kites.txt", MIMEType: "text/plain"}}
			rig.cfg.coalescer.enqueue(channel, olderMember)
			rig.cfg.coalescer.enqueue(channel, member(newerTS, "UEXAMPLE2", "Person Two", newer))
			rig.cfg.coalescer.flushAheadOf(channel, "")
			if !tc.inFlight {
				rig.cfg.coalescer.markDeleted(channel, tc.deleted)
			}
			if tc.restart {
				rig.restartRecovery()
			}
			if tc.pending {
				rig.city.mu.Lock()
				rig.city.pollResponses[receiptID] = fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":{"receipt_id":%q,"status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
					receiptID, receiptID, bead)
				rig.city.mu.Unlock()
			}
			rig.run(rig.base.Add(2*time.Minute), map[time.Duration]func(){30 * time.Second: rig.startSuccessor})

			kept, gone := newer, tc.olderText
			if tc.deleted == newerTS {
				kept, gone = older, newer
			}
			rig.city.mu.Lock()
			bodies := append([]string(nil), rig.city.sessionDirectPosts...)
			rig.city.mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("carried %d times, want once", len(bodies))
			}
			body := bodies[0]
			t.Logf("CARRY %q", body)
			if strings.Contains(body, gone) || (tc.olderText == spoof && strings.Contains(body, older)) {
				t.Fatalf("the successor got the text its sender deleted: %q", body)
			}
			if n := strings.Count(body, kept); n != 1 {
				t.Fatalf("the undeleted member's text is in the carried copy %d times, want once: %q", n, body)
			}
			if !strings.Contains(body, deletedBySenderNotice) {
				t.Fatalf("the carried copy does not say a member was deleted: %q", body)
			}
			c := rig.counts()
			if c.deadLetters != 0 || c.lossMails != 0 {
				t.Fatalf("dead-letter rows %d, loss mails %d; want none", c.deadLetters, c.lossMails)
			}
			// No stored copy keeps the deleted text or the batch's files.
			r := rig.cfg.inboundRecovery
			r.mu.Lock()
			for _, carry := range r.state.HandoffCarry {
				if strings.Contains(carry.Inbound.Text, gone) || len(carry.Inbound.Attachments) > 0 || len(carry.TrustedFilePaths) > 0 {
					r.mu.Unlock()
					t.Fatalf("a stored carry keeps the deleted text or the batch's files: %+v", carry.Inbound)
				}
			}
			for _, e := range r.state.Entries {
				if s := e.Submission; s != nil && (strings.Contains(s.Inbound.Text, gone) || len(s.Inbound.Attachments) > 0) {
					r.mu.Unlock()
					t.Fatalf("a held submission keeps the deleted text or the batch's files: %+v", s.Inbound)
				}
			}
			r.mu.Unlock()
			if tc.pending {
				shas := map[string][]string{}
				files, _ := filepath.Glob(filepath.Join(rig.cfg.inboundJournal.dir, "*.jsonl"))
				for _, file := range files {
					data, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
						var rec inboundJournalRecord
						if json.Unmarshal([]byte(line), &rec) == nil && rec.ReceiptID == receiptID {
							shas[rec.Phase] = append(shas[rec.Phase], rec.PayloadSHA256)
						}
					}
				}
				if len(shas["accepted"]) != 1 || len(shas["concluded"]) == 0 {
					t.Fatalf("journal digests by phase %v: want one accepted row and its concluded rows", shas)
				}
				for _, sha := range shas["concluded"] {
					if sha != shas["accepted"][0] {
						t.Fatalf("a concluded row's digest %s differs from the accepted row's %s", sha, shas["accepted"][0])
					}
				}
			}
		})
	}
}
