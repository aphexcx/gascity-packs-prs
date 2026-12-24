package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// A person's line that has not landed ten minutes after it came in, or that
// ended without landing, is told about once (gp-57rt3): by mail to a second
// reader, who is woken, and by mail without a wake to the session itself,
// because its pane is what did not take the line. The line carries a warning
// sign in Slack until it lands.

// lateLineReader is the reader of a session without one of its own.
const lateLineReader = "mayor"

type lateNotice struct {
	To                 string
	Wake               bool
	Key, Subject, Body string
}

// lateNoticeMailer sends a notice as mail in the adapter's city.
func lateNoticeMailer(cfg config) func(context.Context, lateNotice) error {
	bin, city := localMailBinary(), cfg.operatorMailCity()
	return func(ctx context.Context, n lateNotice) error {
		return sendMail(ctx, bin, city, n.To, n.Key, n.Subject, n.Body, n.Wake)
	}
}

// parseLateLineReaders reads "session=reader,session=reader"; "*" names the
// reader of every other session.
func parseLateLineReaders(raw string) (map[string]string, error) {
	readers := map[string]string{"*": lateLineReader}
	for _, pair := range strings.Split(raw, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		session, reader, ok := strings.Cut(pair, "=")
		session, reader = strings.TrimSpace(session), strings.TrimSpace(reader)
		if !ok || session == "" || reader == "" || strings.HasPrefix(reader, "-") || strings.ContainsAny(session+reader, " \t\n=") {
			return nil, fmt.Errorf("SLACK_COMPANY_LATE_LINE_READERS: invalid entry %q (want session=reader)", pair)
		}
		readers[session] = reader
	}
	return readers, nil
}

// lateLine reports a person's line that somebody has to hear about.
func lateLine(r *IngressReceipt, td TargetDelivery, now time.Time) bool {
	if isPeerKind(td.Kind) || td.Session == "" {
		return false
	}
	return td.Status == companyTargetFailed ||
		(td.Status == companyTargetPending && now.Sub(r.ReceivedAt) >= companyLateLineAge)
}

// tellAboutLateLines runs after a delivery pass committed its results. Mail
// and Slack can be slow, so they do not hold up the pass; the receipt records
// what went out, and a mail that failed is sent again with the next pass.
func (g *companyGateway) tellAboutLateLines(r *IngressReceipt) {
	now := g.now().UTC()
	warn := false
	var due []TargetDelivery
	for _, td := range r.Targets {
		if !lateLine(r, td, now) {
			continue
		}
		warn = true
		// A line that waits behind an older one is told about with that one.
		if td.Detail != companyDetailBehindOlderLine && !slices.Contains(r.LateNoticed, td.Session) {
			due = append(due, td)
		}
	}
	if len(due) == 0 && warn == r.LateWarned {
		return
	}
	id := receiptID(r.Origin)
	if _, busy := g.lateNotices.LoadOrStore(id, true); busy {
		return
	}
	snapshot := *r
	g.deliverWG.Add(1)
	go func() {
		defer g.deliverWG.Done()
		defer g.lateNotices.Delete(id)
		var told []string
		for _, td := range due {
			if g.mailLateLine(g.lateTarget(&snapshot, td), now) {
				told = append(told, td.Session)
			}
		}
		marked := warn != snapshot.LateWarned && g.markLateLine(&snapshot, warn)
		if len(told) == 0 && !marked {
			return
		}
		if err := g.commitReceipt(&snapshot, func(cur *IngressReceipt) {
			for _, session := range told {
				if !slices.Contains(cur.LateNoticed, session) {
					cur.LateNoticed = append(cur.LateNoticed, session)
				}
			}
			if marked {
				cur.LateWarned = warn
			}
		}); err != nil {
			log.Printf("company: record a late line's notice receipt=%s: %v", id, err)
		}
	}()
}

// markLateLine puts the warning sign on a line, or takes it off again.
func (g *companyGateway) markLateLine(r *IngressReceipt, warn bool) bool {
	token, ok := g.ackActorToken(r)
	if !ok || token == "" || !g.hasReactHook() {
		return false
	}
	method := "reactions.add"
	if !warn {
		method = "reactions.remove"
	}
	return g.react(token, method, r.Origin.ChannelID, r.Origin.TS, ackEmojiWarning) != ackUnchanged
}

// lateLineFacts is what a notice says about a line.
type lateLineFacts struct {
	id string // names the line in the mail's key
	// sessions holds the identifiers of the session, the one to write to first.
	sessions            []string
	otherCity           bool // the session cannot be mailed from here
	channel, ts, thread string
	detail              string // what gc said last
	newer               int    // lines that wait behind it
	stopped             bool   // the adapter is done with it
	unknown, inPane     bool
	again               string // the command that posts it again
}

// lateTarget gathers the facts about one target of a company line.
func (g *companyGateway) lateTarget(r *IngressReceipt, td TargetDelivery) lateLineFacts {
	f := lateLineFacts{
		id: r.ID, sessions: []string{td.Session}, otherCity: td.City != "" && td.City != g.cfg.cityName,
		channel: r.Origin.ChannelID, ts: r.Origin.TS, thread: r.ThreadRootTS,
		detail: td.Detail, newer: g.newerLinesHeld(r, td),
		stopped: td.Status == companyTargetFailed, inPane: td.MayBeInPane,
		unknown: strings.HasPrefix(td.Detail, companyDetailUnknownPrefix) || td.postUnanswered(),
	}
	if f.stopped {
		f.again = fmt.Sprintf("gc slack company-redrive --receipt %s --target %s --include-failed", r.ID, td.Session)
	}
	return f
}

// mailLateLine sends the two mails about one line and reports whether somebody
// is told: the reader who is woken, or the session itself when no other reader
// is named for it.
func (g *companyGateway) mailLateLine(f lateLineFacts, now time.Time) bool {
	if g == nil || g.sendLateNotice == nil {
		return false
	}
	session, reader := f.sessions[0], ""
	for _, name := range append(slices.Clone(f.sessions), "*") {
		if reader = g.cfg.companyLateLineReaders[name]; reader != "" {
			break
		}
	}
	if reader == "" {
		reader = lateLineReader
	}
	own := slices.Contains(f.sessions, reader) // its own pane is not woken
	n := lateNotice{To: session, Key: "slack-late:" + f.id + ":" + session,
		Subject: "Slack line has not reached " + session, Body: f.body(now)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*operatorMailNotifyTimeout)
	defer cancel()
	told := false
	if !f.otherCity {
		err := g.sendLateNotice(ctx, n)
		if err != nil {
			log.Printf("company: late line, mail to its session failed line=%s session=%s: %v", f.id, session, err)
		}
		told = own && err == nil
	}
	if own {
		return told
	}
	n.To, n.Wake = reader, true
	if err := g.sendLateNotice(ctx, n); err != nil {
		log.Printf("company: late line, mail to %s failed line=%s session=%s: %v", reader, f.id, session, err)
		return false
	}
	log.Printf("company: late line, told %s line=%s session=%s", reader, f.id, session)
	return true
}

func (f lateLineFacts) body(now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "A person's Slack line for the session %s is not known to have reached it.\n\n", f.sessions[0])
	if written, ok := ingestionPublishTime(f.ts); ok {
		fmt.Fprintf(&b, "Written: %s, %s ago\n", written.Format(time.RFC3339), ageInWords(now.Sub(written)))
	}
	fmt.Fprintf(&b, "Channel: %s\nMessage: %s\n", f.channel, f.ts)
	if f.thread != "" && f.thread != f.ts {
		fmt.Fprintf(&b, "Thread: %s\n", f.thread)
	}
	fmt.Fprintf(&b, "Last answer: %s\n\n", f.detail)
	switch {
	case f.stopped && f.unknown:
		b.WriteString("Nobody can say whether it landed, so it is not posted again. It holds no newer line back.")
	case f.stopped:
		b.WriteString("It is not posted again.")
	case f.inPane:
		b.WriteString("Its text may stand in the session's input line without its Enter, so it is not posted again. It holds no newer line back.")
	case f.unknown:
		b.WriteString("Nobody can say yet whether it landed. The adapter looks for it in the session, and posts it again only when it is certainly not there.")
	default:
		b.WriteString("The adapter goes on posting it until it lands.")
	}
	if f.newer > 0 {
		fmt.Fprintf(&b, " Newer lines that wait behind it: %d.", f.newer)
	}
	fmt.Fprintf(&b, "\n\nLook at the session (gc session peek %s) and read the line in Slack before you act on it.\n", f.sessions[0])
	if f.again != "" {
		fmt.Fprintf(&b, "To post it again: %s\n", f.again)
	}
	return b.String()
}

// newerLinesHeld counts the lines that wait behind this one.
func (g *companyGateway) newerLinesHeld(r *IngressReceipt, td TargetDelivery) int {
	if td.Status != companyTargetPending || td.MayBeInPane {
		return 0
	}
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	n := 0
	for _, l := range g.held[heldLineSession(td)] {
		if olderLine(r.Origin, l.origin) {
			n++
		}
	}
	return n
}
