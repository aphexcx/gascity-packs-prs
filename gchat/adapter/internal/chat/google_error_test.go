package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/api/googleapi"
)

func TestParseAndExtractGoogleError(t *testing.T) {
	t.Run("403_with_errorinfo_details", func(t *testing.T) {
		body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Permission denied in spaces/DM123 for private-prose.","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"CHAT_SPACE_WRITE_FORBIDDEN","domain":"chat.googleapis.com","metadata":{"user":"alice@example.com"}}]}}`
		apiErr := &googleapi.Error{
			Code:    403,
			Message: "Permission denied in spaces/DM123 for private-prose.",
			Body:    body,
		}
		ge, ok := ExtractGoogleError(fmt.Errorf("wrapped: %w", apiErr))
		if !ok {
			t.Fatal("expected ok=true")
		}
		if ge.HTTPStatus != 403 || ge.Status != "PERMISSION_DENIED" || ge.Reason != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("got %+v", ge)
		}
		if summary := ge.Summary(); summary != "Google HTTP 403 PERMISSION_DENIED (CHAT_SPACE_WRITE_FORBIDDEN)" || strings.Contains(summary, "private-prose") {
			t.Fatalf("summary=%q", summary)
		}
		kind, _ := Classify(apiErr)
		if kind != "auth" {
			t.Fatalf("kind=%q, want auth", kind)
		}
	})

	t.Run("long_upper_snake_reason_not_redacted_as_base64", func(t *testing.T) {
		longReason := "WORKSPACE_CHAT_DIRECT_MESSAGE_WRITE_FORBIDDEN_BY_POLICY"
		body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Blocked.","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + longReason + `"}]}}`
		ge := ParseGoogleError(403, []byte(body))
		if ge.Reason != longReason {
			t.Fatalf("reason=%q, want %q", ge.Reason, longReason)
		}
	})

	t.Run("legacy_reason_fallback", func(t *testing.T) {
		for _, tc := range []struct {
			name, fields, want string
		}{
			{"unrelated_detail", `"details":[{"@type":"type.googleapis.com/google.rpc.DebugInfo","reason":"OTHER"}]`, ""},
			{"missing_errorinfo_reason", `"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo"}],"errors":[{"reason":"forbidden"}]`, "forbidden"},
			{"unsafe_legacy_reason", `"errors":[{"reason":"ghp_example"}]`, ""},
			{"errorinfo_preferred", `"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"POLICY"}],"errors":[{"reason":"forbidden"}]`, "POLICY"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := `{"error":{` + tc.fields + `}}`
				if got := ParseGoogleError(403, []byte(body)).Reason; got != tc.want {
					t.Fatalf("reason = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("secret_in_reason_is_dropped", func(t *testing.T) {
		for _, bad := range []string{"AIzaSySecretKey1234567890", "ya29.secret_oauth_token", "secret-response-token", "0123456789abcdef0123456789abcdef", "not a code with spaces"} {
			body := `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + bad + `"}]}}`
			ge := ParseGoogleError(403, []byte(body))
			if ge.Reason != "" {
				t.Errorf("bad reason %q survived as %q", bad, ge.Reason)
			}
		}
	})

	t.Run("non_json_and_oversized_body_never_retained", func(t *testing.T) {
		raw := "<html>\nForbidden for alice@example.com unmarked-private-value " + strings.Repeat("é", 200) + "</html>"
		ge := ParseGoogleError(403, []byte(raw))
		if ge != (GoogleError{HTTPStatus: 403}) {
			t.Fatalf("unexpected fields on non-JSON: %+v", ge)
		}
		if strings.Contains(ge.Summary(), "unmarked-private-value") || strings.Contains(ge.Summary(), "alice@example.com") {
			t.Fatalf("raw body leaked in summary: %q", ge.Summary())
		}
	})

	t.Run("classify_membership_error_preserves_kinds_and_long_not_a_member", func(t *testing.T) {
		for _, tc := range []struct {
			err  *MembershipError
			want string
		}{
			{&MembershipError{HTTP: 401, Status: "UNAUTHENTICATED"}, "auth"},
			{&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}, "auth"},
			{&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", notMember: true}, "not_found"},
			{&MembershipError{HTTP: 404, Status: "NOT_FOUND"}, "not_found"},
			{&MembershipError{HTTP: 429, Status: "RESOURCE_EXHAUSTED"}, "rate_limited"},
			{&MembershipError{HTTP: 400, Status: "FAILED_PRECONDITION"}, "permanent"},
			{&MembershipError{HTTP: 409, Status: "ALREADY_EXISTS"}, "transient"},
			{&MembershipError{HTTP: 503, Status: "UNAVAILABLE"}, "transient"},
		} {
			if got, _ := Classify(tc.err); got != tc.want {
				t.Errorf("Classify(%+v)=%q, want %q", tc.err, got, tc.want)
			}
			ge, ok := ExtractGoogleError(tc.err)
			if !ok || ge.HTTPStatus != tc.err.HTTP || ge.Status != tc.err.Status {
				t.Errorf("ExtractGoogleError(%+v)=%+v ok=%v", tc.err, ge, ok)
			}
		}

		// A 403 whose original error.message contains "not a member" after byte 256
		// must still classify as not_found without retaining the prose.
		longPrefix := strings.Repeat("x", 300)
		body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"` + longPrefix + ` the caller is not a member of the space"}}`
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 403,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		})}
		err := membershipRequest(context.Background(), client, "https://chat.example", http.MethodGet, "spaces/AAA/members/123", nil, &struct{}{})
		if kind, _ := Classify(err); kind != "not_found" {
			t.Fatalf("Classify(long not-a-member 403)=%q, want not_found (err=%v)", kind, err)
		}
		if strings.Contains(err.Error(), longPrefix) {
			t.Fatalf("response prose leaked into MembershipError.Error(): %q", err.Error())
		}
	})

	t.Run("non_google_errors_return_false", func(t *testing.T) {
		for _, err := range []error{nil, errors.New("plain error"), localError{errors.New("local")}} {
			if ge, ok := ExtractGoogleError(err); ok {
				t.Errorf("ExtractGoogleError(%v) = %+v, want ok=false", err, ge)
			}
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
