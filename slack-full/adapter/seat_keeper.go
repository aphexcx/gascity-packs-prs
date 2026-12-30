package main

import (
	"cmp"
	"errors"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// seat_keeper.go: works on the copies that a line owes to the seats it names (seat_rows.go)
// until each is delivered or set aside.
//
// One keeper has a line, in one run of the adapter (seat_door.go). When gc has said whose a
// word is, it looks whether another road brings the line to that session anyway, posts the
// copy to the session's id by the mention-only road, and looks for it there. What it learns
// goes into the line's record, and the next run goes on from there.
//
// The clocks count from the line's arrival, also after a restart, or from the edit that made
// another line of it. A person is told, by the
// sign on the line and a mail, no later than on the other roads: after five minutes when gc
// does not answer (companyUnreadAge, main's age for a line that gc refuses), after ten when
// another road has the line (companyLateLineAge, main's for a post without a known end).

// seatNote stands before the text of a named seat's own copy.
const seatNote = "[Targeted: this message names you]\n"

// seatRoad is another copy of the same event on its way to a session: a listener's, or the
// one of the handle that the line opens with.
type seatRoad struct {
	session string // as its registration spells it
	tells   bool   // it mails about a late line itself
	state   atomic.Int32
}

const (
	roadRuns    int32 = iota
	roadBrought       // the session has the line
	roadMaybe         // gc took it, and nobody looked
	roadUnknown       // given up without a known end, and somebody was told
	roadEnded         // without a delivery
)

// end says once how the road ended.
func (r *seatRoad) end(state int32) {
	if r != nil {
		r.state.CompareAndSwap(roadRuns, state)
	}
}

// mayHaveLanded reports a copy whose last post has no known end.
func (t mentionOnlyTarget) mayHaveLanded() bool { return t.open != nil && !t.open.postedAt.IsZero() }

// endRoads says how the listeners' copies of an event ended. roads are the listeners' alone:
// one that none of the outcomes names ends without a delivery, and the handle's road, which
// goes out after these, says for itself how it ended.
func endRoads(roads []*seatRoad, o mentionOnlyOutcomes) {
	ends := func(list []mentionOnlyTarget, state int32) {
		for _, t := range list {
			for _, r := range roads {
				if r.session == t.binding.SessionID {
					r.end(state)
				}
			}
		}
	}
	ends(append(o.delivered, o.settled...), roadBrought)
	ends(o.held, roadMaybe)
	ends(slices.DeleteFunc(slices.Clone(o.ended), func(t mentionOnlyTarget) bool { return !t.mayHaveLanded() }), roadUnknown)
	for _, r := range roads {
		r.end(roadEnded)
	}
}

// keep gives a held row its worker, once.
func (l *seatLine) keep(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kept[session] {
		return
	}
	l.kept[session] = true
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for {
			l.deliver(session)
			l.mu.Lock()
			// The session can have a new row since: gc opened it again, or a later name of
			// the line is its too.
			gone, stops := l.row(session) == nil, l.cfg.draining != nil && l.cfg.draining.Load()
			if gone || stops {
				delete(l.kept, session)
			}
			l.mu.Unlock()
			if gone {
				l.g.seatFollowersGo()
				l.wake()
			}
			if gone || stops {
				return
			}
		}
	}()
}

func (l *seatLine) row(session string) *SeatRow {
	if r := l.read(); r != nil {
		return r.seatRow(session)
	}
	return nil
}

// ---- held: the copy of one session ----

// seatCover says whether another road brings the line to the session.
type seatCover int

const (
	coverNone   seatCover = iota // nobody does
	coverSilent                  // gc or the room did not say
	coverComes                   // one is on it
	coverOwn                     // the same, and that road tells about a late line itself
	coverCame                    // gc typed it
	coverMaybe                   // it can have
)

// deliver works on a held row until it leaves the record's open list or the adapter stops.
// Each step begins with a fresh read of the record, and nothing goes out of a text that is
// not the one on it.
func (l *seatLine) deliver(session string) {
	var t *mentionOnlyTarget
	made := ""      // the fingerprint of the text that t was made of
	before := false // t went out before this run, or before this worker took it up: it is only looked for
	letGo := func() {
		if t != nil { // the next worker for this session takes the claim anew
			l.cfg.channelClaims.forget(t.claimKey(l.origin.ChannelID, l.origin.TS))
			t = nil
		}
	}
	defer letGo()
	for step := 0; ; step++ {
		r, err := l.load()
		if err != nil {
			l.cannotRead(err)
			if !l.pause(step) {
				return
			}
			continue
		}
		if r == nil || r.seatRow(session) == nil {
			l.waitOver(session) // a person ended it, or a later name of the line brought it along
			return
		}
		row := r.seatRow(session)
		if row.Edited && !row.went() { // gc refused it, and its text is none any more
			if l.dropEdited(session) {
				return
			}
			continue // the text of today names the session after all
		}
		text, cause, open := l.standing(r)
		var rec *gcSessionIdentityRecord
		if text != nil {
			if t != nil {
				// A copy of an older text is posted no more (mayPost). While it is out it is
				// looked for: only that, when the text of today names somebody else.
				other := made != text.print
				if t.lookOnly = before || (other && row.Edited); other && !row.went() {
					letGo()
				}
			}
			if !row.went() && !row.Elsewhere && l.mayHaveGoneElsewhere(text) {
				l.elsewhere(session, false) // so it is looked for before it is posted
				row.Elsewhere = true
			}
			if rec, cause, open = l.stillThere(session, row, t, text); rec == nil && open == "" {
				return // it has ended, and the row with it
			}
		}
		if rec == nil {
			l.noteWaiting(session, gcSessionIdentityRecord{ID: session}, row, cause, open, companyUnreadAge, false)
		} else if t == nil {
			if t, open = l.startRow(r, *rec, row, text); t == nil && open == "" {
				return
			}
			if made = text.print; t != nil {
				before = t.lookOnly
			}
		}
		if rec != nil && t != nil {
			through, anew := l.step(session, t, text, made)
			if through {
				return
			}
			if anew {
				letGo()
			}
		} else if l.age() >= companyMentionOnlyReplayMaxAge {
			l.setAside(session, seatWhyADay, open, t, t != nil && t.mayHaveLanded())
			return
		}
		if !l.pause(step) {
			return
		}
	}
}

// startRow gives the row to the mention-only road, unless another road has the line for the
// session: open says then what the row waits for. Neither means that the row is through.
func (l *seatLine) startRow(r *IngressReceipt, rec gcSessionIdentityRecord, row *SeatRow, text *seatText) (t *mentionOnlyTarget, open string) {
	session := row.Session
	if row.went() {
		// It went out before this worker took it up: look for it, and post nothing.
		return l.target(*row, rec, coverNone, text), ""
	}
	inMemory, onRecord := l.roadsNow()
	cover, cause, open := l.cover(session)
	if noted := l.row(session); noted != nil { // elsewhere
		row = noted
	}
	switch cover {
	case coverSilent:
		l.noteWaiting(session, rec, row, cause, open, companyUnreadAge, false)
		return nil, open
	case coverComes:
		l.noteWaiting(session, rec, row, "", open, companyLateLineAge+l.roomWait(), true)
		return nil, open
	case coverOwn:
		l.noteWaiting(session, rec, row, "", open, companyMentionOnlyReplayMaxAge, true)
		return nil, open
	case coverCame:
		if l.g.assumeRead { // this city takes gc's word
			l.delivered(session, "by gc's word about another road")
			return nil, ""
		}
	case coverMaybe:
		if l.g.assumeRead { // and here gc said nothing
			cover = coverNone
		}
	}
	if !l.claimRow(session, inMemory, onRecord) {
		return nil, "another road came up, or the record cannot be written"
	}
	return l.target(*row, rec, cover, text), ""
}

// roadsNow counts the roads that the line has besides its rows.
func (l *seatLine) roadsNow() (inMemory, onRecord int) {
	l.mu.Lock()
	inMemory = len(l.roads)
	l.mu.Unlock()
	if r := l.read(); r != nil {
		onRecord = r.roads()
	}
	return inMemory, onRecord
}

// claimRow puts on record that the row's own copy goes out, unless a road came up since
// roadsNow counted them. A road does it the other way round: it is counted first and looks
// at the record then (ownCopyOf). So one of the two always sees the other. It does
// not go on trying at a record that cannot be written: every road of the line waits for l.mu.
func (l *seatLine) claimRow(session string, inMemory, onRecord int) (mine bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, err := l.load()
	if err != nil || r == nil || len(l.roads) != inMemory {
		return false
	}
	err = l.g.commitReceipt(r, func(cur *IngressReceipt) {
		row := cur.seatRow(session)
		if mine = row != nil && cur.roads() == onRecord; mine {
			row.Own = true
		}
	})
	return mine && err == nil
}

// ownCopyOf tells a listener's road whether a session has a copy of its own of the line, as a
// seat that it names. The road is on the line's list, or on its record, by then. While gc does
// not say whose the listener's name is, it is asked again for five minutes: no answer is no
// "no". After that the road goes on as it does for every line. known is false when the
// adapter stops first.
func (g *companyGateway) ownCopyOf(cfg config, origin ReceiptOrigin) func(session string) (own, known bool) {
	return func(session string) (own, known bool) {
		if g == nil || g.store() == nil {
			return false, true
		}
		for began, step := mentionOnlyNow(), 0; ; step++ {
			r, err := g.store().Get(origin)
			if err == nil && r == nil {
				return false, true
			}
			if err == nil {
				own, known = g.seatHasTheLine(r, session)
			}
			if known || mentionOnlyNow().Sub(began) >= companyUnreadAge {
				return own, true
			}
			if !mentionOnlySleep(cfg, retryLadderDelay(companyMentionOnlyRetryBackoff, step, 0)) {
				return false, false
			}
		}
	}
}

// target is the row for the mention-only road. The road goes by the session's id alone, and
// so does the log that a reply is found by: an alias can be another session's tomorrow. What
// gc calls the session now stands beside it for a mail.
//
// A row that says "posted" or "typed" is only looked for. This run posts it no more, whatever
// the look finds: the copy went out in an earlier one, and a look can miss it. It ends when
// the session shows it, when the session ends, or after a day. A row that says "not posted"
// or "refused" is posted, after a look where another road may have brought the line. When
// this run's own post is proven absent, the record says "not posted" before it goes out again
// (mayPostAgain).
//
// Whether a room's batch had the line, the look goes by the adapter's own note of it alone.
func (l *seatLine) target(row SeatRow, rec gcSessionIdentityRecord, cover seatCover, text *seatText) *mentionOnlyTarget {
	batch := func() string {
		if r := l.read(); r != nil {
			return r.SeatBatch
		}
		return ""
	}
	l.mu.Lock()
	since := l.since
	l.mu.Unlock()
	t := &mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: row.Session}, called: slices.DeleteFunc(rec.names(), func(n string) bool { return n == row.Session }),
		reason: mentionOnlyReasonNamed, claimSessionID: "seat|" + row.Session, cameIn: since, retried: row.Held == seatRefused, cutBefore: row.BehindCut, again: row.Again, once: row.NoRepost, inPane: row.InPane, detail: row.Detail,
		match: seatLineMatch(text.inbound, batch), earlier: MentionOnlyPendingTarget{TypedAt: row.TypedAt, TypedInto: row.TypedInto, PastQueue: row.PastQueue, Told: row.Told}}
	switch {
	case row.went():
		t.replayed, t.lookOnly = true, true
	case cover == coverMaybe, row.Elsewhere && l.resumed:
		t.replayed = true // look for it first
	case cover == coverCame:
		t.replayed, t.earlier.TypedAt = true, mentionOnlyNow()
	}
	return t
}

// step takes the next step with the copy. through says that the row has ended, and anew
// that the copy is to begin again.
func (l *seatLine) step(session string, t *mentionOnlyTarget, text *seatText, made string) (through, anew bool) {
	held := false // the text or the row was another one by then
	lane := mentionOnlyLane{name: "named seat:", confirm: mentionOnlyConfirmFor(l.cfg), person: true, gateway: l.g, durable: true, seat: true,
		onOpen: func(t mentionOnlyTarget) { l.note(session, t) },
		tell:   func(f lateLineFacts, told bool) bool { return l.tellSession(session, f, told) },
		mayPost: func(t mentionOnlyTarget) bool {
			held = made != text.print || !l.mayPost(session, t, text)
			return !held
		},
		waitsFor: func() bool { return l.olderFirst(session) }}
	o := deliverMentionOnlyEach(l.cfg, []mentionOnlyTarget{*t}, text.inbound, lane)
	l.mu.Lock()
	delete(l.posting, session) // the record says how it ended, or that nobody knows
	delete(l.typed, session)
	if u := o.uncertain; len(u) > 0 && !u[0].lookOnly && u[0].open != nil && u[0].open.typed() {
		l.typed[session] = openLine{typedAt: u[0].open.typedAt, typedInto: u[0].open.typedInto, atToolCall: u[0].open.atToolCall}
	}
	l.mu.Unlock()
	switch {
	case len(o.delivered) > 0:
		l.delivered(session, "")
		return true, false
	case len(o.uncertain) > 0:
		*t = o.uncertain[0]
		return false, false
	case len(o.ended) == 0:
		return false, true // another copy had the claim
	}
	// gc took it for good, or its day is over. A session that has ended comes first: its
	// debt goes on.
	*t = o.ended[0]
	row := l.row(session)
	if row == nil || held {
		return false, true // a command ended it, or another text stands now
	}
	switch rec, _, open := l.stillThere(session, row, t, text); {
	case rec == nil && open == "":
		return true, false
	case rec == nil:
		return false, true
	}
	why := seatWhyRefused
	if l.age() >= companyMentionOnlyReplayMaxAge {
		why = seatWhyADay
	}
	l.setAside(session, why, t.detail, t, t.mayHaveLanded())
	return true, false
}

// note puts on record what the lane knows about the copy now.
func (l *seatLine) note(session string, t mentionOnlyTarget) {
	l.write(func(cur *IngressReceipt) {
		if row := cur.seatRow(session); row != nil {
			row.take(t)
			row.Signed = row.Signed || mentionOnlyFailures.has(l.origin.ChannelID, l.origin.TS, session)
		}
	})
}

// mayPost is asked at the last moment before a post. The copy goes out only when text is the
// one that stands, by the record too, and the row is still owed: one read of the record says
// both, and one write of it says that the copy is out. A line that is edited after that
// finds the row posted.
func (l *seatLine) mayPost(session string, t mentionOnlyTarget, text *seatText) (may bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.text != text || l.unsettled || t.lookOnly {
		return false
	}
	r, err := l.load()
	if err != nil || r == nil {
		return false
	}
	err = l.g.commitReceipt(r, func(cur *IngressReceipt) {
		row := cur.seatRow(session)
		if may = row != nil && !row.Edited && (l.company || cur.SeatText == text.print); may {
			row.take(t)
		}
	})
	if may = may && err == nil; may {
		l.posting[session] = true
	}
	return may
}

func (l *seatLine) delivered(session, detail string) {
	now := mentionOnlyNow()
	l.write(func(cur *IngressReceipt) { cur.endSeatRow(session, seatDelivered, "", detail, now) })
	l.waitOver(session)
	log.Printf("named seat: chan=%s ts=%s session=%s has the line %s", l.origin.ChannelID, l.origin.TS, session, detail)
}

// dropEdited sets a copy aside that did not go out and whose text is none any more. It looks
// at the row again in its write.
func (l *seatLine) dropEdited(session string) (dropped bool) {
	now := mentionOnlyNow()
	if l.write(func(cur *IngressReceipt) {
		row := cur.seatRow(session)
		if dropped = row == nil || (row.Edited && !row.went()); row == nil || !dropped {
			return
		}
		why := seatLineEdited
		if cur.SeatText == seatTextGone {
			why = seatLineGone
		}
		cur.endSeatRow(session, seatSetAside, seatWhyPerson, why, now)
	}); dropped {
		l.waitOver(session)
		log.Printf("named seat: chan=%s ts=%s session=%s the copy is set aside: another text stands now", l.origin.ChannelID, l.origin.TS, session)
	}
	return dropped
}

// setAside ends a held row with a reason. unknown says that nobody knows whether the line
// reached the session all the same.
func (l *seatLine) setAside(session, why, detail string, t *mentionOnlyTarget, unknown bool) {
	now, ended := mentionOnlyNow(), false
	if !l.write(func(cur *IngressReceipt) {
		ended = cur.endSeatRow(session, seatSetAside, why, detail, now) || ended
	}) {
		return
	}
	if !ended {
		return // a command did it meanwhile
	}
	log.Printf("named seat: chan=%s ts=%s session=%s the copy is set aside: %s, %s", l.origin.ChannelID, l.origin.TS, session, why, detail)
	names := []string{session}
	if t != nil {
		names = append(names, t.called...)
	}
	l.tellEnd(seatEnd{place: session, held: session, sessions: names, why: why, detail: detail, unknown: unknown})
}

// lastLook looks for the line in a session that has ended, by the record of its copy alone:
// a restart in between changes nothing. landed is what the row waits for. sure says that the
// transcript was read as far back as the copy and does not have it, or that none ever went
// out. open says what to wait for before the debt goes on: gc did not serve the transcript,
// ten minutes long at most.
func (l *seatLine) lastLook(session string, row *SeatRow, t *mentionOnlyTarget, text *seatText) (landed, sure bool, open string) {
	if !row.went() && !row.Elsewhere && (t == nil || !t.mayHaveLanded()) {
		return false, true, ""
	}
	var look mentionOnlyOpen
	if t != nil && t.mayHaveLanded() {
		look = *t.open
	} else {
		made := l.target(*row, gcSessionIdentityRecord{}, coverMaybe, text)
		openMentionOnly(made, l.origin.TS, "")
		look = *made.open
	}
	look.ended = true
	now := mentionOnlyNow()
	where, _, err := look.look(l.cfg, session, text.inbound, now)
	switch {
	case where == lineLanded:
		return true, true, ""
	case where == lineAbsent:
		return false, true, ""
	case !errors.Is(err, errTranscriptUnread):
		return false, false, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unreadAt == nil {
		l.unreadAt = map[string]time.Time{}
	}
	if l.unreadAt[session].IsZero() {
		l.unreadAt[session] = now
	}
	if now.Sub(l.unreadAt[session]) < companyLateLineAge {
		return false, false, "session " + session + " has ended, and its transcript cannot be read"
	}
	return false, false, ""
}

// stillThere asks gc about the row's session. When it has ended, the line is looked for in
// it once more, and else the debt goes where gc's own record of it leads: rec is nil then
// and open is empty. open says what gc did not answer.
func (l *seatLine) stillThere(session string, row *SeatRow, t *mentionOnlyTarget, text *seatText) (rec *gcSessionIdentityRecord, cause seatCause, open string) {
	a := askGCSessionIdentity(l.cfg, session, sessionIdentityAskTimeout)
	switch {
	case a.found && a.rec.live():
		return &a.rec, "", ""
	case a.unread():
		return nil, causeGC, "gc did not say whether session " + session + " is there"
	}
	landed, sure, open := l.lastLook(session, row, t, text)
	if landed {
		l.delivered(session, "")
		return nil, "", ""
	}
	if open != "" {
		return nil, causeGC, open
	}
	unsure := ""
	if !sure {
		unsure = "; nobody could tell whether it had read the line"
	}
	if row.Edited { // the text of today goes to those whom it names
		l.setAside(session, seatWhyEnded, "the session has ended, and the line was edited since its copy went out"+unsure, t, !sure)
		return nil, "", ""
	}
	next := successorOf(l.cfg, a.rec, time.Now().Add(sessionIdentityAskTimeout), true)
	switch next.word {
	case seatSilent:
		return nil, causeGC, "session " + session + " has ended, and gc did not say who has the seat now"
	case seatNobody:
		l.setAside(session, seatWhyEnded, "the session has ended, and gc's record of it names no other"+unsure, t, !sure)
		return nil, "", ""
	}
	if next.rec.ID == session {
		return &next.rec, "", "" // gc opened it again since the first question
	}
	now := mentionOnlyNow()
	if !l.write(func(cur *IngressReceipt) {
		cur.handSeatOver(session, next.rec.ID, "the session has ended"+unsure, !sure, now)
	}) {
		return nil, "", ""
	}
	log.Printf("named seat: chan=%s ts=%s session %s has ended, its line goes to %s", l.origin.ChannelID, l.origin.TS, session, next.rec.ID)
	mentionOnlyFailures.rename(l.origin.ChannelID, l.origin.TS, session, next.rec.ID)
	l.g.causes.release(l.g.causes.key(receiptID(l.origin), session))
	l.keep(next.rec.ID)
	return nil, "", ""
}

// ---- who else brings the line ----

// cover finds out whether another road brings the line to the session. Roads are compared
// by gc's ids alone, asked at this moment. cause goes with coverSilent alone.
func (l *seatLine) cover(session string) (cover seatCover, cause seatCause, open string) {
	if l.company {
		return l.coverInRoom(session)
	}
	if cover, open := l.coverByRoads(session); cover != coverNone {
		return cover, causeGC, open
	}
	// In this order: gc gives a new room to its default seat while it takes the room's copy.
	through := l.cfg.deliveredIDs.seen("", l.origin.ChannelID, l.origin.TS)
	ids, nobody, whole := roomReaders(l.cfg, l.origin.ChannelID)
	late := l.age() >= companyLateLineAge // from then on a second copy is better than none
	buffered := l.inRoomsBuffer()
	switch {
	case slices.Contains(ids, session) && through:
		return coverCame, "", ""
	case slices.Contains(ids, session) && ((l.resumed && !buffered) || l.age() >= companyLateLineAge+l.roomWait()):
		return coverMaybe, "", ""
	case slices.Contains(ids, session):
		l.elsewhere(session, false)
		return coverComes, "", "the seat reads the room, whose own copy is not through"
	case !whole:
		return coverSilent, causeGC, "gc did not say who reads the room"
	case nobody && !through && !late:
		return coverComes, "", "gc may give the room to the seat with the room's own copy, which is not through"
	}
	return coverNone, "", ""
}

// inRoomsBuffer reports whether the room's own copy stood in the channel's buffer in this
// run, and notes when the buffer has to go out: seconds after the line came in, or up to two
// hours in a channel whose lines go out as a digest (delivery_policy.go).
func (l *seatLine) inRoomsBuffer() bool {
	left, stands := cmp.Or(l.cfg.coalescer, l.g.roomBuffer).dueIn(l.origin.ChannelID, l.origin.TS)
	l.mu.Lock()
	defer l.mu.Unlock()
	if stands && l.roomDue.IsZero() {
		l.roomDue = mentionOnlyNow().Add(left)
	}
	return !l.roomDue.IsZero()
}

// roomWait is how much longer than usual the room's own copy takes, because the channel
// buffers its lines. The ten minutes for that copy count from then on.
func (l *seatLine) roomWait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(0, l.roomDue.Sub(l.since))
}

// coverByRoads goes by the listeners and the handle address of this event.
func (l *seatLine) coverByRoads(session string) (seatCover, string) {
	l.mu.Lock()
	roads := slices.DeleteFunc(slices.Clone(l.roads), func(r *seatRoad) bool { return r.state.Load() == roadEnded })
	l.mu.Unlock()
	names := make([]string, len(roads))
	for i, r := range roads {
		names[i] = r.session
	}
	recs, whole := sessionsOf(l.cfg, names, sessionIdentityAskTimeout)
	for _, r := range roads {
		if recs[r.session].ID != session {
			continue
		}
		state := r.state.Load()
		l.elsewhere(session, state == roadUnknown)
		switch state {
		case roadBrought:
			return coverCame, ""
		case roadMaybe, roadUnknown:
			if l.g.assumeRead {
				return coverCame, ""
			}
			return coverMaybe, ""
		}
		if r.tells {
			return coverOwn, "the seat gets the line as a listener of the room, which is not through"
		}
		return coverComes, "the seat gets the line by the handle it opens with, which is not through"
	}
	if !whole {
		return coverSilent, "gc did not say who else gets the line"
	}
	return coverNone, ""
}

// coverInRoom goes by a directory room's own targets and listeners, which stand in the
// same record.
func (l *seatLine) coverInRoom(session string) (cover seatCover, cause seatCause, open string) {
	r := l.read()
	switch {
	case r == nil:
		return coverSilent, causeStore, "the line's record cannot be read"
	case len(r.Targets) == 0 && !isTerminalStatus(r.Status):
		// However long that takes: without its word the seat may get the line twice.
		return coverComes, "", "the room has not chosen yet who gets the line"
	}
	names, comes := []string{}, map[string]seatCover{}
	add := func(name string, c seatCover) {
		if name != "" {
			names, comes[name] = append(names, name), max(comes[name], c)
		}
	}
	for _, td := range r.Targets {
		if l.g.farCity(td.City) != "" {
			continue
		}
		switch td.Status {
		case companyTargetPending:
			add(td.Session, coverOwn)
		case companyTargetDelivered:
			add(td.Session, coverCame)
		}
	}
	for _, pt := range r.MentionOnlyPending {
		add(pt.SessionID, coverOwn)
	}
	for _, name := range r.MentionOnlyDelivered {
		add(name, coverCame)
	}
	if r.MentionOnlyLane != nil {
		// The choice among the room's listeners can stay open for a day (switchboardBot). It
		// is this seat's matter only when the seat is one of them.
		open := coverComes
		if l.age() >= companyLateLineAge {
			open = coverMaybe
		}
		for _, b := range l.cfg.mentionOnly.ForChannel(l.origin.ChannelID) {
			add(b.SessionID, open)
		}
	}
	recs, whole := sessionsOf(l.cfg, names, sessionIdentityAskTimeout)
	for _, name := range names {
		if recs[name].ID == session {
			l.elsewhere(session, false)
			return comes[name], "", "the room's own road brings the line, and is not through"
		}
	}
	if !whole {
		return coverSilent, causeGC, "gc did not say whom the room's own road goes to"
	}
	return coverNone, "", ""
}

// elsewhere notes that another road had the line for the session, and whether that road told
// somebody that it is late.
func (l *seatLine) elsewhere(session string, told bool) {
	if row := l.row(session); row != nil && (!row.Elsewhere || (told && !row.Told)) {
		l.write(func(cur *IngressReceipt) {
			if row := cur.seatRow(session); row != nil {
				row.Elsewhere, row.Told = true, row.Told || told
			}
		})
	}
}

// ---- directory rooms ----

// memberLine is what becomes of a line that names a session of a member of the room.
type memberLine struct {
	agent string                  // "" for a session that is no member's
	wake  bool                    // the room's own road wakes the member, by its own row
	room  gcSessionIdentityRecord // the session of that row, which the copy is held for
	// Without that session the copy is not held: why it is set aside.
	why, detail string
}

const detailNoRoomSession = "the member has no session for this room: no row of gc slack bind-company-agent names one"

// memberFor finds the member of the directory room whom a session works for: by the room's
// row, or by the row of the agent's direct messages. The member's line goes to the room
// row's session, by the room's own road, and to no other: not to the session for direct
// messages either, when the room's row is missing or names nobody. The room's road has the
// member on its record then, where it fails in sight or finds the session after all.
func (l *seatLine) memberFor(r *IngressReceipt, rec gcSessionIdentityRecord) (line memberLine, cause seatCause, open string) {
	dirRoom, ok := l.g.dirStore.Snapshot().RoomByChannel(l.origin.TeamID, l.origin.ChannelID)
	if !ok { // it was a room of the directory when the line came in
		return line, causeList, "the company directory does not have the room now, and nobody can say who its members are"
	}
	members, whole := l.g.memberSessions(l.cfg, dirRoom, sessionIdentityAskTimeout)
	i := slices.IndexFunc(members, func(m memberSessions) bool { return m.room.ID == rec.ID })
	if i < 0 {
		i = slices.IndexFunc(members, func(m memberSessions) bool { return m.dm.ID == rec.ID })
	}
	if i < 0 {
		if !whole {
			return line, causeGC, "gc did not say whom the room's members work as"
		}
		return line, "", ""
	}
	m := members[i]
	if !l.g.dirStore.Snapshot().IsMentionEligible(dirRoom, m.agent) {
		return memberLine{agent: m.agent, why: seatWhyNotMeant, detail: "the room lets no name wake this member"}, "", ""
	}
	if len(r.Targets) == 0 && !isTerminalStatus(r.Status) {
		return line, "", "the room has not chosen yet who gets the line"
	}
	line = memberLine{agent: m.agent, wake: true, why: seatWhyNotMeant, detail: "the room's own road has the line for the member"}
	switch {
	case m.far:
		return line, "", ""
	case m.session == "":
		line.why, line.detail = seatWhyRefused, detailNoRoomSession
		return line, "", ""
	}
	switch a := whoHas(l.cfg, m.session, sessionIdentityAskTimeout, true); a.word {
	case seatSilent:
		return memberLine{}, causeGC, "gc did not say who the room's session of the member is"
	case seatLives:
		line.room, line.why, line.detail = a.rec, "", ""
	}
	return line, "", ""
}

// memberSessions is a member of a directory room with the sessions of its two rows, which
// gc was asked about just now.
type memberSessions struct {
	agent    string
	session  string // the room row's, as it is spelled. "" when the room has no row for the member
	far      bool   // that row names a session of another city
	room, dm gcSessionIdentityRecord
}

func (g *companyGateway) memberSessions(cfg config, room *CompanyRoom, wait time.Duration) (members []memberSessions, whole bool) {
	var names []string
	dms := map[string]string{}
	for _, agent := range room.Members {
		m := memberSessions{agent: agent}
		if bd, ok := g.bindStore.Snapshot().BindingFor(room.Name, agent); ok && bd.Session != "" {
			if m.far = g.farCity(bd.City) != ""; !m.far {
				m.session, names = bd.Session, append(names, bd.Session)
			}
		}
		members = append(members, m)
		if g.dmBindStore != nil {
			if dm, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok && g.farCity(dm.City) == "" && dm.Session != "" {
				dms[agent], names = dm.Session, append(names, dm.Session)
			}
		}
	}
	recs, whole := sessionsOf(cfg, names, wait)
	for i := range members {
		members[i].room, members[i].dm = recs[members[i].session], recs[dms[members[i].agent]]
	}
	return members, whole
}

// namedMembers lists the members of a directory room that a person's line names without a
// mention, before the room chooses whom it wakes. A handle of the directory says it at
// once. For a display name gc is asked, no longer than a post waits: what it did not say
// by then the line's keeper settles, and wakes the member by the same road. A word that has
// its answer is not read again.
func (g *companyGateway) namedMembers(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage) (agents []string) {
	room, ok := dir.RoomByChannel(msg.TeamID, msg.ChannelID)
	if !ok || isBotAuthored(msg) {
		return nil
	}
	found := readSeats(g.cfg, g, room, slackMessageEvent{User: msg.UserID, Text: msg.Text, Channel: msg.ChannelID, TS: msg.TS}, false)
	agents = handledMembers(found)
	if r == nil || !r.asksSeats() {
		return agents
	}
	found = slices.DeleteFunc(found, func(m seatMatch) bool {
		return m.unread != "" || (!r.olderQuestions() && !slices.ContainsFunc(r.SeatAsked, m.touches))
	})
	var members []memberSessions
	answers := make([][]seatAnswer, len(found))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		members, _ = g.memberSessions(g.cfg, room, seatSessionLookupTimeout)
	}()
	for i, m := range found {
		refs := slices.DeleteFunc(slices.Clone(m.refs), func(n SeatAsk) bool {
			return n.member || slices.ContainsFunc(r.SeatNotes, func(note SeatNote) bool {
				return note.Not == n.Record && m.touches(SeatWord{At: note.At})
			})
		})
		answers[i] = make([]seatAnswer, len(refs))
		for k, n := range refs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				answers[i][k] = whoHas(g.cfg, n.Record, seatSessionLookupTimeout, false)
			}()
		}
	}
	wg.Wait()
	for _, at := range answers {
		if slices.ContainsFunc(at, func(a seatAnswer) bool { return a.word == seatSilent }) {
			continue
		}
		for _, i := range g.whoIsMeant(at) {
			for _, m := range members {
				if id := at[i].rec.ID; (id == m.room.ID || id == m.dm.ID) && !slices.Contains(agents, m.agent) {
					agents = append(agents, m.agent)
				}
			}
		}
	}
	slices.Sort(agents)
	return agents
}

// handledMembers are the members of the room that a line names by their own handles.
func handledMembers(found []seatMatch) (agents []string) {
	for _, n := range refsOf(found) {
		if n.member && !slices.Contains(agents, n.Agent) {
			agents = append(agents, n.Agent)
		}
	}
	return agents
}

// wakeMembers puts targets of the room's own road on its record for members that it did
// not choose, because gc could not say in time whom the line names.
func (g *companyGateway) wakeMembers(cur *IngressReceipt, agents []string, now time.Time) {
	dir := g.dirStore.Snapshot()
	room, ok := dir.RoomByChannel(cur.Origin.TeamID, cur.Origin.ChannelID)
	if !ok {
		return
	}
	for _, name := range agents {
		agent, ok := dir.AgentByName(name)
		woken := false
		for _, td := range cur.Targets {
			woken = woken || td.Agent == name
		}
		if !ok || woken {
			continue
		}
		g.ensureTargets(cur, room, []frozenWake{{Agent: *agent, Kind: wakeKindTargeted}}, g.bindStore.Snapshot(), now)
		cur.Status, cur.Reason = ingressStatusReceived, ""
	}
}

// noteWaiting tells about a held copy that cannot be posted yet, when it is due, and has the
// record say what it waits for.
func (l *seatLine) noteWaiting(session string, rec gcSessionIdentityRecord, row *SeatRow, cause seatCause, detail string, limit time.Duration, unknown bool) {
	if row.Told && row.Cause.ofSession() {
		cause = row.Cause // one answer that failed does not end what somebody was told about
	}
	told := l.late(seatWait{place: session, sessions: rec.names(), told: row.Told, before: row.Cause, limit: limit, cause: cause, open: detail, unknown: unknown})
	signed := row.Signed || mentionOnlyFailures.has(l.origin.ChannelID, l.origin.TS, session)
	cause = l.g.causes.about(l.g.causes.key(receiptID(l.origin), session), cause, row.Cause)
	if told == row.Told && signed == row.Signed && detail == row.Detail && cause == row.Cause {
		return
	}
	l.write(func(cur *IngressReceipt) {
		if at := cur.seatRow(session); at != nil {
			at.Told, at.Signed, at.Detail, at.Cause = told, signed, detail, cause
		}
	})
}

// tellUnboundMembers tells about the members that a person's line names by their handles and
// that have no session for the room: the room's own road has failed for them, in sight on the
// record, and nobody would hear of it.
func (g *companyGateway) tellUnboundMembers(r *IngressReceipt, room *CompanyRoom, msg CompanyMessage) {
	if isBotAuthored(msg) {
		return
	}
	for _, agent := range handledMembers(readSeats(g.cfg, g, room, slackMessageEvent{User: msg.UserID, Text: msg.Text, Channel: msg.ChannelID, TS: msg.TS}, false)) {
		if td, there := r.Targets[companyUnboundTargetKeyPrefix+agent]; there && td.Status == companyTargetFailed {
			g.tellEnded(g.cfg, "member "+agent, lateLineFacts{id: r.ID + ":" + agent, channel: r.Origin.ChannelID, ts: r.Origin.TS, thread: r.ThreadRootTS, detail: detailNoRoomSession, stopped: true}, false)
		}
	}
}
