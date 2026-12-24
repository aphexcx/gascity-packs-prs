package main

import (
	"regexp"
	"strings"
)

// A look into a session recognizes a line by the first lines of the line's own
// reminder, and only at the beginning of a text the session was given. Anybody
// in the room can write a line's receipt id, or all of its reminder, into a
// message, and the reminder of that message, or of a later one that quotes the
// room, then holds it (gp-pxpqs).

const (
	reminderOpen  = "<system-reminder>\n"
	reminderClose = "</system-reminder>"
)

// pasteMark is what Claude Code puts before a paste; a mark with the same id ends
// it.
var pasteMark = regexp.MustCompile(`^<pasted_content id="([^"\n]+)">\n`)

// lineMatch recognizes one line. head looks at the beginning of one reminder,
// anywhere at a text in which nobody can tell a reminder from a quote.
type lineMatch struct {
	head, anywhere func(text string) bool
}

// inEntry reports whether the line stands in what a transcript entry gave the
// session, or may. cut says that it may stand in the part of a prompt hook's
// output that the session was not given.
func (m lineMatch) inEntry(in transcriptInput) (stands, may, cut bool) {
	texts := in.Texts
	if len(texts) == 0 {
		texts = in.Rendered
	}
	for _, text := range texts {
		s, maybe := m.in(text)
		stands, may = stands || s, may || maybe
	}
	for _, text := range in.Hook {
		s, maybe, short := m.inHook(text)
		if short && !s {
			// Where the entry keeps the whole output, it says what was cut off.
			if maybe = false; in.HookWhole == "" {
				cut = true
			} else {
				behind, mayBe, short := m.inHook(in.HookWhole)
				cut = cut || behind || mayBe || short
			}
		}
		stands, may = stands || s, may || maybe
	}
	return stands, may, cut
}

// in is inEntry for one text that somebody pasted or typed. Several posts can
// have become one text. Only the reminder at its beginning is certain.
func (m lineMatch) in(text string) (stands, may bool) {
	text, rest := strings.TrimSpace(text), ""
	mark, ends := pasteMark.FindStringSubmatch(text), false
	if mark != nil {
		text, rest, ends = strings.Cut(text[len(mark[0]):], "\n</pasted_content id=\""+mark[1]+"\">")
	}
	reminder, ok := strings.CutPrefix(text, reminderOpen)
	if !ok {
		return false, m.anywhere(text) || m.anywhere(rest)
	}
	if !ends { // no mark says how far the first text goes
		reminder, rest, _ = strings.Cut(reminder, reminderOpen)
	}
	stands, may = m.inReminder(reminder)
	return stands, may || m.anywhere(rest)
}

// shortenedHook begins what Claude Code gives a session of a long hook output.
const shortenedHook = "<persisted-output>\n"

// inHook is inEntry for the output of a prompt hook: gc's own blocks, one behind
// the other. gc drops the tags in what it quotes there. Only its queued block
// hands a line over; the others are mail, a clock and the like. short says that
// the text is only the beginning of an output: it is marked so, or its last
// block is open.
func (m lineMatch) inHook(text string) (stands, may, short bool) {
	parts := strings.Split(text, reminderOpen)
	may, short = m.anywhere(parts[0]), strings.HasPrefix(text, shortenedHook)
	for i, part := range parts[1:] {
		reminder, after, closed := strings.Cut(part, reminderClose)
		if closed {
			reminder += reminderClose
		}
		if _, _, queued := ingestionQueuedPreamble(reminder); queued {
			s, maybe := m.inReminder(reminder)
			stands, may = stands || s, may || maybe
		}
		may = may || m.anywhere(after)
		short = short || (!closed && i == len(parts)-2)
	}
	return stands, may, short
}

// queuedReminderStart matches the start of an item in gc's queued block. gc names
// an item's source with one word: mail, order, queue, session, sling or wait. A
// company reminder's own list of earlier messages has two words there.
var queuedReminderStart = regexp.MustCompile(`(?m)^- \[[^\]\s]+\] `)

// inReminder looks at one reminder from behind its opening tag on. gc's queued
// block is one that holds n others without their tags, so a message in it can
// hold a line that reads like the start of one more. Then only the first is
// certain. When the block was cut short, nothing in it is: any line can stand
// behind the cut, and the first one's text can go on there.
func (m lineMatch) inReminder(text string) (stands, may bool) {
	n, body, queued := ingestionQueuedPreamble(text)
	if !queued {
		return m.head(withoutLateMark(text)), false
	}
	if !strings.Contains(body, reminderClose) {
		return false, true
	}
	starts := queuedReminderStart.FindAllStringIndex(body, -1)
	if len(starts) == 0 || starts[0][0] != 0 {
		return false, true
	}
	if n == 1 {
		starts = starts[:1]
	}
	cut := len(starts) < n || !strings.HasSuffix(strings.TrimSpace(body), reminderClose)
	for i, s := range starts {
		if i > 0 && (cut || len(starts) > n) {
			break
		}
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		stands = stands || m.head(withoutLateMark(body[s[1]:end]))
	}
	return stands, cut || (len(starts) > n && m.anywhere(body[starts[1][0]:]))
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
// third line (renderCompanyTurnRoute), under the first line of a room, a direct
// message or a group direct message.
func companyLineMatch(id string) lineMatch {
	receipt := "receipt_id: " + id + "\n"
	head := regexp.MustCompile(`^Slack (?:company room|direct message to agent|group direct message to agent) [^\n]*\nturn_ref: [^\n]*\n` + regexp.QuoteMeta(receipt))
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
