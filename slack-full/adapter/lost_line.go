package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// gc's "delivered" says that a line's text was typed at the session's pane. The
// session can still show nothing of it (gp-ylvkc). Then the line is lost, or it waits:
// while a turn runs, Claude Code keeps typed lines in a queue. It gives most of them
// to the model during the turn. One that was typed in the turn's first moment it
// keeps until the turn ends, and its queue's record has no text of that one: of 751
// lines in seven days two waited so, 11 and 84 minutes, and none was lost.
//
// So when a line's time is over without its text, a reaction or a reply, the adapter
// looks where the first copy stands:
//
//   - somewhere with its own words: it will be read, and there is no second copy;
//   - nobody can tell: the line is held, for ingestionQueuedWindow at most;
//   - else one second copy goes to that session. It says that it may be a repeat.
//
// A conversation gets one second copy. Every line that is held or given up has the
// reason in its journal row, and in the mail about it.

const (
	// lostLineLook is the pace of the looks for a line whose time is over. Each reads
	// the pane, gc's queue and the end of the conversation's file.
	lostLineLook = 30 * time.Second
	// answeredTextLook is the pace of the looks for the text of a line that its session
	// answered before the adapter saw it there.
	answeredTextLook = time.Minute
)

const (
	whyToolCall     = "it waits for the session's next tool call"
	whyGCQueue      = "it waits in gc's queue for the session"
	whyGCQueued     = "gc said that it queued it for the session, and that it must not be sent again"
	whySessionQueue = "it stands in the session's own input queue, behind the turn that runs"
	whyLedger       = "the ledger of acknowledged delivery sends it"
	whyHoldQueue    = "the hold queue sends it"
	whyNoTranscript = "the session's transcript cannot be read"
	whyNoCopy       = "the adapter no longer has its text"
	whyOtherCopy    = "a second copy of the same message went out for its other form"
	whyItsWords     = "the session has its words, in a text that does not prove the line"
	whyRefused      = "gc did not take a second copy, the adapter tries again"
	whyGivenUp      = "a second copy went out, and the session shows neither"

	// These say that nobody can tell. The line is held until ingestionQueuedWindow is over.
	whyLeaving     = "its conversation is on its way out, the next one gets it"
	whyInputLine   = "a pasted text stands in the session's input line"
	whyQueueUnread = "the session's own input queue cannot be read"
	whyGCUnread    = "gc's queue cannot be read"
)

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
	if r.laneWatches() || now.Before(r.DeliveredAt.Add(ingestionWindowFor(r))) {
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
	// The second copy may not double the words, so where they stand is enough, also in a
	// text that does not prove the line: ingestionMatches is strict about whose text it is.
	// Only letters and digits count, because a paste can lose a space or a sign. A line
	// without any has its id alone.
	words := lettersOnly(stripLateMarks(ingestionSanitize(redactInboundMessage(carry.Inbound).Text)))
	hasThem := func(text string) bool {
		return strings.Contains(text, r.MessageTS) && strings.Contains(lettersOnly(text), words)
	}
	if why = whyItsWords; !givenSince(messages, r, hasThem) {
		why = o.whereFirstCopyIs(ctx, r, session, info, hasThem)
	}
	if o.lost == nil {
		o.lost = map[string]lostLineState{}
	}
	o.lost[key] = lostLineState{next: now.Add(lostLineLook), why: why}
	return why, why == "" && !o.arrivedMeanwhile(ctx, r, session)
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

// whyUnseen says in the mail about unseen lines what is known of each.
func whyUnseen(rows []inboundJournalRecord) string {
	var b strings.Builder
	for _, r := range rows {
		if r.Reason != "" {
			fmt.Fprintf(&b, "\nmessage_ts=%s: %s.", r.MessageTS, r.Reason)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n\nWhat the adapter knows:" + b.String() + "\n"
}

// givenSince reports that the session was given such a text since the hand-off of a line.
func givenSince(messages []json.RawMessage, r inboundJournalRecord, such func(text string) bool) bool {
	return slices.ContainsFunc(messages, func(raw json.RawMessage) bool {
		in, ok := readTranscriptInput(raw)
		return ok && !in.At.Before(earlierIngestionTime(r.StartedAt, r.DeliveredAt).Add(-30*time.Second)) &&
			slices.ContainsFunc(slices.Concat(in.Texts, in.Rendered, in.Hook, in.ToolContext), such)
	})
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
func (o *ingestionObserver) whereFirstCopyIs(ctx context.Context, r inboundJournalRecord, session string, info transcriptConversationInfo, hasThem func(text string) bool) string {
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
	has, readable := o.inSessionQueue(info.convID, hasThem)
	switch {
	case has:
		return whySessionQueue
	case info.endingFor(info.convID):
		unsure = whyLeaving
	case pane != nil && !errors.Is(pane, errPaneUnread) && !errors.Is(pane, errNoInputLine):
		unsure = whyInputLine
	case !readable:
		unsure = whyQueueUnread
	}
	if unsure != "" && o.now().Before(r.DeliveredAt.Add(ingestionQueuedWindow)) {
		return unsure
	}
	return ""
}

// inSessionQueue looks for a line in the records that Claude Code writes of a
// conversation's input queue. gc's transcript leaves them out, the conversation's own
// file has them. A record with the line's words says that the session has the line,
// also after it left the queue. readable is false when there is no record at all: the
// agent is another one, or its files are not here.
func (o *ingestionObserver) inSessionQueue(conversation string, hasThem func(text string) bool) (has, readable bool) {
	for _, entries := range endedConversation(o.cfg.claudeProjectsDir, conversation) {
		for _, raw := range entries {
			if !bytes.Contains(raw, []byte(`"queue-operation"`)) {
				continue
			}
			var e struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(raw, &e) != nil || e.Type != "queue-operation" {
				continue
			}
			readable = true
			has = has || hasThem(ingestionJSONString(e.Content))
		}
	}
	return has, readable
}

// arrivedMeanwhile looks once more, after the look at the queues: what was in none of
// them can have gone from one into the transcript just then.
func (o *ingestionObserver) arrivedMeanwhile(ctx context.Context, r inboundJournalRecord, session string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	messages, err := o.fetch(ctx, session)
	if err != nil || ingestionTranscriptProof(messages, r) != nil {
		return true // the next pass settles it, or looks again
	}
	proof, _, err := o.cfg.inboundJournal.sessionActProof(r)
	return err != nil || proof != nil
}

// answeredText goes on looking for the text of a line that its session answered
// before the adapter saw it there. A line whose row still says text_unseen when its
// time is over never reached the session.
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
