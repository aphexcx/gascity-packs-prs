package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A mention-only reply destination is CONFIRMED only once gc established the
// delivery (gp-00be item 1). The pack scripts let a session answer with
// --thread-current into its latest confirmed delivery, so a "pending" or
// "no_route" receipt that confirmed the record could send a session's upload
// into a public room a bot tagged it from, a second after it began answering
// a private message.

// gcReply is one canned gc answer.
type gcReply struct {
	status int
	body   string
}

// laneGCStub is a gc that answers the mention-only lane's session-message
// POSTs, receipt polls and event-stream waits from canned lists. Past the end
// of a list its last answer repeats. An empty POST list answers gc's
// asynchronous acceptance; an empty stream list answers the request's
// delivered result.
type laneGCStub struct {
	mu             sync.Mutex
	posts          []mentionOnlyInjection
	postReplies    []gcReply
	receiptReplies map[string][]gcReply
	polls          map[string]int
	streamReplies  []gcReply
	streams        int
	// streamDown makes the first that many event-stream waits fail (503);
	// streamDownAlways makes every one fail. streamFail concludes the
	// request of that cursor failed.
	streamDown       int
	streamDownAlways bool
	streamFail       map[int]bool
	inbounds         []externalInboundMessage
}

func pick(list []gcReply, n int) (gcReply, bool) {
	if len(list) == 0 {
		return gcReply{}, false
	}
	if n > len(list) {
		n = len(list)
	}
	return list[n-1], true
}

func (s *laneGCStub) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/extmsg/inbound"):
			var env struct {
				Message externalInboundMessage `json:"message"`
			}
			_ = json.Unmarshal(body, &env)
			s.mu.Lock()
			s.inbounds = append(s.inbounds, env.Message)
			s.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(r.URL.Path, "/extmsg/inbound/receipts/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			s.mu.Lock()
			if s.polls == nil {
				s.polls = map[string]int{}
			}
			s.polls[id]++
			reply, ok := pick(s.receiptReplies[id], s.polls[id])
			s.mu.Unlock()
			if !ok {
				reply = gcReply{http.StatusNotFound, `{"error":"no such route"}`}
			}
			w.WriteHeader(reply.status)
			_, _ = io.WriteString(w, reply.body)
		case strings.Contains(r.URL.Path, "/session/") && strings.HasSuffix(r.URL.Path, "/messages"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			sid := ""
			for i, p := range parts {
				if p == "session" && i+1 < len(parts) {
					sid = parts[i+1]
				}
			}
			var req gcSessionMessageRequest
			_ = json.Unmarshal(body, &req)
			s.mu.Lock()
			s.posts = append(s.posts, mentionOnlyInjection{sessionID: sid, body: req.Message})
			n := len(s.posts)
			reply, ok := pick(s.postReplies, n)
			s.mu.Unlock()
			if !ok {
				reply = gcReply{http.StatusAccepted, fmt.Sprintf(`{"status":"accepted","request_id":"req-%d","event_cursor":"%d"}`, n, n)}
			}
			w.WriteHeader(reply.status)
			_, _ = io.WriteString(w, reply.body)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events/stream"):
			cursor, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
			s.mu.Lock()
			s.streams++
			reply, ok := pick(s.streamReplies, s.streams)
			down := s.streamDownAlways || s.streams <= s.streamDown
			failed := s.streamFail[cursor]
			s.mu.Unlock()
			switch {
			case ok:
			case down:
				reply = gcReply{http.StatusServiceUnavailable, "event stream unavailable"}
			case failed:
				reply = gcReply{http.StatusOK, streamFailed(cursor)}
			default:
				reply = gcReply{http.StatusOK, streamDelivered(cursor)}
			}
			if reply.status != http.StatusOK {
				http.Error(w, reply.body, reply.status)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, reply.body)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}
}

// streamDelivered is gc's delivered result for request req-<n>.
func streamDelivered(n int) string {
	return fmt.Sprintf("event: event\nid: %d\ndata: {\"type\":\"request.result.session.message\",\"payload\":{\"request_id\":\"req-%d\"}}\n\n", n+1, n)
}

// streamFailed is gc's failed result for request req-<n>.
func streamFailed(n int) string {
	return fmt.Sprintf("event: event\nid: %d\ndata: {\"type\":\"request.failed\",\"payload\":{\"request_id\":\"req-%d\",\"operation\":\"session.message\",\"error_code\":\"message_failed\",\"error_message\":\"queued=false\"}}\n\n", n+1, n)
}

func (s *laneGCStub) snapshot() (posts []mentionOnlyInjection, polls map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	polls = map[string]int{}
	for k, v := range s.polls {
		polls[k] = v
	}
	return append([]mentionOnlyInjection(nil), s.posts...), polls
}

// syncReceipt is a session-message answer carrying gc's delivery receipt.
func syncReceipt(id, status string) gcReply {
	return gcReply{http.StatusOK, fmt.Sprintf(`{"delivery":{"receipt_id":%q,"status":%q}}`, id, status)}
}

// polledReceipt is one answer of gc's receipt endpoint.
func polledReceipt(id, state, status string) gcReply {
	if state != "concluded" {
		return gcReply{http.StatusOK, fmt.Sprintf(`{"receipt_id":%q,"state":%q}`, id, state)}
	}
	return gcReply{http.StatusOK, fmt.Sprintf(`{"receipt_id":%q,"state":"concluded","delivery":{"receipt_id":%q,"status":%q}}`, id, id, status)}
}

// laneTestConfig is a mention-only room C1 (session mayor-session) whose
// unlisted bot tags are admitted, with gc's delivery receipts gated and held
// receipts followed up on a fast poll.
func laneTestConfig(t *testing.T, gcURL string, alarms *botTagAlarmCapture) config {
	t.Helper()
	cfg := mentionOnlyTestConfig(t, gcURL)
	cfg.peerBots = newTestPeerBotsRegistry(t, peerTestAllowlist)
	cfg.peerContext = newPeerContextBuffer()
	cfg.peerAuthors = outsideResolver()
	cfg.peerBotTags = newPeerBotTags(defaultUnlistedBotTagsPerHour, alarms.send)
	cfg.deliveryReceiptGate = true
	cfg.deliveredIDs = newDeliveredIDs() // as in production: the channel audience's delivery record
	followUps := newReceiptFollowUps(func(ctx context.Context, id string) (receiptPollState, deliveryReceipt, error) {
		return pollInboundReceipt(ctx, cfg, id)
	}, true, nil)
	followUps.interval = 10 * time.Millisecond
	followUps.deadline = time.Minute
	cfg.receiptFollowUps = followUps
	t.Cleanup(func() { followUps.drain(5 * time.Second) })
	return cfg
}

// awaitLane waits for the detached mention-only lane and every receipt
// follow-up it started.
func awaitLane(t *testing.T, cfg config) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		dispatchInflightWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the mention-only lane did not finish")
	}
	if !cfg.receiptFollowUps.wait(10 * time.Second) {
		t.Fatal("a receipt follow-up did not finish")
	}
}

// awaitPolls waits until gc's receipt endpoint was asked about id n times.
func awaitPolls(t *testing.T, gc *laneGCStub, id string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, polls := gc.snapshot(); polls[id] >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("receipt %s was not polled %d time(s)", id, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// servedDeliveries is what the pack scripts read: GET /mention-only/deliveries.
func servedDeliveries(t *testing.T, cfg config, session string) []mentionOnlyDelivery {
	t.Helper()
	rec := httptest.NewRecorder()
	handleMentionOnlyDeliveries(cfg.mentionOnlyDeliveries)(rec, httptest.NewRequest(http.MethodGet, "/mention-only/deliveries?session_id="+session, nil))
	var out struct {
		Items []mentionOnlyDelivery `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode deliveries: %v (%s)", err, rec.Body.String())
	}
	return out.Items
}

func deliveryFor(items []mentionOnlyDelivery, channel, ts string) (mentionOnlyDelivery, bool) {
	for _, d := range items {
		if d.ChannelID == channel && d.TS == ts {
			return d, true
		}
	}
	return mentionOnlyDelivery{}, false
}

func warningsAdded(rr *reactionRecorder, channel, ts string) int {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	n := 0
	for _, c := range rr.calls {
		if c.op == "add" && c.name == "warning" && c.channel == channel && c.timestamp == ts {
			n++
		}
	}
	return n
}

func lostAlarms(alarms *botTagAlarmCapture) int {
	n := 0
	for _, a := range alarms.snapshot() {
		if a.Reason == "lost for a mention-only session" {
			n++
		}
	}
	return n
}

// The record's SEQUENCE: a session is answering a private DM (a gc inbound,
// its latest confirmed one). A second later a bot tags it in a public
// mention-only room, and gc answers the injection "pending": the session is
// busy and gc has not pasted it yet. What the scripts read must keep the
// public room provisional, so the session's upload of its DM answer with
// --thread-current cannot land there.
func TestPeerBot_TagPendingReceiptLeavesNoConfirmedDestination(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "pending", "")}},
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001100", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLaneOnly(t)

	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001100")
	if !ok || !d.Provisional {
		t.Fatalf("public-room record after a pending receipt = %+v (found %v); want it served provisional", d, ok)
	}
	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("pending receipt re-posted: %d POSTs, want 1", len(posts))
	}
}

func TestMentionOnly_UnknownHoldKeepsProvisionalRecord(t *testing.T) {
	for i, mode := range []string{"deadline", "shutdown", "untracked", "anonymous", "accepted recovery", "pending recovery",
		"unavailable recovery", "untracked recovery", "receiptless recovery", "anonymous recovery", "unreadable recovery"} {
		t.Run(mode, func(t *testing.T) {
			read, cleanup := captureLog(t)
			defer cleanup()
			slackStub, rr := newReactionRecordingSlackStub(t)
			withSlackAPIStub(t, slackStub)
			gc := &laneGCStub{
				postReplies:    []gcReply{syncReceipt("r1", "pending")},
				receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "pending", "")}},
			}
			wantPosts := 1
			if mode == "anonymous" {
				gc.postReplies = []gcReply{syncReceipt("", "pending")}
			}
			if mode == "untracked" {
				gc.receiptReplies["r1"] = []gcReply{polledReceipt("r1", "unknown", "")}
			}
			if strings.HasSuffix(mode, "recovery") {
				wantPosts = 2
				gc.receiptReplies["r1"] = []gcReply{polledReceipt("r1", "concluded", "failed")}
				switch mode {
				case "accepted recovery":
					gc.postReplies = append(gc.postReplies, gcReply{http.StatusAccepted, `{"status":"accepted","request_id":"req-2","event_cursor":"2"}`})
					gc.streamDownAlways = true
				case "receiptless recovery":
					gc.postReplies = append(gc.postReplies, gcReply{http.StatusOK, "{}"})
				case "anonymous recovery":
					gc.postReplies = append(gc.postReplies, syncReceipt("", "pending"))
				default:
					gc.postReplies = append(gc.postReplies, syncReceipt("r2", "pending"))
					switch mode {
					case "pending recovery":
						gc.receiptReplies["r2"] = []gcReply{polledReceipt("r2", "pending", "")}
					case "untracked recovery":
						gc.receiptReplies["r2"] = []gcReply{polledReceipt("r2", "unknown", "")}
					case "unreadable recovery":
						gc.receiptReplies["r2"] = []gcReply{polledReceipt("r2", "concluded", "unexpected")}
					}
				}
			}
			gcSrv := httptest.NewServer(gc.handler())
			t.Cleanup(gcSrv.Close)
			alarms := &botTagAlarmCapture{}
			cfg := laneTestConfig(t, gcSrv.URL, alarms)
			if mode != "shutdown" {
				cfg.receiptFollowUps.deadline = 0
			}
			ts := fmt.Sprintf("300.0081%02d", i)
			env := peerBotEnvelope(t, "message", "Ev1", "C1", ts, "", tagOfOurBot("please check"), tagTestBotID, "")
			processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
			if mode == "shutdown" {
				awaitPolls(t, gc, "r1", 1)
				cfg.receiptFollowUps.drain(5 * time.Second)
			}
			awaitLane(t, cfg)
			if posts, _ := gc.snapshot(); len(posts) != wantPosts {
				t.Errorf("POSTs = %d, want %d", len(posts), wantPosts)
			}
			if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", ts); !ok || !d.Provisional {
				t.Errorf("unknown hold must stay provisional, found=%v record=%+v", ok, d)
			}
			if n := warningsAdded(rr, "C1", ts); n != 0 || len(alarms.snapshot()) != 0 {
				t.Errorf("unknown hold reported as lost: warnings=%d alarms=%d", n, len(alarms.snapshot()))
			}
			if strings.Contains(read(), "receipt follow-up: LOSS") {
				t.Error("unknown hold logged as a loss")
			}
		})
	}
}

// The same sequence through a person's tag of the bot user.
func TestMentionOnly_PendingReceiptKeepsDestinationProvisional(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "pending", "")}},
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})

	text := "<@" + testBotUserID + "> can you take this?"
	env := botMentionEnvelope(t, "message", "Ev1", "C1", "300.001200", "", text, true)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLaneOnly(t)

	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001200")
	if !ok || !d.Provisional {
		t.Fatalf("record after a pending receipt = %+v (found %v); want it served provisional", d, ok)
	}
}

// gc concludes the held injection failed, and the one recovery copy fails
// too: the room is no destination, the message carries ⚠️, and the bot's
// alarm counts the tag once.
func TestMentionOnly_PendingReceiptConcludedFailedRemovesDestination(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "failed")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", "failed")}},
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001300", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001300"); ok {
		t.Fatalf("record after a concluded failure = %+v; want none", d)
	}
	if posts, polls := gc.snapshot(); len(posts) != 2 || polls["r1"] == 0 {
		t.Fatalf("POSTs = %d, polls of r1 = %d; want the held receipt followed and one recovery copy", len(posts), polls["r1"])
	}
	if n := warningsAdded(rr, "C1", "300.001300"); n != 1 {
		t.Errorf("⚠️ added %d time(s), want 1", n)
	}
	if n := lostAlarms(alarms); n != 1 {
		t.Errorf("lost-tag alarms = %d, want 1: %+v", n, alarms.snapshot())
	}
}

// gc concludes the held injection delivered: the record is confirmed, with
// no second copy and no alarm.
func TestMentionOnly_PendingReceiptConcludedDeliveredConfirms(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "pending", ""), polledReceipt("r1", "concluded", "delivered")}},
	}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001400", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001400")
	if !ok || d.Provisional {
		t.Fatalf("record after a concluded delivery = %+v (found %v); want it confirmed", d, ok)
	}
	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1", len(posts))
	}
	if n := warningsAdded(rr, "C1", "300.001400"); n != 0 || len(alarms.snapshot()) != 0 {
		t.Errorf("a delivered tag left %d ⚠️ and %d alarm(s)", n, len(alarms.snapshot()))
	}
}

// gc had no session to deliver to (D1): no destination, ⚠️, the alarm counts
// it, and no re-post (it would resolve the same empty route).
func TestMentionOnly_NoRouteReceiptIsNotADestination(t *testing.T) {
	slackStub, rr := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{postReplies: []gcReply{syncReceipt("r2", "no_route")}}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	alarms := &botTagAlarmCapture{}
	cfg := laneTestConfig(t, gcSrv.URL, alarms)
	shortRetryLadder(t)

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001500", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	if d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001500"); ok {
		t.Fatalf("record after no_route = %+v; want none", d)
	}
	if posts, _ := gc.snapshot(); len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1 (no re-post on no_route)", len(posts))
	}
	if n := warningsAdded(rr, "C1", "300.001500"); n != 1 {
		t.Errorf("⚠️ added %d time(s), want 1", n)
	}
	if n := lostAlarms(alarms); n != 1 {
		t.Errorf("lost-tag alarms = %d, want 1: %+v", n, alarms.snapshot())
	}
}

// Today's gc answers a session message with 202 and the event stream: that
// path keeps its behavior, a confirmed record and no follow-up.
func TestMentionOnly_AsyncDeliveredStillConfirms(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)
	cfg := laneTestConfig(t, gcSrv.URL, &botTagAlarmCapture{})

	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001600", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001600")
	if !ok || d.Provisional {
		t.Fatalf("record after an async delivery = %+v (found %v); want it confirmed", d, ok)
	}
	if posts, polls := gc.snapshot(); len(posts) != 1 || len(polls) != 0 {
		t.Fatalf("POSTs = %d, receipt polls = %v; want 1 and none", len(posts), polls)
	}
}

// awaitLaneOnly waits for the detached lane, not for receipt follow-ups.
func awaitLaneOnly(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		dispatchInflightWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the mention-only lane did not finish")
	}
}

// shortRetryLadder makes the lane's in-place retry ladder fast.
func shortRetryLadder(t *testing.T) {
	t.Helper()
	prev := companyMentionOnlyRetryBackoff
	companyMentionOnlyRetryBackoff = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { companyMentionOnlyRetryBackoff = prev })
}
