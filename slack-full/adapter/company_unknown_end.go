package main

import (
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

	companyFirstLook = 5 * time.Second
	companyNextLook  = 30 * time.Second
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

// endNotTaken records a post that certainly put nothing into the session. A
// person's line is tried again until it lands; any other keeps the sweep's
// pace and the cap on attempts.
func (td *TargetDelivery) endNotTaken(detail string, now time.Time) {
	td.Status, td.Detail, td.PostedAt, td.RetryAt = companyTargetPending, detail, time.Time{}, time.Time{}
	if !isPeerKind(td.Kind) {
		td.RetryAt = now.Add(companyPersonRetryPace[min(td.Refusals, len(companyPersonRetryPace)-1)])
		td.Refusals++
	}
}

// adoptOlderRecord marks a post that an adapter which recorded no post times
// left unanswered.
func (td *TargetDelivery) adoptOlderRecord() {
	if td.FirstPostAt.IsZero() && td.PostedAt.IsZero() && td.RequestID == "" && td.RetryAt.IsZero() && td.Attempts > td.Refusals &&
		(strings.HasPrefix(td.Detail, "POST: ") || strings.HasPrefix(td.Detail, "5") || strings.HasPrefix(td.Detail, "408")) {
		td.PostedAt = td.UpdatedAt
	}
}

// persistPost puts a post on record before it is made, so that a crash leaves
// an unknown end and not a line that looks untried. It reports false when the
// record already holds a final result.
func (g *companyGateway) persistPost(r *IngressReceipt, key string, td *TargetDelivery) (bool, error) {
	now := g.now().UTC()
	if td.FirstPostAt.IsZero() {
		td.FirstPostAt = now
		if written, ok := ingestionPublishTime(r.Origin.TS); ok && td.Attempts > 0 {
			td.FirstPostAt = written
		}
	}
	td.Attempts++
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

// settlePost records the end of a post that gc did not accept, at once: the
// rest of the pass can take minutes, and newer lines have to wait meanwhile.
func (g *companyGateway) settlePost(r *IngressReceipt, key, surface string, td *TargetDelivery, result companyPostResult) {
	defer func() {
		next := *td
		if err := g.commitReceipt(r, func(cur *IngressReceipt) { mergeCompanyTargetResult(cur.Targets, key, next) }); err != nil {
			log.Printf("%s: record the end of a post receipt=%s session=%s: %v", surface, r.ID, td.Session, err)
			return
		}
		g.noteHeldLines(r, true)
	}()
	id, now := r.ID, g.now().UTC()
	td.UpdatedAt = now
	g.deliveryFailures.Add(1)
	if result.disposition == postRefused {
		td.endNotTaken(result.detail, now)
		log.Printf("%s: gc did not take a line receipt=%s session=%s attempts=%d: %s", surface, id, td.Session, td.Attempts, result.detail)
		return
	}
	td.endUnknown(result.detail, now)
	log.Printf("%s: a post has no known end receipt=%s session=%s attempts=%d: %s", surface, id, td.Session, td.Attempts, result.detail)
}

// resolveUnknownEnd looks for a line whose last post has no known end. It
// reports true when the line was found nowhere and may be posted again.
func (g *companyGateway) resolveUnknownEnd(r *IngressReceipt, td *TargetDelivery) bool {
	where, err := g.findLine(r, *td)
	now := g.now().UTC() // the look can take a minute
	settled := now.Sub(td.PostedAt) >= companyPostSettled
	td.UpdatedAt = now
	switch {
	case where == lineLanded:
		log.Printf("company: a line with no known end stands in the session receipt=%s session=%s", r.ID, td.Session)
		td.Status, td.Detail, td.NoticeKind, td.RetryAt = companyTargetDelivered, "", "delivered", time.Time{}
	case where == lineAbsent && !td.MayBeInPane:
		log.Printf("company: a line with no known end is not in the session, trying again receipt=%s session=%s", r.ID, td.Session)
		td.PostedAt = time.Time{}
		return true
	case settled && now.Sub(r.ReceivedAt) >= companyLateLineAge:
		log.Printf("company: gave up on a line with no known end receipt=%s session=%s look=%v detail=%q", r.ID, td.Session, err, td.Detail)
		td.Status, td.RetryAt = companyTargetFailed, time.Time{}
		td.Detail = companyDetailUnknownPrefix + td.Detail
		g.deliveryFailures.Add(1)
	default:
		td.RetryAt = now.Add(companyNextLook)
	}
	return false
}

// lineWhere says where a line is after a post with no known end.
type lineWhere int

const (
	lineUnproven lineWhere = iota // neither can be shown
	lineLanded
	lineAbsent
)

// findLine looks for a company line in its target session.
func (g *companyGateway) findLine(r *IngressReceipt, td TargetDelivery) (lineWhere, error) {
	city, apiBase, err := g.companyTargetAPI(td)
	if err != nil {
		return lineUnproven, err
	}
	look := lineLook{apiBase: apiBase, city: city, session: td.Session, now: g.now(), postedAt: td.PostedAt,
		matchFrom: td.FirstPostAt, coverFrom: td.PostedAt,
		match: func(text string) bool { return carriesReceipt(text, r.ID) }}
	if look.matchFrom.IsZero() { // posted by an adapter that did not record it
		if written, ok := ingestionPublishTime(r.Origin.TS); ok {
			look.matchFrom, look.coverFrom = written, written
		}
	}
	return findInSession(g.cfg, look)
}

// lineLook says what to look for in a session. matchFrom is the time of the
// line's first post. A transcript that does not reach back to coverFrom cannot
// show that the line is absent.
type lineLook struct {
	apiBase, city, session              string
	now, postedAt, matchFrom, coverFrom time.Time
	match                               func(text string) bool
	// maybe, when set, recognizes a text that may be the line: with one, not
	// finding the line proves nothing.
	maybe func(text string) bool
}

// findInSession looks for a line in what a session was given to read. The
// error says why an unproven result could not be a better one.
func findInSession(cfg config, l lineLook) (lineWhere, error) {
	ctx, cancel := context.WithTimeout(context.Background(), companyLookTimeout)
	defer cancel()
	// A line moves from gc's queue into the input line and from there into the
	// transcript, never back. Read in that order, it cannot slip by.
	hidden := l.notWaiting(ctx, cfg)
	matchFrom, coverFrom := l.matchFrom.Add(-companyLookSlack), l.coverFrom.Add(-companyLookSlack)
	pages, _, err := readTranscriptPages(ctx, l.apiBase, l.city, l.session, func(page []json.RawMessage) bool {
		return transcriptReachesBack(page, matchFrom)
	})
	messages := flattenTranscriptPages(pages)
	for _, raw := range messages {
		in, ok := readTranscriptInput(raw)
		if !ok || in.At.Before(matchFrom) {
			continue
		}
		if slices.ContainsFunc(in.Texts, l.match) || slices.ContainsFunc(in.Hook, l.match) {
			return lineLanded, nil
		}
		if l.maybe != nil && hidden == nil && (slices.ContainsFunc(in.Texts, l.maybe) || slices.ContainsFunc(in.Hook, l.maybe)) {
			hidden = errors.New("a text in the session may be the line")
		}
	}
	switch {
	case hidden != nil:
		return lineUnproven, hidden
	case err != nil:
		return lineUnproven, err
	case !transcriptReachesBack(messages, coverFrom):
		return lineUnproven, errors.New("the transcript begins after the post")
	case !sessionReadItsInput(messages, l.postedAt.Add(companyBusySettled)):
		return lineUnproven, errors.New("the session may still have the line in its input queue")
	}
	return lineAbsent, nil
}

// notWaiting says where the line may still wait to be read, or why that cannot
// be told; nil when it waits nowhere.
func (l lineLook) notWaiting(ctx context.Context, cfg config) error {
	if l.now.Sub(l.postedAt) < companyPostSettled {
		return errors.New("gc may still deliver the post")
	}
	if l.city != cfg.cityName {
		return fmt.Errorf("the queue of city %q cannot be read here", l.city)
	}
	if waits, err := lineInGCQueue(cfg.cityPath, l.match); err != nil {
		return err
	} else if waits {
		return errors.New("the line waits in gc's queue")
	}
	return inputLineClear(ctx, l.apiBase, l.city, l.session)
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
		return fmt.Errorf("the session's pane: %w", err)
	}
	var record struct {
		LastOutput string `json:"last_output"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		return fmt.Errorf("the session's pane: %w", err)
	}
	lines := strings.Split(terminalCodes.ReplaceAllString(record.LastOutput, ""), "\n")
	first := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "❯") && i > 0 && strings.Contains(lines[i-1], "────") {
			first = i
		}
	}
	if first < 0 {
		return errors.New("the session's input line is not in sight")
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

// carriesReceipt finds the receipt line of a company reminder. gc can fold
// several reminders into one, so it may stand anywhere in the text.
func carriesReceipt(text, id string) bool {
	return strings.Contains(text, "\nreceipt_id: "+id+"\n")
}

// transcriptReachesBack reports whether the conversation has a turn older than
// from. Entries do not stand in the order of their times.
func transcriptReachesBack(messages []json.RawMessage, from time.Time) bool {
	for _, raw := range messages {
		var e struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(raw, &e) == nil && (e.Type == "user" || e.Type == "assistant") &&
			!e.Timestamp.IsZero() && e.Timestamp.Before(from) {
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
// in the transcript by now. While a tool runs, Claude keeps typed lines in a
// queue that the transcript does not show. It empties the queue when the turn
// ends, and with the next tool result.
func sessionReadItsInput(messages []json.RawMessage, settled time.Time) bool {
	idle, input, answered := false, false, false
	for _, raw := range messages {
		var e struct {
			Type        string    `json:"type"`
			Timestamp   time.Time `json:"timestamp"`
			IsSidechain bool      `json:"isSidechain"`
			Message     struct {
				StopReason string `json:"stop_reason"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &e) != nil || e.IsSidechain {
			continue
		}
		switch e.Type {
		case "user":
			idle = false
			input = input || !e.Timestamp.Before(settled)
		case "assistant":
			idle = e.Message.StopReason == "end_turn" || e.Message.StopReason == "stop_sequence"
			answered = answered || input
		}
	}
	return idle || answered
}

// lineInGCQueue reports whether gc keeps the line in its own queue, where it
// puts a message for a session that is starting or being replaced.
func lineInGCQueue(cityPath string, match func(string) bool) (bool, error) {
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
		if match(it.Message) {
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

// gcTookNothing reports an HTTP answer after which the line is certainly not
// in the session, and a later post may succeed. gc answers with an error only
// before it starts the paste; an error that is not in gc's format may come from
// something in front of it.
func gcTookNothing(resp *http.Response, body []byte) bool {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	case http.StatusInternalServerError:
		return strings.HasPrefix(resp.Header.Get("Content-Type"), "application/problem+json")
	case http.StatusConflict: // a prompt in the pane waits for its answer
		return strings.Contains(string(body), "pending_interaction")
	}
	return false
}
