package main

import (
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A line a person wrote is not given up because the session's pane was busy
// for a moment (gp-57rt3). gc looks at the pane before it pastes. When it
// stops there, nothing of the line is in the session and another post is
// safe, so the line waits and is posted again until it lands, in the order the
// lines were written. company_unknown_end.go holds the posts whose end nobody
// knows.

// gc's failures of an accepted message come in three kinds. companyPastedWords
// say that the text was pasted: the line may stand in the input line, and a
// second post would put it there twice. companyRefusedBeforePaste matches the
// whole sentences known to come before the paste: another post is safe. Any
// other sentence, also one of a later gc, is taken for a refusal too, but the
// line is looked for before it is posted again.
var companyPastedWords = []string{
	"payload delivered to tmux",
	"partial paste delivery",
	"submit Enter delivered",
	"draft ownership lost before acceptance",
	"the paste is in the input line",
	"paste not rendered, submit not attempted",
}

func gcPasted(detail string) bool {
	return slices.ContainsFunc(companyPastedWords, func(words string) bool { return strings.Contains(detail, words) })
}

var companyRefusedBeforePaste = regexp.MustCompile(`^resolve_failed: |^message_failed: (?:sending message to session: )?(?:` + strings.Join([]string{
	// other messages to the session kept gc's lock
	`nudge lock timeout for session "[^"]*": previous nudge may be hung`,
	draftDeferred + `: the pane shows a prompt's UserPromptSubmit hooks running: target "[^"]*"`,
	draftDeferred + `: target "[^"]*" composer is unreadable`,
	// another text stands in the input line
	draftDeferred + `(?:\n` + draftUnowned + `){1,2}: target "[^"]*" (?:holds a collapsed paste with a different or ambiguous shape|has no matching paste provenance)`,
	// an earlier paste of gc's own does
	draftDeferred + `: own paste is younger than recovery age`,
	draftDeferred + `: own paste remains held \([^()\n]*\)`,
	draftDeferred + `: earlier paste has another or unknown retry owner`,
	draftDeferred + `: ` + draftUnowned + `: earlier paste is not confirmed detached`,
	draftDeferred + `: nudge: owned draft does not match the pending payload: nudge: earlier paste accepted but never shown: waiting for earlier paste to render`,
	`composer reserved by retry owner [^:\n]*: ` + draftDeferred,
}, "|") + `)$`)

const (
	draftDeferred = `nudge: preserved draft deferred delivery`
	draftUnowned  = `nudge: draft has no matching paste provenance`
)

// companyPersonRetryPace is the wait after the first, second, ... refusal; the
// last value repeats. No two tries are more than 30 seconds apart.
var companyPersonRetryPace = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

const (
	companyDetailBehindOlderLine = "waiting_behind_an_older_line"
	// The line that markLateCopy puts before a reminder begins with lateLineMark,
	// or with this while the copy is not late yet.
	triedAgainMark = "This message was written at"
)

// waiting reports a target whose next step is planned: another post, or a look
// for a line whose last post has no known end.
func (td TargetDelivery) waiting() bool {
	return td.Status == companyTargetPending && (!td.RetryAt.IsZero() || td.postUnanswered())
}

// hasPlace reports a target that waits, or had to and has not landed yet.
func (td TargetDelivery) hasPlace() bool {
	return td.waiting() || (td.Status == companyTargetPending && td.Waited)
}

// lookedFor reports a target whose next step is a look for its last post. A post
// under way has no known end either, but no look planned.
func (td TargetDelivery) lookedFor() bool { return td.postUnanswered() && !td.RetryAt.IsZero() }

// endOfPaste sorts gc's failure of an accepted message. A company bot's line
// keeps the one try it had, unless gc ran out of time.
func (td *TargetDelivery) endOfPaste(result companyPostResult, now time.Time) postDisposition {
	switch {
	case result.errorCode == "timeout" || result.errorCode == "internal_error":
		td.endUnknown(result.detail, now)
		return postUnknown
	case isPeerKind(td.Kind) || gcCannotTakeIt.MatchString(result.detail):
		return postDefinitive
	case gcPasted(result.detail):
		td.MayBeInPane = true
		td.endUnknown(result.detail, now)
		return postUnknown
	}
	return td.endRefused(result.detail, companyRefusedBeforePaste.MatchString(result.detail), now)
}

// heldBack decides, before a post, whether a target still waits: for a look at
// a post with no known end, for its own next try, or for an older line of the
// same session. When it is due it drops the last try's correlation, so the
// caller posts.
func (g *companyGateway) heldBack(r *IngressReceipt, key string, td *TargetDelivery, now time.Time) bool {
	td.adoptOlderRecord()
	if td.RequestID != "" && !td.waiting() {
		return false // the caller waits for gc's result
	}
	// A line that is looked for can hold no newer one (holdsNewerLines), so on
	// record it does not wait yet. The look changes td, not the record.
	onRecord, looked := td.waiting() && !td.postUnanswered(), td.postUnanswered()
	if looked {
		if now.Before(td.RetryAt) {
			return true
		}
		again := g.resolveUnknownEnd(r, td)
		if td.arrived() {
			g.showArrived(r)
		}
		if !again {
			return true
		}
		now = g.now()
		td.RetryAt = now
	}
	if !isPeerKind(td.Kind) && (g.olderLineHeld(r, *td) || g.olderSeatCopyFirst(r, *td)) {
		td.Detail, td.RetryAt = companyDetailBehindOlderLine, now.Add(companyPersonRetryPace[len(companyPersonRetryPace)-1])
		if !onRecord {
			g.recordHeld(r, key, *td)
		}
		return true
	}
	if td.waiting() && td.Detail != companyDetailBehindOlderLine && now.Before(td.RetryAt) {
		return true
	}
	if !looked && g.arrivedMeanwhile(r, td) {
		if td.arrived() {
			g.showArrived(r)
		}
		return true
	}
	// A try without a session counts, and the sweep makes the next one. A pass for
	// another target of this receipt does not make it come sooner.
	if td.lacksSession() && now.Before(g.nextSessionTry(*td)) && othersHavePlace(r, key) {
		return true
	}
	if td.waiting() {
		td.keepPlace()
	}
	td.RetryAt, td.RequestID, td.EventCursor = time.Time{}, "", ""
	return false
}

// keepPlace notes that a line did not go to the session at once
// (TargetDelivery.Waited). A company bot's line has no place to keep.
func (td *TargetDelivery) keepPlace() { td.Waited = td.Waited || !isPeerKind(td.Kind) }

// lacksSession reports a person's line whose last try found no session. It has no
// time for the next one: that is for the sweep.
func (td TargetDelivery) lacksSession() bool {
	return td.Status == companyTargetPending && td.Waited && td.RequestID == "" && !td.waiting()
}

// nextSessionTry is the time from which the sweep's next pass makes that try. It
// is a little less than a sweep away, or that sweep would come too early for it.
func (g *companyGateway) nextSessionTry(td TargetDelivery) time.Time {
	return td.UpdatedAt.Add(g.sweepInterval * 3 / 4)
}

// notPosted plans the next try of a person's line whose turn could not be put on
// record. Nothing was posted: that is as safe as a refusal of gc's.
func (td *TargetDelivery) notPosted(r *IngressReceipt, now time.Time) {
	if !isPeerKind(td.Kind) {
		td.triesBegan(r, now, td.Attempts-1)
		td.RetryAt = now.Add(td.refusalPace())
		td.Refusals++
	}
}

// recordLeft puts on record, in the middle of a pass, what the newer lines have
// to know at once: a line holds them from now on, or no longer, or in another
// session, or gc typed it. The rest of the pass can take minutes. A target that ended is done with
// here; every other one goes on record again at the end of the pass.
func (g *companyGateway) recordLeft(r *IngressReceipt, surface string, hydration companyHydration, results map[string]TargetDelivery, removeKeys map[string]bool) {
	now := g.now()
	left, ended := map[string]TargetDelivery{}, map[string]TargetDelivery{}
	for k, td := range results {
		td = g.leaveTarget(r, td, now)
		results[k] = td
		was, ok := r.Targets[k]
		if holds := td.holdsNewer(r, now); !ok || holds != was.holdsNewer(r, now) || td.typed() != was.typed() || (holds && !g.inIndex(heldLineSession(td), receiptID(r.Origin))) {
			left[k] = td
		}
	}
	if len(left) == 0 {
		return
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		for k := range removeKeys {
			delete(cur.Targets, k)
		}
		for k, td := range left {
			mergeCompanyTargetResult(cur.Targets, k, td)
		}
	}); err != nil {
		log.Printf("%s: record a target in the middle of a pass receipt=%s: %v", surface, r.ID, err)
		return
	}
	for k, td := range left {
		if td.Status != companyTargetPending {
			ended[k] = td
			delete(results, k)
		}
	}
	g.settleCompanyRenderRecords(r, ended, hydration)
	g.settleHeldLines(r)
}

// recordHeld puts a line that has to wait on record at once: the rest of the
// pass can take minutes, and newer lines have to find it meanwhile.
func (g *companyGateway) recordHeld(r *IngressReceipt, key string, td TargetDelivery) {
	if err := g.commitReceipt(r, func(cur *IngressReceipt) { mergeCompanyTargetResult(cur.Targets, key, td) }); err != nil {
		log.Printf("company: record a held line receipt=%s session=%s: %v", r.ID, td.Session, err)
		return
	}
	g.noteHeldLines(r, true)
}

// heldLine is one receipt whose line waits for a session.
type heldLine struct {
	origin ReceiptOrigin
	stop   func() bool // cancels the planned try
}

func heldLineSession(td TargetDelivery) string { return td.City + "\x00" + td.Session }

func olderLine(a, b ReceiptOrigin) bool {
	if c := compareSlackTS(a.TS, b.TS); c != 0 {
		return c < 0
	}
	return receiptID(a) < receiptID(b)
}

// olderSeatCopyFirst reports an older line of any room whose own copy is owed to the
// target's session, as a seat that the line names (seat_keeper.go). While nobody can post it,
// such a copy holds a newer line for five minutes at most. gc is asked only when one is
// open, because the room's row and that copy can spell one session by two names.
func (g *companyGateway) olderSeatCopyFirst(r *IngressReceipt, td TargetDelivery) bool {
	open := g.cfg.mentionOnlyOrder.seatsBefore(r.Origin.TS)
	if len(open) == 0 || g.farCity(td.City) != "" {
		return false
	}
	names := []string{td.Session}
	if !slices.Contains(open, td.Session) {
		if a := askGCSessionIdentity(g.cfg, td.Session, seatSessionLookupTimeout); a.found && a.rec.live() {
			names = a.rec.names()
		}
	}
	return slices.ContainsFunc(names, func(name string) bool {
		return slices.Contains(open, name) && olderMentionOnlyFirst(g.cfg, name, r.Origin.TS, true)
	})
}

// olderRoomLineFirst is the same the other way round: an older line of the company road is
// on its way to a session that gc calls by one of names.
func (g *companyGateway) olderRoomLineFirst(names []string, origin ReceiptOrigin) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		return g.heldBefore(heldLineSession(TargetDelivery{Session: name}), origin) ||
			(g.cfg.cityName != "" && g.heldBefore(heldLineSession(TargetDelivery{Session: name, City: g.cfg.cityName}), origin))
	})
}

// letRoomLinesGo has the company road try the next line for a session whose older named copy
// is through.
func (g *companyGateway) letRoomLinesGo(names []string) {
	if !g.barrier.Load() || (g.cfg.draining != nil && g.cfg.draining.Load()) {
		return
	}
	for _, name := range names {
		for _, city := range []string{"", g.cfg.cityName} {
			if next, ok := g.nextHeldLine(heldLineSession(TargetDelivery{Session: name, City: city})); ok {
				g.triggerDelivery(next)
				return
			}
		}
	}
}

// olderLineHeld reports whether an older line still holds this one back.
func (g *companyGateway) olderLineHeld(r *IngressReceipt, td TargetDelivery) bool {
	return g.heldBefore(heldLineSession(td), r.Origin)
}

// heldBefore reports whether a line older than this one still holds newer ones of the
// session back. The receipt on disk decides; the index in memory only says where to
// look, and loses an entry that no longer holds.
func (g *companyGateway) heldBefore(session string, line ReceiptOrigin) bool {
	store := g.store()
	if store == nil {
		return false
	}
	g.heldMu.Lock()
	var older []ReceiptOrigin
	for _, l := range g.held[session] {
		if olderLine(l.origin, line) {
			older = append(older, l.origin)
		}
	}
	g.heldMu.Unlock()
	for _, origin := range older {
		other, err := store.Get(origin)
		if err != nil {
			return true // unreadable for now: keep the order
		}
		if other != nil && (holdsNewerLines(other, session, g.now()) || g.typedToAnEndedOne(other, session)) {
			return true
		}
		if other == nil || !hasPlaceIn(other, session) {
			g.forgetHeldLine(session, receiptID(origin))
		}
	}
	return false
}

// typedToAnEndedOne reports a person's line that was typed to a conversation of
// the session that is over: it goes to the next one before any newer line.
func (g *companyGateway) typedToAnEndedOne(r *IngressReceipt, session string) bool {
	if r.Status != ingressStatusRouting {
		return false
	}
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.typed() && !isPeerKind(td.Kind) && !g.inItsQueue(r, td) {
			return true
		}
	}
	return false
}

func hasPlaceIn(r *IngressReceipt, session string) bool {
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.hasPlace() {
			return true
		}
	}
	return false
}

func othersHavePlace(r *IngressReceipt, key string) bool {
	for k, td := range r.Targets {
		if k != key && td.hasPlace() {
			return true
		}
	}
	return false
}

// holdsNewer reports a person's line that is on its way to the session and not
// known to be there. One that may stand in the input line is ahead of the newer
// ones already, and so is one that gc typed, as long as the conversation it was
// typed to goes on (typedToAnEndedOne). One that is still looked for after ten
// minutes, and a parked receipt, hold nothing. A line that never had to wait holds
// nothing either while gc has its first post (TargetDelivery.Waited).
func (td TargetDelivery) holdsNewer(r *IngressReceipt, now time.Time) bool {
	return r.Status == ingressStatusRouting && td.hasPlace() && !isPeerKind(td.Kind) && !td.MayBeInPane && !td.typed() &&
		!(td.lookedFor() && now.Sub(r.ReceivedAt) >= companyLateLineAge)
}

func holdsNewerLines(r *IngressReceipt, session string, now time.Time) bool {
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.holdsNewer(r, now) {
			return true
		}
	}
	return false
}

func (g *companyGateway) inIndex(session, id string) bool {
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	_, held := g.held[session][id]
	return held
}

func (g *companyGateway) forgetHeldLine(session, id string) {
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	if l, ok := g.held[session][id]; ok && l.stop != nil {
		l.stop()
	}
	delete(g.held[session], id)
	if len(g.held[session]) == 0 {
		delete(g.held, session)
	}
}

// noteHeldLines enters a receipt's targets that have a place in the index and,
// with plan, sets the timer of the next try where one is planned. A restart
// enters them all before it delivers anything. A newer line can look at any
// moment, so an entry is replaced and never missing in between.
func (g *companyGateway) noteHeldLines(r *IngressReceipt, plan bool) {
	now := g.now()
	for _, td := range r.Targets {
		if !td.hasPlace() {
			continue
		}
		session, id, origin := heldLineSession(td), receiptID(r.Origin), r.Origin
		l := heldLine{origin: origin}
		if plan && td.waiting() {
			l.stop = g.after(max(td.RetryAt.Sub(now), time.Second), func() {
				if g.cfg.draining == nil || !g.cfg.draining.Load() {
					g.triggerDelivery(origin)
				}
			})
		}
		g.heldMu.Lock()
		if g.held == nil {
			g.held = make(map[string]map[string]heldLine)
		}
		if g.held[session] == nil {
			g.held[session] = make(map[string]heldLine)
		}
		if old := g.held[session][id]; old.stop != nil {
			old.stop()
		}
		g.held[session][id] = l
		g.heldMu.Unlock()
	}
}

// settleHeldLines runs after a delivery pass committed its results: a line
// that still waits gets its next try, and a line that no longer does lets the
// next one of its session go.
func (g *companyGateway) settleHeldLines(r *IngressReceipt) {
	id := receiptID(r.Origin)
	g.noteHeldLines(r, true)
	for _, td := range r.Targets {
		if td.Status == companyTargetPending {
			continue
		}
		session := heldLineSession(td)
		if !g.inIndex(session, id) {
			continue
		}
		g.forgetHeldLine(session, id)
		if next, ok := g.nextHeldLine(session); ok {
			g.triggerDelivery(next)
		}
	}
}

func (g *companyGateway) nextHeldLine(session string) (next ReceiptOrigin, found bool) {
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	for _, l := range g.held[session] {
		if !found || olderLine(l.origin, next) {
			next, found = l.origin, true
		}
	}
	return next, found
}

func logHeldLine(surface, id string, td TargetDelivery) {
	log.Printf("%s: a line waits receipt=%s session=%s attempts=%d refusals=%d unknown_end=%t next_in=%s detail=%q",
		surface, id, td.Session, td.Attempts, td.Refusals, td.postUnanswered(), td.RetryAt.Sub(td.UpdatedAt).Round(time.Second), td.Detail)
}

// markWrittenAt puts, as the reminder's first line, when a person's line was
// written, on every copy that did not land at once.
func markWrittenAt(td TargetDelivery, ts, body string, now time.Time) string {
	if isPeerKind(td.Kind) {
		return body
	}
	return markLateCopy(ts, body, td.Attempts > 0 || td.Detail == companyDetailBehindOlderLine, td.BehindCut || td.EarlierSession, now)
}

// markLateCopy marks a copy that is late or was tried before. twice says that the
// session may have another one, behind a cut or from before a handoff.
func markLateCopy(ts, body string, retried, twice bool, now time.Time) string {
	written, ok := ingestionPublishTime(ts)
	if !ok {
		return body
	}
	age := now.Sub(written)
	late := age >= lateLineAge
	if !late && !retried && !twice {
		return body
	}
	advice := "The session could not take it until now."
	switch {
	case twice:
		advice = lateLineTwice
	case late:
		advice = lateLineAdvice
	}
	mark := fmt.Sprintf("%s %s, %s ago. %s", triedAgainMark, written.Format(time.RFC3339), ageInWords(age), advice)
	if late {
		_, mark = lateMark(written, now, advice)
	}
	return prefixReminder(body, mark)
}

func ageInWords(d time.Duration) string {
	n, unit := int(d/time.Second), "second"
	switch {
	case d >= 48*time.Hour:
		n, unit = int(d/(24*time.Hour)), "day"
	case d >= 2*time.Hour:
		n, unit = int(d/time.Hour), "hour"
	case d >= time.Minute:
		n, unit = int(d/time.Minute), "minute"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}
