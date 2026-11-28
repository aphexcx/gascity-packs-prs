package principal

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"gchat-adapter/internal/fakes/fakedoor"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/provenance"
)

// TestChatOwnerReclass: an owner label stands while the one owner function
// still gives it when the frame is delivered; a label it no longer gives
// falls to organization by the mail domain, else to external; no class is
// raised to owner; other classes and bots stand.
func TestChatOwnerReclass(t *testing.T) {
	door := fakedoor.New(t)
	fakedoor.WriteCopy(t, door.Dir, map[string]owners.Record{"users/1": fakedoor.Record("cccccccccccccccccccccccccccccccc")})
	book := owners.ForTest(owners.TestOptions{Dir: door.Dir, IsRoot: fakedoor.Root, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: fakedoor.Wait})
	addresses := map[string]string{"users/1": "one@example.com", "users/2": "two@example.com", "users/3": "three@elsewhere.example", "users/4": ""}
	r := New(Options{Book: book, OrganizationDomain: "example.com", Lookup: func(_ context.Context, id string) (string, error) { return addresses[id], nil }})
	for _, tc := range []struct {
		name, id    string
		class, want provenance.Class
		bot         bool
	}{
		{"still an owner", "users/1", provenance.Owner, provenance.Owner, false},
		{"removed, in the organization's domain", "users/2", provenance.Owner, provenance.Organization, false},
		{"removed, outside it", "users/3", provenance.Owner, provenance.External, false},
		{"removed, no address", "users/4", provenance.Owner, provenance.External, false},
		{"no sender id", "", provenance.Owner, provenance.External, false},
		{"an owner since is not raised", "users/1", provenance.External, provenance.External, false},
		{"organization stands", "users/3", provenance.Organization, provenance.Organization, false},
		{"external stands", "users/3", provenance.External, provenance.External, false},
		{"a bot stands", "users/1", provenance.External, provenance.External, true},
	} {
		if got := r.Reclass(context.Background(), tc.id, tc.class, tc.bot); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
