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
	// companyLateCopyAge is the age from which a copy is called late.
	companyLateCopyAge = 3 * time.Minute

	// The beginnings of the line that markLateCopy puts before a reminder.
	lateCopyMark   = "LATE COPY, not a new message."
	triedAgainMark = "This message was written at"
)

// waiting reports a target whose next step is planned: another post, or a look
// for a line whose last post has no known end.
func (td TargetDelivery) waiting() bool {
	return td.Status == companyTargetPending && (!td.RetryAt.IsZero() || td.postUnanswered())
}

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
	onRecord := td.waiting() && !td.postUnanswered()
	if td.postUnanswered() {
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
	if !isPeerKind(td.Kind) && g.olderLineHeld(r, *td) {
		td.Detail, td.RetryAt = companyDetailBehindOlderLine, now.Add(companyPersonRetryPace[len(companyPersonRetryPace)-1])
		if !onRecord {
			g.recordHeld(r, key, *td)
		}
		return true
	}
	if td.waiting() && td.Detail != companyDetailBehindOlderLine && now.Before(td.RetryAt) {
		return true
	}
	td.RetryAt, td.RequestID, td.EventCursor = time.Time{}, "", ""
	return false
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

// olderLineHeld reports whether an older line still holds this one back. The
// receipt on disk decides; the index in memory only says where to look, and
// loses an entry that no longer holds.
func (g *companyGateway) olderLineHeld(r *IngressReceipt, td TargetDelivery) bool {
	store := g.store()
	if store == nil {
		return false
	}
	session := heldLineSession(td)
	g.heldMu.Lock()
	var older []ReceiptOrigin
	for _, l := range g.held[session] {
		if olderLine(l.origin, r.Origin) {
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
		if other == nil || !waitsFor(other, session) {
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

func waitsFor(r *IngressReceipt, session string) bool {
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.waiting() {
			return true
		}
	}
	return false
}

// holdsNewerLines reports a person's line that is on its way to the session
// and not known to be there. One that may stand in the input line is ahead of
// the newer ones already. One that is still looked for after ten minutes, and a
// parked receipt, hold nothing. A line whose next post is under way has no end on
// record either, but no look planned: it holds them, however old it is.
func holdsNewerLines(r *IngressReceipt, session string, now time.Time) bool {
	if r.Status != ingressStatusRouting {
		return false
	}
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.Status == companyTargetPending && !isPeerKind(td.Kind) && !td.MayBeInPane && !td.typed() &&
			!(td.postUnanswered() && !td.RetryAt.IsZero() && now.Sub(r.ReceivedAt) >= companyLateLineAge) &&
			(td.waiting() || td.repeated()) {
			return true
		}
	}
	return false
}

// repeated reports a line posted again whose new post has no result yet.
func (td TargetDelivery) repeated() bool {
	return td.Status == companyTargetPending && td.Attempts > 1 && td.RequestID != "" && !td.waiting()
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

// noteHeldLines enters a receipt's waiting targets in the index and, with
// plan, sets the timer of their next try. A restart enters them all before it
// delivers anything.
func (g *companyGateway) noteHeldLines(r *IngressReceipt, plan bool) {
	now := g.now()
	for _, td := range r.Targets {
		if !td.waiting() && (plan || !td.repeated()) {
			continue
		}
		session, id, origin := heldLineSession(td), receiptID(r.Origin), r.Origin
		g.forgetHeldLine(session, id)
		l := heldLine{origin: origin}
		if plan {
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
		g.heldMu.Lock()
		_, held := g.held[session][id]
		g.heldMu.Unlock()
		if !held {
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
	at := written.Format(time.RFC3339)
	var mark, advice string
	switch {
	case age >= companyLateCopyAge:
		mark, advice = lateCopyMark+" It was written at", "Check whether it still holds before you act on it."
	case retried || twice:
		mark, advice = triedAgainMark, "The session could not take it until now."
	default:
		return body
	}
	if twice {
		advice = "You may have this already: look before you act on it."
	}
	mark += fmt.Sprintf(" %s, %s ago. %s", at, ageInWords(age), advice)
	const open = "<system-reminder>\n"
	if rest, ok := strings.CutPrefix(body, open); ok {
		return open + mark + "\n" + rest
	}
	return mark + "\n" + body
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
