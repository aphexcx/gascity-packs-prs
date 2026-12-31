package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Legacy install check (design sections 4-9): before any legacy /slack/events
// dispatch (after signature verification, url_verification, redaction, and the
// company gateway decline; before the legacy 200, event-id claim, dispatch
// slot, and burst buffer), verify which app installation Slack delivered the
// event for via authorizations[0].team_id against SLACK_WORKSPACE_ID.
//
// First release defaults to observe mode (logs WOULD REFUSE and counts, refuses
// nothing). SLACK_INSTALL_CHECK=enforce arms only after auth.test on
// SLACK_BOT_TOKEN proves team_id == SLACK_WORKSPACE_ID; while not armed,
// enforce falls back to observe and marks /healthz degraded.

const (
	installCheckModeEnv       = "SLACK_INSTALL_CHECK"
	installCheckEnterpriseEnv = "SLACK_ENTERPRISE_ID"
	installCheckDirEnv        = "SLACK_INSTALL_CHECK_DIR"
	installCheckArmRetryEnv   = "SLACK_INSTALL_CHECK_ARM_RETRY"
	installCheckRetentionEnv  = "SLACK_INSTALL_CHECK_RETENTION_DAYS"

	installCheckObserve = "observe"
	installCheckEnforce = "enforce"

	installVerdictOwn           = "OWN"
	installVerdictOwnOrg        = "OWN-ORG"
	installVerdictOwnReplay     = "OWN-REPLAY"
	installVerdictOwnByEnvelope = "OWN-BY-ENVELOPE"
	installVerdictForeign       = "FOREIGN"
	installVerdictUnproven      = "UNPROVEN"

	installCheckLogInterval          = time.Minute
	installCheckOwnViaAuthDailyCap   = 20
	installCheckUnprovenMailInterval = time.Hour
	installCheckForeignMailInterval  = 24 * time.Hour
	// installCheckMailsPerHour caps the operator mail of both verdicts in
	// any rolling hour, on top of each key's own interval (gp-331c item 4).
	// It also bounds the send queue: no more than this many mails can be
	// queued in an hour.
	installCheckMailsPerHour = 6
	// installCheckMailLimitsFile keeps the mail limits, and every mail
	// decided but not yet sent, across a restart, in the record folder;
	// retention never touches it.
	installCheckMailLimitsFile = "mail-limits.json"

	installCheckDefaultRetentionDays = 30

	installCheckDefaultArmRetry = 5 * time.Second
	installCheckMaxArmRetry     = 60 * time.Second
	installCheckAuthTestTimeout = 10 * time.Second
	installCheckStartArmTimeout = 5 * time.Second

	installCheckMaxLogKeys       = 1024
	installCheckMaxDailyChannels = 4096
)

// installCheckHealth publishes the process-wide install check state and
// counters on /healthz when wired by production main(). Nil in bare unit tests
// so the two-line /healthz contract stays unchanged unless main() wired it.
var installCheckHealth atomic.Pointer[installChecker]

type installCheckArmResult int

const (
	installArmArmed installCheckArmResult = iota
	installArmMismatch
	installArmRetry
)

type installCheckLogKey struct {
	action   string
	verdict  string
	authTeam string
	teamID   string
	apiAppID string
}

type installCheckLogBucket struct {
	lastLogged time.Time
	suppressed uint64
}

// installCheckEventMeta holds ONLY bounded metadata extracted from env.Event
// for fields-only logging, JSONL records, and operator mail. Never used for
// the verdict comparison and never reads message text, user names, or blocks.
type installCheckEventMeta struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	ChannelType string `json:"channel_type"`
	Channel     string `json:"channel"`
	TS          string `json:"ts"`
	DeletedTS   string `json:"deleted_ts"`
	EventTS     string `json:"event_ts"`
	Team        string `json:"team"`
	UserTeam    string `json:"user_team"`
	Item        struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	} `json:"item"`
}

func parseInstallCheckEventMeta(raw json.RawMessage) installCheckEventMeta {
	var m installCheckEventMeta
	if len(raw) == 0 {
		return m
	}
	_ = json.Unmarshal(raw, &m)
	if m.Channel == "" && m.Item.Channel != "" {
		m.Channel = m.Item.Channel
	}
	if m.TS == "" {
		switch {
		case m.Item.TS != "":
			m.TS = m.Item.TS
		case m.DeletedTS != "":
			m.TS = m.DeletedTS
		case m.EventTS != "":
			m.TS = m.EventTS
		}
	}
	return m
}

// installCheckRecord is the fields-only JSONL record written under
// <city>/.gc/slack/install-check/YYYYMMDD.jsonl (0600 in 0700 dir) on each
// refusal under armed enforce mode. No message text or user names belong here.
type installCheckRecord struct {
	RecordedAt        time.Time `json:"recorded_at"`
	Action            string    `json:"action"`
	Verdict           string    `json:"verdict"`
	EventID           string    `json:"event_id,omitempty"`
	Type              string    `json:"type,omitempty"`
	Subtype           string    `json:"subtype,omitempty"`
	ChannelType       string    `json:"channel_type,omitempty"`
	Channel           string    `json:"channel,omitempty"`
	TS                string    `json:"ts,omitempty"`
	AuthTeam          string    `json:"auth_team,omitempty"`
	AuthEnterprise    string    `json:"auth_enterprise,omitempty"`
	EnterpriseInstall bool      `json:"enterprise_install"`
	TeamID            string    `json:"team_id,omitempty"`
	APIAppID          string    `json:"api_app_id,omitempty"`
	ExtShared         bool      `json:"ext_shared"`
	ContextTeam       string    `json:"context_team,omitempty"`
	EventTeam         string    `json:"event_team,omitempty"`
	UserTeam          string    `json:"user_team,omitempty"`
	Transport         string    `json:"transport,omitempty"`
	// Malformed names the install fields that came in a JSON type Slack
	// does not document (gp-331c item 1), comma-separated.
	Malformed     string `json:"malformed,omitempty"`
	PayloadSHA256 string `json:"payload_sha256"`
}

type slackAuthTestResponse struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	TeamID string `json:"team_id,omitempty"`
	UserID string `json:"user_id,omitempty"`
	BotID  string `json:"bot_id,omitempty"`
}

type installChecker struct {
	mode            string
	workspaceID     string
	enterpriseID    string
	botToken        string
	recordDir       string
	cityName        string
	operatorCity    string
	mailBin         string
	operatorContext string
	operatorAgent   string
	armRetryBase    time.Duration
	retentionDays   int

	armed       atomic.Bool
	armInitOnce sync.Once

	refusedTotal       atomic.Uint64
	wouldRefuseTotal   atomic.Uint64
	ownByEnvelopeTotal atomic.Uint64

	mu                sync.Mutex
	lastArmErr        string
	logBuckets        map[installCheckLogKey]*installCheckLogBucket
	ownAuthDay        string
	ownAuthPerChannel map[string]int
	unprovenMailLast  map[string]time.Time
	foreignMailLast   map[string]time.Time
	// mailStateRead marks the one read of mail-limits.json (at start, or at
	// the first mail decision), and mailStateDir is where it lives.
	// mailQueue, mailCurrent and mailSending are the one sender's queue, the
	// mail it is sending, and whether it runs (gp-331c item 4). All under mu.
	mailStateRead bool
	mailStateDir  string
	mailQueue     []installCheckMail
	mailCurrent   *installCheckMail
	mailSending   bool

	recordMu   sync.Mutex
	prunedDay  string // under recordMu: the UTC day retention last ran for
	mailWG     sync.WaitGroup
	now        func() time.Time
	httpClient *http.Client
	mailSend   func(ctx context.Context, localKey, remoteKey, subject, body string)
}

func newInstallChecker(cfg config) *installChecker {
	mode := cfg.installCheckMode
	if mode == "" {
		mode = installCheckObserve
	}
	retryBase := cfg.installCheckArmRetry
	if retryBase <= 0 {
		retryBase = installCheckDefaultArmRetry
	}
	retention := cfg.installCheckRetentionDays
	if retention <= 0 {
		retention = installCheckDefaultRetentionDays
	}
	recordDir := cfg.installCheckDir
	if recordDir == "" {
		recordDir = companyStateDirDefault(cfg.cityPath, "install-check")
	}
	agent := os.Getenv("NEVER_SILENT_OPERATOR_AGENT")
	if agent == "" {
		agent = "mayor"
	}
	ic := &installChecker{
		mode:              mode,
		workspaceID:       cfg.accountID,
		enterpriseID:      cfg.slackEnterpriseID,
		botToken:          cfg.slackBotToken,
		recordDir:         recordDir,
		cityName:          cfg.cityName,
		operatorCity:      cfg.operatorMailCity(),
		mailBin:           localMailBinary(),
		operatorContext:   os.Getenv("NEVER_SILENT_OPERATOR_CONTEXT"),
		operatorAgent:     agent,
		armRetryBase:      retryBase,
		retentionDays:     retention,
		logBuckets:        make(map[installCheckLogKey]*installCheckLogBucket),
		ownAuthPerChannel: make(map[string]int),
		unprovenMailLast:  make(map[string]time.Time),
		foreignMailLast:   make(map[string]time.Time),
		now:               time.Now,
		httpClient:        &http.Client{Timeout: installCheckAuthTestTimeout},
	}
	ic.mailSend = ic.defaultMailSend
	return ic
}

func (c *installChecker) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// installFieldsJSON is the install check's own view of an envelope's body.
// Every field is raw, so no JSON type can fail the decode; readInstallFields
// judges each one. Field names match as encoding/json matches the strict
// envelope (case-insensitively), so both decodes see the same keys.
type installFieldsJSON struct {
	Authorizations []struct {
		EnterpriseID        json.RawMessage `json:"enterprise_id"`
		TeamID              json.RawMessage `json:"team_id"`
		IsEnterpriseInstall json.RawMessage `json:"is_enterprise_install"`
	} `json:"authorizations"`
	IsExtSharedChannel json.RawMessage `json:"is_ext_shared_channel"`
	ContextTeamID      json.RawMessage `json:"context_team_id"`
}

// readInstallFields fills the five install fields of a verified envelope from
// its raw body, apart from the envelope's strict decode (gp-331c item 1). A
// field that is absent or null reads as empty. A field in a JSON type Slack
// does not document reads as empty too and is named in env.installMalformed;
// for an authorization field evaluateInstallCheck then answers UNPROVEN. The
// event is never refused a 200 for any of them.
func readInstallFields(env *slackEventEnvelope, raw []byte) {
	var f installFieldsJSON
	if err := json.Unmarshal(raw, &f); err != nil {
		// The strict decode accepted this body, so this cannot happen short
		// of a decoder change; the authorization is then unreadable.
		env.installMalformed = append(env.installMalformed, "authorizations")
		return
	}
	for i := range env.Authorizations {
		if i >= len(f.Authorizations) {
			break
		}
		a, path := &env.Authorizations[i], fmt.Sprintf("authorizations[%d].", i)
		var ok bool
		if a.EnterpriseID, ok = readInstallString(f.Authorizations[i].EnterpriseID); !ok {
			env.installMalformed = append(env.installMalformed, path+"enterprise_id")
		}
		if a.TeamID, ok = readInstallString(f.Authorizations[i].TeamID); !ok {
			env.installMalformed = append(env.installMalformed, path+"team_id")
		}
		if a.IsEnterpriseInstall, ok = readInstallBool(f.Authorizations[i].IsEnterpriseInstall); !ok {
			env.installMalformed = append(env.installMalformed, path+"is_enterprise_install")
		}
	}
	var ok bool
	if env.IsExtSharedChannel, ok = readInstallBool(f.IsExtSharedChannel); !ok {
		env.installMalformed = append(env.installMalformed, "is_ext_shared_channel")
	}
	if env.ContextTeamID, ok = readInstallString(f.ContextTeamID); !ok {
		env.installMalformed = append(env.installMalformed, "context_team_id")
	}
}

func installFieldAbsent(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

// readInstallString reads a JSON string; ok is false for any other type.
func readInstallString(raw json.RawMessage) (string, bool) {
	if installFieldAbsent(raw) {
		return "", true
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	return v, true
}

// readInstallBool reads a JSON boolean; ok is false for any other type.
func readInstallBool(raw json.RawMessage) (bool, bool) {
	if installFieldAbsent(raw) {
		return false, true
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, false
	}
	return v, true
}

// installAuthorizationMalformed reports whether an authorization field came in
// a JSON type Slack does not document. Such an authorization proves nothing,
// either way.
func installAuthorizationMalformed(env slackEventEnvelope) bool {
	for _, field := range env.installMalformed {
		if strings.HasPrefix(field, "authorizations") {
			return true
		}
	}
	return false
}

// evaluateInstallCheck implements the section 4 rule as a pure function of the
// verified envelope, configured workspace W, and optional enterprise ID E.
// Never consults event.team, event.user_team, source_team, or context_team_id,
// and never consults envelope team_id when an authorization carries a team_id
// (or an org id with an org install).
func evaluateInstallCheck(env slackEventEnvelope, workspaceID, enterpriseID string) (string, slackEventAuthorization) {
	var firstAuth slackEventAuthorization
	if len(env.Authorizations) > 0 {
		firstAuth = env.Authorizations[0]
	}
	// Backfill replays are built from conversations.history fetched with the
	// adapter's own bot token and are our own installation by construction.
	if env.replayed {
		return installVerdictOwnReplay, firstAuth
	}
	// UNPROVEN: an authorization field in a JSON type Slack does not document
	// (gp-331c item 1). What it names cannot be read, so it proves neither
	// this installation nor another, and the envelope does not decide past it.
	if installAuthorizationMalformed(env) {
		return installVerdictUnproven, firstAuth
	}
	// OWN: any authorization entry names W.
	if workspaceID != "" {
		for _, a := range env.Authorizations {
			if a.TeamID == workspaceID {
				return installVerdictOwn, a
			}
		}
	}
	// OWN-ORG: SLACK_ENTERPRISE_ID is set and an authorization names that
	// org: an org-wide install, or a workspace-level install on any workspace
	// of the org (gp-331c D2). The setting says the whole org is this box's.
	if enterpriseID != "" {
		for _, a := range env.Authorizations {
			if a.EnterpriseID == enterpriseID {
				return installVerdictOwnOrg, a
			}
		}
	}
	// FOREIGN: an authorization explicitly names another team, or an org
	// install of an org SLACK_ENTERPRISE_ID does not name. The org install
	// stays FOREIGN even under this workspace's envelope team (gp-331c D1):
	// the authorization outranks the envelope, as for a named team.
	for _, a := range env.Authorizations {
		if a.TeamID != "" || (a.IsEnterpriseInstall && a.EnterpriseID != "") {
			return installVerdictForeign, a
		}
	}
	// OWN-BY-ENVELOPE: no authorization, or its team_id is null/empty, and T == W.
	if workspaceID != "" && env.TeamID == workspaceID {
		return installVerdictOwnByEnvelope, firstAuth
	}
	// UNPROVEN: no A, and T != W or absent.
	return installVerdictUnproven, firstAuth
}

// healthState reports the /healthz install_check=... value.
func (c *installChecker) healthState() string {
	if c == nil || c.mode != installCheckEnforce {
		return installCheckObserve
	}
	if c.armed.Load() {
		return installCheckEnforce
	}
	return "not-armed"
}

// degradedReason reports an advisory X-GC-Health-Reason when enforce was
// requested but auth.test has not armed it.
func (c *installChecker) degradedReason() string {
	if c == nil || c.mode != installCheckEnforce || c.armed.Load() {
		return ""
	}
	c.mu.Lock()
	errText := c.lastArmErr
	c.mu.Unlock()
	if errText != "" {
		return "install_check=not-armed (" + errText + ")"
	}
	return "install_check=not-armed (awaiting auth.test)"
}

// healthzDetail renders the /healthz status and counters line. Nil receiver
// produces nothing so bare unit tests keep their two-line /healthz shape.
func (c *installChecker) healthzDetail() string {
	if c == nil {
		return ""
	}
	return fmt.Sprintf(
		"install_check=%s install_check_refused_total=%d install_check_would_refuse_total=%d install_check_own_by_envelope_total=%d\n",
		c.healthState(),
		c.refusedTotal.Load(),
		c.wouldRefuseTotal.Load(),
		c.ownByEnvelopeTotal.Load(),
	)
}

func (c *installChecker) setLastArmErr(msg string) {
	c.mu.Lock()
	c.lastArmErr = msg
	c.mu.Unlock()
}

// callAuthTest queries Slack's auth.test endpoint using SLACK_BOT_TOKEN.
func (c *installChecker) callAuthTest(ctx context.Context) (slackAuthTestResponse, error) {
	var out slackAuthTestResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(slackAPIBase, "/")+"/auth.test", nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+c.botToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("http %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("decode auth.test: %w", err)
	}
	if !out.OK {
		if out.Error != "" {
			return out, errors.New(out.Error)
		}
		return out, errors.New("ok=false")
	}
	if out.TeamID == "" {
		return out, errors.New("empty team_id in auth.test response")
	}
	return out, nil
}

// armOnce runs one auth.test check to prove SLACK_WORKSPACE_ID matches
// SLACK_BOT_TOKEN's workspace. Enforce arms only on exact match.
func (c *installChecker) armOnce(ctx context.Context) installCheckArmResult {
	if c == nil || c.mode != installCheckEnforce {
		return installArmArmed
	}
	if c.armed.Load() {
		return installArmArmed
	}
	if c.workspaceID == "" {
		msg := "SLACK_WORKSPACE_ID is empty"
		c.setLastArmErr(msg)
		log.Printf("WARN: slack install check: enforce NOT ARMED — %s; running in observe mode", msg)
		return installArmMismatch
	}
	if c.botToken == "" {
		msg := "SLACK_BOT_TOKEN is empty"
		c.setLastArmErr(msg)
		log.Printf("WARN: slack install check: enforce NOT ARMED — %s; running in observe mode", msg)
		return installArmMismatch
	}
	resp, err := c.callAuthTest(ctx)
	if err != nil {
		msg := fmt.Sprintf("auth.test failed: %v", err)
		c.setLastArmErr(msg)
		log.Printf("WARN: slack install check: enforce NOT ARMED — %s; running in observe mode and retrying", msg)
		return installArmRetry
	}
	if resp.TeamID != c.workspaceID {
		msg := fmt.Sprintf("auth.test team_id=%s does not match SLACK_WORKSPACE_ID=%s",
			clipTeamIDForLog(resp.TeamID), clipTeamIDForLog(c.workspaceID))
		c.setLastArmErr(msg)
		log.Printf("WARN: slack install check: enforce NOT ARMED — %s; running in observe mode", msg)
		return installArmMismatch
	}
	c.setLastArmErr("")
	c.armed.Store(true)
	log.Printf("slack install check: enforce ARMED (auth.test verified team_id=%q == SLACK_WORKSPACE_ID)",
		clipTeamIDForLog(resp.TeamID))
	return installArmArmed
}

// startArming runs the startup auth.test check synchronously once and, on a
// transient failure, spawns a bounded-backoff retry goroutine tied to ctx.
// main() calls it before any handler is built, and right after it the company
// gateway's startSwitchboard, which asks auth.test too, at every start. It also
// applies the record folder's retention and sends any operator mail an earlier
// process left unsent, in either mode.
func (c *installChecker) startArming(ctx context.Context) {
	if c == nil {
		return
	}
	c.armInitOnce.Do(func() {
		c.pruneRecords(c.recordDir)
		c.resumeMail()
		if c.mode != installCheckEnforce {
			log.Printf("slack install check: mode=observe workspace=%q enterprise=%q dir=%q",
				clipTeamIDForLog(c.workspaceID), clipTeamIDForLog(c.enterpriseID), c.recordDir)
			return
		}
		initCtx, cancel := context.WithTimeout(ctx, installCheckStartArmTimeout)
		res := c.armOnce(initCtx)
		cancel()
		if res == installArmRetry {
			go c.runArmRetry(ctx)
		}
	})
}

func (c *installChecker) runArmRetry(ctx context.Context) {
	delay := c.armRetryBase
	if delay <= 0 {
		delay = installCheckDefaultArmRetry
	}
	for {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if c.armOnce(ctx) != installArmRetry {
			return
		}
		delay *= 2
		if delay > installCheckMaxArmRetry {
			delay = installCheckMaxArmRetry
		}
	}
}

// check evaluates one verified legacy-bound event_callback envelope. It returns
// true if legacy dispatch should proceed, or false if the event is refused
// under armed enforce mode (caller answers 200 with an empty body and returns).
func (c *installChecker) check(cfg config, r *http.Request, env slackEventEnvelope, rawBody []byte) bool {
	if c == nil {
		return true
	}
	workspaceID := cfg.accountID
	if workspaceID == "" {
		workspaceID = c.workspaceID
	}
	enterpriseID := cfg.slackEnterpriseID
	if enterpriseID == "" {
		enterpriseID = c.enterpriseID
	}
	mode := cfg.installCheckMode
	if mode == "" {
		mode = c.mode
	}
	recordDir := cfg.installCheckDir
	if recordDir == "" {
		recordDir = c.recordDir
	}

	verdict, auth := evaluateInstallCheck(env, workspaceID, enterpriseID)
	transport := trustedTransportName(r)
	if transport == "" {
		transport = "http"
	}

	switch verdict {
	case installVerdictOwnReplay:
		return true
	case installVerdictOwn:
		if env.TeamID != workspaceID || env.IsExtSharedChannel {
			meta := parseInstallCheckEventMeta(env.Event)
			c.logOwnViaAuthorization(verdict, env, auth, meta, transport)
		}
		return true
	case installVerdictOwnOrg:
		meta := parseInstallCheckEventMeta(env.Event)
		c.logOwnViaAuthorization(verdict, env, auth, meta, transport)
		return true
	case installVerdictOwnByEnvelope:
		c.ownByEnvelopeTotal.Add(1)
		return true
	case installVerdictForeign, installVerdictUnproven:
		meta := parseInstallCheckEventMeta(env.Event)
		if mode != installCheckEnforce || !c.armed.Load() {
			c.wouldRefuseTotal.Add(1)
			c.logRefusalOrObserve("WOULD REFUSE", verdict, env, auth, meta, transport)
			return true
		}
		c.refusedTotal.Add(1)
		c.logRefusalOrObserve("REFUSED", verdict, env, auth, meta, transport)
		recPath := c.writeRecord(recordDir, verdict, env, auth, meta, transport, rawBody)
		c.maybeNotifyOperator(cfg, verdict, env, auth, meta, workspaceID, enterpriseID, recordDir, recPath)
		return false
	default:
		return true
	}
}

func formatInstallCheckLine(action, verdict string, env slackEventEnvelope, auth slackEventAuthorization, meta installCheckEventMeta, transport string) string {
	line := fmt.Sprintf(
		"slack install check: %s verdict=%s event_id=%q type=%q subtype=%q channel_type=%q channel=%q ts=%q auth_team=%q auth_enterprise=%q enterprise_install=%t team_id=%q api_app_id=%q ext_shared=%t context_team=%q event_team=%q user_team=%q transport=%q",
		action,
		verdict,
		clipTeamIDForLog(env.EventID),
		clipTeamIDForLog(meta.Type),
		clipTeamIDForLog(meta.Subtype),
		clipTeamIDForLog(meta.ChannelType),
		clipTeamIDForLog(meta.Channel),
		clipTeamIDForLog(meta.TS),
		clipTeamIDForLog(auth.TeamID),
		clipTeamIDForLog(auth.EnterpriseID),
		auth.IsEnterpriseInstall,
		clipTeamIDForLog(env.TeamID),
		clipTeamIDForLog(env.APIAppID),
		env.IsExtSharedChannel,
		clipTeamIDForLog(env.ContextTeamID),
		clipTeamIDForLog(meta.Team),
		clipTeamIDForLog(meta.UserTeam),
		clipTeamIDForLog(transport),
	)
	if len(env.installMalformed) > 0 {
		line += fmt.Sprintf(" malformed=%q", strings.Join(env.installMalformed, ","))
	}
	return line
}

// logRefusalOrObserve logs the full fields-only line the first time for each
// (action, verdict, auth_team, team_id, api_app_id), then at most one counting
// line per minute for that tuple.
func (c *installChecker) logRefusalOrObserve(action, verdict string, env slackEventEnvelope, auth slackEventAuthorization, meta installCheckEventMeta, transport string) {
	now := c.currentTime()
	key := installCheckLogKey{
		action:   action,
		verdict:  verdict,
		authTeam: clipTeamIDForLog(auth.TeamID),
		teamID:   clipTeamIDForLog(env.TeamID),
		apiAppID: clipTeamIDForLog(env.APIAppID),
	}

	c.mu.Lock()
	b, exists := c.logBuckets[key]
	if !exists {
		if len(c.logBuckets) >= installCheckMaxLogKeys {
			for k, v := range c.logBuckets {
				if now.Sub(v.lastLogged) >= installCheckLogInterval {
					delete(c.logBuckets, k)
				}
			}
			if len(c.logBuckets) >= installCheckMaxLogKeys {
				key = installCheckLogKey{action: action, verdict: verdict, authTeam: "*overflow*"}
				b, exists = c.logBuckets[key]
			}
		}
	}
	if !exists {
		c.logBuckets[key] = &installCheckLogBucket{lastLogged: now}
		c.mu.Unlock()
		log.Print(formatInstallCheckLine(action, verdict, env, auth, meta, transport))
		return
	}
	if now.Sub(b.lastLogged) < installCheckLogInterval {
		b.suppressed++
		c.mu.Unlock()
		return
	}
	count := b.suppressed + 1
	b.suppressed = 0
	b.lastLogged = now
	c.mu.Unlock()
	log.Printf("%s count=%d", formatInstallCheckLine(action, verdict, env, auth, meta, transport), count)
}

// logOwnViaAuthorization logs the first 20 OWN-via-authorization (Slack Connect
// or mismatched envelope team_id) lines per channel per UTC day.
func (c *installChecker) logOwnViaAuthorization(verdict string, env slackEventEnvelope, auth slackEventAuthorization, meta installCheckEventMeta, transport string) {
	now := c.currentTime().UTC()
	day := now.Format("20060102")
	ch := clipTeamIDForLog(meta.Channel)

	c.mu.Lock()
	if c.ownAuthDay != day {
		c.ownAuthDay = day
		c.ownAuthPerChannel = make(map[string]int)
	}
	if _, ok := c.ownAuthPerChannel[ch]; !ok && len(c.ownAuthPerChannel) >= installCheckMaxDailyChannels {
		c.mu.Unlock()
		return
	}
	c.ownAuthPerChannel[ch]++
	n := c.ownAuthPerChannel[ch]
	c.mu.Unlock()

	if n <= installCheckOwnViaAuthDailyCap {
		log.Print(formatInstallCheckLine("OWN via authorization", verdict, env, auth, meta, transport))
	}
}

// writeRecord appends one fields-only JSON line to
// <recordDir>/YYYYMMDD.jsonl (0600 in a 0700 folder) and returns the path.
func (c *installChecker) writeRecord(recordDir, verdict string, env slackEventEnvelope, auth slackEventAuthorization, meta installCheckEventMeta, transport string, rawBody []byte) string {
	if recordDir == "" {
		return ""
	}
	now := c.currentTime().UTC()
	sum := sha256.Sum256(rawBody)
	rec := installCheckRecord{
		RecordedAt:        now,
		Action:            "REFUSED",
		Verdict:           verdict,
		EventID:           clipTeamIDForLog(env.EventID),
		Type:              clipTeamIDForLog(meta.Type),
		Subtype:           clipTeamIDForLog(meta.Subtype),
		ChannelType:       clipTeamIDForLog(meta.ChannelType),
		Channel:           clipTeamIDForLog(meta.Channel),
		TS:                clipTeamIDForLog(meta.TS),
		AuthTeam:          clipTeamIDForLog(auth.TeamID),
		AuthEnterprise:    clipTeamIDForLog(auth.EnterpriseID),
		EnterpriseInstall: auth.IsEnterpriseInstall,
		TeamID:            clipTeamIDForLog(env.TeamID),
		APIAppID:          clipTeamIDForLog(env.APIAppID),
		ExtShared:         env.IsExtSharedChannel,
		ContextTeam:       clipTeamIDForLog(env.ContextTeamID),
		EventTeam:         clipTeamIDForLog(meta.Team),
		UserTeam:          clipTeamIDForLog(meta.UserTeam),
		Transport:         clipTeamIDForLog(transport),
		Malformed:         strings.Join(env.installMalformed, ","),
		PayloadSHA256:     hex.EncodeToString(sum[:]),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		log.Printf("slack install check: marshal record: %v", err)
		return ""
	}
	data = append(data, '\n')

	c.recordMu.Lock()
	defer c.recordMu.Unlock()
	if day := now.Format("20060102"); c.prunedDay != day {
		c.pruneRecordsLocked(recordDir, now)
	}
	if err := os.MkdirAll(recordDir, 0o700); err != nil {
		log.Printf("slack install check: mkdir %q: %v", recordDir, err)
		return ""
	}
	path := filepath.Join(recordDir, now.Format("20060102")+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		log.Printf("slack install check: open %q: %v", path, err)
		return ""
	}
	info, err := f.Stat()
	if err == nil && info.Size() > 0 {
		var last [1]byte
		if _, rerr := f.ReadAt(last[:], info.Size()-1); rerr == nil && last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		log.Printf("slack install check: write %q: %v", path, err)
		return ""
	}
	if closeErr != nil {
		log.Printf("slack install check: close %q: %v", path, closeErr)
	}
	return path
}

// pruneRecords applies the retention at start (gp-331c item 3).
func (c *installChecker) pruneRecords(recordDir string) {
	c.recordMu.Lock()
	defer c.recordMu.Unlock()
	c.pruneRecordsLocked(recordDir, c.currentTime().UTC())
}

// pruneRecordsLocked deletes the record files older than the retention: those
// named YYYYMMDD.jsonl whose day is before the last retentionDays UTC days,
// today included. It judges by the name alone and touches no other file. A run
// that deleted any says so in one line. Caller holds recordMu; the day is then
// done until the next one.
func (c *installChecker) pruneRecordsLocked(recordDir string, now time.Time) {
	now = now.UTC()
	c.prunedDay = now.Format("20060102")
	if recordDir == "" {
		return
	}
	days := c.retentionDays
	if days <= 0 {
		days = installCheckDefaultRetentionDays
	}
	cutoff := now.AddDate(0, 0, -(days - 1)).Format("20060102")
	entries, err := os.ReadDir(recordDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("slack install check: retention: read %q: %v", recordDir, err)
		}
		return
	}
	deleted, oldest, newest := 0, "", ""
	for _, e := range entries { // by name, so by day
		name := e.Name()
		day, ok := strings.CutSuffix(name, ".jsonl")
		if !ok || len(day) != 8 || !e.Type().IsRegular() {
			continue
		}
		if _, err := time.Parse("20060102", day); err != nil || day >= cutoff {
			continue
		}
		if err := os.Remove(filepath.Join(recordDir, name)); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				log.Printf("slack install check: retention: remove %q: %v", name, err)
			}
			continue
		}
		if deleted == 0 {
			oldest = name
		}
		newest = name
		deleted++
	}
	if deleted > 0 {
		log.Printf("slack install check: retention: deleted %d record file(s), oldest %s, newest %s", deleted, oldest, newest)
	}
}

// installCheckMail is one operator mail decided and not yet sent. It is
// kept in mail-limits.json until its send has run, so a stop never loses it.
type installCheckMail struct {
	LocalKey  string `json:"local_key"`
	RemoteKey string `json:"remote_key"`
	Subject   string `json:"subject"`
	Body      string `json:"body"`

	eventWG *sync.WaitGroup
}

// installCheckMailState is mail-limits.json: when each key's mail was decided,
// and the mails decided but not yet sent (the one in flight first).
type installCheckMailState struct {
	Unproven map[string]time.Time `json:"unproven"`
	Foreign  map[string]time.Time `json:"foreign"`
	Unsent   []installCheckMail   `json:"unsent,omitempty"`
}

func (c *installChecker) maybeNotifyOperator(cfg config, verdict string, env slackEventEnvelope, auth slackEventAuthorization, meta installCheckEventMeta, workspaceID, enterpriseID, recordDir, recPath string) {
	now := c.currentTime().UTC()
	cityLabel := c.cityName
	if cityLabel == "" {
		cityLabel = cfg.cityName
	}
	if cityLabel == "" {
		cityLabel = "slack"
	}

	ch := clipTeamIDForLog(meta.Channel)
	if ch == "" {
		ch = "(unknown)"
	}
	ts := clipTeamIDForLog(meta.TS)
	if ts == "" {
		ts = "(unknown)"
	}

	// Each key mails at most once per its interval: an UNPROVEN channel an
	// hour, a FOREIGN authorization team a day.
	var limits map[string]time.Time
	var rateKey string
	var interval time.Duration
	switch verdict {
	case installVerdictUnproven:
		limits, rateKey, interval = c.unprovenMailLast, ch, installCheckUnprovenMailInterval
	case installVerdictForeign:
		rateKey = clipTeamIDForLog(auth.TeamID)
		if rateKey == "" {
			rateKey = clipTeamIDForLog(auth.EnterpriseID)
		}
		if rateKey == "" {
			rateKey = "(unknown)"
		}
		limits, interval = c.foreignMailLast, installCheckForeignMailInterval
	default:
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.readMailStateLocked(recordDir, now)
	if last, ok := limits[rateKey]; ok && now.Sub(last) < interval {
		return
	}
	// And at most installCheckMailsPerHour mails of both verdicts in any
	// rolling hour (gp-331c item 4). A key the cap holds back is not marked,
	// so its next refusal after the hour mails.
	sent := c.mailsInLastHourLocked(now)
	if sent >= installCheckMailsPerHour {
		return
	}
	limits[rateKey] = now
	capNote := ""
	if sent+1 == installCheckMailsPerHour {
		capNote = fmt.Sprintf("\nmail limit: this is install check mail %d this hour, the most an hour sends; until an hour has passed, further refusals are only in the record folder (%s)",
			installCheckMailsPerHour, recordDir)
	}

	var subject, body, localKey, remoteKey string
	switch verdict {
	case installVerdictUnproven:
		bucket := now.Unix() / 3600
		localKey = fmt.Sprintf("slack-install-check:unproven:%s:%d", ingestionDigest(rateKey), bucket)
		remoteKey = fmt.Sprintf("slack-install-check-op:unproven:%s:%d", ingestionDigest(rateKey), bucket)
		subject = fmt.Sprintf("slack: %s: install check refused an unproven event", cityLabel)
		body = fmt.Sprintf(
			"verdict: UNPROVEN\ncity: %s\nchannel: %s\nts: %s\nevent_id: %s\ntype: %s\nteam_id: %s\napi_app_id: %s\nrecord: %s\nread channel %s at ts %s in Slack by hand",
			cityLabel, ch, ts,
			clipTeamIDForLog(env.EventID), clipTeamIDForLog(meta.Type),
			clipTeamIDForLog(env.TeamID), clipTeamIDForLog(env.APIAppID),
			recPath, ch, ts,
		)
		if len(env.installMalformed) > 0 {
			body += "\nmalformed: " + strings.Join(env.installMalformed, ",") + " (a JSON type Slack does not document)"
		}

	case installVerdictForeign:
		day := now.Format("20060102")
		localKey = fmt.Sprintf("slack-install-check:foreign:%s:%s", ingestionDigest(rateKey), day)
		remoteKey = fmt.Sprintf("slack-install-check-op:foreign:%s:%s", ingestionDigest(rateKey), day)
		subject = fmt.Sprintf("slack: %s: install check refused an event from another installation", cityLabel)
		body = fmt.Sprintf(
			"verdict: FOREIGN\ncity: %s\nauth_team: %s\nauth_enterprise: %s\nenterprise_install: %t\nconfigured_workspace: %s\napi_app_id: %s\nchannel: %s\nts: %s\nrecord: %s\nthis app is installed in workspace %s, which this adapter does not serve",
			cityLabel,
			clipTeamIDForLog(auth.TeamID), clipTeamIDForLog(auth.EnterpriseID), auth.IsEnterpriseInstall,
			clipTeamIDForLog(workspaceID), clipTeamIDForLog(env.APIAppID),
			ch, ts, recPath, rateKey,
		)
		// An authorization inside an Enterprise Grid org is admitted by
		// SLACK_ENTERPRISE_ID when that org is this box's (gp-331c D1, D2).
		if org := clipTeamIDForLog(auth.EnterpriseID); org != "" && enterpriseID == "" {
			body += fmt.Sprintf("\nif org %s is this box's own Enterprise Grid org, set SLACK_ENTERPRISE_ID=%s"+
				"\nset it only when every installation of this app inside that org is this adapter's: events for any of them are then admitted (OWN-ORG)", org, org)
		}
	}
	body += capNote

	// The key's mark and the unsent mail are saved together, before the
	// sender takes it: a stop from here on leaves the mail to the next
	// process (gp-331c gate r1), never a mark with no mail.
	c.queueMailLocked(installCheckMail{LocalKey: localKey, RemoteKey: remoteKey, Subject: subject, Body: body, eventWG: cfg.eventWG})
	c.writeMailStateLocked()
}

// queueMailLocked hands one mail to the one sender, first in first sent: a
// burst never starts more than one gc mail send (gp-331c item 4). The hourly
// cap bounds the queue. Caller holds mu.
func (c *installChecker) queueMailLocked(m installCheckMail) {
	c.mailWG.Add(1)
	if m.eventWG != nil {
		m.eventWG.Add(1)
	}
	c.mailQueue = append(c.mailQueue, m)
	if !c.mailSending {
		c.mailSending = true
		go c.sendQueuedMail()
	}
}

// sendQueuedMail is the one sender: it drains the queue in order and exits
// when it is empty.
func (c *installChecker) sendQueuedMail() {
	for {
		c.mu.Lock()
		if len(c.mailQueue) == 0 {
			c.mailSending = false
			c.mu.Unlock()
			return
		}
		m := c.mailQueue[0]
		c.mailQueue = c.mailQueue[1:]
		c.mailCurrent = &m
		c.mu.Unlock()
		if c.mailSend != nil {
			c.mailSend(context.Background(), m.LocalKey, m.RemoteKey, m.Subject, m.Body)
		}
		// Its send has run: it leaves the unsent list.
		c.mu.Lock()
		c.mailCurrent = nil
		c.writeMailStateLocked()
		c.mu.Unlock()
		if m.eventWG != nil {
			m.eventWG.Done()
		}
		c.mailWG.Done()
	}
}

// mailsInLastHourLocked counts the mails sent in the rolling hour. Every
// key's interval is at least an hour, so each send is one map entry. It also
// drops the entries whose interval has passed. Caller holds mu.
func (c *installChecker) mailsInLastHourLocked(now time.Time) int {
	n := 0
	for _, m := range []struct {
		limits   map[string]time.Time
		interval time.Duration
	}{{c.unprovenMailLast, installCheckUnprovenMailInterval}, {c.foreignMailLast, installCheckForeignMailInterval}} {
		for k, t := range m.limits {
			if now.Sub(t) >= m.interval {
				delete(m.limits, k)
				continue
			}
			if now.Sub(t) < time.Hour {
				n++
			}
		}
	}
	return n
}

// resumeMail reads mail-limits.json at start and sends what an earlier process
// decided and did not send (gp-331c gate r1).
func (c *installChecker) resumeMail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readMailStateLocked(c.recordDir, c.currentTime().UTC())
}

// readMailStateLocked reads mail-limits.json once, at start or at the first
// mail decision, whichever comes first. The limits it holds keep a restart
// inside a key's hour or day from mailing either road again (the remote gc
// does not forward --dedup); each mail it holds as unsent is queued again, so
// a stop between a decision and its send loses nothing. A mail whose send was
// cut off may then go twice, and the local road's --dedup drops the second.
// A missing file is a fresh start; an unreadable one is logged and treated
// as one. Caller holds mu.
func (c *installChecker) readMailStateLocked(recordDir string, now time.Time) {
	if c.mailStateRead || recordDir == "" {
		return
	}
	c.mailStateRead = true
	c.mailStateDir = recordDir
	path := filepath.Join(recordDir, installCheckMailLimitsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var saved installCheckMailState
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		log.Printf("slack install check: mail limits %q unreadable, starting fresh: %v", path, err)
		return
	}
	for _, m := range []struct{ from, into map[string]time.Time }{{saved.Unproven, c.unprovenMailLast}, {saved.Foreign, c.foreignMailLast}} {
		for k, t := range m.from {
			if t.After(now) {
				continue // a clock set back must not silence a key
			}
			if cur, ok := m.into[k]; !ok || t.After(cur) {
				m.into[k] = t
			}
		}
	}
	for _, m := range saved.Unsent {
		c.queueMailLocked(m)
	}
	if len(saved.Unsent) > 0 {
		log.Printf("slack install check: resuming %d operator mail(s) an earlier process decided and did not send", len(saved.Unsent))
	}
}

// writeMailStateLocked replaces mail-limits.json (0600, temp file + rename):
// the limits, and the unsent mails, the one in flight first. A failure is
// logged; the limits and the queue still hold in memory. Caller holds mu.
func (c *installChecker) writeMailStateLocked() {
	if c.mailStateDir == "" {
		return
	}
	state := installCheckMailState{Unproven: c.unprovenMailLast, Foreign: c.foreignMailLast}
	if c.mailCurrent != nil {
		state.Unsent = append(state.Unsent, *c.mailCurrent)
	}
	state.Unsent = append(state.Unsent, c.mailQueue...)
	data, err := json.Marshal(state)
	if err == nil {
		err = companyWriteFileAtomic(filepath.Join(c.mailStateDir, installCheckMailLimitsFile), data)
	}
	if err != nil {
		log.Printf("slack install check: save mail limits: %v", err)
	}
}

// defaultMailSend sends through the dead-letter alarm's road: local mayor mail
// via sendNotifyingOperatorMail, plus the configured remote operator context
// when NEVER_SILENT_OPERATOR_CONTEXT is set.
func (c *installChecker) defaultMailSend(ctx context.Context, localKey, remoteKey, subject, body string) {
	if c.operatorCity != "" {
		if _, err := sendNotifyingOperatorMail(ctx, c.mailBin, c.operatorCity, localKey, subject, body); err != nil {
			log.Printf("slack install check: local operator mail failed key=%q: %v", localKey, err)
		}
	}
	if c.operatorContext != "" {
		limited, cancel := context.WithTimeout(ctx, alarmCommandLimit)
		defer cancel()
		args := []string{
			"mail", "send", "--context", c.operatorContext, c.operatorAgent,
			"--dedup", remoteKey, "--json", "-s", subject, "-m", body,
		}
		if _, err := runOperatorMail(limited, c.mailBin, args); err != nil {
			log.Printf("slack install check: remote operator mail failed key=%q: %v", remoteKey, err)
		}
	}
}

// wait drains in-flight operator mail goroutines (bounded at shutdown).
func (c *installChecker) wait(timeout time.Duration) {
	if c == nil {
		return
	}
	if timeout <= 0 {
		c.mailWG.Wait()
		return
	}
	_ = awaitWaitGroup(&c.mailWG, timeout)
}
