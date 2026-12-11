package chat

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/api/googleapi"
)

func TestParseAndExtractGoogleError(t *testing.T) {
	t.Run("403_with_errorinfo_details", func(t *testing.T) {
		body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Permission denied in spaces/DM123.","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"CHAT_SPACE_WRITE_FORBIDDEN","domain":"chat.googleapis.com","metadata":{"user":"alice@example.com"}}]}}`
		apiErr := &googleapi.Error{
			Code:    403,
			Message: "Permission denied in spaces/DM123.",
			Body:    body,
		}
		ge, ok := ExtractGoogleError(fmt.Errorf("wrapped: %w", apiErr))
		if !ok {
			t.Fatal("expected ok=true")
		}
		if ge.HTTPStatus != 403 || ge.Status != "PERMISSION_DENIED" || ge.Reason != "CHAT_SPACE_WRITE_FORBIDDEN" || ge.Message != "Permission denied in spaces/DM123." {
			t.Fatalf("got %+v", ge)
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

	t.Run("secret_in_reason_is_dropped", func(t *testing.T) {
		for _, bad := range []string{"AIzaSySecretKey1234567890", "ya29.secret_oauth_token", "0123456789abcdef0123456789abcdef", "not a code with spaces"} {
			body := `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + bad + `"}]}}`
			ge := ParseGoogleError(403, []byte(body))
			if ge.Reason != "" {
				t.Errorf("bad reason %q survived as %q", bad, ge.Reason)
			}
		}
	})

	t.Run("non_json_and_oversized_body_sanitized_and_bounded", func(t *testing.T) {
		raw := "<html>\nForbidden for alice@example.com users/12345 spaces/AAA/messages/m9 Bearer my-secret-token-xyz " +
			"AIzaSyTestKey1234567890 ya29.oauth-secret-12345 key=supersecret https://evil.example/a?token=1 " +
			strings.Repeat("é", 200) + "</html>"
		ge := ParseGoogleError(403, []byte(raw))
		if ge.HTTPStatus != 403 || ge.Status != "" || ge.Reason != "" {
			t.Fatalf("unexpected status/reason on non-JSON: %+v", ge)
		}
		if ge.Message == "" || len(ge.Message) > MaxGoogleErrorMessageBytes || !utf8.ValidString(ge.Message) {
			t.Fatalf("message invalid or unbounded (len=%d): %q", len(ge.Message), ge.Message)
		}
		if !strings.Contains(ge.Message, "spaces/AAA") {
			t.Fatalf("space id should be preserved: %q", ge.Message)
		}
		for _, forbidden := range []string{
			"alice@example.com", "users/12345", "messages/m9", "my-secret-token-xyz",
			"AIzaSyTestKey1234567890", "ya29.oauth-secret-12345", "supersecret", "evil.example", "\n",
		} {
			if strings.Contains(ge.Message, forbidden) {
				t.Fatalf("forbidden %q survived in %q", forbidden, ge.Message)
			}
		}
	})

	t.Run("classify_membership_error_preserves_kinds", func(t *testing.T) {
		for _, tc := range []struct {
			err  *MembershipError
			want string
		}{
			{&MembershipError{HTTP: 401, Status: "UNAUTHENTICATED"}, "auth"},
			{&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", Message: "Permission denied."}, "auth"},
			{&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", Message: "The caller is not a member of the space."}, "not_found"},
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
	})

	t.Run("non_google_errors_return_false", func(t *testing.T) {
		for _, err := range []error{nil, errors.New("plain error"), localError{errors.New("local")}} {
			if ge, ok := ExtractGoogleError(err); ok {
				t.Errorf("ExtractGoogleError(%v) = %+v, want ok=false", err, ge)
			}
		}
	})
}
