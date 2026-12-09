package main

import (
	"log"
	"path/filepath"
	"sort"
	"time"
)

func unconfirmedSubmitKey(channel, ts, receiptID string) string {
	return originKey(channel, ts) + "|" + receiptID
}

// trackUnconfirmedSubmit retains a bounded redacted payload copy for a
// delivered or landed-unconfirmed receipt until transcript ingestion confirms
// the submit or the observation bound expires and dead-letters it.
func (r *inboundRecovery) trackUnconfirmedSubmit(msg externalInboundMessage, receipt deliveryReceipt, alias ...string) {
	if r == nil || msg.Actor.IsBot || msg.Conversation.ConversationID == "" || msg.ProviderMessageID == "" {
		return
	}
	w := unconfirmedSubmitWatch{
		ReceiptID:         receipt.id,
		OriginalReceiptID: msg.originalReceiptID,
		Inbound:           redactInboundMessage(msg),
		TargetSessions:    receiptSessions(receipt),
		RecordedAt:        r.now(),
	}
	if w.OriginalReceiptID == "" {
		w.OriginalReceiptID = receipt.id
	}
	if len(alias) >= 1 {
		w.AliasSessionID = alias[0]
		if len(w.TargetSessions) == 0 && w.AliasSessionID != "" {
			w.TargetSessions = []string{w.AliasSessionID}
		}
	}
	if len(alias) >= 2 {
		w.AliasHandle = alias[1]
	}
	if len(alias) >= 3 {
		w.AliasBody = alias[2]
	}
	r.saveUnconfirmedSubmitWatch(w)
}

func (r *inboundRecovery) trackUnconfirmedSubmitEntry(e inboundRecoveryEntry, receipt deliveryReceipt) {
	if r == nil || e.Reaction || e.Inbound.Actor.IsBot || e.Inbound.Conversation.ConversationID == "" || e.Inbound.ProviderMessageID == "" {
		return
	}
	receiptID := receipt.id
	if receiptID == "" {
		receiptID = e.OriginalReceiptID
	}
	orig := e.OriginalReceiptID
	if orig == "" {
		orig = receiptID
	}
	targets := receiptSessions(receipt)
	if len(targets) == 0 {
		targets = append([]string(nil), e.TargetSessions...)
	}
	w := unconfirmedSubmitWatch{
		ReceiptID:         receiptID,
		OriginalReceiptID: orig,
		Inbound:           redactInboundMessage(e.Inbound),
		TargetSessions:    targets,
		AliasSessionID:    e.AliasSessionID,
		AliasHandle:       e.AliasHandle,
		AliasBody:         e.AliasBody,
		RecordedAt:        r.now(),
	}
	if !e.HeldAt.IsZero() {
		w.RecordedAt = e.HeldAt
	}
	r.saveUnconfirmedSubmitWatch(w)
}

func (r *inboundRecovery) saveUnconfirmedSubmitWatch(w unconfirmedSubmitWatch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.UnconfirmedSubmits == nil {
		r.state.UnconfirmedSubmits = map[string]unconfirmedSubmitWatch{}
	}
	key := unconfirmedSubmitKey(w.Inbound.Conversation.ConversationID, w.Inbound.ProviderMessageID, w.ReceiptID)
	r.state.UnconfirmedSubmits[key] = w
	r.pruneUnconfirmedSubmitsLocked(r.now())
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound unconfirmed-submit watch persist: %v", err)
	}
}

func (r *inboundRecovery) pruneUnconfirmedSubmitsLocked(now time.Time) {
	cutoff := now.Add(-ingestionLateWindow)
	for k, w := range r.state.UnconfirmedSubmits {
		if !w.RecordedAt.IsZero() && w.RecordedAt.Before(cutoff) {
			delete(r.state.UnconfirmedSubmits, k)
		}
	}
	if len(r.state.UnconfirmedSubmits) <= maxUnconfirmedSubmitWatches {
		return
	}
	type aged struct {
		key string
		at  time.Time
	}
	items := make([]aged, 0, len(r.state.UnconfirmedSubmits))
	for k, w := range r.state.UnconfirmedSubmits {
		items = append(items, aged{key: k, at: w.RecordedAt})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].at.Equal(items[j].at) {
			return items[i].at.Before(items[j].at)
		}
		return items[i].key < items[j].key
	})
	for i := 0; i < len(items)-maxUnconfirmedSubmitWatches; i++ {
		delete(r.state.UnconfirmedSubmits, items[i].key)
	}
}

func (r *inboundRecovery) findUnconfirmedSubmitLocked(channel, ts, receiptID, origReceiptID string) (string, unconfirmedSubmitWatch, bool) {
	if len(r.state.UnconfirmedSubmits) == 0 {
		return "", unconfirmedSubmitWatch{}, false
	}
	if key := unconfirmedSubmitKey(channel, ts, receiptID); receiptID != "" {
		if w, ok := r.state.UnconfirmedSubmits[key]; ok {
			return key, w, true
		}
	}
	if key := unconfirmedSubmitKey(channel, ts, origReceiptID); origReceiptID != "" {
		if w, ok := r.state.UnconfirmedSubmits[key]; ok {
			return key, w, true
		}
	}
	var matchedKey string
	var matched unconfirmedSubmitWatch
	for k, w := range r.state.UnconfirmedSubmits {
		if w.Inbound.Conversation.ConversationID != channel || w.Inbound.ProviderMessageID != ts {
			continue
		}
		if receiptID != "" && w.ReceiptID != "" && w.ReceiptID != receiptID && w.OriginalReceiptID != receiptID {
			continue
		}
		if matchedKey == "" || k < matchedKey {
			matchedKey, matched = k, w
		}
	}
	return matchedKey, matched, matchedKey != ""
}

func (r *inboundRecovery) clearUnconfirmedSubmit(channel, ts, receiptID string) {
	if r == nil || channel == "" || ts == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for k, w := range r.state.UnconfirmedSubmits {
		if w.Inbound.Conversation.ConversationID != channel || w.Inbound.ProviderMessageID != ts {
			continue
		}
		if receiptID != "" && w.ReceiptID != "" && w.ReceiptID != receiptID && w.OriginalReceiptID != receiptID {
			continue
		}
		delete(r.state.UnconfirmedSubmits, k)
		changed = true
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound unconfirmed-submit clear persist: %v", err)
		}
	}
}

// deadLetterUnconfirmedSubmit turns an uningested delivered or landed-pending
// watch into a durable dead letter with ReplayBlockedReason and raises ONE
// deduplicated mayor mail through deadLetterAlerts + deadLetterAlarm.
func (r *inboundRecovery) deadLetterUnconfirmedSubmit(rec inboundJournalRecord, reason string) (bool, error) {
	if r == nil || r.deadDir == "" {
		return false, nil
	}
	r.mu.Lock()
	watchKey, watch, found := r.findUnconfirmedSubmitLocked(rec.Channel, rec.MessageTS, rec.ReceiptID, rec.OriginalReceiptID)
	if !found {
		r.mu.Unlock()
		return false, nil
	}
	entryKey := recoveryKey(watch.Inbound)
	if watch.AliasSessionID != "" {
		entryKey += "|alias:" + watch.AliasSessionID
	}
	existing, hasExisting := r.state.Entries[entryKey]
	if hasExisting && (!existing.DeadLetteredAt.IsZero() || !existing.AcknowledgedAt.IsZero()) {
		delete(r.state.UnconfirmedSubmits, watchKey)
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound unconfirmed-submit cleanup persist: %v", err)
		}
		r.mu.Unlock()
		return true, nil
	}
	now := r.now()
	heldAt := watch.RecordedAt
	if heldAt.IsZero() {
		heldAt = now
	}
	origReceipt := watch.OriginalReceiptID
	if origReceipt == "" {
		origReceipt = rec.ReceiptID
	}
	targets := append([]string(nil), watch.TargetSessions...)
	if len(targets) == 0 {
		targets = append([]string(nil), rec.TargetSessions...)
	}
	entry := inboundRecoveryEntry{
		Inbound:             watch.Inbound,
		OriginalReceiptID:   origReceipt,
		TargetSessions:      targets,
		AliasSessionID:      watch.AliasSessionID,
		AliasHandle:         watch.AliasHandle,
		AliasBody:           watch.AliasBody,
		HeldAt:              heldAt,
		DeadLetteredAt:      now,
		ReplayBlockedReason: reason,
		Reason:              reason,
	}
	if hasExisting {
		if !existing.HeldAt.IsZero() {
			entry.HeldAt = existing.HeldAt
		}
		if existing.OriginalReceiptID != "" {
			entry.OriginalReceiptID = existing.OriginalReceiptID
		}
		entry.Attempts = existing.Attempts
		if existing.AliasOriginalSessionID != "" {
			entry.AliasOriginalSessionID = existing.AliasOriginalSessionID
		}
	}
	r.mu.Unlock()

	if err := r.writeDead(entry, time.Time{}); err != nil {
		return false, err
	}

	r.mu.Lock()
	if cur, exists := r.state.Entries[entryKey]; exists && !cur.AcknowledgedAt.IsZero() {
		entry.AcknowledgedAt = cur.AcknowledgedAt
	}
	r.state.Entries[entryKey] = compactRecoveryEntry(entry)
	r.noteMissedLocked(entry)
	delete(r.state.UnconfirmedSubmits, watchKey)
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound unconfirmed-submit dead-letter persist: %v", err)
	}
	r.mu.Unlock()

	if entry.AcknowledgedAt.IsZero() {
		path := filepath.Join(r.deadDir, safePathComponent(entry.Inbound.Conversation.ConversationID)+".jsonl")
		r.deadLetterAlerts.notify(path, entry.Inbound, deadLetterMailReason(entry.Reason))
		log.Printf("inbound unsubmitted paste: LOSS chan=%s ts=%s receipt=%s dead-lettered file=%s",
			entry.Inbound.Conversation.ConversationID, entry.Inbound.ProviderMessageID, receiptLogID(entry.OriginalReceiptID), path)
	}
	return true, nil
}
