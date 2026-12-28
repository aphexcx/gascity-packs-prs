package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueuedLateProofKeepsNewerBusyMark(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-busy", 90))
	r := rig.cfg.inboundRecovery
	marks := newBusyReactionRegistry()
	r.busyMarks = marks
	msg := examplePending("C1", rig.ts, "queued")
	msg.inbound.ReplyToMessageID = "100.01"
	done, _ := marks.markBoth("C1", msg.inbound.ReplyToMessageID, rig.ts)
	close(done)
	if err := r.hold(msg, queuedForReplacementReceipt("ir-busy", "s1", 90), false, true); err != nil {
		t.Fatal(err)
	}
	newer := "1800000000.000002"
	done, _ = marks.markBoth("C1", msg.inbound.ReplyToMessageID, newer)
	close(done)
	finished := false
	r.finished = func(e inboundRecoveryEntry) {
		finished = true
		if done, displaced := r.restoreBusy(e); done != nil {
			close(done)
			t.Errorf("restored obsolete reaction, displaced %d marks", len(displaced))
		}
	}
	r.queuedVerdict("ir-busy", recoveryKey(msg.inbound), "s1", true)
	r.tick(false)
	if ts, _ := marks.pending("C1", msg.inbound.ReplyToMessageID); !finished || ts != newer {
		t.Fatalf("finished=%v thread mark=%s, want %s", finished, ts, newer)
	}
}

func TestQueuedRetryPreservesSubmission(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-retry", 90))
	r := rig.cfg.inboundRecovery
	msg := examplePending("C1", rig.ts, "retry")
	if err := r.hold(msg, deliveryReceipt{}, false); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Minute)
	r.tick(false)
	r.queuedVerdict("ir-retry", recoveryKey(msg.inbound), "s1", false)
	r.tick(false)
	r.deadLetterAlerts.wait()
	rows := readDeadLetter(t, rig.cfg)
	if len(rows) != 1 || rig.postCount() != 1 {
		t.Fatalf("rows=%d posts=%d, want one each", len(rows), rig.postCount())
	}
	row := rows[0]
	if row.Submission == nil || row.Submission.Inbound.Text != rig.posted[0].Text || len(row.TargetSessions) != 1 || row.TargetSessions[0] != "s1" {
		t.Fatalf("queued retry missing submitted envelope or target: submission=%v targets=%v", row.Submission, row.TargetSessions)
	}
}

func TestQueuedPollStopsAtHoldBound(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-bound", 90))
	rig.pollState = "pending"
	r := rig.cfg.inboundRecovery
	r.bound = 7 * time.Second
	rig.send()
	for _, sec := range []int{5, 7, 12, 30} {
		rig.now = rig.start.Add(time.Duration(sec) * time.Second)
		r.tick(false)
		if sec >= 7 && rig.pollCount() != 2 {
			t.Errorf("at %ds: got %d polls, want one regular and one final poll", sec, rig.pollCount())
		}
	}
	key := originKey("C1", rig.ts)
	if e := r.state.Entries[key]; !e.observingQueue() || e.QueuedHandoff.Open {
		t.Fatal("the final poll should leave only the observer following the line")
	}
	r.queuedVerdict("ir-bound", key, "s1", true)
	r.tick(false)
	if r.state.Entries[key].DeliveredAt.IsZero() || rig.postCount() != 1 {
		t.Fatal("late observation did not settle the original copy")
	}
}

func TestQueuedMissAtHoldBoundExplainsLoss(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-room", 90))
	rig.poll = strings.TrimSuffix(rig.answer, "]}") + `,{"session_id":"s2","status":"failed"}]}`
	rig.cfg.inboundRecovery.bound = 5 * time.Second
	rig.send()
	rig.run(rig.start.Add(15*time.Second), nil)
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if len(rig.posted) != 1 || len(rig.direct) != 0 || len(rig.lossBodies) != 1 ||
		!strings.Contains(rig.lossBodies[0], "room member delivery unconfirmed at the hold bound") {
		t.Fatalf("want one specific loss report and no retry, got room=%d direct=%d mail=%v", len(rig.posted), len(rig.direct), rig.lossBodies)
	}
}

func TestQueuedJournalRetryAfterBackstop(t *testing.T) {
	for _, proven := range []bool{false, true} {
		name := "retired"
		if proven {
			name = "delivered"
		}
		t.Run(name, func(t *testing.T) {
			rig := newQueuedLineRig(t, gcQueuedAnswer("ir-late", 90))
			rig.send()
			r := rig.cfg.inboundRecovery
			key := originKey("C1", rig.ts)
			j := rig.cfg.inboundJournal
			dir := j.dir
			files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil || len(files) != 1 {
				t.Fatalf("initial journal: %v %v", files, err)
			}
			j.dir = files[0]
			rig.now = rig.start.Add(5 * time.Second)
			r.tick(false)
			if proven {
				r.queuedVerdict("ir-late", key, "s1", true)
			}
			rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
			r.tick(false)
			r.deadLetterAlerts.wait()
			e := r.state.Entries[key]
			if e.observingQueue() || e.DeliveredAt.IsZero() == proven || e.DeadLetteredAt.IsZero() != proven {
				t.Fatalf("backstop did not settle: delivered=%v dead=%v", e.DeliveredAt, e.DeadLetteredAt)
			}
			j.dir = dir
			for range 2 {
				if err := installInboundRecovery(&rig.cfg); err != nil {
					t.Fatal(err)
				}
				rig.now = rig.now.Add(10 * time.Second)
				rig.wire(true)
			}
			data, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(data), `"phase":"concluded"`); n != 1 || rig.postCount() != 1 || rig.pollCount() != 1 {
				t.Fatalf("conclusions=%d posts=%d polls=%d, want one each", n, rig.postCount(), rig.pollCount())
			}
		})
	}
}

func TestQueuedConclusionRetriesJournalAppend(t *testing.T) {
	for _, tc := range []struct{ name, post string }{
		{"queued post", gcQueuedAnswer("ir-append", 90)},
		{"queued at final poll", `{"receipt_id":"ir-append","status":"pending"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkQueuedJournalRetry(t, tc.post)
		})
	}
}

func checkQueuedJournalRetry(t *testing.T, post string) {
	rig := newQueuedLineRig(t, post)
	rig.poll = gcQueuedAnswer("ir-append", 90)
	rig.send()
	r := rig.cfg.inboundRecovery
	r.bound = 5 * time.Second
	key := originKey("C1", rig.ts)
	j := rig.cfg.inboundJournal
	dir := j.dir
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("initial journal: %v %v", files, err)
	}
	// A regular file cannot host the journal. State saves still work.
	j.dir = files[0]
	rig.now = rig.start.Add(5 * time.Second)
	r.tick(false)
	if h := r.state.Entries[key].QueuedHandoff; h == nil || !h.Open {
		t.Error("a failed append ended the hand-off's polls")
	}
	j.dir = dir
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.wire(false)
	r = rig.cfg.inboundRecovery
	for _, sec := range []int{10, 15, 20} {
		rig.now = rig.start.Add(time.Duration(sec) * time.Second)
		r.tick(false)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if h := r.state.Entries[key].QueuedHandoff; h == nil || h.Open || strings.Count(string(data), `"phase":"concluded"`) != 1 || rig.postCount() != 1 || rig.pollCount() != 1 {
		t.Fatalf("want one durable conclusion, one POST and no more polls: handoff=%+v", h)
	}
}

func TestQueuedRetryWaitsToResolveNotice(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-notice", 90))
	r := rig.cfg.inboundRecovery
	r.noticeRooms = []string{"C1"}
	var edits []string
	r.notice = func(_, _, ts, text string) (string, error) {
		if ts != "" {
			edits = append(edits, text)
		}
		return "102.01", nil
	}
	msg := examplePending("C1", rig.ts, "retry")
	if err := r.hold(msg, deliveryReceipt{}, false); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Minute)
	r.updateNotices()
	if r.state.Notices["C1"].TS == "" {
		t.Fatal("expected initial hold notice")
	}
	r.tick(false)
	if len(edits) != 0 || r.state.Notices["C1"].Resolved {
		t.Fatalf("outcome before observer verdict: %v", edits)
	}
	r.queuedVerdict("ir-notice", recoveryKey(msg.inbound), "s1", true)
	r.tick(false)
	if len(edits) != 1 || strings.Contains(edits[0], "by hand") || !r.state.Notices["C1"].Resolved {
		t.Fatalf("expected one successful outcome, got %v", edits)
	}
}

func TestQueuedLaterLineDoesNotDelayHeldIncident(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-held", 90))
	r := rig.cfg.inboundRecovery
	r.noticeRooms = []string{"C1"}
	var edits []string
	r.notice = func(_, _, ts, text string) (string, error) {
		if ts != "" {
			edits = append(edits, text)
		}
		return "102.01", nil
	}
	held := examplePending("C1", rig.ts, "held")
	if err := r.hold(held, deliveryReceipt{}, false); err != nil {
		t.Fatal(err)
	}
	rig.now = rig.now.Add(time.Minute)
	r.updateNotices()
	r.tick(false)
	rig.now = rig.now.Add(time.Second)
	if err := r.hold(examplePending("C1", "1700000200.000200", "later"), queuedForReplacementReceipt("ir-later", "s1", 90), false); err != nil {
		t.Fatal(err)
	}
	r.queuedVerdict("ir-held", recoveryKey(held.inbound), "s1", true)
	r.tick(false)
	if !r.state.Notices["C1"].Resolved || len(edits) != 1 || strings.Contains(edits[0], "by hand") {
		t.Fatalf("a later queued line kept the incident open: %v", edits)
	}
}

func TestQueuedProofIndexOncePerPass(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-one", 90))
	r := rig.cfg.inboundRecovery
	for ts, id := range map[string]string{"101.01": "ir-one", "101.02": "ir-two", "101.03": "ir-one"} {
		if err := r.hold(examplePending("C1", ts, "queued"), queuedForReplacementReceipt(id, "s1", 90), false); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	read := r.readQueued
	r.readQueued = func() (queuedProofIndex, error) {
		reads++
		proofs, err := read()
		if err == nil {
			proofs["ir-one"] = map[string]bool{"s1": true}
		}
		return proofs, err
	}
	r.tick(false)
	if reads != 1 {
		t.Fatalf("journal reads=%d for three entries, want one", reads)
	}
	for _, e := range r.state.Entries {
		if want := e.QueuedHandoff.ReceiptID == "ir-one"; !e.DeliveredAt.IsZero() != want {
			t.Fatalf("receipt %s settled with the wrong proof", e.QueuedHandoff.ReceiptID)
		}
	}
	r.tick(false)
	if reads != 1 {
		t.Fatalf("read journal again without new work")
	}
}

func partialQueueAnswer() string {
	return strings.Replace(gcQueuedAndDeliveredAnswer("ir-room", 90), `"status":"pending"`, `"status":"partial"`, 1)
}

const roomWithPartialPaste = `{"receipt_id":"ir-room","status":"pending","members":[
	{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
	{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`

func TestQueuedPasteJournalReadBound(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failedTicks int
		proof       bool
		wantCopyAt  int
	}{
		{"healthy", 0, false, 1},
		{"one failed tick", 1, false, 2},
		{"proof recovered on retry", 1, true, 0},
		{"journal stays unreadable", 4, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newQueuedLineRig(t, roomWithPartialPaste)
			rig.send()
			r := rig.cfg.inboundRecovery
			tick := 0
			r.readQueued = func() (queuedProofIndex, error) {
				if tick <= tc.failedTicks {
					return nil, os.ErrPermission
				}
				if tc.proof {
					return queuedProofIndex{"ir-room": {"s2": true}}, nil
				}
				return nil, nil
			}
			for tick = 1; tick <= 4; tick++ {
				rig.now = rig.start.Add(time.Duration(tick) * 5 * time.Second)
				r.tick(false)
				want := 0
				if tc.wantCopyAt != 0 && tick >= tc.wantCopyAt {
					want = 1
				}
				if len(rig.direct["s2"]) != want || len(rig.direct["s1"]) != 0 || rig.postCount() != 1 {
					t.Fatalf("tick %d: room=%d direct=%v, want one room POST and %d copies to s2 only", tick, rig.postCount(), rig.direct, want)
				}
			}
		})
	}
}

func TestQueuedProofBetweenPollAndHandoff(t *testing.T) {
	rig := newQueuedLineRig(t, roomWithPartialPaste)
	rig.send()
	r := rig.cfg.inboundRecovery
	line := examplePending("C2", "101.02", "next line")
	pending := deliveryReceipt{present: true, id: "ir-next", status: "pending", targetSessionID: "s3"}
	if err := r.hold(line, pending, false); err != nil {
		t.Fatal(err)
	}
	// The paste needs a snapshot before its poll. The observer then
	// proves the second line while its ordinary receipt poll is in flight,
	// before there is a hand-off to receive the live verdict.
	reads := 0
	var proofs queuedProofIndex
	r.readQueued = func() (queuedProofIndex, error) {
		reads++
		return proofs, nil
	}
	r.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		if id == "ir-room" {
			return receiptPollPending, deliveryReceipt{}, nil
		}
		if id != "ir-next" || reads != 1 {
			t.Fatalf("unexpected poll of %q after %d journal reads", id, reads)
		}
		proofs = queuedProofIndex{id: {"s3": true}}
		return receiptPollConcluded, queuedForReplacementReceipt(id, "s3", 90), nil
	}
	rig.now = rig.start.Add(5 * time.Second)
	r.tick(false)
	e := r.state.Entries[recoveryKey(line.inbound)]
	if e.DeliveredAt.IsZero() || e.QueuedHandoff == nil || !e.QueuedHandoff.provenAll() {
		t.Fatalf("new hand-off missed mid-tick proof: reads=%d handoff=%+v", reads, e.QueuedHandoff)
	}
}

func TestQueuedMixedRoomKeepsOnePost(t *testing.T) {
	whole := strings.Replace(gcQueuedAndDeliveredAnswer("ir-room", 90), `"status":"delivered"`, `"status":"pending"`, 1)
	for _, tc := range []struct{ name, post, poll string }{
		{"partial", partialQueueAnswer(), ""},
		{"whole pending sibling", whole, ""},
		{"partial poll", gcQueuedAndDeliveredAnswer("ir-room", 90), partialQueueAnswer()},
		{"ordinary poll", `{"receipt_id":"ir-room","status":"pending"}`, partialQueueAnswer()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newQueuedLineRig(t, tc.post)
			rig.poll = tc.poll
			rig.send()
			r := rig.cfg.inboundRecovery
			rig.now = rig.now.Add(time.Minute)
			r.tick(false)
			e := r.state.Entries[recoveryKey(examplePending("C1", rig.ts, "").inbound)]
			if h := e.QueuedHandoff; h == nil || h.Open || len(h.Sessions) != 2 || rig.postCount() != 1 {
				t.Fatalf("handoff=%+v posts=%d, want both members observed after one POST", h, rig.postCount())
			}
		})
	}
}

func TestRoomProofBeforeReceiptLookup(t *testing.T) {
	// A member-bearing POST already contains the final rows. A delayed
	// lookup returns those same rows, even if one session has since read it.
	rig := newQueuedLineRig(t, gcQueuedAndDeliveredAnswer("ir-room", 90))
	rig.pollState = "pending"
	rig.send()
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(10 * time.Second), "s2": rig.start.Add(time.Minute)}
	rig.run(rig.start.Add(15*time.Second), nil)
	h := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].QueuedHandoff
	if h == nil || !h.Open || len(h.Proven) != 1 || h.Proven[0] != "s1" {
		t.Fatalf("want one proof before lookup succeeds, got %+v", h)
	}
	rig.mu.Lock()
	rig.pollState = "concluded"
	rig.mu.Unlock()
	rig.run(rig.start.Add(2*time.Minute), nil)
	if rig.postCount() != 1 || len(rig.direct) != 0 || rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].DeliveredAt.IsZero() {
		t.Fatalf("proof lost or duplicated: posts=%d direct=%v", rig.postCount(), rig.direct)
	}
}

func TestRoomRepeatedSelectorKeepsOnePost(t *testing.T) {
	const whole = `{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90}`
	const sibling = `{"session_id":"s2","status":"delivered","delivered_bytes":90,"expected_bytes":90}`
	for _, miss := range []string{
		`{"session_id":"s1","status":"failed"}`,
		`{"session_id":"s1","status":"held"}`,
		`{"session_id":"s1","status":"partial","delivered_bytes":20,"expected_bytes":90}`,
		`{"session_id":"s1","status":"delivered","delivered_bytes":20,"expected_bytes":90}`,
		`{"session_id":"s1","status":"pending","delivered_bytes":20,"expected_bytes":90}`,
	} {
		for _, tc := range []struct{ name, covered string }{
			{"delivered", whole},
			{"pasted", strings.Replace(whole, "delivered", "pending", 1)},
			{"queued", `{"session_id":"s1","status":"pending","delivered_bytes":0,"expected_bytes":90}`},
		} {
			t.Run(tc.name+"/"+miss, func(t *testing.T) {
				for _, members := range []string{miss + "," + tc.covered, tc.covered + "," + miss} {
					answer := `{"receipt_id":"ir-room","status":"pending","members":[` + members + "," + sibling + `]}`
					rig := newQueuedLineRig(t, answer)
					rig.send()
					rig.landedAt = rig.start.Add(10 * time.Second)
					for _, offset := range []time.Duration{5 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
						rig.now = rig.start.Add(offset)
						rig.run(rig.now, nil)
					}
					if rig.postCount() != 1 || len(rig.direct) != 0 || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
						t.Errorf("members=%s room=%d direct=%v loss=%d unseen=%d", members, rig.postCount(), rig.direct, rig.lossMails.Load(), rig.unseenMails)
					}
				}
			})
		}
	}
}

func TestRoomRepeatedSelectorKeepsOtherMisses(t *testing.T) {
	for _, session := range []string{"s2", ""} {
		r := deliveryReceipt{present: true, id: "ir-room", status: "pending", members: []deliveryReceiptMember{
			{SessionID: "s1", Status: "failed"},
			{SessionID: "s1", Status: "delivered"},
			{SessionID: session, Status: "failed"},
		}}
		if r.verdict(true) != receiptUnconfirmed || r.landedUnconfirmed() {
			t.Fatalf("duplicate masked a different miss for %q", session)
		}
		_, missed, _ := r.queuedMembers(true)
		if session == "" && len(missed) != 0 || session != "" && (len(missed) != 1 || missed[0] != session) {
			t.Fatalf("unexpected direct retry targets for %q: %v", session, missed)
		}
	}
}

func TestRoomSplitDeliveredAlarm(t *testing.T) {
	const mixed = `{"receipt_id":"ir-room","status":"pending","members":[
		{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
		{"session_id":"s2","status":"failed"}]}`
	for _, post := range []string{mixed, `{"receipt_id":"ir-room","status":"pending"}`} {
		rig := newQueuedLineRig(t, post)
		rig.poll = mixed
		rig.send()
		rig.landedFor = map[string]time.Time{"s2": rig.start.Add(time.Minute)}
		rig.run(rig.start.Add(ingestionWindow-time.Second), nil)
		if rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
			t.Fatal("alarm before the delivered member's observation window")
		}
		rig.run(rig.start.Add(ingestionWindow+time.Minute), nil)
		if len(rig.unseenRows) != 1 || len(rig.unseenRows[0].TargetSessions) != 1 || rig.unseenRows[0].TargetSessions[0] != "s1" {
			t.Errorf("want one timely unseen alarm for s1, got %+v", rig.unseenRows)
		}
		rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
		rig.run(rig.now, nil)
		if rig.lossMails.Load() != 0 || rig.deadLetterRows() != 0 || rig.unseenMails != 1 || rig.postCount() != 1 || len(rig.direct["s2"]) != 1 {
			t.Errorf("loss=%d unseen=%d room=%d direct=%v", rig.lossMails.Load(), rig.unseenMails, rig.postCount(), rig.direct)
		}
	}
}

func TestRoomSilentObserverAfterLoss(t *testing.T) {
	const post = `{"receipt_id":"ir-room","status":"pending","members":[
		{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
		{"session_id":"s2","status":"failed"}]}`
	rig := newQueuedLineRig(t, post)
	rig.send()
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(time.Minute)}
	r := rig.cfg.inboundRecovery
	// Run only recovery until the delivered copy's 13-minute backstop.
	r.tick(false)
	rig.now = rig.start.Add(13 * time.Minute)
	r.tick(false)
	r.deadLetterAlerts.wait()
	if rig.lossMails.Load() != 1 || rig.deadLetterRows() != 1 {
		t.Fatalf("silent observer: loss=%d dead=%d", rig.lossMails.Load(), rig.deadLetterRows())
	}
	rig.now = rig.start.Add(14 * time.Minute)
	rig.run(rig.now, nil)
	if rig.unseenMails != 0 || rig.lossMails.Load() != 1 {
		t.Fatalf("observer resumed: unseen=%d loss=%d", rig.unseenMails, rig.lossMails.Load())
	}
}

func TestRoomSiblingProofAfterLoss(t *testing.T) {
	post := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") +
		`,{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(10 * time.Second)}
	rig.run(rig.start.Add(15*time.Second), nil)
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	rig.run(rig.now.Add(5*time.Second), nil)
	e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
	if rig.lossMails.Load() != 1 || e.DeadLetteredAt.IsZero() || !e.DeliveredAt.IsZero() || e.Reason != roomPasteReason {
		t.Fatalf("s1 cannot settle s2's stalled paste: loss=%d dead=%v delivered=%v reason=%q", rig.lossMails.Load(), e.DeadLetteredAt, e.DeliveredAt, e.Reason)
	}
	rig.landedFor["s2"] = rig.now
	rig.run(rig.now, nil)
	if rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].DeliveredAt.IsZero() {
		t.Fatal("the missing paste's own late proof did not complete the dead letter")
	}
}

func TestRoomNeedsEveryLateProof(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAndDeliveredAnswer("ir-room", 90))
	rig.send()
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	rig.cfg.inboundRecovery.tick(false)
	rig.cfg.inboundRecovery.deadLetterAlerts.wait()
	key := originKey("C1", rig.ts)
	rig.landedFor = map[string]time.Time{"s1": rig.now}
	rig.run(rig.now, nil)
	e := rig.cfg.inboundRecovery.state.Entries[key]
	if e.DeadLetteredAt.IsZero() || !e.DeliveredAt.IsZero() || len(e.QueuedHandoff.Proven) != 1 {
		t.Fatalf("first late proof should leave one member outstanding: %+v", e.QueuedHandoff)
	}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.wire(true)
	rig.landedFor = map[string]time.Time{"s2": rig.now}
	rig.run(rig.now, nil)
	if rig.cfg.inboundRecovery.state.Entries[key].DeliveredAt.IsZero() || rig.lossMails.Load() != 1 {
		t.Fatal("both proofs should complete the dead letter across restart without another alarm")
	}
}

func TestRoomPasteProofSurvivesLostVerdict(t *testing.T) {
	post := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") +
		`,{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	r := rig.cfg.inboundRecovery
	before, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	rig.landedFor = map[string]time.Time{"s2": rig.start.Add(10 * time.Second)}
	rig.now = rig.start.Add(15 * time.Second)
	if err := rig.o.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	proofs, err := rig.cfg.inboundJournal.queuedProven()
	if err != nil || !proofs["ir-room"]["s2"] {
		t.Fatalf("missing paste proof in journal: %v, %v", proofs, err)
	}
	// Crash between the journal append and the recovery state save.
	if err := os.WriteFile(r.path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.mu.Lock()
	rig.pollState = "concluded"
	rig.mu.Unlock()
	rig.wire(true)
	if rig.pollCount() == 0 || rig.postCount() != 1 || len(rig.direct) != 0 {
		t.Fatalf("first poll retried a proven paste: polls=%d room=%d direct=%v", rig.pollCount(), rig.postCount(), rig.direct)
	}
}

func TestRoomSplitDeliveredLateProof(t *testing.T) {
	for _, status := range []string{"delivered", "pending"} {
		t.Run(status, func(t *testing.T) {
			post := `{"receipt_id":"ir-room","status":"pending","members":[
				{"session_id":"s1","status":"` + status + `","delivered_bytes":90,"expected_bytes":90},
				{"session_id":"s2","status":"failed"}]}`
			rig := newQueuedLineRig(t, post)
			rig.send()
			rig.landedFor = map[string]time.Time{
				"s1": rig.start.Add(ingestionWindow + 5*time.Second),
				"s2": rig.start.Add(time.Minute),
			}
			rig.run(rig.start.Add(ingestionWindow), nil)
			if rig.unseenMails != 1 || rig.lossMails.Load() != 0 {
				t.Errorf("at window: unseen=%d loss=%d", rig.unseenMails, rig.lossMails.Load())
			}
			rig.run(rig.now.Add(10*time.Second), nil)
			proven, err := rig.cfg.inboundJournal.queuedProven()
			if err != nil || !proven["ir-room"]["s1"] {
				t.Fatalf("late proof lost: %v, %v", proven, err)
			}
			rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
			rig.run(rig.now, nil)
			if rig.deadLetterRows() != 0 || rig.unseenMails != 1 || rig.lossMails.Load() != 0 ||
				rig.postCount() != 1 || len(rig.direct) != 1 || len(rig.direct["s2"]) != 1 {
				t.Fatalf("dead=%d unseen=%d loss=%d room=%d direct=%v", rig.deadLetterRows(), rig.unseenMails, rig.lossMails.Load(), rig.postCount(), rig.direct)
			}
		})
	}
}

func TestRoomStalledPasteFinishesInTranscript(t *testing.T) {
	for _, conclude := range []bool{false, true} {
		post := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") +
			`,{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
		rig := newQueuedLineRig(t, post)
		rig.pollState = "pending"
		rig.send()
		rig.landedFor = map[string]time.Time{"s2": rig.start.Add(10 * time.Second), "s1": rig.start.Add(6 * time.Minute)}
		rig.run(rig.start.Add(15*time.Second), nil)
		e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
		if h := e.QueuedHandoff; h == nil || len(h.Proven) != 1 || h.Proven[0] != "s2" || !e.observingQueue() {
			t.Fatalf("want proof only for the finished paste while s1 waits, got %+v", h)
		}
		if conclude {
			rig.mu.Lock()
			rig.pollState, rig.poll = "concluded", post
			rig.mu.Unlock()
		}
		rig.now = rig.start.Add(6 * time.Minute)
		rig.run(rig.now.Add(10*time.Second), nil)
		rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
		rig.run(rig.now, nil)
		e = rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
		if e.DeliveredAt.IsZero() || rig.deadLetterRows() != 0 || rig.lossMails.Load() != 0 || rig.unseenMails != 0 ||
			rig.postCount() != 1 || len(rig.direct) != 0 {
			t.Fatalf("concluded=%t delivered=%v dead=%d loss=%d unseen=%d room=%d direct=%v", conclude, e.DeliveredAt, rig.deadLetterRows(), rig.lossMails.Load(), rig.unseenMails, rig.postCount(), rig.direct)
		}
	}
}

func TestRoomStalledPasteProofAfterLastPoll(t *testing.T) {
	const post = `{"receipt_id":"ir-room","status":"pending","members":[
		{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
		{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	rig.run(rig.start.Add(ingestionWindow+5*time.Second), nil)
	key := originKey("C1", rig.ts)
	e := rig.cfg.inboundRecovery.state.Entries[key]
	if !e.observingQueue() || !e.QueuedHandoff.Open || rig.unseenMails != 1 || rig.lossMails.Load() != 0 {
		t.Fatal("s1's unseen alarm must leave s2's receipt polls running")
	}
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.wire(true)
	rig.now = rig.start.Add(ingestionQueuedWindow)
	rig.run(rig.now, nil)
	if rig.cfg.inboundRecovery.state.Entries[key].QueuedHandoff.Open {
		t.Fatal("receipt polls still active at the hold bound")
	}
	rig.landedFor = map[string]time.Time{"s2": rig.now}
	rig.run(rig.now.Add(5*time.Second), nil)
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	rig.run(rig.now, nil)
	if rig.cfg.inboundRecovery.state.Entries[key].DeliveredAt.IsZero() || rig.unseenMails != 1 ||
		rig.lossMails.Load() != 0 || rig.deadLetterRows() != 0 || len(rig.direct) != 0 {
		t.Fatalf("unseen=%d loss=%d dead=%d direct=%v", rig.unseenMails, rig.lossMails.Load(), rig.deadLetterRows(), rig.direct)
	}
}

func TestRoomStalledPasteAlarm(t *testing.T) {
	post := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") +
		`,{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(10 * time.Second)}
	rig.run(rig.start.Add(time.Minute), nil)
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	rig.run(rig.now, nil)
	if len(rig.lossBodies) != 1 || !strings.Contains(rig.lossBodies[0], "partial paste") || rig.postCount() != 1 || len(rig.direct) != 0 {
		t.Fatalf("want one partial paste alarm and no blind resend, got %v room=%d direct=%v", rig.lossBodies, rig.postCount(), rig.direct)
	}
}

func TestRoomDeliveredProofDoesNotShortenPastePoll(t *testing.T) {
	const post = `{"receipt_id":"ir-room","status":"pending","members":[
		{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
		{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(10 * time.Second)}
	rig.run(rig.start.Add(15*time.Second), nil)
	rig.now = rig.start.Add(ingestionWindow + queuedHandoffGrace)
	rig.run(rig.now, nil)
	h := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].QueuedHandoff
	if h == nil || !h.Open || rig.lossMails.Load() != 0 || len(rig.direct) != 0 {
		t.Fatalf("ended a partial paste before the hold bound: handoff=%+v alarms=%d", h, rig.lossMails.Load())
	}
}

func TestRoomSettledJournalRetrySlowsDown(t *testing.T) {
	rig := newQueuedLineRig(t, gcQueuedAnswer("ir-stuck", 90))
	rig.send()
	r := rig.cfg.inboundRecovery
	attempts := 0
	r.reappend = func(inboundJournalRecord) error {
		attempts++
		return os.ErrPermission
	}
	r.journal = func(inboundRecoveryEntry, deliveryReceipt) (inboundJournalRecord, error) {
		return inboundJournalRecord{ReceiptID: "ir-stuck"}, os.ErrPermission
	}
	rig.now = rig.start.Add(activeReceiptInterval)
	r.tick(false)
	r.queuedVerdict("ir-stuck", originKey("C1", rig.ts), "s1", true)
	rig.now = rig.start.Add(ingestionQueuedWindow + queuedHandoffGrace)
	r.tick(false)
	attempts = 0
	for range 12 {
		rig.now = rig.now.Add(activeReceiptInterval)
		r.tick(false)
	}
	if attempts != 1 || rig.pollCount() != 1 || rig.postCount() != 1 {
		t.Fatalf("one local retry in a minute after settlement, got %d retries, %d polls, %d posts", attempts, rig.pollCount(), rig.postCount())
	}
}

func TestQueuedRoomLateLookupRepeatsMemberRows(t *testing.T) {
	// A member-bearing POST is already gc's conclusion. Even a lookup
	// after the short backstop returns the original queued member.
	post := gcQueuedAndDeliveredAnswer("ir-room", 90)
	rig := newQueuedLineRig(t, post)
	rig.pollState = "pending"
	rig.send()
	rig.run(rig.start.Add(5*time.Second), nil)
	rig.mu.Lock()
	rig.pollState, rig.poll = "concluded", post
	rig.mu.Unlock()
	rig.now = rig.start.Add(15 * time.Minute)
	rig.landedAt = rig.now.Add(5 * time.Second)
	rig.run(rig.now, nil)
	h := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].QueuedHandoff
	if h == nil || h.Open || h.NoQueue || rig.pollCount() < 2 || rig.unseenMails != 0 || rig.lossMails.Load() != 0 {
		t.Fatalf("late lookup changed queue: %+v polls=%d", h, rig.pollCount())
	}
	rig.run(rig.now.Add(5*time.Second), nil)
	if rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)].DeliveredAt.IsZero() ||
		rig.deadLetterRows() != 0 || rig.postCount() != 1 || len(rig.direct) != 0 {
		t.Fatalf("room=%d direct=%v dead=%d", rig.postCount(), rig.direct, rig.deadLetterRows())
	}
}

func TestQueuedRoomConcludesWithOneDeliveredOneFailed(t *testing.T) {
	const queued = `{"receipt_id":"ir-room","status":"pending","members":[
		{"session_id":"s1","status":"pending","delivered_bytes":0,"expected_bytes":90},
		{"session_id":"s2","status":"pending","delivered_bytes":0,"expected_bytes":90}]}`
	const mixed = `{"receipt_id":"ir-room","status":"partial","members":[
		{"session_id":"s1","status":"delivered","delivered_bytes":90,"expected_bytes":90},
		{"session_id":"s2","status":"failed"}]}`
	for _, tc := range []struct{ name, post string }{
		{"queued poll", queued}, {"ordinary poll", `{"receipt_id":"ir-room","status":"pending"}`}, {"post", mixed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newQueuedLineRig(t, tc.post)
			rig.poll = mixed
			rig.send()
			rig.landedAt = rig.start.Add(time.Minute)
			rig.run(rig.start.Add(2*time.Minute), nil)
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if len(rig.posted) != 1 || len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != 1 {
				t.Fatalf("want one room send and one retry to s2 only, got room=%d direct=%v", len(rig.posted), rig.direct)
			}
			e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
			if e.DeliveredAt.IsZero() || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
				t.Fatalf("delivery=%v loss=%d unseen=%d", e.DeliveredAt, rig.lossMails.Load(), rig.unseenMails)
			}
		})
	}
}

func TestQueuedRoomWaitsForPartialPaste(t *testing.T) {
	for _, status := range []string{"pending", "partial"} {
		t.Run(status, func(t *testing.T) {
			post := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") +
				`,{"session_id":"s2","status":"pending","delivered_bytes":20,"expected_bytes":90}]}`
			post = strings.Replace(post, `"status":"pending"`, `"status":"`+status+`"`, 1)
			rig := newQueuedLineRig(t, post)
			rig.pollState = "pending"
			rig.send()
			rig.run(rig.start.Add(5*time.Second), nil)
			rig.mu.Lock()
			rig.pollState, rig.poll = "concluded", gcQueuedAndDeliveredAnswer("ir-room", 90)
			rig.mu.Unlock()
			rig.landedAt = rig.start.Add(time.Minute)
			rig.run(rig.start.Add(2*time.Minute), nil)
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if len(rig.posted) != 1 || len(rig.direct) != 0 || rig.polls < 2 {
				t.Fatalf("want one copy per member after the paste completed, got room=%d direct=%v polls=%d", len(rig.posted), rig.direct, rig.polls)
			}
		})
	}
}

func TestQueuedRoomMemberRetryWaitsForProof(t *testing.T) {
	mixed := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") + `,{"session_id":"s2","status":"failed"}]}`
	rig := newQueuedLineRig(t, mixed)
	rig.directQueue = strings.Replace(gcQueuedAnswer("ir-direct", 90), "s1", "s2", 1)
	rig.send()
	rig.run(rig.start.Add(15*time.Second), nil)
	if err := installInboundRecovery(&rig.cfg); err != nil {
		t.Fatal(err)
	}
	rig.wire(true)
	rig.landedAt = rig.start.Add(4 * time.Minute)
	rig.now = rig.start.Add(4 * time.Minute)
	rig.run(rig.now.Add(15*time.Second), nil)
	rig.mu.Lock()
	defer rig.mu.Unlock()
	e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)+"|alias:s2"]
	if len(rig.posted) != 1 || len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != 1 ||
		e.DeliveredAt.IsZero() || !e.DeadLetteredAt.IsZero() || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
		t.Fatalf("room=%d direct=%d/%d delivery=%v dead=%v loss=%d unseen=%d", len(rig.posted),
			len(rig.direct["s1"]), len(rig.direct["s2"]), e.DeliveredAt, e.DeadLetteredAt, rig.lossMails.Load(), rig.unseenMails)
	}
}

func TestQueuedRoomMemberRetryUnseenOnlyAtWindow(t *testing.T) {
	mixed := strings.TrimSuffix(gcQueuedAnswer("ir-room", 90), "]}") + `,{"session_id":"s2","status":"failed"}]}`
	rig := newQueuedLineRig(t, mixed)
	// Direct receipts may have only summary counts. The destination is
	// known from the request, unlike the members of a room.
	rig.directQueue = `{"receipt_id":"ir-direct","status":"pending","delivered_bytes":0,"expected_bytes":90}`
	rig.landedFor = map[string]time.Time{"s1": rig.start.Add(10 * time.Second)}
	rig.send()
	rig.run(rig.start.Add(20*time.Second), nil)
	bound := rig.start.Add(ingestionQueuedWindow)
	rig.now = bound.Add(-10 * time.Second)
	rig.run(bound.Add(time.Minute), nil)
	if rig.postCount() != 1 || len(rig.direct) != 1 || len(rig.direct["s2"]) != 1 ||
		len(rig.lossMailAt) != 1 || rig.lossMailAt[0].Before(bound) || rig.deadLetterRows() != 1 || rig.unseenMails != 0 {
		t.Fatalf("want one retry and one loss only after the window, got room=%d direct=%v loss=%v unseen=%d",
			rig.postCount(), rig.direct, rig.lossMailAt, rig.unseenMails)
	}
}

func TestQueuedRoomReplaysOnlyMissingMembers(t *testing.T) {
	for _, miss := range []string{
		`"status":"failed"`, `"status":"held"`,
		`"status":"delivered","delivered_bytes":20,"expected_bytes":90`,
		`"status":"pending","delivered_bytes":20,"expected_bytes":90`,
	} {
		mixed := strings.TrimSuffix(partialQueueAnswer(), "]}") + `,{"session_id":"s3",` + miss + `}]}`
		for _, tc := range []struct{ name, post string }{
			{"post", mixed}, {"queued poll", partialQueueAnswer()},
			{"ordinary poll", `{"receipt_id":"ir-room","status":"pending"}`},
		} {
			t.Run(tc.name+"/"+miss, func(t *testing.T) {
				rig := newQueuedLineRig(t, tc.post)
				rig.poll = mixed
				rig.send()
				rig.now = rig.start.Add(5 * time.Second)
				rig.cfg.inboundRecovery.tick(false)
				if err := installInboundRecovery(&rig.cfg); err != nil {
					t.Fatal(err)
				}
				rig.wire(true)
				rig.landedAt = rig.start.Add(2 * time.Minute)
				for _, at := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute, 6 * time.Minute} {
					rig.now = rig.start.Add(at)
					rig.run(rig.now, nil)
				}
				rig.mu.Lock()
				defer rig.mu.Unlock()
				for _, session := range []string{"s1", "s2", "s3"} {
					want := 1
					if session == "s3" {
						want++ // the missed copy and its targeted replacement
					}
					if got := len(rig.posted) + len(rig.direct[session]); got != want {
						t.Errorf("%s received %d sends, want %d", session, got, want)
					}
				}
				if copies := rig.direct["s3"]; len(copies) != 1 || !strings.Contains(copies[0], "a line for the room") {
					t.Errorf("missing member got %d direct copies, want one with the original text", len(copies))
				}
				e := rig.cfg.inboundRecovery.state.Entries[originKey("C1", rig.ts)]
				if e.DeliveredAt.IsZero() || rig.lossMails.Load() != 0 || rig.unseenMails != 0 {
					t.Errorf("queued proofs did not settle the line: delivered=%v loss=%d unseen=%d", e.DeliveredAt, rig.lossMails.Load(), rig.unseenMails)
				}
			})
		}
	}
}

func TestAckedDrainRechecksQueueAfterSnapshot(t *testing.T) {
	now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	m := newTestAckedManager(t, url, "s1", &now)
	var second string
	for _, ts := range []string{"101.01", "101.02"} {
		id, _, _, err := m.Admit(examplePending("C1", ts, "room").inbound, nil, "U1", "priority", "", "")
		if err != nil {
			t.Fatal(err)
		}
		second = id
	}
	// Both rows are in the sorted snapshot. The first POST completes a
	// concurrent live dispatch of the second row under an older incarnation.
	g.onFirstPost = func() {
		m.RecordDispatchResult(second, "s1", "previous", true, queuedForReplacementReceipt("ir-live", "s1", 90), nil)
	}
	m.drainForIncarnation(context.Background(), "s1", "next", "poll")
	if e := ackedEntry(m, second); !e.QueuedAt.Equal(now) || e.hasAttempt("next") || len(g.postTimes()) != 1 {
		t.Fatalf("dispatch ignored the new queue answer: attempts=%v posts=%v", e.Attempts, g.postTimes())
	}
}

func TestAckedDrainPartialQueue(t *testing.T) {
	now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	g.sessions["s1"] = map[string]any{"id": "s1", "running": true, "state": "active", "activity": "idle"}
	g.tokens["s1"] = "inc-1"
	g.postAnswer = partialQueueAnswer()
	m := newTestAckedManager(t, url, "s1", &now)
	id, _, _, err := m.Admit(examplePending("C1", "101.01", "room").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	if e := ackedEntry(m, id); !e.QueuedAt.Equal(now) || e.RetryCount != 0 {
		t.Fatalf("partial drain queue time=%v retries=%d posts=%d", e.QueuedAt, e.RetryCount, len(g.postTimes()))
	}
}

func TestAckedDrainSplitRoomSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	g.postAnswer = strings.TrimSuffix(partialQueueAnswer(), "]}") +
		`,{"session_id":"s3","status":"failed"},{"session_id":"s4","status":"held"}]}`
	m := newTestAckedManager(t, url, "s1", &now)
	cfg := recoveryTestConfig(t, url)
	cfg.inboundRecovery.now = func() time.Time { return now }
	m.cfg.inboundRecovery = cfg.inboundRecovery
	id, _, _, err := m.Admit(examplePending("C1", "101.03", "room").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	m.drainForIncarnation(context.Background(), "s1", "first", "poll")
	if err := installInboundRecovery(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.inboundRecovery.now = func() time.Time { return now }
	m.cfg.inboundRecovery = cfg.inboundRecovery
	m, err = newAckedDeliveryManager(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }
	now = now.Add(time.Minute)
	m.drainForIncarnation(context.Background(), "s1", "next", "poll")
	cfg.inboundRecovery.tick(true)
	cfg.inboundRecovery.tick(false)
	e := ackedEntry(m, id)
	g.mu.Lock()
	defer g.mu.Unlock()
	if e.QueuedAt.IsZero() || len(g.posts) != 1 || len(g.direct) != 2 || len(g.direct["s3"]) != 1 || len(g.direct["s4"]) != 1 {
		t.Fatalf("after restart: queue=%v room=%d direct=%v", e.QueuedAt, len(g.posts), g.direct)
	}
}

func TestAckedDeclinedSplitKeepsRoomReplay(t *testing.T) {
	for _, shape := range []struct {
		name, id, status string
		extra            []deliveryReceiptMember
		noLoop, covered  bool
	}{
		{"failed summary", "ir-room", "failed", nil, false, false},
		{"unknown summary", "ir-room", "unknown", nil, false, false},
		{"unnamed member", "ir-room", "partial", []deliveryReceiptMember{{Status: "delivered"}}, false, false},
		{"uncounted pending", "ir-room", "partial", []deliveryReceiptMember{{SessionID: "s3", Status: "pending"}}, false, false},
		{"unknown member", "ir-room", "partial", []deliveryReceiptMember{{SessionID: "s3", Status: "unknown"}}, false, false},
		{"no receipt ID", "", "partial", nil, false, false},
		{"no hold loop", "ir-room", "partial", nil, true, false},
		{"also delivered", "ir-room", "partial", []deliveryReceiptMember{{SessionID: "s2", Status: "delivered"}}, false, true},
	} {
		for _, sibling := range []deliveryReceiptMember{
			{SessionID: "s2", Status: "failed"},
			{SessionID: "s2", Status: "held"},
			{SessionID: "s2", Status: "partial"},
			{SessionID: "s2", Status: "delivered", Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"},
			{SessionID: "s2", Status: "pending", Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"},
		} {
			t.Run(shape.name+"/"+sibling.Status, func(t *testing.T) {
				now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
				g, url := newFakeAckedGC(t)
				g.now = func() time.Time { return now }
				m := newTestAckedManager(t, url, "s1", &now)
				r := recoveryTestConfig(t, url).inboundRecovery
				r.now = m.now
				if !shape.noLoop {
					m.cfg.inboundRecovery = r
				}
				var mails atomic.Int32
				r.deadLetterAlerts = newDeadLetterAlerts(t.TempDir())
				r.deadLetterAlerts.send = func(string, string) (operatorMailReceipt, error) {
					mails.Add(1)
					return operatorMailReceipt{ID: "mail", Notified: true}, nil
				}
				id, _, _, err := m.Admit(examplePending("C1", "101.05", "room").inbound, nil, "U1", "priority", "", "")
				if err != nil {
					t.Fatal(err)
				}
				mixed := queuedForReplacementReceipt(shape.id, "s1", 90)
				mixed.status = shape.status
				mixed.members = append(mixed.members, sibling)
				mixed.members = append(mixed.members, shape.extra...)
				m.RecordDispatchResult(id, "s1", "first", true, mixed, nil)
				e := ackedEntry(m, id)

				// Only an affirmative row for s2 makes its fallback copy unnecessary.
				now = now.Add(time.Minute)
				m.drainForIncarnation(t.Context(), "s1", "next", "poll")
				r.tick(false)
				if _, err := m.AckExplicit(t.Context(), id, "s1", "next"); err != nil {
					t.Fatal(err)
				}
				r.deadLetterAlerts.wait()
				g.mu.Lock()
				defer g.mu.Unlock()
				if shape.covered {
					if e.QueuedAt.IsZero() || len(g.posts) != 0 || len(g.direct) != 0 || mails.Load() != 0 {
						t.Fatalf("duplicate row caused a replay: queued=%v room=%d direct=%v", e.QueuedAt, len(g.posts), g.direct)
					}
					return
				}
				if !e.QueuedAt.IsZero() || e.RoomSplit != nil || len(g.posts) != 1 || len(g.direct) != 0 || mails.Load() != 0 {
					t.Fatalf("want one room replay before ack: queued=%v split=%v room=%d direct=%v loss mails=%d",
						e.QueuedAt, e.RoomSplit, len(g.posts), g.direct, mails.Load())
				}
			})
		}
	}
}

func TestAckedSplitWaitsForRoomConclusion(t *testing.T) {
	for _, status := range []string{"delivered", "failed", "pending"} {
		t.Run(status, func(t *testing.T) {
			rig := newQueuedLineRig(t, "")
			m := newTestAckedManager(t, rig.cfg.gcAPIBase, "s1", &rig.now)
			r := rig.cfg.inboundRecovery
			m.cfg.inboundRecovery = r
			id, _, _, err := m.Admit(examplePending("C1", rig.ts, "room").inbound, nil, "U1", "priority", "", "")
			if err != nil {
				t.Fatal(err)
			}
			mixed := queuedForReplacementReceipt("ir-room", "s1", 90)
			mixed.members = append(mixed.members, deliveryReceiptMember{SessionID: "s2", Status: "pending",
				Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"})
			m.RecordDispatchResult(id, "s1", "first", true, mixed, nil)
			if e := ackedEntry(m, id); e.QueuedAt.IsZero() || e.RoomSplit == nil {
				t.Fatalf("missing queue or split while waiting: queued=%v split=%v", e.QueuedAt, e.RoomSplit)
			}
			rig.pollState = "pending"
			rig.now = rig.now.Add(time.Minute)
			m.drainForIncarnation(t.Context(), "s1", "next", "poll")
			r.tick(false)
			if rig.postCount() != 0 || len(rig.direct) != 0 {
				t.Fatal("retried before the room conclusion")
			}
			if _, err := m.AckExplicit(t.Context(), id, "s1", "next"); err != nil {
				t.Fatal(err)
			}
			if err := installInboundRecovery(&rig.cfg); err != nil {
				t.Fatal(err)
			}
			rig.wire(false)
			r = rig.cfg.inboundRecovery
			rig.mu.Lock()
			rig.pollState = "concluded"
			rig.poll = gcQueuedAndDeliveredAnswer("ir-room", 90)
			want := 0
			if status != "delivered" {
				want = 1
				rig.poll = strings.Replace(rig.poll, `"status":"delivered","delivered_bytes":90`, `"status":"`+status+`","delivered_bytes":40`, 1)
			}
			rig.mu.Unlock()
			rig.now = rig.now.Add(time.Minute)
			r.tick(true)
			rig.now = rig.now.Add(time.Minute)
			r.tick(false)
			if rig.postCount() != 0 || len(rig.direct["s1"]) != 0 || len(rig.direct["s2"]) != want || rig.pollCount() < 2 {
				t.Fatalf("after target ack: posts=%d direct=%v polls=%d, want %d copies to s2", rig.postCount(), rig.direct, rig.pollCount(), want)
			}
		})
	}
}

func TestHandoffCarriesConcludedSplitMemberBeforeTargetAck(t *testing.T) {
	rig := newQueuedLineRig(t, "")
	m := newTestAckedManager(t, rig.cfg.gcAPIBase, "s1", &rig.now)
	r := rig.cfg.inboundRecovery
	m.cfg.inboundRecovery = r
	rig.o.cfg.ackedDelivery = m
	id, _, _, err := m.Admit(examplePending("C1", rig.ts, "room").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	mixed := queuedForReplacementReceipt("ir-room", "s1", 90)
	mixed.members = append(mixed.members, deliveryReceiptMember{SessionID: "s2", Status: "failed"})
	m.RecordDispatchResult(id, "s1", "first", true, mixed, nil)
	if e := ackedEntry(m, id); e.QueuedAt.IsZero() || e.RoomSplit == nil {
		t.Fatalf("armed sibling retry lost the target queue: queued=%v split=%v", e.QueuedAt, e.RoomSplit)
	}
	rig.directQueue = `{"receipt_id":"ir-direct","status":"pending"}`
	r.tick(false)
	if len(r.state.HandoffCarry) != 0 {
		t.Fatal("pending POST already has a carry")
	}
	rig.mu.Lock()
	rig.directQueue = `{"receipt_id":"ir-direct","status":"delivered","members":[{"session_id":"s2","status":"delivered"}]}`
	rig.mu.Unlock()
	rig.now = rig.now.Add(time.Minute)
	m.drainForIncarnation(t.Context(), "s1", "next", "poll")
	r.tick(false)
	if len(r.state.HandoffCarry) != 1 || rig.postCount() != 0 || len(rig.direct["s2"]) != 1 {
		t.Fatalf("want one carry from the concluding poll, got carries=%d posts=%d direct=%v", len(r.state.HandoffCarry), rig.postCount(), rig.direct)
	}
	rows, err := rig.o.pending()
	if err != nil || len(rows) != 1 {
		t.Fatalf("pending rows=%d err=%v", len(rows), err)
	}
	rig.now = rig.now.Add(time.Second)
	messages := []json.RawMessage{fakeUserEntry("successor", "first", rig.now, "start")}
	for _, row := range rows {
		for range 2 {
			rig.o.maybeCarryAcrossHandoff(t.Context(), row, "s2", messages)
		}
	}
	rig.mu.Lock()
	defer rig.mu.Unlock()
	copies := rig.direct["s2"]
	if len(copies) != 2 || ackedEntry(m, id).State == "acked" {
		t.Fatalf("want one initial retry and one carry before ack, got %d copies", len(copies))
	}
	if lineDigest(copies[0]) != lineDigest(copies[1]) || strings.Contains(copies[0], lateLineTwice) || !strings.Contains(copies[1], lateLineTwice) {
		t.Fatalf("want the same line twice, and that the carry alone says it may be there already, got %q", copies)
	}
}

func TestAckedSplitDeliveredTargetDrainsImmediately(t *testing.T) {
	for _, status := range []string{"failed", "held"} {
		t.Run(status, func(t *testing.T) {
			now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
			g, url := newFakeAckedGC(t)
			g.now = func() time.Time { return now }
			m := newTestAckedManager(t, url, "s1", &now)
			r := recoveryTestConfig(t, url).inboundRecovery
			r.now = m.now
			m.cfg.inboundRecovery = r
			id, _, _, err := m.Admit(examplePending("C1", "101.04", "room").inbound, nil, "U1", "priority", "", "")
			if err != nil {
				t.Fatal(err)
			}
			mixed := queuedForReplacementReceipt("ir-room", "s1", 90)
			mixed.members[0].Status, mixed.members[0].Delivered = "delivered", 90
			mixed.members = append(mixed.members, deliveryReceiptMember{SessionID: "s2", Status: status})
			m.RecordDispatchResult(id, "s1", "first", true, mixed, nil)
			now = now.Add(time.Minute)
			if n := m.drainForIncarnation(t.Context(), "s1", "first", "poll"); n != 0 {
				t.Errorf("replayed to the original incarnation %d times", n)
			}
			n := m.drainForIncarnation(t.Context(), "s1", "next", "poll")
			r.tick(false)
			g.mu.Lock()
			defer g.mu.Unlock()
			if n != 1 || len(g.posts) != 0 || len(g.direct["s1"]) != 1 || len(g.direct["s2"]) != 1 {
				t.Fatalf("drained=%d room=%d direct=%v, want a direct copy each", n, len(g.posts), g.direct)
			}
		})
	}
}

func TestAckedSplitRoomDoesNotHideAnUnlistedTarget(t *testing.T) {
	now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	g, url := newFakeAckedGC(t)
	g.now = func() time.Time { return now }
	m := newTestAckedManager(t, url, "s3", &now)
	r := recoveryTestConfig(t, url).inboundRecovery
	r.now = m.now
	m.cfg.inboundRecovery = r
	id, _, _, err := m.Admit(examplePending("C1", "101.04", "room").inbound, nil, "U1", "priority", "", "")
	if err != nil {
		t.Fatal(err)
	}
	mixed := queuedForReplacementReceipt("ir-room", "s1", 90)
	mixed.status = "partial"
	mixed.members = append(mixed.members, deliveryReceiptMember{SessionID: "s2", Status: "failed"})
	m.RecordDispatchResult(id, "s3", "first", true, mixed, nil)
	m.drainForIncarnation(context.Background(), "s3", "next", "poll")
	r.tick(false)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posts) != 0 || len(g.direct["s1"]) != 0 || len(g.direct["s2"]) != 1 || len(g.direct["s3"]) != 1 {
		t.Fatalf("want only the missed and unlisted targets, got room=%d direct=%v", len(g.posts), g.direct)
	}
}

func TestAckedNamedQueueAfterProbeFailure(t *testing.T) {
	for _, target := range []string{"s1", "s2"} {
		t.Run(target, func(t *testing.T) {
			at := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
			now := at
			g, url := newFakeAckedGC(t)
			g.now = func() time.Time { return now }
			g.sessions["worker"] = map[string]any{"id": target, "alias": "worker", "running": true, "state": "active", "activity": "idle"}
			g.tokens[target] = "inc-1"
			g.probeFails["worker"] = 1
			m := newTestAckedManager(t, url, "worker", &now)
			id, _, _, err := m.Admit(examplePending("C1", "101.02", "room").inbound, nil, "U1", "priority", "", "")
			if err != nil {
				t.Fatal(err)
			}
			inc, running, name, ok, _ := m.PrepareLiveDispatch(context.Background(), "worker", id)
			if ok || name != "worker" {
				t.Fatal("expected unresolved target")
			}
			shared := queuedForReplacementReceipt("ir-room", "s1", 90)
			shared.members = append(shared.members, deliveredReceipt("", "s2", 90).members...)
			m.RecordDispatchResult(id, name, inc, running, shared, nil)
			if !ackedEntry(m, id).QueuedAt.IsZero() {
				t.Fatal("queue assigned before resolution")
			}
			m, err = newAckedDeliveryManager(m.cfg)
			if err != nil {
				t.Fatal(err)
			}
			m.now = func() time.Time { return now }
			now = now.Add(time.Minute)
			m.tick(context.Background())
			e := ackedEntry(m, id)
			if target == "s1" {
				if !e.QueuedAt.Equal(at) || len(g.postTimes()) != 0 {
					t.Fatalf("resolved queued target: queued=%v posts=%d", e.QueuedAt, len(g.postTimes()))
				}
			} else if !e.QueuedAt.IsZero() || len(g.postTimes()) != 1 {
				t.Fatalf("other target: queued=%v posts=%d", e.QueuedAt, len(g.postTimes()))
			}
		})
	}
}

func TestQueuedRollbackSkipsLiveHandoffs(t *testing.T) {
	for _, path := range []string{"initial", "retry", "upgrade"} {
		t.Run(path, func(t *testing.T) {
			rig := newQueuedLineRig(t, gcQueuedAnswer("ir-queue", 90))
			r := rig.cfg.inboundRecovery
			if path == "retry" {
				if err := r.hold(examplePending("C1", rig.ts, "retry"), deliveryReceipt{}, false); err != nil {
					t.Fatal(err)
				}
				rig.now = rig.now.Add(time.Minute)
				r.tick(false)
			} else {
				rig.send()
			}
			if path == "upgrade" {
				// The first adapter with handoffs wrote no legacy guard.
				for key, e := range r.state.Entries {
					e.ReplayBlockedReason = ""
					r.state.Entries[key] = e
				}
				if err := r.saveLocked(); err != nil {
					t.Fatal(err)
				}
				if err := installInboundRecovery(&rig.cfg); err != nil {
					t.Fatal(err)
				}
				rig.wire(true)
				r = rig.cfg.inboundRecovery
			}
			if counts := r.counts()["C1"]; counts.Held != 1 || counts.ByHand != 0 {
				t.Fatalf("live handoff should still count as held: %+v", counts)
			}
			for _, open := range []bool{true, false} {
				if !open {
					rig.now = rig.now.Add(activeReceiptInterval)
					r.tick(false)
				}
				data, err := os.ReadFile(r.path)
				if err != nil {
					t.Fatal(err)
				}
				// The pre-handoff adapter decodes these fields for inactive().
				// It knows nothing about queued_handoff, even after a final poll.
				var legacy struct {
					Entries map[string]struct {
						ManualRecovery      bool      `json:"manual_recovery"`
						ReplayBlockedReason string    `json:"replay_blocked_reason"`
						AcknowledgedAt      time.Time `json:"acknowledged_at"`
						DeliveredAt         time.Time `json:"delivered_at"`
					} `json:"entries"`
				}
				if err := json.Unmarshal(data, &legacy); err != nil || len(legacy.Entries) != 1 {
					t.Fatalf("legacy recovery state: entries=%d err=%v", len(legacy.Entries), err)
				}
				for key, e := range legacy.Entries {
					if h := r.state.Entries[key].QueuedHandoff; h == nil || h.Open != open {
						t.Fatalf("want live handoff open=%t, got %+v", open, h)
					}
					if !e.ManualRecovery && e.ReplayBlockedReason == "" && e.AcknowledgedAt.IsZero() && e.DeliveredAt.IsZero() {
						t.Errorf("rollback can replay queued line (open=%t)", open)
					}
				}
			}
		})
	}
}
