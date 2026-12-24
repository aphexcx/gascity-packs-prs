package main

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// A line a person wrote is not given up because the session's pane was busy
// for a moment (gp-57rt3). gc looks at the pane before it pastes. When it
// stops there, nothing of the line is in the session and another post is
// safe, so the line waits and is posted again until it lands, in the order the
// lines were written. company_unknown_end.go holds the posts whose end nobody
// knows.

// companyRefusedBeforePaste matches gc's whole sentence, never a part of it,
// or the failure to find the session, which comes before any look at a pane.
// The same words also begin the sentence that says the text IS in the input
// line and only its Enter is held; a second post would put the line there
// twice.
var companyRefusedBeforePaste = regexp.MustCompile(`^resolve_failed: |^message_failed: (?:sending message to session: )?(?:` + strings.Join([]string{
	// other messages to the session kept gc's lock
	`nudge lock timeout for session "[^"]*": previous nudge may be hung`,
	draftDeferred + `: the pane shows a prompt's UserPromptSubmit hooks running: target "[^"]*"`,
	draftDeferred + `: target "[^"]*" composer is unreadable`,
	// another text stands in the input line
	draftDeferred + `(?:\n` + draftUnowned + `){1,2}: target "[^"]*" (?:holds a collapsed paste with a different or ambiguous shape|has no matching paste provenance)`,
	// an earlier paste of gc's own does
	draftDeferred + `: own paste is younger than recovery age`,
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
)

// waiting reports a target whose next step is planned: another post, or a look
// for a line whose last post has no known end.
func (td TargetDelivery) waiting() bool {
	return td.Status == companyTargetPending && (!td.RetryAt.IsZero() || td.postUnanswered())
}

// endOfPaste sorts gc's failure of an accepted message: nothing was pasted,
// nobody knows, or the line may stand in the input line and is never posted
// again. A company bot's line keeps the one try it had, unless gc ran out of
// time.
func (td *TargetDelivery) endOfPaste(result companyPostResult, now time.Time) postDisposition {
	switch {
	case result.errorCode == "timeout" || result.errorCode == "internal_error":
		td.endUnknown(result.detail, now)
		return postUnknown
	case isPeerKind(td.Kind):
		return postDefinitive
	case !companyRefusedBeforePaste.MatchString(result.detail):
		td.MayBeInPane = true
		td.endUnknown(result.detail, now)
		return postUnknown
	case td.Attempts > td.Refusals+1:
		// An earlier post of this line had no known end. The paste that stood
		// in the way may be that one, so the line is looked for again.
		td.endUnknown(result.detail, now)
		return postUnknown
	}
	td.endNotTaken(result.detail, now)
	return postRefused
}

// heldBack decides, before a post, whether a target still waits: for a look at
// a post with no known end, for its own next try, or for an older line of the
// same session. When it is due it drops the last try's correlation, so the
// caller posts.
func (g *companyGateway) heldBack(r *IngressReceipt, td *TargetDelivery, now time.Time) bool {
	td.adoptOlderRecord()
	if td.RequestID != "" && !td.waiting() {
		return false // the caller waits for gc's result
	}
	if td.postUnanswered() {
		if now.Before(td.RetryAt) || !g.resolveUnknownEnd(r, td) {
			return true
		}
		now = g.now()
		td.RetryAt = now
	}
	if !isPeerKind(td.Kind) && g.olderLineHeld(r, *td) {
		td.Detail, td.RetryAt = companyDetailBehindOlderLine, now.Add(companyPersonRetryPace[len(companyPersonRetryPace)-1])
		return true
	}
	if td.waiting() && td.Detail != companyDetailBehindOlderLine && now.Before(td.RetryAt) {
		return true
	}
	td.RetryAt, td.RequestID, td.EventCursor = time.Time{}, "", ""
	return false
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
		if other != nil && holdsNewerLines(other, session) {
			return true
		}
		if other == nil || !waitsFor(other, session) {
			g.forgetHeldLine(session, receiptID(origin))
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
// the newer ones already. A parked receipt is on its way nowhere.
func holdsNewerLines(r *IngressReceipt, session string) bool {
	if r.Status != ingressStatusRouting {
		return false
	}
	for _, td := range r.Targets {
		if heldLineSession(td) == session && td.Status == companyTargetPending && !isPeerKind(td.Kind) && !td.MayBeInPane &&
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
	return markLateCopy(ts, body, td.Refusals > 0 || td.Detail == companyDetailBehindOlderLine, now)
}

func markLateCopy(ts, body string, retried bool, now time.Time) string {
	written, ok := ingestionPublishTime(ts)
	if !ok {
		return body
	}
	age := now.Sub(written)
	at := written.Format(time.RFC3339)
	var mark string
	switch {
	case age >= companyLateCopyAge:
		mark = fmt.Sprintf("LATE COPY, not a new message. It was written at %s, %s ago. Check whether it still holds before you act on it.", at, ageInWords(age))
	case retried:
		mark = fmt.Sprintf("This message was written at %s, %s ago. The session could not take it until now.", at, ageInWords(age))
	default:
		return body
	}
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
