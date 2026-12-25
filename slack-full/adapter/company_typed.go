package main

import (
	"cmp"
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
//   - gc's success meant that it put the line into its own queue, and it missed a
//     turn's end or a new conversation: posted past that queue, once for each
//     conversation;
//   - the conversation read its queue, and the line is not there: posted again,
//     but only when the transcript went on since it was typed. One that did not
//     proves nothing.
//
// A company bot's line keeps gc's word, and so does a line for an agent other than
// Claude Code and Codex whose transcript gc cannot serve.

// companyTypedLook is the pace of the looks for a typed line that is older than
// companyLateLineAge. A handoff must be seen soon.
const companyTypedLook = time.Minute

// companyNoTranscriptAge is how long a session may take to begin its transcript.
const companyNoTranscriptAge = 2 * time.Minute

const (
	companyDetailTyped = "typed_not_read_yet"
	// companyDetailSilent: the transcript has no entry since the line was typed.
	companyDetailSilent = "typed_and_the_transcript_is_silent"
	// companyDetailQueued: gc put the line into its own queue and said yes.
	companyDetailQueued = "waits_in_gcs_queue"
)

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
	td.saw(talk)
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
// read, so it does not count against the cap on attempts. The line can wait
// through that conversation too, so only its next post says where it stands.
// When gc refuses that post, the line is looked for first where a look can show
// that it is absent. Elsewhere the look would never let it go again.
func (td *TargetDelivery) toNextConversation(next conversation) {
	td.Refusals++
	td.Unsure, td.EarlierSession, td.MayBeInPane = !next.blind, true, false
	td.forgetPost()
	td.PastQueue = next.pastQueue(td.PastQueue)
}

// pastQueue names the conversation whose post goes past gc's queue: this one
// when gc still has a copy there, and else the one that had such a post before.
func (talk conversation) pastQueue(before string) string {
	if talk.queued && talk.id != "" {
		return talk.id
	}
	return before
}

// oldCopy does the same for a typed line that had a post past gc's queue before:
// what still stands there is the older copy, and the conversation that the line
// was typed to has had its post.
func (talk conversation) oldCopy(before, typedInto string) string {
	if before == "" || talk.id != typedInto {
		return before
	}
	return talk.pastQueue(before)
}

// forgetPost drops what is known about the last post. It says nothing about the
// next one.
func (td *TargetDelivery) forgetPost() {
	td.PostedAt, td.RefusedAt, td.TypedAt, td.TypedInto, td.AtSession = time.Time{}, time.Time{}, time.Time{}, "", false
}

// forgetSession drops what is known about the copies in a session that the line
// leaves for another one.
func (td *TargetDelivery) forgetSession() {
	td.forgetPost()
	td.Unsure, td.EarlierSession, td.MayBeInPane, td.BehindCut, td.PastQueue = false, false, false, false, ""
}

// conversation names what a transcript belongs to, and says what the pane
// showed. A handoff starts another one under the same session.
type conversation struct {
	id    string
	since time.Time // its earliest entry that was read
	pane  paneSight
	codex bool // the entries are Codex's
	// blind: no look can show there that a line is absent. The entries are Codex's,
	// or gc's queue cannot be read.
	blind bool
	// noTranscript: gc has not one entry of an agent whose transcripts it is not
	// known to serve. Nobody can see there what was read.
	noTranscript bool
	// silent: the transcript reads like that of an idle session and has no entry
	// since the line was typed (transcriptGoesOn).
	silent bool
	// queued: the line stands in gc's own queue. missed: gc had a turn's end or a
	// new conversation to give it at, and did not.
	queued, missed bool
	// mayHave: it began after a post with no known end, and before gc was done
	// with that post.
	mayHave bool
}

// detailTyped is what a look at a typed line leaves on record.
func (talk conversation) detailTyped() string {
	switch {
	case talk.queued:
		return companyDetailQueued
	case talk.silent:
		return companyDetailSilent
	}
	return companyDetailTyped
}

type paneSight int

const (
	paneUnread    paneSight = iota // it could not be read, or was not
	paneNoInput                    // no input line: nobody is there, or a dialog covers it
	paneInputLine                  // a live conversation
)

// saw keeps what a look says about a typed line. TypedInto names the conversation
// that was there when gc typed it: one that began later has not got the line.
func (td *TargetDelivery) saw(talk conversation) {
	td.Detail = talk.detailTyped()
	if td.TypedInto == "" && talk.wasThere(td.TypedAt) {
		td.TypedInto = talk.id
	}
	td.PastQueue = talk.oldCopy(td.PastQueue, td.TypedInto)
	if talk.pane != paneUnread {
		td.AtSession = talk.has(td.TypedInto)
	}
}

func (talk conversation) wasThere(typedAt time.Time) bool {
	return talk.id != "" && !talk.since.IsZero() && !talk.since.After(typedAt)
}

// has reports whether a live conversation has a line that was typed into the one
// of that name.
func (talk conversation) has(typedInto string) bool {
	return talk.pane == paneInputLine && !talk.queued && talk.id == typedInto
}

// conversationOf names the conversation of a transcript. Codex's entries carry no
// name of it, so the first one stands for it: gc serves such a transcript whole.
func conversationOf(messages []json.RawMessage) (talk conversation) {
	first := ""
	for _, raw := range messages {
		var e struct {
			Type      string    `json:"type"`
			SessionID string    `json:"sessionId"`
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if talk.id == "" {
			talk.id = e.SessionID
		}
		if e.Type == "response_item" && !talk.codex {
			talk.codex, first = true, "first:"+ingestionDigest(string(raw))
		}
		if !e.Timestamp.IsZero() && (talk.since.IsZero() || e.Timestamp.Before(talk.since)) {
			talk.since = e.Timestamp
		}
	}
	talk.id = cmp.Or(talk.id, first)
	return talk
}

// takesOver reports whether this conversation followed the one a line was typed
// to, so that the line goes to it before newer ones. When nobody saw which one
// that was, it is any that began after the line was typed. When that did not come
// about in the conversation's first companyLateLineAge, it holds the newer ones
// no more.
func (talk conversation) takesOver(typedAt time.Time, typedInto string, now time.Time) bool {
	if talk.id == "" || now.Sub(talk.since) >= companyLateLineAge {
		return false
	}
	if typedInto == "" {
		return !talk.wasThere(typedAt)
	}
	return talk.id != typedInto
}

// inItsQueue reports whether a typed line still stands before newer ones in the
// queue of the conversation it was typed to. When that one is over, the newer
// lines have to wait until the older one was posted again. A transcript that
// names no conversation holds nothing, and one that cannot be read holds
// newer lines for companyLateLineAge at most, and none when nobody ever saw
// where the line was typed to.
func (g *companyGateway) inItsQueue(r *IngressReceipt, td TargetDelivery) bool {
	city, apiBase, err := g.companyTargetAPI(td)
	if err != nil {
		return true
	}
	talk, err := conversationNow(apiBase, city, td.Session, g.now())
	if err != nil {
		return td.TypedInto == "" || talk.id == td.TypedInto || g.now().Sub(r.ReceivedAt) >= companyLateLineAge
	}
	return !talk.takesOver(td.TypedAt, td.TypedInto, g.now())
}

// conversationNow reads which conversation a session is in, and since when: back
// to the beginning, or for companyLateLineAge. The newest page alone makes a long
// conversation look young.
func conversationNow(apiBase, city, session string, now time.Time) (conversation, error) {
	ctx, cancel := context.WithTimeout(context.Background(), companyLookTimeout)
	defer cancel()
	pages, _, err := readTranscriptPages(ctx, apiBase, city, session, func(page []json.RawMessage) bool {
		return transcriptReachesBack(page, now.Add(-companyLateLineAge))
	})
	return conversationOf(flattenTranscriptPages(pages)), err
}
