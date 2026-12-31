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
// membership is asked again before a later reply wakes such an agent. For the same
// reason the post counts already while Slack is asked: a person can answer it in that
// time. The one error is errNoLookPlace: the post is not decided yet, and counts on.
func (g *companyGateway) verifiedThreadParticipant(place *deliveryPlace, r *IngressReceipt, dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, decision RouteDecision, author *CompanyAgent) (string, error) {
	if dir == nil || room == nil || author == nil || decision.Author != AuthorCompanyBot || !isCompanyThreadOrRoot(msg) {
		return "", nil
	}
	if dir.IsMember(room, author.Name) || r.ThreadParticipantAgent == author.Name {
		return author.Name, nil
	}
	undecided := *r
	undecided.ThreadParticipantAgent = author.Name
	if g.loadThreadParticipants() { // a later scan of the receipts would drop it
		g.rememberThreadParticipant(&undecided)
	}
	// The post is on record only once this look is over, so the look is a short one.
	ctx, cancel := context.WithTimeout(context.Background(), companyChannelMembersMaxWait)
	defer cancel()
	members, err := g.liveChannelMembers(ctx, place, room.ChannelID)
	if errors.Is(err, errNoLookPlace) {
		return "", err
	}
	if err == nil && !members[author.BotUserID] {
		g.forgetThreadParticipant(&undecided)
		return "", nil
	}
	return author.Name, nil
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

// rememberThreadParticipant updates the derived index after the caller has durably
// committed ThreadParticipantAgent to the receipt. If the index has not been
// hydrated yet, the later ledger scan replaces this provisional entry and
// includes the same receipt; if it has, this makes the new participant visible
// without another filesystem scan. The one entry without such a commit is that of a
// post whose author's membership is still being asked for (verifiedThreadParticipant):
// it wakes nobody by itself, and goes when Slack's list lacks the author.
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

// forgetThreadParticipant takes one post out of the derived index.
func (g *companyGateway) forgetThreadParticipant(r *IngressReceipt) {
	key, event, ok := threadParticipantFromReceipt(r)
	if g == nil || !ok {
		return
	}
	g.threadParticipantsMu.Lock()
	defer g.threadParticipantsMu.Unlock()
	kept := slices.DeleteFunc(g.threadParticipants[key], func(e threadParticipantEvent) bool {
		return e.Agent == event.Agent && e.TS == event.TS
	})
	if len(kept) == 0 {
		delete(g.threadParticipants, key)
		return
	}
	g.threadParticipants[key] = kept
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
