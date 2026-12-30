package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// A post can end without anyone knowing whether the line landed: gc gave no
// answer, named no result, or ran into its own time limit. gc goes on with a
// post its caller gave up on, so a second one often puts the line into the
// session twice (gp-57rt3). Such a line is looked for first: in gc's queue, in
// the session's input line and in its transcript. Found in the transcript, it
// is delivered. In none of them after gc's own limit, it is posted again. When
// neither can be shown it is not posted again, and ten minutes after it came in
// it ends as unknown.

const (
	// companyPostAnswerWait bounds the wait for gc's answer to a post.
	companyPostAnswerWait = time.Minute
	// companyPostSettled is the age of a post from which an idle session would
	// have it: gc's own limit for one session message, and half a minute. gc
	// can paste later still when other messages to a busy session stand before
	// it, up to 30 seconds each, so a busy session proves nothing before
	// companyBusySettled.
	companyPostSettled = companyAsyncResultTimeout + 30*time.Second
	companyBusySettled = 2 * companyAsyncResultTimeout
	// companyLateLineAge is how long after it came in a person's line that has
	// not landed is late.
	companyLateLineAge = 10 * time.Minute

	// companyRefusedSettled is the same after gc named the end of a post: it is
	// done with it, and the transcript needs a moment.
	companyRefusedSettled = 30 * time.Second

	// companyTurnEndGrace: of 88 turns that ended with lines in the queue, five
	// took more than five seconds to write the first of them.
	companyTurnEndGrace = time.Minute

	companyFirstLook = 5 * time.Second
	companyNextLook  = 30 * time.Second
	companyLateLook  = 5 * time.Minute // from companyLateLineAge on
	// companyLookTimeout is long because gc is slow just when posts end
	// without an answer: one page took it a minute under load.
	companyLookTimeout = 90 * time.Second
	// companyLookSlack covers an entry stamped shortly before the post.
	companyLookSlack = 30 * time.Second

	companyDetailUnknownPrefix = "unknown: "
)

// postUnanswered reports a target whose last post has no known end, and no
// request of gc's to ask about.
func (td TargetDelivery) postUnanswered() bool {
	return td.Status == companyTargetPending && !td.PostedAt.IsZero() && (td.RequestID == "" || !td.RetryAt.IsZero())
}

// endUnknown records that nobody can say how the last post ended.
func (td *TargetDelivery) endUnknown(detail string, now time.Time) {
	td.Status, td.Detail, td.RetryAt = companyTargetPending, detail, now.Add(companyFirstLook)
}

// endRefused records a post after which gc did not say that it pasted the line.
// A person's line is posted again until it lands: at once when nothing can be
// there, that is when the refusal is a known one and no earlier post of the
// line had an unknown end, whose paste may be what stands in the way. In every
// other case it is looked for first. Any other line keeps the sweep's pace and
// the cap on attempts.
func (td *TargetDelivery) endRefused(detail string, known bool, now time.Time) postDisposition {
	td.Status, td.Detail, td.RetryAt = companyTargetPending, detail, time.Time{}
	if isPeerKind(td.Kind) {
		td.PostedAt = time.Time{}
		return postRefused
	}
	if td.FirstPostAt.IsZero() && td.Attempts > td.Refusals+1 {
		td.Unsure = true // an older adapter posted it before and did not record how that ended
	}
	pace := td.refusalPace()
	td.Refusals++
	if known && !td.Unsure {
		td.PostedAt, td.RetryAt = time.Time{}, now.Add(pace)
		return postRefused
	}
	td.RefusedAt, td.RetryAt = now, now.Add(companyRefusedSettled)
	return postUnknown
}

// refusalPace is the wait before the next try of a line that was refused now.
func (td TargetDelivery) refusalPace() time.Duration {
	return companyPersonRetryPace[min(td.Refusals, len(companyPersonRetryPace)-1)]
}

// refusedForADay reports a person's line that gc has refused until it was a day
// old. One that is posted for the first time later than that, or again by an
// operator, has at least companyLateLineAge of tries.
func (td TargetDelivery) refusedForADay(r *IngressReceipt, now time.Time) bool {
	return td.Refusals > 0 && !isPeerKind(td.Kind) &&
		now.Sub(r.ReceivedAt) >= companyLateNoticeMaxAge && now.Sub(td.FirstPostAt) >= companyLateLineAge
}

// endRefusedLine gives up a line that is certainly not in the session, unless an
// earlier copy may stand behind a cut (finishTargets).
func (g *companyGateway) endRefusedLine(r *IngressReceipt, td *TargetDelivery) {
	log.Printf("company: gave up on a line that gc refused for a day receipt=%s session=%s refusals=%d detail=%q", r.ID, td.Session, td.Refusals, td.Detail)
	td.Status, td.RetryAt = companyTargetFailed, time.Time{}
	g.deliveryFailures.Add(1)
}

// settleTimes says from when on an idle and a busy session would have a post
// that landed.
func settleTimes(postedAt, refusedAt time.Time) (idle, busy time.Time) {
	if !refusedAt.IsZero() {
		at := refusedAt.Add(companyRefusedSettled)
		return at, at
	}
	return postedAt.Add(companyPostSettled), postedAt.Add(companyBusySettled)
}

// lateLookAt plans the next look for a line that is late: after companyLateLook,
// or as soon as a look can show more than the one at began, which came too
// early for an idle or a busy session.
func lateLookAt(began, now, idle, busy time.Time) time.Time {
	next := now.Add(companyLateLook)
	for _, settled := range []time.Time{busy, idle} {
		if began.Before(settled) && settled.Before(next) {
			next = settled
		}
	}
	return next
}

// adoptOlderRecord marks a post that an adapter which recorded no post times
// left unanswered.
func (td *TargetDelivery) adoptOlderRecord() {
	if td.FirstPostAt.IsZero() && td.PostedAt.IsZero() && td.RequestID == "" && td.RetryAt.IsZero() && td.Attempts > td.Refusals &&
		(strings.HasPrefix(td.Detail, "POST: ") || strings.HasPrefix(td.Detail, "5") || strings.HasPrefix(td.Detail, "408")) {
		td.PostedAt = td.UpdatedAt
	}
}

// triesBegan notes the time of the first post, or of the first try that could have
// been one. After earlier tries nobody knows it, and the line's own time stands in.
func (td *TargetDelivery) triesBegan(r *IngressReceipt, now time.Time, earlier int) {
	if !td.FirstPostAt.IsZero() {
		return
	}
	td.FirstPostAt = now
	if written, ok := ingestionPublishTime(r.Origin.TS); ok && earlier > 0 {
		td.FirstPostAt = written
	}
}

// persistPost puts a post on record before it is made, so that a crash leaves
// an unknown end and not a line that looks untried. It reports false when the
// record already holds a final result.
func (g *companyGateway) persistPost(r *IngressReceipt, key string, td *TargetDelivery) (bool, error) {
	now := g.now().UTC()
	td.triesBegan(r, now, td.Attempts)
	td.Attempts++
	td.forgetPost()
	td.PostedAt, td.UpdatedAt = now, now
	next := *td
	err := g.commitReceipt(r, func(cur *IngressReceipt) {
		if cur.Targets == nil {
			cur.Targets = make(map[string]TargetDelivery, 1)
		}
		mergeCompanyTargetResult(cur.Targets, key, next)
		*td = cur.Targets[key]
	})
	return td.Status == companyTargetPending, err
}

// settlePost records the end of a post that gc did not accept.
func (g *companyGateway) settlePost(r *IngressReceipt, key, surface string, td *TargetDelivery, result companyPostResult) {
	defer func() { g.recordHeld(r, key, *td) }()
	id, now := r.ID, g.now().UTC()
	td.UpdatedAt = now
	g.deliveryFailures.Add(1)
	if result.disposition == postRefused {
		td.endRefused(result.detail, true, now)
		log.Printf("%s: gc did not take a line receipt=%s session=%s attempts=%d: %s", surface, id, td.Session, td.Attempts, result.detail)
		return
	}
	td.endUnknown(result.detail, now)
	log.Printf("%s: a post has no known end receipt=%s session=%s attempts=%d: %s", surface, id, td.Session, td.Attempts, result.detail)
}

// resolveUnknownEnd looks for a line whose last post has no known end. It
// reports true when the line was found nowhere and may be posted again. A
// person's line that may stand behind a cut is posted again too, and says so:
// the session did not read it there. A company bot's line is not.
func (g *companyGateway) resolveUnknownEnd(r *IngressReceipt, td *TargetDelivery) bool {
	began := g.now()
	where, talk, err := g.findLine(r, *td)
	now := g.now().UTC() // the look can take a minute
	idle, busy := td.settleTimes()
	age, limit := now.Sub(r.ReceivedAt), companyLateLineAge
	// An operator can post a line again that is older than a day.
	tried := min(age, now.Sub(td.FirstPostAt))
	if !td.RefusedAt.IsZero() || td.typed() || talk.mayHave || talk.atToolCall || talk.leaving || (talk.queued && td.PastQueue != "") {
		// gc never said that it pasted the line, or it stands, or may stand, in a
		// queue that is read when the turn ends, or gc has a copy that it does not
		// give out, or the next conversation gets it
		limit = companyLateNoticeMaxAge
	}
	if talk.leaving && !td.typed() {
		td.typedWhileLeaving(talk)
	}
	if td.typed() {
		td.saw(talk)
	}
	td.UpdatedAt = now
	td.BehindCut = td.BehindCut || where == lineHidden
	notSeen := !td.MayBeInPane && (where == lineAbsent || (where == lineHidden && !isPeerKind(td.Kind)))
	switch {
	case where == lineLanded:
		log.Printf("company: a line with no known end stands in the session receipt=%s session=%s", r.ID, td.Session)
		td.endRead()
	case td.typed() && talk.noTranscript && now.Sub(td.TypedAt) >= companyNoTranscriptAge:
		log.Printf("company: gc has no transcript to look for a line in, its word stands receipt=%s session=%s", r.ID, td.Session)
		td.endRead()
	case td.typed() && talk.missed && talk.id != "" && !isPeerKind(td.Kind) && tried < companyLateNoticeMaxAge:
		log.Printf("company: gc left a line in its queue, posting it past that receipt=%s session=%s", r.ID, td.Session)
		td.toNextConversation(talk)
		return true
	case where == lineOtherSession && talk.id != td.TypedInto && !isPeerKind(td.Kind) && tried < companyLateNoticeMaxAge:
		log.Printf("company: the session began anew after a line was posted, trying again receipt=%s session=%s typed=%t", r.ID, td.Session, td.typed())
		td.toNextConversation(talk)
		return true
	case notSeen && !td.RefusedAt.IsZero() && td.refusedForADay(r, now):
		g.endRefusedLine(r, td)
	case notSeen:
		log.Printf("company: a line with no known end is not seen in the session, trying again receipt=%s session=%s behind_a_cut=%t", r.ID, td.Session, where == lineHidden)
		td.Unsure, td.EarlierSession = td.Unsure || td.RefusedAt.IsZero(), td.EarlierSession || td.typed() || talk.mayHave
		td.forgetPost()
		return true
	case age >= limit && (limit < companyLateNoticeMaxAge || tried >= limit) && !began.Before(busy):
		log.Printf("company: gave up on a line with no known end receipt=%s session=%s look=%v detail=%q", r.ID, td.Session, err, td.Detail)
		td.Status, td.RetryAt = companyTargetFailed, time.Time{}
		td.Detail = companyDetailUnknownPrefix + td.Detail
		g.deliveryFailures.Add(1)
	case age >= companyLateLineAge && (td.typed() || talk.mayHave):
		td.RetryAt = now.Add(companyTypedLook)
	case age >= companyLateLineAge:
		td.RetryAt = lateLookAt(began, now, idle, busy).UTC()
	default:
		td.RetryAt = now.Add(companyNextLook)
	}
	return false
}

// lineWhere says where a line is after a post with no known end.
type lineWhere int

const (
	lineUnproven lineWhere = iota // neither can be shown
	lineLanded                    // in this conversation, or answered in the one it was typed to
	lineAbsent
	// lineHidden: it is nowhere in sight, but Claude Code gave the session only
	// the beginning of a prompt hook's output, and the line may stand in the
	// rest of it.
	lineHidden
	// lineOtherSession: the conversation began after the post, so the line went
	// to the one before it, whose transcript gc no longer gives.
	lineOtherSession
)

// findLine looks for a company line in its target session.
func (g *companyGateway) findLine(r *IngressReceipt, td TargetDelivery) (lineWhere, conversation, error) {
	city, apiBase, err := g.companyTargetAPI(td)
	if err != nil {
		return lineUnproven, conversation{}, err
	}
	var talk conversation
	look := lineLook{apiBase: apiBase, city: city, session: td.Session, now: g.now(), matchFrom: td.FirstPostAt, coverFrom: td.PostedAt,
		match: companyLineMatch(r, td), talk: &talk, typedAt: td.TypedAt, typedInto: td.TypedInto, pastQueue: td.PastQueue}
	if look.matchFrom.IsZero() { // posted by an adapter that did not record it
		if written, ok := ingestionPublishTime(r.Origin.TS); ok {
			look.matchFrom, look.coverFrom = written, written
		}
	}
	look.idle, look.busy = td.settleTimes()
	where, err := findInSession(g.cfg, look)
	return where, talk, err
}

// settleTimes is settleTimes of the target's last post. gc is done with a post
// whose text it typed, as it is with one it refused.
func (td TargetDelivery) settleTimes() (idle, busy time.Time) {
	if !td.TypedAt.IsZero() {
		return settleTimes(td.PostedAt, td.TypedAt)
	}
	return settleTimes(td.PostedAt, td.RefusedAt)
}

// lineLook says what to look for in a session. matchFrom is the time of the
// line's first post. A transcript that does not reach back to coverFrom cannot
// show that the line is absent, nor can one read before idle, or before busy
// when the session is at work (settleTimes).
type lineLook struct {
	apiBase, city, session                string
	now, matchFrom, coverFrom, idle, busy time.Time
	match                                 lineMatch
	// maybe, when set, recognizes a text that may be the line: with one, not
	// finding the line proves nothing.
	maybe func(text string) bool
	// talk, when set, is told which conversation was read, and for a typed line
	// what the pane showed.
	talk *conversation
	// typedAt is when gc typed the line; zero for a post that ended otherwise.
	// typedInto: see TargetDelivery.
	typedAt   time.Time
	typedInto string
	// pastQueue names the conversation that got a post of its own although gc
	// still had a copy in its queue. "" when none did.
	pastQueue string
	// ended: the session is over. Nothing waits there to be read any more, with gc
	// or in the input line, so that its transcript alone says what it was given.
	ended bool
}

// errTranscriptUnread says that gc did not serve the session's transcript: another
// look can tell more.
var errTranscriptUnread = errors.New("the transcript cannot be read")

// talkedSeats holds the sessions that showed a conversation of Claude Code or
// Codex since the adapter started: an empty transcript of theirs is one between
// two conversations, whatever the provider is called.
var talkedSeats sync.Map

// servesTranscripts reports a provider whose transcripts gc serves and this
// adapter reads. One without a name says nothing against it.
func servesTranscripts(provider string) bool {
	provider = strings.ToLower(provider)
	return provider == "" || strings.Contains(provider, "claude") || strings.Contains(provider, "codex")
}

// pastItsCopy reports a line that was posted past gc's queue without a success:
// the copy that gc still has there is an earlier one, and does not say where the
// last post is.
func (l lineLook) pastItsCopy(inGC error) bool {
	return l.pastQueue != "" && l.typedAt.IsZero() && errors.Is(inGC, errInGCQueue)
}

// findInSession looks for a line in what a session was given to read. The
// error says why an unproven result could not be a better one.
func findInSession(cfg config, l lineLook) (lineWhere, error) {
	ctx, cancel := context.WithTimeout(context.Background(), companyLookTimeout)
	defer cancel()
	// A line that no tool hook took moves to gc's queue, from there into the input
	// line and from there into the transcript, never back. Read in that order, it
	// cannot slip by.
	var beforeCall []string
	var inGC, pane error
	if !l.ended {
		calls, unread := l.beforeToolCall(cfg)
		inGC, pane = l.notWaiting(ctx, cfg)
		beforeCall, inGC = calls, cmp.Or(inGC, unread)
	}
	matchFrom, coverFrom := l.matchFrom.Add(-companyLookSlack), l.coverFrom.Add(-companyLookSlack)
	pages, from, err := readTranscriptPages(ctx, l.apiBase, l.city, l.session, func(page []json.RawMessage) bool {
		return transcriptReachesBack(page, matchFrom)
	})
	messages, behindCut := flattenTranscriptPages(pages), false
	typed, covered := !l.typedAt.IsZero(), transcriptReachesBack(messages, coverFrom)
	talk := conversationOf(messages)
	talk.pane = paneOf(pane)
	if inGC != nil && pane == nil && !typed && !l.pastItsCopy(inGC) {
		talk.pane = paneUnread
	}
	if err != nil {
		talk.pane = paneUnread // nobody knows whose pane it is
	}
	seat := l.apiBase + "\x00" + l.city + "\x00" + l.session
	if talk.id != "" {
		talkedSeats.Store(seat, true)
	}
	_, talked := talkedSeats.Load(seat)
	talk.noTranscript = err == nil && len(messages) == 0 && !talked && !servesTranscripts(from.provider)
	if talk.codex && errors.Is(pane, errNoInputLine) {
		pane = nil // Codex draws another input line, so that this one is not in sight says nothing
	}
	// The copy of another session says nothing about this one's.
	if talk.atToolCall = err == nil && slices.Contains(beforeCall, from.session); talk.atToolCall {
		inGC = errAtToolCall
	}
	hidden := cmp.Or(inGC, pane)
	if l.pastItsCopy(inGC) {
		hidden = pane
	}
	// While gc has a copy the line is not called absent. gc can put the post past
	// its queue there too, so a conversation gets one: the one that pastQueue
	// names, and after that the one that the line was typed to.
	talk.queued = errors.Is(inGC, errInGCQueue)
	hadOne := l.pastQueue != "" && (talk.id == l.pastQueue || talk.id == l.typedInto)
	if talk.queued && !hadOne && err == nil && pane == nil && typed && l.now.Sub(l.typedAt) >= companyUnreadAge {
		talk.missed = !covered || sessionReadItsInput(messages, l.typedAt.Add(companyUnreadAge), l.now)
	}
	// Another conversation has begun since the post. One that began before gc was
	// done with a post can have it in its queue, unless gc said when it typed it.
	next := err == nil && !covered && talk.id != ""
	talk.mayHave = next && !typed && talk.since.Before(l.idle)
	next = next && !talk.mayHave
	if l.talk != nil {
		defer func() { *l.talk = talk }()
	}
	for idx, raw := range messages {
		in, ok := readTranscriptInput(raw)
		if !ok || in.At.Before(matchFrom) {
			continue
		}
		stands, may, cut := l.match.inEntry(in)
		if stands && !analyzeTranscript(messages).unfinished(in.Subtype, in.Conv, idx) {
			return lineLanded, nil
		}
		if stands {
			talk.leaving = true
			continue
		}
		behindCut = behindCut || cut
		if hidden == nil && (may || (l.maybe != nil && slices.ContainsFunc(slices.Concat(in.Texts, in.Rendered, in.Hook, in.ToolContext), l.maybe))) {
			hidden = errors.New("a text in the session may be the line")
		}
	}
	if (next || talk.mayHave) && l.typedInto != "" && l.typedInto != talk.id && answeredInEnded(cfg.claudeProjectsDir, l.typedInto, func(raw json.RawMessage) bool {
		in, ok := readTranscriptInput(raw)
		if !ok || in.At.Before(matchFrom) {
			return false
		}
		stands, _, _ := l.match.inEntry(in)
		return stands
	}, l.match.names) {
		return lineLanded, nil
	}
	if talk.leaving {
		talk.missed = false // this conversation gets no other copy
		return lineUnproven, errors.New("a conversation on its way out was given the line and finished no turn since")
	}
	switch {
	case next && typed && pane == nil && errors.Is(inGC, errQueueUnread):
		return lineOtherSession, nil // what stands in gc's queue is told apart by its mark
	case hidden != nil:
		return lineUnproven, hidden
	case err != nil:
		return lineUnproven, fmt.Errorf("%w: %w", errTranscriptUnread, err)
	case next && l.talk != nil:
		return lineOtherSession, nil
	case !covered && (l.ended || l.talk == nil || talk.id == ""): // of a session that is over no later look can say more
		return lineUnproven, errors.New("the transcript begins after the post")
	case !l.ended && !sessionReadItsInput(messages, l.busy, l.now):
		return lineUnproven, errors.New("the session may still have the line in its input queue")
	case !l.ended && typed && !transcriptGoesOn(messages, l.typedAt):
		talk.silent = true
		return lineUnproven, errors.New("the transcript has no entry since the line was typed")
	case behindCut:
		return lineHidden, nil
	}
	return lineAbsent, nil
}

// beforeToolCall names the sessions whose next tool call gets a copy of the line.
func (l lineLook) beforeToolCall(cfg config) ([]string, error) {
	if l.city != cfg.cityName {
		return nil, nil // notWithGC says that nothing of another city can be read
	}
	sessions, err := sessionsBeforeToolCall(cfg.cityPath, l.match)
	if err != nil {
		return nil, fmt.Errorf("%w: messages for the next tool call: %w", errQueueUnread, err)
	}
	return sessions, nil
}

// notWaiting says where the line may still wait to be read, with gc or in the
// input line, or why that cannot be told; nil when it waits nowhere. The pane is
// read for a typed line in every case: who is there matters at once.
func (l lineLook) notWaiting(ctx context.Context, cfg config) (inGC, pane error) {
	inGC = l.notWithGC(cfg)
	if inGC != nil && l.typedAt.IsZero() && !l.pastItsCopy(inGC) {
		return inGC, nil
	}
	return inGC, inputLineClear(ctx, l.apiBase, l.city, l.session)
}

var (
	errInGCQueue   = errors.New("the line waits in gc's queue")
	errNoInputLine = errors.New("the session's input line is not in sight")
	errPaneUnread  = errors.New("the session's pane")
	errQueueUnread = errors.New("gc's queue cannot be read here")
)

func paneOf(err error) paneSight {
	switch {
	case errors.Is(err, errPaneUnread):
		return paneUnread
	case errors.Is(err, errNoInputLine):
		return paneNoInput
	}
	return paneInputLine
}

// notWithGC says why gc may still have the line; nil when it has not.
func (l lineLook) notWithGC(cfg config) error {
	if l.now.Before(l.idle) {
		return errors.New("gc may still deliver the post")
	}
	if l.city != cfg.cityName {
		return fmt.Errorf("%w: it is the one of city %q", errQueueUnread, l.city)
	}
	if waits, err := lineInGCQueue(cfg.cityPath, l.match); err != nil {
		return fmt.Errorf("%w: %w", errQueueUnread, err)
	} else if waits {
		return errInGCQueue
	}
	return nil
}

var terminalCodes = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// inputLineClear reads the end of the session's pane and reports why a pasted
// text may stand in its input line; nil when none does. Claude Code draws the
// input line between two rules, behind its prompt sign, and shows a longer
// paste as "[Pasted text #1 +20 lines]".
func inputLineClear(ctx context.Context, apiBase, city, session string) error {
	b, err := ingestionRead(ctx, fmt.Sprintf("%s/v0/city/%s/session/%s?peek=true&peek_lines=60",
		apiBase, url.PathEscape(city), url.PathEscape(session)), ingestionReadLimit)
	if err != nil {
		return fmt.Errorf("%w: %w", errPaneUnread, err)
	}
	var record struct {
		LastOutput string `json:"last_output"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		return fmt.Errorf("%w: %w", errPaneUnread, err)
	}
	lines := strings.Split(terminalCodes.ReplaceAllString(record.LastOutput, ""), "\n")
	first := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "❯") && i > 0 && strings.Contains(lines[i-1], "────") {
			first = i
		}
	}
	if first < 0 {
		return errNoInputLine
	}
	for _, line := range lines[first:] {
		if strings.Contains(line, "────") {
			return nil
		}
		if strings.Contains(line, "[Pasted text") || strings.Contains(line, "system-reminder>") {
			return errors.New("a pasted text stands in the session's input line")
		}
	}
	return errors.New("the end of the session's input line is not in sight")
}

// transcriptReachesBack reports whether the conversation has a turn older than
// from. Entries do not stand in the order of their times.
func transcriptReachesBack(messages []json.RawMessage, from time.Time) bool {
	for _, raw := range messages {
		var e struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(raw, &e) == nil && (e.Type == "user" || e.Type == "assistant" || e.Type == "response_item") &&
			!e.Timestamp.IsZero() && e.Timestamp.Before(from) {
			return true
		}
	}
	return false
}

// transcriptGoesOn reports whether the conversation has a turn since from. gc
// typed the line, so the session had something to take up, and its transcript
// says so when it is alive. A live session can stop writing it: one worked on for
// a day like that (gp-stu6i), and its last page looked like that of an idle
// session. Without a turn since then, that the line is not there says nothing.
func transcriptGoesOn(messages []json.RawMessage, from time.Time) bool {
	for _, raw := range messages {
		var e struct {
			Type        string    `json:"type"`
			Timestamp   time.Time `json:"timestamp"`
			IsSidechain bool      `json:"isSidechain"`
		}
		if json.Unmarshal(raw, &e) == nil && !e.IsSidechain && !e.Timestamp.Before(from) &&
			(e.Type == "user" || e.Type == "assistant" || e.Type == "attachment") {
			return true
		}
	}
	return false
}

// resultWait bounds one wait for the result of an accepted post: once
// companyPostSettled has passed since the post, gc will not name one any more.
func resultWait(limit time.Duration, postedAt, now time.Time) time.Duration {
	return min(limit, max(postedAt.Add(companyPostSettled).Sub(now), companyFirstLook))
}

// sessionReadItsInput reports whether a line typed before settled would stand
// in the transcript by now. While a turn runs, Claude keeps typed lines in a
// queue that the transcript does not show. It empties the queue when the turn
// ends. It often does so with the next tool result too, but not when a line
// typed at the start stands at the queue's head: then nothing behind it is read
// before the first turn ends (gp-stu6i: 0 of 149 lines in 27 sessions). So a
// tool result shows nothing, and a queued line that was given to the model
// after settled shows that the queue was read. The end of a turn is written
// before the queue is taken up, with prompt hooks in between, so it counts when it
// is companyTurnEndGrace old, or when a second one followed it.
func sessionReadItsInput(messages []json.RawMessage, settled, now time.Time) bool {
	idle, read, ends := false, false, 0
	var ended time.Time
	for _, raw := range messages {
		var e struct {
			Type        string    `json:"type"`
			Timestamp   time.Time `json:"timestamp"`
			IsSidechain bool      `json:"isSidechain"`
			Message     struct {
				StopReason string `json:"stop_reason"`
			} `json:"message"`
			Attachment struct {
				Type string `json:"type"`
			} `json:"attachment"`
		}
		if json.Unmarshal(raw, &e) != nil || e.IsSidechain {
			continue
		}
		late := !e.Timestamp.Before(settled)
		switch e.Type {
		case "user":
			idle = false
		case "assistant":
			idle = e.Message.StopReason == "end_turn" || e.Message.StopReason == "stop_sequence"
			if idle {
				ended = e.Timestamp
			}
			if idle && late {
				ends++
			}
		case "attachment":
			read = read || (late && e.Attachment.Type == "queued_command")
		}
	}
	return read || ends > 1 || (idle && now.Sub(ended) >= companyTurnEndGrace)
}

// lineInGCQueue reports whether gc keeps the line in its own queue, where it
// puts a message for a session that is starting or being replaced.
func lineInGCQueue(cityPath string, match lineMatch) (bool, error) {
	if cityPath == "" {
		return false, errors.New("no city path to read gc's queue from")
	}
	data, err := os.ReadFile(filepath.Join(cityPath, ".gc", "nudges", "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	type item struct {
		Message string `json:"message"`
	}
	var state struct {
		Pending  []item `json:"pending"`
		InFlight []item `json:"in_flight"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return false, fmt.Errorf("gc's queue: %w", err)
	}
	for _, it := range append(state.Pending, state.InFlight...) {
		if stands, may := match.in(it.Message); stands || may {
			return true, nil
		}
	}
	return false, nil
}

// companyPostClient makes the posts of company lines. Every post opens its own
// connection: on a used one Go sends a request with an Idempotency-Key again
// by itself when the connection closes without an answer, and gc does not know
// that key for a session message.
func companyPostClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return &http.Client{Timeout: companyPostAnswerWait, Transport: transport}
}

// neverSent reports a request that did not reach a server.
func neverSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// gcCannotTakeIt matches the two refusals that waiting does not end: a name
// that fits several sessions, and a closed session. gc answers the first with a
// 409. It accepts a line for a session that is closed already and says so as the
// message's failure; the 409 is for one that closes just then.
var gcCannotTakeIt = regexp.MustCompile(`"detail":\s*"(?:ambiguous: |conflict: session is closed)|^message_failed: (?:sending message to session: )?session is closed`)

// gc answers 404 for two things. It knows no session of that name and cannot
// start one: waiting does not end that. Or the city does not run, as while gc
// starts: it took nothing, and a later post may succeed.
var (
	gcKnowsNoSession = regexp.MustCompile(`"code":\s*"session-not-found"|not found and not a configured named session`)
	gcCityIsDown     = regexp.MustCompile(`"detail":\s*"not_found: city not found or not running`)
)

// gcTookNothing reports an HTTP answer after which the line is certainly not
// in the session, and a later post may succeed. gc answers with an error only
// before it starts the paste; an error that is not in gc's format may come from
// something in front of it.
//
// That a 409 comes before the paste holds for the one route the adapter posts
// to, POST /v0/city/{city}/session/{id}/messages: gc's humaHandleSessionMessage
// (internal/api/huma_handlers_sessions_command.go:747 at gc 0cb9ac8df8) returns
// all of them, from the lines 760 and 763, before the goroutine at 776 that
// pastes. It does not hold for POST /v0/session/{id}/messages
// (internal/api/handler_session_interaction.go), which pastes first and then
// can answer 409, as does any route with gc's idempotency check.
func gcTookNothing(resp *http.Response, body []byte) bool {
	switch resp.StatusCode {
	case http.StatusConflict: // the session's state stands against it, such as a prompt that waits for its answer
		return !gcCannotTakeIt.Match(body)
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	case http.StatusInternalServerError:
		return strings.HasPrefix(resp.Header.Get("Content-Type"), "application/problem+json")
	}
	return false
}
