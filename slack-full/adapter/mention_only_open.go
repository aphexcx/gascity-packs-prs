package main

import (
	"log"
	"strconv"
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

// adapterRun names this run of the adapter on the pending lines it records. A
// line that another run left pending may have been posted by it.
var adapterRun = strconv.FormatInt(time.Now().UnixNano(), 36)

const mentionOnlyMailTries = 20

// mentionOnlyOpen is what the lane knows about a target it is not done with.
type mentionOnlyOpen struct {
	since    time.Time // the lane took it
	reminder string    // as first rendered; names in it are looked up again elsewhere
	// postedAt is the last post while its end is not known; lookFrom is the
	// time from which a copy in the session counts.
	postedAt, lookFrom time.Time
	refusedAt          time.Time // see TargetDelivery.RefusedAt
	nextLook           time.Time
	inPane             bool // the text may stand in the input line
	retried            bool
	replayed           bool // an earlier run of the adapter may have posted it
	unsure             bool // a post before the last one had no known end
	told               bool
}

// openMentionOnly starts a target whose claim the lane just took. An earlier
// run can have posted a replayed one at the latest before this start.
func openMentionOnly(t *mentionOnlyTarget, ts, reminder string) {
	now := mentionOnlyNow()
	t.open = &mentionOnlyOpen{since: now, reminder: reminder}
	if t.replayed {
		t.replayed = false
		if written, ok := ingestionPublishTime(ts); ok {
			t.open.postedAt, t.open.lookFrom, t.open.replayed = now, written, true
			t.detail = "an earlier run of the adapter may have posted it"
		}
	}
}

// stepMentionOnly takes the next step for an open target: it asks gc about an
// accepted request, looks for the line in the session, or posts it.
func stepMentionOnly(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage) mentionOnlyPost {
	session, ts, o := t.binding.SessionID, inbound.ProviderMessageID, t.open
	if t.request != nil {
		p := awaitMentionOnlyRequest(session, lane.confirm, *t.request, resultWait(companyAsyncResultTimeout, o.postedAt, mentionOnlyNow()), nil)
		if p.accepted {
			cfg.inboundJournal.recordDirect(cfg, inbound, deliveryReceipt{status: "delivered"}, session, o.reminder, "concluded")
		}
		if !p.uncertain || p.inPane || p.failed {
			return p
		}
	}
	if !o.postedAt.IsZero() {
		still := mentionOnlyPost{uncertain: true, request: t.request, detail: t.detail}
		if mentionOnlyNow().Before(o.nextLook) {
			return still
		}
		idle, busy := settleTimes(o.postedAt, o.refusedAt)
		where, err := findInSession(cfg, lineLook{apiBase: cfg.gcAPIBase, city: cfg.cityName, session: session,
			now: mentionOnlyNow(), matchFrom: o.lookFrom, coverFrom: o.lookFrom, idle: idle, busy: busy,
			match: mentionOnlyMatch(cfg, inbound, o.reminder), maybe: mentionOnlyMaybe(inbound, o.replayed)})
		if where == lineLanded {
			return mentionOnlyPost{accepted: true, asyncConfirmed: true}
		}
		if where == lineUnproven || o.inPane {
			log.Printf("mention-only: session=%s ts=%s still not known whether the line landed: %v", session, ts, err)
			if now := mentionOnlyNow(); now.Sub(o.since) >= companyLateLineAge {
				o.nextLook = now.Add(companyLateLook)
			}
			return still
		}
		o.unsure = o.unsure || o.refusedAt.IsZero()
		t.request, o.postedAt, o.refusedAt, o.replayed = nil, time.Time{}, time.Time{}, false
	}
	if lane.person && cfg.mentionOnlyOrder.olderOpen(session, ts) {
		return mentionOnlyPost{refused: true, detail: companyDetailBehindOlderLine}
	}
	now := mentionOnlyNow() // the look can take a minute
	o.postedAt, o.lookFrom = now, now
	return postMentionOnlyInjection(cfg, session, markLateCopy(ts, o.reminder, o.retried, now), lane.confirm, inbound)
}

// mentionOnlyMatch recognizes a line's reminder in a text a session was given.
// gc can fold several reminders into one text, without their tags.
func mentionOnlyMatch(cfg config, inbound externalInboundMessage, reminder string) func(string) bool {
	if cfg.minimalInjection() {
		text := strings.TrimPrefix(strings.TrimSpace(reminder), "<system-reminder>")
		text = strings.TrimSpace(strings.TrimSuffix(text, "</system-reminder>"))
		return func(s string) bool { return strings.Contains(s, text) }
	}
	message := " (ts=" + neutralizeMarkupBoundaries(inbound.ProviderMessageID) + "; thread="
	reply := "--conversation-id " + neutralizeMarkupBoundaries(inbound.Conversation.ConversationID) + " "
	return func(s string) bool { return strings.Contains(s, message) && strings.Contains(s, reply) }
}

// mentionOnlyMaybe recognizes a text that may be the line as an earlier run of
// the adapter wrote it. A minimal reminder names no message, only the thread to
// answer in, and that run may have looked up other names for it.
func mentionOnlyMaybe(inbound externalInboundMessage, replayed bool) func(string) bool {
	if !replayed {
		return nil
	}
	thread := inbound.ReplyToMessageID
	if thread == "" {
		thread = inbound.ProviderMessageID
	}
	line := "\nreply-to " + neutralizeMarkupBoundaries(thread)
	return func(s string) bool { return strings.Contains(s+"\n", line+"\n") }
}

// keepMentionOnlyOpen records a step that did not finish a target. It reports
// false when the lane gives up: after a day, a bot's line after ten minutes,
// and so a line when gc did not name the end of its post.
func keepMentionOnlyOpen(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage, p *mentionOnlyPost) bool {
	o, session, ts, now := t.open, t.binding.SessionID, inbound.ProviderMessageID, mentionOnlyNow()
	age := now.Sub(o.since)
	t.request, t.detail = p.request, p.detail
	if p.refused && o.unsure && p.detail != companyDetailBehindOlderLine {
		// What stood in the way may be this line's earlier paste: look again.
		p.refused, p.uncertain, p.failed = false, true, true
	}
	limit := companyLateLineAge
	if p.refused || p.failed {
		o.retried = true
	}
	if p.refused {
		o.postedAt = time.Time{}
	} else if o.inPane = o.inPane || p.inPane; p.failed {
		o.refusedAt = now
	}
	idle, _ := settleTimes(o.postedAt, o.refusedAt)
	if lane.person && (p.refused || !o.refusedAt.IsZero()) {
		limit = companyMentionOnlyReplayMaxAge
	}
	giveUp := age >= limit && (p.refused || p.failed || !now.Before(idle))
	if lane.person {
		cfg.mentionOnlyOrder.set(session, ts, !giveUp && !o.inPane && (p.refused || age < companyLateLineAge))
	}
	if giveUp || !lane.person || o.told || age < companyLateLineAge {
		return !giveUp
	}
	markMentionOnlyMiss(cfg, inbound.Conversation.ConversationID, ts, session)
	if p.detail == companyDetailBehindOlderLine && (cfg.mentionOnlyOrder.spokenFor(session, ts) || age < companyLateLineAge+lateFollowerGrace) {
		return true // the mail about the older line speaks for it
	}
	f := lateLineFacts{detail: p.detail, unknown: !p.refused, inPane: o.inPane, behind: cfg.mentionOnlyOrder.behind(session, ts)}
	if o.told = lane.mail(*t, inbound, f); o.told {
		cfg.mentionOnlyOrder.speakFor(session, f.behind)
	}
	return true
}

// mail tells about a person's line on the mention-only road.
func (l mentionOnlyLane) mail(t mentionOnlyTarget, inbound externalInboundMessage, f lateLineFacts) bool {
	f.channel, f.ts, f.thread = inbound.Conversation.ConversationID, inbound.ProviderMessageID, inbound.ReplyToMessageID
	f.id, f.sessions = f.channel+":"+f.ts, t.binding.identifiers()
	return l.gateway.mailLateLine(f, mentionOnlyNow())
}

// ended says that the lane stopped working on a target without a delivery. A
// mail that fails is tried again beside the lane.
func (l mentionOnlyLane) ended(cfg config, t mentionOnlyTarget, inbound externalInboundMessage, detail string, unknown bool) {
	l.lost(t)
	l.tellEnded(cfg, t, inbound, detail, unknown)
}

func (l mentionOnlyLane) tellEnded(cfg config, t mentionOnlyTarget, inbound externalInboundMessage, detail string, unknown bool) {
	f := lateLineFacts{detail: detail, stopped: true, unknown: unknown, untilRestart: l.durable && t.open == nil && t.detail != ""}
	if !l.person || l.gateway == nil || l.gateway.sendLateNotice == nil || l.mail(t, inbound, f) {
		return
	}
	dispatchInflightWG.Add(1)
	go func() {
		defer dispatchInflightWG.Done()
		for try := 1; try < mentionOnlyMailTries && mentionOnlySleep(cfg, time.Minute); try++ {
			if l.mail(t, inbound, f) {
				return
			}
		}
		log.Printf("%s session=%s ts=%s nobody was told that the line ended: %s", l.name, t.binding.SessionID, inbound.ProviderMessageID, detail)
	}()
}

// runMentionOnlyLane delivers a line to its targets, each at its own pace: one
// session's slow answer does not hold up the next try for another. first, when
// set, hears how the first attempts ended.
func runMentionOnlyLane(cfg config, lane mentionOnlyLane, targets []mentionOnlyTarget, inbound externalInboundMessage, first func(mentionOnlyOutcomes)) mentionOnlyOutcomes {
	begun, ended := make([]mentionOnlyOutcomes, len(targets)), make([]mentionOnlyOutcomes, len(targets))
	var tried, done sync.WaitGroup
	for i := range targets {
		tried.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			begun[i] = deliverMentionOnlyEach(cfg, targets[i:i+1], inbound, lane)
			tried.Done()
			ended[i] = begun[i]
			if len(begun[i].failed)+len(begun[i].uncertain) > 0 {
				ended[i] = retryMentionOnlyFailed(cfg, lane, begun[i], inbound)
			}
		}()
	}
	var sum mentionOnlyOutcomes
	if first != nil {
		tried.Wait()
		for _, o := range begun {
			sum.add(o)
		}
		first(sum)
	}
	done.Wait()
	sum = mentionOnlyOutcomes{}
	for _, o := range ended {
		sum.add(o)
	}
	return sum
}

// mentionOnlyOrder holds, per session, the persons' lines the lane is not done
// with, so that a newer line waits for an older one. The value says that the
// mail about an older line spoke for this one.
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
	m.open[session][ts] = m.open[session][ts]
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

// behind returns the open lines newer than ts.
func (m *mentionOnlyOrder) behind(session, ts string) (out []ReceiptOrigin) {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for other := range m.open[session] {
		if compareSlackTS(other, ts) > 0 {
			out = append(out, ReceiptOrigin{TS: other})
		}
	}
	return out
}

func (m *mentionOnlyOrder) speakFor(session string, lines []ReceiptOrigin) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, line := range lines {
		if _, open := m.open[session][line.TS]; open {
			m.open[session][line.TS] = true
		}
	}
}

func (m *mentionOnlyOrder) spokenFor(session, ts string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.open[session][ts]
}
