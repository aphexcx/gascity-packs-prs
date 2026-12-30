package main

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// seat_rows.go: the copies of a line that are owed to the seats it names (gp-e4bit).
//
// A copy is owed to one session, by gc's id of it. The debt is a row in the line's record,
// and the key of the row is the line and that id. No alias, session name, handle, display
// name or directory name is part of it, so an alias that moves changes nothing for a copy
// already owed. (A member of a directory room who lives in another city is no row here: the
// room's own road has a target for it, whose key names the city.)
//
//	asked      gc has not said yet whose a word of the line is. The record has the word's
//	           place in the text, and no name (SeatAsked). Nothing is owed to anybody, and
//	           no text goes out.
//	held       owed to one session: not posted, refused by gc, posted without a word of gc's
//	           since, or typed in by gc and not yet seen in the transcript.
//	delivered  the session's own transcript shows the line.
//	set aside  not delivered, with one reason of a closed list.
//
// A row leaves the open list by endSeatRow alone, for the look that found the line or for a
// reason. handSeatOver puts the next session's row there in the same write. A record with
// an open row or a word that is asked is never finished.
//
// A copy belongs to one text of the line. The record has a fingerprint of that text, and
// when the sender changes it, lineEdited sets aside what did not go out and asks every word
// of the new one.

// receiptKindSeats marks the record of a line outside the directory's rooms. The company
// road has nothing to do for it. It keeps none of the line's text.
const receiptKindSeats = "seats"

// What is known about a held copy. The next start posts only the first two.
const (
	seatNotPosted = "not_posted"
	seatRefused   = "refused" // gc put nothing into the session
	seatPosted    = "posted"  // and gc has not said how that ended
	seatTyped     = "typed"   // gc typed it, and the transcript does not show it yet
)

const (
	seatDelivered = "delivered"
	seatSetAside  = "set_aside"
)

// Why a copy is set aside: this list and no other word.
const (
	seatWhyEnded      = "ended"       // the session ended, and gc's record names no successor
	seatWhyHandedOver = "handed_over" // the successor's row has the debt (To)
	seatWhyNotMeant   = "not_meant"
	seatWhyADay       = "a_day" // a day without an answer
	seatWhyRefused    = "refused_for_good"
	seatWhyPerson     = "by_a_person" // a command, or the line was edited or deleted in Slack
	seatWhyNoID       = "no_id"       // no registration fits the word any more
)

// SeatRow is one copy, owed or ended.
type SeatRow struct {
	Session string    `json:"session,omitempty"` // gc's id. Empty for a word that ended without one
	Word    *SeatWord `json:"word,omitempty"`    // that word
	Names   []SeatAsk `json:"names"`             // the names of the line that led here, for people to read
	Held    string    `json:"held,omitempty"`
	Detail  string    `json:"detail,omitempty"` // what gc or the adapter said last
	Cause   seatCause `json:"cause,omitempty"`  // what a copy waits for that nobody can post now
	// Elsewhere: another road had the line for this session, so it is looked for before it
	// is posted. Again: an ended session of the seat may have read it.
	// Own: this row's own copy goes out, and a road that comes later leaves the session to it
	// (claimRow, ownCopyOf).
	Elsewhere bool `json:"elsewhere,omitempty"`
	Again     bool `json:"again,omitempty"`
	Own       bool `json:"own,omitempty"`
	// Edited: the row is of an earlier text of the line, which its sender changed since. An
	// open one is looked for and hands its debt to nobody. One that is set aside does not
	// stand for the text of today.
	Edited bool `json:"edited,omitempty"`
	// NoRepost: gc said "pending". Such a post is never made again. InPane: the text may
	// stand in the input line, and goes out again only to the next conversation.
	NoRepost bool `json:"no_repost,omitempty"`
	InPane   bool `json:"in_pane,omitempty"`
	// These are the mention-only road's (MentionOnlyPendingTarget).
	BehindCut bool      `json:"behind_cut,omitempty"`
	TypedAt   time.Time `json:"typed_at,omitzero"`
	TypedInto string    `json:"typed_into,omitempty"`
	PastQueue string    `json:"past_queue,omitempty"`
	Told      bool      `json:"told,omitempty"`

	End     string    `json:"end,omitempty"`
	Why     string    `json:"why,omitempty"`
	To      string    `json:"to,omitempty"`
	EndedAt time.Time `json:"ended_at,omitzero"`
}

// SeatNote is what a person took away from a word that is asked: it is not for the
// registration of this session. A note can only take a recipient away.
type SeatNote struct {
	At  int    `json:"at"`
	Not string `json:"not"`
}

// seatPrint is the fingerprint of a line's text: a hash of it, and of the line's id, so that
// two lines of the same words have two.
func seatPrint(origin ReceiptOrigin, text string) string {
	sum := sha256.Sum256([]byte(receiptID(origin) + "\x00" + text))
	return hex.EncodeToString(sum[:])
}

// seatTextGone stands in the place of the fingerprint when Slack has the line no more.
const seatTextGone = "gone"

func (n SeatAsk) same(o SeatAsk) bool {
	return n.Record == o.Record && n.Agent == o.Agent && n.Word == o.Word
}

// went reports a copy that was posted: it is looked for, whatever became of its text.
func (row SeatRow) went() bool { return row.Held == seatPosted || row.Held == seatTyped }

// owesSeats reports a record with a copy that is neither delivered nor set aside, or with a
// word that is asked.
func (r *IngressReceipt) owesSeats() bool { return len(r.SeatRows) > 0 || r.asksSeats() }

// asksSeats reports a record with a word that is asked.
func (r *IngressReceipt) asksSeats() bool {
	return len(r.SeatAsked) > 0 || r.olderQuestions()
}

// olderQuestions reports a row without an id. An older adapter wrote its questions so, with
// the name in it. Such a row says that every word of the line is asked, and its name is not
// read.
func (r *IngressReceipt) olderQuestions() bool {
	return slices.ContainsFunc(r.SeatRows, func(row SeatRow) bool { return row.Session == "" })
}

// toldAsked reports that somebody was told about the words that are asked. An older adapter
// noted it on its questions.
func (r *IngressReceipt) toldAsked() bool {
	return r.SeatWarned || slices.ContainsFunc(r.SeatRows, func(row SeatRow) bool { return row.Session == "" && row.Told })
}

// seatSince is since when the words are asked, and what the clocks of the copies count from.
func (r *IngressReceipt) seatSince() time.Time {
	if !r.SeatSince.IsZero() {
		return r.SeatSince
	}
	return r.ReceivedAt
}

// roads counts the other roads that the record has for the line's sessions.
func (r *IngressReceipt) roads() int {
	return len(r.Targets) + len(r.MentionOnlyPending) + len(r.MentionOnlyDelivered)
}

// seatHasIt reports a session whose copy was delivered.
func (r *IngressReceipt) seatHasIt(session string) bool {
	return slices.ContainsFunc(r.SeatRowsDone, func(row SeatRow) bool { return row.Session == session && row.End == seatDelivered })
}

// finishedAt is when the clean-up begins to count: the line's arrival, or the end of the
// last copy.
func (r *IngressReceipt) finishedAt() time.Time {
	at := r.ReceivedAt
	for _, row := range r.SeatRowsDone {
		if row.EndedAt.After(at) {
			at = row.EndedAt
		}
	}
	return at
}

// seatRow finds the open row of a session.
func (r *IngressReceipt) seatRow(session string) *SeatRow {
	if i := slices.IndexFunc(r.SeatRows, func(row SeatRow) bool { return row.Session == session && session != "" }); i >= 0 {
		return &r.SeatRows[i]
	}
	return nil
}

// notPosted lists the sessions whose copies did not go out yet.
func (r *IngressReceipt) notPosted() (sessions []string) {
	for _, row := range r.SeatRows {
		if row.Session != "" && !row.went() {
			sessions = append(sessions, row.Session)
		}
	}
	return sessions
}

// dropWord takes a word off the ones that are asked. It reports false when it is not among
// them any more.
func (r *IngressReceipt) dropWord(w SeatWord) bool {
	i := slices.Index(r.SeatAsked, w)
	if i < 0 {
		return false
	}
	r.SeatAsked = slices.Delete(slices.Clone(r.SeatAsked), i, i+1)
	if len(r.SeatAsked) == 0 {
		r.SeatAsked, r.SeatNotes, r.SeatOpen, r.SeatCause = nil, nil, "", ""
	}
	return true
}

// endWord sets a word aside that is asked. detail never has the word itself.
func (r *IngressReceipt) endWord(w SeatWord, why, detail string, now time.Time) (ended bool) {
	if !r.dropWord(w) {
		return false
	}
	r.SeatRowsDone = append(slices.Clone(r.SeatRowsDone), SeatRow{Word: &w, End: seatSetAside, Why: why, Detail: detail, EndedAt: now.UTC()})
	return true
}

// owe puts row on record for session. A row that the session has already, open or ended,
// takes the names instead. One that ended with its session does not count: gc can open that
// session again. Nor does one that was set aside with an earlier text of the line.
func (r *IngressReceipt) owe(session string, row SeatRow) {
	for _, list := range [][]SeatRow{r.SeatRows, r.SeatRowsDone} {
		for i := range list {
			if list[i].Session != session || list[i].Why == seatWhyHandedOver || list[i].Why == seatWhyEnded || (list[i].Edited && list[i].End == seatSetAside) {
				continue
			}
			list[i].Told = list[i].Told || row.Told
			list[i].Edited = false // the text of today names the session too
			for _, n := range row.Names {
				if !slices.ContainsFunc(list[i].Names, n.same) {
					list[i].Names = append(slices.Clone(list[i].Names), n)
				}
			}
			return
		}
	}
	row.Session = session
	r.SeatRows = append(r.SeatRows, row)
}

// endSeatRow moves a row out of the open list, in this one update of the record.
func (r *IngressReceipt) endSeatRow(session, end, why, detail string, now time.Time) (ended bool) {
	row := r.seatRow(session)
	if row == nil {
		return false
	}
	done := *row
	done.End, done.Why, done.EndedAt, done.Cause = end, why, now.UTC(), ""
	if detail != "" {
		done.Detail = detail
	}
	r.SeatRows = slices.DeleteFunc(slices.Clone(r.SeatRows), func(row SeatRow) bool { return row.Session == session })
	r.SeatRowsDone = append(slices.Clone(r.SeatRowsDone), done)
	return true
}

// handSeatOver sets the row of an ended session aside and puts its debt on record for the
// next one, in the same update. unsure says that nobody could tell whether the ended one
// had read the line: the next one is told so then.
func (r *IngressReceipt) handSeatOver(ended, next, detail string, unsure bool, now time.Time) {
	row := r.seatRow(ended)
	if row == nil {
		return
	}
	debt := SeatRow{Names: row.Names, Held: seatNotPosted, Told: row.Told, Elsewhere: row.Elsewhere, Again: row.Again || unsure}
	r.endSeatRow(ended, seatSetAside, seatWhyHandedOver, detail, now)
	r.SeatRowsDone[len(r.SeatRowsDone)-1].To = next
	r.owe(next, debt)
}

// ---- the text of the line ----

const (
	seatLineEdited = "the line was edited in Slack before the copy went out"
	seatLineGone   = "the line is not in Slack any more"
)

// askWords puts the words of the text on record that the record has the fingerprint of. An
// older adapter kept none, or its questions by name.
func (r *IngressReceipt) askWords(print, at string, words []SeatWord) {
	if r.olderQuestions() {
		r.SeatWarned = r.toldAsked()
		r.SeatRows = slices.DeleteFunc(slices.Clone(r.SeatRows), func(row SeatRow) bool { return row.Session == "" })
		r.SeatAsked = words
	}
	r.SeatText, r.SeatEdited = print, at
}

// lineEdited takes note that the text of the line is another one now, with the fingerprint
// print and Slack's time of the edit. A copy that did not go out is set aside with the text
// that it was made for. One that did stays open, and is looked for. Every word of the new
// text is asked from nothing. It gives the sessions whose copies are set aside.
func (r *IngressReceipt) lineEdited(print, at string, words []SeatWord, now time.Time) (aside []string) {
	detail := seatLineEdited
	if print == seatTextGone {
		detail = seatLineGone
	}
	for _, w := range slices.Clone(r.SeatAsked) {
		r.endWord(w, seatWhyPerson, detail, now)
	}
	rows := slices.Clone(r.SeatRows)
	for _, row := range rows {
		switch {
		case row.Session == "":
		case row.went():
			r.SeatRows = slices.Clone(r.SeatRows)
			r.seatRow(row.Session).Edited = true
		default:
			r.endSeatRow(row.Session, seatSetAside, seatWhyPerson, detail, now)
			r.SeatRowsDone[len(r.SeatRowsDone)-1].Edited = true
			aside = append(aside, row.Session)
		}
	}
	r.SeatRows = slices.DeleteFunc(slices.Clone(r.SeatRows), func(row SeatRow) bool { return row.Session == "" })
	r.SeatText, r.SeatEdited, r.SeatAsked = print, at, words
	r.SeatSince, r.SeatWarned, r.SeatOpen, r.SeatCause, r.SeatNotes = now.UTC(), false, "", "", nil
	return aside
}

// take puts on record what the lane knows about a held copy now.
func (row *SeatRow) take(t mentionOnlyTarget) {
	o := t.open
	if o == nil {
		return
	}
	switch {
	case o.typed():
		row.Held = seatTyped
	case o.replayed && !t.lookOnly: // looked for, because another road may have brought the line
	case !o.postedAt.IsZero():
		row.Held = seatPosted
	case o.retried && t.detail != companyDetailBehindOlderLine:
		row.Held = seatRefused
	default:
		row.Held = seatNotPosted
	}
	row.Cause = ""
	row.Detail, row.BehindCut, row.NoRepost, row.InPane = t.detail, t.behindCut(), row.NoRepost || t.once, o.inPane
	row.TypedAt, row.TypedInto, row.PastQueue, row.Told = o.typedAtOrZero().UTC(), o.typedInto, o.pastQueue, row.Told || o.told
}
