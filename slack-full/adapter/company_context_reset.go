package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// company_context_reset.go — the company record follows the session's
// context, not the gc session. gc keeps a session's id across a handoff and a
// `gc session reset` while it starts a new conversation under it, and a
// compaction or /clear replaces the conversation under the same ids. A record
// kept per gc session would then call delivered what the live context never
// saw. So before a reminder's view freezes, the gateway reads the context
// marks gc keeps on the session and drops the session's record (inbound
// lines, own posts, the K5 claim) when they moved:
//
//   - session_key and continuation_epoch (session bead metadata): a handoff
//     and a reset mint a new session_key and add one to the epoch; a
//     kill-and-resume keeps both, and keeps the context, so it is no reset;
//   - continuation_reset_pending: the next wake starts a fresh conversation;
//   - a fall in context_pct (the session record) between two reminders: the
//     context shrank, which a compaction does. It can only add quotes. gc
//     reads context_pct from the transcript kept under the session_key, so a
//     /clear, which starts a new transcript, likely does not show here; it
//     and the compaction are covered once a SessionStart hook (matcher
//     compact|clear) calls `gc slack context-reset`
//     (POST /internal/session/context-reset). That hook line lives in gc's
//     managed settings, not in this pack.
//
// A failed read quotes: the reminder counts nothing as delivered and records
// nothing, because no context is known to have had it.

const (
	// companyContextRequestTag marks the context-mark reads on gc's API.
	companyContextRequestTag = "gc-slack-adapter-company-context"
	// companyContextReadTimeout bounds both reads of one target.
	companyContextReadTimeout = 3 * time.Second
	// companyOwnPostSkew is the margin by which a session's own post must
	// follow the start of the context the record describes to count as
	// delivered: Slack's clock and the adapter's may differ by a little, and
	// a post the margin swallows is quoted, the safe side.
	companyOwnPostSkew = 2 * time.Second
	// companyContextsMaxKeys bounds the audiences whose context is held; an
	// evicted one starts a new record on its next reminder (quotes, the safe
	// side), like deliveredIDs' own audience bound.
	companyContextsMaxKeys = deliveredIDsMaxKeys
)

// companySessionContextRead is what gc says about a session's context.
type companySessionContextRead struct {
	// ID is the canonical gc session id (the session bead), which a session
	// knows itself by ($GC_SESSION_ID) when it calls the reset verb.
	ID           string
	SessionKey   string
	Epoch        string
	ResetPending bool
	// ContextPct is the share of the context window in use; nil when gc
	// cannot read it (the session is not running, or no transcript).
	ContextPct *int
}

// mark names one context: a digest, so the session_key is not copied into
// receipts and idempotency keys.
func (c companySessionContextRead) mark() string {
	sum := sha256.Sum256([]byte(c.SessionKey + "\x00" + c.Epoch + "\x00" + strconv.FormatBool(c.ResetPending)))
	return hex.EncodeToString(sum[:8])
}

// companySessionContext is one audience's record state: the context the
// record describes and the token that names this record's generation.
type companySessionContext struct {
	sessionID string
	mark      string
	pct       int
	hasPct    bool
	// since is when the gateway first saw this context: a session's own post
	// counts as delivered only when the session wrote it after this.
	since time.Time
	// token changes at every drop; a view frozen against one token settles
	// into the record only while the record still has that token.
	token string
	// seq orders the contexts by when each began; the oldest is evicted
	// first at the bound.
	seq uint64
}

// companyContextObservation is what one view freezes against.
type companyContextObservation struct {
	ok    bool
	mark  string
	token string
	since time.Time
}

// readCompanySessionContext reads the context marks of a target session: the
// session record (its canonical id and context_pct) and then its bead's
// metadata (session_key, continuation_epoch, continuation_reset_pending), the
// read the acked-delivery probe makes. Any failure is an error: the caller
// quotes.
func (g *companyGateway) readCompanySessionContext(td TargetDelivery) (companySessionContextRead, error) {
	if g.contextRead != nil {
		return g.contextRead(td)
	}
	targetCity, apiBase, ok := g.companyCityBase(td.City)
	if !ok || apiBase == "" {
		return companySessionContextRead{}, errors.New("no gc API base for the session's city")
	}
	return readSessionContextMarks(g.deliverClient, apiBase, targetCity, td.Session)
}

// readSessionContextMarks reads one session's context marks from gc at
// apiBase: the session record by name or id (its canonical id and
// context_pct), then the session bead by that id. Any failure is an error,
// on which the caller quotes.
func readSessionContextMarks(client *http.Client, apiBase, targetCity, session string) (companySessionContextRead, error) {
	ctx, cancel := context.WithTimeout(context.Background(), companyContextReadTimeout)
	defer cancel()
	var sess struct {
		ID         string `json:"id"`
		ContextPct *int   `json:"context_pct"`
	}
	if err := getSessionContextJSON(ctx, client, fmt.Sprintf("%s/v0/city/%s/session/%s",
		apiBase, url.PathEscape(targetCity), url.PathEscape(session)), &sess); err != nil {
		return companySessionContextRead{}, fmt.Errorf("session record: %w", err)
	}
	id := strings.TrimSpace(sess.ID)
	if id == "" {
		return companySessionContextRead{}, errors.New("session record has no id")
	}
	var bead struct {
		Metadata map[string]string `json:"metadata"`
	}
	if err := getSessionContextJSON(ctx, client, fmt.Sprintf("%s/v0/city/%s/bead/%s",
		apiBase, url.PathEscape(targetCity), url.PathEscape(id)), &bead); err != nil {
		return companySessionContextRead{}, fmt.Errorf("session bead: %w", err)
	}
	read := companySessionContextRead{
		ID:           id,
		SessionKey:   strings.TrimSpace(bead.Metadata["session_key"]),
		Epoch:        strings.TrimSpace(bead.Metadata["continuation_epoch"]),
		ResetPending: companyResetPending(bead.Metadata["continuation_reset_pending"]),
		ContextPct:   sess.ContextPct,
	}
	if read.SessionKey == "" && read.Epoch == "" {
		// A gc that keeps neither mark cannot say when the context changed.
		return companySessionContextRead{}, errors.New("session bead carries no context marks")
	}
	return read, nil
}

// companyResetPending reads continuation_reset_pending: gc writes "true" and
// clears it to ""; any other set value counts as pending, the side that quotes.
func companyResetPending(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.EqualFold(v, "false")
}

func getSessionContextJSON(ctx context.Context, client *http.Client, target string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-GC-Request", companyContextRequestTag)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, into)
}

// observeCompanyContext reads the target session's context marks and drops
// its record when they show a new context: the first sight of the session
// this run (a record from reads that failed has no known context), a new
// session_key or epoch, a pending reset, or a fall in context_pct. A failed
// read returns ok=false and changes nothing.
func (g *companyGateway) observeCompanyContext(td TargetDelivery) companyContextObservation {
	read, err := g.readCompanySessionContext(td)
	if err != nil {
		log.Printf("company: context marks unreadable session=%s (quoting in full): %v", td.Session, err)
		return companyContextObservation{}
	}
	audience := companySessionAudience(td)
	mark := read.mark()
	g.contextsMu.Lock()
	defer g.contextsMu.Unlock()
	if g.contexts == nil {
		g.contexts = make(map[string]*companySessionContext)
	}
	st := g.contexts[audience]
	cause := ""
	switch {
	case st == nil:
		cause = "first sight"
	case st.mark != mark:
		cause = "new context"
	case read.ResetPending:
		cause = "reset pending"
	case st.hasPct && read.ContextPct != nil && *read.ContextPct < st.pct:
		cause = "context shrank"
	}
	if cause != "" {
		if st == nil && len(g.contexts) >= companyContextsMaxKeys {
			evict, oldest := "", uint64(0)
			for a, c := range g.contexts {
				if evict == "" || c.seq < oldest {
					evict, oldest = a, c.seq
				}
			}
			delete(g.contexts, evict)
			g.deliveredLines.forgetTarget(evict)
			g.turnRules.unmark(evict)
		}
		g.deliveredLines.forgetTarget(audience)
		g.turnRules.unmark(audience)
		seq := g.contextSeq.Add(1)
		st = &companySessionContext{since: g.now(), seq: seq,
			token: strconv.FormatInt(g.contextNonce, 36) + "." + strconv.FormatUint(seq, 36)}
		g.contexts[audience] = st
		if cause != "first sight" {
			log.Printf("company: context reset session=%s cause=%s: record dropped", td.Session, cause)
		}
	}
	st.sessionID = read.ID
	st.mark = mark
	if read.ContextPct != nil {
		st.pct, st.hasPct = *read.ContextPct, true
	}
	return companyContextObservation{ok: true, mark: mark, token: st.token, since: st.since}
}

// recordCompanyContextLines records tss as delivered to the audience in
// channel only while its record still has the generation (token) the view
// froze against, checked and written under one lock so a reset between the
// two cannot leave an old context's lines in a new record.
func (g *companyGateway) recordCompanyContextLines(audience, token, channel string, tss ...string) bool {
	if token == "" {
		return false
	}
	g.contextsMu.Lock()
	defer g.contextsMu.Unlock()
	st := g.contexts[audience]
	if st == nil || st.token != token {
		return false
	}
	g.deliveredLines.record(audience, channel, tss...)
	return true
}

// forgetCompanyContext empties an audience's record, re-arms K5 and forgets
// the context it described, so the next reminder starts a new record.
func (g *companyGateway) forgetCompanyContext(audience string) {
	g.contextsMu.Lock()
	delete(g.contexts, audience)
	g.contextsMu.Unlock()
	g.deliveredLines.forgetTarget(audience)
	g.turnRules.unmark(audience)
}

// dropCompanySessionContext serves `gc slack context-reset` for the company
// record: every audience of the named session (its canonical gc id, or the
// session name a binding uses) is forgotten. Returns how many were dropped.
func (g *companyGateway) dropCompanySessionContext(session string) int {
	if g == nil {
		return 0
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return 0
	}
	g.contextsMu.Lock()
	var audiences []string
	for audience, st := range g.contexts {
		if st.sessionID == session || audience == session || strings.HasSuffix(audience, "/"+session) {
			audiences = append(audiences, audience)
		}
	}
	g.contextsMu.Unlock()
	for _, audience := range audiences {
		g.forgetCompanyContext(audience)
	}
	if len(audiences) > 0 {
		log.Printf("company: context reset session=%s cause=context-reset verb: %d record(s) dropped", session, len(audiences))
	}
	return len(audiences)
}

// ownPostInContext reports whether a line the session's own agent wrote
// follows the start of the context the record describes.
func ownPostInContext(ts string, since time.Time) bool {
	at, ok := ingestionPublishTime(ts)
	return ok && !since.IsZero() && at.After(since.Add(companyOwnPostSkew))
}

// companyContextIdempotencyKey re-keys a target whose frozen body describes
// a context that has since been replaced: the new body is rendered for the
// new context, and gc answers 422 to new bytes under an old key. The new key
// extends the old one, so a mark that comes back (a reset flag set and then
// cleared) never reuses a key gc may hold a body for.
func companyContextIdempotencyKey(oldKey, mark string) string {
	return oldKey + ":context:" + mark
}
