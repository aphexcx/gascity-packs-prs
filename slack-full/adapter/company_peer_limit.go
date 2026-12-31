package main

import (
	"log"
	"strings"
	"sync"
)

// company_peer_limit.go: how often seats may wake each other in one thread
// while no human writes there.
//
// A seat's live tag of another seat wakes it as peer_input, and its reply can
// tag the first seat back, so two seats could go on for ever. After
// peerTurnLimit such posts in a thread the next one wakes nobody, until a human
// writes in that thread. The post itself stands in Slack as it was written.
//
// The count is no state of its own: every room post has its durable receipt,
// and a receipt records whom the post woke and as what. So a post that Slack
// sends again counts once, and a restart changes nothing. Receipts are kept for
// seven days, and older posts drop out of the count with them.
//
// Delegations and results are work that was asked for. They always arrive, and
// they neither count nor reset the count.

// peerTurnLimit is the number of posts in a row that may wake seats as
// peer_input in one thread with no human turn between them.
const peerTurnLimit = 3

// limitPeerInput splits the frozen wakes of a seat's post into those that go
// out and those the limit withholds. The caller holds peerTurnsMu until the
// kept wakes are committed (holdPeerTurns).
func (g *companyGateway) limitPeerInput(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage, frozen []frozenWake) (kept, withheld []frozenWake, err error) {
	if !hasPeerInput(frozen) {
		return frozen, nil, nil
	}
	turns, err := g.peerTurnsSinceHuman(dir, r, receiptRootTS(r, msg))
	if err != nil || turns < peerTurnLimit {
		return frozen, nil, err
	}
	for _, fw := range frozen {
		if fw.Kind == wakeKindPeerInput && !fw.AwaitsResult {
			withheld = append(withheld, fw)
		} else {
			kept = append(kept, fw)
		}
	}
	return kept, withheld, nil
}

// holdPeerTurns makes counting the turns of a thread and committing one more a
// single step, so that posts handled side by side cannot all find room under
// the limit. The returned release may be called more than once. Nothing else is
// locked while it is held, except the receipt store for each of its calls.
func (g *companyGateway) holdPeerTurns(frozen []frozenWake) (release func()) {
	if !hasPeerInput(frozen) {
		return func() {}
	}
	g.peerTurnsMu.Lock()
	return sync.OnceFunc(g.peerTurnsMu.Unlock)
}

func hasPeerInput(frozen []frozenWake) bool {
	for _, fw := range frozen {
		if fw.Kind == wakeKindPeerInput {
			return true
		}
	}
	return false
}

// peerTurnsSinceHuman counts the other posts that woke a seat as peer_input in
// cur's stretch of the thread: after the last human post before cur, and before
// the first human post after it. A post handled late, when later posts of its
// stretch have already woken seats, is thereby measured with them.
func (g *companyGateway) peerTurnsSinceHuman(dir *CompanyDirectory, cur *IngressReceipt, rootTS string) (int, error) {
	store := g.store()
	receipts, err := store.ThreadReceipts(cur.Origin.TeamID, cur.Origin.ChannelID, rootTS)
	if err != nil {
		return 0, err
	}
	var turns []string
	after, before := "", ""
	for _, r := range receipts {
		ts := r.Origin.TS
		order := compareSlackTS(ts, cur.Origin.TS)
		switch {
		case order == 0:
		case wokePeerInput(r):
			turns = append(turns, ts)
		case !g.isHumanTurn(dir, store, r):
		case order < 0 && (after == "" || compareSlackTS(ts, after) > 0):
			after = ts
		case order > 0 && (before == "" || compareSlackTS(ts, before) < 0):
			before = ts
		}
	}
	n := 0
	for _, ts := range turns {
		if (after == "" || compareSlackTS(ts, after) > 0) && (before == "" || compareSlackTS(ts, before) < 0) {
			n++
		}
	}
	return n, nil
}

// wokePeerInput reports whether a post was sent on to a seat as peer_input. It
// counts from the moment the wake is recorded, whatever became of the delivery:
// a delivery that ends as failed after a timeout may still have woken the seat.
// A seat without a session was never sent anything.
func wokePeerInput(r *IngressReceipt) bool {
	for _, td := range r.Targets {
		if td.Kind == wakeKindPeerInput && td.Session != "" {
			return true
		}
	}
	return false
}

// isHumanTurn reports whether a human wrote the post. A post that woke a seat
// as a peer always names its author on the receipt, so a post whose text is
// gone (redacted, or lost) and that names none is taken for a human's: at worst
// that allows one more stretch, once.
func (g *companyGateway) isHumanTurn(dir *CompanyDirectory, store *IngressReceiptStore, r *IngressReceipt) bool {
	if r.ThreadParticipantAgent != "" {
		return false
	}
	body, status := store.loadBody(r)
	if status != bodyOK && status != bodyEmbedded {
		return true
	}
	return classifyAuthor(dir, decodeCompanyMessage(r.Origin, body), g.cfg.companySelfBotUserID) == AuthorHuman
}

// logPeerTurnLimit writes the one line about the seats a post did not wake.
func logPeerTurnLimit(r *IngressReceipt, rootTS string, author *CompanyAgent, withheld []frozenWake) {
	names := make([]string, 0, len(withheld))
	for _, fw := range withheld {
		names = append(names, fw.Agent.Name)
	}
	log.Printf("company: peer turn limit: thread=%s/%s author=%s not_woken=%s receipt=%s: seats woke each other %d times with no human turn between",
		r.Origin.ChannelID, rootTS, author.Name, strings.Join(names, ","), r.ID, peerTurnLimit)
}
