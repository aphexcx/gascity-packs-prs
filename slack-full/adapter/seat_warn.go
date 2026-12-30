package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

// seat_warn.go: how somebody hears about a line that names a seat and is late, or that
// nobody gets (gp-h9smd).
//
// Each such line has its sign in Slack. A wait that comes from outside the line, such as a
// silent gc, holds many lines at once. It has one mail while it lasts, whatever number of
// lines there are, and that mail names those it holds. A wait of one line alone has a mail
// of its own, and so has a copy that is set aside, unless nobody meant the seat or a person
// ended it.

// seatCause is what a line waits for when nobody can tell.
type seatCause string

// sessionLate begins the cause that lines of one session do not reach it, and sessionLooked
// the one of copies that are only looked for: those say nothing about the session of today.
const (
	sessionLate   = "lines do not reach "
	sessionLooked = "copies of before are looked for in "
)

func (c seatCause) ofSession() bool {
	return strings.HasPrefix(string(c), sessionLate) || strings.HasPrefix(string(c), sessionLooked)
}

const (
	causeGC    seatCause = "gc"      // gc does not answer
	causeSlack seatCause = "slack"   // the line cannot be read again from Slack
	causeList  seatCause = "list"    // a list of registrations is not loaded
	causeApps  seatCause = "apps"    // nobody said which seats' apps are in a group conversation
	causeStore seatCause = "records" // the adapter's own records cannot be read or written
)

var seatCauseWords = map[seatCause]string{
	causeGC:    "gc does not say whose a name is, or who reads a room",
	causeSlack: "a line cannot be read again from Slack",
	causeList:  "a list of registrations is not loaded",
	causeApps:  "nobody has said yet which seats' apps are in a group conversation",
	causeStore: "the adapter's records cannot be read or written",
}

// seatCauses holds the lines that wait now, by what they wait for.
type seatCauses struct {
	mu   sync.Mutex
	open map[seatCause]*seatCauseOpen
}

type seatCauseOpen struct {
	lines         map[string]seatHeldLine // by the line's id and the place in it
	told, telling bool
}

type seatHeldLine struct {
	channel, ts string
	since       time.Time
	open        string
}

func (c *seatCauses) key(line, place string) string { return line + "|" + place }

// hold notes that a line waits for cause, and for no other one any more. told says that
// somebody was told about this cause for the line already, by an earlier run.
func (c *seatCauses) hold(key string, cause seatCause, line seatHeldLine, told bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(func(k string) bool { return k == key }, cause)
	if cause == "" {
		return
	}
	if c.open == nil {
		c.open = map[seatCause]*seatCauseOpen{}
	}
	at := c.open[cause]
	if at == nil {
		at = &seatCauseOpen{lines: map[string]seatHeldLine{}}
		c.open[cause] = at
	}
	at.lines[key] = line
	at.told = at.told || told
}

// dropLocked takes lines off every cause but one. A cause that holds none any more is over.
func (c *seatCauses) dropLocked(gone func(key string) bool, but seatCause) {
	for cause, at := range c.open {
		if cause == but {
			continue
		}
		for key := range at.lines {
			if gone(key) {
				delete(at.lines, key)
			}
		}
		if len(at.lines) == 0 {
			delete(c.open, cause)
		}
	}
}

func (c *seatCauses) release(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(func(k string) bool { return k == key }, "")
}

// releaseLine takes a line off that has no keeper any more.
func (c *seatCauses) releaseLine(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(func(k string) bool { return strings.HasPrefix(k, line+"|") }, "")
}

// about gives the cause that somebody was told about for a line: the one that it waits for now
// when that had its mail, by whichever line, and else the one of before. The record names no
// other: a mail about one cause says nothing about the next.
func (c *seatCauses) about(key string, now, before seatCause) seatCause {
	if c.told(key) {
		return now
	}
	return before
}

// told reports a line whose cause had its mail.
func (c *seatCauses) told(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, at := range c.open {
		if _, held := at.lines[key]; held && at.told {
			return true
		}
	}
	return false
}

// waiting lists the lines that wait for cause, one entry for each whatever number of its
// words and copies wait, the oldest first. ready is false when somebody knows already, is
// being told, or cannot be told.
func (c *seatCauses) waiting(cause seatCause) (at *seatCauseOpen, order []seatHeldLine, ready bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if at = c.open[cause]; at == nil || at.told || at.telling {
		return at, nil, false
	}
	lines := map[string]seatHeldLine{}
	for key, line := range at.lines {
		id, _, _ := strings.Cut(key, "|")
		if was, there := lines[id]; !there || line.open < was.open {
			lines[id] = line
		}
	}
	for _, line := range lines {
		order = append(order, line)
	}
	slices.SortFunc(order, func(a, b seatHeldLine) int {
		return cmp.Or(compareSlackTS(a.ts, b.ts), cmp.Compare(a.channel, b.channel))
	})
	at.telling = true
	return at, order, true
}

const seatCauseMailLines = 50

// tellCause sends the one mail about a cause, unless it went out already. It names every
// line that waits now, also those whose time has not come. It reports whether somebody knows.
func (g *companyGateway) tellCause(cause seatCause) bool {
	if g.sendLateNotice == nil {
		return false
	}
	at, order, ready := g.causes.waiting(cause)
	if !ready {
		return at != nil && g.causes.isTold(at)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d Slack line(s) that name a seat wait, and their text goes to no seat meanwhile: %s.\n\n", len(order), seatCauseWords[cause])
	b.WriteString(namedLines(order))
	b.WriteString("\nThe adapter goes on asking, and each line goes out when it has its answer. A line that is late has a warning sign in Slack. After a day it is set aside, with the sign. " +
		"This is the one mail about it while it lasts, also for lines that come later.\n\n" +
		"gc slack seat-copies lists what waits, and gc slack seat-copies --set-aside what was given up.\n")
	err := g.mailReader(lateNotice{Key: "slack-seats:" + string(cause) + ":" + order[0].channel + ":" + order[0].ts,
		Subject: "Slack lines for seats wait: " + seatCauseWords[cause], Body: b.String()})
	g.causes.mu.Lock()
	defer g.causes.mu.Unlock()
	at.telling, at.told = false, err == nil
	return err == nil
}

func (c *seatCauses) isTold(at *seatCauseOpen) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return at.told
}

// mailReader sends a notice that is about no one session to the reader of all lines.
func (g *companyGateway) mailReader(n lateNotice) error {
	n.To, n.Wake = cmp.Or(g.cfg.companyLateLineReaders["*"], lateLineReader), true
	ctx, cancel := context.WithTimeout(context.Background(), 2*operatorMailNotifyTimeout)
	defer cancel()
	err := g.sendLateNotice(ctx, n)
	if err != nil {
		log.Printf("named seat: mail %s to %s failed: %v", n.Key, n.To, err)
	} else {
		log.Printf("named seat: told %s, mail %s", n.To, n.Key)
	}
	return err
}

// placeAsked is where a line has its sign for the words that are asked. A copy has its own
// under the session's id.
const placeAsked = "asked"

// seatWait is a wait of a line: of its open words, or of one copy.
type seatWait struct {
	place    string
	sessions []string  // whose copy waits, by what gc calls the session now
	told     bool      // somebody was told already
	before   seatCause // about this
	limit    time.Duration
	cause    seatCause // "" for a wait of this line alone
	open     string
	unknown  bool // nobody knows whether the line reached the session all the same
}

// late is the one function by which a waiting line gets its warning: the sign when the wait
// is longer than its limit, and a mail. It reports whether somebody was told.
func (l *seatLine) late(w seatWait) (told bool) {
	key := l.g.causes.key(receiptID(l.origin), w.place)
	l.mu.Lock()
	since := l.since
	l.mu.Unlock()
	l.g.causes.hold(key, w.cause, seatHeldLine{channel: l.origin.ChannelID, ts: l.origin.TS, since: since, open: w.open}, w.told && w.before == w.cause)
	now := mentionOnlyNow()
	if now.Sub(since) < w.limit {
		return w.told
	}
	markMentionOnlyMiss(l.cfg, l.origin.ChannelID, l.origin.TS, w.place)
	switch {
	case w.told:
		return true
	case w.cause != "":
		return l.g.tellCause(w.cause)
	case len(w.sessions) == 0:
		return l.g.mailWord(l.facts(nil, w.open, false), now)
	}
	return l.g.mailLateLine(l.facts(w.sessions, w.open, w.unknown), now)
}

// tellSession tells about a copy that gc puts nowhere, that the session does not read, or of
// which nobody knows whether it landed. It is the session's matter and not the line's, so
// there is one mail while lines of the session are late. It names every line that is open for
// it. Only a text that may stand in the input line has a mail of its own: that one is never
// posted again. The line is held for that cause at every step, and the record says which one
// it was told about: so the cause lasts over a restart, and as long as a line is late.
func (l *seatLine) tellSession(session string, f lateLineFacts, told bool) (knows bool) {
	now := mentionOnlyNow()
	if l.g.sendLateNotice == nil || f.inPane {
		return told || l.g.mailLateLine(f, now)
	}
	cause := seatCause(sessionLate + session)
	if f.lookOnly {
		cause = seatCause(sessionLooked + session)
	}
	row := l.row(session)
	if row == nil {
		return told
	}
	key, before := l.g.causes.key(receiptID(l.origin), session), row.Cause
	defer func() {
		if about := l.g.causes.about(key, cause, before); about != before {
			l.write(func(cur *IngressReceipt) {
				if row := cur.seatRow(session); row != nil {
					row.Cause = about
				}
			})
		}
	}()
	l.mu.Lock()
	since := l.since
	l.mu.Unlock()
	l.g.causes.hold(key, cause, seatHeldLine{channel: l.origin.ChannelID, ts: l.origin.TS, since: since, open: f.detail}, told && before == cause)
	if told {
		return true
	}
	at, _, ready := l.g.causes.waiting(cause)
	if !ready {
		return at != nil && l.g.causes.isTold(at)
	}
	f.also, f.forAll = l.g.openFor(session, l.origin), true
	knows = l.g.mailLateLine(f, now)
	l.g.causes.mu.Lock()
	at.telling, at.told = false, knows
	l.g.causes.mu.Unlock()
	return knows
}

// tellOverAtStart tells about lines that a start set aside, because they were older than a
// day by then.
//
// unsigned are the ones that somebody was told about while they were on their way, and that
// have no sign yet: they get it, and no second mail.
func (g *companyGateway) tellOverAtStart(over, unsigned []seatHeldLine) {
	if len(over)+len(unsigned) == 0 {
		return
	}
	slices.SortFunc(over, func(a, b seatHeldLine) int {
		return cmp.Or(compareSlackTS(a.ts, b.ts), cmp.Compare(a.channel, b.channel))
	})
	dispatchInflightWG.Add(1)
	go func() { // the start waits neither for Slack nor for gc
		defer dispatchInflightWG.Done()
		for _, line := range slices.Concat(over, unsigned) {
			markMentionOnlyMiss(g.cfg, line.channel, line.ts, placeAsked)
		}
		if g.sendLateNotice == nil || len(over) == 0 {
			return
		}
		n := lateNotice{Key: "slack-seats:a-day:" + over[0].channel + ":" + over[0].ts, Subject: "Slack lines for seats were set aside: older than a day at the adapter's start",
			Body: fmt.Sprintf("%d Slack line(s) that name a seat were still open when the adapter started, and older than a day. They are set aside and not posted.\n\n", len(over)) + namedLines(over) +
				"\nIf a seat still needs one of them, send it to the seat yourself. gc slack seat-copies --set-aside lists them.\n"}
		for try := 1; g.mailReader(n) != nil && try < mentionOnlyMailTries && mentionOnlySleep(g.cfg, time.Minute); try++ {
		}
	}()
}

// namedLines lists lines for a mail, fifty at most.
func namedLines(lines []seatHeldLine) string {
	var b strings.Builder
	for i, line := range lines {
		if i == seatCauseMailLines {
			fmt.Fprintf(&b, "and %d more\n", len(lines)-i)
			break
		}
		fmt.Fprintf(&b, "channel %s, message %s, since %s: %s\n", line.channel, line.ts, line.since.UTC().Format(time.RFC3339), line.open)
	}
	return b.String()
}

// waitOver ends a wait without a word to anybody: its sign goes, and it holds no cause open.
func (l *seatLine) waitOver(place string) {
	l.g.causes.release(l.g.causes.key(receiptID(l.origin), place))
	if mentionOnlyFailures.recovered(l.origin.ChannelID, l.origin.TS, place) {
		clearMentionOnlyDispatchFailure(l.cfg.slackBotToken, l.origin.ChannelID, l.origin.TS)
	}
}

func (l *seatLine) facts(sessions []string, detail string, unknown bool) lateLineFacts {
	id := l.origin.ChannelID + ":" + l.origin.TS
	return lateLineFacts{id: id, sessions: sessions, channel: l.origin.ChannelID, ts: l.origin.TS, thread: l.thread, detail: detail, unknown: unknown}
}

// seatEnd is a word or a copy that was set aside.
type seatEnd struct {
	place    string // where the line keeps its sign for it
	held     string // where the wait before the end stands (seatWait.place)
	sessions []string
	why      string
	detail   string
	unknown  bool
}

// tellEnd tells about an end: the sign, and a mail. An end that nobody has to hear of has
// neither. One that came by a cause that had its mail has the sign alone: the mail said so.
func (l *seatLine) tellEnd(e seatEnd) {
	known := e.why == seatWhyADay && l.g.causes.told(l.g.causes.key(receiptID(l.origin), e.held))
	if e.why == seatWhyNotMeant || e.why == seatWhyPerson || e.why == seatWhyHandedOver {
		l.waitOver(e.place)
		return
	}
	f := l.facts(e.sessions, e.detail, e.unknown)
	if f.stopped = true; len(e.sessions) == 0 {
		f.id += ":" + e.place // each word of a line has its own mail
	}
	l.g.tellEnded(l.cfg, e.place, f, known)
}

// tellEnded gives a line that a road stopped working on its sign and its mail, whichever road
// it is. known says that somebody was told already. A mail that fails is tried again beside.
func (g *companyGateway) tellEnded(cfg config, place string, f lateLineFacts, known bool) {
	markMentionOnlyMiss(cfg, f.channel, f.ts, place)
	send := func() bool {
		if len(f.sessions) == 0 {
			return g.mailWord(f, mentionOnlyNow())
		}
		return g.mailLateLine(f, mentionOnlyNow())
	}
	if known || g == nil || g.sendLateNotice == nil || send() {
		return
	}
	dispatchInflightWG.Add(1)
	go func() {
		defer dispatchInflightWG.Done()
		for try := 1; try < mentionOnlyMailTries && mentionOnlySleep(cfg, time.Minute); try++ {
			if send() {
				return
			}
		}
		log.Printf("named seat: chan=%s ts=%s nobody was told that it ended: %s", f.channel, f.ts, f.detail)
	}()
}

// mailWord tells about a word of a line for which there is no session to name.
func (g *companyGateway) mailWord(f lateLineFacts, now time.Time) bool {
	if g == nil || g.sendLateNotice == nil {
		return false
	}
	n := lateNotice{Key: "slack-late:" + f.id, Subject: "A Slack line names a seat that nobody could place"}
	var b strings.Builder
	b.WriteString("A person's Slack line has a word that names a seat, and no seat got the line for it")
	if f.stopped {
		n.Key += ":ended"
		b.WriteString(".\n\n")
	} else {
		b.WriteString(" yet.\n\n")
	}
	if written, ok := ingestionPublishTime(f.ts); ok {
		fmt.Fprintf(&b, "Written: %s, %s ago\n", written.Format(time.RFC3339), ageInWords(now.Sub(written)))
	}
	fmt.Fprintf(&b, "Channel: %s\nMessage: %s\n", f.channel, f.ts)
	if f.thread != "" && f.thread != f.ts {
		fmt.Fprintf(&b, "Thread: %s\n", f.thread)
	}
	fmt.Fprintf(&b, "Last answer: %s\n\n", f.detail)
	if f.stopped {
		b.WriteString("The adapter has stopped asking. If a seat needs the line, send it to the seat yourself.\n")
	} else {
		b.WriteString("The adapter goes on asking, for a day.\n")
	}
	n.Body = b.String()
	return g.mailReader(n) == nil
}
