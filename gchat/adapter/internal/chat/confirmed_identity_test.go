package chat

import (
	"context"
	"net/http"
	"testing"

	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegoogle"
	googlechat "google.golang.org/api/chat/v1"
)

// TestChatOwnerConfirmedIdentity: the client vouches for its identity only
// when its own credential named it, or a create response showed it, and
// never once a response showed another account. An identity the state
// carried over from an earlier credential is not vouched for.
func TestChatOwnerConfirmedIdentity(t *testing.T) {
	const carried = "users/999"
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, c *Client)
		want string
	}{
		{"no identity", func(*testing.T, *Client) {}, ""},
		{"carried over from the state", func(t *testing.T, c *Client) { must(t, c.SetIdentityUserID(carried)) }, ""},
		{"named by the credential", func(t *testing.T, c *Client) { must(t, c.SetCredentialIdentityUserID(carried, nil)) }, carried},
		{"carried over, then a create shows the same account", func(t *testing.T, c *Client) {
			must(t, c.SetIdentityUserID(fakegoogle.UserID))
			create(t, c)
		}, fakegoogle.UserID},
		{"carried over, then a create shows another account", func(t *testing.T, c *Client) {
			must(t, c.SetIdentityUserID(carried))
			create(t, c)
		}, ""},
		{"named by the credential, then a create shows another account", func(t *testing.T, c *Client) {
			must(t, c.SetCredentialIdentityUserID(carried, nil))
			create(t, c)
		}, ""},
		{"nothing set, then a create shows the account", func(t *testing.T, c *Client) { create(t, c) }, fakegoogle.UserID},
		{"named by a credential that is no longer the one in use", func(t *testing.T, c *Client) {
			must(t, c.SetCredentialIdentityUserID(carried, func() bool { return false }))
		}, ""},
		{"named by the credential, then a notice shows another account", func(t *testing.T, c *Client) {
			must(t, c.SetCredentialIdentityUserID(carried, nil))
			if _, _, err := c.CreateNotice(context.Background(), "spaces/room", "a notice", "", false); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakegoogle.New(t, nil)
			s.Configure(func(s *fakegoogle.Server) {
				s.Spaces["spaces/room"] = &googlechat.Space{Name: "spaces/room", SpaceType: "SPACE"}
			})
			c, err := New(context.Background(), http.DefaultClient, config.Endpoints{ChatAPIBase: s.URL()})
			if err != nil {
				t.Fatal(err)
			}
			tc.set(t, c)
			id, ok := c.ConfirmedIdentityUserID()
			if ok != (tc.want != "") || id != tc.want {
				t.Fatalf("ConfirmedIdentityUserID() = %q, %v; want %q", id, ok, tc.want)
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, c *Client) {
	t.Helper()
	if _, _, err := c.CreateMessage(context.Background(), "spaces/room", "hello", "", "", false); err != nil {
		t.Fatal(err)
	}
}
