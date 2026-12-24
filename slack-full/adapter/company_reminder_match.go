package main

import (
	"regexp"
	"slices"
	"strings"
)

// A look into a session recognizes a line by the first lines of the line's own
// reminder, and by nothing further down in one: anybody in the room can write a
// line's receipt id, or its whole reminder, into a message, and the reminder of
// that message, or of a later one that quotes the room, then holds it
// (gp-pxpqs). The tag that opens a reminder shows where one begins, because no
// text from Slack can hold that tag (neutralizeMarkupBoundaries).

// lineMatch recognizes one line. head looks at the beginning of one reminder,
// anywhere at a text in which nobody can tell a reminder from a quote.
type lineMatch struct {
	head, anywhere func(text string) bool
}

// in reports whether the line stands in a text a session was given, or may.
func (m lineMatch) in(text string) (stands, may bool) {
	reminders, rest := splitReminders(text)
	return slices.ContainsFunc(reminders, m.head), slices.ContainsFunc(rest, m.anywhere)
}

// splitReminders returns the reminders in a text, each from its first line on,
// and the parts in which none can be told from a quote.
func splitReminders(text string) (reminders, rest []string) {
	parts := strings.Split(text, "<system-reminder>\n") // one can stand inside another
	rest = append(rest, parts[0])
	for _, part := range parts[1:] {
		block, after, whole := strings.Cut(part, "</system-reminder>")
		rest = append(rest, after)
		n, body, queued := ingestionQueuedPreamble(block)
		if !queued {
			reminders = append(reminders, block)
			continue
		}
		items, unknown := splitQueuedReminders(body, n, whole)
		reminders, rest = append(reminders, items...), append(rest, unknown)
	}
	for i, r := range reminders {
		r = strings.TrimLeft(r, "\n")
		if first, body, _ := strings.Cut(r, "\n"); strings.HasPrefix(first, lateCopyMark) || strings.HasPrefix(first, triedAgainMark) {
			r = body
		}
		reminders[i] = r
	}
	return reminders, rest
}

var queuedReminderStart = regexp.MustCompile(`(?m)^- \[[^\]\s]+\] `)

// splitQueuedReminders takes gc's queued block apart. gc drops the tags of the
// n reminders in it, so a message can hold a line that reads like the start of
// one more. Then, and when the block was cut short, only the first is certain.
func splitQueuedReminders(body string, n int, whole bool) (items []string, unknown string) {
	starts := queuedReminderStart.FindAllStringIndex(body, -1)
	if len(starts) == 0 || starts[0][0] != 0 {
		return nil, body
	}
	if n == 1 {
		starts = starts[:1]
	}
	certain := 1
	if len(starts) == n && whole {
		certain = n
	}
	for i, s := range starts {
		if i == certain {
			return items, body[s[0]:]
		}
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		items = append(items, body[s[1]:end])
	}
	return items, ""
}

// companyLineMatch recognizes a company line by the receipt in its reminder's
// third line (renderCompanyTurnRoute).
func companyLineMatch(id string) lineMatch {
	receipt := "receipt_id: " + id + "\n"
	head := regexp.MustCompile(`^Slack [^\n]*\nturn_ref: [^\n]*\n` + regexp.QuoteMeta(receipt))
	return lineMatch{head: head.MatchString, anywhere: func(s string) bool { return strings.Contains(s, receipt) }}
}

// mentionOnlyMatch recognizes a line of the mention-only road by its message
// and channel in the reminder's first line (formatRoomReminder, and
// minimalReminder for the minimal form). A sender's name stands in that line
// too, but never at its end.
func mentionOnlyMatch(inbound externalInboundMessage) lineMatch {
	ts := neutralizeMarkupBoundaries(inbound.ProviderMessageID)
	channel := regexp.QuoteMeta(neutralizeMarkupBoundaries(inbound.Conversation.ConversationID))
	head := regexp.MustCompile(`^(?:Slack mention-only room delivery: [^\n]* in (?:[^\n]* \()?` + channel + `\)? \(ts=` + regexp.QuoteMeta(ts) + `; thread=[^\n;)]*\)` +
		`|\[(?:[^\n;]* \()?` + channel + `\)?; [^\n]*; ts=` + regexp.QuoteMeta(ts) + `\])\n`)
	return lineMatch{head: head.MatchString, anywhere: func(s string) bool {
		return strings.Contains(s, "ts="+ts+"; thread=") || strings.Contains(s, "; ts="+ts+"]")
	}}
}
