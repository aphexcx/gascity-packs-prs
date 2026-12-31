package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// gc's "delivered" says that a line's text was typed at the session's pane. The
// session can still show nothing of it (gp-ylvkc). Then the line is lost, or it waits:
// while a turn runs, Claude Code keeps typed lines in a queue. It gives most of them
// to the model during the turn. One that was typed in the turn's first moment it
// keeps until the turn ends, and its queue's record has no text of that one: of 751
// lines in seven days two waited so, 11 and 84 minutes, and one had no input with its
// number within two hours.
//
// So when a line's time is over without its text, a reaction or a reply, the adapter
// looks where the first copy stands:
//
//   - somewhere with its own words: there is no second copy for as long as it stands
//     there, and the adapter has no bound of its own for that;
//   - nobody can tell: the line is held, for ingestionQueuedWindow at most;
//   - else one second copy goes to that session. It says that it may be a repeat.
//
// A conversation gets one second copy, of a post that holds a person's line. Every line
// that is held or given up has the reason in its journal row, and in the mail about it.

const (
	// lostLineLook is the pace of the looks for a line whose time is over. Each reads
	// the pane, gc's queue and the end of the conversation's file.
	lostLineLook = 30 * time.Second
	// answeredTextLook is the pace of the looks for the text of a line that its session
	// answered before the adapter saw it there.
	answeredTextLook = time.Minute
	// lastCopyAge is the age from which a line gets no copy any more. The adapter looks
	// for proof of a line for ingestionLateWindow, and a copy needs its time to be read.
	lastCopyAge = ingestionLateWindow - ingestionWindow
	// fewWords is the number of letters and digits that tells a line from another text.
	fewWords = 12
)

const (
	whyToolCall     = "it waits for the session's next tool call"
	whyGCQueue      = "it waits in gc's queue for the session"
	whyGCQueued     = "gc said that it queued it for the session, and that it must not be sent again"
	whySessionQueue = "it stands in the session's own input queue, behind the turn that runs"
	whyLedger       = "the ledger of acknowledged delivery sends it"
	whyHoldQueue    = "the hold queue sends it"
	whyNoTranscript = "the session's transcript cannot be read"
	whyRefused      = "gc did not take a second copy, the adapter tries again"
	whyNoRecord     = "the adapter could not write down that it sends a second copy, so it sent none and tries again"

	// After these no second copy goes out (lastWord).
	whyGivenUp     = "a second copy went out, and the session shows neither"
	whyNotKnown    = "the adapter stopped while it sent a second copy, nobody knows whether that one went out, and the session shows none"
	whyTooOld      = "it is given up for its age, the adapter sends no copy of a line that is almost two hours old"
	whyNothingLeft = "every line of its post was answered or deleted since"
	whyNoPerson    = "the post holds no person's line, so no second copy goes out"
	whyNoCopy      = "the adapter no longer has its text"
	whyOtherCopy   = "a second copy of the same message went out for its other form"
	whyItsWords    = "the session has its words, in a text that does not prove the line"

	// These say that nobody can tell. The line is held until ingestionQueuedWindow is over.
	whyLeaving     = "its conversation is on its way out, the next one gets it"
	whyInputLine   = "a pasted text stands in the session's input line"
	whyQueueUnread = "the session's own input queue cannot be read"
	whyGCUnread    = "gc's queue cannot be read"
	whyFewWords    = "the line has too few words to tell it from another text in the session that names it"
)

// lastWord reports a reason after which the adapter sends no second copy of a line.
func lastWord(why string) bool {
	switch why {
	case whyGivenUp, whyNotKnown, whyTooOld, whyNothingLeft, whyNoPerson, whyNoCopy, whyOtherCopy, whyItsWords:
		return true
	}
	return false
}

// owesLastWord reports a line whose mail said why it was held, and whose end nobody was
// told. Where the session has the words or nothing is left of the post, no line is given up,
// and the hold queue and the ledger tell about theirs.
func (r inboundJournalRecord) owesLastWord() bool {
	switch r.Reason {
	case "", whyItsWords, whyNothingLeft, whyHoldQueue, whyLedger:
		return false
	}
	return !r.LastWordTold
}

// mailNamedSession reports a mail about this session. A message is mailed once for its
// receipt, and that mail can have named another session of the room alone.
func (r inboundJournalRecord) mailNamedSession() bool {
	return slices.ContainsFunc(r.AlertCoverage, func(c ingestionAlertCoverage) bool { return c.Session == r.TargetSessions[0] })
}

// handedOff is the hour from which a line has its time to be read.
func (r inboundJournalRecord) handedOff() time.Time {
	if r.TypedAt.After(r.DeliveredAt) {
		return r.TypedAt
	}
	return r.DeliveredAt
}

func (r inboundJournalRecord) tooOld(now time.Time) bool {
	return !now.Before(r.DeliveredAt.Add(lastCopyAge))
}

// lostLineState is what the observer keeps between two looks at a line.
type lostLineState struct {
	next time.Time
	why  string
}

// mayBeLost decides about a line whose conversation is the one that was given the first
// copy: send says that a second one goes there now. Without it, why says what keeps the
// line, "" when it is not time to say anything.
func (o *ingestionObserver) mayBeLost(ctx context.Context, r inboundJournalRecord, carry inboundHandoffCarry, session string, info transcriptConversationInfo, messages []json.RawMessage) (why string, send bool) {
	key, now := ingestionKey(r, r.TargetSessions[0]), o.now()
	if r.laneWatches() || now.Before(r.handedOff().Add(ingestionWindowFor(r))) {
		return "", false
	}
	if o.cfg.inboundRecovery.sends(r.Channel, r.MessageTS, session) {
		return whyHoldQueue, false
	}
	if o.cfg.inboundRecovery.sentOtherwise(r, info.convID) {
		return whyOtherCopy, false
	}
	if last := o.lost[key]; now.Before(last.next) {
		return last.why, false
	}
	line := wordsOfLine(r, carry)
	given, named := line.givenIn(messages)
	if why = whyItsWords; !given {
		why = o.whereFirstCopyIs(ctx, r, session, info, line, named, sessionIdle(messages, now))
	}
	if o.lost == nil {
		o.lost = map[string]lostLineState{}
	}
	o.lost[key] = lostLineState{next: now.Add(lostLineLook), why: why}
	return why, why == "" && !o.arrivedMeanwhile(ctx, r, session, line)
}

// lineWords finds one line in the texts of its session. The second copy may not double
// the words, so where they stand is enough, also in a text that does not prove the line:
// ingestionMatches is strict about whose text it is. Only letters and digits count,
// because a paste can lose a space or a sign. The line's number, the marks of a late copy
// and what the adapter and gc write around every line are not its words.
type lineWords struct {
	rows  []inboundJournalRecord // of the post, and of the part of it that is looked for
	since time.Time              // the hand-off
	words []string               // of each line of the post
	few   bool
}

func wordsOfLine(r inboundJournalRecord, carry inboundHandoffCarry) lineWords {
	l := lineWords{rows: []inboundJournalRecord{r, carry.Part.row(r)}, since: earlierIngestionTime(r.StartedAt, r.DeliveredAt).Add(-30 * time.Second)}
	texts := []string{redactInboundMessage(carry.Inbound).Text}
	if len(carry.PostLines) > 0 {
		texts = nil
		for _, line := range carry.PostLines {
			texts = append(texts, line.Shown)
		}
	}
	count := 0
	for _, text := range texts {
		words := writtenWords(ingestionSanitize(text))
		l.words, count = append(l.words, words), count+utf8.RuneCountInString(words)
	}
	l.few = count < fewWords
	return l
}

// in reports that a text has the line. named says that it can have it: the text names a
// line of so few words that only a proof tells it from what somebody else wrote.
func (l lineWords) in(text string) (has, named bool) {
	if !strings.Contains(text, l.rows[len(l.rows)-1].MessageTS) {
		return false, false
	}
	if l.few {
		has = slices.ContainsFunc(l.rows, func(r inboundJournalRecord) bool {
			return ingestionMatchesQueued(text, r) || ingestionMatchesDeferred(text, r)
		})
		return has, !has
	}
	written := writtenWords(text)
	return !slices.ContainsFunc(l.words, func(words string) bool { return !strings.Contains(written, words) }), false
}

// givenIn looks for the line in what the session was given since the hand-off.
func (l lineWords) givenIn(messages []json.RawMessage) (has, named bool) {
	for _, raw := range messages {
		in, ok := readTranscriptInput(raw)
		if !ok || in.At.Before(l.since) {
			continue
		}
		for _, text := range slices.Concat(in.Texts, in.Rendered, in.Hook, in.ToolContext) {
			is, may := l.in(text)
			has, named = has || is, named || may
		}
	}
	return has, named
}

// reminderFrame matches what stands around a line and is not somebody's text: gc's two
// envelopes and its queue block, the forms by handle and for one session, and the headers
// of a line and of a post of several.
var reminderFrame = regexp.MustCompile(`(?m)</?system-reminder>|^(?:` + strings.Join([]string{
	`(?:New message in shared conversation \S+|[A-Z]\w* \S+):$`,
	`(?:Message id: |ts=)\d+\.\d+(?: \((?:in thread |thread=)\d+\.\d+\))?$`,
	`You have (?:a|\d+) deferred reminders? that (?:was|were) queued until a safe boundary:$`,
	`Handle them after this turn\.$`,
	`- \[[^\]\n]*\] ?$`,
	`- [^\n]*? \((?:human|agent)\): `,
	`\[[^\n]*; ts=\d+\.\d+\]$`,
	`\[\d+ messages in [^\n]*\]$`,
	`\[\d+\.\d+\] [^\n]*?: `,
	`Message text:$`,
	`(?:Slack address-by-handle: |Slack \S+ delivery: |React to this message with |To reply in |This bypasses your local |Reply: |reply-to |Context: gc slack read | +gc slack | +--)[^\n]*$`,
}, "|") + `)`)

var slackNumber = regexp.MustCompile(`\d{10}\.\d{6}`)

// writtenWords are the letters and digits of a text that somebody wrote.
func writtenWords(text string) string {
	return lettersOnly(slackNumber.ReplaceAllString(stripLateMarks(reminderFrame.ReplaceAllString(text, "")), ""))
}

// sentOtherwise reports that a conversation got a second copy of the same message for
// another of its rows: one message can go to a session as the room's line and by its
// handle.
func (r *inboundRecovery) sentOtherwise(rec inboundJournalRecord, conversation string) bool {
	own := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, c := range r.state.HandoffCarry {
		if key != own && c.Channel == rec.Channel && c.MessageTS == rec.MessageTS && c.TargetSession == rec.TargetSessions[0] && c.RedeliveredConvID == conversation {
			return true
		}
	}
	return false
}

// notTaken reports that gc said it did not type a copy, or was not there.
func notTaken(receipt deliveryReceipt, err error, gated bool) bool {
	var refused *inboundPostError
	return neverSent(err) || errors.As(err, &refused) ||
		err == nil && receipt.verdict(gated) == receiptUnconfirmed && !receipt.partlyLanded()
}

// unseenReason is what is known of the lines of one post in one session.
type unseenReason struct {
	messages, session, why string
	handedOff              time.Time
}

func reasonsOf(r inboundJournalRecord) []unseenReason {
	if r.Reasons != nil || r.Reason == "" {
		return r.Reasons
	}
	var messages []string
	for _, w := range ingestionAlertWindows(r) {
		messages = append(messages, w.MessageTS)
	}
	return []unseenReason{{messages: strings.Join(messages, " and "), session: cmp.Or(r.CanonicalSessionID, r.TargetSessions[0]), why: r.Reason, handedOff: r.handedOff()}}
}

// reasonsRoom is what a mail keeps free of its budget, to say how many reasons are not in it.
const reasonsRoom = 1 << 10

// whyUnseen says in the mail about unseen lines what is known of each, in room bytes.
func whyUnseen(rows []inboundJournalRecord, room int) string {
	var reasons []unseenReason
	for _, r := range rows {
		reasons = append(reasons, reasonsOf(r)...)
	}
	if len(reasons) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nWhat the adapter knows:")
	for i, r := range reasons {
		line := fmt.Sprintf("\nmessage_ts=%s in session %s, handed off at %s: %s.", r.messages, r.session, r.handedOff.UTC().Format(time.RFC3339), r.why)
		leftOut := fmt.Sprintf("\n%d more reasons do not fit into this mail. Each stands as \"reason\" on its line's row in the inbound journal.", len(reasons)-i)
		if b.Len()+len(line)+len(leftOut)+1 > room {
			b.WriteString(leftOut)
			break
		}
		b.WriteString(line)
	}
	return b.String() + "\n"
}

func lettersOnly(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, text)
}

// matchesRow recognizes the line of a journal row in a text that waits for a session.
func matchesRow(r inboundJournalRecord) lineMatch {
	never := func(string) bool { return false }
	return lineMatch{begins: never, anywhere: never, own: func(reminder string, _ bool) (is, may bool) {
		return ingestionMatches(reminderOpen+reminder, r), false
	}}
}

// whereFirstCopyIs says why no second copy of a line goes to its session now, "" when
// one does. A line moves from gc's messages for a tool call to gc's queue, from there
// to the session and into its transcript, never back. It is looked for in that order.
// named says that a text in the transcript can be the line, and idle that no turn runs.
func (o *ingestionObserver) whereFirstCopyIs(ctx context.Context, r inboundJournalRecord, session string, info transcriptConversationInfo, line lineWords, named, idle bool) string {
	match, unsure := matchesRow(r), ""
	if sessions, err := sessionsBeforeToolCall(o.cfg.cityPath, match); err != nil {
		unsure = whyGCUnread
	} else if slices.Contains(sessions, session) || slices.Contains(sessions, r.TargetSessions[0]) {
		return whyToolCall
	}
	if waits, err := lineInGCQueue(o.cfg.cityPath, match, session, r.TargetSessions[0]); err != nil {
		unsure = whyGCUnread
	} else if waits {
		return whyGCQueue
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pane := inputLineClear(ctx, o.cfg.gcAPIBase, o.cfg.cityName, session)
	waits, queueNames, readable := o.inSessionQueue(info.convID, line)
	switch {
	case waits && !idle: // a session at rest has given its queue out, and the record is of one that is gone
		return whySessionQueue
	case info.endingFor(info.convID):
		unsure = whyLeaving
	case pane != nil && !errors.Is(pane, errPaneUnread) && !errors.Is(pane, errNoInputLine):
		unsure = whyInputLine
	case !readable:
		unsure = whyQueueUnread
	case named || queueNames:
		unsure = whyFewWords
	}
	if unsure != "" && o.now().Before(r.handedOff().Add(ingestionQueuedWindow)) {
		return unsure
	}
	return ""
}

// sessionIdle reports that the last turn of a session ended and none began since. Claude
// Code gives its queue out when a turn ends: in 512 measured waits no line stood in the
// queue of a session at rest.
func sessionIdle(messages []json.RawMessage, now time.Time) bool {
	var ended time.Time
	for _, raw := range messages {
		var e struct {
			Type        string    `json:"type"`
			Timestamp   time.Time `json:"timestamp"`
			IsSidechain bool      `json:"isSidechain"`
			Message     struct {
				StopReason string `json:"stop_reason"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &e) != nil || e.IsSidechain || e.Type != "user" && e.Type != "assistant" {
			continue
		}
		if ended = (time.Time{}); e.Message.StopReason == "end_turn" || e.Message.StopReason == "stop_sequence" {
			ended = e.Timestamp
		}
	}
	return !ended.IsZero() && now.Sub(ended) >= companyTurnEndGrace
}

// inSessionQueue looks for a line in the records that Claude Code writes of a
// conversation's input queue. gc's transcript leaves them out, the conversation's own
// file has them. A line waits from its "enqueue", since the hand-off, to its "remove". A
// "dequeue" does not say what it took, so after one the line waits until the queue is
// empty. named says that an entry can be the line. readable is false when there is no
// record at all: the agent is another one, or its files are not here.
func (o *ingestionObserver) inSessionQueue(conversation string, line lineWords) (waits, named, readable bool) {
	for _, entries := range endedConversation(o.cfg.claudeProjectsDir, conversation) {
		copies, all, size := 0, 0, 0
		for _, raw := range entries {
			size += len(raw)
			if !bytes.Contains(raw, []byte(`"queue-operation"`)) {
				continue
			}
			var e struct {
				Type      string          `json:"type"`
				Operation string          `json:"operation"`
				Timestamp time.Time       `json:"timestamp"`
				Content   json.RawMessage `json:"content"`
			}
			if json.Unmarshal(raw, &e) != nil || e.Type != "queue-operation" {
				continue
			}
			readable = true
			has, may := false, false
			if !e.Timestamp.Before(line.since) {
				has, may = line.in(ingestionJSONString(e.Content))
			}
			named = named || may
			change := map[string]int{"enqueue": 1, "dequeue": -1, "remove": -1}[e.Operation]
			if all += change; has {
				copies += change
			}
		}
		// The beginning of a file over the limit is missing, and with it entries that wait.
		empty := all <= 0 && size < ingestionReadLimit/2
		waits = waits || copies > 0 && !empty
	}
	return waits, named, readable
}

// arrivedMeanwhile looks once more, after the look at the queues: what was in none of
// them can have gone from one into the transcript just then.
func (o *ingestionObserver) arrivedMeanwhile(ctx context.Context, r inboundJournalRecord, session string, line lineWords) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	messages, err := o.fetch(ctx, session)
	if err != nil || ingestionTranscriptProof(messages, r) != nil {
		return true // the next pass settles it, or looks again
	}
	if has, _ := line.givenIn(messages); has {
		return true
	}
	proof, missing, err := o.cfg.inboundJournal.sessionActProof(r)
	return err != nil || proof != nil || len(missing) < len(r.UnseenWindows)
}

// answeredText goes on looking for the text of a line that its session answered
// before the adapter saw it there. A line whose row still says text_unseen when its
// time is over had no text that the adapter found in its session.
func (o *ingestionObserver) answeredText(r inboundJournalRecord, messages []json.RawMessage, present string) error {
	look := r
	look.ProofKind = r.TextUnseen
	proof := ingestionTranscriptProof(messages, look)
	ended := r.Conversation
	if present != "" {
		r.Conversation = present
	}
	if proof == nil && ended != r.Conversation {
		// The session handed off since the last look, and can have read it before.
		for _, entries := range endedConversation(o.cfg.claudeProjectsDir, ended) {
			for _, raw := range entries {
				if proof == nil {
					proof = ingestionProof(raw, look)
				}
			}
		}
	}
	if proof != nil {
		r.TextUnseen, r.Evidence = "", proof
	} else if ended == r.Conversation {
		return nil
	}
	return o.cfg.inboundJournal.append(r)
}

// tellLastWord sends one more mail about each line that was mailed as held and is given up
// now, one for each post. The key of the mail makes gc drop a repeat, after a stop between
// the mail and the row that says that it went out.
func (o *ingestionObserver) tellLastWord(ctx context.Context, rows []inboundJournalRecord) error {
	if o.now().Before(o.tellAgainAt) {
		return nil
	}
	posts := map[string][]inboundJournalRecord{}
	for _, r := range rows {
		posts[ingestionKey(r, "")] = append(posts[ingestionKey(r, "")], r)
	}
	for _, key := range slices.Sorted(maps.Keys(posts)) {
		lines, id := posts[key], key
		for i := range lines {
			lines[i].SecondMail = true
			id += "\x00" + lines[i].TargetSessions[0]
		}
		for i := range lines {
			lines[i].MailKey = "slack-given-up:" + lines[i].Channel + ":" + lines[i].MessageTS + ":" + ingestionDigest(id)[:16]
		}
		if err := o.notify(ctx, ingestionAlertRows(lines)); err != nil {
			o.tellAgainAt = o.now().Add(time.Minute)
			return fmt.Errorf("mail about a line that is given up: %w", err)
		}
		for _, r := range lines {
			r.LastWordTold = true
			if err := o.cfg.inboundJournal.append(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// gaveItOnce reports that the ledger of acknowledged delivery posted its line once, to
// the present start of its target, and owes that one nothing. A copy that it gave again
// is already the second one.
func (m *ackedDeliveryManager) gaveItOnce(row inboundJournalRecord) (given bool) {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.state.Entries {
		if e.Channel != row.Channel || e.MessageTS != row.MessageTS || e.State == "acked" {
			continue
		}
		tr := m.findTrackLocked(e.TargetSession)
		if tr == nil || e.Left != nil || len(e.Attempts) != 1 || e.Attempts[0].Again || !e.given(tr.EffectiveKey) {
			return false
		}
		given = true
	}
	return given
}

// sends reports that the hold loop still has a copy of a line to post to a session, or
// waits for gc's word on one.
func (r *inboundRecovery) sends(channel, ts, session string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := originKey(channel, ts)
	for _, key := range []string{key, key + "|alias:" + session} {
		if e, ok := r.state.Entries[key]; ok && !e.inactive() && e.DeadLetteredAt.IsZero() {
			return true
		}
	}
	return false
}
