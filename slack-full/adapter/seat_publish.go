package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// seat_publish.go — seat resolution for /publish, /publish-file, and legacy
// own-thread replies (gp-bs9bt).
//
// A "seat" is a named session that dm_bindings.json or company_bindings.json
// maps unambiguously to a single agent present in the loaded company directory
// whose own Slack bot token loads cleanly via loadOwnerBotToken. The adapter
// learns the session's id, name, and alias from gc's session record
// (GET /v0/city/{city}/session/{id}), so every door (publish-to-channel,
// publish via gc or adapter, reply-current, upload via gc or adapter) and
// inbound own_threads resolution share one lookup without changing gc.

type resolvedSeat struct {
	Agent       CompanyAgent
	BotToken    string
	Identifiers []string
	CanonicalID string
	// PostsOnly is true when only a posts-only row names the session: it
	// posts as the agent and its threads do not wake it.
	PostsOnly bool
	// LookupFailed is set on a session that is no seat as far as the adapter
	// can tell: the city has seats, and gc did not say which session this is.
	LookupFailed bool
}

// resolveSessionIdentifiers gathers every known identifier for sessionID
// (the request's id plus any id, session_name, and alias gc's session record
// reports) and returns one canonical identifier for per-message claim keys.
// When gcAPIBase/cityName are unset or gc is unreachable, it degrades cleanly
// to the caller-supplied sessionID alone; failed says that gc gave no answer.
func resolveSessionIdentifiers(cfg config, sessionID string) (identifiers []string, canonicalID string, failed bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, "", false
	}
	seen := make(map[string]bool, 4)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		identifiers = append(identifiers, v)
	}
	add(sessionID)
	canonicalID = canonicalSessionKey(sessionID)

	if strings.TrimSpace(cfg.gcAPIBase) == "" || strings.TrimSpace(cfg.cityName) == "" {
		return identifiers, canonicalID, false
	}
	answer := cfg.sessionIdentities.lookup(cfg, sessionID)
	if !answer.found {
		return identifiers, canonicalID, answer.failed
	}
	rec := answer.rec
	// Corroborate that the returned record actually names sessionID (exact or
	// dot/dunder alias match) before adopting its identifiers.
	reqCanon := canonicalSessionKey(sessionID)
	matches := rec.ID == sessionID ||
		rec.Alias == sessionID ||
		rec.Name == sessionID ||
		(rec.Alias != "" && canonicalSessionKey(rec.Alias) == reqCanon) ||
		(rec.Name != "" && canonicalSessionKey(rec.Name) == reqCanon)
	if !matches {
		return identifiers, canonicalID, false
	}
	if rec.ID != "" {
		add(rec.ID)
		canonicalID = rec.ID
	}
	add(rec.Name)
	add(rec.Alias)
	return identifiers, canonicalID, false
}

// seatAgents returns the agents whose app the rows of this city give to a session
// known by one of wantKeys. postsOnly says that only a posts-only row names it,
// citySeats that the city has rows at all.
func seatAgents(cfg config, wantKeys map[string]bool) (matched map[string]bool, postsOnly, citySeats bool) {
	matched = make(map[string]bool)
	if cfg.companyGateway.dmBindStore != nil {
		if dmb := cfg.companyGateway.dmBindStore.Snapshot(); dmb != nil {
			for _, bd := range dmb.byAgent {
				if bd == nil || bd.Session == "" {
					continue
				}
				if bd.City != "" && bd.City != cfg.cityName {
					continue
				}
				citySeats = true
				if wantKeys[canonicalSessionKey(bd.Session)] {
					matched[bd.Agent] = true
				}
			}
		}
	}
	if cfg.companyGateway.bindStore != nil {
		if cb := cfg.companyGateway.bindStore.Snapshot(); cb != nil {
			for _, bd := range cb.byPair {
				if bd == nil || bd.Session == "" {
					continue
				}
				if bd.City != "" && bd.City != cfg.cityName {
					continue
				}
				citySeats = true
				if wantKeys[canonicalSessionKey(bd.Session)] {
					matched[bd.Agent] = true
				}
			}
		}
	}
	// A row that wakes the session also names its app, so posts-only rows
	// count only for a session no such row names.
	if len(matched) == 0 && cfg.companyGateway.bindStore != nil {
		if cb := cfg.companyGateway.bindStore.Snapshot(); cb != nil {
			citySeats = citySeats || len(cb.postsOnly) > 0
			for key := range wantKeys {
				if agent, ok := cb.postsOnly[key]; ok {
					matched[agent] = true
					postsOnly = true
				}
			}
		}
	}
	return matched, postsOnly, citySeats
}

// resolvePublishSeat resolves sessionID to a seat backed by a loaded directory
// agent and loadable bot token. Missing directory, no matching binding row,
// conflicting rows naming two different agents, or an unloadable token all
// return ok=false so callers behave identically to the switchboard base. When
// that may only be because gc did not answer, LookupFailed is set.
func resolvePublishSeat(cfg config, sessionID string) (resolvedSeat, bool) {
	if cfg.companyGateway == nil || cfg.companyGateway.dirStore == nil {
		return resolvedSeat{}, false
	}
	dir := cfg.companyGateway.dirStore.Snapshot()
	if dir == nil {
		return resolvedSeat{}, false
	}
	ids, canonicalID, lookupFailed := resolveSessionIdentifiers(cfg, sessionID)
	if len(ids) == 0 {
		return resolvedSeat{}, false
	}
	wantKeys := make(map[string]bool, len(ids))
	for _, id := range ids {
		wantKeys[canonicalSessionKey(id)] = true
	}

	matched, postsOnly, citySeats := seatAgents(cfg, wantKeys)
	if len(matched) == 0 {
		return resolvedSeat{LookupFailed: lookupFailed && citySeats}, false
	}
	if len(matched) > 1 {
		agents := make([]string, 0, len(matched))
		for a := range matched {
			agents = append(agents, a)
		}
		sort.Strings(agents)
		log.Printf("WARN: seat resolve: session=%s matched multiple agents %v across dm/company bindings; treating as non-seat",
			sessionID, agents)
		return resolvedSeat{}, false
	}

	var agentName string
	for a := range matched {
		agentName = a
	}
	agent, ok := dir.AgentByName(agentName)
	if !ok || agent == nil {
		return resolvedSeat{}, false
	}
	token, err := loadOwnerBotToken(cfg.seatSecretsDir(), agent.Name)
	if err != nil {
		return resolvedSeat{}, false
	}
	return resolvedSeat{
		Agent:       *agent,
		BotToken:    token,
		Identifiers: ids,
		CanonicalID: canonicalID,
		PostsOnly:   postsOnly,
	}, true
}

// seatSecretsDir is the folder of the seats' own bot tokens.
func (cfg config) seatSecretsDir() string {
	if dir := cfg.companyGateway.secretsDir; dir != "" {
		return dir
	}
	return cfg.companySecretsDir
}

func switchboardAppID(cfg config, resp *slackPostMessageResp) string {
	if id := strings.TrimSpace(cfg.slackAppID); id != "" {
		return id
	}
	if resp != nil {
		if id := strings.TrimSpace(resp.Message.AppID); id != "" {
			return id
		}
	}
	return ""
}

func setReceiptMeta(m *map[string]string, k, v string) {
	if v == "" {
		return
	}
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
}

// sessionIsGCParticipantInRoom reports whether any identifier of a session
// already receives messages for conversationID through gc (an active extmsg
// binding to the session, one to its agent, or an active extmsg group
// participant bead). Lookup errors fail open (false) so a transient gc fault
// never drops a seat's reply.
func sessionIsGCParticipantInRoom(cfg config, identifiers []string, conversationID string) bool {
	if len(identifiers) == 0 || conversationID == "" || strings.TrimSpace(cfg.gcAPIBase) == "" || strings.TrimSpace(cfg.cityName) == "" {
		return false
	}
	for _, id := range identifiers {
		if cfg.bindingCheck != nil {
			if sessionBoundToConversation(cfg, id, conversationID) {
				return true
			}
		} else if bound, err := fetchSessionBinding(cfg, id, conversationID); err == nil && bound {
			return true
		}
	}
	return roomBoundToAgent(cfg, identifiers, conversationID) || sessionInGCExtmsgGroup(cfg, identifiers, conversationID)
}

// roomBoundToAgent reports whether gc binds conversationID to an agent that
// one of identifiers names. Such a binding carries no session, so the
// by-session query above never lists it; gc finds the agent's live session at
// delivery time. A gc that cannot list bindings by room answers an error, which
// counts as not bound.
func roomBoundToAgent(cfg config, identifiers []string, conversationID string) bool {
	if cfg.provider == "" || cfg.accountID == "" {
		return false
	}
	q := url.Values{
		"scope_id":        {cfg.cityName},
		"provider":        {cfg.provider},
		"account_id":      {cfg.accountID},
		"conversation_id": {conversationID},
		"kind":            {"room"},
	}
	target := fmt.Sprintf("%s/v0/city/%s/extmsg/bindings?%s", strings.TrimRight(cfg.gcAPIBase, "/"), url.PathEscape(cfg.cityName), q.Encode())
	client := &http.Client{Timeout: seatSessionLookupTimeout}
	resp, err := client.Get(target)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	var listing struct {
		Items []struct{ Status, AgentName string }
	}
	if json.Unmarshal(body, &listing) != nil {
		return false
	}
	for _, item := range listing.Items {
		if item.Status != "active" || item.AgentName == "" {
			continue
		}
		for _, id := range identifiers {
			if canonicalSessionKey(id) == canonicalSessionKey(item.AgentName) {
				return true
			}
		}
	}
	return false
}

func sessionInGCExtmsgGroup(cfg config, identifiers []string, conversationID string) bool {
	if cfg.provider == "" || cfg.accountID == "" {
		return false
	}
	q := url.Values{
		"scope_id":        {cfg.cityName},
		"provider":        {cfg.provider},
		"account_id":      {cfg.accountID},
		"conversation_id": {conversationID},
		"kind":            {"room"},
	}
	base := fmt.Sprintf("%s/v0/city/%s", strings.TrimRight(cfg.gcAPIBase, "/"), url.PathEscape(cfg.cityName))
	client := &http.Client{Timeout: seatSessionLookupTimeout}

	req, err := http.NewRequest(http.MethodGet, base+"/extmsg/groups?"+q.Encode(), nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	var group struct {
		ID      string `json:"ID"`
		IDLower string `json:"id"`
	}
	if err := json.Unmarshal(body, &group); err != nil {
		return false
	}
	groupID := group.ID
	if groupID == "" {
		groupID = group.IDLower
	}
	if groupID == "" {
		return false
	}

	want := make(map[string]bool, len(identifiers)*2)
	for _, id := range identifiers {
		want[id] = true
		want[canonicalSessionKey(id)] = true
	}

	seenCursors := map[string]bool{}
	cursor := ""
	for pageNum := 0; pageNum < 32; pageNum++ {
		bq := url.Values{"label": {"extmsg:group:participant:v1:" + groupID}}
		if cursor != "" {
			bq.Set("cursor", cursor)
		}
		breq, err := http.NewRequest(http.MethodGet, base+"/beads?"+bq.Encode(), nil)
		if err != nil {
			return false
		}
		bresp, err := client.Do(breq)
		if err != nil {
			return false
		}
		bbody, breadErr := io.ReadAll(io.LimitReader(bresp.Body, 1<<20))
		_ = bresp.Body.Close()
		if breadErr != nil || bresp.StatusCode < 200 || bresp.StatusCode >= 300 {
			return false
		}
		var page struct {
			Items []struct {
				Status   string            `json:"status"`
				Labels   []string          `json:"labels"`
				Metadata map[string]string `json:"metadata"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(bbody, &page); err != nil {
			return false
		}
		for _, item := range page.Items {
			if item.Status == "closed" {
				continue
			}
			hasLabel := false
			for _, lbl := range item.Labels {
				if lbl == "gc:extmsg-participant" {
					hasLabel = true
					break
				}
			}
			if !hasLabel || item.Metadata["group_id"] != groupID {
				continue
			}
			for _, field := range []string{item.Metadata["session_id"], item.Metadata["session_name"]} {
				field = strings.TrimSpace(field)
				if field != "" && (want[field] || want[canonicalSessionKey(field)]) {
					return true
				}
			}
		}
		if page.NextCursor == "" || seenCursors[page.NextCursor] {
			return false
		}
		seenCursors[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return false
}

// bindingMatchesAnyIdentifier reports whether b names the same session as any
// identifier in ids (exact or dot/dunder alias equivalent).
func bindingMatchesAnyIdentifier(b mentionOnlyBinding, ids []string) bool {
	for _, id := range ids {
		if b.matchesSession(id) {
			return true
		}
		canon := canonicalSessionKey(id)
		for _, bid := range b.identifiers() {
			if canonicalSessionKey(bid) == canon {
				return true
			}
		}
	}
	return false
}

// mergeBindingIdentifiers returns a copy of b whose Aliases include every
// extra identifier in ids, so mentionOnlyDeliveries records under all of them.
func mergeBindingIdentifiers(b mentionOnlyBinding, ids []string) mentionOnlyBinding {
	seen := make(map[string]bool)
	for _, existing := range b.identifiers() {
		if existing != "" {
			seen[existing] = true
		}
	}
	aliases := append([]string(nil), b.Aliases...)
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			aliases = append(aliases, id)
		}
	}
	b.Aliases = aliases
	return b
}

// canonicalClaimSessionID returns one canonical session identifier for
// per-message mention-only claims so a binding registered by name and an
// own_threads row recorded by session id share the exact same claim key.
func canonicalClaimSessionID(cfg config, b mentionOnlyBinding) string {
	if strings.TrimSpace(cfg.gcAPIBase) != "" && strings.TrimSpace(cfg.cityName) != "" {
		for _, id := range b.identifiers() {
			rec := askGCSessionIdentity(cfg, id, seatSessionLookupTimeout).rec
			if rec.ID == "" {
				continue
			}
			reqCanon := canonicalSessionKey(id)
			if rec.ID == id || rec.Alias == id || rec.Name == id ||
				(rec.Alias != "" && canonicalSessionKey(rec.Alias) == reqCanon) ||
				(rec.Name != "" && canonicalSessionKey(rec.Name) == reqCanon) {
				return rec.ID
			}
		}
	}
	return canonicalSessionKey(b.SessionID)
}
