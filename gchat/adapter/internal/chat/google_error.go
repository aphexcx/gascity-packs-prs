package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gchat-adapter/internal/redact"
	"google.golang.org/api/googleapi"
)

const maxGoogleErrorBodyBytes = 64 << 10

// GoogleError carries structured, known-safe diagnostic fields from a refused
// Google API call beside failure_kind. It never retains error.message prose,
// raw response bodies, tokens, API keys, person-authored text, or addresses.
type GoogleError struct {
	HTTPStatus int    `json:"google_http_status,omitempty"`
	Status     string `json:"google_status,omitempty"`
	Reason     string `json:"google_reason,omitempty"`
}

// Summary formats a concise, already-sanitized single-line description of the
// refusal for human-readable error strings without exposing response bodies.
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
	return b.String()
}

var (
	googleReasonWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	googleUpperEnum  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	googleHexOnly    = regexp.MustCompile(`^[A-Fa-f0-9]{32,}$`)
)

// ParseGoogleError parses a bounded Google HTTP error body into known-safe
// structured diagnostic fields. Non-JSON and oversized bodies never fail or
// panic, and unrecognized body content or error.message prose is never kept.
func ParseGoogleError(statusCode int, rawBody []byte) GoogleError {
	ge, _ := parseGoogleError(statusCode, rawBody)
	return ge
}

func parseGoogleError(statusCode int, rawBody []byte) (ge GoogleError, notMember bool) {
	if len(rawBody) > maxGoogleErrorBodyBytes {
		rawBody = rawBody[:maxGoogleErrorBodyBytes]
	}
	ge = GoogleError{HTTPStatus: statusCode}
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
		// Google may wrap the phrase across lines. Keep only the match.
		message := strings.Join(strings.Fields(reply.Error.Message), " ")
		notMember = strings.Contains(strings.ToLower(message), "not a member")
	}
	return ge, notMember
}

// ExtractGoogleError extracts known-safe structured Google error fields from a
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
	// Fall back to legacy error.errors[].reason when present.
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
	for _, prefix := range []string{"ya29", "aiza", "ghp_", "gho_", "github_pat_", "akia", "eyj"} {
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
