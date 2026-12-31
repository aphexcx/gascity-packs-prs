package main

import (
	"encoding/json"
	"regexp"
)

// AuthorClass is the fail-closed classification of a company-room message's
// author. Any author but the switchboard wakes the seats it tags natively; only
// a human wakes a room's ambient readers, and only a proven member agent can
// delegate or answer a delegation.
type AuthorClass int

const (
	AuthorHuman      AuthorClass = iota // has a user id, no bot id, allowlisted subtype
	AuthorCompanyBot                    // bot resolving to a registered agent (single-agent resolution lands in Phase 2)
	AuthorBot                           // any other bot / webhook / integration author; only its tags wake (company_outside_bot.go)
	AuthorSelf                          // the switchboard's own bot user
)

func (c AuthorClass) String() string {
	switch c {
	case AuthorHuman:
		return "human"
	case AuthorCompanyBot:
		return "company_bot"
	case AuthorBot:
		return "bot"
	case AuthorSelf:
		return "self"
	default:
		return "unknown"
	}
}

// Wake kinds recorded on each WakeTarget and mirrored into the receipt's
// per-target delivery record.
const (
	wakeKindAmbient        = "ambient"
	wakeKindThreadAmbient  = "thread_ambient"
	wakeKindTargeted       = "targeted"
	wakeKindPeerDelegation = "peer_delegation"
	wakeKindPeerResult     = "peer_result"
	// wakeKindPeerInput is an uncorrelated company-bot wake: peer chatter
	// without gc metadata, an unmatched identifiable reply, or a
	// gate-failed / clarifying / out-of-window post. It carries NO
	// delegation_key. peer_delegation and peer_result ALWAYS carry a
	// non-empty delegation_key; peer_input never does.
	wakeKindPeerInput = "peer_input"
	// wakeKindDM is the single wake on an admitted per-agent DM (Phase 4):
	// an allowed human's direct message to an agent app, delivered to that
	// agent's singleton DM-bound session. No mention/ambient/delegation
	// semantics — one owner, one target. Shares the "dm" literal with the
	// receipt kind and the current-turn pointer kind.
	wakeKindDM = receiptKindDM
)

// Machine-readable no-delivery reasons. An empty Reason on a RouteDecision
// with a non-empty Wakes set means "delivered normally".
const (
	wakeReasonNoDirectory          = "no_directory"           // no directory loaded; caller falls through to legacy
	wakeReasonNotCompanyRoom       = "not_company_room"       // channel is not an imported company room
	wakeReasonSubtypeNotAdmissible = "subtype_not_admissible" // defense-in-depth subtype gate
	wakeReasonCompanySelf          = "company_self"           // switchboard's own post
	wakeReasonCompanyBotNoMention  = "company_bot_no_mention" // registered company bot with no native company mention
	wakeReasonCompanyBotNotMember  = "company_bot_not_member" // resolved company bot is not a member of this room and tags no agent
	wakeReasonUnknownBot           = "unknown_bot"            // unknown bot / webhook / integration that tags no agent
	wakeReasonNoAmbientMembers     = "no_ambient_members"     // unmentioned human, room has no ambient wake set
	wakeReasonMentionedNoEligible  = "mentioned_no_eligible"  // mentioned agents are not member+eligible
	wakeReasonPeerTurnLimit        = "peer_turn_limit"        // bots woke seats peerTurnLimit times in the thread with no human turn between
	wakeReasonHourlyTagLimit       = "hourly_tag_limit"       // the author is no member seat and had its tags of the hour (company_outside_bot.go)
	// DM no-delivery reasons (Phase 4). A DM that wakes nobody carries one
	// of these on the terminal receipt so the denial is machine-readable
	// (policy denials must never be silent drops).
	wakeReasonDMSelfEcho         = "dm_self_echo"          // the owner app's own outbound post, echoed back
	wakeReasonDMAuthorNotAllowed = "dm_author_not_allowed" // human author denied by the DM allowlist / team check
	wakeReasonDMOwnerUnknown     = "dm_owner_unknown"      // owner app no longer joins a directory agent
	// wakeReasonDMAppUnregistered parks (non-terminal, sweep-recoverable) a DM
	// receipt whose agent-apps registry is unavailable at routing (nil snapshot,
	// or the owner record missing) — a transient infra/reload failure, not a
	// policy answer. Distinct from dm_author_not_allowed, which is the terminal
	// denial reserved for a LIVE registry that answered the policy question.
	wakeReasonDMAppUnregistered = "dm_app_unregistered"
)

// AdmissibleSubtype reports whether a Slack message subtype is admissible:
// "" (absent), "file_share", "thread_broadcast", or "bot_message".
// Everything else (channel_join, channel_topic, hidden edit/delete records,
// etc.) is not admitted.
func AdmissibleSubtype(subtype string) bool {
	switch subtype {
	case "", "file_share", "thread_broadcast", "bot_message":
		return true
	default:
		return false
	}
}

// CompanyMessage is the minimal decoded inner Slack event the router needs.
// Text is what the message says, with the words of its blocks (messageText).
// Blocks is the raw `blocks` array so the mention extractor can walk
// rich_text without the router committing to Slack's full block schema.
type CompanyMessage struct {
	TeamID, ChannelID, TS, ThreadTS string
	UserID, BotID                   string
	Subtype                         string
	Text                            string
	Blocks                          json.RawMessage
	// AppID / BotProfileAppID are the event's self-declared app identifiers,
	// used only to corroborate a bots.info resolution (never as the trust
	// anchor). Populated from the raw event by the delivery worker.
	AppID           string
	BotProfileAppID string
	// BotProfileUser is the bot user that the event's bot_profile names. It only
	// says whose post an unresolved one claims to be (parkUnresolvedAuthor,
	// saysItIsBy). BotProfileName is the name the bot gave itself, for display.
	// Where the event is silent, all three can be Slack's word (withBotInfo).
	BotProfileUser string
	BotProfileName string
	// BySwitchboard says that the city's own switchboard app wrote the post
	// (companyGateway.wakeSet). OutsideBot says that the delivery worker routed it
	// as a post by a bot that is no agent of the company.
	BySwitchboard, OutsideBot bool
	// ResolvedBotUserID is the authoritative bots.info -> user_id resolution
	// for a bot author, populated by the delivery worker so ComputeWakeSet
	// stays pure. Empty means "not (yet) resolved to a company agent".
	ResolvedBotUserID string
	// Metadata is the raw Slack message metadata object (event_type +
	// event_payload) carried on delegation / result posts; the correlation
	// layer (company_peer.go) reads it for claim admission.
	Metadata json.RawMessage
	// Files is the message's attached file objects (subtype file_share). The
	// hydrator reads them to render a files section and inline snippet content
	// into the frozen reminder; empty for the common text-only message so its
	// reminder bytes are unchanged.
	Files []slackFile
}

// WakeTarget names one agent to wake and why (ambient vs targeted).
type WakeTarget struct {
	Agent CompanyAgent
	Kind  string // wakeKindAmbient | wakeKindThreadAmbient | wakeKindTargeted | peer kinds
	// Overlay marks a target admitted by the delivery worker's live-membership
	// eligibility overlay (a mention or verified thread participant). The
	// pure router NEVER sets it — it is stamped only in company_delivery.go — and
	// it drives the dm_bindings session fallback in ensureTargets (an overlay
	// agent has no room binding by construction).
	Overlay bool
}

// RouteDecision is the pure routing result. Room == nil means the channel
// is not a company room and the caller must fall through to the legacy
// path. A non-nil Room with an empty Wakes set means the company path
// admitted the message but woke nobody; Reason says why.
type RouteDecision struct {
	Room   *CompanyRoom
	Author AuthorClass
	Wakes  []WakeTarget
	Reason string
	// OverlayCandidates require live channel membership before delivery.
	// ComputeWakeSet proposes the mentions that the roster does not admit, beside
	// those it does. Untagged replies can instead propose authenticated prior
	// participants in that exact thread. Neither changes room defaults.
	OverlayCandidates []WakeTarget
}

// companyMentionTokenRE matches a canonical Slack user mention token in
// top-level text: <@U012ABC> or <@U012ABC|display label>. Subteam
// (<!subteam^…>), channel (<#C…>), and special (<!here>) tokens are
// intentionally not matched — only user mentions can name a company agent.
var companyMentionTokenRE = regexp.MustCompile(`<@([A-Z0-9]+)(?:\|[^>]*)?>`)

// richTextElement is one node in a Slack rich_text block. Mentions appear
// as {"type":"user","user_id":"U…"} leaves; container nodes
// (rich_text_section, rich_text_list, …) carry nested Elements.
type richTextElement struct {
	Type     string            `json:"type"`
	UserID   string            `json:"user_id"`
	Elements []richTextElement `json:"elements"`
}

// richTextBlock is a top-level message block; only "rich_text" blocks carry
// user mention leaves.
type richTextBlock struct {
	Type     string            `json:"type"`
	Elements []richTextElement `json:"elements"`
}

// ExtractMentionIDs returns the union of user IDs found as rich_text "user"
// elements in blocks and as canonical <@U…> / <@U…|label> tokens in text,
// deduplicated with block-order-then-text-order preserved. Neither source
// alone is sufficient: Slack guarantees rich_text blocks only for end-user
// client messages, while bot-composed messages may carry mentions only as
// text tokens. Parsing is defensive — malformed blocks contribute nothing
// rather than erroring, and plain text that merely resembles "@name"
// carries no canonical token and matches nobody.
func ExtractMentionIDs(blocks json.RawMessage, text string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range mentionIDsFromBlocks(blocks) {
		add(id)
	}
	for _, m := range companyMentionTokenRE.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	return out
}

func mentionIDsFromBlocks(blocks json.RawMessage) []string {
	if len(blocks) == 0 {
		return nil
	}
	var parsed []richTextBlock
	if err := json.Unmarshal(blocks, &parsed); err != nil {
		return nil // defensive: unparseable blocks contribute no mentions
	}
	var out []string
	var walk func(els []richTextElement)
	walk = func(els []richTextElement) {
		for i := range els {
			e := els[i]
			if e.Type == "user" && e.UserID != "" {
				out = append(out, e.UserID)
			}
			if len(e.Elements) > 0 {
				walk(e.Elements)
			}
		}
	}
	for i := range parsed {
		if parsed[i].Type == "rich_text" {
			walk(parsed[i].Elements)
		}
	}
	return out
}

// ComputeWakeSet is the pure routing core (no I/O). It implements the
// design doc's routing table fail-closed:
//
//   - non-company channel                -> Room == nil (fall through to legacy)
//   - non-allowlisted subtype            -> no wakes (defense in depth)
//   - switchboard self                   -> no wakes, reason recorded
//   - any bot, no native company mention -> no wakes, reason recorded
//   - human, no native company mention   -> the room's ambient_wake members
//   - any author, one+ native company mention -> only the mentioned
//     member+eligible agents (ambient suppressed; mentions are exclusive)
//
// Native mentions are matched exactly against directory bot_user_ids;
// a matched id still passes membership and mention-eligibility before it
// wakes anyone, and each named receiver wakes at most once.
func ComputeWakeSet(dir *CompanyDirectory, msg CompanyMessage, selfBotUserID string) RouteDecision {
	if dir == nil {
		return RouteDecision{Reason: wakeReasonNoDirectory}
	}
	room, ok := dir.RoomByChannel(msg.TeamID, msg.ChannelID)
	if !ok {
		return RouteDecision{Reason: wakeReasonNotCompanyRoom}
	}
	dec := RouteDecision{Room: room}

	// Defense in depth: the HTTP admission gate already dropped
	// non-allowlisted subtypes, but re-check so this function can never
	// wake anyone on one.
	if !AdmissibleSubtype(msg.Subtype) {
		dec.Reason = wakeReasonSubtypeNotAdmissible
		return dec
	}

	dec.Author = classifyAuthor(dir, msg, selfBotUserID)
	switch dec.Author {
	case AuthorSelf:
		dec.Reason = wakeReasonCompanySelf
		return dec
	case AuthorCompanyBot:
		// Company-bot mention leg (Phase 2c): a resolved company bot that is
		// a member of this room wakes each eligible mentioned member (itself
		// excluded). The refinement of the wake kind (peer_delegation vs
		// peer_result) and the delegation-record claim happen in the delivery
		// worker; here every bot-authored wake is a peer_delegation.
		author, _ := dir.AgentByBotUserID(msg.ResolvedBotUserID)
		if author == nil || !dir.IsMember(room, author.Name) {
			return outsideBotWakes(dir, room, msg, dec, wakeReasonCompanyBotNotMember)
		}
		companyMentions := companyMentionAgents(dir, msg)
		if len(companyMentions) == 0 {
			dec.Reason = wakeReasonCompanyBotNoMention
			return dec
		}
		seen := make(map[string]bool)
		for _, a := range companyMentions {
			if a.BotUserID == author.BotUserID {
				continue // self-exclusion: a bot never wakes itself
			}
			if !dir.IsMember(room, a.Name) || !dir.IsMentionEligible(room, a.Name) {
				continue
			}
			if seen[a.BotUserID] {
				continue
			}
			seen[a.BotUserID] = true
			dec.Wakes = append(dec.Wakes, WakeTarget{Agent: *a, Kind: wakeKindPeerDelegation})
		}
		if len(dec.Wakes) == 0 {
			dec.Reason = wakeReasonMentionedNoEligible
		}
		return dec
	case AuthorBot:
		return outsideBotWakes(dir, room, msg, dec, wakeReasonUnknownBot)
	}

	// AuthorHuman.
	companyMentions := companyMentionAgents(dir, msg)

	if len(companyMentions) > 0 {
		// Exclusive mention routing: ambient is suppressed entirely, even
		// when no mentioned agent turns out member+eligible.
		dec.Wakes, dec.OverlayCandidates = mentionWakes(dir, room, companyMentions, wakeKindTargeted)
		if len(dec.Wakes) == 0 {
			dec.Reason = wakeReasonMentionedNoEligible
		}
		return dec
	}

	// Ambient routing: an unmentioned human message wakes the room's
	// ambient set (validated ⊆ members at parse time).
	seen := make(map[string]bool)
	for _, name := range room.AmbientWake {
		a, ok := dir.AgentByName(name)
		if !ok {
			continue
		}
		if seen[a.BotUserID] {
			continue
		}
		seen[a.BotUserID] = true
		dec.Wakes = append(dec.Wakes, WakeTarget{Agent: *a, Kind: wakeKindAmbient})
	}
	if len(dec.Wakes) == 0 {
		dec.Reason = wakeReasonNoAmbientMembers
	}
	return dec
}

// mentionWakes returns a wake of the given kind for each mentioned agent that the
// room's roster lets a mention wake, and as candidates the other mentioned
// agents: only roster membership or mention_wake excludes them, and they are
// directory agents, so this is exactly the set that the delivery worker's
// live-membership overlay may admit when the roster has drifted from live channel
// state.
func mentionWakes(dir *CompanyDirectory, room *CompanyRoom, mentioned []*CompanyAgent, kind string) (wakes, candidates []WakeTarget) {
	seen := make(map[string]bool)
	for _, a := range mentioned {
		if seen[a.BotUserID] {
			continue
		}
		seen[a.BotUserID] = true
		wake := WakeTarget{Agent: *a, Kind: kind}
		if dir.IsMember(room, a.Name) && dir.IsMentionEligible(room, a.Name) {
			wakes = append(wakes, wake)
		} else {
			candidates = append(candidates, wake)
		}
	}
	return wakes, candidates
}

// companyMentionAgents returns the directory agents named by the message's
// native mention set (union of rich_text user leaves and canonical text
// tokens), in mention order.
func companyMentionAgents(dir *CompanyDirectory, msg CompanyMessage) []*CompanyAgent {
	var out []*CompanyAgent
	for _, id := range ExtractMentionIDs(msg.Blocks, msg.Text) {
		if a, ok := dir.AgentByBotUserID(id); ok {
			out = append(out, a)
		}
	}
	return out
}

// classifyAuthor applies the fail-closed author classification. Self is
// checked first (the switchboard's own bot user id, matched against the raw or
// resolved author id, or against bot_profile, the only one of them on a post
// under another name); then any bot author (bot_message subtype or a non-empty
// bot id) is a registered company bot ONLY when its authoritative bots.info
// resolution (ResolvedBotUserID) maps to a directory agent; otherwise it is the
// switchboard by its app, or an unknown bot. A message with neither a user nor a
// bot identity is malformed and treated as an unknown bot.
//
// A bot author is NEVER classified company-bot from the raw event `user`
// fallback: during delivery resolveCompanyAuthor runs first, so a definitive
// unknown / corroboration mismatch leaves ResolvedBotUserID empty, and this
// function must fail closed to unknown rather than re-open the bot on a raw id
// that merely happens to equal a registered agent's bot_user_id.
func classifyAuthor(dir *CompanyDirectory, msg CompanyMessage, selfBotUserID string) AuthorClass {
	if selfBotUserID != "" && (msg.UserID == selfBotUserID || msg.ResolvedBotUserID == selfBotUserID || msg.BotProfileUser == selfBotUserID) {
		return AuthorSelf
	}
	if msg.Subtype == "bot_message" || msg.BotID != "" {
		if msg.ResolvedBotUserID != "" {
			if _, ok := dir.AgentByBotUserID(msg.ResolvedBotUserID); ok {
				return AuthorCompanyBot
			}
		}
		if msg.BySwitchboard {
			return AuthorSelf
		}
		return AuthorBot
	}
	if msg.UserID == "" {
		return AuthorBot
	}
	return AuthorHuman
}
