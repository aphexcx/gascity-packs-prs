package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// seat_keeper.go: works on the copies that a line owes to the seats it names (seat_rows.go)
// until each is delivered or set aside.
//
// One keeper has a line, in one run of the adapter. It asks gc whose each name is, looks
// whether another road brings the line to that session anyway, posts the copy to the
// session's id by the mention-only road, and looks for it there. What it learns goes into
// the line's record, and the next run goes on from there.
//
// The clocks count from the line's arrival, also after a restart. A person is told, by the
// sign on the line and a mail, no later than on the other roads: after five minutes when gc
// does not answer (companyUnreadAge, main's age for a line that gc refuses), after ten when
// another road has the line (companyLateLineAge, main's for a post without a known end).

// seatNote stands before the text of a named seat's own copy.
const seatNote = "[Targeted: this message names you]\n"

// seatLine is a line whose copies a keeper works on.
type seatLine struct {
	g       *companyGateway
	cfg     config
	origin  ReceiptOrigin
	ev      slackMessageEvent
	inbound externalInboundMessage
	since   time.Time
	company bool // of a directory room
	resumed bool // an earlier run, or an event that was shed, left it

	mu    sync.Mutex
	roads []*seatRoad
	kept  map[string]bool // the sessions whose rows have a worker now
	ready func() bool
	wg    sync.WaitGroup
}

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

// endRoads says how the listeners' copies of an event ended.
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

// ---- admission ----

// seatsOfRoomLine lists the names in a line of a room outside the directory, by the
// adapter's records and without asking anybody.
func seatsOfRoomLine(cfg config, ev slackMessageEvent) []SeatAsk {
	if (ev.Type != "message" && ev.Type != "app_mention") || (ev.Subtype != "" && ev.Subtype != "file_share") || ev.TS == "" ||
		slackKindFromChannelType(ev.ChannelType, ev.Channel) != "room" {
		return nil
	}
	if cfg.handlePrefix != "" {
		if _, _, launches := parseDoubleHandlePrefix(ev.Text, cfg.handlePrefix); launches {
			return nil // that line starts a session of its own
		}
	}
	names := seatsNamed(cfg, cfg.companyGateway, nil, ev, true)
	if len(names) == 0 {
		return nil
	}
	switch groupOf(cfg, ev) {
	case groupOfSeat:
		return nil // company_mpim.go
	case groupOfPeople:
		return slices.DeleteFunc(names, func(n SeatAsk) bool { return n.Bare })
	}
	return names
}

// admitSeats puts the names of such a line on record, before Slack has its answer. The
// record has none of the line's text. When it cannot be written the room's own copy goes
// on all the same, and processSlackEvent tries again.
func (g *companyGateway) admitSeats(cfg config, env slackEventEnvelope) {
	var ev slackMessageEvent
	if g == nil || env.Type != "event_callback" || json.Unmarshal(env.Event, &ev) != nil {
		return
	}
	ev.Text = redactInboundText(ev.Text)
	if names := seatsOfRoomLine(cfg, ev); len(names) > 0 {
		g.admitSeatNames(cfg, env, ev, names)
	}
}

func (g *companyGateway) admitSeatNames(cfg config, env slackEventEnvelope, ev slackMessageEvent, names []SeatAsk) *IngressReceipt {
	store := g.store()
	if store == nil {
		log.Printf("named seat: chan=%s ts=%s no store for the line's record", ev.Channel, ev.TS)
		return nil
	}
	root := ev.TS
	if ev.ThreadTS != "" {
		root = ev.ThreadTS
	}
	r := &IngressReceipt{Origin: seatOrigin(cfg, env.TeamID, ev), EventID: env.EventID, APIAppID: env.APIAppID, Kind: receiptKindSeats, ThreadRootTS: root,
		Status: ingressStatusNoDelivery, Reason: "the line names seats", ReceivedAt: mentionOnlyNow().UTC(), SeatRows: askedRows(names)}
	created, existing, err := store.Admit(r)
	if err != nil {
		log.Printf("named seat: chan=%s ts=%s the line's record could not be written: %v", ev.Channel, ev.TS, err)
		return nil
	}
	if !created {
		return existing // Slack's other copy of the line, or a redelivery
	}
	placeNames(cfg, names, ev.TS)
	return r
}

func seatOrigin(cfg config, team string, ev slackMessageEvent) ReceiptOrigin {
	return ReceiptOrigin{TeamID: cmp.Or(team, cfg.accountID), ChannelID: ev.Channel, TS: ev.TS}
}

// placeNames gives a line its place in the order of each seat it names, before gc is
// asked: under the adapter's record of the name, and under what that session was called
// when gc was asked last. That only orders lines. None is sent by it.
func placeNames(cfg config, names []SeatAsk, ts string) {
	for _, n := range names {
		if n.member {
			continue
		}
		known := []string{n.Record}
		if id, rec, ok := cfg.identities.sessionCalled([]string{n.Record}); ok {
			known = append(known, id, rec.Alias, rec.SessionName)
		}
		known = slices.DeleteFunc(known, func(name string) bool { return name == "" })
		cfg.mentionOnlyOrder.place(n.Record, ts, known...)
		cfg.mentionOnlyOrder.set(n.Record, ts, true)
	}
}

// ---- the start of the work ----

// eventAtWork says that an event of the line is being worked on until the function it returns
// is called. The event gives the line to a keeper that knows its other roads, however long
// its files take to load: till then the sweep leaves the line alone.
func (g *companyGateway) eventAtWork(cfg config, team string, ev slackMessageEvent) (done func()) {
	if g == nil {
		return func() {}
	}
	id := receiptID(seatOrigin(cfg, team, ev))
	count := func(n int) {
		g.seatMu.Lock()
		defer g.seatMu.Unlock()
		if g.seatEvents == nil {
			g.seatEvents = map[string]int{}
		}
		if g.seatEvents[id] += n; g.seatEvents[id] == 0 {
			delete(g.seatEvents, id)
		}
	}
	count(1)
	return func() { count(-1) }
}

func (g *companyGateway) hasEventAtWork(r *IngressReceipt) bool {
	g.seatMu.Lock()
	defer g.seatMu.Unlock()
	return g.seatEvents[receiptID(r.Origin)] > 0
}

// newRoomSeatLine is the line of an event outside the directory's rooms. Its record was
// written before Slack had its answer. When that failed the keeper goes on trying.
func newRoomSeatLine(cfg config, env slackEventEnvelope, ev slackMessageEvent, names []SeatAsk) *seatLine {
	l := &seatLine{g: cfg.companyGateway, cfg: cfg, origin: seatOrigin(cfg, env.TeamID, ev), ev: ev, since: mentionOnlyNow()}
	written := l.g.admitSeatNames(cfg, env, ev, names) != nil
	l.ready = func() bool {
		for step := 0; !written; step++ {
			if written = l.g.admitSeatNames(cfg, env, ev, names) != nil; !written && !l.pause(step) {
				return false
			}
		}
		return true
	}
	return l
}

// begin gives the line to its keeper, with the roads that the event has so far, and
// returns those.
func (l *seatLine) begin() []*seatRoad {
	if l == nil {
		return nil
	}
	roads := slices.Clone(l.roads)
	l.g.takeSeatLine(l, l.ready)
	return roads
}

// takeSeatLine gives the line to one keeper of this run. When it has one already, the roads
// of this copy of the event are added to that one's. ready makes the line ready to work on,
// and reports false when nothing is left to do.
func (g *companyGateway) takeSeatLine(l *seatLine, ready func() bool) {
	id := receiptID(l.origin)
	g.seatMu.Lock()
	defer g.seatMu.Unlock()
	if at := g.seatLines[id]; at != nil {
		at.mu.Lock()
		defer at.mu.Unlock()
		at.roads = append(at.roads, l.roads...)
		return
	}
	if g.seatLines == nil {
		g.seatLines = map[string]*seatLine{}
	}
	l.g, l.kept = g, map[string]bool{}
	g.seatLines[id] = l
	dispatchInflightWG.Add(1)
	g.deliverWG.Add(1)
	g.mentionOnlyWG.Add(1)
	go func() {
		defer dispatchInflightWG.Done()
		defer g.deliverWG.Done()
		defer g.mentionOnlyWG.Done()
		defer func() {
			g.seatMu.Lock()
			defer g.seatMu.Unlock()
			delete(g.seatLines, id)
		}()
		if (g.mentionOnlyLaneStart == nil || g.mentionOnlyLaneStart()) && (!l.company || g.waitForStart()) && ready() {
			l.work()
		}
	}()
}

func (l *seatLine) work() {
	r := l.read()
	if r == nil || !r.owesSeats() {
		return
	}
	l.since = r.ReceivedAt
	words := map[int][]SeatAsk{}
	for _, row := range r.SeatRows {
		if row.asked() {
			words[row.Names[0].Word] = append(words[row.Names[0].Word], row.Names[0])
			continue
		}
		l.keep(row.Session)
	}
	for _, names := range words {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			l.settleWord(names)
		}()
	}
	l.wg.Wait()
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
			gone := l.row(session, SeatAsk{}) == nil
			if gone { // a held line keeps its place to the end
				l.cfg.mentionOnlyOrder.leave(session, l.origin.TS)
			}
			if gone || (l.cfg.draining != nil && l.cfg.draining.Load()) {
				delete(l.kept, session)
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
		}
	}()
}

func (l *seatLine) load() (*IngressReceipt, error) {
	store := l.g.store()
	if store == nil {
		return nil, errors.New("no store")
	}
	return store.Get(l.origin)
}

// read gives the line's record, or nil when it is not there or cannot be read.
func (l *seatLine) read() *IngressReceipt {
	r, err := l.load()
	if err != nil {
		log.Printf("named seat: chan=%s ts=%s the line's record cannot be read: %v", l.origin.ChannelID, l.origin.TS, err)
	}
	return r
}

// write changes the record in one update. A change that cannot be written is tried again
// until the adapter stops: the record on the disk still has the row as it was.
func (l *seatLine) write(change func(cur *IngressReceipt)) bool {
	for {
		r, err := l.load()
		if err == nil && r == nil {
			return false // somebody took the record away
		}
		if err == nil {
			err = l.g.commitReceipt(r, change)
		}
		if err == nil {
			return true
		}
		log.Printf("named seat: chan=%s ts=%s the line's record could not be written: %v", l.origin.ChannelID, l.origin.TS, err)
		if !mentionOnlySleep(l.cfg, companyMentionOnlyRetryBackoff[0]) {
			return false
		}
	}
}

func (l *seatLine) age() time.Duration { return mentionOnlyNow().Sub(l.since) }

// pause waits for the next step of a row, and reports false when the adapter stops.
func (l *seatLine) pause(step int) bool {
	return mentionOnlySleep(l.cfg, retryLadderDelay(companyMentionOnlyRetryBackoff, step, 0))
}

// ---- asked: whose the name is ----

// settleWord finds out whom one written name means. Several records can have it: nothing
// is decided between them while gc is silent about one.
func (l *seatLine) settleWord(names []SeatAsk) {
	for step := 0; ; step++ {
		r := l.read()
		if r != nil && !slices.ContainsFunc(names, func(n SeatAsk) bool { return r.seatRow("", n) != nil }) {
			for _, n := range names { // a command ended them
				l.cfg.mentionOnlyOrder.leave(n.Record, l.origin.TS)
			}
			return
		}
		open := l.tryWord(names)
		if open == "" {
			return
		}
		if l.age() >= companyMentionOnlyReplayMaxAge {
			l.endWord(names, seatWhyADay, open)
			return
		}
		l.noteAsked(names, open)
		if !l.pause(step) {
			return
		}
	}
}

// tryWord returns what is still open, or "" when the name is settled.
func (l *seatLine) tryWord(names []SeatAsk) (open string) {
	if !l.company {
		switch groupOf(l.cfg, l.ev) {
		case groupUnread:
			return "nobody said yet what kind of conversation this is"
		case groupOfSeat:
			l.endWord(names, seatWhyNotMeant, "the conversation is a seat app's group")
			return ""
		case groupOfPeople:
			if names[0].Bare { // what people say there about a seat is not for the seat
				l.endWord(names, seatWhyNotMeant, "a name without its sign, in a group of people")
				return ""
			}
		}
	}
	answers := make([]seatAnswer, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = whoHas(l.cfg, n.Record, sessionIdentityAskTimeout, true)
		}()
	}
	wg.Wait()
	for i, a := range answers {
		if a.word == seatSilent {
			return "gc did not say whose the name " + names[i].Name + " is"
		}
	}
	meant := l.g.whoIsMeant(answers)
	if len(meant) == 0 {
		for i, n := range names {
			if answers[i].rec.Lasting == "" { // the city can configure a seat again
				l.cfg.identities.end(n.Record)
			}
		}
		l.endWord(names, seatWhyEnded, "the session has ended, and gc's record of it names no other")
		return ""
	}
	to := make([]gcSessionIdentityRecord, len(names)) // without an id: somebody else is meant
	var wakes []string                                // the members that the room's road has to wake for this name
	for _, i := range meant {
		to[i] = answers[i].rec
		if l.company {
			room, agent, open := l.memberFor(answers[i].rec)
			switch {
			case open != "":
				return open
			case agent != "" && room.ID == "": // the row of the room keeps it from waking
				to[i] = room
			case agent != "":
				to[i], wakes = room, append(wakes, agent)
			}
		}
	}
	now := mentionOnlyNow()
	if !l.write(func(cur *IngressReceipt) {
		for i, n := range names {
			if to[i].ID != "" {
				cur.holdSeat(n, to[i].ID)
			} else {
				cur.endSeatRow("", n, seatSetAside, seatWhyNotMeant, "", now)
			}
		}
		l.g.wakeMembers(cur, wakes, l.g.now().UTC())
	}) {
		return ""
	}
	if len(wakes) > 0 {
		l.g.triggerDelivery(l.origin)
	}
	heir := "" // has the sign of a record that is not meant
	if i := slices.IndexFunc(to, func(r gcSessionIdentityRecord) bool { return r.ID != "" }); i >= 0 {
		heir = to[i].ID
	}
	for i, n := range names {
		if to[i].ID == "" {
			l.cfg.mentionOnlyOrder.leave(n.Record, l.origin.TS)
			if heir != "" {
				mentionOnlyFailures.rename(l.origin.ChannelID, l.origin.TS, n.Record, heir)
			} else {
				l.dropSign(n.Record)
			}
			continue
		}
		log.Printf("named seat: chan=%s ts=%s the name %q is session %s", l.origin.ChannelID, l.origin.TS, n.Name, to[i].ID)
		l.cfg.identities.remember(to[i])
		l.cfg.mentionOnlyOrder.place(n.Record, l.origin.TS, to[i].names()...)
		mentionOnlyFailures.rename(l.origin.ChannelID, l.origin.TS, n.Record, to[i].ID)
		l.keep(to[i].ID)
	}
	return ""
}

// whoIsMeant says which of the live sessions that share a written name the line is for. A
// worker that posts under a seat's name leaves the line to the seat, and a seat that only
// posts by another one's app leaves it to the others.
func (g *companyGateway) whoIsMeant(answers []seatAnswer) (meant []int) {
	for i, a := range answers {
		if a.word == seatLives {
			meant = append(meant, i)
		}
	}
	for _, behind := range []func(gcSessionIdentityRecord) bool{
		func(r gcSessionIdentityRecord) bool { return !r.isSeat() },
		func(r gcSessionIdentityRecord) bool { return g.onlyPosts(r.names()) },
	} {
		first := slices.DeleteFunc(slices.Clone(meant), func(i int) bool { return behind(answers[i].rec) })
		if len(first) > 0 {
			meant = first
		}
	}
	return meant
}

// onlyPosts reports whether a posts-only row names the session.
func (g *companyGateway) onlyPosts(names []string) bool {
	if g == nil || g.bindStore == nil || g.bindStore.Snapshot() == nil {
		return false
	}
	rows := g.bindStore.Snapshot().postsOnly
	return slices.ContainsFunc(names, func(n string) bool { return rows[canonicalSessionKey(n)] != "" })
}

// noteAsked tells about a written name that is asked for too long, once whatever number of
// records have it.
func (l *seatLine) noteAsked(names []SeatAsk, detail string) {
	first := l.row("", names[0])
	if first == nil {
		return
	}
	told := l.late(names[0].Record, []string{names[0].Record}, first.Told, companyUnreadAge, detail, false)
	for _, n := range names[1:] {
		l.cfg.mentionOnlyOrder.set(n.Record, l.origin.TS, l.age() < companyUnreadAge)
	}
	if told == first.Told && detail == first.Detail {
		return
	}
	l.write(func(cur *IngressReceipt) {
		for _, n := range names {
			if at := cur.seatRow("", n); at != nil {
				at.Told, at.Detail = told, detail
			}
		}
	})
}

// endWord sets the rows of a written name aside.
func (l *seatLine) endWord(names []SeatAsk, why, detail string) {
	now := mentionOnlyNow()
	if !l.write(func(cur *IngressReceipt) {
		for _, n := range names {
			cur.endSeatRow("", n, seatSetAside, why, detail, now)
		}
	}) {
		return
	}
	for i, n := range names {
		l.cfg.mentionOnlyOrder.leave(n.Record, l.origin.TS)
		log.Printf("named seat: chan=%s ts=%s the copy for %q is set aside: %s, %s", l.origin.ChannelID, l.origin.TS, n.Name, why, detail)
		if i == 0 { // one mail for one written name
			l.tellEnd(n.Record, []string{n.Record}, why, detail, false)
		}
	}
}

func (l *seatLine) row(session string, name SeatAsk) *SeatRow {
	if r := l.read(); r != nil {
		return r.seatRow(session, name)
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
func (l *seatLine) deliver(session string) {
	var t *mentionOnlyTarget
	defer func() {
		if t != nil { // the next worker for this session takes the claim anew
			l.cfg.channelClaims.forget(t.claimKey(l.origin.ChannelID, l.origin.TS))
		}
	}()
	for step := 0; ; step++ {
		r := l.read()
		if r == nil || r.seatRow(session, SeatAsk{}) == nil {
			l.cfg.mentionOnlyOrder.leave(session, l.origin.TS)
			if r != nil && r.seatHasIt(session) {
				l.dropSign(session) // a later name of the line brought one along
			}
			return
		}
		row := r.seatRow(session, SeatAsk{})
		rec, open := l.stillThere(session, t)
		if rec == nil && open == "" {
			return // it has ended, and the row with it
		}
		if rec == nil {
			l.noteWaiting(session, gcSessionIdentityRecord{ID: session}, row, open, companyUnreadAge, false)
		} else if t == nil {
			if t, open = l.startRow(session, *rec, row); t == nil && open == "" {
				return
			}
		}
		if rec != nil && t != nil {
			through, anew := l.step(session, t)
			if through {
				return
			}
			if anew {
				t = nil
			}
		} else if l.age() >= companyMentionOnlyReplayMaxAge {
			l.setAside(session, seatWhyADay, open, t)
			return
		}
		if !l.pause(step) {
			return
		}
	}
}

// startRow gives the row to the mention-only road, unless another road has the line for the
// session: open says then what the row waits for. Neither means that the row is through.
func (l *seatLine) startRow(session string, rec gcSessionIdentityRecord, row *SeatRow) (t *mentionOnlyTarget, open string) {
	if row.Held == seatPosted || row.Held == seatTyped {
		return l.target(*row, rec, coverNone), "" // an earlier run did: look for it
	}
	inMemory, onRecord := l.roadsNow()
	cover, open := l.cover(session)
	if noted := l.row(session, SeatAsk{}); noted != nil { // elsewhere
		row = noted
	}
	switch cover {
	case coverSilent:
		l.noteWaiting(session, rec, row, open, companyUnreadAge, false)
		return nil, open
	case coverComes:
		l.noteWaiting(session, rec, row, open, companyLateLineAge, true)
		return nil, open
	case coverOwn:
		l.noteWaiting(session, rec, row, open, companyMentionOnlyReplayMaxAge, true)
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
	return l.target(*row, rec, cover), ""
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
		row := cur.seatRow(session, SeatAsk{})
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
			if err != nil || r == nil {
				return false, true
			}
			if own, known = g.seatHasTheLine(r, session); known || mentionOnlyNow().Sub(began) >= companyUnreadAge {
				return own, true
			}
			if !mentionOnlySleep(cfg, retryLadderDelay(companyMentionOnlyRetryBackoff, step, 0)) {
				return false, false
			}
		}
	}
}

// target is the row for the mention-only road. The road goes by the session's id alone. Its
// names stand beside it for the logs that a reply is found by.
func (l *seatLine) target(row SeatRow, rec gcSessionIdentityRecord, cover seatCover) *mentionOnlyTarget {
	t := &mentionOnlyTarget{binding: mentionOnlyBinding{SessionID: row.Session, SessionName: rec.Alias},
		reason: mentionOnlyReasonNamed, claimSessionID: "seat|" + row.Session, cameIn: l.since, retried: row.Held == seatRefused, cutBefore: row.BehindCut, again: row.Again, once: row.NoRepost, inPane: row.InPane, detail: row.Detail,
		match: seatLineMatch(l.inbound), earlier: MentionOnlyPendingTarget{TypedAt: row.TypedAt, TypedInto: row.TypedInto, PastQueue: row.PastQueue, Told: row.Told}}
	if rec.Name != "" {
		t.binding.Aliases = []string{rec.Name}
	}
	switch {
	case row.Held == seatPosted, row.Held == seatTyped, cover == coverMaybe, row.Elsewhere && l.resumed:
		t.replayed = true // look for it first
	case cover == coverCame:
		t.replayed, t.earlier.TypedAt = true, mentionOnlyNow()
	}
	return t
}

// step takes the next step with the copy. through says that the row has ended, and anew
// that the copy is to begin again.
func (l *seatLine) step(session string, t *mentionOnlyTarget) (through, anew bool) {
	lane := mentionOnlyLane{name: "named seat:", confirm: mentionOnlyConfirmFor(l.cfg), person: true, gateway: l.g, durable: true, seat: true,
		onOpen:    func(t mentionOnlyTarget) { l.note(session, t) },
		stillOwed: func() bool { r := l.read(); return r == nil || r.seatRow(session, SeatAsk{}) != nil }}
	o := deliverMentionOnlyEach(l.cfg, []mentionOnlyTarget{*t}, l.inbound, lane)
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
	switch rec, open := l.stillThere(session, nil); {
	case rec == nil && open == "":
		return true, false
	case rec == nil:
		return false, true
	}
	why := seatWhyRefused
	if l.age() >= companyMentionOnlyReplayMaxAge {
		why = seatWhyADay
	}
	l.setAside(session, why, t.detail, t)
	return true, false
}

// note puts on record what the lane knows about the copy now. It runs before each post.
func (l *seatLine) note(session string, t mentionOnlyTarget) {
	l.write(func(cur *IngressReceipt) {
		if row := cur.seatRow(session, SeatAsk{}); row != nil {
			row.take(t)
		}
	})
}

func (l *seatLine) delivered(session, detail string) {
	now := mentionOnlyNow()
	l.write(func(cur *IngressReceipt) { cur.endSeatRow(session, SeatAsk{}, seatDelivered, "", detail, now) })
	l.cfg.mentionOnlyOrder.leave(session, l.origin.TS)
	l.dropSign(session)
	log.Printf("named seat: chan=%s ts=%s session=%s has the line %s", l.origin.ChannelID, l.origin.TS, session, detail)
}

// dropSign takes the sign that place put on the line off again.
func (l *seatLine) dropSign(place string) {
	if mentionOnlyFailures.recovered(l.origin.ChannelID, l.origin.TS, place) {
		clearMentionOnlyDispatchFailure(l.cfg.slackBotToken, l.origin.ChannelID, l.origin.TS)
	}
}

func (l *seatLine) setAside(session, why, detail string, t *mentionOnlyTarget) {
	now, ended := mentionOnlyNow(), false
	if !l.write(func(cur *IngressReceipt) {
		ended = cur.endSeatRow(session, SeatAsk{}, seatSetAside, why, detail, now) || ended
	}) {
		return
	}
	l.cfg.mentionOnlyOrder.leave(session, l.origin.TS)
	if !ended {
		return // a command did it meanwhile
	}
	log.Printf("named seat: chan=%s ts=%s session=%s the copy is set aside: %s, %s", l.origin.ChannelID, l.origin.TS, session, why, detail)
	posted := t != nil && t.mayHaveLanded()
	names := []string{session}
	if t != nil {
		names = t.binding.logKeys()
	}
	l.tellEnd(session, names, why, detail, posted)
}

// stillThere asks gc about the row's session. When it has ended, the line is looked for in
// it once more, and else the debt goes where gc's own record of it leads: rec is nil then
// and open is empty. open says what gc did not answer.
func (l *seatLine) stillThere(session string, t *mentionOnlyTarget) (rec *gcSessionIdentityRecord, open string) {
	a := askGCSessionIdentity(l.cfg, session, sessionIdentityAskTimeout)
	switch {
	case a.found && a.rec.live():
		return &a.rec, ""
	case a.unread():
		return nil, "gc did not say whether session " + session + " is there"
	}
	if t != nil && t.mayHaveLanded() {
		if where, _, _ := t.open.look(l.cfg, session, l.inbound, mentionOnlyNow()); where == lineLanded {
			l.delivered(session, "")
			return nil, ""
		}
	}
	next := successorOf(l.cfg, a.rec, time.Now().Add(sessionIdentityAskTimeout), true)
	switch next.word {
	case seatSilent:
		return nil, "session " + session + " has ended, and gc did not say who has the seat now"
	case seatNobody:
		l.setAside(session, seatWhyEnded, "the session has ended, and gc's record of it names no other", t)
		return nil, ""
	}
	if next.rec.ID == session {
		return &next.rec, "" // gc opened it again since the first question
	}
	now := mentionOnlyNow()
	if !l.write(func(cur *IngressReceipt) { cur.handSeatOver(session, next.rec.ID, now) }) {
		return nil, ""
	}
	log.Printf("named seat: chan=%s ts=%s session %s has ended, its line goes to %s", l.origin.ChannelID, l.origin.TS, session, next.rec.ID)
	l.cfg.mentionOnlyOrder.place(session, l.origin.TS, next.rec.names()...)
	mentionOnlyFailures.rename(l.origin.ChannelID, l.origin.TS, session, next.rec.ID)
	l.keep(next.rec.ID)
	return nil, ""
}

// ---- who else brings the line ----

// cover finds out whether another road brings the line to the session. Roads are compared
// by gc's ids alone, asked at this moment.
func (l *seatLine) cover(session string) (seatCover, string) {
	if l.company {
		return l.coverInRoom(session)
	}
	if cover, open := l.coverByRoads(session); cover != coverNone {
		return cover, open
	}
	// In this order: gc gives a new room to its default seat while it takes the room's copy.
	through := l.cfg.deliveredIDs.seen("", l.origin.ChannelID, l.origin.TS)
	ids, nobody, whole := roomReaders(l.cfg, l.origin.ChannelID)
	late := l.age() >= companyLateLineAge // from then on a second copy is better than none
	switch {
	case slices.Contains(ids, session) && through:
		return coverCame, ""
	case slices.Contains(ids, session) && (l.resumed || late):
		return coverMaybe, ""
	case slices.Contains(ids, session):
		l.elsewhere(session, false)
		return coverComes, "the seat reads the room, whose own copy is not through"
	case !whole:
		return coverSilent, "gc did not say who reads the room"
	case nobody && !through && !late:
		return coverComes, "gc may give the room to the seat with the room's own copy, which is not through"
	}
	return coverNone, ""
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
func (l *seatLine) coverInRoom(session string) (seatCover, string) {
	r := l.read()
	switch {
	case r == nil:
		return coverSilent, "the line's record cannot be read"
	case len(r.Targets) == 0 && !isTerminalStatus(r.Status):
		// However long that takes: without its word the seat may get the line twice.
		return coverComes, "the room has not chosen yet who gets the line"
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
			return comes[name], "the room's own road brings the line, and is not through"
		}
	}
	if !whole {
		return coverSilent, "gc did not say whom the room's own road goes to"
	}
	return coverNone, ""
}

// elsewhere notes that another road had the line for the session, and whether that road told
// somebody that it is late.
func (l *seatLine) elsewhere(session string, told bool) {
	if row := l.row(session, SeatAsk{}); row != nil && (!row.Elsewhere || (told && !row.Told)) {
		l.write(func(cur *IngressReceipt) {
			if row := cur.seatRow(session, SeatAsk{}); row != nil {
				row.Elsewhere, row.Told = true, row.Told || told
			}
		})
	}
}

// ---- directory rooms ----

// memberFor finds the member of the directory room whom a session works for: by the room's
// row, or by the row of the agent's direct messages. The member's line goes to the room
// row's session, by the room's own road. Without an agent the session is no member's. room
// is empty when the room lets no name wake that member.
func (l *seatLine) memberFor(rec gcSessionIdentityRecord) (room gcSessionIdentityRecord, agent, open string) {
	dirRoom, ok := l.g.dirStore.Snapshot().RoomByChannel(l.origin.TeamID, l.origin.ChannelID)
	if !ok {
		return room, "", ""
	}
	members, whole := l.g.memberSessions(l.cfg, dirRoom, sessionIdentityAskTimeout)
	for _, m := range members {
		if m.room.ID != rec.ID && m.dm.ID != rec.ID {
			continue
		}
		if !l.g.dirStore.Snapshot().IsMentionEligible(dirRoom, m.agent) {
			return gcSessionIdentityRecord{}, m.agent, ""
		}
		r := l.read()
		if r == nil || (len(r.Targets) == 0 && !isTerminalStatus(r.Status)) {
			return room, "", "the room has not chosen yet who gets the line"
		}
		a := whoHas(l.cfg, m.session, sessionIdentityAskTimeout, true)
		switch a.word {
		case seatSilent:
			return room, "", "gc did not say who the room's session of " + m.agent + " is"
		case seatNobody:
			return rec, "", "" // the room's row names nobody: the named session itself is meant
		}
		return a.rec, m.agent, ""
	}
	if !whole {
		return room, "", "gc did not say whom the room's members work as"
	}
	return room, "", ""
}

// memberSessions is a member of a directory room with the sessions of its two rows, which
// gc was asked about just now.
type memberSessions struct {
	agent, session string // the room row's, as it is spelled
	room, dm       gcSessionIdentityRecord
}

func (g *companyGateway) memberSessions(cfg config, room *CompanyRoom, wait time.Duration) (members []memberSessions, whole bool) {
	var names []string
	dms := map[string]string{}
	for _, agent := range room.Members {
		bd, ok := g.bindStore.Snapshot().BindingFor(room.Name, agent)
		if !ok || bd.Session == "" || g.farCity(bd.City) != "" {
			continue // the member lives in another city, and the room's own road goes there
		}
		members, names = append(members, memberSessions{agent: agent, session: bd.Session}), append(names, bd.Session)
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
// by then the line's keeper settles, and wakes the member by the same road.
func (g *companyGateway) namedMembers(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage) (agents []string) {
	room, ok := dir.RoomByChannel(msg.TeamID, msg.ChannelID)
	if !ok || isBotAuthored(msg) {
		return nil
	}
	add := func(agent string) {
		if !slices.Contains(agents, agent) {
			agents = append(agents, agent)
		}
	}
	for _, n := range seatsNamed(g.cfg, g, room, slackMessageEvent{User: msg.UserID, Text: msg.Text, Channel: msg.ChannelID, TS: msg.TS}, false) {
		if n.member {
			add(n.Agent)
		}
	}
	if r == nil || !r.owesSeats() {
		return agents
	}
	words := map[int][]SeatAsk{}
	for _, row := range slices.Concat(r.SeatRows, r.SeatRowsDone) {
		for _, n := range row.Names {
			words[n.Word] = append(words[n.Word], n)
		}
	}
	var members []memberSessions
	answers := map[int][]seatAnswer{}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		members, _ = g.memberSessions(g.cfg, room, seatSessionLookupTimeout)
	}()
	for word, names := range words {
		at := make([]seatAnswer, len(names))
		answers[word] = at
		for i, n := range names {
			wg.Add(1)
			go func() {
				defer wg.Done()
				at[i] = whoHas(g.cfg, n.Record, seatSessionLookupTimeout, false)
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
				if id := at[i].rec.ID; id == m.room.ID || id == m.dm.ID {
					add(m.agent)
				}
			}
		}
	}
	slices.Sort(agents)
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

// ---- telling ----

// noteWaiting tells about a held copy that cannot be posted yet, when it is due.
func (l *seatLine) noteWaiting(session string, rec gcSessionIdentityRecord, row *SeatRow, detail string, limit time.Duration, unknown bool) {
	told := l.late(session, rec.names(), row.Told, limit, detail, unknown)
	if told == row.Told && detail == row.Detail {
		return
	}
	l.write(func(cur *IngressReceipt) {
		if at := cur.seatRow(session, SeatAsk{}); at != nil {
			at.Told, at.Detail = told, detail
		}
	})
}

// late puts the sign on a line that waits longer than limit and sends one mail about it. The
// line holds the newer ones for the same seat back for five minutes: what is open can be
// this one room's alone.
func (l *seatLine) late(place string, sessions []string, told bool, limit time.Duration, detail string, unknown bool) bool {
	l.cfg.mentionOnlyOrder.set(place, l.origin.TS, l.age() < min(limit, companyUnreadAge))
	if l.age() < limit {
		return told
	}
	markMentionOnlyMiss(l.cfg, l.origin.ChannelID, l.origin.TS, place)
	return told || l.g.mailLateLine(l.facts(sessions, detail, unknown), mentionOnlyNow())
}

func (l *seatLine) facts(sessions []string, detail string, unknown bool) lateLineFacts {
	id := l.origin.ChannelID + ":" + l.origin.TS
	return lateLineFacts{id: id, sessions: sessions, channel: l.origin.ChannelID, ts: l.origin.TS, thread: l.ev.ThreadTS, detail: detail, unknown: unknown}
}

// tellEnd puts the sign on a line whose copy was set aside, and mails about it. A name that
// did not mean the seat is told to nobody, nor is what a person did.
func (l *seatLine) tellEnd(place string, sessions []string, why, detail string, unknown bool) {
	if why == seatWhyNotMeant || why == seatWhyPerson || why == seatWhyHandedOver {
		return
	}
	markMentionOnlyMiss(l.cfg, l.origin.ChannelID, l.origin.TS, place)
	f := l.facts(sessions, detail, unknown)
	f.stopped = true
	if l.g.sendLateNotice == nil || l.g.mailLateLine(f, mentionOnlyNow()) {
		return
	}
	dispatchInflightWG.Add(1)
	go func() {
		defer dispatchInflightWG.Done()
		for try := 1; try < mentionOnlyMailTries && mentionOnlySleep(l.cfg, time.Minute); try++ {
			if l.g.mailLateLine(f, mentionOnlyNow()) {
				return
			}
		}
		log.Printf("named seat: chan=%s ts=%s nobody was told that the copy for %s ended: %s", l.origin.ChannelID, l.origin.TS, place, detail)
	}()
}

// ---- the next start ----

// seatRowsAtStart puts the places of the lines that still owe a copy on record, and sets
// those aside that are older than a day. Nobody is told about these: the last run did, or
// the line is out of date. The start calls it before any line is posted.
func (g *companyGateway) seatRowsAtStart() (owing []*IngressReceipt, err error) {
	store := g.store()
	if store == nil {
		return nil, nil
	}
	receipts, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("named seats at the start: %w", err)
	}
	now := mentionOnlyNow()
	for _, r := range receipts {
		if !r.owesSeats() {
			continue
		}
		if now.Sub(r.ReceivedAt) >= companyMentionOnlyReplayMaxAge {
			if err := g.commitReceipt(r, func(cur *IngressReceipt) {
				for _, row := range slices.Clone(cur.SeatRows) {
					cur.endSeatRow(row.Session, row.Names[0], seatSetAside, seatWhyADay, "older than a day at a start", now)
				}
			}); err != nil {
				log.Printf("named seat: record %s could not be written: %v", r.ID, err)
			}
			continue
		}
		for _, row := range r.SeatRows {
			if row.asked() {
				placeNames(g.cfg, row.Names, r.Origin.TS)
			} else {
				g.cfg.mentionOnlyOrder.set(row.Session, r.Origin.TS, true)
			}
		}
		owing = append(owing, r)
	}
	return owing, nil
}

// resumeSeats takes up a line that owes a copy and has no keeper: at the start, and in the
// sweep for an event that was shed after its record was written. The text comes from the
// record of a directory room, and else from Slack.
func (g *companyGateway) resumeSeats(r *IngressReceipt) {
	cfg := g.cfg
	cfg.companyGateway = g
	l := &seatLine{cfg: cfg, origin: r.Origin, company: r.Kind == "", resumed: true, since: r.ReceivedAt}
	g.takeSeatLine(l, func() bool {
		for step := 0; ; step++ {
			ev, gone, err := g.lineAgain(r)
			switch {
			case gone:
				l.takeBack(r, "the line is not in Slack any more")
				return false
			case err == nil:
				l.ev, l.inbound = ev, companyLineInbound(cfg, ev, "", seatNote)
				l.dropOldNames(r)
				return true
			}
			log.Printf("named seat: chan=%s ts=%s the line cannot be read again: %v", r.Origin.ChannelID, r.Origin.TS, err)
			const open = "the line cannot be read again from Slack"
			for _, row := range r.SeatRows {
				if row.asked() {
					l.noteAsked(row.Names, open)
				} else if at := l.row(row.Session, SeatAsk{}); at != nil {
					l.noteWaiting(row.Session, gcSessionIdentityRecord{ID: row.Session}, at, open, companyUnreadAge, false)
				}
			}
			if l.age() >= companyMentionOnlyReplayMaxAge || !l.pause(step) {
				return false // the next start sets it aside
			}
		}
	})
}

// lineAgain gives the text of a recorded line. gone says that Slack has it no more.
func (g *companyGateway) lineAgain(r *IngressReceipt) (ev slackMessageEvent, gone bool, err error) {
	if r.Kind == "" {
		body, _ := redactEventContent(g.store().receiptBody(r))
		if err := json.Unmarshal(body, &ev); err != nil || ev.TS == "" {
			return ev, false, errors.New("the record has no text")
		}
		return ev, false, nil
	}
	live := g.cfg.inboundLiveness
	if live == nil || live.fetch == nil {
		return ev, false, errors.New("no road to Slack's history")
	}
	ctx, cancel := context.WithTimeout(context.Background(), livenessFetchTimeout)
	defer cancel()
	var page []slackHistoryMessage
	if before := slackTSBefore(r.Origin.TS); r.ThreadRootTS != "" && r.ThreadRootTS != r.Origin.TS {
		page, _, err = live.fetch.replies(ctx, r.Origin.ChannelID, r.ThreadRootTS, before, 5)
	} else {
		page, _, err = live.fetch.history(ctx, r.Origin.ChannelID, before, slackTSShift(r.Origin.TS, 1), 5)
	}
	if err != nil {
		return ev, false, err
	}
	i := slices.IndexFunc(page, func(m slackHistoryMessage) bool { return m.TS == r.Origin.TS })
	if i < 0 {
		return ev, true, nil
	}
	env, err := live.synthesizeEnvelope(missedMessage{channel: r.Origin.ChannelID, teamID: r.Origin.TeamID, msg: page[i]})
	if err == nil {
		err = json.Unmarshal(env.Event, &ev)
	}
	ev.Text = redactInboundText(ev.Text)
	return ev, false, err
}

// dropOldNames sets the names aside that nobody was found for before the restart and that
// the line does not hold any more by the adapter's records of today.
func (l *seatLine) dropOldNames(r *IngressReceipt) {
	var room *CompanyRoom
	if l.company {
		room, _ = l.g.dirStore.Snapshot().RoomByChannel(l.origin.TeamID, l.origin.ChannelID)
	}
	today := seatsNamed(l.cfg, l.g, room, l.ev, !l.company)
	now := mentionOnlyNow()
	old := func(row SeatRow) bool {
		return row.asked() && !slices.ContainsFunc(today, func(n SeatAsk) bool { return n.Record == row.Names[0].Record && n.Agent == row.Names[0].Agent })
	}
	if !slices.ContainsFunc(r.SeatRows, old) {
		return
	}
	l.write(func(cur *IngressReceipt) {
		for _, row := range slices.Clone(cur.SeatRows) {
			if old(row) {
				cur.endSeatRow("", row.Names[0], seatSetAside, seatWhyNoID, "the name is on record no more", now)
			}
		}
	})
	for _, row := range r.SeatRows {
		if old(row) {
			l.cfg.mentionOnlyOrder.leave(row.Names[0].Record, l.origin.TS)
			l.tellEnd(row.Names[0].Record, []string{row.Names[0].Record}, seatWhyNoID, "the name is on record no more", false)
		}
	}
}

// takeBack ends every open row by what a person did.
func (l *seatLine) takeBack(r *IngressReceipt, detail string) {
	now := mentionOnlyNow()
	l.write(func(cur *IngressReceipt) {
		for _, row := range slices.Clone(cur.SeatRows) {
			cur.endSeatRow(row.Session, row.Names[0], seatSetAside, seatWhyPerson, detail, now)
		}
	})
	for _, row := range r.SeatRows {
		l.cfg.mentionOnlyOrder.leave(cmp.Or(row.Session, row.Names[0].Record), l.origin.TS)
	}
}

// opensWithDisplayName reports a line that begins with "@" and the display name of a seat,
// and with no handle.
func opensWithDisplayName(names []SeatAsk) (opens bool) {
	for _, n := range names {
		if n.Word == 0 && n.Handle {
			return false
		}
		opens = opens || (n.Word == 0 && !n.Bare)
	}
	return opens
}

// namesNote says which names a line holds, for the room's own copy. It is true for every
// reader and waits for no answer of gc's.
func namesNote(names []SeatAsk) string {
	var said []string
	for _, n := range names {
		name := n.Name
		if n.Handle || n.Word < 0 {
			name = "@" + strings.TrimPrefix(name, "@")
		}
		if !slices.Contains(said, name) {
			said = append(said, name)
		}
	}
	return "[Targeted: this message names " + strings.Join(said, " and ") + "]\n"
}
