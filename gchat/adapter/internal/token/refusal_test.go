package token

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A refused refresh keeps Google's error code and, when Google gives one, its
// error_subtype, so the credentials mail can say why. Only a short code-like
// subtype is kept: never a description, a URI or anything else in the body.
func TestRefusalKeepsGoogleErrorSubtype(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"subtype", `{"error":"invalid_grant","error_subtype":"invalid_rapt","error_description":"token-secret reauth related error"}`, "invalid_grant (invalid_rapt)"},
		{"no subtype", `{"error":"invalid_grant","error_description":"token-secret"}`, "invalid_grant"},
		{"free-text subtype", `{"error":"invalid_grant","error_subtype":"token-secret Bearer ya29.x"}`, "invalid_grant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientFile, tokenFile, ep := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/token" {
					fmt.Fprint(w, `{"spaces":[]}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, tc.body)
			})
			writeJSON(t, tokenFile, map[string]any{"access_token": "expired", "refresh_token": "example-refresh", "token_type": "Bearer", "expiry": "2000-01-01T00:00:00Z"})
			s := mustSource(t, clientFile, tokenFile, ep)
			if got := s.Refusal(); got != "" {
				t.Fatalf("refusal before any refusal: %q", got)
			}
			state, err := s.RefreshNow(t.Context())
			if state != NeedsSignIn || err == nil {
				t.Fatalf("state=%v err=%v", state, err)
			}
			got := s.Refusal()
			if got != tc.want || strings.Contains(got, "secret") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("refusal=%q error=%q want %q", got, err, tc.want)
			}
		})
	}
}
