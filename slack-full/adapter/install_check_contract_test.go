package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slack-go/slack/socketmode"
)

// Contract tests for the legacy install check (design sections 4-9, tests 1-9
// excluding test 5 in company_mpim_test.go and test 10 which is a separate
// follow-up). Uses only public env/HTTP/Socket Mode/process surfaces so the
// same test file compiles and runs RED against the unmodified base commit and
// GREEN after the implementation lands.

const (
	icOwnTeam       = "T0OWN0001"
	icOtherTeam     = "T0OTHER01"
	icSiblingTeam   = "T0SIBLG01"
	icWrongTeam     = "T0WRONG99"
	icOwnOrg        = "E0ORG0001"
	icOtherOrg      = "E0OTHER01"
	icAppID         = "A0APP0001"
	icBotUser       = "U0BOT0001"
	icOwnWriter     = "U0OWNUS01"
	icOtherWriter   = "U0EXTUS01"
	icSigningSecret = "test-install-check-signing-secret"
	icBotToken      = "xoxb-install-check-test"
	icAppToken      = "xapp-install-check-test"
	icPeerBotID     = "B0PEER001"
	icPeerAppID     = "A0PEER001"
	icPeerBotUser   = "U0PEER001"
)

// TestInstallCheckProcessHelper runs main() inside an isolated test subprocess
// so arming, retries, and /healthz headers/counters are tested through the real
// startup path without mutating package-level globals in the parent test binary.
func TestInstallCheckProcessHelper(t *testing.T) {
	if os.Getenv("SLACK_INSTALL_CHECK_TEST_PROCESS") != "1" {
		return
	}
	if base := os.Getenv("SLACK_TEST_API_BASE"); base != "" {
		slackAPIBase = base
	}
	main()
}

type icShape struct {
	name              string
	envTeam           string
	authPresent       bool
	authTeam          string
	authTeamNull      bool
	authEnterprise    string
	enterpriseInstall bool
	extShared         bool
	contextTeam       string
	eventTeam         string
	userTeam          string
	writer            string
}

var (
	icShapeOwn = icShape{
		name: "own", envTeam: icOwnTeam, authPresent: true, authTeam: icOwnTeam,
		contextTeam: icOwnTeam, eventTeam: icOwnTeam, writer: icOwnWriter,
	}
	icShapeConnectOutside = icShape{
		name: "connect-outside", envTeam: icOtherTeam, authPresent: true, authTeam: icOwnTeam,
		extShared: true, contextTeam: icOwnTeam, eventTeam: icOtherTeam, userTeam: icOtherTeam, writer: icOtherWriter,
	}
	icShapeConnectOurs = icShape{
		name: "connect-ours", envTeam: icOtherTeam, authPresent: true, authTeam: icOwnTeam,
		extShared: true, contextTeam: icOwnTeam, eventTeam: icOwnTeam, userTeam: icOwnTeam, writer: icOwnWriter,
	}
	icShapeForeign = icShape{
		name: "foreign", envTeam: icOtherTeam, authPresent: true, authTeam: icOtherTeam,
		contextTeam: icOtherTeam, eventTeam: icOtherTeam, writer: icOtherWriter,
	}
	icShapeForeignUnderOwnEnvelope = icShape{
		name: "foreign-under-own-envelope", envTeam: icOwnTeam, authPresent: true, authTeam: icOtherTeam,
		contextTeam: icOtherTeam, eventTeam: icOwnTeam, writer: icOtherWriter,
	}
	icShapeNoAuthOwn = icShape{
		name: "no-auth-own", envTeam: icOwnTeam, authPresent: false,
		eventTeam: icOwnTeam, writer: icOwnWriter,
	}
	icShapeNoAuthOther = icShape{
		name: "no-auth-other", envTeam: icOtherTeam, authPresent: false,
		eventTeam: icOtherTeam, writer: icOtherWriter,
	}
	icShapeNoTeam = icShape{
		name: "no-team", envTeam: "", authPresent: false,
		writer: icOtherWriter,
	}
	icShapeGridSibling = icShape{
		name: "grid-sibling", envTeam: icSiblingTeam, authPresent: true,
		authTeam: icSiblingTeam, authEnterprise: icOwnOrg, enterpriseInstall: true,
		eventTeam: icSiblingTeam, writer: icOtherWriter,
	}
)

func icMarshalEnvelope(t *testing.T, s icShape, ev map[string]any, eventID string) []byte {
	t.Helper()
	env := map[string]any{
		"type":                  "event_callback",
		"api_app_id":            icAppID,
		"event_id":              eventID,
		"event_time":            1797127000,
		"event":                 ev,
		"is_ext_shared_channel": s.extShared,
	}
	if s.envTeam != "" {
		env["team_id"] = s.envTeam
	}
	if s.contextTeam != "" {
		env["context_team_id"] = s.contextTeam
	}
	if s.authPresent {
		auth := map[string]any{
			"user_id":               icBotUser,
			"is_bot":                true,
			"is_enterprise_install": s.enterpriseInstall,
		}
		if s.authTeamNull {
			auth["team_id"] = nil
		} else if s.authTeam != "" {
			auth["team_id"] = s.authTeam
		}
		if s.authEnterprise != "" {
			auth["enterprise_id"] = s.authEnterprise
		} else {
			auth["enterprise_id"] = nil
		}
		env["authorizations"] = []map[string]any{auth}
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func icBaseMsg(s icShape, typ, channel, chType, text, ts string) map[string]any {
	ev := map[string]any{
		"type":     typ,
		"channel":  channel,
		"user":     s.writer,
		"text":     text,
		"ts":       ts,
		"event_ts": ts,
	}
	if chType != "" {
		ev["channel_type"] = chType
	}
	if s.eventTeam != "" {
		ev["team"] = s.eventTeam
	}
	if s.userTeam != "" {
		ev["user_team"] = s.userTeam
	}
	return ev
}

// ---- test doubles ----

type icFakeGC struct {
	mu       sync.Mutex
	inbound  []externalInboundMessage
	requests []string
}

func (g *icFakeGC) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/extmsg/inbound") {
			var env struct {
				Message externalInboundMessage `json:"message"`
			}
			if err := json.Unmarshal(body, &env); err == nil {
				g.mu.Lock()
				g.inbound = append(g.inbound, env.Message)
				g.mu.Unlock()
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sessions") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"gc-spawned-1"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}
}

func (g *icFakeGC) snapshot() ([]externalInboundMessage, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]externalInboundMessage(nil), g.inbound...), append([]string(nil), g.requests...)
}

func (g *icFakeGC) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inbound = nil
	g.requests = nil
}

type icFakeSlack struct {
	mu           sync.Mutex
	calls        []string
	authTeam     string
	authFailLeft int
	authCalls    int
}

func (s *icFakeSlack) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := strings.TrimPrefix(r.URL.Path, "/")
		s.mu.Lock()
		s.calls = append(s.calls, method)
		authTeam := s.authTeam
		failLeft := s.authFailLeft
		if method == "auth.test" {
			s.authCalls++
			if s.authFailLeft > 0 {
				s.authFailLeft--
			}
		}
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "auth.test":
			if failLeft > 0 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"ok":false,"error":"internal_error"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"team_id":%q,"user_id":%q,"bot_id":"B0OWN0001"}`, authTeam, icBotUser)
		case "users.info":
			u := r.Form.Get("user")
			_, _ = fmt.Fprintf(w, `{"ok":true,"user":{"id":%q,"name":"u-%s","real_name":"User %s","profile":{"display_name":"Disp %s"}}}`, u, u, u, u)
		case "bots.info":
			_, _ = fmt.Fprintf(w, `{"ok":true,"bot":{"id":%q,"app_id":%q,"user_id":%q,"name":"peerbot"}}`, icPeerBotID, icPeerAppID, icPeerBotUser)
		case "conversations.info":
			c := r.Form.Get("channel")
			_, _ = fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"name":"chan-%s"}}`, c, strings.ToLower(c))
		case "conversations.replies", "conversations.history":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[],"has_more":false}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}
}

func (s *icFakeSlack) nonAuthCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		if c != "auth.test" {
			out = append(out, c)
		}
	}
	return out
}

func (s *icFakeSlack) resetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

type icFakeAcker struct{ acks atomic.Int32 }

func (a *icFakeAcker) AckCtx(ctx context.Context, envelopeID string, payload any) error {
	a.acks.Add(1)
	return nil
}

// icMailFixture installs a fake GC_BIN script that records every mail send call
// without ever contacting a real city.
type icMailFixture struct {
	dir string
	bin string
}

func newICMailFixture(t *testing.T) *icMailFixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "gc")
	script := `#!/bin/sh
set -eu
f=$(mktemp "$IC_MAIL_FIXTURE/tmp/call.XXXXXX")
printf '%s\0' "$@" > "$f"
mv "$f" "$IC_MAIL_FIXTURE/calls/$(basename "$f")"
echo '{"ok":true,"id":"msg-test-1","notified":true}'
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IC_MAIL_FIXTURE", dir)
	t.Setenv("GC_BIN", bin)
	t.Setenv("NEVER_SILENT_OPERATOR_CONTEXT", "")
	t.Setenv("NEVER_SILENT_OPERATOR_AGENT", "")
	return &icMailFixture{dir: dir, bin: bin}
}

func (m *icMailFixture) calls(t *testing.T) [][]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.dir, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.dir, "calls", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		raw := strings.TrimSuffix(string(b), "\x00")
		if raw == "" {
			continue
		}
		out = append(out, strings.Split(raw, "\x00"))
	}
	return out
}

func (m *icMailFixture) waitCalls(t *testing.T, want int, timeout time.Duration) [][]string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if got := m.calls(t); len(got) >= want {
			return got
		}
		time.Sleep(15 * time.Millisecond)
	}
	return m.calls(t)
}

type icHarnessOpts struct {
	mode             string
	enterpriseID     string
	coalesceWindow   string
	withCoalescer    bool
	withPeerBot      bool
	withRoomLaunch   bool
	withBusyReaction bool
	withCompanyGW    *companyGateway
	// noArm leaves the check unarmed: the harness then builds the handler
	// the way a caller that never ran startArming would (gp-331c item 6).
	noArm bool
}

type icHarness struct {
	t             *testing.T
	city          string
	cfg           config
	gc            *icFakeGC
	slack         *icFakeSlack
	mail          *icMailFixture
	events        http.HandlerFunc
	runner        *socketModeRunner
	aliasReg      *handleAliasRegistry
	threadReg     *threadSessionRegistry
	roomLaunchReg *roomLaunchMappingRegistry
}

func newICHarness(t *testing.T, opts icHarnessOpts) *icHarness {
	t.Helper()
	mail := newICMailFixture(t)
	slack := &icFakeSlack{authTeam: icOwnTeam}
	slackSrv := httptest.NewServer(slack.handler())
	t.Cleanup(slackSrv.Close)
	prevBase := slackAPIBase
	slackAPIBase = slackSrv.URL
	t.Cleanup(func() { slackAPIBase = prevBase })

	gc := &icFakeGC{}
	gcSrv := httptest.NewServer(gc.handler())
	t.Cleanup(gcSrv.Close)

	city := t.TempDir()
	window := opts.coalesceWindow
	if window == "" {
		window = "0s"
	}
	env := map[string]string{
		"SLACK_WORKSPACE_ID":        icOwnTeam,
		"SLACK_BOT_TOKEN":           icBotToken,
		"SLACK_SIGNING_SECRET":      icSigningSecret,
		"SLACK_APP_TOKEN":           icAppToken,
		"GC_CITY_NAME":              "test-city",
		"GC_CITY_PATH":              city,
		"GC_API_BASE_URL":           gcSrv.URL,
		"SLACK_COALESCE_WINDOW":     window,
		"SLACK_INBOUND_HOLD_NOTICE": "off",
		"INBOUND_FILE_STORE":        filepath.Join(city, "inbound-files"),
	}
	if opts.mode != "" {
		env["SLACK_INSTALL_CHECK"] = opts.mode
	}
	if opts.enterpriseID != "" {
		env["SLACK_ENTERPRISE_ID"] = opts.enterpriseID
	}
	if !opts.withBusyReaction {
		env["BUSY_REACTION"] = ""
	}
	cfg, err := loadConfigFromLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("loadConfigFromLookup: %v", err)
	}
	cfg.dispatchSem = make(chan struct{}, 16)
	cfg.eventDedup = newEventDedupCache(eventDedupTTL)
	cfg.channelClaims = newEventDedupCache(eventDedupTTL)
	cfg.eventWG = &sync.WaitGroup{}
	cfg.draining = &atomic.Bool{}
	cfg.userNames = newUserNameCache()
	cfg.channelNames = newChannelNameCache()
	cfg.deliveredIDs = newDeliveredIDs()
	cfg.threadContextCache = newThreadContextCache()
	cfg.busyMarks = newBusyReactionRegistry()
	cfg.inboundLiveness = newInboundLiveness(cfg, newSlackHistoryClient(cfg.slackBotToken))

	if opts.withPeerBot {
		peerData := fmt.Sprintf(`{"peers":[{"label":"peer","bot_id":%q,"app_id":%q}]}`, icPeerBotID, icPeerAppID)
		if err := os.MkdirAll(filepath.Dir(cfg.peerBotsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.peerBotsPath, []byte(peerData), 0o600); err != nil {
			t.Fatal(err)
		}
		pb, err := newPeerBotsRegistry(cfg.peerBotsPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.peerBots = pb
		cfg.peerContext = newPeerContextBuffer()
		cfg.peerAuthors = newBotInfoResolver(cfg.slackBotToken)
	}

	var aliasReg *handleAliasRegistry
	var threadReg *threadSessionRegistry
	var roomLaunchReg *roomLaunchMappingRegistry
	if opts.withRoomLaunch {
		aliasReg = newTestHandleAliasRegistry(t)
		threadReg, err = newThreadSessionRegistry(cfg.threadSessionsStorePath)
		if err != nil {
			t.Fatal(err)
		}
		roomLaunchReg = newTestRoomLaunchRegistry(t, icOtherTeam, "C0LNCH001", "pool-test")
	}

	if opts.withCoalescer {
		dp, err := newDeliveryPolicyRegistry(cfg.deliveryPolicyPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.deliveryPolicy = dp
		cfg.coalescer = newInboundCoalescer(cfg.coalesceWindow, dp)
		deliverCfg := cfg
		cfg.coalescer.deliver = func(channel string, batch []pendingChannelInbound) error {
			return deliverCoalescedBatch(deliverCfg, channel, batch)
		}
	}

	if opts.withCompanyGW != nil {
		cfg.companyGateway = opts.withCompanyGW
	} else {
		companyDirStore := &companyDirectoryStore{}
		companyBindStore := &companyBindingsStore{}
		receipts, err := NewIngressReceiptStore(cfg.companyIngressDir)
		if err != nil {
			t.Fatal(err)
		}
		cfg.companyGateway = newCompanyGateway(cfg, companyDirStore, companyBindStore, receipts)
	}

	if !opts.noArm {
		// Arm the way main() does, before any handler is built: the events
		// handler itself never calls Slack (gp-331c item 6).
		armCtx, cancelArm := context.WithCancel(context.Background())
		t.Cleanup(cancelArm)
		cfg.installCheck.startArming(armCtx)
	}
	events := handleSlackEvents(cfg, aliasReg, threadReg, roomLaunchReg, nil, nil)
	runner := newSocketModeRunner(cfg, events, nil, cfg.inboundLiveness)
	return &icHarness{
		t: t, city: city, cfg: cfg, gc: gc, slack: slack, mail: mail,
		events: events, runner: runner, aliasReg: aliasReg, threadReg: threadReg, roomLaunchReg: roomLaunchReg,
	}
}

func (h *icHarness) send(transport string, body []byte) (status int, respBody string, acked bool) {
	h.t.Helper()
	switch transport {
	case "http":
		req := signedSlackEventRequest(h.t, icSigningSecret, body)
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		return w.Code, w.Body.String(), true
	case "socket_mode":
		acker := &icFakeAcker{}
		out := h.runner.handleEnvelope(context.Background(), acker, socketmode.Request{
			Type: socketmode.RequestTypeEventsAPI, EnvelopeID: "env-ic-1", Payload: body,
		})
		h.cfg.eventWG.Wait()
		return out.status, "", out.acked && acker.acks.Load() == 1
	default:
		h.t.Fatalf("unknown transport %q", transport)
		return 0, "", false
	}
}

func icRecordFiles(t *testing.T, city string) []string {
	t.Helper()
	dir := filepath.Join(city, ".gc", "slack", "install-check")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	return paths
}

func icReadRecords(t *testing.T, city string) ([]map[string]any, string) {
	t.Helper()
	files := icRecordFiles(t, city)
	var records []map[string]any
	var rawAll strings.Builder
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rawAll.Write(b)
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("invalid jsonl record in %s: %v (%q)", p, err, line)
			}
			records = append(records, m)
		}
	}
	return records, rawAll.String()
}

type icProcess struct {
	cmd      *exec.Cmd
	city     string
	logPath  string
	public   string
	internal string
	done     chan error
}

func startICProcess(t *testing.T, gcURL, slackURL, mailBin string, extraEnv ...string) *icProcess {
	t.Helper()
	city := t.TempDir()
	public := registrationUnusedAddress(t)
	internal := registrationUnusedAddress(t)
	logPath := filepath.Join(city, "adapter.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInstallCheckProcessHelper$")
	cmd.Env = []string{
		"SLACK_INSTALL_CHECK_TEST_PROCESS=1",
		"SLACK_TEST_API_BASE=" + slackURL,
		"SLACK_WORKSPACE_ID=" + icOwnTeam,
		"SLACK_BOT_TOKEN=" + icBotToken,
		"SLACK_SIGNING_SECRET=" + icSigningSecret,
		"GC_CITY_NAME=test-city",
		"GC_CITY_PATH=" + city,
		"GC_API_BASE_URL=" + gcURL,
		"LISTEN_PUBLIC=" + public,
		"LISTEN_INTERNAL=" + internal,
		"REGISTER_ON_START=false",
		"SLACK_SOCKET_MODE=off",
		"SLACK_COALESCE_WINDOW=0s",
		"SLACK_INBOUND_HOLD_NOTICE=off",
		"GC_BIN=" + mailBin,
		"NEVER_SILENT_OPERATOR_CONTEXT=",
		"IDENTITY_STORE_PATH=" + filepath.Join(city, "identities.json"),
		"HANDLE_ALIAS_STORE_PATH=" + filepath.Join(city, "aliases.json"),
		"INBOUND_FILE_STORE=" + filepath.Join(city, "inbound-files"),
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	p := &icProcess{
		cmd: cmd, city: city, logPath: logPath,
		public: "http://" + public, internal: "http://" + internal,
		done: make(chan error, 1),
	}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Error("adapter subprocess did not exit after kill")
		}
	})
	// Wait for /healthz to say "ok": during the start it answers 200 as well,
	// with "starting", and events are refused (gp-wsh60).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(p.public + "/healthz")
		if err == nil {
			health, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.HasPrefix(string(health), "ok\n") {
				return p
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(logPath)
	t.Fatalf("adapter subprocess did not become ready:\n%s", string(b))
	return p
}

func (p *icProcess) healthz(t *testing.T) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(p.public + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func (p *icProcess) postSignedEvent(t *testing.T, body []byte) (int, string) {
	t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := signFor(icSigningSecret, ts, body)
	req, err := http.NewRequest(http.MethodPost, p.public+"/slack/events", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /slack/events: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// ---- Section 8, Test 1: RED at base, one per kind (rows 3, 5, 6, 9-15), shape foreign, enforce armed ----

func TestInstallCheck_1_ForeignRefusedPerKind(t *testing.T) {
	const secretSentinel = "PRIVATE_FOREIGN_SENTINEL_DO_NOT_RECORD"

	type kindCase struct {
		name  string
		opts  icHarnessOpts
		build func(ts string) map[string]any
		extra func(t *testing.T, h *icHarness, transport string, ts string)
	}

	kinds := []kindCase{
		{
			name: "row3_reaction_added",
			opts: icHarnessOpts{mode: "enforce"},
			build: func(ts string) map[string]any {
				return map[string]any{
					"type":     "reaction_added",
					"user":     icOtherWriter,
					"reaction": "thumbsup",
					"item":     map[string]any{"type": "message", "channel": "C0FORN003", "ts": "1797127000.000001"},
					"event_ts": ts,
				}
			},
		},
		{
			name: "row5_peer_bot_message",
			opts: icHarnessOpts{mode: "enforce", withPeerBot: true},
			build: func(ts string) map[string]any {
				ev := icBaseMsg(icShapeForeign, "message", "C0FORN005", "channel", "peer bot "+secretSentinel, ts)
				ev["bot_id"] = icPeerBotID
				ev["app_id"] = icPeerAppID
				ev["subtype"] = "bot_message"
				return ev
			},
		},
		{
			name: "row6_message_deleted_preserves_buffered_own",
			opts: icHarnessOpts{mode: "enforce", withCoalescer: true, coalesceWindow: "200ms"},
			build: func(ts string) map[string]any {
				return map[string]any{
					"type":         "message",
					"subtype":      "message_deleted",
					"channel":      "C0FORN006",
					"channel_type": "channel",
					"deleted_ts":   "1797127006.000001",
					"ts":           ts,
					"event_ts":     ts,
				}
			},
		},
		{
			name: "row9_dm",
			opts: icHarnessOpts{mode: "enforce"},
			build: func(ts string) map[string]any {
				return icBaseMsg(icShapeForeign, "message", "D0FORN009", "im", "dm "+secretSentinel, ts)
			},
		},
		{
			name: "row10_channel_message",
			opts: icHarnessOpts{mode: "enforce", withCoalescer: true, coalesceWindow: "100ms"},
			build: func(ts string) map[string]any {
				return icBaseMsg(icShapeForeign, "message", "C0FORN010", "channel", "chan "+secretSentinel, ts)
			},
		},
		{
			name: "row11_group_dm_mpim",
			opts: icHarnessOpts{mode: "enforce"},
			build: func(ts string) map[string]any {
				return icBaseMsg(icShapeForeign, "message", "G0FORN011", "mpim", "mpim "+secretSentinel, ts)
			},
		},
		{
			name: "row12_app_mention",
			opts: icHarnessOpts{mode: "enforce", withBusyReaction: true},
			build: func(ts string) map[string]any {
				return icBaseMsg(icShapeForeign, "app_mention", "C0FORN012", "channel", "<@"+icBotUser+"> "+secretSentinel, ts)
			},
		},
		{
			name: "row13_file_post",
			opts: icHarnessOpts{mode: "enforce"},
			build: func(ts string) map[string]any {
				ev := icBaseMsg(icShapeForeign, "message", "C0FORN013", "channel", "file "+secretSentinel, ts)
				ev["subtype"] = "file_share"
				ev["files"] = []map[string]any{{
					"id": "F0FORN013", "name": "secret.png", "mimetype": "image/png",
				}}
				return ev
			},
		},
		{
			name: "row14_thread_reply",
			opts: icHarnessOpts{mode: "enforce"},
			build: func(ts string) map[string]any {
				ev := icBaseMsg(icShapeForeign, "message", "C0FORN014", "channel", "reply "+secretSentinel, ts)
				ev["thread_ts"] = "1797127014.000001"
				return ev
			},
		},
		{
			name: "row15_launcher_double_handle",
			opts: icHarnessOpts{mode: "enforce", withRoomLaunch: true},
			build: func(ts string) map[string]any {
				return icBaseMsg(icShapeForeign, "message", "C0LNCH001", "channel", "@@helper "+secretSentinel, ts)
			},
		},
	}

	for _, kc := range kinds {
		for _, transport := range []string{"http", "socket_mode"} {
			t.Run(kc.name+"/"+transport, func(t *testing.T) {
				readLogs, restoreLogs := captureLog(t)
				defer restoreLogs()

				h := newICHarness(t, kc.opts)
				// For row 6, buffer a real OWN message first so we prove the foreign
				// message_deleted never marks the buffered copy deleted.
				if kc.name == "row6_message_deleted_preserves_buffered_own" {
					ownEv := icBaseMsg(icShapeOwn, "message", "C0FORN006", "channel", "own intact message", "1797127006.000001")
					ownBody := icMarshalEnvelope(t, icShapeOwn, ownEv, "EvOwnBuf006")
					status, _, acked := h.send(transport, ownBody)
					if status != http.StatusOK || !acked {
						t.Fatalf("own pre-buffer send failed: status=%d acked=%v", status, acked)
					}
					h.slack.resetCalls()
				}

				ts := "1797127100.000001"
				body := icMarshalEnvelope(t, icShapeForeign, kc.build(ts), "EvForeign_"+kc.name+"_"+transport)
				sum := sha256.Sum256(body)
				wantSHA := hex.EncodeToString(sum[:])

				status, respBody, acked := h.send(transport, body)
				if status != http.StatusOK || respBody != "" || !acked {
					t.Fatalf("refused response = (%d, %q, acked=%v), want (200, \"\", acked=true)", status, respBody, acked)
				}

				// If coalescer is enabled, flush so any wrongly-buffered foreign item would post.
				if h.cfg.coalescer != nil {
					h.cfg.coalescer.flushAll()
				}
				msgs, reqs := h.gc.snapshot()
				if kc.name == "row6_message_deleted_preserves_buffered_own" {
					if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "own intact message") || strings.Contains(msgs[0].Text, "deleted") {
						t.Fatalf("row6 buffered own message corrupted: msgs=%+v", msgs)
					}
				} else {
					if len(msgs) != 0 {
						t.Fatalf("gc inbound posts = %d, want 0 (msgs=%+v)", len(msgs), msgs)
					}
					if len(reqs) != 0 {
						t.Fatalf("gc requests = %v, want none (no session spawn or inbound)", reqs)
					}
				}

				if slackCalls := h.slack.nonAuthCalls(); len(slackCalls) != 0 {
					t.Fatalf("non-auth Slack API calls = %v, want 0", slackCalls)
				}

				// Verify fields-only record on disk with 0600 in 0700 dir and no text.
				dir := filepath.Join(h.city, ".gc", "slack", "install-check")
				di, err := os.Stat(dir)
				if err != nil {
					t.Fatalf("install-check dir missing: %v", err)
				}
				if di.Mode().Perm() != 0o700 {
					t.Errorf("install-check dir perm = %#o, want 0700", di.Mode().Perm())
				}
				files := icRecordFiles(t, h.city)
				if len(files) != 1 {
					t.Fatalf("install-check record files = %v, want 1", files)
				}
				fi, err := os.Stat(files[0])
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != 0o600 {
					t.Errorf("install-check record file perm = %#o, want 0600", fi.Mode().Perm())
				}
				records, rawRec := icReadRecords(t, h.city)
				if len(records) != 1 {
					t.Fatalf("record count = %d, want 1", len(records))
				}
				if records[0]["verdict"] != "FOREIGN" {
					t.Errorf("record verdict = %v, want FOREIGN", records[0]["verdict"])
				}
				if records[0]["payload_sha256"] != wantSHA {
					t.Errorf("record payload_sha256 = %v, want %s", records[0]["payload_sha256"], wantSHA)
				}
				if strings.Contains(rawRec, secretSentinel) {
					t.Errorf("record leaked message text sentinel: %s", rawRec)
				}
				logs := readLogs()
				if !strings.Contains(logs, "slack install check: REFUSED") {
					t.Errorf("logs missing REFUSED line:\n%s", logs)
				}
				if strings.Contains(logs, secretSentinel) {
					t.Errorf("logs leaked message text sentinel:\n%s", logs)
				}

				// The refused event took no event-id claim at all, in flight or
				// committed (gp-331c 5b: an unconcluded claim is never
				// committed, so committed() could not see one).
				if _, tracked := h.cfg.eventDedup.await("EvForeign_" + kc.name + "_" + transport); tracked {
					t.Errorf("refused event took an event-id dedup claim")
				}
				// Verify FOREIGN raised 1 operator mail without leaking message text.
				mailCalls := h.mail.waitCalls(t, 1, 2*time.Second)
				if len(mailCalls) != 1 {
					t.Fatalf("foreign operator mail calls = %d, want 1", len(mailCalls))
				}
				joinedMail := strings.Join(mailCalls[0], " ")
				wantForeignPhrase := fmt.Sprintf("this app is installed in workspace %s, which this adapter does not serve", icOtherTeam)
				if !strings.Contains(joinedMail, wantForeignPhrase) {
					t.Errorf("foreign operator mail missing %q:\n%s", wantForeignPhrase, joinedMail)
				}
				if strings.Contains(joinedMail, secretSentinel) {
					t.Errorf("foreign operator mail leaked message text:\n%s", joinedMail)
				}
			})
		}
	}

	// Pin the /healthz counter increment on a real process refusal.
	t.Run("healthz_refused_counter", func(t *testing.T) {
		mail := newICMailFixture(t)
		slack := &icFakeSlack{authTeam: icOwnTeam}
		slackSrv := httptest.NewServer(slack.handler())
		defer slackSrv.Close()
		gc := &icFakeGC{}
		gcSrv := httptest.NewServer(gc.handler())
		defer gcSrv.Close()

		proc := startICProcess(t, gcSrv.URL, slackSrv.URL, mail.bin, "SLACK_INSTALL_CHECK=enforce")
		body := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0CNT001", "channel", secretSentinel, "1797127200.000001"), "EvCntRefuse1")
		code, respBody := proc.postSignedEvent(t, body)
		if code != http.StatusOK || respBody != "" {
			t.Fatalf("refused HTTP response = (%d, %q), want (200, \"\")", code, respBody)
		}
		_, _, hz := proc.healthz(t)
		if !strings.Contains(hz, "install_check=enforce") || !strings.Contains(hz, "install_check_refused_total=1") {
			t.Fatalf("/healthz = %q, want install_check=enforce and install_check_refused_total=1", hz)
		}
	})
}

// ---- Section 8, Test 2: RED at base, foreign-under-own-envelope (channel + DM) ----

func TestInstallCheck_2_ForeignUnderOwnEnvelopeRefused(t *testing.T) {
	const sentinel = "FOREIGN_UNDER_OWN_ENVELOPE_TEXT"
	cases := []struct {
		name, channel, chType string
	}{
		{"channel", "C0FUE001", "channel"},
		{"dm", "D0FUE002", "im"},
	}
	for _, tc := range cases {
		for _, transport := range []string{"http", "socket_mode"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				h := newICHarness(t, icHarnessOpts{mode: "enforce"})
				ev := icBaseMsg(icShapeForeignUnderOwnEnvelope, "message", tc.channel, tc.chType, sentinel, "1797127300.000001")
				body := icMarshalEnvelope(t, icShapeForeignUnderOwnEnvelope, ev, "EvFUE_"+tc.name+"_"+transport)
				status, respBody, acked := h.send(transport, body)
				if status != http.StatusOK || respBody != "" || !acked {
					t.Fatalf("status=%d body=%q acked=%v, want 200 empty acked", status, respBody, acked)
				}
				msgs, _ := h.gc.snapshot()
				if len(msgs) != 0 {
					t.Fatalf("gc posts = %d, want 0 (check must read authorizations[0].team_id, not envelope team_id)", len(msgs))
				}
				if calls := h.slack.nonAuthCalls(); len(calls) != 0 {
					t.Fatalf("non-auth Slack calls = %v, want 0", calls)
				}
				records, raw := icReadRecords(t, h.city)
				if len(records) != 1 || records[0]["verdict"] != "FOREIGN" || records[0]["auth_team"] != icOtherTeam || records[0]["team_id"] != icOwnTeam {
					t.Fatalf("records = %+v, want 1 FOREIGN with auth_team=%s team_id=%s", records, icOtherTeam, icOwnTeam)
				}
				if strings.Contains(raw, sentinel) {
					t.Fatalf("record leaked text: %s", raw)
				}
			})
		}
	}
}

// ---- Section 8, Test 3: RED at base, no-auth-other and no-team (channel, group, reaction) + operator mail once ----

func TestInstallCheck_3_UnprovenRefusedAndOperatorMailedOnce(t *testing.T) {
	const sentinel = "UNPROVEN_SECRET_BODY"
	shapes := []icShape{
		icShapeNoAuthOther,
		icShapeNoTeam,
		{name: "null-auth-team-other", envTeam: icOtherTeam, authPresent: true, authTeamNull: true, writer: icOtherWriter},
	}
	kinds := []struct {
		name    string
		channel string
		build   func(s icShape, ts string) map[string]any
	}{
		{"channel", "C0UNP001", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "message", "C0UNP001", "channel", sentinel, ts)
		}},
		{"group_mpim", "G0UNP002", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "message", "G0UNP002", "mpim", sentinel, ts)
		}},
		{"reaction", "C0UNP003", func(s icShape, ts string) map[string]any {
			return map[string]any{
				"type": "reaction_added", "user": icOtherWriter, "reaction": "eyes",
				"item": map[string]any{"type": "message", "channel": "C0UNP003", "ts": "1797127400.000001"}, "event_ts": ts,
			}
		}},
	}
	for _, s := range shapes {
		for _, k := range kinds {
			for _, transport := range []string{"http", "socket_mode"} {
				t.Run(s.name+"/"+k.name+"/"+transport, func(t *testing.T) {
					h := newICHarness(t, icHarnessOpts{mode: "enforce"})
					ts1 := "1797127401.000001"
					ts2 := "1797127402.000002"
					body1 := icMarshalEnvelope(t, s, k.build(s, ts1), "EvUnp1_"+s.name+"_"+k.name+"_"+transport)
					body2 := icMarshalEnvelope(t, s, k.build(s, ts2), "EvUnp2_"+s.name+"_"+k.name+"_"+transport)

					st1, rb1, ack1 := h.send(transport, body1)
					st2, rb2, ack2 := h.send(transport, body2)
					if st1 != http.StatusOK || rb1 != "" || !ack1 || st2 != http.StatusOK || rb2 != "" || !ack2 {
						t.Fatalf("responses = (%d,%q,%v) (%d,%q,%v), want 200 empty acked", st1, rb1, ack1, st2, rb2, ack2)
					}
					msgs, _ := h.gc.snapshot()
					if len(msgs) != 0 {
						t.Fatalf("gc posts = %d, want 0", len(msgs))
					}
					if calls := h.slack.nonAuthCalls(); len(calls) != 0 {
						t.Fatalf("non-auth Slack calls = %v, want 0", calls)
					}
					records, raw := icReadRecords(t, h.city)
					if len(records) != 2 || records[0]["verdict"] != "UNPROVEN" || records[1]["verdict"] != "UNPROVEN" {
						t.Fatalf("records = %+v, want 2 UNPROVEN", records)
					}
					if strings.Contains(raw, sentinel) {
						t.Fatalf("record leaked text: %s", raw)
					}
					// Operator mail asked for ONCE for this channel within the hour.
					mailCalls := h.mail.waitCalls(t, 1, 3*time.Second)
					time.Sleep(80 * time.Millisecond) // allow any wrongful second send to land
					mailCalls = h.mail.calls(t)
					if len(mailCalls) != 1 {
						t.Fatalf("operator mail calls = %d, want 1 (calls=%v)", len(mailCalls), mailCalls)
					}
					joined := strings.Join(mailCalls[0], " ")
					wantTS := ts1
					if k.name == "reaction" {
						wantTS = "1797127400.000001"
					}
					wantPhrase := fmt.Sprintf("read channel %s at ts %s in Slack by hand", k.channel, wantTS)
					if !strings.Contains(joined, wantPhrase) {
						t.Errorf("operator mail missing %q:\n%s", wantPhrase, joined)
					}
					if strings.Contains(joined, sentinel) {
						t.Errorf("operator mail leaked message text:\n%s", joined)
					}
				})
			}
		}
	}
}

// ---- Section 8, Test 4: MUST STAY GREEN (never red) — 12 A.2 rows + DM, file post, reaction in observe & enforce ----

func TestInstallCheck_4_SlackConnectDeliveredBothModes(t *testing.T) {
	shapes := []icShape{icShapeOwn, icShapeConnectOutside, icShapeConnectOurs}
	type kindDef struct {
		name    string
		channel string
		build   func(s icShape, ts string) map[string]any
	}
	kinds := []kindDef{
		{"channel-message", "C0SC0001", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "message", "C0SC0001", "channel", "connect chan "+s.name, ts)
		}},
		{"app-mention", "C0SC0002", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "app_mention", "C0SC0002", "", "<@"+icBotUser+"> connect mention "+s.name, ts)
		}},
		{"thread-reply", "C0SC0003", func(s icShape, ts string) map[string]any {
			ev := icBaseMsg(s, "message", "C0SC0003", "channel", "connect reply "+s.name, ts)
			ev["thread_ts"] = "1797127000.000100"
			return ev
		}},
		{"group-dm", "G0SC0004", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "message", "G0SC0004", "mpim", "connect mpim "+s.name, ts)
		}},
		{"dm", "D0SC0005", func(s icShape, ts string) map[string]any {
			return icBaseMsg(s, "message", "D0SC0005", "im", "connect dm "+s.name, ts)
		}},
		{"file-post", "C0SC0006", func(s icShape, ts string) map[string]any {
			ev := icBaseMsg(s, "message", "C0SC0006", "channel", "connect file "+s.name, ts)
			ev["subtype"] = "file_share"
			ev["files"] = []map[string]any{{"id": "F0SC01", "name": "doc.txt", "mimetype": "text/plain"}}
			return ev
		}},
		{"reaction", "C0SC0007", func(s icShape, ts string) map[string]any {
			return map[string]any{
				"type": "reaction_added", "user": s.writer, "reaction": "thumbsup",
				"item": map[string]any{"type": "message", "channel": "C0SC0007", "ts": "1797127000.000200"}, "event_ts": ts,
			}
		}},
	}

	for _, mode := range []string{"observe", "enforce"} {
		for _, transport := range []string{"http", "socket_mode"} {
			t.Run(mode+"/"+transport, func(t *testing.T) {
				h := newICHarness(t, icHarnessOpts{mode: mode})
				n := 0
				for _, k := range kinds {
					for _, s := range shapes {
						n++
						h.gc.reset()
						ts := fmt.Sprintf("17971275%02d.000%03d", n, n)
						body := icMarshalEnvelope(t, s, k.build(s, ts), fmt.Sprintf("EvSC_%s_%s_%d", mode, transport, n))
						status, _, acked := h.send(transport, body)
						if status != http.StatusOK || !acked {
							t.Fatalf("%s/%s: status=%d acked=%v, want 200 acked", k.name, s.name, status, acked)
						}
						msgs, _ := h.gc.snapshot()
						if len(msgs) != 1 {
							t.Fatalf("%s/%s (%s/%s): delivered=%d, want 1", k.name, s.name, mode, transport, len(msgs))
						}
						if msgs[0].Conversation.AccountID != icOwnTeam || msgs[0].Conversation.ConversationID != k.channel {
							t.Errorf("%s/%s: conv=%+v, want account=%s chan=%s", k.name, s.name, msgs[0].Conversation, icOwnTeam, k.channel)
						}
					}
				}
				if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
					t.Fatalf("Slack Connect / own events wrote %d install-check records, want 0", len(recs))
				}
				if mailCalls := h.mail.calls(t); len(mailCalls) != 0 {
					t.Fatalf("Slack Connect / own events triggered %d operator mails, want 0", len(mailCalls))
				}
			})
		}
	}
}

// ---- Section 8, Test 6: Observe changes nothing (+ WOULD REFUSE log & /healthz counters) ----

func TestInstallCheck_6_ObserveChangesNothing(t *testing.T) {
	allShapes := []icShape{
		icShapeOwn, icShapeConnectOutside, icShapeConnectOurs,
		icShapeForeign, icShapeForeignUnderOwnEnvelope,
		icShapeNoAuthOwn, icShapeNoAuthOther, icShapeNoTeam, icShapeGridSibling,
	}
	for _, transport := range []string{"http", "socket_mode"} {
		t.Run("all_shapes_delivered/"+transport, func(t *testing.T) {
			h := newICHarness(t, icHarnessOpts{mode: "observe"})
			for i, s := range allShapes {
				h.gc.reset()
				ts := fmt.Sprintf("17971276%02d.000001", i+1)
				msgText := "observe body " + s.name
				ev := icBaseMsg(s, "message", "C0OBS001", "channel", msgText, ts)
				body := icMarshalEnvelope(t, s, ev, fmt.Sprintf("EvObs_%s_%d", transport, i+1))
				status, _, acked := h.send(transport, body)
				if status != http.StatusOK || !acked {
					t.Fatalf("%s: status=%d acked=%v, want 200 acked", s.name, status, acked)
				}
				msgs, _ := h.gc.snapshot()
				if len(msgs) != 1 {
					t.Fatalf("observe %s/%s: deliveries=%d, want 1", transport, s.name, len(msgs))
				}
				if msgs[0].Conversation.AccountID != icOwnTeam || msgs[0].Conversation.ConversationID != "C0OBS001" || !strings.Contains(msgs[0].Text, msgText) {
					t.Errorf("observe %s/%s: unexpected delivered msg %+v", transport, s.name, msgs[0])
				}
			}
			// Observe writes NO record files and sends NO operator mail.
			if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
				t.Fatalf("observe wrote %d record(s), want 0", len(recs))
			}
			if calls := h.mail.calls(t); len(calls) != 0 {
				t.Fatalf("observe sent %d operator mail(s), want 0", len(calls))
			}
		})
	}

	// RED at base: observe logs WOULD REFUSE and updates /healthz counters.
	t.Run("observe_logs_and_healthz_counters", func(t *testing.T) {
		mail := newICMailFixture(t)
		slack := &icFakeSlack{authTeam: icOwnTeam}
		slackSrv := httptest.NewServer(slack.handler())
		defer slackSrv.Close()
		gc := &icFakeGC{}
		gcSrv := httptest.NewServer(gc.handler())
		defer gcSrv.Close()

		// Default mode (SLACK_INSTALL_CHECK unset) MUST be observe.
		proc := startICProcess(t, gcSrv.URL, slackSrv.URL, mail.bin)

		// 1. Foreign -> WOULD REFUSE (delivered, counted).
		foreignBody := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0OBS002", "channel", "obs-foreign-secret", "1797127650.000001"), "EvObsHz1")
		code, _ := proc.postSignedEvent(t, foreignBody)
		if code != http.StatusOK {
			t.Fatalf("status=%d, want 200", code)
		}
		// 2. no-auth-own -> OWN-BY-ENVELOPE (delivered, counted).
		noAuthOwnBody := icMarshalEnvelope(t, icShapeNoAuthOwn, icBaseMsg(icShapeNoAuthOwn, "message", "C0OBS002", "channel", "obs-own-fallback", "1797127651.000001"), "EvObsHz2")
		code, _ = proc.postSignedEvent(t, noAuthOwnBody)
		if code != http.StatusOK {
			t.Fatalf("status=%d, want 200", code)
		}
		// 3. connect-outside -> OWN via authorization (delivered, logged).
		connBody := icMarshalEnvelope(t, icShapeConnectOutside, icBaseMsg(icShapeConnectOutside, "message", "C0OBS002", "channel", "obs-connect-secret", "1797127652.000001"), "EvObsHz3")
		code, _ = proc.postSignedEvent(t, connBody)
		if code != http.StatusOK {
			t.Fatalf("status=%d, want 200", code)
		}

		// Wait for all 3 deliveries to land in gc.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if msgs, _ := gc.snapshot(); len(msgs) >= 3 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if msgs, _ := gc.snapshot(); len(msgs) != 3 {
			t.Fatalf("observe delivered %d/3 events", len(msgs))
		}

		_, hdr, hz := proc.healthz(t)
		if hdr.Get("X-GC-Health") != "" {
			t.Errorf("observe mode should not be degraded, got X-GC-Health=%q", hdr.Get("X-GC-Health"))
		}
		for _, want := range []string{
			"install_check=observe",
			"install_check_refused_total=0",
			"install_check_would_refuse_total=1",
			"install_check_own_by_envelope_total=1",
		} {
			if !strings.Contains(hz, want) {
				t.Errorf("/healthz missing %q:\n%s", want, hz)
			}
		}
		logBytes, _ := os.ReadFile(proc.logPath)
		logStr := string(logBytes)
		if !strings.Contains(logStr, "slack install check: WOULD REFUSE") {
			t.Errorf("adapter log missing WOULD REFUSE line:\n%s", logStr)
		}
		if !strings.Contains(logStr, "slack install check: OWN via authorization") {
			t.Errorf("adapter log missing OWN via authorization line:\n%s", logStr)
		}
		if strings.Contains(logStr, "obs-foreign-secret") || strings.Contains(logStr, "obs-connect-secret") {
			t.Errorf("adapter log leaked message text:\n%s", logStr)
		}
	})
}

// ---- Section 8, Test 7: RED at base, Arming (wrong team, fail+retry, answers W) ----

func TestInstallCheck_7_Arming(t *testing.T) {
	t.Run("wrong_team_not_armed_delivers_all", func(t *testing.T) {
		mail := newICMailFixture(t)
		slack := &icFakeSlack{authTeam: icWrongTeam}
		slackSrv := httptest.NewServer(slack.handler())
		defer slackSrv.Close()
		gc := &icFakeGC{}
		gcSrv := httptest.NewServer(gc.handler())
		defer gcSrv.Close()

		proc := startICProcess(t, gcSrv.URL, slackSrv.URL, mail.bin, "SLACK_INSTALL_CHECK=enforce")
		_, hdr, hz := proc.healthz(t)
		if !strings.Contains(hz, "install_check=not-armed") {
			t.Fatalf("/healthz = %q, want install_check=not-armed", hz)
		}
		if hdr.Get("X-GC-Health") != "degraded" || !strings.Contains(hdr.Get("X-GC-Health-Reason"), "install_check") {
			t.Fatalf("health headers = %v, want X-GC-Health=degraded with install_check reason", hdr)
		}

		// Foreign event MUST be delivered (observe fallback) when not armed.
		body := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0ARM001", "channel", "not armed delivers", "1797127700.000001"), "EvArmWrong1")
		code, _ := proc.postSignedEvent(t, body)
		if code != http.StatusOK {
			t.Fatalf("status=%d, want 200", code)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if msgs, _ := gc.snapshot(); len(msgs) >= 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if msgs, _ := gc.snapshot(); len(msgs) != 1 {
			t.Fatalf("not-armed deliveries = %d, want 1", len(msgs))
		}
		_, _, hz2 := proc.healthz(t)
		if !strings.Contains(hz2, "install_check_refused_total=0") || !strings.Contains(hz2, "install_check_would_refuse_total=1") {
			t.Errorf("/healthz after not-armed foreign = %q, want refused=0 would_refuse=1", hz2)
		}
	})

	t.Run("auth_test_fails_then_retries_and_arms", func(t *testing.T) {
		mail := newICMailFixture(t)
		slack := &icFakeSlack{authTeam: icOwnTeam, authFailLeft: 2}
		slackSrv := httptest.NewServer(slack.handler())
		defer slackSrv.Close()
		gc := &icFakeGC{}
		gcSrv := httptest.NewServer(gc.handler())
		defer gcSrv.Close()

		proc := startICProcess(t, gcSrv.URL, slackSrv.URL, mail.bin,
			"SLACK_INSTALL_CHECK=enforce",
			"SLACK_INSTALL_CHECK_ARM_RETRY=50ms",
		)

		// Wait until retry succeeds and /healthz flips from not-armed to enforce.
		deadline := time.Now().Add(5 * time.Second)
		armed := false
		var lastHZ string
		var lastHdr http.Header
		for time.Now().Before(deadline) {
			_, lastHdr, lastHZ = proc.healthz(t)
			if strings.Contains(lastHZ, "install_check=enforce") && lastHdr.Get("X-GC-Health") == "" {
				armed = true
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !armed {
			t.Fatalf("did not arm after retry; last healthz=%q headers=%v", lastHZ, lastHdr)
		}
		slack.mu.Lock()
		calls := slack.authCalls
		slack.mu.Unlock()
		if calls < 3 {
			t.Fatalf("auth.test calls = %d, want >= 3 (2 failures + 1 success)", calls)
		}

		// Once armed, foreign event is refused.
		body := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0ARM002", "channel", "after retry", "1797127702.000001"), "EvArmRetry1")
		code, respBody := proc.postSignedEvent(t, body)
		if code != http.StatusOK || respBody != "" {
			t.Fatalf("post-arm refusal = (%d, %q), want (200, \"\")", code, respBody)
		}
		time.Sleep(100 * time.Millisecond)
		if msgs, _ := gc.snapshot(); len(msgs) != 0 {
			t.Fatalf("post-arm foreign deliveries = %d, want 0", len(msgs))
		}
		_, _, hzAfter := proc.healthz(t)
		if !strings.Contains(hzAfter, "install_check_refused_total=1") {
			t.Errorf("/healthz = %q, want install_check_refused_total=1", hzAfter)
		}
	})

	t.Run("auth_test_answers_W_arms_immediately", func(t *testing.T) {
		mail := newICMailFixture(t)
		slack := &icFakeSlack{authTeam: icOwnTeam}
		slackSrv := httptest.NewServer(slack.handler())
		defer slackSrv.Close()
		gc := &icFakeGC{}
		gcSrv := httptest.NewServer(gc.handler())
		defer gcSrv.Close()

		proc := startICProcess(t, gcSrv.URL, slackSrv.URL, mail.bin, "SLACK_INSTALL_CHECK=enforce")
		_, hdr, hz := proc.healthz(t)
		if !strings.Contains(hz, "install_check=enforce") {
			t.Fatalf("/healthz = %q, want install_check=enforce", hz)
		}
		if hdr.Get("X-GC-Health") != "" {
			t.Fatalf("armed process should not be degraded, got headers=%v", hdr)
		}
	})
}

// ---- Section 8, Test 8: Position (unsigned 401, company room & agent DM untouched, backfill replay, refused->own same event_id) ----

func TestInstallCheck_8_Position(t *testing.T) {
	t.Run("unsigned_foreign_401_no_record", func(t *testing.T) {
		h := newICHarness(t, icHarnessOpts{mode: "enforce"})
		readLogs, restoreLogs := captureLog(t)
		defer restoreLogs()

		body := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0POS001", "channel", "unsigned secret", "1797127800.000001"), "EvPosUnsigned1")
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unsigned status = %d, want 401", w.Code)
		}
		if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
			t.Fatalf("unsigned request wrote %d records, want 0", len(recs))
		}
		if strings.Contains(readLogs(), "slack install check:") {
			t.Fatalf("unsigned request logged install check line:\n%s", readLogs())
		}
	})

	t.Run("company_room_foreign_owned_by_gateway_unchanged", func(t *testing.T) {
		gc := newFakeGC(t)
		df := baseDirectoryFile() // Room channel C0AAAAAAA under team T0AAAAAAA (!= icOwnTeam)
		bf := baseBindingsFile()
		ch := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
		setFixedClock(ch)
		ch.openBarrier()

		h := newICHarness(t, icHarnessOpts{mode: "enforce", withCompanyGW: ch.gw})
		ev := map[string]any{
			"type": "message", "channel": testChannelID, "channel_type": "channel",
			"user": "U0HUMAN01", "text": "<@" + botOllie + "> company room check",
			"ts": "1797127801.000001", "event_ts": "1797127801.000001",
		}
		// Foreign team relative to icOwnTeam (T0OWN0001), owned by company room directory (T0AAAAAAA).
		s := icShape{name: "company-foreign", envTeam: testTeamID, authPresent: true, authTeam: testTeamID, writer: "U0HUMAN01"}
		body := icMarshalEnvelope(t, s, ev, "EvPosCompRoom1")
		status, _, acked := h.send("http", body)
		ch.wait()
		if status != http.StatusOK || !acked {
			t.Fatalf("company room status = %d, want 200", status)
		}
		r, err := ch.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1797127801.000001"})
		if err != nil || r == nil {
			t.Fatalf("company room receipt missing: r=%v err=%v", r, err)
		}
		if msgs, _ := h.gc.snapshot(); len(msgs) != 0 {
			t.Fatalf("legacy gc received %d posts for company room, want 0", len(msgs))
		}
		if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
			t.Fatalf("company room wrote %d install-check records, want 0", len(recs))
		}
	})

	t.Run("registered_agent_app_dm_foreign_owned_by_gateway_unchanged", func(t *testing.T) {
		ch, _, _ := setupDM(t) // agent app ollieAppID registered for testTeamID (T0AAAAAAA != icOwnTeam)
		h := newICHarness(t, icHarnessOpts{mode: "enforce", withCompanyGW: ch.gw})

		ev := map[string]any{
			"type": "message", "channel": testDMChannel, "channel_type": "im",
			"user": "U0HUMAN01", "text": "hello agent dm",
			"ts": "1797127802.000001", "event_ts": "1797127802.000001",
		}
		env := map[string]any{
			"type":       "event_callback",
			"team_id":    testTeamID,
			"api_app_id": ollieAppID,
			"event_id":   "EvPosAgentDM1",
			"event":      ev,
			"authorizations": []map[string]any{{
				"team_id": testTeamID, "user_id": botOllie, "is_bot": true,
			}},
		}
		body, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		// Signed with ollie's registered agent secret (rule 3).
		ollieRec, ok := ch.gw.agentApps.Snapshot().Get(ollieAppID)
		if !ok {
			t.Fatal("missing ollie agent app record")
		}
		req := signedSlackEventRequest(t, ollieRec.SigningSecret, body)
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		ch.wait()
		if w.Code != http.StatusOK {
			t.Fatalf("agent DM status = %d, want 200", w.Code)
		}
		r := getReceipt(t, ch, "1797127802.000001")
		if r == nil {
			t.Fatalf("agent DM receipt missing")
		}
		if msgs, _ := h.gc.snapshot(); len(msgs) != 0 {
			t.Fatalf("legacy gc received %d posts for agent DM, want 0", len(msgs))
		}
		if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
			t.Fatalf("agent DM wrote %d install-check records, want 0", len(recs))
		}
	})

	t.Run("backfill_replay_no_auth_team_delivered_under_enforce", func(t *testing.T) {
		h := newICHarness(t, icHarnessOpts{mode: "enforce"})
		ev := icBaseMsg(icShapeForeign, "message", "C0POS004", "channel", "backfilled slack connect msg", "1797127804.000001")
		// Backfill synthesizes an authorization with user_id only (no team_id),
		// and a channel's recorded team_id may be the other org's.
		env := map[string]any{
			"type":     "event_callback",
			"team_id":  icOtherTeam,
			"event_id": "backfill:C0POS004:1797127804.000001",
			"event":    ev,
			"authorizations": []map[string]any{{
				"user_id": icBotUser, "is_bot": true,
			}},
		}
		body, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
		req = req.WithContext(withTrustedTransport(req.Context(), "backfill"))
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("backfill replay status = %d, want 200", w.Code)
		}
		msgs, _ := h.gc.snapshot()
		if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "backfilled slack connect msg") {
			t.Fatalf("backfill replay deliveries = %+v, want 1", msgs)
		}
		if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
			t.Fatalf("backfill replay wrote %d install-check records, want 0", len(recs))
		}
	})

	// RED at base: refused foreign event must NOT claim event_id, so a following own event with the same event_id delivers.
	t.Run("refused_then_own_same_event_id_delivers_own", func(t *testing.T) {
		for _, transport := range []string{"http", "socket_mode"} {
			t.Run(transport, func(t *testing.T) {
				h := newICHarness(t, icHarnessOpts{mode: "enforce"})
				sharedEventID := "EvSharedID_" + transport

				foreignBody := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0POS005", "channel", "foreign attempt", "1797127805.000001"), sharedEventID)
				st1, _, ack1 := h.send(transport, foreignBody)
				if st1 != http.StatusOK || !ack1 {
					t.Fatalf("foreign status=%d acked=%v, want 200 acked", st1, ack1)
				}
				if msgs, _ := h.gc.snapshot(); len(msgs) != 0 {
					t.Fatalf("foreign event delivered %d posts, want 0", len(msgs))
				}
				// gp-331c 5b: name the fault on its own line, before the own
				// copy can park on a claim the refusal never concludes.
				if _, tracked := h.cfg.eventDedup.await(sharedEventID); tracked {
					t.Fatalf("the refused event left an event-id claim on %q", sharedEventID)
				}

				ownBody := icMarshalEnvelope(t, icShapeOwn, icBaseMsg(icShapeOwn, "message", "C0POS005", "channel", "own legitimate copy", "1797127805.000002"), sharedEventID)
				type sendResult struct {
					status int
					acked  bool
				}
				done := make(chan sendResult, 1)
				go func() {
					st, _, ack := h.send(transport, ownBody)
					done <- sendResult{st, ack}
				}()
				var res sendResult
				select {
				case res = <-done:
				case <-time.After(30 * time.Second):
					t.Fatalf("the own event with the refused event's id did not finish in 30s: it waits on a claim the refusal took")
				}
				if res.status != http.StatusOK || !res.acked {
					t.Fatalf("own status=%d acked=%v, want 200 acked", res.status, res.acked)
				}
				msgs, _ := h.gc.snapshot()
				if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "own legitimate copy") {
					t.Fatalf("after refused foreign, own event with same event_id got %+v, want 1 own delivery", msgs)
				}
			})
		}
	})
}

// ---- Section 8, Test 9: RED at base, Grid (SLACK_ENTERPRISE_ID) ----

func TestInstallCheck_9_GridEnterpriseID(t *testing.T) {
	cases := []struct {
		name         string
		enterpriseID string
		shape        icShape
		wantPosts    int
	}{
		{
			name:         "grid_sibling_without_enterprise_id_refused",
			enterpriseID: "",
			shape:        icShapeGridSibling,
			wantPosts:    0,
		},
		{
			name:         "grid_sibling_with_enterprise_id_delivered",
			enterpriseID: icOwnOrg,
			shape:        icShapeGridSibling,
			wantPosts:    1,
		},
		{
			name:         "org_install_empty_team_with_enterprise_id_delivered",
			enterpriseID: icOwnOrg,
			shape: icShape{
				name: "org-empty-team", envTeam: icSiblingTeam, authPresent: true,
				authTeam: "", authEnterprise: icOwnOrg, enterpriseInstall: true, writer: icOtherWriter,
			},
			wantPosts: 1,
		},
		{
			name:         "org_install_another_org_refused",
			enterpriseID: icOwnOrg,
			shape: icShape{
				name: "other-org", envTeam: icOwnTeam, authPresent: true,
				authTeam: "", authEnterprise: icOtherOrg, enterpriseInstall: true, writer: icOtherWriter,
			},
			wantPosts: 0,
		},
		{
			// gp-331c D2: SLACK_ENTERPRISE_ID admits every installation
			// inside its org, a workspace-level one on a sibling too.
			name:         "workspace_install_on_sibling_with_enterprise_id_delivered",
			enterpriseID: icOwnOrg,
			shape: icShape{
				name: "grid-sibling-workspace", envTeam: icSiblingTeam, authPresent: true,
				authTeam: icSiblingTeam, authEnterprise: icOwnOrg, enterpriseInstall: false,
				eventTeam: icSiblingTeam, writer: icOtherWriter,
			},
			wantPosts: 1,
		},
		{
			name:         "workspace_install_on_sibling_without_enterprise_id_refused",
			enterpriseID: "",
			shape: icShape{
				name: "grid-sibling-workspace", envTeam: icSiblingTeam, authPresent: true,
				authTeam: icSiblingTeam, authEnterprise: icOwnOrg, enterpriseInstall: false,
				eventTeam: icSiblingTeam, writer: icOtherWriter,
			},
			wantPosts: 0,
		},
		{
			// gp-331c D1: an org install naming an org and no team is another
			// installation unless SLACK_ENTERPRISE_ID names that org, even
			// when the envelope's team is this workspace.
			name:         "org_install_no_team_own_envelope_without_enterprise_id_refused",
			enterpriseID: "",
			shape: icShape{
				name: "org-no-team-own-envelope", envTeam: icOwnTeam, authPresent: true,
				authTeam: "", authEnterprise: icOwnOrg, enterpriseInstall: true, writer: icOtherWriter,
			},
			wantPosts: 0,
		},
		{
			name:         "single_workspace_grid_own_without_enterprise_id_delivered",
			enterpriseID: "",
			shape: icShape{
				name: "grid-own-single", envTeam: icSiblingTeam, authPresent: true,
				authTeam: icOwnTeam, authEnterprise: icOwnOrg, enterpriseInstall: false, writer: icOtherWriter,
			},
			wantPosts: 1,
		},
	}

	for _, tc := range cases {
		for _, transport := range []string{"http", "socket_mode"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				h := newICHarness(t, icHarnessOpts{mode: "enforce", enterpriseID: tc.enterpriseID})
				ev := icBaseMsg(tc.shape, "message", "C0GRID01", "channel", "grid "+tc.name, "1797127900.000001")
				body := icMarshalEnvelope(t, tc.shape, ev, "EvGrid_"+tc.name+"_"+transport)
				status, respBody, acked := h.send(transport, body)
				if status != http.StatusOK || respBody != "" || !acked {
					t.Fatalf("status=%d body=%q acked=%v, want 200 empty acked", status, respBody, acked)
				}
				msgs, _ := h.gc.snapshot()
				if len(msgs) != tc.wantPosts {
					t.Fatalf("posts = %d, want %d (msgs=%+v)", len(msgs), tc.wantPosts, msgs)
				}
				recs, _ := icReadRecords(t, h.city)
				wantRecs := 0
				if tc.wantPosts == 0 {
					wantRecs = 1
				}
				if len(recs) != wantRecs {
					t.Fatalf("records = %d, want %d", len(recs), wantRecs)
				}
			})
		}
	}
}
