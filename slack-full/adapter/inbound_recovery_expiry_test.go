package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pendingHoldAlerts(t *testing.T, ts string) (*deadLetterAlerts, *atomic.Int32) {
	t.Helper()
	var mails atomic.Int32
	alerts := newDeadLetterAlerts(t.TempDir())
	alerts.send = func(_ string, body string) (operatorMailReceipt, error) {
		if !strings.Contains(body, ts) {
			t.Errorf("missing message timestamp in mail: %s", body)
		}
		mails.Add(1)
		return operatorMailReceipt{ID: "mail", Notified: true}, nil
	}
	t.Cleanup(alerts.wait)
	return alerts, &mails
}

func TestPendingHoldBound(t *testing.T) {
	for _, mode := range []string{"unknown", "recycled", "pending", "unavailable", "no-route", "reaction", "delivered", "idle"} {
		t.Run(mode, func(t *testing.T) {
			r, now := round2Recovery(t)
			start := *now
			p := testPending("C1", "1797355014.000001", "team message")
			p.reaction = mode == "reaction"
			if p.reaction {
				r.coalescer = recoveryTestConfig(t, "http://unused").coalescer
			}
			key := recoveryKey(p.inbound)
			pending := deliveryReceipt{present: true, id: "original", status: "pending", targetSessionID: "old"}
			if mode == "recycled" {
				key += "|alias:old"
				if err := r.holdAlias(p.inbound, "old", "mayor", "team message", pending); err != nil {
					t.Fatal(err)
				}
				r.resolveAlias = func(string) (string, bool) { return "replacement", true }
			} else if err := r.hold(p, pending, false); err != nil {
				t.Fatal(err)
			}
			alerts, mails := pendingHoldAlerts(t, p.inbound.ProviderMessageID)
			polls, posts := 0, 0
			r.deadLetterAlerts = alerts
			r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
				posts++
				return pending, nil
			}
			r.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
				polls++
				if id != "original" {
					t.Fatalf("polled replacement receipt %q", id)
				}
				if mode == "unknown" {
					return receiptPollUnknown, deliveryReceipt{}, nil
				}
				if mode == "idle" && now.Sub(start) >= 2*time.Minute {
					return receiptPollConcluded, recoveryReceipt(id, "old", true), nil
				}
				if now.Sub(start) < r.bound {
					return receiptPollPending, deliveryReceipt{}, nil
				}
				switch mode {
				case "recycled", "reaction", "delivered":
					return receiptPollConcluded, recoveryReceipt(id, "old", mode == "delivered"), nil
				case "no-route":
					return receiptPollConcluded, deliveryReceipt{present: true, id: id, status: "no_route"}, nil
				case "unavailable":
					return receiptPollUnavailable, deliveryReceipt{}, context.DeadlineExceeded
				}
				return receiptPollPending, deliveryReceipt{}, nil
			}

			*now = start.Add(time.Minute)
			r.tick(false)
			if e := r.state.Entries[key]; !e.PendingReceipt || !e.DeadLetteredAt.IsZero() || posts != 0 {
				t.Errorf("before bound: pending=%t dead=%v posts=%d", e.PendingReceipt, e.DeadLetteredAt, posts)
			}
			*now = start.Add(2 * time.Minute)
			r.tick(false)
			*now = start.Add(r.bound)
			r.tick(false)
			alerts.wait()
			e := r.state.Entries[key]
			if p.reaction && (r.queuedReactions[key] || len(r.coalescer.reactions["C1"]) != 0) {
				t.Fatal("expired reaction returned to the send queue")
			}
			wantLoss := 1
			if mode == "idle" || mode == "delivered" {
				wantLoss = 0
				want, wantPolls := *now, 3
				if mode == "idle" {
					want, wantPolls = start.Add(2*time.Minute), 2
				}
				if !e.DeliveredAt.Equal(want) || !e.DeadLetteredAt.IsZero() || polls != wantPolls {
					t.Errorf("delivery=%v dead=%v polls=%d", e.DeliveredAt, e.DeadLetteredAt, polls)
				}
			} else if !e.DeadLetteredAt.Equal(*now) || !e.inactive() || !e.DeliveredAt.IsZero() || polls != 3 {
				t.Errorf("at bound: dead=%v inactive=%t delivered=%v polls=%d", e.DeadLetteredAt, e.inactive(), e.DeliveredAt, polls)
			}
			finalPolls := polls
			*now = now.Add(time.Minute)
			r.tick(false)
			restarted, err := newInboundRecovery(r.path, r.deadDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := restarted.importDeadLetters(); err != nil {
				t.Fatal(err)
			}
			restarted.now, restarted.send, restarted.poll, restarted.deadLetterAlerts = r.now, r.send, r.poll, alerts
			restarted.observe(recoveryReceipt("fresh", "old", true))
			restarted.tick(true)
			alerts.wait()
			rows := readDeadLetterRecords(t, r.deadDir)
			if posts != 0 || polls != finalPolls || len(rows) != wantLoss || int(mails.Load()) != wantLoss {
				t.Fatalf("posts=%d extra polls=%d dead letters=%d mail=%d", posts, polls-finalPolls, len(rows), mails.Load())
			}
		})
	}
}

func TestPendingHoldLastAttempt(t *testing.T) {
	for _, mode := range []string{"poll-crosses-bound", "last-post-pending"} {
		t.Run(mode, func(t *testing.T) {
			r, now := round2Recovery(t)
			r.bound = time.Minute
			p := testPending("C1", "1797355366.000001", "last attempt")
			receipt := recoveryReceipt("old", "s1", false)
			if mode == "poll-crosses-bound" {
				receipt.status = "pending"
			}
			if err := r.hold(p, receipt, false); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
				attempts++
				return deliveryReceipt{present: true, id: "last", status: "pending"}, nil
			}
			r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
				attempts++
				*now = now.Add(time.Second)
				return receiptPollConcluded, recoveryReceipt("old", "s1", false), nil
			}
			*now = now.Add(r.bound)
			if mode == "poll-crosses-bound" {
				*now = now.Add(-time.Second)
			}
			r.tick(false)
			*now = now.Add(time.Hour)
			r.tick(true)
			e := r.state.Entries[recoveryKey(p.inbound)]
			if attempts != 1 || e.DeadLetteredAt.IsZero() || !e.inactive() || !e.NextPollAt.IsZero() {
				t.Fatalf("attempts=%d dead=%v inactive=%t next poll=%v", attempts, e.DeadLetteredAt, e.inactive(), e.NextPollAt)
			}
		})
	}
}

func TestPendingHoldReplayKeepsDeadline(t *testing.T) {
	r, now := round2Recovery(t)
	round2Hold(t, r, "100.1")
	const key = "C1|100.1"
	e := r.state.Entries[key]
	e.DeadLetteredAt = now.Add(-time.Hour)
	e.HeldAt = e.DeadLetteredAt.Add(-r.bound)
	r.put(key, e)
	posts := 0
	r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
		posts++
		return deliveryReceipt{present: true, id: "pending", status: "pending"}, nil
	}
	r.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		return receiptPollConcluded, recoveryReceipt(id, "s1", false), nil
	}
	start := *now
	r.tick(true)
	*now = start.Add(r.bound - time.Minute)
	r.tick(false)
	if posts != 2 {
		t.Fatalf("expected a replacement after proven loss, got %d posts", posts)
	}
	*now = start.Add(r.bound)
	r.tick(false)
	if posts != 2 || !r.state.Entries[key].inactive() {
		t.Fatalf("replacement restarted the replay clock: posts=%d", posts)
	}
}

func TestPendingHoldStartup(t *testing.T) {
	for _, mode := range []string{"active", "retired", "history-only", "replay", "delivered"} {
		t.Run(mode, func(t *testing.T) {
			r, now := round2Recovery(t)
			p := testPending("C1", "1797355271.000001", "two days old")
			if err := r.hold(p, deliveryReceipt{present: true, id: "old", status: "pending"}, false); err != nil {
				t.Fatal(err)
			}
			key := recoveryKey(p.inbound)
			e := r.state.Entries[key]
			if mode != "active" {
				// Prior versions kept polling after writing and notifying this loss.
				e.DeadLetteredAt = now.Add(r.bound)
				if err := r.writeDead(e, time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
			*now = now.Add(48 * time.Hour)
			if mode == "replay" {
				e.PendingSince = now.Add(-r.bound)
			}
			e.NextPollAt = now.Add(time.Minute)
			r.put(key, e)
			path := r.path
			if mode == "history-only" {
				path = ""
			}
			fresh, err := newInboundRecovery(path, r.deadDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := fresh.importDeadLetters(); err != nil {
				t.Fatal(err)
			}
			alerts, mails := pendingHoldAlerts(t, p.inbound.ProviderMessageID)
			fresh.now, fresh.deadLetterAlerts = r.now, alerts
			fresh.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
				t.Fatal("stale hold was reposted")
				return deliveryReceipt{}, nil
			}
			polls := 0
			fresh.poll = func(_ context.Context, id string) (receiptPollState, deliveryReceipt, error) {
				polls++
				if mode == "delivered" {
					return receiptPollConcluded, recoveryReceipt(id, "old", true), nil
				}
				return receiptPollPending, deliveryReceipt{}, nil
			}
			fresh.tick(true)
			got := fresh.state.Entries[key]
			if polls != 1 || !got.inactive() || (mode == "delivered") != !got.DeliveredAt.IsZero() {
				t.Errorf("startup: polls=%d inactive=%t delivered=%v", polls, got.inactive(), got.DeliveredAt)
			}
			*now = now.Add(time.Hour)
			fresh.tick(false)
			fresh.tick(true)
			losses := 0
			for _, row := range readDeadLetterRecords(t, r.deadDir) {
				if row.ReplayedAt.IsZero() {
					losses++
				}
			}
			alerts.wait()
			wantMail := int32(0)
			if mode == "active" {
				wantMail = 1
			}
			if polls != 1 || losses != 1 || mails.Load() != wantMail {
				t.Fatalf("polls=%d loss rows=%d mails=%d, want %d", polls, losses, mails.Load(), wantMail)
			}
		})
	}
}
