package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Unvouched deliveries are durable holds, separate from payload rejections and
// from the channel's normal buffer. A busy composer must not block new traffic.
var inboundHoldBackoff = []time.Duration{20 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}

const activeReceiptInterval = 5 * time.Second

// A completed fan-out with explicit zero-byte evidence leaves no in-flight
// paste to wait for. Keep the quiet ladder for incomplete, contradictory or
// missing evidence, transport failures and history replay.
func (r *inboundRecovery) retryDelay(step int, receipt deliveryReceipt, err error) time.Duration {
	delay := retryLadderDelay(inboundHoldBackoff, step, r.ceiling)
	if !r.gated || (err != nil && !errors.Is(err, errDeliveryUnvouched)) ||
		receipt.postStatus < 200 || receipt.postStatus >= 300 || !receipt.present ||
		!receipt.deliveredOK || receipt.deliveredUnit != "bytes" || receipt.delivered != 0 ||
		!receipt.expectedOK || receipt.expectedUnit != "bytes" || receipt.expected <= 0 || len(receipt.members) == 0 {
		return delay
	}
	none := func(status string) bool {
		s := normalizeReceiptStatus(status)
		return s == "failed" || s == "held"
	}
	if !none(receipt.status) {
		return delay
	}
	for _, m := range receipt.members {
		if !none(m.Status) || !m.DeliveredOK || m.DeliveredUnit != "bytes" || m.Delivered != 0 {
			return delay
		}
	}
	return min(delay, activeReceiptInterval)
}

func retryLadderDelay(ladder []time.Duration, attempt int, ceiling time.Duration) time.Duration {
	if attempt >= len(ladder) {
		attempt = len(ladder) - 1
	}
	d := ladder[attempt]
	if ceiling > 0 && d > ceiling {
		d = ceiling
	}
	return d
}

func installInboundRecovery(cfg *config) error {
	r, err := newInboundRecovery(filepath.Join(companyStateDirDefault(cfg.cityPath, "inbound-holds"), "state.json"), cfg.inboundDeadLetterDir)
	if err != nil {
		return err
	}
	for name, dst := range map[string]*time.Duration{"SLACK_INBOUND_HOLD_CEILING": &r.ceiling, "SLACK_INBOUND_HOLD_BOUND": &r.bound} {
		if raw := strings.TrimSpace(os.Getenv(name)); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return fmt.Errorf("%s must be a positive duration", name)
			}
			*dst = d
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("SLACK_INBOUND_REPLAY_MAX_AGE"))); raw != "" {
		if raw == "off" || raw == "0" {
			r.replayMaxAge = 0
		} else {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return errors.New("SLACK_INBOUND_REPLAY_MAX_AGE must be a positive duration, 0, or off")
			}
			r.replayMaxAge = d
		}
	}
	noticeOn, err := parseHoldNotice(os.Getenv("SLACK_INBOUND_HOLD_NOTICE"))
	if err != nil {
		return err
	}
	if err := r.importDeadLetters(); err != nil {
		return err
	}
	if cfg.inboundJournal != nil {
		if err := r.enrichFromJournal(cfg.inboundJournal.dir); err != nil {
			log.Printf("inbound replay: legacy receipt provenance incomplete: %v", err)
		}
		r.splitOlderPosts(cfg.inboundJournal)
		r.followQueued = !ingestionObserverDisabled()
		r.readQueued = cfg.inboundJournal.queuedProven
	}
	cfg.inboundRecovery, cfg.coalescer.recovery = r, r
	r.coalescer = cfg.coalescer
	r.deadLetterAlerts = cfg.deadLetterAlerts
	if cfg.slackBotToken != "" && cfg.busyReaction != "" {
		r.busyMarks = cfg.busyMarks
	}
	r.gated = cfg.deliveryReceiptGate
	r.resolveAlias = func(handle string) (string, bool) {
		if cfg.handleAliases == nil {
			return "", false
		}
		return cfg.handleAliases.Get(handle)
	}
	r.forgetAliasRoute = func(e inboundRecoveryEntry) {
		bindings := cfg.mentionOnly.ForChannel(e.Inbound.Conversation.ConversationID)
		forgetAliasDeliveryForMentionOnly(*cfg, bindings, e.AliasSessionID, e.Inbound)
	}
	if cfg.inboundLiveness != nil {
		cfg.inboundLiveness.cfg.inboundRecovery = r
	}
	copyCfg := *cfg
	copyCfg.inboundRecovery, copyCfg.recoveryReplay = nil, true
	r.renderRoom = func(msg externalInboundMessage) string {
		// Rendering runs under the recovery lock. Use the stable room
		// ID rather than making a Slack name lookup while holding it.
		local := copyCfg
		local.channelNames = nil
		return formatRoomReminder(local, msg, "room")
	}
	r.poll = func(ctx context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		return pollInboundReceipt(ctx, copyCfg, id)
	}
	if copyCfg.inboundJournal != nil {
		r.reappend = copyCfg.inboundJournal.append
	}
	r.verifyProof = func(ctx context.Context, e inboundRecoveryEntry) *ingestionEvidence {
		return verifyRecoverySessionProof(ctx, copyCfg, func() time.Time { return r.now() }, e)
	}
	r.onConcludedHandoff = func(e inboundRecoveryEntry, receipt deliveryReceipt) {
		r.rememberRecoveryHandoffCarry(copyCfg, e, receipt)
	}
	if cfg.inboundJournal != nil {
		journal := cfg.inboundJournal
		journal.onSessionAct = func(act ingestionSessionAct) {
			r.settleBySessionAct(copyCfg, act, journal)
		}
		r.knownSessions, r.answered = journal.sessionsOf, journal.answeredBy
		r.findPosted = func(e inboundRecoveryEntry) *ingestionEvidence {
			return findPostedLine(copyCfg, func() time.Time { return r.now() }, e, journal.sessionsOf(e.Inbound.Conversation.ConversationID))
		}
	}
	r.journal = func(e inboundRecoveryEntry, receipt deliveryReceipt) (inboundJournalRecord, error) {
		if e.Submission == nil {
			// Legacy records lack the submitted batch identity. Do not
			// invent a per-message payload hash for a batch receipt.
			if e.AliasSessionID == "" {
				return inboundJournalRecord{}, nil
			}
		} else {
			e.Inbound = e.Submission.message()
			if e.AliasSessionID != "" {
				e.AliasBody = e.Inbound.Text
			}
		}
		e.Inbound.originalReceiptID = e.OriginalReceiptID
		if e.AliasSessionID != "" {
			e.Inbound.injectionRoomRetry = e.RoomRetry
			return copyCfg.inboundJournal.recordDirect(copyCfg, e.Inbound, receipt, e.AliasSessionID, e.AliasBody, "concluded")
		}
		return copyCfg.inboundJournal.record(copyCfg, e.Inbound, receipt, "concluded")
	}
	r.finished = func(e inboundRecoveryEntry) {
		if e.RoomRetry {
			// Only the original entry owns the room's dedup and busy mark.
			return
		}
		channel, ts := e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID
		if !e.DeliveredAt.IsZero() {
			copyCfg.deliveredIDs.record(e.AliasHandle, channel, ts)
			r.afterBusyRemoval(e, func() {
				if done, displaced := r.restoreBusy(e); done != nil {
					go func() {
						defer close(done)
						_, err := postReactionToSlack(copyCfg.slackBotToken, slackReactionsAddReq{Channel: channel, Name: copyCfg.busyReaction, Timestamp: ts})
						if err != nil {
							log.Printf("inbound HOLD recovered busy mark: %v", err)
						}
					}()
					for _, d := range displaced {
						go removeBusyReaction(copyCfg, channel, d.mark)
					}
				}
			})
		}
		if e.AliasSessionID != "" {
			bindings := copyCfg.mentionOnly.ForChannel(channel)
			if e.DeliveredAt.IsZero() {
				forgetAliasDeliveryForMentionOnly(copyCfg, bindings, e.AliasSessionID, e.Inbound)
			} else {
				e.Inbound.ReceivedAt = e.DeliveredAt
				forgetAliasDeliveryForMentionOnly(copyCfg, bindings, e.AliasSessionID, e.Inbound)
				recordAliasDeliveryForMentionOnly(copyCfg, bindings, e.AliasSessionID, e.Inbound)
			}
			return
		}
		// Isolation may already own a spooled copy when its receipt becomes
		// unvouched. Settle that ownership when recovery finishes it.
		c := copyCfg.coalescer
		c.mu.Lock()
		v, ok := c.verdictLocked(channel, ts, time.Now())
		if ok && !v.retired {
			v.retired, v.delivered, v.pendingWrite = true, !e.DeliveredAt.IsZero(), false
			c.retireLocked(channel, ts, v, time.Now())
		} else {
			ok = false
		}
		c.mu.Unlock()
		if ok {
			c.persistVerdict(channel, ts)
		}
	}
	r.send = func(e inboundRecoveryEntry) (deliveryReceipt, error) {
		copyCfg.coalescer.mu.Lock()
		if copyCfg.coalescer.closed || (copyCfg.draining != nil && copyCfg.draining.Load()) {
			copyCfg.coalescer.mu.Unlock()
			return deliveryReceipt{}, errors.New("recovery paused for shutdown")
		}
		copyCfg.coalescer.inflight++
		copyCfg.coalescer.mu.Unlock()
		defer copyCfg.coalescer.endDelivery()
		release := copyCfg.coalescer.holdDelivery(e.Inbound.Conversation.ConversationID)
		defer release()
		// Acquiring channel ownership can outlive an operator acknowledgement.
		// Recheck after that wait, before routing records or HTTP side effects.
		key := recoveryKey(e.Inbound)
		if e.AliasSessionID != "" {
			id := e.AliasSessionID
			if e.AliasOriginalSessionID != "" {
				id = e.AliasOriginalSessionID
			}
			key += "|alias:" + id
		}
		r.mu.Lock()
		current, exists := r.state.Entries[key]
		inactive := !exists || current.inactive()
		r.mu.Unlock()
		if inactive {
			return deliveryReceipt{}, errRecoveryInactive
		}
		batch := []pendingChannelInbound{e.pending()}
		copyCfg.coalescer.applyDeletionTombstones(e.Inbound.Conversation.ConversationID, batch)
		e.Inbound = batch[0].inbound
		if e.Inbound.Text == deletedBySenderNotice && e.AliasBody != "" {
			e.AliasBody = deletedBySenderNotice
		}
		var receipt deliveryReceipt
		attemptCfg := copyCfg
		attemptCfg.receiptObserver = func(got deliveryReceipt) { receipt = got }
		// A prior pending receipt or terminal ladder record is not proof of
		// delivery. Recovery owns its durable message-ID dedup separately.
		attemptCfg.deliveredIDs = newDeliveredIDs()
		attemptCfg.channelClaims = newEventDedupCache(eventDedupTTL)
		attemptCfg.peerContext = newPeerContextBuffer()
		var err error
		if e.RoomRetry {
			var accepted bool
			e.Inbound.injectionRoomRetry = true
			receipt, accepted = sendAliasDispatch(attemptCfg, e.AliasSessionID, "", e.AliasBody, e.Inbound)
			if !accepted {
				err = errors.New("room member retry not accepted")
				if receipt.postStatus != 0 {
					err = &inboundPostError{Status: receipt.postStatus, StatusText: fmt.Sprint(receipt.postStatus), Body: err.Error()}
				}
			}
		} else if e.AliasSessionID != "" {
			bindings := attemptCfg.mentionOnly.ForChannel(e.Inbound.Conversation.ConversationID)
			if e.AliasOriginalSessionID != "" {
				forgetAliasDeliveryForMentionOnly(attemptCfg, bindings, e.AliasOriginalSessionID, e.Inbound)
			}
			e.Inbound.ReceivedAt = r.now()
			forgetAliasDeliveryForMentionOnly(attemptCfg, bindings, e.AliasSessionID, e.Inbound)
			recordAliasDeliveryForMentionOnly(attemptCfg, bindings, e.AliasSessionID, e.Inbound, true)
			var accepted bool
			receipt, accepted = sendAliasDispatch(attemptCfg, e.AliasSessionID, e.AliasHandle, e.AliasBody, e.Inbound)
			if !accepted {
				forgetAliasDeliveryForMentionOnly(attemptCfg, bindings, e.AliasSessionID, e.Inbound)
				err = errors.New("alias redrive not accepted")
				if receipt.postStatus != 0 {
					err = &inboundPostError{Status: receipt.postStatus, StatusText: fmt.Sprint(receipt.postStatus), Body: "alias redrive not accepted"}
				}
			}
		} else if e.Rendered {
			receipt, err = postInboundWithReceipt(attemptCfg, e.Inbound)
		} else {
			err = deliverCoalescedBatch(attemptCfg, e.Inbound.Conversation.ConversationID, batch)
		}
		return receipt, err
	}
	if noticeOn {
		r.notice = inboundHoldPoster(cfg.slackBotToken)
		for _, room := range strings.Split(os.Getenv("SLACK_INBOUND_HOLD_NOTICE_ROOMS"), ",") {
			if room = strings.TrimSpace(room); room != "" {
				r.noticeRooms = append(r.noticeRooms, room)
			}
		}
	}
	r.recordNotice = holdNoticeRecorder(*cfg, r.deadDir)
	return nil
}

func parseHoldNotice(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "on", "1", "true", "yes":
		return true, nil
	case "off", "0", "false", "no":
		return false, nil
	default:
		return false, errors.New("SLACK_INBOUND_HOLD_NOTICE must be on/off, 1/0, true/false, or yes/no")
	}
}

func (r *inboundRecovery) run(ctx context.Context, cfg config) {
	r.stopping = func() bool { return ctx.Err() != nil || (cfg.draining != nil && cfg.draining.Load()) }
	r.tick(true)
	for waitUnlessDraining(ctx, cfg, time.Second, r.wake) {
		r.tick(false)
	}
}

type unvouchedDeliveryError struct{ receipt deliveryReceipt }

var errRecoveryOrder = errors.New("receipt resolved; new send waits for an older message")
var errRecoveryRetarget = errors.New("receipt resolved; alias destination and FIFO must be refreshed")
var errRecoveryReaction = errors.New("receipt resolved; reaction returns to its no-wake buffer")
var errRecoveryUncertain = errors.New("receipt has no delivery proof")
var errRecoveryExpired = errors.New("dead letter exceeds the replay age limit")
var errRecoveryInactive = errors.New("recovery ownership ended before a replacement send")

func (e *unvouchedDeliveryError) Error() string { return errDeliveryUnvouched.Error() }
func (e *unvouchedDeliveryError) Unwrap() error { return errDeliveryUnvouched }

// Preserve the exact journal identity behind a receipt across restarts. The
// per-message recovery envelope is different from a rendered coalesced batch.
type recoverySubmission struct {
	TrustedFilePaths []string               `json:"trusted_file_paths,omitempty"`
	Inbound          externalInboundMessage `json:"inbound"`
	Windows          []injectionWindow      `json:"windows,omitempty"`
	Direct           bool                   `json:"direct,omitempty"`
	Started          time.Time              `json:"started,omitempty"`
	Lines            []postedLine           `json:"lines,omitempty"`
}

func captureRecoverySubmission(msg externalInboundMessage) *recoverySubmission {
	return &recoverySubmission{Inbound: msg, Windows: msg.injectionWindows, Direct: msg.injectionDirect, Started: msg.injectionStartedAt, Lines: msg.injectionLines, TrustedFilePaths: append([]string(nil), msg.trustedFilePaths...)}
}

func (s *recoverySubmission) message() externalInboundMessage {
	msg := s.Inbound
	msg.injectionWindows, msg.injectionDirect, msg.injectionStartedAt, msg.injectionLines = s.Windows, s.Direct, s.Started, s.Lines
	msg.trustedFilePaths = s.TrustedFilePaths
	return msg
}

// postedCopy is what the look needs to know one copy of a line in a session. In
// a digest the message is the newest of its lines.
type postedCopy struct {
	MessageTS string `json:"message_ts"`
	ThreadTS  string `json:"thread_ts,omitempty"`
	SHA256    string `json:"sha256"`
}

// submitted takes in the copy that gc answered last. The one before it can have
// another text, for want of what stood beside the line there, and it can be the
// one that landed: the look goes on knowing it.
func (e *inboundRecoveryEntry) submitted(s *recoverySubmission) {
	first, before := e.Submission == nil, e.lastCopy()
	e.Submission = s
	if !first && before != e.lastCopy() && !slices.Contains(e.Posted, before) {
		e.Posted = append(slices.Clone(e.Posted), before)
	}
}

// heard takes in the sessions that an answer of gc names. Only a finished one that
// has a row for each session lists them all: "pending" and "no_route" can name the
// one session that the channel is bound to. A copy for one session stays that one's.
func (e *inboundRecoveryEntry) heard(receipt deliveryReceipt, finished bool) {
	named := receiptSessions(receipt)
	if len(e.TargetSessions) == 0 {
		e.TargetSessions = named
	}
	if e.AliasSessionID != "" {
		return
	}
	if finished && len(receipt.members) > 0 && !slices.ContainsFunc(receipt.members, func(m deliveryReceiptMember) bool { return m.SessionID == "" }) {
		e.TargetSessions, e.TargetsListed = named, true
		return
	}
	e.TargetSessions = withSessions(e.TargetSessions, named)
}

// withSessions returns the list with those of more that it lacks, never the list's
// own array: published entries stay as they are.
func withSessions(list, more []string) []string {
	list = slices.Clone(list)
	for _, session := range more {
		if !slices.Contains(list, session) {
			list = append(list, session)
		}
	}
	return list
}

func (e inboundRecoveryEntry) lastCopy() postedCopy {
	p := recoveryIngestionProbe(config{}, e)
	return postedCopy{p.MessageTS, p.ThreadTS, p.PayloadSHA256}
}

type inboundRecoveryEntry struct {
	StallTold                 bool                   `json:"stall_told,omitempty"` // a stall mail spoke for this line (stallRun)
	LastHeldAnswerAt          time.Time              `json:"last_held_answer_at,omitempty,omitzero"`
	ReactionReceiptGeneration uint64                 `json:"reaction_receipt_generation,omitempty"`
	ReplayIncludeOlder        bool                   `json:"replay_include_older,omitempty"`
	ReplayRequestGeneration   uint64                 `json:"replay_request_generation,omitempty"`
	AliasOriginalSessionID    string                 `json:"alias_original_session_id,omitempty"`
	BusyReaction              bool                   `json:"busy_reaction,omitempty"`
	BusyBots                  string                 `json:"busy_bots,omitempty"` // busyAsked.bots
	LastVouchAt               time.Time              `json:"last_vouch_at,omitempty"`
	ReplayBlockedReason       string                 `json:"replay_blocked_reason,omitempty"`
	AcknowledgedAt            time.Time              `json:"acknowledged_at,omitempty"`
	LastAttemptAt             time.Time              `json:"last_attempt_at,omitempty"`
	PendingSince              time.Time              `json:"pending_since,omitempty"`
	UncertainSince            time.Time              `json:"uncertain_since,omitempty"`
	NextPollAt                time.Time              `json:"next_poll_at,omitempty"`
	RetryStep                 int                    `json:"retry_step,omitempty"`
	ManualRecovery            bool                   `json:"manual_recovery,omitempty"`
	TrustedFilePaths          []string               `json:"trusted_file_paths,omitempty"`
	Landed                    bool                   `json:"landed,omitempty"`
	Parts                     *recoveryParts         `json:"parts,omitempty"`
	LegacyUncertain           bool                   `json:"legacy_uncertain,omitempty"`
	Submission                *recoverySubmission    `json:"submission,omitempty"`
	Posted                    []postedCopy           `json:"posted_copies,omitempty"` // copies before Submission, for findPostedLine
	ComposerHold              *deliveryComposerHold  `json:"composer_hold,omitempty"`
	AliasSessionID            string                 `json:"alias_session_id,omitempty"`
	AliasHandle               string                 `json:"alias_handle,omitempty"`
	AliasBody                 string                 `json:"alias_body,omitempty"`
	CopySHA256                string                 `json:"copy_sha256,omitempty"` // of AliasBody, kept when the text goes (gp-r8qa5)
	RoomRetry                 bool                   `json:"room_retry,omitempty"`
	Inbound                   externalInboundMessage `json:"inbound"`
	Reaction                  bool                   `json:"reaction,omitempty"`
	Rendered                  bool                   `json:"rendered,omitempty"`
	OriginalReceiptID         string                 `json:"original_receipt_id,omitempty"`
	PendingReceiptID          string                 `json:"pending_receipt_id,omitempty"`
	PendingReceipt            bool                   `json:"pending_receipt,omitempty"`
	TargetSessions            []string               `json:"target_sessions,omitempty"`
	TargetsListed             bool                   `json:"targets_listed,omitempty"` // a finished answer of gc listed them all
	HeldAt                    time.Time              `json:"held_at"`
	NextAttemptAt             time.Time              `json:"next_attempt_at"`
	Attempts                  int                    `json:"attempts"`
	DeadLetteredAt            time.Time              `json:"dead_lettered_at,omitempty"`
	DeliveredAt               time.Time              `json:"delivered_at,omitempty"`
	CompletionPending         bool                   `json:"completion_pending,omitempty"`
	Retiring                  bool                   `json:"retiring,omitempty"`
	ReplayNotBefore           time.Time              `json:"replay_not_before,omitempty"`
	Reason                    string                 `json:"reason,omitempty"`
	Unanswered                bool                   `json:"unanswered,omitempty"` // gc did not take the last post
	QueuedHandoff             *recoveryQueuedHandoff `json:"queued_handoff,omitempty"`

	Conversations map[string]heldConversation `json:"conversations,omitempty"` // by target session
}

// recoveryQueuedHandoff is a live line gc queued for its session (gp-oq5a).
// gc said "do not resend" and delivers the line at the session's next safe
// boundary, so the hold loop never posts it again. The ingestion observer
// follows it, and its verdict ends the line. The line settles when every
// session proved it. It is retired, with the one dead letter and the one loss
// mail, when a session's observation window ends without proof.
//
// Open means a receipt poll or its journal write is still due. The hold
// bound ends network polls. A failed append retries the saved row locally.
// An open line does not settle after a quick answer: that one can have left
// sessions out, and only gc's conclusion names them all (gp-7n73c).
type recoveryQueuedHandoff struct {
	ReceiptID string   `json:"receipt_id"`
	Sessions  []string `json:"sessions"`
	Missed    []string `json:"missed,omitempty"`
	// gc's answer to the post named every session (deliveryReceipt.counted).
	Full bool `json:"full,omitempty"`
	// Older records default to the longer queue window.
	NoQueue      bool `json:"no_queue,omitempty"`
	PartialPaste bool `json:"partial_paste,omitempty"`
	// Unproven sessions that no journal row hands to the observer: targets of
	// a paste in progress, and those that gc's last word did not speak for.
	// Older snapshots carry only PartialPaste.
	Pasting []string `json:"pasting,omitempty"`
	// The sessions that gc's last word calls served, not only queued.
	Served []string `json:"served,omitempty"`
	// When it came.
	ServedAt time.Time `json:"served_at,omitempty,omitzero"`
	// When gc's last word came, after a quick answer, or the line was given up
	// without it. gc can work on a busy session for minutes, so the wait for
	// the proof starts here, for the hold loop and for the observer.
	EndedAt time.Time `json:"ended_at,omitempty,omitzero"`
	// The initial POST went straight to observation. This line never
	// belonged to a hold notice, even if another line in the room did.
	Initial bool `json:"initial,omitempty"`
	// A failed append is retried from this row, even after the last poll.
	PendingJournal *inboundJournalRecord `json:"pending_journal,omitempty"`
	Since          time.Time             `json:"since"`
	Proven         []string              `json:"proven,omitempty"`
	Unseen         string                `json:"unseen,omitempty"`
	Open           bool                  `json:"open,omitempty"`
	NextPollAt     time.Time             `json:"next_poll_at,omitempty"`
}

func (h *recoveryQueuedHandoff) observeReceipt(receipt deliveryReceipt, open bool) {
	// A queued direct retry may report only summary counts. Only
	// explicit room rows can establish that nobody was queued.
	h.NoQueue, h.PartialPaste, h.Pasting = len(receipt.members) > 0, false, nil
	for _, member := range receipt.members {
		if member.queued() {
			h.NoQueue = false
		}
		if open && member.roomState() == memberPasting && slices.Contains(h.Sessions, member.SessionID) && !receipt.coveredByAnotherSelector(member) {
			h.PartialPaste = true
			if !slices.Contains(h.Pasting, member.SessionID) {
				h.Pasting = append(h.Pasting, member.SessionID)
			}
		}
	}
}

func (h recoveryQueuedHandoff) window() time.Duration {
	if h.NoQueue {
		return ingestionWindow
	}
	return ingestionQueuedWindow
}

func (h recoveryQueuedHandoff) provenAll() bool {
	for _, s := range h.Sessions {
		if !slices.Contains(h.Proven, s) {
			return false
		}
	}
	return len(h.Sessions) > 0
}

// Keep published hand-offs immutable. A late proof can arrive after the
// hold loop has retired a room with more than one outstanding member.
func (h recoveryQueuedHandoff) withProof(session string) *recoveryQueuedHandoff {
	h.Proven = append(slices.Clone(h.Proven), session)
	if i := slices.Index(h.Pasting, session); i >= 0 {
		h.Pasting = slices.Delete(slices.Clone(h.Pasting), i, i+1)
		h.PartialPaste = len(h.Pasting) > 0
	}
	if h.Open && h.PendingJournal == nil && h.provenAll() {
		h.NextPollAt = time.Time{} // only gc's conclusion is missing
	}
	return &h
}

// conclude takes in gc's last word on the receipt. From here on the line is
// for every session that the conclusion names. Without a conclusion, or with a
// row that names nobody, the sessions known of the channel stand in. It returns
// the sessions that need a copy of their own. A session that gc does not speak
// for gets none: the observer looks for the line there, and the loss is
// reported when it does not find it.
func (h *recoveryQueuedHandoff) conclude(receipt deliveryReceipt, known []string, now time.Time) (missed []string) {
	sessions, noQueue := slices.Clone(h.Proven), true
	var unsure []string
	complete := len(receipt.members) > 0
	for _, m := range receipt.members {
		noQueue = noQueue && !m.queued()
		complete = complete && m.SessionID != ""
		if m.SessionID == "" || slices.Contains(sessions, m.SessionID) || slices.Contains(missed, m.SessionID) {
			continue // proven, or its other selector was read already
		}
		switch receipt.roomStateFor(m.SessionID) {
		case memberMissed, memberPasting:
			missed = append(missed, m.SessionID)
			continue
		case memberUnknown:
			unsure = append(unsure, m.SessionID)
		}
		sessions = append(sessions, m.SessionID)
	}
	if !complete {
		noQueue = h.NoQueue
		for _, id := range slices.Concat(h.Sessions, known) {
			if slices.Contains(sessions, id) || slices.Contains(missed, id) {
				continue
			}
			if !slices.Contains(h.Sessions, id) || slices.Contains(h.Pasting, id) {
				unsure = append(unsure, id)
			}
			sessions = append(sessions, id)
		}
	}
	if len(sessions) == 0 {
		// Nobody has the whole line, and gc does not allow a second copy for the
		// room. Each session has to show it, or the alarm comes.
		sessions, unsure, missed = slices.Clone(missed), missed, nil
	}
	if !h.Full {
		h.EndedAt = now
	}
	sort.Strings(sessions)
	h.PartialPaste = len(unsure) > 0 || !complete && h.PartialPaste
	h.Sessions, h.Pasting, h.NoQueue = sessions, unsure, noQueue
	if complete {
		h.Missed = missed
	} else {
		h.Missed = slices.Concat(h.Missed, missed)
	}
	return missed
}

// backstop is when the hold loop stops waiting for the observer's verdict. A
// delivered sibling gets its normal observation deadline. Its proof must not cut
// short the wait for a session that gc did not conclude.
func (h recoveryQueuedHandoff) backstop() time.Time {
	since, window := h.Since, h.window()
	if h.EndedAt.After(since) {
		since = h.EndedAt
	}
	if h.PartialPaste {
		window = ingestionQueuedWindow
	}
	return since.Add(window + queuedHandoffGrace)
}

// provenWithoutGC reports a line that needs no conclusion of gc any more: the
// sessions that gc's answer named have it, and there are no others. That holds
// for a copy that went to one session, and for an answer that named them all.
func (e inboundRecoveryEntry) provenWithoutGC() bool {
	return (e.RoomRetry || e.QueuedHandoff.Full) && e.QueuedHandoff.provenAll()
}

// handoffDecided reports a hand-off whose receipt has nothing more to tell. A
// delivered sibling's unseen alert belongs to the observer. It cannot end
// receipt polls for a paste still in progress.
func (e inboundRecoveryEntry) handoffDecided() bool {
	h := e.QueuedHandoff
	return e.provenWithoutGC() || h.Unseen != "" && (!h.NoQueue || !h.PartialPaste)
}

// The observer decides at ingestionWindowFor's end. This grace only bounds a
// line the observer never answers for (stuck, or a verdict lost in a crash):
// the hold loop then reads the journal itself, and a line without a proof
// there raises the loss mail.
const queuedHandoffGrace = 10 * time.Minute

const (
	// Older adapters ignore queued_handoff. Keep their inactive() guard
	// until a failed poll returns the line to recovery or proof settles it.
	queuedReplayGuard     = "gc queued this line for its session; do not resend"
	roomMemberBoundReason = "room member delivery unconfirmed at the hold bound"
	queuedUnseenReason    = "verify by hand: gc queued it and its session showed no proof of ingestion"
	queuedNoVerdictReason = "verify by hand: gc queued it and the ingestion observer gave no verdict"
	roomUnseenReason      = "verify by hand: delivered room copy showed no proof of ingestion"
	roomNoVerdictReason   = "verify by hand: the ingestion observer gave no verdict for the delivered room copy"
	roomPasteReason       = "verify by hand: a partial paste to a room member never received a concluding receipt"
	roomUntoldReason      = "verify by hand: gc never said what became of a room member's copy, and its session showed no proof of ingestion"
)

type inboundHoldNotice struct {
	Reports       []holdNoticeReport `json:"pending_reports,omitempty"`
	Edits         []holdNoticeEdit   `json:"pending_edits,omitempty"`
	MessageTS     string             `json:"message_ts,omitempty"`
	HoldQueued    bool               `json:"hold_queued,omitempty"`
	StallTold     bool               `json:"stall_told,omitempty"` // no hold report went out, because a stall mail spoke for every line held then
	InternalOnly  bool               `json:"internal_only,omitempty"`
	NextAttemptAt time.Time          `json:"next_attempt_at,omitempty"`
	Failures      int                `json:"failures,omitempty"`
	LastError     string             `json:"last_error,omitempty"`
	LoggedErrors  []string           `json:"logged_errors,omitempty"`
	Ended         bool               `json:"ended,omitempty"`
	PreviousTS    []string           `json:"previous_ts,omitempty"`
	TS            string             `json:"ts"`
	ThreadTS      string             `json:"thread_ts"`
	Since         time.Time          `json:"since"`
	Resolved      bool               `json:"resolved,omitempty"`
}

type holdNoticeReport struct {
	MailOnly      bool      `json:"mail_only,omitempty"`
	Since         time.Time `json:"since"`
	ThreadTS      string    `json:"thread_ts"`
	MessageTS     string    `json:"message_ts"`
	Phase         string    `json:"phase"`
	Text          string    `json:"text"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	Failures      int       `json:"failures,omitempty"`
}

type holdNoticeEdit struct {
	TS            string    `json:"ts"`
	ThreadTS      string    `json:"thread_ts"`
	Text          string    `json:"text"`
	Deadline      time.Time `json:"deadline"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	Failures      int       `json:"failures,omitempty"`
	LoggedErrors  []string  `json:"logged_errors,omitempty"`
}

type recoveryParts struct {
	Body         string            `json:"body,omitempty"`
	Files        string            `json:"files,omitempty"`
	Preamble     string            `json:"preamble,omitempty"`
	ThreadAnchor string            `json:"thread_anchor,omitempty"`
	PreambleLean string            `json:"preamble_lean,omitempty"`
	BotQuotes    bool              `json:"bot_quotes,omitempty"`
	Windows      []injectionWindow `json:"windows,omitempty"`
}

func captureRecoveryParts(p pendingChannelInbound) *recoveryParts {
	if !p.hasReminderParts() && p.threadAnchor == "" && len(p.inbound.injectionWindows) == 0 {
		return nil
	}
	clean := func(s string) string { return redactAttachmentText(s, p.inbound) }
	return &recoveryParts{Body: clean(p.body), Files: clean(p.files), Preamble: clean(p.preamble), ThreadAnchor: clean(p.threadAnchor), PreambleLean: clean(p.preambleLean), BotQuotes: p.botQuotes, Windows: p.inbound.injectionWindows}
}

func (e inboundRecoveryEntry) pending() pendingChannelInbound {
	p := pendingChannelInbound{inbound: e.Inbound, reaction: e.Reaction}
	p.inbound.trustedFilePaths = e.TrustedFilePaths
	if e.Parts != nil {
		p.body, p.files, p.preamble, p.threadAnchor = e.Parts.Body, e.Parts.Files, e.Parts.Preamble, e.Parts.ThreadAnchor
		p.preambleLean, p.botQuotes, p.inbound.injectionWindows = e.Parts.PreambleLean, e.Parts.BotQuotes, e.Parts.Windows
	}
	return p
}

func compactRecoveryEntry(e inboundRecoveryEntry) inboundRecoveryEntry {
	if e.DeliveredAt.IsZero() || e.CompletionPending {
		return e
	}
	// Keep durable message-ID dedup and notice timestamps, release payloads.
	e.Inbound = externalInboundMessage{ProviderMessageID: e.Inbound.ProviderMessageID, Conversation: e.Inbound.Conversation, ReplyToMessageID: e.Inbound.ReplyToMessageID}
	e.Submission, e.Posted, e.Parts, e.ComposerHold = nil, nil, nil, nil
	e.TrustedFilePaths = nil
	e.AliasBody = ""
	e.PendingReceiptID, e.PendingReceipt = "", false
	e.UncertainSince = time.Time{}
	e.ReplayBlockedReason = ""
	return e
}

type inboundRecoveryState struct {
	Entries      map[string]inboundRecoveryEntry `json:"entries"`
	Notices      map[string]inboundHoldNotice    `json:"notices"`
	HandoffCarry map[string]inboundHandoffCarry  `json:"handoff_carry,omitempty"`
	Deleted      map[string]time.Time            `json:"deleted,omitempty"` // when a message was, by channel and number (deletionKept)
}

type inboundRecovery struct {
	coalescer          *inboundCoalescer
	busyMarks          *busyReactionRegistry
	mu, runMu, ackMu   sync.Mutex
	retireMu           sync.Mutex // see retire; taken before mu, never inside it
	state              inboundRecoveryState
	path               string
	deadDir            string
	deadLetterAlerts   *deadLetterAlerts
	ceiling            time.Duration
	bound              time.Duration
	replayMaxAge       time.Duration
	gated              bool
	now                func() time.Time
	send               func(inboundRecoveryEntry) (deliveryReceipt, error)
	renderRoom         func(externalInboundMessage) string
	poll               receiptPollFunc
	verifyProof        func(context.Context, inboundRecoveryEntry) *ingestionEvidence
	onConcludedHandoff func(inboundRecoveryEntry, deliveryReceipt)
	notice             func(channel, thread, ts, text string) (string, error)
	noticeRooms        []string
	recordNotice       func(channel string, report holdNoticeReport) error
	journal            func(inboundRecoveryEntry, deliveryReceipt) (inboundJournalRecord, error)
	reappend           func(inboundJournalRecord) error
	finished           func(inboundRecoveryEntry)
	resolveAlias       func(string) (string, bool)
	forgetAliasRoute   func(inboundRecoveryEntry)
	counted            map[string]bool
	missesPending      uint64
	dirty              bool
	stopping           func() bool
	// One worker owns retries and redrives. Success observations only enqueue
	// session IDs; they never acquire a channel lock inside a delivery callback.
	wake            chan struct{}
	sessions        map[string]bool
	manual          map[string]bool
	queuedReactions map[string]bool
	busyRemovals    map[string]chan struct{}
	// followQueued says the ingestion observer runs, so a line gc queued
	// can be handed to it (gp-oq5a). readQueued reads the journal's proven
	// sessions by receipt; queuedRead marks the hand-offs read once.
	followQueued bool
	readQueued   func() (queuedProofIndex, error)
	queuedRead   map[string]bool
	// The sessions of a channel, whether they all answered a line in Slack, and
	// the look for a line that gc never vouched for; see loss_mail.go.
	knownSessions func(channel string) []string
	answered      func(msg externalInboundMessage, sessions []string) bool
	findPosted    func(inboundRecoveryEntry) *ingestionEvidence
}

func newInboundRecovery(path, deadDir string) (*inboundRecovery, error) {
	r := &inboundRecovery{path: path, deadDir: deadDir, ceiling: 15 * time.Minute,
		bound: 30 * time.Minute, replayMaxAge: 24 * time.Hour, gated: true, now: time.Now, wake: make(chan struct{}, 1),
		counted: map[string]bool{}, queuedReactions: map[string]bool{}, queuedRead: map[string]bool{},
		sessions: map[string]bool{}, manual: map[string]bool{},
		state: inboundRecoveryState{Entries: map[string]inboundRecoveryEntry{}, Notices: map[string]inboundHoldNotice{}, HandoffCarry: map[string]inboundHandoffCarry{}}}
	if path != "" {
		created, err := missingAncestors(filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		for _, dir := range created {
			if err := syncDir(dir); err != nil {
				return nil, err
			}
		}
		loaded, err := readRecoveryState(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("inbound HOLD: LOSS unreadable state %s: %v; recovering from history only", path, err)
		}
		if loaded != nil {
			if loaded.Entries == nil || loaded.Notices == nil {
				log.Printf("inbound HOLD: LOSS invalid state %s; recovering from history only", path)
			} else {
				r.state = *loaded
				if r.state.HandoffCarry == nil {
					r.state.HandoffCarry = map[string]inboundHandoffCarry{}
				}
			}
			for key, e := range r.state.Entries {
				if e.RetryStep == 0 {
					e.RetryStep = e.Attempts
				}
				// Upgrade handoffs saved before rollback protection existed.
				if e.observingQueue() && e.ReplayBlockedReason == "" {
					e.ReplayBlockedReason = queuedReplayGuard
					r.dirty = true
				}
				r.state.Entries[key] = compactRecoveryEntry(e)
			}
		}
	}
	return r, nil
}

func recoveryKey(msg externalInboundMessage) string {
	return originKey(msg.Conversation.ConversationID, msg.ProviderMessageID)
}

func readRecoveryState(path string) (*inboundRecoveryState, error) {
	f, err := openBeneathFlags(filepath.Dir(path), filepath.Base(path), unix.O_NONBLOCK)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("inbound recovery state is not a regular file")
	}
	var state inboundRecoveryState
	decoder := json.NewDecoder(f)
	if err := decoder.Decode(&state); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing data in inbound recovery state")
	}
	return &state, nil
}

func receiptSessions(receipt deliveryReceipt) []string {
	seen := map[string]bool{}
	for _, m := range receipt.members {
		if m.SessionID != "" {
			seen[m.SessionID] = true
		}
	}
	if receipt.targetSessionID != "" {
		seen[receipt.targetSessionID] = true
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (r *inboundRecovery) saveLocked() error {
	if r.path == "" {
		return nil
	}
	data, err := json.Marshal(r.state)
	if err != nil {
		return err
	}
	err = companyWriteFileAtomic(r.path, data)
	r.dirty = err != nil
	return err
}

func (r *inboundRecovery) known(channel, ts string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.state.Entries[originKey(channel, ts)]
	return ok
}

// gaveTo reports that the hold loop took a room's line over and owes the session
// with one of these names nothing more: gc's last word is that it was served, by
// the room's post or by a copy of its own, or the line has ended. sent is when
// that copy went out, word when the last word on it came.
func (r *inboundRecovery) gaveTo(channel, ts string, names []string) (given bool, sent, word time.Time) {
	if r == nil {
		return false, sent, word
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := originKey(channel, ts)
	e, ok := r.state.Entries[key]
	for _, name := range names {
		if own, exists := r.state.Entries[key+"|alias:"+name]; exists {
			e, ok = own, true
		}
	}
	if sent, word = e.LastAttemptAt, e.DeliveredAt; sent.IsZero() {
		sent = e.HeldAt
	}
	h := e.QueuedHandoff
	served := h != nil && slices.ContainsFunc(names, func(name string) bool { return slices.Contains(h.Served, name) })
	if served {
		word = h.ServedAt
	}
	return ok && (served || !e.DeliveredAt.IsZero()), sent, word
}

// copiesFor returns the text digests of the hold loop's own copies of a line for
// the session with one of these names.
func (r *inboundRecovery) copiesFor(channel, ts string, names []string) (copies []string) {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		if own := r.state.Entries[originKey(channel, ts)+"|alias:"+name]; own.CopySHA256 != "" {
			copies = append(copies, own.CopySHA256)
		}
	}
	return copies
}

// holdReplay takes over the direct replay of the ledger of acknowledged delivery,
// for the time after gc's first answer to it: as a room retry for that session, of
// which one copy is out. A copy that arrived before makes room for it. A loss does
// not: it stays on the list until the session has read the replay.
func (r *inboundRecovery) holdReplay(msg externalInboundMessage, session, body string, receipt deliveryReceipt) error {
	key := recoveryKey(msg) + "|alias:" + session
	r.mu.Lock()
	if cur := r.state.Entries[key]; !cur.CompletionPending && !cur.DeliveredAt.IsZero() {
		delete(r.state.Entries, key)
		delete(r.queuedRead, key)
	}
	r.mu.Unlock()
	return r.holdEntry(inboundRecoveryEntry{Inbound: redactInboundMessage(msg), RoomRetry: true, AliasSessionID: session, AliasBody: body, CopySHA256: lineDigest(body), Attempts: 1, LastAttemptAt: r.now()}, receipt)
}

// A queued reaction retains admission dedup while its one side-buffer copy
// is allowed to deliver. A pending or completed recovery entry blocks sends.
func (r *inboundRecovery) deliveryBlocked(channel, ts string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := originKey(channel, ts)
	e, ok := r.state.Entries[key]
	return ok && (e.inactive() || !r.queuedReactions[key])
}

func (r *inboundRecovery) busyDeferred(channel, ts, aliasSession string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.state.Entries {
		if e.Inbound.Conversation.ConversationID != channel || e.Inbound.ProviderMessageID != ts || !e.DeliveredAt.IsZero() {
			continue
		}
		if (aliasSession == "" && e.AliasSessionID == "") ||
			(aliasSession != "" && (aliasSession == e.AliasSessionID || aliasSession == e.AliasOriginalSessionID)) {
			return true
		}
	}
	return false
}

func (r *inboundRecovery) isNotice(channel, ts string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.state.Notices[channel]
	return ts != "" && (n.TS == ts || slices.Contains(n.PreviousTS, ts))
}

// A nil error confirms durability. On write failure recovery still owns the
// payload AND receipt in memory, and tick retries persistence independently.
func (r *inboundRecovery) hold(p pendingChannelInbound, receipt deliveryReceipt, rendered bool, busy ...bool) error {
	if err := r.holdEntry(inboundRecoveryEntry{Inbound: redactInboundMessage(p.inbound), Parts: captureRecoveryParts(p), Reaction: p.reaction, Rendered: rendered, BusyReaction: len(busy) > 0 && busy[0], StallTold: p.stall.toldOperator()}, receipt); err != nil {
		return err
	}
	if p.reaction {
		key := recoveryKey(p.inbound)
		r.mu.Lock()
		e := r.state.Entries[key]
		r.mu.Unlock()
		if receipt.verdict(r.gated) != receiptHeld && !receipt.landedUnconfirmed() && r.coalescer != nil {
			// charge retains the channel delivery lock through this handoff.
			return r.queueReaction(key, e)
		}
		if e.CompletionPending {
			if err := r.writeDead(e, e.DeliveredAt); err != nil {
				return err
			}
			r.historyWritten(key, e)
		}
	}
	return nil
}

func (r *inboundRecovery) holdAlias(msg externalInboundMessage, session, handle, body string, receipt deliveryReceipt, busy ...bool) error {
	return r.holdEntry(inboundRecoveryEntry{Inbound: redactInboundMessage(msg), AliasSessionID: session, AliasHandle: handle, AliasBody: body, BusyReaction: len(busy) > 0 && busy[0]}, receipt)
}

func (r *inboundRecovery) knownAlias(msg externalInboundMessage, session string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.state.Entries[recoveryKey(msg)+"|alias:"+session]
	if !ok {
		for _, e := range r.state.Entries {
			if e.AliasSessionID == session && recoveryKey(e.Inbound) == recoveryKey(msg) {
				return true
			}
		}
	}
	return ok
}

// Unvouched riders belong to the submitted envelope too. Even on a write
// failure they stay owned in memory, outside the volatile peer FIFO.
func (r *inboundRecovery) holdPendingPeers(items []peerContextItem, receipt deliveryReceipt) []peerContextItem {
	for _, item := range items {
		if err := r.hold(pendingChannelInbound{inbound: item.inbound, body: item.Text, files: item.Files}, receipt, false); err != nil {
			log.Printf("peer rider HOLD retained in memory; persistence retry needed: %v", err)
		}
	}
	return nil
}

func (r *inboundRecovery) holdEntry(e inboundRecoveryEntry, receipt deliveryReceipt) error {
	// Admission and message_deleted use c.mu -> r.mu. A deletion that raced
	// the HTTP send must reach the persisted retry envelope, even if there
	// was no recovery entry when the deletion event arrived.
	if c := r.coalescer; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !e.Reaction && c.isDeletedLocked(e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, time.Now()) {
			p := e.pending()
			applyDeletion(&p)
			e.Inbound, e.Parts = p.inbound, captureRecoveryParts(p)
			if e.AliasBody != "" {
				e.AliasBody = deletedBySenderNotice
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := recoveryKey(e.Inbound)
	if e.AliasSessionID != "" {
		key += "|alias:" + e.AliasSessionID
	}
	if cur, ok := r.state.Entries[key]; ok {
		if cur.inactive() {
			delete(r.queuedReactions, key)
			return r.saveLocked()
		}
		if !e.Reaction || !r.queuedReactions[key] {
			return r.saveLocked()
		}
		// A queued reaction acquired a new receipt. Keep its
		// original history identity while returning ownership to polling.
		e.HeldAt, e.DeadLetteredAt = cur.HeldAt, cur.DeadLetteredAt
		e.OriginalReceiptID, e.Attempts = cur.OriginalReceiptID, cur.Attempts
		e.ReactionReceiptGeneration = cur.ReactionReceiptGeneration + 1
		e.CompletionPending = !e.DeadLetteredAt.IsZero()
		delete(r.queuedReactions, key)
	}
	if e.BusyReaction && r.busyMarks != nil {
		// A reply may already have taken the initial mark while the POST
		// was in flight. Serialize this check with reply cleanup below.
		ts, pending := r.busyMarks.pending(e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID)
		e.BusyReaction = pending && ts == e.Inbound.ProviderMessageID
		asked, _, _ := r.busyMarks.answeredBy(e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID)
		e.BusyBots = asked.bots
	}
	now := r.now()
	if e.OriginalReceiptID == "" {
		e.OriginalReceiptID = receipt.id
	}
	e.heard(receipt, receiptStatusPositive(receipt.status) || receiptStatusNegative(receipt.status))
	e.Unanswered = !receipt.present && receipt.postStatus == 0
	if receipt.heldAnswer(r.gated, nil) {
		e.LastHeldAnswerAt = now
	}
	e.Submission, e.ComposerHold = receipt.submission, receipt.composerHold()
	if e.Unanswered && e.Submission != nil {
		// gc can still have delivered it, so the look knows it. A receipt
		// that comes later speaks of another copy.
		e.Posted, e.Submission = []postedCopy{e.lastCopy()}, nil
	}
	e.TrustedFilePaths = append([]string(nil), e.Inbound.trustedFilePaths...)
	e.Landed = receipt.landedUnconfirmed()
	if e.HeldAt.IsZero() {
		e.HeldAt = now
	}
	e.NextAttemptAt = now.Add(r.retryDelay(0, receipt, nil))
	if deadline := e.HeldAt.Add(r.bound); e.NextAttemptAt.After(deadline) {
		e.NextAttemptAt = deadline
	}
	if h := r.queuedHandoffFor(e, receipt, now, true); h != nil {
		h.Initial = true
		e.QueuedHandoff, e.NextAttemptAt = h, time.Time{}
		e.ReplayBlockedReason = queuedReplayGuard
		r.holdRoomMembersLocked(e, h.Missed)
	} else if receipt.verdict(r.gated) == receiptHeld {
		e.PendingReceiptID = receipt.id
		e.PendingReceipt = true
		e.PendingSince, e.NextPollAt = now, now.Add(activeReceiptInterval)
	}
	r.state.Entries[key] = e
	r.noteMissedLocked(e)
	if err := r.saveLocked(); err != nil {
		r.dirty = true
		return err
	}
	if e.QueuedHandoff != nil {
		logQueuedHandoff(e)
		return nil
	}
	log.Printf("inbound HOLD: chan=%s ts=%s receipt=%s retry_in=%s bound=%s", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(receipt.id), e.NextAttemptAt.Sub(now), r.bound)
	return nil
}

// queuedHandoffFor returns the hand-off for a live line gc answered with its
// queue (gp-oq5a), or nil when the line stays on the hold loop's own path.
// That path keeps every other answer, a dead letter's redrive, ordinary
// aliases, reactions, and ordinary queues when no observer runs. A split room still
// needs the guard and the backstop even with the observer disabled.
func (r *inboundRecovery) queuedHandoffFor(e inboundRecoveryEntry, receipt deliveryReceipt, now time.Time, open bool) *recoveryQueuedHandoff {
	if e.QueuedHandoff != nil || !e.DeadLetteredAt.IsZero() || (e.AliasSessionID != "" && !e.RoomRetry) || e.Reaction {
		return nil
	}
	observed, missed := e.handoffMembers(receipt, r.gated, open)
	if len(observed) == 0 || (!r.followQueued && !e.RoomRetry && len(missed) == 0) {
		return nil
	}
	h := &recoveryQueuedHandoff{ReceiptID: receipt.id, Since: now, Open: open, Sessions: observed, Missed: missed, Served: e.servedBy(receipt), ServedAt: now, Full: receipt.counted()}
	h.observeReceipt(e.rowsOf(receipt), open)
	if open {
		h.NextPollAt = now.Add(activeReceiptInterval)
	}
	return h
}

// rowsOf is an answer of gc without the rows that a retry for one session does not go by.
func (e inboundRecoveryEntry) rowsOf(receipt deliveryReceipt) deliveryReceipt {
	if e.RoomRetry && len(receipt.members) > 0 {
		return receipt.forSession(e.AliasSessionID)
	}
	return receipt
}

// servedBy reads gc's word on a copy for one session also when it has no rows.
func (e inboundRecoveryEntry) servedBy(receipt deliveryReceipt) []string {
	if e.RoomRetry {
		receipt = receipt.forSession(e.AliasSessionID)
	}
	return receipt.servedSessions()
}

func (e inboundRecoveryEntry) handoffMembers(receipt deliveryReceipt, gated, open bool) ([]string, []string) {
	if !e.RoomRetry {
		return receipt.handoffMembers(gated, open)
	}
	// A direct response can only vouch for the addressed session. Never
	// turn extra rows on that response into a new round of member sends.
	observed, _, _ := receipt.forSession(e.AliasSessionID).queuedMembers(gated)
	if slices.Contains(observed, e.AliasSessionID) {
		return []string{e.AliasSessionID}, nil
	}
	return nil, nil
}

// Use the durable direct-send path for a missing copy. Its key is shared
// with any existing direct delivery to that same session. A repeated poll,
// a restart or a second owner of a batch cannot arm the same retry twice.
// The caller saves these entries together with the room's no-replay guard.
func (r *inboundRecovery) holdRoomMembersLocked(e inboundRecoveryEntry, missed []string) {
	for _, id := range missed {
		key := recoveryKey(e.Inbound) + "|alias:" + id
		if _, exists := r.state.Entries[key]; exists {
			continue
		}
		msg := e.Inbound
		msg.trustedFilePaths = e.TrustedFilePaths
		var body string
		if r.renderRoom != nil {
			body = r.renderRoom(msg)
		} else {
			body = formatRoomReminder(config{}, msg, "room")
		}
		child := inboundRecoveryEntry{
			Inbound: msg, TrustedFilePaths: e.TrustedFilePaths, RoomRetry: true,
			AliasSessionID: id, AliasBody: body, CopySHA256: lineDigest(body), TargetSessions: []string{id},
			OriginalReceiptID: e.OriginalReceiptID, HeldAt: e.HeldAt, NextAttemptAt: r.now(), StallTold: e.StallTold,
		}
		if e.Parts != nil { // what its text quotes
			child.Parts = &recoveryParts{Windows: e.Parts.Windows}
		}
		if e.PendingReceiptID != "" {
			child.PendingReceipt, child.PendingReceiptID = true, e.PendingReceiptID
			child.PendingSince, child.NextPollAt = e.HeldAt, e.HeldAt.Add(activeReceiptInterval)
		}
		if r.holdBoundReached(child, child.NextAttemptAt) {
			// The final poll may identify a miss, but cannot authorize
			// another send after the original hold deadline.
			child.Retiring = true
			child.Reason = roomMemberBoundReason
		}
		r.state.Entries[key] = child
		r.noteMissedLocked(child)
	}
}

func logQueuedHandoff(e inboundRecoveryEntry) {
	log.Printf("inbound HOLD: chan=%s ts=%s receipt=%s handed to the ingestion observer for up to %s (do not resend)",
		e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(e.QueuedHandoff.ReceiptID), e.QueuedHandoff.window())
}

// handOffQueued turns a held entry whose receipt gc concluded with its queue
// into a hand-off: no more polls, no POST, no dead letter yet.
func (r *inboundRecovery) handOffQueued(key string, e inboundRecoveryEntry, h *recoveryQueuedHandoff) {
	e.QueuedHandoff = h
	e.ReplayBlockedReason = queuedReplayGuard
	e.PendingReceipt, e.PendingReceiptID, e.LegacyUncertain = false, "", false
	e.NextPollAt, e.NextAttemptAt = time.Time{}, time.Time{}
	if e.OriginalReceiptID == "" {
		e.OriginalReceiptID = h.ReceiptID
	}
	r.put(key, e)
	logQueuedHandoff(e)
}

// pollOpenHandoffs polls the receipts of queued hand-offs gc has not yet
// concluded (gp-idat). A POST's pending answer with nothing landed is gc's
// first word, not its last: it can still conclude failed, and on main the
// hold loop's poll learns that and retries the line at once. A concluded
// failure gives the line back to the hold loop's own path, due now, so this
// pass's main loop reads the same poll result and retries it as main does.
// That is only while no session has a verdict: a line its session showed is
// never posted again, and an unseen one is already raising its alarm. Any
// other conclusion leaves the line with the observer, for all the sessions it
// names, and its polls end. The proof of the named sessions does not end them:
// it makes the next poll due at once.
func (r *inboundRecovery) pollOpenHandoffs(polls map[string]recoveryPollResult) {
	readProofs := sync.OnceValues(r.readQueued)
	r.mu.Lock()
	now := r.now()
	var keys []string
	for key, e := range r.state.Entries {
		h := e.QueuedHandoff
		if h == nil {
			continue
		}
		// Settlement ends network polls, never a saved local append.
		due := !now.Before(h.NextPollAt)
		if h.PendingJournal != nil && due ||
			h.PendingJournal == nil && e.observingQueue() && h.Open && r.poll != nil && (due || r.holdBoundReached(e, now)) {
			keys = append(keys, key)
		}
	}
	r.mu.Unlock()
	sort.Strings(keys)
	// One append per batch per pass. A nil value means the append succeeded.
	journaled := map[string]*inboundJournalRecord{}
	for _, key := range keys {
		if r.stopping != nil && r.stopping() {
			return
		}
		r.mu.Lock()
		snapshot := r.state.Entries[key]
		first := !r.queuedRead[key]
		r.mu.Unlock()
		h := snapshot.QueuedHandoff
		if h == nil || (h.PendingJournal == nil && (!snapshot.observingQueue() || !h.Open || r.poll == nil)) {
			continue
		}
		// A crash can leave a completed paste in the journal alone. The
		// first concluded lookup can immediately arm a direct retry, so
		// restore that proof before polling. On read failure allow one
		// extra poll interval, then let gc's answer drive recovery. Use
		// the saved hand-off time so restarts cannot extend the wait.
		if first && h.PartialPaste && h.PendingJournal == nil && r.readQueued != nil {
			if !r.restoreQueuedProofs(key, snapshot, readProofs) &&
				now.Before(h.Since.Add(2*activeReceiptInterval)) && !r.holdBoundReached(snapshot, now) {
				continue
			}
			r.mu.Lock()
			snapshot = r.state.Entries[key]
			r.mu.Unlock()
			h = snapshot.QueuedHandoff
			if !snapshot.observingQueue() || !h.Open {
				continue
			}
		}
		decided := snapshot.handoffDecided()
		var result recoveryPollResult
		if !decided && h.PendingJournal == nil {
			result = r.pollOnce(polls, h.ReceiptID)
		}
		concluded := result.err == nil && result.state == receiptPollConcluded
		observed, missed := snapshot.handoffMembers(result.receipt, r.gated, false)
		failed := concluded && result.receipt.verdict(r.gated) == receiptUnconfirmed && len(missed) == 0 &&
			len(h.Proven) == 0 && len(h.Missed) == 0
		if concluded && !failed && r.onConcludedHandoff != nil {
			// gc's quick answer had not named every session that got the line.
			unproven := result.receipt
			if snapshot.RoomRetry {
				unproven = unproven.forSession(snapshot.AliasSessionID)
			}
			unproven.members = slices.DeleteFunc(slices.Clone(unproven.members), func(m deliveryReceiptMember) bool { return slices.Contains(h.Proven, m.SessionID) })
			if len(unproven.members) > 0 {
				r.onConcludedHandoff(snapshot, unproven)
			}
		}
		pending, tried := journaled[h.ReceiptID]
		if !tried && h.PendingJournal != nil {
			pending = h.PendingJournal
			if r.reappend != nil {
				if err := r.reappend(*pending); err == nil {
					pending = nil
				} else {
					log.Printf("inbound HOLD journal retry: %v", err)
				}
			}
			journaled[h.ReceiptID] = pending
		} else if !tried && concluded && !failed && r.journal != nil {
			// Journal before closing. A failed delivery that goes back to
			// the normal retry path is journaled by that path's own poll.
			if row, err := r.journal(snapshot, result.receipt); err != nil {
				pending = &row
			}
			journaled[h.ReceiptID] = pending
		}
		r.mu.Lock()
		e, exists := r.state.Entries[key]
		if !exists || e.QueuedHandoff == nil || e.QueuedHandoff.ReceiptID != h.ReceiptID ||
			e.QueuedHandoff.PendingJournal != h.PendingJournal ||
			(h.PendingJournal == nil && (!e.observingQueue() || !e.QueuedHandoff.Open)) {
			r.mu.Unlock()
			continue
		}
		next := *e.QueuedHandoff
		decided = decided || e.handoffDecided()
		// Without a conclusion the last word is the end of the polls, or that gc
		// has no record of the receipt any more, as after a restart in the middle
		// of the delivery. The second one counts once the named sessions have the
		// line: until then the polls go on, for a gc that is still starting.
		over := concluded || decided || r.holdBoundReached(e, r.now()) ||
			result.err == nil && result.state == receiptPollUnknown && next.provenAll()
		if concluded {
			next.Served, next.ServedAt = e.servedBy(result.receipt), r.now()
		}
		switch {
		case failed || h.PendingJournal != nil || !r.gated:
		case e.RoomRetry:
			if concluded && len(observed) > 0 {
				next.Sessions, next.Missed = observed, nil
				next.observeReceipt(e.rowsOf(result.receipt), false)
			}
		case over:
			// A delayed lookup repeats the original partial byte count.
			// Never retry a copy the session has since shown in full.
			missed := r.lastWord(&e, &next, result.receipt)
			r.holdRoomMembersLocked(e, missed)
		}
		next.PendingJournal = pending
		switch {
		case failed && (decided || len(next.Proven) > 0):
			// A verdict overtook this poll. The next pass reads the same
			// answer with it.
			next.NextPollAt = r.now()
			e.QueuedHandoff = &next
		case failed:
			e.QueuedHandoff = nil
			e.ReplayBlockedReason = ""
			delete(r.queuedRead, key)
			e.PendingReceipt, e.PendingReceiptID = true, next.ReceiptID
			e.PendingSince, e.NextPollAt, e.NextAttemptAt = next.Since, now, now
		case pending == nil && (over || h.PendingJournal != nil):
			next.Open, next.NextPollAt = false, time.Time{}
			e.QueuedHandoff = &next
		case pending != nil && !e.observingQueue():
			// Only the local journal remains. Keep retrying without a
			// log and full state save on every five-second recovery tick.
			next.NextPollAt = r.now().Add(time.Minute)
			e.QueuedHandoff = &next
		default:
			next.NextPollAt = r.now().Add(activeReceiptInterval)
			e.QueuedHandoff = &next
		}
		r.state.Entries[key] = e
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound HOLD persist of a queued receipt's poll: %v", err)
		}
		r.mu.Unlock()
		if e.QueuedHandoff == nil {
			log.Printf("inbound HOLD: chan=%s ts=%s receipt=%s gc concluded its queued line failed; retrying it as a held line", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(next.ReceiptID))
		}
	}
}

// lastWord makes the line e one for every session of its channel: those that
// gc's last word names, or without one those known of the channel (conclude).
// It returns the sessions that need a copy of their own.
func (r *inboundRecovery) lastWord(e *inboundRecoveryEntry, h *recoveryQueuedHandoff, receipt deliveryReceipt) []string {
	var known []string
	if !h.Full && r.knownSessions != nil {
		known = r.knownSessions(e.Inbound.Conversation.ConversationID)
	}
	missed := h.conclude(receipt, known, r.now())
	e.TargetSessions = slices.Concat(h.Sessions, h.Missed)
	sort.Strings(e.TargetSessions)
	return missed
}

// queuedHeld names the Slack messages behind receiptID that the hold loop
// holds as queued hand-offs, live or already retired, each by its
// recoveryKey (channel and ts). Membership requests a verdict. The value
// is true when a queued copy makes the hold loop own the alarm or
// the backstop already retired the line with a loss alarm. The window runs from
// the post, or after a quick answer from ended, gc's last word.
func (r *inboundRecovery) queuedHeld(receiptID string) (held map[string]bool, window time.Duration, ended time.Time) {
	if r == nil || receiptID == "" {
		return nil, 0, time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.state.Entries {
		if e.QueuedHandoff != nil && e.QueuedHandoff.ReceiptID == receiptID {
			window = max(window, e.QueuedHandoff.window())
			if e.QueuedHandoff.EndedAt.After(ended) {
				ended = e.QueuedHandoff.EndedAt
			}
			if held == nil {
				held = map[string]bool{}
			}
			message := recoveryKey(e.Inbound)
			held[message] = held[message] || !e.QueuedHandoff.NoQueue || !e.DeadLetteredAt.IsZero()
		}
	}
	return held, window, ended
}

// queuedVerdict takes the observer's verdict for one Slack message (message,
// its recoveryKey) on one session's row of a queued hand-off: proven, or its
// window ended without proof. It is persisted with the entry and applied by
// the hold loop's next tick. Repeats are harmless.
func (r *inboundRecovery) queuedVerdict(receiptID, message, session string, proven bool) {
	if r == nil || receiptID == "" || session == "" {
		return
	}
	r.mu.Lock()
	changed := false
	for key, e := range r.state.Entries {
		h := e.QueuedHandoff
		if h == nil || h.ReceiptID != receiptID || recoveryKey(e.Inbound) != message || !e.DeadLetteredAt.IsZero() || !e.DeliveredAt.IsZero() || e.Retiring {
			continue
		}
		switch {
		case proven && !slices.Contains(h.Proven, session):
			e.QueuedHandoff = h.withProof(session)
		case !proven && h.Unseen == "" && !slices.Contains(h.Proven, session):
			next := *h
			next.Unseen = session
			e.QueuedHandoff = &next
		default:
			continue
		}
		r.state.Entries[key] = e
		changed = true
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound HOLD persist of an ingestion verdict: %v", err)
		}
	}
	r.mu.Unlock()
	if changed {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

func (r *inboundRecovery) restoreQueuedProofs(key string, e inboundRecoveryEntry, readProofs func() (queuedProofIndex, error)) bool {
	id := e.QueuedHandoff.ReceiptID
	proven, err := readProofs()
	if err != nil {
		log.Printf("inbound HOLD: journal read for queued receipt %s: %v", receiptLogID(id), err)
		return false
	}
	for session := range proven[id] {
		r.queuedVerdict(id, recoveryKey(e.Inbound), session, true)
	}
	r.mu.Lock()
	if r.queuedRead == nil {
		r.queuedRead = map[string]bool{}
	}
	r.queuedRead[key] = true
	r.mu.Unlock()
	return true
}

// settleQueued ends the queued hand-offs on the observer's verdicts. Every
// session proven settles the line with no dead letter and no mail. Only a
// queued line gets a loss alarm on an unseen verdict. Delivered copies
// stay with the observer for unseen mail and late proof. The hold loop
// reads the journal itself, which catches a proof recorded before the
// hand-off existed or whose report a crash lost.
func (r *inboundRecovery) settleQueued(now time.Time) {
	// Share one lazy read across settlement, separate from the pre-poll
	// snapshot. Proof may have arrived before a new hand-off existed to
	// receive it, but after a partial paste needed its first lookup.
	readProofs := sync.OnceValues(r.readQueued)
	r.mu.Lock()
	var keys []string
	for key, e := range r.state.Entries {
		if e.observingQueue() {
			keys = append(keys, key)
		}
	}
	r.mu.Unlock()
	sort.Strings(keys)
	for _, key := range keys {
		if r.stopping != nil && r.stopping() {
			return
		}
		r.mu.Lock()
		snapshot := r.state.Entries[key]
		if !snapshot.observingQueue() {
			r.mu.Unlock()
			continue
		}
		h := *snapshot.QueuedHandoff
		first := !r.queuedRead[key]
		r.mu.Unlock()
		backstop := !now.Before(h.backstop())
		if (first || backstop) && !snapshot.handoffDecided() && !h.provenAll() && r.readQueued != nil {
			r.restoreQueuedProofs(key, snapshot, readProofs)
		}
		r.mu.Lock()
		e, exists := r.state.Entries[key]
		if !exists || !e.observingQueue() {
			r.mu.Unlock()
			continue
		}
		h = *e.QueuedHandoff
		if h.PendingJournal != nil && !backstop {
			r.mu.Unlock()
			continue
		}
		// Without gc's last word the proof is only that of the sessions which
		// a quick answer named. A saved row holds the conclusion.
		proven := h.provenAll() && (!h.Open || h.PendingJournal != nil) || e.provenWithoutGC()
		if proven || h.NoQueue && h.Unseen != "" && !h.PartialPaste {
			e.DeliveredAt = r.now()
			e.ReplayBlockedReason = ""
			e.Reason = "ingested by its session after hand-off"
			if !proven {
				e.Reason = "room copy delivered; ingestion unconfirmed"
			}
			r.state.Entries[key] = compactRecoveryEntry(e)
			if err := r.saveLocked(); err != nil {
				log.Printf("inbound HOLD persist: %v", err)
			}
			r.mu.Unlock()
			log.Printf("inbound HOLD settled: chan=%s ts=%s receipt=%s proof=%s", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(h.ReceiptID), e.Reason)
			if r.finished != nil {
				r.finished(e)
			}
			continue
		}
		r.mu.Unlock()
		reason := ""
		switch {
		case h.Unseen != "" && !h.NoQueue:
			reason = queuedUnseenReason
		case backstop && h.PartialPaste && !h.EndedAt.IsZero():
			reason = roomUntoldReason
		case backstop && h.PartialPaste:
			reason = roomPasteReason
		case backstop && h.NoQueue:
			reason = roomNoVerdictReason
		case backstop:
			reason = queuedNoVerdictReason
		default:
			continue
		}
		e.ReplayBlockedReason, e.Reason = reason, reason
		if !h.Full && !e.RoomRetry && h.EndedAt.IsZero() {
			// Given up before gc's last word. The line is lost for the sessions
			// that the quick answer left out too, and a late proof of the others
			// must not close that (gp-b0mbb).
			r.lastWord(&e, &h, deliveryReceipt{})
			e.QueuedHandoff = &h
		}
		r.retire(key, e)
	}
}

func (receipt deliveryReceipt) composerHold() *deliveryComposerHold {
	for _, member := range receipt.members {
		if member.Held != nil {
			return member.Held
		}
	}
	return nil
}

func (r *inboundRecovery) observe(receipt deliveryReceipt) {
	if r == nil || receipt.verdict(true) != receiptVouched {
		return
	}
	r.mu.Lock()
	for _, id := range receiptSessions(receipt) {
		r.sessions[id] = true
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *inboundRecovery) redact(channel, ts string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	maps.DeleteFunc(r.state.Deleted, func(_ string, at time.Time) bool { return !now.Before(at.Add(deletionKept)) })
	if key := originKey(channel, ts); r.state.Deleted[key].IsZero() {
		if r.state.Deleted == nil {
			r.state.Deleted = map[string]time.Time{}
		}
		r.state.Deleted[key] = now
	}
	for key, e := range r.state.Entries {
		if e.Inbound.Conversation.ConversationID != channel || e.Inbound.ProviderMessageID != ts {
			continue
		}
		e.Inbound.Text, e.Inbound.Attachments = deletedBySenderNotice, nil
		e.TrustedFilePaths, e.Inbound.trustedFilePaths = nil, nil
		e.Parts = nil
		if e.AliasBody != "" {
			e.AliasBody = deletedBySenderNotice
		}
		r.state.Entries[key] = e
	}
	for key, carry := range r.state.HandoffCarry {
		if deleted := func(l postedLine) bool { return l.MessageTS == ts }; carry.Channel == channel && slices.ContainsFunc(carry.PostLines, deleted) {
			carry.PostLines, carry.Shortened = slices.DeleteFunc(slices.Clone(carry.PostLines), deleted), true
			r.state.HandoffCarry[key] = carry
		}
		if carry.Channel != channel || carry.MessageTS != ts {
			continue
		}
		carry.Inbound.Text, carry.Inbound.Attachments = deletedBySenderNotice, nil
		carry.TrustedFilePaths, carry.Inbound.trustedFilePaths = nil, nil
		if carry.DirectBody != "" {
			carry.DirectBody = deletedBySenderNotice
		}
		r.state.HandoffCarry[key] = carry
	}
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound HOLD deletion persistence: %v", err)
	}
}

// importDeadLetters folds append-only history by message ID. Completion records
// never erase the original payload. Legacy records without a target are eligible
// at startup or an explicit channel redrive, never on an unrelated session's vouch.
func (r *inboundRecovery) importDeadLetters() error {
	inboundDeadLetterWriteMu.Lock()
	defer inboundDeadLetterWriteMu.Unlock()
	if r == nil {
		return nil
	}
	if r.deadDir == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	files, err := os.ReadDir(r.deadDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		log.Printf("inbound HOLD: LOSS cannot read history %s: %v", r.deadDir, err)
		r.quarantineHistoryLocked("", nil)
		return r.saveLocked()
	}
	snapshot := map[string]bool{}
	for key := range r.state.Entries {
		snapshot[key] = true
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".jsonl") {
			continue
		}
		f, err := openBeneathFlags(r.deadDir, file.Name(), unix.O_NONBLOCK)
		if err != nil {
			log.Printf("inbound HOLD: LOSS skipped history %s: %v", filepath.Join(r.deadDir, file.Name()), err)
			r.quarantineHistoryLocked(file.Name(), nil)
			continue
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			f.Close()
			log.Printf("inbound HOLD: LOSS skipped non-regular history %s", filepath.Join(r.deadDir, file.Name()))
			r.quarantineHistoryLocked(file.Name(), nil)
			continue
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 4096), 8<<20)
		fileEntries := map[string]bool{}
		for scan.Scan() {
			var rec inboundDeadLetterRecord
			if err := json.Unmarshal(scan.Bytes(), &rec); err != nil {
				// Preserve damaged bytes in the append-only history for a
				// hand check, but do not disable all inbound delivery. A
				// durable retirement intent can finish its write on tick.
				log.Printf("inbound replay: quarantined malformed history record in %s (retained in place): %v", file.Name(), err)
				continue
			}
			if rec.Inbound.ProviderMessageID == "" {
				continue
			}
			key := recoveryKey(rec.Inbound)
			if rec.AliasSessionID != "" {
				id := rec.AliasSessionID
				if rec.AliasOriginalSessionID != "" {
					id = rec.AliasOriginalSessionID
				}
				key += "|alias:" + id
			}
			// Liveness history is an alarm, not a complete replay payload:
			// text/files may be clipped, or the record may describe unread
			// replies using their parent's timestamp. Keep a separate key
			// so delivering the parent cannot settle those missing replies.
			manualRecovery := rec.ManualRecovery || strings.HasPrefix(rec.Reason, "inbound liveness:")
			if manualRecovery {
				key += "|manual:" + rec.Inbound.DedupKey
			}
			fileEntries[key] = true
			cur, exists := r.state.Entries[key]
			if !rec.AcknowledgedAt.IsZero() {
				if !exists {
					cur = inboundRecoveryEntry{Inbound: rec.Inbound, DeadLetteredAt: rec.DeadLetteredAt}
				}
				cur.AcknowledgedAt = rec.AcknowledgedAt
				r.state.Entries[key] = cur
				continue
			}
			if !rec.ReplayedAt.IsZero() {
				if !exists {
					cur = inboundRecoveryEntry{Inbound: rec.Inbound, DeadLetteredAt: rec.DeadLetteredAt}
				}
				cur.DeliveredAt = rec.ReplayedAt
				cur.ReplayBlockedReason = ""
				cur.PendingReceipt, cur.PendingReceiptID = false, ""
				cur.UncertainSince = time.Time{}
				if rec.Reason != "" {
					cur.Reason = rec.Reason
				}
				r.state.Entries[key] = compactRecoveryEntry(cur)
				continue
			}
			if exists {
				if rec.Reaction && !snapshot[key] && !cur.inactive() && rec.ReactionReceiptGeneration >= cur.ReactionReceiptGeneration {
					// History-only reconstruction must use the newest receipt
					// after a reaction has returned to the side lane and acquired
					// another pending piggyback. A valid snapshot is newer still.
					cur.PendingReceiptID, cur.PendingReceipt = rec.PendingReceiptID, rec.PendingReceipt
					cur.Submission, cur.TargetSessions = rec.Submission, rec.TargetSessions
					cur.OriginalReceiptID, cur.Reason = rec.OriginalReceiptID, rec.Reason
					cur.ReactionReceiptGeneration = rec.ReactionReceiptGeneration
					if rec.ReceiptStateKnown {
						cur.LegacyUncertain = false
					}
					r.state.Entries[key] = cur
				}
				blockedReason := rec.ReplayBlockedReason
				if blockedReason == "" && legacyPayloadRefusal(rec.Reason, rec.AliasSessionID != "") {
					blockedReason = rec.Reason
				}
				if blockedReason != "" {
					cur.ReplayBlockedReason = blockedReason
					cur.PendingReceipt, cur.PendingReceiptID = false, ""
					cur.NextAttemptAt, cur.NextPollAt = time.Time{}, time.Time{}
					delete(r.queuedReactions, key)
					r.state.Entries[key] = cur
				}
				if cur.DeliveredAt.IsZero() && cur.DeadLetteredAt.IsZero() {
					cur.DeadLetteredAt, cur.NextAttemptAt, cur.Retiring = rec.DeadLetteredAt, time.Time{}, false
					cur.Reason = rec.Reason
					r.state.Entries[key] = cur
				}
				continue
			}
			r.state.Entries[key] = inboundRecoveryEntry{Inbound: rec.Inbound, HeldAt: rec.DeadLetteredAt, ManualRecovery: manualRecovery, ReplayBlockedReason: rec.ReplayBlockedReason, ReactionReceiptGeneration: rec.ReactionReceiptGeneration,
				DeadLetteredAt: rec.DeadLetteredAt, OriginalReceiptID: rec.OriginalReceiptID, Attempts: rec.Attempts, RetryStep: rec.Attempts,
				TargetSessions: rec.TargetSessions, Reason: rec.Reason, PendingReceiptID: rec.PendingReceiptID, PendingReceipt: rec.PendingReceipt, Submission: rec.Submission, Posted: rec.Posted, Parts: rec.Parts, TrustedFilePaths: rec.TrustedFilePaths,
				AliasSessionID: rec.AliasSessionID, AliasOriginalSessionID: rec.AliasOriginalSessionID, AliasHandle: rec.AliasHandle, AliasBody: rec.AliasBody, Rendered: rec.Rendered, Reaction: rec.Reaction, BusyReaction: rec.BusyReaction, BusyBots: rec.BusyBots}
			if !rec.ReceiptStateKnown && !rec.PendingReceipt && (strings.Contains(rec.Reason, errReceiptFollowUpStuck.Error()) || strings.Contains(rec.Reason, errReceiptFollowUpLost.Error())) {
				e := r.state.Entries[key]
				e.PendingReceipt, e.LegacyUncertain = true, true
				r.state.Entries[key] = e
			}
			if rec.AliasSessionID != "" {
				e := r.state.Entries[key]
				e.TargetSessions = []string{rec.AliasSessionID}
				r.state.Entries[key] = e
			}
			e := r.state.Entries[key]
			if legacyPayloadRefusal(rec.Reason, rec.AliasSessionID != "") {
				e.ReplayBlockedReason = rec.Reason
			}
			r.state.Entries[key] = e
		}
		err = scan.Err()
		f.Close()
		if err != nil {
			log.Printf("inbound HOLD: LOSS skipped unreadable history tail %s: %v", filepath.Join(r.deadDir, file.Name()), err)
			r.quarantineHistoryLocked(file.Name(), fileEntries)
		}
	}
	return r.saveLocked()
}

func (r *inboundRecovery) quarantineHistoryLocked(name string, seen map[string]bool) {
	// An unreadable file/tail may hide a later completion or acknowledgement.
	// Retain both snapshot and parsed entries, but never replay them based on
	// an incomplete history. An unreadable directory makes every file uncertain.
	for key, e := range r.state.Entries {
		if (name == "" || seen[key] || safePathComponent(e.Inbound.Conversation.ConversationID)+".jsonl" == name) && !e.inactive() {
			e.ReplayBlockedReason = "verify by hand: incomplete history scan of " + filepath.Join(r.deadDir, name)
			e.Reason = e.ReplayBlockedReason
			r.state.Entries[key] = e
		}
	}
}

// Older dead-letter records did not retain receipts or targets. Recover known
// facts from the text-free journal when available; never invent an original ID.
func (r *inboundRecovery) enrichFromJournal(dir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	needed := false
	for _, e := range r.state.Entries {
		if !e.ManualRecovery && e.DeliveredAt.IsZero() && (e.OriginalReceiptID == "" || len(e.TargetSessions) == 0 || e.LegacyUncertain) {
			needed = true
			break
		}
	}
	if !needed {
		return nil
	}
	// Never expose a partial scan's receipt selection. A later unreadable
	// segment could contain a newer, still-active recovery receipt.
	selected := map[string]string{}
	complete := false
	torn := false
	for key, e := range r.state.Entries {
		if e.LegacyUncertain && e.DeliveredAt.IsZero() {
			e.PendingReceiptID, e.PendingReceipt = "", true
			r.state.Entries[key] = e
		}
	}
	defer func() {
		if !complete {
			if err := r.saveLocked(); err != nil {
				log.Printf("inbound replay: persist uncertainty after incomplete journal scan: %v", err)
			}
		}
	}()
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var budget int64 = 64 << 20
	keysByOrigin := map[string][]string{}
	for key, e := range r.state.Entries {
		if e.ManualRecovery {
			continue
		}
		origin := recoveryKey(e.Inbound)
		keysByOrigin[origin] = append(keysByOrigin[origin], key)
	}
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".jsonl") {
			continue
		}
		f, err := openBeneathFlags(dir, file.Name(), unix.O_NONBLOCK)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > budget {
			f.Close()
			return errors.New("inbound provenance journal exceeds 64 MiB recovery budget")
		}
		budget -= info.Size()
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 4096), 8<<20)
		for scan.Scan() {
			var rec inboundJournalRecord
			if err := json.Unmarshal(scan.Bytes(), &rec); err != nil {
				torn = true
				log.Printf("inbound replay: skipping torn journal line in %s: %v", file.Name(), err)
				continue
			}
			if rec.ReceiptID == "" {
				continue
			}
			windows := append([]injectionWindow{{MessageTS: rec.MessageTS}}, rec.Windows...)
			for _, window := range windows {
				for _, key := range keysByOrigin[originKey(rec.Channel, window.MessageTS)] {
					e := r.state.Entries[key]
					if e.AliasSessionID != "" && (rec.ProofKind != "session" || !slices.Contains(rec.TargetSessions, e.AliasSessionID)) {
						continue
					}
					if e.AliasSessionID == "" && rec.ProofKind == "session" {
						continue
					}
					if e.OriginalReceiptID == "" {
						e.OriginalReceiptID = rec.ReceiptID
					}
					if len(e.TargetSessions) == 0 {
						e.TargetSessions = rec.TargetSessions
					}
					// Acceptance order identifies the latest send. A delayed
					// conclusion of the old batch must not replace the recovery
					// copy's outstanding receipt. Missing acceptance stays held.
					if e.LegacyUncertain && e.DeliveredAt.IsZero() && rec.Phase == "accepted" {
						selected[key] = rec.ReceiptID
					}
					r.state.Entries[key] = e
				}
			}
		}
		err = scan.Err()
		f.Close()
		if err != nil {
			return err
		}
	}
	for key, id := range selected {
		if torn {
			break
		}
		e := r.state.Entries[key]
		e.PendingReceiptID = id
		r.state.Entries[key] = e
	}
	complete = true
	return r.saveLocked()
}

func legacyPayloadRefusal(reason string, alias ...bool) bool {
	if len(reason) < 4 || (reason[3] != ' ' && reason[3] != ':') {
		return false
	}
	status, err := strconv.Atoi(reason[:3])
	return err == nil && permanentDeliveryFailure(&inboundPostError{Status: status}, alias...)
}

func recoveryOrderKeys(e inboundRecoveryEntry) []string {
	keys := make([]string, 0, len(e.TargetSessions))
	for _, id := range e.TargetSessions {
		keys = append(keys, "session:"+id)
	}
	if len(keys) == 0 {
		keys = append(keys, "channel:"+e.Inbound.Conversation.ConversationID)
	}
	return keys
}

func (e inboundRecoveryEntry) observingQueue() bool {
	return e.QueuedHandoff != nil && e.DeadLetteredAt.IsZero() && e.DeliveredAt.IsZero() && e.AcknowledgedAt.IsZero() && !e.Retiring
}

func (e inboundRecoveryEntry) inactive() bool {
	return e.ManualRecovery || e.ReplayBlockedReason != "" || !e.AcknowledgedAt.IsZero() || !e.DeliveredAt.IsZero() || e.QueuedHandoff != nil
}

// The initial hold includes every retry, even a receipt obtained on the
// last rung. A later replay gets its own bounded wait for its receipt.
// Old snapshots can still be polling the original receipt after retirement.
// History-only imports have no PendingSince and use the row time as HeldAt.
func (r *inboundRecovery) holdBoundReached(e inboundRecoveryEntry, now time.Time) bool {
	since := e.HeldAt
	if !e.DeadLetteredAt.IsZero() {
		if !e.PendingReceipt {
			return false
		}
		if !e.PendingSince.Before(e.DeadLetteredAt) {
			since = e.PendingSince
		}
	}
	return now.Sub(since) >= r.bound
}

func (r *inboundRecovery) pollDelay(e inboundRecoveryEntry) time.Duration {
	if !e.DeadLetteredAt.IsZero() && r.now().Sub(e.PendingSince) >= 2*time.Minute {
		return 30 * time.Second
	}
	return activeReceiptInterval
}

type recoveryPollResult struct {
	state   receiptPollState
	receipt deliveryReceipt
	err     error
}

func (r *inboundRecovery) pollOnce(polls map[string]recoveryPollResult, id string) recoveryPollResult {
	result, ok := polls[id]
	if !ok {
		result.state, result.receipt, result.err = r.poll(context.Background(), id)
		polls[id] = result
	}
	return result
}

func (r *inboundRecovery) tick(startup bool) {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if r.send == nil {
		return
	}
	if c := r.coalescer; c != nil {
		c.mu.Lock()
		if c.closed || (r.stopping != nil && r.stopping()) {
			c.mu.Unlock()
			return
		}
		c.inflight++
		c.mu.Unlock()
		defer c.endDelivery()
	}
	// One poll per submitted envelope per pass. Its rows can have slightly
	// different deadlines because they were persisted one at a time.
	polls := make(map[string]recoveryPollResult)
	r.pollOpenHandoffs(polls)
	r.mu.Lock()
	now := r.now()
	sessions, manual := r.sessions, r.manual
	r.sessions, r.manual = map[string]bool{}, map[string]bool{}
	var keys []string
	schedulingChanged := false
	armed, aged := 0, 0
	var oldest time.Time
	for key, e := range r.state.Entries {
		if r.queuedReactions[key] {
			continue
		}
		if e.inactive() && !e.CompletionPending && !e.Retiring {
			continue
		}
		previous := e
		// Resolve before matching vouches and before calculating session FIFO.
		e = r.resolveRecoveryAlias(e)
		vouched := false
		for _, id := range e.TargetSessions {
			vouched = vouched || sessions[id]
		}
		if !e.DeadLetteredAt.IsZero() {
			manualEligible := manual[e.Inbound.Conversation.ConversationID] && !e.PendingReceipt && !e.Retiring && !e.Reaction
			eligible := startup || manualEligible || vouched
			tooOld := !e.ReplayIncludeOlder && r.pastReplayAge(e.Inbound.ProviderMessageID, e.DeadLetteredAt, now)
			if tooOld && !e.PendingReceipt {
				e.NextAttemptAt = time.Time{}
				if eligible {
					aged++
					if oldest.IsZero() || e.DeadLetteredAt.Before(oldest) {
						oldest = e.DeadLetteredAt
					}
				}
			} else if eligible && !e.PendingReceipt {
				e.NextAttemptAt = now
				if e.ReplayNotBefore.After(now) {
					e.NextAttemptAt = e.ReplayNotBefore
				}
				armed++
			}
		} else if vouched && !e.PendingReceipt && (e.LastVouchAt.IsZero() || now.Sub(e.LastVouchAt) >= time.Minute) {
			e.NextAttemptAt = now
			e.LastVouchAt = now
		}
		schedulingChanged = schedulingChanged || previous.ReplayIncludeOlder != e.ReplayIncludeOlder ||
			!previous.NextAttemptAt.Equal(e.NextAttemptAt) || !previous.LastVouchAt.Equal(e.LastVouchAt)
		r.state.Entries[key] = e
		keys = append(keys, key)
	}
	// A selected dead letter may be skipped by FIFO below. Persist its
	// accepted replay permission and deadline before any such early exit.
	if schedulingChanged {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound replay schedule persist: %v", err)
		}
	}
	if armed > 0 || aged > 0 {
		reason := "vouch"
		if startup {
			reason = "startup"
		} else if len(manual) > 0 {
			reason = "verb"
		}
		log.Printf("inbound replay: trigger=%s armed=%d left-unreplayed-for-age=%d oldest=%s", reason, armed, aged, oldest.UTC().Format(time.RFC3339))
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := r.state.Entries[keys[i]], r.state.Entries[keys[j]]
		cmp := compareSlackTS(a.Inbound.ProviderMessageID, b.Inbound.ProviderMessageID)
		return cmp < 0 || (cmp == 0 && keys[i] < keys[j])
	})
	// A follower's rung wakes the oldest entry sharing its destination.
	pressure := map[string]bool{}
	pollDue := map[string]bool{}
	personWaits := map[string]bool{}
	for _, key := range keys {
		e := r.state.Entries[key]
		if fromPerson(e.Inbound) && !e.inactive() && !e.Reaction && e.DeadLetteredAt.IsZero() {
			for _, k := range recoveryOrderKeys(e) {
				personWaits[k] = true
			}
		}
		if e.PendingReceipt && !e.inactive() && (!now.Before(e.NextPollAt) || r.holdBoundReached(e, now)) {
			pollDue[e.PendingReceiptID] = true
		}
		if e.inactive() || e.Reaction || e.PendingReceipt || !e.DeadLetteredAt.IsZero() || now.Before(e.NextAttemptAt) {
			continue
		}
		for _, k := range recoveryOrderKeys(e) {
			pressure[k] = true
		}
	}
	r.mu.Unlock()
	blocked := map[string]bool{}
	released := map[string]bool{}
	for _, key := range keys {
		if r.stopping != nil && r.stopping() {
			break
		}
		r.mu.Lock()
		e := r.state.Entries[key]
		r.mu.Unlock()
		if e.CompletionPending {
			if err := r.writeDead(e, e.DeliveredAt); err == nil {
				r.historyWritten(key, e)
			}
			continue
		}
		if e.inactive() && !e.Retiring {
			continue
		}
		blockHeldFollowers := func() {
			// Retirement can succeed, defer a failed append, or race an
			// acknowledgement. Use the resulting state for session ordering.
			r.mu.Lock()
			current := r.state.Entries[key]
			r.mu.Unlock()
			if r.heldClockActive(current, r.now()) {
				for _, k := range recoveryOrderKeys(current) {
					blocked[k] = true
				}
			}
		}
		if e.Retiring {
			if !now.Before(e.NextAttemptAt) {
				r.retire(key, e)
			}
			blockHeldFollowers()
			continue
		}
		if e.PendingReceipt && e.PendingReceiptID == "" {
			e.ReplayBlockedReason = "verify by hand: no pollable receipt"
			if e.DeadLetteredAt.IsZero() {
				e.Reason = e.ReplayBlockedReason
				r.retire(key, e)
			} else {
				r.put(key, e)
			}
			continue
		}
		orderKeys := recoveryOrderKeys(e)
		blockedHere, pushed, predecessorDone := false, false, false
		for _, k := range orderKeys {
			blockedHere = blockedHere || blocked[k]
			pushed = pushed || pressure[k]
			predecessorDone = predecessorDone || released[k]
		}
		block := func() {
			if !e.Reaction {
				for _, k := range orderKeys {
					blocked[k] = true
				}
			}
		}
		atBound := r.holdBoundReached(e, now)
		retireUnvouched := func() {
			e.Reason = "unvouched delivery held for " + r.bound.String()
			r.retire(key, e)
			blockHeldFollowers()
		}
		if blockedHere && !e.PendingReceipt && !e.Landed {
			if atBound {
				e.Reason = "unvouched delivery held for " + r.bound.String() + "; older delivery still outstanding"
				r.retire(key, e)
				blockHeldFollowers()
			} else if e.DeadLetteredAt.IsZero() && !now.Before(e.NextAttemptAt) {
				e.RetryStep++
				e.NextAttemptAt = now.Add(retryLadderDelay(inboundHoldBackoff, e.RetryStep, r.ceiling))
				if deadline := e.HeldAt.Add(r.bound); e.NextAttemptAt.After(deadline) {
					e.NextAttemptAt = deadline
				}
				r.put(key, e)
			}
			if !atBound {
				block()
			}
			continue
		}
		clockActive := r.heldClockActive(e, now)
		clockDue := clockActive && now.Sub(e.LastHeldAnswerAt) >= heldOfferInterval
		if !e.PendingReceipt && !e.DeadLetteredAt.IsZero() && e.NextAttemptAt.IsZero() && !clockDue {
			if e.ReplayNotBefore.After(now) || clockActive {
				block()
			}
			continue
		}
		due := atBound || e.Landed || clockDue
		if e.PendingReceipt {
			due = due || pollDue[e.PendingReceiptID]
		} else {
			// Follower pressure advances the active HOLD ladder, never a
			// history replay's persisted cooldown.
			due = due || !now.Before(e.NextAttemptAt) || ((pushed || predecessorDone) && e.DeadLetteredAt.IsZero()) ||
				e.dueForAPerson(now, slices.ContainsFunc(orderKeys, func(k string) bool { return personWaits[k] }))
		}
		if !due {
			if e.DeadLetteredAt.IsZero() || !e.PendingReceipt || (!e.PendingSince.IsZero() && now.Sub(e.PendingSince) < r.bound) {
				block()
			}
			continue
		}
		// A guaranteed room's partial paste has no direct POST yet. Read
		// only this member's result from the original room receipt. The
		// target's acknowledgement does not cancel the sibling's wait.
		if e.RoomRetry && e.PendingReceipt && e.Attempts == 0 && e.PendingReceiptID == e.OriginalReceiptID {
			var outcome roomMemberState
			if r.gated && r.poll != nil {
				result := r.pollOnce(polls, e.PendingReceiptID)
				if result.err == nil && result.state == receiptPollConcluded {
					outcome = result.receipt.roomStateFor(e.AliasSessionID)
				}
			}
			switch {
			case outcome == memberCovered:
				e.DeliveredAt, e.Reason = r.now(), "room receipt confirmed member handoff"
				r.put(key, e)
				continue
			case r.holdBoundReached(e, r.now()):
				e.Reason = roomMemberBoundReason
				r.retire(key, e)
				continue
			case outcome == memberUnknown:
				e.NextPollAt = now.Add(r.pollDelay(e))
				r.put(key, e)
				block()
				continue
			default:
				e.PendingReceipt, e.PendingReceiptID, e.NextPollAt = false, "", time.Time{}
			}
		}
		wasPending, polled := e.PendingReceipt, e.PendingReceiptID
		receipt, err, clearPending := r.attempt(key, e, !blockedHere, polls)
		if errors.Is(err, errOfferState) {
			log.Printf("inbound HOLD persistence retry: %v", err)
			if atBound {
				retireUnvouched()
			} else {
				block()
			}
			continue
		}
		if errors.Is(err, errRecoveryInactive) {
			continue
		}
		// clearPending means attempt crossed into a new POST, except for
		// the explicit order/reaction/uncertain sentinels below.
		sent := clearPending && !errors.Is(err, errRecoveryOrder) && !errors.Is(err, errRecoveryRetarget) && !errors.Is(err, errRecoveryReaction) && !errors.Is(err, errRecoveryUncertain) && !errors.Is(err, errRecoveryExpired)
		if sent {
			e.Attempts++
			e.RetryStep++
			e.LastAttemptAt = now
			e.Unanswered = err != nil && !errors.Is(err, errDeliveryUnvouched)
			e.LastHeldAnswerAt = time.Time{}
			if receipt.heldAnswer(r.gated, err) {
				e.LastHeldAnswerAt = r.now()
			}
		}
		if clearPending {
			e.PendingReceiptID, e.PendingReceipt, e.LegacyUncertain = "", false, false
			e.NextPollAt = time.Time{}
		}
		if errors.Is(err, errRecoveryRetarget) {
			// Polling proved the old send lost. Re-resolve only now, retaining
			// its original receipt/session provenance until that conclusion.
			// Block the new destination this tick; the next tick recomputes
			// its full FIFO before the replacement can be sent.
			e = r.resolveRecoveryAlias(e)
			orderKeys = recoveryOrderKeys(e)
		}
		if errors.Is(err, errRecoveryOrder) || errors.Is(err, errRecoveryRetarget) {
			e.NextAttemptAt = now
			r.put(key, e)
			block()
			continue
		}
		if errors.Is(err, errRecoveryExpired) {
			e.NextAttemptAt = time.Time{}
			r.put(key, e)
			continue
		}
		if errors.Is(err, errRecoveryReaction) {
			if r.coalescer != nil {
				// A flush must not consume the restored reaction before the
				// delivery filter permits its side-buffer copy to be sent.
				release := r.coalescer.holdDelivery(e.Inbound.Conversation.ConversationID)
				// The delivery that held this lock may already have queued,
				// completed, or replaced the receipt while this tick waited.
				r.mu.Lock()
				current, exists := r.state.Entries[key]
				obsolete := !exists || r.queuedReactions[key] || current.inactive() || current.ReactionReceiptGeneration != e.ReactionReceiptGeneration
				r.mu.Unlock()
				if obsolete {
					release()
					continue
				}
				if err := r.queueReaction(key, e); err != nil {
					log.Printf("inbound reaction handoff persist: %v", err)
				}
				release()
			}
			continue
		}
		finished := polls[polled].state == receiptPollConcluded
		if sent {
			finished = receiptStatusPositive(receipt.status) || receiptStatusNegative(receipt.status)
		}
		e.heard(receipt, finished)
		verdict := receipt.verdict(r.gated)
		log.Printf("inbound HOLD attempt: chan=%s ts=%s alias=%s receipt=%s poll=%t outcome=%s error=%v", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, e.AliasSessionID, receiptLogID(receipt.id), wasPending, receipt.logField(verdict), err)
		if sent && err == nil && verdict == receiptNoRoute && r.arrivedUnseen(key, e) {
			// gc says "no route" of a line it already delivered, too.
			for _, k := range orderKeys {
				released[k] = true
			}
			continue
		}
		if err == nil || errors.Is(err, errRecoveryUncertain) || errors.Is(err, errDeliveryUnvouched) {
			// gc answered with its queue: the observer follows the line
			// from here, and its verdict ends it (gp-oq5a). A POST's answer
			// is provisional and keeps its polls (gp-idat).
			if h := r.queuedHandoffFor(e, receipt, now, sent); h != nil {
				if receipt.submission != nil {
					e.submitted(receipt.submission)
				}
				e.TargetSessions = receiptSessions(e.rowsOf(receipt))
				if !sent && r.journal != nil {
					// This ordinary poll first revealed the queue. It has
					// the same durability requirement as an open hand-off.
					if row, err := r.journal(e, receipt); err != nil {
						h.PendingJournal, h.Open = &row, true
						h.NextPollAt = r.now().Add(activeReceiptInterval)
					}
				}
				r.handOffQueued(key, e, h)
				continue
			}
		}
		if errors.Is(err, errRecoveryUncertain) {
			if r.verifyProof != nil {
				look := e
				look.TargetSessions = r.sessionsToProve(e)
				if proof := r.verifyProof(context.Background(), look); proof != nil {
					r.settleEntryBySessionProof(key, proof)
					continue
				}
				if e.UncertainSince.IsZero() && (receipt.partlyLanded() || r.holdBoundReached(e, now)) {
					// Main's hand check: gc counted part of the line landed,
					// or the hold's own bound has passed.
				} else if e.UncertainSince.IsZero() {
					e.UncertainSince = now
				}
				if !e.UncertainSince.IsZero() && now.Before(e.UncertainSince.Add(ingestionWindow)) {
					e.NextPollAt = now.Add(r.pollDelay(e))
					r.put(key, e)
					continue
				}
			}
		}
		if errors.Is(err, errRecoveryUncertain) || (err == nil && verdict == receiptUnsupported && !receipt.followUpLanded && !receipt.landedUnconfirmed()) {
			e.ReplayBlockedReason = "verify by hand: delivery proof unavailable"
			if !r.gated {
				e.ReplayBlockedReason = "verify by hand: receipt gate is off"
			}
			e.Reason = e.ReplayBlockedReason
			e.NextPollAt, e.NextAttemptAt = time.Time{}, time.Time{}
			if e.DeadLetteredAt.IsZero() {
				r.retire(key, e)
			} else {
				r.put(key, e)
			}
			continue
		}
		if err == nil && (verdict == receiptVouched || receipt.followUpLanded || receipt.landedUnconfirmed()) {
			if r.onConcludedHandoff != nil {
				r.onConcludedHandoff(e, receipt)
			}
			e.DeliveredAt = r.now()
			e.Reason = "terminal handoff confirmed"
			if receipt.followUpLanded || receipt.landedUnconfirmed() {
				e.Reason = "terminal paste confirmed; submission unconfirmed"
			}
			if !e.DeadLetteredAt.IsZero() {
				if err := r.writeDead(e, e.DeliveredAt); err != nil {
					log.Printf("inbound replay completion write: %v", err)
					e.CompletionPending = true
				}
			}
			log.Printf("inbound HOLD settled: chan=%s ts=%s receipt=%s by=%s dead-lettered-at=%s proof=%s", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(receipt.id), e.DeliveredAt.UTC().Format(time.RFC3339), e.DeadLetteredAt.UTC().Format(time.RFC3339), e.Reason)
			r.put(key, e)
			if r.finished != nil {
				r.finished(e)
			}
			r.observe(receipt)
			if !e.Reaction {
				for _, k := range orderKeys {
					released[k] = true
				}
			}
			continue
		}
		refused := permanentDeliveryFailure(err, e.AliasSessionID != "")
		if refused {
			p := e.pending()
			if e.AliasSessionID == "" && e.DeadLetteredAt.IsZero() && nextRejectionStep(p, err) == stepRetryWithoutAttachments {
				p = withholdAttachments(p, err)
				e.Inbound, e.Parts = p.inbound, captureRecoveryParts(p)
				e.TrustedFilePaths = append([]string(nil), p.inbound.trustedFilePaths...)
			} else {
				e.ReplayBlockedReason = truncateReason(err.Error())
				e.Reason = e.ReplayBlockedReason
				if e.DeadLetteredAt.IsZero() {
					r.retire(key, e)
				} else {
					r.put(key, e)
					if err := r.writeDead(e, time.Time{}); err != nil {
						log.Printf("inbound HOLD refusal persistence: %v", err)
					}
				}
				continue
			}
		}
		if receipt.submission != nil {
			e.submitted(receipt.submission)
			e.LegacyUncertain = false
		}
		if hold := receipt.composerHold(); hold != nil {
			e.ComposerHold = hold
		}
		if verdict == receiptHeld {
			// A replacement after a proved loss belongs to the same wait.
			// Repeated failed polls followed by pending POSTs cannot extend it.
			if !wasPending {
				e.PendingSince = now
			}
			e.PendingReceiptID, e.PendingReceipt = receipt.id, true
		} else if err == nil || errors.Is(err, errDeliveryUnvouched) {
			e.PendingReceiptID, e.PendingReceipt = "", false
		}
		if e.OriginalReceiptID == "" {
			e.OriginalReceiptID = receipt.id
		}
		if e.PendingReceipt {
			e.NextPollAt = now.Add(r.pollDelay(e))
		}
		if atBound {
			retireUnvouched()
			continue
		}
		if e.DeadLetteredAt.IsZero() {
			e.NextAttemptAt = now.Add(r.retryDelay(e.RetryStep, receipt, err))
			if deadline := e.HeldAt.Add(r.bound); e.NextAttemptAt.After(deadline) {
				e.NextAttemptAt = deadline
			}
			block()
		} else if !e.PendingReceipt {
			e.ReplayIncludeOlder = false
			e.NextAttemptAt = time.Time{}
			e.ReplayNotBefore = now.Add(retryLadderDelay(inboundHoldBackoff, e.RetryStep, r.ceiling))
			if !e.LastHeldAnswerAt.IsZero() {
				deadline := e.LastHeldAnswerAt.Add(heldOfferInterval)
				// Give an explicit redrive one prompt follow-up if it reached
				// a still-held composer. Keep the minute clock for history.
				if manual[e.Inbound.Conversation.ConversationID] && r.heldClockActive(e, now) {
					deadline = now.Add(min(heldOfferInterval, r.retryDelay(e.RetryStep, receipt, err)))
					e.NextAttemptAt = deadline
				}
				if e.ReplayNotBefore.After(deadline) {
					e.ReplayNotBefore = deadline
				}
			}
			block()
		} else if !e.PendingSince.IsZero() && now.Sub(e.PendingSince) < r.bound {
			block()
		}
		r.put(key, e)
	}
	r.settleQueued(r.now())
	r.updateNotices()
	r.mu.Lock()
	if r.dirty {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound HOLD persistence retry: %v", err)
		}
	}
	r.mu.Unlock()
}

// retire holds retireMu from its arrived check until the dead letter is
// written and saved, and settleEntryBySessionProof holds it too, so the two
// are one step: a settle lands before the check (retire stands down) or after
// the dead letter is saved (the settle then writes its completion row).
func (r *inboundRecovery) retire(key string, e inboundRecoveryEntry) {
	if r.arrivedUnseen(key, e) {
		return
	}
	r.retireMu.Lock()
	r.mu.Lock()
	if cur, exists := r.state.Entries[key]; exists && !cur.DeliveredAt.IsZero() {
		r.mu.Unlock()
		r.retireMu.Unlock()
		return
	}
	r.mu.Unlock()
	// Even the last permitted POST can come back pending. Preserve its ID
	// for verification, but never arm another poll or replay on restart.
	if e.PendingReceipt {
		e.NextPollAt = time.Time{}
		if e.ReplayBlockedReason == "" {
			e.ReplayBlockedReason = "verify by hand: delivery proof unavailable"
		}
	}
	// Persist the retirement intent before entering a fallible append. A
	// restart after a failed/partial write must retry that write, not the POST.
	e.Retiring = true
	r.put(key, e)
	e.DeadLetteredAt, e.NextAttemptAt, e.Retiring = r.now(), time.Time{}, false
	if err := r.writeDead(e, time.Time{}); err != nil {
		e.DeadLetteredAt, e.Retiring = time.Time{}, true
		e.RetryStep++
		e.NextAttemptAt = r.now().Add(retryLadderDelay(inboundHoldBackoff, e.RetryStep, r.ceiling))
		log.Printf("inbound HOLD dead-letter write: %v; retrying the write in %s", err, e.NextAttemptAt.Sub(r.now()))
	}
	r.put(key, e)
	r.retireMu.Unlock()
	if !e.Retiring {
		path := filepath.Join(r.deadDir, safePathComponent(e.Inbound.Conversation.ConversationID)+".jsonl")
		if !r.wasAnswered(e) {
			r.deadLetterAlerts.notify(path, e.Inbound, deadLetterMailReason(e.Reason))
		}
		log.Printf("inbound HOLD: LOSS chan=%s ts=%s receipt=%s dead-lettered after %d attempt(s) over %s file=%s", e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, receiptLogID(e.OriginalReceiptID), e.Attempts, r.now().Sub(e.HeldAt), path)
	}
	if !e.Retiring && r.finished != nil {
		r.finished(e)
	}
}

func (r *inboundRecovery) put(key string, e inboundRecoveryEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, exists := r.state.Entries[key]; exists {
		if !cur.DeliveredAt.IsZero() && e.DeliveredAt.IsZero() {
			return
		}
		// A command accepted during network I/O is a newer durable intent.
		// Keep its permission and schedule while adopting this receipt's
		// outcome. Terminal delivery/refusal still ends replay eligibility.
		if cur.ReplayRequestGeneration > e.ReplayRequestGeneration {
			e.ReplayRequestGeneration = cur.ReplayRequestGeneration
			if !e.inactive() {
				e.ReplayIncludeOlder = cur.ReplayIncludeOlder
				e.NextAttemptAt = cur.NextAttemptAt
				if e.ReplayNotBefore.After(e.NextAttemptAt) {
					e.NextAttemptAt = e.ReplayNotBefore
				}
			}
		}
		// A reply racing this attempt permanently cancels restoration.
		e.BusyReaction = e.BusyReaction && cur.BusyReaction
		if !cur.AcknowledgedAt.IsZero() {
			e.AcknowledgedAt = cur.AcknowledgedAt
		}
		e.Conversations = cur.Conversations // the observer's own (endedHeldProof)
	}
	// A deletion racing a POST still applies to the durable retry copy.
	if cur := r.state.Entries[key]; cur.Inbound.Text == deletedBySenderNotice {
		e.Inbound.Text, e.Inbound.Attachments = deletedBySenderNotice, nil
		e.TrustedFilePaths, e.Inbound.trustedFilePaths = nil, nil
		e.Parts = nil
		if e.AliasBody != "" {
			e.AliasBody = deletedBySenderNotice
		}
	}
	if e.observingQueue() {
		r.holdRoomMembersLocked(e, e.QueuedHandoff.Missed)
	}
	r.state.Entries[key] = compactRecoveryEntry(e)
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound HOLD persist: %v", err)
	}
}

// Register before publishing a HOLD so its recovery cannot overtake the
// initial hourglass removal. The fence covers this process's request
// lifecycle; restart restoration uses the persisted BusyReaction intent.
func (r *inboundRecovery) deferBusyRestore(channel, ts string) func() {
	if r == nil {
		return func() {}
	}
	key, done := channel+"|"+ts, make(chan struct{})
	r.mu.Lock()
	if r.busyRemovals == nil {
		r.busyRemovals = map[string]chan struct{}{}
	}
	r.busyRemovals[key] = done
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		if r.busyRemovals[key] == done {
			delete(r.busyRemovals, key)
		}
		close(done)
		r.mu.Unlock()
	}
}

func (r *inboundRecovery) afterBusyRemoval(e inboundRecoveryEntry, restore func()) {
	r.mu.Lock()
	done := r.busyRemovals[recoveryKey(e.Inbound)]
	r.mu.Unlock()
	if done == nil {
		restore()
		return
	}
	go func() {
		<-done
		restore()
	}()
}

// restoreBusy and takeBusyBefore share r.mu so a reply either cancels the
// durable intent before restoration, or takes the newly restored registry
// mark. The latter's addDone orders its Slack removal after the add.
func (r *inboundRecovery) restoreBusy(e inboundRecoveryEntry) (chan struct{}, []busyDisplaced) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := recoveryKey(e.Inbound)
	if e.AliasSessionID != "" {
		id := e.AliasSessionID
		if e.AliasOriginalSessionID != "" {
			id = e.AliasOriginalSessionID
		}
		key += "|alias:" + id
	}
	if r.busyMarks == nil || !r.state.Entries[key].BusyReaction {
		return nil, nil
	}
	return r.busyMarks.markThread(e.Inbound.Conversation.ConversationID, e.Inbound.ReplyToMessageID, e.Inbound.ProviderMessageID, busyAskedOf(e.Inbound, e.BusyBots), true)
}

// takeBusyBefore takes the marks that an answer in thread ("" is the top of
// the channel) clears. In a thread these are the thread's own and those of the
// older messages at the top of the channel by the same person for the same
// assistant (takeOlder). The held lines go by the same rule, or a recovery
// would put the hourglass back on a message that has its answer (gp-i9lia).
func (r *inboundRecovery) takeBusyBefore(marks *busyReactionRegistry, channel, thread, cutoff string) []busyTaken {
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	asked, topTS, marked := marks.answeredBy(channel, thread)
	if r != nil && !marked && thread != "" {
		// The answered message can itself be a held line.
		for _, e := range r.state.Entries {
			msg := e.Inbound
			if e.BusyReaction && msg.Conversation.ConversationID == channel && msg.ProviderMessageID == thread && heldAtTop(msg) {
				asked, topTS = busyAskedOf(msg, e.BusyBots), thread
			}
		}
	}
	if asked.author == "" || (cutoff != "" && compareSlackTS(topTS, cutoff) >= 0) {
		topTS = ""
	}
	if r != nil {
		changed := false
		for key, e := range r.state.Entries {
			msg := e.Inbound
			inThread := thread == "" || thread == msg.ReplyToMessageID || thread == msg.ProviderMessageID
			older := topTS != "" && busyAskedOf(msg, e.BusyBots) == asked && heldAtTop(msg) && compareSlackTS(msg.ProviderMessageID, topTS) < 0
			if !e.BusyReaction || msg.Conversation.ConversationID != channel || (!inThread && !older) ||
				(cutoff != "" && compareSlackTS(msg.ProviderMessageID, cutoff) >= 0) {
				continue
			}
			e.BusyReaction = false
			r.state.Entries[key] = e
			changed = true
		}
		if changed {
			if err := r.saveLocked(); err != nil {
				r.dirty = true
				log.Printf("inbound HOLD busy completion persist: %v", err)
			}
		}
	}
	if thread == "" {
		return marks.takeConversationBefore(channel, cutoff)
	}
	return append(marks.takeBefore(channel, thread, cutoff), marks.takeOlder(channel, asked, topTS)...)
}

// heldAtTop reports whether msg is at the top of its channel, not in a thread.
func heldAtTop(msg externalInboundMessage) bool {
	return msg.ReplyToMessageID == "" || msg.ReplyToMessageID == msg.ProviderMessageID
}

// A delayed history write only clears its own intent; it cannot overwrite a
// newer receipt, completion, acknowledgement or concurrent busy-intent change.
func (r *inboundRecovery) historyWritten(key string, written inboundRecoveryEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.state.Entries[key]
	if !ok || !cur.CompletionPending || cur.ReactionReceiptGeneration != written.ReactionReceiptGeneration ||
		cur.PendingReceipt != written.PendingReceipt || cur.PendingReceiptID != written.PendingReceiptID ||
		!cur.DeliveredAt.Equal(written.DeliveredAt) || cur.ReplayBlockedReason != written.ReplayBlockedReason {
		return
	}
	cur.CompletionPending = false
	r.state.Entries[key] = compactRecoveryEntry(cur)
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound history completion persist: %v", err)
	}
}

// A returned reaction may subsequently meet the ordinary payload-rejection
// ladder. Settle its recovery mirror too, including if the snapshot write
// fails but the history append succeeds.
func (r *inboundRecovery) refuseBufferedReaction(p pendingChannelInbound, cause error) error {
	if r == nil || !p.reaction || !permanentDeliveryFailure(cause) {
		return nil
	}
	key := recoveryKey(p.inbound)
	r.mu.Lock()
	e, exists := r.state.Entries[key]
	if !exists || e.inactive() {
		r.mu.Unlock()
		return nil
	}
	e.ReplayBlockedReason = truncateReason(cause.Error())
	e.Reason = e.ReplayBlockedReason
	e.PendingReceipt, e.PendingReceiptID = false, ""
	e.NextAttemptAt, e.NextPollAt = time.Time{}, time.Time{}
	if e.DeadLetteredAt.IsZero() {
		e.DeadLetteredAt = r.now()
	}
	e.CompletionPending = true
	delete(r.queuedReactions, key)
	r.state.Entries[key] = compactRecoveryEntry(e)
	persistErr := r.saveLocked()
	r.mu.Unlock()
	historyErr := r.writeDead(e, time.Time{})
	if historyErr == nil {
		r.historyWritten(key, e)
	}
	return errors.Join(persistErr, historyErr)
}

// queueReaction runs under the channel delivery lock. The durable mirror
// owns the payload before its no-wake copy becomes eligible for piggyback.
func (r *inboundRecovery) queueReaction(key string, e inboundRecoveryEntry) error {
	if e.inactive() || e.PendingReceipt {
		return nil
	}
	e.CompletionPending = !e.DeadLetteredAt.IsZero()
	r.put(key, e)
	if e.CompletionPending {
		if err := r.writeDead(e, time.Time{}); err != nil {
			return err
		}
		r.historyWritten(key, e)
	}
	r.mu.Lock()
	e = r.state.Entries[key]
	if e.inactive() || e.PendingReceipt {
		r.mu.Unlock()
		return nil
	}
	if r.dirty {
		if err := r.saveLocked(); err != nil {
			r.mu.Unlock()
			return err
		}
	}
	if r.queuedReactions == nil {
		r.queuedReactions = map[string]bool{}
	}
	r.queuedReactions[key] = true
	r.mu.Unlock()
	p := e.pending()
	p.reactionNoWake = true
	p.inbound.originalReceiptID = e.OriginalReceiptID
	r.coalescer.restore(e.Inbound.Conversation.ConversationID, []pendingChannelInbound{p})
	return nil
}

// Buffered reactions retain a durable recovery mirror until their next real
// piggyback proves delivery. This callback runs under channel delivery ownership.
func (r *inboundRecovery) completeBufferedReactions(batch []pendingChannelInbound, receipt deliveryReceipt) {
	if r == nil {
		return
	}
	verdict, landed := receipt.verdict(true), receipt.landedUnconfirmed()
	if (verdict == receiptHeld || verdict == receiptUnconfirmed) && !landed {
		return // holdEntry will retain the new receipt, or the side lane retries.
	}
	for _, p := range batch {
		if !p.reaction {
			continue
		}
		key := recoveryKey(p.inbound)
		r.mu.Lock()
		e, exists := r.state.Entries[key]
		if !exists || !r.queuedReactions[key] {
			r.mu.Unlock()
			continue
		}
		delete(r.queuedReactions, key)
		if e.inactive() {
			r.mu.Unlock()
			continue
		}
		e.PendingReceipt, e.PendingReceiptID = false, ""
		e.NextPollAt, e.NextAttemptAt = time.Time{}, time.Time{}
		if verdict == receiptVouched || landed {
			e.DeliveredAt = r.now()
			e.Reason = "terminal handoff confirmed"
			if landed {
				e.Reason = "terminal paste confirmed; submission unconfirmed"
			}
		} else {
			e.ReplayBlockedReason = "verify by hand: buffered reaction delivery proof unavailable"
			e.Reason = e.ReplayBlockedReason
		}
		e.CompletionPending = !e.DeadLetteredAt.IsZero()
		r.state.Entries[key] = compactRecoveryEntry(e)
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound reaction completion persist: %v", err)
		}
		r.mu.Unlock()
		if e.CompletionPending {
			if err := r.writeDead(e, e.DeliveredAt); err != nil {
				log.Printf("inbound reaction completion history: %v", err)
			} else {
				r.historyWritten(key, e)
			}
		}
		if !e.DeliveredAt.IsZero() && r.finished != nil {
			r.finished(e)
		}
	}
}

func (r *inboundRecovery) resolveRecoveryAlias(e inboundRecoveryEntry) inboundRecoveryEntry {
	if e.AliasHandle != "" && !e.PendingReceipt && r.resolveAlias != nil {
		if id, ok := r.resolveAlias(e.AliasHandle); ok && id != e.AliasSessionID {
			if r.forgetAliasRoute != nil {
				r.forgetAliasRoute(e)
			}
			log.Printf("inbound replay: handle=%s session=%s -> %s", e.AliasHandle, e.AliasSessionID, id)
			if e.AliasOriginalSessionID == "" {
				e.AliasOriginalSessionID = e.AliasSessionID
			}
			e.AliasSessionID, e.TargetSessions = id, []string{id}
		}
	}
	return e
}

// The final result says the previous pending receipt is resolved. That fact
// survives a replacement POST's rejection or transport failure.
func (r *inboundRecovery) attempt(key string, e inboundRecoveryEntry, allowSend bool, polls map[string]recoveryPollResult) (deliveryReceipt, error, bool) {
	e.Inbound.trustedFilePaths = e.TrustedFilePaths
	if e.Landed {
		return deliveryReceipt{followUpLanded: true}, nil, false
	}
	if !r.gated && (e.PendingReceipt || e.DeadLetteredAt.IsZero()) {
		// Acceptance is not proof of delivery. With checking disabled,
		// retain uncertainty without another possibly duplicate POST.
		return deliveryReceipt{}, nil, false
	}
	if e.PendingReceipt && (e.PendingReceiptID == "" || r.poll == nil) {
		if r.holdBoundReached(e, r.now()) {
			return deliveryReceipt{}, errRecoveryUncertain, false
		}
		return deliveryReceipt{present: true, id: e.PendingReceiptID, status: "pending"}, nil, false
	}
	if !e.UncertainSince.IsZero() {
		return deliveryReceipt{present: true, id: e.PendingReceiptID, status: "pending"}, errRecoveryUncertain, false
	}
	if e.PendingReceiptID != "" && r.poll != nil {
		result := r.pollOnce(polls, e.PendingReceiptID)
		state, receipt, err := result.state, result.receipt, result.err
		if err == nil && state == receiptPollConcluded && r.queuedHandoffFor(e, receipt, r.now(), false) != nil {
			// The caller journals the hand-off. A split room must never
			// fall through to the replacement room POST below.
			return receipt, nil, false
		}
		if state == receiptPollConcluded && r.journal != nil {
			r.journal(e, receipt)
		}
		// A final poll may settle a delivery, never initiate another POST
		// (including an alias retarget or a reaction handoff). Check the
		// clock after I/O in case the poll itself crossed the deadline.
		verdict := receipt.verdict(r.gated)
		landed := receipt.landedUnconfirmed()
		if err == nil && state == receiptPollConcluded && (verdict == receiptVouched || landed) {
			receipt.followUpLanded = landed
			return receipt, nil, false
		}
		if r.holdBoundReached(e, r.now()) {
			return receipt, fmt.Errorf("%w at hold bound (poll=%s)", errRecoveryUncertain, state), false
		}
		if state == receiptPollConcluded && verdict == receiptHeld {
			return receipt, errRecoveryUncertain, false
		}
		// An unknown ID cannot prove the original paste never happened.
		if err != nil || state != receiptPollConcluded || verdict == receiptNoRoute {
			return deliveryReceipt{present: true, id: e.PendingReceiptID, status: "pending"}, err, false
		}
		if verdict != receiptUnconfirmed {
			return receipt, nil, false
		}
		if e.AliasHandle != "" && r.resolveAlias != nil {
			return deliveryReceipt{}, errRecoveryRetarget, true
		}
	}
	// An acknowledgement may finish while receipt polling is in flight.
	// Its durable ownership decision forbids a replacement POST.
	r.mu.Lock()
	current, exists := r.state.Entries[key]
	inactive := !exists || current.inactive()
	r.mu.Unlock()
	if inactive {
		return deliveryReceipt{}, errRecoveryInactive, false
	}
	if !e.DeadLetteredAt.IsZero() && !e.ReplayIncludeOlder && r.pastReplayAge(e.Inbound.ProviderMessageID, e.DeadLetteredAt, r.now()) {
		return deliveryReceipt{}, errRecoveryExpired, true
	}
	if e.Reaction {
		return deliveryReceipt{}, errRecoveryReaction, true
	}
	if !allowSend {
		return deliveryReceipt{}, errRecoveryOrder, true
	}
	e.Inbound.originalReceiptID = e.OriginalReceiptID
	e = e.markLate(r.now())
	if err := r.saveBeforeOffer(key); err != nil {
		return deliveryReceipt{}, err, false
	}
	e.LastHeldAnswerAt = time.Time{}
	receipt, err := r.send(e)
	if (err == nil || errors.Is(err, errDeliveryUnvouched)) && receipt.landedUnconfirmed() {
		err = nil
		if r.journal != nil && receipt.submission != nil {
			e.Submission = receipt.submission
			r.journal(e, receipt)
		}
	}
	return receipt, err, true
}

func (r *inboundRecovery) writeDead(e inboundRecoveryEntry, replayed time.Time) error {
	_, err := writeInboundDeadLetterRecords(r.deadDir, e.Inbound.Conversation.ConversationID, []inboundDeadLetterRecord{{
		DeadLetteredAt: e.DeadLetteredAt, Channel: e.Inbound.Conversation.ConversationID,
		Attempts: e.Attempts, Reason: e.Reason, Inbound: e.Inbound,
		OriginalReceiptID: e.OriginalReceiptID, TargetSessions: e.TargetSessions, ReplayedAt: replayed,
		ReceiptStateKnown:   true,
		ReplayBlockedReason: e.ReplayBlockedReason, AcknowledgedAt: e.AcknowledgedAt,
		ManualRecovery:            e.ManualRecovery,
		BusyReaction:              e.BusyReaction,
		BusyBots:                  e.BusyBots,
		ReactionReceiptGeneration: e.ReactionReceiptGeneration,
		AliasOriginalSessionID:    e.AliasOriginalSessionID,
		TrustedFilePaths:          e.TrustedFilePaths,
		PendingReceiptID:          e.PendingReceiptID, PendingReceipt: e.PendingReceipt, Submission: e.Submission, Posted: e.Posted, Parts: e.Parts, AliasSessionID: e.AliasSessionID, AliasHandle: e.AliasHandle, AliasBody: e.AliasBody, Rendered: e.Rendered, Reaction: e.Reaction}})
	return err
}

func (r *inboundRecovery) saveNotice(channel string, n inboundHoldNotice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.Notices[channel] = n
	err := r.saveLocked()
	if err != nil {
		log.Printf("inbound HOLD notice persistence: %v", err)
	}
	return err
}

func permanentNoticeError(err error) bool {
	if err == nil {
		return false
	}
	for _, code := range []string{"thread_not_found", "channel_not_found", "not_in_channel", "is_archived", "message_not_found", "cant_update_message", "edit_window_closed"} {
		if strings.Contains(err.Error(), code) {
			return true
		}
	}
	return false
}

func (r *inboundRecovery) noticeFailure(channel string, n inboundHoldNotice, err error) inboundHoldNotice {
	if n.LastError != "" && !slices.Contains(n.LoggedErrors, n.LastError) {
		n.LoggedErrors = append(n.LoggedErrors, n.LastError)
	}
	if !slices.Contains(n.LoggedErrors, err.Error()) {
		log.Printf("inbound HOLD notice: chan=%s: %v", channel, err)
		n.LoggedErrors = append(n.LoggedErrors, err.Error())
	}
	n.LastError = err.Error()
	n.NextAttemptAt = r.now().Add(retryLadderDelay(inboundHoldBackoff, n.Failures, r.ceiling))
	n.Failures++
	n.Ended = permanentNoticeError(err)
	return n
}

func holdNoticeRecorder(cfg config, deadDir string) func(string, holdNoticeReport) error {
	city := cfg.operatorMailCity()
	return func(channel string, report holdNoticeReport) error {
		id := ingestionDigest(strings.Join([]string{channel, report.Since.UTC().Format(time.RFC3339Nano), report.ThreadTS, report.MessageTS, report.Phase}, "|"))
		body := fmt.Sprintf("channel=%s thread_ts=%s message_ts=%s\n%s", channel, report.ThreadTS, report.MessageTS, report.Text)
		// A fallback is a notice, never a payload for the replay scanner.
		// One atomic file per phase also survives a failed state checkpoint.
		path := filepath.Join(deadDir, "hold-notices", id+".json")
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := sendOperatorMail(ctx, "gc", city, "slack-hold:"+id, "Slack inbound hold "+report.Phase, body, false)
		if err == nil || report.MailOnly || !ingestionNotifyDefinitelyRefused(err) {
			return err
		}
		row, err := json.Marshal(map[string]string{
			"channel": channel, "thread_ts": report.ThreadTS, "message_ts": report.MessageTS, "phase": report.Phase, "text": report.Text,
		})
		if err != nil {
			return err
		}
		_, err = companyCreateFileOnce(path, row)
		return err
	}
}

func (r *inboundRecovery) roomNoticeAllowed(channel string) bool {
	return r.notice != nil && (strings.HasPrefix(channel, "D") || slices.Contains(r.noticeRooms, channel))
}

func (n *inboundHoldNotice) queueReport(phase, text string) {
	n.Reports = append(n.Reports, holdNoticeReport{Since: n.Since, ThreadTS: n.ThreadTS, MessageTS: n.MessageTS, Phase: phase, Text: text})
}

func (r *inboundRecovery) flushNoticeReports(channel string, n inboundHoldNotice, now time.Time) {
	if r.recordNotice == nil || len(n.Reports) == 0 {
		return
	}
	if current := r.currentNotices(channel, n, now); len(current) < len(n.Reports) {
		n.Reports = current
		r.saveNotice(channel, n)
	}
	if len(n.Reports) == 0 || now.Before(n.Reports[0].NextAttemptAt) {
		return
	}
	// The recovery tick is the sole notice writer. Work on a copy so the
	// persisted snapshot remains safe to read while mail is in flight.
	n.Reports = slices.Clone(n.Reports)
	for len(n.Reports) > 0 {
		report := &n.Reports[0]
		// If the process stops in flight, the mailbox may already have
		// accepted the key. Replay must then stay with that destination.
		var err error
		if !report.MailOnly {
			intent := n
			intent.Reports = slices.Clone(n.Reports)
			intent.Reports[0].MailOnly = true
			err = r.saveNotice(channel, intent)
		}
		if err == nil {
			err = r.recordNotice(channel, *report)
			if err != nil && !ingestionNotifyDefinitelyRefused(err) {
				report.MailOnly = true
			}
		}
		if err != nil {
			if report.Failures == 0 {
				log.Printf("inbound HOLD operator report: chan=%s phase=%s: %v", channel, report.Phase, err)
			}
			report.NextAttemptAt = now.Add(retryLadderDelay(inboundHoldBackoff, report.Failures, r.ceiling))
			report.Failures++
			break
		}
		n.Reports = n.Reports[1:]
	}
	r.saveNotice(channel, n)
}

func (r *inboundRecovery) flushNoticeEdits(channel string, n inboundHoldNotice, now time.Time) inboundHoldNotice {
	var pending []holdNoticeEdit
	changed := false
	for _, edit := range n.Edits {
		if !r.roomNoticeAllowed(channel) {
			changed = true
			continue
		}
		if now.Before(edit.NextAttemptAt) && now.Before(edit.Deadline) {
			pending = append(pending, edit)
			continue
		}
		changed = true
		if _, err := r.notice(channel, edit.ThreadTS, edit.TS, edit.Text); err != nil {
			if !slices.Contains(edit.LoggedErrors, err.Error()) {
				log.Printf("inbound HOLD notice: chan=%s: %v", channel, err)
				edit.LoggedErrors = append(slices.Clone(edit.LoggedErrors), err.Error())
			}
			if !permanentNoticeError(err) && now.Before(edit.Deadline) {
				edit.NextAttemptAt = now.Add(retryLadderDelay(inboundHoldBackoff, edit.Failures, r.ceiling))
				edit.Failures++
				pending = append(pending, edit)
			}
		}
	}
	if changed {
		n.Edits = pending
		r.saveNotice(channel, n)
	}
	return n
}

// Older snapshots saved the thread but not the timestamp of the held reply.
func (n *inboundHoldNotice) restoreMessageTS(channel string, entries []inboundRecoveryEntry) {
	if n.MessageTS != "" {
		return
	}
	for _, e := range entries {
		ts := e.Inbound.ProviderMessageID
		if e.Inbound.Conversation.ConversationID == channel && e.HeldAt.Equal(n.Since) &&
			!e.Reaction && !e.Inbound.Actor.IsBot && (ts == n.ThreadTS || e.Inbound.ReplyToMessageID == n.ThreadTS) &&
			(n.MessageTS == "" || compareSlackTS(ts, n.MessageTS) < 0) {
			n.MessageTS = ts
		}
	}
}

// noticeDelay is how long a line is held before its notice goes out.
func (e inboundRecoveryEntry) noticeDelay() time.Duration {
	if e.PendingReceipt {
		return 3 * time.Minute
	}
	return time.Minute
}

// noticeThread is the thread that a notice about this line names.
func (e inboundRecoveryEntry) noticeThread() string {
	if e.Inbound.ReplyToMessageID != "" {
		return e.Inbound.ReplyToMessageID
	}
	return e.Inbound.ProviderMessageID
}

func (r *inboundRecovery) holdText(e inboundRecoveryEntry, since time.Time) string {
	action := "retrying"
	if e.PendingReceipt {
		action = "checking the outstanding delivery receipt"
	}
	return fmt.Sprintf("Delivery has been held since %s; %s for up to %s.", since.UTC().Format(time.RFC3339), action, r.bound)
}

func (r *inboundRecovery) updateNotices() {
	if r.notice == nil && r.recordNotice == nil {
		return
	}
	r.mu.Lock()
	now := r.now()
	active := map[string]inboundRecoveryEntry{}
	untold := map[string]inboundRecoveryEntry{} // a channel's oldest held line that no stall mail spoke for
	older := func(e, old inboundRecoveryEntry) bool {
		return e.HeldAt.Before(old.HeldAt) || (e.HeldAt.Equal(old.HeldAt) && compareSlackTS(e.Inbound.ProviderMessageID, old.Inbound.ProviderMessageID) < 0)
	}
	entries := make([]inboundRecoveryEntry, 0, len(r.state.Entries))
	for _, e := range r.state.Entries {
		entries = append(entries, e)
		if e.Reaction || e.Inbound.Actor.IsBot || e.inactive() || !e.DeadLetteredAt.IsZero() {
			continue
		}
		channel := e.Inbound.Conversation.ConversationID
		if old, ok := active[channel]; !ok || older(e, old) {
			active[channel] = e
		}
		if old, ok := untold[channel]; !e.StallTold && (!ok || older(e, old)) {
			untold[channel] = e
		}
	}
	notices := make(map[string]inboundHoldNotice, len(r.state.Notices))
	for channel, n := range r.state.Notices {
		notices[channel] = n
	}
	r.mu.Unlock()
	for channel, n := range notices {
		if _, ok := active[channel]; ok || n.Resolved {
			continue
		}
		if !n.HoldQueued && n.TS == "" {
			n.Resolved = true
			r.saveNotice(channel, n)
			notices[channel] = n
			continue
		}
		var latest time.Time
		dead, unknown, gateOff, paste, acknowledged := false, false, false, false, false
		unconfirmed := false
		observing := false
		for _, e := range entries {
			if e.Inbound.Conversation.ConversationID != channel || e.HeldAt.Before(n.Since) || e.Reaction || e.Inbound.Actor.IsBot {
				continue
			}
			if h := e.QueuedHandoff; h != nil && h.Initial {
				continue
			}
			if e.DeliveredAt.After(latest) {
				latest = e.DeliveredAt
			}
			if !e.AcknowledgedAt.IsZero() {
				acknowledged = true
				continue
			}
			if e.observingQueue() {
				observing = true
				break
			}
			unconfirmed = unconfirmed || e.DeliveredAt.IsZero()
			dead = dead || (!e.DeadLetteredAt.IsZero() && e.DeliveredAt.IsZero() && e.AcknowledgedAt.IsZero())
			unknown = unknown || strings.Contains(e.Reason, "proof unavailable")
			gateOff = gateOff || strings.Contains(e.Reason, "gate is off")
			paste = paste || strings.Contains(e.Reason, "submission unconfirmed")
		}
		if observing {
			// Keep an existing notice open without issuing new notices for
			// receipts that went straight to the observer.
			continue
		}
		text := fmt.Sprintf("Held since %s; handed to the session's terminal by %s, with reading unconfirmed.", n.Since.UTC().Format(time.RFC3339), latest.UTC().Format(time.RFC3339))
		if paste {
			text = fmt.Sprintf("Held since %s; pasted into the session's terminal by %s, with submission and reading unconfirmed.", n.Since.UTC().Format(time.RFC3339), latest.UTC().Format(time.RFC3339))
		}
		if latest.IsZero() || unconfirmed {
			text = "Delivery remains unconfirmed; the recorded line needs verification by hand."
		}
		if acknowledged && !unconfirmed {
			text = "The held incident was acknowledged by hand; this does not confirm terminal delivery or reading."
		}
		if dead {
			text = fmt.Sprintf("Delivery was not confirmed within %s; the recorded line may arrive late when the session accepts deliveries again.", r.bound)
		}
		if unknown {
			text = "Delivery proof is unavailable; the recorded line needs verification by hand."
		}
		if gateOff {
			text = "Receipt checking is off; delivery remains unverified and the recorded line needs verification by hand."
		}
		if r.recordNotice != nil && (!dead || r.deadLetterAlerts == nil) { // a loss has its own mail
			n.restoreMessageTS(channel, entries)
			n.queueReport("outcome", text)
		}
		if !n.Ended && !n.InternalOnly && n.TS != "" && r.roomNoticeAllowed(channel) {
			n.Edits = append(n.Edits, holdNoticeEdit{TS: n.TS, ThreadTS: n.ThreadTS, Text: text,
				Deadline: n.Since.Add(r.bound), Failures: n.Failures, LoggedErrors: n.LoggedErrors})
		}
		n.Resolved = true
		n.LastError = ""
		n.NextAttemptAt = time.Time{}
		r.saveNotice(channel, n)
		notices[channel] = n
	}
	for channel, e := range active {
		n, exists := notices[channel]
		if joined, ok := untold[channel]; ok && exists && !n.Resolved && n.StallTold && now.Sub(joined.HeldAt) >= joined.noticeDelay() {
			// The lines held at the first look were in a stall mail. This one
			// came later, and nobody was told of it.
			n.StallTold = false
			n.Reports = append(slices.Clone(n.Reports), holdNoticeReport{Since: n.Since, ThreadTS: joined.noticeThread(), MessageTS: joined.Inbound.ProviderMessageID,
				Phase: "held", Text: r.holdText(joined, joined.HeldAt)})
			r.saveNotice(channel, n)
			notices[channel] = n
		}
		if exists && !n.Resolved && (n.TS != "" || n.Ended || n.InternalOnly) {
			continue
		}
		if now.Sub(e.HeldAt) < e.noticeDelay() {
			continue
		}
		if !exists || n.Resolved {
			old := append([]string(nil), n.PreviousTS...)
			if n.TS != "" {
				old = append(old, n.TS)
			}
			n = inboundHoldNotice{Since: e.HeldAt, PreviousTS: old, MessageTS: e.Inbound.ProviderMessageID, Reports: n.Reports, Edits: n.Edits}
			n.ThreadTS = e.noticeThread()
		}
		if now.Before(n.NextAttemptAt) || n.Ended {
			continue
		}
		text := r.holdText(e, n.Since)
		if !n.HoldQueued && r.recordNotice != nil {
			n.restoreMessageTS(channel, entries)
			if _, ok := untold[channel]; ok {
				n.queueReport("held", text)
			} else {
				n.StallTold = true
			}
			n.HoldQueued = true
		}
		var ts string
		var err error
		if r.roomNoticeAllowed(channel) {
			ts, err = r.notice(channel, n.ThreadTS, "", text)
		} else {
			n.InternalOnly = true
		}
		if err != nil {
			n = r.noticeFailure(channel, n, err)
		} else {
			n.TS = ts
			n.LastError = ""
			n.NextAttemptAt = time.Time{}
		}
		r.saveNotice(channel, n)
		notices[channel] = n
	}
	for channel, n := range notices {
		n = r.flushNoticeEdits(channel, n, now)
		r.flushNoticeReports(channel, n, now)
	}
}

type inboundRecoveryCounts struct{ Held, Dead, ByHand int }

// A group receipt has no cursor. Room and alias copies of one Slack message
// share it, but a parent and each lost range of replies are separate losses.
// Keep settled rows in this check: they may explain a receipt still on disk.
func (r *inboundRecovery) canAttributeAlarmReceipt(inbound externalInboundMessage, replies unreadReplyRange) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if replies.present && replies.after == "" {
		return false
	}
	matched := !replies.present // Ordinary writes can precede import of their row.
	for _, e := range r.state.Entries {
		other := e.Inbound
		if other.Conversation.ConversationID != inbound.Conversation.ConversationID || other.ProviderMessageID != inbound.ProviderMessageID {
			continue
		}
		if deadLetterReplyRange(other, e.Reason) != replies {
			return false
		}
		matched = true
	}
	return matched
}

// outstandingLosses copies only the coordinates, times and classifications
// needed by mail. No mutable entry or payload escapes the recovery lock.
func (r *inboundRecovery) outstandingLosses(now time.Time) map[string]alarmMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	lines := make(map[string]alarmMessage)
	// Equal-class room and handle copies need a stable representative.
	slots := make([]string, 0, len(r.state.Entries))
	for slot := range r.state.Entries {
		slots = append(slots, slot)
	}
	sort.Strings(slots)
	for _, slot := range slots {
		e := r.state.Entries[slot]
		if !deadLetterReplyRange(e.Inbound, e.Reason).present && r.wasAnswered(e) {
			continue
		}
		key := recoveryKey(e.Inbound)
		m := lines[key]
		row := e.DeadLetteredAt
		if row.IsZero() {
			row = e.HeldAt
		}
		if m.row.IsZero() || row.Before(m.row) {
			m.row = row
		}
		if m.held.IsZero() || e.HeldAt.Before(m.held) {
			m.held = e.HeldAt
		}
		class := recoveryCountClass(e)
		if class > m.class {
			m.class = class
			m.channel, m.ts, m.thread = e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, e.Inbound.ReplyToMessageID
			m.replies = deadLetterReplyRange(e.Inbound, e.Reason)
			m.mailKey = deadLetterMailKey(safePathComponent(m.channel)+".jsonl", e.Inbound, m.replies)
			if m.thread == "" {
				m.thread = m.ts
			}
			m.composer = "none"
			if e.ComposerHold != nil && e.ComposerHold.State != "" {
				m.composer = e.ComposerHold.State
			}
		}
		if class >= 2 && !e.LastHeldAnswerAt.IsZero() {
			m.marked = true
		}
		lines[key] = m
	}
	for key, m := range lines {
		age := now.Sub(m.row)
		if m.class < 2 || age >= alarmRowHorizon {
			delete(lines, key)
			continue
		}
		switch {
		case m.class == 3 || r.pastReplayAge(m.ts, m.row, now):
			m.state = "hand_check"
		case m.marked:
			m.state = "retrying"
		default:
			m.state = "waiting"
		}
		lines[key] = m
	}
	return lines
}

func recoveryCountClass(e inboundRecoveryEntry) int {
	if !e.DeliveredAt.IsZero() || !e.AcknowledgedAt.IsZero() || e.Reaction || e.Inbound.Actor.IsBot {
		return 0
	}
	if e.observingQueue() {
		return 1 // the rollback guard is not a request for manual recovery
	}
	if e.ManualRecovery || e.ReplayBlockedReason != "" || (e.PendingReceipt && e.PendingReceiptID == "") {
		return 3
	}
	if !e.DeadLetteredAt.IsZero() {
		return 2
	}
	return 1
}

func (r *inboundRecovery) counts() map[string]inboundRecoveryCounts {
	out := map[string]inboundRecoveryCounts{}
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lines := map[string]int{}
	channels := map[string]string{}
	for _, e := range r.state.Entries {
		key := recoveryKey(e.Inbound)
		if class := recoveryCountClass(e); class > lines[key] {
			lines[key] = class
			channels[key] = e.Inbound.Conversation.ConversationID
		}
	}
	for key, class := range lines {
		channel := channels[key]
		c := out[channel]
		switch class {
		case 1:
			c.Held++
		case 2:
			c.Dead++
		case 3:
			c.ByHand++
		}
		out[channel] = c
	}
	return out
}

// A process counter records each human line once, independently of how often
// liveness observes it or how many channel/alias copies remain outstanding.
func (r *inboundRecovery) noteMissedLocked(e inboundRecoveryEntry) {
	if r.counted == nil {
		r.counted = map[string]bool{}
	}
	key := recoveryKey(e.Inbound)
	if recoveryCountClass(e) > 0 && !r.counted[key] {
		r.counted[key] = true
		r.missesPending++
	}
}

func (r *inboundRecovery) newlyMissed() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.state.Entries {
		r.noteMissedLocked(e)
	}
	n := r.missesPending
	r.missesPending = 0
	return n
}

func (r *inboundRecovery) acknowledge(channel, ts string) (int, error) {
	// Serialize operator acknowledgements, never recovery network calls.
	// Release the state mutex before history I/O: import takes the history
	// writer lock before the state lock. Merge only acknowledgement into
	// the latest entry afterward, preserving any in-flight receipt outcome.
	r.ackMu.Lock()
	defer r.ackMu.Unlock()
	r.mu.Lock()
	selected := map[string]inboundRecoveryEntry{}
	for key, e := range r.state.Entries {
		if e.Inbound.Conversation.ConversationID != channel || e.Inbound.ProviderMessageID != ts || !e.DeliveredAt.IsZero() || !e.AcknowledgedAt.IsZero() {
			continue
		}
		e.AcknowledgedAt = r.now()
		selected[key] = e
	}
	r.mu.Unlock()
	acknowledged := 0
	for key, e := range selected {
		if err := r.writeDead(e, time.Time{}); err != nil {
			return acknowledged, err
		}
		r.mu.Lock()
		if current, exists := r.state.Entries[key]; exists {
			if current.AcknowledgedAt.IsZero() {
				current.AcknowledgedAt = e.AcknowledgedAt
			}
			r.state.Entries[key] = current
		}
		delete(r.queuedReactions, key)
		acknowledged++
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound acknowledgement persist: %v", err)
		}
		r.mu.Unlock()
	}
	return acknowledged, nil
}

func (r *inboundRecovery) handleRedrive(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ConversationID string `json:"conversation_id"`
		Acknowledge    string `json:"acknowledge,omitempty"`
		IncludeOlder   bool   `json:"include_older,omitempty"`
		Preview        bool   `json:"preview,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&body); err != nil || body.ConversationID == "" {
		writeAdminError(w, http.StatusBadRequest, "conversation_id is required")
		return
	}
	if err := r.importDeadLetters(); err != nil {
		writeAdminError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if body.Acknowledge != "" && (body.IncludeOlder || body.Preview) {
		writeAdminError(w, http.StatusBadRequest, "acknowledge cannot be combined with replay options")
		return
	}
	if body.Acknowledge != "" {
		n, err := r.acknowledge(body.ConversationID, body.Acknowledge)
		if err != nil {
			writeAdminError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"conversation_id": body.ConversationID, "acknowledged": n})
		return
	}
	r.mu.Lock()
	count, skipped := 0, 0
	var selected []string
	var oldest time.Time
	for key, e := range r.state.Entries {
		if e.Inbound.Conversation.ConversationID != body.ConversationID || e.inactive() || e.DeadLetteredAt.IsZero() || e.PendingReceipt || e.Retiring || e.Reaction {
			continue
		}
		if !body.IncludeOlder && r.pastReplayAge(e.Inbound.ProviderMessageID, e.DeadLetteredAt, r.now()) {
			skipped++
			if oldest.IsZero() || e.DeadLetteredAt.Before(oldest) {
				oldest = e.DeadLetteredAt
			}
		} else {
			count++
			selected = append(selected, key)
		}
	}
	result := map[string]any{"conversation_id": body.ConversationID, "include_older": body.IncludeOlder, "replay_count": count, "skipped_for_age": skipped, "oldest_skipped_at": ""}
	if !oldest.IsZero() {
		result["oldest_skipped_at"] = oldest.UTC().Format(time.RFC3339)
	}
	if body.Preview {
		r.mu.Unlock()
		result["status"] = "preview"
		writeAdminJSON(w, http.StatusOK, result)
		return
	}
	for _, key := range selected {
		e := r.state.Entries[key]
		e.ReplayRequestGeneration++
		e.ReplayIncludeOlder = body.IncludeOlder
		e.NextAttemptAt = r.now()
		if e.ReplayNotBefore.After(e.NextAttemptAt) {
			e.NextAttemptAt = e.ReplayNotBefore
		}
		r.state.Entries[key] = e
	}
	if len(selected) > 0 {
		if err := r.saveLocked(); err != nil {
			r.mu.Unlock()
			writeAdminError(w, http.StatusInternalServerError, "replay queue persistence failed: "+err.Error())
			return
		}
	}
	r.manual[body.ConversationID] = true
	r.mu.Unlock()
	log.Printf("inbound replay: verb channel=%s include_older=%t replay_count=%d skipped_for_age=%d oldest=%s", body.ConversationID, body.IncludeOlder, count, skipped, result["oldest_skipped_at"])
	select {
	case r.wake <- struct{}{}:
	default:
	}
	result["status"] = "queued"
	writeAdminJSON(w, http.StatusAccepted, result)
}

// This is an adapter-authored post, deliberately outside session_publish and
// session_react. It produces no ingestionSessionAct and never adds a reaction.
func inboundHoldPoster(token string) func(string, string, string, string) (string, error) {
	return func(channel, thread, ts, text string) (string, error) {
		if ts == "" {
			resp, err := postMessageWithClient(slackAPIClient, token, slackPostMessageReq{Channel: channel, ThreadTS: thread, Text: text})
			if err != nil {
				return "", err
			}
			if !resp.OK {
				return "", fmt.Errorf("Slack hold notice: %s", resp.Error)
			}
			return resp.TS, nil
		}
		body, _ := json.Marshal(map[string]string{"channel": channel, "ts": ts, "text": text})
		req, err := http.NewRequest(http.MethodPost, slackAPIBase+"/chat.update", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := slackAPIClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		var result slackPostMessageResp
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
			return "", err
		}
		if !result.OK {
			return "", fmt.Errorf("Slack hold notice edit: %s", result.Error)
		}
		return ts, nil
	}
}

// partlyLanded reports whether gc counted some, but not all, of the line's
// bytes landed for a member.
func (receipt deliveryReceipt) partlyLanded() bool {
	for _, m := range receipt.members {
		if m.DeliveredOK && m.Delivered > 0 && !m.landedWhole() {
			return true
		}
	}
	return false
}
