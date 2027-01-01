package main

import (
	"encoding/json"
	"fmt"
	"github.com/sjarmak/gc-slack-adapter/internal/stopwatch"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// No message text, display names, author ids or credentials belong here.
type injectionWindow struct {
	MessageTS string `json:"message_ts"`
	ThreadTS  string `json:"thread_ts,omitempty"`
	Oldest    string `json:"oldest_quoted_ts,omitempty"`
	Newest    string `json:"newest_quoted_ts,omitempty"`
	Collapsed int    `json:"collapsed"`
	Known     bool   `json:"known"`
	SinceTS   string `json:"since_ts,omitempty"`
	Skipped   int    `json:"skipped_before_watermark,omitempty"`
	Fitted    bool   `json:"fitted,omitempty"` // the quotes were cut to the reminder's budget, and which are left is not known
}

type inboundJournal struct {
	watch               *stopwatch.Writer
	mu                  sync.Mutex
	dir                 string
	retentionDays       int
	maxBytes            int64
	now                 func() time.Time
	sessionActs         map[string]ingestionSessionAct
	sessionActsOverflow bool
	busyEmoji           string          // cfg.busyReaction
	busyReacted         map[string]bool // where a session put busyEmoji itself: no cap, a session seldom does
	preparedBatches     map[string]ingestionAlertBatch
	coverageDays        map[string]string    // latest self-contained source for each message/target pair
	secondCopies        map[string]time.Time // when the last second copy of a line went to a session
	attemptWriteHook    func(string) error   // crash-boundary injection; nil in production
	onSessionAct        func(ingestionSessionAct)
	channelDeliveries   map[string]channelDelivery // the last delivery of each channel
}

type inboundJournalRecord struct {
	Phase              string                   `json:"phase"`
	TS                 time.Time                `json:"ts"`
	Provider           string                   `json:"provider,omitempty"`
	Channel            string                   `json:"channel"`
	ThreadTS           string                   `json:"thread_ts,omitempty"`
	MessageTS          string                   `json:"message_ts"`
	Target             string                   `json:"target"`
	TargetSessions     []string                 `json:"target_sessions,omitempty"`
	HandoffSessions    []string                 `json:"handoff_sessions"`
	QueuedSessions     []string                 `json:"queued_sessions,omitempty"` // handoffs gc answered pending with nothing landed (gp-ffcs)
	AllNamed           bool                     `json:"all_named,omitempty"`       // TargetSessions are all sessions of the room: every row of gc's conclusion has a name (gp-b0mbb)
	CanonicalSessionID string                   `json:"canonical_session_id,omitempty"`
	Conversation       string                   `json:"conversation,omitempty"` // the session's, when the line was last looked for (endedProof)
	IncarnationKey     string                   `json:"incarnation_key,omitempty"`
	Bytes              int                      `json:"bytes"`
	Mode               string                   `json:"mode"`
	ReceiptID          string                   `json:"receipt_id,omitempty"`
	OriginalReceiptID  string                   `json:"original_receipt_id,omitempty"`
	Status             string                   `json:"status"`
	Windows            []injectionWindow        `json:"windows"`
	UnseenWindows      []injectionWindow        `json:"-"` // recomputed for mail; never replaces durable membership
	PayloadSHA256      string                   `json:"payload_sha256,omitempty"`
	ProofKind          string                   `json:"proof_kind,omitempty"`
	Lane               string                   `json:"lane,omitempty"` // the lane that looks for the line itself (laneWatches)
	DeliveredAt        time.Time                `json:"delivered_at,omitempty"`
	StartedAt          time.Time                `json:"started_at,omitempty"`
	PostBeganAt        time.Time                `json:"post_began_at,omitempty,omitzero"` // the adapter's request to gc, before gc's answer
	Evidence           *ingestionEvidence       `json:"ingestion_evidence,omitempty"`
	Alerted            bool                     `json:"alerted,omitempty"`
	Late               bool                     `json:"late,omitempty"`
	Reason             string                   `json:"reason,omitempty"`         // why the line is held, given up or sent again (lost_line.go)
	LastWordTold       bool                     `json:"last_word_told,omitempty"` // a mail said that the line gets no second copy any more
	TextUnseen         string                   `json:"text_unseen,omitempty"`    // an answered line whose text was not seen: its ProofKind before the answer's
	SessionAct         *ingestionSessionAct     `json:"session_act,omitempty"`
	AlertBatch         *ingestionAlertBatch     `json:"alert_batch,omitempty"`
	AlertBatchID       string                   `json:"alert_batch_id,omitempty"`
	AlertVersion       int                      `json:"alert_version,omitempty"`
	AlertCoverage      []ingestionAlertCoverage `json:"alert_coverage,omitempty"`
	AlertSelection     []ingestionAlertCoverage `json:"-"` // exact message/target pairs in this mail
	MailKey            string                   `json:"-"` // from this attempt's sidecar
	SecondMail         bool                     `json:"-"` // about a line that is given up after a mail about its message
	TypedAt            time.Time                `json:"-"` // gc's conclusion that it typed a line that its first answer called queued
	Reasons            []unseenReason           `json:"-"` // of every session, in this mail
}

func (j *inboundJournal) record(cfg config, msg externalInboundMessage, receipt deliveryReceipt, phase ...string) (inboundJournalRecord, error) {
	cfg.observeNeverSilent(msg, receipt, nil, len(phase) > 0 && phase[0] == "concluded")
	if j == nil {
		return inboundJournalRecord{}, nil
	}
	r := inboundJournalRecord{Channel: msg.Conversation.ConversationID, ThreadTS: msg.ReplyToMessageID, MessageTS: msg.ProviderMessageID, Target: msg.ExplicitTarget, Bytes: len(msg.Text), Mode: cfg.injectionMode, ReceiptID: receipt.id, Status: receipt.status, Windows: msg.injectionWindows, HandoffSessions: []string{}}
	r.StartedAt, r.PostBeganAt = msg.injectionStartedAt, msg.injectionPostBeganAt
	r.OriginalReceiptID = msg.originalReceiptID
	r.IncarnationKey, r.Lane = msg.ackedIncarnationKey, msg.injectionLane
	r.Provider = msg.Conversation.Provider
	if r.Provider == "" {
		r.Provider = cfg.provider
	}
	if r.Provider == "" {
		r.Provider = "slack"
	}
	r.ProofKind = "extmsg"
	// Held-receipt callbacks may retain the pre-redaction envelope; hash the
	// same redacted text the extmsg POST actually sent.
	payload := ingestionSanitize(redactInboundMessage(msg).Text)
	if msg.injectionDirect {
		r.ProofKind, payload = "session", msg.Text
	}
	r.PayloadSHA256 = lineDigest(payload)
	r.Phase = "accepted"
	if len(phase) > 0 {
		r.Phase = phase[0]
	}
	if receipt.status == receiptFollowUpEnded {
		r.Phase, r.Status = receiptFollowUpEnded, "unverified"
	}
	if r.Mode == "" {
		r.Mode = "full"
	}
	if r.Status == "" {
		r.Status = "accepted_unconfirmed"
	}
	for _, m := range receipt.members {
		if m.SessionID != "" {
			r.TargetSessions = append(r.TargetSessions, m.SessionID)
			// A completed paste may still have an unconfirmed submit. Keep
			// that transport fact separate from actual session ingestion.
			if (receiptStatusPositive(m.Status) && !m.shortfall()) ||
				(m.Status == "" && receiptStatusPositive(r.Status) && !receipt.shortfall()) ||
				(receiptStatusPending(m.Status) && m.landedWhole()) {
				r.HandoffSessions = append(r.HandoffSessions, m.SessionID)
			} else if m.queued() && (!msg.injectionDirect || msg.injectionRoomRetry) {
				// gc forbids a resend and nothing is in the pane yet; most
				// often gc queued the line for its session's next safe
				// boundary (gp-ffcs). The hold loop hands that answer to the
				// observer (gp-oq5a), which follows the line on the longer
				// queued window.
				// A room retry proves by its direct reminder digest, including
				// in a deferred hook. Other aliases keep their own hold path.
				r.HandoffSessions = append(r.HandoffSessions, m.SessionID)
				r.QueuedSessions = append(r.QueuedSessions, m.SessionID)
			}
		}
	}
	r.AllNamed = r.Phase == "concluded" && !msg.injectionDirect && len(r.TargetSessions) > 0 && len(r.TargetSessions) == len(receipt.members)
	if len(r.Windows) == 0 {
		r.Windows = []injectionWindow{{MessageTS: r.MessageTS, ThreadTS: r.ThreadTS, Known: cfg.minimalInjection()}}
	}
	if err := j.append(r); err != nil {
		log.Printf("inbound journal: %v", err)
		return r, err
	}
	return r, nil
}

// Used for both the initial direct send and its held-receipt callback, so
// delayed confirmation cannot silently switch a reminder to extmsg proof.
func (j *inboundJournal) recordDirect(cfg config, msg externalInboundMessage, receipt deliveryReceipt, sessionID, body string, phase ...string) (inboundJournalRecord, error) {
	msg.Text, msg.injectionDirect = body, true
	if msg.injectionRoomRetry {
		return j.record(cfg, msg, receipt.forSession(sessionID), phase...)
	}
	return j.record(cfg, msg, receipt.withDirectMember(sessionID), phase...)
}

// forSession is gc's word on a retry for one session of a room, about that session alone. A
// good word under another id says nothing of this one: it is still queued, as far as
// anybody knows (gp-p8br9).
func (receipt deliveryReceipt) forSession(sessionID string) deliveryReceipt {
	receipt = receipt.withDirectMember(sessionID)
	own := slices.DeleteFunc(slices.Clone(receipt.members), func(m deliveryReceiptMember) bool { return m.SessionID != sessionID })
	if len(own) == 0 {
		m := deliveryReceiptMember{SessionID: sessionID, Status: receipt.status}
		if !receiptStatusNegative(receipt.status) {
			m.Status, m.DeliveredOK, m.DeliveredUnit = "pending", true, "bytes"
		}
		own = []deliveryReceiptMember{m}
	}
	receipt.members = own
	return receipt
}

// clock is the journal's.
func (j *inboundJournal) clock() time.Time {
	if j == nil || j.now == nil {
		return time.Now().UTC()
	}
	return j.now().UTC()
}

func (receipt deliveryReceipt) withDirectMember(sessionID string) deliveryReceipt {
	if len(receipt.members) == 0 {
		receipt.members = []deliveryReceiptMember{{SessionID: sessionID, Status: receipt.status,
			Delivered: receipt.delivered, Expected: receipt.expected,
			DeliveredOK: receipt.deliveredOK, ExpectedOK: receipt.expectedOK,
			DeliveredUnit: receipt.deliveredUnit, ExpectedUnit: receipt.expectedUnit}}
	}
	return receipt
}

func (j *inboundJournal) append(r inboundJournalRecord) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now().UTC()
	if j.now != nil {
		now = j.now().UTC()
	}
	r.TS = now
	if len(r.TargetSessions) > 0 {
		r.AlertCoverage = ingestionTargetCoverage(r)
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(j.dir, 0700); err != nil {
		return err
	}
	day := now.Format("20060102")
	// Rotate busy-day segments rather than dropping records at the cap.
	limit := j.maxBytes
	if limit <= 0 {
		limit = 16 << 20
	}
	path := filepath.Join(j.dir, day+".jsonl")
	if info, err := os.Stat(path); err == nil && info.Size()+int64(len(data)) > limit {
		for n := 1; ; n++ {
			archive := filepath.Join(j.dir, fmt.Sprintf("%s.%06d.jsonl", day, n))
			if _, err := os.Stat(archive); os.IsNotExist(err) {
				if err := os.Rename(path, archive); err != nil {
					return err
				}
				break
			} else if err != nil {
				return err
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	// A crash can leave an unterminated JSON fragment. Isolate it so the
	// next complete record is not swallowed along with the torn line.
	info, err := f.Stat()
	if err == nil && info.Size() > 0 {
		var last [1]byte
		_, err = f.ReadAt(last[:], info.Size()-1)
		if err == nil && last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	if err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if r.SessionAct != nil {
		j.cacheSessionActLocked(*r.SessionAct)
	}
	j.noteChannelSessionsLocked(r)
	if r.AlertBatch != nil {
		switch r.Phase {
		case "ingestion_batch":
			if j.preparedBatches == nil {
				j.preparedBatches = make(map[string]ingestionAlertBatch)
			}
			j.preparedBatches[r.AlertBatch.ID] = *r.AlertBatch
		case "ingestion_batch_done":
			delete(j.preparedBatches, r.AlertBatch.ID)
		}
	}
	return j.pruneLocked(now, path)
}

// The caller holds j.mu. Keep pruning separate from the incoming append so
// repeated retention passes can be checked for writes of their own.
func (j *inboundJournal) pruneLocked(now time.Time, path string) error {
	if err := j.pruneAlertAttemptFilesLocked(true); err != nil {
		return err
	}
	days := j.retentionDays
	if days <= 0 {
		days = 7
	}
	cutoff := now.AddDate(0, 0, -(days - 1)).Format("20060102")
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return err
	}
	var expired []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || len(name) < 14 || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		if _, err := time.Parse("20060102", name[:8]); err != nil {
			continue
		}
		if name[:8] < cutoff {
			expired = append(expired, name)
		}
	}
	if len(expired) == 0 {
		return nil
	}
	// Retention must not erase the recovery record for a still-unseen
	// delivery or an alert that has not reached the mayor. Preserve its
	// original interval and all later updates until observation settles.
	observations, recordDays, receiptStart, err := j.ingestionStateLocked(now)
	if err != nil {
		return fmt.Errorf("journal pruning deferred: %w", err)
	}
	if !receiptStart.IsZero() {
		if day := receiptStart.UTC().Format("20060102"); day < cutoff {
			cutoff = day
		}
	}
	for _, observation := range observations {
		if ingestionSettled(observation, now) {
			continue
		}
		// Session acts allow 30 seconds of clock skew before handoff. Keep
		// that preceding day too when the tolerance crosses midnight.
		start := earlierIngestionTime(observation.StartedAt, observation.DeliveredAt).Add(-30 * time.Second)
		if day := start.UTC().Format("20060102"); day < cutoff {
			cutoff = day
		}
	}
	var deletions []string
	deletedDays := make(map[string]bool)
	for _, name := range expired {
		if name[:8] < cutoff {
			deletions = append(deletions, name)
			deletedDays[name[:8]] = true
		}
	}
	if len(deletions) == 0 {
		return nil // Protected segments must not generate repeated carry records.
	}
	// A settled member's evidence may be in yesterday's file while today's
	// transport conclusion still names that member. Copy only those verdicts
	// that would otherwise be deleted before their newer rows. Preserve all
	// timestamps, proof and alert state; fsync before removing any source.
	var carry []byte
	var carryCoverage []ingestionAlertCoverage
	for key, observation := range observations {
		d := recordDays[key]
		// Carry only attribution whose last self-contained source is actually
		// being deleted. A surviving pair or prior carry needs no new write.
		if d.latest >= cutoff {
			for _, c := range observation.AlertCoverage {
				if deletedDays[j.coverageDays[ingestionCoverageKey(c)]] {
					carryCoverage = mergeIngestionCoverage(carryCoverage, []ingestionAlertCoverage{c})
				}
			}
		}
		if !ingestionSettled(observation, now) || d.selected >= cutoff || d.latest < cutoff {
			continue
		}
		// Carry shared attribution once, separately from the individual
		// target verdicts, before deleting the original batch's source day.
		observation.AlertCoverage = ingestionTargetCoverage(observation)
		b, err := json.Marshal(observation)
		if err != nil {
			return err
		}
		carry = append(append(carry, b...), '\n')
	}
	for _, c := range carryCoverage {
		// One pair per record also bounds a carry across many old batches.
		b, err := json.Marshal(inboundJournalRecord{Phase: "ingestion_coverage", TS: now, AlertCoverage: []ingestionAlertCoverage{c}})
		if err != nil {
			return err
		}
		carry = append(append(carry, b...), '\n')
	}
	if len(carry) > 0 {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(carry)
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	for _, name := range deletions {
		if err := os.Remove(filepath.Join(j.dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func selectedInjectionWindows(msg externalInboundMessage, full, lean, rendered string) []injectionWindow {
	windows := append([]injectionWindow(nil), msg.injectionWindows...)
	if full != "" && strings.Contains(rendered, full) {
		return windows
	}
	if lean != "" && strings.Contains(rendered, lean) {
		return append([]injectionWindow(nil), msg.injectionLeanWindows...)
	}
	for i := range windows {
		windows[i].Oldest, windows[i].Newest, windows[i].Collapsed = "", "", 0
		// A fitted preamble can retain a suffix or a clipped quote. Text
		// alone cannot recover exact timestamps; do not report an empty
		// known window when some context may have reached the recipient.
		if full != "" {
			windows[i].Known, windows[i].Fitted = false, true
		}
	}
	return windows
}
