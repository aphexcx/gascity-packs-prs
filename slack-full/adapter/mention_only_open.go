package main

import (
	"log"
	"slices"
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
	// since is when the line came in: the receipt's time where it has one, so
	// that a restart does not begin again, and else when the lane took it.
	since time.Time
	// oldest is the earliest time a copy of the line can have in the session.
	// The message's app_mention copy can be posted before the receipt is made.
	oldest   time.Time
	reminder string // as first rendered; names in it are looked up again elsewhere
	// postedAt is the last post while its end is not known; lookFrom is the
	// time to which the transcript must reach back to show that it is absent.
	postedAt, lookFrom time.Time
	firstPostAt        time.Time // of this run
	refusedAt          time.Time // see TargetDelivery.RefusedAt
	// typedAt, typedInto, atSession and earlierSession: see TargetDelivery.
	typedAt          time.Time
	typedInto        string
	atSession        bool
	earlierSession   bool
	pastQueue        string    // see lineLook
	mayHave, queued  bool      // see conversation
	atToolCall       bool      // see conversation
	leaving          bool      // see conversation
	looked, nextLook time.Time // the last look that proved nothing, and the next
	notSeen          bool      // a look found the last post nowhere; another post follows
	inPane           bool      // the text may stand in the input line
	retried          bool
	replayed         bool // an earlier run of the adapter may have posted it
	unsure           bool // a post before the last one had no known end
	behindCut        bool // see TargetDelivery.BehindCut
	told             bool
	waited           bool       // see mentionOnlyTarget.waited
	onRecord         bool       // the receipt says where the line was typed to
	ended            bool       // the session is over (lineLook.ended)
	copied           string     // the last post with its marks: what a repost repeats
	match            *lineMatch // see mentionOnlyTarget.match
}

// openMentionOnly starts a target whose claim the lane just took. An earlier
// run can have posted a replayed one at the latest before this start.
func openMentionOnly(t *mentionOnlyTarget, ts, reminder string) {
	now := mentionOnlyNow()
	o := &mentionOnlyOpen{since: now, reminder: reminder, copied: reminder, retried: t.retried, behindCut: t.cutBefore, earlierSession: t.again, inPane: t.once || t.inPane, match: t.match}
	if !t.cameIn.IsZero() && t.cameIn.Before(now) {
		o.since = t.cameIn
	}
	o.oldest = o.since
	if written, ok := ingestionPublishTime(ts); ok && written.Before(o.oldest) {
		o.oldest = written
	}
	if t.open = o; t.replayed {
		t.replayed = false
		o.postedAt, o.lookFrom, o.replayed = now, o.oldest, true
		t.detail = "an earlier run of the adapter may have posted it"
		if e := t.earlier; !e.TypedAt.IsZero() {
			o.postedAt, o.lookFrom, o.typedAt, o.typedInto = e.TypedAt, e.TypedAt, e.TypedAt, e.TypedInto
			t.detail = companyDetailTyped
		}
	}
	o.told, o.pastQueue, o.onRecord = t.earlier.Told, t.earlier.PastQueue, !t.earlier.TypedAt.IsZero()
}

// typed reports a line that gc typed and no turn was seen to be given.
func (o *mentionOnlyOpen) typed() bool { return !o.typedAt.IsZero() && !o.postedAt.IsZero() }

func (o *mentionOnlyOpen) typedAtOrZero() time.Time {
	if o.typed() {
		return o.typedAt
	}
	return time.Time{}
}

func (o *mentionOnlyOpen) settleTimes() (idle, busy time.Time) {
	if o.typed() {
		return settleTimes(o.postedAt, o.typedAt)
	}
	return settleTimes(o.postedAt, o.refusedAt)
}

// notPosted forgets the last post: the line is to be posted again.
func (o *mentionOnlyOpen) notPosted() {
	o.postedAt, o.refusedAt, o.typedAt, o.replayed = time.Time{}, time.Time{}, time.Time{}, false
	o.typedInto, o.atSession = "", false
}

// look looks for the line in the session, and keeps what it saw of the pane.
func (o *mentionOnlyOpen) look(cfg config, session string, inbound externalInboundMessage, now time.Time) (lineWhere, conversation, error) {
	idle, busy := o.settleTimes()
	var talk conversation
	match := mentionOnlyMatch(inbound)
	if o.match != nil {
		match = *o.match
	}
	where, err := findInSession(cfg, lineLook{apiBase: cfg.gcAPIBase, city: cfg.cityName, session: session,
		now: now, matchFrom: o.oldest, coverFrom: o.lookFrom, idle: idle, busy: busy,
		match: match, maybe: mentionOnlyMaybe(inbound, o.replayed), talk: &talk, typedAt: o.typedAtOrZero(), typedInto: o.typedInto, pastQueue: o.pastQueue, ended: o.ended})
	if o.typed() || talk.leaving { // see TargetDelivery.saw
		if talk.leaving || (o.typedInto == "" && talk.wasThere(o.typedAt)) {
			o.typedInto = talk.id
		}
		if talk.pane != paneUnread {
			o.atSession = talk.has(o.typedInto)
		}
	}
	o.mayHave, o.queued, o.atToolCall, o.leaving = talk.mayHave, talk.queued, talk.atToolCall, talk.leaving
	return where, talk, err
}

// typedMentionOnly takes gc's success for a person's line: it is typed. It is
// delivered if a first look finds it, and else the lane goes on looking
// (company_typed.go has the rule).
func typedMentionOnly(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage) mentionOnlyPost {
	o, session, now := t.open, t.binding.SessionID, mentionOnlyNow()
	if o.postedAt.IsZero() {
		o.postedAt, o.lookFrom = now, now
	}
	o.typedAt, o.typedInto, o.refusedAt, o.nextLook = now, "", time.Time{}, time.Time{}
	where, talk, err := o.look(cfg, session, inbound, now)
	if where == lineLanded {
		return mentionOnlyPost{accepted: true, asyncConfirmed: true, landed: true}
	}
	log.Printf("mention-only: session=%s ts=%s a line is typed and not read yet: %v", session, inbound.ProviderMessageID, err)
	o.onRecord = true
	lane.keep(*t)
	return mentionOnlyPost{uncertain: true, detail: talk.detailTyped()}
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
		began := mentionOnlyNow()
		if began.Before(o.nextLook) {
			return still
		}
		idle, busy := o.settleTimes()
		where, talk, err := o.look(cfg, session, inbound, began)
		if where == lineLanded || (o.typed() && talk.noTranscript && began.Sub(o.typedAt) >= companyNoTranscriptAge) {
			return mentionOnlyPost{accepted: true, asyncConfirmed: true, landed: true}
		}
		o.behindCut = o.behindCut || where == lineHidden
		if talk.leaving && !o.typed() && lane.person { // see TargetDelivery.typedWhileLeaving
			t.request, still.request = nil, nil
			o.typedAt, o.refusedAt, o.onRecord = o.postedAt, time.Time{}, true
			lane.keep(*t)
			// Without a receipt the next start knows of the line by the journal alone.
			given := inbound
			given.injectionStartedAt = o.postedAt
			cfg.inboundJournal.recordDirect(cfg, given, deliveryReceipt{status: "delivered"}, session, o.copied)
		}
		if o.typed() {
			still.detail = talk.detailTyped()
		}
		// Another conversation has begun since the post: the line goes to that
		// one, once for each (toNextConversation). One that is only looked for goes
		// to none, and stays open however the look ends.
		missed := o.typed() && talk.missed && talk.id != "" // gc left it in its own queue
		next := (missed || (where == lineOtherSession && talk.id != o.typedInto)) && lane.person && !t.once && !t.lookOnly && began.Sub(o.since) < lane.triesFor()
		if !next && (t.lookOnly || where == lineUnproven || where == lineOtherSession || o.inPane || (where == lineHidden && !lane.person)) {
			log.Printf("mention-only: session=%s ts=%s still not known whether the line landed: behind_a_cut=%t %v", session, ts, where == lineHidden, err)
			o.looked = began
			if now := mentionOnlyNow(); now.Sub(o.since) >= companyLateLineAge {
				if o.nextLook = lateLookAt(began, now, idle, busy); o.typed() || o.mayHave {
					o.nextLook = now.Add(companyTypedLook)
				}
			}
			return still
		}
		if next {
			log.Printf("mention-only: session=%s ts=%s the session began anew after the line was posted, trying again typed=%t past_gcs_queue=%t", session, ts, o.typed(), missed)
			t.request, o.unsure, o.earlierSession, o.inPane = nil, false, true, false
			o.notPosted()
			if talk.queued {
				o.pastQueue = talk.id
			}
			lane.mayPostAgain(t, "the conversation that had it is over")
			return postMentionOnlyWhenDue(cfg, lane, t, inbound)
		}
		if began.Sub(o.since) >= lane.triesFor() && o.triedEnough(lane, began) {
			detail := "not in the session, last answer: " + t.detail
			if o.behindCut {
				detail = t.detail
			}
			return mentionOnlyPost{over: true, detail: detail}
		}
		if next := o.postedAt.Add(began.Sub(o.firstPostAt) / 4); o.refusedAt.IsZero() && !o.typed() && !o.firstPostAt.IsZero() && began.Before(next) {
			// Each post can hold gc for minutes: the older the line, the fewer.
			// The pause does not go beyond the line's time.
			if end := o.since.Add(lane.triesFor()); next.After(end) {
				next = end
			}
			o.nextLook, o.notSeen = next, true
			return still
		}
		o.unsure, o.earlierSession = o.unsure || o.refusedAt.IsZero(), o.earlierSession || o.typed() || o.mayHave
		t.request = nil
		o.notPosted()
		lane.mayPostAgain(t, "a look found it nowhere in the session")
	} else if o.earlierSession { // arrivedMeanwhile
		now := mentionOnlyNow()
		where, talk, _ := o.look(cfg, session, inbound, now)
		if where == lineLanded {
			return mentionOnlyPost{accepted: true, asyncConfirmed: true, landed: true}
		}
		if talk.leaving {
			o.postedAt, o.lookFrom, o.typedAt, o.refusedAt = now, now, now, time.Time{}
			o.onRecord = true
			lane.keep(*t)
			return mentionOnlyPost{uncertain: true, detail: talk.detailTyped()}
		}
	}
	return postMentionOnlyWhenDue(cfg, lane, t, inbound)
}

// postMentionOnlyWhenDue posts the line, unless an older one has to go first.
func postMentionOnlyWhenDue(cfg config, lane mentionOnlyLane, t *mentionOnlyTarget, inbound externalInboundMessage) mentionOnlyPost {
	session, ts, o := t.binding.SessionID, inbound.ProviderMessageID, t.open
	if (lane.person && olderMentionOnlyFirst(cfg, session, ts)) || (lane.waitsFor != nil && lane.waitsFor()) {
		return mentionOnlyPost{refused: true, detail: companyDetailBehindOlderLine}
	}
	now := mentionOnlyNow() // the look can take a minute
	o.postedAt, o.lookFrom, o.notSeen = now, now, false
	if o.firstPostAt.IsZero() {
		o.firstPostAt = now
	}
	o.copied = markLateCopy(ts, o.reminder, o.retried, o.behindCut || o.earlierSession, now)
	if o.onRecord {
		lane.keep(*t) // the record of the post before says nothing about this one
	}
	if lane.stillOwed != nil && !lane.stillOwed() {
		o.notPosted()
		return mentionOnlyPost{over: true, detail: "the copy is not owed any more"}
	}
	return postMentionOnlyInjection(cfg, session, o.copied, lane.confirm, inbound)
}

// triesFor is how long the lane goes on posting a line that does not land: a
// person's for a day, a bot's for ten minutes.
func (l mentionOnlyLane) triesFor() time.Duration {
	if l.person {
		return companyMentionOnlyReplayMaxAge
	}
	return companyLateLineAge
}

// triedEnough reports that a line whose time is up had its tries. A person's
// line can have waited behind an older one all day: it gets ten minutes of them
// from its first post on, as on the company road (refusedForADay).
func (o *mentionOnlyOpen) triedEnough(lane mentionOnlyLane, now time.Time) bool {
	if o.firstPostAt.IsZero() {
		return false
	}
	return !lane.person || now.Sub(o.firstPostAt) >= companyLateLineAge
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
// and so a line when gc did not name the end of its post and no look since could
// show that it is not in the session.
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
		o.postedAt, o.typedAt = time.Time{}, time.Time{}
	} else if o.inPane = o.inPane || p.inPane; p.failed {
		o.refusedAt = now
	}
	_, busy := o.settleTimes()
	if p.refused || !o.refusedAt.IsZero() || o.typed() || o.mayHave || o.atToolCall || o.leaving || o.notSeen || (o.queued && o.pastQueue != "") {
		limit = lane.triesFor()
	}
	if lane.seat {
		limit = lane.triesFor() // the row is held until its session shows the line
	}
	giveUp := age >= limit && !o.looked.Before(busy)
	if p.refused {
		giveUp = age >= limit && o.triedEnough(lane, now)
	}
	if t.lookOnly {
		cfg.mentionOnlyOrder.set(session, ts, false) // it goes ahead of nothing any more
	} else if lane.person && o.typed() && !giveUp {
		cfg.mentionOnlyOrder.setTyped(session, ts, openLine{typedAt: o.typedAt, typedInto: o.typedInto, atToolCall: o.atToolCall})
	} else if lane.person {
		cfg.mentionOnlyOrder.set(session, ts, !giveUp && !o.inPane && (p.refused || age < companyLateLineAge))
	}
	// The ages are those of the company road (tellAge, companyTypedGrace).
	tell := companyLateLineAge
	if (p.refused && p.detail != companyDetailBehindOlderLine) || !o.refusedAt.IsZero() || o.typed() {
		tell = companyUnreadAge
	}
	if giveUp || !lane.person || o.leaving || age < tell || (o.typed() && now.Sub(o.typedAt) < companyTypedGrace) {
		return !giveUp
	}
	if !o.typed() || !o.atSession {
		markMentionOnlyMiss(cfg, inbound.Conversation.ConversationID, ts, session)
	}
	if o.told {
		return true
	}
	if p.detail == companyDetailBehindOlderLine && (cfg.mentionOnlyOrder.spokenFor(session, ts) || age < companyLateLineAge+lateFollowerGrace) {
		return true // the mail about the older line speaks for it
	}
	f := lateLineFacts{detail: p.detail, unknown: !p.refused, inPane: o.inPane, behind: cfg.mentionOnlyOrder.behind(session, ts),
		typed: o.typed(), atSession: o.atSession, lookOnly: t.lookOnly}
	if o.told = lane.mail(*t, inbound, f); o.told {
		cfg.mentionOnlyOrder.speakFor(session, f.behind)
		lane.keep(*t)
	}
	return true
}

// mail tells about a line on the mention-only road.
func (l mentionOnlyLane) mail(t mentionOnlyTarget, inbound externalInboundMessage, f lateLineFacts) bool {
	f.behindCut, f.bot = t.behindCut(), !l.person
	f.channel, f.ts, f.thread = inbound.Conversation.ConversationID, inbound.ProviderMessageID, inbound.ReplyToMessageID
	f.id, f.sessions = f.channel+":"+f.ts, append(t.binding.identifiers(), t.called...)
	return l.gateway.mailLateLine(f, mentionOnlyNow())
}

// waited reports a copy that waited for another one's claim until the adapter
// stopped. It knows nothing about the line.
func (t mentionOnlyTarget) waited() bool { return t.open != nil && t.open.waited }

// behindCut reports a target whose line may stand behind a cut (lineHidden), as
// this try saw or an earlier one.
func (t mentionOnlyTarget) behindCut() bool {
	return t.cutBefore || (t.open != nil && t.open.behindCut)
}

// ended says that the lane stopped working on a target without a delivery. A
// mail that fails is tried again beside the lane. Of a bot's line nobody is told,
// except when it may stand behind a cut. Such a line's end is unknown, whatever
// ended it.
func (l mentionOnlyLane) ended(cfg config, t mentionOnlyTarget, inbound externalInboundMessage, detail string, unknown bool) {
	l.lost(t)
	l.tellEnded(cfg, t, inbound, detail, unknown)
}

func (l mentionOnlyLane) tellEnded(cfg config, t mentionOnlyTarget, inbound externalInboundMessage, detail string, unknown bool) {
	f := lateLineFacts{detail: detail, stopped: true, unknown: unknown || t.behindCut(), untilRestart: l.durable && t.open == nil && t.detail != ""}
	if (!l.person && !t.behindCut()) || l.gateway == nil || l.gateway.sendLateNotice == nil || l.mail(t, inbound, f) {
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
// with, so that a newer line waits for an older one.
type mentionOnlyOrder struct {
	mu   sync.Mutex
	open map[string]map[string]openLine
	// also lists every name under which a line of a named seat has its place: the names of
	// the adapter's records until gc says whose they are, and after that what gc calls the
	// session too. A line of another road finds it under any of them.
	also map[string][]string
}

type openLine struct {
	spoken bool // the mail about an older line spoke for this one
	seat   bool // a named seat's, which the lines of a directory room wait for too
	// typedAt: gc typed the line, so it stands before newer ones in the queue of
	// the conversation typedInto, and holds them only when that one is over. Zero
	// for a line that is not typed.
	typedAt   time.Time
	typedInto string
	// atToolCall: gc hands it over at the session's next tool call, before newer
	// ones.
	atToolCall bool
}

// place gives the line ts, which has its place under was, one under each of names. The
// first of them is what the lane calls the session from now on.
func (m *mentionOnlyOrder) place(was, ts string, names ...string) {
	if m == nil || len(names) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, open := m.open[was][ts]
	// Each name once: a line can say one a hundred times, and every time it comes here.
	var all []string
	for _, name := range slices.Concat(names, m.names(was, ts), m.names(names[0], ts)) {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	names = all
	if m.also == nil {
		m.also = map[string][]string{}
	}
	m.also[names[0]+"\x00"+ts] = names
	if open {
		for _, name := range names {
			m.setLocked(name, ts, true)
			m.markSeat(name, ts)
		}
	}
}

// markSeat notes that an open line is a named seat's. The caller holds m.mu.
func (m *mentionOnlyOrder) markSeat(name, ts string) {
	if line, open := m.open[name][ts]; open {
		line.seat = true
		m.open[name][ts] = line
	}
}

// leave takes the line off the record under every name.
func (m *mentionOnlyOrder) leave(session, ts string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range slices.Clone(m.names(session, ts)) {
		m.setLocked(name, ts, false)
		delete(m.also, name+"\x00"+ts)
	}
}

// names lists where the line stands. The caller holds m.mu.
func (m *mentionOnlyOrder) names(session, ts string) []string {
	if names := m.also[session+"\x00"+ts]; len(names) > 0 {
		return names
	}
	return []string{session}
}

func (m *mentionOnlyOrder) set(session, ts string, open bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, seat := m.also[session+"\x00"+ts]
	for _, name := range m.names(session, ts) {
		m.setLocked(name, ts, open)
		if seat {
			m.markSeat(name, ts)
		}
	}
}

func (m *mentionOnlyOrder) setLocked(session, ts string, open bool) {
	if !open {
		delete(m.open[session], ts)
		if len(m.open[session]) == 0 {
			delete(m.open, session)
		}
		return
	}
	if m.open == nil {
		m.open = map[string]map[string]openLine{}
	}
	if m.open[session] == nil {
		m.open[session] = map[string]openLine{}
	}
	m.open[session][ts] = openLine{spoken: m.open[session][ts].spoken, seat: m.open[session][ts].seat}
}

// setTyped puts a typed line on record.
func (m *mentionOnlyOrder) setTyped(session, ts string, typed openLine) {
	if m == nil {
		return
	}
	m.set(session, ts, true)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range m.names(session, ts) {
		if line, open := m.open[name][ts]; open {
			typed.spoken, typed.seat = line.spoken, line.seat
			m.open[name][ts] = typed
		}
	}
}

// namesOf lists the names under which the line stands.
func (m *mentionOnlyOrder) namesOf(session, ts string) []string {
	if m == nil {
		return []string{session}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.names(session, ts))
}

// seatsBefore lists the names that have a named seat's line open that is older than ts.
func (m *mentionOnlyOrder) seatsBefore(ts string) (names []string) {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, lines := range m.open {
		for other, line := range lines {
			if line.seat && compareSlackTS(other, ts) < 0 {
				names = append(names, name)
				break
			}
		}
	}
	return names
}

// older reports an open line older than ts that is not typed, or lists the
// older ones that are, by their time. With seats it goes by those of named seats alone.
func (m *mentionOnlyOrder) older(session, ts string, seats ...bool) (holds bool, typed map[string]openLine) {
	if m == nil {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	typed = map[string]openLine{}
	for _, name := range m.names(session, ts) {
		for other, line := range m.open[name] {
			if compareSlackTS(other, ts) >= 0 || (len(seats) > 0 && seats[0] && !line.seat) {
				continue
			}
			if line.typedAt.IsZero() {
				return true, nil
			}
			typed[other] = line
		}
	}
	return false, typed
}

// olderMentionOnlyFirst reports an older line that has to reach the session
// before the one of ts. One that is typed has to when the conversation it was
// typed to is over (inItsQueue).
func olderMentionOnlyFirst(cfg config, session, ts string, seats ...bool) bool {
	holds, typed := cfg.mentionOnlyOrder.older(session, ts, seats...)
	if holds || len(typed) == 0 {
		return holds
	}
	talk, err := conversationNow(cfg.gcAPIBase, cfg.cityName, session, mentionOnlyNow())
	for other, line := range typed {
		if line.atToolCall {
			continue
		}
		if err != nil {
			written, ok := ingestionPublishTime(other)
			if ok && mentionOnlyNow().Sub(written) < companyLateLineAge && line.typedInto != "" && talk.id != line.typedInto {
				return true
			}
		} else if talk.takesOver(line.typedAt, line.typedInto, mentionOnlyNow()) {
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
		if l, open := m.open[session][line.TS]; open {
			l.spoken = true
			m.open[session][line.TS] = l
		}
	}
}

func (m *mentionOnlyOrder) spokenFor(session, ts string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.open[session][ts].spoken
}
