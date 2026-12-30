package main

import (
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

// seat_order.go: in which order a seat reads its lines (gp-h9smd).
//
// A copy that is owed to an id has its place under that id, and no place is taken under a
// name. The adapter keeps in memory which records owe something, and asks the records: a
// place in memory only points at one. Before a newer copy goes to a session, two things are
// asked at that moment. Is an older copy for this id still not posted? May an older line,
// whose words gc has not placed yet, name this session? With a yes, and while nobody can
// tell, the newer one waits, five minutes at most from when it was ready.
//
// The other roads keep the order they have. Where one of them is held against a seat's copy
// both are compared by gc's id, asked at that moment.

// seatOrder is a gateway's part of it.
type seatOrder struct {
	mu    sync.Mutex
	owing map[string]ReceiptOrigin // the lines whose records owe a copy or ask a word
	waits map[string]seatHold      // the newer copies that wait
}

type seatHold struct {
	since time.Time
	room  *ReceiptOrigin // of a directory room's own road, which has to be woken
}

// noteOwing puts a line's record in sight of the newer ones.
func (g *companyGateway) noteOwing(origin ReceiptOrigin) {
	g.order.mu.Lock()
	defer g.order.mu.Unlock()
	if g.order.owing == nil {
		g.order.owing = map[string]ReceiptOrigin{}
	}
	g.order.owing[receiptID(origin)] = origin
}

// noteBatch says on the records of the lines that went into a room as one batch which batch
// that was: the time of its newest line, which stands in the last line of gc's reminder. gc
// has taken the batch by then. The text of a session's transcript alone never proves it.
func (g *companyGateway) noteBatch(channel, newest string, lines []string) {
	if g == nil || g.store() == nil {
		return
	}
	var owing []ReceiptOrigin
	g.order.mu.Lock()
	for _, o := range g.order.owing {
		if o.ChannelID == channel && slices.Contains(lines, o.TS) {
			owing = append(owing, o)
		}
	}
	g.order.mu.Unlock()
	for _, o := range owing {
		r, err := g.store().Get(o)
		if err == nil && r != nil && r.owesSeats() {
			err = g.commitReceipt(r, func(cur *IngressReceipt) { cur.SeatBatch = newest })
		}
		if err != nil { // the debt stays, and the line's own warning comes in its time
			log.Printf("named seat: chan=%s ts=%s the note of its batch could not be written: %v", o.ChannelID, o.TS, err)
		}
	}
}

func (g *companyGateway) forgetOwing(origin ReceiptOrigin) {
	g.order.mu.Lock()
	defer g.order.mu.Unlock()
	delete(g.order.owing, receiptID(origin))
}

// owesLine reports a line whose record owes something. Before the start has read the records
// the disk says it.
func (g *companyGateway) owesLine(origin ReceiptOrigin) bool {
	if g == nil {
		return false
	}
	g.order.mu.Lock()
	_, noted := g.order.owing[receiptID(origin)]
	g.order.mu.Unlock()
	store := g.store()
	if (!noted && g.seatPlaces.Load()) || store == nil {
		return false
	}
	r, err := store.Get(origin)
	return err != nil || (r != nil && r.owesSeats())
}

// olderOwing lists the lines before origin whose records are in sight, the oldest first.
func (g *companyGateway) olderOwing(origin ReceiptOrigin) (older []ReceiptOrigin) {
	g.order.mu.Lock()
	defer g.order.mu.Unlock()
	for _, o := range g.order.owing {
		if compareSlackTS(o.TS, origin.TS) < 0 {
			older = append(older, o)
		}
	}
	slices.SortFunc(older, func(a, b ReceiptOrigin) int { return compareSlackTS(a.TS, b.TS) })
	return older
}

// olderSeatLine reports whether a line of a named seat has to go to session, by gc's id of
// it, before the one of origin does. A record that cannot be read, and a word that nobody
// can place, may be this session's. A copy that is typed goes first when the conversation it
// was typed into is over without it, and one that is owed to an ended session of the same
// seat goes on to this one.
func (g *companyGateway) olderSeatLine(cfg config, origin ReceiptOrigin, session string) bool {
	store := g.store()
	if store == nil {
		return false
	}
	typed, others := map[string]openLine{}, []string{}
	for _, o := range g.olderOwing(origin) {
		r, posting, line, err := g.seatRecord(o, session)
		if err != nil || posting {
			return true
		}
		if r == nil || !r.owesSeats() {
			g.forgetOwing(o)
			continue
		}
		for _, row := range r.SeatRows {
			switch {
			case row.Session == "" || row.Edited:
			case row.Session != session:
				if !slices.Contains(others, row.Session) {
					others = append(others, row.Session)
				}
			case !row.went():
				return true
			case !line.typedAt.IsZero():
				typed[o.TS] = line
			}
		}
		if r.asksSeats() && g.mayName(cfg, r, session) {
			return true
		}
	}
	return debtGoesTo(cfg, others, session) || typedGoesFirst(cfg, session, typed)
}

// debtGoesTo reports whether what is owed to one of sessions goes on to the session to: it has
// ended, and gc's own records give both the same seat (stillThere).
func debtGoesTo(cfg config, sessions []string, to string) bool {
	var me sessionIdentityAnswer
	for _, id := range sessions {
		a := askGCSessionIdentity(cfg, id, seatSessionLookupTimeout)
		if a.unread() {
			return true // nobody can tell
		}
		if (a.found && a.rec.live()) || a.rec.Lasting == "" {
			continue
		}
		if me.rec.ID == "" {
			me = askGCSessionIdentity(cfg, to, seatSessionLookupTimeout)
		}
		if me.unread() || me.rec.Lasting == a.rec.Lasting {
			return true
		}
	}
	return false
}

// seatRecord reads the record of a line, and whether gc is working on its copy for session at
// this moment. The record of such a copy says "posted", and gc can still refuse it. typed says
// where this run typed the copy, when it can post it again. All are read as one: the line's
// worker changes them under the same lock.
func (g *companyGateway) seatRecord(origin ReceiptOrigin, session string) (r *IngressReceipt, posting bool, typed openLine, err error) {
	g.seatMu.Lock()
	l := g.seatLines[receiptID(origin)]
	g.seatMu.Unlock()
	if l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		posting, typed = l.posting[session], l.typed[session]
	}
	r, err = g.store().Get(origin)
	return r, posting, typed, err
}

// openFor lists the other lines that have an open copy for session, the oldest first.
func (g *companyGateway) openFor(session string, but ReceiptOrigin) (lines []ReceiptOrigin) {
	g.order.mu.Lock()
	for _, o := range g.order.owing {
		if o != but {
			lines = append(lines, o)
		}
	}
	g.order.mu.Unlock()
	lines = slices.DeleteFunc(lines, func(o ReceiptOrigin) bool {
		r, err := g.store().Get(o)
		return err != nil || r == nil || r.seatRow(session) == nil
	})
	slices.SortFunc(lines, func(a, b ReceiptOrigin) int { return compareSlackTS(a.TS, b.TS) })
	return lines
}

// mayName reports whether an open word of the line r may mean session. It makes the same
// reading as the line's keeper, and starts no seat for it.
func (g *companyGateway) mayName(cfg config, r *IngressReceipt, session string) bool {
	g.seatMu.Lock()
	l := g.seatLines[receiptID(r.Origin)]
	g.seatMu.Unlock()
	if l == nil || r.olderQuestions() {
		return true
	}
	t, _, _ := l.standing(r)
	room := l.room()
	if t == nil || (l.company && room == nil) {
		return true
	}
	whose := noGroup
	if !l.company {
		whose = groupOf(cfg, t.ev)
	}
	switch whose {
	case groupUnread:
		return true
	case groupOfSeat:
		return false
	}
	var records []string
	for _, m := range readSeats(cfg, g, room, t.ev, !l.company) {
		for _, w := range r.SeatAsked {
			if !m.touches(w) {
				continue
			}
			if m.unread != "" {
				return true
			}
			for _, n := range m.refs {
				if !n.member && !(n.Bare && whose == groupOfPeople) && !slices.Contains(r.SeatNotes, SeatNote{At: w.At, Not: n.Record}) {
					records = append(records, n.Record)
				}
			}
		}
	}
	slices.Sort(records)
	records = slices.Compact(records)
	answers := make([]seatAnswer, len(records))
	var wg sync.WaitGroup
	for i, record := range records {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = whoHas(cfg, record, seatSessionLookupTimeout, false)
		}()
	}
	wg.Wait()
	return slices.ContainsFunc(answers, func(a seatAnswer) bool {
		return a.word == seatSilent || (a.word == seatLives && a.rec.ID == session)
	})
}

// waitsFor holds a copy back while older says so, five minutes at most from the first time.
// Then it goes, and the older line keeps its own tries.
func (g *companyGateway) waitsFor(key string, room *ReceiptOrigin, now time.Time, older func() bool) bool {
	g.order.mu.Lock()
	first, held := g.order.waits[key]
	g.order.mu.Unlock()
	if (held && now.Sub(first.since) >= companyUnreadAge) || !older() {
		return false
	}
	if held {
		return true
	}
	g.order.mu.Lock()
	defer g.order.mu.Unlock()
	if g.order.waits == nil {
		g.order.waits = map[string]seatHold{}
	}
	for k, h := range g.order.waits { // what is long over
		if now.Sub(h.since) > companyMentionOnlyReplayMaxAge {
			delete(g.order.waits, k)
		}
	}
	g.order.waits[key] = seatHold{since: now, room: room}
	return true
}

// seatFollowersGo has the directory rooms' road try the lines again that waited for a seat's
// copy: one is through. The other roads try by themselves every few seconds.
func (g *companyGateway) seatFollowersGo() {
	store := g.store()
	if store == nil || !g.barrier.Load() || (g.cfg.draining != nil && g.cfg.draining.Load()) {
		return
	}
	var rooms []ReceiptOrigin
	g.order.mu.Lock()
	for _, h := range g.order.waits {
		if h.room != nil && !slices.Contains(rooms, *h.room) {
			rooms = append(rooms, *h.room)
		}
	}
	g.order.mu.Unlock()
	for _, origin := range rooms {
		if r, err := store.Get(origin); err == nil && r != nil && !isTerminalStatus(r.Status) {
			g.triggerDelivery(origin)
		}
	}
}

// olderSeatCopyFirst is the question of the other roads: a line of theirs is to go to a
// session that they call by name. gc is asked whose the name is only when an older line of a
// seat is in sight.
func (g *companyGateway) olderSeatCopyFirst(cfg config, origin ReceiptOrigin, name string, room *ReceiptOrigin, now time.Time) bool {
	if g == nil || len(g.olderOwing(origin)) == 0 {
		return false
	}
	return g.waitsFor(receiptID(origin)+"|"+name, room, now, func() bool {
		a := askGCSessionIdentity(cfg, name, seatSessionLookupTimeout)
		return a.failed || (a.found && a.rec.live() && g.olderSeatLine(cfg, origin, a.rec.ID))
	})
}

// olderFirst is the question of a seat's own copy: an older line for the session, of any
// road.
func (l *seatLine) olderFirst(session string) bool {
	return l.g.waitsFor(receiptID(l.origin)+"|"+session, nil, mentionOnlyNow(), func() bool {
		return l.g.olderSeatLine(l.cfg, l.origin, session) || l.g.olderRoadLine(l.cfg, l.origin, session)
	})
}

// olderRoadLine reports an older line of another road on its way to session: a directory
// room's, or a listener's. Those roads call the session by their registrations, so gc is
// asked whose each of these names is.
func (g *companyGateway) olderRoadLine(cfg config, origin ReceiptOrigin, session string) bool {
	rooms, listeners := g.heldNamesBefore(origin), cfg.mentionOnlyOrder.sessionsBefore(origin.TS)
	names := slices.Clone(listeners)
	for _, name := range rooms {
		names = append(names, name)
	}
	if len(names) == 0 {
		return false
	}
	recs, whole := sessionsOf(cfg, names, seatSessionLookupTimeout)
	for key, name := range rooms {
		if recs[name].ID == session && g.heldBefore(key, origin) {
			return true
		}
	}
	for _, name := range listeners {
		if recs[name].ID == session && olderMentionOnlyFirst(cfg, name, origin.TS) {
			return true
		}
	}
	return !whole
}

// heldNamesBefore lists the sessions of this city for which the directory rooms' road has an
// older line, by the key of its index.
func (g *companyGateway) heldNamesBefore(origin ReceiptOrigin) map[string]string {
	names := map[string]string{}
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	for key, lines := range g.held {
		city, session, _ := strings.Cut(key, "\x00")
		for _, l := range lines {
			if g.farCity(city) == "" && olderLine(l.origin, origin) {
				names[key] = session
				break
			}
		}
	}
	return names
}

// sessionsBefore lists the sessions that have an open line older than ts, as the
// registrations spell them.
func (m *mentionOnlyOrder) sessionsBefore(ts string) (names []string) {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, lines := range m.open {
		for other := range lines {
			if compareSlackTS(other, ts) < 0 {
				names = append(names, name)
				break
			}
		}
	}
	return names
}
