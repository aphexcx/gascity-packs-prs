package main

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// Remembered threads (gp-y1sa).
//
// WHY: while live delivery is down the probe is the only road in, and its
// thread listing finds a thread by its parent's latest_reply on the history
// page it reads: the newest page above a point 24 hours back, often much less
// on a busy channel. A reply written during an outage under an older parent
// was never read, and nothing said so. A city lost a founder's answers in
// older threads this way during a three-day outage.
//
// What this file does:
//
//   - Remembers each thread a session took part in — one a session posted in
//     through /publish or /publish-file, one a human reply was noted live or
//     replayed in, and on start the own-thread registry's threads of the last
//     livenessRememberedThreadTTL — with a cursor: every reply at or below it
//     was delivered, seen live, or is not for gc. Kept on its channel in the
//     state file, capped at livenessMaxRememberedThreads across the adapter;
//     a thread that is owed a read outlasts the cap until it is read.
//   - Owed: a probe that covers a gap — a watchdog probe in a confirmed stall,
//     a socket reconnect, the startup probe — and live delivery's return after
//     a stall mark every remembered thread owed one read. A quiet watchdog
//     probe (nothing missed, no alarm) marks nothing: a quiet day costs no
//     read. Retry probes read what is owed until nothing is.
//   - Reads: at most livenessMaxRememberedReads owed threads a probe, across
//     every channel, the least recently read first (a thread whose read did
//     not finish keeps its place at the front). A thread the listing or the
//     pending set already reads this probe is read once, from the lower of its
//     own start and the cursor; one whose parent is on the page read with
//     nothing past its cursor is read through at no cost. A read is one
//     conversations.replies call from the cursor; its replies join the
//     probe's missed set and the backfill delivers them once, in order.
//   - Live replies: one in a thread that is not owed moves its cursor (live
//     delivery works); one in an owed thread does not — the read skips it by
//     its origin and moves past it. A session's own post never moves a
//     cursor: it proves outbound works, not inbound (gp-34qs).
//   - An owed thread has an end (gp-34qs): a read that fails — or a pick on a
//     channel whose history read fails — goes to the back of the queue, and
//     after livenessMaxRememberedReadFailures failed reads in a row the thread
//     stops being owed, is named once in the notice and the dead letter, and
//     its cursor moves to that probe's start. A gap mark that lands while a
//     probe is in flight stands: the probe's settle clears no debt then.
//   - The notice: a probe that leaves replies unread says so in one alert
//     naming the channels and the stretches of time — a remembered thread's
//     replies below the backfill window's floor (the window, or the bound
//     holding a thread past it), an owed thread the cap forgets, a channel's
//     history between the last known delivery and the floor — and the thread
//     losses go to the inbound dead letter. The stall alarm and the recovery
//     line name, in words, the replies no probe can recover
//     (livenessUnrecoverableReplies).

// livenessRememberedThread is one thread a session took part in.
type livenessRememberedThread struct {
	ParentTS string `json:"parent_ts"`
	// Cursor: every reply at or below it was delivered, seen live, or is not
	// for gc.
	Cursor string `json:"cursor"`
	// ActiveAt is the last message in the thread either way; the thread is
	// forgotten livenessRememberedThreadTTL after it, once nothing is owed.
	ActiveAt time.Time `json:"active_at"`
	// ReadAt is the last read that went through (or failed): the least
	// recently read owed thread is read first.
	ReadAt time.Time `json:"read_at,omitempty"`
	// Owed says a gap may have left replies above the cursor unread.
	Owed bool `json:"owed,omitempty"`
	// Failures counts the failed reads in a row since the last one that went
	// through; at livenessMaxRememberedReadFailures the debt ends (gp-34qs).
	Failures int `json:"failures,omitempty"`
}

// rememberedProbe carries one channel's remembered-thread inputs into
// probeChannel and what it learned back to the settle and the notice.
type rememberedProbe struct {
	// inputs
	picks    map[string]bool // owed parents this probe reads on the remembered path
	lastLive string          // the last live event's ts, "" for none
	readTo   string          // the ts the channel's history was last read to, "" for unknown
	// outputs
	freeThrough []string            // parents read through at no cost
	failed      []rememberedFailure // remembered-path reads that failed, the channel's skipped picks included
	lost        []rememberedLoss    // replies below the floor no read can replay
	history     string              // the unread channel stretch, rendered, "" for none
}

// rememberedFailure is one remembered-path read that failed, and why.
type rememberedFailure struct {
	parent, why string
}

// rememberedLoss is one remembered thread's replies the backfill window's
// floor left unread: (from, to], count of them seen.
type rememberedLoss struct {
	parent, from, to string
	count            int
}

// livenessUnrecoverableReplies names, in words, the replies no probe can
// recover; the stall alarm and the recovery line say it.
func livenessUnrecoverableReplies() string {
	return fmt.Sprintf("replies in threads no session took part in under parents beyond its reach (the newest page of channel history of the last %d hours), nor replies in threads idle longer than %d days",
		int(livenessThreadScanWindow/time.Hour), int(livenessRememberedThreadTTL/(24*time.Hour)))
}

// slackTSClock renders a Slack ts as an RFC 3339 time for the operator, the
// ts itself when it does not parse.
func slackTSClock(ts string) string {
	if t, ok := ingestionPublishTime(ts); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return ts
}

// rememberedIndex finds parentTS in a channel's remembered threads (sorted by
// parent ts).
func rememberedIndex(list []livenessRememberedThread, parentTS string) (int, bool) {
	return slices.BinarySearchFunc(list, parentTS, func(e livenessRememberedThread, ts string) int {
		return compareSlackTS(e.ParentTS, ts)
	})
}

// rememberThreadLocked notes that a session took part in the thread rooted at
// parentTS in a watched channel: at is the message's ts ("" for none),
// newCursor the cursor a thread not yet remembered starts at, and advance
// says the message proves live delivery reached it (a live reply; never a
// session's own post, which proves only that outbound works), so a thread
// that is not owed moves its cursor up to it.
// A channel not watched is left alone: a remembered thread is read only on a
// watched channel. Caller holds l.mu.
func (l *inboundLiveness) rememberThreadLocked(channel, parentTS, at, newCursor string, advance bool, activeAt time.Time) {
	ch := l.channels[channel]
	if ch == nil || parentTS == "" || newCursor == "" {
		return
	}
	i, found := rememberedIndex(ch.Remembered, parentTS)
	if found {
		e := &ch.Remembered[i]
		if activeAt.After(e.ActiveAt) {
			e.ActiveAt = activeAt
		}
		if advance && !e.Owed && at != "" && compareSlackTS(at, e.Cursor) > 0 {
			e.Cursor = at
		}
		l.stateDirty = true
		return
	}
	ch.Remembered = slices.Insert(ch.Remembered, i, livenessRememberedThread{ParentTS: parentTS, Cursor: newCursor, ActiveAt: activeAt})
	l.stateDirty = true
	l.capRememberedLocked()
}

// rememberedCursorFromLocked is the cursor a thread joined at ts starts at
// when the join is not a read: the earlier of ts and the last live event, so
// a thread first joined during an outage is read from where live delivery
// was last known to work. Caller holds l.mu.
func (l *inboundLiveness) rememberedCursorFromLocked(ts string) string {
	if l.lastInboundAt.IsZero() {
		return ts
	}
	if live := slackTSFromTime(l.lastInboundAt); ts == "" || compareSlackTS(live, ts) < 0 {
		return live
	}
	return ts
}

// rememberPublished notes a session's delivered post into the thread rooted
// at rootTS (the post's own ts for a top-level post): ts is the post's ts, or
// "" for a file post, which has none. The post never moves a remembered
// thread's cursor: Slack accepting it says nothing of inbound, and a reply
// written in a gap before it would sit below the cursor, never read (the
// Fable read of round 1, gp-34qs). Nil-safe.
func (l *inboundLiveness) rememberPublished(channel, rootTS, ts string) {
	if l == nil || channel == "" || rootTS == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if ts == "" {
		ts = slackTSFromTime(now)
	}
	l.rememberThreadLocked(channel, rootTS, ts, l.rememberedCursorFromLocked(ts), false, now)
}

// seedRememberedThreads takes, on start, the own-thread registry's threads a
// session posted in within livenessRememberedThreadTTL on a watched channel:
// a thread not yet remembered starts at the start of this process (or the
// last live event before it), so the first outage after the upgrade reads
// it. Caller is the constructor.
func (l *inboundLiveness) seedRememberedThreads(reg *ownThreadRegistry) {
	if reg == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	since := l.startedAt.Add(-livenessRememberedThreadTTL)
	cursor := l.rememberedCursorFromLocked(slackTSFromTime(l.startedAt))
	n := 0
	for _, rec := range reg.recentRoots(since) {
		ch := l.channels[rec.ChannelID]
		if ch == nil {
			continue
		}
		if _, found := rememberedIndex(ch.Remembered, rec.RootTS); found {
			continue
		}
		l.rememberThreadLocked(rec.ChannelID, rec.RootTS, "", cursor, false, rec.UpdatedAt)
		n++
	}
	if n > 0 {
		log.Printf("inbound liveness: remembered %d thread(s) a session posted in, from the own-thread registry", n)
	}
}

// capRememberedLocked forgets the least recently active remembered threads
// past livenessMaxRememberedThreads (the thread just joined is the most
// recently active, so it stays). One owed a read waits for it, and the settle
// of that read calls here again: only a read knows whether the thread holds an
// unread reply (gp-57rt3). Past livenessHardMaxRememberedThreads it goes unread,
// named in the next probe's notice and the dead letter. Caller holds l.mu.
func (l *inboundLiveness) capRememberedLocked() {
	total := 0
	for _, ch := range l.channels {
		total += len(ch.Remembered)
	}
	for ; total > livenessMaxRememberedThreads; total-- {
		vc, vi := "", -1
		var v livenessRememberedThread
		for id, ch := range l.channels {
			for i, e := range ch.Remembered {
				if vi >= 0 {
					switch {
					case !e.ActiveAt.Equal(v.ActiveAt):
						if e.ActiveAt.After(v.ActiveAt) {
							continue
						}
					case id != vc:
						if id > vc {
							continue
						}
					case compareSlackTS(e.ParentTS, v.ParentTS) > 0:
						continue
					}
				}
				vc, vi, v = id, i, e
			}
		}
		if vi < 0 || v.Owed && total <= livenessHardMaxRememberedThreads {
			return
		}
		ch := l.channels[vc]
		ch.Remembered = slices.Delete(ch.Remembered, vi, vi+1)
		l.stateDirty = true
		if !v.Owed {
			continue
		}
		log.Printf("inbound liveness: channel=%s thread %s forgotten by the limit of %d threads while owed a read — nobody read it after %s", vc, v.ParentTS, livenessHardMaxRememberedThreads, v.Cursor)
		l.pendingNotices = append(l.pendingNotices, fmt.Sprintf("<#%s> thread %s: forgotten by the limit of %d threads while owed a read; nobody looked whether it has replies after %s",
			vc, v.ParentTS, livenessHardMaxRememberedThreads, slackTSClock(v.Cursor)))
		l.pendingLosses = append(l.pendingLosses, livenessRetiredHold{channel: vc, threadTS: v.ParentTS, cursor: v.Cursor,
			reason: fmt.Sprintf("inbound liveness: a remembered thread was forgotten by the limit of %d threads while owed a read — nobody looked whether it has replies after %s: read the thread from Slack and re-post what is new by hand", livenessHardMaxRememberedThreads, v.Cursor)})
	}
}

// expireRememberedLocked forgets the threads idle past
// livenessRememberedThreadTTL that owe nothing; an owed one waits for its
// read, or for the failed reads that end its debt. Caller holds l.mu.
func (l *inboundLiveness) expireRememberedLocked(now time.Time) {
	cutoff := now.Add(-livenessRememberedThreadTTL)
	for _, ch := range l.channels {
		kept := ch.Remembered[:0]
		for _, e := range ch.Remembered {
			if !e.Owed && e.ActiveAt.Before(cutoff) {
				l.stateDirty = true
				continue
			}
			kept = append(kept, e)
		}
		clear(ch.Remembered[len(kept):])
		ch.Remembered = kept
	}
}

// markRememberedOwedLocked marks every remembered thread owed one read: a gap
// in live delivery may have left replies above its cursor unread. It moves
// owedGen, so a probe in flight, whose reads may not cover this gap, clears
// no debt when it settles (gp-34qs). Caller holds l.mu.
func (l *inboundLiveness) markRememberedOwedLocked() {
	l.owedGen++
	for _, ch := range l.channels {
		for i := range ch.Remembered {
			if !ch.Remembered[i].Owed {
				ch.Remembered[i].Owed = true
				l.stateDirty = true
			}
		}
	}
}

// rememberedOwedLocked counts the owed remembered threads. Caller holds l.mu.
func (l *inboundLiveness) rememberedOwedLocked() int {
	n := 0
	for _, ch := range l.channels {
		for _, e := range ch.Remembered {
			if e.Owed {
				n++
			}
		}
	}
	return n
}

// pickRememberedReadsLocked chooses this probe's remembered-path reads: at
// most livenessMaxRememberedReads owed threads across every channel, the least
// recently read first (then by channel and parent, for a stable order). A
// thread the pending set or a listing hold reads this probe anyway is left to
// that read. Caller holds l.mu.
func (l *inboundLiveness) pickRememberedReadsLocked() map[string]map[string]bool {
	type cand struct {
		channel string
		e       livenessRememberedThread
	}
	var cands []cand
	for id, ch := range l.channels {
		owned := map[string]bool{}
		for _, p := range ch.PendingThreads {
			owned[p.ParentTS] = true
		}
		for _, held := range ch.PendingMessages {
			if held.Listing && held.Msg.ThreadTS != "" {
				owned[held.Msg.ThreadTS] = true
			}
		}
		for _, e := range ch.Remembered {
			if e.Owed && !owned[e.ParentTS] {
				cands = append(cands, cand{channel: id, e: e})
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if !a.e.ReadAt.Equal(b.e.ReadAt) {
			return a.e.ReadAt.Before(b.e.ReadAt)
		}
		if a.channel != b.channel {
			return a.channel < b.channel
		}
		return compareSlackTS(a.e.ParentTS, b.e.ParentTS) < 0
	})
	out := map[string]map[string]bool{}
	for i, c := range cands {
		if i == livenessMaxRememberedReads {
			break
		}
		if out[c.channel] == nil {
			out[c.channel] = map[string]bool{}
		}
		out[c.channel][c.e.ParentTS] = true
	}
	return out
}

// threadReadCursor walks one thread read's fetched replies, oldest first: the
// cursor moves past each that was known, not dispatchable, or delivered this
// pass (or seen live), up to the first undelivered one. drained says none was
// left undelivered. Caller holds l.mu.
func (l *inboundLiveness) threadReadCursor(r threadRead, missed []missedMessage, now time.Time) (string, bool) {
	wasMissed := map[string]bool{}
	for _, m := range missed {
		if m.channel == r.channel && m.msg.ThreadTS == r.threadTS {
			wasMissed[m.msg.TS] = true
		}
	}
	cursor := r.oldest
	for _, ts := range r.fetched { // oldest first
		if wasMissed[ts] {
			e, ok := l.origins[originKey(r.channel, ts)]
			if !ok || e.source == inboundOriginUnknown || now.Sub(e.at) > livenessOriginTTL {
				return cursor, false
			}
		}
		cursor = ts
	}
	return cursor, true
}

// settleRemembered runs after the backfill with this probe's thread reads: a
// remembered thread's cursor moves past what a read starting at or below it
// (or any read, while the thread owes nothing) delivered or knew; a read that
// went through clears the debt and stamps ReadAt; a read that did not keeps
// the thread owed at the front of the queue. A thread read through at no cost
// clears its debt; a failed remembered-path read goes to the back, and the
// livenessMaxRememberedReadFailures-th in a row ends the debt: the thread is
// named once (the notice and the dead letter) and its cursor moves to
// probeAt, the probe's start. gen is owedGen as the probe took it: when a gap
// mark moved it since, no debt is cleared or ended (gp-34qs).
func (l *inboundLiveness) settleRemembered(reads []threadRead, missed []missedMessage, incomplete map[string]bool, rps map[string]*rememberedProbe, gen uint64, probeAt string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	settled := l.owedGen == gen
	for _, r := range reads {
		ch := l.channels[r.channel]
		if ch == nil {
			continue
		}
		i, found := rememberedIndex(ch.Remembered, r.threadTS)
		if !found {
			continue
		}
		e := &ch.Remembered[i]
		if e.Failures != 0 {
			e.Failures = 0 // the read went through: the thread is readable
			l.stateDirty = true
		}
		covers := compareSlackTS(r.oldest, e.Cursor) <= 0
		cursor, drained := l.threadReadCursor(r, missed, now)
		if (covers || !e.Owed) && compareSlackTS(cursor, e.Cursor) > 0 {
			e.Cursor = cursor
			l.stateDirty = true
		}
		if settled && covers && drained && r.complete && !incomplete[r.channel] {
			e.Owed = false
			e.ReadAt = now
			l.stateDirty = true
		}
	}
	for _, channel := range slices.Sorted(maps.Keys(rps)) {
		rp := rps[channel]
		ch := l.channels[channel]
		if ch == nil {
			continue
		}
		for _, p := range rp.freeThrough {
			if i, found := rememberedIndex(ch.Remembered, p); found && settled {
				ch.Remembered[i].Owed = false
				ch.Remembered[i].ReadAt = now
				ch.Remembered[i].Failures = 0
				l.stateDirty = true
			}
		}
		for _, f := range rp.failed {
			i, found := rememberedIndex(ch.Remembered, f.parent)
			if !found {
				continue
			}
			e := &ch.Remembered[i]
			e.ReadAt = now
			e.Failures++
			l.stateDirty = true
			if !settled || !e.Owed || e.Failures < livenessMaxRememberedReadFailures {
				continue
			}
			to := probeAt
			if compareSlackTS(to, e.Cursor) < 0 {
				to = e.Cursor
			}
			log.Printf("inbound liveness: channel=%s remembered thread %s: its read failed %d times in a row (the last: %s) — no longer owed; its replies after %s are unread, named in the notice", channel, e.ParentTS, e.Failures, f.why, e.Cursor)
			l.pendingNotices = append(l.pendingNotices, fmt.Sprintf("<#%s> thread %s: its read failed %d times in a row (the last: %s); its replies from %s to %s are unread",
				channel, e.ParentTS, e.Failures, f.why, slackTSClock(e.Cursor), slackTSClock(to)))
			l.pendingLosses = append(l.pendingLosses, livenessRetiredHold{channel: channel, threadTS: e.ParentTS, cursor: e.Cursor,
				reason: fmt.Sprintf("inbound liveness: a remembered thread's read failed %d times in a row (the last: %s) — its replies between %s and %s were never read: read the thread from Slack and re-post them by hand", e.Failures, f.why, e.Cursor, to)})
			e.Owed = false
			e.Failures = 0
			e.Cursor = to
		}
	}
	l.capRememberedLocked()
}

// handOverPendingThreadLocked gives a pending thread whose parent left the
// thread scan window back to its remembered entry, when it has one: the
// remembered read reaches a thread at any age, so the parent leaving the
// window no longer means it is never read again. The entry takes the lower
// cursor and owes a read. Reports whether it did. Caller holds l.mu.
func (l *inboundLiveness) handOverPendingThreadLocked(channel string, p livenessPendingThread) bool {
	ch := l.channels[channel]
	i, found := rememberedIndex(ch.Remembered, p.ParentTS)
	if !found {
		return false
	}
	e := &ch.Remembered[i]
	if compareSlackTS(p.Oldest, e.Cursor) < 0 {
		e.Cursor = p.Oldest
	}
	e.Owed = true
	l.stateDirty = true
	log.Printf("inbound liveness: channel=%s pending thread %s left the thread scan window (%s); a session took part in it, so its remembered entry reads it from %s", channel, p.ParentTS, livenessThreadScanWindow, e.Cursor)
	return true
}

// flushNotices says, in one alert, what this probe and the forgetting since
// the last one left unread, and dead-letters the thread losses. Nothing is
// said when nothing was left.
func (l *inboundLiveness) flushNotices(reason string, rps map[string]*rememberedProbe, order []string) {
	l.mu.Lock()
	lines := l.pendingNotices
	losses := l.pendingLosses
	l.pendingNotices, l.pendingLosses = nil, nil
	window := l.cfg.backfillMaxWindow
	l.mu.Unlock()
	for _, channel := range order {
		rp := rps[channel]
		if rp == nil {
			continue
		}
		for _, lost := range rp.lost {
			noun := "replies"
			if lost.count == 1 {
				noun = "reply"
			}
			lines = append(lines, fmt.Sprintf("<#%s> thread %s: replies from %s to %s are older than the backfill window (%s) and were not replayed (%d %s)",
				channel, lost.parent, slackTSClock(lost.from), slackTSClock(lost.to), window, lost.count, noun))
			losses = append(losses, livenessRetiredHold{channel: channel, threadTS: lost.parent, cursor: lost.from,
				reason: fmt.Sprintf("inbound liveness: a remembered thread's replies between %s and %s are older than the backfill window (%s) — %d never delivered to gc and no longer replayed: read the thread from Slack and re-post them by hand", lost.from, lost.to, window, lost.count)})
		}
		if rp.history != "" {
			lines = append(lines, rp.history)
		}
	}
	if len(lines) == 0 {
		l.deadLetterRetiredHolds(losses)
		return
	}
	text := fmt.Sprintf(":warning: gc-slack-adapter: the inbound liveness probe could not read everything a gap in live delivery left (%s). Read these by hand:\n• %s", reason, strings.Join(lines, "\n• "))
	log.Printf("inbound liveness: %s", strings.ReplaceAll(text, "\n", " "))
	if l.alert != nil {
		go l.postAlert(text)
	}
	l.deadLetterRetiredHolds(losses)
}

// recentRoots copies the records updated at or after since. Nil-safe.
func (r *ownThreadRegistry) recentRoots(since time.Time) []ownThreadRecord {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []ownThreadRecord
	for _, rec := range r.entries {
		if !rec.UpdatedAt.Before(since) {
			out = append(out, *rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ChannelID != out[j].ChannelID {
			return out[i].ChannelID < out[j].ChannelID
		}
		return compareSlackTS(out[i].RootTS, out[j].RootTS) < 0
	})
	return out
}
