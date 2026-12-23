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
	"syscall"
	"time"

	"github.com/sjarmak/gc-slack-adapter/internal/neversilent"
)

const (
	ackedDeliveryEnv               = "SLACK_ACKED_DELIVERY"
	defaultGuaranteedDeliveryBound = 180 * time.Second
	defaultAckedDeliveryPoll       = 5 * time.Second
	defaultAckedDeliveryDrainGate  = 15 * time.Second
	ackedDeliveryRetention         = 7 * 24 * time.Hour
	maxGuaranteedDeliveryBytes     = 1 << 20
	ackedDeliveryProbeTimeout      = 3 * time.Second
	ackedDeliveryEventsDirName     = "acked-delivery"
	ackedDeliveryHealthFileName    = "never-silent-health.json"
	ackedDeliveryPolicyFileName    = "guaranteed_delivery.json"
	ackedDeliveryLedgerFileName    = "ledger.json"
	ackedDeliveryTagPrefix         = "[acked-delivery:"
	ackedDeliveryTagSuffix         = "]"
)

// The route a guaranteed row reaches its target by (gp-dqk1w). The room's
// route is gc's /extmsg/inbound for the line's conversation.
const (
	ackedRouteRoom = ""
	// ackedRouteOwn: gc answered no_route on the room's route (it binds no
	// session to the conversation) and no other lane of this adapter
	// carries the line to the target, so the row goes by the target's own
	// message route, as a split room's missing copy does.
	ackedRouteOwn = "own"
	// ackedRouteLane: gc answered no_route and the alias leg or the
	// mention-only lane carries the line to the target by that route. The
	// ledger sends no copy of its own and holds no later row back: the row
	// stays owed for the target's transcript proof of the lane's copy.
	ackedRouteLane = "lane"
)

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
	// QueuedAt is when gc last answered this line with its queue (pending,
	// nothing landed: "do not resend"). gc then delivers it at the target's
	// next safe boundary, a new incarnation included, so no drain replays
	// it until ingestionQueuedWindow has passed without proof (gp-oq5a).
	QueuedAt time.Time `json:"queued_at,omitempty"`
	// Recovery owns the missing copies of a split room. Later incarnation
	// replays must address only the guaranteed target, never the room.
	RoomSplit *receiptMembership `json:"room_split,omitempty"`
	// Preserve receipt evidence across restart when the first probe failed.
	// No replay is suppressed until the target resolves to a queued member.
	UnresolvedQueue *receiptMembership `json:"unresolved_queue,omitempty"`
	// LaneSessions names, at admission, the sessions another lane of this
	// adapter hands the line to by their own message route: the alias
	// leg's session and the mention-only lane's targets (gp-dqk1w).
	LaneSessions []string `json:"lane_sessions,omitempty"`
	// LanesRecorded says admission wrote LaneSessions, even when empty. A
	// row an adapter before it admitted names no lanes, so its lanes are
	// read from the line itself (reachedByLaneLocked).
	LanesRecorded bool `json:"lanes_recorded,omitempty"`
	// Route is how the row reaches its target: ackedRouteRoom,
	// ackedRouteOwn or ackedRouteLane (gp-dqk1w).
	Route string `json:"route,omitempty"`
	// OwnRouteDigests are the digests of the reminders the ledger posted
	// for the row by its target's own route: the target's transcript
	// proves such a copy by its rendered reminder, not by gc's extmsg
	// envelope (verifyRenderedTranscripts).
	OwnRouteDigests []string `json:"own_route_digests,omitempty"`
	// RefusedStatus is the status gc refused the row's payload with for good
	// the last time it was posted (400, 413, 415 or 422). The row stays owed,
	// goes again on its backoff and is named by the overdue alarm, but holds
	// no later row of its target back.
	RefusedStatus int `json:"refused_status,omitempty"`
	// AcceptedRequest is a post that gc accepted for later (HTTP 202) and
	// has not reported on (gp-dqk1w). It is written on the row before the
	// row's dispatch claim is released, so no hand-off takes the row while
	// it is set, and an adapter restarted meanwhile confirms the request on
	// gc's event stream before it posts the row again.
	AcceptedRequest *ackedAcceptedRequest `json:"accepted_request,omitempty"`
}

// ackedAcceptedRequest is one post gc answered 202 for: the request gc
// reports on, on its event stream after EventCursor, and the incarnation
// the post was made to.
type ackedAcceptedRequest struct {
	RequestID      string    `json:"request_id"`
	EventCursor    string    `json:"event_cursor"`
	SessionID      string    `json:"session_id"`
	IncarnationKey string    `json:"incarnation_key"`
	AcceptedAt     time.Time `json:"accepted_at"`
}

type receiptMembership struct {
	At       time.Time `json:"at"`
	Sessions []string  `json:"sessions"`
}

func (q *receiptMembership) matches(names []string) bool {
	for _, id := range q.Sessions {
		if slices.Contains(names, id) {
			return true
		}
	}
	return false
}

// recordQueueLocked records when gc answered the target's own copy with
// its queue (receipt member queued). Only a member verified as the target or
// one of its resolved aliases counts: a copy gc queued for another member of
// the room says nothing of the target's. In a split room, persist the
// missing copies independently so even an immediate ack cannot cancel them.
// Return true when the split covers this target's current attempt, even
// though a sibling's miss made the room verdict unconfirmed.
func (m *ackedDeliveryManager) recordQueueLocked(e *ackedDeliveryEntry, receipt deliveryReceipt, now time.Time) bool {
	if !m.cfg.deliveryReceiptGate || !receipt.present {
		return false
	}
	e.UnresolvedQueue = nil
	aliases := m.targetAliasesLocked(e.TargetSession)
	split := false
	if _, missed, pasting := receipt.queuedMembers(true); len(missed)+len(pasting) != 0 && e.ReplayInbound != nil {
		if r := m.cfg.inboundRecovery; r != nil {
			r.mu.Lock()
			room := inboundRecoveryEntry{
				Inbound: *e.ReplayInbound, OriginalReceiptID: receipt.id, HeldAt: now,
			}
			r.holdRoomMembersLocked(room, missed)
			// The ledger has no room poll of its own. Persist each wait
			// independently so even an immediate target ack cannot end it.
			room.PendingReceiptID = receipt.id
			r.holdRoomMembersLocked(room, pasting)
			if err := r.saveLocked(); err != nil {
				log.Printf("acked-delivery: persist room member retries: %v", err)
			}
			r.mu.Unlock()
			split = true
			// Only the members with independent recovery work need a
			// guard against competing direct sends. QueuedAt handles a
			// real queue. A delivered target can replay on replacement.
			e.RoomSplit = &receiptMembership{At: now, Sessions: append(missed, pasting...)}
			if e.RoomSplit.matches(aliases) {
				e.RoomSplit.Sessions = []string{e.TargetSession}
			}
		}
	}
	// Without a member retry, the room replay is the refused member's copy.
	if !split && receipt.memberRefused() {
		return false
	}
	var queued []string
	listed, covered := false, false
	for _, member := range receipt.members {
		if slices.Contains(aliases, member.SessionID) {
			listed = true
			if member.queued() {
				e.QueuedAt = now
				return split
			}
			covered = covered || member.roomState() == memberCovered
			continue
		}
		if member.SessionID != "" && member.queued() {
			queued = append(queued, member.SessionID)
		}
	}
	if !listed && len(queued) > 0 && m.state.Incarnations[e.TargetSession] == nil {
		e.UnresolvedQueue = &receiptMembership{At: now, Sessions: queued}
	}
	return split && covered
}

// heldByGcQueue reports whether gc still holds this line in its queue, inside
// the window the ingestion observer gives such a line. A replay inside it
// would hand the target a second copy and every other room member a
// duplicate. The transcript check can still acknowledge it.
func (e *ackedDeliveryEntry) heldByGcQueue(now time.Time) bool {
	if !e.QueuedAt.IsZero() && now.Before(e.QueuedAt.Add(ingestionQueuedWindow)) {
		return true
	}
	// A split member with its own outstanding recovery must not get
	// another direct send from a simultaneous incarnation drain.
	q := e.RoomSplit
	return q != nil && slices.Contains(q.Sessions, e.TargetSession) && now.Before(q.At.Add(ingestionQueuedWindow))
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
	// IdentityRead: gc answered the read that names the process (the
	// session's bead, or an instance token on the session itself). Without
	// it BaseIncarnation is a fallback, which is no evidence of the same
	// process (gp-dqk1w).
	IdentityRead bool
}

type ackedDeliveryManager struct {
	mu           sync.Mutex
	gateMu       sync.Mutex
	drainGates   map[string]chan struct{}
	inDispatch   map[string]bool
	laneClaims   map[string][]string // own-route copies awaiting gc's report: the lane claims they hold
	drainNow     chan struct{}       // asks run for a tick now (wakeDrain)
	cfg          config
	dir          string
	ledgerPath   string
	healthPath   string
	starting     bool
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
		laneClaims:   map[string][]string{},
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
	m.sweepSaveTemps()
	if err := m.loadLedger(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.starting = true
	_ = m.refreshHealthLocked(m.now())
	m.starting = false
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
	return m.ackedAtomicSave(m.ledgerPath, b)
}

// Reserved for ackedAtomicSave in both the ledger and health directories.
const ackedSaveTempPrefix = ".acked-"

// Both destinations share one lock on the ledger directory. A save holds
// it shared from before CreateTemp through rename or cleanup. Only a sweep
// needs exclusive access. Closing the descriptor releases the lock.
func (m *ackedDeliveryManager) lockSaveDir(mode int) (*os.File, error) {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.Open(m.dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), mode); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func (m *ackedDeliveryManager) sweepSaveTemps() {
	lock, err := m.lockSaveDir(syscall.LOCK_EX | syscall.LOCK_NB)
	if err != nil {
		log.Printf("acked-delivery: skipping save temp sweep, cannot lock %s: %v", m.dir, err)
		return
	}
	defer lock.Close()
	removeAckedSaveTemps(m.dir)
	removeAckedSaveTemps(filepath.Dir(m.healthPath))
}

// removeAckedSaveTemps deletes the temp files that saves into dir left
// behind. A process killed between ackedAtomicSave's CreateTemp and its
// Rename leaves one holding the bytes it was saving: for the ledger, owed
// rows with their message text. The ledger compacts a row's text at its
// ack, but such a file would keep it on disk. Caller holds the exclusive
// ledger directory lock across both scans.
func removeAckedSaveTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("acked-delivery: scan %s for temp files a killed save left: %v", dir, err)
		}
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || len(name) <= len(ackedSaveTempPrefix) || !strings.HasPrefix(name, ackedSaveTempPrefix) {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("acked-delivery: remove %s, a temp file a killed save left: %v", path, err)
			continue
		}
		log.Printf("acked-delivery: removed %s, a temp file a killed save left", path)
	}
}

func (m *ackedDeliveryManager) ackedAtomicSave(path string, b []byte) error {
	// The initial health refresh must not turn a skipped sweep into a
	// blocking startup. Live writes wait for an overlapping sweep so a
	// brief overlap cannot send an admission down the live-only fallback.
	mode := syscall.LOCK_SH
	if m.starting {
		mode |= syscall.LOCK_NB
	}
	lock, err := m.lockSaveDir(mode)
	if err != nil {
		return fmt.Errorf("lock %s for save: %w", m.dir, err)
	}
	defer lock.Close()
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ackedSaveTempPrefix+"*")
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
// laneSessions names the sessions another lane hands this line to by their own
// message route (ackedLaneSessions); it is written with the row, so no drain
// can take the row before it is known.
func (m *ackedDeliveryManager) Admit(
	inbound externalInboundMessage,
	parts *recoveryParts,
	authorID, priorityClass, explicitAliasSession, provenanceTag string,
	laneSessions ...string,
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
		LanesRecorded: true,
	}
	for _, s := range laneSessions {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(entry.LaneSessions, s) {
			entry.LaneSessions = append(entry.LaneSessions, s)
		}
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

// ackedLaneSessions names the sessions a guaranteed line also reaches by
// their own message route through another lane of this adapter (gp-dqk1w):
// the alias leg's session unless the alias is suppressed, and every name of
// each mention-only target the line selected.
func ackedLaneSessions(aliasedSessionID string, aliasSuppressed bool, mentionTargets []mentionOnlyTarget) []string {
	var out []string
	if aliasedSessionID != "" && !aliasSuppressed {
		out = append(out, aliasedSessionID)
	}
	for _, t := range mentionTargets {
		out = append(out, t.binding.SessionID, t.binding.SessionName)
		out = append(out, t.binding.Aliases...)
	}
	return out
}

// reachedByLaneLocked reports whether another lane carries e's line to e's
// target (gp-dqk1w). A target whose names the ledger cannot read yet counts
// as reached when any lane carries the line: a second copy is never risked.
// A row an adapter before the lane record admitted names no lanes; its lanes
// are read from the line: the alias its handle names, and every mention-only
// binding of its room. Either may have carried it, so either counts.
func (m *ackedDeliveryManager) reachedByLaneLocked(e *ackedDeliveryEntry) bool {
	lanes := e.LaneSessions
	if !e.LanesRecorded && len(lanes) == 0 {
		lanes = m.linesLanesLocked(e)
	}
	if len(lanes) == 0 {
		return false
	}
	if m.findTrackLocked(e.TargetSession) == nil {
		return true
	}
	names := m.targetAliasesLocked(e.TargetSession)
	for _, s := range lanes {
		if slices.Contains(names, s) {
			return true
		}
	}
	return false
}

// linesLanesLocked is the lanes a row with no lane record could have been
// carried by: its handle's alias and its room's mention-only bindings.
func (m *ackedDeliveryManager) linesLanesLocked(e *ackedDeliveryEntry) []string {
	var out []string
	if e.ReplayInbound != nil && e.ReplayInbound.ExplicitTarget != "" && m.cfg.handleAliases != nil {
		if sid, ok := m.cfg.handleAliases.Get(e.ReplayInbound.ExplicitTarget); ok && sid != "" {
			out = append(out, sid)
		}
	}
	for _, b := range m.cfg.mentionOnly.ForChannel(e.Channel) {
		out = append(out, b.identifiers()...)
	}
	return out
}

// laneClaimKeysLocked is the mention-only lane's claim on e's line for e's
// target: one per binding of e's room that names the target. The lane
// takes the same claim for its copy, so the ledger's own-route copy and the
// lane's are one copy whichever envelope of a Slack twin pair chose which.
func (m *ackedDeliveryManager) laneClaimKeysLocked(e *ackedDeliveryEntry) []string {
	names := m.targetAliasesLocked(e.TargetSession)
	var keys []string
	for _, b := range m.cfg.mentionOnly.ForChannel(e.Channel) {
		for _, n := range names {
			if b.matchesSession(n) {
				keys = append(keys, mentionOnlyDeliveryClaimKey(b.SessionID, e.Channel, e.MessageTS))
				break
			}
		}
	}
	return keys
}

// AcquireDispatchClaim guards against concurrent dispatch of the same delivery
// ID across live arrival, SessionStart drain, and 5 s poll ticks. A row whose
// post gc accepted for later and has not reported on is not claimed either.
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

// ReleaseDispatchClaim ends a live sender's claim; a line left to the drain
// behind this row can go now, so the drain is woken.
func (m *ackedDeliveryManager) ReleaseDispatchClaim(deliveryID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.inDispatch, deliveryID)
	m.signalOrderLocked()
}

// releaseDrainClaim ends the drain's own claim. It wakes nothing: the drain
// itself goes on, and a wake per row it fails to hand over would post that
// row again at once, past its backoff.
func (m *ackedDeliveryManager) releaseDrainClaim(deliveryID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.inDispatch, deliveryID)
}

// signalOrderLocked says a row's hand-off may have concluded: a line left to
// the drain behind it may go now, so the drain is woken (gp-dqk1w). A live
// line never waits for it holding its dispatch slot (waitTurn).
func (m *ackedDeliveryManager) signalOrderLocked() {
	m.wakeDrain()
}

// wakeDrain asks run for a tick now: a line was left to the drain, or a row
// the drain stopped at has concluded.
func (m *ackedDeliveryManager) wakeDrain() {
	if m.drainNow == nil {
		return
	}
	select {
	case m.drainNow <- struct{}{}:
	default:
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
	m.waitDrainGate(ctx, target)
}

// drainGateHeld reports whether a drain of target holds its gate now.
func (m *ackedDeliveryManager) drainGateHeld(target string) bool {
	keys := m.gateKeys(target)
	m.gateMu.Lock()
	defer m.gateMu.Unlock()
	for _, k := range keys {
		if _, ok := m.drainGates[k]; ok {
			return true
		}
	}
	return false
}

// waitDrainGate is WaitDrainGate; it reports whether a drain gate held the
// caller.
func (m *ackedDeliveryManager) waitDrainGate(ctx context.Context, target string) bool {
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
		return false
	}
	timer := time.NewTimer(m.drainGate)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	}
	return true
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

// hasEarlierUnackedForIncarnationLocked is the order rule (gp-dqk1w): it
// reports whether a row of target admitted before deliveryID is not yet
// handed over to incarnationKey. A row is handed over when it is acked, when
// a hand-off to incarnationKey concluded (an attempt; a post gc accepted for
// later concludes only on gc's report), when gc holds it in its queue, or when
// it is left to another lane (ackedRouteLane). A row owed after a failed
// hand-off, under another sender's claim, or awaiting gc's report is not. A
// row gc refused for good (RefusedStatus) holds nothing back: it stays owed
// and goes again on its backoff, out of the way of later rows.
func (m *ackedDeliveryManager) hasEarlierUnackedForIncarnationLocked(target, incarnationKey, deliveryID string) bool {
	if target == "" || incarnationKey == "" {
		return false
	}
	aliases := m.targetAliasesLocked(target)
	cur := m.state.Entries[deliveryID]
	now := m.now()
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.ReplayInbound == nil || e.heldByGcQueue(now) || e.Route == ackedRouteLane || e.RefusedStatus != 0 {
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
		if cur == nil || ackedOrderedBefore(e, cur) {
			return true
		}
	}
	return false
}

// ackedOrderedBefore is the ledger's order: (slack_seq, channel, message_ts).
func ackedOrderedBefore(a, b *ackedDeliveryEntry) bool {
	if a.SlackSeq != b.SlackSeq {
		return a.SlackSeq < b.SlackSeq
	}
	if a.Channel != b.Channel {
		return a.Channel < b.Channel
	}
	return compareSlackTS(a.MessageTS, b.MessageTS) < 0
}

// PrepareLiveDispatch probes the target session and applies the order rule
// (hasEarlierUnackedForIncarnationLocked) before any live guaranteed dispatch
// (both processSlackEvent and deliverPriorityUserBotPost). While a row of the
// target admitted earlier is not handed over to the running incarnation, the
// ordered drain runs first (it stops at the first row it cannot hand over
// now), and a line still behind a row is left to the drain (waitTurn).
//
// When drainedSelf is true the caller must not post deliveryID on the live
// path: the drain already attempted it (dispatching it in order or recording
// a deferred retry), or the line is left to the drain, written ahead in its
// place, which hands it over after the rows ahead of it (gp-dqk1w).
func (m *ackedDeliveryManager) PrepareLiveDispatch(ctx context.Context, target, deliveryID string) (incarnation string, running bool, canonical string, probeOK bool, drainedSelf bool) {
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
		return inc, run, can, false, m.waitTurn(ctx, can, inc, deliveryID, false)
	}
	m.mu.Lock()
	tr, changed := m.updateTrackLocked(target, res, m.now())
	inc := tr.EffectiveKey
	run := tr.Running
	can := tr.CanonicalID
	ahead := false
	if run && inc != "" {
		ahead = m.hasEarlierUnackedForIncarnationLocked(can, inc, deliveryID)
		if !ahead && tr.DrainedIncarnation != inc {
			tr.DrainedIncarnation = inc
		}
	}
	_ = m.saveLedgerLocked()
	m.mu.Unlock()

	if !run || inc == "" {
		return inc, run, can, true, false
	}
	waited := false
	if ahead {
		trigger := "live_order_barrier"
		if changed {
			trigger = "live_incarnation_change"
		}
		if _, attempted := m.drainForIncarnationTracked(ctx, can, inc, trigger, deliveryID, ""); attempted {
			return inc, run, can, true, true
		}
		waited = true
	}
	// If a drain started on canonical while our probe was in flight, wait for
	// it; then behind every earlier row not yet handed over.
	if m.waitDrainGate(ctx, can) {
		waited = true
	}
	return inc, run, can, true, m.waitTurn(ctx, can, inc, deliveryID, waited)
}

// waitTurn is the last step of every live sender (gp-dqk1w). A line with a
// row of target ahead of it that is not yet handed over to incarnation is
// left to the drain at once: it is written ahead in its place, so the
// ordered drain owns it and hands it over after every earlier row, and the
// drain is woken for it now and whenever a row's hand-off concludes. The
// live sender does not wait for its turn: it holds the event's dispatch
// slot, and a wait would turn away other messages at Slack's door. A line a
// drain gate held reads the target from gc again and goes only when gc says
// the target still runs incarnation. It reports true, leave the line to the
// drain, when a row is ahead, when the target moved on or the read is
// inconclusive, and when the line was handed over meanwhile.
func (m *ackedDeliveryManager) waitTurn(ctx context.Context, target, incarnation, deliveryID string, waited bool) (leaveToDrain bool) {
	m.mu.Lock()
	ahead := m.hasEarlierUnackedForIncarnationLocked(target, incarnation, deliveryID)
	m.mu.Unlock()
	if ahead {
		m.wakeDrain()
		return true
	}
	if waited && !m.stillRuns(ctx, target, incarnation) {
		m.wakeDrain()
		return true
	}
	return m.AlreadyDispatchedTo(deliveryID, incarnation)
}

// OrderLaneCopy runs before another lane of this adapter (the mention-only
// lane, the alias leg) hands guaranteed line deliveryID to session by the
// session's own route (gp-dqk1w). While a row of session admitted before the
// line is not handed over to the session's running process, the ordered
// drain hands those rows over first, up to the line itself, so the lane's
// copy does not overtake them. The lane owns its copy and does not wait: a
// row the drain cannot hand over now (awaiting gc's report, failed now, or
// being posted by another sender) is not waited for, as at main.
func (m *ackedDeliveryManager) OrderLaneCopy(ctx context.Context, session, deliveryID string) {
	if m == nil || session == "" || m.drainGateHeld(session) {
		// A drain of the session is handing its rows over now; the lane
		// does not wait for it.
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
	res, err := m.probeSession(probeCtx, session)
	cancel()
	if err != nil {
		return
	}
	m.mu.Lock()
	tr, _ := m.updateTrackLocked(session, res, m.now())
	inc, can := tr.EffectiveKey, tr.CanonicalID
	ahead := tr.Running && inc != "" && m.hasEarlierUnackedForIncarnationLocked(can, inc, deliveryID)
	_ = m.saveLedgerLocked()
	m.mu.Unlock()
	if ahead {
		m.drainForIncarnationTracked(ctx, can, inc, "lane_order", "", deliveryID)
	}
}

// stillRuns reads target from gc again and reports whether gc says it still
// runs incarnation (gp-dqk1w). A failed read, and a read whose identity
// lookup failed, are inconclusive and never a match: a kept or synthesized
// key may predate a replacement during the wait.
func (m *ackedDeliveryManager) stillRuns(ctx context.Context, target, incarnation string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, ackedDeliveryProbeTimeout)
	res, err := m.probeSession(probeCtx, target)
	cancel()
	if err != nil || !res.IdentityRead {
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

// ackedNoRoute reports gc's no_route answer: no session is bound to the
// conversation, so the post reached nobody (gp-dqk1w). It is read from the
// receipt's own status, so the receipt gate's kill switch, which reads every
// receipt as unsupported, cannot make it a hand-off.
func ackedNoRoute(receipt deliveryReceipt) bool {
	return receipt.present && receiptStatusNoRoute(receipt.status)
}

// noteRefusal records on e whether gc refused its payload for good (a 400,
// 413, 415 or 422, permanentDeliveryFailure) at this failed post. Such a row
// holds no later row of its target back; it stays owed and goes again on
// its backoff (gp-dqk1w). Any other failure leaves the mark as it was.
func noteRefusal(e *ackedDeliveryEntry, err error) {
	var pe *inboundPostError
	if err != nil && permanentDeliveryFailure(err) && errors.As(err, &pe) {
		e.RefusedStatus = pe.Status
	}
}

// RecordDispatchResult records gc's answer to a live hand-off by the room's
// route. The caller holds the row's dispatch claim across this call. A
// no_route answer is no hand-off (gp-dqk1w): while the target runs, the row
// moves to the target's own route and goes there at once, in its place, or,
// when another lane carries the line to the target, stays owed for that
// lane's copy (handOffAfterNoRoute).
func (m *ackedDeliveryManager) RecordDispatchResult(deliveryID, resolvedSession, incarnation string, running bool, receipt deliveryReceipt, postErr error) {
	if m == nil {
		return
	}
	if postErr == nil && running && incarnation != "" && ackedNoRoute(receipt) {
		m.handOffAfterNoRoute(deliveryID, resolvedSession, incarnation)
		return
	}
	m.recordDispatchResult(deliveryID, resolvedSession, incarnation, running, receipt, postErr)
}

func (m *ackedDeliveryManager) recordDispatchResult(deliveryID, resolvedSession, incarnation string, running bool, receipt deliveryReceipt, postErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	verdict := receipt.verdict(m.cfg.deliveryReceiptGate)
	if postErr == nil && m.recordQueueLocked(e, receipt, now) {
		verdict = receiptHeld
	}
	noRoute := postErr == nil && ackedNoRoute(receipt)
	if postErr != nil || verdict == receiptUnconfirmed || noRoute || !running || incarnation == "" {
		noteRefusal(e, postErr)
		if e.State != "overdue" {
			e.State = "pending"
		}
		e.RetryCount++
		e.NextRetryAt = now.Add(m.retryDelay(e.RetryCount - 1))
		_ = m.saveLedgerLocked()
		reason := "not_running"
		if postErr != nil {
			reason = "post_error"
		} else if verdict == receiptUnconfirmed {
			reason = "receipt_unconfirmed"
		} else if noRoute {
			reason = "no_route"
		}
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
		})
	}
	if e.State == "pending" {
		e.State = "in_flight"
	}
	e.NextRetryAt = time.Time{}
	e.RefusedStatus = 0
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

// noRouteRouteLocked records gc's no_route answer on e's room route and
// returns where e goes now (gp-dqk1w): ackedRouteLane when another lane
// carries the line to e's target, else ackedRouteOwn. The answer is never
// recorded as a hand-off.
func (m *ackedDeliveryManager) noRouteRouteLocked(e *ackedDeliveryEntry, incarnation, receiptID, trigger string) string {
	route := ackedRouteOwn
	if m.reachedByLaneLocked(e) {
		route = ackedRouteLane
	}
	e.Route = route
	_ = m.saveLedgerLocked()
	m.appendEventLocked(ackedDeliveryEvent{
		TS:             m.now(),
		Event:          "no_route",
		DeliveryID:     e.DeliveryID,
		Channel:        e.Channel,
		MessageTS:      e.MessageTS,
		TargetSession:  e.TargetSession,
		IncarnationKey: incarnation,
		ReceiptID:      receiptID,
		Trigger:        trigger,
		Reason:         "route_" + route,
	})
	m.signalOrderLocked()
	return route
}

// handOffAfterNoRoute is the live path's answer to gc's no_route (gp-dqk1w):
// the row moves to its target's own route and goes there at once, in the
// place the live line already holds in the order; or, when another lane
// carries the line to the target, it stays owed for that lane's copy and no
// copy of the ledger's own is sent. The caller holds the row's dispatch claim.
func (m *ackedDeliveryManager) handOffAfterNoRoute(deliveryID, resolvedSession, incarnation string) {
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.State == "acked" || e.ReplayInbound == nil {
		m.mu.Unlock()
		return
	}
	if resolvedSession != "" {
		e.TargetSession = resolvedSession
	}
	route := m.noRouteRouteLocked(e, incarnation, "", "live")
	target, replay := e.TargetSession, *e.ReplayInbound
	m.mu.Unlock()
	if route != ackedRouteOwn {
		return
	}
	receipt, err, accepted, left := m.sendOwnRouteFor(deliveryID, target, m.replayMessage(deliveryID, replay, incarnation))
	if left {
		return
	}
	if accepted != nil {
		m.acceptForLater(deliveryID, *accepted)
		return
	}
	m.recordDispatchResult(deliveryID, "", incarnation, true, receipt, err)
}

// ackedOwnRouteReason is the reason the delivery log gives a line the ledger
// handed to its target by the target's own route.
const ackedOwnRouteReason = "own_route"

// sendOwnRouteFor hands row id's line to target by the target's own route and
// keeps, around that copy (gp-dqk1w):
//   - the reminder's digest on the row: the target's transcript proves the
//     copy by its rendered reminder (verifyRenderedTranscripts);
//   - for a row whose room gc binds no session to (ackedRouteOwn), the
//     mention-only lane's claim on the line for the target, taken before the
//     post and settled with it: the ledger's copy and the lane's are one copy
//     whichever envelope of a Slack twin pair chose which lane;
//   - for such a row, the line in the adapter's delivery log under every
//     name of the target, provisional until gc establishes the copy: the
//     target's current conversation is this line's, as the pack scripts read
//     it (reply-current, upload --thread-current, a reaction).
//
// left says the lane holds or already made the copy: nothing is posted and
// the row is left to the lane (ackedRouteLane).
func (m *ackedDeliveryManager) sendOwnRouteFor(id, target string, msg externalInboundMessage) (receipt deliveryReceipt, err error, accepted *ackedAcceptedRequest, left bool) {
	body := formatRoomReminder(m.cfg, msg, "room")
	m.mu.Lock()
	e, ok := m.state.Entries[id]
	own := ok && e.Route == ackedRouteOwn
	// The row's first copy. Only it can meet the lane's twin copy of the same
	// Slack message, and only its failure takes the line out of the delivery
	// log; a later copy is the ledger's replay to a new process of the
	// target, which the claim does not stop and whose failure leaves an
	// earlier copy's record as it is.
	first := ok && len(e.Attempts) == 0
	var keys []string
	var b mentionOnlyBinding
	var d mentionOnlyDelivery
	if ok {
		if digest := ingestionDigest(body); !slices.Contains(e.OwnRouteDigests, digest) {
			e.OwnRouteDigests = append(e.OwnRouteDigests, digest)
			_ = m.saveLedgerLocked()
		}
		if own {
			if first {
				keys = m.laneClaimKeysLocked(e)
			}
			b, d = m.ownRouteRecordLocked(e, msg.ReceivedAt)
		}
	}
	m.mu.Unlock()
	for i, key := range keys {
		if proceed, _ := m.cfg.channelClaims.begin(key); !proceed {
			for _, taken := range keys[:i] {
				m.cfg.channelClaims.forget(taken)
			}
			m.leaveToLane(id, key)
			return deliveryReceipt{}, nil, nil, true
		}
	}
	if own && first {
		m.cfg.mentionOnlyDeliveries.record(b, d)
	}
	receipt, err, accepted = m.sendOwnRoute(target, body, msg)
	switch {
	case !own:
	case accepted != nil:
		// gc's report settles the claim and the record (concludeAccepted).
		m.mu.Lock()
		m.laneClaims[id] = keys
		m.mu.Unlock()
	case err == nil && receipt.verdict(m.cfg.deliveryReceiptGate) != receiptUnconfirmed && !ackedNoRoute(receipt):
		for _, key := range keys {
			m.cfg.channelClaims.commit(key)
		}
		if receipt.verdict(m.cfg.deliveryReceiptGate) != receiptHeld {
			m.ownRouteDelivered(b, d)
		}
	default:
		for _, key := range keys {
			m.cfg.channelClaims.forget(key)
		}
		if first {
			m.cfg.mentionOnlyDeliveries.remove(b, d.ChannelID, d.TS)
		}
	}
	return receipt, err, accepted, false
}

// ownRouteDelivered files d, a copy gc established, as the target's newest
// confirmed delivery: the line is the target's current conversation.
func (m *ackedDeliveryManager) ownRouteDelivered(b mentionOnlyBinding, d mentionOnlyDelivery) {
	d.Provisional = false
	m.cfg.mentionOnlyDeliveries.remove(b, d.ChannelID, d.TS)
	m.cfg.mentionOnlyDeliveries.record(b, d)
}

// ownRouteRecordLocked is row e's line as the delivery log files it: under
// the target's canonical id and every other name the ledger knows it by.
func (m *ackedDeliveryManager) ownRouteRecordLocked(e *ackedDeliveryEntry, receivedAt time.Time) (mentionOnlyBinding, mentionOnlyDelivery) {
	canonical := e.TargetSession
	if tr := m.findTrackLocked(e.TargetSession); tr != nil && tr.CanonicalID != "" {
		canonical = tr.CanonicalID
	}
	b := mentionOnlyBinding{SessionID: canonical}
	for _, n := range m.targetAliasesLocked(e.TargetSession) {
		if n != canonical {
			b.Aliases = append(b.Aliases, n)
		}
	}
	return b, mentionOnlyDelivery{SessionID: canonical, ChannelID: e.Channel, TS: e.MessageTS, ThreadTS: e.ThreadTS,
		Reason: ackedOwnRouteReason, ReceivedAt: receivedAt, Provisional: true}
}

// leaveToLane records that the mention-only lane holds (claim key) or made
// the target's copy of row id's line: the ledger sends none of its own, and
// the row stays owed for the target's transcript proof of the lane's copy.
func (m *ackedDeliveryManager) leaveToLane(id, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.state.Entries[id]
	if !ok || e.State == "acked" {
		return
	}
	e.Route = ackedRouteLane
	_ = m.saveLedgerLocked()
	m.appendEventLocked(ackedDeliveryEvent{
		TS:            m.now(),
		Event:         "no_route",
		DeliveryID:    e.DeliveryID,
		Channel:       e.Channel,
		MessageTS:     e.MessageTS,
		TargetSession: e.TargetSession,
		Reason:        "route_" + ackedRouteLane + "_claimed",
	})
	m.signalOrderLocked()
	log.Printf("acked-delivery: delivery_id=%s the mention-only lane holds the target's copy (%s) — the ledger sends none of its own", id, key)
}

// settleOwnRouteLocked settles, on gc's report on row e's own-route copy
// posted at, the lane claim and the delivery-log record sendOwnRouteFor took
// for it. Called before the report changes e's attempts.
func (m *ackedDeliveryManager) settleOwnRouteLocked(e *ackedDeliveryEntry, report ackedReport, at time.Time) {
	keys := m.laneClaims[e.DeliveryID]
	delete(m.laneClaims, e.DeliveryID)
	if e.Route != ackedRouteOwn {
		return
	}
	b, d := m.ownRouteRecordLocked(e, at)
	switch report {
	case ackedReportFailed:
		for _, key := range keys {
			m.cfg.channelClaims.forget(key)
		}
		if len(e.Attempts) == 0 {
			m.cfg.mentionOnlyDeliveries.remove(b, d.ChannelID, d.TS)
		}
	default:
		for _, key := range keys {
			m.cfg.channelClaims.commit(key)
		}
		if report == ackedReportDelivered {
			m.ownRouteDelivered(b, d)
		}
	}
}

// replayMessage is the row's line as a hand-off to incarnation sends it.
func (m *ackedDeliveryManager) replayMessage(deliveryID string, replay externalInboundMessage, incarnation string) externalInboundMessage {
	msg := replay
	msg.Text = appendAckedDeliveryTag(msg.Text, deliveryID)
	msg.DedupKey = "slack-" + msg.ProviderMessageID + "-inc-" + incarnation
	msg.ReceivedAt = m.now()
	msg.ackedIncarnationKey = incarnation
	return msg
}

// sendOwnRoute hands msg, rendered as body, to target by the target's own
// message route, as a split room's missing copy goes. accepted is set when gc
// accepted the post for later (HTTP 202 with a request id): that is no
// hand-off until gc reports the request delivered (acceptForLater), gp-dqk1w.
// gc's refusal of the post carries its status, so a refusal for good is told
// from a passing failure (noteRefusal).
func (m *ackedDeliveryManager) sendOwnRoute(target, body string, msg externalInboundMessage) (receipt deliveryReceipt, err error, accepted *ackedAcceptedRequest) {
	receipt, ok := sendAliasDispatch(m.cfg, target, "", body, msg)
	if !ok {
		if receipt.postStatus >= 400 {
			return receipt, &inboundPostError{Status: receipt.postStatus, StatusText: http.StatusText(receipt.postStatus), Body: "room member replay refused"}, nil
		}
		return receipt, errors.New("room member replay not accepted"), nil
	}
	if receipt.postStatus == http.StatusAccepted && receipt.asyncRequestID != "" {
		return receipt, nil, &ackedAcceptedRequest{
			RequestID:      receipt.asyncRequestID,
			EventCursor:    receipt.asyncEventCursor,
			SessionID:      target,
			IncarnationKey: msg.ackedIncarnationKey,
			AcceptedAt:     m.now(),
		}
	}
	return receipt, nil, nil
}

// acceptForLater writes a post gc accepted for later on its row and awaits
// gc's report on it (gp-dqk1w). The caller still holds the row's dispatch
// claim, so at every moment the row holds its claim, its accepted request or
// both: no other hand-off takes it, and the order rule holds every later row
// of its target behind it until gc has reported.
func (m *ackedDeliveryManager) acceptForLater(deliveryID string, a ackedAcceptedRequest) {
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
	m.appendEventLocked(ackedDeliveryEvent{
		TS:             m.now(),
		Event:          "accepted_for_later",
		DeliveryID:     e.DeliveryID,
		Channel:        e.Channel,
		MessageTS:      e.MessageTS,
		TargetSession:  a.SessionID,
		IncarnationKey: a.IncarnationKey,
		ReceiptID:      a.RequestID,
	})
	m.mu.Unlock()
	go m.awaitAccepted(deliveryID, a)
}

// resumeAccepted takes up, at start, every request a previous adapter wrote
// on a row and gc had not reported on: the row is confirmed on gc's event
// stream before anything posts it again (gp-dqk1w).
func (m *ackedDeliveryManager) resumeAccepted() {
	type pending struct {
		id string
		a  ackedAcceptedRequest
	}
	var rows []pending
	m.mu.Lock()
	for id, e := range m.state.Entries {
		if e.State != "acked" && e.AcceptedRequest != nil {
			rows = append(rows, pending{id: id, a: *e.AcceptedRequest})
		}
	}
	m.mu.Unlock()
	for _, r := range rows {
		log.Printf("acked-delivery: delivery_id=%s confirming request %s gc accepted before this adapter started — not posting it again meanwhile", r.id, r.a.RequestID)
		go m.awaitAccepted(r.id, r.a)
	}
}

// holdsAccepted reports whether row deliveryID still holds request requestID.
func (m *ackedDeliveryManager) holdsAccepted(deliveryID, requestID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.state.Entries[deliveryID]
	return ok && e.State != "acked" && e.AcceptedRequest != nil && e.AcceptedRequest.RequestID == requestID
}

// The report awaitAccepted reads on an accepted request.
type ackedReport int

const (
	ackedReportDelivered ackedReport = iota // gc reported it delivered
	ackedReportQueued                       // gc gave up waiting and keeps it queued for the session
	ackedReportFailed                       // gc reported it failed
)

// awaitAccepted reads gc's report on accepted request a from gc's event
// stream, from the request's own cursor, so a report gc made while no adapter
// was reading is replayed (gp-dqk1w). Only gc's report concludes the row. A
// read that ends without one (a stream error, a 503, a timeout, an event cut
// off before its end) is not a lost request: gc may still hold or have
// delivered it, so the request stays on the row and the stream is read again
// from the same cursor, and the row is never posted again meanwhile. The
// worker stops once the row no longer holds the request (acked, or
// concluded), and while the adapter stops, leaving it for the next adapter.
func (m *ackedDeliveryManager) awaitAccepted(deliveryID string, a ackedAcceptedRequest) {
	g := m.cfg.companyGateway
	if g == nil {
		g = &companyGateway{cfg: m.cfg}
	}
	td := TargetDelivery{RequestID: a.RequestID, EventCursor: a.EventCursor}
	for try := 0; ; try++ {
		if !m.holdsAccepted(deliveryID, a.RequestID) {
			return
		}
		if m.cfg.draining != nil && m.cfg.draining.Load() {
			return
		}
		res := g.awaitCompanyMessageResult(td)
		switch {
		case res.disposition == postDelivered:
			m.concludeAccepted(deliveryID, a, ackedReportDelivered)
			return
		case res.disposition == postRetryable:
			if try == 0 {
				log.Printf("acked-delivery: delivery_id=%s request %s: gc's event stream gave no report (%s) — the request stays on its row and nothing is posted; reading again from its cursor", deliveryID, a.RequestID, res.detail)
			}
			time.Sleep(m.retryDelay(try))
		case res.errorCode == "timeout":
			m.concludeAccepted(deliveryID, a, ackedReportQueued)
			return
		default:
			log.Printf("acked-delivery: delivery_id=%s gc reported request %s failed (%s) — the row stays owed", deliveryID, a.RequestID, res.detail)
			m.concludeAccepted(deliveryID, a, ackedReportFailed)
			return
		}
	}
}

// concludeAccepted settles row deliveryID on gc's report on its accepted
// request a: delivered hands the row over to the incarnation the post was
// made to; queued leaves it to gc's queue (QueuedAt), as a receipt that says
// so does; failed leaves it owed, first in its target's order. Then the drain
// goes on.
func (m *ackedDeliveryManager) concludeAccepted(deliveryID string, a ackedAcceptedRequest, report ackedReport) {
	m.mu.Lock()
	e, ok := m.state.Entries[deliveryID]
	if !ok || e.AcceptedRequest == nil || e.AcceptedRequest.RequestID != a.RequestID {
		m.mu.Unlock()
		return
	}
	e.AcceptedRequest = nil
	m.settleOwnRouteLocked(e, report, a.AcceptedAt)
	now := m.now()
	ev := ackedDeliveryEvent{
		TS:             now,
		Event:          "dispatch_deferred",
		DeliveryID:     e.DeliveryID,
		Channel:        e.Channel,
		MessageTS:      e.MessageTS,
		TargetSession:  e.TargetSession,
		IncarnationKey: a.IncarnationKey,
		ReceiptID:      a.RequestID,
	}
	switch report {
	case ackedReportDelivered:
		if !e.hasAttempt(a.IncarnationKey) {
			e.Attempts = append(e.Attempts, ackedDeliveryAttempt{
				IncarnationKey: a.IncarnationKey,
				ReceiptID:      a.RequestID,
				DispatchedAt:   now,
			})
		}
		if e.State == "pending" {
			e.State = "in_flight"
		}
		e.NextRetryAt = time.Time{}
		e.RefusedStatus = 0
		ev.Event, ev.Reason = "dispatched", "gc_reported_delivered"
	case ackedReportQueued:
		e.QueuedAt = now
		ev.Reason = "gc_queued"
	default:
		if e.State != "overdue" {
			e.State = "pending"
		}
		e.RetryCount++
		e.NextRetryAt = now.Add(m.retryDelay(e.RetryCount - 1))
		ev.Reason = "gc_reported_failed"
	}
	_ = m.saveLedgerLocked()
	m.appendEventLocked(ev)
	_ = m.refreshHealthLocked(now)
	m.signalOrderLocked()
	m.mu.Unlock()
	m.wakeDrain()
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
	oldNames := []string{prev.CanonicalID, prev.Alias, prev.SessionName}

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
	if res.CanonicalID != "" {
		names := []string{target, res.CanonicalID, res.Alias, res.SessionName}
		// A lane name saved at admission is one of the target's names then;
		// a rename must not make it a stranger's (gp-dqk1w).
		laneNames := slices.DeleteFunc(append(slices.Clone(names), oldNames...), func(s string) bool { return s == "" })
		for _, e := range m.state.Entries {
			if e.State != "acked" && !slices.Contains(e.LaneSessions, res.CanonicalID) &&
				slices.ContainsFunc(e.LaneSessions, func(s string) bool { return slices.Contains(laneNames, s) }) {
				e.LaneSessions = append(e.LaneSessions, res.CanonicalID)
			}
		}
		for _, e := range m.state.Entries {
			if e.TargetSession == "" || !slices.Contains(names, e.TargetSession) {
				continue
			}
			e.TargetSession = res.CanonicalID
			if q := e.RoomSplit; q != nil && q.matches(names) {
				q.Sessions = []string{res.CanonicalID}
			}
			if q := e.UnresolvedQueue; q != nil {
				if q.matches(names) {
					e.QueuedAt = q.At
				}
				e.UnresolvedQueue = nil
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
					res.IdentityRead = true
				}
			}
		}
	}
	if strings.TrimSpace(sinfo.InstanceToken) != "" {
		res.IdentityRead = true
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
	return m.drainForIncarnation(ctx, sessionID, incarnationKey, "session_start_hook"), nil
}

// drainForIncarnation holds live traffic behind the bounded startup drain gate,
// selects all unacked rows lacking incarnationKey, sorts strictly by
// (slack_seq ASC, channel ASC, message_ts ASC), and dispatches each once.
func (m *ackedDeliveryManager) drainForIncarnation(ctx context.Context, target, incarnationKey, trigger string) int {
	drained, _ := m.drainForIncarnationTracked(ctx, target, incarnationKey, trigger, "", "")
	return drained
}

// drainForIncarnationTracked is the ordered drain. watchDeliveryID reports
// whether that row was attempted. before, when set, drains only the rows
// ordered before that row (all rows while it is not admitted yet), for a
// lane's copy of it (OrderLaneCopy).
func (m *ackedDeliveryManager) drainForIncarnationTracked(ctx context.Context, target, incarnationKey, trigger, watchDeliveryID, before string) (int, bool) {
	if target == "" || incarnationKey == "" {
		return 0, false
	}
	// Read the target's transcript before any replay. A line the session
	// already shows is acknowledged here, even one whose proof the
	// observer could not attribute while the target's alias was unresolved
	// (gp-ffcs gate r2 MAJOR 3; gp-oq5a).
	m.verifyRenderedTranscripts(ctx, target, incarnationKey)
	release := m.acquireDrainGate(ctx, target)
	defer release()

	// Snapshot eligible rows under lock BEFORE dispatching.
	m.mu.Lock()
	aliases := m.targetAliasesLocked(target)
	snapshotAt := m.now()
	type candidate struct {
		id         string
		slackSeq   uint64
		channel    string
		messageTS  string
		replay     externalInboundMessage
		provenance string
	}
	var queue []candidate
	stopAt := m.state.Entries[before]
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.ReplayInbound == nil || e.heldByGcQueue(snapshotAt) || e.Route == ackedRouteLane {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		if e.hasAttempt(incarnationKey) {
			continue
		}
		// A row gc refused for good goes again on its backoff only; it
		// holds nothing back meanwhile.
		if e.RefusedStatus != 0 && snapshotAt.Before(e.NextRetryAt) {
			continue
		}
		if before != "" && (e.DeliveryID == before || (stopAt != nil && !ackedOrderedBefore(e, stopAt))) {
			continue
		}
		queue = append(queue, candidate{
			id:         e.DeliveryID,
			slackSeq:   e.SlackSeq,
			channel:    e.Channel,
			messageTS:  e.MessageTS,
			replay:     *e.ReplayInbound,
			provenance: e.ProvenanceTag,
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

	// The order rule (gp-dqk1w): rows go in order, and the drain stops at
	// the first row it cannot hand over now (under another sender's claim,
	// accepted by gc and not reported on, or failed now); nothing after it
	// goes until that row concludes. A row left to another lane, and a row
	// gc refuses for good, hold nothing back.
	drained := 0
	stopped := false
	watchedAttempted := false
	for _, item := range queue {
		if ctx.Err() != nil {
			break
		}
		if !m.AcquireDispatchClaim(item.id) {
			stopped = true
			break
		}
		// Re-check under lock that entry was not acked or dispatched concurrently.
		m.mu.Lock()
		e, ok := m.state.Entries[item.id]
		skip := !ok || e.State == "acked" || e.hasAttempt(incarnationKey) || e.heldByGcQueue(m.now()) || e.Route == ackedRouteLane
		direct := ok && (e.RoomSplit != nil || e.Route == ackedRouteOwn)
		m.mu.Unlock()
		if skip {
			m.releaseDrainClaim(item.id)
			continue
		}

		if item.id == watchDeliveryID {
			watchedAttempted = true
		}
		msg := m.replayMessage(item.id, item.replay, incarnationKey)

		var receipt deliveryReceipt
		var err error
		var accepted *ackedAcceptedRequest
		left := false
		if direct {
			receipt, err, accepted, left = m.sendOwnRouteFor(item.id, target, msg)
		} else {
			receipt, err = postInboundWithReceipt(m.cfg, msg)
			if err == nil && ackedNoRoute(receipt) {
				// gc binds no session to the conversation: the answer is
				// no hand-off. The row goes by its target's own route now,
				// in its place, or is left to the lane that carries it.
				m.mu.Lock()
				route := ackedRouteLane
				if e, ok := m.state.Entries[item.id]; ok && e.State != "acked" {
					route = m.noRouteRouteLocked(e, incarnationKey, receipt.id, trigger)
				}
				m.mu.Unlock()
				if route != ackedRouteOwn {
					m.releaseDrainClaim(item.id)
					continue
				}
				receipt, err, accepted, left = m.sendOwnRouteFor(item.id, target, msg)
			}
		}
		if left {
			// The mention-only lane holds or made the target's copy.
			m.releaseDrainClaim(item.id)
			continue
		}
		if accepted != nil {
			// gc accepted the post for later: the row is handed over when
			// gc reports it delivered, not now, and every later row waits
			// behind it; the report wakes the drain.
			m.acceptForLater(item.id, *accepted)
			m.releaseDrainClaim(item.id)
			stopped = true
			break
		}
		verdict := receipt.verdict(m.cfg.deliveryReceiptGate)

		m.mu.Lock()
		e, ok = m.state.Entries[item.id]
		if ok && e.State != "acked" {
			now := m.now()
			if err == nil && m.recordQueueLocked(e, receipt, now) {
				verdict = receiptHeld
			}
			if err != nil || verdict == receiptUnconfirmed || ackedNoRoute(receipt) {
				noteRefusal(e, err)
				// A row gc refused for good is not handed over now either,
				// but nothing after it waits for it (gp-dqk1w).
				stopped = !(err != nil && permanentDeliveryFailure(err))
				e.RetryCount++
				e.NextRetryAt = now.Add(m.retryDelay(e.RetryCount - 1))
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
				})
			} else {
				if !e.hasAttempt(incarnationKey) {
					e.Attempts = append(e.Attempts, ackedDeliveryAttempt{
						IncarnationKey: incarnationKey,
						ReceiptID:      receipt.id,
						DispatchedAt:   now,
					})
				}
				if e.State == "pending" {
					e.State = "in_flight"
				}
				e.NextRetryAt = time.Time{}
				e.RefusedStatus = 0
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
					ReceiptID:      receipt.id,
					Trigger:        trigger,
				})
				drained++
			}
		}
		m.mu.Unlock()
		m.releaseDrainClaim(item.id)
		if stopped {
			break
		}
	}
	if ctx.Err() == nil && !stopped && before == "" {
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
	e.UnresolvedQueue = nil
	e.RoomSplit = nil
	e.NextRetryAt = time.Time{}
	// A worker awaiting gc's report on the row's accepted request stops
	// once the request is gone (gp-dqk1w). The lane claim its own-route copy
	// holds concludes: the target has the line.
	e.AcceptedRequest = nil
	for _, key := range m.laneClaims[e.DeliveryID] {
		m.cfg.channelClaims.commit(key)
	}
	delete(m.laneClaims, e.DeliveryID)
	e.OwnRouteDigests = nil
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

// AckFromTranscript records a verified rendered-transcript proof found in
// sessionID's transcript for the unacked entry matching (channel, messageTS)
// whose target is sessionID or a verified alias of it. A room bound to several
// sessions shows a line in each of them, and one session's proof says nothing
// of another's: acknowledging the target's entry on it would clear the replay
// payload the target still needs.
func (m *ackedDeliveryManager) AckFromTranscript(ctx context.Context, channel, messageTS, sessionID string, evidence *ingestionEvidence) {
	if m == nil || evidence == nil || sessionID == "" {
		return
	}
	m.mu.Lock()
	now := m.now()
	flipped := false
	for _, e := range m.state.Entries {
		if e.State == "acked" || e.Channel != channel || e.MessageTS != messageTS || e.TargetSession == "" {
			continue
		}
		if !slices.Contains(m.targetAliasesLocked(e.TargetSession), sessionID) {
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
	// row is posted again (gp-dqk1w).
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
				m.drainForIncarnation(ctx, canonical, effKey, "poll") // reads the transcript first
			} else {
				m.verifyRenderedTranscripts(ctx, canonical, effKey)
			}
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
		if e.State == "acked" || e.ReplayInbound == nil || e.heldByGcQueue(now) || e.Route == ackedRouteLane || e.AcceptedRequest != nil {
			continue
		}
		if !m.entryMatchesTargetLocked(e.TargetSession, aliases) {
			continue
		}
		if e.hasAttempt(incarnationKey) {
			continue
		}
		if e.NextRetryAt.IsZero() || !now.Before(e.NextRetryAt) {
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
		unacked = append(unacked, &cp)
	}
	m.mu.Unlock()
	if len(unacked) == 0 {
		return
	}
	o := &ingestionObserver{cfg: m.cfg, now: m.now}
	fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	// Each returned page has already passed the identity and format checks.
	// A later failure or page limit cannot invalidate proof on those pages.
	rawMsgs, _ := o.fetchTranscript(fetchCtx, canonicalSession)
	cancel()
	if len(rawMsgs) == 0 {
		return
	}
	provider := m.cfg.provider
	if provider == "" {
		provider = "slack"
	}
	var matchedIDs []string
	for _, e := range unacked {
		r := inboundJournalRecord{
			Provider:       provider,
			Channel:        e.Channel,
			MessageTS:      e.MessageTS,
			ThreadTS:       e.ThreadTS,
			TargetSessions: []string{canonicalSession},
			PayloadSHA256:  e.PayloadSHA256,
			ProofKind:      "extmsg",
			StartedAt:      e.CreatedAt,
			DeliveredAt:    e.lastAttemptTime(),
		}
		// A copy the ledger posted by the target's own route is a session
		// message: the transcript shows its rendered reminder, whole, not
		// gc's extmsg envelope (gp-dqk1w).
		records := []inboundJournalRecord{r}
		for _, digest := range e.OwnRouteDigests {
			direct := r
			direct.ProofKind, direct.PayloadSHA256 = "session", digest
			records = append(records, direct)
		}
	match:
		for _, raw := range rawMsgs {
			for _, rec := range records {
				if proof := ingestionProof(raw, rec); proof != nil {
					matchedIDs = append(matchedIDs, e.DeliveryID)
					break match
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
		if err := m.ackedAtomicSave(m.healthPath, b); err != nil {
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
