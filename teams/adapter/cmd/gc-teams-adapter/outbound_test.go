package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"teams-adapter/internal/fakes/fakekeyholder"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/outbound"
	"teams-adapter/internal/token"
)

const chat = "19:chat@thread.v2"
const proxyPath = "/v0/city/test/svc/teams"

type box struct {
	t            *testing.T
	kh           *fakekeyholder.Keyholder
	graph, proxy *httptest.Server
	socket       string
	stop         func()
	registered   chan map[string]any
	refused      chan []string
	reject       atomic.Bool
	refuses      atomic.Value // a registration field this gc does not know
	logs         testLogs
	mails        mails
	env          map[string]string // more keys for the next start
}

type testLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *testLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *testLogs) contains(text string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), text)
}

// Exercise the real service, including its Unix socket, through a loopback city proxy.
func startBox(t *testing.T, graph http.HandlerFunc) *box {
	t.Helper()
	kh := fakekeyholder.Start(t)
	b := &box{t: t, kh: kh, socket: filepath.Join(filepath.Dir(kh.Socket), "teams.sock"), registered: make(chan map[string]any, 8), refused: make(chan []string, 8)}
	b.graph = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer fake-access-") {
			t.Error("missing key holder token")
		}
		if r.URL.Path == "/v1.0/me" {
			id := kh.Account(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "userPrincipalName": "agent@example.com"})
			return
		}
		graph(w, r)
	}))
	t.Cleanup(b.graph.Close)
	mux := http.NewServeMux()
	u, _ := url.Parse("http://teams")
	p := httputil.NewSingleHostReverseProxy(u)
	// A new connection for each request. A kept one can belong to the service
	// that a test has just stopped, and the request then ends as HTTP 502.
	p.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", b.socket)
	}}
	mux.Handle(proxyPath+"/", http.StripPrefix(proxyPath, p))
	mux.HandleFunc("POST /v0/city/test/extmsg/adapters", func(w http.ResponseWriter, r *http.Request) {
		var reg map[string]any
		if json.NewDecoder(r.Body).Decode(&reg) != nil {
			t.Error("invalid registration")
		}
		faults := registrationFaults(t, reg)
		if field, _ := b.refuses.Load().(string); reg[field] != nil {
			faults = append(faults, "body: unexpected "+field)
		}
		if len(faults) > 0 {
			select {
			case b.refused <- faults:
			default:
			}
			http.Error(w, "validation failed", http.StatusUnprocessableEntity)
			return
		}
		select {
		case b.registered <- reg:
		default:
		}
		io.WriteString(w, "{}")
	})
	b.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Header.Get("X-GC-Request") == "" {
			http.Error(w, "X-GC-Request is required", http.StatusForbidden)
			return
		}
		if b.reject.Load() {
			http.Error(w, "service offline", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(b.proxy.Close)
	b.start()
	t.Cleanup(func() { b.stop() })
	return b
}

func (b *box) start() { b.startIn("ready") }

func (b *box) startIn(state string) {
	t := b.t
	values := map[string]string{"TEAMS_KEYHOLDER_SOCKET": b.kh.Socket, "GC_SERVICE_SOCKET": b.socket,
		"TEAMS_STATE_FILE": filepath.Join(filepath.Dir(b.socket), "state.json"), "TEAMS_GRAPH_API_BASE": b.graph.URL,
		"GC_API_BASE_URL": b.proxy.URL, "GC_SERVICE_URL_PREFIX": proxyPath}
	maps.Copy(values, b.env)
	cfg := mustConfig(t, values)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, slog.New(slog.NewTextHandler(&b.logs, nil)), b.mails.send, 30*time.Millisecond)
	}()
	b.stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if b.logs.contains("fake-access-") || b.logs.contains("private text") {
			t.Error("credential or body logged")
		}
	}
	eventually(t, state, func() bool { _, s := get(t, b.socket, "/status"); return s["state"] == state })
}

func (b *box) request(route string, payload map[string]any) map[string]any {
	data, _ := json.Marshal(payload)
	c := http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(http.MethodPost, b.proxy.URL+proxyPath+route, bytes.NewReader(data))
	if err != nil {
		b.t.Error(err)
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GC-Request", "1")
	res, err := c.Do(req)
	if err != nil {
		b.t.Error(err)
		return nil
	}
	defer res.Body.Close()
	var v map[string]any
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil || res.StatusCode != 200 {
		b.t.Errorf("%s returned %d (%v)", route, res.StatusCode, err)
	}
	return v
}

func (b *box) send(id, key string) map[string]any {
	return b.request("/commands/publish", map[string]any{"conversation_id": id, "text": "private text", "idempotency_key": key})
}

func (b *box) command(verb string, args ...string) (string, error) {
	pack, _ := filepath.Abs("../../..")
	cmd := exec.Command("sh", append([]string{filepath.Join(pack, "commands", verb+".sh")}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GC_CITY_NAME=test", "GC_API_BASE_URL=" + b.proxy.URL, "GC_PACK_DIR=" + pack}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func created(w http.ResponseWriter, id string) {
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
}

func emptyChat(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	io.WriteString(w, `{"value":[]}`)
	return true
}

func TestVerbShowsCityRefusal(t *testing.T) {
	b := startBox(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected Graph call") })
	b.reject.Store(true)
	out, err := b.command("publish", "--conversation-id", chat, "--body", "private text")
	if err == nil || !strings.Contains(out, "HTTP 503") || !strings.Contains(out, "service offline") {
		t.Errorf("missing city explanation: %v %q", err, out)
	}
}

func TestRegistrationLogsSuccessAndRefusal(t *testing.T) {
	t.Parallel()
	b := startBox(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected Graph call") })
	eventually(t, "registration success", func() bool { return b.logs.contains("registered") })
	b.stop()
	b.reject.Store(true)
	b.start()
	eventually(t, "registration refusal", func() bool {
		return b.logs.contains("503") && b.logs.contains("registration")
	})
}

func TestQueueLimitAndFailedSnapshot(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var reads atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("posted without a complete pre-send read")
		}
		reads.Add(1)
		<-release
		io.WriteString(w, `{"value":`)
	})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	done := make(chan map[string]any, 18)
	for i := range 18 {
		go func() { done <- b.send(chat, fmt.Sprint(i)) }()
	}
	select {
	case got := <-done:
		if got["failure_kind"] != "transient" || !strings.Contains(fmt.Sprint(got["reason"]), "queue full") {
			t.Errorf("missing queue refusal: %v", got)
		}
	case <-time.After(4 * time.Second):
		t.Error("queue admitted too many sends")
	}
	unblock()
	for range 17 {
		if got := <-done; got["failure_kind"] != "transient" {
			t.Errorf("missing snapshot failure: %v", got)
		}
	}
	if reads.Load() != 17 {
		t.Errorf("got %d reads, want one active and 16 queued", reads.Load())
	}
}

func TestLongThrottleReturnsWithoutEarlyRetry(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if !emptyChat(w, r) {
			posts.Add(1)
			w.Header().Set("Retry-After", "86400")
			w.WriteHeader(429)
		}
	})
	for _, key := range []string{"first", "second"} {
		if key == "second" {
			b.stop()
			b.start()
		}
		done := make(chan map[string]any, 1)
		go func() { done <- b.send(chat, key) }()
		select {
		case got := <-done:
			if got["failure_kind"] != "transient" || !strings.Contains(fmt.Sprint(got["reason"]), "429") || posts.Load() != 1 {
				t.Fatalf("throttle lost: %v", got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("queue held by a day-long throttle")
		}
	}
}

func TestThrottleWithoutRetryAfterHasFiniteBudget(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if !emptyChat(w, r) {
			posts.Add(1)
			w.WriteHeader(429)
		}
	})
	got := b.send(chat, "throttled")
	if posts.Load() != 3 || got["failure_kind"] != "transient" || !strings.Contains(fmt.Sprint(got["reason"]), "429") {
		t.Errorf("unexpected throttle result after %d attempts: %v", posts.Load(), got)
	}
}

func TestSendVerbsFromTurnToGraph(t *testing.T) {
	var calls atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if emptyChat(w, r) {
			return
		}
		n := calls.Add(1)
		wantChat := chat
		if n == 2 {
			wantChat = "other"
		}
		if r.Method != "POST" || r.URL.Path != "/v1.0/chats/"+wantChat+"/messages" || r.URL.RawQuery != "" {
			t.Error("wrong Graph destination")
		}
		var msg map[string]map[string]string
		if json.NewDecoder(r.Body).Decode(&msg) != nil || len(msg) != 1 || msg["body"]["contentType"] != "html" ||
			msg["body"]["content"] != "private text &amp; &lt;script&gt;<br>line&lt;/script&gt;<br>" {
			t.Error("expected plain text encoded as safe HTML with line breaks")
		}
		created(w, fmt.Sprint(n))
	})
	text := "private text & <script>\r\nline</script>\n"
	file := filepath.Join(t.TempDir(), "body")
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := b.command("reply-current", "--to", "teams:"+chat+"/123", "--body", text, "--idempotency-key", "one"); err != nil || !strings.Contains(out, "1") {
		t.Fatalf("reply failed: %v %q", err, out)
	}
	if out, err := b.command("publish", "--conversation-id", "other", "--body-file", file); err != nil || !strings.Contains(out, "2") || !strings.Contains(out, "Idempotency key:") {
		t.Fatalf("publish failed: %v %q", err, out)
	}
	if calls.Load() != 2 {
		t.Fatal("expected exactly two sends")
	}
}

func TestRegisteredCallbackSharesDurableReceipts(t *testing.T) {
	var calls atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if !emptyChat(w, r) {
			calls.Add(1)
			created(w, "stored")
		}
	})
	select {
	case reg := <-b.registered:
		if reg["provider"] != "teams" || reg["account_id"] != "example-user-id" || reg["callback_url"] != b.proxy.URL+proxyPath {
			t.Fatalf("unexpected registration %v", reg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no adapter registration")
	}
	ref := map[string]any{"scope_id": "test", "provider": "teams", "conversation_id": chat, "account_id": "example-user-id", "kind": "room"}
	req := map[string]any{"conversation": ref, "text": "private text", "session_id": "session", "reply_to_message_id": "123", "idempotency_key": "same"}
	res := b.request("/publish", req)
	if res["delivered"] != true || res["message_id"] != "stored" || !strings.Contains(fmt.Sprint(res["conversation"]), chat) {
		t.Fatal("missing gc receipt")
	}
	b.stop()
	b.start()
	if b.send(chat, "same")["message_id"] != "stored" {
		t.Error("lost receipt on restart")
	}
	if got := b.send("other", "same"); got["failure_kind"] != "permanent" || !strings.Contains(fmt.Sprint(got["reason"]), "another message") {
		t.Error("accepted the same key for a different message")
	}
	ref["account_id"] = "elsewhere"
	if b.request("/publish", req)["delivered"] != false {
		t.Error("returned another account's receipt")
	}
	req["idempotency_key"] = "different"
	if b.request("/publish", req)["delivered"] != false || calls.Load() != 1 {
		t.Error("sent for a different account or twice")
	}
}

func TestOrderedPacingAndRetryAfter(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	var paths []string
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if emptyChat(w, r) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		times = append(times, time.Now())
		paths = append(paths, r.URL.Path)
		if len(times) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
			return
		}
		created(w, fmt.Sprint(len(times)))
	})
	done := make(chan map[string]any, 4)
	go func() { done <- b.send(chat, "a") }()
	eventually(t, "throttle", func() bool { mu.Lock(); defer mu.Unlock(); return len(times) > 0 })
	for i, id := range []string{chat, chat, "other"} {
		go func() { done <- b.send(id, fmt.Sprint(i)) }()
		eventually(t, "queued send", func() bool {
			_, s := get(t, b.socket, "/status")
			v, _ := s["outbound"].(map[string]any)
			return v["queued"] == float64(i+1)
		})
	}
	for range 4 {
		if (<-done)["delivered"] != true {
			t.Error("dropped send")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) != 5 || times[1].Sub(times[0]) < 2*time.Second || times[3].Sub(times[1]) < 2*time.Second {
		t.Fatalf("unexpected timing %v", times)
	}
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < time.Second || strings.Contains(paths[i], "other") != (i == 4) {
			t.Errorf("out of order or too fast: %v", paths)
		}
	}
	_, s := get(t, b.socket, "/status")
	if v, _ := s["outbound"].(map[string]any); v["sent"] != float64(4) || v["queued"] != float64(0) {
		t.Error("wrong status")
	}
}

func history(w http.ResponseWriter, id string, created time.Time) {
	fmt.Fprintf(w, `{"value":[{"id":%q,"createdDateTime":%q,"from":{"user":{"id":"example-user-id"}},"body":{"content":"private text","contentType":"text"}}]}`, id, created.UTC().Format(time.RFC3339Nano))
}

func TestLostAnswerWithGraphClockSkew(t *testing.T) {
	for _, skew := range []time.Duration{-2 * time.Second, 2 * time.Second} {
		t.Run(skew.String(), func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			var first atomic.Int64
			b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					if first.Load() == 0 {
						emptyChat(w, r)
					} else {
						history(w, "one", time.Unix(0, first.Load()))
					}
					return
				}
				switch posts.Add(1) {
				case 1:
					first.Store(time.Now().Add(skew).UnixNano())
					panic(http.ErrAbortHandler) // stored, but no answer
				case 2:
					w.WriteHeader(503) // same words, new key, not stored
				default:
					created(w, "two")
				}
			})
			if got := b.send(chat, "a"); got["message_id"] != "one" || posts.Load() != 1 {
				t.Fatalf("lost answer: got %v after %d posts", got, posts.Load())
			}
			if got := b.send(chat, "b"); got["message_id"] != "two" || posts.Load() != 3 {
				t.Fatalf("second key: got %v after %d posts", got, posts.Load())
			}
		})
	}
}

func TestExistingChatMessageCannotSettleNewKey(t *testing.T) {
	t.Parallel()
	// A previous writer's matching message has no local delivery record.
	old := time.Now().Add(time.Minute)
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			history(w, "previous", old)
		} else if posts.Add(1) == 1 {
			w.WriteHeader(503)
		} else {
			created(w, "new")
		}
	})
	if got := b.send(chat, "key"); got["message_id"] != "new" || posts.Load() != 2 {
		t.Fatalf("claimed a message present before the attempt: %v", got)
	}
}

func TestEarlierMessageOutsideSnapshotCannotSettleNewKey(t *testing.T) {
	t.Parallel()
	// An older id absent from the preflight cannot match even if the
	// newest message disappears between the two reads.
	newest := time.Now().Add(time.Minute)
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			if posts.Load() == 0 {
				history(w, "newest", newest)
			} else {
				history(w, "older", newest.Add(-time.Second))
			}
		} else if posts.Add(1) == 1 {
			w.WriteHeader(503)
		} else {
			created(w, "new")
		}
	})
	if got := b.send(chat, "key"); got["message_id"] != "new" || posts.Load() != 2 {
		t.Fatalf("claimed a message older than the snapshot: %v", got)
	}
}

func TestUnsettledKeyCannotTakeLaterReceiptAfterRestart(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	var failed atomic.Bool
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			switch posts.Load() {
			case 0:
				emptyChat(w, r)
			case 1:
				if !failed.Swap(true) {
					w.WriteHeader(503)
				} else {
					emptyChat(w, r)
				}
			default:
				history(w, "later", time.Now())
			}
			return
		}
		switch posts.Add(1) {
		case 1:
			w.WriteHeader(503)
		case 2:
			created(w, "later")
		default:
			created(w, "original")
		}
	})
	if got := b.send(chat, "original"); got["failure_kind"] != "transient" {
		t.Fatal("original key should be unsettled")
	}
	if got := b.send(chat, "later"); got["message_id"] != "later" {
		t.Fatalf("later send: %v", got)
	}
	b.stop()
	b.start()
	if got := b.send(chat, "original"); got["message_id"] != "original" || posts.Load() != 3 {
		t.Fatalf("reused the later key's receipt: %v", got)
	}
}

func TestLostAnswerFindsOnlyTheAccountsNewMatchingMessage(t *testing.T) {
	var posts, reads atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
			panic(http.ErrAbortHandler) // Graph stored the message but the connection broke.
		}
		if posts.Load() == 0 {
			emptyChat(w, r)
			return
		}
		reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/v1.0/chats/"+chat+"/messages" || r.URL.Query().Get("$orderby") != "createdDateTime desc" {
			t.Error("expected newest messages")
		}
		now := time.Now().UTC()
		message := func(id, user, text string, when time.Time) map[string]any {
			return map[string]any{"id": id, "createdDateTime": when, "from": map[string]any{"user": map[string]string{"id": user}}, "body": map[string]string{"contentType": "html", "content": text}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{
			message("other", "someone-else", "private text", now),
			message("changed", "example-user-id", "different", now),
			message("found", "example-user-id", "<p>private text</p>", now),
			message("old", "example-user-id", "private text", now.Add(-time.Hour)),
		}})
	})
	for range 2 {
		if got := b.send(chat, "lost"); got["message_id"] != "found" {
			t.Fatalf("missing reconciled receipt %v", got)
		}
	}
	if posts.Load() != 1 || reads.Load() != 1 {
		t.Error("lost response caused a duplicate")
	}
}

func TestUncertainSendSurvivesRestartAndDelayedVisibility(t *testing.T) {
	var posts, reads atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			if posts.Add(1) > 1 {
				t.Error("resent before the original was visible")
				created(w, "duplicate")
				return
			}
			panic(http.ErrAbortHandler)
		}
		if posts.Load() == 0 {
			emptyChat(w, r)
			return
		}
		switch reads.Add(1) {
		case 1:
			io.WriteString(w, `{"value":`) // incomplete page, no permission to retry
		case 2:
			io.WriteString(w, `{"value":[]}`)
		default:
			fmt.Fprintf(w, `{"value":[{"id":"original","createdDateTime":%q,"from":{"user":{"id":"example-user-id"}},"body":{"content":"private text","contentType":"text"}}]}`, time.Now().UTC().Format(time.RFC3339Nano))
		}
	})
	if got := b.send(chat, "delayed"); got["failure_kind"] != "transient" || posts.Load() != 1 {
		t.Fatal("incomplete read did not leave the send unsettled")
	}
	b.stop()
	b.start()
	if got := b.send(chat, "delayed"); got["message_id"] != "original" || posts.Load() != 1 {
		t.Error("did not reconcile the interrupted attempt after restart")
	}
}

func TestTransientFailureReadsBeforeRetryAndRefusalIsFinal(t *testing.T) {
	var posts, reads atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			reads.Add(1)
			io.WriteString(w, `{"value":[]}`)
			return
		}
		switch posts.Add(1) {
		case 1:
			w.WriteHeader(503)
		case 2:
			if reads.Load() < 3 {
				t.Error("retried without checking")
			}
			created(w, "ok")
		default:
			w.WriteHeader(403)
			io.WriteString(w, `{"error":{"code":"Forbidden","message":"Cannot write to this chat"}}`)
		}
	})
	if b.send(chat, "retry")["message_id"] != "ok" {
		t.Fatal("no retry")
	}
	for range 2 {
		out, err := b.command("publish", "--conversation-id", chat, "--body", "private text", "--idempotency-key", "refused")
		if err == nil || !strings.Contains(out, "403") || !strings.Contains(out, "Forbidden") || !strings.Contains(out, "Cannot write to this chat") {
			t.Errorf("refusal: %v %q", err, out)
		}
	}
	if posts.Load() != 3 {
		t.Error("retried permanent refusal")
	}
	_, s := get(t, b.socket, "/status")
	if v, _ := s["outbound"].(map[string]any); !strings.Contains(fmt.Sprint(v["last_error"]), "403") {
		t.Error("no last error")
	}
}

func TestInFlightLapseLeavesDeliveryUnconfirmed(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	release := make(chan struct{})
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			if posts.Load() > 0 {
				history(w, "stored", time.Now())
			} else {
				emptyChat(w, r)
			}
			return
		}
		posts.Add(1)
		<-release
	})
	defer close(release)
	b.stop()
	b.kh.SetLifetime(2*time.Second, time.Now)
	b.start()
	done := make(chan map[string]any, 1)
	go func() { done <- b.send(chat, "flight") }()
	eventually(t, "in flight", func() bool { return posts.Load() == 1 })
	b.kh.Answer(fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"})
	got := <-done
	if got["failure_kind"] != "transient" || !strings.Contains(fmt.Sprint(got["reason"]), "same key") {
		t.Errorf("uncertain send was treated as refused: %v", got)
	}
	b.kh.Mint()
	eventually(t, "recovery", func() bool { _, s := get(t, b.socket, "/status"); return s["state"] == "ready" })
	if got := b.send(chat, "flight"); got["message_id"] != "stored" || posts.Load() != 1 {
		t.Errorf("lost in-flight delivery: %v", got)
	}
}

func TestAccountRejectsStaleInfoForCurrentToken(t *testing.T) {
	holder := fakekeyholder.Start(t)
	holder.SetInfo(map[string]any{"signed_in": true, "subject": map[string]any{"id": "previous-account"}})
	graph, _ := fakeGraph(t, http.StatusOK, meBody)
	kh, err := keyholder.New(holder.Socket)
	if err != nil {
		t.Fatal(err)
	}
	source := token.New(kh, token.Options{Scopes: keyholder.GraphScopes})
	ctx := context.Background()
	if _, err := source.Token(ctx); err != nil {
		t.Fatal(err)
	}
	signIn := source.SignIn()
	sender := outbound.New(ctx, source, graph.URL, filepath.Join(t.TempDir(), "state"))
	if id := sender.Account(ctx); id != "" || signIn.Err() == nil || source.Status().State == token.Ready {
		t.Fatalf("registered with conflicting identities: account=%q, state=%s, canceled=%t", id, source.Status().State, signIn.Err() != nil)
	}
	if _, err := source.Token(ctx); err == nil || source.Status().State == token.Ready {
		t.Fatal("another stale /info undid the account check")
	}
	holder.SetInfo(map[string]any{"signed_in": true, "subject": map[string]any{"id": "example-user-id"}})
	if id := sender.Account(ctx); id != "example-user-id" || source.SignIn().Err() != nil || signIn.Err() == nil {
		t.Fatal("matching identities did not restore a new sign-in")
	}
}

func TestAccountSwitchWithUnverifiedInfoStopsSends(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		retry  string
	}{
		{"HTTP 500", 500, "4"},
		{"timeout", -1, "13"}, // beyond renewal and the ten-second /info deadline
		{"stale success", 0, "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
				if emptyChat(w, r) {
					return
				}
				if posts.Add(1) == 1 {
					w.Header().Set("Retry-After", tc.retry)
					w.WriteHeader(429)
					return
				}
				created(w, "wrong-account")
			})
			b.stop()
			for len(b.registered) != 0 {
				<-b.registered
			}
			b.kh.SetLifetime(4*time.Second, time.Now)
			b.start()
			// Let registration finish before switching. Only the retry's
			// own /me can then detect a successful but stale /info.
			eventually(t, "registered", func() bool { return len(b.registered) != 0 })
			done := make(chan map[string]any, 2)
			callback := func(key string) {
				ref := map[string]any{"scope_id": "test", "provider": "teams", "conversation_id": chat, "account_id": "example-user-id", "kind": "room"}
				done <- b.request("/publish", map[string]any{"conversation": ref, "text": "private text", "idempotency_key": key})
			}
			go callback("head")
			eventually(t, "throttled", func() bool { return posts.Load() == 1 })
			go callback("waiting")
			eventually(t, "queued", func() bool {
				_, s := get(t, b.socket, "/status")
				return s["outbound"].(map[string]any)["queued"] == float64(1)
			})
			mints := b.kh.Mints()
			b.kh.MintAs("next-account", tc.status)
			b.kh.SetLifetime(time.Hour, time.Now)
			check := func(got map[string]any) {
				reason := fmt.Sprint(got["reason"])
				if got["delivered"] != false || (!strings.Contains(reason, "account") && !strings.Contains(reason, "sign-in")) {
					t.Errorf("want account or sign-in failure, got %v", got)
				}
			}
			for range 2 {
				check(<-done)
			}
			_, st := get(t, b.socket, "/status")
			if b.kh.Mints() <= mints || st["state"] == "ready" || !strings.Contains(fmt.Sprint(st["reason"]), "account") {
				t.Errorf("renewal left state=%v reason=%v", st["state"], st["reason"])
			}
			check(b.send(chat, "new"))
			if n := posts.Load(); n != 1 {
				t.Errorf("got %d posts, want only the initial throttle", n)
			}
		})
	}
}

func TestAccountChangeCancelsWaitingWork(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if emptyChat(w, r) {
			return
		}
		if posts.Add(1) == 1 {
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(429)
			return
		}
		created(w, "wrong-account")
	})
	b.stop()
	b.kh.SetLifetime(2*time.Second, time.Now)
	b.start()
	done := make(chan map[string]any, 2)
	go func() { done <- b.send(chat, "head") }()
	eventually(t, "throttled", func() bool { return posts.Load() == 1 })
	go func() { done <- b.send(chat, "waiting") }()
	eventually(t, "queued", func() bool {
		_, s := get(t, b.socket, "/status")
		return s["outbound"].(map[string]any)["queued"] == float64(1)
	})
	b.kh.SetInfo(map[string]any{"signed_in": true, "subject": map[string]any{"id": "next-account"}})
	for range 2 {
		if got := <-done; !strings.Contains(fmt.Sprint(got["reason"]), "account changed") || posts.Load() != 1 {
			t.Errorf("work crossed account change: %v", got)
		}
	}
}

func TestLapseFlushesQueueAndStopsRetries(t *testing.T) {
	var posts atomic.Int32
	b := startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if emptyChat(w, r) {
			return
		}
		if posts.Add(1) == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			return
		}
		created(w, "fresh")
	})
	// Restart with short tokens so the real source renews during Retry-After.
	b.stop()
	b.kh.SetLifetime(2*time.Second, time.Now)
	b.start()
	done := make(chan map[string]any, 2)
	go func() { done <- b.send(chat, "first") }()
	eventually(t, "first attempt", func() bool { return posts.Load() > 0 })
	go func() { done <- b.send(chat, "queued") }()
	eventually(t, "queue", func() bool {
		_, s := get(t, b.socket, "/status")
		v, _ := s["outbound"].(map[string]any)
		return v["queued"] == float64(1)
	})
	b.kh.Answer(fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"})
	for range 2 {
		select {
		case r := <-done:
			if r["delivered"] != false || !strings.Contains(fmt.Sprint(r["reason"]), "sign_in_lapsed") {
				t.Error("missing refusal")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("send waited across a lapse")
		}
	}
	start := time.Now()
	out, err := b.command("publish", "--conversation-id", chat, "--body", "private text", "--idempotency-key", "during")
	if time.Since(start) > time.Second || err == nil || !strings.Contains(out, "needs-sign-in") || !strings.Contains(out, "sign_in_lapsed") || !strings.Contains(out, "sign the account in again") {
		t.Fatalf("lapse: %v %q", err, out)
	}
	b.kh.Mint()
	eventually(t, "recovery", func() bool { _, s := get(t, b.socket, "/status"); return s["state"] == "ready" })
	for _, key := range []string{"first", "queued", "during"} {
		if b.send(chat, key)["delivered"] != false {
			t.Error("refused key replayed")
		}
	}
	if posts.Load() != 1 || b.send(chat, "new")["message_id"] != "fresh" || posts.Load() != 2 {
		t.Error("recovery resumed old sends or blocked new one")
	}
}
