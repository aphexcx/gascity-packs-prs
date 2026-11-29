package token

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// TestChatOwnerKeyholderReplacementForgetsTheEarlierAccount: after the key
// holder refused and then mints again, now for another account, the source
// no longer names the account of the earlier credential. It names the new
// one once the directory answers, and nothing until then.
func TestChatOwnerKeyholderReplacementForgetsTheEarlierAccount(t *testing.T) {
	k := newFakeKeyholder(t)
	dir, _ := fakeDirectory(t, "agent1@example.com", "people/123456", http.StatusOK)
	s := managedSource(t, k, dir.URL)
	if _, err := s.TokenSource(context.Background()).Token(); err != nil {
		t.Fatal(err)
	}
	if s.IdentityUserID() != "users/123456" {
		t.Fatalf("first identity: %q", s.IdentityUserID())
	}
	k.status.Store(http.StatusBadRequest)
	k.code.Store("delegation_not_authorized")
	s.Invalidate()
	if _, err := s.TokenSource(context.Background()).Token(); !errors.Is(err, ErrNeedsSignIn) {
		t.Fatalf("want ErrNeedsSignIn, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reloaded := make(chan struct{}, 4)
	go s.Watch(ctx, func() { reloaded <- struct{}{} })
	// The fake directory knows other@example.com as people/999.
	k.subject.Store("other@example.com")
	k.status.Store(0)
	select {
	case <-reloaded:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not report the replacement")
	}
	if got := s.IdentityUserID(); got == "users/123456" {
		t.Fatal("the source still names the earlier credential's account")
	} else if got != "users/999" && got != "" {
		t.Fatalf("identity after the replacement: %q", got)
	}
}
