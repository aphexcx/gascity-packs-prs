package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
)

// company_seat_channel.go: the road of a seat's regular Slack app in a channel
// (gp-rhakg). A seat's app can be invited into any public or private channel;
// each line a person writes there wakes that agent's one dm_bindings session,
// with no directory row for the channel. The road is the direct-message one
// (company_dm.go): the same durable receipts, retries and redrive, the same
// single target, and the seat's own token for every Slack call in the channel.
// (People's names are read with the switchboard's, as on that road.)
//
// The switchboard's app may sit in the same channel and receives its own copy of
// the line, so nothing here may enter the old path, the mention-only lane or the
// quick-reaction service, whose durable markers are kept per line and not per
// app: whichever copy came first would use up the other's.
//
// One kind of channel has a road of its own: a directory room whose row lists the
// seat. There the row says who wakes, and the seat's copy shares the room's one
// receipt with the switchboard's (admitSeatCopyOfRoomLine, takeOverSeatCopy;
// gp-0c48l).

// seatChannelSlackbot is Slackbot's fixed user id. Its lines can arrive with no
// bot_id, and nobody wrote them.
const seatChannelSlackbot = "USLACKBOT"

// isSeatApp reports whether env was delivered by a seat's own app: one in the
// caller's agent-apps snapshot that is not the switchboard's.
func (g *companyGateway) isSeatApp(env slackEventEnvelope, apps *AgentApps) bool {
	if env.APIAppID == "" || (g.cfg.slackAppID != "" && env.APIAppID == g.cfg.slackAppID) {
		return false
	}
	_, ok := apps.Get(env.APIAppID)
	return ok
}

// tryHandleSeatEvent owns every event a seat's app delivers except its direct
// and group direct messages, which keep the roads they have. It returns true
// having written the response, and false, writing nothing, for those two.
//
// Only a message makes a receipt. The message copy already carries a tag, so
// the app_mention twin is dropped; the switchboard's app forwards reactions, so
// a seat's copy of one would forward it again.
func (g *companyGateway) tryHandleSeatEvent(w http.ResponseWriter, r *http.Request, env slackEventEnvelope, ev slackMessageEvent) bool {
	if ev.Type == "message" {
		if ev.ChannelType == "im" || ev.ChannelType == "mpim" || (ev.ChannelType == "" && strings.HasPrefix(ev.Channel, "D")) {
			return false
		}
		g.ears.heard(env.APIAppID, ev.Channel, ev.TS)
		g.admitSeatChannelMessage(w, r, env, ev)
		return true
	}
	w.WriteHeader(http.StatusOK)
	return true
}

// admitSeatChannelMessage applies the direct-message road's admission gates to
// a channel line and records it: under the seat's own receipt key, or as the
// room's line where a directory room lists the seat.
func (g *companyGateway) admitSeatChannelMessage(w http.ResponseWriter, r *http.Request, env slackEventEnvelope, ev slackMessageEvent) {
	if !AdmissibleSubtype(ev.Subtype) {
		w.WriteHeader(http.StatusOK)
		return
	}
	dir := g.dirStore.Snapshot()
	owner, ok := dir.AgentByAppID(env.APIAppID)
	if !ok {
		log.Printf("company seat channel: api_app_id=%q joins no directory agent; admitting nothing", env.APIAppID)
		w.WriteHeader(http.StatusOK)
		return
	}
	if env.TeamID == "" || ev.Channel == "" || ev.TS == "" {
		log.Printf("company seat channel: dropping unkeyable event team=%q chan=%q ts=%q", clipTeamIDForLog(env.TeamID), ev.Channel, ev.TS)
		w.WriteHeader(http.StatusOK)
		return
	}
	store := g.store()
	if !g.barrier.Load() || store == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	// A directory room whose row lists this agent decides alone who wakes there.
	// The line is the room's, whichever of our apps brought it: the two copies
	// share the room's one receipt, so it is delivered once, and it is delivered
	// too where the switchboard's app does not sit.
	if room, ok := dir.RoomByChannel(env.TeamID, ev.Channel); ok && slices.Contains(room.Members, owner.Name) {
		g.admitSeatCopyOfRoomLine(w, r, env, ev, store)
		return
	}

	origin := ReceiptOrigin{TeamID: env.TeamID, ChannelID: ev.Channel, TS: ev.TS, AppID: env.APIAppID}
	retryNum, retryReason := parseSlackRetryHeaders(r.Header)
	created, _, err := store.Admit(&IngressReceipt{
		Origin:       origin,
		EventID:      env.EventID,
		APIAppID:     env.APIAppID,
		Kind:         receiptKindSeatChannel,
		OwnerAppID:   env.APIAppID,
		RetryNum:     retryNum,
		RetryReason:  retryReason,
		Status:       ingressStatusReceived,
		ThreadRootTS: deriveHumanRootTS(decodeCompanyMessage(origin, env.Event)),
		Event:        append(json.RawMessage(nil), env.Event...),
	})
	if err != nil {
		log.Printf("company seat channel: admit failed origin=%+v: %v", origin, err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	if created {
		g.triggerDelivery(origin)
	}
}

// admitSeatCopyOfRoomLine records a directory room's line that a seat's own app
// brought. The receipt is the room's, so a copy that came before or comes after
// finds it. What the switchboard does beside the delivery (the mention-only
// lane, the quick reaction) is left to the switchboard's own copy: where its app
// does not sit, nobody but the row's seats hears the line.
func (g *companyGateway) admitSeatCopyOfRoomLine(w http.ResponseWriter, r *http.Request, env slackEventEnvelope, ev slackMessageEvent, store *IngressReceiptStore) {
	receipt := g.newRoomReceipt(r, env, ev)
	created, _, err := store.Admit(receipt)
	if err != nil {
		log.Printf("company: admit failed origin=%+v: %v", receipt.Origin, err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	if created {
		g.triggerDelivery(receipt.Origin)
	}
}

// seatOfRoomCopy returns the agent whose own app brought the room line of r, or
// "" when the switchboard's copy has come (takeOverSeatCopy).
func (g *companyGateway) seatOfRoomCopy(r *IngressReceipt) string {
	if r == nil || isDMFamilyKind(r.Kind) || !g.isSeatApp(slackEventEnvelope{APIAppID: r.APIAppID}, g.agentAppsSnapshot()) {
		return ""
	}
	if a, ok := g.dirStore.Snapshot().AgentByAppID(r.APIAppID); ok {
		return a.Name
	}
	return ""
}

// takeOverSeatCopy runs when the switchboard's copy of a room line finds a
// receipt, before that copy is acknowledged. first: a seat's copy made it, and
// this is the first one of the switchboard's. The receipt is the switchboard's
// from here on, with the intent of the mention-only lane its admission would
// have written. An error means the caller answers 503.
func (g *companyGateway) takeOverSeatCopy(env slackEventEnvelope, ev slackMessageEvent, room *CompanyRoom, existing *IngressReceipt) (first bool, err error) {
	if g.seatOfRoomCopy(existing) == "" {
		return false, nil
	}
	err = g.commitReceipt(existing, func(cur *IngressReceipt) {
		if first = g.seatOfRoomCopy(cur) != ""; first {
			cur.APIAppID, cur.EventID = env.APIAppID, env.EventID
			cur.MentionOnlyLane = g.mentionOnlyAdmissionIntent(env, ev, room)
		}
	})
	return first, err
}

// observeOverlayArrival starts the arrival of a line whose wake only the live
// member list showed. A seat's copy leaves it to the switchboard's. That one may
// have come while the list was asked for, and found no list yet: the receipt says
// so. One that comes later finds the list.
func (g *companyGateway) observeOverlayArrival(r *IngressReceipt, body json.RawMessage) {
	if g.seatOfRoomCopy(r) != "" {
		fresh, err := g.store().Get(r.Origin)
		if err != nil || fresh == nil || g.seatOfRoomCopy(fresh) != "" {
			return
		}
		r = fresh
	}
	g.observeAdmittedArrival(r, body)
}

// hydrateRoomLine fetches a room line's context with the switchboard's token, as
// ever. Where that app cannot read the room and a seat's own app brought the
// line, the seat's token reads it, and the bundle says so.
func (g *companyGateway) hydrateRoomLine(r *IngressReceipt, msg CompanyMessage) companyHydration {
	h := g.hydrate(msg)
	seat := g.seatOfRoomCopy(r)
	if h.ContextStatus == companyContextAvailable || seat == "" {
		return h
	}
	token, err := g.ownerTokenFor(seat)
	if err != nil || token == "" {
		log.Printf("company: seat token unavailable receipt=%s agent=%s: %v", r.ID, seat, err)
		g.dmTokenMissing.Add(1)
		return h
	}
	own := g.hydrateDM(token, msg)
	if own.ContextStatus != companyContextAvailable {
		return h
	}
	own.ReadBy = seat
	return own
}

// roomAckAgent returns the seat whose app places the marks on a room line, or ""
// for the switchboard, which places them as soon as it has shown that it sits in
// the room: its copy has come, or it read the room for this line.
func (g *companyGateway) roomAckAgent(r *IngressReceipt) string {
	seat := g.seatOfRoomCopy(r)
	if seat == "" || len(r.Hydration) == 0 {
		return seat
	}
	var h companyHydration
	if json.Unmarshal(r.Hydration, &h) == nil && h.ContextStatus == companyContextAvailable && h.ReadBy == "" {
		return ""
	}
	return seat
}

// deliverSeatChannelReceipt is the delivery worker of a seat-channel receipt,
// called from deliverReceipt under its single-flight claim. The direct-message
// allowlist and team rule are not asked: they say who may write to the seat in
// private, not who may write in a channel it was invited into.
func (g *companyGateway) deliverSeatChannelReceipt(r *IngressReceipt, origin ReceiptOrigin, msg CompanyMessage) deliverOutcome {
	dir := g.dirStore.Snapshot()
	owner, ok := dir.AgentByAppID(r.OwnerAppID)
	if !ok {
		g.parkWithReason(r, wakeReasonDMOwnerUnknown)
		return deliverParkedPreclaim
	}
	// The frozen route: one target, computed once.
	if len(r.Targets) == 0 {
		if !g.seatChannelPersonWrote(dir, msg) {
			return g.finalizeDMNoDelivery(r, wakeReasonSeatChannelNotAPerson)
		}
		// The switchboard's copy may have reached this seat on a road of its
		// own (company_seat_lines.go).
		names := []string{seatAgentName(owner.Name)}
		if bd, bound := g.dmBindStore.Snapshot().BindingFor(owner.Name); bound && g.cityIsOurs(bd.City) {
			// A session name counts in its own city only: those roads reach
			// sessions here, and one here may be a namesake.
			// Without gc's answer the binding's own name stands alone.
			asking := g.cfg
			asking.sessionIdentities = nil // a wake never uses the memory
			ids, _, _ := resolveSessionIdentifiers(asking, bd.Session)
			names = append(names, ids...)
		}
		woken, busy := g.seatLines.take(origin.ChannelID, origin.TS, names)
		if busy != nil {
			// That road is at work now. The receipt stays pending, holds no
			// dispatch slot, and is asked again when the road has ended.
			g.deliverWG.Add(1)
			go func() {
				defer g.deliverWG.Done()
				<-busy
				g.triggerDelivery(origin)
			}()
			return deliverPending
		}
		if woken || g.switchboardWokeSeat(origin, owner.Name) {
			return g.finalizeDMNoDelivery(r, wakeReasonSeatChannelAlreadyWoken)
		}
		g.checkAckActor(r)
		now := g.now().UTC()
		if err := g.commitReceipt(r, func(cur *IngressReceipt) {
			cur.Status = ingressStatusRouting
			cur.Reason = ""
			addDMFamilyTarget(cur, owner, g.dmBindStore.Snapshot(), now, wakeKindSeatChannel)
		}); err != nil {
			log.Printf("company seat channel: claim routing %s: %v", r.ID, err)
			return deliverError
		}
	} else {
		g.checkAckActor(r)
	}
	return g.deliverDMTargets(r, origin, owner, msg)
}

// seatChannelPersonWrote reports whether a person wrote msg: not a bot, not a
// seat or the switchboard posting under its bot user, and not Slackbot.
func (g *companyGateway) seatChannelPersonWrote(dir *CompanyDirectory, msg CompanyMessage) bool {
	if isBotAuthored(msg) || msg.UserID == "" || msg.UserID == seatChannelSlackbot || msg.UserID == g.cfg.companySelfBotUserID {
		return false
	}
	_, isAgent := dir.AgentByBotUserID(msg.UserID)
	return !isAgent
}

// companySurfaceSeatChannel frames a seat-channel line in the compact form
// (company_reminder.go). Its note is K6, kept for this road only: the channel is
// in no directory, so nothing else tells the seat where its answer goes and who
// may read it there.
var companySurfaceSeatChannel = companyReminderSurface{
	noun: "channel", label: "Channel context",
	note: "Your answer goes into this message's thread, under your own name. Everyone in the channel can read it, people from other companies included.\n",
}

// renderSeatChannelReminder is the wake of a seat-channel line. A line that
// tags the seat asks for an answer; any other is read for context, and answered
// only when it concerns the seat, as an ambient room line is.
func renderSeatChannelReminder(owner *CompanyAgent, msg CompanyMessage, in companyReminderInput) string {
	in.Kind = wakeKindAmbient
	if slices.Contains(ExtractMentionIDs(msg.Blocks, msg.Text), owner.BotUserID) {
		in.Kind = wakeKindTargeted
	}
	return renderCompanyCompactReminder(companySurfaceSeatChannel, in)
}

// seatChannelHealthz is the /healthz part of this road. It is empty until a
// seat's app has heard a channel, so an install without one reads as before.
func seatChannelHealthz(c dmReceiptStatusCounts) string {
	if c == (dmReceiptStatusCounts{}) {
		return ""
	}
	return fmt.Sprintf("company_seat_channel_receipts_received=%d\ncompany_seat_channel_receipts_routing=%d\ncompany_seat_channel_receipts_delivered=%d\ncompany_seat_channel_receipts_no_delivery=%d\ncompany_seat_channel_receipts_failed=%d\n",
		c.Received, c.Routing, c.Delivered, c.NoDelivery, c.Failed)
}
