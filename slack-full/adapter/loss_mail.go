package main

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Notices and mails go out while somebody can still act on them (gp-57rt3).
const (
	// holdNoticeMaxAge is the age of a line from which its hold is no news.
	holdNoticeMaxAge = 2 * time.Hour
	// lossMailMaxAge ends the tries to mail a loss. The mail at the moment of
	// the loss goes out at any age.
	lossMailMaxAge = 12 * time.Hour
	// postedSessionLooks bounds the transcripts read for one line.
	postedSessionLooks = 3
)

// deadLetterMailKey names one loss for every sender of its mail. The first
// send can be accepted without its answer coming back.
func deadLetterMailKey(file string, inbound externalInboundMessage, replies unreadReplyRange) string {
	key := "dead-letter:" + file + ":" + inbound.ProviderMessageID
	if replies.present {
		key += ":range:" + unreadReplyKey(inbound, replies)
	}
	return key
}

func unreadReplyKey(inbound externalInboundMessage, replies unreadReplyRange) string {
	return ingestionDigest(replies.thread + "|" + replies.after + "|" + inbound.DedupKey)
}

// lossUnproven reports a loss where gc never said that the line did not land.
func lossUnproven(reason string) bool {
	return strings.HasPrefix(reason, "verify by hand: ") || strings.HasPrefix(reason, "unvouched delivery held for ") ||
		strings.HasPrefix(reason, errDeliveryUnvouched.Error())
}

func (r *inboundRecovery) wasAnswered(channel, ts string) bool {
	return r != nil && r.answered != nil && r.answered(channel, ts)
}

// deadLetterAlarmSet returns the losses that are still worth a mail.
func (r *inboundRecovery) deadLetterAlarmSet(now time.Time) map[string]alarmMessage {
	lines := r.outstandingLosses(now)
	for key, m := range lines {
		// Unread replies of a thread are named by its first message, whose age
		// says nothing about them.
		if m.replies.present {
			continue
		}
		written, ok := lineWrittenAt(m.ts)
		if ok && now.Sub(written) > lossMailMaxAge || r.wasAnswered(m.channel, m.ts) {
			delete(lines, key)
		}
	}
	return lines
}

// currentNotices leaves out the notices that are no news any more: a hold whose
// outcome waits behind it, an old line, and a line that was answered.
func (r *inboundRecovery) currentNotices(channel string, reports []holdNoticeReport, now time.Time) []holdNoticeReport {
	var kept []holdNoticeReport
	for i, report := range reports {
		over := report.Phase == "held" && slices.ContainsFunc(reports[i+1:], func(later holdNoticeReport) bool {
			return later.Phase == "outcome" && later.Since.Equal(report.Since)
		})
		written, ok := lineWrittenAt(report.MessageTS)
		if !ok {
			written = report.Since
		}
		if !over && now.Sub(written) <= holdNoticeMaxAge && !r.wasAnswered(channel, report.MessageTS) {
			kept = append(kept, report)
		}
	}
	return kept
}

// arrivedUnseen settles a line that is about to be given up although nobody
// knows its session: gc can deliver a line after the adapter's post ran out of
// time. It looks where a session posted in the line's thread since.
func (r *inboundRecovery) arrivedUnseen(key string, e inboundRecoveryEntry) bool {
	if r.findPosted == nil || e.Retiring || e.Reaction || e.AliasSessionID != "" || len(e.TargetSessions) > 0 {
		return false
	}
	proof := r.findPosted(e)
	return proof != nil && r.settleEntryBySessionProof(key, proof)
}

// findPostedLine looks for a held line in the transcripts of the sessions.
func findPostedLine(cfg config, now func() time.Time, e inboundRecoveryEntry, sessions []string) *ingestionEvidence {
	copies := []inboundRecoveryEntry{e}
	if written, ok := lineWrittenAt(e.Inbound.ProviderMessageID); ok {
		// A later try carried the mark of its age.
		for _, minutes := range append([]int{3, 60}, lateLineSteps...) {
			copies = append(copies, e.markLate(written.Add(time.Duration(minutes)*time.Minute)))
		}
	}
	observer := &ingestionObserver{cfg: cfg, now: now}
	for _, session := range sessions {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		messages, _ := observer.fetchTranscript(ctx, session) // the pages read before an error count
		cancel()
		for _, posted := range copies {
			probe := recoveryIngestionProbe(cfg, posted)
			probe.TargetSessions, probe.CanonicalSessionID = []string{session}, observer.resolved[session]
			if proof := ingestionTranscriptProof(messages, probe); proof != nil {
				return proof
			}
		}
	}
	return nil
}

// answeredLine reports a line that a session reacted to or replied to. A post
// elsewhere in its thread does not count: that session may never have seen it.
func (j *inboundJournal) answeredLine(channel, ts string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, act := range j.sessionActs {
		if act.Channel == channel && (act.Kind == "reaction" && act.MessageTS == ts || act.Kind == "reply" && act.ThreadTS == ts && act.MessageTS != ts) {
			return true
		}
	}
	return false
}

// sessionsSince returns the sessions that posted in a line's thread after it,
// the latest first.
func (j *inboundJournal) sessionsSince(msg externalInboundMessage) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	last := map[string]string{}
	for _, act := range j.sessionActs {
		if act.Kind == "reply" && act.Channel == msg.Conversation.ConversationID && (act.ThreadTS == msg.ReplyToMessageID || act.ThreadTS == msg.ProviderMessageID) &&
			compareSlackTS(act.MessageTS, msg.ProviderMessageID) > 0 && (last[act.SessionID] == "" || compareSlackTS(act.MessageTS, last[act.SessionID]) > 0) {
			last[act.SessionID] = act.MessageTS
		}
	}
	sessions := make([]string, 0, len(last))
	for session := range last {
		sessions = append(sessions, session)
	}
	slices.SortFunc(sessions, func(a, b string) int {
		if c := compareSlackTS(last[b], last[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return sessions[:min(len(sessions), postedSessionLooks)]
}
