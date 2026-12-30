package main

import (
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
//	asked      the row has a name, and gc has not said yet whose it is. Nothing is owed to
//	           anybody and no text goes out.
//	held       owed to one session: not posted, refused by gc, posted without a word of gc's
//	           since, or typed in by gc and not yet seen in the transcript.
//	delivered  the session's own transcript shows the line.
//	set aside  not delivered, with one reason of a closed list.
//
// A row leaves the open list by endSeatRow alone, for the look that found the line or for a
// reason. handSeatOver puts the next session's row there in the same write. A record with
// an open row is never finished.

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
	seatWhyNoID       = "no_id"       // an older row without an id, whose name is none of the line's any more
)

// SeatRow is one copy, owed or ended.
type SeatRow struct {
	Session string    `json:"session,omitempty"` // gc's id. Empty while the name is asked
	Names   []SeatAsk `json:"names"`             // the names of the line that led here
	Held    string    `json:"held,omitempty"`
	Detail  string    `json:"detail,omitempty"` // what gc or the adapter said last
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

func (row SeatRow) asked() bool { return row.Session == "" }

// is reports the row of a session, or the one that asks for a name.
func (row SeatRow) is(session string, name SeatAsk) bool {
	if session != "" || !row.asked() {
		return row.Session == session
	}
	return len(row.Names) == 1 && row.Names[0].same(name)
}

func (n SeatAsk) same(o SeatAsk) bool {
	return n.Record == o.Record && n.Agent == o.Agent && n.Word == o.Word
}

func askedRows(names []SeatAsk) (rows []SeatRow) {
	for _, n := range names {
		if !n.member { // the room's own road wakes a member
			rows = append(rows, SeatRow{Names: []SeatAsk{n}})
		}
	}
	return rows
}

// owesSeats reports a record with a copy that is neither delivered nor set aside.
func (r *IngressReceipt) owesSeats() bool { return len(r.SeatRows) > 0 }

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

// seatRow finds an open row.
func (r *IngressReceipt) seatRow(session string, name SeatAsk) *SeatRow {
	if i := slices.IndexFunc(r.SeatRows, func(row SeatRow) bool { return row.is(session, name) }); i >= 0 {
		return &r.SeatRows[i]
	}
	return nil
}

// holdSeat turns the row that asks for name into one that is owed to session. Two names of
// one seat become one row.
func (r *IngressReceipt) holdSeat(name SeatAsk, session string) {
	asked := r.seatRow("", name)
	if asked == nil {
		return // an earlier try of this write did it
	}
	told := asked.Told
	r.SeatRows = slices.DeleteFunc(slices.Clone(r.SeatRows), func(row SeatRow) bool { return row.is("", name) })
	r.owe(session, SeatRow{Held: seatNotPosted, Names: []SeatAsk{name}, Told: told})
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
func (r *IngressReceipt) endSeatRow(session string, name SeatAsk, end, why, detail string, now time.Time) (ended bool) {
	row := r.seatRow(session, name)
	if row == nil {
		return false
	}
	done := *row
	done.End, done.Why, done.EndedAt = end, why, now.UTC()
	if detail != "" {
		done.Detail = detail
	}
	r.SeatRows = slices.DeleteFunc(slices.Clone(r.SeatRows), func(row SeatRow) bool { return row.is(session, name) })
	r.SeatRowsDone = append(slices.Clone(r.SeatRowsDone), done)
	return true
}

// handSeatOver sets the row of an ended session aside and puts its debt on record for the
// next one, in the same update. unsure says that nobody could tell whether the ended one
// had read the line: the next one is told so then.
func (r *IngressReceipt) handSeatOver(ended, next, detail string, unsure bool, now time.Time) {
	row := r.seatRow(ended, SeatAsk{})
	if row == nil {
		return
	}
	debt := SeatRow{Names: row.Names, Held: seatNotPosted, Told: row.Told, Elsewhere: row.Elsewhere, Again: row.Again || unsure}
	r.endSeatRow(ended, SeatAsk{}, seatSetAside, seatWhyHandedOver, detail, now)
	r.SeatRowsDone[len(r.SeatRowsDone)-1].To = next
	r.owe(next, debt)
}

// ---- the names at a start ----

const seatLineEdited = "the line was edited in Slack before the copy went out"

// lineEdited takes note that the text of the line is another one now: Slack's stamp of the
// edit is at. A copy that was not posted is set aside with the text it was owed for. One
// that was posted, or typed by gc, stays open and is looked for. It gives the sessions whose
// copies are set aside.
func (r *IngressReceipt) lineEdited(at string, now time.Time) (aside []string) {
	r.SeatEdited = at
	for _, row := range slices.Clone(r.SeatRows) {
		switch {
		case row.asked(): // askAnew
		case row.Held == seatPosted || row.Held == seatTyped:
			r.SeatRows = slices.Clone(r.SeatRows)
			r.seatRow(row.Session, SeatAsk{}).Edited = true
		default:
			r.endSeatRow(row.Session, SeatAsk{}, seatSetAside, seatWhyPerson, seatLineEdited, now)
			r.SeatRowsDone[len(r.SeatRowsDone)-1].Edited = true
			aside = append(aside, row.Session)
		}
	}
	return aside
}

// askAnew puts the questions of the line on record as today's names have them. today is
// every name that the line holds by the adapter's records of this start. A name that nobody
// was found for keeps the records that have it still, loses the others, and gets those that
// have it since. A name that gc has placed already stays as it was, unless the text is
// another one (edited): then every name of it is asked. gone are the questions that are set
// aside, asked the new ones, and members the agents of the room that such a name is now.
func (r *IngressReceipt) askAnew(today []SeatAsk, edited bool, now time.Time) (gone, asked []SeatAsk, members []string) {
	var open, known []SeatAsk
	told := false
	for _, row := range slices.Concat(r.SeatRows, r.SeatRowsDone) {
		if row.asked() && row.End == "" {
			open, told = append(open, row.Names[0]), told || row.Told
		}
		// A question that went with an old text or an old registration does not stand for today's.
		if (!edited && row.Why != seatWhyNoID && !(row.Edited && row.End == seatSetAside)) || (row.asked() && row.End == "") {
			known = append(known, row.Names...)
		}
	}
	for _, n := range open {
		if slices.ContainsFunc(today, func(t SeatAsk) bool { return !t.member && t.same(n) }) {
			continue
		}
		why, detail := seatWhyNoID, "the name is on record no more"
		if edited {
			why, detail = seatWhyPerson, seatLineEdited
		} else if slices.ContainsFunc(today, n.sameWords) {
			detail = "the name is on record for somebody else now"
		}
		r.endSeatRow("", n, seatSetAside, why, detail, now)
		if gone = append(gone, n); edited {
			r.SeatRowsDone[len(r.SeatRowsDone)-1].Edited = true
		}
	}
	for _, n := range today {
		switch {
		case !edited && !slices.ContainsFunc(open, n.sameWords):
		case n.member:
			members = append(members, n.Agent)
		case !slices.ContainsFunc(known, n.same):
			asked = append(asked, n)
		}
	}
	for _, row := range askedRows(asked) {
		row.Told = told && !edited
		r.SeatRows = append(slices.Clone(r.SeatRows), row)
	}
	return gone, asked, members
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
	row.Detail, row.BehindCut, row.NoRepost, row.InPane = t.detail, t.behindCut(), row.NoRepost || t.once, o.inPane
	row.TypedAt, row.TypedInto, row.PastQueue, row.Told = o.typedAtOrZero().UTC(), o.typedInto, o.pastQueue, row.Told || o.told
}
