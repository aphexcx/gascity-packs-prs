package main

import (
	"regexp"
	"strings"
)

// A look into a session recognizes a line by the first lines of the line's own
// reminder, and only at the beginning of a paste. Anybody in the room can write
// a line's receipt id, or all of its reminder, into a message, and the reminder
// of that message, or of a later one that quotes the room, then holds it
// (gp-pxpqs). Claude Code puts each paste between marks with an id that nobody
// outside the session knows.

const (
	reminderOpen  = "<system-reminder>\n"
	reminderClose = "</system-reminder>"
)

var pasteMark = regexp.MustCompile(`^<pasted_content id="([^"\n]+)">\n`)

// lineMatch recognizes one line. head looks at the beginning of one reminder,
// anywhere at a text in which nobody can tell a reminder from a quote.
type lineMatch struct {
	head, anywhere func(text string) bool
}

// inEntry reports whether the line stands in what a transcript entry gave the
// session, or may.
func (m lineMatch) inEntry(in transcriptInput) (stands, may bool) {
	texts := in.Texts
	if len(texts) == 0 {
		texts = in.Rendered
	}
	for _, text := range texts {
		s, maybe := m.in(text)
		stands, may = stands || s, may || maybe
	}
	for _, text := range in.Hook {
		s, maybe := m.inHook(text)
		stands, may = stands || s, may || maybe
	}
	return stands, may
}

// in is inEntry for one text that somebody pasted or typed.
func (m lineMatch) in(text string) (stands, may bool) {
	text = strings.TrimSpace(text)
	mark := pasteMark.FindStringSubmatch(text)
	if mark == nil {
		reminder, ok := strings.CutPrefix(text, reminderOpen)
		if !ok {
			return false, m.anywhere(text)
		}
		// Several posts can have become one text: only the first is certain.
		first, more, _ := strings.Cut(reminder, reminderOpen)
		stands, may = m.inReminder(first)
		return stands, may || m.anywhere(more)
	}
	for mark != nil {
		paste, after, _ := strings.Cut(text[len(mark[0]):], "\n</pasted_content id=\""+mark[1]+"\">")
		s, maybe := false, false
		if reminder, ok := strings.CutPrefix(paste, reminderOpen); ok {
			s, maybe = m.inReminder(reminder)
		} else {
			maybe = m.anywhere(paste)
		}
		stands, may = stands || s, may || maybe
		text = strings.TrimSpace(after)
		mark = pasteMark.FindStringSubmatch(text)
	}
	return stands, may || m.anywhere(text)
}

// inHook is inEntry for the output of a prompt hook: gc's own blocks, one behind
// the other. gc drops the tags in what it quotes there.
func (m lineMatch) inHook(text string) (stands, may bool) {
	parts := strings.Split(text, reminderOpen)
	may = m.anywhere(parts[0])
	for _, part := range parts[1:] {
		reminder, after, closed := strings.Cut(part, reminderClose)
		if closed {
			reminder += reminderClose
		}
		s, maybe := m.inReminder(reminder)
		stands, may = stands || s, may || maybe || m.anywhere(after)
	}
	return stands, may
}

var queuedReminderStart = regexp.MustCompile(`(?m)^- \[[^\]\s]+\] `)

// inReminder looks at one reminder from behind its opening tag on. gc's queued
// block is one that holds n others without their tags, so a message in it can
// hold a line that reads like the start of one more. Then, and when the block
// was cut short, only the first is certain.
func (m lineMatch) inReminder(text string) (stands, may bool) {
	n, body, queued := ingestionQueuedPreamble(text)
	if !queued {
		return m.head(withoutLateMark(text)), false
	}
	starts := queuedReminderStart.FindAllStringIndex(body, -1)
	if len(starts) == 0 || starts[0][0] != 0 {
		return false, m.anywhere(body)
	}
	if n == 1 {
		starts = starts[:1]
	}
	certain := 1
	if len(starts) == n && strings.HasSuffix(strings.TrimSpace(body), reminderClose) {
		certain = n
	}
	for i, s := range starts {
		if i == certain {
			return stands, m.anywhere(body[s[0]:])
		}
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		stands = stands || m.head(withoutLateMark(body[s[1]:end]))
	}
	return stands, false
}

// withoutLateMark drops the line that markLateCopy put before a reminder's own.
func withoutLateMark(reminder string) string {
	reminder = strings.TrimLeft(reminder, "\n")
	first, rest, _ := strings.Cut(reminder, "\n")
	if strings.HasPrefix(first, lateCopyMark) || strings.HasPrefix(first, triedAgainMark) {
		return rest
	}
	return reminder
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
