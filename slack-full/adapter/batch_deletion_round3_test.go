package main

// PR 200 round 3 (gp-q83hk): a sender's deletion of one member of a coalesced
// batch, around a mayor's handoff. A deletion removes only the deleted
// member's words: every undeleted member reaches the successor exactly once,
// the deleted text never, and a carry the successor took is proven by what
// was carried: it settles, raises no unseen alarm and is never carried again.
// Every id and text here is invented.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	r3Channel = "DTEST31"
	r3OlderTS = "1700031000.000100"
	r3NewerTS = "1700031001.000100"
	r3PeerTS  = "1700030999.000100"
	r3Older   = "amber kites cross the north field at noon"
	r3Newer   = "seven paper boats drift past the old mill"
	r3Peer    = "helper note: the build queue is empty"
	r3Path    = "/tmp/gc-slack-adapter/inbound/C1234567890/1700000000.000100-image.png"
)

// r3Rig is the join rig with a batch of two lines from two people: the older
// and the newer member, in one envelope under the newer line's ts.
type r3Rig struct {
	*joinRig
	receiptID string
	// successorAt is where the posts to the session start once the
	// successor is up: every later one is a copy the successor gets.
	successorAt int
}

func newR3Rig(t *testing.T, n int, pending bool) *r3Rig {
	t.Helper()
	bead := fmt.Sprintf("sess-mayor-r3-%d", n)
	rig := newJoinRig(t, bead, fmt.Sprintf("conv-old-r3-%d", n), fmt.Sprintf("conv-new-r3-%d", n), r3Channel, r3NewerTS)
	b := &r3Rig{joinRig: rig, receiptID: fmt.Sprintf("rcpt-r3-%d", n)}
	status := "delivered"
	if pending {
		status = "pending"
		rig.city.pollResponses[b.receiptID] = fmt.Sprintf(`{"receipt_id":%q,"state":"pending"}`, b.receiptID)
	}
	rig.city.inboundReceipts[r3NewerTS] = fmt.Sprintf(`{"delivery":{"receipt_id":%q,"status":%q,"members":[{"session_id":%q,"status":%q}]}}`,
		b.receiptID, status, bead, status)
	return b
}

func (b *r3Rig) member(ts, id, name, text string) pendingChannelInbound {
	return pendingChannelInbound{inbound: externalInboundMessage{
		ProviderMessageID: ts, Text: text, DedupKey: "slack-" + ts,
		Conversation: conversationRef{Provider: "slack", ConversationID: r3Channel, Kind: "dm"},
		Actor:        externalActor{ID: id, DisplayName: name},
		ReceivedAt:   b.now, injectionStartedAt: b.now,
	}}
}

// withFile gives the member a downloaded file whose local path stands in its
// text, as the adapter writes it.
func withFile(p pendingChannelInbound) pendingChannelInbound {
	p.inbound.Text += "\n\n[1 Slack file attached]\n- boats.png (image/png): " + r3Path
	p.inbound.Attachments = []externalAttachment{{ProviderID: "F0EXAMPLE3", URL: "file://" + r3Path, MIMEType: "image/png"}}
	p.inbound.trustedFilePaths = []string{"file://" + r3Path}
	return p
}

// flush delivers the members as one coalesced batch, as the coalescer does.
func (b *r3Rig) flush(members ...pendingChannelInbound) {
	deliverCfg := b.cfg
	b.cfg.coalescer.deliver = func(ch string, batch []pendingChannelInbound) error {
		return deliverCoalescedBatch(deliverCfg, ch, batch)
	}
	for _, m := range members {
		b.cfg.coalescer.enqueue(r3Channel, m)
	}
	b.cfg.coalescer.flushAheadOf(r3Channel, "")
}

// sendDirect gives the batch's envelope to the session as a direct body, by
// the alias dispatch road (sendAliasDispatch), and holds it when gc did not
// vouch for it. The fake city answers that one post with answer.
func (b *r3Rig) sendDirect(answer string, members ...pendingChannelInbound) {
	b.t.Helper()
	text, spans := formatCoalescedBlockSpans(b.cfg, r3Channel, members)
	env := members[len(members)-1].inbound
	env.Text, env.batchSpans = text, spans
	env.injectionWindows = nil
	for _, m := range members {
		env.injectionWindows = append(env.injectionWindows, injectionWindow{MessageTS: m.inbound.ProviderMessageID})
		env.Attachments = append(env.Attachments, m.inbound.Attachments...)
		env.trustedFilePaths = append(env.trustedFilePaths, m.inbound.trustedFilePaths...)
	}
	env.DedupKey = coalesceBatchDedupKey(members)
	body := formatRoomReminder(b.cfg, env, "room")
	// The ending conversation never takes this post.
	b.city.mu.Lock()
	b.city.autoAppendNewConv = false
	b.city.mu.Unlock()
	if answer != "" {
		b.mu.Lock()
		b.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/session/"+b.sessionBead+"/messages") {
				return false
			}
			b.mu.Lock()
			b.intercept = nil
			b.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, answer)
			return true
		}
		b.mu.Unlock()
	}
	receipt, ok := sendAliasDispatch(b.cfg, b.sessionBead, "", body, env)
	b.city.mu.Lock()
	b.city.autoAppendNewConv = true
	b.city.mu.Unlock()
	if !ok {
		b.t.Fatalf("direct send not accepted")
	}
	if receipt.verdict(true) != receiptVouched {
		if err := b.cfg.inboundRecovery.holdAlias(env, b.sessionBead, "", body, receipt); err != nil {
			b.t.Fatalf("holdAlias: %v", err)
		}
	}
}

func (b *r3Rig) concludeDelivered() {
	b.city.mu.Lock()
	defer b.city.mu.Unlock()
	b.city.pollResponses[b.receiptID] = fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":{"receipt_id":%q,"status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
		b.receiptID, b.receiptID, b.sessionBead)
}

func (b *r3Rig) startSuccessorHere() {
	b.city.mu.Lock()
	b.successorAt = len(b.city.sessionDirectPosts)
	b.city.mu.Unlock()
	b.startSuccessor()
}

// copies are the posts the session got after its successor started, and
// every room POST after the first (each lands in the session's current
// conversation).
func (b *r3Rig) copies() []string {
	b.city.mu.Lock()
	defer b.city.mu.Unlock()
	out := append([]string(nil), b.city.sessionDirectPosts[b.successorAt:]...)
	for i, p := range b.city.extmsgPosts {
		if i > 0 {
			out = append(out, p.Text)
		}
	}
	return out
}

// stored is every text the adapter keeps of the batch: the hold loop's
// entries, their direct bodies and submissions, and the carries.
func (b *r3Rig) stored() []string {
	r := b.cfg.inboundRecovery
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.state.Entries {
		out = append(out, e.Inbound.Text, e.AliasBody)
		if e.Submission != nil {
			out = append(out, e.Submission.Inbound.Text)
		}
	}
	for _, c := range r.state.HandoffCarry {
		out = append(out, c.Inbound.Text, c.DirectBody)
	}
	return out
}

func r3Count(texts []string, needle string) int {
	n := 0
	for _, s := range texts {
		n += strings.Count(s, needle)
	}
	return n
}

// TestBatchDeletionNeverLosesAnUndeletedMember is the class of the Fable
// read's finding 1 at once: every batch shape the rig builds (a file on the
// undeleted member, a peer bot's context ahead of the block, a direct body,
// minimal injection), each member deleted in turn, in both orders (the carry
// made before the deletion; the pending submission concluded delivered after
// it), with an adapter restart after the deletion. The undeleted member's
// text reaches the successor once, and the deleted text never.
func TestBatchDeletionNeverLosesAnUndeletedMember(t *testing.T) {
	n := 0
	for _, shape := range []string{"file", "peer", "direct", "minimal"} {
		for _, pending := range []bool{false, true} {
			for _, deleteOlder := range []bool{true, false} {
				order := "carry first"
				if pending {
					order = "pending, concluded after"
				}
				which := "newer deleted"
				if deleteOlder {
					which = "older deleted"
				}
				name := shape + ", " + order + ", " + which
				n++
				t.Run(name, func(t *testing.T) {
					b := newR3Rig(t, n, pending)
					if shape == "minimal" {
						b.cfg.injectionMode = "minimal"
						b.restartRecovery()
					}
					older := b.member(r3OlderTS, "UEXAMPLE1", "Person One", r3Older)
					newer := b.member(r3NewerTS, "UEXAMPLE2", "Person Two", r3Newer)
					deletedTS, deleted, kept := r3NewerTS, r3Newer, r3Older
					if deleteOlder {
						deletedTS, deleted, kept = r3OlderTS, r3Older, r3Newer
					}
					if shape == "file" {
						if deleteOlder {
							newer = withFile(newer)
						} else {
							older = withFile(older)
						}
					}
					if shape == "peer" {
						peer := b.member(r3PeerTS, "BEXAMPLE9", "Helper Bot", r3Peer)
						peer.inbound.Actor.IsBot = true
						b.cfg.peerContext.add(peerContextItem{Label: "helper", ActorID: "BEXAMPLE9", Channel: r3Channel, TS: r3PeerTS, Text: r3Peer, inbound: peer.inbound})
					}
					if shape == "direct" {
						answer := ""
						if pending {
							answer = fmt.Sprintf(`{"delivery":{"receipt_id":%q,"status":"pending","members":[{"session_id":%q,"status":"pending"}]}}`, b.receiptID, b.sessionBead)
						}
						b.sendDirect(answer, older, newer)
					} else {
						b.flush(older, newer)
					}
					b.cfg.coalescer.markDeleted(r3Channel, deletedTS)
					b.restartRecovery()
					if pending {
						b.concludeDelivered()
					}
					b.run(b.base.Add(4*time.Minute), map[time.Duration]func(){30 * time.Second: b.startSuccessorHere})

					copies := b.copies()
					got, leaked, stored := r3Count(copies, kept), r3Count(copies, deleted), r3Count(b.stored(), deleted)
					t.Logf("R3 %s: copies to the successor %d; the undeleted member's text in them %d times, the deleted text %d times; stored copies holding the deleted text %d",
						name, len(copies), got, leaked, stored)
					if got != 1 || leaked != 0 || stored != 0 {
						for i, c := range copies {
							t.Logf("R3 %s: copy %d: %q", name, i+1, c)
						}
						t.Fatalf("the undeleted member reached the successor %d times (want 1); the deleted text %d times in its copies and %d in stored copies (want 0 and 0)",
							got, leaked, stored)
					}
				})
			}
		}
	}
}

// TestRedactedCarryIsProvenByItsSuccessor is the Fable read's finding 2: a
// batch reaches an ending conversation, one member is deleted, the successor
// takes the redacted carry and finishes a turn; the run goes past the
// 3-minute unseen window and through a second handoff inside the carry's
// 2 hours, with an adapter restart after the deletion and another between
// the carry's post and its proof. The carry posts once, the third
// conversation never gets the line, no unseen alarm rises, and the journal
// row is ingested. The single deleted line (no batch) is the same class at
// main.
func TestRedactedCarryIsProvenByItsSuccessor(t *testing.T) {
	for i, tc := range []struct {
		name, deleted string
		single        bool
	}{
		{name: "the older member deleted", deleted: r3OlderTS},
		{name: "the newer member deleted", deleted: r3NewerTS},
		{name: "control: nothing deleted"},
		{name: "a single line deleted, no batch", deleted: r3NewerTS, single: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newR3Rig(t, 100+i, false)
			if tc.single {
				b.flush(b.member(r3NewerTS, "UEXAMPLE2", "Person Two", r3Newer))
			} else {
				b.flush(b.member(r3OlderTS, "UEXAMPLE1", "Person One", r3Older), b.member(r3NewerTS, "UEXAMPLE2", "Person Two", r3Newer))
			}
			if tc.deleted != "" {
				b.cfg.coalescer.markDeleted(r3Channel, tc.deleted)
			}
			b.restartRecovery()
			convC := b.convNew + "-third"
			b.run(b.base.Add(12*time.Minute), map[time.Duration]func(){
				30 * time.Second: b.startSuccessorHere,
				// Between the carry's post and its proof: what was carried
				// is read back from the saved state.
				35 * time.Second: b.restartRecovery,
				60 * time.Second: func() {
					b.city.appendEntry(b.convNew, fakeAssistantEntry(b.convNew, "r3-second-done", b.now, "end_turn"))
				},
				6 * time.Minute: func() {
					b.city.setActiveConv(convC)
					b.city.appendEntry(convC, fakeUserEntry(convC, "r3-third-boot", b.now, "new mayor startup prompt"))
				},
			})
			c := b.counts()
			inThird := b.city.deliveriesFor(convC, r3NewerTS)
			_, ingested := journalHasStatus(t, b.cfg.inboundJournal, r3Channel, r3NewerTS, "ingested")
			t.Logf("R3 %s: carries=%d in_second=%d in_third=%d unseen=%d dead_letters=%d loss_mails=%d journal_ingested=%t",
				tc.name, c.carry, c.successor, inThird, c.unseen, c.deadLetters, c.lossMails, ingested)
			if c.carry != 1 || inThird != 0 || c.unseen != 0 || !ingested {
				t.Fatalf("carries %d, copies in the third conversation %d, unseen alarms %d, journal ingested %t; want 1, 0, 0, true",
					c.carry, inThird, c.unseen, ingested)
			}
		})
	}
}
