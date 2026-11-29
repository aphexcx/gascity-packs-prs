package app

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
)

// fakeCredential is a sign-in that names an account, or none, and whose
// generation a replacement moves on.
type fakeCredential struct {
	id         atomic.Value
	generation atomic.Uint64
}

func (f *fakeCredential) IdentityUserID() string { return f.id.Load().(string) }
func (f *fakeCredential) Generation() uint64     { return f.generation.Load() }

// TestChatOwnerBindIdentity: a client the app builds vouches for the state's
// identity only when the credential names it, and only while that
// credential is the one in use; an identity the state carried over from an
// earlier credential waits for a create response to show it.
func TestChatOwnerBindIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, id, named string
		replace         func(*fakeCredential)
		vouched         bool
	}{
		{"named by the credential", "users/321", "users/321", nil, true},
		{"carried over: the credential names no account", "users/321", "", nil, false},
		{"carried over: the credential names another account", "users/321", "users/654", nil, false},
		{"no identity", "", "", nil, false},
		{"named, then the credential is replaced by one for another account", "users/321", "users/321", func(f *fakeCredential) {
			f.id.Store("users/654")
			f.generation.Add(1)
		}, false},
		{"named, then the credential is replaced by one for the same account", "users/321", "users/321", func(f *fakeCredential) {
			f.generation.Add(1)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := chat.New(context.Background(), http.DefaultClient, config.Endpoints{ChatAPIBase: "http://127.0.0.1:1"})
			if err != nil {
				t.Fatal(err)
			}
			cred := &fakeCredential{}
			cred.id.Store(tc.named)
			if err := bindIdentity(c, tc.id, cred); err != nil {
				t.Fatal(err)
			}
			if c.IdentityUserID() != tc.id {
				t.Fatalf("identity %q, want %q", c.IdentityUserID(), tc.id)
			}
			if tc.replace != nil {
				tc.replace(cred)
			}
			if _, ok := c.ConfirmedIdentityUserID(); ok != tc.vouched {
				t.Fatalf("vouched = %v, want %v", ok, tc.vouched)
			}
		})
	}
}
