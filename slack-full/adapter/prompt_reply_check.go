package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// prompt_reply_check.go — does a Slack-bound agent's prompt carry the reply
// command the short reply lines rely on?
//
// The company reminder's K1 prints the turn ref alone ("Reply: --turn-ref
// <ref>"); the command around it is in the slack-v0 fragment. A seat whose
// prompt does not compose that fragment, or composes one from before the
// short line, must not lose the command silently, so the gateway asks gc for
// each bound agent's rendered prompt once per adapter run (`gc prime <agent>
// --strict`, the prompt gc starts the agent with) and looks for the
// fragment's own sentence naming the short line. An agent that lacks it, or
// whose check failed or has not finished, gets the whole command on every
// reminder; the adapter logs one line for it and `gc slack company-status`
// lists it.
//
// A session started before the pack moved to this fragment still holds the
// old text: K5, sent on the first delivery to each session after an adapter
// start (and a pack move restarts the adapter), names the whole command.

// promptCompanyReplyMarker is the slack-v0 sentence that explains the short
// company reply line (template-fragments/slack-v0.template.md, "How to
// reply"). TestSlackV0CarriesReplyCommands pins that the fragment keeps it.
const promptCompanyReplyMarker = "A company reminder ends with `Reply: --turn-ref <turn_ref>`"

// promptChannelReplyMarker is the slack-v0 command for a reminder of a
// channel bound to the session, which the compact per-message line
// ("reply-to <ts>") relies on.
const promptChannelReplyMarker = "gc slack reply-current --conversation-id <channel> --reply-to <ts> --body-file <path>"

// promptReplyCheckTimeout bounds one gc prime.
const promptReplyCheckTimeout = 30 * time.Second

// promptReplyResult is one agent's check.
type promptReplyResult struct {
	HasCommand bool      `json:"has_command"`
	Error      string    `json:"error,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// promptReplyCheck caches one check per agent per adapter run. Nil-safe: a
// nil check (bare test gateways) reports no agent as lacking the command.
type promptReplyCheck struct {
	mu      sync.Mutex
	results map[string]promptReplyResult
	pending map[string]bool
	// marker is the fragment text the agent's prompt must carry; path names
	// the reminders that rely on it, for the log line.
	marker, path string
	// render returns the agent's rendered prompt.
	render func(ctx context.Context, agent string) (string, error)
	now    func() time.Time
	// onLacks, when set, runs once for each agent whose check found the
	// marker missing or failed.
	onLacks func(agent string)
}

func newPromptReplyCheck(gcBin, cityPath, marker, path string) *promptReplyCheck {
	return &promptReplyCheck{
		results: make(map[string]promptReplyResult),
		pending: make(map[string]bool),
		marker:  marker,
		path:    path,
		render: func(ctx context.Context, agent string) (string, error) {
			cmd := exec.CommandContext(ctx, gcBin, "prime", agent, "--strict")
			if cityPath != "" {
				cmd.Dir = cityPath
			}
			out, err := cmd.Output()
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && len(bytes.TrimSpace(exitErr.Stderr)) > 0 {
				// gc's own reason (an unknown agent, a city that does not
				// load) instead of a bare exit status.
				err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(exitErr.Stderr))
			}
			return string(out), err
		},
		now: time.Now,
	}
}

// lacksCommand reports whether agent's reminders must carry the whole reply
// command: true when its prompt lacks the marker, when its check failed, and
// while its first check has not finished (which this call starts).
func (c *promptReplyCheck) lacksCommand(agent string) bool {
	if c == nil {
		return false
	}
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return true
	}
	c.mu.Lock()
	res, done := c.results[agent]
	if !done && !c.pending[agent] {
		c.pending[agent] = true
		go c.check(agent)
	}
	c.mu.Unlock()
	return !done || !res.HasCommand
}

// checkAll starts the check for every agent not yet checked, as the gateway
// starts: each result is logged once when it lands.
func (c *promptReplyCheck) checkAll(agents []string) {
	if c == nil {
		return
	}
	for _, agent := range agents {
		c.lacksCommand(agent)
	}
}

func (c *promptReplyCheck) check(agent string) {
	ctx, cancel := context.WithTimeout(context.Background(), promptReplyCheckTimeout)
	defer cancel()
	prompt, err := c.render(ctx, agent)
	res := promptReplyResult{CheckedAt: c.now().UTC()}
	switch {
	case err != nil:
		res.Error = headerSafe(err.Error(), 256)
		log.Printf("%s: reply-command check for agent %s failed (%s); its reminders carry the whole Reply command", c.path, agent, res.Error)
	case strings.TrimSpace(prompt) == "":
		// A suspended city or agent renders nothing: not a prompt to judge.
		res.Error = "gc prime printed no prompt"
		log.Printf("%s: reply-command check for agent %s: gc prime printed no prompt; its reminders carry the whole Reply command", c.path, agent)
	case c.marker != "" && strings.Contains(prompt, c.marker):
		res.HasCommand = true
	default:
		log.Printf("%s: agent %s's prompt lacks the slack-v0 reply command (gc prime %s --strict); its reminders carry the whole Reply command", c.path, agent, agent)
	}
	c.mu.Lock()
	c.results[agent] = res
	delete(c.pending, agent)
	onLacks := c.onLacks
	c.mu.Unlock()
	if !res.HasCommand && onLacks != nil {
		onLacks(agent)
	}
}

// snapshot returns every finished check, for the status endpoint.
func (c *promptReplyCheck) snapshot() map[string]promptReplyResult {
	out := make(map[string]promptReplyResult)
	if c == nil {
		return out
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for agent, res := range c.results {
		out[agent] = res
	}
	return out
}

// boundAgents lists the agents of every company binding in city (the
// adapter's own: a binding with no city or that city's name), sorted and
// unique. gc prime renders this city's agents only.
func (b *CompanyBindings) boundAgents(city string) []string {
	if b == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, bd := range b.byPair {
		if bd == nil || bd.Agent == "" || seen[bd.Agent] || (bd.City != "" && bd.City != city) {
			continue
		}
		seen[bd.Agent] = true
		out = append(out, bd.Agent)
	}
	sort.Strings(out)
	return out
}

// channelReplyGuard is the main session's half of the check. gc picks the
// session a channel reminder reaches (a binding or a default route), so the
// adapter learns each recipient from gc's delivery receipt and checks that
// session's agent once per run. The registered per-message line is one for
// every session: when it is the compact "reply-to <ts>" (the opt-in) and an
// agent lacks the command, the guard registers the whole line again for the
// rest of the run and says so.
type channelReplyGuard struct {
	check *promptReplyCheck
	// templateOf answers the agent (gc template) a session runs.
	templateOf func(sessionID string) (string, error)
	// reregister registers the whole per-message line; retryWaits are the
	// pauses before each further attempt when it fails.
	reregister func() error
	retryWaits []time.Duration

	mu       sync.Mutex
	sessions map[string]bool // session ids already resolved or resolving
	compact  bool            // the registered line is the compact one
	fellBack bool
}

// newChannelReplyGuard starts with no compact line registered: only the
// startup registration (registered) arms the fallback, so an adapter that
// does not register itself (REGISTER_ON_START=false) never registers from
// here either.
func newChannelReplyGuard(cfg config) *channelReplyGuard {
	g := &channelReplyGuard{
		check:      newPromptReplyCheck(localMailBinary(), cfg.cityPath, promptChannelReplyMarker, "channel"),
		sessions:   make(map[string]bool),
		retryWaits: []time.Duration{5 * time.Second, 30 * time.Second},
		templateOf: func(sessionID string) (string, error) {
			return fetchSessionTemplate(cfg, sessionID)
		},
		reregister: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return registerAdapterRequestContext(ctx, cfg, slackReplyInstructionsTemplate, registeredEnvelopeFormat())
		},
	}
	g.check.onLacks = func(agent string) { g.fallBack(agent) }
	return g
}

// registered records the per-message line the startup registration sent.
// Nil-safe.
func (g *channelReplyGuard) registered(template string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.compact = template == slackReplyInstructionsCompactTemplate
	g.mu.Unlock()
}

// observe takes the sessions a delivery receipt names and checks each new
// one's agent, off the delivery path. Nil-safe.
func (g *channelReplyGuard) observe(r deliveryReceipt) {
	if g == nil {
		return
	}
	for _, sid := range r.sessionIDs() {
		g.mu.Lock()
		seen := g.sessions[sid]
		g.sessions[sid] = true
		g.mu.Unlock()
		if seen {
			continue
		}
		go func(sid string) {
			agent, err := g.templateOf(sid)
			if err != nil || strings.TrimSpace(agent) == "" {
				log.Printf("channel: reply-command check: session %s's agent unknown (%v); checked again at its next reminder", sid, err)
				g.mu.Lock()
				delete(g.sessions, sid)
				g.mu.Unlock()
				return
			}
			g.check.lacksCommand(agent)
		}(sid)
	}
}

// fallBack registers the whole per-message line once, when the compact one
// is registered and a recipient's agent lacks the command.
func (g *channelReplyGuard) fallBack(agent string) {
	g.mu.Lock()
	if !g.compact || g.fellBack {
		g.mu.Unlock()
		return
	}
	g.fellBack = true
	g.mu.Unlock()
	// Called off the delivery path (the check's goroutine), so a failed
	// registration is retried here: no later event re-fires it for an
	// agent whose check is already cached.
	err := g.reregister()
	for _, wait := range g.retryWaits {
		if err == nil {
			break
		}
		time.Sleep(wait)
		err = g.reregister()
	}
	if err != nil {
		log.Printf("channel: agent %s lacks the reply command; registering the whole Reply line failed (%v); its reminders carry only reply-to <ts>", agent, err)
		g.mu.Lock()
		g.fellBack = false
		g.mu.Unlock()
		return
	}
	g.mu.Lock()
	g.compact = false
	g.mu.Unlock()
	log.Printf("channel: agent %s lacks the reply command; registered the whole Reply line for the rest of this run", agent)
}

// sessionIDs lists the sessions a delivery receipt names: its target and
// every member, unique.
func (r deliveryReceipt) sessionIDs() []string {
	seen := make(map[string]bool)
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(r.targetSessionID)
	for _, m := range r.members {
		add(m.SessionID)
	}
	return out
}

// fetchSessionTemplate reads the gc template (the agent) a session runs.
func fetchSessionTemplate(cfg config, sessionID string) (string, error) {
	target := fmt.Sprintf("%s/v0/city/%s/session/%s", cfg.gcAPIBase, url.PathEscape(cfg.cityName), url.PathEscape(sessionID))
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-GC-Request", "gc-slack-adapter")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET session: HTTP %d", resp.StatusCode)
	}
	var s struct {
		Template string `json:"template"`
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return "", err
	}
	return s.Template, nil
}

// replyCheckStatus is GET /internal/reply-check: the registered line and
// every agent checked on both paths, for gc slack status, gc slack
// company-status and the pack's doctor check.
type replyCheckStatus struct {
	Registered string                       `json:"registered"`
	FellBack   bool                         `json:"fell_back"`
	Channel    map[string]promptReplyResult `json:"channel"`
	Company    map[string]promptReplyResult `json:"company"`
}

func handleReplyCheck(cfg config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st := replyCheckStatus{Registered: "full", Channel: map[string]promptReplyResult{}, Company: map[string]promptReplyResult{}}
		if g := cfg.channelReplyGuard; g != nil {
			g.mu.Lock()
			if g.compact {
				st.Registered = "compact"
			}
			// Reported once the whole line is registered, not while a
			// registration is still being tried.
			st.FellBack = g.fellBack && !g.compact
			g.mu.Unlock()
			st.Channel = g.check.snapshot()
		}
		if cfg.companyGateway != nil {
			st.Company = cfg.companyGateway.promptCheck.snapshot()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	}
}
