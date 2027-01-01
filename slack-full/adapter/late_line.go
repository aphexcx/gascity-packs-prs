package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// lateLineAge is the age from which a copy of a line is called late.
	lateLineAge    = 3 * time.Minute
	lateLineMark   = "LATE COPY, not a new message. "
	lateLineAdvice = "Check whether it still holds before you act on it."
	lateLineTwice  = "You may have this already: look before you act on it."
	// lateLineFirst goes behind lateLineTwice when the first copy went to the same
	// conversation. That one says nothing of a second, and can be read after it.
	lateLineFirst = "The first copy can still come: it is this same message."
)

// lateLineSteps are the ages in minutes a mark names between three minutes and
// an hour; see ageStep.
var lateLineSteps = []int{10, 30}

// slackEpoch is older than any message on Slack. A ts before it, like a
// made-up one, does not say when a line was written.
var slackEpoch = time.Date(2013, 1, 1, 0, 0, 0, 0, time.UTC)

func lineWrittenAt(ts string) (time.Time, bool) {
	written, ok := ingestionPublishTime(ts)
	return written, ok && !written.Before(slackEpoch)
}

// markLateLine puts before a late line when it was written, so that an old
// order does not pass for a new one (gp-57rt3).
func markLateLine(ts, text string, now time.Time) string {
	written, ok := lineWrittenAt(ts)
	if !ok || now.Sub(written) < lateLineAge {
		return text
	}
	_, mark := lateMark(written, now, lateLineAdvice)
	return putMark(text, mark, written)
}

// markSecondCopy marks a copy for the conversation behind one that was given the
// line already. That one can have answered it and left no sign that the adapter
// reads, so the copy says that it may be the second one, also before it is late. In a
// post of several lines each mark says it.
func markSecondCopy(ts, text string, now time.Time) string {
	written, ok := lineWrittenAt(ts)
	if !ok {
		return text
	}
	mark := youngMark(written) + lateLineTwice
	if now.Sub(written) >= lateLineAge {
		_, mark = lateMark(written, now, lateLineTwice)
	}
	return lateMarkLine.ReplaceAllStringFunc(putMark(text, mark, written), ofSecondCopy)
}

// markBesideFirst marks a second copy for the conversation that was given the first.
func markBesideFirst(ts, text string, now time.Time) string {
	return lateMarkLine.ReplaceAllStringFunc(markSecondCopy(ts, text, now), func(mark string) string {
		line := strings.TrimSuffix(mark, "\n")
		if !strings.HasSuffix(line, lateLineTwice) {
			return mark
		}
		return line + " " + lateLineFirst + mark[len(line):]
	})
}

// ofSecondCopy gives a mark the last sentence of a second copy.
func ofSecondCopy(mark string) string {
	line := strings.TrimSuffix(mark, "\n")
	if lead, late := strings.CutSuffix(line, lateLineAdvice); late {
		return lead + lateLineTwice + mark[len(line):]
	}
	return mark
}

// youngMark begins the mark of a second copy that is not late yet. It names no age,
// for the reason that ageStep gives.
func youngMark(written time.Time) string {
	return triedAgainMark + " " + written.Format(time.RFC3339) + ". "
}

// putMark puts a mark before a line that was written then. It replaces the mark of
// an earlier try, and what was a second copy stays one.
func putMark(text, mark string, written time.Time) string {
	late, _ := lateMark(written, written, "")
	for _, at := range lateMarkLine.FindAllStringSubmatchIndex(text, -1) {
		old := text[max(at[0], at[3]):]
		if strings.HasPrefix(old, late) || strings.HasPrefix(old, youngMark(written)) {
			if strings.HasSuffix(strings.TrimSuffix(text[:at[1]], "\n"), lateLineTwice) {
				mark = ofSecondCopy(mark)
			}
			return text[:len(text)-len(old)] + mark + "\n" + text[at[1]:]
		}
	}
	return prefixReminder(text, mark)
}

// lateMarkLine matches a mark as the adapter writes it: a whole line, in a digest
// behind the line's own "[ts] sender: ". A sender's name and a line's text can
// hold the same words, and those count: without them two lines can look like one.
var lateMarkLine = regexp.MustCompile(`(?m)^(\[\d+\.\d+\] [^\n]*: )?` + lateMarkWords + `(?:\n|\z)`)

// lateMarkWords matches the words of a mark alone.
var lateMarkWords = `(?:` + regexp.QuoteMeta(lateLineMark) +
	`(?:It was written at \S+, (?:more than )?\d+ [a-z]+ ago\. (?:` + regexp.QuoteMeta(lateLineAdvice) + `|` + secondCopyMark + `)` +
	`|When it was written is not known\. The adapter gave it up at \S+\.)` +
	`|` + regexp.QuoteMeta(triedAgainMark) + ` \S+Z\. ` + secondCopyMark + `)`

var secondCopyMark = regexp.QuoteMeta(lateLineTwice) + `(?: ` + regexp.QuoteMeta(lateLineFirst) + `)?`

// lateMark is the one sentence that calls a copy late, on every road: here and
// in markLateCopy. lead is its part that every try of the line has in common.
func lateMark(written, now time.Time, advice string) (lead, mark string) {
	lead = lateLineMark + "It was written at " + written.Format(time.RFC3339)
	return lead, lead + ", more than " + ageStep(now.Sub(written)) + " ago. " + advice
}

// lineDigest identifies a line's text in a session. Two copies of a line differ
// in their marks only, so the marks do not count. Nor do the control characters:
// gc since gascity 8d729799f2 does not show them to a session, and before that it
// did. What is left is read as a paste keeps it, see ingestionText.
func lineDigest(text string) string {
	return ingestionDigest(ingestionText(stripLateMarks(withoutControls(text))))
}

// isLine reports whether a text in a session is the line with this digest. An
// adapter before this rule counted every character, and its records outlive the
// update.
func isLine(text, digest string) bool {
	return lineDigest(text) == digest || ingestionDigest(stripLateMarks(text)) == digest
}

// budgetLen is what a text takes of the reminder budget. The marks do not count:
// else a late copy has room for less context than the copy before it, and that
// makes it another line. The text can go over the budget by its marks.
func budgetLen(text string) int {
	return len(stripLateMarks(text))
}

func stripLateMarks(text string) string {
	if !strings.Contains(text, lateLineMark) && !strings.Contains(text, triedAgainMark) {
		return text
	}
	return lateMarkLine.ReplaceAllString(text, "${1}")
}

// cutLateMark parts a text from the mark it begins with, "" for none. The adapter
// ends a mark with a line break: without one the same words are somebody's text.
func cutLateMark(text string) (mark, rest string) {
	if at := lateMarkLine.FindStringIndex(text); at != nil && at[0] == 0 && text[at[1]-1] == '\n' {
		return text[:at[1]], text[at[1]:]
	}
	return "", text
}

// prefixReminder puts a line first in a text, inside its reminder tag.
func prefixReminder(text, line string) string {
	const open = "<system-reminder>\n"
	if rest, ok := strings.CutPrefix(text, open); ok {
		return open + line + "\n" + rest
	}
	return line + "\n" + text
}

// ageStep names the largest step an age has passed. Exact minutes would change
// the text on every try, and gc finishes its own stuck paste only when the next
// one has the same text: it would paste a second copy.
func ageStep(age time.Duration) string {
	n, unit := 3, "minute"
	switch {
	case age >= 48*time.Hour:
		n, unit = int(age/(24*time.Hour)), "day"
	case age >= time.Hour:
		n, unit = int(age/time.Hour), "hour"
	default:
		for _, step := range lateLineSteps {
			if age >= time.Duration(step)*time.Minute {
				n = step
			}
		}
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// markLate marks a buffered line. The caller's entry keeps its text, so that a
// later try or the dead letter starts from the line itself.
func (p pendingChannelInbound) markLate(now time.Time) pendingChannelInbound {
	if p.reaction {
		return p // it waits for the next real line by design
	}
	ts := p.inbound.ProviderMessageID
	p.inbound.Text = markLateLine(ts, p.inbound.Text, now)
	if p.hasReminderParts() || p.threadAnchor != "" {
		p.body = markLateLine(ts, p.body, now)
	}
	return p
}

// markLate marks the copy the hold loop is about to post.
func (e inboundRecoveryEntry) markLate(now time.Time) inboundRecoveryEntry {
	if e.Reaction {
		return e
	}
	ts := e.Inbound.ProviderMessageID
	mark := func(text string) string { return markLateLine(ts, text, now) }
	if _, ok := lineWrittenAt(ts); !ok && !e.DeadLetteredAt.IsZero() {
		line := lateLineMark + "When it was written is not known. The adapter gave it up at " + e.DeadLetteredAt.UTC().Format(time.RFC3339) + "."
		mark = func(text string) string { return prefixReminder(text, line) }
	}
	e.Inbound.Text = mark(e.Inbound.Text)
	if e.Parts != nil && (e.pending().hasReminderParts() || e.Parts.ThreadAnchor != "") {
		parts := *e.Parts
		parts.Body = mark(parts.Body)
		e.Parts = &parts
	}
	if e.AliasBody != "" {
		e.AliasBody = mark(e.AliasBody)
	}
	return e
}

// pastReplayAge reports a dead letter that is too old to be replayed by
// itself. The age counts from the writing of the line, not from the moment the
// adapter gave it up, which can be hours later.
func (r *inboundRecovery) pastReplayAge(ts string, deadLettered, now time.Time) bool {
	since := deadLettered
	if written, ok := lineWrittenAt(ts); ok && written.Before(since) {
		since = written
	}
	return r.replayMaxAge == 0 || now.Sub(since) > r.replayMaxAge
}
