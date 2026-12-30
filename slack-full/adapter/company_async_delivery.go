package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	companyAsyncResultTimeout        = 4 * time.Minute
	companyAsyncSuccessEvent         = "request.result.session.message"
	companyAsyncFailureEvent         = "request.failed"
	companyAsyncMessageOperation     = "session.message"
	companyDetailAwaitingMessage     = "awaiting_session_message_result"
	companyMaxAsyncResponseBodyBytes = 4096
	companyMaxAsyncDetailBytes       = 4096
	companyMaxAsyncRequestIDBytes    = 128
)

type companyPostResult struct {
	disposition postDisposition
	detail      string
	errorCode   string
	requestID   string
	eventCursor string
	noticeKind  string
	gave        string // gc's id of the session that got the message, when its result names it
}

type companyAsyncAccepted struct {
	Status      string `json:"status"`
	RequestID   string `json:"request_id"`
	EventCursor string `json:"event_cursor"`
}

type companyAsyncEnvelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type companyAsyncFailure struct {
	RequestID    string `json:"request_id"`
	Operation    string `json:"operation"`
	ErrorCode    string `json:"error_code"`
	ErrorMessage string `json:"error_message"`
}

func normalizeCompanyAsyncAcceptance(accepted companyAsyncAccepted) (requestID, eventCursor string, err error) {
	if accepted.Status != "accepted" {
		return "", "", fmt.Errorf("async acceptance status %q, want accepted", accepted.Status)
	}
	requestID = strings.TrimSpace(accepted.RequestID)
	if requestID == "" {
		return "", "", fmt.Errorf("async acceptance missing request_id")
	}
	if requestID != accepted.RequestID || len(requestID) > companyMaxAsyncRequestIDBytes {
		return "", "", fmt.Errorf("async acceptance invalid request_id")
	}
	for i := 0; i < len(requestID); i++ {
		if requestID[i] < '!' || requestID[i] > '~' {
			return "", "", fmt.Errorf("async acceptance invalid request_id")
		}
	}

	eventCursor = strings.TrimSpace(accepted.EventCursor)
	if eventCursor == "" {
		eventCursor = "0"
	} else if eventCursor != accepted.EventCursor {
		return "", "", fmt.Errorf("async acceptance invalid event_cursor")
	}
	seq, parseErr := strconv.ParseUint(eventCursor, 10, 64)
	if parseErr != nil {
		return "", "", fmt.Errorf("async acceptance invalid event_cursor")
	}
	return requestID, strconv.FormatUint(seq, 10), nil
}

func boundCompanyAsyncDetail(detail string) string {
	detail = strings.TrimSpace(detail)
	if len(detail) <= companyMaxAsyncDetailBytes {
		return detail
	}
	const suffix = "..."
	detail = detail[:companyMaxAsyncDetailBytes-len(suffix)]
	for !utf8.ValidString(detail) {
		detail = detail[:len(detail)-1]
	}
	return detail + suffix
}

// mergeCompanyTargetResult makes target settlement monotonic across a stale
// generation retry or overlapping recovery watcher. A terminal target never
// moves backward, and the first durable async correlation cannot be erased or
// replaced by a late uncorrelated result.
func mergeCompanyTargetResult(targets map[string]TargetDelivery, key string, next TargetDelivery) {
	current, ok := targets[key]
	if !ok {
		targets[key] = next
		return
	}
	if current.Status == companyTargetDelivered || current.Status == companyTargetFailed {
		return
	}
	// Of a line that waited for its next step: a newer post, or an end it
	// reached without one.
	newerTry := current.waiting() && (next.Attempts > current.Attempts || (next.Attempts == current.Attempts && next.RequestID == ""))
	if current.RequestID != "" && next.RequestID != current.RequestID && !newerTry {
		return
	}
	targets[key] = next
}

// companyTargetAPI resolves the supervisor base and city for a frozen target.
// City-qualified bindings use the same mapping for POST and event recovery.
func (g *companyGateway) companyTargetAPI(td TargetDelivery) (string, string, error) {
	targetCity, apiBase := td.City, g.cfg.gcAPIBase
	if targetCity == "" {
		targetCity = g.cfg.cityName
	} else if targetCity != g.cfg.cityName {
		mapped, ok := g.cfg.companyCityAPIs[targetCity]
		if !ok {
			return "", "", fmt.Errorf("no SLACK_COMPANY_CITY_APIS entry for city %q", targetCity)
		}
		apiBase = mapped
	}
	return targetCity, apiBase, nil
}

// persistCompanyMessageAcceptance is the durability boundary between the 202
// response and the SSE wait. Recovery sees the correlation before this worker
// opens the stream, so an adapter restart resumes the request rather than
// submitting the message a second time.
func (g *companyGateway) persistCompanyMessageAcceptance(r *IngressReceipt, key string, td *TargetDelivery, accepted companyPostResult) error {
	td.RequestID = accepted.requestID
	td.EventCursor = accepted.eventCursor
	td.Status = companyTargetPending
	td.NoticeKind = "pending"
	td.Detail = companyDetailAwaitingMessage
	snapshot := *td
	return g.commitReceipt(r, func(cur *IngressReceipt) {
		if cur.Targets == nil {
			cur.Targets = make(map[string]TargetDelivery, 1)
		}
		mergeCompanyTargetResult(cur.Targets, key, snapshot)
		*td = cur.Targets[key]
		cur.Status, cur.Reason = computeReceiptStatus(cur.Targets)
	})
}

// settleCompanyAsyncTarget waits for the result of an accepted post. When ctx
// ends the wait, the target stays accepted and pending as it was.
func (g *companyGateway) settleCompanyAsyncTarget(ctx context.Context, td *TargetDelivery) companyPostResult {
	if td.Status == companyTargetDelivered {
		return companyPostResult{disposition: postDelivered}
	}
	if td.Status == companyTargetFailed {
		return companyPostResult{disposition: postDefinitive, detail: td.Detail}
	}
	if td.PostedAt.IsZero() { // accepted by an adapter that did not record it
		td.PostedAt = td.UpdatedAt
	}
	limit := g.asyncResultTimeout
	if limit <= 0 {
		limit = companyAsyncResultTimeout
	}
	result := g.awaitCompanyMessageResult(ctx, *td, resultWait(limit, td.PostedAt, g.now()))
	if ctx.Err() != nil && result.disposition == postRetryable {
		return result
	}
	td.NoticeKind = result.noticeKind
	now := g.now().UTC()
	td.UpdatedAt = now
	switch result.disposition {
	case postDelivered:
		td.Status = companyTargetDelivered
		td.Detail = ""
	case postRetryable:
		td.Status = companyTargetPending
		td.Detail = result.detail
		g.deliveryFailures.Add(1)
		if now.Sub(td.PostedAt) >= companyPostSettled {
			result.disposition = postUnknown // gc will not name a result any more
			td.endUnknown(result.detail, now)
		}
	default:
		g.deliveryFailures.Add(1)
		if result.disposition = td.endOfPaste(result, now); result.disposition != postDefinitive {
			return result
		}
		td.Status = companyTargetFailed
		td.Detail = result.detail
	}
	return result
}

// awaitCompanyMessageResult watches the target city's durable event stream for
// the terminal result of one already-accepted session.message request. Stream
// interruption is retryable and never causes another POST because RequestID
// remains on the target.
func (g *companyGateway) awaitCompanyMessageResult(ctx context.Context, td TargetDelivery, wait time.Duration) companyPostResult {
	if strings.TrimSpace(td.RequestID) == "" {
		return companyPostResult{disposition: postDefinitive, detail: "missing async request_id"}
	}
	targetCity, apiBase, err := g.companyTargetAPI(td)
	if err != nil {
		return companyPostResult{disposition: postDefinitive, detail: err.Error()}
	}
	cursor := strings.TrimSpace(td.EventCursor)
	if cursor == "" {
		cursor = "0"
	}
	target := fmt.Sprintf("%s/v0/city/%s/events/stream?after_seq=%s",
		strings.TrimRight(apiBase, "/"), url.PathEscape(targetCity), url.QueryEscape(cursor))
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return companyPostResult{disposition: postDefinitive, detail: "build event-stream request: " + err.Error()}
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-GC-Request", companyDeliverRequestTag)

	client := g.eventClient
	if client == nil {
		client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: companyDeliverTimeout}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return companyPostResult{disposition: postRetryable, detail: "event stream: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, companyMaxAsyncResponseBodyBytes))
		return companyPostResult{disposition: postRetryable, detail: boundCompanyAsyncDetail(fmt.Sprintf("event stream %s: %s", resp.Status, strings.TrimSpace(string(body))))}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if data.Len() == 0 {
				continue
			}
			result, matched := decodeCompanyMessageEvent(data.String(), td.RequestID)
			data.Reset()
			if matched {
				return result
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			part := strings.TrimPrefix(line, "data:")
			part = strings.TrimPrefix(part, " ")
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(part)
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return companyPostResult{disposition: postRetryable, detail: "event stream: " + ctx.Err().Error()}
		}
		return companyPostResult{disposition: postRetryable, detail: "event stream read: " + err.Error()}
	}
	if ctx.Err() != nil {
		return companyPostResult{disposition: postRetryable, detail: "event stream: " + ctx.Err().Error()}
	}
	return companyPostResult{disposition: postRetryable, detail: "event stream closed before request result"}
}

func decodeCompanyMessageEvent(data, requestID string) (companyPostResult, bool) {
	var env companyAsyncEnvelope
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		return companyPostResult{}, false
	}
	switch env.Type {
	case companyAsyncSuccessEvent:
		var payload struct {
			RequestID string `json:"request_id"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(env.Payload, &payload) != nil || payload.RequestID != requestID {
			return companyPostResult{}, false
		}
		return companyPostResult{disposition: postDelivered, noticeKind: "delivered", gave: payload.SessionID}, true
	case companyAsyncFailureEvent:
		var payload companyAsyncFailure
		if json.Unmarshal(env.Payload, &payload) != nil || payload.RequestID != requestID || payload.Operation != companyAsyncMessageOperation {
			return companyPostResult{}, false
		}
		detail := strings.TrimSpace(payload.ErrorCode)
		if payload.ErrorMessage != "" {
			if detail != "" {
				detail += ": "
			}
			detail += payload.ErrorMessage
		}
		if detail == "" {
			detail = "session.message failed"
		}
		return companyPostResult{disposition: postDefinitive, detail: boundCompanyAsyncDetail(detail), errorCode: strings.TrimSpace(payload.ErrorCode)}, true
	default:
		return companyPostResult{}, false
	}
}

// finishTargets ends one delivery pass: it waits for the results of the
// accepted posts, records every target and follows up on what was recorded.
func (g *companyGateway) finishTargets(r *IngressReceipt, surface string, hydration companyHydration, results map[string]TargetDelivery, removeKeys map[string]bool, awaiting []string, sleeping map[string]bool) deliverOutcome {
	eyes := g.awaitResults(r, surface, hydration, results, removeKeys, awaiting, sleeping)
	now := g.now()
	for k, td := range results {
		results[k] = g.leaveTarget(r, td, now)
	}
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		if cur.Targets == nil {
			cur.Targets = make(map[string]TargetDelivery, len(results))
		}
		for k := range removeKeys {
			delete(cur.Targets, k)
		}
		for k, v := range results {
			mergeCompanyTargetResult(cur.Targets, k, v)
		}
		cur.Status, cur.Reason = computeReceiptStatus(cur.Targets)
		if eyes != "" && cur.AckState == ackStateNone {
			cur.AckState = eyes
		}
		g.oweFailureAck(cur)
		cur.NoticeDue = g.owesNotice(cur, now)
	}); err != nil {
		log.Printf("%s: finalize %s: %v", surface, r.ID, err)
		return deliverError
	}
	g.settleCompanyRenderRecords(r, results, hydration)
	g.settleHeldLines(r)
	g.tellAboutLateLines(r)
	if isTerminalStatus(r.Status) {
		// delivered / failed: run the terminal visible-ack hook, then advance
		// the chain.
		g.applyTerminalAck(r)
		return deliverTerminal
	}
	// A pending target remains: abort the chain remainder — the next pass
	// rebuilds and resumes.
	return deliverPending
}

// leaveTarget completes what a pass found out about one target.
func (g *companyGateway) leaveTarget(r *IngressReceipt, td TargetDelivery, now time.Time) TargetDelivery {
	if td.waiting() && !td.postUnanswered() && td.Detail != companyDetailBehindOlderLine && td.refusedForADay(r, now) {
		g.endRefusedLine(r, &td)
	}
	if td.Status == companyTargetFailed && td.BehindCut && !strings.HasPrefix(td.Detail, companyDetailUnknownPrefix) {
		// Whatever ended it, an earlier copy may stand behind a cut.
		td.Detail = companyDetailUnknownPrefix + td.Detail
	}
	if td.Status == companyTargetPending && td.RequestID == "" {
		td.keepPlace() // this pass did not get the line to the session
	}
	return td
}

// awaitResults waits for all accepted posts side by side. It ends when a line
// of this pass is due for its next step, or the sweep for the next look for its
// session, or that step would wait for the others too. They stay accepted, and the
// next pass asks again. It puts the 👀 on the message as soon as one session has the
// line, and returns the AckState that the end of the pass records.
func (g *companyGateway) awaitResults(r *IngressReceipt, surface string, hydration companyHydration, results map[string]TargetDelivery, removeKeys map[string]bool, awaiting []string, sleeping map[string]bool) (eyes string) {
	if len(awaiting) > 0 {
		g.recordLeft(r, surface, hydration, results, removeKeys)
	}
	type settled struct {
		key    string
		td     TargetDelivery
		result companyPostResult
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, td := range results {
		due := td.RetryAt
		if td.lacksSession() {
			due = g.nextSessionTry(td)
		} else if !td.waiting() {
			continue
		}
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, due.Sub(g.now()))
		defer stop()
	}
	done := make(chan settled, len(awaiting))
	line := *r // recordLeft writes r while a look for the line goes on
	for _, key := range awaiting {
		go func(td TargetDelivery) {
			result := g.settleCompanyAsyncTarget(ctx, &td)
			if result.disposition == postDelivered {
				g.takeSuccess(&line, surface, &td)
			}
			done <- settled{key, td, result}
		}(results[key])
	}
	for open := len(awaiting) - 1; open >= 0; open-- {
		s := <-done
		td := s.td
		switch s.result.disposition {
		case postDelivered:
			if sleeping[s.key] && g.sessionAsleepNow(td.City, td.Session) {
				// The event confirmed delivery, but the wake did not take and
				// the session is still asleep: boot a runtime for it.
				g.deliveredAsleep.Add(1)
				log.Printf("%s: delivered to still-asleep session receipt=%s session=%s", surface, r.ID, td.Session)
				g.tryBoot(r, td)
			}
		case postRetryable:
			log.Printf("%s: async result pending receipt=%s session=%s request=%q detail=%q", surface, r.ID, td.Session, td.RequestID, s.result.detail)
		case postRefused, postUnknown:
			logHeldLine(surface, r.ID, td)
			cancel()
		default:
			log.Printf("%s: async delivery failed receipt=%s session=%s request=%q detail=%q", surface, r.ID, td.Session, td.RequestID, s.result.detail)
		}
		results[s.key] = td
		if eyes == "" && td.arrived() {
			eyes = g.placeEyes(r)
		}
		if open > 0 {
			g.recordLeft(r, surface, hydration, results, removeKeys)
		}
	}
	return eyes
}
