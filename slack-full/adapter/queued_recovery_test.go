package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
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
