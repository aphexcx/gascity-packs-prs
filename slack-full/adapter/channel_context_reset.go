package main

import (
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// channel_context_reset.go — the channel path's context record follows the
// contexts of the sessions that receive it, as the company record does
// (company_context_reset.go). gc keeps a session's id across a handoff, a
// `gc session reset`, a compaction and a /clear while the session's context
// is replaced, so a record kept per audience told a fresh context it already
// had lines, a thread's earlier replies and its parent, that it never saw.
//
// Two records stay apart. cfg.deliveredIDs is the de-duplication record (a
// message already delivered to the channel audience is not delivered again)
// and is never cleared here. channelContextTracker.lines is the record the
// thread-context preamble collapses against; it is cleared, with the
// audience's thread-context cursor, its once-per-channel reply how-to and its
// once-per-thread parent lines, whenever a session that receives the
// audience's deliveries shows a new context.
//
// The audience's sessions come from gc: for the channel audience, the
// sessions gc named in the last delivery receipt for the channel; for a
// handle, the session its alias names. Before a preamble renders, each
// session's context marks are read (readSessionContextMarks); the record is
// kept only while every session is in the context it was made under. No known
// session or a failed read quotes.

// channelContextParentsMax bounds the once-per-thread parent marks.
const channelContextParentsMax = 4096

// channelContextTracker holds the channel path's context record. A nil
// tracker is the pre-change behaviour (bare test configs).
type channelContextTracker struct {
	read func(session string) (companySessionContextRead, error)
	now  func() time.Time

	mu        sync.Mutex
	sessions  map[string]*channelSessionContext
	audiences map[string]*channelAudienceContext
	seq       uint64

	// lines is the collapse record, keyed (target, channel) like
	// deliveredIDs.
	lines *deliveredIDs
	// parents marks the threads whose parent line an audience was shown
	// this run, keyed target|channel|thread.
	parents map[string]bool
	threads *threadContextCache
	help    *oncePerChannel
}

// channelSessionContext is one session's context as last read.
type channelSessionContext struct {
	canonical string
	mark      string
	pct       int
	hasPct    bool
	token     uint64
}

// channelAudienceContext is one audience's (target, channel) state.
type channelAudienceContext struct {
	// sessions receive the audience's deliveries (sorted).
	sessions []string
	// fp names the contexts its record was made under; "" means none yet.
	fp string
}

// channelContextView is what one render counted against.
type channelContextView struct {
	ok      bool
	target  string
	channel string
	fp      string
}

func newChannelContextTracker(read func(string) (companySessionContextRead, error), threads *threadContextCache, help *oncePerChannel) *channelContextTracker {
	return &channelContextTracker{
		read:      read,
		now:       time.Now,
		sessions:  make(map[string]*channelSessionContext),
		audiences: make(map[string]*channelAudienceContext),
		lines:     newDeliveredIDs(),
		parents:   make(map[string]bool),
		threads:   threads,
		help:      help,
	}
}

func channelAudienceKey(target, channel string) string { return target + "|" + channel }

// observe reads the contexts of the audience's sessions before a render and
// drops the audience's record when any of them is new: first seen this run,
// a new session_key or epoch, a pending reset, a fall in context_pct, or
// dropped by the context-reset verb. aliasSession, when set, is the one
// session a handle's audience reaches. The view is not ok (quote everything,
// ignore the thread cursor) when no session is known or a read fails.
func (t *channelContextTracker) observe(target, channel, aliasSession string) channelContextView {
	view := channelContextView{target: target, channel: channel}
	if t == nil || channel == "" {
		return view
	}
	key := channelAudienceKey(target, channel)
	var sessions []string
	if aliasSession != "" {
		sessions = []string{aliasSession}
	} else if target == "" {
		t.mu.Lock()
		if aud := t.audiences[key]; aud != nil {
			sessions = append(sessions, aud.sessions...)
		}
		t.mu.Unlock()
	}
	if len(sessions) == 0 {
		return view
	}
	reads := make([]companySessionContextRead, len(sessions))
	var wg sync.WaitGroup
	errs := make([]error, len(sessions))
	for i, sid := range sessions {
		wg.Add(1)
		go func(i int, sid string) {
			defer wg.Done()
			reads[i], errs[i] = t.read(sid)
		}(i, sid)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			log.Printf("channel context: marks unreadable session=%s chan=%s (quoting in full): %v", sessions[i], channel, err)
			return view
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	parts := make([]string, 0, len(sessions))
	for i, sid := range sessions {
		rd := reads[i]
		mark := rd.mark()
		st := t.sessions[sid]
		cause := ""
		switch {
		case st == nil:
			cause = "first sight"
		case st.mark != mark:
			cause = "new context"
		case rd.ResetPending:
			cause = "reset pending"
		case st.hasPct && rd.ContextPct != nil && *rd.ContextPct < st.pct:
			cause = "context shrank"
		}
		if cause != "" {
			t.seq++
			st = &channelSessionContext{token: t.seq}
			t.sessions[sid] = st
			if cause != "first sight" {
				log.Printf("channel context: context reset session=%s cause=%s", sid, cause)
			}
		}
		st.canonical, st.mark = rd.ID, mark
		if rd.ContextPct != nil {
			st.pct, st.hasPct = *rd.ContextPct, true
		}
		parts = append(parts, sid+"#"+strconv.FormatUint(st.token, 36))
	}
	fp := strings.Join(parts, ",")
	aud := t.audiences[key]
	if aud == nil {
		aud = &channelAudienceContext{}
		t.audiences[key] = aud
	}
	if aud.fp != fp {
		t.forgetAudienceLocked(target, channel)
		aud.fp = fp
	}
	view.ok, view.fp = true, fp
	return view
}

// forgetAudienceLocked empties one audience's record and re-arms its
// once-per-run lines. t.mu is held.
func (t *channelContextTracker) forgetAudienceLocked(target, channel string) {
	t.lines.forgetKey(target, channel)
	t.threads.forgetAudience(target, channel)
	if target == "" {
		t.help.unmark(channel)
	}
	prefix := channelAudienceKey(target, channel) + "|"
	for k := range t.parents {
		if strings.HasPrefix(k, prefix) {
			delete(t.parents, k)
		}
	}
}

// sinceTS is the audience's thread cursor for a view: priors at or before it
// were shown already. A view that is not ok has none.
func (t *channelContextTracker) sinceTS(cfg config, view channelContextView, threadTS string) string {
	if t == nil {
		return cfg.threadContextCache.lastDeliveredFor(view.target, view.channel, threadTS)
	}
	if !view.ok {
		return ""
	}
	return cfg.threadContextCache.lastDeliveredFor(view.target, view.channel, threadTS)
}

// delivered reports whether the audience had ts under the view's contexts.
func (t *channelContextTracker) delivered(cfg config, view channelContextView, ts string) bool {
	if t == nil {
		return cfg.deliveredIDs.seen(view.target, view.channel, ts)
	}
	return view.ok && t.lines.seen(view.target, view.channel, ts)
}

// parentShown reports whether the audience was shown the thread's parent
// line under the view's contexts this run.
func (t *channelContextTracker) parentShown(view channelContextView, threadTS string) bool {
	if t == nil || !view.ok || threadTS == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.parents[channelAudienceKey(view.target, view.channel)+"|"+threadTS]
}

// settle runs after a delivery the view rendered: it learns the sessions gc
// named in the receipt (for the channel audience) and records tss, and the
// thread's parent line when the delivery showed it, only while the audience's
// record is still the one the view counted against. A change of sessions
// changes the fingerprint, so the next render starts a new record.
func (t *channelContextTracker) settle(view channelContextView, receiptSessions []string, parentThread string, tss ...string) {
	if t == nil || view.channel == "" {
		return
	}
	key := channelAudienceKey(view.target, view.channel)
	t.mu.Lock()
	defer t.mu.Unlock()
	aud := t.audiences[key]
	if view.ok && aud != nil && aud.fp == view.fp {
		t.lines.record(view.target, view.channel, tss...)
		if parentThread != "" {
			if len(t.parents) >= channelContextParentsMax {
				// Re-arm every parent line rather than grow without
				// bound: a bound reached only re-prints parents.
				t.parents = make(map[string]bool)
			}
			t.parents[key+"|"+parentThread] = true
		}
	}
	if view.target != "" || len(receiptSessions) == 0 {
		return
	}
	learned := append([]string(nil), receiptSessions...)
	sort.Strings(learned)
	if aud == nil {
		aud = &channelAudienceContext{}
		t.audiences[key] = aud
	}
	aud.sessions = learned
}

// recordOwnPost counts a post a session wrote into a channel as delivered to
// the channel audience when that session is the audience's one session and
// the audience's record is live: the session wrote it in its current
// context. A post whose session is unknown, or a channel several sessions
// share, stays quoted.
func (t *channelContextTracker) recordOwnPost(session, channel, ts string) {
	if t == nil || session == "" || channel == "" || ts == "" {
		return
	}
	key := channelAudienceKey("", channel)
	t.mu.Lock()
	defer t.mu.Unlock()
	aud := t.audiences[key]
	// Only where the session is the audience's one session: another session
	// bound to the channel never got the post.
	if aud == nil || aud.fp == "" || len(aud.sessions) != 1 {
		return
	}
	sid := aud.sessions[0]
	if st := t.sessions[sid]; sid == session || (st != nil && st.canonical == session) {
		t.lines.record("", channel, ts)
	}
}

// dropSession serves `gc slack context-reset` for the channel path: the
// session's context is forgotten, so every audience it receives starts a new
// record at its next render. Returns how many sessions matched.
func (t *channelContextTracker) dropSession(session string) int {
	if t == nil || session == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for sid, st := range t.sessions {
		if sid == session || st.canonical == session {
			delete(t.sessions, sid)
			n++
		}
	}
	if n > 0 {
		log.Printf("channel context: context reset session=%s cause=context-reset verb", session)
	}
	return n
}

// threadRootQuoted reports whether a preamble over replies quotes the thread's
// root: it is present with text, before the current message, and not counted
// as delivered (the root bypasses the thread cursor).
func threadRootQuoted(replies []slackThreadMessage, threadTS, currentTS string, delivered func(string) bool) bool {
	for _, m := range replies {
		if m.TS != threadTS {
			continue
		}
		if strings.TrimSpace(m.Text) == "" || (currentTS != "" && m.TS >= currentTS) {
			return false
		}
		return delivered == nil || !delivered(m.TS)
	}
	return false
}

// parentQuotedThread is threadTS when shown is set.
func parentQuotedThread(threadTS string, shown bool) string {
	if shown {
		return threadTS
	}
	return ""
}

// ctxParentThread is the thread whose parent line a delivery showed, in the
// quote or in the anchor; "" when it showed none.
func ctxParentThread(threadTS string, quoted, anchored bool) string {
	return parentQuotedThread(threadTS, quoted || anchored)
}

// shownTSs is what a delivery showed its audience: the message and, when the
// preamble quoted it, the thread's root (the root bypasses the thread cursor,
// so without this a root quoted after a reset would be quoted on every reply).
func shownTSs(ts, quotedRoot string) []string {
	if quotedRoot == "" || quotedRoot == ts {
		return []string{ts}
	}
	return []string{ts, quotedRoot}
}

// rootQuoteKept reports whether composed still carries the first quoted line
// of preamble, which is the thread's root when the preamble quotes it: the
// reminder budget's fit keeps a newest suffix, so the root is the first quote
// line it drops. A line counts when it is the root's line whole, or the
// root's head with the fit's truncation marker (a clipped root was shown).
func rootQuoteKept(composed, preamble string) bool {
	i := strings.Index(preamble, " earlier message")
	if i < 0 {
		return false
	}
	rest := preamble[i:]
	j := strings.Index(rest, "):\n")
	if j < 0 {
		return false
	}
	root, _, _ := strings.Cut(rest[j+3:], "\n")
	if root == "" {
		return false
	}
	for _, l := range strings.Split(composed, "\n") {
		if l == root {
			return true
		}
		if head, clipped := strings.CutSuffix(l, contextTruncationMarker); clipped && head != "" && strings.HasPrefix(root, head) {
			return true
		}
	}
	return false
}
