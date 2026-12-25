package main

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

// gc's success for a message says that its text was typed at the session's
// pane. It does not say that a turn was given it (gp-stu6i): Claude keeps typed
// lines in a queue while a turn runs, and loses the queue when the session
// hands off; between two conversations of a seat there is nobody at the pane at
// all, and gc names the seat by a record that outlives them. A person's line is
// therefore on record as typed until the session's transcript shows it:
//
//   - shown: delivered;
//   - the same conversation, and its turn goes on: it waits, and is not typed a
//     second time behind the same turn;
//   - another conversation has begun: it is posted to that one, before newer
//     lines, and says that the reader may have it already;
//   - the conversation read its queue, and the line is not there: posted again.
//
// A company bot's line keeps gc's word, and so does a line for an agent whose
// transcript gc cannot serve.

// companyTypedLook is the pace of the looks for a typed line that is older than
// companyLateLineAge. A handoff must be seen soon.
const companyTypedLook = time.Minute

// companyNoTranscriptAge is how long a session may take to begin its transcript.
const companyNoTranscriptAge = 2 * time.Minute

const companyDetailTyped = "typed_not_read_yet"

// typed reports a line that gc typed and no turn was seen to be given.
func (td TargetDelivery) typed() bool {
	return !td.TypedAt.IsZero() && td.postUnanswered()
}

// takeSuccess records gc's success for a post, and looks for the line at once.
func (g *companyGateway) takeSuccess(r *IngressReceipt, surface string, td *TargetDelivery) {
	td.Status, td.Detail = companyTargetDelivered, ""
	if isPeerKind(td.Kind) || g.assumeRead {
		return
	}
	now := g.now().UTC()
	td.Status, td.Detail, td.TypedAt, td.RefusedAt, td.UpdatedAt = companyTargetPending, companyDetailTyped, now, time.Time{}, now
	if td.PostedAt.IsZero() { // posted by an adapter that did not record it
		td.PostedAt = now
	}
	where, talk, err := g.findLine(r, *td)
	if talk.id != "" {
		td.TypedInto = talk.id
	}
	td.sawPane(talk)
	if where == lineLanded {
		td.endRead()
		return
	}
	td.RetryAt = now.Add(companyFirstLook)
	log.Printf("%s: a line is typed and not read yet receipt=%s session=%s attempts=%d look=%v", surface, r.ID, td.Session, td.Attempts, err)
}

// endRead records that a turn of the session was given the line.
func (td *TargetDelivery) endRead() {
	td.Status, td.Detail, td.NoticeKind, td.RetryAt, td.TypedAt = companyTargetDelivered, "", "delivered", time.Time{}, time.Time{}
}

// toNextConversation makes a line ready for the conversation that followed the
// one it was posted to, once for each. That is no try the session refused to
// read, so it does not count against the cap on attempts.
func (td *TargetDelivery) toNextConversation(next conversation) {
	td.Refusals++
	td.Unsure, td.EarlierSession, td.MayBeInPane = true, true, false
	td.PostedAt, td.RefusedAt, td.TypedAt, td.TypedInto, td.AtSession = time.Time{}, time.Time{}, time.Time{}, next.id, false
}

// conversation names what a transcript belongs to, and says what the pane
// showed. A handoff starts another one under the same session.
type conversation struct {
	id   string
	pane paneSight
	// blank: gc answered, and has no entry at all. Some agents keep no
	// transcript that gc can serve, so nobody can see there what was read.
	blank bool
}

// noTranscriptFor reports a line typed long enough ago to a session without any
// transcript: gc's word is all there is, and it stands.
func (talk conversation) noTranscriptFor(typedAt, now time.Time) bool {
	return talk.blank && !typedAt.IsZero() && now.Sub(typedAt) >= companyNoTranscriptAge
}

type paneSight int

const (
	paneUnread    paneSight = iota // it could not be read, or was not
	paneNoInput                    // no input line: nobody is there, or a dialog covers it
	paneInputLine                  // a live conversation
)

// sawPane keeps what a look at the pane says about a typed line.
func (td *TargetDelivery) sawPane(talk conversation) {
	if talk.pane != paneUnread {
		td.AtSession = talk.pane == paneInputLine
	}
}

func conversationOf(messages []json.RawMessage) conversation {
	for _, raw := range messages {
		var e struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw, &e) == nil && e.SessionID != "" {
			return conversation{id: e.SessionID}
		}
	}
	return conversation{}
}

// inItsQueue reports whether a typed line still stands before newer ones in the
// queue of the conversation it was typed to. When that one is over, the newer
// lines have to wait until the older one was posted again. A transcript that
// names no conversation holds nothing, and one that cannot be read holds
// newer lines for companyLateLineAge at most.
func (g *companyGateway) inItsQueue(r *IngressReceipt, td TargetDelivery) bool {
	if td.TypedInto == "" {
		return true
	}
	city, apiBase, err := g.companyTargetAPI(td)
	if err != nil {
		return true
	}
	now, err := conversationNow(apiBase, city, td.Session)
	if err != nil {
		return g.now().Sub(r.ReceivedAt) >= companyLateLineAge
	}
	return now.id == "" || now.id == td.TypedInto
}

// conversationNow reads which conversation a session is in.
func conversationNow(apiBase, city, session string) (conversation, error) {
	ctx, cancel := context.WithTimeout(context.Background(), companyLookTimeout)
	defer cancel()
	pages, _, err := readTranscriptPages(ctx, apiBase, city, session, func([]json.RawMessage) bool { return true })
	return conversationOf(flattenTranscriptPages(pages)), err
}
