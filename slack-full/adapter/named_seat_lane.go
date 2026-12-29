package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// named_seat_lane.go: how the copy for a seat that a line names gets out (gp-1gnsw).
//
// Three things can be open when the line comes in, and none of them may cost the seat
// its line, give it two, or bring the line to somebody else:
//
//   - whose the name is. gc says it, and gc can be out for a moment;
//   - whether the seat gets the line by another road: the room's own copy (gc can give
//     a new room to its default seat with that very line), a directory room's wake, a
//     second name in the same line;
//   - in a group direct message, whether a seat's own app is in the group. Then the
//     group is that seat's (company_mpim.go), and nobody outside it hears of the line.
//
// So the target goes to the mention-only lane with what is open (seatSettle), and the
// lane settles it before each first post. Until then the line waits there like one that
// gc refused: it keeps its place before newer ones, is told about when it is late, and
// ends with a warning sign and a mail when nobody could say it for a day.

// seatSettle is what the lane has to settle before it posts a target.
type seatSettle struct {
	ref     seatRef // without a claim: a listener that the line does not name
	group   bool    // nobody said yet whose the group is
	apart   bool    // gc gives the room to others, so its copy is not the seat's
	settled bool
}

// laneLine is what the lane knows of the line whose targets it settles.
type laneLine struct {
	ev     slackMessageEvent
	origin *ReceiptOrigin       // in a directory room
	others []mentionOnlyBinding // who gets the line from this copy of it anyway
	whole  string               // the text for a named seat, when the others get it without the address it opens with
}

type seatStep int

const (
	seatGoes   seatStep = iota // the copy goes out
	seatWaits                  // something is still open
	seatNone                   // no copy is due: the seat has the line, or it is not for it
	seatFailed                 // a copy is due, and can go to nobody
)

// settleAskWait is how long one step of the lane waits for the room's own copy or for a
// directory room's wakes. A variable so tests can shorten it.
var settleAskWait = 10 * time.Second

// settle settles what is open about a target. When the line's time is up, what is
// still open is a failure that a person hears of.
func (l mentionOnlyLane) settle(cfg config, t *mentionOnlyTarget, channel, ts string) (step seatStep, detail string) {
	o := t.binding.settle
	if o == nil || o.settled {
		return seatGoes, ""
	}
	if step, detail = l.settleSeat(cfg, t, o, channel, ts); step == seatGoes {
		o.settled = true
	} else if step == seatWaits && mentionOnlyNow().Sub(t.open.since) >= l.triesFor() {
		step = seatFailed
	}
	return step, detail
}

func (l mentionOnlyLane) settleSeat(cfg config, t *mentionOnlyTarget, o *seatSettle, channel, ts string) (seatStep, string) {
	if o.group {
		switch groupOf(cfg, l.line.ev) {
		case groupUnread:
			return seatWaits, "nobody said yet whether a seat's own app is in the group"
		case groupOfSeat:
			return seatNone, "the group is a seat app's"
		}
		o.group = false
	}
	if o.ref.claim != "" && !o.ref.live {
		ref, word := whoseName(cfg, o.ref, sessionIdentityAskTimeout)
		switch word {
		case seatSilent:
			return seatWaits, "gc did not say whose the name " + o.ref.claim + " is"
		case seatGone:
			return seatFailed, "the session " + o.ref.claim + " that had the name has ended"
		}
		o.ref = ref
		t.goesTo(cfg, ref.binding(), channel, ts)
	}
	for _, other := range o.ref.beside {
		word := seatLives
		if !other.live && !other.member {
			other, word = whoseName(cfg, other, sessionIdentityAskTimeout)
		}
		switch {
		case word == seatSilent:
			return seatWaits, "gc did not say whose the name " + other.claim + " is, which another seat has too"
		case word == seatLives && !other.sameSeat(o.ref) && l.gateway.goesFirst(other, o.ref):
			return seatNone, "the line is for another seat of that name"
		}
	}
	o.ref.beside = nil
	if l.line.origin != nil {
		if step, detail := l.gateway.settleInRoom(l, t, o, channel, ts); step != seatGoes {
			return step, detail
		}
	} else if step, detail := settleOutsideRooms(cfg, o, t.open.since, channel, ts); step != seatGoes {
		return step, detail
	}
	if o.ref.claim != "" && slices.ContainsFunc(l.line.others, func(b mentionOnlyBinding) bool { return bindingMatchesAnyIdentifier(b, t.binding.identifiers()) }) {
		return seatNone, "the seat gets the line as a listener of the room"
	}
	// Two names of one seat, or Slack's two copies of the line, can come to it under two
	// claims. The session's id is the one that they share.
	key := mentionOnlyDeliveryClaimKey(o.ref.session, channel, ts)
	if o.ref.session == "" || key == t.claimKey(channel, ts) || t.seatKey != "" {
		return seatGoes, ""
	}
	for {
		proceed, wait := cfg.channelClaims.begin(key)
		if proceed {
			t.seatKey = key
			return seatGoes, ""
		}
		if wait == nil {
			return seatNone, "the seat has the line under another name"
		}
		<-wait
		if cfg.draining != nil && cfg.draining.Load() {
			return seatWaits, "the adapter stops"
		}
	}
}

// goesTo gives the target the session that gc named, and the line its place in that
// session's order.
func (t *mentionOnlyTarget) goesTo(cfg config, b mentionOnlyBinding, channel, ts string) {
	b.Handle, b.settle = t.binding.Handle, t.binding.settle
	cfg.mentionOnlyOrder.move(t.binding.SessionID, b.SessionID, ts)
	mentionOnlyFailures.rename(channel, ts, t.binding.SessionID, b.SessionID)
	t.binding = b
}

// commitClaims and freeClaims end the target's hold on the line, under the claim of its
// record and under the seat's own.
func (t *mentionOnlyTarget) commitClaims(cfg config, channel, ts string) {
	cfg.channelClaims.commit(t.claimKey(channel, ts))
	cfg.channelClaims.commit(t.seatKey)
}

func (t *mentionOnlyTarget) freeClaims(cfg config, channel, ts string) {
	cfg.channelClaims.forget(t.claimKey(channel, ts))
	cfg.channelClaims.forget(t.seatKey)
	t.seatKey = ""
	if o := t.binding.settle; o != nil {
		o.settled = false
	}
}

// waitToSettle keeps a target open that is not settled. Nothing was posted for it in
// this run, and what an earlier run did stays as it is. It holds the seat's newer lines
// back until it is told about: what is open can be one room's or one group's alone.
func (l mentionOnlyLane) waitToSettle(cfg config, t *mentionOnlyTarget, inbound externalInboundMessage, detail string) {
	o, session, ts, now := t.open, t.binding.SessionID, inbound.ProviderMessageID, mentionOnlyNow()
	t.detail = detail
	young := now.Sub(o.since) < companyUnreadAge
	cfg.mentionOnlyOrder.set(session, ts, young)
	if !l.person || young {
		return
	}
	markMentionOnlyMiss(cfg, inbound.Conversation.ConversationID, ts, session)
	if o.told {
		return
	}
	if o.told = l.mail(*t, inbound, lateLineFacts{detail: detail, unknown: !o.postedAt.IsZero()}); o.told {
		l.keep(*t)
	}
}

// noCopyDue ends a target whose seat has the line by another road, or who is not meant.
func (l mentionOnlyLane) noCopyDue(cfg config, t *mentionOnlyTarget, channel, ts, detail string) {
	t.commitClaims(cfg, channel, ts)
	cfg.mentionOnlyOrder.set(t.binding.SessionID, ts, false)
	if mentionOnlyFailures.recovered(channel, ts, t.binding.SessionID) {
		clearMentionOnlyDispatchFailure(cfg.slackBotToken, channel, ts)
	}
	log.Printf("%s session=%s chan=%s ts=%s no copy of its own: %s", l.name, t.binding.SessionID, channel, ts, detail)
}

// ---- rooms that are no directory room ----

// settleOutsideRooms finds out whether the room's own copy is the seat's.
func settleOutsideRooms(cfg config, o *seatSettle, since time.Time, channel, ts string) (seatStep, string) {
	if o.apart || o.ref.claim == "" {
		return seatGoes, ""
	}
	roomHasIt := func() bool { return cfg.deliveredIDs == nil || cfg.deliveredIDs.seen("", channel, ts) }
	for {
		// In this order: gc binds the room while it takes the room's copy.
		concluded := roomHasIt()
		switch cover, _ := roomOf(cfg, o.ref.names(), channel, sessionIdentityAskTimeout); cover {
		case roomUnread:
			return seatWaits, "gc did not say who has the room"
		case roomOfSeat:
			return seatNone, "gc gives the room to it"
		case roomOfOthers:
			return seatGoes, ""
		}
		if concluded || (mentionOnlyNow().Sub(since) >= companyLateLineAge && !cfg.coalescer.pendingContains(channel, ts)) {
			return seatGoes, "" // the room's copy went to nobody who is this seat, or nowhere
		}
		if !waitFor100ms(cfg, settleAskWait, roomHasIt) {
			return seatWaits, "gc may give the room to it with the room's own copy, which is not through"
		}
	}
}

// waitFor100ms looks every tenth of a second whether something is done.
func waitFor100ms(cfg config, limit time.Duration, done func() bool) bool {
	for end := time.Now().Add(limit); !done(); {
		if time.Now().After(end) || !sleepUnlessDraining(cfg, 100*time.Millisecond) {
			return false
		}
	}
	return true
}

// roomCover is whom gc gives a room to.
type roomCover int

const (
	roomUnread   roomCover = iota // gc did not say
	roomOfSeat                    // the seat reads the room's own copy
	roomOfOthers                  // others do
	roomOfNobody                  // no binding, no group: gc can give it to its default seat with the next line
)

// roomOf asks gc whether one of names has the room. alone says that gc gives the room
// to that seat by a binding and keeps no group for it, so nobody else reads the copy.
func roomOf(cfg config, names []string, channel string, wait time.Duration) (cover roomCover, alone bool) {
	bound, err := gcRoomBindings(cfg, channel, wait)
	if err != nil && !errors.Is(err, errGCHasNone) {
		return roomUnread, false
	}
	is := func(name string) bool {
		return name != "" && slices.ContainsFunc(names, func(n string) bool { return canonicalSessionKey(n) == canonicalSessionKey(name) })
	}
	for _, name := range names {
		if err == nil {
			break
		}
		// A gc that cannot list bindings by room lists them by session.
		if has, err := fetchSessionBinding(cfg, name, channel); err == nil && has {
			return roomOfSeat, true
		}
	}
	group, inIt, said := gcRoomGroup(cfg, names, channel, wait)
	if slices.ContainsFunc(bound, func(b gcRoomBinding) bool { return is(b.SessionID) || is(b.AgentName) }) {
		return roomOfSeat, said && !group
	}
	switch {
	case !said:
		return roomUnread, false
	case inIt:
		return roomOfSeat, false
	case group || len(bound) > 0:
		return roomOfOthers, false
	}
	return roomOfNobody, false
}

type gcRoomBinding struct{ Status, SessionID, AgentName string }

// gcRoomQuery names a room as gc's bindings and groups do.
func gcRoomQuery(cfg config, channel string) string {
	return url.Values{"scope_id": {cfg.cityName}, "provider": {cfg.provider}, "account_id": {cfg.accountID}, "conversation_id": {channel}, "kind": {"room"}}.Encode()
}

// gcRoomBindings lists the active bindings of a room.
func gcRoomBindings(cfg config, channel string, wait time.Duration) (bound []gcRoomBinding, err error) {
	var listing struct{ Items []gcRoomBinding }
	err = getGCRoom(cfg, "/extmsg/bindings?"+gcRoomQuery(cfg, channel), wait, &listing)
	return slices.DeleteFunc(listing.Items, func(b gcRoomBinding) bool { return b.Status != "active" }), err
}

// errGCHasNone: gc answered, and has no such record or cannot look for it.
var errGCHasNone = errors.New("gc has none")

// getGCRoom reads one answer of gc's about a room.
func getGCRoom(cfg config, path string, wait time.Duration, out any) error {
	client := &http.Client{Timeout: wait}
	resp, err := client.Get(fmt.Sprintf("%s/v0/city/%s%s", strings.TrimRight(cfg.gcAPIBase, "/"), url.PathEscape(cfg.cityName), path))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("gc answered %s", resp.Status)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return errGCHasNone
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20))
	if err := dec.Decode(out); err != nil {
		return errGCHasNone // a gc that answers no record
	}
	return nil
}

// ---- directory rooms ----

// farCity is the name of a city that is not this one, and "" for this one.
func (g *companyGateway) farCity(city string) string {
	if city == g.cfg.cityName {
		return ""
	}
	return city
}

// mentions reports whether the line mentions the app of one of agents.
func (g *companyGateway) mentions(ev slackMessageEvent, agents []string) bool {
	dir := g.dirStore.Snapshot()
	return slices.ContainsFunc(ExtractMentionIDs(ev.Blocks, ev.Text), func(id string) bool {
		a, ok := dir.AgentByBotUserID(id)
		return ok && slices.Contains(agents, a.Name)
	})
}

// roomWakes gives the targets that the directory room's receipt has. They are chosen
// once, before the first post. said is false while they are not.
func (g *companyGateway) roomWakes(origin ReceiptOrigin) (wakes map[string]TargetDelivery, r *IngressReceipt, said bool) {
	store := g.store()
	if store == nil {
		return nil, nil, true
	}
	r, err := store.Get(origin)
	if err != nil || r == nil {
		return nil, nil, false
	}
	return r.Targets, r, len(r.Targets) > 0 || isTerminalStatus(r.Status)
}

// settleInRoom finds out whether the directory room's own wakes have the seat, and which
// session of it the room's lines go to. The receipt says it for both roads.
func (g *companyGateway) settleInRoom(l mentionOnlyLane, t *mentionOnlyTarget, o *seatSettle, channel, ts string) (seatStep, string) {
	wakes, r, said := g.roomWakes(*l.line.origin)
	if r != nil && slices.ContainsFunc(r.MentionOnlyDelivered, func(s string) bool { return bindingMatchesAnyIdentifier(t.binding, []string{s}) }) {
		return seatNone, "the receipt says that it has the line"
	}
	room, ok := g.dirStore.Snapshot().RoomByChannel(l.line.origin.TeamID, channel)
	if !ok {
		return seatGoes, ""
	}
	ref := o.ref
	if ref.claim == "" { // a listener
		ref = seatRef{live: true, session: t.binding.SessionID, others: t.binding.identifiers()}
	}
	agents := g.agentsOf(ref)
	member := slices.IndexFunc(room.Members, func(m string) bool { return slices.Contains(agents, m) })
	if member < 0 && !g.mentions(l.line.ev, agents) {
		return seatGoes, ""
	}
	// The company road wakes a member, and the app of a seat that sits in the room though
	// the row omits it.
	if !said && mentionOnlyNow().Sub(t.open.since) < companyLateLineAge {
		waitFor100ms(g.cfg, settleAskWait, func() bool { wakes, _, said = g.roomWakes(*l.line.origin); return said })
		if !said {
			return seatWaits, "the room has not chosen yet who gets the line"
		}
	}
	for _, td := range wakes {
		if slices.Contains(agents, td.Agent) || (g.farCity(td.City) == "" && bindingMatchesAnyIdentifier(t.binding, []string{td.Session})) {
			return seatNone, "the room woke it"
		}
	}
	if member < 0 || o.ref.claim == "" {
		return seatGoes, ""
	}
	// gc could not say it when the room chose. The member's line is its room session's,
	// if the room lets a line that names it wake it.
	agent := room.Members[member]
	if !g.dirStore.Snapshot().IsMentionEligible(room, agent) {
		return seatNone, "the room's mention_wake does not list " + agent
	}
	bd, bound := g.bindStore.Snapshot().BindingFor(room.Name, agent)
	if !bound || g.farCity(bd.City) != "" {
		return seatFailed, "the room has no session of " + agent + " in this city"
	}
	if !bindingMatchesAnyIdentifier(t.binding, []string{bd.Session}) {
		t.goesTo(g.cfg, mentionOnlyBinding{SessionID: bd.Session, namedAs: o.ref.claim}, channel, ts)
	}
	return seatGoes, ""
}

// lineBindings returns the channel's mention-only bindings and the seats that a
// directory room's line names and the company road may not wake, by the adapter's own
// records alone: admission asks for them while Slack waits for its answer
// (namedOutsiders asks gc).
func (g *companyGateway) lineBindings(ev slackMessageEvent, room *CompanyRoom) []mentionOnlyBinding {
	out := g.cfg.mentionOnly.ForChannel(ev.Channel)
	for _, r := range seatsNamed(g.cfg, g, room, ev, false) {
		if !r.member && !slices.ContainsFunc(out, func(b mentionOnlyBinding) bool { return b.namedAs == r.claim }) {
			out = append(out, r.binding())
		}
	}
	return out
}

// namedOutsiders asks gc about the seats that lineBindings added.
func (g *companyGateway) namedOutsiders(ev slackMessageEvent, room *CompanyRoom, bindings []mentionOnlyBinding) []mentionOnlyBinding {
	var out []mentionOnlyBinding
	for _, b := range bindings {
		if b.namedAs != "" {
			continue
		}
		if agents := g.agentsOf(seatRef{live: true, session: b.SessionID, others: b.identifiers()}); g.mentions(ev, agents) {
			b.settle = &seatSettle{} // the company road may wake it by its app
		}
		out = append(out, b)
	}
	for _, s := range liveSeats(g.cfg, g, seatsNamed(g.cfg, g, room, ev, false)) {
		if !s.member {
			out = joinSeat(g.cfg, out, s, &seatSettle{ref: s})
		}
	}
	return out
}

// namedMembers lists the members of a directory room that a person's line names
// without a mention. One that gc does not answer about is the lane's (settleInRoom).
func (g *companyGateway) namedMembers(dir *CompanyDirectory, msg CompanyMessage) (agents []string) {
	room, ok := dir.RoomByChannel(msg.TeamID, msg.ChannelID)
	if !ok || isBotAuthored(msg) {
		return nil
	}
	ev := slackMessageEvent{User: msg.UserID, Text: msg.Text, Channel: msg.ChannelID, TS: msg.TS}
	for _, s := range liveSeats(g.cfg, g, seatsNamed(g.cfg, g, room, ev, false)) {
		if !s.live && !s.member {
			continue
		}
		for _, agent := range g.agentsOf(s) {
			if slices.Contains(room.Members, agent) && !slices.Contains(agents, agent) {
				agents = append(agents, agent)
			}
		}
	}
	return agents
}

// joinSeat marks the listener of the room that is the named seat, or adds the seat. While
// gc is silent the listener gets its copy by its registration, as it does without a name.
func joinSeat(cfg config, bindings []mentionOnlyBinding, s seatRef, o *seatSettle) []mentionOnlyBinding {
	b := s.binding()
	b.settle = o
	i := slices.IndexFunc(bindings, func(l mentionOnlyBinding) bool { return l.namedAs == "" && listensAs(cfg, l, s) })
	if i < 0 {
		return append(bindings, b)
	}
	if !s.live {
		bindings[i].namedAs, bindings[i].settle = s.claim, &seatSettle{apart: true}
		return bindings
	}
	b.Handle = bindings[i].Handle
	bindings[i] = mergeBindingIdentifiers(b, []string{bindings[i].SessionID})
	return bindings
}

// listensAs reports whether a listener's registration is the seat's. It is when it was
// made for the session, or for one before it. Only the alias is not enough: that can
// have gone to the seat while the registered session goes on under another one.
func listensAs(cfg config, l mentionOnlyBinding, s seatRef) bool {
	if l.SessionID == s.claim || l.SessionID == s.session {
		return true
	}
	if !s.live || !bindingMatchesAnyIdentifier(l, s.names()) {
		return false
	}
	now, word := whoseName(cfg, registeredSeat(l), seatSessionLookupTimeout)
	return word == seatLives && now.sameSeat(s)
}

// ---- other rooms, when the line comes in ----

// namedSeats is what a line's names mean for a room that is no directory room.
type namedSeats struct {
	bindings []mentionOnlyBinding // the listeners, and the seats that may get a copy
	room     []seatRef            // the seats that read, or may read, the room's own copy
	alone    bool                 // gc gives the room to the one seat of room alone
	handles  []string             // those of gc's group for the room
}

func seatsOfLine(cfg config, msg slackMessageEvent, listeners []mentionOnlyBinding) (out namedSeats) {
	out.bindings = listeners
	refs := seatsNamed(cfg, cfg.companyGateway, nil, msg, true)
	if len(refs) == 0 {
		return out
	}
	// In a group direct message a typed name counts only with "@": what people say there
	// about a seat is not for the seat.
	group := groupOf(cfg, msg)
	if group == groupOfSeat { // company_mpim.go
		log.Printf("named seat: chan=%s ts=%s names a seat in a conversation that a seat's own app is in, no copy", msg.Channel, msg.TS)
		return out
	}
	if group != noGroup {
		refs = slices.DeleteFunc(refs, func(r seatRef) bool { return r.bare })
	}
	out.bindings, out.handles = slices.Clone(listeners), cfg.roomHandles.in(msg.Channel)
	for _, s := range liveSeats(cfg, cfg.companyGateway, refs) {
		o := &seatSettle{ref: s, group: group == groupUnread}
		if slices.ContainsFunc(listeners, func(l mentionOnlyBinding) bool { return listensAs(cfg, l, s) }) {
			o.apart = true // a listener has no copy of the room's
		} else {
			cover, alone := roomOf(cfg, s.names(), msg.Channel, seatSessionLookupTimeout)
			if cover != roomOfOthers {
				out.room = append(out.room, s)
			}
			if out.alone = alone && len(out.room) == 1; cover == roomOfSeat {
				continue
			}
			o.apart = cover == roomOfOthers && s.live
		}
		log.Printf("named seat: chan=%s ts=%s names session=%s", msg.Channel, msg.TS, s.binding().SessionID)
		out.bindings = joinSeat(cfg, out.bindings, s, o)
	}
	return out
}

// handle is the name by which gc calls a live seat in a room: the last part of its
// alias or, without one, of its session's name. gc tells a session whose handle is not
// the line's target not to answer, so of another seat there is none.
func (r seatRef) handle() string {
	if !r.live {
		return ""
	}
	for _, n := range append([]string{r.durable}, r.others...) {
		if n != "" {
			return n[strings.LastIndex(n, "/")+1:]
		}
	}
	return ""
}

// forRoom gives the room's own copy of a line that names seats which read it: the text
// with a note that says so, and the target for gc. whole is the line as it was typed,
// text what is left of it when it opened with an address.
//
// gc drops a group's line whose target is no handle of the group. A display name is none.
func (n namedSeats) forRoom(whole, text, target string, isHandle bool) (string, string) {
	if len(n.room) == 0 {
		return text, target
	}
	var called []string
	opens, isTarget := false, isHandle || slices.ContainsFunc(n.handles, func(h string) bool { return strings.EqualFold(h, target) })
	for _, s := range n.room {
		called = append(called, "@"+cmp.Or(s.handle(), s.name))
		opens = opens || (s.word == 0 && !s.bare)
		isTarget = isTarget || strings.EqualFold(s.handle(), target)
	}
	if opens && !isHandle && target != "" {
		text = whole
		if !isTarget {
			target = ""
		}
	}
	if n.alone && target == "" {
		target = n.room[0].handle()
	}
	return "[" + targetedNote + strings.Join(called, " and ") + "]\n" + text, target
}

const targetedNote = "Targeted: this message names "

// ---- group direct messages ----

// groupKind is whose a conversation is, when it can be a group direct message.
type groupKind int

const (
	noGroup       groupKind = iota
	groupOfPeople           // no seat's own app is in it
	groupOfSeat             // one is, and its lines go by company_mpim.go
	groupUnread             // nobody said
)

// kindUnknown marks a recovered line whose conversation the adapter never saw live. By
// its id alone a group direct message cannot be told from a private channel.
const kindUnknown = "unknown"

// groupOf finds out whose the conversation of ev is. A live message says what kind it
// is. An app_mention does not, nor does a line read back from Slack's history: for those
// the adapter goes by what it saw live, else it asks Slack, and what stays open counts as
// a group.
func groupOf(cfg config, ev slackMessageEvent) groupKind {
	g := cfg.companyGateway
	kind := cmp.Or(ev.Kind, ev.ChannelType)
	if kind == "" && ev.Type == "app_mention" {
		kind = kindUnknown
	}
	member, noted := g.seatAppNoted(ev.Channel)
	switch {
	case kind == "channel" || kind == "group":
		return noGroup // Slack's own word for a live line, whatever was noted before
	case member:
		return groupOfSeat
	case kind == "mpim" || noted:
	case kind == kindUnknown:
		if kind = cmp.Or(cfg.inboundLiveness.channelKind(ev.Channel), conversationKind(cfg, ev.Channel), kindUnknown); kind != "mpim" && kind != kindUnknown {
			return noGroup
		}
	default:
		return noGroup
	}
	if g == nil {
		return groupOfPeople
	}
	switch g.mpimSwitchboardVerdict(ev.Channel, g.agentAppsSnapshot()) {
	case mpimGroupAgent:
		return groupOfSeat
	case mpimGroupUndecided:
		return groupUnread
	}
	return groupOfPeople
}

// seatAppNoted reports whether the adapter ever learned that a seat's own app is in the
// conversation, and whether it ever had to ask. Slack opens a new conversation when
// somebody joins a group direct message, so an old answer holds.
func (g *companyGateway) seatAppNoted(channel string) (member, noted bool) {
	if g == nil {
		return false, false
	}
	g.mpimMembersMu.Lock()
	defer g.mpimMembersMu.Unlock()
	for key, app := range g.mpimMembers {
		if strings.HasPrefix(key, channel+"|") {
			member, noted = member || app.member, true
		}
	}
	return member, noted
}

// conversationKind asks Slack what a conversation is, in the words of an event's
// channel_type. "" means that Slack did not say.
func conversationKind(cfg config, channel string) string {
	if cfg.slackBotToken == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), mpimMembershipReadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, slackAPIBase+"/conversations.info?"+url.Values{"channel": {channel}}.Encode(), nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+cfg.slackBotToken)
	resp, err := slackAPIClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		OK      bool
		Channel struct {
			ID     string
			IsMpim bool `json:"is_mpim"`
		}
	}
	if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&out) != nil || !out.OK || out.Channel.ID != channel {
		return ""
	}
	if out.Channel.IsMpim {
		return "mpim"
	}
	return "channel"
}
