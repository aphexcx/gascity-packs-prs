package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
)

// Mention-only lane for imported company rooms (jg-vobf70 round 5).
//
// handleSlackEvents hands every message in an imported company room to
// the company gateway, which owns the HTTP response and delivers to the
// room's COMPANY members (company_bindings). The legacy dispatcher — and
// with it the mention-only block in processSlackEvent — never sees the
// event. A session bound to such a room with `bind-room --mentions-only`
// but outside company membership therefore received nothing: neither
// @mentions nor follow-ups in its own threads (citadel gate r3 MAJOR at
// main.go:4058, 2026-09-17). The gateway now runs the same lane itself,
// right after admission:
//
//   - once per message in effect: the per-(session, channel, ts) claim
//     inside deliverMentionOnly collapses every copy of an origin — the
//     first admission, Slack redeliveries (duplicate receipt) and the
//     app_mention twin all enter the lane, and only an UNCOMMITTED claim
//     (no delivery yet, or a failed one that released it) proceeds. A
//     failed injection is also retried in place on a bounded backoff
//     (companyMentionOnlyRetryBackoff), because unlike the legacy path
//     the company receipt is already acked and admitted, so Slack's
//     retry ladder is not a reliable second chance here (codex r5 P1).
//     The claim is in memory and lives 10 minutes; its durable half is
//     the receipt's MentionOnlyDelivered list, consulted on every entry,
//     so a Slack redelivery after a restart (or after the claim's TTL)
//     does not wake the session a second time (round 6). The list is
//     written after the injection: a crash between gc's accept and that
//     write can still deliver twice — at-least-once, never silently zero.
//     Injections still failed when a run ends (ladder exhausted, or cut
//     short by shutdown) are left on the receipt as MentionOnlyPending
//     and replayed after the next startup recovery (codex r6 P1). The
//     lane's intent is durable even earlier: the admission write that
//     creates the receipt — before the Slack ack — carries
//     MentionOnlyLane whenever the room has outsider bindings, and a
//     process that exits before the lane has recorded its selection has
//     the whole lane re-run at the next startup (citadel gate r7);
//   - gc's four-minute session.message timeout ends the wait. A late
//     delivery is still possible, so the lane keeps the original request
//     and never posts a second copy on that event;
//   - only for human-authored, admissible messages (bot posts are never
//     an ask — the session's own replies through /publish must not wake
//     it in its own thread);
//   - never for a mention-only binding whose session IS a company member
//     of the room: the gateway already delivers that message to it, and
//     a second copy would be the double delivery this lane exists to
//     avoid. A seat that the roster lacks can get the line on both roads:
//     there the gateway goes first (gatewayFirst) and one claim decides
//     (takeFromMentionOnly);
//   - with the same selection rules as the legacy lane
//     (selectMentionOnlyTargets): bot @mention, `@handle:` prefix naming
//     the binding's handle, or a reply in a thread the session posted in
//     (own-thread registry, Slack scan fallback for pre-registry threads).
//     "The bot" is the SWITCHBOARD's bot user: a company room's copies can
//     be delivered by persona apps too, whose envelope names the persona's
//     bot, so the mention is pinned on SLACK_APP_ID /
//     SLACK_SWITCHBOARD_BOT_USER_ID when configured (switchboardBot).
//     MULTI-APP LAYOUT (SLACK_APP_ID set, persona apps subscribed to the
//     room's message events): set SLACK_SWITCHBOARD_BOT_USER_ID. Without it
//     a persona copy cannot recognize a switchboard @mention; the layout
//     stays safe — such a copy never settles the admission intent, the
//     switchboard's copy takes the intent over before its ack
//     (adoptMentionOnlyIntent) and only a run that can recognize the
//     mention, live or replayed, settles it (citadel gate r8) — at a cost:
//     in a room the switchboard app delivers no copy for, every human
//     message keeps its intent and is re-selected at each startup until the
//     replay's 24-hour bound.
//
// Channels without mention-only bindings take exactly the path they took
// before this file existed. The lane runs asynchronously under
// deliverWG (tests wait on it) and mentionOnlyWG, which shutdown joins
// (main.go step 3b) once cfg.draining has stopped the retry ladder; it
// does not hold a dispatch slot (the company receipt's delivery holds
// one) — the injection set is bounded by the room's mention-only bindings.

// mentionOnlyForCompanyRoom decides whether the lane has anything to do
// for an admitted company-room message and, if so, runs it in the
// background. room is the directory entry the admission matched.
func (g *companyGateway) mentionOnlyForCompanyRoom(env slackEventEnvelope, ev slackMessageEvent, room *CompanyRoom) {
	outsiders := g.mentionOnlyOutsiders(ev, room, true)
	if len(outsiders) == 0 {
		return
	}
	line := mentionOnlyReplay{ev: ev}
	for _, b := range outsiders {
		line.held = append(line.held, b.SessionID)
	}
	var chosen func([]mentionOnlyTarget)
	if g.enterStartQueue(line) {
		origin := ReceiptOrigin{TeamID: env.TeamID, ChannelID: ev.Channel, TS: ev.TS}
		chosen = func(targets []mentionOnlyTarget) {
			g.letNewerLinesGo(line, g.mentionOnlyAlreadyReached(origin, targets))
		}
	}
	g.goMentionOnly(func() {
		if !g.waitForStart() {
			log.Printf("company: mention-only lane chan=%s ts=%s the adapter stops before its start was through — not posted, Slack brings the message again", ev.Channel, ev.TS)
			return
		}
		if chosen != nil {
			defer g.letNewerLinesGo(line, nil)
		}
		g.deliverMentionOnlyForCompanyRoom(env, ev, outsiders, chosen)
	})
}

// enterStartQueue notes a mention that has to wait for the start, and reports
// false when the start is through.
func (g *companyGateway) enterStartQueue(line mentionOnlyReplay) bool {
	g.startMu.Lock()
	defer g.startMu.Unlock()
	if g.barrier.Load() {
		return false
	}
	g.startQueue = append(g.startQueue, line)
	return true
}

// openBarrier ends the start. The mentions that waited for it go on record in the
// same moment, so that they keep their order. Not before: the lines of channels
// that are no company room go by the same record and do not wait for this start,
// which can take long when the receipts cannot be read.
func (g *companyGateway) openBarrier() {
	g.startMu.Lock()
	defer g.startMu.Unlock()
	for _, line := range g.startQueue {
		for _, session := range line.held {
			g.cfg.mentionOnlyOrder.set(session, line.ev.TS, true)
		}
	}
	g.startQueue = nil
	g.barrier.Store(true)
}

// waitForStart holds a line back until the start has read what the last run
// left, however long that takes: an app_mention copy does not pass the admission
// barrier, and would go ahead of older lines that are not on record yet. It
// reports false when the adapter stops first. The message's own copy was answered
// with a 503 then, and Slack sends that one again: for about five minutes, and
// for hours with the app's Delayed Events on, as docs/company-rooms.md asks.
func (g *companyGateway) waitForStart() bool {
	for !g.barrier.Load() {
		if !sleepUnlessDraining(g.cfg, 20*time.Millisecond) {
			return false
		}
	}
	return true
}

// goMentionOnly runs one line's lane in the background.
func (g *companyGateway) goMentionOnly(lane func()) {
	g.deliverWG.Add(1)
	g.mentionOnlyWG.Add(1)
	go func() {
		defer g.deliverWG.Done()
		defer g.mentionOnlyWG.Done()
		if g.mentionOnlyLaneStart != nil && !g.mentionOnlyLaneStart() {
			return
		}
		lane()
	}()
}

// mentionOnlyOutsiders returns the room's mention-only bindings the lane
// serves for ev: none for a bot post, and never a binding whose session is
// a company member of the room. Also asked at admission (verbose false),
// to decide whether the receipt must carry the lane's replay intent.
func (g *companyGateway) mentionOnlyOutsiders(ev slackMessageEvent, room *CompanyRoom, verbose bool) []mentionOnlyBinding {
	if g == nil || room == nil || g.cfg.mentionOnly == nil {
		return nil
	}
	bindings := g.cfg.mentionOnly.ForChannel(ev.Channel)
	if len(bindings) == 0 {
		return nil
	}
	// A bot post is never an ask (mirrors processSlackEvent's peer-bot
	// branch): the session's own threaded replies land here as bot
	// posts, and delivering them back would wake it on itself.
	if ev.BotID != "" || ev.Subtype == "bot_message" || ev.User == "" {
		return nil
	}
	// Company members are the gateway's own audience; a mention-only
	// binding for one of them is redundant here, never a second copy.
	members := g.companyMemberSessions(room)
	outsiders := bindings[:0:0]
	for _, b := range bindings {
		if isCompanyMemberBinding(b, members) {
			if verbose {
				log.Printf("company: mention-only binding session=%s chan=%s is a company member of room %s — gateway delivery covers it, lane skipped",
					b.SessionID, ev.Channel, room.Name)
			}
			continue
		}
		outsiders = append(outsiders, b)
	}
	return outsiders
}

// mentionOnlyAdmissionIntent is the replay intent the admission write puts
// on a new receipt (nil when the lane has nothing to do for ev): the lane
// itself runs only after the Slack ack, so this is what a process that
// exits in between leaves for the startup replay (citadel gate r7).
func (g *companyGateway) mentionOnlyAdmissionIntent(env slackEventEnvelope, ev slackMessageEvent, room *CompanyRoom) *MentionOnlyLaneIntent {
	if len(g.mentionOnlyOutsiders(ev, room, false)) == 0 {
		return nil
	}
	return &MentionOnlyLaneIntent{AppID: env.APIAppID, BotUserID: env.botUserID(), Run: adapterRun}
}

// adoptMentionOnlyIntent runs on the duplicate branch, BEFORE the ack: when
// this copy is the switchboard app's and the unsettled intent on the receipt
// carries another app's identity (a persona copy was admitted first), the
// intent takes the switchboard's — so a process that exits after this ack has
// the startup replay run AS the switchboard copy, the only one that
// recognizes a switchboard @mention while SLACK_SWITCHBOARD_BOT_USER_ID is
// unset (citadel read r4 MINOR 1). An error means the caller answers 503.
func (g *companyGateway) adoptMentionOnlyIntent(env slackEventEnvelope, existing *IngressReceipt) error {
	if g.cfg.slackAppID == "" || env.APIAppID != g.cfg.slackAppID ||
		existing == nil || existing.MentionOnlyLane == nil || existing.MentionOnlyLane.AppID == env.APIAppID {
		return nil
	}
	return g.commitReceipt(existing, func(cur *IngressReceipt) {
		// Settled meanwhile by a run that could recognize the mention: stays so.
		if cur.MentionOnlyLane != nil {
			intent := *cur.MentionOnlyLane
			intent.AppID, intent.BotUserID = env.APIAppID, env.botUserID()
			cur.MentionOnlyLane = &intent
		}
	})
}

// noteNothingPosted puts on the receipt that this run could not finish its
// selection and has posted the line to none of the sessions it may still be for.
// The next start then posts it without a look. Another copy of the message can
// have the line in hand: then nothing is said. One that takes it later finds the
// receipt and writes its choice there before it posts.
func (g *companyGateway) noteNothingPosted(origin ReceiptOrigin, bindings []mentionOnlyBinding) {
	store := g.store()
	if store == nil {
		return
	}
	r, err := store.Get(origin)
	if err != nil || r == nil {
		return
	}
	ours := func(r *IngressReceipt) bool { return r.MentionOnlyLane != nil && r.MentionOnlyLane.Run == adapterRun }
	if !ours(r) || slices.ContainsFunc(bindings, func(b mentionOnlyBinding) bool {
		_, taken := g.cfg.channelClaims.await(mentionOnlyDeliveryClaimKey(b.SessionID, origin.ChannelID, origin.TS))
		return taken
	}) {
		return
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		if ours(cur) {
			intent := *cur.MentionOnlyLane
			intent.NothingPosted = true
			cur.MentionOnlyLane = &intent
		}
	}); err != nil {
		log.Printf("company: mention-only lane chan=%s ts=%s could not record that nothing was posted (%v) — the next start looks first", origin.ChannelID, origin.TS, err)
	}
}

// settleMentionOnlyIntent clears the admission intent of a lane run that
// has nothing to record (nobody selected, or everyone already reached). A
// run with targets clears it in the commit that writes them as pending
// (recordMentionOnlyOutcome). No receipt (the app_mention twin outran the
// message copy) or no intent: nothing to write.
func (g *companyGateway) settleMentionOnlyIntent(origin ReceiptOrigin) {
	store := g.store()
	if store == nil {
		return
	}
	r, err := store.Get(origin)
	if err != nil || r == nil || r.MentionOnlyLane == nil {
		return
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) { cur.MentionOnlyLane = nil }); err != nil {
		log.Printf("company: mention-only lane chan=%s ts=%s could not settle its admission intent (%v) — the next startup re-runs the selection",
			origin.ChannelID, origin.TS, err)
	}
}

// switchboardBot returns the bot user id an @mention must name to count
// as "the bot was mentioned", and whether this copy of the event was
// delivered by the switchboard app. With SLACK_APP_ID unset every copy is
// taken as the switchboard's (the documented manifest split: only the
// switchboard subscribes app_mention); with it set, a persona app's copy
// contributes neither its app_mention type nor its own bot user id.
func (g *companyGateway) switchboardBot(env slackEventEnvelope) (botUserID string, fromSwitchboard bool) {
	fromSwitchboard = g.cfg.slackAppID == "" || env.APIAppID == g.cfg.slackAppID
	botUserID = g.cfg.companySelfBotUserID
	if botUserID == "" && fromSwitchboard {
		botUserID = env.botUserID()
	}
	return botUserID, fromSwitchboard
}

// mentionOnlyAlreadyReached drops the targets the receipt durably records
// as delivered or as the gateway's own, and marks those another run of the
// adapter left pending. No store, no receipt yet (the app_mention twin can
// outrun the message copy) or a read error all leave the in-memory claim as the
// only guard — exactly the pre-round-6 behavior.
func (g *companyGateway) mentionOnlyAlreadyReached(origin ReceiptOrigin, targets []mentionOnlyTarget) []mentionOnlyTarget {
	store := g.store()
	if store == nil {
		return targets
	}
	r, err := store.Get(origin)
	if err != nil || r == nil {
		return targets
	}
	// Matched across the binding's identifiers: a binding re-made under
	// another identifier (name -> id) must still find the marker written
	// under the old one (codex r7 P2).
	reached := func(b mentionOnlyBinding) bool {
		for _, sid := range r.MentionOnlyDelivered {
			if b.matchesSession(sid) {
				return true
			}
		}
		return g.hasTarget(r, b)
	}
	out := targets[:0:0]
	for _, t := range targets {
		if reached(t.binding) {
			log.Printf("company: mention-only lane session=%s chan=%s ts=%s already delivered, or the gateway's to deliver, per the durable receipt — skipped",
				t.binding.SessionID, origin.ChannelID, origin.TS)
			// Nothing may wait for it any more, and no later start look at it.
			g.cfg.mentionOnlyOrder.set(t.binding.SessionID, origin.TS, false)
			if slices.ContainsFunc(r.MentionOnlyPending, func(p MentionOnlyPendingTarget) bool { return t.binding.matchesSession(p.SessionID) }) {
				g.recordMentionOnlyOutcome(origin, []mentionOnlyTarget{t}, nil, false, true)
			}
			continue
		}
		t.cameIn = r.ReceivedAt
		// Every road back to a line that another run of the adapter left
		// pending comes by here: it may have been posted already. So may one
		// whose lane that run did not get to the end of its selection: the
		// app_mention copy can post before there is a receipt to write to.
		t.replayed = r.MentionOnlyLane != nil && r.MentionOnlyLane.Run != adapterRun && !r.MentionOnlyLane.NothingPosted
		for _, pt := range r.MentionOnlyPending {
			if t.binding.matchesSession(pt.SessionID) {
				t.replayed = !pt.NotThere && pt.Run != adapterRun
				t.retried, t.cutBefore, t.earlier = pt.NotThere, pt.BehindCut, pt
			}
		}
		out = append(out, t)
	}
	return out
}

// recordMentionOnlyOutcome writes a lane run's state onto the receipt in
// one generation-checked commit (the company delivery commits to the same
// receipt) — called once before dispatch with every target as pending, and
// once after with the CONFIRMED results: reached sessions join MentionOnlyDelivered
// and leave MentionOnlyPending; still-failed targets join
// MentionOnlyPending unless another copy has reached them meanwhile. Only
// injections this run saw gc accept count as reached — the delivery log is
// provisional (written before the POST) and is never read as proof (codex
// r6 P2). Best-effort: a failed write leaves the in-memory claim as the
// only guard, as before round 6.
func (g *companyGateway) recordMentionOnlyOutcome(origin ReceiptOrigin, reached, failed []mentionOnlyTarget, waitForReceipt, keepIntent bool) {
	store := g.store()
	if store == nil || (len(reached) == 0 && len(failed) == 0) {
		return
	}
	var r *IngressReceipt
	// The app_mention twin can outrun the message copy that creates the
	// receipt; after a delivery, give admission a moment before giving up
	// (the pre-dispatch write never delays the injection for it).
	attempts := 1
	if waitForReceipt {
		attempts = 4
	}
	for attempt := 0; attempt < attempts; attempt++ {
		var err error
		if r, err = store.Get(origin); err != nil {
			log.Printf("company: mention-only lane chan=%s ts=%s receipt read failed (%v) — outcome not recorded", origin.ChannelID, origin.TS, err)
			return
		}
		if r != nil || attempt == attempts-1 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if r == nil {
		log.Printf("company: mention-only lane chan=%s ts=%s has no receipt — outcome not recorded", origin.ChannelID, origin.TS)
		return
	}
	merge := func(cur *IngressReceipt) {
		// The selection is on the receipt from here on: the admission
		// intent has done its job — unless the selection is unfinished,
		// when the next startup must run it again (keepIntent).
		if !keepIntent {
			cur.MentionOnlyLane = nil
		}
		done := make(map[string]bool, len(cur.MentionOnlyDelivered)+len(reached))
		for _, sid := range cur.MentionOnlyDelivered {
			done[sid] = true
		}
		for _, t := range reached {
			if !done[t.binding.SessionID] {
				done[t.binding.SessionID] = true
				cur.MentionOnlyDelivered = append(cur.MentionOnlyDelivered, t.binding.SessionID)
			}
		}
		sort.Strings(cur.MentionOnlyDelivered)
		// A pending entry is matched across the binding's identifiers, like
		// the replay that resolves it: written under the session's name, it
		// must still leave when the binding re-made under the gc id is the
		// one reached (citadel gate r7 Minor).
		reachedAs := func(sid string) bool {
			if done[sid] {
				return true
			}
			for _, t := range reached {
				if t.binding.matchesSession(sid) {
					return true
				}
			}
			return false
		}
		notThere := func(t mentionOnlyTarget) bool {
			return waitForReceipt && (t.open == nil || t.open.postedAt.IsZero())
		}
		pending := cur.MentionOnlyPending[:0:0]
		queued := make(map[string]bool)
		for _, pt := range cur.MentionOnlyPending {
			if !reachedAs(pt.SessionID) && !queued[pt.SessionID] {
				queued[pt.SessionID] = true
				for _, t := range failed {
					if t.binding.matchesSession(pt.SessionID) && !t.waited() {
						pt.NotThere, pt.BehindCut = notThere(t), pt.BehindCut || t.behindCut()
						pt.take(t.open)
						if waitForReceipt || !t.replayed {
							pt.Run = adapterRun // until the look, it stays the earlier run's
						}
					}
				}
				pending = append(pending, pt)
			}
		}
		for _, t := range failed {
			if !done[t.binding.SessionID] && !queued[t.binding.SessionID] {
				queued[t.binding.SessionID] = true
				pt := MentionOnlyPendingTarget{SessionID: t.binding.SessionID, Reason: t.reason, NotThere: notThere(t), BehindCut: t.behindCut()}
				pt.take(t.open)
				if waitForReceipt || !t.replayed {
					pt.Run = adapterRun
				}
				pending = append(pending, pt)
			}
		}
		cur.MentionOnlyPending = pending
	}
	if err := g.commitReceipt(r, merge); err != nil {
		log.Printf("company: mention-only lane chan=%s ts=%s could not record its outcome on the receipt (%v) — the in-memory claim stays the only redelivery guard",
			origin.ChannelID, origin.TS, err)
	}
}

// recordMentionOnlyOpen keeps on the receipt, for the next start, what the lane
// knows about a line that is typed and not read yet, or that was told about.
func (g *companyGateway) recordMentionOnlyOpen(origin ReceiptOrigin, t mentionOnlyTarget) {
	store := g.store()
	if store == nil || t.open == nil {
		return
	}
	r, err := store.Get(origin)
	if err == nil && r != nil {
		err = g.commitReceipt(r, func(cur *IngressReceipt) {
			pending, found := slices.Clone(cur.MentionOnlyPending), false
			for i := range pending {
				if t.binding.matchesSession(pending[i].SessionID) {
					pending[i].take(t.open)
					found = true
				}
			}
			if !found && !slices.ContainsFunc(cur.MentionOnlyDelivered, t.binding.matchesSession) {
				// The mention copy took the line before there was a receipt.
				pt := MentionOnlyPendingTarget{SessionID: t.binding.SessionID, Reason: t.reason, BehindCut: t.behindCut(), Run: adapterRun}
				pt.take(t.open)
				pending = append(pending, pt)
			}
			cur.MentionOnlyPending = pending
		})
	}
	if err != nil {
		log.Printf("company: mention-only lane chan=%s ts=%s could not record a typed line (%v) — the next start looks for it", origin.ChannelID, origin.TS, err)
	}
}

// confirmMentionOnlyAsync awaits the terminal result of a session.message
// request gc accepted asynchronously (HTTP 202), on the same durable event
// stream the company delivery uses. Only a delivered result counts as
// delivered. A failure other than gc's timeout releases the claim and
// lets the ladder post again.
//
// An interrupted wait (stream error, disconnect, timeout) is NOT a failed
// request — the original may still deliver — so the same request is
// re-confirmed a bounded number of times here, and a wait still interrupted
// after them is uncertain: the lane keeps the request and asks again on its
// retry ladder, and never posts a second copy (gp-00be item 2).
func (g *companyGateway) confirmMentionOnlyAsync(requestID, eventCursor string, wait time.Duration) (string, mentionOnlyConfirmOutcome) {
	if g.asyncResultTimeout > 0 {
		wait = min(wait, g.asyncResultTimeout)
	}
	until := time.Now().Add(wait)
	td := TargetDelivery{RequestID: requestID, EventCursor: eventCursor}
	res := g.awaitCompanyMessageResult(context.Background(), td, wait)
	for attempt := 0; res.disposition == postRetryable && attempt < companyMentionOnlyConfirmRetries && time.Now().Before(until); attempt++ {
		if g.cfg.draining != nil && g.cfg.draining.Load() {
			break
		}
		log.Printf("company: mention-only async request %s: confirmation interrupted (%s) — re-confirming, not re-posting (attempt %d/%d)",
			requestID, res.detail, attempt+1, companyMentionOnlyConfirmRetries)
		res = g.awaitCompanyMessageResult(context.Background(), td, time.Until(until))
	}
	switch res.disposition {
	case postDelivered:
		return res.detail, mentionOnlyConfirmDelivered
	case postRetryable:
		return res.detail, mentionOnlyConfirmUncertain
	default:
		if res.errorCode == "timeout" || res.errorCode == "internal_error" {
			return res.detail, mentionOnlyConfirmUncertain
		}
		return res.detail, mentionOnlyConfirmFailed
	}
}

// companyMentionOnlyConfirmRetries bounds the re-confirmations of one
// accepted request after an interrupted event-stream wait.
const companyMentionOnlyConfirmRetries = 3

// companyMentionOnlyReplayMaxAge bounds the startup replay: an injection
// still pending on a receipt older than this is left alone (and ages out
// with the receipt) rather than waking a session about a stale message.
const companyMentionOnlyReplayMaxAge = 24 * time.Hour

// mentionOnlyReplay is a receipt with mention-only injections that the last
// run left pending, or with a selection it did not finish.
type mentionOnlyReplay struct {
	r       *IngressReceipt
	ev      slackMessageEvent
	targets []mentionOnlyTarget
	// keep holds the pending entries' OWN identifiers: an entry written
	// under a session's old name and matched by its rebound binding must
	// survive the prune in replayMentionOnly, or a restart before the
	// replay's pending write loses it (codex r8 P2).
	keep map[string]bool
	held []string // the sessions for which the line is on record
}

// mentionOnlyReplays finds what the last run left on the mention-only road and
// puts every line that waits there on record, in cfg.mentionOnlyOrder. The
// start calls it before the admission barrier opens and before any of these
// lines is posted: a line that found no older one on record would go ahead of
// it (gp-pxpqs).
func (g *companyGateway) mentionOnlyReplays() (replays []mentionOnlyReplay, err error) {
	if g == nil || g.cfg.mentionOnly == nil {
		return nil, nil
	}
	store := g.store()
	if store == nil {
		return nil, nil
	}
	receipts, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("mention-only replay scan: %w", err)
	}
	now := g.now()
	for _, r := range receipts {
		if len(r.MentionOnlyPending) == 0 && r.MentionOnlyLane == nil {
			continue
		}
		if now.Sub(r.ReceivedAt) > companyMentionOnlyReplayMaxAge {
			continue
		}
		var ev slackMessageEvent
		body, _ := redactEventContent(store.receiptBody(r))
		if err := json.Unmarshal(body, &ev); err != nil || ev.Channel == "" || ev.TS == "" {
			log.Printf("company: mention-only replay %s: event body unavailable — %d pending injection(s) left (unsettled admission intent: %t)",
				r.ID, len(r.MentionOnlyPending), r.MentionOnlyLane != nil)
			continue
		}
		p := mentionOnlyReplay{r: r, ev: ev, keep: make(map[string]bool, len(r.MentionOnlyPending))}
		var members map[string]bool
		if room, ok := g.dirStore.Snapshot().RoomByChannel(r.Origin.TeamID, ev.Channel); ok {
			members = g.companyMemberSessions(room)
			if r.MentionOnlyLane != nil {
				// Until the lane has chosen again, the line can be for any of them.
				for _, b := range g.mentionOnlyOutsiders(ev, room, false) {
					p.held = append(p.held, b.SessionID)
				}
			}
		}
		bindings := g.cfg.mentionOnly.ForChannel(ev.Channel)
		for _, pt := range r.MentionOnlyPending {
			for _, b := range bindings {
				if b.matchesSession(pt.SessionID) && !isCompanyMemberBinding(b, members) {
					p.targets = append(p.targets, mentionOnlyTarget{binding: b, reason: pt.Reason})
					p.keep[pt.SessionID] = true
					p.held = append(p.held, b.SessionID)
					break
				}
			}
		}
		for _, session := range p.held {
			// The lane's first step takes out one that holds nothing.
			g.cfg.mentionOnlyOrder.set(session, ev.TS, true)
		}
		replays = append(replays, p)
	}
	return replays, nil
}

// replayMentionOnly re-runs the lane for every receipt that still lists
// pending mention-only injections (codex r6 P1): the event was acked at
// admission, Slack owes no redelivery, and the company sweep drives only the
// company delivery. Called once after startup recovery opens the barrier. A
// pending session whose binding has since been removed — or that became a
// company member of the room — is dropped from the list.
func (g *companyGateway) replayMentionOnly(replays []mentionOnlyReplay) {
	for _, p := range replays {
		r, ev := p.r, p.ev
		chosen := func(targets []mentionOnlyTarget) {
			g.letNewerLinesGo(p, g.mentionOnlyAlreadyReached(r.Origin, targets))
		}
		if r.MentionOnlyLane != nil {
			// The previous run exited between the ack and the lane's first
			// write (citadel gate r7), or left its selection unfinished (failed
			// own-thread scan, a persona copy that cannot see a switchboard
			// mention): the WHOLE lane runs again — selection included — on an
			// envelope rebuilt from the receipt. A finished selection's pending
			// write clears the intent; an unfinished one keeps it BESIDE its
			// pending entries, and this re-run selects those bindings again
			// (sessions already reached are skipped; an entry it does not
			// select again stays pending for the startup after).
			g.goMentionOnly(func() {
				defer g.letNewerLinesGo(p, nil)
				g.replayMentionOnlyLane(r, ev, chosen)
			})
			continue
		}
		if dropped := len(r.MentionOnlyPending) - len(p.targets); dropped > 0 {
			if err := g.commitReceipt(r, func(cur *IngressReceipt) {
				kept := cur.MentionOnlyPending[:0:0]
				for _, pt := range cur.MentionOnlyPending {
					if p.keep[pt.SessionID] {
						kept = append(kept, pt)
					}
				}
				cur.MentionOnlyPending = kept
			}); err != nil {
				log.Printf("company: mention-only replay %s: could not drop %d unbound pending injection(s): %v", r.ID, dropped, err)
			}
		}
		if len(p.targets) == 0 {
			continue
		}
		log.Printf("company: mention-only replay chan=%s ts=%s — %d injection(s) left pending by the previous run", ev.Channel, ev.TS, len(p.targets))
		origin := r.Origin
		g.goMentionOnly(func() {
			defer g.letNewerLinesGo(p, nil)
			chosen(p.targets)
			explicit, _ := resolveAddressTarget(g.cfg, g.cfg.handleAliases, g.cfg.subteamAliases, ev.Text)
			g.runMentionOnlyTargets(origin, ev, explicit, p.targets, false)
		})
	}
}

// letNewerLinesGo takes a line off the record of every session but those of
// targets, which the lane works on and takes out itself. During shutdown the
// lines keep their order to the end.
func (g *companyGateway) letNewerLinesGo(p mentionOnlyReplay, targets []mentionOnlyTarget) {
	if g.cfg.draining != nil && g.cfg.draining.Load() {
		return
	}
	for _, session := range p.held {
		if !slices.ContainsFunc(targets, func(t mentionOnlyTarget) bool { return t.binding.SessionID == session }) {
			g.cfg.mentionOnlyOrder.set(session, p.ev.TS, false)
		}
	}
}

// replayMentionOnlyLane re-enters the live lane for a receipt whose
// admission intent was never settled. The envelope carries what selection
// reads: the team, the delivering app, and that app's bot user.
func (g *companyGateway) replayMentionOnlyLane(r *IngressReceipt, ev slackMessageEvent, chosen func([]mentionOnlyTarget)) {
	var outsiders []mentionOnlyBinding
	if room, ok := g.dirStore.Snapshot().RoomByChannel(r.Origin.TeamID, ev.Channel); ok {
		outsiders = g.mentionOnlyOutsiders(ev, room, true)
	}
	if len(outsiders) == 0 {
		// No longer a company room, or no outsider binding left to serve.
		g.settleMentionOnlyIntent(r.Origin)
		return
	}
	env := slackEventEnvelope{Type: "event_callback", TeamID: r.Origin.TeamID, APIAppID: r.APIAppID, EventID: r.EventID, replayed: true}
	if r.MentionOnlyLane.AppID != "" {
		env.APIAppID = r.MentionOnlyLane.AppID
	}
	if r.MentionOnlyLane.BotUserID != "" {
		env.Authorizations = []slackEventAuthorization{{UserID: r.MentionOnlyLane.BotUserID, IsBot: true}}
	}
	log.Printf("company: mention-only replay chan=%s ts=%s — the previous run exited before the lane recorded its selection; running it again", ev.Channel, ev.TS)
	g.deliverMentionOnlyForCompanyRoom(env, ev, outsiders, chosen)
}

// sleepUnlessDraining waits d in short slices and gives up (false) as soon
// as shutdown begins, so the retry ladder never holds shutdown for a full
// backoff step.
func sleepUnlessDraining(cfg config, d time.Duration) bool {
	return waitUnlessDraining(context.Background(), cfg, d, nil)
}

// Shared by mention-only retries and the durable inbound hold worker. Waking
// early requests another pass; cancellation/drain never starts another send.
func waitUnlessDraining(ctx context.Context, cfg config, d time.Duration, wake <-chan struct{}) bool {
	const slice = 200 * time.Millisecond
	for d > 0 {
		if cfg.draining != nil && cfg.draining.Load() {
			return false
		}
		step := d
		if step > slice {
			step = slice
		}
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-wake:
			timer.Stop()
			return cfg.draining == nil || !cfg.draining.Load()
		case <-timer.C:
		}
		d -= step
	}
	return cfg.draining == nil || !cfg.draining.Load()
}

// companyMentionOnlyRetryBackoff paces the in-place retries of a failed
// mention-only injection (codex r5 P1) — in both lanes since round 7: the
// legacy lane's event is acked to Slack before it runs too, so nothing
// upstream retries for it either (retryMentionOnlyFailed). Package-level
// so tests can shorten it.
var companyMentionOnlyRetryBackoff = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// companyMemberSessions returns every LOCAL-city session the bindings
// snapshot resolves for the room's declared members. A binding that
// targets another city names a session in that city's namespace; a local
// mention-only binding with the same name is a different session, and
// the gateway delivers only to the remote one — so remote bindings never
// enter the exclusion set (codex r5 P2). Agents that the roster lacks are
// not part of this set: who of them gets the line is known only at delivery
// time, and takeFromMentionOnly sees to it that their session gets it once.
func (g *companyGateway) companyMemberSessions(room *CompanyRoom) map[string]bool {
	out := make(map[string]bool)
	if g == nil || room == nil || g.bindStore == nil {
		return out
	}
	bindings := g.bindStore.Snapshot()
	for _, agent := range room.Members {
		bd, ok := bindings.BindingFor(room.Name, agent)
		if !ok || bd == nil || bd.Session == "" {
			continue
		}
		if bd.City != "" && bd.City != g.cfg.cityName {
			continue
		}
		out[bd.Session] = true
	}
	return out
}

// takeFromMentionOnly keeps a line from reaching a session twice: once as a seat
// that the roster lacks (wakes), and once as a session registered mention-only
// here. The lane lets the gateway go first (gatewayFirst). The gateway takes the
// claim by which the lane posts, so also when the lane did not wait to the end,
// whoever has the claim delivers the line. kept are the wakes the gateway has.
// settle ends the claims, with true once the receipt has the targets; it counts
// the first time.
func (g *companyGateway) takeFromMentionOnly(r *IngressReceipt, room *CompanyRoom, wakes []WakeTarget) (kept []WakeTarget, settle func(ours bool)) {
	var claims []string
	end := func(claims []string, ours bool) {
		for _, c := range claims {
			if ours {
				g.cfg.channelClaims.commit(c)
			} else {
				g.cfg.channelClaims.forget(c)
			}
		}
	}
	for _, w := range wakes {
		session, city, _ := g.seatSession(g.bindStore.Snapshot(), room, w.Agent.Name, true)
		var own []string
		lanes := false
		if g.cfg.mentionOnly != nil && g.isOwnCity(city) {
			for _, b := range g.cfg.mentionOnly.ForChannel(r.Origin.ChannelID) {
				if !b.matchesSession(session) {
					continue
				}
				claim := mentionOnlyDeliveryClaimKey(b.SessionID, r.Origin.ChannelID, r.Origin.TS)
				if free, _ := g.cfg.channelClaims.begin(claim); free {
					own = append(own, claim)
				} else {
					lanes = true
				}
				lanes = lanes || slices.ContainsFunc(r.MentionOnlyDelivered, b.matchesSession) ||
					slices.ContainsFunc(r.MentionOnlyPending, func(p MentionOnlyPendingTarget) bool {
						// One that was never posted, and one of this run, lets the gateway go first.
						return !p.NotThere && p.Run != adapterRun && b.matchesSession(p.SessionID)
					})
			}
		}
		if lanes {
			end(own, false)
			log.Printf("company: receipt=%s agent=%s session=%s: the mention-only lane has this line for the session, so the gateway leaves it", r.ID, w.Agent.Name, session)
			continue
		}
		claims = append(claims, own...)
		kept = append(kept, w)
	}
	return kept, func(ours bool) {
		end(claims, ours)
		claims = nil
	}
}

// mentionOnlyGatewayTurn is how long the lane lets the gateway go first with a
// line that both could give to one session.
var mentionOnlyGatewayTurn = 30 * time.Second

// gatewayFirst lets the gateway choose whom it gives the line, where the target is
// also the session of a seat that the roster lacks. The gateway's is the better
// road there: it finds the session that a seat runs now, while the lane ends with
// one that is gone. over says that the line is not the lane's to post: the gateway
// has it, or the adapter stops, and then it is left for the next start. When the
// gateway does not get to it in time, the lane goes on, and the claim still lets one
// of them deliver. A reply that waits for the post above it (waitsForPostAbove) is
// one that the gateway comes back to, so its time does not run. Newer lines of the
// session wait behind this one meanwhile.
func (g *companyGateway) gatewayFirst(origin ReceiptOrigin, t mentionOnlyTarget) (o mentionOnlyOutcomes, over bool) {
	store := g.store()
	if store == nil || g.dirStore == nil || g.bindStore == nil {
		return o, false
	}
	dir := g.dirStore.Snapshot()
	room, ok := dir.RoomByChannel(origin.TeamID, origin.ChannelID)
	if !ok || !slices.ContainsFunc(dir.agents, func(a CompanyAgent) bool {
		session, city, bound := g.seatSession(g.bindStore.Snapshot(), room, a.Name, true)
		return bound && g.isOwnCity(city) && t.binding.matchesSession(session)
	}) {
		return o, false
	}
	waits := false
	for until := time.Now().Add(mentionOnlyGatewayTurn); time.Now().Before(until); {
		r, err := store.Get(origin)
		if err == nil && r != nil && r.Reason == companyReasonPostAbove {
			until = time.Now().Add(mentionOnlyGatewayTurn)
		}
		if err == nil && r != nil && (len(r.Targets) > 0 || isTerminalStatus(r.Status)) {
			if over = g.hasTarget(r, t.binding); over {
				o.settled = append(o.settled, t)
				g.cfg.mentionOnlyOrder.set(t.binding.SessionID, origin.TS, false)
			}
			return o, over
		}
		if !waits {
			waits = true
			g.cfg.mentionOnlyOrder.set(t.binding.SessionID, origin.TS, true)
		}
		if !sleepUnlessDraining(g.cfg, 50*time.Millisecond) {
			o.failed = append(o.failed, t)
			return o, true
		}
	}
	return o, false
}

// hasTarget reports whether the gateway gives the receipt's line to the session of b.
func (g *companyGateway) hasTarget(r *IngressReceipt, b mentionOnlyBinding) bool {
	for _, td := range r.Targets {
		if g.isOwnCity(td.City) && b.matchesSession(td.Session) {
			return true
		}
	}
	return false
}

func isCompanyMemberBinding(b mentionOnlyBinding, members map[string]bool) bool {
	for session := range members {
		if b.matchesSession(session) {
			return true
		}
	}
	return false
}

// deliverMentionOnlyForCompanyRoom is the lane body: selection, then the
// shared injection path (deliverMentionOnly). Runs in its own goroutine.
// chosen, when set, hears the selection before anything is posted.
func (g *companyGateway) deliverMentionOnlyForCompanyRoom(env slackEventEnvelope, ev slackMessageEvent, bindings []mentionOnlyBinding, chosen func([]mentionOnlyTarget)) {
	cfg := g.cfg
	isThreadReply := ev.ThreadTS != "" && ev.ThreadTS != ev.TS
	// The legacy dispatcher's address resolution (`@handle:` prefix, labeled
	// and mapped User Group mentions — resolveAddressTarget), so a session
	// is addressed the same way in either kind of room. Thread-sticky
	// handles stay legacy-only: they are written by the alias dispatcher,
	// which never runs for a company room. No alias leg here either, so a
	// binding matched through the alias registry is always this lane's to
	// deliver (aliasLegDelivers stays false).
	target, _ := resolveAddressTarget(cfg, cfg.handleAliases, cfg.subteamAliases, ev.Text)
	botUID, fromSwitchboard := g.switchboardBot(env)
	// A persona app's copy with no switchboard bot user configured cannot
	// recognize a switchboard @mention (nor scan for its posts): what it
	// selects is delivered, but its selection is never complete, so it must
	// not settle the admission intent it shares with the switchboard's copy
	// (citadel gate r8 Major).
	blindCopy := !fromSwitchboard && botUID == ""
	in := mentionOnlyInput{
		bindings:      bindings,
		botMentioned:  (ev.Type == "app_mention" && fromSwitchboard) || slackTextMentionsUser(ev.Text, botUID),
		target:        target,
		isThreadReply: isThreadReply,
	}
	if target != "" && cfg.handleAliases != nil {
		in.aliasedSessionID, _ = cfg.handleAliases.Get(target)
	}
	scanFailed := false
	if isThreadReply {
		in.threadPosters, in.threadKnown = cfg.ownThreads.posters(ev.Channel, ev.ThreadTS)
		if !in.threadKnown {
			// Pre-registry thread: scan it once for the adapter's own bot
			// user, exactly like the legacy lane's fallback.
			if botUID != "" && cfg.slackBotToken != "" {
				fetchCtx, cancel := context.WithTimeout(context.Background(), threadContextFetchTimeout)
				found, err := fetchThreadHasOwnBotPost(fetchCtx, cfg.slackBotToken, ev.Channel, ev.ThreadTS, botUID, ev.TS)
				cancel()
				if err != nil {
					log.Printf("company: mention-only own-thread scan fetch failed chan=%s thread=%s: %v", ev.Channel, ev.ThreadTS, err)
					scanFailed = true
				} else {
					in.botPostedInThread = found
				}
			}
		}
	}
	origin := ReceiptOrigin{TeamID: env.TeamID, ChannelID: ev.Channel, TS: ev.TS}
	targets := selectMentionOnlyTargets(in)
	if scanFailed {
		// A failed scan is not evidence that the bot never posted: the
		// selection is unfinished, so the admission intent stays on the
		// receipt — whatever WAS selected (a handle, a bot mention) is
		// delivered now — and the next startup runs the lane, scan
		// included, again instead of settling a follow-up nobody else will
		// redeliver (codex r8 P2). Sessions reached now are skipped then.
		log.Printf("company: mention-only lane chan=%s ts=%s thread=%s selection unfinished (own-thread scan failed) — admission intent left for the startup replay",
			ev.Channel, ev.TS, ev.ThreadTS)
		g.noteNothingPosted(origin, bindings)
		if len(targets) == 0 {
			return
		}
	}
	if blindCopy && len(targets) == 0 {
		return
	}
	if len(targets) > 0 && cfg.arrival != nil {
		// This lane owns addressing for outsiders to company membership.
		// Reuse its selected targets; receipt routing alone cannot see them.
		if ev.Type == "app_mention" {
			// A live persona copy may admit the message before a switchboard
			// copy can recognize its target. Only a receipt predating this
			// arrival service proves recovery; durable markers dedup live twins.
			store := g.store()
			if store == nil {
				env.replayed = true
			} else if receipt, err := store.Get(origin); err != nil {
				env.replayed = true
			} else if receipt != nil {
				env.replayed = env.replayed || cfg.arrivalStarted.IsZero() || receipt.ReceivedAt.Before(cfg.arrivalStarted)
				env.receivedAt = receipt.ReceivedAt
			}
		}
		observeSlackArrival(cfg, env, ev, true, nil)
	}
	if chosen != nil {
		chosen(targets)
	}
	g.runMentionOnlyTargets(origin, ev, target, targets, scanFailed || blindCopy)
}

// runMentionOnlyTargets injects the selected targets (minus the ones the
// receipt durably records as reached), retries failures in place, and
// records the confirmed outcome on the receipt. Shared by the live lane and
// the startup replay of pending injections.
//
// selectionUnfinished says the caller could not finish selecting (own-thread
// scan failed): the outcome writes then leave the admission intent in place.
func (g *companyGateway) runMentionOnlyTargets(origin ReceiptOrigin, ev slackMessageEvent, explicitTarget string, targets []mentionOnlyTarget, selectionUnfinished bool) {
	cfg := g.cfg
	targets = g.mentionOnlyAlreadyReached(origin, targets)
	if len(targets) == 0 {
		if !selectionUnfinished {
			g.settleMentionOnlyIntent(origin)
		}
		return
	}
	text := rewriteSlackUserMentions(cfg, ev.Text)
	// Files are not downloaded on this path (the company hydrator owns
	// file rendering for members); the reminder still names every file.
	filesBlock := formatInboundFilesBlock(ev.Files, nil)
	if filesBlock != "" && !cfg.minimalInjection() {
		if strings.TrimSpace(text) == "" {
			text = filesBlock
		} else {
			text += "\n\n" + filesBlock
		}
	}
	inbound := externalInboundMessage{
		ProviderMessageID: ev.TS,
		Conversation: conversationRef{
			ScopeID:        cfg.cityName,
			Provider:       cfg.provider,
			AccountID:      cfg.accountID,
			ConversationID: ev.Channel,
			Kind:           "room",
		},
		Actor: externalActor{
			ID:          ev.User,
			DisplayName: resolveUserDisplayName(cfg, ev.User),
			IsBot:       false,
		},
		Text:             text,
		ExplicitTarget:   explicitTarget,
		ReplyToMessageID: ev.ThreadTS,
		DedupKey:         "slack-" + ev.TS,
		ReceivedAt:       time.Now().UTC(),
	}
	if cfg.minimalInjection() {
		inbound.Text = minimalDispatchParts(cfg, inbound, filesBlock)
		inbound.injectionPrepared = true
	}
	// Every selected target is written to the receipt as PENDING before the
	// first POST (codex r6 re-gate P1): a process that exits mid-run — a
	// slow gc can outlast shutdown's bounded join — leaves the work where
	// the startup replay finds it, and looks for the line before it posts.
	// The outcome write below clears what was reached.
	g.recordMentionOnlyOutcome(origin, nil, targets, false, selectionUnfinished)
	// settled = skipped on a committed claim: the app_mention twin (or a
	// redelivery) delivered it. It is recorded as reached here too, because
	// a twin that outran the message copy had no receipt to write to.
	lane := mentionOnlyLane{name: "company: mention-only lane", confirm: g.confirmMentionOnlyAsync, person: true, gateway: g, durable: true,
		onOpen: func(t mentionOnlyTarget) { g.recordMentionOnlyOpen(origin, t) },
		yield:  func(t mentionOnlyTarget) (mentionOnlyOutcomes, bool) { return g.gatewayFirst(origin, t) }}
	// The receipt is already admitted and acked, so nothing upstream retries
	// for us: the lane goes on with a target until it is done with it. A twin
	// or duplicate delivery arriving after a rejected attempt takes the
	// released claim itself, the lane then skips on its committed claim and
	// that copy records it.
	o := runMentionOnlyLane(cfg, lane, targets, inbound, nil)
	// Reached: everything this lane is done with. A held target's receipt
	// follow-up owns it, and an ended one is never posted again, so neither
	// is left pending for the startup replay to post a second copy.
	var reached []mentionOnlyTarget
	reached = append(append(append(append(reached, o.delivered...), o.settled...), o.held...), o.ended...)
	// One that shutdown cut off stays pending: the next start looks for it.
	failed := append(slices.Clone(o.failed), o.uncertain...)
	g.recordMentionOnlyOutcome(origin, reached, failed, true, selectionUnfinished)
	if len(failed) > 0 {
		log.Printf("company: mention-only lane chan=%s ts=%s UNDELIVERED %d injection(s) — message marked ⚠️, left pending on the receipt; the app_mention twin, a Slack redelivery or the next startup replay can still deliver them",
			ev.Channel, ev.TS, len(failed))
	}
	log.Printf("company: mention-only lane chan=%s ts=%s thread=%s delivered=%d failed=%d (company room; members delivered by the gateway)",
		ev.Channel, ev.TS, ev.ThreadTS, len(reached), len(failed))
}
