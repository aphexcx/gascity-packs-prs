package main

import (
	"context"
	"errors"
	"log"
	"slices"
	"sort"
	"time"
)

type threadParticipantKey struct {
	TeamID, ChannelID, ThreadRootTS string
}

type threadParticipantEvent struct {
	Agent      string
	TS         string
	ReceivedAt time.Time
}

// isCompanyThreadReply distinguishes an actual in-thread message from a root
// channel post. Slack normally omits thread_ts on roots; the inequality keeps a
// malformed self-root from granting participation.
func isCompanyThreadReply(msg CompanyMessage) bool {
	_, _, tsOK := splitSlackTS(msg.TS)
	_, _, rootOK := splitSlackTS(msg.ThreadTS)
	return tsOK && rootOK && msg.ThreadTS != msg.TS
}

// isCompanyThreadOrRoot accepts both in-thread messages and root channel posts
// (where Slack omits thread_ts or sets thread_ts == ts) so an authenticated
// member agent's own-app root post enrols it for the thread it roots.
func isCompanyThreadOrRoot(msg CompanyMessage) bool {
	if _, _, tsOK := splitSlackTS(msg.TS); !tsOK {
		return false
	}
	if msg.ThreadTS == "" {
		return true
	}
	_, _, rootOK := splitSlackTS(msg.ThreadTS)
	return rootOK
}

// verifiedThreadParticipant returns the agent identity that may be persisted as
// participation evidence for this bot-authored turn (root or in-thread). Text
// and raw event identity are never authority: the delivery worker must already
// have corroborated the author through bots.info, and ComputeWakeSet must
// classify it as a company bot. An agent the roster of this room lacks does not
// count when Slack's member list says that its bot is not in the room. When
// Slack gives no list, the post counts: it is the one proof of authorship, while
// membership is asked again before a later reply wakes such an agent. A person can
// answer the post before this is decided: that reply waits (waitsForPostAbove). The
// one error is errNoLookPlace: the post is not decided yet.
func (g *companyGateway) verifiedThreadParticipant(place *deliveryPlace, r *IngressReceipt, dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, decision RouteDecision, author *CompanyAgent) (string, error) {
	if dir == nil || room == nil || author == nil || decision.Author != AuthorCompanyBot || !isCompanyThreadOrRoot(msg) {
		return "", nil
	}
	if dir.IsMember(room, author.Name) || r.ThreadParticipantAgent == author.Name {
		return author.Name, nil
	}
	// The post is on record only once this look is over, so the look is a short one.
	ctx, cancel := context.WithTimeout(context.Background(), companyChannelMembersMaxWait)
	defer cancel()
	members, err := g.liveChannelMembers(ctx, place, room.ChannelID)
	if errors.Is(err, errNoLookPlace) {
		return "", err
	}
	if err == nil && !members[author.BotUserID] {
		return "", nil
	}
	return author.Name, nil
}

// companyReasonPostAbove is the state of an untagged reply that waits for a post above
// it, or behind an older reply that does (waitsForPostAbove). RecoveryAttempts counts
// its passes with such a post, and the scans that had no place for it.
const companyReasonPostAbove = "post_above_undecided"

// companyPostWaitPasses is how many passes of such a reply end with it still waiting:
// as a rule the one when it came in and those of the next four sweeps. The fifth sweep,
// four to five minutes after the reply came in, decides it whatever has become of the
// post. A post that finds no place at once, or whose author Slack does not name at the
// first try, is decided within two or three sweeps; the others are for a Slack that is
// down or slow for a few minutes. A sweep that has no place for the reply counts as a
// pass too (triggerScan). Passes are counted and not minutes, so that the time in which
// the adapter is down or asleep does not use the wait up.
const companyPostWaitPasses = 5

// waitsForPostAbove reports whether a person's untagged reply is not to be decided yet
// (waits), because a bot's post above it in the thread is not: whom the reply wakes hangs on
// whether that post counts (verifiedThreadParticipant), and a reply that wakes nobody
// ends for good. A reply above it that waits holds it too, or the newer one would come
// first; that one's wait has an end, so this one's has. A reply that waits stays on its
// receipt for the next sweep (triggerScan) and holds no place. All this goes by the
// receipts, so it sees a post that no worker has had yet, and after a start what the
// last run left.
//
// keepsPlace is told of a reply that is decided now and has waited, or has a newer reply
// waiting behind it: until it lands, its targets hold the newer lines (TargetDelivery.Waited).
func (g *companyGateway) waitsForPostAbove(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage, decision RouteDecision) (waits, keepsPlace bool, err error) {
	if decision.Author != AuthorHuman || !isCompanyThreadReply(msg) || len(companyMentionAgents(dir, msg)) > 0 {
		return false, false, nil
	}
	store := g.store()
	thread, err := store.ThreadReceipts(r.Origin.TeamID, r.Origin.ChannelID, receiptRootTS(r, msg))
	if err != nil {
		return false, false, err
	}
	post, reply := "", ""
	for _, other := range thread {
		if compareSlackTS(other.Origin.TS, r.Origin.TS) >= 0 { // this reply itself, or a newer one
			keepsPlace = keepsPlace || other.Reason == companyReasonPostAbove
			continue
		}
		if undecidedBotPost(store, other) {
			post = other.ID
		}
		if other.Reason == companyReasonPostAbove {
			reply = other.ID
		}
		// Its worker writes the author on the receipt first and tells the index next.
		g.rememberThreadParticipant(other)
	}
	passes := 0
	if r.RecoveryReason == companyReasonPostAbove {
		passes = r.RecoveryAttempts
	}
	switch {
	case post == "" && reply == "":
		return false, keepsPlace, nil
	case reply == "" && passes >= companyPostWaitPasses:
		log.Printf("company: receipt %s is decided without the post above it, %s, which is still undecided after %d passes", r.ID, post, passes)
		return false, keepsPlace, nil
	case post != "":
		passes = min(passes+1, companyPostWaitPasses)
	}
	log.Printf("company: receipt %s waits for what stands above it: post=%s reply=%s pass=%d of %d", r.ID, post, reply, passes, companyPostWaitPasses)
	return true, false, g.commitReceipt(r, func(cur *IngressReceipt) {
		cur.Status, cur.Reason = ingressStatusReceived, companyReasonPostAbove
		cur.RecoveryReason, cur.RecoveryAttempts = companyReasonPostAbove, passes
	})
}

// triggerScan starts the deliveries of a scan. A replay chain has one worker (S5), and
// so has a thread with replies that wait (waitsForPostAbove): all else that is undecided
// in it is decided and posted one after the other, so that the replies arrive in the
// order in which they were written, also behind one that found no place when it came in.
// A tagged reply that found none goes in that order too, and can come a sweep later for
// it. Every other receipt has a worker of its own, in store order.
//
// There can be fewer places than workers, and a seat's post whose bot Slack refuses to
// show takes one at every scan. So a scan that has no place for a thread counts as a pass
// of each reply that waits there, and a thread whose wait is over goes before everything
// else. Its replay chain goes along then: the post above may stand in it without having
// had a place, and is tried before a reply is decided without it.
func (g *companyGateway) triggerScan(eligible []*IngressReceipt) {
	chains, rest := g.orderPendingForReplay(eligible)
	var threads []threadParticipantKey // in store order
	waiting := make(map[threadParticipantKey][]*IngressReceipt)
	over := make(map[threadParticipantKey]bool)
	for _, r := range rest {
		if r.Reason != companyReasonPostAbove {
			continue
		}
		thread := receiptThread(r)
		if waiting[thread] == nil {
			threads = append(threads, thread)
		}
		waiting[thread] = append(waiting[thread], r)
		over[thread] = over[thread] || r.RecoveryAttempts >= companyPostWaitPasses
	}
	first := make(map[threadParticipantKey]replayChain)
	chains = slices.DeleteFunc(chains, func(c replayChain) bool {
		thread := threadParticipantKey(c.Root)
		if over[thread] {
			first[thread] = c
		}
		return over[thread]
	})
	rest = slices.DeleteFunc(rest, func(r *IngressReceipt) bool {
		thread := receiptThread(r)
		if r.Reason != companyReasonPostAbove && waiting[thread] != nil && len(r.Targets) == 0 {
			waiting[thread] = append(waiting[thread], r)
			return true
		}
		return r.Reason == companyReasonPostAbove
	})

	start := func(thread threadParticipantKey) {
		receipts := waiting[thread]
		slices.SortFunc(receipts, func(a, b *IngressReceipt) int { return compareSlackTS(a.Origin.TS, b.Origin.TS) })
		release, _, ok := g.cfg.tryAcquireDispatchSlot()
		if !ok {
			log.Printf("company: dispatch slot unavailable; %d receipts of thread %s/%s left pending for sweep", len(receipts), thread.ChannelID, thread.ThreadRootTS)
			g.countScanWithoutPlace(receipts)
			return
		}
		g.deliverWG.Add(1)
		go func() {
			defer g.deliverWG.Done()
			place := &deliveryPlace{leave: release}
			defer place.release()
			g.deliverChain(place, first[thread])
			for _, r := range receipts {
				g.deliverReceiptAt(place, r.Origin)
			}
		}()
	}
	for _, thread := range threads {
		if over[thread] {
			start(thread)
		}
	}
	for _, c := range chains {
		g.triggerChain(c)
	}
	for _, r := range rest {
		g.triggerDelivery(r.Origin)
	}
	for _, thread := range threads {
		if !over[thread] {
			start(thread)
		}
	}
}

// countScanWithoutPlace counts a scan that had no place for these receipts as a pass of
// each reply that waits, so that the wait has an end also when every scan is like that.
func (g *companyGateway) countScanWithoutPlace(receipts []*IngressReceipt) {
	for _, r := range receipts {
		if r.Reason != companyReasonPostAbove || r.RecoveryAttempts >= companyPostWaitPasses {
			continue
		}
		if err := g.commitReceipt(r, func(cur *IngressReceipt) {
			if cur.Reason == companyReasonPostAbove { // else a worker has just decided it
				cur.RecoveryAttempts = min(cur.RecoveryAttempts+1, companyPostWaitPasses)
			}
		}); err != nil {
			log.Printf("company: count a scan without a place for receipt %s: %v", r.ID, err)
		}
	}
}

// receiptThread is the thread of a room that a receipt stands in.
func receiptThread(r *IngressReceipt) threadParticipantKey {
	return threadParticipantKey{TeamID: r.Origin.TeamID, ChannelID: r.Origin.ChannelID, ThreadRootTS: r.ThreadRootTS}
}

// undecidedBotPost reports a bot's post of which nobody knows yet whether it makes its
// author a participant. One with an author, with targets or with an end on its receipt
// is decided, and so is one that waits for the record of a task: it was routed before
// that. A post whose bot Slack has refused to show, and that names no seat, is taken
// for an outside bot's (parkUnresolvedAuthor): it can stay open for half an hour.
func undecidedBotPost(store *IngressReceiptStore, r *IngressReceipt) bool {
	if isTerminalStatus(r.Status) || len(r.Targets) > 0 || r.ThreadParticipantAgent != "" || isReplayChainReceipt(r) ||
		(r.RecoveryReason == peerParkResolutionPending && r.RecoveryAttempts > 0) {
		return false
	}
	body, status := store.loadBody(r)
	return (status == bodyOK || status == bodyEmbedded) && isBotAuthored(decodeCompanyMessage(r.Origin, body))
}

// addThreadAmbientWakes augments an untagged human thread reply with every
// previously authenticated company-agent participant in the same
// (team, channel, thread_root_ts). Participation is derived from retained
// receipts, making it restart-safe without a second mutable registry.
//
// Existing native company mentions stay exclusive: the pure router has already
// selected targeted wakes, and this function returns without adding readers.
// Stored identities are revalidated against the current directory. A
// participant on the room's roster becomes a wake here; one the roster lacks
// becomes an overlay candidate, which admitRosterDriftWakes checks against the
// live channel members. Only earlier Slack timestamps count, so a delayed
// redrive cannot enroll an agent from a future message in the same thread.
func (g *companyGateway) addThreadAmbientWakes(dir *CompanyDirectory, room *CompanyRoom, current *IngressReceipt, msg CompanyMessage, decision RouteDecision) RouteDecision {
	if g == nil || dir == nil || room == nil || decision.Author != AuthorHuman || !isCompanyThreadReply(msg) {
		return decision
	}
	if len(companyMentionAgents(dir, msg)) > 0 {
		return decision // native company mentions remain exclusive
	}
	existing := make(map[string]bool, len(decision.Wakes))
	for _, wake := range decision.Wakes {
		existing[wake.Agent.Name] = true
	}
	root := receiptRootTS(current, msg)
	// threadParticipantsBefore returns distinct names in sorted order.
	for _, participant := range g.threadParticipantsBefore(threadParticipantKey{
		TeamID: msg.TeamID, ChannelID: msg.ChannelID, ThreadRootTS: root,
	}, msg.TS) {
		agent, ok := dir.AgentByName(participant)
		if !ok || existing[agent.Name] {
			continue
		}
		wake := WakeTarget{Agent: *agent, Kind: wakeKindThreadAmbient}
		if !dir.IsMember(room, agent.Name) {
			// A prior receipt proves authorship, not continuing membership.
			decision.OverlayCandidates = append(decision.OverlayCandidates, wake)
			continue
		}
		decision.Wakes = append(decision.Wakes, wake)
	}
	if len(decision.Wakes) > 0 {
		decision.Reason = ""
	}
	return decision
}

// rememberThreadParticipant updates the derived index only after the caller has
// durably committed ThreadParticipantAgent to the receipt. If the index has not
// been hydrated yet, the later ledger scan replaces this provisional entry and
// includes the same receipt; if it has, this makes the new participant visible
// without another filesystem scan.
func (g *companyGateway) rememberThreadParticipant(r *IngressReceipt) {
	key, event, ok := threadParticipantFromReceipt(r)
	if g == nil || !ok {
		return
	}
	g.threadParticipantsMu.Lock()
	defer g.threadParticipantsMu.Unlock()
	if g.threadParticipants == nil {
		g.threadParticipants = make(map[threadParticipantKey][]threadParticipantEvent)
	}
	for _, existing := range g.threadParticipants[key] {
		if existing.Agent == event.Agent && existing.TS == event.TS {
			return // a concurrent first ledger scan already indexed this receipt
		}
	}
	g.threadParticipants[key] = append(g.threadParticipants[key], event)
}

// loadThreadParticipants hydrates the process index once from retained durable
// receipts. A directory scan failure leaves loaded=false so a later human turn
// retries; until then thread ambient broadening fails closed.
func (g *companyGateway) loadThreadParticipants() bool {
	if g == nil {
		return false
	}
	g.threadParticipantsMu.Lock()
	defer g.threadParticipantsMu.Unlock()
	if g.threadParticipantsLoaded {
		return true
	}
	store := g.store()
	if store == nil {
		return false
	}
	receipts, err := store.List()
	if err != nil {
		log.Printf("company: thread-participant ledger scan failed: %v", err)
		return false
	}
	index := make(map[threadParticipantKey][]threadParticipantEvent)
	cutoff := g.now().Add(-g.retention)
	for _, receipt := range receipts {
		key, event, ok := threadParticipantFromReceipt(receipt)
		if !ok || event.ReceivedAt.Before(cutoff) {
			continue
		}
		index[key] = append(index[key], event)
	}
	g.threadParticipants = index
	g.threadParticipantsLoaded = true
	return true
}

// threadParticipantsBefore returns the deduplicated participant names with an
// authenticated post earlier than the current Slack turn. Timestamp ordering is
// checked again at lookup so a delayed redrive cannot import a future post.
func (g *companyGateway) threadParticipantsBefore(key threadParticipantKey, beforeTS string) []string {
	if !g.loadThreadParticipants() {
		return nil
	}
	cutoff := g.now().Add(-g.retention)
	g.threadParticipantsMu.Lock()
	defer g.threadParticipantsMu.Unlock()
	seen := make(map[string]bool)
	for _, event := range g.threadParticipants[key] {
		if event.ReceivedAt.Before(cutoff) || compareSlackTS(event.TS, beforeTS) >= 0 {
			continue
		}
		seen[event.Agent] = true
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// pruneThreadParticipants mirrors receipt retention for a long-lived adapter,
// preventing an old participant from remaining enrolled after its durable
// evidence has aged out. It is called from the existing receipt sweep.
func (g *companyGateway) pruneThreadParticipants(now time.Time) {
	if g == nil {
		return
	}
	cutoff := now.Add(-g.retention)
	g.threadParticipantsMu.Lock()
	defer g.threadParticipantsMu.Unlock()
	if !g.threadParticipantsLoaded {
		return
	}
	for key, events := range g.threadParticipants {
		kept := events[:0]
		for _, event := range events {
			if !event.ReceivedAt.Before(cutoff) {
				kept = append(kept, event)
			}
		}
		if len(kept) == 0 {
			delete(g.threadParticipants, key)
			continue
		}
		g.threadParticipants[key] = kept
	}
}

// threadParticipantFromReceipt validates the durable tuple before it enters the
// derived index. Room membership and agent existence are deliberately checked
// later against the current directory snapshot; this layer validates only the
// receipt-owned fields and excludes DMs and malformed Slack timestamps. Both
// root posts (ThreadRootTS == Origin.TS) and in-thread replies qualify.
func threadParticipantFromReceipt(r *IngressReceipt) (threadParticipantKey, threadParticipantEvent, bool) {
	if r == nil || r.Kind != "" || r.ThreadParticipantAgent == "" || r.ThreadRootTS == "" || r.ReceivedAt.IsZero() {
		return threadParticipantKey{}, threadParticipantEvent{}, false
	}
	if _, _, ok := splitSlackTS(r.Origin.TS); !ok {
		return threadParticipantKey{}, threadParticipantEvent{}, false
	}
	if _, _, ok := splitSlackTS(r.ThreadRootTS); !ok {
		return threadParticipantKey{}, threadParticipantEvent{}, false
	}
	if r.Origin.TeamID == "" || r.Origin.ChannelID == "" {
		return threadParticipantKey{}, threadParticipantEvent{}, false
	}
	return threadParticipantKey{
		TeamID: r.Origin.TeamID, ChannelID: r.Origin.ChannelID, ThreadRootTS: r.ThreadRootTS,
	}, threadParticipantEvent{
		Agent: r.ThreadParticipantAgent, TS: r.Origin.TS, ReceivedAt: r.ReceivedAt,
	}, true
}
