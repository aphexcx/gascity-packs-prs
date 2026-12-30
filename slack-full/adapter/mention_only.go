package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// --- mention-only room bindings (jg-vobf70) ----------------------------------
//
// An ambient room binding (`gc slack bind-room C session`) makes the session
// a member of gc's conversation group for the channel, and gc then wakes
// EVERY member with a system reminder for EVERY inbound the adapter forwards.
// gc has no per-member delivery filter, so a session that only wants to be
// woken when it is addressed cannot be an ambient member at all — and an
// unbound room delivers nothing to it, not even @mentions of its own bot
// user (live finding, 2026-09-10: three @mentions of the mayor's bot in an
// unbound channel, zero wakes).
//
// Mention-only mode is therefore an ADAPTER-SIDE lane that runs beside the
// gc fan-out instead of through it:
//
//   - `gc slack bind-room C session --mentions-only` registers (channel,
//     session) here via POST /mention-only, and does NOT add the session
//     as a gc participant. Ambient members of the same room are untouched:
//     the channel copy still goes to gc exactly as before, and gc still
//     wakes them.
//   - For every routable human message in the channel, processSlackEvent
//     asks selectMentionOnlyTargets which registered sessions qualify and
//     injects ONE system reminder per qualifying session through gc's
//     session-message endpoint (the same transport the `@handle:` alias
//     dispatcher uses). Everything else in the room is dropped for that
//     session: no wake, no reminder. The room stays readable on demand via
//     `gc slack read`.
//
// A message qualifies for a mention-only session when:
//
//   (a) it @mentions the adapter's bot user (or arrives as app_mention),
//       or its parsed address handle — `@handle:` prefix, a Slack User
//       Group mention, or a thread-sticky handle — is the binding's handle
//       or resolves through the handle-alias registry to the session; or
//   (b) it is a reply in a thread whose root or an earlier reply was
//       posted by that session through this adapter (own-thread registry,
//       fed by /publish and /publish-file), so follow-ups to the session's
//       own posts still arrive. For threads that predate the registry
//       (adapter upgrades) the conversations.replies fetch the thread
//       preamble already performs is scanned for the adapter's own bot
//       user; a hit admits every mention-only session on the channel,
//       because a bot-authored reply carries no session identity.
//
// When the `@handle:` alias leg already injects the message into the same
// session (aliasedSessionID matches and the alias dispatch is not
// suppressed), the mention-only lane skips it — one delivery per session
// per message. Slack's message + app_mention twin pair is collapsed by a
// per-(session, channel, ts) claim on the shared claims cache.

// mentionOnlyBinding is one (channel, session) registration. SessionID is
// the identifier the injection is addressed to (gc session id or name —
// gc's session-message endpoint accepts either); SessionName is the
// alternate identifier so own-post matching works whichever form the
// publish request carried; Handle is the participant handle a human can
// address with the `@handle:` prefix.
type mentionOnlyBinding struct {
	SessionID   string `json:"session_id"`
	SessionName string `json:"session_name,omitempty"`
	Handle      string `json:"handle,omitempty"`
	// Aliases are the session's further identifiers in gc — for a session
	// with a distinct alias, SessionName carries the alias and this its
	// session_name. Company bindings and /publish attribution may use any
	// of them, so every runtime comparison goes through matchesSession
	// (codex r6 P2: a company member bound under its session name was not
	// recognized and got the gateway copy AND the mention-only copy).
	Aliases []string `json:"aliases,omitempty"`
}

// matchesSession reports whether id names this binding's session under
// any of its identifiers.
func (b mentionOnlyBinding) matchesSession(id string) bool {
	if id == "" {
		return false
	}
	if id == b.SessionID || (b.SessionName != "" && id == b.SessionName) {
		return true
	}
	for _, a := range b.Aliases {
		if a == id {
			return true
		}
	}
	return false
}

// logKeys is identifiers() de-duplicated — the delivery log files a record
// under each, so the reply tooling finds it by whichever one it holds.
func (b mentionOnlyBinding) logKeys() []string {
	seen := make(map[string]bool)
	var out []string
	for _, id := range b.identifiers() {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// identifiers lists every non-empty identifier of the binding's session.
func (b mentionOnlyBinding) identifiers() []string {
	out := []string{b.SessionID}
	if b.SessionName != "" {
		out = append(out, b.SessionName)
	}
	return append(out, b.Aliases...)
}

// sameSession reports whether two bindings name one session under any
// pair of their identifiers.
func (b mentionOnlyBinding) sameSession(other mentionOnlyBinding) bool {
	for _, id := range other.identifiers() {
		if b.matchesSession(id) {
			return true
		}
	}
	return false
}

type mentionOnlyDiskFile struct {
	Version  int                             `json:"version"`
	Channels map[string][]mentionOnlyBinding `json:"channels"`
}

// maxMentionOnlyRegistryBytes bounds the on-disk registry read.
const maxMentionOnlyRegistryBytes = 4 << 20

// mentionOnlyRegistry maps channel id → mention-only bindings. Written by
// the /mention-only admin endpoints (POST/DELETE), persisted as JSON so an
// adapter restart keeps the bindings. Nil-safe: a nil registry has no
// bindings, which keeps every existing test config network-inert.
type mentionOnlyRegistry struct {
	mu       sync.Mutex
	diskPath string
	channels map[string][]mentionOnlyBinding
}

func newMentionOnlyRegistry(diskPath string) (*mentionOnlyRegistry, error) {
	r := &mentionOnlyRegistry{
		diskPath: diskPath,
		channels: make(map[string][]mentionOnlyBinding),
	}
	if err := r.load(); err != nil {
		return nil, fmt.Errorf("load mention-only registry from %s: %w", diskPath, err)
	}
	return r, nil
}

func (r *mentionOnlyRegistry) load() error {
	if r.diskPath == "" {
		return nil
	}
	f, err := os.Open(r.diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open %s: %w", r.diskPath, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxMentionOnlyRegistryBytes+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", r.diskPath, err)
	}
	if int64(len(data)) > maxMentionOnlyRegistryBytes {
		return fmt.Errorf("registry file %s exceeds %d bytes", r.diskPath, maxMentionOnlyRegistryBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var stored mentionOnlyDiskFile
	if err := json.Unmarshal(data, &stored); err != nil {
		// A corrupt file must not take the adapter (every Slack lane) down,
		// but unlike the thread-session cache these bindings are operator
		// intent and are NOT rebuildable — so the file is moved aside
		// intact for repair rather than overwritten from the empty
		// in-memory state the adapter starts with.
		aside := fmt.Sprintf("%s.corrupt-%d", r.diskPath, time.Now().Unix())
		if mvErr := os.Rename(r.diskPath, aside); mvErr != nil {
			return fmt.Errorf("malformed JSON in %s (%v) and could not move it aside (%v); repair or remove the file", r.diskPath, err, mvErr)
		}
		log.Printf("WARN: mention-only registry: malformed file %q (%v); moved to %q and starting EMPTY — re-run `gc slack bind-room … --mentions-only` for each binding", r.diskPath, err, aside)
		return nil
	}
	for channel, list := range stored.Channels {
		channel = strings.TrimSpace(channel)
		if channel == "" {
			continue
		}
		for _, b := range list {
			b.SessionID = strings.TrimSpace(b.SessionID)
			if b.SessionID == "" {
				log.Printf("WARN: mention-only registry: skipping record with empty session_id in channel %s", channel)
				continue
			}
			r.upsertLocked(channel, b)
		}
	}
	return nil
}

// upsertLocked replaces the binding for the same session, matched under
// EITHER identifier of either record — a re-bind that carries gc's
// resolved id for a session first registered by name (or vice versa)
// replaces the earlier record instead of appending a second one, which
// would inject every qualifying message twice (codex round-4 P2 b).
func (r *mentionOnlyRegistry) upsertLocked(channel string, b mentionOnlyBinding) {
	list := r.channels[channel]
	kept := list[:0:0]
	replaced := false
	for _, existing := range list {
		if existing.sameSession(b) {
			if !replaced {
				kept = append(kept, b) // in place: binding order is stable across re-binds
				replaced = true
			}
			continue
		}
		kept = append(kept, existing)
	}
	if !replaced {
		kept = append(kept, b)
	}
	r.channels[channel] = kept
}

func (r *mentionOnlyRegistry) saveLocked() error {
	if r.diskPath == "" {
		return nil
	}
	out := mentionOnlyDiskFile{Version: 1, Channels: make(map[string][]mentionOnlyBinding, len(r.channels))}
	for channel, list := range r.channels {
		if len(list) == 0 {
			continue
		}
		cp := make([]mentionOnlyBinding, len(list))
		copy(cp, list)
		out.Channels[channel] = cp
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode mention-only registry: %w", err)
	}
	return writeFile0600WithSync(r.diskPath, data)
}

// Set upserts a binding for channel (keyed by SessionID) and persists.
func (r *mentionOnlyRegistry) Set(channel string, b mentionOnlyBinding) error {
	if r == nil {
		return errors.New("mention-only registry not configured")
	}
	channel = strings.TrimSpace(channel)
	b.SessionID = strings.TrimSpace(b.SessionID)
	b.SessionName = strings.TrimSpace(b.SessionName)
	b.Handle = strings.TrimSpace(strings.TrimPrefix(b.Handle, "@"))
	aliases := b.Aliases[:0:0]
	for _, a := range b.Aliases {
		if a = strings.TrimSpace(a); a != "" && a != b.SessionID && a != b.SessionName {
			aliases = append(aliases, a)
		}
	}
	b.Aliases = aliases
	if channel == "" || b.SessionID == "" {
		return errors.New("channel_id and session_id are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	prev := r.channels[channel]
	prevCopy := make([]mentionOnlyBinding, len(prev))
	copy(prevCopy, prev)
	r.upsertLocked(channel, b)
	if err := r.saveLocked(); err != nil {
		r.channels[channel] = prevCopy
		return err
	}
	return nil
}

// Delete removes the binding for (channel, sessionID). existed reports
// whether anything was removed; a miss is not an error.
func (r *mentionOnlyRegistry) Delete(channel, sessionID string) (existed bool, err error) {
	if r == nil {
		return false, errors.New("mention-only registry not configured")
	}
	channel = strings.TrimSpace(channel)
	sessionID = strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.channels[channel]
	kept := list[:0:0]
	for _, b := range list {
		if b.matchesSession(sessionID) {
			existed = true
			continue
		}
		kept = append(kept, b)
	}
	if !existed {
		return false, nil
	}
	if len(kept) == 0 {
		delete(r.channels, channel)
	} else {
		r.channels[channel] = kept
	}
	if err := r.saveLocked(); err != nil {
		r.channels[channel] = list
		return true, err
	}
	return true, nil
}

// ForChannel returns a copy of the bindings registered for channel.
func (r *mentionOnlyRegistry) ForChannel(channel string) []mentionOnlyBinding {
	if r == nil || channel == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.channels[channel]
	if len(list) == 0 {
		return nil
	}
	out := make([]mentionOnlyBinding, len(list))
	copy(out, list)
	return out
}

// All returns a copy of every binding, keyed by channel.
func (r *mentionOnlyRegistry) All() map[string][]mentionOnlyBinding {
	out := make(map[string][]mentionOnlyBinding)
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for channel, list := range r.channels {
		cp := make([]mentionOnlyBinding, len(list))
		copy(cp, list)
		out[channel] = cp
	}
	return out
}

// --- own-thread registry ------------------------------------------------------

// ownThreadRecord remembers which sessions posted (through this adapter)
// into the thread rooted at (ChannelID, RootTS).
type ownThreadRecord struct {
	ChannelID string    `json:"channel_id"`
	RootTS    string    `json:"root_ts"`
	Sessions  []string  `json:"sessions"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ownThreadMaxEntries bounds the registry; the oldest-updated records are
// evicted past it. Thread follow-ups older than the eviction horizon fall
// back to the conversations.replies scan in processSlackEvent.
const ownThreadMaxEntries = 4000

const maxOwnThreadRegistryBytes = 8 << 20

// ownThreadRegistry is fed by /publish and /publish-file on every delivered
// post and consulted by the mention-only lane for thread replies. Persisted
// as JSON so an adapter restart keeps the map. Nil-safe: a nil registry
// records nothing and reports no posters.
type ownThreadRegistry struct {
	mu       sync.Mutex
	diskPath string
	entries  map[string]*ownThreadRecord
}

func ownThreadKey(channel, rootTS string) string {
	return channel + "|" + rootTS
}

func newOwnThreadRegistry(diskPath string) (*ownThreadRegistry, error) {
	r := &ownThreadRegistry{diskPath: diskPath, entries: make(map[string]*ownThreadRecord)}
	if err := r.load(); err != nil {
		return nil, fmt.Errorf("load own-thread registry from %s: %w", diskPath, err)
	}
	return r, nil
}

func (r *ownThreadRegistry) load() error {
	if r.diskPath == "" {
		return nil
	}
	f, err := os.Open(r.diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open %s: %w", r.diskPath, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxOwnThreadRegistryBytes+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", r.diskPath, err)
	}
	if int64(len(data)) > maxOwnThreadRegistryBytes {
		return fmt.Errorf("registry file %s exceeds %d bytes", r.diskPath, maxOwnThreadRegistryBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var stored []ownThreadRecord
	if err := json.Unmarshal(data, &stored); err != nil {
		// Rebuildable cache (every new post re-records): a corrupt file
		// costs at most the thread-follow-up fallback to the Slack scan.
		log.Printf("WARN: own-thread registry: malformed file %q (%v); starting empty", r.diskPath, err)
		return nil
	}
	for i := range stored {
		rec := stored[i]
		if rec.ChannelID == "" || rec.RootTS == "" {
			continue
		}
		cp := rec
		r.entries[ownThreadKey(rec.ChannelID, rec.RootTS)] = &cp
	}
	return nil
}

func (r *ownThreadRegistry) saveLocked() error {
	if r.diskPath == "" {
		return nil
	}
	out := make([]ownThreadRecord, 0, len(r.entries))
	for _, rec := range r.entries {
		out = append(out, *rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ChannelID != out[j].ChannelID {
			return out[i].ChannelID < out[j].ChannelID
		}
		return out[i].RootTS < out[j].RootTS
	})
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode own-thread registry: %w", err)
	}
	return writeFile0600WithSync(r.diskPath, data)
}

// record notes that sessionID posted into the thread rooted at rootTS in
// channel. Best-effort: a persistence failure is logged and the in-memory
// record stands.
func (r *ownThreadRegistry) record(channel, rootTS, sessionID string) {
	if r == nil || channel == "" || rootTS == "" {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	key := ownThreadKey(channel, rootTS)
	rec, ok := r.entries[key]
	if !ok {
		rec = &ownThreadRecord{ChannelID: channel, RootTS: rootTS}
		r.entries[key] = rec
	}
	if sessionID != "" {
		found := false
		for _, s := range rec.Sessions {
			if s == sessionID {
				found = true
				break
			}
		}
		if !found {
			rec.Sessions = append(rec.Sessions, sessionID)
		}
	}
	rec.UpdatedAt = time.Now().UTC()
	for len(r.entries) > ownThreadMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, e := range r.entries {
			if oldestKey == "" || e.UpdatedAt.Before(oldest) {
				oldestKey, oldest = k, e.UpdatedAt
			}
		}
		delete(r.entries, oldestKey)
	}
	if err := r.saveLocked(); err != nil {
		log.Printf("own-thread registry: persist failed (in-memory record kept): %v", err)
	}
}

// posters returns the sessions on record for the thread rooted at rootTS
// (a copy; nil when the thread is unknown). An entry with an empty
// session list means "posted, but by an unidentified session".
func (r *ownThreadRegistry) posters(channel, rootTS string) (sessions []string, known bool) {
	if r == nil || channel == "" || rootTS == "" {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.entries[ownThreadKey(channel, rootTS)]
	if !ok {
		return nil, false
	}
	out := make([]string, len(rec.Sessions))
	copy(out, rec.Sessions)
	return out, true
}

// --- delivery log (for the pack scripts' reply anchoring) ----------------------

// mentionOnlyDelivery is one injection the lane made. The pack scripts'
// latest-inbound resolution (reply-current --thread-current, react, upload
// --thread-current) reads gc's extmsg.inbound events — which gc only emits
// for its own members — so the lane keeps its own recent deliveries and
// serves them on GET /mention-only/deliveries. In-memory only: the
// reminder body carries the explicit reply command as the durable path.
type mentionOnlyDelivery struct {
	SessionID  string    `json:"session_id"`
	ChannelID  string    `json:"channel_id"`
	TS         string    `json:"ts"`
	ThreadTS   string    `json:"thread_ts,omitempty"`
	Reason     string    `json:"reason"`
	ReceivedAt time.Time `json:"received_at"`
	// Provisional: logged ahead of the POST, gc has not concluded the
	// injection yet (it does so at the session's next idle boundary). The
	// pack scripts resolve an explicit ts against such a record but never
	// pick it as the session's latest inbound — the session may still be
	// answering something else (codex r7 P1).
	Provisional bool `json:"provisional,omitempty"`
	// ID is gc's id of the session that it gave the copy to, by its own answer about this
	// post. SessionID is how the registration spells the session, and a name there can be
	// another session's by now: an answer goes by the id (slack_intake_common.py).
	ID string `json:"id,omitempty"`
	// SentAt is when the room's own copy went to gc, on a note about one of its readers.
	SentAt time.Time `json:"sent_at,omitzero"`
}

const mentionOnlyDeliveryLogPerSession = 50

type mentionOnlyDeliveryLog struct {
	mu        sync.Mutex
	bySession map[string][]mentionOnlyDelivery // newest first
	// byReader are the rooms' own copies, by gc's id of each session that got one: gc's own
	// record of such a line has the reader by the name that the room is bound to.
	byReader map[string][]mentionOnlyDelivery
}

// mentionOnlyReasonRoom is on a note about a reader of the room's own copy.
const mentionOnlyReasonRoom = "room"

// noteReaders notes who got a room's own copy, by the ids that gc's receipt names. A reader
// that gc could not reach stands there under a name, and is left out.
func (l *mentionOnlyDeliveryLog) noteReaders(msg externalInboundMessage, receipt deliveryReceipt, sent time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range receipt.members {
		if m.SessionID == "" || !(receiptStatusPositive(m.Status) || receiptStatusPending(m.Status)) {
			continue
		}
		if l.byReader == nil {
			l.byReader = map[string][]mentionOnlyDelivery{}
		}
		list := append([]mentionOnlyDelivery{{SessionID: m.SessionID, ID: m.SessionID, ChannelID: msg.Conversation.ConversationID, TS: msg.ProviderMessageID,
			ThreadTS: msg.ReplyToMessageID, Reason: mentionOnlyReasonRoom, SentAt: sent.UTC(), ReceivedAt: time.Now().UTC()}}, l.byReader[m.SessionID]...)
		l.byReader[m.SessionID] = list[:min(len(list), mentionOnlyDeliveryLogPerSession)]
	}
}

// ofReader returns the rooms' own copies that the session got, newest first.
func (l *mentionOnlyDeliveryLog) ofReader(id string) []mentionOnlyDelivery {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.byReader[id])
}

func newMentionOnlyDeliveryLog() *mentionOnlyDeliveryLog {
	return &mentionOnlyDeliveryLog{bySession: make(map[string][]mentionOnlyDelivery)}
}

// record files d under every identifier the binding is known by.
func (l *mentionOnlyDeliveryLog) record(b mentionOnlyBinding, d mentionOnlyDelivery) {
	if l == nil {
		return
	}
	keys := b.logKeys()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		list := append([]mentionOnlyDelivery{d}, l.bySession[k]...)
		if len(list) > mentionOnlyDeliveryLogPerSession {
			list = list[:mentionOnlyDeliveryLogPerSession]
		}
		l.bySession[k] = list
	}
}

// confirm clears the provisional mark of the (channel, ts) record once gc
// concluded the injection delivered. gave is gc's id of the session that got
// it, when its answer has one.
func (l *mentionOnlyDeliveryLog) confirm(b mentionOnlyBinding, channel, ts string, gave ...string) {
	if l == nil {
		return
	}
	keys := b.logKeys()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		for i := range l.bySession[k] {
			if d := &l.bySession[k][i]; d.ChannelID == channel && d.TS == ts {
				d.Provisional = false
				d.ID = cmp.Or(append(gave, d.ID)...)
			}
		}
	}
}

// remove drops the (channel, ts) record under every identifier the
// binding is known by — the rollback for an injection gc did not accept.
func (l *mentionOnlyDeliveryLog) remove(b mentionOnlyBinding, channel, ts string) {
	if l == nil {
		return
	}
	keys := b.logKeys()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		list := l.bySession[k]
		kept := list[:0:0]
		for _, d := range list {
			if d.ChannelID == channel && d.TS == ts {
				continue
			}
			kept = append(kept, d)
		}
		l.bySession[k] = kept
	}
}

// forSession returns the session's recent deliveries, newest first.
func (l *mentionOnlyDeliveryLog) forSession(id string) []mentionOnlyDelivery {
	if l == nil || id == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.bySession[id]
	out := make([]mentionOnlyDelivery, len(list))
	copy(out, list)
	return out
}

// --- target selection ----------------------------------------------------------

const (
	mentionOnlyReasonBotMention = "bot_mention"
	mentionOnlyReasonHandle     = "handle"
	mentionOnlyReasonOwnThread  = "own_thread"
	mentionOnlyReasonNamed      = "named" // seat_keeper.go
)

// mentionOnlyInput is everything selectMentionOnlyTargets needs, gathered
// by processSlackEvent so the rule itself stays a pure function.
type mentionOnlyInput struct {
	bindings     []mentionOnlyBinding
	botMentioned bool
	// target is the parsed address handle ("" when none): `@handle:`
	// prefix, labeled/unlabeled User Group mention, or thread-sticky.
	target string
	// aliasedSessionID is aliasReg.Get(target) ("" on miss).
	aliasedSessionID string
	// aliasLegDelivers is true when the alias dispatcher will inject this
	// message into aliasedSessionID itself (target resolved and the
	// dispatch was not suppressed by an existing gc binding).
	aliasLegDelivers bool
	// isThreadReply is msg.ThreadTS != "" && msg.ThreadTS != msg.TS.
	isThreadReply bool
	// threadPosters are the sessions on record for the thread root
	// (own-thread registry); threadKnown says the registry had an entry.
	threadPosters []string
	threadKnown   bool
	// botPostedInThread is the Slack-scan fallback verdict: an earlier
	// message in the thread was authored by the adapter's own bot user.
	// Consulted only when the registry has no entry for the thread.
	botPostedInThread bool
}

type mentionOnlyTarget struct {
	binding mentionOnlyBinding
	reason  string
	// claimSessionID, when non-empty, overrides binding.SessionID in the
	// per-(session, channel, ts) claim key so a binding registered by name
	// and an own_threads row recorded by session id contend on one key.
	claimSessionID string
	// request is set while gc's acceptance of this target's injection is
	// unconfirmed: the retry ladder asks about it instead of posting again.
	request *mentionOnlyAcceptance
	// open is set while the lane holds the target's claim and is not done with
	// it (mention_only_open.go). replayed marks a target that an earlier run of
	// the adapter left pending, so it may have been posted already, and retried
	// one that did not land then. cutBefore: a copy may stand behind a cut since
	// then (lineHidden). cameIn is when the line's receipt was made; zero
	// without one.
	open      *mentionOnlyOpen
	replayed  bool
	retried   bool
	cutBefore bool
	cameIn    time.Time
	detail    string // what gc said last
	// earlier is what the receipt keeps of the line's last run (openMentionOnly).
	earlier MentionOnlyPendingTarget
	// match, when set, knows the line in every form that a road gave it (a named seat's
	// copy, seat_look.go). again: an ended session of the seat may have read it.
	// once: it is never posted again, whatever a look finds. inPane: the text may stand in
	// the input line since an earlier run. lookOnly: an earlier run posted it, so this one
	// looks for it and posts nothing. called: what gc calls the session, for a mail alone.
	match    *lineMatch
	again    bool
	once     bool
	inPane   bool
	lookOnly bool
	called   []string
}

func (t mentionOnlyTarget) claimKey(channel, ts string) string {
	sid := t.claimSessionID
	if sid == "" {
		sid = t.binding.SessionID
	}
	return mentionOnlyDeliveryClaimKey(sid, channel, ts)
}

// selectMentionOnlyTargets applies the delivery rules documented at the
// top of this file. Order of the result follows the binding order.
func selectMentionOnlyTargets(in mentionOnlyInput) []mentionOnlyTarget {
	var out []mentionOnlyTarget
	for _, b := range in.bindings {
		reason := ""
		switch {
		case in.botMentioned:
			reason = mentionOnlyReasonBotMention
		case in.target != "" && ((b.Handle != "" && strings.EqualFold(in.target, b.Handle)) ||
			(in.aliasedSessionID != "" && b.matchesSession(in.aliasedSessionID))):
			reason = mentionOnlyReasonHandle
		case in.isThreadReply && threadPostedBySession(in, b):
			reason = mentionOnlyReasonOwnThread
		}
		if reason == "" {
			continue
		}
		if in.aliasLegDelivers && b.matchesSession(in.aliasedSessionID) {
			// The alias injection IS this session's delivery.
			continue
		}
		out = append(out, mentionOnlyTarget{binding: b, reason: reason})
	}
	return out
}

func threadPostedBySession(in mentionOnlyInput, b mentionOnlyBinding) bool {
	if in.threadKnown {
		for _, s := range in.threadPosters {
			if b.matchesSession(s) {
				return true
			}
		}
		return false
	}
	return in.botPostedInThread
}

// threadHasOwnBotPost reports whether any message in replies that precedes
// currentTS (the thread root included) was authored by botUserID. Slack's
// conversations.replies returns oldest-first; ts values are decimal
// strings of equal epoch width, so a lexical comparison orders them.
func threadHasOwnBotPost(replies []slackThreadMessage, botUserID, currentTS string, ignore ...func(string) bool) bool {
	if botUserID == "" {
		return false
	}
	for _, m := range replies {
		if len(ignore) > 0 && ignore[0] != nil && ignore[0](m.TS) {
			continue
		}
		if m.TS == "" || m.TS == currentTS || (currentTS != "" && m.TS > currentTS) {
			continue
		}
		if m.User == botUserID {
			return true
		}
	}
	return false
}

// --- injection ---------------------------------------------------------------

func mentionOnlyDeliveryClaimKey(sessionID, channel, ts string) string {
	return "mention-only|" + sessionID + "|" + channel + "|" + ts
}

// formatMentionOnlyReminder renders the system reminder the lane injects.
// Every interpolated field is neutralized so a workspace member cannot
// forge a </system-reminder> boundary (cby.33 contract, same as the
// alias dispatcher). Standing instructions live in slack-v0.template.md;
// reason and handle are routing metadata, not repeated message text.
func formatMentionOnlyReminder(cfg config, msg externalInboundMessage, _, _ string) string {
	return formatRoomReminder(cfg, msg, "mention-only room")
}

func formatRoomReminder(cfg config, msg externalInboundMessage, kind string) string {
	msg = redactInboundMessage(msg)
	attachmentsBlock := ""
	if len(msg.Attachments) > 0 {
		var ab strings.Builder
		fmt.Fprintf(&ab, "\nAttachments (%d) — saved to local disk; Read the file:// path to view:\n", len(msg.Attachments))
		for i, att := range msg.Attachments {
			name := filepath.Base(strings.TrimPrefix(att.URL, "file://"))
			fmt.Fprintf(&ab, "  %d. %s (%s): %s\n",
				i+1,
				neutralizeMarkupBoundaries(name),
				neutralizeMarkupBoundaries(att.MIMEType),
				neutralizeMarkupBoundaries(att.URL))
		}
		attachmentsBlock = ab.String()
	}
	sender := msg.Actor.ID
	if msg.Actor.DisplayName != "" && msg.Actor.DisplayName != msg.Actor.ID {
		// On one line: a look goes by the end of this one (mentionOnlyMatch).
		sender = strings.Join(strings.Fields(msg.Actor.DisplayName), " ") + " (" + msg.Actor.ID + ")"
	}
	replyThreadTS := msg.ProviderMessageID
	if msg.ReplyToMessageID != "" && msg.ReplyToMessageID != msg.ProviderMessageID {
		replyThreadTS = msg.ReplyToMessageID
	}
	channelID := neutralizeMarkupBoundaries(msg.Conversation.ConversationID)
	if cfg.minimalInjection() {
		return "<system-reminder>\n" + neutralizeMarkupBoundaries(minimalDispatchText(cfg, msg)) + attachmentsBlock + "\nreply-to " + neutralizeMarkupBoundaries(replyThreadTS) + "\n</system-reminder>"
	}
	return fmt.Sprintf(
		"<system-reminder>\n"+
			"Slack %s delivery: %s in %s (ts=%s; thread=%s)\n\n"+
			"%s\n"+
			"%s"+
			"\n"+
			"Reply: gc slack publish-to-channel --conversation-id %s --thread-ts %s --body-file <file>\n"+
			"</system-reminder>",
		kind, neutralizeMarkupBoundaries(sender),
		neutralizeMarkupBoundaries(channelDisplay(cfg, msg.Conversation.ConversationID)),
		neutralizeMarkupBoundaries(msg.ProviderMessageID),
		neutralizeMarkupBoundaries(replyThreadTS),
		neutralizeMarkupBoundaries(msg.Text),
		attachmentsBlock,
		channelID,
		neutralizeMarkupBoundaries(replyThreadTS),
	)
}

// mentionOnlyInbound is the lane's copy of the legacy dispatcher's inbound.
// The reminder lists inbound.Attachments — the DOWNLOADED files only — so
// when any download failed (or INBOUND_FILE_STORE is unset) the copy carries
// the channel path's files block instead, which names every file; a
// file-only follow-up must not arrive as a blank reminder (codex r7 P2).
func mentionOnlyInbound(inbound externalInboundMessage, files []slackFile, filesBlock string) externalInboundMessage {
	if filesBlock == "" || len(inbound.Attachments) == len(files) {
		return inbound
	}
	// The files block retains successful downloads even when another file
	// failed. Preserve their provenance before removing the structured list
	// so reminder redaction keeps those local paths usable.
	inbound.trustedFilePaths = append([]string(nil), inbound.trustedFilePaths...)
	for _, att := range inbound.Attachments {
		if strings.HasPrefix(att.URL, "file:///") {
			inbound.trustedFilePaths = append(inbound.trustedFilePaths, att.URL)
		}
	}
	inbound.Attachments = nil
	if strings.TrimSpace(inbound.Text) == "" {
		inbound.Text = filesBlock
	} else {
		inbound.Text += "\n\n" + filesBlock
	}
	return inbound
}

// mentionOnlyConfirmOutcome is what one wait for an accepted (HTTP 202)
// session message learned on gc's event stream.
type mentionOnlyConfirmOutcome int

const (
	// mentionOnlyConfirmFailed: gc concluded the request failed. A new POST
	// is safe only when gc stopped before the paste; after any other failure
	// the text may stand in the input line.
	mentionOnlyConfirmFailed mentionOnlyConfirmOutcome = iota
	// mentionOnlyConfirmDelivered: gc concluded the request delivered.
	mentionOnlyConfirmDelivered
	// mentionOnlyConfirmUncertain: the wait ended without gc's result
	// (stream error, disconnect, timeout, shutdown). The request may still
	// deliver: asking again is safe, a second POST is not (gp-00be item 2).
	mentionOnlyConfirmUncertain
)

// mentionOnlyAsyncConfirm awaits the terminal result of a 202-accepted
// session.message request.
// For a delivered one detail is gc's id of the session that got it, when the
// result names it.
type mentionOnlyAsyncConfirm func(requestID, eventCursor string, wait time.Duration) (detail string, outcome mentionOnlyConfirmOutcome)

// mentionOnlyAcceptance names an accepted session.message request, so its
// result can be asked for again.
type mentionOnlyAcceptance struct {
	id, cursor string
}

// mentionOnlyPost is what one injection attempt learned.
type mentionOnlyPost struct {
	// receipt is gc's synchronous delivery receipt (zero when gc emits none).
	receipt deliveryReceipt
	// accepted: gc took the injection — a synchronous answer whose receipt
	// the caller judges, or a 202 whose request concluded delivered.
	accepted bool
	// asyncConfirmed distinguishes a delivered event from a synchronous
	// acceptance with an absent or unreadable receipt.
	asyncConfirmed bool
	// gave is gc's id of the session that it gave the text to, "" when its answer has none.
	gave string
	// landed: a look found the line in the session's transcript.
	landed bool
	// uncertain: gc accepted the injection (202) and nobody learned whether
	// it landed. request names it when it can be asked about again; nil
	// means the acceptance named nothing to wait for.
	uncertain bool
	request   *mentionOnlyAcceptance
	// refused: gc certainly put nothing into the session, and a later post
	// may succeed. inPane, with uncertain: the text may stand in the input
	// line, so it is never posted again. detail is what gc said.
	refused bool
	inPane  bool
	// failed, with uncertain: gc named the end of the post, but not in words
	// that prove that nothing was pasted.
	failed bool
	// over: the line is not in the session and is not posted again, because gc
	// will never take it, or because its time is up.
	over   bool
	detail string
}

// postMentionOnlyInjection injects body into sessionID via gc's session-
// message endpoint — mirrors dispatchToAliasedSession's transport contract.
// A 202 is gc's ASYNCHRONOUS acceptance (status accepted + request_id +
// event_cursor): the injection has not reached the session yet. With a
// confirm hook the terminal result is awaited: delivered is accepted, a
// failed one is not (codex r6 P1), and a wait that learned nothing is
// uncertain — the request may still land, so it is never posted again
// (gp-00be item 2). Every lane passes a hook (mentionOnlyConfirmFor); a nil
// hook lets acceptance stand.
func postMentionOnlyInjection(cfg config, sessionID, body string, confirm mentionOnlyAsyncConfirm, journalMessages ...externalInboundMessage) (p mentionOnlyPost) {
	started := time.Now().UTC()
	acceptedTransport, confirmed := false, false
	defer func() {
		if !acceptedTransport || len(journalMessages) == 0 {
			return
		}
		r := p.receipt
		if confirmed {
			r.status = "delivered"
		}
		msg := journalMessages[0]
		msg.injectionStartedAt = started
		cfg.inboundJournal.recordDirect(cfg, msg, r, sessionID, body)
	}()
	payload, _ := json.Marshal(gcSessionMessageRequest{Message: body})
	target := fmt.Sprintf("%s/v0/city/%s/session/%s/messages",
		cfg.gcAPIBase, url.PathEscape(cfg.cityName), url.PathEscape(sessionID))
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		log.Printf("mention-only dispatch: build request: %v", err)
		return mentionOnlyPost{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GC-Request", "gc-slack-adapter-mention-only")
	req.Header.Set("X-GC-Delivery-Receipt", "require")
	resp, err := gcForwardClient.Do(req)
	if err != nil {
		log.Printf("mention-only dispatch: POST %s: %v", target, err)
		if neverSent(err) {
			return mentionOnlyPost{refused: true, detail: "POST: " + err.Error()}
		}
		return mentionOnlyPost{uncertain: true, detail: "POST: " + err.Error()}
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, deliveryReceiptBodyLimit))
	if resp.StatusCode >= 400 {
		log.Printf("mention-only dispatch: %s -> %s: %s", target, resp.Status, string(respBody))
		detail := boundCompanyAsyncDetail(resp.Status + ": " + string(respBody))
		switch {
		case gcTookNothing(resp, respBody) || gcCityIsDown.Match(respBody):
			return mentionOnlyPost{refused: true, detail: detail}
		case gcCannotTakeIt.Match(respBody) || gcKnowsNoSession.Match(respBody):
			return mentionOnlyPost{over: true, detail: detail}
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout:
			return mentionOnlyPost{uncertain: true, detail: detail}
		}
		return mentionOnlyPost{detail: detail}
	}
	if resp.StatusCode == http.StatusAccepted && confirm != nil {
		acceptedTransport = true
		var accepted companyAsyncAccepted
		if readErr == nil {
			readErr = json.Unmarshal(respBody, &accepted)
		}
		requestID, cursor, err := normalizeCompanyAsyncAcceptance(accepted)
		if readErr != nil || err != nil {
			// gc took the injection and named no request to ask about:
			// it may still land, so it is not posted again (D2).
			log.Printf("mention-only dispatch: session=%s 202 without a usable acceptance (%v / %v) — gc took it and nothing can say whether it landed; not re-posting", sessionID, readErr, err)
			return mentionOnlyPost{uncertain: true, detail: "gc took the injection and named no request to ask about"}
		}
		return awaitMentionOnlyRequest(sessionID, confirm, mentionOnlyAcceptance{id: requestID, cursor: cursor}, companyAsyncResultTimeout, &confirmed)
	}
	acceptedTransport = true
	if readErr != nil {
		log.Printf("mention-only dispatch: session=%s accepted; receipt unreadable: %v", sessionID, readErr)
		return mentionOnlyPost{accepted: true}
	}
	receipt := parseDeliveryReceipt(respBody)
	gave := ""
	if ids := receiptHandoffSessions(receipt); len(ids) == 1 {
		gave = ids[0]
	}
	return mentionOnlyPost{receipt: receipt, accepted: true, gave: gave}
}

// awaitMentionOnlyRequest asks gc for the result of an accepted request.
// confirmed, when non-nil, is set on a delivered result.
func awaitMentionOnlyRequest(sessionID string, confirm mentionOnlyAsyncConfirm, request mentionOnlyAcceptance, wait time.Duration, confirmed *bool) mentionOnlyPost {
	detail, outcome := confirm(request.id, request.cursor, wait)
	switch outcome {
	case mentionOnlyConfirmDelivered:
		if confirmed != nil {
			*confirmed = true
		}
		return mentionOnlyPost{accepted: true, asyncConfirmed: true, gave: detail}
	case mentionOnlyConfirmUncertain:
		log.Printf("mention-only dispatch: session=%s async request %s: result unknown (%s) — gc accepted it; asking again later, never posting a second copy", sessionID, request.id, detail)
		return mentionOnlyPost{uncertain: true, request: &request, detail: detail}
	default:
		log.Printf("mention-only dispatch: session=%s async request %s did not conclude delivered: %s", sessionID, request.id, detail)
		switch {
		case companyRefusedBeforePaste.MatchString(detail):
			return mentionOnlyPost{refused: true, detail: detail}
		case gcCannotTakeIt.MatchString(detail):
			return mentionOnlyPost{over: true, detail: detail}
		}
		return mentionOnlyPost{uncertain: true, inPane: gcPasted(detail), failed: !gcPasted(detail), detail: detail}
	}
}

// mentionOnlyConfirmFor returns the confirmation hook for cfg: the company
// gateway's event-stream await (confirmMentionOnlyAsync), which needs only
// gc's API base and the city name. The legacy (non-company) lane uses it
// too — without it a 202 whose request then failed committed the delivery
// claim, the Slack twin was skipped on it, and the session received nothing
// (citadel gate r5). A cfg with no gateway wired (tests) gets a bare one.
func mentionOnlyConfirmFor(cfg config) mentionOnlyAsyncConfirm {
	g := cfg.companyGateway
	if g == nil {
		g = &companyGateway{cfg: cfg}
	}
	return g.confirmMentionOnlyAsync
}

// mentionOnlyLane is one lane's hooks into the shared injection path.
type mentionOnlyLane struct {
	// name prefixes the lane's log lines.
	name    string
	confirm mentionOnlyAsyncConfirm
	// onLost runs once for each target this path stopped working on
	// without a delivery: gc had no route, a held receipt ended lost,
	// an acceptance stayed unconfirmed, or the retry ladder ran out.
	// nil: the log line and the ⚠️ are the record.
	onLost func(t mentionOnlyTarget)
	// person: the lane carries a person's line. It is tried until it lands,
	// and gateway mails about it when it is late.
	person  bool
	gateway *companyGateway
	// durable: a receipt keeps the lines that a shutdown cuts off.
	durable bool
	// onOpen, when set, records what the next start has to know about a line
	// that is typed, or that was told about.
	onOpen func(t mentionOnlyTarget)
	// seat: the copy is a named seat's. onOpen hears every step of it, the lane goes on for
	// the whole day, and what it cannot post is the keeper's to end (seat_keeper.go).
	seat bool
	// ownCopy, when set, says whether the session has a copy of its own of the line
	// (seat_keeper.go). Such a target gets none here.
	ownCopy func(session string) (own, known bool)
	// mayPost, when set, is asked at the last moment before a post, and puts on record that
	// the copy goes out. Somebody can end the copy meanwhile, or edit the line.
	mayPost func(t mentionOnlyTarget) bool
	// tell, when set, hears of a late line at every step, in place of the lane's own mail. told
	// says that somebody knows already.
	tell func(f lateLineFacts, told bool) (knows bool)
	// waitsFor, when set, reports an older line that goes first, of whichever road.
	waitsFor func() bool
}

// mayPostAgain puts on a named seat's record that its copy counts as not posted, and why,
// before it is posted once more.
func (l mentionOnlyLane) mayPostAgain(t *mentionOnlyTarget, why string) {
	if l.seat {
		t.detail = why
		l.keep(*t)
	}
}

// looksForReading reports a lane whose line is delivered when the session's
// transcript shows it, and not when gc typed it. A bot's line keeps gc's word.
func (l mentionOnlyLane) looksForReading() bool {
	return l.person && l.gateway != nil && !l.gateway.assumeRead
}

// watch is the mark of the lane's lines in the inbound journal.
func (l mentionOnlyLane) watch() string {
	switch {
	case !l.looksForReading():
		return ""
	case l.durable:
		return laneOnReceipt
	}
	return adapterRun
}

func (l mentionOnlyLane) keep(t mentionOnlyTarget) {
	if l.onOpen != nil {
		l.onOpen(t)
	}
}

func (l mentionOnlyLane) lost(t mentionOnlyTarget) {
	if l.onLost != nil {
		l.onLost(t)
	}
}

// mentionOnlyLaneFor is a lane with cfg's confirmation hook.
func mentionOnlyLaneFor(cfg config, name string, onLost func(mentionOnlyTarget)) mentionOnlyLane {
	return mentionOnlyLane{name: name, confirm: mentionOnlyConfirmFor(cfg), onLost: onLost, gateway: cfg.companyGateway}
}

// mentionOnlyOutcomes sorts the targets of one run by what happened to them.
type mentionOnlyOutcomes struct {
	// delivered: gc delivered the injection (or took it with no receipt to
	// judge). The record is confirmed.
	delivered []mentionOnlyTarget
	// failed: definitely not delivered. Claim released, record removed,
	// ⚠️ added; the retry ladder posts it again.
	failed []mentionOnlyTarget
	// settled: skipped on a COMMITTED claim — another copy of the origin
	// in this process saw gc deliver it.
	settled []mentionOnlyTarget
	// own: not posted here, because the session has a copy of its own of the
	// line (mentionOnlyLane.ownCopy).
	own []mentionOnlyTarget
	// held: gc answered "pending". The claim is committed (a twin must not
	// post a second copy), the record stays provisional, and the receipt
	// follow-up settles it (gp-00be item 1).
	held []mentionOnlyTarget
	// ended: not delivered and never posted again — gc had no route, or it
	// took the injection and nothing could say whether it landed. Claim
	// committed, ⚠️ added, lane.onLost has run.
	ended []mentionOnlyTarget
	// uncertain: the lane is not done with the target: gc refused it before
	// the paste, or nobody knows yet how its post ended. The claim stays
	// held, so a twin waits instead of posting (mention_only_open.go).
	uncertain []mentionOnlyTarget
}

func (o *mentionOnlyOutcomes) add(r mentionOnlyOutcomes) {
	o.delivered = append(o.delivered, r.delivered...)
	o.failed = append(o.failed, r.failed...)
	o.settled = append(o.settled, r.settled...)
	o.own = append(o.own, r.own...)
	o.held = append(o.held, r.held...)
	o.ended = append(o.ended, r.ended...)
	o.uncertain = append(o.uncertain, r.uncertain...)
}

// mentionOnlyConfirmHold bounds how long a legacy-lane event waits for the
// lane's first attempt before its channel copy proceeds (processSlackEvent).
// Covers a healthy POST + confirmation; package-level so tests can shorten it.
var mentionOnlyConfirmHold = 10 * time.Second

// retryMentionOnlyFailed works o's failed and uncertain targets until none is
// left or shutdown begins, at the pace of companyMentionOnlyRetryBackoff, whose
// last step repeats. A failed injection, which gc rejected on its merits,
// released its claim and is posted again once per step: a twin or duplicate
// delivery arriving meanwhile takes the claim itself, and this loop then skips
// that target on its committed claim and counts it settled. After the last
// step lane.onLost runs for every target still failed. An uncertain one goes
// on until it is delivered or given up (keepMentionOnlyOpen). One that
// shutdown cuts off stays uncertain in the result, marked with the ⚠️.
func retryMentionOnlyFailed(cfg config, lane mentionOnlyLane, o mentionOnlyOutcomes, inbound externalInboundMessage) mentionOnlyOutcomes {
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	steps := companyMentionOnlyRetryBackoff
	for attempt := 0; len(steps) > 0; attempt++ {
		var again []mentionOnlyTarget
		if attempt < len(steps) {
			again = append(again, o.failed...)
		}
		if again = append(again, o.uncertain...); len(again) == 0 {
			break
		}
		if !mentionOnlySleep(cfg, retryLadderDelay(steps, attempt, 0)) {
			log.Printf("%s chan=%s ts=%s %d injection(s) still failed or unconfirmed at shutdown — retries stopped", lane.name, channel, ts, len(o.failed)+len(o.uncertain))
			break
		}
		log.Printf("%s chan=%s ts=%s going on with %d injection(s), %d of them open (attempt %d)",
			lane.name, channel, ts, len(again), len(o.uncertain), attempt+1)
		if attempt < len(steps) {
			o.failed = nil
		}
		o.uncertain = nil
		o.add(deliverMentionOnlyOutcomes(cfg, again, inbound, lane))
	}
	stopped := cfg.draining != nil && cfg.draining.Load()
	// The next start goes on with a line that was typed: the lane by the receipt,
	// or the observer of ingested lines, which finds it in the journal. It would
	// not know of a sign that this run set, and not take it off again.
	// The copy that waited for another one's claim leaves both to that one.
	carriedOn := func(t mentionOnlyTarget) bool {
		observed := cfg.inboundJournal != nil && !ingestionObserverDisabled()
		return stopped && t.open != nil && (t.waited() || (t.open.typed() && (lane.durable || observed)))
	}
	for _, t := range o.uncertain {
		if !carriedOn(t) {
			markMentionOnlyMiss(cfg, channel, ts, t.binding.SessionID)
		}
		cfg.channelClaims.forget(t.claimKey(channel, ts)) // a waiting twin ends too
	}
	for _, t := range append(slices.Clone(o.failed), o.uncertain...) {
		if carriedOn(t) || (stopped && lane.durable) {
			lane.lost(t) // the next start goes on with it
			continue
		}
		lane.ended(cfg, t, inbound, t.detail, t.open != nil && !t.open.postedAt.IsZero())
	}
	return o
}

// ownThreadScanLimit is the page size of the ownership fallback. It follows
// cursors until it finds an own post or exhausts the thread; context-window
// retention must never erase evidence used to route a mention-only reply.
const ownThreadScanLimit = 200

// mentionOnlyScanMinRefetch is the reply count at which a preamble fetch
// capped at limit may have been truncated.
func mentionOnlyScanMinRefetch(limit int) int {
	if limit <= 0 {
		limit = defaultThreadContextLimit
	}
	return limit
}

// recordAliasDeliveryForMentionOnly logs an alias-leg injection under any
// mention-only binding for the same session, so the pack scripts' latest-
// inbound resolution sees it (the alias leg skipped the lane's own
// injection, and no gc event exists for a non-member; codex r1 P2).
func recordAliasDeliveryForMentionOnly(cfg config, bindings []mentionOnlyBinding, aliasedSessionID string, inbound externalInboundMessage, provisional ...bool) {
	if cfg.mentionOnlyDeliveries == nil || aliasedSessionID == "" {
		return
	}
	for _, b := range bindings {
		if !b.matchesSession(aliasedSessionID) {
			continue
		}
		cfg.mentionOnlyDeliveries.record(b, mentionOnlyDelivery{
			SessionID:   b.SessionID,
			ChannelID:   inbound.Conversation.ConversationID,
			TS:          inbound.ProviderMessageID,
			ThreadTS:    inbound.ReplyToMessageID,
			Reason:      mentionOnlyReasonHandle,
			ReceivedAt:  inbound.ReceivedAt,
			Provisional: len(provisional) > 0 && provisional[0],
		})
	}
}

// forgetAliasDeliveryForMentionOnly is the rollback of
// recordAliasDeliveryForMentionOnly for an alias injection gc rejected.
func forgetAliasDeliveryForMentionOnly(cfg config, bindings []mentionOnlyBinding, aliasedSessionID string, inbound externalInboundMessage) {
	if cfg.mentionOnlyDeliveries == nil || aliasedSessionID == "" {
		return
	}
	for _, b := range bindings {
		if b.matchesSession(aliasedSessionID) {
			cfg.mentionOnlyDeliveries.remove(b, inbound.Conversation.ConversationID, inbound.ProviderMessageID)
		}
	}
}

// deliverMentionOnlyOutcomes injects one reminder per target, with a
// per-(session, channel, ts) claim collapsing Slack's twin deliveries.
// A failed injection releases its claim (a parked twin or Slack redelivery
// retries it), logs, and marks the message with ⚠️ so the human sees the
// session was not reached; the marker is removed when a later attempt
// reaches every session it stood for (mentionOnlyFailureMarks). gc's
// asynchronous 202 is awaited to its terminal result before the claim
// commits, exactly as in the company lane (citadel gate r5). The caller
// owns the retry of failed and uncertain targets (retryMentionOnlyFailed).
//
// Targets are independent sessions and run concurrently (bounded by the
// room's mention-only bindings): gc concludes an injection at the session's
// next idle boundary, and one busy session must not hold the others' copies
// behind its confirmation (codex r7 P2). Results keep the target order.
func deliverMentionOnlyOutcomes(cfg config, targets []mentionOnlyTarget, inbound externalInboundMessage, lane mentionOnlyLane) mentionOnlyOutcomes {
	if len(targets) <= 1 {
		return deliverMentionOnlyEach(cfg, targets, inbound, lane)
	}
	results := make([]mentionOnlyOutcomes, len(targets))
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = deliverMentionOnlyEach(cfg, targets[i:i+1], inbound, lane)
		}(i)
	}
	wg.Wait()
	var out mentionOnlyOutcomes
	for _, r := range results {
		out.add(r)
	}
	return out
}

// deliverMentionOnlyEach runs the targets one after the other.
func deliverMentionOnlyEach(cfg config, targets []mentionOnlyTarget, inbound externalInboundMessage, lane mentionOnlyLane) (out mentionOnlyOutcomes) {
	channel := inbound.Conversation.ConversationID
	ts := inbound.ProviderMessageID
	inbound.injectionLane = lane.watch()
	for _, t := range targets {
		key := t.claimKey(channel, ts)
		body := formatMentionOnlyReminder(cfg, inbound, t.reason, t.binding.Handle)
		if t.open == nil && lane.ownCopy != nil {
			if own, known := lane.ownCopy(t.binding.SessionID); own || !known {
				if own {
					log.Printf("mention-only: session=%s chan=%s ts=%s has its own copy, as a seat that the line names", t.binding.SessionID, channel, ts)
					out.own = append(out.own, t)
				} else { // the adapter stops
					out.failed = append(out.failed, t)
				}
				continue
			}
		}
		if t.open == nil {
			proceed, wait := cfg.channelClaims.begin(key)
			skipped, waited := false, false
			for !proceed {
				if wait == nil {
					log.Printf("mention-only: session=%s chan=%s ts=%s already delivered by same-ts twin — skipped",
						t.binding.SessionID, channel, ts)
					skipped = true
					break
				}
				<-wait
				waited = true
				proceed, wait = cfg.channelClaims.begin(key)
			}
			if skipped {
				out.settled = append(out.settled, t)
				continue
			}
			if waited && cfg.draining != nil && cfg.draining.Load() {
				// The copy it waited for was cut off by the shutdown, and may
				// have posted the line.
				cfg.channelClaims.forget(key)
				t.open = &mentionOnlyOpen{since: mentionOnlyNow(), postedAt: mentionOnlyNow(), waited: true}
				out.uncertain = append(out.uncertain, t)
				continue
			}
			// The anchor is logged BEFORE the POST (codex r3 P2): gc can
			// hand the reminder to the session — and the session can run
			// the prescribed react/reply — before the HTTP response
			// returns here. It stays provisional until gc establishes the
			// delivery (gp-00be item 1); a rejected injection rolls it
			// back below.
			cfg.mentionOnlyDeliveries.record(t.binding, mentionOnlyDelivery{
				SessionID:   t.binding.SessionID,
				ChannelID:   channel,
				TS:          ts,
				ThreadTS:    inbound.ReplyToMessageID,
				Reason:      t.reason,
				ReceivedAt:  inbound.ReceivedAt,
				Provisional: true,
			})
			t.cutBefore = t.cutBefore || mentionOnlyFailures.behindCut(channel, ts, t.binding.SessionID)
			openMentionOnly(&t, ts, body)
			t.open.onRecord = t.open.onRecord || lane.seat // it says so before each post
		}
		p := stepMentionOnly(cfg, lane, &t, inbound)
		body = t.open.copied // a repost, and a recovery copy after a hold, repeat it with its marks
		verdict := p.receipt.verdict(cfg.deliveryReceiptGate)
		// A named seat's copy is looked for first.
		for attempt := 0; !lane.seat && p.accepted && verdict == receiptUnconfirmed && attempt < deliveryReceiptRepostAttempts && receiptRepostAllowed(cfg); attempt++ {
			log.Printf("mention-only: session=%s chan=%s ts=%s gc did not vouch for the injection (%s) — re-dispatching in place (attempt %d/%d)",
				t.binding.SessionID, channel, ts, p.receipt.logField(verdict), attempt+1, deliveryReceiptRepostAttempts)
			p = postMentionOnlyInjection(cfg, t.binding.SessionID, body, lane.confirm, inbound)
			verdict = p.receipt.verdict(cfg.deliveryReceiptGate)
		}
		if p.accepted && !p.landed && (verdict == receiptVouched || verdict == receiptUnsupported) && lane.looksForReading() {
			// The session may read the line at any moment, and its reply must
			// find it: for that, gc's word is enough.
			cfg.mentionOnlyDeliveries.confirm(t.binding, channel, ts, p.gave)
			p = typedMentionOnly(cfg, lane, &t, inbound)
		}
		if lane.seat {
			p = p.forSeat(verdict)
			t.once = t.once || (p.uncertain && verdict == receiptHeld)
		}
		if p.uncertain || p.refused || p.over {
			if !p.over && keepMentionOnlyOpen(cfg, lane, &t, inbound, &p) {
				if lane.seat {
					lane.keep(t)
				}
				out.uncertain = append(out.uncertain, t)
				continue
			}
			if lane.seat {
				cfg.channelClaims.forget(key) // the keeper alone goes on with it
				if (p.refused || p.over) && !t.behindCut() {
					cfg.mentionOnlyDeliveries.remove(t.binding, channel, ts)
				}
				t.detail = p.detail
				out.ended = append(out.ended, t)
				continue
			}
			giveUpMentionOnly(cfg, lane, t, inbound, p)
			out.ended = append(out.ended, t)
			continue
		}
		t.cutBefore = t.behindCut() // the next try and the end mind it
		t.open, t.request, t.detail = nil, nil, p.detail
		if !lane.seat {
			cfg.mentionOnlyOrder.set(t.binding.SessionID, ts, false)
		}
		ok, receipt := p.accepted, p.receipt
		if ok && verdict == receiptUnconfirmed {
			log.Printf("mention-only: UNDELIVERED session=%s chan=%s ts=%s gc accepted the injection but did not vouch that it reached the session — %s",
				t.binding.SessionID, channel, ts, receipt.logField(verdict))
			ok = false
		}
		if !ok {
			cfg.mentionOnlyDeliveries.remove(t.binding, channel, ts)
			// The warning bookkeeping comes BEFORE the claim is released: a
			// twin waiting on the claim can deliver the instant it is free,
			// and its recovered() must find this miss (and its ⚠️ removal
			// must follow the add), or the message keeps a false permanent
			// warning (citadel gate r7 Minor).
			markMentionOnlyMiss(cfg, channel, ts, t.binding.SessionID)
			if t.behindCut() {
				mentionOnlyFailures.leaveDoubt(channel, ts, t.binding.SessionID) // the twin minds it too
			}
			cfg.channelClaims.forget(key)
			log.Printf("mention-only: FAILED session=%s chan=%s ts=%s reason=%s — claim released for a twin/redelivery retry",
				t.binding.SessionID, channel, ts, t.reason)
			out.failed = append(out.failed, t)
			continue
		}
		switch verdict {
		case receiptNoRoute:
			// gc had no session to deliver to (D1): no destination, and no
			// re-post — a second POST resolves the same empty route. The
			// claim commits so a twin does not try either.
			cfg.channelClaims.commit(key)
			cfg.mentionOnlyDeliveries.remove(t.binding, channel, ts)
			markMentionOnlyMiss(cfg, channel, ts, t.binding.SessionID)
			log.Printf("mention-only: UNDELIVERED session=%s chan=%s ts=%s gc had no route to the session — not re-posting — %s",
				t.binding.SessionID, channel, ts, receipt.logField(verdict))
			lane.ended(cfg, t, inbound, "gc had no route to the session", false)
			out.ended = append(out.ended, t)
			continue
		case receiptHeld:
			// pending=HOLD (gp-32q): gc has not finished trying, and a twin
			// must not post a second copy, so the claim commits. The record
			// stays provisional until the follow-up hears gc conclude.
			cfg.channelClaims.commit(key)
			log.Printf("mention-only: HELD session=%s chan=%s ts=%s thread=%s reason=%s gc accepted the injection and has not finished delivering it — the record stays provisional until gc concludes — %s",
				t.binding.SessionID, channel, ts, inbound.ReplyToMessageID, t.reason, receipt.logField(verdict))
			noteMentionOnlyHold(cfg, lane, t, inbound, body, receipt)
			out.held = append(out.held, t)
			continue
		}
		cfg.channelClaims.commit(key)
		cfg.mentionOnlyDeliveries.confirm(t.binding, channel, ts, p.gave)
		if mentionOnlyFailures.recovered(channel, ts, t.binding.SessionID) {
			clearMentionOnlyDispatchFailure(cfg.slackBotToken, channel, ts)
		}
		log.Printf("mention-only: delivered session=%s chan=%s ts=%s thread=%s reason=%s %s",
			t.binding.SessionID, channel, ts, inbound.ReplyToMessageID, t.reason, receipt.logField(verdict))
		out.delivered = append(out.delivered, t)
	}
	return out
}

// forSeat reads the end of a post of a named seat's copy. Only the look into its session
// says that it landed: gc's "pending" is held and never posted again, and an answer that
// vouches for nothing is looked for. A plain no is one for good.
func (p mentionOnlyPost) forSeat(verdict receiptVerdict) mentionOnlyPost {
	switch {
	case p.landed || p.uncertain || p.refused || p.over:
		return p
	case !p.accepted:
		return mentionOnlyPost{over: true, detail: p.detail}
	case verdict == receiptNoRoute:
		return mentionOnlyPost{over: true, detail: "gc had no route to the session"}
	case verdict == receiptHeld:
		return mentionOnlyPost{uncertain: true, inPane: true, detail: "gc says that it is pending"}
	case verdict == receiptUnconfirmed:
		return mentionOnlyPost{uncertain: true, detail: "gc did not vouch for the post"}
	}
	return p
}

// markMentionOnlyMiss records a session's miss on the message and posts
// its ⚠️ once.
func markMentionOnlyMiss(cfg config, channel, ts, sessionID string) {
	if mentionOnlyFailures.failed(channel, ts, sessionID) {
		reactMentionOnlyDispatchFailure(cfg.slackBotToken, channel, ts)
	}
}

// giveUpMentionOnly ends an open injection without a delivery. It is never
// posted again (a second copy is the duplicate gp-00be item 2 removes); the
// claim commits so a twin does not post one either; the ⚠️, lane.onLost and
// the mail say so. When nobody knows whether it landed the record stays
// provisional, which never outranks the session's confirmed deliveries, gc
// inbounds or company pointers; one gc never took leaves no record.
func giveUpMentionOnly(cfg config, lane mentionOnlyLane, t mentionOnlyTarget, inbound externalInboundMessage, p mentionOnlyPost) {
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	cfg.channelClaims.commit(t.claimKey(channel, ts))
	cfg.mentionOnlyOrder.set(t.binding.SessionID, ts, false)
	notThere := (p.refused || p.over) && !t.behindCut()
	if notThere {
		cfg.mentionOnlyDeliveries.remove(t.binding, channel, ts)
		t.open.postedAt = time.Time{} // mayHaveLanded
	}
	markMentionOnlyMiss(cfg, channel, ts, t.binding.SessionID)
	log.Printf("mention-only: GAVE UP session=%s chan=%s ts=%s known_not_landed=%t — not re-posting, the message carries ⚠️ — %s",
		t.binding.SessionID, channel, ts, notThere, p.detail)
	lane.ended(cfg, t, inbound, p.detail, !notThere)
}

// noteMentionOnlyHold hands a held injection to the receipt follow-up
// (gp-3yg), whose end settles the provisional record (gp-00be item 1): a
// delivery confirms it; a loss or no route removes it, adds the ⚠️ and
// runs lane.onLost. A stuck hold or uncertain recovery stays provisional.
// A lost injection gets the follow-up's one recovery copy: the identical
// reminder to the same session.
func noteMentionOnlyHold(cfg config, lane mentionOnlyLane, t mentionOnlyTarget, inbound externalInboundMessage, body string, receipt deliveryReceipt) {
	session := t.binding.SessionID
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	inbound.injectionLane = "" // the lane is done with it, and the observer is not
	cfg.receiptFollowUps.note(heldDelivery{
		unknownIsInconclusive: true,
		receiptID:             receipt.id,
		observeReceipt: func(r deliveryReceipt) {
			cfg.inboundJournal.recordDirect(cfg, inbound, r, session, body, "concluded")
		},
		leg:     "mention-only",
		channel: channel,
		ts:      ts,
		repost: func() (deliveryReceipt, error) {
			p := postMentionOnlyInjection(cfg, session, body, lane.confirm, inbound)
			switch {
			case p.uncertain:
				return deliveryReceipt{}, fmt.Errorf("%w: mention-only recovery copy to %s was accepted and never confirmed", errReceiptFollowUpStuck, session)
			case !p.accepted:
				return deliveryReceipt{}, fmt.Errorf("mention-only recovery copy to %s failed", session)
			case p.asyncConfirmed:
				// gc confirmed the 202 on its event stream: that is its
				// delivered answer.
				return deliveryReceipt{present: true, status: "delivered"}, nil
			case p.receipt.verdict(cfg.deliveryReceiptGate) == receiptUnsupported:
				return deliveryReceipt{}, fmt.Errorf("%w: mention-only recovery copy to %s has no usable receipt", errReceiptFollowUpStuck, session)
			}
			return p.receipt, nil
		},
		settled: func(s heldSettlement) {
			switch s {
			case heldLanded:
				cfg.mentionOnlyDeliveries.confirm(t.binding, channel, ts)
				if mentionOnlyFailures.recovered(channel, ts, session) {
					clearMentionOnlyDispatchFailure(cfg.slackBotToken, channel, ts)
				}
				log.Printf("mention-only: delivered session=%s chan=%s ts=%s after its hold — record confirmed", session, channel, ts)
			case heldNoRoute, heldLost:
				cfg.mentionOnlyDeliveries.remove(t.binding, channel, ts)
				markMentionOnlyMiss(cfg, channel, ts, session)
				log.Printf("mention-only: UNDELIVERED session=%s chan=%s ts=%s the held injection did not land (%s) — record removed, message marked ⚠️", session, channel, ts, s)
				lane.ended(cfg, t, inbound, "gc held it, and it did not land", false)
			default:
				log.Printf("mention-only: session=%s chan=%s ts=%s gc could not say whether the held injection landed — the record stays provisional", session, channel, ts)
				lane.tellEnded(cfg, t, inbound, "gc held it, and could not say whether it landed", true)
			}
		},
	})
}

// reactMentionOnlyDispatchFailure posts ⚠️ on the message whose mention-only
// injection failed. Best-effort, like the alias dispatcher's marker.
func reactMentionOnlyDispatchFailure(token, channelID, ts string) {
	if token == "" {
		return
	}
	resp, err := postReactionToSlack(token, slackReactionsAddReq{
		Channel:   channelID,
		Name:      "warning",
		Timestamp: ts,
	})
	if err != nil {
		log.Printf("react warning (mention-only dispatch failure): chan=%s ts=%s: %v", channelID, ts, err)
		return
	}
	if !resp.OK {
		log.Printf("react warning (mention-only dispatch failure): chan=%s ts=%s: slack error=%s", channelID, ts, resp.Error)
	}
}

// clearMentionOnlyDispatchFailure removes the ⚠️ once every session the
// marker stood for has been reached after all. Best-effort.
func clearMentionOnlyDispatchFailure(token, channelID, ts string) {
	if token == "" {
		return
	}
	resp, err := removeReactionFromSlack(token, slackReactionsAddReq{
		Channel:   channelID,
		Name:      "warning",
		Timestamp: ts,
	})
	if err != nil {
		log.Printf("clear warning (mention-only delivered on retry): chan=%s ts=%s: %v", channelID, ts, err)
		return
	}
	if !resp.OK && resp.Error != "no_reaction" {
		log.Printf("clear warning (mention-only delivered on retry): chan=%s ts=%s: slack error=%s", channelID, ts, resp.Error)
	}
}

// mentionOnlyFailureMarks remembers which sessions a message's ⚠️ stands
// for, so the marker is posted once and removed when a later attempt — the
// company lane's in-place retry, the app_mention twin, a Slack redelivery —
// reaches the last of them. Without it a first-attempt failure left a
// permanent false "session not reached" marker on a message that was
// delivered seconds later (citadel Fable read r1). In-memory: a restart
// forgets the marks and leaves the ⚠️ standing, the conservative side.
type mentionOnlyFailureMarks struct {
	mu sync.Mutex
	m  map[string]map[string]bool // message, then missed session: a copy may stand behind a cut
}

const mentionOnlyFailureMarksMax = 2048

var mentionOnlyFailures = &mentionOnlyFailureMarks{m: make(map[string]map[string]bool)}

// failed records the miss; true when the message has no marker yet.
func (f *mentionOnlyFailureMarks) failed(channel, ts, sessionID string) (first bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := channel + "|" + ts
	set, ok := f.m[key]
	if !ok {
		if len(f.m) >= mentionOnlyFailureMarksMax {
			f.m = make(map[string]map[string]bool)
		}
		set = make(map[string]bool)
		f.m[key] = set
	}
	if _, missed := set[sessionID]; !missed {
		set[sessionID] = false
	}
	return !ok
}

// rename gives a miss that was noted under a name to the session that gc has for it.
func (f *mentionOnlyFailureMarks) rename(channel, ts, name, session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set := f.m[channel+"|"+ts]
	if doubt, missed := set[name]; missed && name != session {
		delete(set, name)
		set[session] = set[session] || doubt
	}
}

// has reports a miss that is on record for the session.
func (f *mentionOnlyFailureMarks) has(channel, ts, sessionID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, missed := f.m[channel+"|"+ts][sessionID]
	return missed
}

// leaveDoubt notes on a session's miss that a copy may stand behind a cut
// (lineHidden), for the twin that takes the released claim; behindCut reads it.
func (f *mentionOnlyFailureMarks) leaveDoubt(channel, ts, sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if set := f.m[channel+"|"+ts]; set != nil {
		set[sessionID] = true
	}
}

func (f *mentionOnlyFailureMarks) behindCut(channel, ts, sessionID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[channel+"|"+ts][sessionID]
}

// recovered drops the session's miss; true when it was the last one the
// message's marker stood for.
func (f *mentionOnlyFailureMarks) recovered(channel, ts, sessionID string) (cleared bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := channel + "|" + ts
	set := f.m[key]
	if _, missed := set[sessionID]; !missed {
		return false
	}
	delete(set, sessionID)
	if len(set) > 0 {
		return false
	}
	delete(f.m, key)
	return true
}

// --- admin endpoints -----------------------------------------------------------

type mentionOnlyRequest struct {
	ChannelID   string `json:"channel_id"`
	SessionID   string `json:"session_id"`
	SessionName string `json:"session_name,omitempty"`
	Handle      string `json:"handle,omitempty"`
	// Aliases: the session's further gc identifiers (see mentionOnlyBinding).
	Aliases []string `json:"aliases,omitempty"`
}

type mentionOnlyReceipt struct {
	Stored    bool               `json:"stored"`
	Removed   bool               `json:"removed,omitempty"`
	Existed   bool               `json:"existed,omitempty"`
	ChannelID string             `json:"channel_id"`
	Binding   mentionOnlyBinding `json:"binding,omitempty"`
}

// handleMentionOnlyBind serves POST /mention-only.
func handleMentionOnlyBind(reg *mentionOnlyRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req mentionOnlyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf("decode: %v", err), http.StatusBadRequest)
			return
		}
		channel := strings.TrimSpace(req.ChannelID)
		b := mentionOnlyBinding{SessionID: req.SessionID, SessionName: req.SessionName, Handle: req.Handle, Aliases: req.Aliases}
		if channel == "" || strings.TrimSpace(b.SessionID) == "" {
			http.Error(w, "channel_id and session_id are required", http.StatusBadRequest)
			return
		}
		if reg == nil {
			http.Error(w, "mention-only registry not configured", http.StatusServiceUnavailable)
			return
		}
		if err := reg.Set(channel, b); err != nil {
			log.Printf("mention-only store error: %v", err)
			http.Error(w, "store failed", http.StatusInternalServerError)
			return
		}
		log.Printf("mention-only bind: channel=%s session=%q name=%q handle=%q",
			channel, strings.TrimSpace(b.SessionID), strings.TrimSpace(b.SessionName), strings.TrimSpace(strings.TrimPrefix(b.Handle, "@")))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mentionOnlyReceipt{
			Stored:    true,
			ChannelID: channel,
			Binding: mentionOnlyBinding{
				SessionID:   strings.TrimSpace(b.SessionID),
				SessionName: strings.TrimSpace(b.SessionName),
				Handle:      strings.TrimSpace(strings.TrimPrefix(b.Handle, "@")),
			},
		})
	}
}

// handleMentionOnlyDelete serves DELETE /mention-only?channel_id=&session_id=.
func handleMentionOnlyDelete(reg *mentionOnlyRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		channel := strings.TrimSpace(r.URL.Query().Get("channel_id"))
		session := strings.TrimSpace(r.URL.Query().Get("session_id"))
		if channel == "" || session == "" {
			var req mentionOnlyRequest
			if r.ContentLength > 0 {
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, fmt.Sprintf("decode: %v", err), http.StatusBadRequest)
					return
				}
				if channel == "" {
					channel = strings.TrimSpace(req.ChannelID)
				}
				if session == "" {
					session = strings.TrimSpace(req.SessionID)
				}
			}
		}
		if channel == "" || session == "" {
			http.Error(w, "channel_id and session_id are required (?channel_id=&session_id= or JSON body)", http.StatusBadRequest)
			return
		}
		if reg == nil {
			http.Error(w, "mention-only registry not configured", http.StatusServiceUnavailable)
			return
		}
		existed, err := reg.Delete(channel, session)
		if err != nil {
			log.Printf("mention-only delete error: %v", err)
			http.Error(w, "store failed", http.StatusInternalServerError)
			return
		}
		log.Printf("mention-only unbind: channel=%s session=%q existed=%v", channel, session, existed)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mentionOnlyReceipt{Removed: true, Existed: existed, ChannelID: channel})
	}
}

// handleMentionOnlyList serves GET /mention-only[?channel_id=].
func handleMentionOnlyList(reg *mentionOnlyRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		channel := strings.TrimSpace(r.URL.Query().Get("channel_id"))
		all := reg.All()
		if channel != "" {
			filtered := map[string][]mentionOnlyBinding{}
			if list, ok := all[channel]; ok {
				filtered[channel] = list
			}
			all = filtered
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"channels": all})
	}
}

// handleMentionOnlyDeliveries serves GET /mention-only/deliveries?session_id=[&ts=].
func handleMentionOnlyDeliveries(logStore *mentionOnlyDeliveryLog) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session := strings.TrimSpace(r.URL.Query().Get("session_id"))
		if session == "" {
			http.Error(w, "session_id is required", http.StatusBadRequest)
			return
		}
		items := logStore.forSession(session)
		if ts := strings.TrimSpace(r.URL.Query().Get("ts")); ts != "" {
			filtered := items[:0:0]
			for _, d := range items {
				if d.TS == ts {
					filtered = append(filtered, d)
				}
			}
			items = filtered
		}
		if items == nil {
			items = []mentionOnlyDelivery{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "room_copies": append([]mentionOnlyDelivery{}, logStore.ofReader(session)...)})
	}
}
