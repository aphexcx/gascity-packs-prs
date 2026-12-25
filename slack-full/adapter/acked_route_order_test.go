package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gp-dqk1w: acknowledged delivery on main's own drain.
//  1. gc's no_route answer on the room's route is no hand-off. The row goes
//     by its target's own message route at once, in its place; a row another
//     lane carries to its target (the alias leg, the mention-only lane) is
//     left to that lane and no second copy is sent.
//  2. A post gc accepts for later (202 with a request id) is no hand-off
//     until gc reports the request delivered on its event stream; the
//     request is written on the row, so a restarted adapter confirms it
//     before it posts the row again.
//  3. A line goes to a session only after every earlier line to it is
//     handed over; a line that waited goes only when gc says the target
//     still runs the same process.

// A room reminder names its line "(ts=...; thread=...)", an alias reminder
// "(Slack ts ...)".
var routeFakeTSRe = regexp.MustCompile(`(?:ts=|Slack ts )([0-9]+\.[0-9]+)[;),]`)

type routeFakePost struct {
	route string // "room" or "own"
	ts    string
	token string
	id    string
}

// routeFakeGC is gc for one target session "s-a": its probe and bead, the
// room's route, the session's own message route (synchronous, or 202 with a
// request id when async), and the event stream that reports each request.
type routeFakeGC struct {
	mu            sync.Mutex
	running       bool
	token         string
	beadDown      bool
	noRoute       map[string]bool
	async         bool
	failReq       int // the next N accepted requests conclude request.failed
	holdReports   bool
	hold          chan struct{}
	holdClosed    bool
	streamDown    int // event-stream reads answered 503
	persistent503 bool
	cutNext       int // event-stream reads cut after a success event's data line
	streamReads   int
	reqSeq        int
	seq           int
	reqFailed     map[int]bool
	posts         []routeFakePost
	received      []string // what the target session received, by Slack ts, in order
	noRouteIDs    map[string]bool
	refuse        map[string]int    // Slack ts -> the status gc refuses its room post with
	renderOwn     bool              // an own-route copy gc delivers is rendered in the transcript
	transcript    []json.RawMessage // the target session's transcript
	alias         string            // the target's alias, as gc names it
	others        []string          // further sessions gc runs, idle
	failCode      string            // the error code of a failed request ("" is message_failed)
	// onPost runs, without the fake's lock, before gc answers a post.
	onPost func(route, ts string)
	// ownAnswer, when set, is gc's whole answer to an own-route post. The post
	// is recorded and nothing is received.
	ownAnswer func(w http.ResponseWriter)
	// ownRendered runs, without the fake's lock, after an own-route copy is
	// rendered and before gc answers the post.
	ownRendered func()
}

func newRouteFakeGC(t *testing.T) (*routeFakeGC, string) {
	t.Helper()
	g := &routeFakeGC{running: true, token: "inc-1", noRoute: map[string]bool{}, hold: make(chan struct{}),
		reqFailed: map[int]bool{}, noRouteIDs: map[string]bool{}, refuse: map[string]int{}, alias: "worker"}
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	// Before the server closes: let held reports go and the workers that
	// read them conclude.
	t.Cleanup(func() {
		g.releaseReports()
		time.Sleep(100 * time.Millisecond)
	})
	return g, srv.URL
}

func (g *routeFakeGC) releaseReports() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdReports = false
	if !g.holdClosed {
		g.holdClosed = true
		close(g.hold)
	}
}

func (g *routeFakeGC) set(f func(g *routeFakeGC)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

func (g *routeFakeGC) snapshot() (posts []routeFakePost, received []string, reads int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.posts), slices.Clone(g.received), g.streamReads
}

func (g *routeFakeGC) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v0/city/test-city/")
	flush := func() {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	switch {
	case path == "extmsg/inbound" && r.Method == http.MethodPost:
		var env struct {
			Message externalInboundMessage `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		g.beforePost("room", env.Message.ProviderMessageID)
		g.mu.Lock()
		defer g.mu.Unlock()
		g.seq++
		id := fmt.Sprintf("room-%d", g.seq)
		ts := env.Message.ProviderMessageID
		g.posts = append(g.posts, routeFakePost{route: "room", ts: ts, token: g.token, id: id})
		if status := g.refuse[ts]; status != 0 {
			http.Error(w, "gc refuses this payload", status)
			return
		}
		if g.noRoute[env.Message.Conversation.ConversationID] {
			g.noRouteIDs[id] = true
			fmt.Fprintf(w, `{"delivery":{"receipt_id":%q,"status":"no_route"}}`, id)
			return
		}
		if g.running {
			g.received = append(g.received, ts)
		}
		fmt.Fprintf(w, `{"delivery":{"receipt_id":%q,"status":"delivered","delivered_bytes":10,"expected_bytes":10,`+
			`"members":[{"session_id":"s-a","status":"delivered","delivered_bytes":10,"expected_bytes":10}]}}`, id)
	case strings.HasSuffix(path, "/messages") && r.Method == http.MethodPost:
		var req struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ts := ""
		if sub := routeFakeTSRe.FindStringSubmatch(req.Message); len(sub) == 2 {
			ts = sub[1]
		}
		g.beforePost("own", ts)
		g.mu.Lock()
		if answer := g.ownAnswer; answer != nil {
			g.posts = append(g.posts, routeFakePost{route: "own", ts: ts, token: g.token, id: "answered"})
			g.renderLocked(req.Message)
			rendered := g.ownRendered
			g.mu.Unlock()
			if rendered != nil {
				rendered()
			}
			answer(w)
			return
		}
		defer g.mu.Unlock()
		if g.async {
			g.reqSeq++
			n := g.reqSeq
			g.posts = append(g.posts, routeFakePost{route: "own", ts: ts, token: g.token, id: fmt.Sprintf("req-%d", n)})
			if g.failReq > 0 {
				g.failReq--
				g.reqFailed[n] = true
			} else {
				g.received = append(g.received, ts)
				g.renderLocked(req.Message)
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"status":"accepted","request_id":"req-%d","event_cursor":"%d"}`, n, n)
			return
		}
		g.seq++
		id := fmt.Sprintf("own-%d", g.seq)
		g.posts = append(g.posts, routeFakePost{route: "own", ts: ts, token: g.token, id: id})
		g.received = append(g.received, ts)
		g.renderLocked(req.Message)
		fmt.Fprintf(w, `{"delivery":{"receipt_id":%q,"status":"delivered","members":[{"session_id":"s-a","status":"delivered"}]}}`, id)
	case path == "events/stream" && r.Method == http.MethodGet:
		n, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		g.mu.Lock()
		g.streamReads++
		if g.persistent503 || g.streamDown > 0 {
			if g.streamDown > 0 {
				g.streamDown--
			}
			g.mu.Unlock()
			http.Error(w, "events unavailable", http.StatusServiceUnavailable)
			return
		}
		cut := g.cutNext > 0
		if cut {
			g.cutNext--
		}
		holding, hold := g.holdReports, g.hold
		code := g.failCode
		if code == "" {
			code = "message_failed"
		}
		g.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flush()
		if cut {
			// A success event's data line, then the stream ends before the
			// blank line that completes the event.
			fmt.Fprintf(w, "data: {\"type\":\"request.result.session.message\",\"payload\":{\"request_id\":\"req-%d\"}}\n", n)
			flush()
			return
		}
		if holding {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		g.mu.Lock()
		failed := g.reqFailed[n]
		g.mu.Unlock()
		if failed {
			fmt.Fprintf(w, "data: {\"type\":\"request.failed\",\"payload\":{\"request_id\":\"req-%d\",\"operation\":\"session.message\",\"error_code\":%q,\"error_message\":\"not delivered\"}}\n\n", n, code)
			return
		}
		fmt.Fprintf(w, "data: {\"type\":\"request.result.session.message\",\"payload\":{\"request_id\":\"req-%d\"}}\n\n", n)
	case strings.HasPrefix(path, "bead/"):
		g.mu.Lock()
		down, tok := g.beadDown, g.token
		g.mu.Unlock()
		if down {
			http.Error(w, "bead read failed", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"instance_token": tok}})
	case strings.HasPrefix(path, "session/") && strings.HasSuffix(path, "/transcript"):
		g.mu.Lock()
		msgs := append([]json.RawMessage{}, g.transcript...)
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "s-a", "format": "raw", "messages": msgs,
			"pagination": map[string]any{"has_older_messages": false}})
	case strings.HasPrefix(path, "session/"):
		if id := strings.TrimPrefix(path, "session/"); id != "s-a" {
			g.mu.Lock()
			known := slices.Contains(g.others, id)
			g.mu.Unlock()
			if !known {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "running": true, "state": "active", "activity": "idle"})
			return
		}
		g.mu.Lock()
		running, alias := g.running, g.alias
		g.mu.Unlock()
		state := "active"
		if !running {
			state = "asleep"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "s-a", "alias": alias, "session_name": "worker-s",
			"running": running, "state": state, "activity": "idle"})
	default:
		http.NotFound(w, r)
	}
}

func (g *routeFakeGC) beforePost(route, ts string) {
	g.mu.Lock()
	onPost := g.onPost
	g.mu.Unlock()
	if onPost != nil {
		onPost(route, ts)
	}
}

// renderLocked writes an own-route copy gc delivered into the target's
// transcript, as the session renders it, when renderOwn is set.
func (g *routeFakeGC) renderLocked(body string) {
	if !g.renderOwn || !g.running {
		return
	}
	raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": fmt.Sprintf("own-render-%d", len(g.transcript)+1),
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": body}})
	g.transcript = append(g.transcript, raw)
}

// newRouteTestManager is the ledger for target "s-a" in cityDir, on a fast
// poll and a 2 s drain gate. A second manager over the same cityDir is the
// adapter restarted.
func newRouteTestManager(t *testing.T, gcURL, cityDir string) *ackedDeliveryManager {
	t.Helper()
	policy := filepath.Join(cityDir, "guaranteed-delivery.json")
	if err := os.WriteFile(policy, []byte(`{"target_session":"s-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	draining := new(atomic.Bool)
	m, err := newAckedDeliveryManager(config{cityPath: cityDir, guaranteedDeliveryPath: policy,
		gcAPIBase: gcURL, cityName: "test-city", provider: "slack", deliveryReceiptGate: true,
		ackedDeliveryPollInterval: 20 * time.Millisecond, ackedDeliveryDrainGate: 2 * time.Second, draining: draining})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		draining.Store(true)
		time.Sleep(100 * time.Millisecond)
	})
	return m
}

func routeLine(channel, ts, text string) externalInboundMessage {
	return externalInboundMessage{Conversation: conversationRef{Provider: "slack", ConversationID: channel, Kind: "room"},
		Actor: externalActor{ID: "U0EXAMPLE1", DisplayName: "Example Person"}, ProviderMessageID: ts, Text: text}
}

func routeAdmit(t *testing.T, m *ackedDeliveryManager, channel, ts, text string) (string, externalInboundMessage) {
	t.Helper()
	id, tagged, _, err := m.Admit(routeLine(channel, ts, text), nil, "U0EXAMPLE1", "priority_user", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return id, tagged
}

// routeRow is row id as the ledger writes it.
func routeRow(t *testing.T, m *ackedDeliveryManager, id string) map[string]any {
	t.Helper()
	m.mu.Lock()
	raw, err := json.Marshal(m.state.Entries[id])
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	_ = json.Unmarshal(raw, &row)
	return row
}

// routeAttempts is the row's hand-offs as "incarnation/receipt".
func routeAttempts(row map[string]any) []string {
	var out []string
	attempts, _ := row["attempts"].([]any)
	for _, raw := range attempts {
		a, _ := raw.(map[string]any)
		out = append(out, fmt.Sprintf("%v/%v", a["incarnation_key"], a["receipt_id"]))
	}
	return out
}

func routeWait(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, desc)
}

func routeSuffixes(ts []string) []string {
	out := make([]string, 0, len(ts))
	for _, s := range ts {
		out = append(out, s[len(s)-6:])
	}
	return out
}

func routeNoRouteHandOffs(t *testing.T, g *routeFakeGC, m *ackedDeliveryManager, ids ...string) {
	t.Helper()
	g.mu.Lock()
	noRoute := routeCopySet(g.noRouteIDs)
	g.mu.Unlock()
	for _, id := range ids {
		for _, a := range routeAttempts(routeRow(t, m, id)) {
			if noRoute[a[strings.Index(a, "/")+1:]] {
				t.Errorf("row %s: gc's no_route answer is recorded as a hand-off (%s)", id, a)
			}
		}
	}
}

func routeCopySet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Part 1, the drain: two rows owed while the target is stopped, in a room gc
// binds no session to. The target starts; the replay by the room's route is
// answered no_route. Neither answer is a hand-off; both rows reach the new
// process by its own route, once each and in order.
func TestAckedNoRouteRowsGoByTheTargetsOwnRouteInOrder(t *testing.T) {
	ctx := context.Background()
	cityDir := t.TempDir()
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.running = false; g.noRoute["C0NOROUTE1"] = true })
	m := newRouteTestManager(t, url, cityDir)
	idA, _ := routeAdmit(t, m, "C0NOROUTE1", "1700000611.000611", "NOROUTE_DRAIN_ONE")
	idB, _ := routeAdmit(t, m, "C0NOROUTE1", "1700000612.000612", "NOROUTE_DRAIN_TWO")
	m.tick(ctx)
	g.set(func(g *routeFakeGC) { g.running = true; g.token = "inc-2" })
	m.tick(ctx)
	posts, received, _ := g.snapshot()
	t.Logf("posts=%v received=%v A=%v B=%v", posts, routeSuffixes(received),
		routeAttempts(routeRow(t, m, idA)), routeAttempts(routeRow(t, m, idB)))
	routeNoRouteHandOffs(t, g, m, idA, idB)
	if got := strings.Join(routeSuffixes(received), ","); got != "000611,000612" {
		t.Errorf("the target's new process received %q, want 000611,000612 once each and in order", got)
	}
}

// Part 1, live: a live line's room post is answered no_route. It goes by the
// target's own route at once, from the live path that holds its claim.
func TestAckedNoRouteLiveLineGoesAtOnce(t *testing.T) {
	ctx := context.Background()
	cityDir := t.TempDir()
	g, url := newRouteFakeGC(t)
	g.set(func(g *routeFakeGC) { g.noRoute["C0NOROUTE1"] = true; g.noRouteIDs["room-live"] = true })
	m := newRouteTestManager(t, url, cityDir)
	id, _ := routeAdmit(t, m, "C0NOROUTE1", "1700000621.000621", "NOROUTE_LIVE_ONE")
	inc, running, canonical, _, leave := m.PrepareLiveDispatch(ctx, "s-a", id)
	if leave || !m.AcquireDispatchClaim(id) {
		t.Fatalf("setup: the live line should go now (leave=%v)", leave)
	}
	m.RecordDispatchResult(id, canonical, inc, running, deliveryReceipt{present: true, id: "room-live", status: "no_route"}, nil)
	m.ReleaseDispatchClaim(id)
	posts, received, _ := g.snapshot()
	t.Logf("posts=%v received=%v attempts=%v", posts, routeSuffixes(received), routeAttempts(routeRow(t, m, id)))
	routeNoRouteHandOffs(t, g, m, id)
	if got := strings.Join(routeSuffixes(received), ","); got != "000621" {
		t.Errorf("the target received %q at once, want 000621 once", got)
	}
}

// routeSplitRow admits a line and marks it a split room's missing copy whose
// queue window has passed: main's drain hands it to the target by the
// target's own message route.
func routeSplitRow(t *testing.T, m *ackedDeliveryManager, ts string) string {
	t.Helper()
	id, _ := routeAdmit(t, m, "C0SPLIT1", ts, "ACCEPTED_FOR_LATER")
	m.mu.Lock()
	m.state.Entries[id].RoomSplit = &receiptMembership{At: time.Now().Add(-2 * ingestionQueuedWindow), Sessions: []string{"s-a"}}
	m.mu.Unlock()
	return id
}

// Part 2: a post to the target's own route that gc answers 202 with a
// request id is handed over only when gc reports the request delivered on
// its event stream; a failed request leaves the row owed and it goes again.
func TestAckedAcceptedPostIsHandedOverOnlyOnGCsReport(t *testing.T) {
	ctx := context.Background()
	t.Run("delivered", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.async = true; g.holdReports = true })
		m := newRouteTestManager(t, url, t.TempDir())
		id := routeSplitRow(t, m, "1700000631.000631")
		m.tick(ctx)
		m.tick(ctx)
		before := routeRow(t, m, id)
		posts, _, _ := g.snapshot()
		t.Logf("at the 202: posts=%v attempts=%v accepted=%v", posts, routeAttempts(before), before["accepted_request"])
		if a := routeAttempts(before); len(a) != 0 {
			t.Fatalf("the row is handed over at gc's 202, before gc reports on the request: %v", a)
		}
		if len(posts) != 1 {
			t.Fatalf("posts %v while gc has not reported, want the one post", posts)
		}
		g.releaseReports()
		routeWait(t, 3*time.Second, "the hand-off on gc's report", func() bool { return len(routeAttempts(routeRow(t, m, id))) == 1 })
		posts, received, _ := g.snapshot()
		if a := routeAttempts(routeRow(t, m, id)); a[0] != "inc-1/req-1" || len(posts) != 1 || len(received) != 1 {
			t.Errorf("after gc's report: attempts=%v posts=%v received=%v, want inc-1/req-1 and one copy", a, posts, received)
		}
	})
	t.Run("failed", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.async = true; g.failReq = 1 })
		m := newRouteTestManager(t, url, t.TempDir())
		id := routeSplitRow(t, m, "1700000632.000632")
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && len(routeAttempts(routeRow(t, m, id))) == 0 {
			m.tick(ctx)
			time.Sleep(20 * time.Millisecond)
		}
		posts, received, _ := g.snapshot()
		t.Logf("posts=%v received=%v attempts=%v", posts, routeSuffixes(received), routeAttempts(routeRow(t, m, id)))
		if a := routeAttempts(routeRow(t, m, id)); len(a) != 1 || a[0] != "inc-1/req-2" {
			t.Errorf("attempts %v, want one hand-off, the second request's", a)
		}
		if got := strings.Join(routeSuffixes(received), ","); got != "000632" || len(posts) != 2 {
			t.Errorf("the target received %q in %d posts, want 000632 once after a failed request and one more post", got, len(posts))
		}
	})
	// Gate r4 MAJOR 4: a read of gc's stream that ends without a complete
	// report (a 503, a success event cut off before its end) is no evidence
	// the request is lost. The request stays on the row, the stream is read
	// again from its cursor, and the line is not posted again.
	t.Run("interrupted_report_and_503", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.async = true; g.streamDown = 1; g.cutNext = 1; g.holdReports = true })
		m := newRouteTestManager(t, url, t.TempDir())
		id := routeSplitRow(t, m, "1700000633.000633")
		m.tick(ctx)
		routeWait(t, 3*time.Second, "a third read of gc's stream", func() bool { _, _, reads := g.snapshot(); return reads >= 3 })
		m.tick(ctx)
		mid := routeRow(t, m, id)
		posts, _, reads := g.snapshot()
		t.Logf("after a 503 and a cut report: reads=%d posts=%v attempts=%v accepted=%v", reads, posts, routeAttempts(mid), mid["accepted_request"])
		if len(routeAttempts(mid)) != 0 || len(posts) != 1 {
			t.Fatalf("after an incomplete read: attempts=%v posts=%v, want no hand-off and no second post", routeAttempts(mid), posts)
		}
		g.releaseReports()
		routeWait(t, 3*time.Second, "the hand-off on gc's report", func() bool { return len(routeAttempts(routeRow(t, m, id))) == 1 })
		if posts, received, _ := g.snapshot(); len(posts) != 1 || len(received) != 1 {
			t.Errorf("posts=%v received=%v, want one post and one copy", posts, received)
		}
	})
	// Gate r4 MINOR 5: the worker reading gc's stream for a row's request
	// stops when the row's request is cleared, here by an explicit ack while
	// the stream answers 503.
	t.Run("ack_stops_the_reader", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		g.set(func(g *routeFakeGC) { g.async = true; g.persistent503 = true })
		m := newRouteTestManager(t, url, t.TempDir())
		id := routeSplitRow(t, m, "1700000634.000634")
		m.tick(ctx)
		time.Sleep(150 * time.Millisecond)
		if _, err := m.AckExplicit(ctx, id, "s-a", "inc-1"); err != nil {
			t.Fatal(err)
		}
		_, _, atAck := g.snapshot()
		time.Sleep(400 * time.Millisecond)
		_, _, later := g.snapshot()
		t.Logf("stream reads at the ack %d, 400 ms later %d", atAck, later)
		if later-atAck > 1 {
			t.Errorf("gc's stream was read %d more times after the row was acked, want the reader stopped", later-atAck)
		}
	})
}

// Part 2, the restart: a previous adapter wrote gc's accepted request on the
// row and stopped before gc reported. The next adapter confirms the request
// on gc's stream before it posts the row: delivered, nothing more is posted;
// failed, the row goes once more.
func TestAckedAcceptedRequestOutlivesTheAdapter(t *testing.T) {
	for _, delivered := range []bool{true, false} {
		t.Run(fmt.Sprintf("delivered=%v", delivered), func(t *testing.T) {
			cityDir := t.TempDir()
			g, url := newRouteFakeGC(t)
			ts := "1700000641.000641"
			g.set(func(g *routeFakeGC) {
				g.async = true
				g.reqSeq = 1
				if delivered {
					g.received = []string{ts}
				} else {
					g.reqFailed[1] = true
				}
			})
			// The ledger the previous adapter left: the row, owed, holding
			// request 1 for the target's running process.
			line := routeLine("C0SPLIT1", ts, "ACCEPTED_BEFORE_A_RESTART")
			id := ackedDeliveryID("C0SPLIT1", ts, "")
			line.Text = appendAckedDeliveryTag(line.Text, id)
			replay := redactInboundMessage(line)
			now := time.Now().UTC()
			ledger := map[string]any{
				"next_seq": 1,
				"entries": map[string]any{id: map[string]any{
					"delivery_id": id, "channel": "C0SPLIT1", "message_ts": ts, "slack_seq": 1, "author_id": "U0EXAMPLE1",
					"priority_class": "priority_user", "target_session": "s-a", "state": "pending", "created_at": now,
					"replay_inbound": replay, "route": "own",
					"room_split":       map[string]any{"at": now.Add(-2 * ingestionQueuedWindow), "sessions": []string{"s-a"}},
					"accepted_request": map[string]any{"request_id": "req-1", "event_cursor": "1", "session_id": "s-a", "incarnation_key": "inc-1", "accepted_at": now},
				}},
				"incarnations": map[string]any{"s-a": map[string]any{"canonical_id": "s-a", "alias": "worker", "session_name": "worker-s",
					"base_incarnation": "inc-1", "effective_key": "inc-1", "drained_incarnation": "inc-1", "running": true, "session_state": "idle"}},
			}
			raw, err := json.Marshal(ledger)
			if err != nil {
				t.Fatal(err)
			}
			dir := companyStateDirDefault(cityDir, ackedDeliveryEventsDirName)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ackedDeliveryLedgerFileName), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			m := newRouteTestManager(t, url, cityDir)
			runCtx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go m.run(runCtx)
			routeWait(t, 3*time.Second, "a hand-off", func() bool { return len(routeAttempts(routeRow(t, m, id))) > 0 })
			time.Sleep(300 * time.Millisecond)
			posts, received, _ := g.snapshot()
			t.Logf("posts=%v received=%v attempts=%v", posts, routeSuffixes(received), routeAttempts(routeRow(t, m, id)))
			if got := strings.Join(routeSuffixes(received), ","); got != "000641" {
				t.Errorf("the target received %q, want 000641 exactly once", got)
			}
			wantPosts := 0
			if !delivered {
				wantPosts = 1
			}
			if len(posts) != wantPosts {
				t.Errorf("the restarted adapter posted %d times, want %d", len(posts), wantPosts)
			}
		})
	}
}

// routeLivePost is what processSlackEvent does for a live line PrepareLiveDispatch
// lets go: the room post under the row's claim, and its answer recorded.
func routeLivePost(t *testing.T, m *ackedDeliveryManager, id string, tagged externalInboundMessage, inc, canonical string, running bool) {
	t.Helper()
	if !m.AcquireDispatchClaim(id) {
		return
	}
	defer m.ReleaseDispatchClaim(id)
	tagged.ackedIncarnationKey = inc
	receipt, err := postInboundWithReceipt(m.cfg, tagged)
	m.RecordDispatchResult(id, canonical, inc, running, receipt, err)
}

type routeLiveResult struct {
	inc, canonical string
	running, leave bool
}

// Part 3: a line goes to the target only after every earlier line to it is
// handed over. A live line behind an earlier line is left to the drain, which
// hands both over in order to the process gc names when it runs.
func TestAckedLiveLineWaitsForEveryEarlierLine(t *testing.T) {
	ctx := context.Background()
	// An earlier line's hand-off failed; the next live line must not
	// overtake it.
	t.Run("after_a_failed_hand_off", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		m := newRouteTestManager(t, url, t.TempDir())
		clock := stoppedClock(m)
		idA, _ := routeAdmit(t, m, "C0ORDER1", "1700000651.000651", "ORDER_ONE")
		incA, runA, canA, _, leaveA := m.PrepareLiveDispatch(ctx, "s-a", idA)
		if leaveA || !m.AcquireDispatchClaim(idA) {
			t.Fatal("setup: the first line should go now")
		}
		m.RecordDispatchResult(idA, canA, incA, runA, deliveryReceipt{}, errors.New("gc answered 500"))
		m.ReleaseDispatchClaim(idA)
		idB, taggedB := routeAdmit(t, m, "C0ORDER1", "1700000652.000652", "ORDER_TWO")
		inc, run, can, _, leave := m.PrepareLiveDispatch(ctx, "s-a", idB)
		if !leave {
			routeLivePost(t, m, idB, taggedB, inc, can, run)
		}
		clock(retryAt(m, idA).Sub(m.now())) // the first line goes again at its retry time, not before
		m.tick(ctx)
		_, received, _ := g.snapshot()
		t.Logf("leaveB=%v received=%v", leave, routeSuffixes(received))
		if got := strings.Join(routeSuffixes(received), ","); got != "000651,000652" {
			t.Errorf("the target received %q, want 000651,000652 once each and in order", got)
		}
	})
	// waitWhileEarlierInFlight holds the first line's claim (its post in
	// flight) and starts the second line, which must not go live: it is left
	// to the drain at once, without holding its caller (round 1 finding 7:
	// the caller holds the event's dispatch slot). It then applies change
	// and concludes the first line, and returns the second line's result.
	waitWhileEarlierInFlight := func(t *testing.T, g *routeFakeGC, m *ackedDeliveryManager, change func()) (string, string, externalInboundMessage, routeLiveResult) {
		idA, _ := routeAdmit(t, m, "C0ORDER1", "1700000661.000661", "WAIT_ONE")
		if _, _, _, _, leave := m.PrepareLiveDispatch(ctx, "s-a", idA); leave || !m.AcquireDispatchClaim(idA) {
			t.Fatal("setup: the first line should go now")
		}
		idB, taggedB := routeAdmit(t, m, "C0ORDER1", "1700000662.000662", "WAIT_TWO")
		done := make(chan routeLiveResult, 1)
		go func() {
			inc, run, can, _, leave := m.PrepareLiveDispatch(ctx, "s-a", idB)
			done <- routeLiveResult{inc: inc, canonical: can, running: run, leave: leave}
		}()
		var r routeLiveResult
		select {
		case r = <-done:
			if !r.leave {
				t.Fatalf("the second line went live while the first line's hand-off was in flight")
			}
		case <-time.After(time.Second):
			t.Fatal("the second line held its caller while the first line's hand-off was in flight")
		}
		change()
		m.RecordDispatchResult(idA, "s-a", "inc-1", true, deliveredReceipt("room-first", "s-a", 10), nil)
		m.ReleaseDispatchClaim(idA)
		return idA, idB, taggedB, r
	}
	t.Run("target_replaced_while_waiting", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		m := newRouteTestManager(t, url, t.TempDir())
		_, idB, taggedB, r := waitWhileEarlierInFlight(t, g, m, func() { g.set(func(g *routeFakeGC) { g.token = "inc-2" }) })
		if !r.leave {
			routeLivePost(t, m, idB, taggedB, r.inc, r.canonical, r.running)
		}
		m.tick(ctx)
		posts, _, _ := g.snapshot()
		t.Logf("leaveB=%v posts=%v", r.leave, posts)
		if !r.leave {
			t.Errorf("the second line was posted live to the process it waited for after the target was replaced")
		}
		var toNew []string
		for _, p := range posts {
			if p.token == "inc-2" {
				toNew = append(toNew, p.ts)
			}
			if p.token == "inc-1" && p.ts == "1700000662.000662" {
				t.Errorf("the second line went to the replaced process")
			}
		}
		if got := strings.Join(routeSuffixes(toNew), ","); got != "000661,000662" {
			t.Errorf("the new process received %q, want 000661,000662 once each and in order", got)
		}
	})
	// Gate r4 MAJOR 3: while the identity lookup fails, the line left to the
	// drain is not posted; it goes once after the lookup recovers.
	t.Run("identity_read_fails_while_waiting", func(t *testing.T) {
		g, url := newRouteFakeGC(t)
		m := newRouteTestManager(t, url, t.TempDir())
		_, idB, taggedB, r := waitWhileEarlierInFlight(t, g, m, func() { g.set(func(g *routeFakeGC) { g.beadDown = true }) })
		if !r.leave {
			routeLivePost(t, m, idB, taggedB, r.inc, r.canonical, r.running)
		}
		posts, _, _ := g.snapshot()
		t.Logf("leaveB=%v posts while the identity read fails=%v", r.leave, posts)
		if !r.leave || len(posts) != 0 {
			t.Fatalf("the second line went live on a failed identity read (leave=%v posts=%v)", r.leave, posts)
		}
		g.set(func(g *routeFakeGC) { g.beadDown = false })
		m.tick(ctx)
		if posts, _, _ := g.snapshot(); len(posts) != 1 || posts[0].ts != "1700000662.000662" {
			t.Errorf("after the identity read recovered: posts %v, want the second line once", posts)
		}
	})
}

// The adapter end to end, part 1 live: a priority user's line in a room gc
// binds no session to reaches the target once, by its own route; gc's
// no_route answer is recorded as no hand-off.
func TestAckedDeliveryNoRouteLineReachesItsTargetOnce(t *testing.T) {
	t.Parallel()
	cityDir := t.TempDir()
	writeGuaranteedPolicy(t, cityDir, map[string]any{
		"priority_users": []string{"U0EXAMPLE1"},
		"target_session": "session-example",
	})
	gcMock := newMockAckedGC(t)
	gcMock.noRoute = map[string]bool{"C0NOROUTE1": true}
	slackMock := newMockAckedSlack(t)
	adapter := startRouteAdapter(t, cityDir, gcMock, slackMock)
	ts := fmt.Sprintf("%d.000671", time.Now().Unix())
	adapter.sendSignedEvent(t, "EvNRL-1", slackMessageEvent{Type: "message", ChannelType: "channel", Channel: "C0NOROUTE1", User: "U0EXAMPLE1", TS: ts, Text: "NOROUTE_LIVE_E2E"})
	routeWait(t, max(6*time.Second, ackedWaitFloor), "a copy to the target", func() bool { return len(ackedDeliveriesOfTS(gcMock, ts)) > 0 })
	// The ingestion observer (every 5 s) acknowledges the row on the
	// target's transcript of its own-route copy.
	routeWait(t, max(15*time.Second, ackedWaitFloor), "the row acked", func() bool {
		row := ackedRowOfTS(t, cityDir, ts)
		return row["state"] == "acked"
	})
	got := ackedDeliveriesOfTS(gcMock, ts)
	row := ackedRowOfTS(t, cityDir, ts)
	t.Logf("deliveries=%v row state=%v route=%v attempts=%v", ackedDescribe(got), row["state"], row["route"], routeAttempts(row))
	if len(got) != 1 || got[0].Route != "session" || got[0].DeliveryID == "" {
		t.Errorf("the target received %v, want one tagged copy by its own route", ackedDescribe(got))
	}
	ackedNoRouteNotHandOff(t, gcMock, row)
	assertZeroMessageText(t, cityDir, []string{"NOROUTE_LIVE_E2E"})
}

// The adapter end to end, part 1's limit: a line the alias leg or the
// mention-only lane already carries to the target, in a room gc binds no
// session to. The no_route answer is no hand-off, and the ledger sends no
// copy of its own: the target receives the line once.
func TestAckedDeliveryNoRouteLeavesALaneLineToItsLane(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, channel, text string
		setup               func(t *testing.T, cityDir string)
	}{
		{"alias_leg", "C0NOROUTE1", "@helper: LANE_ALIAS_ONE", func(t *testing.T, cityDir string) {
			writeAckedSlackFile(t, cityDir, "handle-aliases.json", map[string]string{"helper": "session-example"})
		}},
		{"mention_only_lane", "C0NOROUTE2", "<@U0BOTSELF> LANE_MENTION_ONE", func(t *testing.T, cityDir string) {
			writeAckedSlackFile(t, cityDir, "mention_only_bindings.json", map[string]any{"version": 1, "channels": map[string]any{
				"C0NOROUTE2": []map[string]string{{"session_id": "session-example", "handle": "mayor"}}}})
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cityDir := t.TempDir()
			writeGuaranteedPolicy(t, cityDir, map[string]any{
				"priority_users": []string{"U0EXAMPLE1"},
				"target_session": "session-example",
			})
			tc.setup(t, cityDir)
			gcMock := newMockAckedGC(t)
			gcMock.noRoute = map[string]bool{tc.channel: true}
			slackMock := newMockAckedSlack(t)
			adapter := startRouteAdapter(t, cityDir, gcMock, slackMock)
			ts := fmt.Sprintf("%d.00068%d", time.Now().Unix(), i)
			adapter.sendSignedEvent(t, fmt.Sprintf("EvLane-%d", i), slackMessageEvent{Type: "message", ChannelType: "channel", Channel: tc.channel, User: "U0EXAMPLE1", TS: ts, Text: tc.text})
			routeWait(t, max(6*time.Second, ackedWaitFloor), "the lane's copy", func() bool { return len(ackedDeliveriesOfTS(gcMock, ts)) > 0 })
			// Several drain ticks (200 ms each) and the live path's own
			// no_route answer have passed.
			time.Sleep(2 * time.Second)
			got := ackedDeliveriesOfTS(gcMock, ts)
			row := ackedRowOfTS(t, cityDir, ts)
			t.Logf("deliveries=%v row state=%v route=%v lanes=%v attempts=%v", ackedDescribe(got), row["state"], row["route"], row["lane_sessions"], routeAttempts(row))
			if len(got) != 1 {
				t.Errorf("the target received %d copies %v, want exactly one, the lane's", len(got), ackedDescribe(got))
			}
			ackedNoRouteNotHandOff(t, gcMock, row)
		})
	}
}

// startRouteAdapter is startRealAdapter; a -race report from the adapter
// child, which lands in the child's log, fails the test.
func startRouteAdapter(t *testing.T, cityDir string, gcMock *mockAckedGC, slackMock *mockAckedSlack) *runningAdapterProc {
	t.Helper()
	adapter := startRealAdapter(t, cityDir, gcMock, slackMock, nil)
	t.Cleanup(func() {
		if log := adapter.logBuf.String(); strings.Contains(log, "WARNING: DATA RACE") {
			t.Errorf("the adapter child reported a data race:\n%s", log)
		}
	})
	return adapter
}

func writeAckedSlackFile(t *testing.T, cityDir, name string, v any) {
	t.Helper()
	dir := filepath.Join(cityDir, ".gc", "slack")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ackedDeliveriesOfTS(m *mockAckedGC, ts string) []ackedDeliveredItem {
	var out []ackedDeliveredItem
	for _, d := range m.allDeliveries() {
		if d.MessageTS == ts {
			out = append(out, d)
		}
	}
	return out
}

func ackedRowOfTS(t *testing.T, cityDir, ts string) map[string]any {
	t.Helper()
	doc := readLedgerMap(t, cityDir)
	entries, _ := doc["entries"].(map[string]any)
	for _, raw := range entries {
		if e, _ := raw.(map[string]any); e["message_ts"] == ts {
			return e
		}
	}
	t.Fatalf("no ledger row for ts %s", ts)
	return nil
}

func ackedDescribe(items []ackedDeliveredItem) []string {
	out := make([]string, 0, len(items))
	for _, d := range items {
		out = append(out, fmt.Sprintf("%s/tagged=%v", d.Route, d.DeliveryID != ""))
	}
	return out
}

func ackedNoRouteNotHandOff(t *testing.T, m *mockAckedGC, row map[string]any) {
	t.Helper()
	m.mu.Lock()
	noRoute := slices.Clone(m.noRouteReceipts)
	m.mu.Unlock()
	for _, a := range routeAttempts(row) {
		if slices.Contains(noRoute, a[strings.Index(a, "/")+1:]) {
			t.Errorf("gc's no_route answer is recorded as a hand-off (%s)", a)
		}
	}
}
