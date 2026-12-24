package main

import (
	"log"
	"strings"
	"sync"
	"time"
)

// The mention-only road keeps the rules of the company road (gp-57rt3,
// company_person_retry.go and company_unknown_end.go). A line gc refused
// before the paste is posted again until it lands. A post with no known end is
// followed by a look into the session, not by a second post. The lane holds
// the line's claim meanwhile, so a twin of the event waits and does not post.

// mentionOnlyNow and mentionOnlySleep are the lane's clock. Tests replace them.
var (
	mentionOnlyNow   = time.Now
	mentionOnlySleep = sleepUnlessDraining
)

// mentionOnlyOpen is what the lane knows about a target it is not done with.
type mentionOnlyOpen struct {
	since time.Time // the lane took it
	// postedAt is the last post while its end is not known; lookFrom is the
	// time from which a copy in the session counts.
	postedAt, lookFrom time.Time
	inPane             bool // the text may stand in the input line
	retried            bool
	told               bool
	detail             string
}

// openMentionOnly starts a target whose claim the lane just took. An earlier
// run of the adapter may have posted a replayed one, at the latest before this
// start.
func openMentionOnly(t *mentionOnlyTarget, ts string) {
	now := mentionOnlyNow()
	t.open = &mentionOnlyOpen{since: now}
	if t.replayed {
		t.replayed = false
		if written, ok := ingestionPublishTime(ts); ok {
			t.open.postedAt, t.open.lookFrom = now, written
			t.open.detail = "an earlier run of the adapter may have posted it"
		}
	}
}

// stepMentionOnly takes the next step for an open target: it asks gc about an
// accepted request, looks for the line in the session, or posts it.
func stepMentionOnly(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage, reminder string) mentionOnlyPost {
	session, ts, o := t.binding.SessionID, inbound.ProviderMessageID, t.open
	if t.request != nil {
		p := awaitMentionOnlyRequest(session, lane.confirm, *t.request, resultWait(companyAsyncResultTimeout, o.postedAt, mentionOnlyNow()), nil)
		if p.accepted {
			cfg.inboundJournal.recordDirect(cfg, inbound, deliveryReceipt{status: "delivered"}, session, reminder, "concluded")
		}
		if !p.uncertain || p.inPane {
			return p
		}
	}
	now := mentionOnlyNow()
	if !o.postedAt.IsZero() {
		text := reminderText(reminder)
		where, err := findInSession(cfg, lineLook{apiBase: cfg.gcAPIBase, city: cfg.cityName, session: session,
			postedAt: o.postedAt, matchFrom: o.lookFrom, coverFrom: o.lookFrom,
			match: func(s string) bool { return strings.Contains(s, text) }})
		if where == lineLanded {
			return mentionOnlyPost{accepted: true, asyncConfirmed: true}
		}
		if where == lineUnproven || o.inPane || now.Sub(o.postedAt) < companyPostSettled {
			if err != nil {
				log.Printf("mention-only: session=%s ts=%s still not known whether the line landed: %v", session, ts, err)
			}
			return mentionOnlyPost{uncertain: true, request: t.request, detail: o.detail}
		}
		t.request, o.postedAt = nil, time.Time{} // certainly not there
	}
	if cfg.mentionOnlyOrder.olderOpen(session, ts) {
		return mentionOnlyPost{refused: true, detail: companyDetailBehindOlderLine}
	}
	o.postedAt, o.lookFrom = now, now
	return postMentionOnlyInjection(cfg, session, markLateCopy(ts, reminder, o.retried, now), lane.confirm, inbound)
}

// reminderText is a reminder without its tags, as it stands also in a text
// into which gc folded several of them.
func reminderText(reminder string) string {
	s := strings.TrimPrefix(strings.TrimSpace(reminder), "<system-reminder>")
	return strings.TrimSpace(strings.TrimSuffix(s, "</system-reminder>"))
}

// keepMentionOnlyOpen records a step that did not finish a target. It reports
// why the lane gives up, or "" while the target stays open.
func keepMentionOnlyOpen(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage, p mentionOnlyPost) (giveUp string) {
	o, ts, now := t.open, inbound.ProviderMessageID, mentionOnlyNow()
	age := now.Sub(o.since)
	t.request, o.detail = p.request, p.detail
	if p.refused {
		o.postedAt, o.retried = time.Time{}, true
		if age >= companyMentionOnlyReplayMaxAge || (age >= companyLateLineAge && !lane.person) {
			giveUp = "gc did not take the injection: " + p.detail
		}
	} else {
		o.inPane = o.inPane || p.inPane
		if age >= companyLateLineAge && now.Sub(o.postedAt) >= companyPostSettled {
			giveUp = "nobody can say whether it landed: " + p.detail
		}
	}
	cfg.mentionOnlyOrder.set(t.binding.SessionID, ts, giveUp == "" && !o.inPane)
	if age < companyLateLineAge || !lane.person || o.told {
		return giveUp
	}
	markMentionOnlyMiss(cfg, inbound.Conversation.ConversationID, ts, t.binding.SessionID)
	if p.detail != companyDetailBehindOlderLine || giveUp != "" {
		o.told = lane.gateway.mailLateLine(lateLineFacts{
			id: inbound.Conversation.ConversationID + ":" + ts, sessions: t.binding.identifiers(),
			channel: inbound.Conversation.ConversationID, ts: ts, thread: inbound.ReplyToMessageID,
			detail: p.detail, stopped: giveUp != "", unknown: !p.refused, inPane: o.inPane,
		}, now)
	}
	return giveUp
}

// mentionOnlyOrder holds, per session, the lines the lane is not done with, so
// that a newer line waits for an older one.
type mentionOnlyOrder struct {
	mu   sync.Mutex
	open map[string]map[string]bool
}

func (m *mentionOnlyOrder) set(session, ts string, open bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !open {
		delete(m.open[session], ts)
		if len(m.open[session]) == 0 {
			delete(m.open, session)
		}
		return
	}
	if m.open == nil {
		m.open = map[string]map[string]bool{}
	}
	if m.open[session] == nil {
		m.open[session] = map[string]bool{}
	}
	m.open[session][ts] = true
}

func (m *mentionOnlyOrder) olderOpen(session, ts string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for other := range m.open[session] {
		if compareSlackTS(other, ts) < 0 {
			return true
		}
	}
	return false
}
