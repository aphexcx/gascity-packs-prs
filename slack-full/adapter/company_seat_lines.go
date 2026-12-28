package main

import (
	"log"
	"slices"
	"sync"
	"time"
)

// company_seat_lines.go: one line wakes a seat once (gp-rhakg). Where the
// switchboard's app sits in a channel beside a seat's own, its copy of a line
// can reach the seat's session too: through a thread the seat posted in, a
// mention-only binding, or a handle address. Whichever copy comes first wakes the
// seat; the other stands down. In a directory room every copy is the room's one
// line (company_seat_channel.go): there the two meet only where the row was written
// between them.
//
// Only the seat's own copy and the switchboard's roads exclude each other. The
// roads among themselves behave as before, and never wait here. The ledger is
// memory; after a restart the durable receipts answer (seatHasOwnReceipt,
// switchboardWokeSeat).

// seatLineTTL outlasts Slack's retries of one event, as eventDedupTTL does. It
// runs from the last thing that happened to the line.
const seatLineTTL = eventDedupTTL

// seatRoadLimit is how long a seat's own copy waits for a road at work: past
// it a second copy is better than none.
const seatRoadLimit = 30 * time.Minute

type seatLineLedger struct {
	mu     sync.Mutex
	lines  map[string]*seatLineEntry
	pruned time.Time
}

type seatLineEntry struct {
	at time.Time
	// seats holds every name of each seat whose own copy has this line.
	seats map[string]bool
	roads []*seatLineHold
}

// seatLineHold is one switchboard road at work on a line for one session. A
// nil hold is a road no seat's own copy can meet.
type seatLineHold struct {
	ledger *seatLineLedger
	line   *seatLineEntry
	names  []string
	since  time.Time
	woke   bool
	done   chan struct{} // closed when the road has ended
}

func newSeatLineLedger() *seatLineLedger {
	return &seatLineLedger{lines: make(map[string]*seatLineEntry)}
}

func canonicalNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n != "" {
			out = append(out, canonicalSessionKey(n))
		}
	}
	return out
}

// at returns the line's entry. The caller holds l.mu.
func (l *seatLineLedger) at(channel, ts string) *seatLineEntry {
	now := time.Now()
	if now.Sub(l.pruned) > time.Minute {
		l.pruned = now
		for k, e := range l.lines {
			working := slices.ContainsFunc(e.roads, func(h *seatLineHold) bool { return h.atWork(now) })
			if !working && now.Sub(e.at) > seatLineTTL {
				delete(l.lines, k)
			}
		}
	}
	key := channel + "\x00" + ts
	e := l.lines[key]
	if e == nil {
		e = &seatLineEntry{at: now, seats: map[string]bool{}}
		l.lines[key] = e
	}
	return e
}

// hold starts a switchboard road to the session called names. ok=false: the
// seat's own copy has the line.
func (l *seatLineLedger) hold(channel, ts string, names []string) (h *seatLineHold, ok bool) {
	names = canonicalNames(names)
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.at(channel, ts)
	if slices.ContainsFunc(names, func(n string) bool { return e.seats[n] }) {
		return nil, false
	}
	h = &seatLineHold{ledger: l, line: e, names: names, since: time.Now(), done: make(chan struct{})}
	e.roads = append(e.roads, h)
	return h, true
}

// atWork reports whether the road may still reach its session. The caller holds
// the ledger's lock.
func (h *seatLineHold) atWork(now time.Time) bool {
	return !h.woke && now.Sub(h.since) <= seatRoadLimit
}

// leave ends the road: woke says that the session has the line, or may have it.
func (h *seatLineHold) leave(woke bool) {
	if h == nil {
		return
	}
	h.ledger.mu.Lock()
	defer h.ledger.mu.Unlock()
	select {
	case <-h.done:
		return
	default:
	}
	h.woke = woke
	h.line.at = time.Now()
	if !woke {
		h.line.roads = slices.DeleteFunc(h.line.roads, func(o *seatLineHold) bool { return o == h })
	}
	close(h.done)
}

// letGo reports a road that was left without reaching the session. One that goes
// on with the line asks for it again.
func (h *seatLineHold) letGo() bool {
	if h == nil {
		return false
	}
	h.ledger.mu.Lock()
	defer h.ledger.mu.Unlock()
	select {
	case <-h.done:
		return !h.woke
	default:
		return false
	}
}

// seatHoldPoll is how often a followed hold asks whether it has ended.
const seatHoldPoll = 250 * time.Millisecond

// leaveWhenSettled ends the road when settled says how it ended, asking now and
// then until it does. It gives up where the seat's own copy stops waiting.
func (h *seatLineHold) leaveWhenSettled(settled func() (ended, reached bool)) {
	if h == nil {
		return
	}
	go func() {
		for {
			ended, reached := settled()
			if ended || time.Since(h.since) > seatRoadLimit {
				h.leave(reached)
				return
			}
			time.Sleep(seatHoldPoll)
		}
	}()
}

// take gives the line to the seat's own copy. woken: a road has reached the
// seat already. busy, when not nil: a road is still at work; ask again once it
// is closed.
func (l *seatLineLedger) take(channel, ts string, names []string) (woken bool, busy <-chan struct{}) {
	names = canonicalNames(names)
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.at(channel, ts)
	for _, h := range e.roads {
		if !slices.ContainsFunc(h.names, func(n string) bool { return slices.Contains(names, n) }) {
			continue
		}
		if h.woke {
			return true, nil
		}
		if h.atWork(time.Now()) {
			busy = h.done
		}
	}
	if busy != nil {
		return false, busy
	}
	for _, n := range names {
		e.seats[n] = true
	}
	return false, nil
}

// cityIsOurs reports whether a binding's city is the adapter's own.
func (g *companyGateway) cityIsOurs(city string) bool { return city == "" || city == g.cfg.cityName }

// seatAgentName is the ledger's name for an agent whichever its session: a
// session name never carries a NUL.
func seatAgentName(agent string) string { return "agent\x00" + agent }

// holdSeatLine starts a switchboard road to a session. ok=false: the seat's own
// app brought it this line, and the road must not deliver. In an install where
// no seat app is registered nothing is asked.
func (g *companyGateway) holdSeatLine(team, channel, ts string, names []string) (h *seatLineHold, ok bool) {
	if g == nil || g.seatLines == nil || g.agentAppsSnapshot().Len() == 0 {
		return nil, true
	}
	if g.seatHasOwnReceipt(team, channel, ts, names) {
		return nil, false
	}
	return g.seatLines.hold(channel, ts, names)
}

// seatHasOwnReceipt reports whether a seat called one of names has a routed
// receipt of its own app's copy.
func (g *companyGateway) seatHasOwnReceipt(team, channel, ts string, names []string) bool {
	store, dir, bindings := g.store(), g.dirStore.Snapshot(), g.dmBindStore.Snapshot()
	if store == nil || dir == nil || bindings == nil {
		return false
	}
	names = canonicalNames(names)
	for _, bd := range bindings.byAgent {
		if bd == nil {
			continue
		}
		bySession := g.cityIsOurs(bd.City) && slices.Contains(names, canonicalSessionKey(bd.Session))
		if !bySession && !slices.Contains(names, seatAgentName(bd.Agent)) {
			continue
		}
		agent, ok := dir.AgentByName(bd.Agent)
		if !ok {
			continue
		}
		r, err := store.Get(ReceiptOrigin{TeamID: team, ChannelID: channel, TS: ts, AppID: agent.AppID})
		if err == nil && r != nil && len(r.Targets) > 0 {
			return true
		}
	}
	return false
}

// switchboardWokeSeat reports whether the receipt of the switchboard's copy of
// a directory room's line already carries this seat as a target. The receipt's
// MentionOnlyDelivered is no such proof: it lists every session the lane is
// done with, one gc had no route to included.
func (g *companyGateway) switchboardWokeSeat(origin ReceiptOrigin, agent string) bool {
	origin.AppID = ""
	r, err := g.store().Get(origin)
	if err != nil || r == nil {
		return false
	}
	for _, td := range r.Targets {
		if td.Agent == agent {
			return true
		}
	}
	return false
}

// holdOverlaySeats drops the overlay wakes of seats whose own app brought
// them the line. The holds of the rest end with their routing commit.
func (g *companyGateway) holdOverlaySeats(origin ReceiptOrigin, overlay []WakeTarget) (kept []WakeTarget, holds []*seatLineHold) {
	for _, w := range overlay {
		h, ok := g.holdSeatLine(origin.TeamID, origin.ChannelID, origin.TS, []string{seatAgentName(w.Agent.Name)})
		if !ok {
			continue
		}
		kept, holds = append(kept, w), append(holds, h)
	}
	return kept, holds
}

// takeSeatLine holds the line for the mention-only lane against the seat's own
// copy. false: that copy has the line, and the lane is done with it.
func (t *mentionOnlyTarget) takeSeatLine(cfg config, inbound externalInboundMessage) (mine bool) {
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	t.seatHold, mine = cfg.companyGateway.holdSeatLine(inbound.Conversation.AccountID, channel, ts, t.binding.identifiers())
	if !mine {
		log.Printf("mention-only: session=%s chan=%s ts=%s heard this line on its own app — skipped",
			t.binding.SessionID, channel, ts)
	}
	return mine
}

// shareSeatLine tells the seat's own copy how it stands with a line that the
// mention-only lane keeps open, for a day at most. gc typed it: the seat has it,
// and the lane sees to it that a turn is given it. gc took nothing of it, or
// nobody could say for seatRoadLimit: the own copy may go first, and the lane
// asks for the line again before its next step.
func (t *mentionOnlyTarget) shareSeatLine(p mentionOnlyPost) {
	switch {
	case t.seatHold == nil:
	case t.open.typed():
		t.seatHold.leave(true)
	case (p.refused && p.detail != companyDetailBehindOlderLine) || time.Since(t.seatHold.since) > seatRoadLimit:
		t.seatHold.leave(false)
	}
}
