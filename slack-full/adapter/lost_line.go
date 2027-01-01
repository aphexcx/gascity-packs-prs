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
	whyQueueCut    = "the beginning of the session's own input queue cannot be read, its conversation is too long"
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
// copy: send says that a second one goes there now, with what is left of the post. Each line
// is judged alone. One that the session was given is not in the copy, and one that is
// nowhere brings it on. A line beside it that only waits goes along: a conversation gets one
// second copy, and a line twice is better than one never. Without send, why says what keeps
// the post, "" when it is not time to say anything. first is the post as it went out.
func (o *ingestionObserver) mayBeLost(ctx context.Context, r inboundJournalRecord, first, owed inboundHandoffCarry, session string, info transcriptConversationInfo, messages []json.RawMessage) (left inboundHandoffCarry, why string, send bool) {
	key, now := ingestionKey(r, r.TargetSessions[0]), o.now()
	if r.laneWatches() || now.Before(r.handedOff().Add(ingestionWindowFor(r))) {
		return owed, "", false
	}
	if o.cfg.inboundRecovery.sends(r.Channel, r.MessageTS, session) {
		return owed, whyHoldQueue, false
	}
	if last := o.lost[key]; now.Before(last.next) {
		return owed, last.why, false
	}
	if o.lost == nil {
		o.lost = map[string]lostLineState{}
	}
	defer func() { o.lost[key] = lostLineState{next: now.Add(lostLineLook), why: why} }()

	copied := o.cfg.inboundRecovery.sentOtherwise(r, info.convID)
	open := slices.DeleteFunc(slices.Clone(owed.lines()), func(l postedLine) bool { return copied[l.MessageTS] })
	if !slices.ContainsFunc(open, postedLine.person) {
		return owed, whyOtherCopy, false
	}
	looks := looksFor(r, first, owed)
	since := earlierIngestionTime(r.StartedAt, r.DeliveredAt).Add(-30 * time.Second)
	given, named := givenIn(messages, looks, since)
	open = slices.DeleteFunc(open, func(l postedLine) bool { return given[l.MessageTS] })
	if !slices.ContainsFunc(open, postedLine.person) {
		return owed, whyItsWords, false
	}
	maps.DeleteFunc(looks, func(ts string, _ shownLine) bool {
		return !slices.ContainsFunc(open, func(l postedLine) bool { return l.MessageTS == ts && l.person() })
	})
	if why = o.whereFirstCopyIs(ctx, r, session, info, looks, named, sessionIdle(messages, now)); why != "" || o.arrivedMeanwhile(ctx, r, session, looks, since) {
		return owed, why, false
	}
	if len(open) < len(owed.lines()) {
		owed = owed.with(o.cfg, open)
	}
	return owed, "", true
}

// person reports a line that a person wrote.
func (l postedLine) person() bool { return !l.Actor.IsBot }

// shownLine finds one line in a text of its session. The second copy may not double the
// words, so where they stand is enough, also in a text that does not prove the line:
// ingestionMatches is strict about whose text it is. Two things say that a text has it:
//
//   - the line as the post shows it, with every sign and the number that the adapter or gc
//     put to it, but without regard to blanks, line breaks and the marks of a late copy;
//   - the line's number, where it is no other line's thread, target or reply, together with
//     what its sender wrote. Only letters and digits count there, because a paste can lose a
//     space or a sign. A line of fewer than fewWords cannot be told so.
type shownLine struct {
	ts     string
	shown  []string       // as the post shows it, and as a second copy does
	words  string         // what its sender wrote, "" when that is too little to tell it by
	others *regexp.Regexp // its number as another line's reminder has it
}

func looksFor(r inboundJournalRecord, posts ...inboundHandoffCarry) map[string]shownLine {
	windows := map[string]injectionWindow{}
	for _, w := range ingestionMessageWindows(r) {
		windows[w.MessageTS] = w
	}
	looks := map[string]shownLine{}
	for _, post := range posts {
		for _, l := range post.lines() {
			look, seen := looks[l.MessageTS]
			if !seen {
				look = shownLine{ts: l.MessageTS, words: lettersOnly(l.ownWords(windows[l.MessageTS])),
					others: regexp.MustCompile(`(?:in thread|thread=|reply-to|--thread-ts|at ts)\s*` + regexp.QuoteMeta(l.MessageTS))}
				if countWords(look.words) < fewWords {
					look.words = ""
				}
			}
			own := l.Shown
			if len(post.PostLines) > 0 {
				own = ingestionSanitize(own) // as gc does with the post
			}
			if own = withoutBlanks(own); l.form() != plainLine {
				look.shown = append(look.shown, own)
			} else { // gc puts the number behind it
				for _, env := range extmsgEnvelopes {
					look.shown = append(look.shown, own+withoutBlanks(env.footer(l.MessageTS, "")))
				}
			}
			looks[l.MessageTS] = look
		}
	}
	return looks
}

// in reports that a text has the line. named says that it can have it: the text has the
// number of a line of so few words that nobody can tell.
func (l shownLine) in(text string) (has, named bool) {
	if !strings.Contains(text, l.ts) {
		return false, false
	}
	solid := withoutBlanks(text)
	if slices.ContainsFunc(l.shown, func(shown string) bool { return strings.Contains(solid, shown) }) {
		return true, false
	}
	if l.words == "" {
		return false, true
	}
	return strings.Contains(l.others.ReplaceAllString(text, ""), l.ts) && hasWords(lettersOnly(text), l.words), false
}

// givenIn looks for lines in what the session was given since then.
func givenIn(messages []json.RawMessage, looks map[string]shownLine, since time.Time) (has, named map[string]bool) {
	has, named = map[string]bool{}, map[string]bool{}
	for _, raw := range messages {
		in, ok := readTranscriptInput(raw)
		if !ok || in.At.Before(since) {
			continue
		}
		for _, text := range slices.Concat(in.Texts, in.Rendered, in.Hook, in.ToolContext) {
			for ts, look := range looks {
				is, may := look.in(text)
				has[ts], named[ts] = has[ts] || is, named[ts] || may
			}
		}
	}
	return has, named
}

// anyMark matches the mark of a late copy anywhere, also where a paste lost its blanks.
var anyMark = regexp.MustCompile(strings.NewReplacer(" ", `\s*`, `\S+`, `[\dTZ:+-]+`).Replace(lateMarkWords))

// withoutBlanks is a text with every sign, but no blanks, marks and reminder tags.
func withoutBlanks(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.NewReplacer("<system-reminder>", "", "</system-reminder>", "").Replace(anyMark.ReplaceAllString(text, " ")))
}

// lettersOnly are the letters and digits of a text, without the marks of a late copy. A
// point stands between two numbers, so that they do not become one.
func lettersOnly(text string) string {
	var b strings.Builder
	last, apart := ' ', false
	for _, r := range anyMark.ReplaceAllString(text, " ") {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			apart = true
			continue
		}
		if apart && unicode.IsDigit(last) && unicode.IsDigit(r) {
			b.WriteByte('.')
		}
		b.WriteRune(r)
		last, apart = r, false
	}
	return b.String()
}

func countWords(words string) int {
	return utf8.RuneCountInString(words) - strings.Count(words, ".")
}

// hasWords reports that a text has a line's words, and that a number at their beginning or
// their end does not go on in it. Both are as lettersOnly makes them.
func hasWords(text, words string) bool {
	number := func(r rune) bool { return unicode.IsDigit(r) || r == '.' }
	first, _ := utf8.DecodeRuneInString(words)
	last, _ := utf8.DecodeLastRuneInString(words)
	for from := 0; ; {
		at := strings.Index(text[from:], words)
		if at < 0 {
			return false
		}
		at += from
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[at+len(words):])
		if !(number(first) && number(before)) && !(number(last) && number(after)) {
			return true
		}
		from = at + 1
	}
}

// sentOtherwise are the numbers of the lines of a post that a conversation got a second copy
// of for another row: one message can go to a session as the room's line and by its handle.
func (r *inboundRecovery) sentOtherwise(rec inboundJournalRecord, conversation string) map[string]bool {
	own, copied := ingestionKey(rec, rec.TargetSessions[0]), map[string]bool{}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, c := range r.state.HandoffCarry {
		if key != own && c.Channel == rec.Channel && c.TargetSession == rec.TargetSessions[0] && c.RedeliveredConvID == conversation {
			for _, ts := range c.copied() {
				copied[ts] = true
			}
		}
	}
	return copied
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

// matchesRow recognizes the line of a journal row in a text that waits for a session.
func matchesRow(r inboundJournalRecord) lineMatch {
	never := func(string) bool { return false }
	return lineMatch{begins: never, anywhere: never, own: func(reminder string, _ bool) (is, may bool) {
		return ingestionMatches(reminderOpen+reminder, r), false
	}}
}

// whereFirstCopyIs says why no second copy of a post goes to its session now, "" when
// one does. A line moves from gc's messages for a tool call to gc's queue, from there
// to the session and into its transcript, never back. It is looked for in that order.
// looks are for the lines that the session was not given. named are those that a text in the
// transcript can have, and idle says that no turn runs.
func (o *ingestionObserver) whereFirstCopyIs(ctx context.Context, r inboundJournalRecord, session string, info transcriptConversationInfo, looks map[string]shownLine, named map[string]bool, idle bool) string {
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
	began := r.PostBeganAt.Truncate(time.Millisecond) // the records have no more
	if began.IsZero() {
		began = earlierIngestionTime(r.StartedAt, r.DeliveredAt).Add(-30 * time.Second) // of an older adapter
	}
	queue := o.inSessionQueue(info.convID, looks, began)
	waiting, unclear := 0, 0
	for ts := range looks {
		switch {
		case queue.waits[ts] && !idle: // a session at rest has given its queue out, and the record is of one that is gone
			waiting++
		case named[ts] || queue.named[ts]:
			unclear++
		}
	}
	switch {
	case waiting == len(looks):
		return whySessionQueue
	case info.endingFor(info.convID):
		unsure = whyLeaving
	case pane != nil && !errors.Is(pane, errPaneUnread) && !errors.Is(pane, errNoInputLine):
		unsure = whyInputLine
	case !queue.readable:
		unsure = whyQueueUnread
	case queue.cut && !idle:
		unsure = whyQueueCut
	case waiting+unclear == len(looks):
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

// queueLook is what the records of a conversation's input queue say of the lines of a post.
type queueLook struct {
	waits, named map[string]bool // named: an entry can be the line
	readable     bool            // there is a record at all: else the agent is another one, or its files are not here
	cut          bool            // the beginning is missing, and nobody can tell what waits
}

// inSessionQueue looks for lines in the records that Claude Code writes of a
// conversation's input queue. gc's transcript leaves them out, the conversation's own
// file has them. A line waits from its "enqueue", since the adapter began its post, to its
// "remove". A "dequeue" does not say what it took, so after one the line waits until the
// queue is empty. Only a file that is read from its beginning tells when that was.
func (o *ingestionObserver) inSessionQueue(conversation string, looks map[string]shownLine, began time.Time) queueLook {
	look := queueLook{waits: map[string]bool{}, named: map[string]bool{}}
	for _, kept := range keptConversations(o.cfg.claudeProjectsDir, conversation) {
		copies, all := map[string]int{}, 0
		var begins time.Time // of what was read
		for _, raw := range kept.entries {
			if begins.IsZero() {
				var e struct {
					Timestamp time.Time `json:"timestamp"`
				}
				_ = json.Unmarshal(raw, &e)
				begins = e.Timestamp
			}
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
			look.readable = true
			change := map[string]int{"enqueue": 1, "dequeue": -1, "remove": -1}[e.Operation]
			all = max(0, all+change)
			if text := ingestionJSONString(e.Content); text != "" && !e.Timestamp.Before(began) {
				for ts, l := range looks {
					has, may := l.in(text)
					look.named[ts] = look.named[ts] || may
					if has {
						copies[ts] = max(0, copies[ts]+change)
					}
				}
			}
			if all == 0 && kept.whole {
				clear(copies)
			}
		}
		stands := false
		for ts, n := range copies {
			stands = stands || n > 0
			look.waits[ts] = look.waits[ts] || n > 0 && kept.whole
		}
		look.cut = look.cut || !kept.whole && (stands || begins.After(began))
	}
	return look
}

// arrivedMeanwhile looks once more, after the look at the queues: what was in none of
// them can have gone from one into the transcript just then.
func (o *ingestionObserver) arrivedMeanwhile(ctx context.Context, r inboundJournalRecord, session string, looks map[string]shownLine, since time.Time) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	messages, err := o.fetch(ctx, session)
	if err != nil || ingestionTranscriptProof(messages, r) != nil {
		return true // the next pass settles it, or looks again
	}
	if has, _ := givenIn(messages, looks, since); slices.Contains(slices.Collect(maps.Values(has)), true) {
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
