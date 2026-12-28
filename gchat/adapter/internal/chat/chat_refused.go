package chat

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"google.golang.org/api/googleapi"
)

// The two sentences known to refuse a chat the identity is not in.
const (
	resourceDenial = "permission denied to perform the requested action on the specified resource, or the resource doesn't exist"
	notAMember     = "not a member"
)

// otherCause matches Google's marks, in its reason or its sentence, of a 403
// that is not about the chat: a missing scope, a policy, or an API or project
// that is off. insufficientPermissions is Google's older reason for a scope; in
// a sentence the two words can be about the chat.
var otherCause = regexp.MustCompile(`(?i)scope|insufficientpermission|polic(y|ies)|restrict|admin|disabled|has not been used|not ?configured|project|consumer|suspended`)

// ChatRefused reports a 403 PERMISSION_DENIED for a call on one chat that
// Google does not mark as another cause. words is Google's sentence when it is
// neither of the two known ones, masked for the log. It explains a refusal to
// the agent; it decides neither the failure kind nor a retry.
func ChatRefused(err error) (refused bool, words string) {
	var refusal *chatRefusal
	if errors.As(err, &refusal) {
		return true, refusal.words
	}
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return false, ""
	}
	ge, _ := ExtractGoogleError(apiErr)
	return chatRefused(ge, oneLine(apiErr.Message))
}

func chatRefused(ge GoogleError, sentence string) (refused bool, words string) {
	if ge.HTTPStatus != http.StatusForbidden || ge.Status != "PERMISSION_DENIED" || otherCause.MatchString(ge.Reason) || otherCause.MatchString(sentence) {
		return false, ""
	}
	if lower := strings.ToLower(sentence); strings.Contains(lower, resourceDenial) || strings.Contains(lower, notAMember) {
		return true, ""
	}
	return true, maskSentence(sentence)
}

// chatRefusal is the MembershipError of a call that ChatRefused reports, with
// the words it gives.
type chatRefusal struct {
	refusal *MembershipError
	words   string
}

func (e *chatRefusal) Error() string { return e.refusal.Error() }
func (e *chatRefusal) Unwrap() error { return e.refusal }

// oneLine undoes Google's wrapping of a sentence over lines.
func oneLine(sentence string) string { return strings.Join(strings.Fields(sentence), " ") }

// quoted is text between quotation marks, to the end when the second is
// missing. An apostrophe opens a quotation only before a word.
var quoted = regexp.MustCompile("\"[^\"]*(\"|$)|“[^”]*(”|$)|‘[^’]*(’|$)|«[^»]*(»|$)|`[^`]*(`|$)|(^|[ (])'.*?('([ .,;:!?)]|$)|$)")

// ordinary holds the words a refusal is told in. A name, an id or a secret can
// have any shape, so the log keeps these words and no others.
var ordinary = func() map[string]bool {
	words := make(map[string]bool)
	for _, word := range strings.Fields(`
		a about accept accepted access account action add added allow allowed an and any api app application are as at authorized
		be because been before being belong block blocked but by call caller can can't cannot chat conversation create created credentials
		delete deleted denied deny did didn't direct dm do does doesn't don't either enabled error exist exists external failed first for
		forbidden found from given google group had has hasn't have haven't how however if in inactive insufficient invalid invitation
		invite invited is isn't it its join joined leave left let list longer make member members membership message messages method must
		need needed needs never no not now of off on once one only open operation or organization other outside owner
		participant pending people perform permission permissions permitted person post posted reaction reactions read recipient refused
		request requested requests require required requires resource response room same see send sender sending sent set since some space
		spaces specified state status still such support supported than that the their them then there these they this those thread to
		type unable unauthorized unavailable unknown until update upload use used user users valid view was wasn't were what when where
		whether which while who with within without workspace write yet you your`) {
		words[word] = true
	}
	return words
}()

// isOrdinary takes a word with a capital only at the start of the sentence, or
// as one of Google's own names: elsewhere an ordinary word can be a name too.
func isOrdinary(word string, first bool) bool {
	bare := strings.ReplaceAll(strings.Trim(word, "(.,;:!?)"), "’", "'")
	switch bare {
	case "Google", "Chat", "API", "Workspace":
		return true
	}
	lower := strings.ToLower(bare)
	return ordinary[lower] && (first || bare == lower)
}

// maskSentence keeps the ordinary words of Google's sentence, up to forty.
// Everything else becomes [...].
func maskSentence(sentence string) string {
	const mask, most = "[...]", 40
	if sentence == "" {
		return "(none)"
	}
	// Two spaces for each: a quotation takes the one beside it, and the next
	// quotation still finds its own.
	spread := strings.ReplaceAll(sentence, " ", "  ")
	var out []string
	for i, word := range strings.Fields(quoted.ReplaceAllString(spread, " "+mask+" ")) {
		if len(out) == most || !isOrdinary(word, i == 0) {
			word = mask
		}
		if word != mask || len(out) == 0 || out[len(out)-1] != mask {
			out = append(out, word)
		}
		if len(out) > most {
			break
		}
	}
	return strings.Join(out, " ")
}
