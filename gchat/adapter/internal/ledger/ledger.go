// Package ledger persists the adapter's delivery state. Callers must serialize
// access to a Ledger, including mutations and saves to the same path.
package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gchat-adapter/internal/wire"
)

const transportLimit = 10000

var ErrRecoveryRequired = errors.New("ledger recovery required")

// RecoveryError identifies the affected ledger and, when a copy was possible,
// the preserved bytes. No usable Ledger is returned with this error.
type RecoveryError struct {
	Path          string
	PreservedPath string
	Err           error
}

func (e *RecoveryError) Error() string {
	if e.PreservedPath != "" {
		return fmt.Sprintf("%v: %s: %v (preserved at %s)", ErrRecoveryRequired, e.Path, e.Err, e.PreservedPath)
	}
	return fmt.Sprintf("%v: %s: %v", ErrRecoveryRequired, e.Path, e.Err)
}

func (e *RecoveryError) Is(target error) bool { return target == ErrRecoveryRequired }
func (e *RecoveryError) Unwrap() error        { return e.Err }

type Ledger struct {
	saveGuard func() error

	Version        int       `json:"version"`
	IdentityUserID string    `json:"identity_user_id,omitempty"`
	IdentitySeed   string    `json:"identity_seed,omitempty"`
	LastSpaceList  time.Time `json:"last_space_list,omitzero"`
	// IdentityDomainID is the Workspace domain the identity belongs to, as Chat
	// reports it on the identity's own messages; senders in it are the organization.
	IdentityDomainID string `json:"identity_domain_id,omitempty"`
	// HistoryFloor bounds automatic history on a new installation or reset.
	// Old ledgers omit it; spaces with saved cursors retain their outage.
	HistoryFloor time.Time `json:"history_floor,omitzero"`
	// SpacesListedAt is the last completed inventory boundary. On upgrade,
	// the saved local inventory establishes its first boundary at load time.
	SpacesListedAt time.Time                `json:"spaces_listed_at,omitzero"`
	Subscription   SubscriptionState        `json:"subscription"`
	Spaces         map[string]*SpaceState   `json:"spaces"`
	Transport      TransportDedup           `json:"transport"`
	Messages       map[string]*MessageState `json:"messages"`
	Changes        map[string]*ChangeState  `json:"changes"`
	Sends          map[string]*SendState    `json:"sends"`
	Unresolved     map[string]*ChangeState  `json:"unresolved"`
	Quarantine     []QuarantinedEvent       `json:"quarantine"`
	Counters       map[string]int64         `json:"counters"`
	JoinRequests   map[string]*JoinRequest  `json:"join_requests,omitempty"`
	JoinAttempts   []JoinAttempt            `json:"join_attempts,omitempty"`
	// OwnerRequests are gc gchat owners' removal requests, by the Chat user id
	// to remove. Like JoinRequests they keep only a code's digest. The state
	// holds no owner, no claim and no try: root's copy holds the owners.
	OwnerRequests map[string]*OwnerRequest `json:"owner_requests,omitempty"`
	// OwnerEvents is a history of what the adapter saw, newest last. It
	// grants nothing: no part reads it to decide who is an owner.
	OwnerEvents []OwnerEvent `json:"owner_events,omitempty"`
	// Media holds attachment links and cleanup obligations introduced after
	// 0.5.0. Old tombstones alone never enroll files for cleanup at an update.
	Media map[string]*MediaState `json:"media,omitempty"`
	// MediaRoots remembers configured inbound stores across reloads/restarts,
	// including stores containing legacy files without attachment links.
	MediaRoots []string `json:"media_roots,omitempty"`
	// CredentialOutage is when the identity's credential was first refused
	// (or found missing) in the outage still running; zero while it works.
	// It names the outage's one credentials mail, so a restart within the
	// outage reuses the name and the next outage never shares it.
	CredentialOutage time.Time `json:"credential_outage,omitzero"`
}

// MediaState stores resource IDs and file-name digests, never file names,
// local paths, sizes, senders or content. Files are reserved before download.
type MediaState struct {
	Files         map[string]string    `json:"files,omitempty"`
	Sources       map[string]time.Time `json:"sources,omitempty"` // absent revisions are older than any edit
	Remove        map[string]bool      `json:"remove,omitempty"`
	DeletePending bool                 `json:"delete_pending,omitempty"`
	Revision      time.Time            `json:"revision,omitzero"`
	Retained      []string             `json:"retained,omitempty"`
}

type SubscriptionState struct {
	Name   string    `json:"name"`
	State  string    `json:"state"`
	Expiry time.Time `json:"expiry"`
	Target string    `json:"target"`
}

type SpaceState struct {
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name,omitempty"`
	// JoinedAt is the observed join time or discovery bound. FirstRead alone
	// permits a bounded message reach-back. Never infer a join from a cursor.
	JoinedAt  time.Time       `json:"joined_at,omitzero"`
	FirstRead *FirstReadState `json:"first_read,omitempty"`
	// HistoryStart bounds a space first encountered without a cursor or join.
	HistoryStart time.Time `json:"history_start,omitzero"`
	// ChatType distinguishes named SPACE from GROUP_CHAT; both have gc kind room.
	ChatType      string    `json:"chat_type,omitempty"`
	Wake          string    `json:"wake"`
	MessageCursor time.Time `json:"message_cursor"`
	EventCursor   time.Time `json:"event_cursor"`
	Backlog       []string  `json:"backlog"`
	PageToken     string    `json:"page_token"`
	FrozenUpper   time.Time `json:"frozen_upper"`
}

// FirstReadState is absent in older ledgers. Absence never grants reach-back
// to a row with existing cursors or an open interval. Complete stays durable
// even when the first upper bound equals the join time.
type FirstReadState struct {
	SeenAt     time.Time `json:"seen_at"`
	FoundBy    string    `json:"found_by"`
	TimeSource string    `json:"time_source"`
	Lower      time.Time `json:"lower"`
	Complete   bool      `json:"complete,omitempty"`
	// PreJoinMessages retains only the creations that crossed the join. Counts
	// come from the delivery ledger at completion, including concluded receipts.
	PreJoinMessages map[string]bool `json:"pre_join_messages,omitempty"`
}

func (s *SpaceState) Bare() bool {
	return s == nil || (s.JoinedAt.IsZero() && s.MessageCursor.IsZero() && s.EventCursor.IsZero() && s.FrozenUpper.IsZero() && s.PageToken == "" && len(s.Backlog) == 0 && s.FirstRead == nil)
}

func (s *SpaceState) StartFirstRead(joined, seen time.Time, margin time.Duration, foundBy, source string) {
	// A join supersedes the provisional bound set by a live or cached lookup.
	s.HistoryStart = time.Time{}
	s.JoinedAt, s.MessageCursor, s.EventCursor = joined, joined, joined
	lower := joined.Add(-margin)
	if lower.Before(time.Unix(0, 0).UTC()) {
		lower = time.Unix(0, 0).UTC()
	}
	s.FirstRead = &FirstReadState{SeenAt: seen, FoundBy: foundBy, TimeSource: source, Lower: lower}
}

// FirstSeenFields contains only resource/bound metadata, never message content.
func (s *SpaceState) FirstSeenFields(name string) []any {
	f := s.FirstRead
	return []any{"space", name, "found_by", f.FoundBy, "joined_at", s.JoinedAt, "time_source", f.TimeSource, "message_lower", f.Lower}
}

type MessageState struct {
	Revision time.Time `json:"revision"`
	Deleted  bool      `json:"deleted"`
	Thread   string    `json:"thread"`
	Mine     bool      `json:"mine"`
	SendKey  string    `json:"send_key"`
}

type ChangeState struct {
	ID              string    `json:"id"`
	Space           string    `json:"space"`
	Message         string    `json:"message"`
	Kind            string    `json:"kind"`
	Status          string    `json:"status"` // intent | pending | committed | unresolved
	ReceiptID       string    `json:"receipt_id"`
	Attempts        int       `json:"attempts"`
	Created         time.Time `json:"created"`
	Event           string    `json:"event"`
	Reason          string    `json:"reason"`
	CatchUp         bool      `json:"catch_up,omitempty"`        // adapter added the delivery header
	NoticeResolved  bool      `json:"notice_resolved,omitempty"` // operator accepted/replayed; never enroll the replay
	NoticeAt        time.Time `json:"notice_at,omitzero"`
	NoticeDelivered bool      `json:"notice_delivered,omitempty"` // whole paste despite primary terminal hold
	// ProvenanceFramed marks adapter-authored frames; legacy records default
	// to false so user text resembling a frame is never trusted or stripped.
	ProvenanceFramed bool `json:"provenance_framed,omitempty"`
	// FixedLine marks a turn whose last line the adapter added from root's
	// door's answer to an owner code. History leaves that line out; older
	// readers ignore the field.
	FixedLine bool `json:"fixed_line,omitempty"`
	// ThreadLine marks a turn whose last line the adapter added because a
	// room set to mentions delivered it only as a person's untagged reply in
	// a thread where the identity posted earlier. History leaves that line
	// out; older readers ignore the field.
	ThreadLine bool `json:"thread_line,omitempty"`
	// HeldUntil marks an unsent act in a durable coalescing window. Older
	// readers ignore it and deliver the retained single turn through intent.
	HeldUntil time.Time `json:"held_until,omitzero"`
	ActAt     time.Time `json:"act_at,omitzero"`
	// A frozen turn owns one existing delivery ID. Other members are committed
	// to that owner atomically, so older readers cannot send them twice.
	Members  []string `json:"members,omitempty"`
	MemberOf string   `json:"member_of,omitempty"`
	// The owner retains its own original message for history and attribution.
	MemberEvent string `json:"member_event,omitempty"`
	MemberKind  string `json:"member_kind,omitempty"`
	// MemberRevision identifies the effective text saved when a failed merged
	// delivery is refreshed after an edit. Older readers ignore this field and
	// send the already-refreshed Event under the existing delivery key.
	MemberRevision time.Time `json:"member_revision,omitzero"`
	// NextAttempt is the earliest time of the next POST of a change that gc
	// answered "not delivered" four or more times.
	NextAttempt time.Time `json:"next_attempt,omitzero"`
	// Posted is when the latest POST was made; a pending receipt's deadline
	// counts from it. Records written before it existed count from Created.
	Posted time.Time `json:"posted,omitzero"`
	// Cause says, in one word of a closed set, why the change is waiting or
	// unresolved. It is for status and the raise mail; no retry reads it.
	// Reason "retry" stays the mark of a clean retry.
	Cause string `json:"cause,omitempty"`
	// LeftTo is the note of a message that was passed over for another account
	// of the city, the service it names, and that nobody has told yet. An older
	// reader ignores it and leaves the message to that account for good.
	LeftTo string `json:"left_to,omitempty"`
	// QueuedAt marks a pending change whose receipt concluded with the text in
	// gc's own queue for a session, not in a terminal: it is when the adapter
	// learned so. QueuedFor names the sessions that have not shown it yet; the
	// adapter looks for it in their logs. RepeatOf is the receipt of the first
	// copy once the adapter posts the message again, marked as a possible
	// repeat. Older readers ignore the three and poll the receipt.
	QueuedAt  time.Time `json:"queued_at,omitzero"`
	QueuedFor []string  `json:"queued_for,omitempty"`
	RepeatOf  string    `json:"repeat_of,omitempty"`
	// UnansweredAt marks a change in doubt: a POST of its current life got no
	// clear answer, so the agent may have the message or not. It is when the
	// adapter first learned so. Each POST after it follows a look at the
	// agent's log and is marked as a possible repeat. An unresolved change keeps
	// it for the operator, unless its sender withdrew it, and a replay clears it.
	// An older reader ignores it and ends the change as an interrupted POST.
	UnansweredAt time.Time `json:"unanswered_at,omitzero"`
	// Fragment marks a change gc answered, on any POST of its current life,
	// that a fragment of the message is in a terminal ("partial", or "held"
	// with a "partial" member). Such a change is not POSTed after its fourth
	// POST, or after that answer when it came later, whatever gc answers to
	// its other POSTs. A replay clears it.
	Fragment bool `json:"fragment,omitempty"`
	// Raised is when an agent was first told about this change. It is set only
	// after the mail was sent. RaisedTo is the room's seat that got the mail,
	// empty for the identity's agent.
	Raised   time.Time `json:"raised,omitzero"`
	RaisedTo string    `json:"raised_to,omitempty"`
	// RaisedEnd is when the city's agent was told that this change ended
	// unresolved. A change is mailed at most twice in one life (a replay
	// starts a new one): once while it waits and once when it ends, the second only when the end is not the retry bound
	// the first mail named.
	RaisedEnd time.Time `json:"raised_end,omitzero"`
}

// OriginalEvent and OriginalKind keep per-message readers independent of the
// delivery that happens to carry that message with its neighbors.
func (c *ChangeState) OriginalEvent() string {
	if c.MemberEvent != "" {
		return c.MemberEvent
	}
	return c.Event
}

func (c *ChangeState) OriginalKind() string {
	if c.MemberKind != "" {
		return c.MemberKind
	}
	return c.Kind
}

// Delivery follows folded revisions and merged members to their one obligation.
// Cycles are never written; a damaged chain remains unsettled at its member.
func (l *Ledger) Delivery(c *ChangeState) *ChangeState {
	for n := 0; c != nil && c.MemberOf != "" && n < len(l.Changes); n++ {
		next := l.Changes[c.MemberOf]
		if next == nil {
			return c
		}
		c = next
	}
	return c
}

type SendState struct {
	Key       string               `json:"key"`
	InReplyTo string               `json:"in_reply_to,omitempty"`
	SpaceName string               `json:"space_name,omitempty"`
	Space     string               `json:"space"`
	Thread    string               `json:"thread"`
	Parts     []SendPart           `json:"parts"`
	Receipt   *wire.PublishReceipt `json:"receipt"`
	Recorded  bool                 `json:"recorded"`
	Created   time.Time            `json:"created"`
	// Optional command recovery data; old callback-only intents remain readable.
	Request         *wire.PublishRequest `json:"request,omitempty"`
	Upload          *SendUpload          `json:"upload,omitempty"`
	RecordPending   bool                 `json:"record_pending,omitempty"`
	NotRecordable   bool                 `json:"not_recordable,omitempty"`
	RecordingReason string               `json:"recording_reason,omitempty"`
	// Separate from Receipt: a recording refusal must not downgrade delivery.
	RecordingFailureKind string `json:"recording_failure_kind,omitempty"`
	// The digest of the request's text, set when a finished send dropped it.
	TextSHA256 string `json:"text_sha256,omitempty"`
	// An earlier try may have posted: its end was not seen. Kept apart from
	// Receipt, which each new try writes over.
	Open bool `json:"open,omitempty"`
}

type SendUpload struct {
	Path         string `json:"path"`
	ResourceName string `json:"resource_name,omitempty"`
	UploadToken  string `json:"upload_token,omitempty"`
}

type SendPart struct {
	RequestID   string    `json:"request_id"`
	Text        string    `json:"text"`
	MessageName string    `json:"message_name"`
	SentAt      time.Time `json:"sent_at,omitzero"`
	// The digest of the words Text held, set when a finished send dropped
	// them. A file sent without words has none.
	TextSHA256 string `json:"text_sha256,omitempty"`
}

// HasWords tells a part sent with words, kept or dropped, from a bare file.
func (p SendPart) HasWords() bool {
	return p.TextSHA256 != "" || strings.TrimSpace(p.Text) != ""
}

type QuarantinedEvent struct {
	PubSubID string    `json:"pubsub_id"`
	Reason   string    `json:"reason"`
	Path     string    `json:"path"`
	At       time.Time `json:"at"`
}

// TransportDedup is a FIFO ring of the last 10000 distinct handled IDs. Callers
// namespace IDs (for example, "pubsub:" and "cloudevent:") before passing them
// to Add or Seen. Only add IDs after all changes have a durable outcome.
// Its zero value is ready for use; it is not safe for concurrent use.
type TransportDedup struct {
	ids  []string
	next int
	seen map[string]struct{}
}

type transportJSON struct {
	IDs  []string `json:"ids"`
	Next *int     `json:"next"`
}

func (d *TransportDedup) Seen(id string) bool {
	_, ok := d.seen[id]
	return ok
}

func (d *TransportDedup) Len() int { return len(d.ids) }

// Add reports whether id was new. Empty IDs and duplicates do not change the
// window or refresh an existing ID's eviction order.
func (d *TransportDedup) Add(id string) bool {
	if id == "" || d.Seen(id) {
		return false
	}
	if d.seen == nil {
		d.seen = make(map[string]struct{})
	}
	if len(d.ids) < transportLimit {
		d.ids = append(d.ids, id)
	} else {
		delete(d.seen, d.ids[d.next])
		d.ids[d.next] = id
		d.next = (d.next + 1) % transportLimit
	}
	d.seen[id] = struct{}{}
	return true
}

func (d TransportDedup) MarshalJSON() ([]byte, error) {
	ids := d.ids
	if ids == nil {
		ids = []string{}
	}
	return json.Marshal(transportJSON{IDs: ids, Next: &d.next})
}

func (d *TransportDedup) UnmarshalJSON(data []byte) error {
	var state transportJSON
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.IDs == nil || state.Next == nil {
		return errors.New("transport ring is missing ids or next")
	}
	if len(state.IDs) > transportLimit || *state.Next < 0 || *state.Next >= transportLimit || (len(state.IDs) < transportLimit && *state.Next != 0) {
		return errors.New("invalid transport ring size or position")
	}
	restored := TransportDedup{ids: []string{}, seen: make(map[string]struct{})}
	for _, id := range state.IDs {
		if !restored.Add(id) {
			return errors.New("empty or duplicate transport id")
		}
	}
	restored.next = *state.Next
	*d = restored
	return nil
}

func New() *Ledger {
	return &Ledger{
		Version:    1,
		Spaces:     make(map[string]*SpaceState),
		Transport:  TransportDedup{ids: []string{}, seen: make(map[string]struct{})},
		Messages:   make(map[string]*MessageState),
		Changes:    make(map[string]*ChangeState),
		Sends:      make(map[string]*SendState),
		Unresolved: make(map[string]*ChangeState),
		Quarantine: []QuarantinedEvent{},
		Counters:   make(map[string]int64),
	}
}

// HistoryBound is shared by live delivery, history queries and queue recovery.
func HistoryBound(s *SpaceState, floor time.Time) time.Time {
	if s != nil {
		if s.JoinedAt.After(floor) {
			floor = s.JoinedAt
		}
		if s.HistoryStart.After(floor) {
			floor = s.HistoryStart
		}
	}
	return floor
}

// StartSpace bounds acts in a cursorless space until its join or first read.
// Observing a space does not advance its recovery cursors.
func (l *Ledger) StartSpace(s *SpaceState, now time.Time) bool {
	if !s.MessageCursor.IsZero() || !s.JoinedAt.IsZero() || !s.HistoryStart.IsZero() {
		return false
	}
	start := l.SpacesListedAt
	if start.IsZero() {
		start = l.HistoryFloor
	}
	if start.IsZero() {
		start = now.UTC()
	}
	s.HistoryStart = start
	return true
}

// HistoryRead distinguishes a recovery cursor from its initial lower bound.
func (s *SpaceState) HistoryRead(floor time.Time) bool {
	return !s.EventCursor.IsZero() && s.EventCursor.After(HistoryBound(s, floor))
}

// Load never repairs or overwrites the source file. A leftover .tmp file is
// uncommitted and ignored. Only an absent file on a fresh install starts empty.
func Load(path string, established bool) (*Ledger, error) {
	l, _, err := LoadWithOrigin(path, established)
	return l, err
}

// LoadWithOrigin also reports whether neither a file nor an established marker
// existed. Existing callers of Load retain the same ledger value and contract.
func LoadWithOrigin(path string, established bool) (*Ledger, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !established {
			return New(), true, nil
		}
		return nil, false, &RecoveryError{Path: path, Err: err}
	}
	l, err := Parse(data)
	if err != nil {
		preserved, copyErr := preserve(path, data)
		return nil, false, &RecoveryError{Path: path, PreservedPath: preserved, Err: errors.Join(err, copyErr)}
	}
	return l, false, nil
}

// Parse decodes and validates a saved ledger without touching the filesystem.
func Parse(data []byte) (*Ledger, error) {
	var l *Ledger
	err := json.Unmarshal(data, &l)
	if err == nil {
		err = l.validate()
	}
	// UnmarshalJSON always initializes seen, even for an empty ring. A nil
	// index here means the transport field was absent, not an empty window.
	if err == nil && l.Transport.seen == nil {
		err = errors.New("ledger is missing transport state")
	}
	if err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Ledger) validate() error {
	if l == nil || l.Version != 1 {
		return errors.New("expected a version 1 ledger")
	}
	if l.Spaces == nil || l.Messages == nil || l.Changes == nil || l.Sends == nil || l.Unresolved == nil || l.Counters == nil {
		return errors.New("ledger is missing required state maps")
	}
	if hasNullRecord(l.Spaces) || hasNullRecord(l.Messages) || hasNullRecord(l.Changes) || hasNullRecord(l.Sends) || hasNullRecord(l.Unresolved) {
		return errors.New("ledger contains a null state record")
	}
	return nil
}

func hasNullRecord[T any](records map[string]*T) bool {
	for _, record := range records {
		if record == nil {
			return true
		}
	}
	return false
}

// SetSaveGuard installs a process-local ownership check before every write.
// Like mutations, installation must be serialized by the caller. Clone retains
// the guard; JSON persistence deliberately does not serialize it.
func (l *Ledger) SetSaveGuard(guard func() error) { l.saveGuard = guard }

// Replace installs restored state without relinquishing this process's guard.
// The caller must serialize access and relinquish ownership of replacement.
func (l *Ledger) Replace(replacement *Ledger) {
	guard := l.saveGuard
	*l = *replacement
	l.saveGuard = guard
}

// Save writes and syncs path.tmp before atomically replacing path, then syncs
// the containing directory. Callers create the parent directory first. Failed
// writes and renames remove the temporary file, reporting any cleanup error.
func (l *Ledger) Save(path string) error {
	if l.saveGuard != nil {
		if err := l.saveGuard(); err != nil {
			return fmt.Errorf("save ledger %s: %w", path, err)
		}
	}
	if err := l.validate(); err != nil {
		return fmt.Errorf("save ledger %s: %w", path, err)
	}
	data, err := json.Marshal(l)
	if err != nil {
		return fmt.Errorf("encode ledger %s: %w", path, err)
	}
	tmpPath := path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open temporary ledger: %w", err)
	}
	if err := writeAndClose(f, append(data, '\n')); err != nil {
		return fmt.Errorf("write temporary ledger: %w", errors.Join(err, removeIfExists(tmpPath)))
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace ledger: %w", errors.Join(err, removeIfExists(tmpPath)))
	}
	return syncDir(filepath.Dir(path))
}

func preserve(path string, data []byte) (string, error) {
	// Exclusive creation preserves earlier evidence even on repeated loads in
	// the same second. On collision, choose the next unused Unix suffix.
	for stamp := time.Now().Unix(); ; stamp++ {
		copyPath := fmt.Sprintf("%s.corrupt-%d", path, stamp)
		f, err := os.OpenFile(copyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("preserve corrupt ledger: %w", err)
		}
		if err := writeAndClose(f, data); err != nil {
			return "", fmt.Errorf("preserve corrupt ledger %s: %w", copyPath, errors.Join(err, removeIfExists(copyPath)))
		}
		return copyPath, syncDir(filepath.Dir(path))
	}
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeAndClose(f *os.File, data []byte) (err error) {
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}

func syncDir(path string) (err error) {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open ledger directory: %w", err)
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync ledger directory: %w", err)
	}
	return nil
}

// Established fails closed on lookup errors: only confirmed absence of the
// marker permits initialization of an empty ledger.
func Established(secretsDir string) bool {
	_, err := os.Lstat(filepath.Join(secretsDir, ".gchat-established"))
	return !errors.Is(err, os.ErrNotExist)
}

// MarkEstablished must be called only after the first ledger has been saved.
// The secrets directory must already exist; marker write errors are returned.
func MarkEstablished(secretsDir string) error {
	f, err := os.OpenFile(filepath.Join(secretsDir, ".gchat-established"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("mark ledger established: %w", err)
	}
	if err := writeAndClose(f, nil); err != nil {
		return fmt.Errorf("mark ledger established: %w", err)
	}
	return syncDir(secretsDir)
}

// Clone returns an independent in-memory snapshot. Immutable strings are shared;
// mutable maps, slices and pointed-to records are copied. Callers must hold the
// same lock used for ledger mutations while cloning. Persistence still goes
// through Save, including validation and atomic, synced replacement.
func (l *Ledger) Clone() *Ledger {
	if l == nil {
		return nil
	}
	out := *l
	out.Spaces = copyRecords(l.Spaces)
	for _, space := range out.Spaces {
		if space != nil {
			space.Backlog = slices.Clone(space.Backlog)
			if space.FirstRead != nil {
				first := *space.FirstRead
				first.PreJoinMessages = maps.Clone(first.PreJoinMessages)
				space.FirstRead = &first
			}
		}
	}
	out.Messages = copyRecords(l.Messages)
	out.MediaRoots = slices.Clone(l.MediaRoots)
	out.Media = copyRecords(l.Media)
	for _, state := range out.Media {
		if state != nil {
			state.Files = maps.Clone(state.Files)
			state.Sources = maps.Clone(state.Sources)
			state.Remove = maps.Clone(state.Remove)
			state.Retained = slices.Clone(state.Retained)
		}
	}
	out.Changes = copyRecords(l.Changes)
	out.Unresolved = copyRecords(l.Unresolved)
	for _, records := range []map[string]*ChangeState{out.Changes, out.Unresolved} {
		for _, change := range records {
			if change != nil {
				change.Members = slices.Clone(change.Members)
				change.QueuedFor = slices.Clone(change.QueuedFor)
			}
		}
	}
	out.Sends = copyRecords(l.Sends)
	for _, send := range out.Sends {
		if send == nil {
			continue
		}
		send.Parts = slices.Clone(send.Parts)
		if send.Receipt != nil {
			r := *send.Receipt
			r.Metadata = maps.Clone(r.Metadata)
			send.Receipt = &r
		}
		if send.Request != nil {
			r := *send.Request
			r.Metadata = maps.Clone(r.Metadata)
			send.Request = &r
		}
		if send.Upload != nil {
			u := *send.Upload
			send.Upload = &u
		}
	}
	out.Transport.ids = slices.Clone(l.Transport.ids)
	out.Transport.seen = maps.Clone(l.Transport.seen)
	out.Quarantine = slices.Clone(l.Quarantine)
	out.Counters = maps.Clone(l.Counters)
	out.JoinRequests = copyRecords(l.JoinRequests)
	out.JoinAttempts = slices.Clone(l.JoinAttempts)
	out.OwnerRequests = copyRecords(l.OwnerRequests)
	out.OwnerEvents = slices.Clone(l.OwnerEvents)
	return &out
}

func copyRecords[T any](records map[string]*T) map[string]*T {
	if records == nil {
		return nil
	}
	out := make(map[string]*T, len(records))
	for key, value := range records {
		if value == nil {
			out[key] = nil
			continue
		}
		copy := *value
		out[key] = &copy
	}
	return out
}
