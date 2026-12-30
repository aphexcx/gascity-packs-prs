package chat

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"google.golang.org/api/googleapi"
)

// What the log keeps of a sentence of Google's not seen before: its ordinary
// words, and nothing a person, a place or a secret could be told by.
func TestUnknownRefusalKeepsOnlyOrdinaryWords(t *testing.T) {
	for _, tc := range []struct{ sentence, want string }{
		{"The caller does not have permission", "The caller does not have permission"},
		{"This message can't be sent: the user hasn't accepted your request yet.", "This message can't be sent: the user hasn't accepted your request yet."},
		{"You have insufficient permissions to write in this chat.", "You have insufficient permissions to write in this chat."},
		{"", "(none)"},
		// Names, however they are written.
		{"Pat Example has not accepted", "[...] has not accepted"},
		{"pat example has not let you write in this chat", "[...] has not let you write in this chat"},
		{"The user pat-example (Pat O'Example) has not accepted", "The user [...] has not accepted"},
		{"The user Zoë has blocked 李雷", "The user [...] has blocked [...]"},
		{"The user Read Block has left", "The user [...] has left"},
		{"The Google Chat API can’t send in this Workspace", "The Google Chat API can’t send in this Workspace"},
		// Addresses, resource names, ids, links and tokens.
		{"The user pat@partner.example has not accepted", "The user [...] has not accepted"},
		{"No access to spaces/AAAA for users/123.", "No access to [...] for [...]"},
		{"See https://chat.google.com/dm/AbC123 or chat.google.com/room", "See [...] or [...]"},
		{"Request abc-defg-hij with secret-response-token was denied, code 77", "Request [...] with [...] was denied, [...]"},
		// Text a person wrote, also when each of its words is an ordinary one.
		{`The message "let the user see this" was denied`, "The message [...] was denied"},
		{"The message “let the user see this” was denied", "The message [...] was denied"},
		{"The message 'let the user see this' was denied", "The message [...] was denied"},
		{"The message `let the user see this` was denied", "The message [...] was denied"},
		{"The message «let the user see this» was denied", "The message [...] was denied"},
		{"The message ‘let the user see this’ was denied", "The message [...] was denied"},
		{"The messages 'let the user' 'see this now' were denied", "The messages [...] were denied"},
		{`The message "let the user see this was denied`, "The message [...]"},
		// A long sentence ends after forty words.
		{strings.Repeat("no ", 40), strings.TrimSpace(strings.Repeat("no ", 40))},
		{strings.Repeat("no ", 41), strings.Repeat("no ", 40) + "[...]"},
	} {
		t.Run(tc.sentence, func(t *testing.T) {
			if got := maskSentence(oneLine(tc.sentence)); got != tc.want {
				t.Errorf("logged %q, want %q", got, tc.want)
			}
		})
	}
}

func TestChatRefusedReadsOnlyGooglesAnswer(t *testing.T) {
	body := func(status, message string) string {
		return fmt.Sprintf(`{"error":{"code":403,"status":%q,"message":%q}}`, status, message)
	}
	answer := func(code int, status, message string) error {
		return fmt.Errorf("wrapped: %w", &googleapi.Error{Code: code, Message: message, Body: body(status, message)})
	}
	for name, tc := range map[string]struct {
		err     error
		refused bool
		words   string
	}{
		"nil":                {nil, false, ""},
		"no answer":          {io.ErrUnexpectedEOF, false, ""},
		"local":              {localError{errors.New("permission denied")}, false, ""},
		"known":              {answer(403, "PERMISSION_DENIED", "Permission denied to perform the requested action on the specified resource, or the resource doesn't exist."), true, ""},
		"unknown":            {answer(403, "PERMISSION_DENIED", "Forbidden"), true, "Forbidden"},
		"401":                {answer(401, "PERMISSION_DENIED", "Forbidden"), false, ""},
		"no structured body": {&googleapi.Error{Code: 403, Message: "Forbidden", Body: "<html>Forbidden</html>"}, false, ""},
		"membership call":    {fmt.Errorf("wrapped: %w", &chatRefusal{&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}, "Forbidden"}), true, "Forbidden"},
		"other membership":   {&MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if refused, words := ChatRefused(tc.err); refused != tc.refused || words != tc.words {
				t.Errorf("ChatRefused = %v %q, want %v %q", refused, words, tc.refused, tc.words)
			}
		})
	}
}
