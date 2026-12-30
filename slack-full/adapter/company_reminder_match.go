package main

import (
	"regexp"
	"slices"
	"strings"
)

// A look into a session recognizes a line by what the adapter itself wrote into
// the line's own reminder, and only in a reminder at the beginning of a text the
// session was given. Anybody in the room can write a line's marks, or all of its
// reminder, into a message, and the reminder of that message, or of a later one
// that quotes the room, then holds them (gp-pxpqs). A line that is called absent
// is posted again. So a text that can neither be told to be the line nor to be
// another one makes the look prove nothing (gp-df84w).

const (
	reminderOpen  = "<system-reminder>\n"
	reminderClose = "</system-reminder>"
)

// pasteMark is what Claude Code puts before a paste; a mark with the same id ends
// it.
var pasteMark = regexp.MustCompile(`^<pasted_content id="([^"\n]+)">\n`)

// lineMatch recognizes one line. own looks at one reminder, which is whole when
// its end is there: is it the line's, or may it be? begins goes by a reminder's
// first lines alone, where nobody can say how far it goes, and anywhere looks at a
// text in which nobody can tell a reminder from a quote. names are the words by
// which the session's answer says that it is for this line.
type lineMatch struct {
	own              func(reminder string, whole bool) (is, may bool)
	begins, anywhere func(text string) bool
	names            []string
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
	for _, text := range in.ToolContext {
		s, maybe := m.inToolContext(text)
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

// senderLine is an item that begins as a compact reminder, down to its sender's
// line. A name can begin with a word in brackets, and that line is no item's start.
// The same header elsewhere is somebody's text and takes no item's start away.
var senderLine = regexp.MustCompile(`(?m)^- \[[^\]\s]+\] \n*(?:(?:` + regexp.QuoteMeta(lateLineMark) + `|` + regexp.QuoteMeta(triedAgainMark) + `)[^\n]*\n)?` +
	`(?:New message in shared conversation|[A-Z]\w*) [^ \n]+:\n\n(- )[^\n]* \((?:human|agent)[^\n]*\): `)

// queuedStarts finds where the items of gc's queued block start.
func queuedStarts(body string) (starts [][]int) {
	senders := map[int]bool{}
	for _, s := range senderLine.FindAllStringSubmatchIndex(body, -1) {
		senders[s[2]] = true
	}
	for _, s := range queuedReminderStart.FindAllStringIndex(body, -1) {
		if !senders[s[0]] {
			starts = append(starts, s)
		}
	}
	return starts
}

// inReminder looks at one reminder from behind its opening tag on. gc's queued
// block is one that holds n others without their tags, so a message in it can
// hold a line that reads like the start of one more. Then nobody can say where one
// ends, and only the first lines of the first are certain. When the block was cut
// short, nothing in it is: any line can stand behind the cut, and the first one's
// text can go on there.
func (m lineMatch) inReminder(text string) (stands, may bool) {
	n, body, queued := ingestionQueuedPreamble(text)
	if !queued {
		own, _, whole := strings.Cut(text, reminderClose)
		return m.own(withoutLateMark(text), whole && !strings.Contains(own, reminderOpen)) // another's end is not its own
	}
	body, behind, closed := strings.Cut(body, reminderClose)
	starts := queuedStarts(body)
	if !closed || len(starts) == 0 || starts[0][0] != 0 {
		return false, true
	}
	if n == 1 {
		starts = starts[:1]
	}
	if len(starts) != n {
		return m.begins(withoutLateMark(body[starts[0][1]:])), len(starts) < n || m.anywhere(body) || m.anywhere(behind)
	}
	may = m.anywhere(behind)
	for i, s := range starts {
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		is, maybe := m.own(withoutLateMark(body[s[1]:end]), true)
		stands, may = stands || is, may || maybe
	}
	return stands, may
}

// withoutLateMark drops the line that markLateCopy put before a reminder's own.
func withoutLateMark(reminder string) string {
	reminder = strings.TrimLeft(reminder, "\n")
	first, rest, _ := strings.Cut(reminder, "\n")
	if strings.HasPrefix(first, lateLineMark) || strings.HasPrefix(first, triedAgainMark) {
		return rest
	}
	return reminder
}

// olderReminder begins a reminder of the forms that name what they are in their
// first line: a company line's before the compact form, and the mention-only
// road's. What else such a reminder holds is quoted.
var olderReminder = regexp.MustCompile(`^Slack (?:company room|direct message to agent|group direct message to agent|mention-only room delivery:) `)

// companyLineMatch recognizes a company line in every form its reminder had.
//
// The compact form (renderCompanyCompactReminder) names the line only by the turn
// reference in its Reply line, which is the same in every post of a line to one
// session (companyTurnReference). That line stands behind the sender's text, so
// the reminder's last one is its own, and where it stands the text was given too.
// The labels around it can be the long or the short ones, and the reference can
// have its command around it or not. When the reminder is cut, a Reply line in it
// can be a quote, and nobody can say whose it is. Nor when it carries the same
// message under another reference, or with none: gc's own reminders begin the same
// way.
//
// The form before that has the receipt in its third line. Sessions still hold
// lines of every form after an update, and the adapter before it can have posted
// this one.
func companyLineMatch(r *IngressReceipt, td TargetDelivery) lineMatch {
	receipt, ref := "receipt_id: "+r.ID+"\n", companyTurnReference(r.ID, td)
	replies := []string{companyReplyLine(ref, false), companyReplyLine(ref, true)}
	older := regexp.MustCompile(`^Slack (?:company room|direct message to agent|group direct message to agent) [^\n]*\nturn_ref: [^\n]*\n` + regexp.QuoteMeta(receipt))
	channel, ts := neutralizeMarkupBoundaries(r.Origin.ChannelID), neutralizeMarkupBoundaries(r.Origin.TS)
	anywhere := func(s string) bool {
		return strings.Contains(s, receipt) || slices.ContainsFunc(replies, func(reply string) bool {
			return strings.Contains(s, strings.TrimSuffix(reply, "\n"))
		})
	}
	own := func(reminder string, whole bool) (is, may bool) {
		reminder, behind, _ := strings.Cut(reminder, reminderClose)
		may = anywhere(behind)
		switch {
		case older.MatchString(reminder):
			return true, false
		case olderReminder.MatchString(reminder):
			return false, may
		}
		for _, env := range extmsgEnvelopes {
			if !strings.HasPrefix(reminder, env.header("slack", channel)) {
				continue
			}
			if at := strings.LastIndex(reminder, "\n"+companyReplyStart); at >= 0 &&
				slices.ContainsFunc(replies, func(reply string) bool { return strings.HasPrefix(reminder[at+1:], reply) }) {
				return true, false
			}
			id, message := strings.LastIndex(reminder, env.footerLabel()), env.footer(ts, "")
			same := id >= 0 && (strings.HasPrefix(reminder[id:], message+"\n") || strings.HasPrefix(reminder[id:], message+" "))
			return false, may || !whole || same
		}
		return false, may || !whole || anywhere(reminder)
	}
	return lineMatch{own: own, begins: older.MatchString, anywhere: anywhere, names: []string{ref, r.Origin.TS}}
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
	return lineMatch{own: func(s string, _ bool) (is, may bool) { return head.MatchString(s), false }, begins: head.MatchString, anywhere: func(s string) bool {
		return strings.Contains(s, "ts="+ts+"; thread=") || strings.Contains(s, "; ts="+ts+"]")
	}, names: []string{inbound.ProviderMessageID, inbound.ReplyToMessageID}}
}
