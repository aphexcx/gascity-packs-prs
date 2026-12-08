package events

import (
	"context"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
)

// restart builds a new manager on the state file, as the adapter does at
// startup, so nothing from the old manager's memory carries over.
func (f *fixture) restart() {
	f.t.Helper()
	l, err := ledger.Load(f.path, true)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ledger = l
	m, err := New(Options{Service: f.manager.service, Topic: f.manager.topic, Ledger: l, LedgerPath: f.path, LedgerMu: &f.ledgerMu, Clock: f.clock, Log: f.manager.log})
	if err != nil {
		f.t.Fatal(err)
	}
	f.manager = m
}

// signalled takes one pending recovery signal: 1 if there was one, else 0.
func (f *fixture) signalled() int {
	select {
	case <-f.manager.RecoveryNeeded():
		return 1
	default:
		return 0
	}
}

// scopeRevoked suspends the subscription for a reason that waits for a token
// reload, so the state file keeps it SUSPENDED.
func (f *fixture) scopeRevoked(name string) {
	f.t.Helper()
	f.server.Configure(func(s *fakegoogle.Server) {
		s.Subscriptions[name].State = "SUSPENDED"
		s.Subscriptions[name].SuspensionReason = "USER_SCOPE_REVOKED"
	})
	if _, err := f.manager.Reconcile(context.Background()); err == nil || f.ledger.Subscription.State != "SUSPENDED" {
		f.t.Fatalf("want the suspension saved and held for a token reload: err=%v state=%+v", err, f.ledger.Subscription)
	}
}

// Google deletes a subscription at its expiry, and the adapter makes it
// again. Google can give the new one the old one's name (gp-grf2), so a
// changed name is not the only sign that events were lost: a saved expiry
// that had passed when the new subscription began signals recovery too.
// One table holds every way back, with how many signals each must give:
// one for any mix of a changed name, a SUSPENDED saved state and a passed
// expiry; none for a renewal, or for a saved state with no expiry; and never
// a second one later.
func TestRecoverySignalWhenTheSubscriptionComesBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change runs after the first create and its signal.
		change func(f *fixture, first ledger.SubscriptionState)
		// sameName makes the create reuse the first subscription's name.
		sameName  bool
		creates   int // creates after the first
		renewals  int
		signalled int
	}{
		{name: "made again mid-run under the same name at the saved expiry", sameName: true, creates: 1, signalled: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) { f.clock.advance(4 * time.Hour) }},
		{name: "made again mid-run under the same name after the saved expiry, the Get answered 403", sameName: true, creates: 1, signalled: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) {
				f.server.Configure(func(s *fakegoogle.Server) { s.MissingSubscriptionForbidden = true })
				f.clock.advance(5 * time.Hour)
			}},
		{name: "renewed on time under the same name", renewals: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) { f.clock.advance(3 * time.Hour) }},
		{name: "renewed a second before the saved expiry under the same name", renewals: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) { f.clock.advance(4*time.Hour - time.Second) }},
		{name: "made again under a new name after the saved expiry", creates: 1, signalled: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) { f.clock.advance(5 * time.Hour) }},
		{name: "made again under a new name before the saved expiry", creates: 1, signalled: 1,
			change: func(f *fixture, first ledger.SubscriptionState) {
				f.clock.advance(time.Hour)
				f.server.Configure(func(s *fakegoogle.Server) { delete(s.Subscriptions, first.Name) })
			}},
		{name: "reactivated before the saved expiry", signalled: 1,
			change: func(f *fixture, first ledger.SubscriptionState) { f.server.SuspendSubscription(first.Name) }},
		{name: "saved SUSPENDED, made again under the same name after the saved expiry", sameName: true, creates: 1, signalled: 1,
			change: func(f *fixture, first ledger.SubscriptionState) {
				f.scopeRevoked(first.Name)
				f.clock.advance(5 * time.Hour)
			}},
		{name: "saved SUSPENDED, made again under a new name after the saved expiry", creates: 1, signalled: 1,
			change: func(f *fixture, first ledger.SubscriptionState) {
				f.scopeRevoked(first.Name)
				f.clock.advance(5 * time.Hour)
			}},
		{name: "saved with no expiry, read live under the same name",
			change: func(f *fixture, _ ledger.SubscriptionState) {
				f.ledgerMu.Lock()
				defer f.ledgerMu.Unlock()
				f.ledger.Subscription.Expiry = time.Time{}
				if err := f.ledger.Save(f.path); err != nil {
					f.t.Fatal(err)
				}
			}},
		{name: "startup after the saved expiry, made again under the same name", sameName: true, creates: 1, signalled: 1,
			change: func(f *fixture, _ ledger.SubscriptionState) {
				f.clock.advance(5 * time.Hour)
				f.restart()
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			first := f.reconcile()
			if f.signalled() != 1 {
				t.Fatal("the first create must signal")
			}
			tc.change(f, first)
			if tc.sameName {
				f.server.Configure(func(s *fakegoogle.Server) { s.CreateName = first.Name })
			}
			got := f.reconcile()
			creates, renewals := f.count("POST", "/v1/subscriptions")-1, f.count("PATCH", "/v1/"+first.Name)
			if creates != tc.creates || renewals != tc.renewals || got.State != "ACTIVE" {
				t.Fatalf("creates=%d renewals=%d state=%+v", creates, renewals, got)
			}
			if tc.creates == 1 && (got.Name == first.Name) != tc.sameName {
				t.Fatalf("the create came back as %s, first was %s", got.Name, first.Name)
			}
			if n := f.signalled(); n != tc.signalled {
				t.Fatalf("signals=%d want %d", n, tc.signalled)
			}
			// Never a second signal: not on the next read, nor on the next
			// renewal of the subscription now saved.
			f.reconcile()
			f.clock.advance(3 * time.Hour)
			if again := f.reconcile(); !again.Expiry.After(got.Expiry) || f.signalled() != 0 {
				t.Fatalf("a later reconcile signalled again or did not renew: %+v", again)
			}
		})
	}
}
