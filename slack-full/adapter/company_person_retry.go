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
// lines were written. Every other end of a post leaves the target as before.

// companyRefusedBeforePaste matches gc's whole sentence, never a part of it.
// The same words also begin the sentence that says the text IS in the input
// line and only its Enter is held; a second post would put the line there
// twice.
var companyRefusedBeforePaste = regexp.MustCompile(`^message_failed: (?:sending message to session: )?nudge: preserved draft deferred delivery` +
	`(?:: the pane shows a prompt's UserPromptSubmit hooks running: target "[^"]*"` +
	`|: target "[^"]*" composer is unreadable` +
	`|\nnudge: draft has no matching paste provenance: target "[^"]*" holds a collapsed paste with a different or ambiguous shape)$`)

// companyPersonRetryPace is the wait after the first, second, ... refusal; the
// last value repeats. No two tries are more than 30 seconds apart.
var companyPersonRetryPace = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

const (
	companyDetailBehindOlderLine = "waiting_behind_an_older_line"
	// companyRetryAnswerWait bounds how long a repeated post with no result
	// yet holds back the newer lines of its session.
	companyRetryAnswerWait = time.Minute
	// companyLateCopyAge is the age from which a copy is called late.
	companyLateCopyAge = 3 * time.Minute
)

// waiting reports a target whose text is known not to be in the session and
// that waits for its next try.
func (td TargetDelivery) waiting() bool {
	return td.Status == companyTargetPending && !td.RetryAt.IsZero()
}

// holdRefusedPersonLine keeps a person's line for another try when gc refused
// it before the paste. An earlier post with an unknown end may have landed, so
// every try so far must have been refused that way.
func (td *TargetDelivery) holdRefusedPersonLine(detail string, now time.Time) bool {
	if isPeerKind(td.Kind) || td.Attempts != td.Refusals+1 || !companyRefusedBeforePaste.MatchString(detail) {
		return false
	}
	pace := companyPersonRetryPace[min(td.Refusals, len(companyPersonRetryPace)-1)]
	td.Refusals++
	td.Status, td.Detail, td.RetryAt = companyTargetPending, detail, now.Add(pace)
	return true
}

// heldBackPersonLine decides, before a post, whether a person's line still
// waits: for its own next try, or for an older line of the same session. When
// it is due it drops the refused try's correlation, so the caller posts.
func (g *companyGateway) heldBackPersonLine(r *IngressReceipt, td *TargetDelivery, now time.Time) bool {
	if isPeerKind(td.Kind) || (td.RequestID != "" && !td.waiting()) || td.Attempts != td.Refusals {
		return false
	}
	if g.olderLineHeld(r, *td, now) {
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
func (g *companyGateway) olderLineHeld(r *IngressReceipt, td TargetDelivery, now time.Time) bool {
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
		if other != nil && holdsNewerLines(other, session, now) {
			return true
		}
		g.forgetHeldLine(session, receiptID(origin))
	}
	return false
}

func holdsNewerLines(r *IngressReceipt, session string, now time.Time) bool {
	for _, td := range r.Targets {
		if heldLineSession(td) != session || td.Status != companyTargetPending {
			continue
		}
		if td.waiting() || (td.Refusals > 0 && td.RequestID != "" && now.Sub(td.UpdatedAt) < companyRetryAnswerWait) {
			return true
		}
	}
	return false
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
		if !td.waiting() {
			continue
		}
		session, id, origin := heldLineSession(td), receiptID(r.Origin), r.Origin
		g.forgetHeldLine(session, id)
		l := heldLine{origin: origin}
		if plan {
			l.stop = g.after(max(td.RetryAt.Sub(now), time.Millisecond), func() {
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

func logRefusedPersonLine(id string, td TargetDelivery) {
	log.Printf("company: a person's line was refused before the paste receipt=%s session=%s refusals=%d retry_in=%s detail=%q",
		id, td.Session, td.Refusals, td.RetryAt.Sub(td.UpdatedAt).Round(time.Second), td.Detail)
}

// markWrittenAt puts, as the reminder's first line, when a person's line was
// written, on every copy that did not land at once.
func markWrittenAt(td TargetDelivery, ts, body string, now time.Time) string {
	written, ok := ingestionPublishTime(ts)
	if !ok || isPeerKind(td.Kind) {
		return body
	}
	age := now.Sub(written)
	at := written.Format(time.RFC3339)
	var mark string
	switch {
	case age >= companyLateCopyAge:
		mark = fmt.Sprintf("LATE COPY, not a new message. It was written at %s, %s ago. Check whether it still holds before you act on it.", at, ageInWords(age))
	case td.Refusals > 0 || td.Detail == companyDetailBehindOlderLine:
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
