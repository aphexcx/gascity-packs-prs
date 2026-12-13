package main

import (
	"bytes"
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
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjarmak/gc-slack-adapter/internal/neversilent"
)

const (
	ackedDeliveryEnv                = "SLACK_ACKED_DELIVERY"
	defaultGuaranteedDeliveryBound  = 180 * time.Second
	defaultAckedDeliveryPoll        = 5 * time.Second
	defaultAckedDeliveryDrainGate   = 15 * time.Second
	ackedDeliveryRetention          = 7 * 24 * time.Hour
	maxGuaranteedDeliveryBytes      = 1 << 20
	ackedDeliveryProbeTimeout       = 3 * time.Second
	ackedDeliveryEventsDirName      = "acked-delivery"
	ackedDeliveryHealthFileName     = "never-silent-health.json"
	ackedDeliveryPolicyFileName     = "guaranteed_delivery.json"
	ackedDeliveryLedgerFileName     = "ledger.json"
	ackedDeliveryTagPrefix          = "[acked-delivery:"
	ackedDeliveryTagSuffix          = "]"
)

// The two routes a guaranteed row can be handed to its target by (gp-67i4).
// The room route is gc's /extmsg/inbound for the line's conversation; it
// reaches the sessions gc binds to that conversation. The session route is
// the target's own message route (/session/{target}/messages), the one the
// mention-only lane and the alias leg use to reach a session the room's
// route does not: a mention-only binding, an alias to another session, or a
// conversation gc has no session bound for at all.
const (
	ackedRouteRoom    = ""
	ackedRouteSession = "session"
)

// ackedTriggerSessionStart is the trigger of the drain the session's own
// start hook runs: the incarnation it drains for is the session's own word,
// not a read of gc's that can go stale (gp-2nw3).
const ackedTriggerSessionStart = "session_start_hook"

var errAckedSessionRouteRefused = errors.New("the target's own message route refused the hand-off")

// errAckedSessionRouteUndelivered: gc accepted a hand-off to the target's own
// route for later (202) and then did not report it delivered (gp-prdt).
var errAckedSessionRouteUndelivered = errors.New("gc accepted the hand-off to the target's own route and did not report it delivered")

var ackedDeliveryRetryBackoff = []time.Duration{
	time.Second,
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	15 * time.Second,
	30 * time.Second,
}

// ackedDeliveryHealth is published on /healthz ONLY when SLACK_ACKED_DELIVERY=on
// so cities with the feature unset/off emit zero extra /healthz lines.
var ackedDeliveryHealth atomic.Pointer[ackedDeliveryManager]

var excludedGuaranteedSubtypes = map[string]bool{
	"channel_join":    true,
	"channel_leave":   true,
	"channel_topic":   true,
	"channel_purpose": true,
	"message_changed": true,
	"message_deleted": true,
}

type guaranteedDeliveryFile struct {
	PriorityUsers             []string          `json:"priority_users,omitempty"`
	AddressedUsers            []string          `json:"addressed_users,omitempty"`
	OverrideMentionOnly       bool              `json:"override_mention_only,omitempty"`
	AllowPriorityUserBotPosts *bool             `json:"allow_priority_user_bot_posts,omitempty"`
	TargetSession             string            `json:"target_session,omitempty"`
	ChannelTargets            map[string]string `json:"channel_targets,omitempty"`
}

type guaranteedDeliverySnapshot struct {
	priorityUsers             map[string]bool
	addressedUsers            map[string]bool
	overrideMentionOnly       bool
	allowPriorityUserBotPosts bool
	targetSession             string
	channelTargets            map[string]string
}

type guaranteedDeliveryRegistry struct {
	mu       sync.RWMutex
	diskPath string
	snap     guaranteedDeliverySnapshot
}

func defaultGuaranteedSnapshot() guaranteedDeliverySnapshot {
	return guaranteedDeliverySnapshot{
		priorityUsers:             map[string]bool{},
		addressedUsers:            map[string]bool{},
		allowPriorityUserBotPosts: true,
		channelTargets:            map[string]string{},
	}
}

func newGuaranteedDeliveryRegistry(diskPath string) (*guaranteedDeliveryRegistry, error) {
	r := &guaranteedDeliveryRegistry{
		diskPath: diskPath,
		snap:     defaultGuaranteedSnapshot(),
	}
	snap, err := parseGuaranteedDeliveryFile(diskPath)
	if err != nil {
		return nil, fmt.Errorf("load guaranteed delivery policy from %s: %w", diskPath, err)
	}
	if snap != nil {
		r.snap = *snap
	}
	return r, nil
}

func parseGuaranteedDeliveryFile(diskPath string) (*guaranteedDeliverySnapshot, error) {
	if diskPath == "" {
		return nil, nil
	}
	f, err := openRegistryFile(diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxGuaranteedDeliveryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", diskPath, err)
	}
	if int64(len(data)) > maxGuaranteedDeliveryBytes {
		return nil, fmt.Errorf("guaranteed delivery policy %s exceeds %d bytes", diskPath, maxGuaranteedDeliveryBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var stored guaranteedDeliveryFile
	if err := dec.Decode(&stored); err != nil {
		return nil, fmt.Errorf("decode guaranteed delivery policy: %w", err)
	}
	snap := defaultGuaranteedSnapshot()
	snap.overrideMentionOnly = stored.OverrideMentionOnly
	if stored.AllowPriorityUserBotPosts != nil {
		snap.allowPriorityUserBotPosts = *stored.AllowPriorityUserBotPosts
	}
	snap.targetSession = strings.TrimSpace(stored.TargetSession)
	for i, u := range stored.PriorityUsers {
		u = strings.TrimSpace(u)
		if u == "" {
			return nil, fmt.Errorf("guaranteed delivery policy: priority_users[%d] is empty", i)
		}
		snap.priorityUsers[u] = true
	}
	for i, u := range stored.AddressedUsers {
		u = strings.TrimSpace(u)
		if u == "" {
			return nil, fmt.Errorf("guaranteed delivery policy: addressed_users[%d] is empty", i)
		}
		snap.addressedUsers[u] = true
	}
	for ch, sess := range stored.ChannelTargets {
		ch = strings.TrimSpace(ch)
		sess = strings.TrimSpace(sess)
		if ch == "" || sess == "" {
			return nil, fmt.Errorf("guaranteed delivery policy: channel_targets entry has empty key or session")
		}
		snap.channelTargets[ch] = sess
	}
	return &snap, nil
}

func (r *guaranteedDeliveryRegistry) Stage() (*guaranteedDeliverySnapshot, error) {
	if r == nil {
		return nil, nil
	}
	return parseGuaranteedDeliveryFile(r.diskPath)
}

func (r *guaranteedDeliveryRegistry) Commit(snap *guaranteedDeliverySnapshot) {
	if r == nil || snap == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snap = *snap
}

func (r *guaranteedDeliveryRegistry) Reload() error {
	if r == nil {
		return nil
	}
	snap, err := r.Stage()
	if err != nil {
		return err
	}
	r.Commit(snap)
	return nil
}

func (r *guaranteedDeliveryRegistry) snapshot() guaranteedDeliverySnapshot {
	if r == nil {
		return defaultGuaranteedSnapshot()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snap
}

func (r *guaranteedDeliveryRegistry) Classify(userID, channel, subtype, convKind, channelType string, addressed, isMentionOnlyRoom, ownThread bool) (string, bool) {
	if r == nil || userID == "" {
		return "", false
	}
	if excludedGuaranteedSubtypes[subtype] || (subtype != "" && subtype != "file_share") {
		return "", false
	}
	snap := r.snapshot()
	if snap.priorityUsers[userID] {
		if isMentionOnlyRoom && !addressed && !ownThread && !snap.overrideMentionOnly {
			return "", false
		}
		return "priority_user", true
	}
	if snap.addressedUsers[userID] {
		if convKind == "dm" || channelType == "mpim" || addressed || ownThread {
			return "addressed_user", true
		}
	}
	return "", false
}

func (r *guaranteedDeliveryRegistry) AllowPriorityUserBotPost(userID string) bool {
	if r == nil || userID == "" {
		return false
	}
	snap := r.snapshot()
	return snap.priorityUsers[userID] && snap.allowPriorityUserBotPosts
}

func (r *guaranteedDeliveryRegistry) TargetForChannel(channel string) string {
	if r == nil {
		return ""
	}
	snap := r.snapshot()
	if s := snap.channelTargets[channel]; s != "" {
		return s
	}
	return snap.targetSession
}

type ackedDeliveryAttempt struct {
	IncarnationKey string    `json:"incarnation_key"`
	ReceiptID      string    `json:"receipt_id,omitempty"`
	DispatchedAt   time.Time `json:"dispatched_at"`
	// PayloadSHA256 is the digest of the reminder a session-route hand-off
	// sent, which is what the target's transcript shows (gp-67i4).
	PayloadSHA256 string `json:"payload_sha256,omitempty"`
}

type ackedDeliveryEntry struct {
	DeliveryID     string                  `json:"delivery_id"`
	Channel        string                  `json:"channel"`
	MessageTS      string                  `json:"message_ts"`
	ThreadTS       string                  `json:"thread_ts,omitempty"`
	SlackSeq       uint64                  `json:"slack_seq"`
	AuthorID       string                  `json:"author_id"`
	PriorityClass  string                  `json:"priority_class"`
	TargetSession  string                  `json:"target_session"`
	State          string                  `json:"state"` // pending | in_flight | acked | overdue
	CreatedAt      time.Time               `json:"created_at"`
	Attempts       []ackedDeliveryAttempt  `json:"attempts,omitempty"`
	AckedAt        time.Time               `json:"acked_at,omitempty"`
	AckIncarnation string                  `json:"ack_incarnation,omitempty"`
	AckKind        string                  `json:"ack_kind,omitempty"` // explicit | rendered_transcript
	PayloadSHA256  string                  `json:"payload_sha256,omitempty"`
	ProvenanceTag  string                  `json:"provenance_tag,omitempty"`
	ReplayInbound  *externalInboundMessage `json:"replay_inbound,omitempty"`
	ReplayParts    *recoveryParts          `json:"replay_parts,omitempty"`
	OverdueSince   time.Time               `json:"overdue_since,omitempty"`
	NextRetryAt    time.Time               `json:"next_retry_at,omitempty"`
	RetryCount     int                     `json:"retry_count,omitempty"`
	// Route is how the row is handed to its target: ackedRouteRoom or
	// ackedRouteSession (gp-67i4). RouteHandle is the address-by-handle a
	// session-route row was written to, which picks the reminder's form.
	Route       string `json:"route,omitempty"`
	RouteHandle string `json:"route_handle,omitempty"`
	// AcceptedRequest is a post gc accepted for later and has not reported
	// on (gp-4sje). It is written on the row before anything else may take
	// the row, so an adapter restarted meanwhile confirms that request
	// before it posts the row again; while it is set the row is not
	// concluded, and no hand-off takes it.
	AcceptedRequest *ackedAcceptedRequest `json:"accepted_request,omitempty"`
	// RetryIncarnation is the incarnation whose hand-off last failed: the
	// row goes to it again at NextRetryAt, on its ladder, and at once to any
	// other incarnation (gp-4sje).
	RetryIncarnation string `json:"retry_incarnation,omitempty"`
}

// ackedAcceptedRequest is one session-route post gc answered 202 for: the
// request gc reports on, on its event stream after EventCursor, for the
// incarnation the post was made to.
type ackedAcceptedRequest struct {
	RequestID      string    `json:"request_id"`
	EventCursor    string    `json:"event_cursor"`
	SessionID      string    `json:"session_id"`
	IncarnationKey string    `json:"incarnation_key"`
	AcceptedAt     time.Time `json:"accepted_at"`
	// PayloadSHA256 is the digest of the reminder the post carried.
	PayloadSHA256 string `json:"payload_sha256,omitempty"`
}

func (e *ackedDeliveryEntry) hasAttempt(incarnation string) bool {
	if incarnation == "" {
		return false
	}
	for _, a := range e.Attempts {
		if a.IncarnationKey == incarnation {
			return true
		}
	}
	return false
}

func (e *ackedDeliveryEntry) lastAttemptTime() time.Time {
	if len(e.Attempts) == 0 {
		return e.CreatedAt
	}
	return e.Attempts[len(e.Attempts)-1].DispatchedAt
}

type incarnationTrack struct {
	CanonicalID        string    `json:"canonical_id,omitempty"`
	Alias              string    `json:"alias,omitempty"`
	SessionName        string    `json:"session_name,omitempty"`
	BaseIncarnation    string    `json:"base_incarnation,omitempty"`
	RestartSeq         int       `json:"restart_seq,omitempty"`
	EffectiveKey       string    `json:"effective_key,omitempty"`
	DrainedIncarnation string    `json:"drained_incarnation,omitempty"`
	Running            bool      `json:"running"`
	SessionState       string    `json:"session_state,omitempty"` // in_turn | idle | stopped | no_session
	LastCheckedAt      time.Time `json:"last_checked_at,omitempty"`
}

type ackedDeliveryState struct {
	NextSeq       uint64                         `json:"next_seq"`
	Entries       map[string]*ackedDeliveryEntry `json:"entries"`
	Incarnations  map[string]*incarnationTrack   `json:"incarnations,omitempty"`
	OverdueActive bool                           `json:"overdue_active,omitempty"`
	OverdueSince  time.Time                      `json:"overdue_since,omitempty"`
	OverdueCounts map[string]int                 `json:"overdue_counts,omitempty"`
}

// ackedDeliveryEvent is one text-free audit line in events-YYYY-MM-DD.jsonl.
// No message text, display name, or secret ever appears here.
type ackedDeliveryEvent struct {
	TS               time.Time `json:"ts"`
	Event            string    `json:"event"`
	DeliveryID       string    `json:"delivery_id,omitempty"`
	DeliveryIDs      []string  `json:"delivery_ids,omitempty"`
	Channel          string    `json:"channel,omitempty"`
	Channels         []string  `json:"channels,omitempty"`
	MessageTS        string    `json:"message_ts,omitempty"`
	ThreadTS         string    `json:"thread_ts,omitempty"`
	SlackSeq         uint64    `json:"slack_seq,omitempty"`
	PriorityClass    string    `json:"priority_class,omitempty"`
	TargetSession    string    `json:"target_session,omitempty"`
	TargetSessions   []string  `json:"target_sessions,omitempty"`
	IncarnationKey   string    `json:"incarnation_key,omitempty"`
	ReceiptID        string    `json:"receipt_id,omitempty"`
	AckKind          string    `json:"ack_kind,omitempty"`
	Trigger          string    `json:"trigger,omitempty"`
	SessionState     string    `json:"session_state,omitempty"`
	OldestAgeSeconds int64     `json:"oldest_age_seconds,omitempty"`
	DurationSeconds  int64     `json:"duration_seconds,omitempty"`
	OverdueCount     int       `json:"overdue_count,omitempty"`
	UnackedCount     int       `json:"unacked_count,omitempty"`
	BoundSeconds     int       `json:"bound_seconds,omitempty"`
	LatencySeconds   int64     `json:"latency_seconds,omitempty"`
	Reason           string    `json:"reason,omitempty"`
}

type sessionProbeResult struct {
	Exists          bool
	CanonicalID     string
	Alias           string
	SessionName     string
	Running         bool
	State           string
	Activity        string
	SessionState    string // in_turn | idle | stopped | no_session
	BaseIncarnation string
}

type ackedDeliveryManager struct {
	mu           sync.Mutex
	gateMu       sync.Mutex
	drainGates   map[string]chan struct{}
	inDispatch   map[string]bool
	orderMoved   chan struct{} // closed and replaced each time a row's hand-off may have concluded (signalOrderLocked)
	drainNow     chan struct{} // wakes run for a tick now (wakeDrain)
	cfg          config
	dir          string
	ledgerPath   string
	healthPath   string
	policy       *guaranteedDeliveryRegistry
	bound        time.Duration
	pollInterval time.Duration
	drainGate    time.Duration
	now          func() time.Time
	httpClient   *http.Client
	state        ackedDeliveryState
	lastHealth   neversilent.AckedDeliveryStatus
	onHealthFlip func(context.Context)
}

func newAckedDeliveryManager(cfg config) (*ackedDeliveryManager, error) {
	dir := companyStateDirDefault(cfg.cityPath, ackedDeliveryEventsDirName)
	healthPath := companyStateDirDefault(cfg.cityPath, ackedDeliveryHealthFileName)
	policyPath := cfg.guaranteedDeliveryPath
	if policyPath == "" {
		policyPath = companyStateDirDefault(cfg.cityPath, ackedDeliveryPolicyFileName)
	}
	policy, err := newGuaranteedDeliveryRegistry(policyPath)
	if err != nil {
		return nil, err
	}
	bound := cfg.ackedDeliveryBound
	if bound <= 0 {
		bound = defaultGuaranteedDeliveryBound
	}
	poll := cfg.ackedDeliveryPollInterval
	if poll <= 0 {
		poll = defaultAckedDeliveryPoll
	}
	gate := cfg.ackedDeliveryDrainGate
	if gate <= 0 {
		gate = defaultAckedDeliveryDrainGate
	}
	m := &ackedDeliveryManager{
		drainGates:   map[string]chan struct{}{},
		inDispatch:   map[string]bool{},
		orderMoved:   make(chan struct{}),
		drainNow:     make(chan struct{}, 1),
		cfg:          cfg,
		dir:          dir,
		ledgerPath:   filepath.Join(dir, ackedDeliveryLedgerFileName),
		healthPath:   healthPath,
		policy:       policy,
		bound:        bound,
		pollInterval: poll,
		drainGate:    gate,
		now:          func() time.Time { return time.Now().UTC() },
		httpClient:   &http.Client{Timeout: ackedDeliveryProbeTimeout},
		state: ackedDeliveryState{
			Entries:       map[string]*ackedDeliveryEntry{},
			Incarnations:  map[string]*incarnationTrack{},
			OverdueCounts: emptyOverdueCounts(),
		},
	}
	if err := m.loadLedger(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	_ = m.refreshHealthLocked(m.now())
	m.mu.Unlock()
	return m, nil
}

func emptyOverdueCounts() map[string]int {
	return map[string]int{
		"in_turn":    0,
		"idle":       0,
		"stopped":    0,
		"no_session": 0,
	}
}

func (m *ackedDeliveryManager) loadLedger() error {
	b, err := os.ReadFile(m.ledgerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read acked delivery ledger %s: %w", m.ledgerPath, err)
	}
	var loaded ackedDeliveryState
	if err := json.Unmarshal(b, &loaded); err != nil {
		return fmt.Errorf("parse acked delivery ledger %s: %w", m.ledgerPath, err)
	}
	if loaded.Entries == nil {
		loaded.Entries = map[string]*ackedDeliveryEntry{}
	}
	if loaded.Incarnations == nil {
		loaded.Incarnations = map[string]*incarnationTrack{}
	}
	counts := emptyOverdueCounts()
	for k, v := range loaded.OverdueCounts {
		counts[k] = v
	}
	loaded.OverdueCounts = counts
	m.state = loaded
	return nil
}

func (m *ackedDeliveryManager) saveLedgerLocked() error {
	b, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	return ackedAtomicSave(m.ledgerPath, b)
}

func ackedAtomicSave(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".acked-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (m *ackedDeliveryManager) appendEventLocked(ev ackedDeliveryEvent) {
	if ev.TS.IsZero() {
		ev.TS = m.now()
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		log.Printf("acked-delivery: mkdir events dir: %v", err)
		return
	}
	path := filepath.Join(m.dir, "events-"+ev.TS.UTC().Format("2006-01-02")+".jsonl")
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	line = append(line, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("acked-delivery: open events log: %v", err)
		return
	}
	_, werr := f.Write(line)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr != nil {
		log.Printf("acked-delivery: write events log: %v", werr)
	} else if cerr != nil {
		log.Printf("acked-delivery: close events log: %v", cerr)
	}
}

func ackedDeliveryID(channel, messageTS, explicitTarget string) string {
	h := sha256.Sum256([]byte(channel + "\x00" + messageTS + "\x00" + explicitTarget))
	return "ad-" + hex.EncodeToString(h[:8])
}

func ackedDeliveryTag(id string) string {
	return ackedDeliveryTagPrefix + id + ackedDeliveryTagSuffix
}

func appendAckedDeliveryTag(text, id string) string {
	tag := ackedDeliveryTag(id)
	if strings.Contains(text, tag) {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return tag
	}
	return text + "\n" + tag
}

func (m *ackedDeliveryManager) Classify(userID, channel, subtype, convKind, channelType string, addressed, isMentionOnlyRoom, ownThread bool) (string, bool) {
	if m == nil {
		return "", false
	}
	return m.policy.Classify(userID, channel, subtype, convKind, channelType, addressed, isMentionOnlyRoom, ownThread)
}

func (m *ackedDeliveryManager) AllowPriorityUserBotPost(userID string) bool {
	if m == nil {
		return false
	}
	return m.policy.AllowPriorityUserBotPost(userID)
}

func (m *ackedDeliveryManager) ReloadPolicy() {
	if m == nil {
		return
	}
	if err := m.policy.Reload(); err != nil {
		log.Printf("WARN: guaranteed delivery policy reload failed (live state preserved): %v", err)
		return
	}
	snap := m.policy.snapshot()
	log.Printf("guaranteed delivery policy reload OK: priority_users=%d addressed_users=%d override_mention_only=%t allow_priority_user_bot_posts=%t",
		len(snap.priorityUsers), len(snap.addressedUsers), snap.overrideMentionOnly, snap.allowPriorityUserBotPosts)
}

func (m *ackedDeliveryManager) resolveTargetSession(channel, explicitAliasSession string) string {
	if explicitAliasSession != "" {
		return explicitAliasSession
	}
	if t := m.policy.TargetForChannel(channel); t != "" {
		return t
	}
	if m.cfg.handleAliases != nil {
		if sid, ok := m.cfg.handleAliases.Get("mayor"); ok && sid != "" {
			return sid
		}
	}
	return "mayor"
}

// Admit persists a guaranteed message write-ahead BEFORE calling postInbound.
// Returns the delivery ID, updated inbound with [acked-delivery:<id>] appended,
// whether the row was already terminally acked (caller should skip), and error.
func (m *ackedDeliveryManager) Admit(
	inbound externalInboundMessage,
	parts *recoveryParts,
	authorID, priorityClass, explicitAliasSession, provenanceTag string,
) (string, externalInboundMessage, bool, error) {
	return m.AdmitRoute(inbound, parts, authorID, priorityClass, explicitAliasSession, provenanceTag, ackedRouteRoom, "")
}

// AdmitRoute is Admit for a row handed over by route (gp-67i4). For the
// session route, inbound is the message as the target's own route renders
// it, and handle the address-by-handle it was written to, if any.
func (m *ackedDeliveryManager) AdmitRoute(
	inbound externalInboundMessage,
	parts *recoveryParts,
	authorID, priorityClass, explicitAliasSession, provenanceTag, route, handle string,
) (string, externalInboundMessage, bool, error) {
	id := ackedDeliveryID(inbound.Conversation.ConversationID, inbound.ProviderMessageID, inbound.ExplicitTarget)
	tagged := inbound
	tagged.Text = appendAckedDeliveryTag(inbound.Text, id)
	redacted := redactInboundMessage(tagged)
	payloadSHA := ingestionDigest(ingestionSanitize(redacted.Text))
	target := m.resolveTargetSession(inbound.Conversation.ConversationID, explicitAliasSession)

	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.state.Entries[id]; ok {
		if existing.State == "acked" {
			return id, tagged, true, nil
		}
		return id, tagged, false, nil
	}
	now := m.now()
	m.state.NextSeq++
	entry := &ackedDeliveryEntry{
		DeliveryID:    id,
		Channel:       inbound.Conversation.ConversationID,
		MessageTS:     inbound.ProviderMessageID,
		ThreadTS:      inbound.ReplyToMessageID,
		SlackSeq:      m.state.NextSeq,
		AuthorID:      authorID,
		PriorityClass: priorityClass,
		TargetSession: target,
		State:         "pending",
		CreatedAt:     now,
		PayloadSHA256: payloadSHA,
		ProvenanceTag: provenanceTag,
		ReplayInbound: &redacted,
		ReplayParts:   parts,
		Route:         route,
		RouteHandle:   handle,
	}
	m.state.Entries[id] = entry
	if err := m.saveLedgerLocked(); err != nil {
		delete(m.state.Entries, id)
		return "", inbound, false, err
	}
	m.appendEventLocked(ackedDeliveryEvent{
		TS:            now,
		Event:         "admitted",
		DeliveryID:    id,
		Channel:       entry.Channel,
		MessageTS:     entry.MessageTS,
		ThreadTS:      entry.ThreadTS,
		SlackSeq:      entry.SlackSeq,
		PriorityClass: entry.PriorityClass,
		TargetSession: entry.TargetSession,
	})
	_ = m.refreshHealthLocked(now)
	return id, tagged, false, nil
}

// DirectRoute is the one decision of how a new guaranteed line reaches its
// target (gp-67i4). The target's own route when the room's route cannot
// reach it: the line's alias leg delivers to the target (aliasLeg; handle is
// the address it carries), or this room binds the target mention-only (a
// mention-only session is not a member of the room's gc route). Otherwise
// the room route; a room gc then answers no_route for moves the row to the
// target's own route (recordHandOff, drainForIncarnationTracked).
func (m *ackedDeliveryManager) DirectRoute(channel, target string, aliasLeg bool, handle string) (route, routeHandle string) {
	if m == nil {
		return ackedRouteRoom, ""
	}
	if aliasLeg {
		return ackedRouteSession, handle
	}
	if m.mentionBindsTarget(channel, target) {
		return ackedRouteSession, ""
	}
	return ackedRouteRoom, ""
}

// mentionBindsTarget reports whether channel binds target mention-only, by
// any identifier gc or the binding knows the target under.
func (m *ackedDeliveryManager) mentionBindsTarget(channel, target string) bool {
	if m == nil || m.cfg.mentionOnly == nil || target == "" {
		return false
	}
	for _, b := range m.cfg.mentionOnly.ForChannel(channel) {
		if m.bindingIsTarget(b, target) {
			return true
		}
	}
	return false
}

func (m *ackedDeliveryManager) bindingIsTarget(b mentionOnlyBinding, target string) bool {
	m.mu.Lock()
	ids := m.targetAliasesLocked(target)
	m.mu.Unlock()
	for _, id := range ids {
		if b.matchesSession(id) || (b.Handle != "" && strings.EqualFold(b.Handle, id)) {
			return true
		}
	}
	return false
}

// SplitMentionTargets takes target's copy out of the mention-only lane's
// targets (gp-67i4): a guaranteed line's target is the ledger's to hand
// over, by its own route, after the target's older owed lines; a lane copy
// would reach it ahead of them and then a second time on replay. held is
// what was taken out, for the lane to deliver after all if the line could
// not be written ahead.
func (m *ackedDeliveryManager) SplitMentionTargets(target string, targets []mentionOnlyTarget) (lane, held []mentionOnlyTarget) {
	if m == nil || target == "" {
		return targets, nil
	}
	for _, t := range targets {
		if m.bindingIsTarget(t.binding, target) {
			held = append(held, t)
			continue
		}
		lane = append(lane, t)
	}
	return lane, held
}

// HandsOverDirect reports whether the ledger holds this line as a row it
// hands to its target by the target's own route (gp-67i4), so a live lane
// that would deliver the same line to that session (the alias leg, the
// mention-only lane of a twin) leaves it to the ledger.
func (m *ackedDeliveryManager) HandsOverDirect(channel, messageTS, explicitTarget string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.state.Entries[ackedDeliveryID(channel, messageTS, explicitTarget)]
	return ok && e.Route == ackedRouteSession
}

// AcquireDispatchClaim guards against concurrent dispatch of the same delivery
// ID across live arrival, SessionStart drain, and 5 s poll ticks. A row whose
// hand-off gc accepted and has not reported on yet is not claimed either.
func (m *ackedDeliveryManager) AcquireDispatchClaim(deliveryID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inDispatch[deliveryID] {
		return false
	}
	if e, ok := m.state.Entries[deliveryID]; ok && e.AcceptedRequest != nil {
		return false
	}
	m.inDispatch[deliveryID] = true
	return true
}

func (m *ackedDeliveryManager) ReleaseDispatchClaim(deliveryID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.inDispatch, deliveryID)
	m.signalOrderLocked()
}

// signalOrderLocked wakes every live line waiting in order (waitInOrder):
// a row's hand-off may have concluded.
func (m *ackedDeliveryManager) signalOrderLocked() {
	close(m.orderMoved)
	m.orderMoved = make(chan struct{})
}

// wakeDrain asks run for a tick now, so a drain that stopped at a row gc had
// not reported on goes on as soon as it is reported (gp-4sje).
func (m *ackedDeliveryManager) wakeDrain() {
	select {
	case m.drainNow <- struct{}{}:
	default:
	}
}

// waitInOrder holds a live line until the one order rule lets it go to
// incarnation, woken whenever a row's hand-off may have concluded, and
// bounded by the drain gate (gp-4sje). It reports false at the bound: the
// line, written ahead, then stays owed for the drain, which hands it over
// after the rows ahead of it. It neither overtakes them nor is dropped. The
// waiter holds no lock and no dispatch claim.
func (m *ackedDeliveryManager) waitInOrder(ctx context.Context, target, incarnation, deliveryID string) bool {
	timer := time.NewTimer(m.drainGate)
	defer timer.Stop()
	for {
		m.mu.Lock()
		blocked := m.earlierUnconcludedLocked(target, incarnation, deliveryID)
		moved := m.orderMoved
		m.mu.Unlock()
		if !blocked {
			return true
		}
		select {
		case <-moved:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (m *ackedDeliveryManager) targetAliasesLocked(target string) []string {
	seen := map[string]bool{}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
		}
	}
	add(target)
	for _, tr := range m.state.Incarnations {
		if tr == nil {
			continue
		}
		if target == tr.CanonicalID || target == tr.Alias || target == tr.SessionName {
			add(tr.CanonicalID)
			add(tr.Alias)
			add(tr.SessionName)
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *ackedDeliveryManager) entryMatchesTargetLocked(entryTarget string, aliases []string) bool {
	if entryTarget == "" {
		return true
	}
	for _, a := range aliases {
		if entryTarget == a {
			return true
		}
	}
	return false
}

func (m *ackedDeliveryManager) gateKeys(target string) []string {
	m.mu.Lock()
	aliases := m.targetAliasesLocked(target)
	m.mu.Unlock()
	if len(aliases) == 0 && target != "" {
		return []string{target}
	}
	return aliases
}

// acquireDrainGate installs a per-target startup drain barrier so new live
// traffic waits behind the bounded startup drain gate (default 15 s).
func (m *ackedDeliveryManager) acquireDrainGate(ctx context.Context, target string) func() {
	keys := m.gateKeys(target)
	for {
		m.gateMu.Lock()
		var existing chan struct{}
		for _, k := range keys {
			if ch, ok := m.drainGates[k]; ok {
				existing = ch
				break
			}
		}
		if existing == nil {
			ch := make(chan struct{})
			for _, k := range keys {
				m.drainGates[k] = ch
			}
			m.gateMu.Unlock()
			return func() {
				m.gateMu.Lock()
				for _, k := range keys {
					if m.drainGates[k] == ch {
						delete(m.drainGates, k)
					}
				}
				close(ch)
				m.gateMu.Unlock()
			}
		}
		m.gateMu.Unlock()
		select {
		case <-existing:
		case <-time.After(m.drainGate):
			return func() {}
		case <-ctx.Done():
			return func() {}
		}
	}
}

// WaitDrainGate blocks live traffic for target while a startup drain is active,
// strictly bounded by m.drainGate (default 15 s).
func (m *ackedDeliveryManager) WaitDrainGate(ctx context.Context, target string) {
	if m == nil {
		return
	}
	keys := m.gateKeys(target)
	m.gateMu.Lock()
	var ch chan struct{}
	for _, k := range keys {
		if c, ok := m.drainGates[k]; ok {
			ch = c
			break
		}
	}
	m.gateMu.Unlock()
	if ch == nil {
		return
	}
	timer := time.NewTimer(m.drainGate)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (m *ackedDeliveryManager) retryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(ackedDeliveryRetryBackoff) {
		attempt = len(ackedDeliveryRetryBackoff) - 1
	}
	d := ackedDeliveryRetryBackoff[attempt]
	if m.pollInterval > 0 && m.pollInterval < d && m.pollInterval < time.Second {
		// In fast test configurations, keep retry delay responsive.
		d = m.pollInterval
	}
	return d
}

// earlierUnconcludedLocked is the one order rule for every sender
// (gp-4sje): deliveryID may be handed to incarnation only when every row of
// its target admitted before it has a concluded hand-off to incarnation,
// acked or handed over to it. A row written ahead, under a dispatch claim,
// accepted by gc for later and not reported on, or owed after a failed
// hand-off is not concluded, so this reports true while one is ahead. The
// drain stops at such a row (drainForIncarnationTracked) and the live path
// waits behind it (waitInOrder). With deliveryID unknown, any owed row of
// the target is ahead.
func (m *ackedDeliveryManager) earlierUnconcludedLocked(target, incarnationKey, deliveryID string) bool {
	if target == "" || incarnationKey == "" {
		return false
	}
	aliases := m.targetAliasesLocked(target)
	cur := m.state.Entries[deliveryID]
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.ReplayInbound == nil {
			continue
		}
		if e.DeliveryID == deliveryID {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		if e.hasAttempt(incarnationKey) {
			continue
		}
		if cur == nil {
			return true
		}
		if e.SlackSeq != cur.SlackSeq {
			if e.SlackSeq < cur.SlackSeq {
				return true
			}
			continue
		}
		if e.Channel != cur.Channel {
			if e.Channel < cur.Channel {
				return true
			}
			continue
		}
		if compareSlackTS(e.MessageTS, cur.MessageTS) < 0 {
			return true
		}
	}
	return false
}

// dueLocked reports whether owed row e may be handed to incarnation now: at
// once, unless its last hand-off to that same incarnation failed and its
// ladder's next try (NextRetryAt) is still ahead (gp-4sje).
func (m *ackedDeliveryManager) dueLocked(e *ackedDeliveryEntry, incarnation string, now time.Time) bool {
	return e.RetryIncarnation != incarnation || e.NextRetryAt.IsZero() || !now.Before(e.NextRetryAt)
}

// PrepareLiveDispatch probes the target session and applies the one order
// rule (earlierUnconcludedLocked) before any live guaranteed dispatch
// (processSlackEvent, deliverPriorityUserBotPost, HandOffDirect). While a
// row of the target admitted earlier has no concluded hand-off to the
// running incarnation, the line does not go: the ordered drain runs first
// (it stops at its first row it cannot conclude now), then the line waits
// behind what is left (waitInOrder), bounded by the drain gate.
//
// When leaveToDrain is true the caller must not post deliveryID on the live
// path: the drain attempted it already (dispatching it in order or recording
// a deferred retry), or it is still behind an earlier row at the wait's
// bound and stays owed, written ahead, for the drain to hand over after that
// row (gp-4sje), or the target no longer runs the incarnation the line
// waited for (waitTurn, gp-2nw3).
func (m *ackedDeliveryManager) PrepareLiveDispatch(ctx context.Context, target, deliveryID string) (incarnation string, running bool, canonical string, probeOK bool, leaveToDrain bool) {
	if m == nil {
		return "", false, "", false, false
	}
	m.WaitDrainGate(ctx, target)
	probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
	res, err := m.probeSession(probeCtx, target)
	cancel()
	if err != nil {
		// On probe transport error, fall back to cached state if any, else
		// allow a live post attempt. A cached incarnation keeps the order.
		m.mu.Lock()
		tr := m.findTrackLocked(target)
		if tr == nil {
			m.mu.Unlock()
			return "", true, target, false, false
		}
		inc, run, can := tr.EffectiveKey, tr.Running, tr.CanonicalID
		m.mu.Unlock()
		if !run || inc == "" {
			return inc, run, can, false, false
		}
		return inc, run, can, false, m.waitTurn(ctx, can, inc, deliveryID)
	}
	m.mu.Lock()
	tr, changed := m.updateTrackLocked(target, res, m.now())
	inc := tr.EffectiveKey
	run := tr.Running
	can := tr.CanonicalID
	blocked := false
	if run && inc != "" {
		blocked = m.earlierUnconcludedLocked(can, inc, deliveryID)
		if !blocked && tr.DrainedIncarnation != inc {
			tr.DrainedIncarnation = inc
		}
	}
	_ = m.saveLedgerLocked()
	m.mu.Unlock()

	if !run || inc == "" {
		return inc, run, can, true, false
	}
	if blocked {
		trigger := "live_order_barrier"
		if changed {
			trigger = "live_incarnation_change"
		}
		if _, attempted := m.drainForIncarnationTracked(ctx, can, inc, trigger, deliveryID); attempted {
			return inc, run, can, true, true
		}
	}
	// If a drain started on canonical while our probe was in flight, wait for
	// it; then behind every earlier row still without a concluded hand-off.
	m.WaitDrainGate(ctx, can)
	return inc, run, can, true, m.waitTurn(ctx, can, inc, deliveryID)
}

// waitTurn is the last step of every live sender (gp-2nw3): it holds the
// line for incarnation until the one order rule lets it go (waitInOrder),
// then reads the target's incarnation again from gc, as it is after the
// wait. It reports true, leave the line to the drain, at the wait's bound,
// when gc does not say the target still runs incarnation (it moved on,
// stopped, or gc's session read failed), and when the line was handed to
// incarnation meanwhile. A line left to the drain stays owed, written ahead
// at its place (slack_seq, channel, ts); the drain hands it to the
// incarnation gc names next, after every earlier row of the target, under
// the same rule, and is woken for it at once.
func (m *ackedDeliveryManager) waitTurn(ctx context.Context, target, incarnation, deliveryID string) (leaveToDrain bool) {
	if !m.waitInOrder(ctx, target, incarnation, deliveryID) {
		return true
	}
	if !m.stillRuns(ctx, target, incarnation) {
		m.wakeDrain()
		return true
	}
	return m.AlreadyDispatchedTo(deliveryID, incarnation)
}

// stillRuns reads target's incarnation again from gc (gp-2nw3) and reports
// whether gc says target still runs incarnation. A failed read is not a
// yes: the kept track may predate a replacement during the wait.
func (m *ackedDeliveryManager) stillRuns(ctx context.Context, target, incarnation string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
	res, err := m.probeSession(probeCtx, target)
	cancel()
	if err != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, _ := m.updateTrackLocked(target, res, m.now())
	_ = m.saveLedgerLocked()
	return tr.Running && tr.EffectiveKey == incarnation
}

func (m *ackedDeliveryManager) AlreadyDispatchedTo(deliveryID, incarnation string) bool {
	if m == nil || incarnation == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.state.Entries[deliveryID]
	if !ok {
		return false
	}
	return e.State == "acked" || e.hasAttempt(incarnation)
}

// ackedHandOffVerdict is the one decision of whether gc's answer to a
// hand-off is the row reaching its target (gp-67i4). A transport error, a
// no_route answer and an unconfirmed receipt are not. no_route says gc had
// no session to deliver to; it is read from the receipt's own status, so
// the receipt gate's kill switch, which reads every receipt as unsupported,
// cannot make it a hand-off.
func ackedHandOffVerdict(receipt deliveryReceipt, postErr error, gated bool) (handedOver bool, reason string) {
	switch {
	case postErr != nil:
		return false, "post_error"
	case receipt.present && receiptStatusNoRoute(receipt.status):
		return false, "no_route"
	case receipt.verdict(gated) == receiptUnconfirmed:
		return false, "receipt_unconfirmed"
	}
	return true, ""
}

// RecordDispatchResult records gc's answer to a live hand-off by the room's
// route. A no_route answer is no hand-off: gc has no session on the room's
// route, so while the target runs the row moves to the target's own route
// and goes there at once, in its place, before anything is recorded, as the
// drain sends such a row (gp-prdt). Left for the next drain, it was
// overtaken by the target's next live line. The caller holds the row's
// dispatch claim across this call.
func (m *ackedDeliveryManager) RecordDispatchResult(deliveryID, resolvedSession, incarnation string, running bool, receipt deliveryReceipt, postErr error) {
	if m == nil {
		return
	}
	if handedOver, reason := ackedHandOffVerdict(receipt, postErr, m.cfg.deliveryReceiptGate); !handedOver && reason == "no_route" && running && incarnation != "" {
		if m.handOffMoved(deliveryID, resolvedSession, incarnation) {
			return
		}
	}
	m.recordHandOff(deliveryID, resolvedSession, incarnation, running, receipt, postErr, "")
}

// recordHandOff records a live hand-off's answer. payloadSHA256 is the
// digest of what a session-route hand-off sent ("" for the room route).
func (m *ackedDeliveryManager) recordHandOff(deliveryID, resolvedSession, incarnation string, running bool, receipt deliveryReceipt, postErr error, payloadSHA256 string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordHandOffLocked(deliveryID, resolvedSession, incarnation, running, receipt, postErr, payloadSHA256)
}

func (m *ackedDeliveryManager) recordHandOffLocked(deliveryID, resolvedSession, incarnation string, running bool, receipt deliveryReceipt, postErr error, payloadSHA256 string) {
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.State == "acked" {
		return
	}
	defer m.signalOrderLocked()
	now := m.now()
	if resolvedSession != "" {
		e.TargetSession = resolvedSession
	} else if len(receipt.members) > 0 && receipt.members[0].SessionID != "" {
		e.TargetSession = receipt.members[0].SessionID
	}
	handedOver, reason := ackedHandOffVerdict(receipt, postErr, m.cfg.deliveryReceiptGate)
	if handedOver && (!running || incarnation == "") {
		handedOver, reason = false, "not_running"
	}
	if !handedOver {
		if reason == "no_route" && e.Route == ackedRouteRoom {
			// gc has no session on this conversation's route, so the room's
			// route can never reach the target; its own route can.
			e.Route = ackedRouteSession
		}
		if e.State != "overdue" {
			e.State = "pending"
		}
		e.RetryCount++
		e.NextRetryAt = now.Add(m.retryDelay(e.RetryCount - 1))
		e.RetryIncarnation = incarnation
		_ = m.saveLedgerLocked()
		m.appendEventLocked(ackedDeliveryEvent{
			TS:             now,
			Event:          "dispatch_deferred",
			DeliveryID:     e.DeliveryID,
			Channel:        e.Channel,
			MessageTS:      e.MessageTS,
			TargetSession:  e.TargetSession,
			IncarnationKey: incarnation,
			Reason:         reason,
		})
		_ = m.refreshHealthLocked(now)
		return
	}
	if !e.hasAttempt(incarnation) {
		e.Attempts = append(e.Attempts, ackedDeliveryAttempt{
			IncarnationKey: incarnation,
			ReceiptID:      receipt.id,
			DispatchedAt:   now,
			PayloadSHA256:  payloadSHA256,
		})
	}
	if e.State == "pending" {
		e.State = "in_flight"
	}
	e.NextRetryAt = time.Time{}
	e.RetryIncarnation = ""
	_ = m.saveLedgerLocked()
	m.appendEventLocked(ackedDeliveryEvent{
		TS:             now,
		Event:          "dispatched",
		DeliveryID:     e.DeliveryID,
		Channel:        e.Channel,
		MessageTS:      e.MessageTS,
		TargetSession:  e.TargetSession,
		IncarnationKey: incarnation,
		ReceiptID:      receipt.id,
	})
	_ = m.refreshHealthLocked(now)
}

// ackedHandOff is one owed row on its way to one incarnation of its target.
type ackedHandOff struct {
	id     string
	target string
	route  string
	handle string
	replay externalInboundMessage
}

// ackedSendResult is gc's answer to one hand-off.
type ackedSendResult struct {
	receipt deliveryReceipt
	err     error
	// digest is the digest of the reminder a session-route hand-off sent.
	digest string
	// accepted is set when gc accepted a session-route post for later
	// (202): the row is not handed over until gc reports the request
	// delivered (concludeLater). bindings, msg and body are what that
	// report settles: the line's provisional mention-only records and the
	// journal's record of the post.
	accepted *ackedAcceptedRequest
	bindings []mentionOnlyBinding
	msg      externalInboundMessage
	body     string
}

// sessionRouteMessage is what a session-route hand-off of h to
// incarnationKey sends: the line as the target's own route renders it, and
// the reminder the live lanes would have sent this session, the
// address-by-handle form for an alias row and the mention-only form else.
// receivedAt stamps the line, and so its mention-only record: the time of
// the post, or, for a request resumed after a restart, the time gc accepted
// it (gp-2nw3).
func (m *ackedDeliveryManager) sessionRouteMessage(h ackedHandOff, incarnationKey string, receivedAt time.Time) (externalInboundMessage, string) {
	msg := h.replay
	msg.Text = appendAckedDeliveryTag(msg.Text, h.id)
	msg.DedupKey = "slack-" + msg.ProviderMessageID + "-inc-" + incarnationKey
	msg.ReceivedAt = receivedAt
	msg.ackedIncarnationKey = incarnationKey
	if h.handle != "" {
		return msg, renderAliasDispatch(m.cfg, msg, h.handle)
	}
	return msg, formatMentionOnlyReminder(m.cfg, msg, "", "")
}

// recordProvisional logs the line's anchor under the target's mention-only
// bindings in its room, as the lane does before its POST, so the session's
// reply resolves; provisional until gc reports the line delivered
// (settleMentionRecords). It returns those bindings.
func (m *ackedDeliveryManager) recordProvisional(target string, msg externalInboundMessage) []mentionOnlyBinding {
	if m.cfg.mentionOnly == nil || m.cfg.mentionOnlyDeliveries == nil {
		return nil
	}
	channel := msg.Conversation.ConversationID
	var bindings []mentionOnlyBinding
	for _, b := range m.cfg.mentionOnly.ForChannel(channel) {
		if m.bindingIsTarget(b, target) {
			bindings = append(bindings, b)
			m.cfg.mentionOnlyDeliveries.record(b, mentionOnlyDelivery{
				SessionID: b.SessionID, ChannelID: channel, TS: msg.ProviderMessageID,
				ThreadTS: msg.ReplyToMessageID, Reason: mentionOnlyReasonBotMention,
				ReceivedAt: msg.ReceivedAt, Provisional: true,
			})
		}
	}
	return bindings
}

// send hands h to incarnationKey by h.route and returns gc's answer, plus,
// for the session route, the digest of the reminder it sent (gp-67i4). The
// live path of a session-route row (HandOffDirect, handOffMoved) and every
// replay go through here; the room route's live hand-off stays the channel
// copy's own POST in processSlackEvent and deliverPriorityUserBotPost.
//
// gc answers a session-route post with 202 accepted and reports the
// request's outcome later (gp-prdt): such an answer comes back as accepted,
// with the line's mention-only records still provisional, for the caller to
// write on the row and settle when gc has reported (concludeLater). It is
// never a hand-off by itself.
func (m *ackedDeliveryManager) send(h ackedHandOff, incarnationKey string) ackedSendResult {
	if h.route != ackedRouteSession {
		msg := h.replay
		msg.Text = appendAckedDeliveryTag(msg.Text, h.id)
		msg.DedupKey = "slack-" + msg.ProviderMessageID + "-inc-" + incarnationKey
		msg.ReceivedAt = m.now()
		msg.ackedIncarnationKey = incarnationKey
		receipt, err := postInboundWithReceipt(m.cfg, msg)
		return ackedSendResult{receipt: receipt, err: err}
	}
	msg, body := m.sessionRouteMessage(h, incarnationKey, m.now())
	digest := ingestionDigest(body)
	channel := msg.Conversation.ConversationID
	bindings := m.recordProvisional(h.target, msg)
	started := time.Now().UTC()
	post := postSessionRoute(m.cfg, h.target, body)
	if post.async && post.requestID != "" {
		return ackedSendResult{digest: digest, accepted: &ackedAcceptedRequest{
			RequestID: post.requestID, EventCursor: post.eventCursor, SessionID: h.target,
			IncarnationKey: incarnationKey, AcceptedAt: started, PayloadSHA256: digest,
		}, bindings: bindings, msg: msg, body: body}
	}
	if !post.answered || post.async {
		m.settleMentionRecords(bindings, channel, msg.ProviderMessageID, false)
		if post.answered {
			// A 202 without a usable acceptance: journaled as the lane does.
			journalSessionMessage(m.cfg, msg, started, deliveryReceipt{}, false, h.target, body)
		}
		return ackedSendResult{digest: digest, err: errAckedSessionRouteRefused}
	}
	// A synchronous answer: its receipt decides, by the one verdict.
	handedOver, _ := ackedHandOffVerdict(post.receipt, nil, m.cfg.deliveryReceiptGate)
	m.settleMentionRecords(bindings, channel, msg.ProviderMessageID, handedOver)
	journalSessionMessage(m.cfg, msg, started, post.receipt, false, h.target, body)
	return ackedSendResult{receipt: post.receipt, digest: digest}
}

// settleMentionRecords confirms a line's mention-only delivery records once
// gc reported the line delivered, and removes them otherwise, as the lane
// does (deliverMentionOnlyEach).
func (m *ackedDeliveryManager) settleMentionRecords(bindings []mentionOnlyBinding, channel, ts string, delivered bool) {
	for _, b := range bindings {
		if delivered {
			m.cfg.mentionOnlyDeliveries.confirm(b, channel, ts)
		} else {
			m.cfg.mentionOnlyDeliveries.remove(b, channel, ts)
		}
	}
}

// concludeLater writes a session-route post gc accepted for later on its
// row (gp-4sje) and awaits gc's report on it (awaitReport). The caller holds
// the row's dispatch claim until this returns, so at every moment the row
// holds its claim, its accepted request or both: no other hand-off takes
// it, and the one order rule holds every later row of its target behind it,
// until gc has reported. An adapter restarted meanwhile finds the request on
// the row and confirms it (resumeAccepted). No lock is held across the wait.
func (m *ackedDeliveryManager) concludeLater(deliveryID string, res ackedSendResult) {
	a := *res.accepted
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.State == "acked" {
		m.mu.Unlock()
		return
	}
	e.AcceptedRequest = &a
	if err := m.saveLedgerLocked(); err != nil {
		log.Printf("acked-delivery: delivery_id=%s could not write gc's accepted request %s on the row (%v) — a restart before gc reports would post it again", deliveryID, a.RequestID, err)
	}
	m.mu.Unlock()
	go m.awaitReport(deliveryID, a, res.bindings, res.msg, res.body)
}

// resumeAccepted takes up, at the adapter's start, every request a previous
// adapter wrote on a row and gc had not reported on (gp-4sje): the row is
// confirmed on gc's event stream before it is posted again.
func (m *ackedDeliveryManager) resumeAccepted() {
	type resumed struct {
		a ackedAcceptedRequest
		h ackedHandOff
	}
	var rows []resumed
	m.mu.Lock()
	for _, e := range m.state.Entries {
		if e.AcceptedRequest == nil || e.State == "acked" || e.ReplayInbound == nil {
			continue
		}
		a := *e.AcceptedRequest
		rows = append(rows, resumed{a: a, h: ackedHandOff{id: e.DeliveryID, target: a.SessionID, route: ackedRouteSession, handle: e.RouteHandle, replay: *e.ReplayInbound}})
	}
	m.mu.Unlock()
	for _, r := range rows {
		log.Printf("acked-delivery: delivery_id=%s confirming request %s gc accepted before this adapter started — not posting it again meanwhile", r.h.id, r.a.RequestID)
		// What the previous adapter posted, for the records the report
		// settles; the row's digest is the one written with the request.
		// The record keeps the time gc accepted the line (gp-2nw3): the
		// restart's time would make this older line the session's newest
		// inbound, and a reply by the current-conversation shortcut would
		// go to its room.
		msg, body := m.sessionRouteMessage(r.h, r.a.IncarnationKey, r.a.AcceptedAt)
		bindings := m.recordProvisional(r.a.SessionID, msg)
		go m.awaitReport(r.h.id, r.a, bindings, msg, body)
	}
}

// ackedGCRequestBound is how long after accepting a session-message request
// gc has reported on it, if gc still holds it: gc gives a request up as
// failed at its own bound (4 minutes, as companyAsyncResultTimeout), plus a
// minute for the report to reach its event stream. A request with no report
// by then is one gc no longer holds (gc restarted and lost it).
var ackedGCRequestBound = companyAsyncResultTimeout + time.Minute

// ackedReport is what awaitAccepted learned about an accepted request.
type ackedReport int

const (
	ackedReportNone      ackedReport = iota // the adapter is stopping: the request stays on the row
	ackedReportDelivered                    // gc reported it delivered
	ackedReportFailed                       // gc reported it failed, or no longer holds it
)

// ackedGCReportReplay is the least time a read of gc's event stream from a
// request's cursor is given (gp-2nw3): gc replays what it recorded after
// the cursor at once, so a report it made while this adapter was down is
// read within it.
var ackedGCReportReplay = 10 * time.Second

// awaitAccepted reads gc's report on accepted request a from gc's durable
// event stream, from the request's own cursor, so a report gc made while
// this adapter was not running is read at once (gp-4sje). While a request
// is within gc's own bound and unreported, gc may still hold it: the wait
// goes on. A request is called lost only on what gc's stream says (gp-2nw3):
// a read from the request's cursor that gc answered, that ran past gc's own
// bound, and that held no report on it, however long ago the bound passed.
// While gc's stream does not answer, gc may still hold the request or have
// delivered it: it stays on the row, nothing is posted, and the stream is
// read again from the same cursor on the retry ladder, every step bounded.
func (m *ackedDeliveryManager) awaitAccepted(a ackedAcceptedRequest) (ackedReport, string) {
	g := m.cfg.companyGateway
	if g == nil {
		g = &companyGateway{cfg: m.cfg}
	}
	td := TargetDelivery{RequestID: a.RequestID, EventCursor: a.EventCursor}
	deadline := a.AcceptedAt.Add(ackedGCRequestBound)
	for unanswered := 0; ; {
		if m.cfg.draining != nil && m.cfg.draining.Load() {
			return ackedReportNone, "the adapter is stopping"
		}
		res := g.awaitCompanyMessageResultWithin(td, max(time.Until(deadline), ackedGCReportReplay))
		switch {
		case res.disposition == postDelivered:
			return ackedReportDelivered, ""
		case res.disposition != postRetryable:
			return ackedReportFailed, res.detail
		case res.quiet && !time.Now().Before(deadline):
			return ackedReportFailed, "gc's event stream, read from the request's cursor past gc's own bound, has no report on it: gc no longer holds the request"
		case res.quiet:
			unanswered = 0
			continue
		}
		if unanswered == 0 {
			log.Printf("acked-delivery: request %s: gc's event stream did not answer (%s) — the request stays on its row and nothing is posted; reading again", a.RequestID, res.detail)
		}
		time.Sleep(m.retryDelay(unanswered))
		unanswered++
	}
}

// awaitReport settles row deliveryID once gc has reported on its accepted
// request a (gp-4sje). A delivered report hands the row over to the
// incarnation the post was made to and confirms its mention-only records.
// Any other report removes the records and leaves the row owed, on its
// ladder for that incarnation (RetryIncarnation), first in its target's
// order. Then the drain goes on. With no report (the adapter is stopping),
// the request stays on the row for the next adapter.
func (m *ackedDeliveryManager) awaitReport(deliveryID string, a ackedAcceptedRequest, bindings []mentionOnlyBinding, msg externalInboundMessage, body string) {
	report, detail := m.awaitAccepted(a)
	if report == ackedReportNone {
		return
	}
	delivered := report == ackedReportDelivered
	m.settleMentionRecords(bindings, msg.Conversation.ConversationID, msg.ProviderMessageID, delivered)
	if body != "" {
		journalSessionMessage(m.cfg, msg, a.AcceptedAt, deliveryReceipt{}, delivered, a.SessionID, body)
	}
	var err error
	if !delivered {
		log.Printf("acked-delivery: delivery_id=%s gc accepted the hand-off (request %s) and did not report it delivered: %s — the row stays owed",
			deliveryID, a.RequestID, detail)
		err = errAckedSessionRouteUndelivered
	}
	m.mu.Lock()
	if e, ok := m.state.Entries[deliveryID]; ok && e.AcceptedRequest != nil && e.AcceptedRequest.RequestID == a.RequestID {
		e.AcceptedRequest = nil
		m.recordHandOffLocked(deliveryID, a.SessionID, a.IncarnationKey, true, deliveryReceipt{}, err, a.PayloadSHA256)
	}
	m.mu.Unlock()
	m.wakeDrain()
}

// handOff sends h to incarnation and records gc's answer by the one verdict:
// at once for an answer that settles it, and when gc reports on a
// session-route post it accepted for later (it then reports accepted). The
// caller holds h.id's dispatch claim.
func (m *ackedDeliveryManager) handOff(h ackedHandOff, incarnation, resolvedSession string) (accepted bool) {
	res := m.send(h, incarnation)
	if res.accepted != nil {
		m.concludeLater(h.id, res)
		return true
	}
	m.recordHandOff(h.id, resolvedSession, incarnation, true, res.receipt, res.err, res.digest)
	return false
}

// handOffMoved moves a room-route row gc answered no_route for to the
// target's own route and hands it to incarnation there at once (gp-prdt).
// It reports false, changing nothing, for a row that is not such a row. The
// caller holds the row's dispatch claim.
func (m *ackedDeliveryManager) handOffMoved(deliveryID, resolvedSession, incarnation string) bool {
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.State == "acked" || e.ReplayInbound == nil || e.Route != ackedRouteRoom {
		m.mu.Unlock()
		return false
	}
	e.Route = ackedRouteSession
	h := ackedHandOff{id: e.DeliveryID, target: e.TargetSession, route: e.Route, handle: e.RouteHandle, replay: *e.ReplayInbound}
	if resolvedSession != "" {
		h.target = resolvedSession
	}
	m.mu.Unlock()
	if m.handOff(h, incarnation, resolvedSession) {
		// Recorded when gc reports; the move is saved now.
		m.mu.Lock()
		_ = m.saveLedgerLocked()
		m.mu.Unlock()
	}
	return true
}

// HandOffDirect is the live hand-off of a session-route row (gp-67i4): the
// same ordered startup barrier as the room route's (PrepareLiveDispatch),
// then the target's own route, recorded by the one verdict.
func (m *ackedDeliveryManager) HandOffDirect(ctx context.Context, deliveryID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.State == "acked" || e.ReplayInbound == nil {
		m.mu.Unlock()
		return
	}
	h := ackedHandOff{id: e.DeliveryID, target: e.TargetSession, route: e.Route, handle: e.RouteHandle, replay: *e.ReplayInbound}
	m.mu.Unlock()

	inc, running, canonical, _, leaveToDrain := m.PrepareLiveDispatch(ctx, h.target, deliveryID)
	if !running || inc == "" {
		// Stopped, or no incarnation to record a hand-off against: the row
		// stays owed and the drain takes it to the next one it can name.
		m.RecordDispatchResult(deliveryID, canonical, "", false, deliveryReceipt{}, nil)
		return
	}
	if leaveToDrain || m.AlreadyDispatchedTo(deliveryID, inc) {
		return
	}
	if !m.AcquireDispatchClaim(deliveryID) {
		return
	}
	defer m.ReleaseDispatchClaim(deliveryID)
	// Again under the claim: a drain can hand the row over and release its
	// claim between the check above and this claim.
	if m.AlreadyDispatchedTo(deliveryID, inc) {
		return
	}
	if canonical != "" {
		h.target = canonical
	}
	m.handOff(h, inc, canonical)
}

func (m *ackedDeliveryManager) findTrackLocked(target string) *incarnationTrack {
	if target == "" {
		return nil
	}
	if tr, ok := m.state.Incarnations[target]; ok {
		return tr
	}
	for _, tr := range m.state.Incarnations {
		if tr != nil && (tr.CanonicalID == target || tr.Alias == target || tr.SessionName == target) {
			return tr
		}
	}
	return nil
}

func (m *ackedDeliveryManager) updateTrackLocked(target string, res sessionProbeResult, now time.Time) (*incarnationTrack, bool) {
	key := res.CanonicalID
	if key == "" {
		key = target
	}
	prev := m.findTrackLocked(key)
	if prev == nil {
		prev = m.findTrackLocked(target)
	}
	if prev == nil {
		prev = &incarnationTrack{CanonicalID: key}
	}
	wasRunning := prev.Running
	prevKey := prev.EffectiveKey

	if res.CanonicalID != "" {
		prev.CanonicalID = res.CanonicalID
	}
	if res.Alias != "" {
		prev.Alias = res.Alias
	}
	if res.SessionName != "" {
		prev.SessionName = res.SessionName
	}
	prev.Running = res.Running
	prev.SessionState = res.SessionState
	prev.LastCheckedAt = now

	if res.BaseIncarnation != "" {
		if prev.BaseIncarnation != "" && prev.BaseIncarnation == res.BaseIncarnation {
			if !wasRunning && res.Running {
				// Stopped -> running without base token rotation (e.g. direct
				// chat.go resume outside reconciler): synthesize a fresh
				// incarnation suffix so stranded rows still drain once.
				prev.RestartSeq++
				prev.EffectiveKey = fmt.Sprintf("%s#r%d", res.BaseIncarnation, prev.RestartSeq)
			} else if prev.EffectiveKey == "" {
				prev.EffectiveKey = res.BaseIncarnation
			}
		} else {
			prev.BaseIncarnation = res.BaseIncarnation
			prev.RestartSeq = 0
			prev.EffectiveKey = res.BaseIncarnation
		}
	} else if res.Running {
		if !wasRunning || prev.EffectiveKey == "" {
			prev.RestartSeq++
			prev.EffectiveKey = fmt.Sprintf("live#r%d", prev.RestartSeq)
		}
	}

	if m.state.Incarnations == nil {
		m.state.Incarnations = map[string]*incarnationTrack{}
	}
	m.state.Incarnations[key] = prev
	if target != "" && target != key {
		delete(m.state.Incarnations, target)
	}
	// Canonicalize entry target_session when an alias resolves to canonical ID.
	if res.CanonicalID != "" && res.Alias != "" {
		for _, e := range m.state.Entries {
			if e.TargetSession == res.Alias || e.TargetSession == res.SessionName {
				e.TargetSession = res.CanonicalID
			}
		}
	}
	changed := res.Running && prev.EffectiveKey != "" && (prev.EffectiveKey != prevKey || !wasRunning)
	return prev, changed
}

func (m *ackedDeliveryManager) probeSession(ctx context.Context, target string) (sessionProbeResult, error) {
	if m.cfg.gcAPIBase == "" || m.cfg.cityName == "" || target == "" {
		return sessionProbeResult{SessionState: "no_session"}, errors.New("gc API config missing")
	}
	sessionURL := fmt.Sprintf("%s/v0/city/%s/session/%s", m.cfg.gcAPIBase, url.PathEscape(m.cfg.cityName), url.PathEscape(target))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sessionURL, nil)
	if err != nil {
		return sessionProbeResult{}, err
	}
	req.Header.Set("X-GC-Request", "gc-slack-acked-delivery")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return sessionProbeResult{}, err
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	_ = resp.Body.Close()
	if rerr != nil {
		return sessionProbeResult{}, rerr
	}
	if resp.StatusCode == http.StatusNotFound {
		return sessionProbeResult{Exists: false, Running: false, SessionState: "no_session"}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return sessionProbeResult{}, fmt.Errorf("session probe HTTP %d", resp.StatusCode)
	}
	var sinfo struct {
		ID            string `json:"id"`
		Alias         string `json:"alias"`
		SessionName   string `json:"session_name"`
		Running       bool   `json:"running"`
		State         string `json:"state"`
		Activity      string `json:"activity"`
		InstanceToken string `json:"instance_token"`
		SessionKey    string `json:"session_key"`
	}
	if err := json.Unmarshal(body, &sinfo); err != nil {
		return sessionProbeResult{}, err
	}
	canonical := sinfo.ID
	if canonical == "" {
		canonical = target
	}
	res := sessionProbeResult{
		Exists:      true,
		CanonicalID: canonical,
		Alias:       sinfo.Alias,
		SessionName: sinfo.SessionName,
		Running:     sinfo.Running,
		State:       sinfo.State,
		Activity:    sinfo.Activity,
	}
	// Normalize receiving session state for N3 countable overdue events.
	stLower := strings.ToLower(strings.TrimSpace(sinfo.State))
	actLower := strings.ToLower(strings.TrimSpace(sinfo.Activity))
	if !sinfo.Running || stLower == "asleep" || stLower == "suspended" || stLower == "stopped" || stLower == "closed" {
		res.Running = false
		res.SessionState = "stopped"
	} else if actLower == "in-turn" || actLower == "in_turn" || actLower == "busy" {
		res.SessionState = "in_turn"
	} else {
		res.SessionState = "idle"
	}

	// CHECK FIRST: GET /v0/city/{city}/session/{id} omits session_key and
	// instance_token in gc (f2300f8c48), and session_key is preserved across
	// kill+resume. Read GET /v0/city/{city}/bead/{canonical} for instance_token
	// (minted fresh on every reconciler wake, matching $GC_INSTANCE_TOKEN).
	beadURL := fmt.Sprintf("%s/v0/city/%s/bead/%s", m.cfg.gcAPIBase, url.PathEscape(m.cfg.cityName), url.PathEscape(canonical))
	var beadMeta map[string]string
	if breq, berr := http.NewRequestWithContext(ctx, http.MethodGet, beadURL, nil); berr == nil {
		breq.Header.Set("X-GC-Request", "gc-slack-acked-delivery")
		if bresp, berr := m.httpClient.Do(breq); berr == nil {
			bbody, _ := io.ReadAll(io.LimitReader(bresp.Body, 256*1024))
			_ = bresp.Body.Close()
			if bresp.StatusCode == http.StatusOK {
				var bdoc struct {
					Metadata map[string]string `json:"metadata"`
				}
				if json.Unmarshal(bbody, &bdoc) == nil {
					beadMeta = bdoc.Metadata
				}
			}
		}
	}
	switch {
	case strings.TrimSpace(beadMeta["instance_token"]) != "":
		res.BaseIncarnation = strings.TrimSpace(beadMeta["instance_token"])
	case strings.TrimSpace(sinfo.InstanceToken) != "":
		res.BaseIncarnation = strings.TrimSpace(sinfo.InstanceToken)
	case strings.TrimSpace(beadMeta["generation"]) != "":
		res.BaseIncarnation = "gen:" + strings.TrimSpace(beadMeta["generation"])
	case strings.TrimSpace(sinfo.SessionKey) != "":
		res.BaseIncarnation = strings.TrimSpace(sinfo.SessionKey)
	case strings.TrimSpace(beadMeta["session_key"]) != "":
		res.BaseIncarnation = strings.TrimSpace(beadMeta["session_key"])
	case strings.TrimSpace(beadMeta["awake_started_at"]) != "":
		res.BaseIncarnation = "awake:" + strings.TrimSpace(beadMeta["awake_started_at"])
	}
	return res, nil
}

// HandleSessionStart executes the fast-path ordered startup drain for a newly
// started session incarnation (POST /internal/inbound/session-start).
func (m *ackedDeliveryManager) HandleSessionStart(ctx context.Context, sessionID, incarnationKey string) (int, error) {
	if m == nil {
		return 0, errors.New("acked delivery disabled")
	}
	sessionID = strings.TrimSpace(sessionID)
	incarnationKey = strings.TrimSpace(incarnationKey)
	if sessionID == "" {
		return 0, errors.New("session_id is required")
	}
	// Probe session best-effort to resolve canonical id/alias and fallback incarnation.
	probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
	res, err := m.probeSession(probeCtx, sessionID)
	cancel()
	if err == nil && res.Exists {
		if incarnationKey == "" {
			incarnationKey = res.BaseIncarnation
		}
		if res.CanonicalID != "" {
			sessionID = res.CanonicalID
		}
		res.Running = true
		if incarnationKey != "" {
			res.BaseIncarnation = incarnationKey
		}
		m.mu.Lock()
		tr, _ := m.updateTrackLocked(sessionID, res, m.now())
		if incarnationKey != "" {
			tr.EffectiveKey = incarnationKey
		}
		_ = m.saveLedgerLocked()
		m.mu.Unlock()
	} else if incarnationKey != "" {
		m.mu.Lock()
		tr := m.findTrackLocked(sessionID)
		if tr == nil {
			tr = &incarnationTrack{CanonicalID: sessionID}
			m.state.Incarnations[sessionID] = tr
		}
		tr.Running = true
		tr.EffectiveKey = incarnationKey
		tr.BaseIncarnation = incarnationKey
		tr.SessionState = "idle"
		tr.LastCheckedAt = m.now()
		_ = m.saveLedgerLocked()
		m.mu.Unlock()
	}
	if incarnationKey == "" {
		return 0, errors.New("incarnation_key unavailable")
	}
	return m.drainForIncarnation(ctx, sessionID, incarnationKey, ackedTriggerSessionStart), nil
}

// drainForIncarnation holds live traffic behind the bounded startup drain gate,
// selects all unacked rows lacking incarnationKey, sorts strictly by
// (slack_seq ASC, channel ASC, message_ts ASC), and dispatches each once, in
// that order, under the one order rule (gp-4sje): it stops at its first row
// it cannot conclude now (under another hand-off, accepted by gc and not
// reported on, not due on its ladder, or failed now), and goes on when that
// row concludes (awaitReport wakes it; the poll retries a failed row). Each
// row goes only after gc says, read just before it, that the target still
// runs incarnationKey (gp-2nw3); a drain the session's start hook runs keeps
// the hook's key.
func (m *ackedDeliveryManager) drainForIncarnation(ctx context.Context, target, incarnationKey, trigger string) int {
	drained, _ := m.drainForIncarnationTracked(ctx, target, incarnationKey, trigger, "")
	return drained
}

func (m *ackedDeliveryManager) drainForIncarnationTracked(ctx context.Context, target, incarnationKey, trigger, watchDeliveryID string) (int, bool) {
	if target == "" || incarnationKey == "" {
		return 0, false
	}
	release := m.acquireDrainGate(ctx, target)
	defer release()

	// Snapshot eligible rows under lock BEFORE dispatching.
	m.mu.Lock()
	aliases := m.targetAliasesLocked(target)
	type candidate struct {
		id         string
		slackSeq   uint64
		channel    string
		messageTS  string
		replay     externalInboundMessage
		provenance string
		route      string
		handle     string
	}
	var queue []candidate
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.ReplayInbound == nil {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		if e.hasAttempt(incarnationKey) {
			continue
		}
		queue = append(queue, candidate{
			id:         e.DeliveryID,
			slackSeq:   e.SlackSeq,
			channel:    e.Channel,
			messageTS:  e.MessageTS,
			replay:     *e.ReplayInbound,
			provenance: e.ProvenanceTag,
			route:      e.Route,
			handle:     e.RouteHandle,
		})
	}
	m.mu.Unlock()

	sort.Slice(queue, func(i, j int) bool {
		if queue[i].slackSeq != queue[j].slackSeq {
			return queue[i].slackSeq < queue[j].slackSeq
		}
		if queue[i].channel != queue[j].channel {
			return queue[i].channel < queue[j].channel
		}
		return compareSlackTS(queue[i].messageTS, queue[j].messageTS) < 0
	})

	drained := 0
	stopped := false
	watchedAttempted := false
	for _, item := range queue {
		if ctx.Err() != nil {
			break
		}
		if !m.AcquireDispatchClaim(item.id) {
			// Under another hand-off, or accepted by gc and not reported
			// on: not concluded, so nothing after it goes yet.
			stopped = true
			break
		}
		// Re-check under lock that entry was not acked or dispatched
		// concurrently, and the one order rule.
		check := func() (skip, hold bool) {
			m.mu.Lock()
			defer m.mu.Unlock()
			e, ok := m.state.Entries[item.id]
			skip = !ok || e.State == "acked" || e.hasAttempt(incarnationKey)
			hold = !skip && (m.earlierUnconcludedLocked(target, incarnationKey, item.id) || !m.dueLocked(e, incarnationKey, m.now()))
			return skip, hold
		}
		skip, hold := check()
		// The incarnation the caller read before the drain gate, and before
		// the rows ahead went, is read again from gc before this row goes
		// (gp-2nw3): the drain stops unless gc says the target still runs
		// it, and the next drain takes the row to the incarnation gc names
		// then. The row is checked again after the read, so the last check
		// is the one just before the send. A drain the session's start hook
		// runs keeps the hook's key.
		if !skip && !hold && trigger != ackedTriggerSessionStart {
			if !m.stillRuns(ctx, target, incarnationKey) {
				m.ReleaseDispatchClaim(item.id)
				stopped = true
				m.wakeDrain()
				break
			}
			skip, hold = check()
		}
		if skip {
			m.ReleaseDispatchClaim(item.id)
			continue
		}
		if hold {
			m.ReleaseDispatchClaim(item.id)
			stopped = true
			break
		}

		if item.id == watchDeliveryID {
			watchedAttempted = true
		}
		h := ackedHandOff{id: item.id, target: target, route: item.route, handle: item.handle, replay: item.replay}
		res := m.send(h, incarnationKey)
		handedOver, reason := ackedHandOffVerdict(res.receipt, res.err, m.cfg.deliveryReceiptGate)
		movedToSession := false
		if res.accepted == nil && !handedOver && reason == "no_route" && h.route == ackedRouteRoom {
			// gc has no session on this conversation's route: the row moves
			// to the target's own route and goes there now, in its place in
			// the order.
			movedToSession = true
			h.route = ackedRouteSession
			res = m.send(h, incarnationKey)
			handedOver, reason = ackedHandOffVerdict(res.receipt, res.err, m.cfg.deliveryReceiptGate)
		}
		if res.accepted != nil {
			// gc accepted the post for later (gp-prdt): the row is handed
			// over when gc reports it delivered, not now, and every later
			// row waits behind it (gp-4sje); awaitReport wakes the drain.
			if movedToSession {
				m.mu.Lock()
				if e, ok := m.state.Entries[item.id]; ok && e.State != "acked" {
					e.Route = ackedRouteSession
				}
				m.mu.Unlock()
			}
			m.concludeLater(item.id, res)
			m.ReleaseDispatchClaim(item.id)
			stopped = true
			break
		}

		m.mu.Lock()
		e, ok := m.state.Entries[item.id]
		if ok && e.State != "acked" {
			now := m.now()
			if movedToSession {
				e.Route = ackedRouteSession
			}
			if !handedOver {
				// Owed: it goes again first, on its ladder.
				stopped = true
				e.RetryCount++
				e.NextRetryAt = now.Add(m.retryDelay(e.RetryCount - 1))
				e.RetryIncarnation = incarnationKey
				_ = m.saveLedgerLocked()
				m.appendEventLocked(ackedDeliveryEvent{
					TS:             now,
					Event:          "drain_failed",
					DeliveryID:     e.DeliveryID,
					Channel:        e.Channel,
					MessageTS:      e.MessageTS,
					TargetSession:  e.TargetSession,
					IncarnationKey: incarnationKey,
					Trigger:        trigger,
					Reason:         reason,
				})
			} else {
				if !e.hasAttempt(incarnationKey) {
					e.Attempts = append(e.Attempts, ackedDeliveryAttempt{
						IncarnationKey: incarnationKey,
						ReceiptID:      res.receipt.id,
						DispatchedAt:   now,
						PayloadSHA256:  res.digest,
					})
				}
				if e.State == "pending" {
					e.State = "in_flight"
				}
				e.NextRetryAt = time.Time{}
				e.RetryIncarnation = ""
				_ = m.saveLedgerLocked()
				m.appendEventLocked(ackedDeliveryEvent{
					TS:             now,
					Event:          "drained",
					DeliveryID:     e.DeliveryID,
					Channel:        e.Channel,
					MessageTS:      e.MessageTS,
					SlackSeq:       e.SlackSeq,
					TargetSession:  e.TargetSession,
					IncarnationKey: incarnationKey,
					ReceiptID:      res.receipt.id,
					Trigger:        trigger,
				})
				drained++
			}
		}
		m.mu.Unlock()
		m.ReleaseDispatchClaim(item.id)
		if stopped {
			break
		}
	}
	if ctx.Err() == nil && !stopped {
		m.mu.Lock()
		if tr := m.findTrackLocked(target); tr != nil && tr.EffectiveKey == incarnationKey && tr.DrainedIncarnation != incarnationKey {
			tr.DrainedIncarnation = incarnationKey
			_ = m.saveLedgerLocked()
		}
		m.mu.Unlock()
	}
	return drained, watchedAttempted
}

func (m *ackedDeliveryManager) ackEntryLocked(e *ackedDeliveryEntry, incarnationKey, ackKind string, now time.Time) (acked bool, healthFlipped bool) {
	if e == nil || e.State == "acked" {
		return false, false
	}
	e.State = "acked"
	e.AckedAt = now
	e.AckIncarnation = incarnationKey
	e.AckKind = ackKind
	// Immediate compaction to coordinates-only: zero message text retained.
	e.ReplayInbound = nil
	e.ReplayParts = nil
	e.NextRetryAt = time.Time{}
	e.AcceptedRequest = nil
	defer m.signalOrderLocked()
	_ = m.saveLedgerLocked()
	latency := int64(max(0, now.Sub(e.CreatedAt).Seconds()))
	m.appendEventLocked(ackedDeliveryEvent{
		TS:             now,
		Event:          "acked",
		DeliveryID:     e.DeliveryID,
		Channel:        e.Channel,
		MessageTS:      e.MessageTS,
		ThreadTS:       e.ThreadTS,
		SlackSeq:       e.SlackSeq,
		TargetSession:  e.TargetSession,
		IncarnationKey: incarnationKey,
		AckKind:        ackKind,
		LatencySeconds: latency,
	})
	flipped := m.refreshHealthLocked(now)
	return true, flipped
}

// AckExplicit records an explicit session ack (POST /internal/inbound/ack).
func (m *ackedDeliveryManager) AckExplicit(ctx context.Context, deliveryID, sessionID, incarnationKey string) (bool, error) {
	if m == nil {
		return false, errors.New("acked delivery disabled")
	}
	deliveryID = strings.TrimSpace(deliveryID)
	if deliveryID == "" {
		return false, errors.New("delivery_id is required")
	}
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok {
		m.mu.Unlock()
		return false, os.ErrNotExist
	}
	if e.State == "acked" {
		m.mu.Unlock()
		return true, nil
	}
	if incarnationKey == "" {
		if tr := m.findTrackLocked(e.TargetSession); tr != nil {
			incarnationKey = tr.EffectiveKey
		}
	}
	_, flipped := m.ackEntryLocked(e, incarnationKey, "explicit", m.now())
	m.mu.Unlock()
	if flipped && m.onHealthFlip != nil {
		go m.onHealthFlip(ctx)
	}
	return true, nil
}

// AckFromTranscript records a verified rendered-transcript proof for each
// unacked entry matching (channel, messageTS) whose hand-off the proof
// shows (transcriptShowsHandOffLocked). sessionID is the session whose
// transcript the ingestion observer read, and proofKind the ProofKind of
// the journal record it proved.
func (m *ackedDeliveryManager) AckFromTranscript(ctx context.Context, channel, messageTS, sessionID, proofKind string, evidence *ingestionEvidence) {
	if m == nil || evidence == nil {
		return
	}
	m.mu.Lock()
	now := m.now()
	flipped := false
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.Channel != channel || e.MessageTS != messageTS {
			continue
		}
		if !m.transcriptShowsHandOffLocked(e, sessionID, proofKind) {
			continue
		}
		inc := ""
		if tr := m.findTrackLocked(e.TargetSession); tr != nil {
			inc = tr.EffectiveKey
		}
		if inc == "" && len(e.Attempts) > 0 {
			inc = e.Attempts[len(e.Attempts)-1].IncarnationKey
		}
		_, fl := m.ackEntryLocked(e, inc, "rendered_transcript", now)
		if fl {
			flipped = true
		}
	}
	m.mu.Unlock()
	if flipped && m.onHealthFlip != nil {
		go m.onHealthFlip(ctx)
	}
}

// transcriptShowsHandOffLocked is the one rule of whose transcript proves
// that row e reached its target (gp-2nw3 round 5): a transcript that shows
// the row's own hand-off. The target's own transcript does, under any name
// gc gives the target. For a row the room's route hands over, the room's
// channel copy (proof kind extmsg) does too, in the transcript of whichever
// session gc binds the room to: that copy is the row's hand-off. No other
// copy of the line in another session does: the room audience's copy of a
// row handed to the target by its own route, and a mention-only twin's copy
// of any row. Acknowledging a row on one of those, while the row's own
// hand-off was left to the drain, dropped a line the drain still owed.
func (m *ackedDeliveryManager) transcriptShowsHandOffLocked(e *ackedDeliveryEntry, sessionID, proofKind string) bool {
	if sessionID != "" && slices.Contains(m.targetAliasesLocked(e.TargetSession), sessionID) {
		return true
	}
	return e.Route != ackedRouteSession && proofKind == "extmsg"
}

// AckFromSessionAct records an explicit ack ONLY when the SAME live incarnation
// that actually received the adapter dispatch calls /react or /publish.
// Out-of-band sweep reactions from a different incarnation (or missing
// incarnation proof) are strictly rejected.
func (m *ackedDeliveryManager) AckFromSessionAct(ctx context.Context, channel, messageTS, threadTS, sessionID, incarnationKey, kind string) bool {
	if m == nil || strings.TrimSpace(incarnationKey) == "" {
		return false
	}
	m.mu.Lock()
	now := m.now()
	ackedAny := false
	flipped := false
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.Channel != channel {
			continue
		}
		// Must prove THIS incarnation was dispatched this entry by the adapter.
		if !e.hasAttempt(incarnationKey) {
			continue
		}
		// Must also match the live incarnation if tracked.
		if tr := m.findTrackLocked(e.TargetSession); tr != nil && tr.EffectiveKey != "" && tr.EffectiveKey != incarnationKey {
			continue
		}
		if sessionID != "" {
			aliases := m.targetAliasesLocked(e.TargetSession)
			if !m.entryMatchesTargetLocked(sessionID, aliases) {
				continue
			}
		}
		switch kind {
		case "reaction":
			if e.MessageTS != messageTS {
				continue
			}
		case "reply":
			thread := e.ThreadTS
			if thread == "" {
				thread = e.MessageTS
			}
			matchesThread := threadTS == thread || threadTS == e.MessageTS
			if !matchesThread || compareSlackTS(messageTS, e.MessageTS) <= 0 {
				continue
			}
		default:
			continue
		}
		ok, fl := m.ackEntryLocked(e, incarnationKey, "explicit", now)
		if ok {
			ackedAny = true
		}
		if fl {
			flipped = true
		}
	}
	m.mu.Unlock()
	if flipped && m.onHealthFlip != nil {
		go m.onHealthFlip(ctx)
	}
	return ackedAny
}

func (m *ackedDeliveryManager) run(ctx context.Context) {
	if m == nil {
		return
	}
	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	// A request a previous adapter wrote on a row is confirmed before the
	// row is posted again (gp-4sje).
	m.resumeAccepted()
	// Run an immediate startup pass so reloaded ledger entries drain promptly.
	m.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick(ctx)
		case <-m.drainNow:
			m.tick(ctx)
		}
	}
}

func (m *ackedDeliveryManager) tick(ctx context.Context) {
	if m == nil || (m.cfg.draining != nil && m.cfg.draining.Load()) {
		return
	}
	// 1. Collect targets with unacked rows (plus default policy target).
	m.mu.Lock()
	targetSet := map[string]bool{}
	for _, e := range m.state.Entries {
		if e.State != "acked" && e.TargetSession != "" {
			targetSet[e.TargetSession] = true
		}
	}
	if def := m.policy.TargetForChannel(""); def != "" {
		targetSet[def] = true
	}
	targets := make([]string, 0, len(targetSet))
	for t := range targetSet {
		targets = append(targets, t)
	}
	sort.Strings(targets)
	m.mu.Unlock()

	// 2. For each target: probe incarnation, drain on change or pending retry, verify rendered transcripts.
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
		res, err := m.probeSession(probeCtx, target)
		cancel()
		if err != nil {
			continue
		}
		m.mu.Lock()
		tr, incarnationChanged := m.updateTrackLocked(target, res, m.now())
		canonical := tr.CanonicalID
		effKey := tr.EffectiveKey
		drainedInc := tr.DrainedIncarnation
		running := tr.Running
		_ = m.saveLedgerLocked()
		m.mu.Unlock()

		if running && effKey != "" {
			if incarnationChanged || drainedInc != effKey || m.hasDuePendingForIncarnation(canonical, effKey) {
				m.drainForIncarnation(ctx, canonical, effKey, "poll")
			}
			m.verifyRenderedTranscripts(ctx, canonical, effKey)
		}
	}

	// 3. Recompute overdue state, emit overdue_open / overdue_clear events, write health file, prune old acked rows.
	m.mu.Lock()
	now := m.now()
	flipped := m.refreshHealthLocked(now)
	m.pruneOldAckedLocked(now)
	m.mu.Unlock()

	if flipped && m.onHealthFlip != nil {
		m.onHealthFlip(ctx)
	}
}

func (m *ackedDeliveryManager) hasDuePendingForIncarnation(target, incarnationKey string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	aliases := m.targetAliasesLocked(target)
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.ReplayInbound == nil {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		if e.hasAttempt(incarnationKey) || e.AcceptedRequest != nil {
			continue
		}
		if m.dueLocked(e, incarnationKey, now) {
			return true
		}
	}
	return false
}

func (m *ackedDeliveryManager) verifyRenderedTranscripts(ctx context.Context, canonicalSession, incarnationKey string) {
	m.mu.Lock()
	aliases := m.targetAliasesLocked(canonicalSession)
	var unacked []*ackedDeliveryEntry
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.PayloadSHA256 == "" {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		// Copy value needed for proof matching.
		cp := *e
		cp.Attempts = slices.Clone(e.Attempts)
		unacked = append(unacked, &cp)
	}
	m.mu.Unlock()
	if len(unacked) == 0 {
		return
	}
	o := &ingestionObserver{cfg: m.cfg, now: m.now}
	fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	rawMsgs, err := o.fetchTranscript(fetchCtx, canonicalSession)
	cancel()
	if err != nil || len(rawMsgs) == 0 {
		return
	}
	provider := m.cfg.provider
	if provider == "" {
		provider = "slack"
	}
	var matchedIDs []string
	for _, e := range unacked {
		records := []inboundJournalRecord{{
			Provider:       provider,
			Channel:        e.Channel,
			MessageTS:      e.MessageTS,
			ThreadTS:       e.ThreadTS,
			TargetSessions: []string{canonicalSession},
			PayloadSHA256:  e.PayloadSHA256,
			ProofKind:      "extmsg",
			StartedAt:      e.CreatedAt,
			DeliveredAt:    e.lastAttemptTime(),
		}}
		if e.Route == ackedRouteSession {
			// A session-route hand-off shows in the transcript as the
			// whole reminder it sent (gp-67i4).
			records = records[:0]
			for _, a := range e.Attempts {
				if a.PayloadSHA256 == "" {
					continue
				}
				records = append(records, inboundJournalRecord{
					Provider:       provider,
					Channel:        e.Channel,
					MessageTS:      e.MessageTS,
					ThreadTS:       e.ThreadTS,
					TargetSessions: []string{canonicalSession},
					PayloadSHA256:  a.PayloadSHA256,
					ProofKind:      "session",
					StartedAt:      e.CreatedAt,
					DeliveredAt:    a.DispatchedAt,
				})
			}
		}
	proof:
		for _, r := range records {
			for _, raw := range rawMsgs {
				if ingestionProof(raw, r) != nil {
					matchedIDs = append(matchedIDs, e.DeliveryID)
					break proof
				}
			}
		}
	}
	if len(matchedIDs) == 0 {
		return
	}
	m.mu.Lock()
	now := m.now()
	flipped := false
	for _, id := range matchedIDs {
		if e, ok := m.state.Entries[id]; ok {
			_, fl := m.ackEntryLocked(e, incarnationKey, "rendered_transcript", now)
			if fl {
				flipped = true
			}
		}
	}
	m.mu.Unlock()
	if flipped && m.onHealthFlip != nil {
		m.onHealthFlip(ctx)
	}
}

func (m *ackedDeliveryManager) refreshHealthLocked(now time.Time) (flipped bool) {
	unackedCount := 0
	overdueCount := 0
	var oldestUnacked time.Time
	var oldestOverdueEntry *ackedDeliveryEntry
	targetSet := map[string]bool{}
	channelSet := map[string]bool{}
	var overdueIDs []string
	ledgerChanged := false

	for _, e := range m.state.Entries {
		if e.State == "acked" {
			continue
		}
		unackedCount++
		if oldestUnacked.IsZero() || e.CreatedAt.Before(oldestUnacked) {
			oldestUnacked = e.CreatedAt
		}
		if !now.Before(e.CreatedAt.Add(m.bound)) {
			overdueCount++
			if e.State != "overdue" {
				e.State = "overdue"
				ledgerChanged = true
			}
			if e.OverdueSince.IsZero() {
				e.OverdueSince = now
				ledgerChanged = true
			}
			if oldestOverdueEntry == nil || e.CreatedAt.Before(oldestOverdueEntry.CreatedAt) {
				oldestOverdueEntry = e
			}
			if e.TargetSession != "" {
				targetSet[e.TargetSession] = true
			}
			if e.Channel != "" {
				channelSet[e.Channel] = true
			}
			overdueIDs = append(overdueIDs, e.DeliveryID)
		}
	}
	sort.Strings(overdueIDs)

	targets := make([]string, 0, len(targetSet))
	for t := range targetSet {
		targets = append(targets, t)
	}
	sort.Strings(targets)
	channels := make([]string, 0, len(channelSet))
	for c := range channelSet {
		channels = append(channels, c)
	}
	sort.Strings(channels)

	sessionStateFor := func(target string) (state string, inc string) {
		if tr := m.findTrackLocked(target); tr != nil {
			st := tr.SessionState
			if st == "" {
				if tr.Running {
					st = "idle"
				} else {
					st = "stopped"
				}
			}
			return st, tr.EffectiveKey
		}
		return "no_session", ""
	}

	oldestAge := int64(0)
	if !oldestUnacked.IsZero() {
		oldestAge = int64(max(0, now.Sub(oldestUnacked).Seconds()))
	}
	boundSec := int(m.bound.Seconds())
	if boundSec <= 0 {
		boundSec = 1
	}

	primaryTarget := ""
	if oldestOverdueEntry != nil {
		primaryTarget = oldestOverdueEntry.TargetSession
	} else if len(targets) > 0 {
		primaryTarget = targets[0]
	}
	primaryState, primaryInc := sessionStateFor(primaryTarget)

	// N3: log every overdue open and clear row in text-free events-*.jsonl with
	// receiving session state (in_turn, idle, stopped, no_session) and oldest age.
	if overdueCount > 0 && !m.state.OverdueActive {
		m.state.OverdueActive = true
		m.state.OverdueSince = now
		if m.state.OverdueCounts == nil {
			m.state.OverdueCounts = emptyOverdueCounts()
		}
		m.state.OverdueCounts[primaryState]++
		ledgerChanged = true
		flipped = true
		m.appendEventLocked(ackedDeliveryEvent{
			TS:               now,
			Event:            "overdue_open",
			SessionState:     primaryState,
			OldestAgeSeconds: oldestAge,
			OverdueCount:     overdueCount,
			UnackedCount:     unackedCount,
			BoundSeconds:     boundSec,
			TargetSessions:   targets,
			IncarnationKey:   primaryInc,
			Channels:         channels,
			DeliveryIDs:      overdueIDs,
		})
	} else if overdueCount == 0 && m.state.OverdueActive {
		dur := int64(max(0, now.Sub(m.state.OverdueSince).Seconds()))
		// Capture clear age from the most recently acked overdue entry if any.
		clearAge := oldestAge
		clearTarget := primaryTarget
		for _, e := range m.state.Entries {
			if e.State == "acked" && !e.OverdueSince.IsZero() && !e.AckedAt.IsZero() && !e.AckedAt.Before(m.state.OverdueSince) {
				age := int64(max(0, e.AckedAt.Sub(e.CreatedAt).Seconds()))
				if age > clearAge {
					clearAge = age
					clearTarget = e.TargetSession
				}
			}
		}
		clearState, clearInc := sessionStateFor(clearTarget)
		m.state.OverdueActive = false
		m.state.OverdueSince = time.Time{}
		ledgerChanged = true
		flipped = true
		m.appendEventLocked(ackedDeliveryEvent{
			TS:               now,
			Event:            "overdue_clear",
			SessionState:     clearState,
			OldestAgeSeconds: clearAge,
			DurationSeconds:  dur,
			OverdueCount:     0,
			UnackedCount:     unackedCount,
			BoundSeconds:     boundSec,
			TargetSessions:   targets,
			IncarnationKey:   clearInc,
		})
	}

	if ledgerChanged {
		_ = m.saveLedgerLocked()
	}

	status := neversilent.AckedDeliveryStatus{
		State:        "ok",
		CheckedAt:    now,
		BoundSeconds: boundSec,
		UnackedCount: unackedCount,
		OverdueCount: overdueCount,
	}
	if overdueCount > 0 {
		status.State = "unacked_overdue"
		status.Since = m.state.OverdueSince
		status.OldestUnackedAt = oldestUnacked
		status.OldestAgeSeconds = oldestAge
		status.TargetSessions = targets
		status.IncarnationKey = primaryInc
		status.Channels = channels
		status.Reason = fmt.Sprintf("%d guaranteed message(s) unacknowledged past %ds bound", overdueCount, boundSec)
	}
	m.lastHealth = status

	if b, err := json.MarshalIndent(status, "", "  "); err == nil {
		if err := ackedAtomicSave(m.healthPath, b); err != nil {
			log.Printf("acked-delivery: write health file: %v", err)
		}
	}
	return flipped
}

func (m *ackedDeliveryManager) pruneOldAckedLocked(now time.Time) {
	cutoff := now.Add(-ackedDeliveryRetention)
	changed := false
	for id, e := range m.state.Entries {
		if e.State == "acked" && !e.AckedAt.IsZero() && e.AckedAt.Before(cutoff) {
			delete(m.state.Entries, id)
			changed = true
		}
	}
	if changed {
		_ = m.saveLedgerLocked()
	}
}

// HealthStatus returns the latest zero-text AckedDeliveryStatus snapshot.
func (m *ackedDeliveryManager) HealthStatus() *neversilent.AckedDeliveryStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.lastHealth
	cp.TargetSessions = slices.Clone(m.lastHealth.TargetSessions)
	cp.Channels = slices.Clone(m.lastHealth.Channels)
	return &cp
}

func (m *ackedDeliveryManager) healthzLine() string {
	if m == nil {
		return ""
	}
	st := m.HealthStatus()
	if st != nil && st.OverdueCount > 0 {
		return "acked_delivery=overdue\n"
	}
	return "acked_delivery=ok\n"
}

// OverdueForNeverSilent supplies neversilent.Engine with both the status block
// and zero-text Message coordinates for overdue guaranteed deliveries.
func (m *ackedDeliveryManager) OverdueForNeverSilent(now time.Time) (*neversilent.AckedDeliveryStatus, []neversilent.Message) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.lastHealth
	cp.TargetSessions = slices.Clone(m.lastHealth.TargetSessions)
	cp.Channels = slices.Clone(m.lastHealth.Channels)
	var overdue []neversilent.Message
	for _, e := range m.state.Entries {
		if e.State == "acked" || now.Before(e.CreatedAt.Add(m.bound)) {
			continue
		}
		thread := e.ThreadTS
		if thread == "" {
			thread = e.MessageTS
		}
		var targets []string
		if e.TargetSession != "" {
			targets = []string{e.TargetSession}
		}
		overdue = append(overdue, neversilent.Message{
			ID:           "acked:" + e.DeliveryID,
			Conversation: e.Channel,
			Thread:       thread,
			Created:      e.CreatedAt,
			Targets:      targets,
		})
	}
	sort.Slice(overdue, func(i, j int) bool {
		if overdue[i].Created.Equal(overdue[j].Created) {
			return overdue[i].ID < overdue[j].ID
		}
		return overdue[i].Created.Before(overdue[j].Created)
	})
	return &cp, overdue
}

// --- Internal HTTP routes ---

func (m *ackedDeliveryManager) handleAck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if m == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"ok":false,"error":"acked delivery disabled"}`)
		return
	}
	var req struct {
		DeliveryID     string `json:"delivery_id"`
		SessionID      string `json:"session_id"`
		IncarnationKey string `json:"incarnation_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid JSON"}`)
		return
	}
	if strings.TrimSpace(req.DeliveryID) == "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error":"delivery_id is required"}`)
		return
	}
	ok, err := m.AckExplicit(r.Context(), req.DeliveryID, req.SessionID, req.IncarnationKey)
	if errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"ok":false,"error":"delivery_id not found"}`)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":          true,
		"delivery_id": req.DeliveryID,
		"acked":       ok,
		"state":       "acked",
	})
}

func (m *ackedDeliveryManager) handleSessionStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if m == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"ok":false,"error":"acked delivery disabled"}`)
		return
	}
	var req struct {
		SessionID      string `json:"session_id"`
		IncarnationKey string `json:"incarnation_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid JSON"}`)
		return
	}
	drained, err := m.HandleSessionStart(r.Context(), req.SessionID, req.IncarnationKey)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":              true,
		"session_id":      req.SessionID,
		"incarnation_key": req.IncarnationKey,
		"drained":         drained,
	})
}

// handleUnacked serves GET /internal/inbound/unacked (zero message text).
func (m *ackedDeliveryManager) handleUnacked(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if m == nil {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"enabled":                           false,
			"bound_seconds":                     int(defaultGuaranteedDeliveryBound.Seconds()),
			"unacked":                           []any{},
			"overdue_episodes_by_session_state": emptyOverdueCounts(),
		})
		return
	}
	filterSession := strings.TrimSpace(r.URL.Query().Get("session"))
	m.mu.Lock()
	now := m.now()
	type rowSummary struct {
		DeliveryID      string    `json:"delivery_id"`
		Channel         string    `json:"channel"`
		MessageTS       string    `json:"message_ts"`
		ThreadTS        string    `json:"thread_ts,omitempty"`
		SlackSeq        uint64    `json:"slack_seq"`
		AuthorID        string    `json:"author_id"`
		PriorityClass   string    `json:"priority_class"`
		TargetSession   string    `json:"target_session"`
		State           string    `json:"state"`
		CreatedAt       time.Time `json:"created_at"`
		AgeSeconds      int64     `json:"age_seconds"`
		AttemptCount    int       `json:"attempt_count"`
		LastIncarnation string    `json:"last_incarnation,omitempty"`
	}
	var rows []rowSummary
	var filterAliases []string
	if filterSession != "" {
		filterAliases = m.targetAliasesLocked(filterSession)
	}
	for _, e := range m.state.Entries {
		if e.State == "acked" {
			continue
		}
		if filterSession != "" && !m.entryMatchesTargetLocked(e.TargetSession, filterAliases) {
			continue
		}
		lastInc := ""
		if len(e.Attempts) > 0 {
			lastInc = e.Attempts[len(e.Attempts)-1].IncarnationKey
		}
		rows = append(rows, rowSummary{
			DeliveryID:      e.DeliveryID,
			Channel:         e.Channel,
			MessageTS:       e.MessageTS,
			ThreadTS:        e.ThreadTS,
			SlackSeq:        e.SlackSeq,
			AuthorID:        e.AuthorID,
			PriorityClass:   e.PriorityClass,
			TargetSession:   e.TargetSession,
			State:           e.State,
			CreatedAt:       e.CreatedAt,
			AgeSeconds:      int64(max(0, now.Sub(e.CreatedAt).Seconds())),
			AttemptCount:    len(e.Attempts),
			LastIncarnation: lastInc,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].SlackSeq != rows[j].SlackSeq {
			return rows[i].SlackSeq < rows[j].SlackSeq
		}
		if rows[i].Channel != rows[j].Channel {
			return rows[i].Channel < rows[j].Channel
		}
		return compareSlackTS(rows[i].MessageTS, rows[j].MessageTS) < 0
	})
	if rows == nil {
		rows = []rowSummary{}
	}
	counts := emptyOverdueCounts()
	for k, v := range m.state.OverdueCounts {
		counts[k] = v
	}
	health := m.lastHealth
	boundSec := int(m.bound.Seconds())
	m.mu.Unlock()

	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled":                           true,
		"bound_seconds":                     boundSec,
		"health":                            health,
		"unacked":                           rows,
		"overdue_episodes_by_session_state": counts,
	})
}
