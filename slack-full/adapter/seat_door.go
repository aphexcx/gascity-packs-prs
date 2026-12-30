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
	"time"
)

// seat_door.go: the one door by which a line that names seats comes in, which text of it
// stands, and whose its words are (gp-h9smd).
//
// Slack's event, its redelivery, its notice of an edit, the read of missed lines, the
// start's read of the records, the sweep and a person's command all give the line to one
// keeper (takeSeatLine). A keeper that has the line already is handed the newer text and
// begins its step again. Every step begins with a fresh read of the record.
//
// A name is read anew at every try, from the text as Slack gave it last and the
// registrations as they stand, and gc is asked whose it is at that moment. There are three
// answers: an id, nobody, and "cannot tell", which is never taken for one of the others.
// Until gc has named an id the record holds the places of the words, and no name.

// seatLine is a line whose copies a keeper works on.
type seatLine struct {
	g       *companyGateway
	cfg     config
	origin  ReceiptOrigin
	thread  string
	company bool // of a directory room
	resumed bool // an earlier run, or an event that was shed, left it
	// admit writes the record of an event, when the try before Slack's answer failed.
	admit func() bool

	mu    sync.Mutex
	since time.Time // what the clocks count from
	// text is the text that stands. nil while nobody can say which one does, and unsettled
	// from the moment another one comes in until it is settled which of them stands: no copy
	// goes out then. unread and unreadWhy say what that waits for.
	text      *seatText
	unsettled bool
	unread    seatCause
	unreadWhy string
	// heard are the texts that came in since, reread says that Slack has to be asked, and gone
	// that the line is deleted. moved counts them all.
	heard  []*seatText
	reread bool
	gone   bool
	moved  int
	news   chan struct{}

	roads    []*seatRoad
	kept     map[string]bool      // the sessions whose rows have a worker now
	posting  map[string]bool      // those whose copy gc is working on: the record says "posted" already, and nobody knows yet
	typed    map[string]openLine  // those whose copy this run typed and can post again
	roomDue  time.Time            // when the channel's buffer with this line has to go out, zero for a line that never stood there
	unreadAt map[string]time.Time // the first look into an ended session whose transcript gc did not serve
	wg       sync.WaitGroup
}

// seatText is one text of a line, with what a worker makes of it.
type seatText struct {
	ev      slackMessageEvent
	inbound externalInboundMessage // made by the keeper for a text that came by a notice (settle)
	at      string                 // Slack's time of the edit, "" without one
	print   string                 // its fingerprint (seatPrint)
}

func (l *seatLine) textOf(ev slackMessageEvent, inbound externalInboundMessage) *seatText {
	return &seatText{ev: ev, inbound: inbound, at: ev.editedAt(), print: seatPrint(l.origin, ev.Text)}
}

// textGone stands for a line that Slack has no more: a copy that went out is looked for by
// the line's time alone.
func (l *seatLine) textGone() *seatText {
	ev := slackMessageEvent{Type: "message", Channel: l.origin.ChannelID, TS: l.origin.TS, ThreadTS: l.thread}
	return &seatText{ev: ev, print: seatTextGone, inbound: externalInboundMessage{ProviderMessageID: ev.TS, ReplyToMessageID: l.thread,
		Conversation: conversationRef{ScopeID: l.cfg.cityName, Provider: l.cfg.provider, AccountID: l.cfg.accountID, ConversationID: ev.Channel, Kind: "room"}}}
}

// ---- admission ----

// seatsOfRoomLine lists the names in a line of a room outside the directory, by the
// adapter's records and without asking anybody.
func seatsOfRoomLine(cfg config, ev slackMessageEvent) []seatMatch {
	if (ev.Type != "message" && ev.Type != "app_mention") || (ev.Subtype != "" && ev.Subtype != "file_share") || ev.TS == "" ||
		slackKindFromChannelType(ev.ChannelType, ev.Channel) != "room" {
		return nil
	}
	return wordsForSeats(cfg, cfg.companyGateway, nil, ev, false)
}

// wordsForSeats is the reading of a line as far as it asks anybody: without the members of a
// directory room, whom the room's own road wakes, and without what a group of people says
// about a seat among itself.
func wordsForSeats(cfg config, g *companyGateway, room *CompanyRoom, ev slackMessageEvent, company bool) []seatMatch {
	if startsSession(cfg, ev.Text) {
		return nil
	}
	found := readSeats(cfg, g, room, ev, !company)
	if len(found) == 0 {
		return nil
	}
	whose := noGroup
	if !company {
		whose = groupOf(cfg, ev)
	}
	if whose == groupOfSeat {
		return nil // company_mpim.go
	}
	return slices.DeleteFunc(found, func(m seatMatch) bool {
		return m.unread == "" && !slices.ContainsFunc(m.refs, func(n SeatAsk) bool { return !n.member && !(n.Bare && whose == groupOfPeople) })
	})
}

func placesOf(found []seatMatch) (words []SeatWord) {
	for _, m := range found {
		words = append(words, m.SeatWord)
	}
	return words
}

func refsOf(found []seatMatch) (refs []SeatAsk) {
	for _, m := range found {
		refs = append(refs, m.refs...)
	}
	return refs
}

// startsSession reports a line that opens with a doubled handle: it starts a session of its
// own and names no seat.
func startsSession(cfg config, text string) bool {
	if cfg.handlePrefix == "" {
		return false
	}
	_, _, launches := parseDoubleHandlePrefix(text, cfg.handlePrefix)
	return launches
}

// admitSeats puts the words of such a line on record that can name a seat, before Slack has
// its answer. The record has none of the line's text. When it cannot be written the room's
// own copy goes on all the same, and the line's keeper tries again.
//
// A notice that such a line was edited or deleted is taken here too: after Slack has its
// answer an event can be shed, and the older text would go out.
func (g *companyGateway) admitSeats(cfg config, env slackEventEnvelope) {
	var ev slackMessageEvent
	if g == nil || env.Type != "event_callback" || json.Unmarshal(env.Event, &ev) != nil {
		return
	}
	switch ev.Subtype {
	case "message_changed":
		g.hearEdit(cfg, env, ev)
		return
	case "message_deleted":
		g.hearDeleted(cfg, env, ev)
		return
	}
	ev.Text = redactInboundText(ev.Text)
	if found := seatsOfRoomLine(cfg, ev); len(found) > 0 {
		g.admitSeatWords(cfg, env, ev, placesOf(found))
	}
}

func (g *companyGateway) admitSeatWords(cfg config, env slackEventEnvelope, ev slackMessageEvent, words []SeatWord) *IngressReceipt {
	store := g.store()
	if store == nil {
		log.Printf("named seat: chan=%s ts=%s no store for the line's record", ev.Channel, ev.TS)
		return nil
	}
	root := ev.TS
	if ev.ThreadTS != "" {
		root = ev.ThreadTS
	}
	origin := seatOrigin(cfg, env.TeamID, ev)
	r := &IngressReceipt{Origin: origin, EventID: env.EventID, APIAppID: env.APIAppID, Kind: receiptKindSeats, ThreadRootTS: root,
		Status: ingressStatusNoDelivery, Reason: "the line names seats", ReceivedAt: mentionOnlyNow().UTC(),
		SeatAsked: words, SeatText: seatPrint(origin, ev.Text), SeatEdited: ev.editedAt()}
	created, existing, err := store.Admit(r)
	if err != nil {
		log.Printf("named seat: chan=%s ts=%s the line's record could not be written: %v", ev.Channel, ev.TS, err)
		return nil
	}
	if !created {
		return existing // Slack's other copy of the line, or a redelivery
	}
	g.noteOwing(origin)
	return r
}

func seatOrigin(cfg config, team string, ev slackMessageEvent) ReceiptOrigin {
	return ReceiptOrigin{TeamID: cmp.Or(team, cfg.accountID), ChannelID: ev.Channel, TS: ev.TS}
}

// ---- the door ----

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
	return func() {
		count(-1)
		g.seatMu.Lock()
		if g.seatEvents[id] > 0 { // Slack's other copy of the event is at work still
			g.seatMu.Unlock()
			return
		}
		waits := g.seatNotices[id]
		delete(g.seatNotices, id)
		g.seatMu.Unlock()
		for _, l := range waits { // the event gave the line to no keeper
			g.takeSeatLine(l)
		}
	}
}

func (g *companyGateway) hasEventAtWork(origin ReceiptOrigin) bool {
	g.seatMu.Lock()
	defer g.seatMu.Unlock()
	return g.seatEvents[receiptID(origin)] > 0
}

// newRoomSeatLine is the line of an event outside the directory's rooms: one that names a
// seat, or one of which the record still owes something, whatever its text says now.
func newRoomSeatLine(cfg config, env slackEventEnvelope, ev slackMessageEvent, found []seatMatch) *seatLine {
	g := cfg.companyGateway
	if g == nil || (len(found) == 0 && !g.owesLine(seatOrigin(cfg, env.TeamID, ev))) {
		return nil
	}
	l := &seatLine{g: g, cfg: cfg, origin: seatOrigin(cfg, env.TeamID, ev), thread: ev.ThreadTS, since: mentionOnlyNow()}
	if len(found) > 0 {
		l.admit = func() bool { return g.admitSeatWords(cfg, env, ev, placesOf(found)) != nil }
	}
	return l
}

// begin gives the line to its keeper, with the text and the roads that the event has.
func (l *seatLine) begin(ev slackMessageEvent, inbound externalInboundMessage) {
	if l != nil {
		l.heard = []*seatText{l.textOf(ev, inbound)}
		l.g.takeSeatLine(l)
	}
}

// takeSeatLine is the door: it gives the line to one keeper of this run. When it has one
// already, that one hears what this entry brings.
func (g *companyGateway) takeSeatLine(l *seatLine) {
	id := receiptID(l.origin)
	g.seatMu.Lock()
	defer g.seatMu.Unlock()
	if at := g.seatLines[id]; at != nil {
		at.hear(l)
		return
	}
	if g.seatLines == nil {
		g.seatLines = map[string]*seatLine{}
	}
	l.g, l.kept, l.posting, l.typed, l.news = g, map[string]bool{}, map[string]bool{}, map[string]openLine{}, make(chan struct{}, 1)
	g.seatLines[id] = l
	for _, o := range g.seatNotices[id] { // they came while the event was at work
		l.hear(o)
	}
	delete(g.seatNotices, id)
	dispatchInflightWG.Add(1)
	g.deliverWG.Add(1)
	g.mentionOnlyWG.Add(1)
	go func() {
		defer dispatchInflightWG.Done()
		defer g.deliverWG.Done()
		defer g.mentionOnlyWG.Done()
		defer func() {
			if l.cfg.draining == nil || !l.cfg.draining.Load() { // else a line that is at its last step would tell again
				g.causes.releaseLine(id)
			}
		}()
		run := (g.mentionOnlyLaneStart == nil || g.mentionOnlyLaneStart()) && (!l.company || g.waitForStart()) && l.waitForPlaces()
		for {
			run = run && l.work()
			g.seatMu.Lock()
			if run = run && l.hasNews(); !run {
				delete(g.seatLines, id)
			}
			g.seatMu.Unlock()
			if !run {
				return
			}
		}
	}()
}

// hear hands this keeper what another entry of the same line brings. A text that differs
// from the one in hand stops every copy at once, until it is settled which one stands.
func (l *seatLine) hear(o *seatLine) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roads = append(l.roads, o.roads...)
	l.heard = append(l.heard, o.heard...)
	l.reread, l.gone = l.reread || o.reread, l.gone || o.gone
	if o.reread || o.gone || slices.ContainsFunc(o.heard, func(t *seatText) bool { return l.text == nil || t.print != l.text.print }) {
		l.unsettled = true
	}
	l.moved++
	l.wake()
}

// wake ends the pause of the keeper.
func (l *seatLine) wake() {
	select {
	case l.news <- struct{}{}:
	default:
	}
}

func (l *seatLine) hasNews() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.heard) > 0 || l.reread || l.gone
}

// mayHaveGoneElsewhere reports a line that another road can have brought to a session in an
// earlier run: the handle that it opens with, a listener of the room, or one of the thread.
// Outside the directory's rooms those roads are on no record, so nobody can say now whom they
// reached.
func (l *seatLine) mayHaveGoneElsewhere(t *seatText) bool {
	if !l.resumed || l.company {
		return false
	}
	if opens, _ := resolveAddressTarget(l.cfg, l.cfg.handleAliases, l.cfg.subteamAliases, t.ev.Text); opens != "" {
		return true
	}
	posters, _ := l.cfg.ownThreads.posters(l.origin.ChannelID, l.thread)
	return len(l.cfg.mentionOnly.ForChannel(l.origin.ChannelID)) > 0 || (l.thread != "" && len(posters) > 0)
}

// waitForPlaces holds a named line's work back until the start has read what the last run
// left on every road: a newer line would go ahead of an older one that nobody knows yet.
// It needs neither gc nor Slack. It reports false when the adapter stops.
func (l *seatLine) waitForPlaces() bool {
	for !l.g.seatPlaces.Load() {
		if l.age() >= companyUnreadAge {
			l.late(seatWait{place: placeAsked, limit: companyUnreadAge, cause: causeStore, open: "the adapter has not read what its last run left"})
		}
		if !sleepUnlessDraining(l.g.cfg, 20*time.Millisecond) {
			return false
		}
	}
	return true
}

// work goes on until the line owes nothing. It reports false when the adapter stops first.
func (l *seatLine) work() (through bool) {
	defer l.wg.Wait()
	for step := 0; ; step++ {
		if l.round() {
			return true
		}
		again, runs := l.pauseOrNews(step)
		if !runs {
			return false
		}
		if again {
			step = -1
		}
	}
}

// round is one step with the line. It begins with a fresh read of the record, settles which
// text stands, gives every copy that is owed a worker, and asks gc whose the open words are.
// It reports that nothing is owed any more.
func (l *seatLine) round() (through bool) {
	l.mu.Lock()
	moved := l.moved
	l.mu.Unlock()
	r, err := l.load()
	switch {
	case err != nil:
		l.cannotRead(err)
		return false
	case r == nil:
		if l.admit == nil || l.admit() {
			r = l.read()
		}
		if r == nil {
			if l.admit != nil {
				l.late(seatWait{place: placeAsked, limit: companyUnreadAge, cause: causeStore, open: "the line's record cannot be written"})
			}
			return l.admit == nil
		}
	}
	if !r.owesSeats() {
		l.waitOver(placeAsked)
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.moved == moved { // a line that is through hears no other text
			l.heard, l.reread, l.gone = nil, false, false
		}
		return true
	}
	l.mu.Lock()
	if l.since = r.seatSince(); l.thread == "" && r.ThreadRootTS != r.Origin.TS {
		l.thread = r.ThreadRootTS
	}
	l.mu.Unlock()
	if l.age() >= companyMentionOnlyReplayMaxAge {
		l.endWords(r)
	}
	t, cause, open := l.settle(r)
	if r = l.read(); r == nil {
		return false
	}
	for _, row := range r.SeatRows {
		if row.Session != "" {
			l.keep(row.Session)
		}
	}
	if r.asksSeats() {
		if t != nil {
			cause, open = l.askWords(r, t)
		}
		l.noteAsked(cause, open)
	}
	r = l.read()
	return r != nil && !r.owesSeats()
}

func (l *seatLine) cannotRead(err error) {
	log.Printf("named seat: chan=%s ts=%s the line's record cannot be read: %v", l.origin.ChannelID, l.origin.TS, err)
	l.late(seatWait{place: placeAsked, limit: companyUnreadAge, cause: causeStore, open: "the line's record cannot be read"})
}

// ---- the record ----

func (l *seatLine) load() (*IngressReceipt, error) {
	store := l.g.store()
	if store == nil {
		return nil, errors.New("no store")
	}
	return store.Get(l.origin)
}

// read gives the line's record, or nil when it is not there or cannot be read. Nobody
// decides anything by a nil: the next step reads again.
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

func (l *seatLine) age() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return mentionOnlyNow().Sub(l.since)
}

// pause waits for the next step of a row, and reports false when the adapter stops.
func (l *seatLine) pause(step int) bool {
	return mentionOnlySleep(l.cfg, retryLadderDelay(companyMentionOnlyRetryBackoff, step, 0))
}

// pauseOrNews is the same for the keeper itself, whom an entry or a worker can wake.
func (l *seatLine) pauseOrNews(step int) (news, runs bool) {
	for until := mentionOnlyNow().Add(retryLadderDelay(companyMentionOnlyRetryBackoff, step, 0)); ; {
		select {
		case <-l.news:
			return true, l.cfg.draining == nil || !l.cfg.draining.Load()
		default:
		}
		left := until.Sub(mentionOnlyNow())
		if left <= 0 {
			return false, l.cfg.draining == nil || !l.cfg.draining.Load()
		}
		if !mentionOnlySleep(l.cfg, min(left, time.Second)) {
			return false, false
		}
	}
}

// ---- which text stands ----

// standing is the text that stands by the record r. Without one nothing goes out: cause and
// open say what that waits for.
func (l *seatLine) standing(r *IngressReceipt) (t *seatText, cause seatCause, open string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.text != nil && !l.unsettled && (l.company || l.text.print == r.SeatText) {
		return l.text, "", ""
	}
	return nil, l.unread, cmp.Or(l.unreadWhy, "it is not settled yet which text of the line stands")
}

// textOrder says how a text stands to the one on record.
type textOrder int

const (
	textUnknown textOrder = iota // nobody can say
	textSame
	textNewer
	textOlder
)

// orderOf compares a text with the one on record. Of two different ones Slack's times of
// their edits say which is the newer, when both are there, well formed and different.
func orderOf(r *IngressReceipt, t *seatText) textOrder {
	switch {
	case r.SeatText == t.print, r.SeatText == "" && r.SeatEdited == t.at: // an older adapter kept the time alone
		return textSame
	case !isSlackTime(t.at) || !isSlackTime(r.SeatEdited) || t.at == r.SeatEdited:
		return textUnknown
	case compareSlackTS(t.at, r.SeatEdited) > 0:
		return textNewer
	}
	return textOlder
}

// isSlackTime reports a time as Slack writes it.
func isSlackTime(ts string) bool {
	sec, frac, ok := strings.Cut(ts, ".")
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	return ok && digits(sec) && len(sec) <= 12 && digits(frac) && len(frac) == 6
}

const slackUnread = "the line cannot be read again from Slack"

// settle finds out which text of the line stands, and has the record say so. A text that is
// not the one on record changes the record first (lineEdited), and only then goes anywhere.
// When Slack's times do not order the two, the line is read again from Slack. Without that
// nobody can tell, and no text stands.
func (l *seatLine) settle(r *IngressReceipt) (t *seatText, cause seatCause, open string) {
	l.mu.Lock()
	heard, reread, gone, moved := l.heard, l.reread, l.gone, l.moved
	l.heard, l.reread, l.gone = nil, false, false
	t = l.text
	l.mu.Unlock()
	if l.company {
		return l.settleRecorded(r, t, moved)
	}
	if gone {
		reread, heard, t = false, nil, l.textGone()
		if r.SeatText != t.print && !l.take(r, t) {
			return nil, "", ""
		}
	}
	for _, h := range heard {
		switch orderOf(r, h) {
		case textSame:
			if !l.takeSame(r, h) {
				return nil, "", ""
			}
			if t == nil || t.print != h.print {
				t = h
			}
		case textNewer:
			if !l.take(r, h) {
				return nil, "", ""
			}
			t, reread = h, false
		case textUnknown:
			reread = true
		}
	}
	if t != nil && (t.print != r.SeatText || r.olderQuestions()) {
		t = nil
	}
	if reread || t == nil {
		h, err := l.lineAgain(r)
		if err == nil && orderOf(r, h) == textOlder {
			err = errors.New("Slack gives an older text than the one on record")
		}
		if err != nil {
			log.Printf("named seat: chan=%s ts=%s the line cannot be read again: %v", l.origin.ChannelID, l.origin.TS, err)
			l.mu.Lock()
			defer l.mu.Unlock()
			l.text, l.reread, l.unread, l.unreadWhy = nil, true, causeSlack, slackUnread
			return nil, causeSlack, slackUnread
		}
		// What Slack gives now is the text that stands, whatever its times say.
		take := l.take
		if orderOf(r, h) == textSame {
			take = l.takeSame
		}
		if !take(r, h) {
			return nil, "", ""
		}
		t = h
	}
	if t.print != seatTextGone && t.inbound.ProviderMessageID == "" {
		t.inbound = companyLineInbound(l.cfg, t.ev, "", seatNote)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.text = t; l.moved != moved {
		return nil, "", "" // the next step settles what came in since
	}
	l.unsettled, l.unread, l.unreadWhy = false, "", ""
	return t, "", ""
}

// settleRecorded gives the text of a directory room's line, which the record keeps as it was
// admitted. An edit changes nothing there.
func (l *seatLine) settleRecorded(r *IngressReceipt, t *seatText, moved int) (*seatText, seatCause, string) {
	if t == nil {
		body, _ := redactEventContent(l.g.store().receiptBody(r))
		var ev slackMessageEvent
		if err := json.Unmarshal(body, &ev); err != nil || ev.TS == "" {
			const open = "the record does not have the line's text"
			l.mu.Lock()
			defer l.mu.Unlock()
			l.unread, l.unreadWhy = causeStore, open
			return nil, causeStore, open
		}
		t = l.textOf(ev, companyLineInbound(l.cfg, ev, "", seatNote))
	}
	if r.olderQuestions() && !l.takeSame(r, t) {
		return nil, "", ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text, l.unsettled, l.unread, l.unreadWhy = t, l.moved != moved, "", ""
	return t, "", ""
}

// words are the places of t that ask somebody, as the registrations stand.
func (l *seatLine) words(t *seatText) []SeatWord {
	if t.print == seatTextGone {
		return nil
	}
	return placesOf(wordsForSeats(l.cfg, l.g, l.room(), t.ev, l.company))
}

// room is the directory room of the line, nil outside of them.
func (l *seatLine) room() *CompanyRoom {
	if !l.company {
		return nil
	}
	room, _ := l.g.dirStore.Snapshot().RoomByChannel(l.origin.TeamID, l.origin.ChannelID)
	return room
}

// takeSame has the record say what an older adapter did not write, and takes the later of two
// times that Slack gives for one text.
func (l *seatLine) takeSame(r *IngressReceipt, t *seatText) bool {
	at, print := r.SeatEdited, t.print
	if isSlackTime(t.at) && (!isSlackTime(at) || compareSlackTS(t.at, at) > 0) {
		at = t.at
	}
	if l.company { // the record has the text itself
		at, print = r.SeatEdited, r.SeatText
	}
	older := r.olderQuestions()
	if !older && r.SeatText == print && r.SeatEdited == at {
		return true
	}
	if older && l.company && l.room() == nil {
		return true // askWords says that nobody can tell
	}
	var words []SeatWord
	if older {
		words = l.words(t)
	}
	if !l.write(func(cur *IngressReceipt) { cur.askWords(print, at, words) }) {
		return false
	}
	r.askWords(print, at, words)
	return true
}

// take makes t the text of the record. Nothing of it goes out before that is written.
func (l *seatLine) take(r *IngressReceipt, t *seatText) bool {
	words, now := l.words(t), mentionOnlyNow()
	var aside []string
	if !l.write(func(cur *IngressReceipt) { aside = cur.lineEdited(t.print, t.at, words, now) }) {
		return false
	}
	r.lineEdited(t.print, t.at, words, now)
	l.mu.Lock()
	l.since = r.seatSince()
	l.mu.Unlock()
	l.waitOver(placeAsked)
	for _, session := range aside {
		l.waitOver(session)
		log.Printf("named seat: chan=%s ts=%s session=%s the copy is set aside: another text stands now", l.origin.ChannelID, l.origin.TS, session)
	}
	l.g.seatFollowersGo()
	return true
}

// lineAgain reads the line again from Slack, by the road for missed lines.
func (l *seatLine) lineAgain(r *IngressReceipt) (*seatText, error) {
	live := l.g.cfg.inboundLiveness
	if live == nil || live.fetch == nil {
		return nil, errors.New("no road to Slack's history")
	}
	ctx, cancel := context.WithTimeout(context.Background(), livenessFetchTimeout)
	defer cancel()
	var page []slackHistoryMessage
	var err error
	if before := slackTSBefore(r.Origin.TS); r.ThreadRootTS != "" && r.ThreadRootTS != r.Origin.TS {
		page, _, err = live.fetch.replies(ctx, r.Origin.ChannelID, r.ThreadRootTS, before, 5)
	} else {
		page, _, err = live.fetch.history(ctx, r.Origin.ChannelID, before, slackTSShift(r.Origin.TS, 1), 5)
	}
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(page, func(m slackHistoryMessage) bool { return m.TS == r.Origin.TS })
	if i < 0 || page[i].Subtype == slackTombstone {
		return l.textGone(), nil
	}
	env, err := live.synthesizeEnvelope(missedMessage{channel: r.Origin.ChannelID, teamID: r.Origin.TeamID, msg: page[i]})
	if err != nil {
		return nil, err
	}
	var ev slackMessageEvent
	if err := json.Unmarshal(env.Event, &ev); err != nil {
		return nil, err
	}
	ev.Text = redactInboundText(ev.Text)
	return l.textOf(ev, companyLineInbound(l.cfg, ev, "", seatNote)), nil
}

// ---- Slack's notice of an edit ----

// slackTombstone is what Slack leaves of a deleted line that has replies.
const slackTombstone = "tombstone"

// hearEdit reads Slack's notice that a line was edited, for a line that still has a word
// asked or a copy that can go out, and for no other (openForAnEdit). Nothing that is missing
// is trusted: without a text, a sender or a time that Slack writes the line is read again
// from Slack. One that has the very text of the record says nothing new: Slack sends such a
// notice for a link's preview.
//
// It logs one line for each notice that it reads: which of the two are there. The words of
// the text are never logged.
func (g *companyGateway) hearEdit(cfg config, env slackEventEnvelope, notice slackMessageEvent) {
	var body struct {
		Message map[string]json.RawMessage `json:"message"`
	}
	if g == nil || json.Unmarshal(env.Event, &body) != nil {
		return
	}
	str := func(raw json.RawMessage) (s string) {
		_ = json.Unmarshal(raw, &s)
		return s
	}
	var edited map[string]json.RawMessage
	_ = json.Unmarshal(body.Message["edited"], &edited)
	ts, text, at := str(body.Message["ts"]), str(body.Message["text"]), str(edited["ts"])
	origin := seatOrigin(cfg, env.TeamID, slackMessageEvent{Channel: notice.Channel, TS: ts})
	print, open := g.openForAnEdit(origin)
	if ts == "" || !open {
		return
	}
	hasText, hasTime := strings.TrimSpace(text) != "", isSlackTime(at)
	yesNo := map[bool]string{true: "yes", false: "no"}
	log.Printf("named seat: edit notice chan=%s ts=%s text=%s edited_ts=%s", origin.ChannelID, origin.TS, yesNo[hasText], yesNo[hasTime])

	l := &seatLine{g: g, cfg: cfg, origin: origin, resumed: true, since: mentionOnlyNow()}
	raw, _ := json.Marshal(body.Message)
	var ev slackMessageEvent
	switch err := json.Unmarshal(raw, &ev); {
	case str(body.Message["subtype"]) == slackTombstone:
		l.gone = true
	case err == nil && hasText && !hasTime && seatPrint(origin, redactInboundText(ev.Text)) == print:
		return
	case err != nil || !hasText || !hasTime || ev.User == "":
		l.reread = true
	default:
		ev.Type, ev.Channel, ev.ChannelType, ev.Text = "message", notice.Channel, notice.ChannelType, redactInboundText(ev.Text)
		l.thread = ev.ThreadTS
		// Slack waits for its answer here, and the names in the text can take a question to it.
		l.heard = []*seatText{l.textOf(ev, externalInboundMessage{})}
	}
	g.takeNotice(l)
}

// takeNotice gives a notice's line to its keeper. While the line's own event is still at work
// and has none, the notice waits for it: the event knows which other roads the line has.
func (g *companyGateway) takeNotice(l *seatLine) {
	id := receiptID(l.origin)
	g.seatMu.Lock()
	if g.seatLines[id] == nil && g.seatEvents[id] > 0 {
		if g.seatNotices == nil {
			g.seatNotices = map[string][]*seatLine{}
		}
		g.seatNotices[id] = append(g.seatNotices[id], l)
		g.seatMu.Unlock()
		return
	}
	g.seatMu.Unlock()
	g.takeSeatLine(l)
}

// hearDeleted does the same when somebody deletes the line: its text is gone.
func (g *companyGateway) hearDeleted(cfg config, env slackEventEnvelope, notice slackMessageEvent) {
	origin := seatOrigin(cfg, env.TeamID, slackMessageEvent{Channel: notice.Channel, TS: notice.DeletedTS})
	if g == nil || notice.DeletedTS == "" {
		return
	}
	if _, open := g.openForAnEdit(origin); open {
		g.takeNotice(&seatLine{cfg: cfg, origin: origin, resumed: true, gone: true, since: mentionOnlyNow()})
	}
}

// openForAnEdit reports a line outside the directory's rooms that has a word asked, or a copy
// of the text of today that no transcript shows yet. One that is posted or typed is among
// them: gc can still refuse it, and the conversation that it was typed into can end without
// reading it. Then the adapter posts it again, and that has to be the text that stands. A
// record that cannot be read may have both. print is the fingerprint on record.
func (g *companyGateway) openForAnEdit(origin ReceiptOrigin) (print string, open bool) {
	store := g.store()
	if store == nil {
		return "", false
	}
	r, err := store.Get(origin)
	if err != nil {
		return "", true
	}
	if r == nil || r.Kind != receiptKindSeats {
		return "", false
	}
	return r.SeatText, r.asksSeats() || slices.ContainsFunc(r.SeatRows, func(row SeatRow) bool { return !row.Edited })
}

// ---- asked: whose the words are ----

// askWords makes the one reading of the line and asks gc whose each open word is, all of
// them side by side. cause and open say what is still open, and are empty when every word
// has its answer.
func (l *seatLine) askWords(r *IngressReceipt, t *seatText) (cause seatCause, open string) {
	room := l.room()
	if l.company && room == nil { // it was a room of the directory when the line came in
		return causeList, "the company directory does not have the room now, and nobody can say who its members are"
	}
	found := readSeats(l.cfg, l.g, room, t.ev, !l.company)
	causes, opens := make([]seatCause, len(r.SeatAsked)), make([]string, len(r.SeatAsked))
	var wg sync.WaitGroup
	for i, w := range r.SeatAsked {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var hits []seatMatch
			for _, m := range found {
				if m.touches(w) {
					m.refs = slices.Clone(m.refs)
					hits = append(hits, m)
				}
			}
			causes[i], opens[i] = l.askWord(r, t, w, hits)
		}()
	}
	wg.Wait()
	for i := range opens {
		if open == "" || (cause == "" && causes[i] != "") {
			cause, open = causes[i], cmp.Or(opens[i], open)
		}
	}
	return cause, open
}

// askWord settles one open word, by the registrations that fit it at this moment: hits. It
// returns what is still open, or "" when the word is settled.
func (l *seatLine) askWord(r *IngressReceipt, t *seatText, w SeatWord, hits []seatMatch) (cause seatCause, open string) {
	drop := func(gone func(SeatAsk) bool) (some bool) {
		for i := range hits {
			n := len(hits[i].refs)
			hits[i].refs = slices.DeleteFunc(hits[i].refs, gone)
			some = some || len(hits[i].refs) < n
		}
		return some && len(refsOf(hits)) == 0 && !slices.ContainsFunc(hits, func(m seatMatch) bool { return m.unread != "" })
	}
	if !l.company {
		switch groupOf(l.cfg, t.ev) {
		case groupUnread:
			return causeApps, "nobody said yet what kind of conversation this is"
		case groupOfSeat:
			l.endWord(r, w, nil, seatWhyNotMeant, "the conversation is a seat app's group")
			return "", ""
		case groupOfPeople: // what people say there about a seat is not for the seat
			if drop(func(n SeatAsk) bool { return n.Bare }) {
				l.endWord(r, w, nil, seatWhyNotMeant, "a name without its sign, in a group of people")
				return "", ""
			}
		}
	}
	noted := func(session string) bool {
		return slices.Contains(r.SeatNotes, SeatNote{At: w.At, Not: session})
	}
	const byNote = "a person took the last registration away from it"
	if drop(func(n SeatAsk) bool { return noted(n.Record) }) {
		l.endWord(r, w, nil, seatWhyPerson, byNote)
		return "", ""
	}
	for _, m := range hits {
		if m.unread != "" {
			return causeList, m.unread + " cannot be read"
		}
	}
	if len(refsOf(hits)) == 0 {
		l.endWord(r, w, nil, seatWhyNoID, "no registration has this name any more")
		return "", ""
	}
	var members []string // whom the room's own road has to wake for this word
	drop(func(n SeatAsk) bool {
		if n.member {
			members = append(members, n.Agent)
		}
		return n.member
	})
	answers := make([][]seatAnswer, len(hits))
	var wg sync.WaitGroup
	for i, m := range hits {
		answers[i] = make([]seatAnswer, len(m.refs))
		for k, n := range m.refs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				answers[i][k] = whoHas(l.cfg, n.Record, sessionIdentityAskTimeout, true)
			}()
		}
	}
	wg.Wait()
	for _, at := range answers {
		if slices.ContainsFunc(at, func(a seatAnswer) bool { return a.word == seatSilent }) {
			return causeGC, "gc did not say whose the name is"
		}
	}
	type heir struct {
		name SeatAsk
		rec  gcSessionIdentityRecord
	}
	var to []heir
	var nobody []SeatAsk
	aside := memberLine{why: seatWhyEnded, detail: "the session has ended, and gc's record of it names no other"}
	person := false
	for i := range hits {
		var m seatMatch
		var at []seatAnswer
		for k, a := range answers[i] { // a person can have named the session by its id
			if a.word == seatLives && noted(a.rec.ID) {
				person = true
				continue
			}
			m.refs, at = append(m.refs, hits[i].refs[k]), append(at, a)
		}
		meant := l.g.whoIsMeant(at)
		if len(meant) == 0 {
			for k, n := range m.refs {
				if at[k].rec.Lasting == "" { // the city can configure a seat again
					l.cfg.identities.end(n.Record)
				}
				nobody = append(nobody, n)
			}
			continue
		}
		for _, k := range meant {
			if !l.company {
				to = append(to, heir{m.refs[k], at[k].rec})
				continue
			}
			line, cause, open := l.memberFor(r, at[k].rec)
			switch {
			case open != "":
				return cause, open
			case line.agent == "":
				to = append(to, heir{m.refs[k], at[k].rec})
			case line.room.ID != "":
				to = append(to, heir{m.refs[k], line.room})
			default:
				aside, nobody = line, append(nobody, m.refs[k])
			}
			if line.wake {
				members = append(members, line.agent)
			}
		}
	}
	switch {
	case person && len(to) == 0 && len(nobody) == 0:
		aside = memberLine{why: seatWhyPerson, detail: byNote}
	case len(members) > 0 && len(to) == 0 && len(nobody) == 0:
		aside = memberLine{why: seatWhyNotMeant, detail: "the room's own road has the line for the member"}
	}
	now, settled := mentionOnlyNow(), false
	if !l.write(func(cur *IngressReceipt) {
		// The answer is for this text, and for what a person has not taken away meanwhile.
		if settled = cur.SeatText == r.SeatText && len(cur.SeatNotes) == len(r.SeatNotes) && slices.Contains(cur.SeatAsked, w); !settled {
			return
		}
		if len(to) == 0 {
			cur.endWord(w, aside.why, aside.detail, now)
		} else {
			cur.dropWord(w)
		}
		for _, h := range to {
			cur.owe(h.rec.ID, SeatRow{Held: seatNotPosted, Names: []SeatAsk{h.name}, Told: cur.SeatWarned, Signed: cur.SeatSigned})
		}
		if len(cur.Targets) > 0 || isTerminalStatus(cur.Status) { // else the room chooses by the names itself
			l.g.wakeMembers(cur, members, l.g.now().UTC())
		}
	}) || !settled {
		l.wake()
		return "", ""
	}
	if len(members) > 0 {
		l.g.triggerDelivery(l.origin)
	}
	if len(to) == 0 {
		l.wordEnded(w, nobody, aside.why, aside.detail)
		return "", ""
	}
	for _, h := range to {
		log.Printf("named seat: chan=%s ts=%s the name %q is session %s", l.origin.ChannelID, l.origin.TS, h.name.Name, h.rec.ID)
		if r.SeatSigned { // the line keeps its sign until the copy is there
			markMentionOnlyMiss(l.cfg, l.origin.ChannelID, l.origin.TS, h.rec.ID)
		}
		l.keep(h.rec.ID)
	}
	return "", ""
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

// noteAsked puts on record what the open words of the line wait for, and tells about them
// when it is time. With open "" none is left, and the line's sign for them goes.
func (l *seatLine) noteAsked(cause seatCause, open string) {
	r := l.read()
	if r == nil {
		return
	}
	if !r.asksSeats() {
		l.waitOver(placeAsked)
		return
	}
	if open == "" {
		return // a record that changed meanwhile: the next step reads it anew
	}
	told := l.late(seatWait{place: placeAsked, told: r.toldAsked(), before: r.SeatCause, limit: companyUnreadAge, cause: cause, open: open})
	signed := mentionOnlyFailures.has(l.origin.ChannelID, l.origin.TS, placeAsked)
	cause = l.g.causes.about(l.g.causes.key(receiptID(l.origin), placeAsked), cause, r.SeatCause)
	if told == r.SeatWarned && signed == r.SeatSigned && open == r.SeatOpen && cause == r.SeatCause {
		return
	}
	l.write(func(cur *IngressReceipt) {
		if cur.asksSeats() && cur.SeatText == r.SeatText {
			cur.SeatWarned, cur.SeatSigned, cur.SeatOpen, cur.SeatCause = told, signed, open, cause
		}
	})
}

// endWord sets a word aside that nobody gets the line for. refs are the registrations that
// fitted it, for the mail alone.
func (l *seatLine) endWord(r *IngressReceipt, w SeatWord, refs []SeatAsk, why, detail string) {
	now, ended := mentionOnlyNow(), false
	if l.write(func(cur *IngressReceipt) { ended = cur.SeatText == r.SeatText && cur.endWord(w, why, detail, now) }) && ended {
		l.wordEnded(w, refs, why, detail)
	}
}

// endWords does it for every word that was asked for a day.
func (l *seatLine) endWords(r *IngressReceipt) {
	detail := cmp.Or(r.SeatOpen, "nobody said whose the name is")
	if r.olderQuestions() {
		now := mentionOnlyNow()
		l.write(func(cur *IngressReceipt) {
			all := SeatWord{}
			cur.askWords(cur.SeatText, cur.SeatEdited, []SeatWord{all})
			cur.endWord(all, seatWhyADay, detail, now)
		})
		l.wordEnded(SeatWord{}, nil, seatWhyADay, detail)
		return
	}
	for _, w := range r.SeatAsked {
		l.endWord(r, w, nil, seatWhyADay, detail)
	}
}

// wordEnded tells about a word that is set aside: once for each word, and not at all about
// one that nobody meant or that a person ended.
func (l *seatLine) wordEnded(w SeatWord, refs []SeatAsk, why, detail string) {
	log.Printf("named seat: chan=%s ts=%s the word %s is set aside: %s, %s", l.origin.ChannelID, l.origin.TS, w.selector(), why, detail)
	var sessions []string
	if len(refs) > 0 {
		sessions = []string{refs[0].Record}
	}
	l.tellEnd(seatEnd{place: w.selector(), held: placeAsked, sessions: sessions, why: why, detail: detail})
}

// ---- the next start ----

// seatRowsAtStart reads what the last run left, and sets aside what is older than a day: a
// line that nobody was told about gets its sign, and one mail names them all. The start calls
// it before any line is posted. It keeps the lines' records in sight, and no name.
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
	var over, unsigned []seatHeldLine
	defer func() { g.tellOverAtStart(over, unsigned) }()
	for _, r := range receipts {
		if !r.owesSeats() {
			continue
		}
		if now.Sub(r.seatSince()) >= companyMentionOnlyReplayMaxAge {
			const detail = "older than a day at a start"
			line := seatHeldLine{channel: r.Origin.ChannelID, ts: r.Origin.TS, since: r.seatSince(), open: "no seat had the line"}
			told, signed := !r.asksSeats() || r.toldAsked(), r.SeatSigned
			for _, row := range r.SeatRows {
				if told = told && (row.Session == "" || row.Told); row.Session != "" {
					line.open, signed = "session "+row.Session+" is not known to have it", signed || row.Signed
				}
			}
			if err := g.commitReceipt(r, func(cur *IngressReceipt) {
				if cur.olderQuestions() {
					cur.askWords(cur.SeatText, cur.SeatEdited, []SeatWord{{}})
				}
				for _, w := range slices.Clone(cur.SeatAsked) {
					cur.endWord(w, seatWhyADay, detail, now)
				}
				for _, row := range slices.Clone(cur.SeatRows) {
					cur.endSeatRow(row.Session, seatSetAside, seatWhyADay, detail, now)
				}
			}); err != nil {
				log.Printf("named seat: record %s could not be written: %v", r.ID, err)
			} else if !told {
				over = append(over, line)
			} else if !signed {
				unsigned = append(unsigned, line)
			}
			continue
		}
		g.noteOwing(r.Origin)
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
	l := &seatLine{cfg: cfg, origin: r.Origin, company: r.Kind == "", resumed: true, since: r.seatSince()}
	if r.ThreadRootTS != r.Origin.TS {
		l.thread = r.ThreadRootTS
	}
	// The signs that an earlier run set: this one takes them away when the line is through.
	if r.SeatSigned || (r.olderQuestions() && r.toldAsked()) {
		mentionOnlyFailures.failed(r.Origin.ChannelID, r.Origin.TS, placeAsked)
	}
	// And what somebody was told about lasts: a line that is late a moment after the start is
	// under the same mail.
	line := seatHeldLine{channel: r.Origin.ChannelID, ts: r.Origin.TS, since: r.seatSince(), open: r.SeatOpen}
	if r.SeatWarned && r.SeatCause != "" && r.asksSeats() {
		g.causes.hold(g.causes.key(receiptID(r.Origin), placeAsked), r.SeatCause, line, true)
	}
	for _, row := range r.SeatRows {
		if row.Session != "" && row.Signed {
			mentionOnlyFailures.failed(r.Origin.ChannelID, r.Origin.TS, row.Session)
		}
		if row.Session != "" && row.Told && row.Cause != "" {
			line.open = row.Detail
			g.causes.hold(g.causes.key(receiptID(r.Origin), row.Session), row.Cause, line, true)
		}
	}
	g.takeSeatLine(l)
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
