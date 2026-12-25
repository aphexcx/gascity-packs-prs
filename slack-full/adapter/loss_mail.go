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
	// maxPostedLooks is the most sessions of a channel whose transcripts are
	// read for one line. The hold loop waits for them.
	maxPostedLooks = 3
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

// wasAnswered reports a line that every session it was meant for reacted to or
// replied to. One session's answer does not speak for another one's lost copy.
func (r *inboundRecovery) wasAnswered(e inboundRecoveryEntry) bool {
	sessions := e.TargetSessions
	if e.AliasSessionID != "" {
		sessions = []string{e.AliasSessionID}
	} else if len(sessions) == 0 && r.knownSessions != nil {
		sessions = r.knownSessions(e.Inbound.Conversation.ConversationID)
	}
	return len(sessions) > 0 && r.answered != nil && r.answered(e.Inbound, sessions)
}

// deadLetterAlarmSet returns the losses that are still worth a mail.
func (r *inboundRecovery) deadLetterAlarmSet(now time.Time) map[string]alarmMessage {
	lines := r.outstandingLosses(now)
	for key, m := range lines {
		// Unread replies of a thread are named by its first message, whose age
		// says nothing about them.
		if written, ok := lineWrittenAt(m.ts); ok && !m.replies.present && now.Sub(written) > lossMailMaxAge {
			delete(lines, key)
		}
	}
	return lines
}

// currentNotices leaves out the notices that are no news any more: a hold whose
// outcome waits behind it, an old line, and a line that was answered.
func (r *inboundRecovery) currentNotices(channel string, reports []holdNoticeReport, now time.Time) []holdNoticeReport {
	answered := map[string]bool{}
	r.mu.Lock()
	for _, e := range r.state.Entries {
		if ts := e.Inbound.ProviderMessageID; e.Inbound.Conversation.ConversationID == channel {
			all, seen := answered[ts]
			answered[ts] = (all || !seen) && r.wasAnswered(e)
		}
	}
	r.mu.Unlock()
	var kept []holdNoticeReport
	for i, report := range reports {
		over := report.Phase == "held" && slices.ContainsFunc(reports[i+1:], func(later holdNoticeReport) bool {
			return later.Phase == "outcome" && later.Since.Equal(report.Since)
		})
		written, ok := lineWrittenAt(report.MessageTS)
		if !ok {
			written = report.Since
		}
		if !over && now.Sub(written) <= holdNoticeMaxAge && !answered[report.MessageTS] {
			kept = append(kept, report)
		}
	}
	return kept
}

// arrivedUnseen settles a line whose posts named no session, when the sessions
// of its channel have it: gc can deliver a line after the adapter's post ran
// out of time.
func (r *inboundRecovery) arrivedUnseen(key string, e inboundRecoveryEntry) bool {
	if r.findPosted == nil || e.Retiring || e.Reaction || e.AliasSessionID != "" || len(e.TargetSessions) > 0 {
		return false
	}
	proof := r.findPosted(e)
	return proof != nil && r.settleEntryBySessionProof(key, proof)
}

// findPostedLine looks for a held line in the transcripts of the sessions. All
// of them must have it, or one copy would hide another session's loss. That is
// why this look, and no other, takes the earlier copies too: the others end a
// line at the first session that has it. A deleted message has none, because the
// session still has to hear of the deletion.
func findPostedLine(cfg config, now func() time.Time, e inboundRecoveryEntry, sessions []string) (proof *ingestionEvidence) {
	if len(sessions) > maxPostedLooks {
		return nil
	}
	observer := &ingestionObserver{cfg: cfg, now: now}
	probes := []inboundJournalRecord{recoveryIngestionProbe(cfg, e)}
	if e.Inbound.Text != deletedBySenderNotice {
		for _, c := range e.Posted {
			p := probes[0]
			p.MessageTS, p.ThreadTS, p.PayloadSHA256 = c.MessageTS, c.ThreadTS, c.SHA256
			probes = append(probes, p)
		}
	}
	for _, session := range sessions {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		messages, _ := observer.fetchTranscript(ctx, session) // the pages read before an error count
		cancel()
		proof = nil
		for _, probe := range probes {
			probe.TargetSessions, probe.CanonicalSessionID = []string{session}, observer.resolved[session]
			if proof = ingestionTranscriptProof(messages, probe); proof != nil {
				break
			}
		}
		if proof == nil {
			return nil
		}
	}
	return proof
}

// channelDelivery is what the journal knows of a channel's last delivery.
type channelDelivery struct {
	at        time.Time // when its row was written
	messageTS string
	sessions  []string
}

// noteChannelSessionsLocked remembers which sessions a channel's last delivery
// was for, also the ones it missed. Only a row of the delivery itself counts:
// the ingestion observer appends further ones, each for one session. The
// conclusion of an older line does not outdo a newer delivery, nor does an old
// row that is read again from the files. Caller holds j.mu.
func (j *inboundJournal) noteChannelSessionsLocked(r inboundJournalRecord) {
	if r.ProofKind != "extmsg" || r.Phase != "accepted" && r.Phase != "concluded" || len(r.TargetSessions) == 0 {
		return
	}
	last, known := j.channelDeliveries[r.Channel]
	if known && (r.TS.Before(last.at) || r.Phase == "concluded" && compareSlackTS(r.MessageTS, last.messageTS) < 0) {
		return
	}
	if j.channelDeliveries == nil {
		j.channelDeliveries = map[string]channelDelivery{}
	}
	j.channelDeliveries[r.Channel] = channelDelivery{at: r.TS, messageTS: r.MessageTS, sessions: r.TargetSessions}
}

func (j *inboundJournal) sessionsOf(channel string) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.channelDeliveries[channel].sessions
}

// answeredBy reports a line that each of the sessions reacted to or replied to.
// A post elsewhere in its thread does not count: that session may never have
// seen the line.
func (j *inboundJournal) answeredBy(msg externalInboundMessage, sessions []string) bool {
	ts := msg.ProviderMessageID
	answered := map[string]bool{}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, act := range j.sessionActs {
		if act.Channel == msg.Conversation.ConversationID && (act.Kind == "reaction" && act.MessageTS == ts || act.Kind == "reply" && act.ThreadTS == ts && act.MessageTS != ts) {
			answered[act.SessionID] = true
		}
	}
	return !slices.ContainsFunc(sessions, func(session string) bool { return !answered[session] })
}
