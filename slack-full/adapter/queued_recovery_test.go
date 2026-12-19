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
	r.settleQueued(rig.now)
	if reads != 1 {
		t.Fatalf("journal reads=%d for three entries, want one", reads)
	}
	for _, e := range r.state.Entries {
		if want := e.QueuedHandoff.ReceiptID == "ir-one"; !e.DeliveredAt.IsZero() != want {
			t.Fatalf("receipt %s settled with the wrong proof", e.QueuedHandoff.ReceiptID)
		}
	}
	r.settleQueued(rig.now)
	if reads != 1 {
		t.Fatalf("read journal again without new work")
	}
}

func partialQueueAnswer() string {
	return strings.Replace(gcQueuedAndDeliveredAnswer("ir-room", 90), `"status":"pending"`, `"status":"partial"`, 1)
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
	}{
		{"failed summary", "ir-room", "failed", nil},
		{"unnamed member", "ir-room", "partial", []deliveryReceiptMember{{Status: "delivered"}}},
		{"uncounted pending", "ir-room", "partial", []deliveryReceiptMember{{SessionID: "s3", Status: "pending"}}},
		{"no receipt ID", "", "partial", nil},
	} {
		for _, sibling := range []deliveryReceiptMember{
			{SessionID: "s2", Status: "failed"},
			{SessionID: "s2", Status: "held"},
			{SessionID: "s2", Status: "partial"},
			{SessionID: "s2", Status: "delivered", Delivered: 40, DeliveredOK: true, DeliveredUnit: "bytes", Expected: 90, ExpectedOK: true, ExpectedUnit: "bytes"},
		} {
			t.Run(shape.name+"/"+sibling.Status, func(t *testing.T) {
				now := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
				g, url := newFakeAckedGC(t)
				g.now = func() time.Time { return now }
				m := newTestAckedManager(t, url, "s1", &now)
				r := recoveryTestConfig(t, url).inboundRecovery
				r.now = m.now
				m.cfg.inboundRecovery = r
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

				// The room replay is s2's only copy before s1's ack retires the line.
				now = now.Add(time.Minute)
				m.drainForIncarnation(t.Context(), "s1", "next", "poll")
				r.tick(false)
				if _, err := m.AckExplicit(t.Context(), id, "s1", "next"); err != nil {
					t.Fatal(err)
				}
				r.deadLetterAlerts.wait()
				g.mu.Lock()
				defer g.mu.Unlock()
				if !e.QueuedAt.IsZero() || e.RoomSplit != nil || len(g.posts) != 1 || len(g.direct) != 0 || mails.Load() != 0 {
					t.Fatalf("want one room replay before ack: queued=%v split=%v room=%d direct=%v loss mails=%d",
						e.QueuedAt, e.RoomSplit, len(g.posts), g.direct, mails.Load())
				}
			})
		}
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
