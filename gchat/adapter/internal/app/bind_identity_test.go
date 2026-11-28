package app

import (
	"context"
	"net/http"
	"testing"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
)

// TestChatOwnerBindIdentity: a client the app builds vouches for the state's
// identity only when the credential named it; an identity the state carried
// over from an earlier credential waits for a create response to show it.
func TestChatOwnerBindIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, id, named string
		vouched         bool
	}{
		{"named by the credential", "users/321", "users/321", true},
		{"carried over: the credential names no account", "users/321", "", false},
		{"carried over: the credential names another account", "users/321", "users/654", false},
		{"no identity", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := chat.New(context.Background(), http.DefaultClient, config.Endpoints{ChatAPIBase: "http://127.0.0.1:1"})
			if err != nil {
				t.Fatal(err)
			}
			if err := bindIdentity(c, tc.id, tc.named); err != nil {
				t.Fatal(err)
			}
			if c.IdentityUserID() != tc.id {
				t.Fatalf("identity %q, want %q", c.IdentityUserID(), tc.id)
			}
			if _, ok := c.ConfirmedIdentityUserID(); ok != tc.vouched {
				t.Fatalf("vouched = %v, want %v", ok, tc.vouched)
			}
		})
	}
}
