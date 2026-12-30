package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// A person's line that no turn has read five minutes after it came in (tellAge),
// or that ended without landing, is told about once (gp-57rt3, gp-stu6i): by mail to a
// second reader, who is woken. A line the pane did not take is mailed to the
// session itself too, without a wake. One that gc typed is not: it stands in the
// session's queue, or the next conversation gets it. A line told about while it
// was still tried is told about once more if it ends without landing. The line
// carries a warning sign in Slack until it lands, unless it stands in the queue
// of a live conversation. Nobody is told while a conversation on its way out has
// the line: that one reads it, or the next one gets it. A company bot's line is told
// about in one case only, and gets no sign: it ended because it may stand in the
// part of a prompt hook's output that the session was not given (gp-df84w).

const (
	// lateLineReader is the reader of a session without one of its own.
	lateLineReader = "mayor"
	// companyUnreadAge is the age from which an unread line is told about: turns
	// of a minute or two are common, and a person waits no longer than this.
	companyUnreadAge = 5 * time.Minute
	// companyTypedGrace is the time a line has to show in the transcript after
	// gc typed it, whatever its age.
	companyTypedGrace = time.Minute
	// lateFollowerGrace lets the mail about an older line, which names how
	// many wait behind it, go out before a waiting line gets its own.
	lateFollowerGrace = 2 * time.Minute
	// companyLateNoticeMaxAge ends the tries to send a notice.
	companyLateNoticeMaxAge = 24 * time.Hour

	lateToldBehind  = "behind" // the mail about an older line counted it
	lateToldWaiting = "waiting"
	lateToldEnded   = "ended"
)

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

// tellAge is the age from which a line is told about. What became of a post with
// no known end is settled at companyLateLineAge: one mail then says how it ended.
// A line behind an older one waits for that one's mail.
func (td TargetDelivery) tellAge() time.Duration {
	if td.Detail == companyDetailBehindOlderLine || (td.postUnanswered() && !td.typed() && td.RefusedAt.IsZero()) {
		return companyLateLineAge
	}
	return companyUnreadAge
}

// lateTargets returns the targets somebody has to be told about now. late says
// whether any person's line on the receipt is late, told about or not.
func lateTargets(r *IngressReceipt, now time.Time) (due []TargetDelivery, late bool) {
	age := now.Sub(r.ReceivedAt)
	for _, td := range r.Targets {
		ended := td.Status == companyTargetFailed
		bot := isPeerKind(td.Kind)
		if (bot && !(ended && td.BehindCut)) || td.Session == "" || (!ended && (td.Status != companyTargetPending || age < td.tellAge())) {
			continue
		}
		if !ended && td.Detail == companyDetailLeaving {
			continue
		}
		if td.typed() && now.Sub(td.TypedAt) < companyTypedGrace { // the next look tells more
			late = late || r.LateWarned
			continue
		}
		late = late || (!bot && !(td.typed() && td.AtSession))
		told, behind := r.LateNoticed[r.targetName(td)], td.Detail == companyDetailBehindOlderLine
		if told == lateToldEnded || (told == lateToldWaiting && !ended) {
			continue
		}
		if behind && !ended && (told == lateToldBehind || age < companyLateLineAge+lateFollowerGrace) {
			continue
		}
		due = append(due, td)
	}
	return due, late
}

// owesNotice reports a receipt with a mail or a warning sign left to do.
func (g *companyGateway) owesNotice(r *IngressReceipt, now time.Time) bool {
	due, late := lateTargets(r, now)
	return (len(due) > 0 && g.sendLateNotice != nil) || (late != r.LateWarned && g.signToken(r) != "")
}

// tellAboutLateLines follows a recorded change of a receipt. Mail and Slack
// can be slow, so they do not hold up the delivery. The receipt records what
// went out; what did not is tried again with the next pass, or by the sweep
// when the receipt is done.
func (g *companyGateway) tellAboutLateLines(r *IngressReceipt) {
	if !g.owesNotice(r, g.now()) {
		return
	}
	origin, id := r.Origin, receiptID(r.Origin)
	if _, busy := g.lateNotices.LoadOrStore(id, true); busy {
		return
	}
	g.deliverWG.Add(1)
	go func() {
		defer g.deliverWG.Done()
		defer g.lateNotices.Delete(id)
		// The line can land or end while the mail is under way. One more
		// round then sets the sign right.
		for i := 0; i < 2 && g.tellOnce(origin); i++ {
		}
	}()
}

// tellOnce does what one receipt owes and records it. It reports whether the
// receipt still owes something that it did not owe before.
func (g *companyGateway) tellOnce(origin ReceiptOrigin) (again bool) {
	store := g.store()
	if store == nil {
		return false
	}
	r, err := store.Get(origin)
	if err != nil || r == nil {
		return false
	}
	now := g.now().UTC()
	due, late := lateTargets(r, now)
	signed := late != r.LateWarned && g.signLateLine(r, late)
	told := map[string]string{}
	for _, td := range due {
		f := g.lateTarget(r, td)
		if !g.mailLateLine(f, now) {
			continue
		}
		name := r.targetName(td)
		if told[name] = lateToldWaiting; f.stopped {
			told[name] = lateToldEnded
		}
		for _, follower := range f.behind {
			g.noteBehind(follower, td)
		}
	}
	if !signed && len(told) == 0 {
		return false
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		if cur.LateNoticed == nil {
			cur.LateNoticed = map[string]string{}
		}
		for session, what := range told {
			if cur.LateNoticed[session] != lateToldEnded {
				cur.LateNoticed[session] = what
			}
		}
		if signed {
			cur.LateWarned = late
		}
		cur.NoticeDue = g.owesNotice(cur, now)
	}); err != nil {
		log.Printf("company: record a late line's notice receipt=%s: %v", r.ID, err)
		return false
	}
	return r.NoticeDue && len(told) == len(due)
}

// noteBehind records that the mail about an older line counted this one.
func (g *companyGateway) noteBehind(origin ReceiptOrigin, td TargetDelivery) {
	r, err := g.store().Get(origin)
	if err != nil || r == nil {
		return
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		if cur.LateNoticed == nil {
			cur.LateNoticed = map[string]string{}
		}
		if session := cur.targetName(td); cur.LateNoticed[session] == "" {
			cur.LateNoticed[session] = lateToldBehind
		}
	}); err != nil {
		log.Printf("company: record a waiting line's notice receipt=%s: %v", r.ID, err)
	}
}

// signToken is the token that sets signs on a receipt's message, or "".
func (g *companyGateway) signToken(r *IngressReceipt) string {
	token, ok := g.ackActorToken(r)
	if !ok || !g.hasReactHook() {
		return ""
	}
	return token
}

// signLateLine puts the warning sign on a line, or takes it off again.
func (g *companyGateway) signLateLine(r *IngressReceipt, warn bool) bool {
	token := g.signToken(r)
	if token == "" {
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
	id     string // names the line in the mail's key
	target string // and the target, where its session's name does not (targetName)
	// sessions holds the identifiers of the session, the one to write to first.
	sessions            []string
	otherCity           bool // the session cannot be mailed from here
	channel, ts, thread string
	detail              string          // what gc said last
	behind              []ReceiptOrigin // the lines that wait behind it
	stopped             bool            // the adapter is done with it
	untilRestart        bool            // its next start tries once more
	unknown, inPane     bool
	typed, atSession    bool   // see TargetDelivery.TypedAt and AtSession
	lookOnly            bool   // see mentionOnlyTarget.lookOnly
	behindCut           bool   // see TargetDelivery.BehindCut
	bot                 bool   // a company bot wrote it
	again               string // the command that posts it again
	// also are the other lines that are open for the session, and forAll says that this mail is
	// the one about all of them (tellSession).
	also   []ReceiptOrigin
	forAll bool
}

// lateTarget gathers the facts about one target of a company line.
func (g *companyGateway) lateTarget(r *IngressReceipt, td TargetDelivery) lateLineFacts {
	f := lateLineFacts{
		id: r.ID, target: r.targetName(td), sessions: []string{td.Session}, otherCity: td.City != "" && td.City != g.cfg.cityName,
		channel: r.Origin.ChannelID, ts: r.Origin.TS, thread: r.ThreadRootTS,
		detail: td.Detail, behind: g.linesBehind(r, td),
		stopped: td.Status == companyTargetFailed, inPane: td.MayBeInPane,
		unknown:   strings.HasPrefix(td.Detail, companyDetailUnknownPrefix) || td.lookedFor(),
		behindCut: td.BehindCut, bot: isPeerKind(td.Kind),
		typed: td.typed(), atSession: td.AtSession,
	}
	if f.stopped {
		target := td.Session
		if r.sharesName(td) {
			target = g.inCity(td)
		}
		f.again = fmt.Sprintf("gc slack company-redrive --receipt %s --target %s --include-failed", r.ID, target)
	}
	return f
}

// mailLateLine sends the mails about one line and reports whether somebody
// is told: the reader, who is woken, or the session itself when no other
// reader is named for it. The session's mail follows the reader's, so a reader
// who cannot be mailed does not fill the session's mailbox. About a line that gc
// typed there is one mail only.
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
	own := !f.otherCity && slices.Contains(f.sessions, reader) // its own pane is not woken
	n := lateNotice{To: reader, Wake: true, Key: "slack-late:" + f.id + ":" + cmp.Or(f.target, session),
		Subject: "Slack line has not reached " + session, Body: f.body(now)}
	if f.typed {
		n.Subject = "Slack line is not read yet by " + session
	}
	if f.stopped {
		n.Key += ":ended"
	}
	send := func(n lateNotice) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*operatorMailNotifyTimeout)
		defer cancel()
		if err := g.sendLateNotice(ctx, n); err != nil {
			log.Printf("company: late line, mail to %s failed line=%s session=%s: %v", n.To, f.id, session, err)
			return false
		}
		log.Printf("company: late line, told %s line=%s session=%s wake=%t", n.To, f.id, session, n.Wake)
		return true
	}
	if !own && !send(n) {
		return false
	}
	if n.To, n.Wake = session, false; own {
		return send(n)
	}
	if !f.otherCity && !f.typed {
		send(n) // once: the reader knows
	}
	return true
}

func (f lateLineFacts) body(now time.Time) string {
	var b strings.Builder
	whose := "A person's"
	if f.bot {
		whose = "A company bot's"
	}
	if f.typed {
		fmt.Fprintf(&b, "%s Slack line for the session %s was not read by any of its turns yet.\n\n", whose, f.sessions[0])
	} else {
		fmt.Fprintf(&b, "%s Slack line for the session %s is not known to have reached it.\n\n", whose, f.sessions[0])
	}
	if written, ok := ingestionPublishTime(f.ts); ok {
		fmt.Fprintf(&b, "Written: %s, %s ago\n", written.Format(time.RFC3339), ageInWords(now.Sub(written)))
	}
	fmt.Fprintf(&b, "Channel: %s\nMessage: %s\n", f.channel, f.ts)
	if f.thread != "" && f.thread != f.ts {
		fmt.Fprintf(&b, "Thread: %s\n", f.thread)
	}
	fmt.Fprintf(&b, "Last answer: %s\n\n", f.detail)
	switch {
	case f.lookOnly && !f.stopped:
		b.WriteString("It went out before the adapter's last start, or before its sender changed the line. The adapter looks for it in the session for a day, and does not post it again. It holds no newer line back.")
	case f.typed && f.detail == companyDetailToolCall:
		b.WriteString("The session is at work. It gets the line when the tool call that runs now ends.")
	case f.typed && f.detail == companyDetailQueued:
		b.WriteString("It stands in gc's own queue for the session. gc gives it to the session when a turn ends. When gc misses that, the adapter posts it, before newer lines.")
	case f.typed && f.atSession && f.detail == companyDetailSilent:
		b.WriteString("gc typed it into a live session, whose transcript has no entry since. Nobody can see there whether the line was read. The session's next conversation gets it, before newer lines.")
	case f.typed && f.atSession:
		b.WriteString("It waits in the input queue of the live session, behind the turn that runs now. The session reads it when that turn ends. If the session ends first, the next one gets it, before newer lines.")
	case f.typed:
		b.WriteString("gc typed it, and no live session is known to have it. The next one gets it, before newer lines.")
	case f.stopped && f.unknown:
		b.WriteString("Nobody can say whether it landed, so it is not posted again. It holds no newer line back.")
	case f.stopped && f.untilRestart:
		b.WriteString("It is not posted again before the adapter's next start.")
	case f.stopped:
		b.WriteString("It is not posted again.")
	case f.inPane:
		b.WriteString("Its text may stand in the session's input line without its Enter, so it is not posted again. It holds no newer line back.")
	case f.unknown:
		b.WriteString("Nobody can say yet whether it landed. The adapter looks for it in the session, and posts it again only when it finds it nowhere.")
	default:
		b.WriteString("The adapter goes on posting it until it lands.")
	}
	if f.behindCut {
		b.WriteString(" A copy may stand in the output of a prompt hook that Claude Code shortened, in the part the session was not given.")
	}
	if len(f.behind) > 0 {
		fmt.Fprintf(&b, " Newer lines that wait behind it: %d.", len(f.behind))
	}
	if f.forAll {
		b.WriteString(" This is the one mail about the session while this lasts, also for lines that come later. After a day a line is set aside, and keeps its warning sign.")
	}
	for i, line := range f.also {
		if i == 0 {
			b.WriteString("\n\nThese lines are open for the session too:")
		}
		if i == seatCauseMailLines {
			fmt.Fprintf(&b, "\nand %d more", len(f.also)-i)
			break
		}
		fmt.Fprintf(&b, "\nchannel %s, message %s", line.ChannelID, line.TS)
	}
	fmt.Fprintf(&b, "\n\nLook at the session (gc session peek %s) and read the line in Slack before you act on it.\n", f.sessions[0])
	if f.again != "" {
		fmt.Fprintf(&b, "To post it again: %s\n", f.again)
	}
	return b.String()
}

// linesBehind returns the lines that wait behind this one.
func (g *companyGateway) linesBehind(r *IngressReceipt, td TargetDelivery) (behind []ReceiptOrigin) {
	if td.Status != companyTargetPending || td.MayBeInPane {
		return nil
	}
	g.heldMu.Lock()
	defer g.heldMu.Unlock()
	for _, l := range g.held[heldLineSession(td)] {
		if olderLine(r.Origin, l.origin) {
			behind = append(behind, l.origin)
		}
	}
	return behind
}
