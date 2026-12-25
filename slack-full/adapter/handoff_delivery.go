package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

const maxHandoffCarryRedeliveries = 3

// inboundHandoffCarry retains the private payload of a delivered inbound until
// session-side ingestion proof settles it (or ingestionLateWindow expires).
// Never stored in the text-free inbound journal and never counted as a HOLD or
// dead letter; exists solely so a message accepted while a session's old
// conversation is handing off reaches the successor conversation exactly once.
type inboundHandoffCarry struct {
	Provider           string                 `json:"provider,omitempty"`
	Channel            string                 `json:"channel"`
	MessageTS          string                 `json:"message_ts"`
	ThreadTS           string                 `json:"thread_ts,omitempty"`
	PayloadSHA256      string                 `json:"payload_sha256"`
	ProofKind          string                 `json:"proof_kind"`
	ReceiptID          string                 `json:"receipt_id,omitempty"`
	OriginalReceiptID  string                 `json:"original_receipt_id,omitempty"`
	TargetSession      string                 `json:"target_session"`
	DirectBody         string                 `json:"direct_body,omitempty"`
	Inbound            externalInboundMessage `json:"inbound"`
	TrustedFilePaths   []string               `json:"trusted_file_paths,omitempty"`
	DeliveredAt        time.Time              `json:"delivered_at"`
	ObservedConvID     string                 `json:"observed_conv_id,omitempty"`
	ObservedEnding     bool                   `json:"observed_ending,omitempty"`
	RedeliveredConvID  string                 `json:"redelivered_conv_id,omitempty"`
	RedeliveredAt      time.Time              `json:"redelivered_at,omitempty"`
	RedeliveredCount   int                    `json:"redelivered_count,omitempty"`
	RedeliveredReceipt string                 `json:"redelivered_receipt,omitempty"`
	// RedeliveryPending marks a carry post gc answered pending: the carry
	// polls its receipt (RedeliveredReceipt) until gc concludes it, and a
	// refusal gives the conversation back to the carry.
	RedeliveryPending bool `json:"redelivery_pending,omitempty"`
	// RedeliveryNextAt paces the next post after a refused one and the
	// polls of a pending one.
	RedeliveryNextAt time.Time `json:"redelivery_next_at,omitempty"`
	// BatchMessageTS names the other Slack messages a coalesced envelope
	// carries (its injection windows), so that a sender's deletion of any of
	// them redacts the carry's copy (redact).
	BatchMessageTS []string `json:"batch_message_ts,omitempty"`
	// RedeliveryQueued marks a carry post gc answered with its queue
	// (pending, nothing landed: "do not resend"). gc drains that copy into
	// whatever conversation the session has next, so the carry posts the
	// line no more, across conversations and restarts, until gc concludes
	// the post refused (gp-hsf0).
	RedeliveryQueued bool `json:"redelivery_queued,omitempty"`
	// BatchSpans locate each coalesced member's own text in Inbound.Text,
	// so that a sender's deletion redacts that member's text alone and the
	// others still reach the successor (gp-hsf0). Without them (a copy
	// that is no coalesced block, or whose offsets no longer fit) a
	// deletion redacts the whole copy.
	BatchSpans []batchMemberSpan `json:"batch_spans,omitempty"`
	// CarriedProofKind and CarriedSHA256 are the proof kind and payload
	// digest of the copy the carry last posted: what was carried. A copy a
	// deletion rewrote can never match the digest of the bytes gc first
	// took, which the journal row keeps, so its successor's copy is proven
	// by these (carriedProofRecord, gp-q83hk).
	CarriedProofKind string `json:"carried_proof_kind,omitempty"`
	CarriedSHA256    string `json:"carried_sha256,omitempty"`
}

// batchMemberSpan is one coalesced member's own text in an envelope's text:
// the bytes [Start, End), recorded where formatCoalescedBlock writes it, so
// that nothing reads member boundaries out of sender text.
type batchMemberSpan struct {
	TS      string `json:"ts"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Deleted bool   `json:"deleted,omitempty"`
}

// shiftBatchSpans moves spans by the bytes put in front of their text.
func shiftBatchSpans(spans []batchMemberSpan, by int) []batchMemberSpan {
	if len(spans) == 0 {
		return nil
	}
	out := append([]batchMemberSpan(nil), spans...)
	for i := range out {
		out[i].Start += by
		out[i].End += by
	}
	return out
}

// redactBatchMember puts the deletion notice in place of member ts's text
// and shifts the spans after it. ok is false when the spans do not fit text
// in order or name no member ts; the caller then redacts the whole text.
func redactBatchMember(text string, spans []batchMemberSpan, ts string) (string, []batchMemberSpan, bool) {
	if !batchSpansFit(text, spans) {
		return text, spans, false
	}
	at := slices.IndexFunc(spans, func(s batchMemberSpan) bool { return s.TS == ts })
	if at < 0 {
		return text, spans, false
	}
	out := append([]batchMemberSpan(nil), spans...)
	s := out[at]
	if s.Deleted {
		return text, out, true
	}
	text = text[:s.Start] + deletedBySenderNotice + text[s.End:]
	delta := len(deletedBySenderNotice) - (s.End - s.Start)
	out[at].End, out[at].Deleted = s.Start+len(deletedBySenderNotice), true
	for i := at + 1; i < len(out); i++ {
		out[i].Start += delta
		out[i].End += delta
	}
	return text, out, true
}

// batchSpansFit reports whether spans locate members of text, in order.
func batchSpansFit(text string, spans []batchMemberSpan) bool {
	prev := 0
	for _, s := range spans {
		if s.Start < prev || s.End < s.Start || s.End > len(text) {
			return false
		}
		prev = s.End
	}
	return len(spans) > 0
}

// transformBatchText applies f to text, member by member: to each member's
// own text and to the text between them, so the spans of the result still
// locate each member (gp-q83hk). The text it returns is always f(text); the
// spans are nil when they did not fit text, or when f applied piece by
// piece is not f applied whole (a change that crosses a member's edge):
// no span of the result could then be trusted.
func transformBatchText(text string, spans []batchMemberSpan, f func(string) string) (string, []batchMemberSpan) {
	whole := f(text)
	if !batchSpansFit(text, spans) {
		return whole, nil
	}
	var b strings.Builder
	out := make([]batchMemberSpan, len(spans))
	prev := 0
	for i, s := range spans {
		b.WriteString(f(text[prev:s.Start]))
		start := b.Len()
		b.WriteString(f(text[s.Start:s.End]))
		out[i] = batchMemberSpan{TS: s.TS, Start: start, End: b.Len(), Deleted: s.Deleted}
		prev = s.End
	}
	b.WriteString(f(text[prev:]))
	if b.String() != whole {
		return whole, nil
	}
	return whole, out
}

// redactBatchText is the inbound redactor applied to msg's text, with spans
// that still locate its members (redactInboundMessage's text).
func redactBatchText(msg externalInboundMessage) (string, []batchMemberSpan) {
	return transformBatchText(msg.Text, msg.batchSpans, func(s string) string { return redactAttachmentText(s, msg) })
}

// batchSpansIn locates msg's members in rendered, a direct body rendered
// from msg (formatRoomReminder, renderAliasDispatch): the envelope's text
// stands in it exactly once, as it is or as those renderers print it
// (redacted, then markup boundaries neutralized). It returns nil when no
// such form stands in it exactly once (gp-q83hk).
func batchSpansIn(rendered string, msg externalInboundMessage) []batchMemberSpan {
	if len(msg.batchSpans) == 0 {
		return nil
	}
	for _, f := range []func(string) string{
		func(s string) string { return s },
		func(s string) string { return redactAttachmentText(s, msg) },
		func(s string) string { return neutralizeMarkupBoundaries(redactAttachmentText(s, msg)) },
	} {
		text, spans := transformBatchText(msg.Text, msg.batchSpans, f)
		if spans == nil {
			continue
		}
		at := strings.Index(rendered, text)
		if at < 0 || strings.Contains(rendered[at+1:], text) {
			continue
		}
		return shiftBatchSpans(spans, at)
	}
	return nil
}

// carriesMessage reports whether the carry's copy holds the Slack message
// ts of channel: the envelope's own or a coalesced member's.
func (c inboundHandoffCarry) carriesMessage(channel, ts string) bool {
	return c.Channel == channel && (c.MessageTS == ts || slices.Contains(c.BatchMessageTS, ts))
}

// batchMessageTS lists the Slack messages msg's injection windows name
// besides its own.
func batchMessageTS(msg externalInboundMessage) []string {
	var out []string
	for _, w := range msg.injectionWindows {
		if w.MessageTS != "" && w.MessageTS != msg.ProviderMessageID && !slices.Contains(out, w.MessageTS) {
			out = append(out, w.MessageTS)
		}
	}
	return out
}

// transcriptConversationInfo summarizes conversation identity, readiness,
// handoff/exit signals, and completed turns across chronological transcript
// entries for one session bead.
type transcriptConversationInfo struct {
	convID               string
	earliestTS           time.Time
	ready                bool
	ending               bool
	lastCompletedTurnIdx int
	endingByConv         map[string]bool
	lastTurnByConv       map[string]int
}

func (info transcriptConversationInfo) endingFor(convID string) bool {
	if convID != "" && len(info.endingByConv) > 0 {
		return info.endingByConv[convID]
	}
	return info.ending
}

func (info transcriptConversationInfo) completedTurnAfter(convID string, idx int) bool {
	if convID != "" && len(info.lastTurnByConv) > 0 {
		last, ok := info.lastTurnByConv[convID]
		return ok && last > idx
	}
	return info.lastCompletedTurnIdx > idx
}

func flattenTranscriptPages(pages [][]json.RawMessage) []json.RawMessage {
	total := 0
	for _, p := range pages {
		total += len(p)
	}
	out := make([]json.RawMessage, 0, total)
	for i := len(pages) - 1; i >= 0; i-- {
		out = append(out, pages[i]...)
	}
	return out
}

func analyzeTranscript(messages []json.RawMessage) transcriptConversationInfo {
	info := transcriptConversationInfo{
		lastCompletedTurnIdx: -1,
		endingByConv:         map[string]bool{},
		lastTurnByConv:       map[string]int{},
	}
	type pendingHandoffCall struct {
		toolUseID string
		convID    string
	}
	var handoffCalls []pendingHandoffCall
	failedToolUses := map[string]bool{}
	var firstRaw json.RawMessage
	var firstUUID string

	for idx, raw := range messages {
		var entry struct {
			Type        string    `json:"type"`
			UUID        string    `json:"uuid"`
			SessionID   string    `json:"sessionId"`
			SessionID2  string    `json:"session_id"`
			Timestamp   time.Time `json:"timestamp"`
			IsSidechain bool      `json:"isSidechain"`
			Message     struct {
				Role       string          `json:"role"`
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
			Payload struct {
				Type string `json:"type"`
				Role string `json:"role"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		if len(firstRaw) == 0 {
			firstRaw = raw
		}
		if firstUUID == "" && entry.UUID != "" {
			firstUUID = entry.UUID
		}
		conv := entry.SessionID
		if conv == "" {
			conv = entry.SessionID2
		}
		if info.convID == "" && conv != "" {
			info.convID = conv
		}
		if !entry.Timestamp.IsZero() && (info.earliestTS.IsZero() || entry.Timestamp.Before(info.earliestTS)) {
			info.earliestTS = entry.Timestamp
		}
		if entry.Type == "cost-state" {
			info.ending = true
			if conv != "" {
				info.endingByConv[conv] = true
			}
			continue
		}
		if entry.IsSidechain {
			continue
		}
		switch entry.Type {
		case "response_item":
			if entry.Payload.Type == "message" && entry.Payload.Role == "user" {
				info.ready = true
			}
		case "assistant":
			info.ready = true
			if entry.Message.StopReason == "end_turn" || entry.Message.StopReason == "stop_sequence" {
				info.lastCompletedTurnIdx = idx
				if conv != "" {
					info.lastTurnByConv[conv] = idx
				}
			}
			var blocks []struct {
				Type  string `json:"type"`
				ID    string `json:"id"`
				Name  string `json:"name"`
				Input struct {
					Command string `json:"command"`
				} `json:"input"`
			}
			if json.Unmarshal(entry.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "tool_use" && isShellToolName(b.Name) && commandRequestsRestart(b.Input.Command) {
						handoffCalls = append(handoffCalls, pendingHandoffCall{toolUseID: b.ID, convID: conv})
					}
				}
			}
		case "user":
			if entry.Message.Role != "user" {
				continue
			}
			var text string
			if json.Unmarshal(entry.Message.Content, &text) == nil {
				if strings.TrimSpace(text) != "" {
					info.ready = true
				}
				continue
			}
			var blocks []struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				ToolUseID string          `json:"tool_use_id"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
			}
			if json.Unmarshal(entry.Message.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					info.ready = true
				}
				if b.Type == "tool_result" {
					if b.IsError {
						if b.ToolUseID != "" {
							failedToolUses[b.ToolUseID] = true
						}
						continue
					}
					if toolResultRequestsRestart(b.Content) {
						info.ending = true
						if conv != "" {
							info.endingByConv[conv] = true
						}
					}
				}
			}
		}
	}
	for _, call := range handoffCalls {
		if call.toolUseID != "" && failedToolUses[call.toolUseID] {
			continue
		}
		info.ending = true
		if call.convID != "" {
			info.endingByConv[call.convID] = true
		}
	}
	if info.convID == "" && len(messages) > 0 {
		id := firstUUID
		if id == "" {
			id = ingestionDigest(string(firstRaw))
		}
		info.convID = "first:" + id + ":" + info.earliestTS.UTC().Format(time.RFC3339Nano)
	}
	return info
}

func isShellToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "exec", "run_command":
		return true
	default:
		return false
	}
}

// commandRequestsRestart reports whether a shell command invokes `gc handoff`
// or `gc session restart` in any chained command segment.
func commandRequestsRestart(cmd string) bool {
	if cmd == "" {
		return false
	}
	replacer := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	for _, seg := range strings.Split(replacer.Replace(cmd), "\n") {
		fields := strings.Fields(seg)
		for len(fields) > 0 && isShellEnvAssignment(fields[0]) {
			fields = fields[1:]
		}
		if len(fields) > 0 && fields[0] == "exec" {
			fields = fields[1:]
		}
		if len(fields) < 2 {
			continue
		}
		bin := fields[0]
		if slash := strings.LastIndex(bin, "/"); slash >= 0 {
			bin = bin[slash+1:]
		}
		if bin != "gc" {
			continue
		}
		if fields[1] == "handoff" {
			return true
		}
		if fields[1] == "session" && len(fields) >= 3 && fields[2] == "restart" {
			return true
		}
	}
	return false
}

func isShellEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !(i > 0 && isDigit) {
			return false
		}
	}
	return true
}

func toolResultRequestsRestart(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return stringsContainsRestartSignal(text)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "text" && stringsContainsRestartSignal(b.Text) {
				return true
			}
		}
	}
	return false
}

func stringsContainsRestartSignal(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "requesting restart") &&
		(strings.Contains(lower, "handoff:") || strings.Contains(lower, "handoff") || strings.Contains(lower, "restart"))
}

func isDeferredReminderHook(hookEvent, hookName string) bool {
	for _, ev := range []string{"UserPromptSubmit", "SessionStart", "PreToolUse", "PostToolUse"} {
		if hookEvent == ev || hookName == ev || strings.HasPrefix(hookName, ev+":") {
			return true
		}
	}
	return false
}

// ingestionMatchesDeferred matches a deferred-reminder block injected by a
// Claude Code hook_success attachment (`gc nudge drain --inject`), keeping the
// same provider/channel, message/thread ID, and full payload SHA-256 contract
// as ingestionMatches.
func ingestionMatchesDeferred(text string, r inboundJournalRecord) bool {
	if ingestionMatches(text, r) {
		return true
	}
	const open = "<system-reminder>"
	const close = "</system-reminder>"
	provider := r.Provider
	if provider == "" {
		provider = "slack"
	}
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], open)
		if i < 0 {
			break
		}
		i += offset
		offset = i + len(open)
		end := strings.Index(text[offset:], close)
		if end < 0 {
			continue
		}
		block := text[i : offset+end+len(close)]
		if !strings.HasPrefix(block, open+"\nYou have ") || !strings.Contains(block, "deferred reminder") {
			continue
		}
		if r.ProofKind == "session" {
			if ingestionMatchesDeferredSessionBlock(block, r.PayloadSHA256) {
				return true
			}
			continue
		}
		if r.ProofKind != "extmsg" {
			continue
		}
		for _, env := range extmsgEnvelopes {
			if ingestionDeferredItemMatches(block, env.header(provider, r.Channel), env.footer(r.MessageTS, r.ThreadTS), close, r) {
				return true
			}
		}
	}
	return false
}

// ingestionDeferredItemMatches looks in a deferred-reminder block for the
// extmsg item that starts with needle, right after a "- [session]" marker,
// whose footer (footerPrefix) names r's line and whose text before it carries
// r's payload.
func ingestionDeferredItemMatches(block, needle, footerPrefix, close string, r inboundJournalRecord) bool {
	for pos := 0; pos < len(block); {
		rel := strings.Index(block[pos:], needle)
		if rel < 0 {
			break
		}
		start := pos + rel
		pos = start + len(needle)
		// Require the deferred-nudge `[session]` marker immediately before the reminder header.
		prefix := block[:start]
		trimmedPrefix := strings.TrimRight(prefix, " \t\r\n")
		if !strings.HasSuffix(trimmedPrefix, "- [session]") {
			continue
		}
		body := block[pos:]
		for fpos := 0; fpos < len(body); {
			frel := strings.Index(body[fpos:], footerPrefix)
			if frel < 0 {
				break
			}
			last := fpos + frel
			after := body[last+len(footerPrefix):]
			fpos = last + len(footerPrefix)
			if !strings.HasPrefix(after, "\n\n") && !strings.HasPrefix(after, "\n"+close) && !strings.HasPrefix(after, close) {
				continue
			}
			for _, kind := range []string{"human", "agent"} {
				separator := " (" + kind + "): "
				for from := 0; from < last; {
					n := strings.Index(body[from:last], separator)
					if n < 0 || strings.Contains(body[:from+n], "\n") {
						break
					}
					actorEnd := from + n + len(separator)
					if ingestionDigest(body[actorEnd:last]) == r.PayloadSHA256 {
						return true
					}
					from = actorEnd
				}
			}
		}
	}
	return false
}

func ingestionMatchesDeferredSessionBlock(block, wantSHA string) bool {
	const marker = "\n- [session]"
	for pos := 0; pos < len(block); {
		rel := strings.Index(block[pos:], marker)
		if rel < 0 {
			break
		}
		itemStart := pos + rel + len(marker)
		pos = itemStart
		rest := strings.TrimLeft(block[itemStart:], " \t\r\n")
		candidates := []string{rest}
		if end := strings.Index(rest, "\n\nHandle them after this turn."); end >= 0 {
			candidates = append(candidates, rest[:end])
		}
		if end := strings.Index(rest, "\n\n- ["); end >= 0 {
			candidates = append(candidates, rest[:end])
		}
		if end := strings.Index(rest, "\n</system-reminder>"); end >= 0 {
			candidates = append(candidates, rest[:end])
		}
		for _, c := range candidates {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			if ingestionDigest(c) == wantSHA || ingestionDigest("<system-reminder>\n"+c+"\n</system-reminder>") == wantSHA {
				return true
			}
		}
	}
	return false
}

// ingestionTranscriptProof checks chronological transcript entries for proof of
// r. In an ending/restarting conversation, a queued_command attachment only
// counts if that same conversation subsequently completes a turn (end_turn or
// stop_sequence) after it.
func ingestionTranscriptProof(messages []json.RawMessage, r inboundJournalRecord) *ingestionEvidence {
	info := analyzeTranscript(messages)
	for idx, raw := range messages {
		proof, kind, convID := ingestionEntryProof(raw, r)
		if proof == nil {
			continue
		}
		if kind == "queued_command" && info.endingFor(convID) && !info.completedTurnAfter(convID, idx) {
			continue
		}
		return proof
	}
	return nil
}

func receiptHandoffSessions(receipt deliveryReceipt) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range receipt.members {
		if m.SessionID == "" {
			continue
		}
		if (receiptStatusPositive(m.Status) && !m.shortfall()) ||
			(m.Status == "" && receiptStatusPositive(receipt.status) && !receipt.shortfall()) ||
			(receiptStatusPending(m.Status) && m.landedWhole()) {
			if !seen[m.SessionID] {
				seen[m.SessionID] = true
				out = append(out, m.SessionID)
			}
		}
	}
	if len(out) == 0 && receipt.targetSessionID != "" &&
		((receiptStatusPositive(receipt.status) && !receipt.shortfall()) || receipt.landedUnconfirmed()) {
		out = append(out, receipt.targetSessionID)
	}
	return out
}

func (r *inboundRecovery) rememberHandoffCarry(cfg config, msg externalInboundMessage, receipt deliveryReceipt, directSession, directBody string) {
	if r == nil || cfg.inboundJournal == nil || ingestionObserverDisabled() {
		return
	}
	if msg.Conversation.ConversationID == "" || msg.ProviderMessageID == "" {
		return
	}
	sessions := receiptHandoffSessions(receipt)
	if directSession != "" && len(sessions) == 0 && ((receiptStatusPositive(receipt.status) && !receipt.shortfall()) || receipt.landedUnconfirmed()) {
		sessions = []string{directSession}
	}
	if len(sessions) == 0 {
		return
	}
	cleanMsg := redactInboundMessage(msg)
	provider := cleanMsg.Conversation.Provider
	if provider == "" {
		provider = cfg.provider
	}
	if provider == "" {
		provider = "slack"
	}
	proofKind := "extmsg"
	payload := ingestionSanitize(cleanMsg.Text)
	if directSession != "" || cleanMsg.injectionDirect {
		proofKind = "session"
		if directBody != "" {
			payload = directBody
		} else {
			payload = cleanMsg.Text
		}
	}
	sha := ingestionDigest(payload)
	if msg.payloadSHA256 != "" {
		sha = msg.payloadSHA256
	}
	// The redactor ran member by member, so the spans still locate each
	// member's text; a direct body is its own rendering of the envelope,
	// whose members are located inside it, and it is the copy's text
	// (gp-q83hk). Without spans a deletion redacts the whole copy.
	var spans []batchMemberSpan
	cleanMsg.Text, spans = redactBatchText(msg)
	if directBody != "" {
		cleanMsg.Text, spans = directBody, batchSpansIn(directBody, msg)
	}
	now := r.now()
	origReceipt := msg.originalReceiptID
	if origReceipt == "" {
		origReceipt = receipt.id
	}

	// A member deleted before its carry existed (during the POST, or while
	// the hold loop held a copy read before the deletion) is redacted as
	// the carry is made: by the coalescer's live tombstone, or by the
	// member's own held row, which the deletion already redacted and which
	// survives a restart (gp-hsf0). Lock order c.mu -> r.mu, as holdEntry.
	c := r.coalescer
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	trusted := append([]string(nil), msg.trustedFilePaths...)
	members := append([]string{cleanMsg.ProviderMessageID}, batchMessageTS(msg)...)
	for _, ts := range members {
		channel := cleanMsg.Conversation.ConversationID
		e, held := r.state.Entries[originKey(channel, ts)]
		if !(c != nil && c.isDeletedLocked(channel, ts, time.Now())) && !(held && e.Inbound.Text == deletedBySenderNotice) {
			continue
		}
		// The envelope's files are not told apart by member: a deleted
		// member's files go with all of them, as applyDeletion drops them.
		cleanMsg.Attachments, trusted = nil, nil
		if text, s2, ok := redactBatchMember(cleanMsg.Text, spans, ts); ok {
			cleanMsg.Text, spans = text, s2
		} else {
			cleanMsg.Text, cleanMsg.Attachments, spans = deletedBySenderNotice, nil, nil
		}
		if directBody != "" {
			directBody = cleanMsg.Text
		}
	}
	if r.state.HandoffCarry == nil {
		r.state.HandoffCarry = map[string]inboundHandoffCarry{}
	}
	changed := false
	for _, session := range sessions {
		rec := inboundJournalRecord{
			ReceiptID:     receipt.id,
			Channel:       cleanMsg.Conversation.ConversationID,
			MessageTS:     cleanMsg.ProviderMessageID,
			PayloadSHA256: sha,
		}
		key := ingestionKey(rec, session)
		if _, exists := r.state.HandoffCarry[key]; exists || r.carriesLineLocked(rec, session) {
			continue
		}
		r.state.HandoffCarry[key] = inboundHandoffCarry{
			Provider:          provider,
			Channel:           cleanMsg.Conversation.ConversationID,
			MessageTS:         cleanMsg.ProviderMessageID,
			ThreadTS:          cleanMsg.ReplyToMessageID,
			PayloadSHA256:     sha,
			ProofKind:         proofKind,
			ReceiptID:         receipt.id,
			OriginalReceiptID: origReceipt,
			TargetSession:     session,
			DirectBody:        directBody,
			Inbound:           cleanMsg,
			TrustedFilePaths:  trusted,
			DeliveredAt:       now,
			BatchMessageTS:    batchMessageTS(msg),
			BatchSpans:        append([]batchMemberSpan(nil), spans...),
		}
		changed = true
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound handoff carry persist: %v", err)
		}
	}
}

// carriesLineLocked reports whether a carry already keeps this payload of
// rec's line for session, under any receipt. A retry of the line gets a new
// receipt, and so a new journal row and carry key; one carry per line,
// payload and session keeps the successor to one copy. The caller holds r.mu.
func (r *inboundRecovery) carriesLineLocked(rec inboundJournalRecord, session string) bool {
	for _, c := range r.state.HandoffCarry {
		if c.Channel == rec.Channel && c.MessageTS == rec.MessageTS && c.PayloadSHA256 == rec.PayloadSHA256 && c.TargetSession == session {
			return true
		}
	}
	return false
}

func (r *inboundRecovery) rememberRecoveryHandoffCarry(cfg config, e inboundRecoveryEntry, receipt deliveryReceipt) {
	if r == nil || e.Reaction {
		return
	}
	msg := e.Inbound
	if e.Submission != nil {
		msg = e.Submission.message()
	}
	msg.originalReceiptID = e.OriginalReceiptID
	if e.AliasSessionID != "" {
		body := e.AliasBody
		if body == "" {
			body = msg.Text
		}
		r.rememberHandoffCarry(cfg, msg, receipt, e.AliasSessionID, body)
		return
	}
	r.rememberHandoffCarry(cfg, msg, receipt, "", "")
}

func (r *inboundRecovery) forgetHandoffCarry(rec inboundJournalRecord) {
	if r == nil || len(rec.TargetSessions) == 0 {
		return
	}
	key := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.state.HandoffCarry[key]; !exists {
		return
	}
	delete(r.state.HandoffCarry, key)
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound handoff carry forget persist: %v", err)
	}
}

func (r *inboundRecovery) observeHandoffCarry(rec inboundJournalRecord, info transcriptConversationInfo) (inboundHandoffCarry, bool) {
	if r == nil || len(rec.TargetSessions) == 0 {
		return inboundHandoffCarry{}, false
	}
	key := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	defer r.mu.Unlock()
	carry, ok := r.state.HandoffCarry[key]
	if !ok {
		return inboundHandoffCarry{}, false
	}
	startedAfterDelivery := info.convID != "" && !info.earliestTS.IsZero() && info.earliestTS.After(rec.DeliveredAt)
	changed := false
	if carry.ObservedConvID == "" && info.convID != "" && !startedAfterDelivery {
		carry.ObservedConvID = info.convID
		changed = true
	}
	if info.ending && (carry.ObservedConvID == "" || carry.ObservedConvID == info.convID) && !carry.ObservedEnding {
		carry.ObservedEnding = true
		changed = true
	}
	if changed {
		r.state.HandoffCarry[key] = carry
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound handoff carry observe persist: %v", err)
		}
	}
	return carry, true
}

// markHandoffCarryRedelivered records a carry post gc took for convID. A
// pending one keeps its receipt polled (followHandoffCarry).
func (r *inboundRecovery) markHandoffCarryRedelivered(rec inboundJournalRecord, convID, receiptID string, at time.Time, pending, queued bool, carried handoffCarryCopy) {
	r.updateHandoffCarry(rec, func(carry *inboundHandoffCarry) {
		carry.CarriedProofKind, carry.CarriedSHA256 = carried.proofKind, carried.sha
		carry.RedeliveryQueued = queued
		carry.RedeliveredConvID = convID
		carry.RedeliveredAt = at
		carry.RedeliveredCount++
		if receiptID != "" {
			carry.RedeliveredReceipt = receiptID
		}
		carry.RedeliveryPending = pending && receiptID != ""
		carry.RedeliveryNextAt = time.Time{}
		if carry.RedeliveryPending {
			carry.RedeliveryNextAt = at.Add(activeReceiptInterval)
		}
	})
}

// updateHandoffCarry applies change to rec's carry, if it still has one,
// and saves it.
func (r *inboundRecovery) updateHandoffCarry(rec inboundJournalRecord, change func(*inboundHandoffCarry)) {
	if r == nil || len(rec.TargetSessions) == 0 {
		return
	}
	key := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	defer r.mu.Unlock()
	carry, ok := r.state.HandoffCarry[key]
	if !ok {
		return
	}
	change(&carry)
	r.state.HandoffCarry[key] = carry
	if err := r.saveLocked(); err != nil {
		log.Printf("inbound handoff carry redeliver persist: %v", err)
	}
}

func (r *inboundRecovery) pruneHandoffCarry(now time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for key, carry := range r.state.HandoffCarry {
		if !carry.DeliveredAt.IsZero() && !now.Before(carry.DeliveredAt.Add(ingestionLateWindow)) {
			delete(r.state.HandoffCarry, key)
			changed = true
		}
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound handoff carry prune persist: %v", err)
		}
	}
}

func renderHandoffCarryBody(cfg config, carry inboundHandoffCarry) string {
	return handoffCarryRender(cfg, carry).body
}

// handoffCarryCopy is a carry's post as rendered: its body, and the proof
// kind and payload digest a transcript proof of that body matches.
type handoffCarryCopy struct {
	body, proofKind, sha string
}

func handoffCarryRender(cfg config, carry inboundHandoffCarry) handoffCarryCopy {
	if carry.ProofKind == "session" && carry.DirectBody != "" {
		return handoffCarryCopy{body: carry.DirectBody, proofKind: "session", sha: ingestionDigest(carry.DirectBody)}
	}
	provider := carry.Provider
	if provider == "" {
		provider = cfg.provider
	}
	if provider == "" {
		provider = "slack"
	}
	kind := "human"
	if carry.Inbound.Actor.IsBot {
		kind = "agent"
	}
	actor := strings.TrimSpace(carry.Inbound.Actor.DisplayName)
	if actor == "" {
		actor = strings.TrimSpace(carry.Inbound.Actor.ID)
	}
	if actor == "" {
		actor = "unknown"
	}
	actor = strings.ReplaceAll(strings.ReplaceAll(ingestionSanitize(actor), "\r", " "), "\n", " ")
	body := ingestionSanitize(redactInboundMessage(carry.Inbound).Text)
	footer := "\n\nMessage id: " + carry.MessageTS
	if carry.ThreadTS != "" {
		footer += " (in thread " + carry.ThreadTS + ")"
	}
	replyTo := carry.ThreadTS
	if replyTo == "" {
		replyTo = carry.MessageTS
	}
	replyLine := fmt.Sprintf("Reply: gc slack reply-current --conversation-id %s --reply-to %s --body-file <file>", carry.Channel, replyTo)
	if cfg.minimalInjection() {
		replyLine = "reply-to " + replyTo
	}
	return handoffCarryCopy{
		body: "<system-reminder>\nNew message in shared conversation " + provider + "/" + carry.Channel + ":\n\n- " +
			actor + " (" + kind + "): " + body + footer + "\n\n" + replyLine + "\n</system-reminder>",
		proofKind: "extmsg",
		sha:       ingestionDigest(body),
	}
}

// carriedProofRecord is rec as its carry last posted it (gp-q83hk): the
// same line, proven by the payload digest of what was carried. ok is false
// when rec has no carry that posted, or that post is the copy rec names.
func (r *inboundRecovery) carriedProofRecord(rec inboundJournalRecord) (inboundJournalRecord, bool) {
	if r == nil || len(rec.TargetSessions) == 0 {
		return rec, false
	}
	key := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	carry, ok := r.state.HandoffCarry[key]
	r.mu.Unlock()
	if !ok || carry.CarriedSHA256 == "" || carry.CarriedSHA256 == rec.PayloadSHA256 && carry.CarriedProofKind == rec.ProofKind {
		return rec, false
	}
	carried := rec
	carried.ProofKind, carried.PayloadSHA256 = carry.CarriedProofKind, carry.CarriedSHA256
	return carried, true
}

func postHandoffCarry(ctx context.Context, cfg config, sessionID, body string, carry inboundHandoffCarry) (deliveryReceipt, error) {
	payload, err := json.Marshal(gcSessionMessageRequest{Message: body})
	if err != nil {
		return deliveryReceipt{}, err
	}
	target := fmt.Sprintf("%s/v0/city/%s/session/%s/messages",
		cfg.gcAPIBase, url.PathEscape(cfg.cityName), url.PathEscape(sessionID))
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return deliveryReceipt{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GC-Request", "gc-slack-adapter-handoff")
	req.Header.Set("X-GC-Delivery-Receipt", "require")
	orig := carry.OriginalReceiptID
	if orig == "" {
		orig = carry.ReceiptID
	}
	if orig != "" {
		req.Header.Set("X-GC-Original-Receipt-ID", orig)
	}
	resp, err := gcForwardClient.Do(req)
	if err != nil {
		return deliveryReceipt{}, err
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, deliveryReceiptBodyLimit))
	if resp.StatusCode >= 400 {
		return deliveryReceipt{postStatus: resp.StatusCode}, &inboundPostError{Status: resp.StatusCode, StatusText: resp.Status, Body: string(respBody)}
	}
	if readErr != nil {
		return deliveryReceipt{postStatus: resp.StatusCode}, nil
	}
	receipt := parseDeliveryReceipt(respBody)
	receipt.postStatus = resp.StatusCode
	return receipt, nil
}

func (o *ingestionObserver) currentTime() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

// The ledger owns a carry only if its drain still owes this session a
// copy or already posted one to another incarnation. After a split, the
// drain sends directly to the guaranteed target, never to its siblings.
func (m *ackedDeliveryManager) coversHandoff(row inboundJournalRecord, session string) bool {
	if m == nil || row.Channel == "" || row.MessageTS == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.state.Entries {
		if e.Channel != row.Channel || e.MessageTS != row.MessageTS {
			continue
		}
		if e.RoomSplit != nil && !slices.Contains(m.targetAliasesLocked(e.TargetSession), session) {
			continue
		}
		if e.State != "acked" {
			return true
		}
		if row.IncarnationKey == "" {
			continue
		}
		for _, a := range e.Attempts {
			if a.IncarnationKey != "" && a.IncarnationKey != row.IncarnationKey {
				return true
			}
		}
	}
	return false
}

func (o *ingestionObserver) maybeCarryAcrossHandoff(ctx context.Context, r inboundJournalRecord, session string, messages []json.RawMessage) {
	if o.cfg.inboundRecovery == nil || o.cfg.gcAPIBase == "" || (o.cfg.draining != nil && o.cfg.draining.Load()) {
		return
	}
	// With SLACK_ACKED_DELIVERY on, a line its ledger still owes is that
	// ledger's to redeliver: its drain posts the line to the new incarnation at
	// session start, and a carry of the same line would paste it into the
	// successor a second time. A line the ledger records as posted to an
	// incarnation other than this row's is one the drain has already given to
	// a later incarnation, acked since or not: the poll can ack it off the
	// ending conversation's queued command after the drain posted it. Any
	// other line acknowledged delivery acked, which its drain never posts
	// again, stays with the carry.
	if o.cfg.ackedDelivery.coversHandoff(r, session) {
		return
	}
	info := analyzeTranscript(messages)
	carry, ok := o.cfg.inboundRecovery.observeHandoffCarry(r, info)
	if !ok || !info.ready || info.convID == "" {
		return
	}
	now := o.currentTime()
	if carry.RedeliveryPending {
		o.followHandoffCarry(ctx, r, carry, now)
		return
	}
	if carry.RedeliveryQueued {
		return
	}
	convChanged := carry.ObservedConvID != "" && info.convID != carry.ObservedConvID
	startedAfterDelivery := carry.ObservedConvID == "" && !info.earliestTS.IsZero() && info.earliestTS.After(r.DeliveredAt)
	if (!convChanged && !startedAfterDelivery) || carry.RedeliveredConvID == info.convID || carry.RedeliveredCount >= maxHandoffCarryRedeliveries || now.Before(carry.RedeliveryNextAt) {
		return
	}
	carried := handoffCarryRender(o.cfg, carry)
	body := carried.body
	receipt, err := postHandoffCarry(ctx, o.cfg, session, body, carry)
	if err != nil {
		log.Printf("ingestion observer: handoff redeliver chan=%s ts=%s session=%s failed: %v",
			sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100), err)
		return
	}
	// gc took the post, and its receipt says whether the line arrived. A
	// refused or short one leaves the conversation to the carry, which tries
	// again on a later pass within its bound; a pending one is polled until
	// gc concludes it (followHandoffCarry). Only then is the line given.
	verdict := receipt.verdict(o.cfg.deliveryReceiptGate)
	if verdict == receiptUnconfirmed || verdict == receiptNoRoute {
		o.cfg.inboundRecovery.updateHandoffCarry(r, func(c *inboundHandoffCarry) {
			c.RedeliveredCount++
			if receipt.id != "" {
				c.RedeliveredReceipt = receipt.id
			}
			c.RedeliveryPending = false
			c.RedeliveryNextAt = now.Add(activeReceiptInterval)
		})
		log.Printf("ingestion observer: handoff redeliver chan=%s ts=%s session=%s refused by its receipt: %s",
			sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100), receipt.logField(verdict))
		return
	}
	o.cfg.inboundRecovery.markHandoffCarryRedelivered(r, info.convID, receipt.id, now, verdict == receiptHeld, receipt.queuedAny(), carried)
	if o.cfg.inboundJournal != nil {
		audit := inboundJournalRecord{
			Phase:              "handoff_redeliver",
			Provider:           r.Provider,
			Channel:            r.Channel,
			ThreadTS:           r.ThreadTS,
			MessageTS:          r.MessageTS,
			Target:             r.Target,
			TargetSessions:     []string{session},
			CanonicalSessionID: session,
			Bytes:              len(body),
			Mode:               r.Mode,
			ReceiptID:          receipt.id,
			OriginalReceiptID:  r.ReceiptID,
			Status:             "handoff_redelivered",
			Windows:            r.Windows,
			PayloadSHA256:      r.PayloadSHA256,
			ProofKind:          r.ProofKind,
			DeliveredAt:        r.DeliveredAt,
			StartedAt:          r.StartedAt,
		}
		if err := o.cfg.inboundJournal.append(audit); err != nil {
			log.Printf("ingestion observer: persist handoff_redeliver row: %v", err)
		}
	}
	log.Printf("ingestion observer: handoff redelivered chan=%s ts=%s session=%s conv=%s orig_receipt=%s receipt=%s",
		sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100),
		sanitizeReceiptLogValue(info.convID, 64), receiptLogID(r.ReceiptID), receiptLogID(receipt.id))
}

// followHandoffCarry polls the receipt of a carry post gc answered pending.
// When gc concludes it refused or short, the conversation goes back to the
// carry, which posts again within its bound; any other conclusion, or a
// receipt gc no longer knows, leaves the post given. Until then the carry
// posts nothing more: gc may still deliver the pending one.
func (o *ingestionObserver) followHandoffCarry(ctx context.Context, r inboundJournalRecord, carry inboundHandoffCarry, now time.Time) {
	if now.Before(carry.RedeliveryNextAt) {
		return
	}
	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	state, receipt, err := pollInboundReceipt(pollCtx, o.cfg, carry.RedeliveredReceipt)
	cancel()
	concluded := err == nil && (state == receiptPollConcluded || state == receiptPollUnknown)
	refused, queued := false, false
	if err == nil && state == receiptPollConcluded {
		verdict := receipt.verdict(o.cfg.deliveryReceiptGate)
		refused = verdict == receiptUnconfirmed || verdict == receiptNoRoute
		queued = receipt.queuedAny()
	}
	o.cfg.inboundRecovery.updateHandoffCarry(r, func(c *inboundHandoffCarry) {
		if !c.RedeliveryPending || c.RedeliveredReceipt != carry.RedeliveredReceipt {
			return
		}
		c.RedeliveryNextAt = now.Add(activeReceiptInterval)
		if !concluded {
			return
		}
		c.RedeliveryPending = false
		if refused {
			c.RedeliveredConvID = ""
			c.RedeliveryQueued = false
		} else {
			c.RedeliveryNextAt = time.Time{}
			// A conclusion that still says queued keeps the line gc's; a
			// receipt gc no longer knows keeps what its answer said.
			c.RedeliveryQueued = c.RedeliveryQueued || queued
		}
	})
	if refused {
		log.Printf("ingestion observer: handoff redeliver chan=%s ts=%s receipt=%s concluded refused; the carry tries again",
			sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), receiptLogID(carry.RedeliveredReceipt))
	}
}

func recoveryIngestionProbe(cfg config, e inboundRecoveryEntry) inboundJournalRecord {
	msg := e.Inbound
	if e.Submission != nil {
		msg = e.Submission.message()
	}
	provider := msg.Conversation.Provider
	if provider == "" {
		provider = cfg.provider
	}
	if provider == "" {
		provider = "slack"
	}
	proofKind := "extmsg"
	payload := ingestionSanitize(redactInboundMessage(msg).Text)
	if e.AliasSessionID != "" || msg.injectionDirect {
		proofKind = "session"
		if e.AliasBody != "" {
			payload = e.AliasBody
		} else {
			payload = msg.Text
		}
	}
	deliveredAt := e.HeldAt
	if deliveredAt.IsZero() {
		deliveredAt = e.DeadLetteredAt
	}
	startedAt := msg.injectionStartedAt
	if startedAt.IsZero() {
		startedAt = deliveredAt
	}
	windows := msg.injectionWindows
	if len(windows) == 0 {
		windows = []injectionWindow{{MessageTS: msg.ProviderMessageID, ThreadTS: msg.ReplyToMessageID}}
	}
	targets := append([]string(nil), e.TargetSessions...)
	if len(targets) == 0 && e.AliasSessionID != "" {
		targets = []string{e.AliasSessionID}
	}
	return inboundJournalRecord{
		Provider:       provider,
		Channel:        msg.Conversation.ConversationID,
		ThreadTS:       msg.ReplyToMessageID,
		MessageTS:      msg.ProviderMessageID,
		ReceiptID:      e.OriginalReceiptID,
		ProofKind:      proofKind,
		PayloadSHA256:  pinnedPayloadSHA(msg, payload),
		Windows:        windows,
		StartedAt:      startedAt,
		DeliveredAt:    deliveredAt,
		TargetSessions: targets,
	}
}

func (r *inboundRecovery) entriesNeedingSessionProof(now time.Time, includePastes bool) map[string]inboundRecoveryEntry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]inboundRecoveryEntry{}
	for key, e := range r.state.Entries {
		if !e.DeliveredAt.IsZero() || !e.AcknowledgedAt.IsZero() || e.ManualRecovery || e.Reaction {
			continue
		}
		if e.observingQueue() {
			// Partial bytes aren't a hand-off in the journal. Probe only
			// those sessions, using the submitted envelope and this attempt's
			// clock. A single session act must never settle the whole room.
			h := e.QueuedHandoff
			// The last network poll can precede the observation deadline.
			if includePastes && len(h.Pasting) > 0 {
				e.TargetSessions = h.Pasting
				e.OriginalReceiptID, e.HeldAt = h.ReceiptID, h.Since
				out[key] = e
			}
			continue
		}
		if h := e.QueuedHandoff; h != nil && !e.DeadLetteredAt.IsZero() {
			// The room's original targets include proven siblings and
			// misses with their own retry entries. Only probe copies that
			// this hand-off still owes, against the original attempt.
			e.TargetSessions = slices.DeleteFunc(slices.Clone(h.Sessions), func(id string) bool {
				return slices.Contains(h.Proven, id)
			})
			e.OriginalReceiptID, e.HeldAt = h.ReceiptID, h.Since
		}
		if len(e.TargetSessions) == 0 && e.AliasSessionID == "" {
			continue
		}
		ref := e.HeldAt
		if ref.IsZero() {
			ref = e.DeadLetteredAt
		}
		if !ref.IsZero() && !now.Before(ref.Add(ingestionLateWindow)) {
			continue
		}
		if !e.UncertainSince.IsZero() || e.PendingReceipt || !e.DeadLetteredAt.IsZero() {
			out[key] = e
		}
	}
	return out
}

// settleEntryBySessionProof clears/marks an active or already dead-lettered
// recovery entry as arrived once session-side proof (transcript or session_act)
// confirms the session received it.
func (r *inboundRecovery) settleEntryBySessionProof(key string, proof *ingestionEvidence) bool {
	if r == nil || proof == nil {
		return false
	}
	// One step against retire (see retireMu): a dead letter retire has
	// written is always seen here and gets its completion row.
	r.retireMu.Lock()
	r.mu.Lock()
	e, ok := r.state.Entries[key]
	if !ok || !e.DeliveredAt.IsZero() || !e.AcknowledgedAt.IsZero() || e.ManualRecovery || e.Reaction {
		r.mu.Unlock()
		r.retireMu.Unlock()
		return false
	}
	if h := e.QueuedHandoff; h != nil {
		// A single session cannot clear a room's dead letter. Recheck
		// under the retirement lock in case another proof raced this one.
		if e.DeadLetteredAt.IsZero() || !slices.Contains(h.Sessions, proof.SessionID) || slices.Contains(h.Proven, proof.SessionID) {
			r.mu.Unlock()
			r.retireMu.Unlock()
			return false
		}
		e.QueuedHandoff = h.withProof(proof.SessionID)
		if !e.QueuedHandoff.provenAll() {
			r.state.Entries[key] = e
			if err := r.saveLocked(); err != nil {
				r.dirty = true
				log.Printf("inbound recovery late room proof persist: %v", err)
			}
			r.mu.Unlock()
			r.retireMu.Unlock()
			return false
		}
	}
	arrivedAt := proof.Timestamp
	if arrivedAt.IsZero() {
		arrivedAt = r.now()
	}
	e.DeliveredAt = arrivedAt
	e.ReplayBlockedReason = ""
	e.PendingReceipt, e.PendingReceiptID = false, ""
	e.UncertainSince = time.Time{}
	e.NextAttemptAt, e.NextPollAt = time.Time{}, time.Time{}
	e.Retiring = false
	e.Reason = "session ingestion confirmed"
	hadDeadLetter := !e.DeadLetteredAt.IsZero()
	if hadDeadLetter {
		e.CompletionPending = true
		r.state.Entries[key] = e
	} else {
		r.state.Entries[key] = compactRecoveryEntry(e)
	}
	if err := r.saveLocked(); err != nil {
		r.dirty = true
		log.Printf("inbound recovery session-proof persist: %v", err)
	}
	r.mu.Unlock()

	if hadDeadLetter {
		if err := r.writeDead(e, e.DeliveredAt); err != nil {
			log.Printf("inbound recovery session-proof completion write: %v", err)
		} else {
			r.historyWritten(key, e)
		}
	}
	r.retireMu.Unlock()
	if r.finished != nil {
		r.finished(e)
	}
	log.Printf("inbound HOLD settled by session proof: chan=%s ts=%s kind=%s entry=%s dead-lettered=%t",
		e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, proof.Kind, proof.EntryID, hadDeadLetter)
	return true
}

func (r *inboundRecovery) settleBySessionAct(cfg config, act ingestionSessionAct, j *inboundJournal) {
	if r == nil || j == nil || !validIngestionAct(act) {
		return
	}
	candidates := r.entriesNeedingSessionProof(r.now(), false)
	for key, e := range candidates {
		if e.Inbound.Conversation.ConversationID != act.Channel {
			continue
		}
		probe := recoveryIngestionProbe(cfg, e)
		if !slices.Contains(probe.TargetSessions, act.SessionID) {
			continue
		}
		if e.QueuedHandoff != nil {
			// A room hand-off keeps each session's proof itself (main's
			// road): the act proves its own session only.
			p := probe
			p.TargetSessions = []string{act.SessionID}
			p.CanonicalSessionID = act.SessionID
			if proof, _, err := j.sessionActProof(p); err == nil && proof != nil {
				r.settleEntryBySessionProof(key, proof)
			}
			continue
		}
		// The entry holds the line for every target session: one session's
		// act settles it only when each of the others has shown it too, now
		// or on an earlier pass (ProvenSessions). An act that does not
		// settle it is kept: that session is never posted the line again.
		var proofs []*ingestionEvidence
		var fresh []string
		missing := false
		for _, sess := range probe.TargetSessions {
			if sess == "" || slices.Contains(e.ProvenSessions, sess) || slices.Contains(fresh, sess) {
				continue
			}
			p := probe
			p.TargetSessions = []string{sess}
			p.CanonicalSessionID = sess
			proof, _, err := j.sessionActProof(p)
			if err != nil || proof == nil {
				missing = true
				continue
			}
			proofs = append(proofs, proof)
			fresh = append(fresh, sess)
		}
		r.settleOrKeepSessionProofs(key, e, fresh, proofs, missing)
	}
}

// settleOrKeepSessionProofs settles the entry at key when no target session
// is missing its proof, and otherwise keeps the fresh ones (gp-hsf0). It
// reports whether it settled the entry or kept a proof.
func (r *inboundRecovery) settleOrKeepSessionProofs(key string, e inboundRecoveryEntry, fresh []string, proofs []*ingestionEvidence, missing bool) bool {
	if !missing {
		proof := latestIngestionProof(proofs)
		if proof == nil {
			if len(e.ProvenSessions) == 0 {
				return false
			}
			proof = &ingestionEvidence{Kind: "session_proofs_kept", Timestamp: r.now()}
		}
		return r.settleEntryBySessionProof(key, proof)
	}
	return r.keepSessionProofs(key, fresh)
}

// keepSessionProofs records that sessions showed the line of the entry at
// key, while the entry still waits on its other sessions (gp-hsf0).
func (r *inboundRecovery) keepSessionProofs(key string, sessions []string) bool {
	if r == nil || len(sessions) == 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.state.Entries[key]
	if !ok || !e.DeliveredAt.IsZero() || !e.AcknowledgedAt.IsZero() || e.ManualRecovery || e.Reaction {
		return false
	}
	changed := false
	for _, s := range sessions {
		if s != "" && slices.Contains(e.TargetSessions, s) && !slices.Contains(e.ProvenSessions, s) {
			e.ProvenSessions = append(slices.Clone(e.ProvenSessions), s)
			changed = true
		}
	}
	if !changed {
		return false
	}
	r.state.Entries[key] = e
	if err := r.saveLocked(); err != nil {
		r.dirty = true
		log.Printf("inbound recovery session-proof persist: %v", err)
	}
	log.Printf("inbound HOLD: chan=%s ts=%s shown by %d of its %d sessions; the others are still awaited",
		e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, len(e.ProvenSessions), len(e.TargetSessions))
	return true
}

// splitProvenFanout takes a fanout line off the room road once some of its
// sessions showed it (gp-hsf0): each session without proof gets its own
// direct retry, as a split room's missed member does (holdRoomMembersLocked),
// and the room entry is settled for the sessions that showed it. A room POST
// would paste the line into those sessions again. It reports whether it
// split the line; the caller then sends nothing.
func (r *inboundRecovery) splitProvenFanout(key string) bool {
	if r == nil {
		return false
	}
	r.retireMu.Lock()
	r.mu.Lock()
	e, ok := r.state.Entries[key]
	if !ok || len(e.ProvenSessions) == 0 || e.inactive() || e.Retiring || e.AliasSessionID != "" || e.RoomRetry || e.Reaction || !e.DeadLetteredAt.IsZero() {
		r.mu.Unlock()
		r.retireMu.Unlock()
		return false
	}
	var missing []string
	for _, s := range e.TargetSessions {
		if s != "" && !slices.Contains(e.ProvenSessions, s) && !slices.Contains(missing, s) {
			missing = append(missing, s)
		}
	}
	r.holdRoomMembersLocked(e, missing)
	e.DeliveredAt = r.now()
	e.ReplayBlockedReason = ""
	e.PendingReceipt, e.PendingReceiptID = false, ""
	e.UncertainSince = time.Time{}
	e.NextAttemptAt, e.NextPollAt = time.Time{}, time.Time{}
	e.Reason = "shown by the sessions that took it; each other session gets its own retry"
	r.state.Entries[key] = compactRecoveryEntry(e)
	if err := r.saveLocked(); err != nil {
		r.dirty = true
		log.Printf("inbound HOLD persist of a fanout split: %v", err)
	}
	r.mu.Unlock()
	r.retireMu.Unlock()
	if r.finished != nil {
		r.finished(e)
	}
	log.Printf("inbound HOLD settled: chan=%s ts=%s shown by %d of its sessions; %d retried directly, never the room",
		e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID, len(e.ProvenSessions), len(missing))
	return true
}

// latestIngestionProof is the proof that came last: a line held for several
// sessions arrived when the last of them showed it.
func latestIngestionProof(proofs []*ingestionEvidence) *ingestionEvidence {
	var latest *ingestionEvidence
	for _, p := range proofs {
		if latest == nil || p.Timestamp.After(latest.Timestamp) {
			latest = p
		}
	}
	return latest
}

func (o *ingestionObserver) settleRecoveryBySessionProof(ctx context.Context, cache map[string][]json.RawMessage, fetchErr map[string]error) {
	if o.cfg.inboundRecovery == nil {
		return
	}
	now := o.currentTime()
	entries := o.cfg.inboundRecovery.entriesNeedingSessionProof(now, true)
	if len(entries) == 0 {
		return
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if ctx.Err() != nil {
			return
		}
		e := entries[key]
		probe := recoveryIngestionProbe(o.cfg, e)
		// The entry holds the line for every target session, a fanout's
		// pending member included: it settles only when each of them has
		// shown the line, on this pass or an earlier one (ProvenSessions).
		// Until then each proof is kept, and the hold loop polls and
		// retries only the sessions without one (gp-hsf0).
		type sessionProof struct {
			p     inboundJournalRecord
			proof *ingestionEvidence
		}
		var proven []sessionProof
		var fresh []string
		missing := false
		for _, session := range probe.TargetSessions {
			if session == "" || slices.Contains(fresh, session) || e.QueuedHandoff == nil && slices.Contains(e.ProvenSessions, session) {
				continue
			}
			messages, ok := cache[session]
			if !ok {
				requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				var err error
				messages, err = o.fetch(requestCtx, session)
				cancel()
				if err != nil {
					log.Printf("ingestion observer: session=%s transcript unavailable: %v", sanitizeReceiptLogValue(session, 100), err)
				}
				cache[session] = messages
				fetchErr[session] = err
			}
			p := probe
			p.TargetSessions = []string{session}
			if canonical := o.resolved[session]; canonical != "" {
				p.CanonicalSessionID = canonical
			}
			proof := ingestionTranscriptProof(messages, p)
			if e.observingQueue() {
				if proof != nil {
					p.HandoffSessions = []string{session}
					if err := o.markIngested(p, proof); err != nil {
						log.Printf("ingestion observer: record finished paste: %v", err)
					}
					o.cfg.inboundRecovery.queuedVerdict(p.ReceiptID, recoveryKey(e.Inbound), session, true)
				}
				continue
			}
			if proof == nil && o.cfg.inboundJournal != nil {
				proof, _, _ = o.cfg.inboundJournal.sessionActProof(p)
			}
			if e.QueuedHandoff != nil {
				// A room hand-off keeps each session's proof itself
				// (QueuedHandoff.Proven, main's road): settle it one
				// session at a time, as settleEntryBySessionProof allows.
				if proof == nil || !o.cfg.inboundRecovery.settleEntryBySessionProof(key, proof) {
					continue
				}
				if o.cfg.inboundJournal != nil {
					if !slices.Contains(p.HandoffSessions, session) {
						p.HandoffSessions = []string{session}
					}
					if err := o.markIngested(p, proof); err != nil {
						log.Printf("ingestion observer: record recovered ingestion: %v", err)
					}
				}
				continue
			}
			if proof == nil {
				missing = true
				continue
			}
			if !slices.Contains(p.HandoffSessions, session) {
				p.HandoffSessions = []string{session}
			}
			proven = append(proven, sessionProof{p: p, proof: proof})
			fresh = append(fresh, session)
		}
		if e.QueuedHandoff != nil {
			continue
		}
		proofs := make([]*ingestionEvidence, 0, len(proven))
		for _, sp := range proven {
			proofs = append(proofs, sp.proof)
		}
		if o.cfg.inboundRecovery.settleOrKeepSessionProofs(key, e, fresh, proofs, missing) && o.cfg.inboundJournal != nil {
			for _, sp := range proven {
				if err := o.markIngested(sp.p, sp.proof); err != nil {
					log.Printf("ingestion observer: record recovered ingestion: %v", err)
				}
			}
		}
	}
}

func verifyRecoverySessionProof(ctx context.Context, cfg config, now func() time.Time, e inboundRecoveryEntry) *ingestionEvidence {
	if cfg.gcAPIBase == "" && cfg.inboundJournal == nil {
		return nil
	}
	probe := recoveryIngestionProbe(cfg, e)
	if len(probe.TargetSessions) == 0 {
		return nil
	}
	// Every target session must have shown the line, now or on an earlier
	// pass, as the observer's pass reads it (settleRecoveryBySessionProof):
	// a session that handed off since keeps its earlier proof (gp-hsf0).
	obs := &ingestionObserver{cfg: cfg, now: now}
	var proofs []*ingestionEvidence
	for _, session := range probe.TargetSessions {
		if session == "" || slices.Contains(e.ProvenSessions, session) {
			continue
		}
		p := probe
		p.TargetSessions = []string{session}
		var proof *ingestionEvidence
		if cfg.gcAPIBase != "" {
			reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			messages, err := obs.fetchTranscript(reqCtx, session)
			cancel()
			if err == nil {
				if canonical := obs.resolved[session]; canonical != "" {
					p.CanonicalSessionID = canonical
				}
				proof = ingestionTranscriptProof(messages, p)
			}
		}
		if proof == nil && cfg.inboundJournal != nil {
			if act, _, err := cfg.inboundJournal.sessionActProof(p); err == nil {
				proof = act
			}
		}
		if proof == nil {
			return nil
		}
		proofs = append(proofs, proof)
	}
	if len(proofs) == 0 {
		if len(e.ProvenSessions) == 0 {
			return nil
		}
		return &ingestionEvidence{Kind: "session_proofs_kept", Timestamp: now()}
	}
	return latestIngestionProof(proofs)
}

// pinnedPayloadSHA is the digest of the bytes gc took for msg: the one
// pinned before a deletion redacted a member of its submission, or else
// the digest of payload (gp-hsf0).
func pinnedPayloadSHA(msg externalInboundMessage, payload string) string {
	if msg.payloadSHA256 != "" {
		return msg.payloadSHA256
	}
	return ingestionDigest(payload)
}
