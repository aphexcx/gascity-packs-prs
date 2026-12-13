package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestAckedDeliveryHelperProcess launches either a real gc-slack-adapter child
// process (for SIGKILL / restart durability tests) or a real session stand-in
// child process (for SIGKILL mid-delivery tests). Inert during normal `go test`.
func TestAckedDeliveryHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_WANT_ACKED_HELPER_PROCESS")
	switch mode {
	case "":
		return
	case "adapter":
		if base := os.Getenv("TEST_SLACK_API_BASE"); base != "" {
			slackAPIBase = base
		}
		// gc's own bound on a request it accepted, shortened so a test can
		// reach it (gp-4sje).
		if raw := os.Getenv("TEST_ACKED_GC_REQUEST_BOUND"); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil {
				ackedGCRequestBound = d
			}
		}
		main()
		os.Exit(0)
	case "session":
		// Stand-in session process: hold open until killed with SIGKILL or SIGTERM.
		if readyFile := os.Getenv("TEST_SESSION_READY_FILE"); readyFile != "" {
			_ = os.WriteFile(readyFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
		}
		for {
			time.Sleep(10 * time.Second)
		}
	default:
		os.Exit(2)
	}
}

type ackedDeliveredItem struct {
	Incarnation string
	Running     bool
	Channel     string
	MessageTS   string
	Text        string
	DedupKey    string
	DeliveryID  string
	At          time.Time
	// Route is "inbound" for a hand-off by the room's route (/extmsg/inbound)
	// and "session" for one by the session's own message route.
	Route     string
	ReceiptID string
}

var ackedTagRe = regexp.MustCompile(`\[acked-delivery:([^\]]+)\]`)

// A session-route reminder names its Slack ts as "ts=<ts>;" (mention-only
// form) or "Slack ts <ts>" (address-by-handle form), and its conversation in
// the reply command.
var (
	ackedSessionTSRe   = regexp.MustCompile(`(?:\(ts=|Slack ts )([0-9]+\.[0-9]+)`)
	ackedSessionConvRe = regexp.MustCompile(`--conversation-id ([A-Za-z0-9]+)`)
)

type mockAckedGC struct {
	mu                 sync.Mutex
	sessionID          string
	sessionAlias       string
	sessionName        string
	running            bool
	noSession          bool
	state              string
	activity           string
	instanceToken      string
	generation         int
	sessionKey         string // deliberately preserved across kill+resume (CHECK FIRST)
	busyQueueOnly      bool   // true: paste into queue-operation enqueue only (never rendered)
	renderAsQueuedCmd  bool   // true: render as Claude attachment queued_command (attachment.prompt)
	omitRepeatTagLater bool   // N2: after first render, emit follow-up turns without the tag
	receiptSeq         int
	inboundCount       int
	delayFirstDM       time.Duration
	dmDelayed          bool
	drainHoldCh        chan struct{}
	drainHolding       bool
	drainStartedCh     chan struct{}
	deliveries         []ackedDeliveredItem
	transcript         []json.RawMessage
	sessionPolls       int
	beadPolls          int
	// noRoute lists conversations gc has no session bound for: a hand-off
	// to the room's route there is answered no_route.
	noRoute         map[string]bool
	noRouteReceipts []string
	// sessionMessageRejects counts session-route posts refused while the
	// session was not running.
	sessionMessageRejects int
	// sessionAsync makes the session's own message route answer as gc
	// does: 202 accepted with a request id and an event cursor, and the
	// request's outcome later on the events stream (request.result.
	// session.message, or request.failed), in mention_only_test.go's form.
	sessionAsync bool
	// sessionFailNext: the next N accepted posts conclude request.failed
	// and reach no session.
	sessionFailNext int
	// sessionBusy, while set, queues every accepted post for a busy
	// session: nothing is delivered and no outcome is reported until
	// releaseSessionBusy (the session's next idle boundary).
	sessionBusy      chan struct{}
	sessionReqSeq    int
	sessionReqFailed map[int]bool
	sessionReqHold   map[int]chan struct{}
	sessionQueued    []ackedDeliveredItem
	sessionQueuedTr  []json.RawMessage
	// sessionQueuedReq is the request number of each queued post;
	// sessionReqEnd[n] ends request n's wait on the events stream before
	// the idle boundary (failHeldRequest, loseHeldRequests), and
	// sessionReqLost marks a request gc no longer holds (gp-4sje).
	sessionQueuedReq []int
	sessionReqEnd    map[int]chan struct{}
	sessionReqLost   map[int]bool
	// sessionPostDelay: the session's own route takes this long to answer
	// a post (gp-4sje).
	sessionPostDelay time.Duration
	// sessionPosts is the time of every post to the session's own route,
	// and sessionPostTS the Slack ts each one carried.
	sessionPosts  []time.Time
	sessionPostTS []string
	// eventsUnavailable: gc's events stream does not answer (503), as
	// while gc restarts (gp-2nw3).
	eventsUnavailable bool
	// sessionReadsDown: gc's session read (GET /session/{id}) fails
	// (500), so the adapter's probe of the target errs (gp-2nw3).
	sessionReadsDown bool
	// roomSession maps a conversation to the one session gc binds there,
	// which is not the guaranteed target: the room's route delivers to that
	// session alone, and only its transcript shows the line.
	roomSession           map[string]string
	roomSessionGot        []string
	roomSessionTranscript []json.RawMessage
	server                *httptest.Server
}

func newMockAckedGC(t *testing.T) *mockAckedGC {
	t.Helper()
	m := &mockAckedGC{
		sessionID:     "session-example",
		sessionAlias:  "mayor",
		sessionName:   "mayor-example",
		running:       true,
		state:         "awake",
		activity:      "idle",
		instanceToken: "tok-incarnation-1",
		generation:    1,
		sessionKey:    "resume-key-constant-across-kill",
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockAckedGC) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(path, "/extmsg/adapters"):
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	case strings.HasSuffix(path, "/extmsg/bindings"):
		m.mu.Lock()
		sid := m.sessionID
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"Conversation": map[string]string{"conversation_id": "D0EXAMPLE1", "kind": "dm"}, "SessionID": sid, "Status": "active"},
				{"Conversation": map[string]string{"conversation_id": "C0EXAMPLE1", "kind": "room"}, "SessionID": sid, "Status": "active"},
			},
		})
		return
	case strings.HasSuffix(path, "/extmsg/inbound"):
		body, _ := io.ReadAll(r.Body)
		var env struct {
			Message externalInboundMessage `json:"message"`
		}
		_ = json.Unmarshal(body, &env)
		msg := env.Message

		m.mu.Lock()
		if other := m.roomSession[msg.Conversation.ConversationID]; other != "" {
			m.receiptSeq++
			rcptID := fmt.Sprintf("rcpt-room-%d", m.receiptSeq)
			m.roomSessionGot = append(m.roomSessionGot, msg.ProviderMessageID)
			raw, _ := json.Marshal(map[string]any{
				"type":      "user",
				"uuid":      fmt.Sprintf("uuid-room-%d", m.receiptSeq),
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"message":   map[string]any{"role": "user", "content": buildMockReminderEnvelope(msg)},
			})
			m.roomSessionTranscript = append(m.roomSessionTranscript, raw)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"delivery": map[string]any{
					"id": rcptID, "status": "delivered", "delivered": 1, "expected": 1,
					"members": []map[string]any{{"session_id": other, "status": "delivered", "delivered": 1, "expected": 1}},
				},
			})
			return
		}
		if m.noRoute[msg.Conversation.ConversationID] {
			m.receiptSeq++
			rcptID := fmt.Sprintf("rcpt-noroute-%d", m.receiptSeq)
			m.noRouteReceipts = append(m.noRouteReceipts, rcptID)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"delivery": map[string]any{"id": rcptID, "status": "no_route", "delivered": 0, "expected": 0},
			})
			return
		}
		m.mu.Unlock()

		var delay time.Duration
		var holdCh chan struct{}
		m.mu.Lock()
		if m.delayFirstDM > 0 && !m.dmDelayed && msg.Conversation.Kind == "dm" {
			m.dmDelayed = true
			delay = m.delayFirstDM
		}
		if m.drainHolding && m.drainHoldCh != nil {
			holdCh = m.drainHoldCh
			if m.drainStartedCh != nil {
				select {
				case m.drainStartedCh <- struct{}{}:
				default:
				}
			}
		}
		m.mu.Unlock()

		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if holdCh != nil {
			select {
			case <-holdCh:
			case <-r.Context().Done():
				return
			}
		}

		m.mu.Lock()
		m.receiptSeq++
		m.inboundCount++
		rcptID := fmt.Sprintf("rcpt-%d", m.receiptSeq)
		tag := ""
		if sub := ackedTagRe.FindStringSubmatch(msg.Text); len(sub) == 2 {
			tag = sub[1]
		}
		item := ackedDeliveredItem{
			Incarnation: m.instanceToken,
			Running:     m.running,
			Channel:     msg.Conversation.ConversationID,
			MessageTS:   msg.ProviderMessageID,
			Text:        msg.Text,
			DedupKey:    msg.DedupKey,
			DeliveryID:  tag,
			At:          time.Now().UTC(),
			Route:       "inbound",
			ReceiptID:   rcptID,
		}
		m.deliveries = append(m.deliveries, item)

		// Build rendered or queue-only transcript line matching gc's extmsg envelope.
		if m.running {
			reminder := buildMockReminderEnvelope(msg)
			nowTS := time.Now().UTC().Format(time.RFC3339Nano)
			entryID := fmt.Sprintf("uuid-%d", m.receiptSeq)
			if m.busyQueueOnly {
				// Claude Code queue-operation enqueue: NOT rendered!
				raw, _ := json.Marshal(map[string]any{
					"type":      "queue-operation",
					"operation": "enqueue",
					"uuid":      entryID,
					"timestamp": nowTS,
					"content":   reminder,
				})
				m.transcript = append(m.transcript, raw)
			} else if m.renderAsQueuedCmd {
				// Claude Code queued_command with <system-reminder> in attachment.prompt (empty rendered).
				raw, _ := json.Marshal(map[string]any{
					"type":      "attachment",
					"uuid":      entryID,
					"timestamp": nowTS,
					"attachment": map[string]any{
						"type":   "queued_command",
						"prompt": reminder,
					},
					"rendered": []any{},
				})
				m.transcript = append(m.transcript, raw)
			} else {
				raw, _ := json.Marshal(map[string]any{
					"type":      "user",
					"uuid":      entryID,
					"timestamp": nowTS,
					"message": map[string]any{
						"role":    "user",
						"content": reminder,
					},
				})
				m.transcript = append(m.transcript, raw)
			}
			if m.omitRepeatTagLater && !m.busyQueueOnly {
				followUp, _ := json.Marshal(map[string]any{
					"type":      "user",
					"uuid":      entryID + "-later",
					"timestamp": time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano),
					"message": map[string]any{
						"role":    "user",
						"content": "later turn with hook_text=new (tag not repeated)",
					},
				})
				m.transcript = append(m.transcript, followUp)
			}
		}
		sid := m.sessionID
		m.mu.Unlock()

		_ = json.NewEncoder(w).Encode(map[string]any{
			"delivery": map[string]any{
				"id":        rcptID,
				"status":    "delivered",
				"delivered": 1,
				"expected":  1,
				"members": []map[string]any{
					{"session_id": sid, "status": "delivered", "delivered": 1, "expected": 1},
				},
			},
		})
		return
	case r.Method == http.MethodPost && strings.Contains(path, "/session/") && strings.HasSuffix(path, "/messages"):
		// The session's own message route (mention-only lane, alias leg, and
		// the ledger's direct hand-off). A stopped session refuses it.
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &req)
		m.mu.Lock()
		delay := m.sessionPostDelay
		m.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		m.mu.Lock()
		m.sessionPosts = append(m.sessionPosts, time.Now())
		postTS := ""
		if sub := ackedSessionTSRe.FindStringSubmatch(req.Message); len(sub) == 2 {
			postTS = sub[1]
		}
		m.sessionPostTS = append(m.sessionPostTS, postTS)
		if !m.running {
			m.sessionMessageRejects++
			m.mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"session_not_running"}`)
			return
		}
		m.receiptSeq++
		rcptID := fmt.Sprintf("rcpt-%d", m.receiptSeq)
		item := ackedDeliveredItem{
			Incarnation: m.instanceToken,
			Running:     true,
			Text:        req.Message,
			At:          time.Now().UTC(),
			Route:       "session",
			ReceiptID:   rcptID,
		}
		if sub := ackedTagRe.FindStringSubmatch(req.Message); len(sub) == 2 {
			item.DeliveryID = sub[1]
		}
		if sub := ackedSessionTSRe.FindStringSubmatch(req.Message); len(sub) == 2 {
			item.MessageTS = sub[1]
		}
		if sub := ackedSessionConvRe.FindStringSubmatch(req.Message); len(sub) == 2 {
			item.Channel = sub[1]
		}
		raw, _ := json.Marshal(map[string]any{
			"type":      "user",
			"uuid":      fmt.Sprintf("uuid-%d", m.receiptSeq),
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"message":   map[string]any{"role": "user", "content": req.Message},
		})
		if m.sessionAsync {
			m.sessionReqSeq++
			n := m.sessionReqSeq
			switch {
			case m.sessionFailNext > 0:
				m.sessionFailNext--
				if m.sessionReqFailed == nil {
					m.sessionReqFailed = map[int]bool{}
				}
				m.sessionReqFailed[n] = true
			case m.sessionBusy != nil:
				if m.sessionReqHold == nil {
					m.sessionReqHold = map[int]chan struct{}{}
				}
				m.sessionReqHold[n] = m.sessionBusy
				m.sessionQueued = append(m.sessionQueued, item)
				m.sessionQueuedTr = append(m.sessionQueuedTr, raw)
				m.sessionQueuedReq = append(m.sessionQueuedReq, n)
			default:
				m.deliveries = append(m.deliveries, item)
				m.transcript = append(m.transcript, raw)
			}
			m.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"status":"accepted","request_id":"sm-req-%d","event_cursor":"%d"}`, n, n)
			return
		}
		m.deliveries = append(m.deliveries, item)
		m.transcript = append(m.transcript, raw)
		sid := m.sessionID
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"delivery": map[string]any{
				"id":        rcptID,
				"status":    "delivered",
				"delivered": 1,
				"expected":  1,
				"members": []map[string]any{
					{"session_id": sid, "status": "delivered", "delivered": 1, "expected": 1},
				},
			},
		})
		return
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/events/stream"):
		// gc's event stream: the outcome of the session-message request
		// whose cursor the reader resumes after. A held request's outcome
		// follows the session's next idle boundary (releaseSessionBusy).
		n, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		m.mu.Lock()
		if m.eventsUnavailable {
			m.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"events_unavailable"}`)
			return
		}
		hold := m.sessionReqHold[n]
		end := m.sessionReqEndLocked(n)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hold != nil {
			select {
			case <-hold:
			case <-end:
			case <-r.Context().Done():
				return
			}
		}
		m.mu.Lock()
		failed := m.sessionReqFailed[n]
		lost := m.sessionReqLost[n]
		m.mu.Unlock()
		if lost {
			// gc no longer holds the request: it never reports on it.
			<-r.Context().Done()
			return
		}
		if failed {
			_, _ = fmt.Fprintf(w, "event: event\nid: %d\ndata: {\"type\":\"request.failed\",\"payload\":{\"request_id\":\"sm-req-%d\",\"operation\":\"session.message\",\"error_code\":\"message_failed\",\"error_message\":\"queued=false\"}}\n\n", n+1, n)
			return
		}
		_, _ = fmt.Fprintf(w, "event: event\nid: %d\ndata: {\"type\":\"request.result.session.message\",\"payload\":{\"request_id\":\"sm-req-%d\"}}\n\n", n+1, n)
		return
	case strings.Contains(path, "/session/") && strings.HasSuffix(path, "/transcript"):
		m.mu.Lock()
		sid := m.sessionID
		msgs := append([]json.RawMessage(nil), m.transcript...)
		for _, other := range m.roomSession {
			if strings.Contains(path, "/session/"+other+"/") {
				sid = other
				msgs = append([]json.RawMessage(nil), m.roomSessionTranscript...)
				break
			}
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":         sid,
			"format":     "raw",
			"messages":   msgs,
			"pagination": map[string]any{"has_older_messages": false},
		})
		return
	case strings.Contains(path, "/session/"):
		m.mu.Lock()
		m.sessionPolls++
		if m.sessionReadsDown {
			m.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":"session_read_failed"}`)
			return
		}
		if m.noSession {
			m.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"not_found"}`)
			return
		}
		// Mirror gc f2300f8c48 internal/api/handler_sessions.go: intentionally
		// omit session_key and instance_token from /session/{id} response!
		resp := map[string]any{
			"id":           m.sessionID,
			"alias":        m.sessionAlias,
			"session_name": m.sessionName,
			"running":      m.running,
			"state":        m.state,
			"activity":     m.activity,
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
		return
	case strings.Contains(path, "/bead/"):
		m.mu.Lock()
		m.beadPolls++
		if m.noSession {
			m.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"not_found"}`)
			return
		}
		resp := map[string]any{
			"id": m.sessionID,
			"metadata": map[string]string{
				"instance_token": m.instanceToken,
				"generation":     strconv.Itoa(m.generation),
				"session_key":    m.sessionKey,
				"state":          m.state,
			},
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
		return
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found"}`)
	}
}

func buildMockReminderEnvelope(msg externalInboundMessage) string {
	provider := msg.Conversation.Provider
	if provider == "" {
		provider = "slack"
	}
	actorName := msg.Actor.DisplayName
	if actorName == "" {
		actorName = msg.Actor.ID
	}
	actorKind := "human"
	if msg.Actor.IsBot {
		actorKind = "agent"
	}
	footer := "\n\nMessage id: " + msg.ProviderMessageID
	if msg.ReplyToMessageID != "" {
		footer += " (in thread " + msg.ReplyToMessageID + ")"
	}
	footer += "\n\nReply via gc slack."
	return "<system-reminder>\nNew message in shared conversation " + provider + "/" + msg.Conversation.ConversationID + ":\n\n- " + actorName + " (" + actorKind + "): " + msg.Text + footer + "\n</system-reminder>"
}

func (m *mockAckedGC) deliveriesFor(incarnation string) []ackedDeliveredItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ackedDeliveredItem
	for _, d := range m.deliveries {
		if d.Incarnation == incarnation {
			out = append(out, d)
		}
	}
	return out
}

func (m *mockAckedGC) allDeliveries() []ackedDeliveredItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]ackedDeliveredItem(nil), m.deliveries...)
}

// releaseSessionBusy is the busy session's next idle boundary: every queued
// post reaches it, in the order gc accepted them, and gc reports each
// request delivered.
func (m *mockAckedGC) releaseSessionBusy() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for i := range m.sessionQueued {
		m.sessionQueued[i].At = now
	}
	m.deliveries = append(m.deliveries, m.sessionQueued...)
	m.transcript = append(m.transcript, m.sessionQueuedTr...)
	m.sessionQueued, m.sessionQueuedTr, m.sessionQueuedReq = nil, nil, nil
	if m.sessionBusy != nil {
		close(m.sessionBusy)
		m.sessionBusy = nil
	}
}

func (m *mockAckedGC) sessionReqEndLocked(n int) chan struct{} {
	if m.sessionReqEnd == nil {
		m.sessionReqEnd = map[int]chan struct{}{}
	}
	ch := m.sessionReqEnd[n]
	if ch == nil {
		ch = make(chan struct{})
		m.sessionReqEnd[n] = ch
	}
	return ch
}

// endHeldRequestLocked takes held request n out of the busy session's
// queue, so it never reaches the session, and ends its wait on the events
// stream; it reports whether n was held.
func (m *mockAckedGC) endHeldRequestLocked(n int) bool {
	for i, q := range m.sessionQueuedReq {
		if q != n {
			continue
		}
		m.sessionQueued = append(m.sessionQueued[:i:i], m.sessionQueued[i+1:]...)
		m.sessionQueuedTr = append(m.sessionQueuedTr[:i:i], m.sessionQueuedTr[i+1:]...)
		m.sessionQueuedReq = append(m.sessionQueuedReq[:i:i], m.sessionQueuedReq[i+1:]...)
		ch := m.sessionReqEndLocked(n)
		select {
		case <-ch:
		default:
			close(ch)
		}
		return true
	}
	return false
}

// failHeldRequest is gc giving held request n up (its own bound on a busy
// session's turn, or a send that errs): the post never reaches the
// session, and the events stream reports request.failed (gp-4sje).
func (m *mockAckedGC) failHeldRequest(n int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionReqFailed == nil {
		m.sessionReqFailed = map[int]bool{}
	}
	m.sessionReqFailed[n] = true
	return m.endHeldRequestLocked(n)
}

// loseHeldRequests is gc restarting while it holds requests for the busy
// session: they never reach the session and gc never reports on them; the
// session, restarted with gc, is idle (gp-4sje).
func (m *mockAckedGC) loseHeldRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionReqLost == nil {
		m.sessionReqLost = map[int]bool{}
	}
	lost := 0
	for _, n := range append([]int(nil), m.sessionQueuedReq...) {
		m.sessionReqLost[n] = true
		if m.endHeldRequestLocked(n) {
			lost++
		}
	}
	if m.sessionBusy != nil {
		close(m.sessionBusy)
		m.sessionBusy = nil
	}
	return lost
}

// heldRequests is the number of posts gc holds for the busy session.
func (m *mockAckedGC) heldRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessionQueued)
}

// sessionPostTimes is the time of every post to the session's own route.
func (m *mockAckedGC) sessionPostTimes() []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]time.Time(nil), m.sessionPosts...)
}

func (m *mockAckedGC) sessionPostCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessionPosts)
}

type mockAckedSlack struct {
	mu           sync.Mutex
	ownerNotices []map[string]any
	reactions    []map[string]any
	server       *httptest.Server
}

func newMockAckedSlack(t *testing.T) *mockAckedSlack {
	t.Helper()
	s := &mockAckedSlack{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/")
		body, _ := io.ReadAll(r.Body)
		var fields map[string]any
		_ = json.Unmarshal(body, &fields)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "chat.postMessage":
			s.mu.Lock()
			s.ownerNotices = append(s.ownerNotices, fields)
			n := len(s.ownerNotices)
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "ts": fmt.Sprintf("%d.%06d", time.Now().Unix(), 900+n), "channel": fields["channel"],
			})
		case "reactions.add", "reactions.remove":
			if fields == nil {
				fields = map[string]any{}
			}
			fields["method"] = method
			s.mu.Lock()
			s.reactions = append(s.reactions, fields)
			s.mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "users.info":
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U0EXAMPLE1","real_name":"Example Founder","name":"founder"}}`)
		case "conversations.info":
			_, _ = io.WriteString(w, `{"ok":true,"channel":{"id":"C0EXAMPLE1","name":"example-room"}}`)
		case "bots.info":
			_, _ = io.WriteString(w, `{"ok":true,"bot":{"id":"B0EXAMPLE1","app_id":"A0OTHERAPP","user_id":"U0BOTOTHER","name":"example-app"}}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(s.server.Close)
	return s
}

// reactionCalls counts the reactions.add or reactions.remove calls (method)
// the adapter made on the Slack message ts.
func (s *mockAckedSlack) reactionCalls(method, ts string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.reactions {
		if f["method"] == method && f["timestamp"] == ts {
			n++
		}
	}
	return n
}

type capturedMailRecord struct {
	Args []string `json:"args"`
}

func installFakeGCBin(t *testing.T, dir string) (string, string) {
	t.Helper()
	mailLog := filepath.Join(dir, "fake-gc-mails.jsonl")
	binPath := filepath.Join(dir, "gc")
	script := fmt.Sprintf(`#!/bin/sh
python3 -c '
import json, sys
with open(%q, "a", encoding="utf-8") as f:
    f.write(json.dumps({"args": sys.argv[1:]}) + "\n")
if "--json" in sys.argv:
    print(json.dumps({"id": "mail-1", "notified": True, "already_done": False}))
else:
    print("Sent message mail-1 to mayor")
' "$@"
`, mailLog)
	if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binPath, mailLog
}

func readCapturedMails(mailLog string) []capturedMailRecord {
	data, err := os.ReadFile(mailLog)
	if err != nil {
		return nil
	}
	var out []capturedMailRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec capturedMailRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

type runningAdapterProc struct {
	cmd          *exec.Cmd
	publicURL    string
	internalURL  string
	signingKey   string
	logBuf       *lockedBuffer
	cityDir      string
	extraEnv     map[string]string
	stoppedClean bool
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startRealAdapter(t *testing.T, cityDir string, gcMock *mockAckedGC, slackMock *mockAckedSlack, extraEnv map[string]string) *runningAdapterProc {
	t.Helper()
	pubAddr := freeTCPAddr(t)
	intAddr := freeTCPAddr(t)
	signingKey := "test-signing-secret"
	cmd := exec.Command(os.Args[0], "-test.run=^TestAckedDeliveryHelperProcess$")
	logBuf := &lockedBuffer{}
	cmd.Stdout = logBuf
	cmd.Stderr = logBuf

	baseEnv := map[string]string{
		"GO_WANT_ACKED_HELPER_PROCESS":       "adapter",
		"TEST_SLACK_API_BASE":                slackMock.server.URL,
		"GC_CITY_PATH":                       cityDir,
		"GC_CITY_NAME":                       "test-city",
		"GC_API_BASE_URL":                    gcMock.server.URL,
		"SLACK_SIGNING_SECRET":               signingKey,
		"SLACK_BOT_TOKEN":                    "xoxb-example-test-token",
		"SLACK_WORKSPACE_ID":                 "T01234567",
		"LISTEN_PUBLIC":                      pubAddr,
		"LISTEN_INTERNAL":                    intAddr,
		"IDENTITY_STORE_PATH":                filepath.Join(cityDir, ".gc", "slack", "identities.json"),
		"HANDLE_ALIAS_STORE_PATH":            filepath.Join(cityDir, ".gc", "slack", "handle-aliases.json"),
		"INBOUND_FILE_STORE":                 filepath.Join(cityDir, ".gc", "slack", "inbound-files"),
		"REGISTER_ON_START":                  "false",
		"SLACK_SOCKET_MODE":                  "off",
		"BUSY_REACTION":                      "",
		"SLACK_COALESCE_WINDOW":              "200ms",
		"SLACK_ACKED_DELIVERY":               "on",
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "200ms",
		"SLACK_ACKED_DELIVERY_DRAIN_GATE":    "5s",
	}
	for k, v := range extraEnv {
		baseEnv[k] = v
	}
	envSlice := make([]string, 0, len(baseEnv)+4)
	for _, keep := range []string{"PATH", "HOME", "TMPDIR"} {
		if val, ok := os.LookupEnv(keep); ok {
			if _, overridden := baseEnv[keep]; !overridden {
				envSlice = append(envSlice, keep+"="+val)
			}
		}
	}
	for k, v := range baseEnv {
		envSlice = append(envSlice, k+"="+v)
	}
	cmd.Env = envSlice

	if err := cmd.Start(); err != nil {
		t.Fatalf("start real adapter: %v", err)
	}
	p := &runningAdapterProc{
		cmd:         cmd,
		publicURL:   "http://" + pubAddr,
		internalURL: "http://" + intAddr,
		signingKey:  signingKey,
		logBuf:      logBuf,
		cityDir:     cityDir,
		extraEnv:    extraEnv,
	}
	t.Cleanup(func() {
		if p.cmd.Process != nil && !p.stoppedClean {
			_ = p.cmd.Process.Kill()
			_, _ = p.cmd.Process.Wait()
		}
	})

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(p.internalURL + "/healthz")
		if err == nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return p
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("adapter failed to become healthy:\n%s", p.logBuf.String())
	return nil
}

func (p *runningAdapterProc) killSIGKILL(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL adapter: %v", err)
	}
	_, _ = p.cmd.Process.Wait()
	p.stoppedClean = true
}

func (p *runningAdapterProc) sendSignedEvent(t *testing.T, eventID string, ev slackMessageEvent) {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(slackEventEnvelope{
		Type:           "event_callback",
		TeamID:         "T01234567",
		APIAppID:       "A0SELFAPP",
		EventID:        eventID,
		Event:          raw,
		Authorizations: []slackEventAuthorization{{UserID: "U0BOTSELF", IsBot: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(p.signingKey))
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	sig := "v0=" + hex.EncodeToString(mac.Sum(nil))
	req, err := http.NewRequest(http.MethodPost, p.publicURL+"/slack/events", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /slack/events %s: %v", eventID, err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /slack/events %s status=%d", eventID, resp.StatusCode)
	}
}

func (p *runningAdapterProc) postInternal(path string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	resp, err := http.Post(p.internalURL+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (p *runningAdapterProc) getInternal(path string) (int, []byte, error) {
	resp, err := http.Get(p.internalURL + path)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func spawnRealSessionChild(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	ready := filepath.Join(dir, fmt.Sprintf("session-ready-%d", time.Now().UnixNano()))
	cmd := exec.Command(os.Args[0], "-test.run=^TestAckedDeliveryHelperProcess$")
	cmd.Env = append(os.Environ(),
		"GO_WANT_ACKED_HELPER_PROCESS=session",
		"TEST_SESSION_READY_FILE="+ready,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start session child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			return cmd
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("session stand-in child did not become ready")
	return nil
}

func writeGuaranteedPolicy(t *testing.T, cityDir string, policy map[string]any) string {
	t.Helper()
	slackDir := filepath.Join(cityDir, ".gc", "slack")
	if err := os.MkdirAll(slackDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(slackDir, "guaranteed_delivery.json")
	data, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitAckedUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
}

func assertZeroMessageText(t *testing.T, cityDir string, markers []string, extraPayloads ...[]byte) {
	t.Helper()
	checkBytes := func(label string, b []byte) {
		s := string(b)
		for _, marker := range markers {
			if strings.Contains(s, marker) {
				t.Errorf("zero-text violation: %s contains message text marker %q", label, marker)
			}
		}
	}
	ackedDir := filepath.Join(cityDir, ".gc", "slack", "acked-delivery")
	_ = filepath.Walk(ackedDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr == nil {
			checkBytes(path, data)
		}
		return nil
	})
	healthPath := filepath.Join(cityDir, ".gc", "slack", "never-silent-health.json")
	if data, err := os.ReadFile(healthPath); err == nil {
		checkBytes(healthPath, data)
	}
	for i, p := range extraPayloads {
		checkBytes(fmt.Sprintf("response#%d", i), p)
	}
}

func readLedgerMap(t *testing.T, cityDir string) map[string]any {
	t.Helper()
	path := filepath.Join(cityDir, ".gc", "slack", "acked-delivery", "ledger.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse ledger.json: %v", err)
	}
	return doc
}

func ledgerEntriesByState(doc map[string]any) map[string]int {
	counts := map[string]int{}
	if doc == nil {
		return counts
	}
	entries, _ := doc["entries"].(map[string]any)
	for _, raw := range entries {
		e, _ := raw.(map[string]any)
		st, _ := e["state"].(string)
		counts[st]++
	}
	return counts
}

// Scenario 1: Kill a real child session process with SIGKILL mid-delivery while
// 3 founder lines (1 DM, 2 channel lines) sit in queue-operation enqueue only.
// Replacement process keeps the SAME session_key (CHECK FIRST) and gets a new
// instance_token; a 4th live founder line arrives during drain. Pass: 1, 2, 3
// arrive in strict chronological order, once each, ahead of 4; all 4 ack;
// zero message text in any file after compaction.
func TestAckedDeliveryScenario1KillMidDelivery(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.busyQueueOnly = true
	gcMock.activity = "in-turn"
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	// Spawn real child process standing in for incarnation 1.
	session1 := spawnRealSessionChild(t, cityDir)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000101", nowSec)
	ts2 := fmt.Sprintf("%d.000102", nowSec)
	ts3 := fmt.Sprintf("%d.000103", nowSec)
	ts4 := fmt.Sprintf("%d.000104", nowSec)
	markers := []string{"SECRET_MARKER_S1_ONE", "SECRET_MARKER_S1_TWO", "SECRET_MARKER_S1_THREE", "SECRET_MARKER_S1_FOUR"}

	adapter.sendSignedEvent(t, "EvS1-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})
	time.Sleep(100 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvS1-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: markers[1]})
	time.Sleep(100 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvS1-3", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: markers[2]})

	waitAckedUntil(t, 6*time.Second, "3 founder lines in_flight in ledger.json", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"] == 3
	})

	// Literally kill session child process 1 with SIGKILL mid-delivery.
	if err := session1.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL session 1: %v", err)
	}
	_, _ = session1.Process.Wait()

	// Verify queue-operation enqueue never acked any of the 3 rows.
	time.Sleep(600 * time.Millisecond)
	if got := ledgerEntriesByState(readLedgerMap(t, cityDir)); got["in_flight"] != 3 || got["acked"] != 0 {
		t.Fatalf("after SIGKILL expected 3 in_flight, 0 acked; got %v", got)
	}

	// Start replacement child process 2 with NEW instance_token and SAME session_key!
	session2 := spawnRealSessionChild(t, cityDir)
	_ = session2
	gcMock.mu.Lock()
	gcMock.busyQueueOnly = false
	gcMock.renderAsQueuedCmd = true
	gcMock.activity = "idle"
	gcMock.instanceToken = "tok-incarnation-2"
	gcMock.generation = 2
	// gcMock.sessionKey intentionally unchanged ("resume-key-constant-across-kill")!
	gcMock.transcript = nil
	gcMock.drainHoldCh = make(chan struct{})
	gcMock.drainStartedCh = make(chan struct{}, 1)
	gcMock.drainHolding = true
	gcMock.mu.Unlock()

	// Trigger fast-path SessionStart drain in background and post message 4 concurrently.
	drainDone := make(chan int, 1)
	go func() {
		code, _, _ := adapter.postInternal("/internal/inbound/session-start", map[string]string{
			"session_id":      "session-example",
			"incarnation_key": "tok-incarnation-2",
		})
		drainDone <- code
	}()

	select {
	case <-gcMock.drainStartedCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("startup drain did not begin; adapter logs:\n%s", adapter.logBuf.String())
	}

	// Post 4th live founder message while drain gate holds live traffic.
	adapter.sendSignedEvent(t, "EvS1-4", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts4, Text: markers[3]})
	time.Sleep(250 * time.Millisecond)

	// Release drain hold so messages 1, 2, 3 complete ahead of message 4.
	gcMock.mu.Lock()
	gcMock.drainHolding = false
	close(gcMock.drainHoldCh)
	gcMock.mu.Unlock()

	if code := <-drainDone; code != http.StatusOK {
		t.Fatalf("POST /internal/inbound/session-start status=%d", code)
	}

	// Trigger duplicate session-start + poll ticks to verify once-per-incarnation idempotency.
	_, _, _ = adapter.postInternal("/internal/inbound/session-start", map[string]string{
		"session_id":      "session-example",
		"incarnation_key": "tok-incarnation-2",
	})

	waitAckedUntil(t, 8*time.Second, "all 4 rows acked", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 4 && counts["in_flight"] == 0 && counts["pending"] == 0
	})
	time.Sleep(600 * time.Millisecond)

	got := gcMock.deliveriesFor("tok-incarnation-2")
	wantOrder := []string{ts1, ts2, ts3, ts4}
	if len(got) != len(wantOrder) {
		t.Fatalf("incarnation 2 received %d deliveries, want %d: %+v", len(got), len(wantOrder), got)
	}
	for i, wantTS := range wantOrder {
		if got[i].MessageTS != wantTS {
			t.Fatalf("delivery[%d].MessageTS = %s, want %s (full order: %+v)", i, got[i].MessageTS, wantTS, got)
		}
	}

	code, unackedBody, err := adapter.getInternal("/internal/inbound/unacked")
	if err != nil || code != http.StatusOK {
		t.Fatalf("GET /internal/inbound/unacked code=%d err=%v", code, err)
	}
	_, nsBody, _ := adapter.getInternal("/never-silent/status")
	assertZeroMessageText(t, cityDir, markers, unackedBody, nsBody)
}

// Scenario 2: Handoff gap with no live process for a real 20 s while 2 founder
// lines arrive. Pass: both hold pending and drain in order once at next start.
func TestAckedDeliveryScenario2HandoffGap20s(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.running = false
	gcMock.state = "asleep"
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000201", nowSec)
	ts2 := fmt.Sprintf("%d.000202", nowSec)
	markers := []string{"SECRET_MARKER_S2_ONE", "SECRET_MARKER_S2_TWO"}

	gapStart := time.Now()
	adapter.sendSignedEvent(t, "EvS2-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})
	time.Sleep(200 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvS2-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: markers[1]})

	waitAckedUntil(t, 5*time.Second, "2 rows held pending during gap", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
	})

	// Maintain a genuine 20 s no-live-process gap as specified in DESIGN.md.
	if rem := 20*time.Second - time.Since(gapStart); rem > 0 {
		time.Sleep(rem)
	}
	if got := ledgerEntriesByState(readLedgerMap(t, cityDir)); got["pending"] != 2 || got["acked"] != 0 {
		t.Fatalf("during 20s gap expected 2 pending, 0 acked; got %v", got)
	}

	// Bring up replacement session (let poll path or hook drain it).
	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-gap-next"
	gcMock.generation = 2
	gcMock.mu.Unlock()

	waitAckedUntil(t, 8*time.Second, "2 gap rows drained and acked", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 2 && counts["pending"] == 0 && counts["in_flight"] == 0
	})
	time.Sleep(500 * time.Millisecond)

	got := gcMock.deliveriesFor("tok-gap-next")
	if len(got) != 2 || got[0].MessageTS != ts1 || got[1].MessageTS != ts2 {
		t.Fatalf("gap drain order/count wrong: %+v", got)
	}
	assertZeroMessageText(t, cityDir, markers)
}

// Scenario 3: Direct DM whose POST takes 25 s against the real 20 s deadline.
// Subtest 1 (acked_delivery=on): write-ahead ledger retains DM pending across
// the 20 s timeout, retries once gc answers, delivers and acks.
// Subtest 2 (acked_delivery=off, all cities fix at main.go:4993): DM timeout
// goes into inboundRecovery hold and retries instead of dropping.
func TestAckedDeliveryScenario3DirectDM25sTimeout(t *testing.T) {
	t.Parallel()
	t.Run("acked_delivery_on", func(t *testing.T) {
		t.Parallel()
		cityDir := t.TempDir()
		writeGuaranteedPolicy(t, cityDir, map[string]any{
			"priority_users": []string{"U0EXAMPLE1"},
			"target_session": "session-example",
		})
		gcMock := newMockAckedGC(t)
		gcMock.delayFirstDM = 25 * time.Second
		slackMock := newMockAckedSlack(t)
		adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

		ts1 := fmt.Sprintf("%d.000301", time.Now().Unix())
		markers := []string{"SECRET_MARKER_S3_ON"}
		adapter.sendSignedEvent(t, "EvS3-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})

		// Write-ahead persistence happens BEFORE the 20s POST timeout completes.
		waitAckedUntil(t, 3*time.Second, "write-ahead pending row persisted before POST returns", func() bool {
			return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 1
		})

		// After the real 20 s timeout fires, row stays pending and retries when gc responds fast.
		waitAckedUntil(t, 35*time.Second, "DM retried and acked after 20s POST timeout", func() bool {
			counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
			return counts["acked"] == 1 && counts["pending"] == 0 && counts["in_flight"] == 0
		})
		assertZeroMessageText(t, cityDir, markers)
	})

	t.Run("acked_delivery_off_all_cities_main_4993", func(t *testing.T) {
		t.Parallel()
		cityDir := t.TempDir()
		gcMock := newMockAckedGC(t)
		gcMock.delayFirstDM = 25 * time.Second
		slackMock := newMockAckedSlack(t)
		adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
			"SLACK_ACKED_DELIVERY":       "off",
			"SLACK_INBOUND_HOLD_CEILING": "2s",
		})

		ts1 := fmt.Sprintf("%d.000302", time.Now().Unix())
		adapter.sendSignedEvent(t, "EvS3-off-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "DM_TIMEOUT_OFF_CITY"})

		// Wait past the real 20s timeout: inboundRecovery must hold and retry it!
		waitAckedUntil(t, 35*time.Second, "DM held in inboundRecovery and retried after 20s timeout", func() bool {
			for _, d := range gcMock.allDeliveries() {
				if d.MessageTS == ts1 {
					return true
				}
			}
			return false
		})
		// Ensure NO acked-delivery ledger directory was created with feature off.
		if _, err := os.Stat(filepath.Join(cityDir, ".gc", "slack", "acked-delivery")); !os.IsNotExist(err) {
			t.Fatalf("acked-delivery dir must not exist when SLACK_ACKED_DELIVERY=off")
		}
	})
}

// Scenario 4: Real adapter child process killed with SIGKILL and restarted while
// 2 rows are pending and in_flight. Pass: ledger reloads cleanly from disk,
// drains once in order, zero loss, zero duplicates, zero text after ack.
func TestAckedDeliveryScenario4AdapterSIGKILLRestart(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.busyQueueOnly = true
	slackMock := newMockAckedSlack(t)
	adapter1 := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000401", nowSec)
	ts2 := fmt.Sprintf("%d.000402", nowSec)
	markers := []string{"SECRET_MARKER_S4_INFLIGHT", "SECRET_MARKER_S4_PENDING"}

	// Row 1: in_flight (pasted to busy incarnation 1, unacked).
	adapter1.sendSignedEvent(t, "EvS4-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})
	waitAckedUntil(t, 5*time.Second, "row 1 in_flight", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"] == 1
	})

	// Row 2: pending (session stopped).
	gcMock.mu.Lock()
	gcMock.running = false
	gcMock.state = "asleep"
	gcMock.mu.Unlock()
	adapter1.sendSignedEvent(t, "EvS4-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: markers[1]})
	waitAckedUntil(t, 5*time.Second, "row 2 pending", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["in_flight"] == 1 && counts["pending"] == 1
	})

	// Literally SIGKILL adapter 1!
	adapter1.killSIGKILL(t)

	// Start fresh adapter 2 and fresh session incarnation 2.
	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.busyQueueOnly = false
	gcMock.instanceToken = "tok-after-adapter-kill"
	gcMock.generation = 2
	gcMock.transcript = nil
	gcMock.mu.Unlock()

	adapter2 := startRealAdapter(t, cityDir, gcMock, slackMock, nil)
	_ = adapter2

	waitAckedUntil(t, 8*time.Second, "restarted adapter drains and acks both rows", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 2 && counts["pending"] == 0 && counts["in_flight"] == 0
	})
	time.Sleep(500 * time.Millisecond)

	got := gcMock.deliveriesFor("tok-after-adapter-kill")
	if len(got) != 2 || got[0].MessageTS != ts1 || got[1].MessageTS != ts2 {
		t.Fatalf("after adapter SIGKILL restart expected [%s, %s] once; got %+v", ts1, ts2, got)
	}
	assertZeroMessageText(t, cityDir, markers)
}

// Scenario 5: Overdue health-file alert and recovery at a short test bound.
// Pass: never-silent-health.json and GET /never-silent/status flip to
// state="unacked_overdue", overdue_count=1, /healthz shows acked_delivery=overdue,
// zero message text, ONE operator mail fires; restarting session drains + acks,
// returns state="ok", /healthz shows acked_delivery=ok, and sends :cleared mail.
func TestAckedDeliveryScenario5OverdueAndClear(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	gcBin, mailLog := installFakeGCBin(t, cityDir)
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.running = false
	gcMock.state = "asleep"
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"NEVER_SILENT":                  "on",
		"NEVER_SILENT_OPERATOR_CONTEXT": "ops-example",
		"NEVER_SILENT_OPERATOR_AGENT":   "mayor",
		"GC_BIN":                        gcBin,
		"SLACK_ACKED_DELIVERY_BOUND":    "2s",
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "250ms",
	})

	ts1 := fmt.Sprintf("%d.000501", time.Now().Unix())
	markers := []string{"SECRET_MARKER_S5_OVERDUE"}
	adapter.sendSignedEvent(t, "EvS5-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})

	healthPath := filepath.Join(cityDir, ".gc", "slack", "never-silent-health.json")
	waitAckedUntil(t, 12*time.Second, "health file flips to unacked_overdue", func() bool {
		b, err := os.ReadFile(healthPath)
		if err != nil {
			return false
		}
		var h map[string]any
		return json.Unmarshal(b, &h) == nil && h["state"] == "unacked_overdue" && h["overdue_count"] == float64(1)
	})

	// Check /healthz and /never-silent/status while overdue.
	_, hzBody, err := adapter.getInternal("/healthz")
	if err != nil || !strings.Contains(string(hzBody), "acked_delivery=overdue") {
		t.Fatalf("/healthz missing acked_delivery=overdue: %q err=%v", string(hzBody), err)
	}
	_, nsBody, err := adapter.getInternal("/never-silent/status")
	if err != nil {
		t.Fatalf("GET /never-silent/status: %v", err)
	}
	var nsDoc map[string]any
	if err := json.Unmarshal(nsBody, &nsDoc); err != nil {
		t.Fatalf("parse /never-silent/status: %v", err)
	}
	adBlock, _ := nsDoc["acked_delivery"].(map[string]any)
	if adBlock == nil || adBlock["state"] != "unacked_overdue" || adBlock["overdue_count"] != float64(1) {
		t.Fatalf("/never-silent/status acked_delivery mismatch: %s", string(nsBody))
	}

	// Wait for operator mail with cause unacked_delivery.
	waitAckedUntil(t, 12*time.Second, "operator mail for unacked_delivery", func() bool {
		for _, m := range readCapturedMails(mailLog) {
			joined := strings.Join(m.Args, " ")
			if strings.Contains(joined, "never-silent: test-city: slack: unacked_delivery") && !strings.Contains(joined, "cleared") {
				return true
			}
		}
		return false
	})

	// Restart session: drains, acks, clears health file, sends :cleared mail.
	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-s5-recovered"
	gcMock.generation = 2
	gcMock.mu.Unlock()

	waitAckedUntil(t, 12*time.Second, "health file returns to ok", func() bool {
		b, err := os.ReadFile(healthPath)
		if err != nil {
			return false
		}
		var h map[string]any
		return json.Unmarshal(b, &h) == nil && h["state"] == "ok" && h["overdue_count"] == float64(0)
	})
	_, hzBody2, _ := adapter.getInternal("/healthz")
	if !strings.Contains(string(hzBody2), "acked_delivery=ok") {
		t.Fatalf("/healthz after clear missing acked_delivery=ok: %q", string(hzBody2))
	}
	waitAckedUntil(t, 12*time.Second, ":cleared operator mail", func() bool {
		for _, m := range readCapturedMails(mailLog) {
			joined := strings.Join(m.Args, " ")
			if strings.Contains(joined, "never-silent: test-city: slack: unacked_delivery cleared") {
				return true
			}
		}
		return false
	})

	mailBytes, _ := os.ReadFile(mailLog)
	assertZeroMessageText(t, cityDir, markers, nsBody, mailBytes)
}

// N2: Ack does not depend on repeated hook text.
// (a) A tag printed once in a rendered transcript entry and never repeated in
// later turns still acks via ack_kind="rendered_transcript".
// (b) A tag printed only in a hook / queue-operation enqueue (never rendered)
// stays unacked and drains to the next process.
// (c) Explicit verb POST /internal/inbound/ack acks via ack_kind="explicit".
func TestAckedDeliveryN2HookTextOnceAndNotInTranscript(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.renderAsQueuedCmd = true
	gcMock.omitRepeatTagLater = true
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000601", nowSec)
	ts2 := fmt.Sprintf("%d.000602", nowSec)
	ts3 := fmt.Sprintf("%d.000603", nowSec)

	// (a) Tag printed once in rendered queued_command attachment.prompt, never repeated.
	adapter.sendSignedEvent(t, "EvN2-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "N2_ONCE_RENDERED"})
	waitAckedUntil(t, 6*time.Second, "row 1 acked via rendered_transcript", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		for _, raw := range entries {
			e, _ := raw.(map[string]any)
			if e["message_ts"] == ts1 && e["state"] == "acked" && e["ack_kind"] == "rendered_transcript" {
				return true
			}
		}
		return false
	})

	// (b) Switch to queue-only (hook printed, never rendered in transcript): must stay unacked and drain to next process.
	gcMock.mu.Lock()
	gcMock.busyQueueOnly = true
	gcMock.mu.Unlock()
	adapter.sendSignedEvent(t, "EvN2-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "N2_HOOK_ONLY_UNRENDERED"})
	waitAckedUntil(t, 5*time.Second, "row 2 stays in_flight", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"] == 1
	})
	time.Sleep(700 * time.Millisecond)
	if got := ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"]; got != 1 {
		t.Fatalf("unrendered hook-only row should stay in_flight, got %d", got)
	}

	// (c) Row 3 also unrendered; ack it explicitly via POST /internal/inbound/ack.
	adapter.sendSignedEvent(t, "EvN2-3", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: "N2_EXPLICIT_VERB"})
	var row3ID string
	waitAckedUntil(t, 5*time.Second, "row 3 present in ledger", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		for id, raw := range entries {
			e, _ := raw.(map[string]any)
			if e["message_ts"] == ts3 {
				row3ID = id
				return true
			}
		}
		return false
	})
	code, _, err := adapter.postInternal("/internal/inbound/ack", map[string]string{
		"delivery_id":     row3ID,
		"session_id":      "session-example",
		"incarnation_key": "tok-incarnation-1",
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("POST /internal/inbound/ack code=%d err=%v", code, err)
	}
	waitAckedUntil(t, 5*time.Second, "row 3 acked explicitly", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		e, _ := entries[row3ID].(map[string]any)
		return e != nil && e["state"] == "acked" && e["ack_kind"] == "explicit"
	})

	// Next process starts: ONLY row 2 (not row 1 or row 3!) drains and renders.
	gcMock.mu.Lock()
	gcMock.busyQueueOnly = false
	gcMock.instanceToken = "tok-n2-next"
	gcMock.generation = 2
	gcMock.transcript = nil
	gcMock.mu.Unlock()

	waitAckedUntil(t, 6*time.Second, "row 2 drained to next process and acked", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 3 && counts["in_flight"] == 0
	})
	got := gcMock.deliveriesFor("tok-n2-next")
	if len(got) != 1 || got[0].MessageTS != ts2 {
		t.Fatalf("next incarnation should receive ONLY ts2 (%s), got %+v", ts2, got)
	}
}

// N3: Overdue alarm at bound is NOT muted during a long tool call (in_turn);
// every overdue open and clear is written to text-free events-*.jsonl with the
// receiving session's state (in_turn, idle, stopped, no_session) and oldest
// line age, and GET /internal/inbound/unacked exposes counts by session state.
func TestAckedDeliveryN3OverdueCountableBySessionState(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.running = true
	gcMock.activity = "in-turn"
	gcMock.busyQueueOnly = true
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_BOUND":         "2s",
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "200ms",
	})

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000701", nowSec)
	markers := []string{"SECRET_MARKER_N3_LONG_TOOL_CALL"}

	// Episode 1: session sits in a long tool call ("in-turn") past bound -> NOT muted!
	adapter.sendSignedEvent(t, "EvN3-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: markers[0]})

	var deliveryID string
	waitAckedUntil(t, 8*time.Second, "overdue_open logged for in_turn session", func() bool {
		code, body, err := adapter.getInternal("/internal/inbound/unacked")
		if err != nil || code != http.StatusOK {
			return false
		}
		var doc map[string]any
		if json.Unmarshal(body, &doc) != nil {
			return false
		}
		counts, _ := doc["overdue_episodes_by_session_state"].(map[string]any)
		unacked, _ := doc["unacked"].([]any)
		if len(unacked) == 1 {
			if row, ok := unacked[0].(map[string]any); ok {
				deliveryID, _ = row["delivery_id"].(string)
			}
		}
		return counts != nil && counts["in_turn"] == float64(1)
	})

	// Tool call completes -> session acks the line -> overdue_clear logged.
	code, _, err := adapter.postInternal("/internal/inbound/ack", map[string]string{
		"delivery_id":     deliveryID,
		"session_id":      "session-example",
		"incarnation_key": "tok-incarnation-1",
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("explicit ack failed: code=%d err=%v", code, err)
	}

	// Verify events-*.jsonl has both overdue_open (session_state=in_turn, oldest_age_seconds>=2) and overdue_clear.
	waitAckedUntil(t, 6*time.Second, "overdue_open and overdue_clear rows in events-*.jsonl", func() bool {
		matches, _ := filepath.Glob(filepath.Join(cityDir, ".gc", "slack", "acked-delivery", "events-*.jsonl"))
		foundOpen, foundClear := false, false
		for _, p := range matches {
			data, _ := os.ReadFile(p)
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				var ev map[string]any
				if json.Unmarshal([]byte(line), &ev) != nil {
					continue
				}
				if ev["event"] == "overdue_open" && ev["session_state"] == "in_turn" {
					if age, ok := ev["oldest_age_seconds"].(float64); ok && age >= 2 {
						foundOpen = true
					}
				}
				if ev["event"] == "overdue_clear" {
					if _, ok := ev["oldest_age_seconds"].(float64); ok {
						foundClear = true
					}
				}
			}
		}
		return foundOpen && foundClear
	})

	// Episode 2: no_session state counted separately.
	gcMock.mu.Lock()
	gcMock.noSession = true
	gcMock.running = false
	gcMock.mu.Unlock()
	ts2 := fmt.Sprintf("%d.000702", time.Now().Unix())
	adapter.sendSignedEvent(t, "EvN3-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "SECRET_MARKER_N3_NOSESSION"})

	waitAckedUntil(t, 8*time.Second, "overdue_open logged for no_session", func() bool {
		code, body, err := adapter.getInternal("/internal/inbound/unacked")
		if err != nil || code != http.StatusOK {
			return false
		}
		var doc map[string]any
		if json.Unmarshal(body, &doc) != nil {
			return false
		}
		counts, _ := doc["overdue_episodes_by_session_state"].(map[string]any)
		return counts != nil && counts["in_turn"] == float64(1) && counts["no_session"] == float64(1)
	})
	// While episode 2 is still unacked, events-*.jsonl, never-silent-health.json,
	// and /internal/inbound/unacked must contain ZERO message text (and episode 1
	// must already be compacted out of ledger.json).
	_, unackedBody, _ := adapter.getInternal("/internal/inbound/unacked")
	assertZeroMessageText(t, cityDir, markers, unackedBody)
	if strings.Contains(string(unackedBody), "SECRET_MARKER_N3_NOSESSION") {
		t.Fatalf("/internal/inbound/unacked leaked message text for unacked row")
	}
	if data, err := os.ReadFile(filepath.Join(cityDir, ".gc", "slack", "never-silent-health.json")); err == nil && strings.Contains(string(data), "SECRET_MARKER_N3_NOSESSION") {
		t.Fatalf("never-silent-health.json leaked message text")
	}
	eventFiles, _ := filepath.Glob(filepath.Join(cityDir, ".gc", "slack", "acked-delivery", "events-*.jsonl"))
	for _, ef := range eventFiles {
		if data, err := os.ReadFile(ef); err == nil && strings.Contains(string(data), "SECRET_MARKER_N3_NOSESSION") {
			t.Fatalf("%s leaked message text", ef)
		}
	}
	// Restore session so episode 2 drains, acks, and compacts out of ledger.json too.
	gcMock.mu.Lock()
	gcMock.noSession = false
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.activity = "idle"
	gcMock.busyQueueOnly = false
	gcMock.instanceToken = "tok-n3-recovered"
	gcMock.generation = 2
	gcMock.transcript = nil
	gcMock.mu.Unlock()
	waitAckedUntil(t, 8*time.Second, "episode 2 drained and acked", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 2 && counts["overdue"] == 0 && counts["pending"] == 0
	})
	assertZeroMessageText(t, cityDir, append(markers, "SECRET_MARKER_N3_NOSESSION"))
}

// Policy admission + SIGHUP reload: priority_users, addressed_users, ambient
// room noise (zero ledger writes), subtype exclusion, mention-only respect,
// and SIGHUP reload rejecting invalid JSON while keeping live state.
func TestAckedDeliveryPolicyAdmissionAndSIGHUP(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	policyPath := writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users":        []string{"U0PRIORITY1"},
		"addressed_users":       []string{"U0ADDRESSED1"},
		"override_mention_only": false,
		"target_session":        "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.busyQueueOnly = true
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	// 1. Ambient non-priority user in room -> ZERO ledger writes!
	adapter.sendSignedEvent(t, "EvPol-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0AMBIENT9", TS: fmt.Sprintf("%d.000801", nowSec), Text: "ambient room chatter"})
	// 2. Addressed user in room WITHOUT mention -> ZERO ledger writes!
	adapter.sendSignedEvent(t, "EvPol-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0ADDRESSED1", TS: fmt.Sprintf("%d.000802", nowSec), Text: "unaddressed operator chatter"})
	// 3. Priority user channel_join subtype -> EXCLUDED at admission!
	adapter.sendSignedEvent(t, "EvPol-3", slackMessageEvent{Type: "message", Subtype: "channel_join", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0PRIORITY1", TS: fmt.Sprintf("%d.000803", nowSec), Text: "joined channel"})
	// 4. Addressed user in DM -> ADMITTED!
	tsAddressedDM := fmt.Sprintf("%d.000804", nowSec)
	adapter.sendSignedEvent(t, "EvPol-4", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0ADDRESSED1", TS: tsAddressedDM, Text: "operator DM"})
	// 5. Priority user in bound room -> ADMITTED!
	tsPriorityRoom := fmt.Sprintf("%d.000805", nowSec)
	adapter.sendSignedEvent(t, "EvPol-5", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0PRIORITY1", TS: tsPriorityRoom, Text: "founder room line"})

	waitAckedUntil(t, 6*time.Second, "exactly 2 guaranteed rows in ledger", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		return len(entries) == 2
	})
	time.Sleep(400 * time.Millisecond)
	doc := readLedgerMap(t, cityDir)
	entries, _ := doc["entries"].(map[string]any)
	if len(entries) != 2 {
		t.Fatalf("expected exactly 2 ledger entries (ambient/unaddressed/subtype excluded), got %d", len(entries))
	}

	// SIGHUP with unknown field -> rejected (DisallowUnknownFields), live policy preserved.
	if err := os.WriteFile(policyPath, []byte(`{"priority_users":["U0NEW"],"bogus_field":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = adapter.cmd.Process.Signal(syscall.SIGHUP)
	time.Sleep(300 * time.Millisecond)

	// SIGHUP with valid updated policy adding U0PRIORITY2.
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0PRIORITY1", "U0PRIORITY2"},
		"target_session": "session-example",
	})
	_ = adapter.cmd.Process.Signal(syscall.SIGHUP)
	time.Sleep(300 * time.Millisecond)

	tsNewPriority := fmt.Sprintf("%d.000806", time.Now().Unix())
	adapter.sendSignedEvent(t, "EvPol-6", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0PRIORITY2", TS: tsNewPriority, Text: "new priority user after SIGHUP"})
	waitAckedUntil(t, 5*time.Second, "new priority user admitted after SIGHUP", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		return len(entries) == 3
	})
}

// gp-74i1 guard + sweep reaction rejection:
// A later sweep reaction from a DIFFERENT incarnation (I2) must NOT ack a row
// stranded in dead incarnation I1; a reaction from the SAME live incarnation
// (I1) that received the delivery DOES count (preserving gp-74i1's guard).
func TestAckedDeliverySweepReactionRejectedSameIncarnationAccepted(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.busyQueueOnly = true
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000901", nowSec)
	ts2 := fmt.Sprintf("%d.000902", nowSec)

	adapter.sendSignedEvent(t, "Ev74-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "STRANDED_FOR_SWEEP"})
	adapter.sendSignedEvent(t, "Ev74-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "HANDLED_BY_SAME_INC"})

	waitAckedUntil(t, 5*time.Second, "2 rows in_flight", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"] == 2
	})

	// (a) Out-of-band sweep reaction from DIFFERENT incarnation ("tok-other-sweep") on ts1 -> REJECTED!
	code, _, err := adapter.postInternal("/react", map[string]any{
		"conversation":    map[string]string{"conversation_id": "C0EXAMPLE1"},
		"message_id":      ts1,
		"emoji":           "eyes",
		"session_id":      "session-example",
		"incarnation_key": "tok-other-sweep",
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("/react sweep call failed: code=%d err=%v", code, err)
	}
	time.Sleep(400 * time.Millisecond)
	doc := readLedgerMap(t, cityDir)
	entries, _ := doc["entries"].(map[string]any)
	for _, raw := range entries {
		e, _ := raw.(map[string]any)
		if e["message_ts"] == ts1 && e["state"] == "acked" {
			t.Fatalf("out-of-band sweep reaction from different incarnation masked unacked delivery: %+v", e)
		}
	}

	// (b) Same live incarnation ("tok-incarnation-1") reacts to ts2 -> ACCEPTED (gp-74i1 guard)!
	code, _, err = adapter.postInternal("/react", map[string]any{
		"conversation":    map[string]string{"conversation_id": "C0EXAMPLE1"},
		"message_id":      ts2,
		"emoji":           "eyes",
		"session_id":      "session-example",
		"incarnation_key": "tok-incarnation-1",
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("/react live call failed: code=%d err=%v", code, err)
	}
	waitAckedUntil(t, 5*time.Second, "ts2 acked by same live incarnation reaction", func() bool {
		doc := readLedgerMap(t, cityDir)
		entries, _ := doc["entries"].(map[string]any)
		for _, raw := range entries {
			e, _ := raw.(map[string]any)
			if e["message_ts"] == ts2 && e["state"] == "acked" {
				return true
			}
		}
		return false
	})
	// ts1 must STILL be unacked!
	doc = readLedgerMap(t, cityDir)
	entries, _ = doc["entries"].(map[string]any)
	for _, raw := range entries {
		e, _ := raw.(map[string]any)
		if e["message_ts"] == ts1 && e["state"] == "acked" {
			t.Fatalf("ts1 should still be unacked after ts2's same-incarnation reaction")
		}
	}
}

// N1 end-to-end: when gc slack drain-unacked fails open (adapter down, hung
// past its hard bound, or HTTP refused), it exits 0 with one line strictly
// inside the bound AND the live adapter's poll fallback still drains unacked
// founder lines in chronological order and once.
func TestAckedDeliveryN1HookFailOpenPollDrains(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.running = false
	gcMock.state = "asleep"
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)

	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.001101", nowSec)
	ts2 := fmt.Sprintf("%d.001102", nowSec)
	adapter.sendSignedEvent(t, "EvN1-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "N1_POLL_ONE"})
	time.Sleep(100 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvN1-2", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "N1_POLL_TWO"})
	waitAckedUntil(t, 5*time.Second, "2 rows pending before hook failure", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
	})

	scriptPath := filepath.Join("..", "scripts", "slack_chat_ack.py")
	hangRelease := make(chan struct{})
	hungSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hangRelease:
		case <-time.After(10 * time.Second):
		}
	}))
	defer func() {
		close(hangRelease)
		hungSrv.Close()
	}()
	refuseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"ok":false,"error":"refused"}`)
	}))
	defer refuseSrv.Close()
	downAddr := "http://" + freeTCPAddr(t)

	for _, tc := range []struct {
		name string
		url  string
	}{
		{"adapter_down", downAddr},
		{"hung_past_bound", hungSrv.URL},
		{"refused_503", refuseSrv.URL},
	} {
		start := time.Now()
		cmd := exec.Command("python3", scriptPath, "drain-unacked", "--session", "session-example", "--incarnation", "tok-n1-next", "--timeout", "0.5")
		cmd.Env = append(os.Environ(),
			"GC_CITY_NAME=test-city",
			"GC_CITY_PATH="+cityDir,
			"SLACK_ADAPTER_URL="+tc.url,
		)
		out, err := cmd.CombinedOutput()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("N1 %s: drain-unacked exited non-zero: %v out=%q", tc.name, err, string(out))
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("N1 %s: expected 1 output line, got %q", tc.name, string(out))
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("N1 %s: exceeded bound (%s)", tc.name, elapsed)
		}
	}

	// Now bring up the replacement session WITHOUT calling /session-start:
	// the adapter's poll fallback must drain [ts1, ts2] in order and once!
	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-n1-next"
	gcMock.generation = 2
	gcMock.mu.Unlock()

	waitAckedUntil(t, 8*time.Second, "poll fallback drained and acked both rows", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 2 && counts["pending"] == 0 && counts["in_flight"] == 0
	})
	time.Sleep(400 * time.Millisecond)
	got := gcMock.deliveriesFor("tok-n1-next")
	if len(got) != 2 || got[0].MessageTS != ts1 || got[1].MessageTS != ts2 {
		t.Fatalf("N1 poll fallback order/count wrong: %+v", got)
	}
	assertZeroMessageText(t, cityDir, []string{"N1_POLL_ONE", "N1_POLL_TWO"})
}

func ackedDeliveredTSSuffixes(items []ackedDeliveredItem) []string {
	out := make([]string, 0, len(items))
	for _, d := range items {
		if len(d.MessageTS) >= 6 {
			out = append(out, d.MessageTS[len(d.MessageTS)-6:])
		} else {
			out = append(out, d.MessageTS)
		}
	}
	return out
}

// runAckedDeliveryOrderLiveLineProbe verifies that when lines are held during a
// handoff gap and a new session incarnation comes up, a live line arriving
// before the poll tick or late SessionStart hook is delivered AFTER the held
// lines, strictly in chronological order and once.
func runAckedDeliveryOrderLiveLineProbe(t *testing.T, poll string, hookAfter time.Duration) {
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.mu.Lock()
	gcMock.running = false
	gcMock.state = "asleep"
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": poll,
	})
	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000701", nowSec)
	ts2 := fmt.Sprintf("%d.000702", nowSec)
	ts3 := fmt.Sprintf("%d.000703", nowSec)
	adapter.sendSignedEvent(t, "EvO-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "ORDER_LIVE_ONE"})
	time.Sleep(150 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvO-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "ORDER_LIVE_TWO"})
	waitAckedUntil(t, 8*time.Second, "2 rows held pending during the gap", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
	})
	// Let one poll tick pass with the session still down, so the next tick is a
	// full interval away at most.
	time.Sleep(300 * time.Millisecond)

	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-order-next"
	gcMock.generation = 2
	gcMock.mu.Unlock()
	flipped := time.Now()

	// Priority user writes again just after the next session came up.
	adapter.sendSignedEvent(t, "EvO-3", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: "ORDER_LIVE_THREE"})
	sentAfter := time.Since(flipped)
	if hookAfter > 0 {
		time.Sleep(hookAfter)
		_, _, _ = adapter.postInternal("/internal/inbound/session-start", map[string]string{
			"session_id": "session-example", "incarnation_key": "tok-order-next",
		})
	}
	waitAckedUntil(t, 20*time.Second, "all 3 rows acked", func() bool {
		counts := ledgerEntriesByState(readLedgerMap(t, cityDir))
		return counts["acked"] == 3
	})
	time.Sleep(500 * time.Millisecond)
	got := ackedDeliveredTSSuffixes(gcMock.deliveriesFor("tok-order-next"))
	t.Logf("order live-line poll=%s hook_after=%s third_line_after=%s got=%v want=[000701 000702 000703]",
		poll, hookAfter, sentAfter.Round(time.Millisecond), got)
	if strings.Join(got, ",") != "000701,000702,000703" {
		t.Errorf("OUT OF ORDER or not once: next session received %v (want [000701 000702 000703])", got)
	}
}

func TestAckedDeliveryOrderLiveLineAfterStart(t *testing.T) {
	t.Parallel()
	t.Run("poll_5s_no_hook", func(t *testing.T) {
		t.Parallel()
		runAckedDeliveryOrderLiveLineProbe(t, "5s", 0)
	})
	t.Run("poll_5s_hook_after_1s", func(t *testing.T) {
		t.Parallel()
		runAckedDeliveryOrderLiveLineProbe(t, "5s", time.Second)
	})
}

// runAckedDeliveryOrderKillProbe verifies the same ordering contract in the
// kill form: two lines are pasted into a busy session's queue (never rendered),
// the session is killed and a replacement process starts with a new instance
// token, and a third line arrives `wait` after the replacement is up before the
// next poll tick.
func runAckedDeliveryOrderKillProbe(t *testing.T, wait time.Duration) {
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.mu.Lock()
	gcMock.busyQueueOnly = true
	gcMock.activity = "in-turn"
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s",
	})
	session1 := spawnRealSessionChild(t, cityDir)
	sec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000771", sec)
	ts2 := fmt.Sprintf("%d.000772", sec)
	ts3 := fmt.Sprintf("%d.000773", sec)
	adapter.sendSignedEvent(t, "EvOK-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "ORDER_KILL_ONE"})
	time.Sleep(150 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvOK-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "ORDER_KILL_TWO"})
	waitAckedUntil(t, 8*time.Second, "2 rows in_flight", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["in_flight"] == 2
	})
	if err := session1.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = session1.Process.Wait()
	_ = spawnRealSessionChild(t, cityDir)
	gcMock.mu.Lock()
	gcMock.busyQueueOnly = false
	gcMock.activity = "idle"
	gcMock.instanceToken = "tok-orderk-next"
	gcMock.generation = 2
	gcMock.transcript = nil
	gcMock.mu.Unlock()
	time.Sleep(wait)
	adapter.sendSignedEvent(t, "EvOK-3", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts3, Text: "ORDER_KILL_THREE"})
	waitAckedUntil(t, 20*time.Second, "all 3 rows acked", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 3
	})
	time.Sleep(500 * time.Millisecond)
	got := ackedDeliveredTSSuffixes(gcMock.deliveriesFor("tok-orderk-next"))
	t.Logf("order kill-form wait=%s poll=5s got=%v want=[000771 000772 000773]", wait, got)
	if strings.Join(got, ",") != "000771,000772,000773" {
		t.Errorf("OUT OF ORDER or not once: new process received %v (want [000771 000772 000773])", got)
	}
}

func TestAckedDeliveryOrderKillForm(t *testing.T) {
	t.Parallel()
	t.Run("third_line_after_10ms", func(t *testing.T) {
		t.Parallel()
		runAckedDeliveryOrderKillProbe(t, 10*time.Millisecond)
	})
	t.Run("third_line_after_1500ms", func(t *testing.T) {
		t.Parallel()
		runAckedDeliveryOrderKillProbe(t, 1500*time.Millisecond)
	})
}

// TestAckedDeliveryOrderPriorityBotPostAfterStart covers case (b): a priority
// user's bot-shaped post arriving via deliverPriorityUserBotPost right after a
// new incarnation comes up must also wait behind unacked held lines.
func TestAckedDeliveryOrderPriorityBotPostAfterStart(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.mu.Lock()
	gcMock.running = false
	gcMock.state = "asleep"
	gcMock.mu.Unlock()
	slackMock := newMockAckedSlack(t)
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, map[string]string{
		"SLACK_ACKED_DELIVERY_POLL_INTERVAL": "5s",
	})
	nowSec := time.Now().Unix()
	ts1 := fmt.Sprintf("%d.000791", nowSec)
	ts2 := fmt.Sprintf("%d.000792", nowSec)
	ts3 := fmt.Sprintf("%d.000793", nowSec)
	adapter.sendSignedEvent(t, "EvOB-1", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts1, Text: "ORDER_BOT_ONE"})
	time.Sleep(150 * time.Millisecond)
	adapter.sendSignedEvent(t, "EvOB-2", slackMessageEvent{Type: "message", ChannelType: "im", Channel: "D0EXAMPLE1", User: "U0EXAMPLE1", TS: ts2, Text: "ORDER_BOT_TWO"})
	waitAckedUntil(t, 8*time.Second, "2 rows held pending during the gap", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["pending"] == 2
	})
	time.Sleep(300 * time.Millisecond)

	gcMock.mu.Lock()
	gcMock.running = true
	gcMock.state = "awake"
	gcMock.instanceToken = "tok-orderb-next"
	gcMock.generation = 2
	gcMock.mu.Unlock()

	// Third line arrives via a bot-shaped post carrying the priority user id.
	adapter.sendSignedEvent(t, "EvOB-3", slackMessageEvent{
		Type: "message", ChannelType: "channel", Channel: "C0EXAMPLE1",
		User: "U0EXAMPLE1", BotID: "B0EXAMPLE1", AppID: "A0OTHERAPP",
		TS: ts3, Text: "ORDER_BOT_THREE",
	})
	waitAckedUntil(t, 20*time.Second, "all 3 rows acked", func() bool {
		return ledgerEntriesByState(readLedgerMap(t, cityDir))["acked"] == 3
	})
	time.Sleep(500 * time.Millisecond)
	got := ackedDeliveredTSSuffixes(gcMock.deliveriesFor("tok-orderb-next"))
	t.Logf("order priority-bot poll=5s got=%v want=[000791 000792 000793]", got)
	if strings.Join(got, ",") != "000791,000792,000793" {
		t.Errorf("OUT OF ORDER or not once on priority bot post: next session received %v (want [000791 000792 000793])", got)
	}
}
