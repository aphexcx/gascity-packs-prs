package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Follow-up of the install check (gp-331c): the seven points the two whole
// reads of PR 177 parked. Like the contract tests, these use only settings,
// HTTP, Socket Mode, the record folder and the checker's existing seams (now,
// mailSend, armed), so the file compiles against the commit before the fix
// and shows each point red there. The gp-1t7nq tests came later: they need
// that fix's retention, and are red at the commit before their own change.

// ---- 5a: a network event cannot claim OWN-REPLAY ----

// icDressedReplayBody is a foreign event dressed in every way a body or a
// header can say "backfill": the event id prefix, top-level replay keys, an
// authorization with a user id only, and a foreign envelope team. Only the
// backfill's in-process request context may make a replay.
func icDressedReplayBody(t *testing.T, channel, ts string) []byte {
	t.Helper()
	ev := icBaseMsg(icShapeForeign, "message", channel, "channel", "dressed as a replay", ts)
	env := map[string]any{
		"type":       "event_callback",
		"team_id":    icOtherTeam,
		"api_app_id": icAppID,
		"event_id":   "backfill:" + channel + ":" + ts,
		"event":      ev,
		"replayed":   true,
		"Replayed":   true,
		"transport":  "backfill",
		"authorizations": []map[string]any{{
			"user_id": icBotUser, "is_bot": true,
		}},
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInstallCheck_10_ReplayCannotBeClaimed(t *testing.T) {
	t.Run("signed_http_with_backfill_headers_refused", func(t *testing.T) {
		h := newICHarness(t, icHarnessOpts{mode: "enforce"})
		body := icDressedReplayBody(t, "C0RPL001", "1797129200.000001")
		req := signedSlackEventRequest(t, icSigningSecret, body)
		for _, hd := range []string{"X-Trusted-Transport", "X-Slack-Transport", "X-Gc-Transport", "X-Backfill", "X-Slack-Replay"} {
			req.Header.Set(hd, "backfill")
		}
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		if w.Code != http.StatusOK || w.Body.String() != "" {
			t.Fatalf("dressed replay answered (%d, %q), want (200, \"\")", w.Code, w.Body.String())
		}
		if msgs, _ := h.gc.snapshot(); len(msgs) != 0 {
			t.Fatalf("a signed network event dressed as a replay was delivered: %d posts, want 0", len(msgs))
		}
		recs, _ := icReadRecords(t, h.city)
		if len(recs) != 1 || recs[0]["verdict"] != "UNPROVEN" {
			t.Fatalf("records = %v, want one UNPROVEN refusal", recs)
		}
	})

	t.Run("socket_mode_refused", func(t *testing.T) {
		h := newICHarness(t, icHarnessOpts{mode: "enforce"})
		body := icDressedReplayBody(t, "C0RPL002", "1797129201.000001")
		status, _, acked := h.send("socket_mode", body)
		if status != http.StatusOK || !acked {
			t.Fatalf("socket dressed replay status=%d acked=%v, want 200 acked", status, acked)
		}
		if msgs, _ := h.gc.snapshot(); len(msgs) != 0 {
			t.Fatalf("a Socket Mode event dressed as a replay was delivered: %d posts, want 0", len(msgs))
		}
		recs, _ := icReadRecords(t, h.city)
		if len(recs) != 1 || recs[0]["verdict"] != "UNPROVEN" {
			t.Fatalf("records = %v, want one UNPROVEN refusal", recs)
		}
	})

	t.Run("control_in_process_backfill_marker_delivered", func(t *testing.T) {
		h := newICHarness(t, icHarnessOpts{mode: "enforce"})
		body := icDressedReplayBody(t, "C0RPL003", "1797129202.000001")
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
		req = req.WithContext(withTrustedTransport(req.Context(), "backfill"))
		w := httptest.NewRecorder()
		h.events(w, req)
		h.cfg.eventWG.Wait()
		if msgs, _ := h.gc.snapshot(); len(msgs) != 1 {
			t.Fatalf("the backfill's own replay was not delivered: %d posts, want 1", len(msgs))
		}
		if recs, _ := icReadRecords(t, h.city); len(recs) != 0 {
			t.Fatalf("the backfill's own replay wrote %d records, want 0", len(recs))
		}
	})
}

// ---- 5a (Opus): the verdict is taken before the legacy 200 ----

// icHeaderProbe runs onHeader once, at the moment the handler writes its
// status, so a test can see what the install check had done by then.
type icHeaderProbe struct {
	http.ResponseWriter
	onHeader func()
	fired    bool
}

func (p *icHeaderProbe) WriteHeader(code int) {
	if !p.fired {
		p.fired = true
		p.onHeader()
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *icHeaderProbe) Write(b []byte) (int, error) {
	if !p.fired {
		p.WriteHeader(http.StatusOK)
	}
	return p.ResponseWriter.Write(b)
}

func TestInstallCheck_11_VerdictBeforeLegacy200(t *testing.T) {
	type counts struct{ refused, wouldRefuse, ownByEnvelope uint64 }
	read := func(h *icHarness) counts {
		return counts{
			refused:       h.cfg.installCheck.refusedTotal.Load(),
			wouldRefuse:   h.cfg.installCheck.wouldRefuseTotal.Load(),
			ownByEnvelope: h.cfg.installCheck.ownByEnvelopeTotal.Load(),
		}
	}
	cases := []struct {
		name        string
		mode        string
		shape       icShape
		wantAt200   counts
		wantRecords int
	}{
		{"enforce_foreign_refused_and_recorded_before_the_200", "enforce", icShapeForeign, counts{refused: 1}, 1},
		{"observe_foreign_counted_before_the_200", "", icShapeForeign, counts{wouldRefuse: 1}, 0},
		{"own_by_envelope_counted_before_the_200", "enforce", icShapeNoAuthOwn, counts{ownByEnvelope: 1}, 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newICHarness(t, icHarnessOpts{mode: tc.mode})
			ts := fmt.Sprintf("179712930%d.000001", i)
			body := icMarshalEnvelope(t, tc.shape, icBaseMsg(tc.shape, "message", "C0L2001", "channel", "position", ts), fmt.Sprintf("EvL200_%d", i))
			var at200 counts
			var recordsAt200 int
			rec := httptest.NewRecorder()
			probe := &icHeaderProbe{ResponseWriter: rec, onHeader: func() {
				at200 = read(h)
				recs, _ := icReadRecords(t, h.city)
				recordsAt200 = len(recs)
			}}
			h.events(probe, signedSlackEventRequest(t, icSigningSecret, body))
			h.cfg.eventWG.Wait()
			if !probe.fired || rec.Code != http.StatusOK {
				t.Fatalf("status written=%v code=%d, want a 200", probe.fired, rec.Code)
			}
			if at200 != tc.wantAt200 {
				t.Fatalf("install check counters when the 200 was written = %+v, want %+v (the check must run before the legacy 200)", at200, tc.wantAt200)
			}
			if recordsAt200 != tc.wantRecords {
				t.Fatalf("records on disk when the 200 was written = %d, want %d", recordsAt200, tc.wantRecords)
			}
		})
	}
}

// ---- 1: the five install fields in a JSON type Slack does not document ----

func TestInstallCheck_12_UndocumentedFieldTypes(t *testing.T) {
	auth0 := func(env map[string]any) map[string]any {
		return env["authorizations"].([]any)[0].(map[string]any)
	}
	rows := []struct {
		name      string
		field     string // the field path the record names
		mutate    func(env map[string]any)
		authField bool // true: the verdict is UNPROVEN; false: read as absent
	}{
		{"auth_team_id_number", "authorizations[0].team_id", func(e map[string]any) { auth0(e)["team_id"] = 12345 }, true},
		{"auth_team_id_object", "authorizations[0].team_id", func(e map[string]any) { auth0(e)["team_id"] = map[string]any{"id": icOwnTeam} }, true},
		{"auth_enterprise_id_number", "authorizations[0].enterprise_id", func(e map[string]any) { auth0(e)["enterprise_id"] = 7 }, true},
		{"auth_enterprise_id_array", "authorizations[0].enterprise_id", func(e map[string]any) { auth0(e)["enterprise_id"] = []any{icOwnOrg} }, true},
		{"auth_is_enterprise_install_string", "authorizations[0].is_enterprise_install", func(e map[string]any) { auth0(e)["is_enterprise_install"] = "true" }, true},
		{"auth_is_enterprise_install_number", "authorizations[0].is_enterprise_install", func(e map[string]any) { auth0(e)["is_enterprise_install"] = 1 }, true},
		{"is_ext_shared_channel_string", "is_ext_shared_channel", func(e map[string]any) { e["is_ext_shared_channel"] = "true" }, false},
		{"context_team_id_number", "context_team_id", func(e map[string]any) { e["context_team_id"] = 42 }, false},
		{"context_team_id_object", "context_team_id", func(e map[string]any) { e["context_team_id"] = map[string]any{"id": icOwnTeam} }, false},
	}
	build := func(t *testing.T, mutate func(map[string]any), channel, ts, eventID string) []byte {
		t.Helper()
		var env map[string]any
		if err := json.Unmarshal(icMarshalEnvelope(t, icShapeOwn, icBaseMsg(icShapeOwn, "message", channel, "channel", "typed "+eventID, ts), eventID), &env); err != nil {
			t.Fatal(err)
		}
		mutate(env)
		b, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for i, row := range rows {
		for _, mode := range []string{"observe", "enforce"} {
			for _, transport := range []string{"http", "socket_mode"} {
				t.Run(row.name+"/"+mode+"/"+transport, func(t *testing.T) {
					h := newICHarness(t, icHarnessOpts{mode: mode})
					ts := fmt.Sprintf("17971294%02d.000001", i)
					body := build(t, row.mutate, "C0TYP001", ts, "EvTyp_"+row.name+"_"+mode+"_"+transport)
					status, respBody, acked := h.send(transport, body)
					if status != http.StatusOK || respBody != "" || !acked {
						t.Fatalf("status=%d body=%q acked=%v, want 200 empty acked (never a 400 for an install field)", status, respBody, acked)
					}
					msgs, _ := h.gc.snapshot()
					recs, _ := icReadRecords(t, h.city)
					refusedHere := row.authField && mode == "enforce"
					wantPosts := 1
					if refusedHere {
						wantPosts = 0
					}
					if len(msgs) != wantPosts {
						t.Fatalf("posts = %d, want %d", len(msgs), wantPosts)
					}
					if !refusedHere {
						if len(recs) != 0 {
							t.Fatalf("records = %d, want 0", len(recs))
						}
						wantWould := uint64(0)
						if row.authField {
							wantWould = 1
						}
						if got := h.cfg.installCheck.wouldRefuseTotal.Load(); got != wantWould {
							t.Fatalf("would_refuse_total = %d, want %d", got, wantWould)
						}
						return
					}
					if len(recs) != 1 || recs[0]["verdict"] != "UNPROVEN" {
						t.Fatalf("records = %v, want one UNPROVEN refusal", recs)
					}
					if got := fmt.Sprint(recs[0]["malformed"]); !strings.Contains(got, row.field) {
						t.Fatalf("record malformed = %q, want it to name %q", got, row.field)
					}
				})
			}
		}
	}

	t.Run("company_room_event_with_a_string_flag_reaches_the_gateway", func(t *testing.T) {
		gc := newFakeGC(t)
		df := baseDirectoryFile()
		bf := baseBindingsFile()
		ch := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
		setFixedClock(ch)
		ch.openBarrier()
		h := newICHarness(t, icHarnessOpts{mode: "enforce", withCompanyGW: ch.gw})
		ev := map[string]any{
			"type": "message", "channel": testChannelID, "channel_type": "channel",
			"user": "U0HUMAN01", "text": "<@" + botOllie + "> typed company room",
			"ts": "1797129499.000001", "event_ts": "1797129499.000001",
		}
		s := icShape{name: "company-typed", envTeam: testTeamID, authPresent: true, authTeam: testTeamID, writer: "U0HUMAN01"}
		var env map[string]any
		if err := json.Unmarshal(icMarshalEnvelope(t, s, ev, "EvTypCompany1"), &env); err != nil {
			t.Fatal(err)
		}
		auth0(env)["is_enterprise_install"] = "false"
		body, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		status, _, _ := h.send("http", body)
		ch.wait()
		if status != http.StatusOK {
			t.Fatalf("company room status = %d, want 200", status)
		}
		r, err := ch.gw.store().Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1797129499.000001"})
		if err != nil || r == nil {
			t.Fatalf("company room receipt missing: r=%v err=%v", r, err)
		}
	})
}

// ---- 6: building the handler makes no Slack call ----

func TestInstallCheckHandlerBuildMakesNoSlackCall(t *testing.T) {
	h := newICHarness(t, icHarnessOpts{mode: "enforce", noArm: true})
	h.slack.mu.Lock()
	calls := h.slack.authCalls
	h.slack.mu.Unlock()
	if calls != 0 {
		t.Fatalf("building the events handler called auth.test %d times, want 0 (only startArming arms)", calls)
	}
	if h.cfg.installCheck.armed.Load() {
		t.Fatal("building the events handler armed enforce, want not armed until startArming")
	}
	body := icMarshalEnvelope(t, icShapeForeign, icBaseMsg(icShapeForeign, "message", "C0NOARM1", "channel", "not armed", "1797129500.000001"), "EvNoArm1")
	if status, _, _ := h.send("http", body); status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if msgs, _ := h.gc.snapshot(); len(msgs) != 1 {
		t.Fatalf("enforce not armed delivered %d posts, want 1 (observe fallback)", len(msgs))
	}
}

// ---- 3: the record folder's retention ----

func icWriteFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func icDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestInstallCheckRecordRetention(t *testing.T) {
	t.Run("setting_rejects_out_of_range", func(t *testing.T) {
		for _, bad := range []string{"0", "-1", "366", "thirty"} {
			env := baseSlackEnv()
			env["SLACK_INSTALL_CHECK_RETENTION_DAYS"] = bad
			if _, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
				t.Errorf("SLACK_INSTALL_CHECK_RETENTION_DAYS=%q accepted, want an error", bad)
			}
		}
	})

	t.Run("pruned_at_start_by_the_setting", func(t *testing.T) {
		env := baseSlackEnv()
		env["GC_CITY_PATH"] = t.TempDir()
		env["SLACK_INSTALL_CHECK_RETENTION_DAYS"] = "7"
		cfg, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err != nil {
			t.Fatalf("loadConfigFromLookup: %v", err)
		}
		dir := cfg.installCheckDir
		// Seven days ending 2026-12-18 keep 20261212..20261218.
		icWriteFiles(t, dir, "20261211.jsonl", "20261212.jsonl", "20261218.jsonl",
			"notes.txt", "mail-limits.json", "2026121.jsonl", "20261399.jsonl")
		cfg.installCheck.now = func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg.installCheck.startArming(ctx)
		got := strings.Join(icDirNames(t, dir), " ")
		want := "2026121.jsonl 20261212.jsonl 20261218.jsonl 20261399.jsonl mail-limits.json notes.txt"
		if got != want {
			t.Fatalf("record folder after start = %q, want %q", got, want)
		}
	})

	t.Run("default_thirty_days_pruned_at_the_first_record_of_a_day", func(t *testing.T) {
		env := baseSlackEnv()
		env["GC_CITY_PATH"] = t.TempDir()
		env["SLACK_INSTALL_CHECK"] = "enforce"
		cfg, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err != nil {
			t.Fatalf("loadConfigFromLookup: %v", err)
		}
		ic := cfg.installCheck
		now := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
		ic.now = func() time.Time { return now }
		ic.armed.Store(true)
		ic.mailSend = func(context.Context, string, string, string, string) {}
		req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
		rawEv, _ := json.Marshal(map[string]any{"type": "message", "channel": "C0RET001", "ts": "1797129600.000001"})
		foreign := slackEventEnvelope{Type: "event_callback", TeamID: icOtherTeam, EventID: "EvRet1", Event: rawEv,
			Authorizations: []slackEventAuthorization{{TeamID: icOtherTeam}}}
		if ic.check(cfg, req, foreign, []byte(`{}`)) {
			t.Fatal("foreign allowed, want refused")
		}
		// Thirty days ending 2026-12-19 keep 20261120..20261219.
		icWriteFiles(t, cfg.installCheckDir, "20261119.jsonl", "20261120.jsonl")
		now = time.Date(2026, 12, 19, 0, 0, 1, 0, time.UTC)
		if ic.check(cfg, req, foreign, []byte(`{}`)) {
			t.Fatal("foreign allowed, want refused")
		}
		ic.wait(2 * time.Second)
		var jsonl []string
		for _, n := range icDirNames(t, cfg.installCheckDir) {
			if strings.HasSuffix(n, ".jsonl") {
				jsonl = append(jsonl, n)
			}
		}
		got := strings.Join(jsonl, " ")
		want := "20261120.jsonl 20261218.jsonl 20261219.jsonl"
		if got != want {
			t.Fatalf("record files after the first record of 2026-12-19 = %q, want %q", got, want)
		}
	})
}

// icRetentionLines returns the retention's own lines of a captured log.
func icRetentionLines(out string) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "slack install check: retention:") {
			lines = append(lines, l)
		}
	}
	return lines
}

// A run that deletes record files says so in one line; a run that deletes
// none is silent (gp-1t7nq). Which files go is TestInstallCheckRecordRetention's.
func TestInstallCheckRetentionLogsWhatItDeleted(t *testing.T) {
	// Seven days ending 2026-12-18 keep 20261212..20261218.
	checker := func(dir string) *installChecker {
		ic := newInstallChecker(config{accountID: icOwnTeam, installCheckDir: dir, installCheckRetentionDays: 7})
		ic.now = func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) }
		return ic
	}

	t.Run("one_line_with_the_count_and_both_names", func(t *testing.T) {
		dir := t.TempDir()
		icWriteFiles(t, dir, "20261101.jsonl", "20261205.jsonl", "20261211.jsonl", "20261212.jsonl", "20261218.jsonl", "notes.txt")
		readLog, restore := captureLog(t)
		defer restore()
		ic := checker(dir)
		kept := "20261212.jsonl 20261218.jsonl notes.txt"
		want := "slack install check: retention: deleted 3 record file(s), oldest 20261101.jsonl, newest 20261211.jsonl"
		for _, run := range []string{"first", "second"} {
			ic.pruneRecords(dir)
			if got := strings.Join(icDirNames(t, dir), " "); got != kept {
				t.Fatalf("record folder after the %s run = %q, want %q", run, got, kept)
			}
			// The second run deletes nothing, so the first run's line stays the only one.
			if got := icRetentionLines(readLog()); len(got) != 1 || got[0] != want {
				t.Fatalf("retention lines after the %s run = %q, want only %q", run, got, want)
			}
		}
	})

	t.Run("a_failed_delete_and_a_file_already_gone_are_not_counted", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root deletes from a read-only folder")
		}
		dir := t.TempDir()
		icWriteFiles(t, dir, "20261101.jsonl", "20261102.jsonl", "20261103.jsonl", "20261104.jsonl", "20261218.jsonl")
		readLog, restore := captureLog(t)
		defer restore()
		// The first delete fails on a read-only folder. Its log line opens the
		// folder and takes the second and fourth files away before the run
		// reaches them, so only the third is deleted by the run.
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		var once sync.Once
		buf := log.Writer()
		log.SetOutput(icWriterFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), "retention: remove") {
				once.Do(func() {
					if err := os.Chmod(dir, 0o700); err != nil {
						t.Error(err)
					}
					for _, gone := range []string{"20261102.jsonl", "20261104.jsonl"} {
						if err := os.Remove(filepath.Join(dir, gone)); err != nil {
							t.Error(err)
						}
					}
				})
			}
			return buf.Write(p)
		}))
		checker(dir).pruneRecords(dir)
		if got, want := strings.Join(icDirNames(t, dir), " "), "20261101.jsonl 20261218.jsonl"; got != want {
			t.Fatalf("record folder = %q, want %q", got, want)
		}
		lines := icRetentionLines(readLog())
		want := "slack install check: retention: deleted 1 record file(s), oldest 20261103.jsonl, newest 20261103.jsonl"
		if len(lines) != 2 || !strings.Contains(lines[0], `retention: remove "20261101.jsonl"`) || lines[1] != want {
			t.Fatalf("retention lines = %q, want the failed delete of 20261101.jsonl, then %q", lines, want)
		}
	})
}

// icWriterFunc is a log writer made of one function.
type icWriterFunc func([]byte) (int, error)

func (f icWriterFunc) Write(p []byte) (int, error) { return f(p) }

// ---- 4: the operator mail's limits ----

type icMailLog struct {
	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	bodies      []string
	// gate, when set, holds every send until the test closes it, so any
	// second sender is in flight at the same time as the first.
	gate chan struct{}
}

func (m *icMailLog) send(_ context.Context, _, _, _, body string) {
	m.mu.Lock()
	m.inFlight++
	if m.inFlight > m.maxInFlight {
		m.maxInFlight = m.inFlight
	}
	m.mu.Unlock()
	if m.gate != nil {
		<-m.gate
	}
	m.mu.Lock()
	m.inFlight--
	m.bodies = append(m.bodies, body)
	m.mu.Unlock()
}

func (m *icMailLog) snapshot() ([]string, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.bodies...), m.maxInFlight
}

func icUnprovenEnv(t *testing.T, channel string) slackEventEnvelope {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "message", "channel": channel, "ts": "1797129700.000001"})
	return slackEventEnvelope{Type: "event_callback", TeamID: icOtherTeam, EventID: "Ev" + channel, Event: raw}
}

func icForeignEnv(t *testing.T, channel string, auth slackEventAuthorization, envTeam string) slackEventEnvelope {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "message", "channel": channel, "ts": "1797129701.000001"})
	return slackEventEnvelope{Type: "event_callback", TeamID: envTeam, EventID: "Ev" + channel, Event: raw,
		Authorizations: []slackEventAuthorization{auth}}
}

func TestInstallCheckMailOneAtATimeAndHourlyCap(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cfg := config{accountID: icOwnTeam, installCheckMode: installCheckEnforce, installCheckDir: t.TempDir(), cityName: "test-city"}
	ic := newInstallChecker(cfg)
	ic.now = func() time.Time { return now }
	ic.armed.Store(true)
	mail := &icMailLog{gate: make(chan struct{})}
	ic.mailSend = mail.send
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)

	for i := 0; i < 20; i++ {
		if ic.check(cfg, req, icUnprovenEnv(t, fmt.Sprintf("C0CAP%03d", i)), []byte(`{}`)) {
			t.Fatalf("unproven event %d allowed, want refused", i)
		}
	}
	// Every send so far is held at the gate: one sender means one in flight.
	time.Sleep(100 * time.Millisecond)
	close(mail.gate)
	ic.wait(10 * time.Second)
	bodies, maxInFlight := mail.snapshot()
	if maxInFlight != 1 {
		t.Fatalf("operator mails in flight at once = %d, want 1 (one sender at a time)", maxInFlight)
	}
	if len(bodies) != 6 {
		t.Fatalf("operator mails for 20 channels in one hour = %d, want 6 (the hourly cap)", len(bodies))
	}
	for i, b := range bodies {
		if !strings.Contains(b, fmt.Sprintf("channel: C0CAP%03d", i)) {
			t.Fatalf("mail %d is not channel C0CAP%03d (first in, first sent):\n%s", i, i, b)
		}
	}
	if !strings.Contains(bodies[5], "the most an hour sends") || strings.Contains(bodies[4], "the most an hour sends") {
		t.Fatalf("only the sixth mail should say the cap is reached:\n5th: %s\n6th: %s", bodies[4], bodies[5])
	}
	if got := ic.refusedTotal.Load(); got != 20 {
		t.Fatalf("refused_total = %d, want 20 (the cap limits mail, never the refusal)", got)
	}

	// A channel the cap kept from mailing is mailed once the hour has passed.
	now = now.Add(61 * time.Minute)
	if ic.check(cfg, req, icUnprovenEnv(t, "C0CAP019"), []byte(`{}`)) {
		t.Fatal("unproven event allowed, want refused")
	}
	ic.wait(10 * time.Second)
	if bodies, _ := mail.snapshot(); len(bodies) != 7 || !strings.Contains(bodies[6], "channel: C0CAP019") {
		t.Fatalf("after the hour, mails = %d (last %q), want 7 with C0CAP019 last", len(bodies), bodies[len(bodies)-1])
	}
}

func TestInstallCheckMailLimitsSurviveRestart(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfg := config{accountID: icOwnTeam, installCheckMode: installCheckEnforce, installCheckDir: dir, cityName: "test-city"}
	mail := &icMailLog{}
	start := func() *installChecker {
		ic := newInstallChecker(cfg)
		ic.now = func() time.Time { return now }
		ic.armed.Store(true)
		ic.mailSend = mail.send
		return ic
	}
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
	unproven := icUnprovenEnv(t, "C0RST001")
	foreign := icForeignEnv(t, "C0RST002", slackEventAuthorization{TeamID: icOtherTeam}, icOtherTeam)
	send := func(ic *installChecker) int {
		ic.check(cfg, req, unproven, []byte(`{}`))
		ic.check(cfg, req, foreign, []byte(`{}`))
		ic.wait(5 * time.Second)
		bodies, _ := mail.snapshot()
		return len(bodies)
	}

	if got := send(start()); got != 2 {
		t.Fatalf("first process: mails = %d, want 2", got)
	}
	now = now.Add(10 * time.Minute)
	if got := send(start()); got != 2 {
		t.Fatalf("restart 10 minutes later: mails = %d, want still 2 (limits kept across the restart)", got)
	}
	now = now.Add(55 * time.Minute)
	if got := send(start()); got != 3 {
		t.Fatalf("restart 65 minutes after the first: mails = %d, want 3 (the channel's hour is over, the team's day is not)", got)
	}
	now = now.Add(24 * time.Hour)
	if got := send(start()); got != 5 {
		t.Fatalf("restart a day later: mails = %d, want 5", got)
	}
	fi, err := os.Stat(filepath.Join(dir, "mail-limits.json"))
	if err != nil {
		t.Fatalf("mail limits file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mail limits file mode = %#o, want 0600", fi.Mode().Perm())
	}
}

// Gate r1 (gp-331c): a mail decided but not yet sent when the process stops
// (one in flight, the rest queued) is sent by the next process, not lost
// behind a limit that already says "mailed".
func TestInstallCheckQueuedMailSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfg := config{accountID: icOwnTeam, installCheckMode: installCheckEnforce, installCheckDir: dir, cityName: "test-city"}
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)

	// The first process decides three mails; its sender is stuck on the first.
	first := newInstallChecker(cfg)
	first.now = func() time.Time { return now }
	first.armed.Store(true)
	stuck := &icMailLog{gate: make(chan struct{})}
	first.mailSend = stuck.send
	first.check(cfg, req, icUnprovenEnv(t, "C0QRS001"), []byte(`{}`))
	first.check(cfg, req, icUnprovenEnv(t, "C0QRS002"), []byte(`{}`))
	first.check(cfg, req, icForeignEnv(t, "C0QRS003", slackEventAuthorization{TeamID: icOtherTeam}, icOtherTeam), []byte(`{}`))
	t.Cleanup(func() {
		close(stuck.gate)
		first.wait(5 * time.Second)
	})

	// The process stops there. The next one starts ten minutes later.
	now = now.Add(10 * time.Minute)
	next := newInstallChecker(cfg)
	next.now = func() time.Time { return now }
	sent := &icMailLog{}
	next.mailSend = sent.send
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	next.startArming(ctx)
	next.wait(5 * time.Second)
	bodies, _ := sent.snapshot()
	if len(bodies) != 3 {
		t.Fatalf("mails the next process sent for the three left unsent = %d, want 3", len(bodies))
	}
	for i, ch := range []string{"C0QRS001", "C0QRS002", "C0QRS003"} {
		if !strings.Contains(bodies[i], "channel: "+ch) {
			t.Fatalf("resumed mail %d is not channel %s (first in, first sent):\n%s", i, ch, bodies[i])
		}
	}

	// Each was mailed once: a new refusal of the same keys inside their
	// interval mails nothing more.
	next.armed.Store(true)
	next.check(cfg, req, icUnprovenEnv(t, "C0QRS001"), []byte(`{}`))
	next.check(cfg, req, icForeignEnv(t, "C0QRS004", slackEventAuthorization{TeamID: icOtherTeam}, icOtherTeam), []byte(`{}`))
	next.wait(5 * time.Second)
	if bodies, _ := sent.snapshot(); len(bodies) != 3 {
		t.Fatalf("after the resumed mails, mails = %d, want still 3", len(bodies))
	}

	// And a third process has nothing left to send.
	third := newInstallChecker(cfg)
	third.now = func() time.Time { return now }
	again := &icMailLog{}
	third.mailSend = again.send
	third.startArming(ctx)
	third.wait(5 * time.Second)
	if bodies, _ := again.snapshot(); len(bodies) != 0 {
		t.Fatalf("a third process sent %d mails, want 0 (nothing was left unsent)", len(bodies))
	}
}

// ---- 2a: an org install's FOREIGN mail names the setting that would admit it ----

func TestInstallCheckForeignOrgInstallMailNamesTheSetting(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cfg := config{accountID: icOwnTeam, installCheckMode: installCheckEnforce, installCheckDir: t.TempDir(), cityName: "test-city"}
	ic := newInstallChecker(cfg)
	ic.now = func() time.Time { return now }
	ic.armed.Store(true)
	mail := &icMailLog{}
	ic.mailSend = mail.send
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)

	orgInstall := icForeignEnv(t, "C0HNT001", slackEventAuthorization{EnterpriseID: icOwnOrg, IsEnterpriseInstall: true}, icOwnTeam)
	if ic.check(cfg, req, orgInstall, []byte(`{}`)) {
		t.Fatal("org install with no team and no SLACK_ENTERPRISE_ID allowed, want refused FOREIGN")
	}
	plain := icForeignEnv(t, "C0HNT002", slackEventAuthorization{TeamID: icOtherTeam}, icOtherTeam)
	if ic.check(cfg, req, plain, []byte(`{}`)) {
		t.Fatal("foreign team allowed, want refused")
	}
	ic.wait(5 * time.Second)
	bodies, _ := mail.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("mails = %d, want 2", len(bodies))
	}
	hint := "set SLACK_ENTERPRISE_ID=" + icOwnOrg
	if !strings.Contains(bodies[0], hint) {
		t.Fatalf("org install mail does not name the setting %q:\n%s", hint, bodies[0])
	}
	if strings.Contains(bodies[1], "SLACK_ENTERPRISE_ID") {
		t.Fatalf("a plain foreign team's mail names SLACK_ENTERPRISE_ID:\n%s", bodies[1])
	}
}

// The setting admits every installation of the app inside the org, so the
// hint that names it says so (gp-1t7nq). When the hint is shown is unchanged.
func TestInstallCheckForeignMailSaysWhatTheSettingAdmits(t *testing.T) {
	hint := "\nif org " + icOtherOrg + " is this box's own Enterprise Grid org, set SLACK_ENTERPRISE_ID=" + icOtherOrg +
		"\nset it only when every installation of this app inside that org is this adapter's: events for any of them are then admitted (OWN-ORG)"
	for _, row := range []struct {
		name       string
		enterprise string
		auth       slackEventAuthorization
		want       string
	}{
		{"workspace_install_inside_another_org", "", slackEventAuthorization{TeamID: icOtherTeam, EnterpriseID: icOtherOrg}, hint},
		{"plain_foreign_team", "", slackEventAuthorization{TeamID: icOtherTeam}, ""},
		{"setting_already_names_an_org", icOwnOrg, slackEventAuthorization{TeamID: icOtherTeam, EnterpriseID: icOtherOrg}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := config{accountID: icOwnTeam, slackEnterpriseID: row.enterprise, installCheckMode: installCheckEnforce, installCheckDir: t.TempDir(), cityName: "test-city"}
			ic := newInstallChecker(cfg)
			ic.now = func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) }
			ic.armed.Store(true)
			mail := &icMailLog{}
			ic.mailSend = mail.send
			req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
			if ic.check(cfg, req, icForeignEnv(t, "C0HNT003", row.auth, icOtherTeam), []byte(`{}`)) {
				t.Fatal("foreign installation allowed, want refused")
			}
			ic.wait(5 * time.Second)
			bodies, _ := mail.snapshot()
			if len(bodies) != 1 {
				t.Fatalf("mails = %d, want 1", len(bodies))
			}
			_, got, found := strings.Cut(bodies[0], "which this adapter does not serve")
			if !found || got != row.want {
				t.Fatalf("mail ends with %q, want %q:\n%s", got, row.want, bodies[0])
			}
		})
	}
}
