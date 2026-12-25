package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInstallCheckConfigValidation(t *testing.T) {
	t.Run("defaults_to_observe", func(t *testing.T) {
		city := t.TempDir()
		env := baseSlackEnv()
		env["GC_CITY_PATH"] = city
		cfg, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err != nil {
			t.Fatalf("loadConfigFromLookup: %v", err)
		}
		if cfg.installCheckMode != installCheckObserve {
			t.Errorf("installCheckMode = %q, want %q", cfg.installCheckMode, installCheckObserve)
		}
		if cfg.slackEnterpriseID != "" {
			t.Errorf("slackEnterpriseID = %q, want empty", cfg.slackEnterpriseID)
		}
		wantDir := filepath.Join(city, ".gc", "slack", "install-check")
		if cfg.installCheckDir != wantDir {
			t.Errorf("installCheckDir = %q, want %q", cfg.installCheckDir, wantDir)
		}
	})

	t.Run("accepts_enforce_and_enterprise_id", func(t *testing.T) {
		env := baseSlackEnv()
		env["SLACK_INSTALL_CHECK"] = " ENFORCE "
		env["SLACK_ENTERPRISE_ID"] = " E0ORG0001 "
		env["SLACK_INSTALL_CHECK_ARM_RETRY"] = "2s"
		cfg, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err != nil {
			t.Fatalf("loadConfigFromLookup: %v", err)
		}
		if cfg.installCheckMode != installCheckEnforce {
			t.Errorf("installCheckMode = %q, want %q", cfg.installCheckMode, installCheckEnforce)
		}
		if cfg.slackEnterpriseID != "E0ORG0001" {
			t.Errorf("slackEnterpriseID = %q, want E0ORG0001", cfg.slackEnterpriseID)
		}
		if cfg.installCheckArmRetry != 2*time.Second {
			t.Errorf("installCheckArmRetry = %v, want 2s", cfg.installCheckArmRetry)
		}
	})

	t.Run("rejects_invalid_mode", func(t *testing.T) {
		env := baseSlackEnv()
		env["SLACK_INSTALL_CHECK"] = "block"
		if _, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
			t.Fatal("expected error for invalid SLACK_INSTALL_CHECK")
		}
	})

	t.Run("rejects_invalid_retry", func(t *testing.T) {
		for _, bad := range []string{"0s", "-1s", "notaduration"} {
			env := baseSlackEnv()
			env["SLACK_INSTALL_CHECK_ARM_RETRY"] = bad
			if _, err := loadConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
				t.Errorf("expected error for SLACK_INSTALL_CHECK_ARM_RETRY=%q", bad)
			}
		}
	})
}

func TestEvaluateInstallCheckVerdicts(t *testing.T) {
	cases := []struct {
		name         string
		env          slackEventEnvelope
		workspaceID  string
		enterpriseID string
		want         string
	}{
		{
			name: "own_first_entry",
			env: slackEventEnvelope{
				TeamID:         "T0OTHER01",
				Authorizations: []slackEventAuthorization{{TeamID: "T0OWN0001"}},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictOwn,
		},
		{
			name: "own_second_entry",
			env: slackEventEnvelope{
				TeamID: "T0OTHER01",
				Authorizations: []slackEventAuthorization{
					{TeamID: "T0OTHER01"},
					{TeamID: "T0OWN0001"},
				},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictOwn,
		},
		{
			name: "own_org_enterprise_install_with_sibling_team",
			env: slackEventEnvelope{
				TeamID: "T0SIBLG01",
				Authorizations: []slackEventAuthorization{{
					TeamID: "T0SIBLG01", EnterpriseID: "E0ORG0001", IsEnterpriseInstall: true,
				}},
			},
			workspaceID:  "T0OWN0001",
			enterpriseID: "E0ORG0001",
			want:         installVerdictOwnOrg,
		},
		{
			name: "own_org_empty_team_id",
			env: slackEventEnvelope{
				TeamID: "T0SIBLG01",
				Authorizations: []slackEventAuthorization{{
					TeamID: "", EnterpriseID: "E0ORG0001", IsEnterpriseInstall: false,
				}},
			},
			workspaceID:  "T0OWN0001",
			enterpriseID: "E0ORG0001",
			want:         installVerdictOwnOrg,
		},
		{
			// gp-331c D2: SLACK_ENTERPRISE_ID admits every installation inside
			// its org, a workspace-level install on a sibling too.
			name: "workspace_scoped_sibling_with_enterprise_id_own_org",
			env: slackEventEnvelope{
				TeamID: "T0SIBLG01",
				Authorizations: []slackEventAuthorization{{
					TeamID: "T0SIBLG01", EnterpriseID: "E0ORG0001", IsEnterpriseInstall: false,
				}},
			},
			workspaceID:  "T0OWN0001",
			enterpriseID: "E0ORG0001",
			want:         installVerdictOwnOrg,
		},
		{
			name: "workspace_scoped_sibling_without_enterprise_id_refused",
			env: slackEventEnvelope{
				TeamID: "T0SIBLG01",
				Authorizations: []slackEventAuthorization{{
					TeamID: "T0SIBLG01", EnterpriseID: "E0ORG0001", IsEnterpriseInstall: false,
				}},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictForeign,
		},
		{
			// gp-331c D1: an org install that names an org and no team is
			// another installation unless SLACK_ENTERPRISE_ID names that org,
			// even under this workspace's envelope team.
			name: "org_install_no_team_own_envelope_no_setting_refused",
			env: slackEventEnvelope{
				TeamID: "T0OWN0001",
				Authorizations: []slackEventAuthorization{{
					TeamID: "", EnterpriseID: "E0ORG0001", IsEnterpriseInstall: true,
				}},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictForeign,
		},
		{
			name: "other_org_install_even_with_own_envelope_refused",
			env: slackEventEnvelope{
				TeamID: "T0OWN0001",
				Authorizations: []slackEventAuthorization{{
					TeamID: "", EnterpriseID: "E0OTHER01", IsEnterpriseInstall: true,
				}},
			},
			workspaceID:  "T0OWN0001",
			enterpriseID: "E0ORG0001",
			want:         installVerdictForeign,
		},
		{
			name: "own_replay_overrides_foreign_envelope",
			env: slackEventEnvelope{
				replayed:       true,
				TeamID:         "T0OTHER01",
				Authorizations: []slackEventAuthorization{{UserID: "U0BOT0001", IsBot: true}},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictOwnReplay,
		},
		{
			name: "own_by_envelope_null_team_id",
			env: slackEventEnvelope{
				TeamID:         "T0OWN0001",
				Authorizations: []slackEventAuthorization{{TeamID: "", UserID: "U0BOT0001", IsBot: true}},
			},
			workspaceID: "T0OWN0001",
			want:        installVerdictOwnByEnvelope,
		},
		{
			name:        "foreign_under_own_envelope",
			env:         slackEventEnvelope{TeamID: "T0OWN0001", Authorizations: []slackEventAuthorization{{TeamID: "T0OTHER01"}}},
			workspaceID: "T0OWN0001",
			want:        installVerdictForeign,
		},
		{
			name:        "unproven_no_team",
			env:         slackEventEnvelope{},
			workspaceID: "T0OWN0001",
			want:        installVerdictUnproven,
		},
		{
			name:        "unproven_no_auth_other_team",
			env:         slackEventEnvelope{TeamID: "T0OTHER01"},
			workspaceID: "T0OWN0001",
			want:        installVerdictUnproven,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := evaluateInstallCheck(tc.env, tc.workspaceID, tc.enterpriseID)
			if got != tc.want {
				t.Errorf("evaluateInstallCheck() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInstallCheckLogRateLimitAndDailyOwnViaAuthCap(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cfg := config{
		accountID:        icOwnTeam,
		installCheckMode: installCheckEnforce,
		installCheckDir:  t.TempDir(),
		cityName:         "test-city",
	}
	ic := newInstallChecker(cfg)
	ic.now = func() time.Time { return now }
	ic.armed.Store(true)
	ic.mailSend = func(context.Context, string, string, string, string) {} // suppress subprocess

	readLogs, restoreLogs := captureLog(t)
	defer restoreLogs()

	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
	rawEv, _ := json.Marshal(map[string]any{"type": "message", "channel": "C0RATE01", "ts": "1797128000.000001"})
	foreignEnv := slackEventEnvelope{
		Type:           "event_callback",
		TeamID:         icOtherTeam,
		APIAppID:       icAppID,
		EventID:        "EvRate1",
		Event:          rawEv,
		Authorizations: []slackEventAuthorization{{TeamID: icOtherTeam}},
	}

	// First refusal logs full line; next 4 within 1 minute are suppressed.
	for i := 0; i < 5; i++ {
		if ic.check(cfg, req, foreignEnv, []byte(`{}`)) {
			t.Fatalf("call %d allowed, want refused", i)
		}
		now = now.Add(10 * time.Second)
	}
	// Advance past 1 minute from first log: next refusal logs 1 counting line with count=5.
	now = now.Add(20 * time.Second)
	if ic.check(cfg, req, foreignEnv, []byte(`{}`)) {
		t.Fatal("post-window call allowed, want refused")
	}

	// OWN via authorization: 25 events in one channel on Day 1 -> exactly 20 lines.
	connectEnv := slackEventEnvelope{
		Type:               "event_callback",
		TeamID:             icOtherTeam,
		APIAppID:           icAppID,
		EventID:            "EvConn1",
		Event:              rawEv,
		IsExtSharedChannel: true,
		Authorizations:     []slackEventAuthorization{{TeamID: icOwnTeam}},
	}
	for i := 0; i < 25; i++ {
		if !ic.check(cfg, req, connectEnv, []byte(`{}`)) {
			t.Fatalf("connect call %d refused, want allowed", i)
		}
	}
	// Next UTC day resets the 20/channel/day cap.
	now = now.Add(24 * time.Hour)
	if !ic.check(cfg, req, connectEnv, []byte(`{}`)) {
		t.Fatal("next-day connect call refused, want allowed")
	}

	ic.wait(2 * time.Second)
	logs := readLogs()

	var refusedLines, ownViaAuthLines int
	sawCount5 := false
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "slack install check: REFUSED") {
			refusedLines++
			if strings.Contains(line, "count=5") {
				sawCount5 = true
			}
		}
		if strings.Contains(line, "slack install check: OWN via authorization") {
			ownViaAuthLines++
		}
	}
	if refusedLines != 2 || !sawCount5 {
		t.Errorf("refusedLines=%d sawCount5=%v, want 2 and true\nlogs:\n%s", refusedLines, sawCount5, logs)
	}
	if ownViaAuthLines != 21 {
		t.Errorf("ownViaAuthLines=%d, want 21 (20 on day 1 + 1 on day 2)", ownViaAuthLines)
	}
	if got := ic.refusedTotal.Load(); got != 6 {
		t.Errorf("refusedTotal = %d, want 6", got)
	}
}

func TestInstallCheckMailRateLimitsAndRemoteOperatorRoad(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	mail := newICMailFixture(t)
	t.Setenv("NEVER_SILENT_OPERATOR_CONTEXT", "ops-ctx")
	t.Setenv("NEVER_SILENT_OPERATOR_AGENT", "ops-mayor")

	cfg := config{
		accountID:        icOwnTeam,
		installCheckMode: installCheckEnforce,
		installCheckDir:  t.TempDir(),
		cityName:         "test-city",
		cityPath:         t.TempDir(),
	}
	ic := newInstallChecker(cfg)
	ic.now = func() time.Time { return now }
	ic.armed.Store(true)

	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
	rawCh1, _ := json.Marshal(map[string]any{"type": "message", "channel": "C0ML0001", "ts": "1797128100.000001"})
	rawCh2, _ := json.Marshal(map[string]any{"type": "message", "channel": "C0ML0002", "ts": "1797128101.000001"})

	// UNPROVEN: 1 mail/hour/channel (each triggers both local + remote legs = 2 gc calls).
	unp1 := slackEventEnvelope{Type: "event_callback", TeamID: icOtherTeam, EventID: "EvU1", Event: rawCh1}
	unp2 := slackEventEnvelope{Type: "event_callback", TeamID: icOtherTeam, EventID: "EvU2", Event: rawCh2}
	ic.check(cfg, req, unp1, []byte(`{}`))
	now = now.Add(30 * time.Minute)
	ic.check(cfg, req, unp1, []byte(`{}`)) // suppressed (same channel within 1h)
	ic.check(cfg, req, unp2, []byte(`{}`)) // different channel -> sends
	now = now.Add(31 * time.Minute)        // 61m after first unp1 -> sends again
	ic.check(cfg, req, unp1, []byte(`{}`))

	// FOREIGN: 1 mail/day/auth_team.
	for1 := slackEventEnvelope{Type: "event_callback", TeamID: icOtherTeam, EventID: "EvF1", Event: rawCh1, Authorizations: []slackEventAuthorization{{TeamID: icOtherTeam}}}
	ic.check(cfg, req, for1, []byte(`{}`))
	now = now.Add(12 * time.Hour)
	ic.check(cfg, req, for1, []byte(`{}`)) // suppressed (same auth_team within 24h)
	now = now.Add(13 * time.Hour)          // 25h after first for1 -> sends again
	ic.check(cfg, req, for1, []byte(`{}`))

	ic.wait(5 * time.Second)
	calls := mail.calls(t)
	// Expected dispatches: 3 UNPROVEN + 2 FOREIGN = 5 dispatches × 2 legs (local + remote) = 10 calls.
	if len(calls) != 10 {
		t.Fatalf("gc mail send calls = %d, want 10 (5 local + 5 remote); calls=%v", len(calls), calls)
	}
	var localCount, remoteCount int
	for _, c := range calls {
		joined := strings.Join(c, " ")
		switch {
		case strings.Contains(joined, "--city ") && strings.Contains(joined, "mail send mayor"):
			localCount++
		case strings.Contains(joined, "mail send --context ops-ctx ops-mayor"):
			remoteCount++
		default:
			t.Errorf("unexpected gc mail args: %v", c)
		}
	}
	if localCount != 5 || remoteCount != 5 {
		t.Errorf("localCount=%d remoteCount=%d, want 5 and 5", localCount, remoteCount)
	}
}

func TestInstallCheckHealthzAndClipping(t *testing.T) {
	cfg := config{
		accountID:        icOwnTeam,
		slackBotToken:    "", // empty token -> not-armed
		installCheckMode: installCheckEnforce,
		installCheckDir:  t.TempDir(),
	}
	ic := newInstallChecker(cfg)
	if res := ic.armOnce(context.Background()); res != installArmMismatch {
		t.Fatalf("armOnce with empty bot token = %v, want installArmMismatch", res)
	}

	prev := installCheckHealth.Swap(ic)
	t.Cleanup(func() { installCheckHealth.Store(prev) })

	w := httptest.NewRecorder()
	handleHealthz(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", w.Code)
	}
	if w.Header().Get("X-GC-Health") != "degraded" || !strings.Contains(w.Header().Get("X-GC-Health-Reason"), "install_check=not-armed") {
		t.Fatalf("healthz headers = %v, want degraded with install_check=not-armed", w.Header())
	}
	if !strings.Contains(w.Body.String(), "install_check=not-armed install_check_refused_total=0 install_check_would_refuse_total=0 install_check_own_by_envelope_total=0\n") {
		t.Fatalf("healthz body = %q", w.Body.String())
	}

	// Verify long IDs are clipped cleanly in logs and JSONL records.
	longID := strings.Repeat("T", 60)
	ic.armed.Store(true)
	var mu sync.Mutex
	var gotMailBody string
	ic.mailSend = func(_ context.Context, _, _, _, body string) {
		mu.Lock()
		gotMailBody = body
		mu.Unlock()
	}
	rawEv, _ := json.Marshal(map[string]any{"type": "message", "channel": longID, "ts": "1797128200.000001"})
	env := slackEventEnvelope{
		Type:           "event_callback",
		TeamID:         longID,
		APIAppID:       longID,
		EventID:        longID,
		Event:          rawEv,
		Authorizations: []slackEventAuthorization{{TeamID: longID}},
	}
	req := httptest.NewRequest(http.MethodPost, "/slack/events", nil)
	if ic.check(cfg, req, env, []byte(`{"text":"secret"}`)) {
		t.Fatal("long foreign event allowed, want refused")
	}
	ic.wait(2 * time.Second)
	wantClipped := clipTeamIDForLog(longID)
	// The folder also holds mail-limits.json once a mail is due (gp-331c
	// item 4); the record is the one .jsonl file.
	entries, err := filepath.Glob(filepath.Join(cfg.installCheckDir, "*.jsonl"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("record files = %v err=%v", entries, err)
	}
	b, err := os.ReadFile(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec installCheckRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.AuthTeam != wantClipped || rec.Channel != wantClipped || rec.EventID != wantClipped {
		t.Errorf("record not clipped: auth=%q chan=%q ev=%q want=%q", rec.AuthTeam, rec.Channel, rec.EventID, wantClipped)
	}
	mu.Lock()
	if !strings.Contains(gotMailBody, fmt.Sprintf("workspace %s, which this adapter does not serve", wantClipped)) {
		t.Errorf("mail body missing clipped workspace: %s", gotMailBody)
	}
	mu.Unlock()
}
