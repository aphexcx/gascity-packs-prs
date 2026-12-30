package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for gp-24bd8: `gc slack read --as SEAT`. The adapter reads with the
// seat's own app and hands back Slack's answer; the command holds no token.

const (
	seatReadService = "/v0/city/test-city/svc/slack"
	seatReadDeskDM  = "D0DESK001" // only the app of boxes-intake is in it
	seatReadCardsDM = "D0CARDS01" // only the app of cards is in it
	seatReadShared  = "C0SHARED1" // every app is in it
)

// seatReadRig is one city with two seats, a stand-in for gc, one for Slack and
// the adapter's own handler at the address where gc serves it.
type seatReadRig struct {
	cfg     config
	adapter *httptest.Server
	city    string
	logs    *syncBuffer

	mu    sync.Mutex
	calls []seatReadCall
	// answer, when set, takes Slack's place for one call.
	answer func(w http.ResponseWriter, r *http.Request) bool
}

type seatReadCall struct{ verb, method, auth, query string }

func (rig *seatReadRig) slackCalls() []seatReadCall {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.calls)
}

func seatReadSessions() map[string]map[string]any {
	session := func(id, name, token string) map[string]any {
		return map[string]any{"id": id, "issue_type": "session", "status": "open", "metadata": map[string]string{
			"alias": strings.ReplaceAll(name, "__", "."), "session_name": name, "instance_token": token,
		}}
	}
	closed := session("ci-wisp-closed", "boxes__intake", "inst-closed")
	closed["status"] = "closed"
	ticket := session("ci-ticket", "boxes__intake", "inst-ticket")
	ticket["issue_type"] = "task"
	blank := session("ci-wisp-blank", "boxes__intake", "")
	return map[string]map[string]any{
		"ci-wisp-desk":   session("ci-wisp-desk", "boxes__intake", "inst-desk"),
		"ci-wisp-cards":  session("ci-wisp-cards", "cards", "inst-cards"),
		"ci-wisp-mayor":  session("ci-wisp-mayor", "mayor", "inst-mayor"),
		"ci-wisp-poster": session("ci-wisp-poster", "poster", "inst-poster"),
		"ci-wisp-worker": session("ci-wisp-worker", "rig/worker", "inst-worker"),
		"ci-wisp-two":    session("ci-wisp-two", "two", "inst-two"),
		"ci-wisp-abroad": session("ci-wisp-abroad", "abroad", "inst-abroad"),
		"ci-wisp-closed": closed,
		"ci-ticket":      ticket,
		"ci-wisp-blank":  blank,
	}
}

func newSeatReadRig(t *testing.T) *seatReadRig {
	t.Helper()
	rig := &seatReadRig{city: t.TempDir(), logs: &syncBuffer{}}
	previous := log.Writer()
	log.SetOutput(rig.logs)
	t.Cleanup(func() {
		log.SetOutput(previous)
		if t.Failed() {
			t.Logf("the adapter's log:\n%s", rig.logs)
		}
	})

	sessions := seatReadSessions()
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch rec, ok := sessions[id]; {
		case strings.HasSuffix(r.URL.Path, "/extmsg/adapters"): // an adapter that starts
			w.WriteHeader(http.StatusOK)
		case id == "ci-wisp-down":
			http.Error(w, "gc is starting", http.StatusServiceUnavailable)
		case ok && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/v0/city/test-city/bead/"+id):
			_ = json.NewEncoder(w).Encode(rec)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gc.Close)

	names := map[string]string{"U0FOUNDER": "Example Founder", "U0PARTNER": "Example Partner"}
	message := func(ts, user, text string) map[string]any {
		return map[string]any{"type": "message", "ts": ts, "user": user, "text": text}
	}
	parent := message("1700000100.000100", "U0PARTNER", "has a thread")
	parent["reply_count"] = 1
	rooms := map[string][]map[string]any{ // newest first, as Slack answers
		seatReadDeskDM:  {message("1700000200.000100", "U0FOUNDER", "second line to the desk"), message("1700000100.000100", "U0FOUNDER", "first line to the desk")},
		seatReadCardsDM: {message("1700000300.000100", "U0FOUNDER", "a line to cards")},
		seatReadShared:  {message("1700000200.000100", "U0FOUNDER", "in the shared room"), message("1700000100.000100", "U0PARTNER", "and\ntwo lines")},
		"C0THREADS":     {parent},
	}
	members := map[string]string{seatReadDeskDM: seatTestBoxesToken, seatReadCardsDM: seatTestCardsToken}
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		rig.mu.Lock()
		rig.calls = append(rig.calls, seatReadCall{r.Method, strings.TrimPrefix(r.URL.Path, "/"), auth, r.URL.RawQuery})
		answer := rig.answer
		rig.mu.Unlock()
		if answer != nil && answer(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		channel := q.Get("channel")
		switch r.URL.Path {
		case "/users.info":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"profile": map[string]string{"display_name": names[q.Get("user")]}}})
		case "/conversations.history", "/conversations.replies":
			if only := members[channel]; only != "" && auth != "Bearer "+only || rooms[channel] == nil {
				_, _ = fmt.Fprint(w, `{"ok":false,"error":"channel_not_found"}`)
				return
			}
			messages := slices.Clone(rooms[channel])
			if r.URL.Path == "/conversations.replies" { // oldest first
				slices.Reverse(messages)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": messages, "has_more": false})
		default:
			t.Errorf("a read called %s", r.URL.Path)
		}
	}))
	t.Cleanup(slack.Close)
	withSlackAPIStub(t, slack)

	// The session "two" has a row for either app, "abroad" is bound in another city.
	directory := standardSeatDirectory()
	directory.Agents = append(directory.Agents, CompanyAgent{Name: "abroad-desk", AppID: "A0ABROAD1", BotUserID: "U0ABROAD1"})
	fix := newSeatPublishFixture(t, gc.URL, &directory,
		&companyBindingsFile{
			SchemaVersion: 1,
			Bindings: []CompanyBinding{
				{Room: "example-room", Agent: "cards", Session: "cards"},
				{Room: "example-room", Agent: "boxes-intake", Session: "two"},
				{Room: "example-room", Agent: "abroad-desk", Session: "abroad", City: "other-city"},
			},
			PostsOnly: []PostsOnlyRow{{Agent: "boxes-intake", Session: "poster"}},
		},
		&dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{
			{Agent: "boxes-intake", Session: "boxes.intake"},
			{Agent: "cards", Session: "two"},
			{Agent: "abroad-desk", Session: "abroad", City: "other-city"},
		}},
		writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken, "cards": seatTestCardsToken, "abroad-desk": "xoxb-seat-abroad-test"}))
	rig.cfg = fix.cfg

	mux := http.NewServeMux()
	mux.Handle(seatReadService+"/", http.StripPrefix(seatReadService, seatReadRoutes(rig.cfg)))
	rig.adapter = httptest.NewServer(mux)
	t.Cleanup(rig.adapter.Close)
	return rig
}

// seatReadRoutes serves the route under the pattern that main registers.
func seatReadRoutes(cfg config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(seatReadRoute, handleSeatRead(cfg))
	return mux
}

// read runs the real command as the session id with that instance token.
func (rig *seatReadRig) read(t *testing.T, session, instance string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required to run the real command")
	}
	cmd := exec.Command(python, append([]string{filepath.Join("..", "scripts", "slack_chat_read.py")}, args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + rig.city, "TMPDIR=" + rig.city, "PYTHONDONTWRITEBYTECODE=1",
		"GC_CITY_NAME=test-city", "GC_CITY_PATH=" + rig.city, "GC_API_BASE_URL=" + rig.adapter.URL,
		"GC_SESSION_ID=" + session, "GC_INSTANCE_TOKEN=" + instance,
		"SLACK_BOT_TOKEN=" + seatTestSwitchboardToken, "SLACK_API_BASE_URL=" + slackAPIBase,
		"GC_SLACK_ADAPTER_ENV=" + filepath.Join(rig.city, "no-env"),
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// noTokenIn fails when a token stands in anything that was written: the texts,
// the adapter's log and every file of the city.
func (rig *seatReadRig) noTokenIn(t *testing.T, texts ...string) {
	t.Helper()
	texts = append(texts, rig.logs.String())
	_ = filepath.WalkDir(rig.city, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			t.Error(err)
		} else if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Error(err)
			}
			texts = append(texts, string(data))
		}
		return nil
	})
	for _, text := range texts {
		for _, token := range []string{seatTestBoxesToken, seatTestCardsToken, seatTestSwitchboardToken, "xoxb-", "inst-"} {
			if strings.Contains(text, token) {
				t.Errorf("a token stands in:\n%s", text)
			}
		}
	}
}

// The desk reads its own direct messages, which the company's app cannot see.
// The same read by another seat is refused, and no token is written anywhere.
func TestSeatReadCommand(t *testing.T) {
	rig := newSeatReadRig(t)

	out, errOut, code := rig.read(t, "ci-wisp-desk", "inst-desk", "--conversation-id", seatReadDeskDM)
	if code == 0 || !strings.Contains(errOut, "not found or not visible to the bot") {
		t.Errorf("the company's app read the desk's DM: exit %d\n%s%s", code, out, errOut)
	}
	rig.noTokenIn(t, out, errOut)

	out, errOut, code = rig.read(t, "ci-wisp-desk", "inst-desk", "--conversation-id", seatReadDeskDM, "--as", "boxes-intake")
	want := seatReadDeskDM + ` history — 2 messages (oldest → newest)

[2023-11-14 22:15:00Z] Example Founder (U0FOUNDER) ts=1700000100.000100
  first line to the desk

[2023-11-14 22:16:40Z] Example Founder (U0FOUNDER) ts=1700000200.000100
  second line to the desk
`
	if code != 0 || out != want || errOut != "" {
		t.Errorf("exit %d\n%s%s\nwant\n%s", code, out, errOut, want)
	}
	rig.noTokenIn(t, out, errOut)

	before := len(rig.slackCalls())
	out, errOut, code = rig.read(t, "ci-wisp-cards", "inst-cards", "--conversation-id", seatReadDeskDM, "--as", "boxes-intake")
	if code == 0 || out != "" || strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, "refused") || !strings.Contains(errOut, "cards") {
		t.Errorf("another seat's read: exit %d\n%s%s\nwant one line that refuses", code, out, errOut)
	}
	if n := len(rig.slackCalls()); n != before {
		t.Errorf("a refused read made %d calls to Slack", n-before)
	}
	rig.noTokenIn(t, out, errOut)
}

// --as changes whose app reads, and nothing of what is printed.
func TestSeatReadPrintsWhatAPlainReadPrints(t *testing.T) {
	rig := newSeatReadRig(t)
	for _, args := range [][]string{
		{"--conversation-id", seatReadShared},
		{"--conversation-id", seatReadShared, "--json"},
		{"--conversation-id", seatReadShared, "--no-names", "--limit", "1"},
		{"--conversation-id", seatReadShared, "--thread-ts", "1700000100.000100", "--oldest", "1700000000.000100", "--newest", "1700000900.000100"},
		{"--conversation-id", seatReadShared, "--thread-ts", "1700000100.000100", "--json"},
	} {
		first := len(rig.slackCalls())
		plain, plainErr, plainCode := rig.read(t, "ci-wisp-desk", "inst-desk", args...)
		second := len(rig.slackCalls())
		seat, seatErr, seatCode := rig.read(t, "ci-wisp-desk", "inst-desk", append(slices.Clone(args), "--as", "boxes-intake")...)
		if plainCode != 0 || plain == "" {
			t.Fatalf("%v: exit %d %s", args, plainCode, plainErr)
		}
		if seat != plain || seatErr != plainErr || seatCode != plainCode {
			t.Errorf("%v with --as: exit %d\n%s%s\nwant\n%s", args, seatCode, seat, seatErr, plain)
		}
		calls := rig.slackCalls()
		asked, askedSeat := calls[first:second], calls[second:]
		if len(asked) != len(askedSeat) {
			t.Fatalf("%v: %d calls to Slack, with --as %d", args, len(asked), len(askedSeat))
		}
		for i := range asked {
			// The names come from the company's app: a seat's app may lack users:read.
			wantAuth := "Bearer " + seatTestBoxesToken
			if asked[i].method == "users.info" {
				wantAuth = "Bearer " + seatTestSwitchboardToken
			}
			if got := askedSeat[i]; got.verb != http.MethodGet || got.method != asked[i].method || !sameQuery(got.query, asked[i].query) || got.auth != wantAuth {
				t.Errorf("%v: call %d was %s %s?%s, want GET %s?%s with the app that reads", args, i, got.verb, got.method, got.query, asked[i].method, asked[i].query)
			}
		}
		rig.noTokenIn(t, plain, plainErr, seat, seatErr)
	}

	// The one line that differs is the command it offers: it must run too.
	out, _, _ := rig.read(t, "ci-wisp-desk", "inst-desk", "--conversation-id", "C0THREADS", "--as", "boxes-intake")
	if !strings.Contains(out, "gc slack read --as boxes-intake --conversation-id C0THREADS --thread-ts 1700000100.000100\n") {
		t.Errorf("the thread hint leads to a read with another app:\n%s", out)
	}
}

func sameQuery(a, b string) bool {
	x, y := strings.Split(a, "&"), strings.Split(b, "&")
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// Who may read with which app. Every refusal is one line and reaches no Slack.
func TestSeatReadWhoMay(t *testing.T) {
	rig := newSeatReadRig(t)
	for _, tc := range []struct {
		name, session, instance, seat, channel string
		says                                   string // of the refusal; empty: it reads
	}{
		{"the seat itself", "ci-wisp-desk", "inst-desk", "boxes-intake", seatReadDeskDM, ""},
		{"the mayor with one seat's app", "ci-wisp-mayor", "inst-mayor", "boxes-intake", seatReadDeskDM, ""},
		{"the mayor with another's", "ci-wisp-mayor", "inst-mayor", "cards", seatReadCardsDM, ""},
		{"another seat", "ci-wisp-cards", "inst-cards", "boxes-intake", seatReadDeskDM, `only with its own app, "cards"`},
		{"a session without a seat", "ci-wisp-worker", "inst-worker", "boxes-intake", seatReadDeskDM, "no Slack app of its own"},
		{"a session with two apps, with one", "ci-wisp-two", "inst-two", "boxes-intake", seatReadDeskDM, "more than one Slack app"},
		{"a session with two apps, with the other", "ci-wisp-two", "inst-two", "cards", seatReadCardsDM, "more than one Slack app"},
		{"a session bound in another city", "ci-wisp-abroad", "inst-abroad", "abroad-desk", seatReadShared, "no Slack app of its own"},
		{"a session that only posts with the app", "ci-wisp-poster", "inst-poster", "boxes-intake", seatReadDeskDM, "may post"},
		{"one that names another session", "ci-wisp-desk", "inst-cards", "boxes-intake", seatReadDeskDM, "not the session"},
		{"one that names the mayor", "ci-wisp-mayor", "inst-cards", "boxes-intake", seatReadDeskDM, "not the session"},
		{"one that gives the seat's name as its id", "boxes__intake", "inst-cards", "boxes-intake", seatReadDeskDM, "not the session"},
		{"one that gives the mayor's name as its id", "mayor", "inst-cards", "boxes-intake", seatReadDeskDM, "not the session"},
		{"a session that ended", "ci-wisp-closed", "inst-closed", "boxes-intake", seatReadDeskDM, "not the session"},
		{"a ticket", "ci-ticket", "inst-ticket", "boxes-intake", seatReadDeskDM, "not the session"},
		{"no instance token, and none on record", "ci-wisp-blank", "", "boxes-intake", seatReadDeskDM, "a session that gc started"},
		{"a token where none is on record", "ci-wisp-blank", "x", "boxes-intake", seatReadDeskDM, "not the session"},
		{"no session", "", "inst-desk", "boxes-intake", seatReadDeskDM, "a session that gc started"},
		{"gc does not answer", "ci-wisp-down", "inst-desk", "boxes-intake", seatReadDeskDM, "try again"},
		{"the mayor with an unknown app", "ci-wisp-mayor", "inst-mayor", "nobody", seatReadDeskDM, `no seat "nobody"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(rig.slackCalls())
			got := rig.ask(t, seatReadRequest{Seat: tc.seat, SessionID: tc.session, InstanceToken: tc.instance,
				Method: "conversations.history", Params: map[string]string{"channel": tc.channel, "limit": "5"}})
			asked := len(rig.slackCalls()) - before
			if tc.says == "" {
				if !got.OK || asked != 1 {
					t.Errorf("refused, after %d calls to Slack: %+v", asked, got)
				}
			} else if got.OK || got.Error != seatReadRefused || !strings.Contains(got.Detail, tc.says) || strings.Contains(got.Detail, "\n") || asked != 0 {
				t.Errorf("%+v after %d calls to Slack, want one line with %q and no call", got, asked, tc.says)
			}
			rig.noTokenIn(t, got.raw)
		})
	}
}

type seatReadAnswer struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	Detail string `json:"detail"`
	Read   int    `json:"read"`
	status int
	raw    string
	header http.Header
}

func (rig *seatReadRig) ask(t *testing.T, req seatReadRequest) seatReadAnswer {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	seatReadRoutes(rig.cfg).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/internal/seat-read", bytes.NewReader(body)))
	got := seatReadAnswer{status: w.Code, raw: w.Body.String(), header: w.Header()}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	return got
}

func deskReads(method string, params map[string]string) seatReadRequest {
	return seatReadRequest{Seat: "boxes-intake", SessionID: "ci-wisp-desk", InstanceToken: "inst-desk", Method: method, Params: params}
}

// The route reads and does nothing else, whoever asks.
func TestSeatReadOnlyReads(t *testing.T) {
	rig := newSeatReadRig(t)
	for _, req := range []seatReadRequest{
		deskReads("chat.postMessage", map[string]string{"channel": seatReadDeskDM, "text": "x"}),
		deskReads("conversations.mark", map[string]string{"channel": seatReadDeskDM, "ts": "1700000100.000100"}),
		deskReads("reactions.add", map[string]string{"channel": seatReadDeskDM}),
		deskReads("conversations.history/../chat.postMessage", map[string]string{"channel": seatReadDeskDM}),
		deskReads("", nil),
		deskReads("conversations.history", map[string]string{"channel": seatReadDeskDM, "token": "xoxb-other"}),
		deskReads("users.info", map[string]string{"user": "U0FOUNDER", "channel": seatReadDeskDM}),
	} {
		if got := rig.ask(t, req); got.OK || got.Error != seatReadRefused {
			t.Errorf("%s %v: %s", req.Method, req.Params, got.raw)
		}
	}
	if calls := rig.slackCalls(); len(calls) != 0 {
		t.Errorf("Slack was called: %v", calls)
	}
}

// What Slack or the way to it does wrong arrives as a plain read has it, so that
// the command waits, takes smaller pages or says why.
func TestSeatReadHandsOnSlacksTrouble(t *testing.T) {
	rig := newSeatReadRig(t)
	history := deskReads("conversations.history", map[string]string{"channel": seatReadDeskDM, "limit": "200"})

	rig.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return true
	}
	if got := rig.ask(t, history); got.status != http.StatusTooManyRequests || got.header.Get("Retry-After") != "7" {
		t.Errorf("a rate limit arrived as %d with Retry-After %q", got.status, got.header.Get("Retry-After"))
	}

	rig.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Length", "1000")
		_, _ = fmt.Fprint(w, `{"ok":true,"mess`)
		return true
	}
	if got := rig.ask(t, history); got.OK || got.Error != "response_cut" || got.Read != 16 {
		t.Errorf("a cut answer arrived as %+v", got)
	}

	rig.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		_, _ = w.Write(bytes.Repeat([]byte(" "), seatReadMaxBytes+1))
		return true
	}
	if got := rig.ask(t, history); got.OK || got.Error != "response_cut" {
		t.Errorf("an endless answer arrived as %.100s", got.raw)
	}

	rig.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		panic(http.ErrAbortHandler)
	}
	if got := rig.ask(t, history); got.OK || got.Error != "transport" || got.Detail == "" {
		t.Errorf("a lost connection arrived as %+v", got)
	}

	// Nothing that Slack or a proxy sends back may carry the token on.
	rig.answer = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, "bad request: %s", r.Header.Get("Authorization"))
		return true
	}
	got := rig.ask(t, history)
	if got.status != http.StatusBadGateway || !strings.Contains(got.raw, "bad request") {
		t.Errorf("a failing proxy arrived as %d %s", got.status, got.raw)
	}
	rig.noTokenIn(t, got.raw, fmt.Sprint(got.header))
}

// The adapter as gc starts it has the route, and its own log holds no token.
func TestSeatReadInTheRunningAdapter(t *testing.T) {
	rig := newSeatReadRig(t)
	rig.answer = func(w http.ResponseWriter, r *http.Request) bool { // what a start asks of Slack
		if _, reads := seatReadMethods[strings.TrimPrefix(r.URL.Path, "/")]; reads {
			return false
		}
		_, _ = fmt.Fprint(w, `{"ok":false,"error":"not_here"}`)
		return true
	}
	state := filepath.Dir(rig.cfg.companyDMBindingsPath)
	p := startRegistrationProcess(t, rig.cfg.gcAPIBase, "SLACK_TEST_API_BASE="+slackAPIBase,
		"SLACK_BOT_TOKEN="+seatTestSwitchboardToken, "SLACK_COMPANY_SECRETS_DIR="+rig.cfg.companySecretsDir,
		"SLACK_COMPANY_DIRECTORY_PATH="+filepath.Join(state, "company_directory.json"),
		"SLACK_COMPANY_BINDINGS_PATH="+filepath.Join(state, "company_bindings.json"),
		"SLACK_COMPANY_DM_BINDINGS_PATH="+rig.cfg.companyDMBindingsPath)
	p.waitHealth(t, "ok", 20*time.Second)
	client := *p.client
	client.Timeout = seatReadTimeout
	ask := func(session, instance string) string {
		t.Helper()
		body, err := json.Marshal(seatReadRequest{Seat: "boxes-intake", SessionID: session, InstanceToken: instance,
			Method: "conversations.history", Params: map[string]string{"channel": seatReadDeskDM}})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Post("http://gc-service/internal/seat-read", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(answer)
	}
	read, refused := ask("ci-wisp-desk", "inst-desk"), ask("ci-wisp-cards", "inst-cards")
	if !strings.Contains(read, "first line to the desk") || !strings.Contains(refused, seatReadRefused) {
		t.Errorf("the desk got %s\nanother seat got %s", read, refused)
	}
	written, err := os.ReadFile(p.log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(written), "seat read:"); n != 2 {
		t.Errorf("the log has %d lines of the 2 reads:\n%s", n, written)
	}
	rig.noTokenIn(t, read, refused, string(written))
}

// A seat whose token does not load is told so; the reason stays in the log.
func TestSeatReadWithoutItsToken(t *testing.T) {
	rig := newSeatReadRig(t)
	secrets := rig.cfg.companyGateway.secretsDir
	if err := os.Chmod(filepath.Join(secrets, "bot-token-boxes-intake.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := rig.ask(t, deskReads("conversations.history", map[string]string{"channel": seatReadDeskDM}))
	if got.Error != seatReadRefused || !strings.Contains(got.Detail, "does not load") || strings.Contains(got.raw, secrets) {
		t.Errorf("%s", got.raw)
	}
	if !strings.Contains(rig.logs.String(), "must be mode 0600") {
		t.Errorf("the log does not say why:\n%s", rig.logs)
	}
	if calls := rig.slackCalls(); len(calls) != 0 {
		t.Errorf("Slack was called: %v", calls)
	}
}
