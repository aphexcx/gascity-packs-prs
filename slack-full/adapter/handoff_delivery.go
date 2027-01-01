package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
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
	Posting            bool                   `json:"posting,omitempty"`               // that copy is about to be sent, and nothing says yet that it was
	NextPostAt         time.Time              `json:"next_post_at,omitempty,omitzero"` // after a copy that did not go out
	NotPosted          string                 `json:"not_posted,omitempty"`            // why it did not
	Refusals           int                    `json:"refusals,omitempty"`
	PostLines          []postedLine           `json:"post_lines,omitempty"` // of a post of several, without those that were deleted since
	Shortened          bool                   `json:"shortened,omitempty"`  // one of them was
	Part               *carriedPart           `json:"part,omitempty"`       // the last second copy, when it was not the post itself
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

// unfinished reports that the line which entry idx gave a conversation does not
// count, or not yet. It was taken up during a turn (a queued_command attachment,
// or a tool hook's hand-over), the conversation is on its way out, and it finished
// no turn after it (end_turn or stop_sequence).
func (info transcriptConversationInfo) unfinished(kind, convID string, idx int) bool {
	return (kind == "queued_command" || kind == toolContextEntry) && info.endingFor(convID) && !info.completedTurnAfter(convID, idx)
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
					if isLine(body[actorEnd:last], r.PayloadSHA256) {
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
			if isLine(c, wantSHA) || isLine("<system-reminder>\n"+c+"\n</system-reminder>", wantSHA) {
				return true
			}
		}
	}
	return false
}

// ingestionTranscriptProof checks chronological transcript entries for proof of
// r. In an ending/restarting conversation, a line taken up during a turn only
// counts if that same conversation completes a turn after it (unfinished).
func ingestionTranscriptProof(messages []json.RawMessage, r inboundJournalRecord) *ingestionEvidence {
	info := analyzeTranscript(messages)
	for idx, raw := range messages {
		proof, kind, convID := ingestionEntryProof(raw, r)
		if proof == nil {
			continue
		}
		if info.unfinished(kind, convID, idx) {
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
	if directSession != "" && msg.injectionRoomRetry {
		receipt = receipt.forSession(directSession)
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
	sha := lineDigest(payload)
	now := r.now()
	origReceipt := msg.originalReceiptID
	if origReceipt == "" {
		origReceipt = receipt.id
	}
	var lines []postedLine
	if len(msg.injectionLines) > 1 && proofKind == "extmsg" {
		lines = slices.Clone(msg.injectionLines)
		for i := range lines {
			lines[i].Shown = redactAttachmentText(lines[i].Shown, msg)
		}
	} else if len(msg.injectionWindows) > 1 && proofKind == "extmsg" {
		lines = linesOfPost(cleanMsg.Text, msg.injectionWindows) // an older adapter posted it
	}

	// A deletion that came while the post was on its way found nothing here to change.
	defer r.dropDeleted(cleanMsg, lines)
	r.mu.Lock()
	defer r.mu.Unlock()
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
		if _, exists := r.state.HandoffCarry[key]; exists {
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
			TrustedFilePaths:  append([]string(nil), msg.trustedFilePaths...),
			DeliveredAt:       now,
			PostLines:         lines,
		}
		changed = true
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			log.Printf("inbound handoff carry persist: %v", err)
		}
	}
}

func (r *inboundRecovery) rememberRecoveryHandoffCarry(cfg config, e inboundRecoveryEntry, receipt deliveryReceipt) {
	if r == nil || e.Reaction {
		return
	}
	msg := e.Inbound
	if e.Submission != nil {
		msg = e.Submission.message()
	}
	msg.originalReceiptID, msg.injectionRoomRetry = e.OriginalReceiptID, e.RoomRetry
	if e.AliasSessionID != "" {
		body := e.AliasBody
		if body == "" {
			body = msg.Text
		}
		r.rememberHandoffCarry(cfg, msg, receipt, e.AliasSessionID, body)
		return
	}
	r.rememberHandoffCarry(cfg, msg, receipt, "", "")
	if e.Inbound.Text == deletedBySenderNotice { // the submission still has the words
		r.redact(e.Inbound.Conversation.ConversationID, e.Inbound.ProviderMessageID)
	}
}

func (r *inboundRecovery) dropDeleted(msg externalInboundMessage, lines []postedLine) {
	messages := []string{msg.ProviderMessageID}
	for _, l := range lines {
		messages = append(messages, l.MessageTS)
	}
	gone := r.deletedIn(msg.Conversation.ConversationID)
	for _, ts := range messages {
		if gone[ts] {
			r.redact(msg.Conversation.ConversationID, ts)
		}
	}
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

// carryProof looks for a carried line that its record does not find. An older
// adapter counted characters in the record's digest that a session does not get:
// the control characters (gp-wdnbu), and what a paste loses (see ingestionText).
// The carry has the line's text, so its digest by today's rule is known. The record stays as it is: its digest is part of the
// key by which the journal and the carry know the line.
func (r *inboundRecovery) carryProof(messages []json.RawMessage, rec inboundJournalRecord) *ingestionEvidence {
	if r == nil || len(rec.TargetSessions) == 0 {
		return nil
	}
	r.mu.Lock()
	carry := r.state.HandoffCarry[ingestionKey(rec, rec.TargetSessions[0])]
	r.mu.Unlock()
	if carry.Part != nil {
		if proof := ingestionTranscriptProof(messages, carry.Part.row(rec)); proof != nil {
			return proof
		}
	}
	text, payload := carry.DirectBody, carry.DirectBody
	if carry.ProofKind != "session" {
		text = redactInboundMessage(carry.Inbound).Text
		payload = ingestionSanitize(text)
	}
	if ingestionText(withoutControls(text)) == text {
		return nil // both rules agree on it, or its sender deleted it since
	}
	rec.PayloadSHA256 = lineDigest(payload)
	return ingestionTranscriptProof(messages, rec)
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
	startedAfterDelivery := info.convID != "" && !info.earliestTS.IsZero() && info.earliestTS.After(rec.handedOff())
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

// changeHandoffCarry changes what is on record of a carried line. With an error the change
// holds in memory alone: a stop now would undo it.
func (r *inboundRecovery) changeHandoffCarry(rec inboundJournalRecord, change func(*inboundHandoffCarry)) error {
	key := ingestionKey(rec, rec.TargetSessions[0])
	r.mu.Lock()
	defer r.mu.Unlock()
	carry, ok := r.state.HandoffCarry[key]
	if !ok {
		return errors.New("the line is on no record any more")
	}
	change(&carry)
	r.state.HandoffCarry[key] = carry
	err := r.saveLocked()
	if err != nil {
		log.Printf("inbound handoff carry redeliver persist: %v", err)
	}
	return err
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

// renderHandoffCarryBody is the second copy of a carried line, with one of the marks of
// late_line.go.
func renderHandoffCarryBody(cfg config, carry inboundHandoffCarry, mark func(ts, text string, now time.Time) string, now time.Time) string {
	if carry.ProofKind == "session" && carry.DirectBody != "" {
		return mark(carry.MessageTS, carry.DirectBody, now)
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
	body := mark(carry.MessageTS, ingestionSanitize(redactInboundMessage(carry.Inbound).Text), now)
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
	return "<system-reminder>\nNew message in shared conversation " + provider + "/" + carry.Channel + ":\n\n- " +
		actor + " (" + kind + "): " + body + footer + "\n\n" + replyLine + "\n</system-reminder>"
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
// copy or already posted one to another incarnation, or to the next
// conversation of the same one. After a split, and for such a next
// conversation, the drain sends directly to the guaranteed target, never to
// its siblings.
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
		own := slices.Contains(m.targetAliasesLocked(e.TargetSession), session)
		if e.RoomSplit != nil && !own {
			continue
		}
		if e.State != "acked" {
			return true
		}
		// A line that a conversation answered is settled for good. So is one that a
		// conversation took along: the next one had its copy from the drain.
		if own && (e.AckKind == ackAnswered || (e.Left != nil && !e.Left.Next.IsZero()) || slices.ContainsFunc(e.Attempts, func(a ackedDeliveryAttempt) bool { return a.Again })) {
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

// whySecondCopy says why no other copy follows the last one.
func whySecondCopy(carry inboundHandoffCarry) string {
	if carry.Posting {
		return whyNotKnown
	}
	return whyGivenUp
}

// maybeCarryAcrossHandoff sends a second copy of a line that its session does not show:
// to the conversation that followed the one with the first copy, or, when the line's
// time is over, to the same one (lost_line.go). why says what became of the line. out
// says that a second copy has its time to be read now.
func (o *ingestionObserver) maybeCarryAcrossHandoff(ctx context.Context, r inboundJournalRecord, session string, messages []json.RawMessage) (why string, out bool) {
	recovery := o.cfg.inboundRecovery
	if recovery == nil || o.cfg.gcAPIBase == "" || (o.cfg.draining != nil && o.cfg.draining.Load()) {
		return "", false
	}
	// With SLACK_ACKED_DELIVERY on, a line its ledger still owes is that
	// ledger's to redeliver: its drain posts the line to the new incarnation at
	// session start, and a carry of the same line would paste it into the
	// successor a second time. A line the ledger records as posted to an
	// incarnation other than this row's is one the drain has already given to
	// a later incarnation, acked since or not: the poll can ack it off the
	// ending conversation's queued command after the drain posted it. Any
	// other line acknowledged delivery acked, which its drain never posts
	// again, stays with the carry. So does the second copy for the conversation
	// that had the ledger's only one: the ledger sends that one no other.
	covered := o.cfg.ackedDelivery.coversHandoff(r, session)
	if covered && !o.cfg.ackedDelivery.gaveItOnce(r) {
		return whyLedger, false
	}
	info := analyzeTranscript(messages)
	carry, ok := recovery.observeHandoffCarry(r, info)
	if carry.Posting && o.cfg.inboundJournal.sentSecondCopy(r, session, carry.RedeliveredAt) {
		carry.Posting = false
		_ = recovery.changeHandoffCarry(r, func(c *inboundHandoffCarry) { c.Posting = false })
	}
	now := o.currentTime()
	beingRead := now.Before(carry.RedeliveredAt.Add(ingestionWindow))
	switch {
	case !r.tooOld(now):
	case beingRead:
		return "", true
	case recovery.sends(r.Channel, r.MessageTS, session):
		return whyHoldQueue, false
	case carry.RedeliveredCount > 0:
		return whySecondCopy(carry), false
	default:
		return whyTooOld, false
	}
	if !ok {
		if slices.Contains(r.QueuedSessions, r.TargetSessions[0]) {
			return whyGCQueued, false
		}
		return whyNoCopy, false
	}
	if !info.ready || info.convID == "" {
		return whyNoTranscript, false
	}
	// An adapter that stopped between the record of a copy and gc's answer to it left
	// nobody who knows whether it went out. That one is looked for as the first one is.
	here := carry.RedeliveredConvID == info.convID
	unknown := here && carry.Posting
	if here && !unknown || carry.RedeliveredCount >= maxHandoffCarryRedeliveries {
		return whySecondCopy(carry), beingRead
	}
	if unknown && beingRead {
		return "", true
	}
	if now.Before(carry.NextPostAt) {
		return cmp.Or(carry.NotPosted, whyRefused), false
	}
	convChanged := carry.ObservedConvID != "" && info.convID != carry.ObservedConvID
	startedAfterDelivery := carry.ObservedConvID == "" && !info.earliestTS.IsZero() && info.earliestTS.After(r.handedOff())
	next := convChanged || startedAfterDelivery
	gone := recovery.deletedIn(r.Channel)
	owed, over := carry.open(o.cfg, r, gone)
	if over != "" {
		return over, false
	}
	if voice := owed.voice(); voice == voiceReaction || !next && voice != voicePerson {
		return whyNoPerson, false // a reaction rides behind a line, so that it never wakes a session alone
	}
	if !next || unknown {
		var send bool
		if owed, why, send = o.mayBeLost(ctx, r, carry, owed, session, info, messages); !send {
			return why, why == ""
		}
	}
	phase, status, reason, mark := "sent_again", "sent_again", "the session shows nothing of it", markBesideFirst
	if next {
		if covered {
			return whyLedger, false
		}
		phase, status, reason, mark = "handoff_redeliver", "handoff_redelivered", "", markSecondCopy
	}
	if unknown {
		reason = "the adapter stopped while it sent the copy before this one, and the session shows none"
	}
	body := renderHandoffCarryBody(o.cfg, owed, mark, now)
	notPosted := func(why string) string {
		_ = recovery.changeHandoffCarry(r, func(c *inboundHandoffCarry) {
			c.RedeliveredConvID, c.RedeliveredAt, c.RedeliveredCount, c.Posting, c.Part = carry.RedeliveredConvID, carry.RedeliveredAt, carry.RedeliveredCount, carry.Posting, carry.Part
			c.NextPostAt, c.NotPosted = now.Add(retryLadderDelay(inboundHoldBackoff, c.Refusals, 0)), why
			c.Refusals++
		})
		return why
	}
	// On record before the post, as one that is about to be sent: gc goes on with one whose
	// answer is lost, and after a start nobody would know of it. Without the record there
	// is no post. Nor is there one when a line was deleted during the look.
	deleted := false
	if err := recovery.changeHandoffCarry(r, func(c *inboundHandoffCarry) {
		if deleted = c.Inbound.Text != carry.Inbound.Text || !maps.Equal(recovery.deletedLocked(r.Channel), gone); deleted {
			return
		}
		c.RedeliveredConvID, c.RedeliveredAt, c.NextPostAt, c.Posting, c.Part = info.convID, now, time.Time{}, true, owed.Part
		c.RedeliveredCount++
	}); err != nil {
		return notPosted(whyNoRecord), false
	}
	if deleted {
		return "", true // the next look has what is left
	}
	receipt, err := postHandoffCarry(ctx, o.cfg, session, body, carry)
	if notTaken(receipt, err, o.cfg.deliveryReceiptGate) {
		log.Printf("ingestion observer: gc did not take a second copy chan=%s ts=%s session=%s outcome=%s error=%v",
			sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100), receipt.logField(receipt.verdict(o.cfg.deliveryReceiptGate)), err)
		return notPosted(whyRefused), false
	}
	if err != nil && ctx.Err() != nil {
		return "", true // the adapter stops, and this copy can have gone out or not
	}
	if err != nil {
		log.Printf("ingestion observer: gc gave no answer to a second copy, it counts as sent chan=%s ts=%s session=%s: %v",
			sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100), err)
	}
	// When this one is not saved, the row below tells the next adapter that the copy went out.
	if err := recovery.changeHandoffCarry(r, func(c *inboundHandoffCarry) {
		c.RedeliveredReceipt, c.Posting = cmp.Or(receipt.id, c.RedeliveredReceipt), false
	}); err != nil {
		reason = strings.TrimPrefix(reason+"; the adapter could not write down that this copy went out", "; ")
	}
	if o.cfg.inboundJournal != nil {
		audit := inboundJournalRecord{
			Phase:              phase,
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
			Status:             status,
			Reason:             reason,
			Windows:            r.Windows,
			PayloadSHA256:      r.PayloadSHA256,
			ProofKind:          r.ProofKind,
			DeliveredAt:        r.DeliveredAt,
			StartedAt:          r.StartedAt,
		}
		if err := o.cfg.inboundJournal.append(audit); err != nil {
			log.Printf("ingestion observer: persist %s row: %v", phase, err)
		}
	}
	log.Printf("ingestion observer: %s chan=%s ts=%s session=%s conv=%s orig_receipt=%s receipt=%s", status,
		sanitizeReceiptLogValue(r.Channel, 64), sanitizeReceiptLogValue(r.MessageTS, 64), sanitizeReceiptLogValue(session, 100),
		sanitizeReceiptLogValue(info.convID, 64), receiptLogID(r.ReceiptID), receiptLogID(receipt.id))
	return "", true
}

// owesDeletionNotice reports a deleted line that will be posted again, now as the
// notice of its deletion. Until gc answers that post only the old text is known to
// it, and the old text must not end the line. Where no post follows, because gc's
// answer to the old copy is still out or never came, the old text shows that the
// line had arrived before its sender deleted it, as any delivered line.
func (e inboundRecoveryEntry) owesDeletionNotice() bool {
	return e.Inbound.Text == deletedBySenderNotice && e.Submission != nil && !strings.Contains(e.Submission.Inbound.Text, deletedBySenderNotice) &&
		!e.PendingReceipt && e.UncertainSince.IsZero() && e.ReplayBlockedReason == ""
}

func recoveryIngestionProbe(cfg config, e inboundRecoveryEntry) inboundJournalRecord {
	msg := e.Inbound
	if e.Submission != nil && !e.owesDeletionNotice() {
		msg = e.Submission.message()
	} else if msg.Text == deletedBySenderNotice && !e.Rendered && e.AliasSessionID == "" {
		// A reply in a thread goes out with a line before it that names the thread.
		msg.Text = e.pending().bareReminderParts(msg.Conversation.ConversationID).assemble(msg.Text)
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
		PayloadSHA256:  lineDigest(payload),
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
			e.TargetSessions = r.sessionsToProve(e)
			out[key] = e
		}
	}
	return out
}

// sessionsToProve are those that have to show a held line, or to answer it. Until
// a finished answer of gc has listed them, all sessions known of the channel count
// besides the named ones: when a delivery takes long, gc answers "pending" with the
// session that the channel is bound to and lists no others.
func (r *inboundRecovery) sessionsToProve(e inboundRecoveryEntry) []string {
	settled := e.AliasSessionID != "" || e.QueuedHandoff != nil || e.TargetsListed
	if settled && len(e.TargetSessions) > 0 || r.knownSessions == nil {
		return e.TargetSessions
	}
	return withSessions(e.TargetSessions, r.knownSessions(e.Inbound.Conversation.ConversationID))
}

// heldConversation is what a held line knows of one of its sessions: the
// conversation that the session was in when the line was last looked for, and the
// proof that an earlier one answered the line, with the digest of the text that it
// answered.
type heldConversation struct {
	Name     string             `json:"name"`
	Answered *ingestionEvidence `json:"answered,omitempty"`
	Text     string             `json:"text,omitempty"`
}

func (r *inboundRecovery) conversation(key, session string) heldConversation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Entries[key].Conversations[session]
}

func (r *inboundRecovery) setConversation(key, session string, c heldConversation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.state.Entries[key]
	if !ok {
		return
	}
	// Copies of the entry share the map.
	if e.Conversations = maps.Clone(e.Conversations); e.Conversations == nil {
		e.Conversations = map[string]heldConversation{}
	}
	e.Conversations[session] = c
	r.state.Entries[key] = e
	if err := r.saveLocked(); err != nil {
		r.dirty = true
		log.Printf("inbound recovery conversation persist: %v", err)
	}
}

// endedHeldProof is endedProof for a held line. An earlier conversation is asked
// once, when another one has begun. Its yes stays on record, because the line ends
// only when every session that it was for has it, and another one can take longer.
func (o *ingestionObserver) endedHeldProof(key, session, present string, p inboundJournalRecord) *ingestionEvidence {
	c := o.cfg.inboundRecovery.conversation(key, session)
	if ended := c.Name; present != "" && present != ended {
		c.Name = present
		if proof := o.endedProof(p, ended); proof != nil {
			c.Answered, c.Text = proof, p.PayloadSHA256
		}
		o.cfg.inboundRecovery.setConversation(key, session, c)
	}
	if c.Text != p.PayloadSHA256 {
		return nil // the sender deleted the line since, and the session has to hear of that
	}
	return c.Answered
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
		sessions := probe.TargetSessions
		if !slices.Contains(sessions, act.SessionID) {
			continue
		}
		if e.QueuedHandoff != nil {
			sessions = []string{act.SessionID} // the hand-off counts its sessions one by one
		}
		r.settleEntryBySessionProof(key, provenByAll(sessions, func(session string) *ingestionEvidence {
			p := probe
			p.TargetSessions, p.CanonicalSessionID = []string{session}, session
			proof, _, _ := j.sessionActProof(p)
			return proof
		}))
	}
}

// provenByAll looks for a line in every session it was for. It returns the last
// proof, or none when one session lacks the line: one session's copy does not
// speak for another one's.
func provenByAll(sessions []string, look func(session string) *ingestionEvidence) (proof *ingestionEvidence) {
	for _, session := range sessions {
		if session == "" {
			continue
		}
		if proof = look(session); proof == nil {
			return nil
		}
	}
	return proof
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
		targets := slices.DeleteFunc(slices.Clone(probe.TargetSessions), func(session string) bool { return session == "" })
		type shownLine struct {
			row   inboundJournalRecord
			proof *ingestionEvidence
		}
		var shown []shownLine
		for _, session := range targets {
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
			if proof == nil {
				proof = o.replayProof(p)
			}
			if proof == nil {
				present := ""
				if fetchErr[session] == nil {
					present = o.conversation(session, messages)
				}
				proof = o.endedHeldProof(key, session, present, p)
			}
			if e.observingQueue() {
				if proof == nil && !e.QueuedHandoff.EndedAt.IsZero() && o.cfg.inboundJournal != nil {
					// After gc's last word on a quick answer the session's own
					// answer in Slack counts too: gc did not speak for it, or
					// called every copy cut short.
					proof, _, _ = o.cfg.inboundJournal.sessionActProof(p)
				}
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
			if proof == nil {
				// A hand-off counts its sessions one by one. Any other line was for
				// this session too and stays open, but the others are looked at: one
				// that hands off meanwhile takes what it answered out of sight.
				continue
			}
			p.HandoffSessions = []string{session}
			shown = append(shown, shownLine{p, proof})
			if e.QueuedHandoff == nil && len(shown) < len(targets) {
				continue
			}
			if !o.cfg.inboundRecovery.settleEntryBySessionProof(key, proof) {
				shown = nil
				continue
			}
			for _, s := range shown {
				if o.cfg.inboundJournal == nil {
					break
				}
				if err := o.markIngested(s.row, s.proof); err != nil {
					log.Printf("ingestion observer: record recovered ingestion: %v", err)
				}
			}
			break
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
	obs := &ingestionObserver{cfg: cfg, now: now}
	return provenByAll(probe.TargetSessions, func(session string) *ingestionEvidence {
		p := probe
		p.TargetSessions = []string{session}
		if cfg.gcAPIBase != "" {
			reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			messages, err := obs.fetchTranscript(reqCtx, session)
			cancel()
			if err == nil {
				if canonical := obs.resolved[session]; canonical != "" {
					p.CanonicalSessionID = canonical
				}
				if proof := ingestionTranscriptProof(messages, p); proof != nil {
					return proof
				}
			}
		}
		if cfg.inboundJournal != nil {
			if proof, _, err := cfg.inboundJournal.sessionActProof(p); err == nil && proof != nil {
				return proof
			}
		}
		return nil
	})
}
