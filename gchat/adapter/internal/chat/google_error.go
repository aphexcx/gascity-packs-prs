package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"gchat-adapter/internal/redact"
	"google.golang.org/api/googleapi"
)

const (
	// MaxGoogleErrorMessageBytes bounds the sanitized Google error message kept
	// in returned failures and structured logs.
	MaxGoogleErrorMessageBytes = 256
	maxGoogleErrorBodyBytes    = 64 << 10
)

// GoogleError carries bounded, sanitized diagnostic fields from a refused
// Google API call beside failure_kind. It never holds tokens, API keys,
// person-authored text, or personal addresses beyond the space id.
type GoogleError struct {
	HTTPStatus int    `json:"google_http_status,omitempty"`
	Status     string `json:"google_status,omitempty"`
	Reason     string `json:"google_reason,omitempty"`
	Message    string `json:"google_message,omitempty"`
}

// Summary formats a concise, already-sanitized single-line description of the
// refusal for human-readable error strings without exposing raw HTTP bodies.
func (g GoogleError) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Google HTTP %d", g.HTTPStatus)
	if g.Status != "" {
		b.WriteByte(' ')
		b.WriteString(g.Status)
	}
	if g.Reason != "" {
		b.WriteString(" (")
		b.WriteString(g.Reason)
		b.WriteByte(')')
	}
	if g.Message != "" {
		b.WriteString(": ")
		b.WriteString(g.Message)
	}
	return b.String()
}

var (
	googleReasonWord   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,127}$`)
	googleUpperEnum    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
	googleHexOnly      = regexp.MustCompile(`^[A-Fa-f0-9]{32,}$`)
	googleOAuthToken   = regexp.MustCompile(`\b(?:ya29\.[A-Za-z0-9._~+/-]+|1//[A-Za-z0-9._~+/-]+)`)
	googleKVSecret     = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|client_secret|api_key|apikey|authorization|token|key)[=:][^\s&"'<>;,)]+`)
	googleRedactSuffix = regexp.MustCompile(`\[REDACTED:([a-z0-9_]+):\.\.\.[^\]]*\]`)
	googleURLPattern   = regexp.MustCompile(`(?i)https?://[^\s"'<>)\]]+`)
	googleEmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	googleSpaceSubpath = regexp.MustCompile(`(spaces/[A-Za-z0-9_-]+)/(?:messages|members|threads)/[A-Za-z0-9_.-]+`)
	googleUserResource = regexp.MustCompile(`\busers/[A-Za-z0-9._%+\-]+`)
)

// ParseGoogleError parses a bounded Google HTTP error body into sanitized
// diagnostic fields. Non-JSON and oversized bodies never fail or panic:
// non-JSON bodies keep a sanitized, bounded message prefix.
func ParseGoogleError(statusCode int, rawBody []byte) GoogleError {
	if len(rawBody) > maxGoogleErrorBodyBytes {
		rawBody = rawBody[:maxGoogleErrorBodyBytes]
	}
	ge := GoogleError{HTTPStatus: statusCode}
	var reply struct {
		Error *struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []any  `json:"details"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rawBody, &reply); err == nil && reply.Error != nil {
		if ge.HTTPStatus == 0 && reply.Error.Code > 0 {
			ge.HTTPStatus = reply.Error.Code
		}
		if googleStatus.MatchString(reply.Error.Status) {
			ge.Status = reply.Error.Status
		}
		items := make([]googleapi.ErrorItem, 0, len(reply.Error.Errors))
		for _, item := range reply.Error.Errors {
			items = append(items, googleapi.ErrorItem{Reason: item.Reason})
		}
		ge.Reason = extractGoogleReason(reply.Error.Details, items)
		ge.Message = sanitizeGoogleMessage(reply.Error.Message)
		return ge
	}
	ge.Message = sanitizeGoogleMessage(string(rawBody))
	return ge
}

// ExtractGoogleError extracts bounded, sanitized Google error fields from a
// Chat API or membership refusal error. Non-Google errors return ok=false.
func ExtractGoogleError(err error) (GoogleError, bool) {
	if err == nil {
		return GoogleError{}, false
	}
	var memErr *MembershipError
	if errors.As(err, &memErr) {
		if memErr.HTTP <= 0 {
			return GoogleError{}, false
		}
		return GoogleError{
			HTTPStatus: memErr.HTTP,
			Status:     memErr.Status,
			Reason:     memErr.Reason,
			Message:    memErr.Message,
		}, true
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		if apiErr.Code <= 0 {
			return GoogleError{}, false
		}
		var ge GoogleError
		if apiErr.Body != "" {
			ge = ParseGoogleError(apiErr.Code, []byte(apiErr.Body))
		} else {
			ge = GoogleError{HTTPStatus: apiErr.Code}
		}
		ge.HTTPStatus = apiErr.Code
		if ge.Reason == "" {
			ge.Reason = extractGoogleReason(apiErr.Details, apiErr.Errors)
		}
		if ge.Message == "" && apiErr.Message != "" {
			ge.Message = sanitizeGoogleMessage(apiErr.Message)
		}
		return ge, true
	}
	return GoogleError{}, false
}

func extractGoogleReason(details []any, items []googleapi.ErrorItem) string {
	// Prefer google.rpc.ErrorInfo entries in details.
	for _, detail := range details {
		info, ok := detail.(map[string]any)
		if !ok || info["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" {
			continue
		}
		if raw, ok := info["reason"].(string); ok {
			if reason := sanitizeGoogleReason(raw); reason != "" {
				return reason
			}
		}
	}
	// Fall back to any other detail object carrying a structured reason field.
	for _, detail := range details {
		info, ok := detail.(map[string]any)
		if !ok {
			continue
		}
		if raw, ok := info["reason"].(string); ok {
			if reason := sanitizeGoogleReason(raw); reason != "" {
				return reason
			}
		}
	}
	// Finally fall back to legacy error.errors[].reason when present.
	for _, item := range items {
		if reason := sanitizeGoogleReason(item.Reason); reason != "" {
			return reason
		}
	}
	return ""
}

func sanitizeGoogleReason(raw string) string {
	s := strings.TrimSpace(raw)
	if !googleReasonWord.MatchString(s) {
		return ""
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"ya29.", "aiza", "sk-", "ghp_", "gho_", "github_pat_", "xoxb-", "xoxp-", "xapp-", "akia", "eyj"} {
		if strings.HasPrefix(lower, prefix) {
			return ""
		}
	}
	if googleHexOnly.MatchString(s) {
		return ""
	}
	// Pure UPPER_SNAKE_CASE identifiers (Google AIP-193 reason codes) may exceed
	// 40 chars without being base64 secrets; anything else must survive redact.Text.
	if !googleUpperEnum.MatchString(s) && redact.Text(s) != s {
		return ""
	}
	return s
}

func sanitizeGoogleMessage(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > maxGoogleErrorBodyBytes {
		raw = truncateUTF8(raw, maxGoogleErrorBodyBytes)
	}
	// Redact secrets before clipping so partial tokens cannot survive truncation.
	s := googleOAuthToken.ReplaceAllString(raw, "[REDACTED:token]")
	s = googleKVSecret.ReplaceAllString(s, "$1=[REDACTED]")
	s = redact.Text(s)
	// Strip the trailing 4-char hint redact.Text keeps so no token bytes survive.
	s = googleRedactSuffix.ReplaceAllString(s, "[REDACTED:$1]")
	s = googleURLPattern.ReplaceAllString(s, "[REDACTED:url]")
	s = googleEmailPattern.ReplaceAllString(s, "[REDACTED:email]")
	s = googleSpaceSubpath.ReplaceAllString(s, "$1/[REDACTED]")
	s = googleUserResource.ReplaceAllString(s, "[REDACTED:user]")

	var clean strings.Builder
	clean.Grow(min(len(s), MaxGoogleErrorMessageBytes+16))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			clean.WriteByte(' ')
		case r < 0x20 || r == 0x7f || r == utf8.RuneError:
			continue
		default:
			clean.WriteRune(r)
		}
	}
	collapsed := strings.Join(strings.Fields(clean.String()), " ")
	if len(collapsed) <= MaxGoogleErrorMessageBytes {
		return collapsed
	}
	const ellipsis = "..."
	return strings.TrimRight(truncateUTF8(collapsed, MaxGoogleErrorMessageBytes-len(ellipsis)), " ") + ellipsis
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		if maxBytes <= 0 {
			return ""
		}
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
