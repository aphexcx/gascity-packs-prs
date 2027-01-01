package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// postedLine is one line of a post, as the post shows it. The adapter keeps those of a post
// of several, so that a second copy can leave out one that was deleted or answered since
// (gp-fw79y).
type postedLine struct {
	MessageTS string        `json:"message_ts"`
	ThreadTS  string        `json:"thread_ts,omitempty"`
	Actor     externalActor `json:"actor"`
	Shown     string        `json:"shown"`
	Rider     bool          `json:"rider,omitempty"` // another bot's line, which waited and went out in front of the post
}

func postedLineOf(msg externalInboundMessage, shown string) postedLine {
	return postedLine{MessageTS: msg.ProviderMessageID, ThreadTS: msg.ReplyToMessageID, Actor: msg.Actor, Shown: shown}
}

func (l postedLine) reaction() bool {
	return l.Actor.IsBot && strings.HasPrefix(l.Actor.DisplayName, reactionActorPrefix)
}

func isRider(l postedLine) bool { return l.Rider }

// riderLines are the lines of a post with the ones that ride in front of it.
func riderLines(base externalInboundMessage, riders []peerContextItem) (lines []postedLine) {
	for _, item := range riders {
		lines = append(lines, postedLine{MessageTS: item.TS, ThreadTS: item.ThreadTS, Shown: formatPeerContextLine(item), Rider: true,
			Actor: externalActor{ID: item.ActorID, DisplayName: item.Label, IsBot: true}})
	}
	if len(lines) == 0 {
		return base.injectionLines
	}
	if len(base.injectionLines) == 0 {
		return append(lines, postedLineOf(base, base.Text))
	}
	return append(lines, base.injectionLines...)
}

// digestLine is a line of a digest: "[ts] sender: text".
func digestLine(m externalInboundMessage) string {
	sender := m.Actor.DisplayName
	if sender == "" {
		sender = m.Actor.ID
	}
	thread := ""
	if m.ReplyToMessageID != "" && m.ReplyToMessageID != m.ProviderMessageID {
		thread = fmt.Sprintf(" (in thread %s)", neutralizeMarkupBoundaries(m.ReplyToMessageID))
	}
	return digestStart(m.ProviderMessageID) + neutralizeMarkupBoundaries(sender) + thread + ": " + m.Text
}

func digestStart(ts string) string { return "[" + neutralizeMarkupBoundaries(ts) + "] " }

// textOfLines puts lines into one text, as the post had them. One line needs no header.
func textOfLines(cfg config, channel string, lines []postedLine) string {
	var shown []string
	own := slices.DeleteFunc(slices.Clone(lines), isRider)
	for i, l := range lines {
		if len(own) > 1 && i == len(lines)-len(own) && strings.HasPrefix(l.Shown, digestStart(l.MessageTS)) {
			shown = append(shown, digestHeader(cfg, channel, own))
		}
		shown = append(shown, l.Shown)
	}
	return strings.Join(shown, "\n\n")
}

var (
	// postTail is what can stand behind the last line of a post: the reply command that a
	// channel gets once, and the count of what still waits.
	postTail = regexp.MustCompile(`(?:\n\nReply: gc slack reply-current --conversation-id \S+ --reply-to <ts> --body-file <file>)?(?:\n\[\d+ omitted — awaiting delivery\])?\z`)
	// unitHeader is the first line of a line in the minimal form.
	unitHeader = regexp.MustCompile(`\A\[[^\n]*?; ([^\n]*) \(([^()\n]*)\); ts=[^\n;]*\]\n`)
)

// linesOfPost reads the lines of a post out of its text, for one that was posted by an
// adapter that kept no list of them. They are found by their numbers, in their order. No
// sender knows the number of a later message, so the first place behind the line before it
// is the adapter's own. nil when one of them is not there.
func linesOfPost(text string, windows []injectionWindow) (lines []postedLine) {
	text = text[:postTail.FindStringIndex(text)[0]]
	starts := []int{}
	for _, w := range windows {
		from, ts := 0, regexp.QuoteMeta(w.MessageTS)
		if len(starts) > 0 {
			from = starts[len(starts)-1] + 1
		}
		at := regexp.MustCompile(`(?m)^(?:\[` + ts + `\] |\[[^\n]*; ts=` + ts + `\]$)`).FindStringIndex(text[from:])
		if at == nil {
			return nil
		}
		starts = append(starts, from+at[0])
	}
	for i, w := range windows {
		end := len(text)
		if i+1 < len(windows) {
			end = starts[i+1]
		}
		l := postedLine{MessageTS: w.MessageTS, ThreadTS: w.ThreadTS, Shown: strings.TrimRight(text[starts[i]:end], "\n")}
		if m := unitHeader.FindStringSubmatch(l.Shown + "\n"); m != nil {
			l.Actor.DisplayName, l.Actor.ID = m[1], m[2]
		} else {
			name, prefix := strings.TrimPrefix(l.Shown, digestStart(w.MessageTS)), ""
			if rest, ok := strings.CutPrefix(name, reactionActorPrefix); ok {
				name, prefix = rest, reactionActorPrefix
			}
			end := ": "
			if w.ThreadTS != "" && w.ThreadTS != w.MessageTS {
				end = " (in thread " + w.ThreadTS + "): "
			}
			name, _, _ = strings.Cut(name, end)
			l.Actor.DisplayName = prefix + name
		}
		l.Actor.IsBot = strings.HasPrefix(l.Actor.DisplayName, reactionActorPrefix) // no other bot's line is ever put together with one
		lines = append(lines, l)
	}
	return lines
}

// splitOlderPosts gives each post of several that an older adapter stored the list of its
// lines. The numbers are those of its journal row.
func (r *inboundRecovery) splitOlderPosts(j *inboundJournal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	older := func(c inboundHandoffCarry) bool { return len(c.PostLines) == 0 && c.ProofKind == "extmsg" }
	if !slices.ContainsFunc(slices.Collect(maps.Values(r.state.HandoffCarry)), older) {
		return
	}
	j.mu.Lock()
	rows, _, _, _ := j.ingestionStateLocked(r.now()) // the observer says it when the journal cannot be read
	j.mu.Unlock()
	for key, c := range r.state.HandoffCarry {
		if windows := ingestionMessageWindows(rows[key]); older(c) && len(windows) > 1 {
			c.PostLines = linesOfPost(c.Inbound.Text, windows)
			r.state.HandoffCarry[key] = c
		}
	}
}

const (
	voicePerson   = "person"
	voiceAgent    = "agent"    // another bot's line, and no person's
	voiceReaction = "reaction" // no line at all
)

// voice says whose post this is. The envelope of a post of several lines names the sender
// of its newest part alone, and that can be a reaction.
func (c inboundHandoffCarry) voice() string {
	voice := voiceReaction
	for _, l := range c.lines() {
		if !l.Actor.IsBot {
			return voicePerson
		}
		if !l.reaction() {
			voice = voiceAgent
		}
	}
	return voice
}

// carriedPart identifies a second copy that was not the post itself: it had only some of
// its lines, or a quotation less.
type carriedPart struct {
	MessageTS     string   `json:"message_ts"`
	ThreadTS      string   `json:"thread_ts,omitempty"`
	PayloadSHA256 string   `json:"payload_sha256"`
	Lines         []string `json:"lines,omitempty"` // the numbers of those that it had
}

// row is the row of the post with this copy in its place.
func (p *carriedPart) row(r inboundJournalRecord) inboundJournalRecord {
	if p != nil {
		r.MessageTS, r.ThreadTS, r.PayloadSHA256 = p.MessageTS, p.ThreadTS, p.PayloadSHA256
	}
	return r
}

// text is the post as the session is given it, without what gc writes around it.
func (c inboundHandoffCarry) text() string {
	if c.ProofKind == "session" && c.DirectBody != "" {
		return c.DirectBody
	}
	return ingestionSanitize(redactInboundMessage(c.Inbound).Text)
}

// lines are those of the post. One alone is on no list.
func (c inboundHandoffCarry) lines() []postedLine {
	if len(c.PostLines) > 0 {
		return c.PostLines
	}
	return []postedLine{{MessageTS: c.MessageTS, ThreadTS: c.ThreadTS, Actor: c.Inbound.Actor, Shown: c.text()}}
}

func numbersOf(lines []postedLine) (numbers []string) {
	for _, l := range lines {
		numbers = append(numbers, l.MessageTS)
	}
	return numbers
}

// copied are the numbers of the lines that the last second copy had.
func (c inboundHandoffCarry) copied() []string {
	if c.Part != nil && len(c.Part.Lines) > 0 {
		return c.Part.Lines
	}
	return numbersOf(c.lines())
}

// lastPart is the last second copy of a post, when it was not the post itself.
func (r *inboundRecovery) lastPart(rec inboundJournalRecord) *carriedPart {
	if r == nil || len(rec.TargetSessions) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.HandoffCarry[ingestionKey(rec, rec.TargetSessions[0])].Part
}

// with is the second copy that has these lines, in the place of those of the post. It has
// the number and the sender of the last one.
func (c inboundHandoffCarry) with(cfg config, lines []postedLine) inboundHandoffCarry {
	last := lines[len(lines)-1]
	switch {
	case len(c.PostLines) > 0:
		c.PostLines, c.MessageTS, c.ThreadTS = lines, last.MessageTS, last.ThreadTS
		c.Inbound.ProviderMessageID, c.Inbound.ReplyToMessageID, c.Inbound.Actor = last.MessageTS, last.ThreadTS, last.Actor
		c.Inbound.Text = textOfLines(cfg, c.Channel, lines)
	case c.ProofKind == "session" && c.DirectBody != "":
		c.DirectBody = last.Shown
	default:
		c.Inbound.Text = last.Shown
	}
	c.Part = &carriedPart{MessageTS: c.MessageTS, ThreadTS: c.ThreadTS, PayloadSHA256: lineDigest(c.text()), Lines: numbersOf(lines)}
	return c
}

// open is what a second copy still has to say. A line that was deleted or answered since is
// not in it, and neither is a quotation that the adapter made of a deleted message. gone
// has the numbers of those. over says why nothing is left to send, "" when something is.
func (c inboundHandoffCarry) open(cfg config, r inboundJournalRecord, gone map[string]bool) (open inboundHandoffCarry, over string) {
	windows := map[string]injectionWindow{}
	for _, w := range ingestionMessageWindows(r) {
		windows[w.MessageTS] = w
	}
	unseen := func(w injectionWindow) bool {
		return len(r.UnseenWindows) == 0 || slices.ContainsFunc(r.UnseenWindows, func(u injectionWindow) bool { return u.MessageTS == w.MessageTS })
	}
	c.Part = nil
	if len(c.PostLines) == 0 {
		deleted, left := c.Inbound.Text == deletedBySenderNotice, 0
		for _, w := range windows {
			if !gone[w.MessageTS] && unseen(w) {
				left++
			}
		}
		switch {
		case len(windows) > 1 && left == 0:
			return c, whyNothingLeft
		case len(windows) > 1 && (deleted || left < len(windows)):
			return c, whyNoCopy // nobody can tell its lines apart
		case deleted:
			return c.with(cfg, c.lines()), "" // the notice goes out in the line's place
		}
	}
	lines, whole := slices.Clone(c.lines()), !c.Shortened
	lines = slices.DeleteFunc(lines, func(l postedLine) bool { return !l.Rider && !unseen(injectionWindow{MessageTS: l.MessageTS}) })
	if len(lines) == 0 {
		return c, whyNothingLeft
	}
	whole = whole && len(lines) == len(c.lines())
	for i, l := range lines {
		lines[i].Shown = l.without(gone, windows[l.MessageTS])
		whole = whole && lines[i].Shown == l.Shown
	}
	if whole {
		return c, ""
	}
	return c.with(cfg, lines), ""
}

// The forms in which a line is shown.
const (
	plainLine   = iota // its text alone, gc puts the rest around it
	digestForm         // digestLine
	minimalForm        // minimalReminder, also inside a reminder for one session
	directForm         // a reminder for one session: by its handle, or a retry in a room
)

func (l postedLine) form() int {
	switch {
	case strings.Contains(l.Shown, "; ts="+l.MessageTS+"]\n"):
		return minimalForm
	case strings.HasPrefix(l.Shown, digestStart(l.MessageTS)):
		return digestForm
	case strings.HasPrefix(l.Shown, "<system-reminder>\n"):
		return directForm
	}
	return plainLine
}

// The messages of a thread that the adapter quotes in front of a reply: as
// formatThreadContextPreamble writes them, and as fitThreadContext cuts them.
const (
	threadQuotes = `(?:\[thread context incomplete[^\n]*\]\n\n)?(?:Thread context: \d+ earlier messages? already delivered\.\n)?Thread context \(\d+ earlier messages?\):\n(?:[^\n]+\n)+\n---\n\n`
	fittedQuote  = `(?:@|\[bot |\[thread context incomplete|Thread context: )[^\n]*\n`
	fittedNotice = `\[\d+ omitted — thread context over budget\]\n`
)

// lineFrame is what the adapter wrote in front of the words of a line's sender: the line's
// header, the anchor of its thread, with the first line of the parent, and the messages of
// the thread before it. It is found by its place, because the sender can type the same.
type lineFrame struct {
	anchor [2]int // of a line without a header
	quotes [2]int // the messages of the thread
	words  int    // where the sender's words begin
}

func (l postedLine) frame(w injectionWindow) (f lineFrame) {
	text, at := l.Shown, 0
	eat := func(pattern string) (span [2]int) {
		if m := regexp.MustCompile(`\A(?:` + pattern + `)`).FindStringIndex(text[at:]); m != nil {
			span = [2]int{at, at + m[1]}
			at += m[1]
		}
		return span
	}
	ts, thread, mark := regexp.QuoteMeta(l.MessageTS), "", lateMarkWords+`\n`
	if l.ThreadTS != l.MessageTS {
		thread = regexp.QuoteMeta(l.ThreadTS)
	}
	anchor := `\[reply in thread ` + thread + `(?:; parent [^\n]*)?\]\n`
	form := l.form()
	eat(`<system-reminder>\n`)
	eat(mark)
	switch {
	case form == minimalForm && thread != "":
		eat(`(?:\[[^\n]*; ts=` + ts + `\]\n(?:` + anchor + `)?)+`) // a retry in this form can have both twice
	case form == minimalForm:
		eat(`(?:\[[^\n]*; ts=` + ts + `\]\n)+`)
	case form == digestForm && thread != "":
		eat(`\[` + ts + `\] [^\n]*? \(in thread ` + thread + `\): `)
	case form == digestForm:
		eat(`\[` + ts + `\] (?:` + reactionActorPrefix + `)?[^\n]*?: `)
	case form == directForm && eat(`Slack address-by-handle: [^\n]*\n\nMessage text:\n`)[1] > 0:
	default:
		if form == directForm {
			eat(`Slack [^\n]* delivery: [^\n]*\n\n`)
		}
		if thread != "" {
			f.anchor = eat(anchor)
		}
	}
	eat(mark)
	switch {
	case thread == "" || form == minimalForm: // it quotes no messages
	case w.Oldest != "":
		f.quotes = eat(threadQuotes)
	case w.Fitted:
		f.quotes = eat(`(?:` + fittedQuote + `)+(?:` + fittedNotice + `)?\n`)
	case !w.Known: // sent anew, or by an older adapter: only what no sender writes
		f.quotes = eat(threadQuotes + `|(?:` + fittedQuote + `)+` + fittedNotice + `\n`)
	}
	eat(mark)
	f.words = at
	return f
}

// shownTarget is the beginning of a message in the adapter's text about a reaction to it.
var shownTarget = regexp.MustCompile(`( at ts (\d+\.\d+)) \("[^\n]*"\)( — (?:ack/approval/emphasis signal|earlier reaction withdrawn); no reply expected)`)

// without is the line as the post shows it, less each quotation that the adapter made of a
// deleted message. What its sender wrote stays as it is. The messages of a thread go all
// together: their numbers are not in the text.
func (l postedLine) without(gone map[string]bool, w injectionWindow) string {
	text := l.Shown
	if len(gone) == 0 {
		return text
	}
	if l.reaction() {
		return shownTarget.ReplaceAllStringFunc(text, func(shown string) string {
			if m := shownTarget.FindStringSubmatch(shown); gone[m[2]] {
				return m[1] + m[3]
			}
			return shown
		})
	}
	f := l.frame(w)
	for ts := range gone {
		if known := w.Oldest != ""; f.quotes[1] > 0 && (!known || compareSlackTS(ts, w.Oldest) >= 0 && compareSlackTS(ts, w.Newest) <= 0) {
			text = text[:f.quotes[0]] + text[f.quotes[1]:]
			break
		}
	}
	if !gone[l.ThreadTS] {
		return text
	}
	if f.anchor[1] > 0 {
		text = text[:f.anchor[0]] + formatThreadReplyAnchor(l.ThreadTS, "", "") + "\n" + text[f.anchor[1]:]
	}
	// In the minimal form the anchor stands behind the line's own header.
	return regexp.MustCompile(`(?m)^(\[[^\n]*; ts=`+regexp.QuoteMeta(l.MessageTS)+`\]\n\[reply in thread `+regexp.QuoteMeta(l.ThreadTS)+`); parent [^\n]*\]$`).ReplaceAllString(text, "$1]")
}

// ownWords is what the sender of the line wrote, with the files.
func (l postedLine) ownWords(w injectionWindow) string {
	text := "\n" + l.Shown[l.frame(w).words:]
	text = text[:postTail.FindStringIndex(text)[0]]
	for _, tail := range map[int][]string{
		minimalForm: {"\nContext: gc slack read --conversation-id "},
		directForm:  {"\n\nReact to this message with writing_hand ", "\n\nReply: gc slack publish-to-channel --conversation-id "},
	}[l.form()] {
		if at := strings.LastIndex(text, tail); at >= 0 {
			return text[:at]
		}
	}
	return text
}

// deletionKept is how long the number of a deleted message stays on record. By default a
// held line goes out for a day at most, and its second copy for two hours more. A message
// that was deleted before a line came is not quoted in it.
const deletionKept = 26 * time.Hour

// deletedLocked are the numbers of a channel's messages that were deleted. The caller holds
// r.mu.
func (r *inboundRecovery) deletedLocked(channel string) map[string]bool {
	gone := map[string]bool{}
	for key := range r.state.Deleted {
		if ts, ok := strings.CutPrefix(key, originKey(channel, "")); ok {
			gone[ts] = true
		}
	}
	return gone
}

func (r *inboundRecovery) deletedIn(channel string) map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deletedLocked(channel)
}
