package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type openGroupRequest struct {
	SessionID    string   `json:"session_id"`
	AskedIn      string   `json:"asked_in"`
	AskedMessage string   `json:"asked_message"`
	ThreadRoot   string   `json:"thread_root,omitempty"`
	People       []string `json:"people"`
}

type openGroupResult struct {
	OK             bool   `json:"ok"`
	Message        string `json:"message,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Existing       bool   `json:"existing"`
	Permalink      string `json:"permalink,omitempty"`
}

const groupIntro = "> asked me to join you here. I can't see the messages from your earlier group, so send me here anything from it you want me to know."
const groupLinkUnavailable = "I introduced myself in the group but couldn't get the link from Slack."

// Older installations can lack read permissions as well as mpim:write.
// Keep the same actionable refusal whichever Slack method discovers it.
func groupRefusal(code, fallback string) string {
	if code == "missing_scope" {
		return "Your Slack administrator needs to grant my app one more permission by saving the updated app manifest and choosing Install App, then Reinstall, then Allow."
	}
	return fallback
}

type groupHistoryPage struct {
	OK       bool                  `json:"ok"`
	Error    string                `json:"error"`
	Messages []slackHistoryMessage `json:"messages"`
	HasMore  bool                  `json:"has_more"`
}

var groupUserID = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
var groupMessageTS = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

type groupOpener struct {
	cfg config
	now func() time.Time // Optional clock for checking the introduction hold.
	// Serialize binding and the history-check/post pair. Keep only recent
	// timestamps to bridge Slack's read-after-write delay, never message text.
	mu     sync.Mutex
	recent map[string]groupPost
}

type groupPost struct {
	ts string // Empty when Slack may have accepted the post but we lack a timestamp.
	at time.Time
}

func handleOpenGroup(cfg config) http.HandlerFunc {
	g := &groupOpener{cfg: cfg, recent: make(map[string]groupPost)}
	return func(w http.ResponseWriter, r *http.Request) {
		var req openGroupRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || strings.TrimSpace(req.SessionID) == "" || req.AskedIn == "" ||
			!groupMessageTS.MatchString(req.AskedMessage) || (req.ThreadRoot != "" && !groupMessageTS.MatchString(req.ThreadRoot)) {
			writeJSON(w, openGroupResult{Message: "I need the original Slack message to open a group."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		writeJSON(w, g.open(ctx, req))
	}
}

// The author always comes from the exact message, even if Slack returns
// a neighbouring message or includes a thread parent in the result.
func (g *groupOpener) asker(ctx context.Context, req openGroupRequest) (string, string) {
	const unreadable = "I couldn't verify who asked for this group from that Slack message."
	r, err := newSlackReadbackRequest(g.cfg.slackBotToken, req.AskedIn, req.AskedMessage, req.ThreadRoot)
	if err != nil {
		return "", unreadable
	}
	var page groupHistoryPage
	if !groupJSON(ctx, r, &page) || !page.OK {
		return "", groupRefusal(page.Error, unreadable)
	}
	for _, m := range page.Messages {
		if m.TS == req.AskedMessage && m.BotID == "" && m.Subtype != "bot_message" && groupUserID.MatchString(m.User) {
			return m.User, ""
		}
	}
	return "", unreadable
}

type groupUser struct {
	ID            string `json:"id"`
	TeamID        string `json:"team_id"`
	Bot           bool   `json:"is_bot"`
	Deleted       bool   `json:"deleted"`
	Guest         bool   `json:"is_restricted"`
	SingleChannel bool   `json:"is_ultra_restricted"`
	Stranger      bool   `json:"is_stranger"`
}

func (g *groupOpener) checkUser(ctx context.Context, id, team string, asker bool) string {
	refusal := "I can only include people I can verify in my Slack workspace."
	if asker {
		refusal = "Only a full member of my Slack workspace can ask me to open a group."
	}
	var info struct {
		OK    bool      `json:"ok"`
		Error string    `json:"error"`
		User  groupUser `json:"user"`
	}
	if !g.slack(ctx, "users.info?user="+url.QueryEscape(id), nil, &info) || !info.OK {
		return groupRefusal(info.Error, refusal)
	}
	u := info.User
	// Slack's built-in Slackbot can report is_bot=false.
	if id == "USLACKBOT" || u.ID != id || u.TeamID != team || u.Bot || u.Deleted || u.Stranger ||
		(asker && (u.Guest || u.SingleChannel)) {
		return refusal
	}
	return ""
}

func (g *groupOpener) open(ctx context.Context, req openGroupRequest) openGroupResult {
	// Mirror tryHandleMpimEvent's routing boundary without changing ingress.
	// In company mode the main app's copy never reaches a gc room binding.
	gw := g.cfg.companyGateway
	if gw.agentAppsSnapshot().Len() != 0 || (gw != nil && gw.dirStore != nil && gw.dirStore.Snapshot() != nil) {
		return openGroupResult{Message: "Please start a new group message in Slack with the same people and me in the To line."}
	}
	asker, problem := g.asker(ctx, req)
	if problem != "" {
		return openGroupResult{Message: problem}
	}
	var auth struct {
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
		TeamID string `json:"team_id"`
		UserID string `json:"user_id"`
	}
	if !g.slack(ctx, "auth.test", struct{}{}, &auth) || !auth.OK || auth.TeamID == "" || auth.UserID == "" {
		return openGroupResult{Message: groupRefusal(auth.Error, "I couldn't verify my Slack workspace.")}
	}
	if asker == auth.UserID {
		return openGroupResult{Message: "Only a full member of my Slack workspace can ask me to open a group."}
	}
	if problem := g.checkUser(ctx, asker, auth.TeamID, true); problem != "" {
		return openGroupResult{Message: problem}
	}
	users := []string{asker}
	seen := map[string]bool{asker: true, auth.UserID: true}
	for _, id := range req.People {
		if seen[id] {
			continue
		}
		if !groupUserID.MatchString(id) {
			return openGroupResult{Message: "Please give me each person's Slack user ID."}
		}
		seen[id] = true
		users = append(users, id)
	}
	if len(users) < 2 {
		return openGroupResult{Message: "Please name at least one other person for the group."}
	}
	if len(users)+1 > 9 {
		return openGroupResult{Message: "Slack allows up to nine people in a group message, including you and me."}
	}
	for _, id := range users[1:] {
		if problem := g.checkUser(ctx, id, auth.TeamID, false); problem != "" {
			return openGroupResult{Message: problem}
		}
	}
	// Bind the named agent, not the current incarnation of its session.
	// Resolve its configured template through gc before creating anything.
	var caller struct{ ID, Template string }
	if !g.gcGet(ctx, "/session/"+url.PathEscape(req.SessionID)+"?exact_id=true", &caller) ||
		caller.ID != req.SessionID || caller.Template == "" {
		return openGroupResult{Message: "I couldn't identify the agent for this session."}
	}
	var opened struct {
		OK          bool   `json:"ok"`
		Error       string `json:"error"`
		AlreadyOpen bool   `json:"already_open"`
		NoOp        bool   `json:"no_op"`
		Channel     struct {
			ID   string `json:"id"`
			MPIM bool   `json:"is_mpim"`
		} `json:"channel"`
	}
	params := map[string]any{"users": strings.Join(users, ","), "return_im": true}
	if !g.slack(ctx, "conversations.open", params, &opened) || !opened.OK || opened.Channel.ID == "" || !opened.Channel.MPIM {
		return openGroupResult{Message: groupRefusal(opened.Error, "I couldn't open that Slack group.")}
	}
	id := opened.Channel.ID
	ts, exists, problem := g.introduce(ctx, caller.Template, req.SessionID, id, auth.UserID, asker)
	res := openGroupResult{ConversationID: id, Existing: opened.AlreadyOpen || opened.NoOp || exists, Message: problem}
	if problem != "" {
		return res
	}
	var link struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		Permalink string `json:"permalink"`
	}
	q := url.Values{"channel": {id}, "message_ts": {ts}}
	if !g.slack(ctx, "chat.getPermalink?"+q.Encode(), nil, &link) || !link.OK || link.Permalink == "" {
		res.Message = groupLinkUnavailable
		if advice := groupRefusal(link.Error, ""); advice != "" {
			res.Message += " " + advice
		}
		return res
	}
	res.OK, res.Permalink = true, link.Permalink
	return res
}

func (g *groupOpener) introduce(ctx context.Context, agent, session, id, bot, asker string) (string, bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	bound, ok := g.ensureBinding(ctx, agent, session, id)
	if !ok {
		return "", false, "I couldn't connect the group to this session, so I didn't post anything."
	}
	now := g.now
	if now == nil {
		now = time.Now
	}
	for key, post := range g.recent {
		if now().Sub(post.at) > time.Minute {
			delete(g.recent, key)
		}
	}
	last, recent := g.recent[id]
	if recent && last.ts != "" {
		return last.ts, true, ""
	}

	// Slack can return the same group without saying it's a repeat. Recover
	// the original permalink after restarts or a lost response, even when a
	// different participant asked this time. Never echo history to the caller.
	// Read the Slack response directly so missing_scope stays distinguishable
	// from transport failures. Slack returns these pages newest first.
	q := url.Values{"channel": {id}, "limit": {"100"}}
	existing := bound
	for {
		const unchecked = "I couldn't check for an earlier introduction, so I didn't post anything."
		var page groupHistoryPage
		if !g.slack(ctx, "conversations.history?"+q.Encode(), nil, &page) || !page.OK || page.Messages == nil {
			return "", existing, groupRefusal(page.Error, unchecked)
		}
		existing = existing || len(page.Messages) > 0
		for _, m := range page.Messages {
			if m.User == bot && strings.HasPrefix(m.Text, "<@") && strings.HasSuffix(m.Text, groupIntro) {
				// Remember a match even if the link lookup fails. A missing
				// timestamp must not extend an existing retry window.
				if !recent || m.TS != "" {
					g.recent[id] = groupPost{ts: m.TS, at: time.Now()}
				}
				if m.TS == "" {
					return "", true, groupLinkUnavailable
				}
				return m.TS, true, ""
			}
		}
		if !page.HasMore {
			break
		}
		if len(page.Messages) == 0 {
			return "", existing, unchecked
		}
		oldest := page.Messages[len(page.Messages)-1].TS
		if oldest == "" || oldest == q.Get("latest") {
			return "", existing, unchecked
		}
		q.Set("latest", oldest)
	}
	const unconfirmed = "I couldn't confirm my introduction in that group."
	const held = unconfirmed + " Ask me again in a minute."
	// An empty history can lag a successful write. Recheck on each retry
	// without extending the original one-minute window.
	if recent {
		return "", existing, held
	}
	if ctx.Err() != nil {
		return "", existing, "I couldn't finish opening the group."
	}
	post, err := postMessageWithClient(slackAPIClient, g.cfg.slackBotToken, slackPostMessageReq{Channel: id, Text: "<@" + asker + groupIntro})
	if err == nil && !post.OK {
		switch post.Error {
		case "", "fatal_error", "internal_error":
			// No definite refusal. Slack documents that part of the
			// operation may have succeeded for both server errors.
		default:
			return "", existing, groupRefusal(post.Error, unconfirmed)
		}
	}
	if err != nil || !post.OK || post.TS == "" {
		g.recent[id] = groupPost{at: time.Now()}
		return "", existing, held
	}
	g.recent[id] = groupPost{ts: post.TS, at: time.Now()}
	return post.TS, existing, ""
}

func (g *groupOpener) gcGet(ctx context.Context, path string, out any) bool {
	target := g.cfg.gcAPIBase + "/v0/city/" + url.PathEscape(g.cfg.cityName) + path
	r, err := http.NewRequest(http.MethodGet, target, nil)
	return err == nil && groupJSON(ctx, r, out)
}

// A direct room binding is sufficient for inbound delivery. Look up the
// whole conversation key so an unrelated workspace cannot satisfy the check.
// Never replace an owner, including one that races this request.
func (g *groupOpener) ensureBinding(ctx context.Context, agent, session, id string) (existing, ok bool) {
	cfg := g.cfg
	conv := conversationRef{ScopeID: cfg.cityName, Provider: cfg.provider, AccountID: cfg.accountID, ConversationID: id, Kind: "room"}
	q := url.Values{"scope_id": {conv.ScopeID}, "provider": {conv.Provider}, "account_id": {conv.AccountID},
		"conversation_id": {id}, "kind": {conv.Kind}}
	var list struct {
		Items []struct{ Status, AgentName, SessionID string }
	}
	if !g.gcGet(ctx, "/extmsg/bindings?"+q.Encode(), &list) || list.Items == nil {
		return false, false
	}
	if len(list.Items) > 0 {
		b := list.Items[0]
		return true, len(list.Items) == 1 && b.Status == "active" &&
			(b.AgentName == agent || (b.AgentName == "" && b.SessionID == session))
	}
	body, _ := json.Marshal(map[string]any{"agent_name": agent, "conversation": conv, "replace": false})
	target := cfg.gcAPIBase + "/v0/city/" + url.PathEscape(cfg.cityName) + "/extmsg/bind"
	r, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-GC-Request", "gc-slack-adapter")
	var binding struct{ ID, AgentName string }
	return false, groupJSON(ctx, r, &binding) && binding.ID != "" && binding.AgentName == agent
}

func (g *groupOpener) slack(ctx context.Context, method string, body, out any) bool {
	verb := http.MethodGet
	var data []byte
	if body != nil {
		verb = http.MethodPost
		data, _ = json.Marshal(body)
	}
	r, err := http.NewRequest(verb, slackAPIBase+"/"+method, bytes.NewReader(data))
	if err != nil {
		return false
	}
	r.Header.Set("Authorization", "Bearer "+g.cfg.slackBotToken)
	if body != nil {
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	return groupJSON(ctx, r, out)
}

func groupJSON(ctx context.Context, r *http.Request, out any) bool {
	resp, err := slackAPIClient.Do(r.WithContext(ctx))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	// Preserve a structured Slack error even on an HTTP refusal.
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	return err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300
}
