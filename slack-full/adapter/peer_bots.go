package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Allowlisted peers arrive as their own inbounds in every channel. Identity
// corroboration and self-echo protection govern admission; display formatting
// and context budgets use the same rules as human posts. Failed forwards alone
// enter the recovery FIFO. Registry wake/immediate_channels keys still parse
// for compatibility but no longer control delivery.

// peerBotEntry is one allowlisted fleet app in peer_bots.json. Label is the
// operator-facing peer name used in the provenance tag; at least one of the
// three identifiers must be set for the entry to be matchable.
type peerBotEntry struct {
	Label     string `json:"label"`
	AppID     string `json:"app_id,omitempty"`
	BotID     string `json:"bot_id,omitempty"`
	BotUserID string `json:"bot_user_id,omitempty"`
	// LinesPerHour caps the lines of a bot of another company that wake the
	// session: nil is defaultOutsideBotLinesPerHour, 0 is none. A bot this
	// workspace knows has no cap. An adapter from before this key refuses
	// the file.
	LinesPerHour *int `json:"lines_per_hour,omitempty"`
	// Deprecated: every allowlisted peer now wakes on arrival.
	Wake bool `json:"wake,omitempty"`
}

// defaultOutsideBotLinesPerHour is enough for a short exchange with another
// company's assistant, not for an endless one. It is a setting of its own:
// hearing a listed bot more often must not let unlisted ones in more often.
const defaultOutsideBotLinesPerHour = 6

func (p peerBotEntry) linesPerHour() int {
	if p.LinesPerHour == nil {
		return defaultOutsideBotLinesPerHour
	}
	return *p.LinesPerHour
}

// peerBotsFile is the on-disk shape of peer_bots.json.
type peerBotsFile struct {
	Peers []peerBotEntry `json:"peers"`
	// Deprecated: every channel now delivers allowlisted peers immediately.
	ImmediateChannels []string `json:"immediate_channels,omitempty"`
}

// peerBotsRegistry is the read-mostly adapter-side view of peer_bots.json,
// operator-edited off-band and reloaded on SIGHUP via the same Stage/Commit
// pattern as the other CLI/operator-written registries.
type peerBotsRegistry struct {
	mu        sync.RWMutex
	peers     []peerBotEntry
	immediate map[string]bool
	diskPath  string
	dropLogs  peerBotDropLogs
}

// One diagnostic per bot and reason per hour, including across registry
// reloads: a list that was corrected and still does not admit the bot says
// why at the bot's next post. Expired keys are removed as new diagnostics
// arrive; no message text is retained.
type peerBotDropLogs struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (l *peerBotDropLogs) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, ok := l.last[key]; ok && now.Sub(last) < time.Hour {
		return false
	}
	for k, last := range l.last {
		if now.Sub(last) >= time.Hour {
			delete(l.last, k)
		}
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	l.last[key] = now
	return true
}

var missingPeerRegistryDropLogs peerBotDropLogs

func (r *peerBotsRegistry) logDroppedBot(reason string, msg slackMessageEvent, botID, appID, botUserID string) {
	r.logBotLine(reason, "dropped", msg, botID, appID, botUserID)
}

// logBotLine says once an hour what became of a bot's line and why, with the
// ids an operator needs for peer_bots.json.
func (r *peerBotsRegistry) logBotLine(reason, fate string, msg slackMessageEvent, botID, appID, botUserID string) {
	limiter := &missingPeerRegistryDropLogs
	if r != nil {
		limiter = &r.dropLogs
	}
	// A post without a bot id is told apart by the other ids it declares.
	author := botID
	if author == "" {
		author = appID + "|" + botUserID
	}
	if limiter.allow(author+"|"+reason, time.Now()) {
		log.Printf("peer-bot: %s chan=%q ts=%q bot_id=%q app_id=%q bot_user_id=%q — %s",
			reason, msg.Channel, msg.TS, botID, appID, botUserID, fate)
	}
}

// peerBotsSnapshot is a parsed-but-not-yet-committed view of peer_bots.json.
// nil = "file absent" sentinel — same SIGHUP semantics as the siblings.
type peerBotsSnapshot struct {
	peers     []peerBotEntry
	immediate map[string]bool
}

// maxPeerBotsBytes caps the JSON file size; a fleet allowlist is a handful
// of entries, so 1 MiB is orders of magnitude above any healthy install.
const maxPeerBotsBytes = 1 << 20

// newPeerBotsRegistry opens (or treats-as-empty) the registry at diskPath.
// A missing file yields an empty allowlist — peer visibility simply stays
// off and every bot-authored message keeps the legacy drop behavior.
func newPeerBotsRegistry(diskPath string) (*peerBotsRegistry, error) {
	r := &peerBotsRegistry{diskPath: diskPath, immediate: map[string]bool{}}
	snap, err := parsePeerBots(diskPath)
	if err != nil {
		return nil, fmt.Errorf("load peer bots from %s: %w", diskPath, err)
	}
	if snap != nil {
		r.peers, r.immediate = snap.peers, snap.immediate
	}
	return r, nil
}

// parsePeerBots reads diskPath into a ready-to-commit snapshot. nil + nil =
// "file absent" sentinel for SIGHUP semantics. Entries missing a label or
// carrying no identifier at all are rejected at parse time so a corrupt
// write can't silently widen or blank the allowlist.
func parsePeerBots(diskPath string) (*peerBotsSnapshot, error) {
	if diskPath == "" {
		return nil, nil
	}
	f, err := openRegistryFile(diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPeerBotsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", diskPath, err)
	}
	if int64(len(data)) > maxPeerBotsBytes {
		return nil, fmt.Errorf("peer bots file %s exceeds %d bytes", diskPath, maxPeerBotsBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var stored peerBotsFile
	if err := dec.Decode(&stored); err != nil {
		return nil, fmt.Errorf("decode peer bots: %w", err)
	}
	for i, p := range stored.Peers {
		if strings.TrimSpace(p.Label) == "" {
			return nil, fmt.Errorf("peer bots: entry %d has empty label", i)
		}
		if p.AppID == "" && p.BotID == "" && p.BotUserID == "" {
			return nil, fmt.Errorf("peer bots: entry %d (%q) has no app_id, bot_id, or bot_user_id", i, p.Label)
		}
		if p.LinesPerHour != nil && *p.LinesPerHour < 0 {
			return nil, fmt.Errorf("peer bots: entry %d (%q) has a negative lines_per_hour", i, p.Label)
		}
	}
	immediate := make(map[string]bool, len(stored.ImmediateChannels))
	for i, ch := range stored.ImmediateChannels {
		if strings.TrimSpace(ch) == "" {
			return nil, fmt.Errorf("peer bots: immediate_channels entry %d is empty", i)
		}
		immediate[ch] = true
	}
	return &peerBotsSnapshot{peers: stored.Peers, immediate: immediate}, nil
}

// Stage parses the on-disk file into a snapshot ready for atomic Commit.
// nil snapshot + nil error = file absent, preserve live state.
func (r *peerBotsRegistry) Stage() (*peerBotsSnapshot, error) {
	return parsePeerBots(r.diskPath)
}

// Commit atomically swaps the in-memory snapshot under the write lock.
func (r *peerBotsRegistry) Commit(snap *peerBotsSnapshot) {
	if snap == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.peers, r.immediate = snap.peers, snap.immediate
}

// Len returns the number of allowlisted peers currently loaded, for the
// startup / SIGHUP log lines. Nil-safe.
func (r *peerBotsRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.peers)
}

// matchPeer returns the first allowlist entry matching the author's
// event-declared identifiers (bot_id, or the author app id from the event /
// bot_profile). An entry that only names a bot_user_id matches later,
// against the bots.info resolution — see deliverPeerBotMessage. Nil-safe.
func (r *peerBotsRegistry) matchPeer(botID, authorAppID string) (peerBotEntry, bool) {
	if r == nil {
		return peerBotEntry{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.peers {
		if p.BotID != "" && p.BotID == botID {
			return p, true
		}
		if p.AppID != "" && authorAppID != "" && p.AppID == authorAppID {
			return p, true
		}
	}
	return peerBotEntry{}, false
}

// matchPeerByBotUserID returns the first entry whose bot_user_id equals the
// resolved author user id — the fallback for entries configured with only a
// bot_user_id (no bot_id/app_id the event could match directly). Nil-safe.
func (r *peerBotsRegistry) matchPeerByBotUserID(botUserID string) (peerBotEntry, bool) {
	if r == nil || botUserID == "" {
		return peerBotEntry{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.peers {
		if p.BotUserID != "" && p.BotUserID == botUserID {
			return p, true
		}
	}
	return peerBotEntry{}, false
}

// Why a bot's line is not admitted, as its log line names it.
const (
	botIncompleteEvent = "incomplete event"
	botNoContent       = "no text or file"
	botOwnPost         = "own post"
	botUnresolvable    = "author cannot be resolved"
	botDeleted         = "deleted bot"
	botUnknownHere     = "bot unknown to this workspace"
	botContradicted    = "contradicted identity"
	botOutsideUnlisted = "unlisted bot of another company"
	botOutsidePartial  = "bot of another company not matched by app_id and bot_id or bot_user_id"
	botOutsideUser     = "bot of another company names a user its bot_profile and the list do not"
	botOutsideOverCap  = "bot of another company over the hourly cap"
)

// declaredBotAuthor is what a bot's event says about its own author: the app
// and user id at the top level, else in bot_profile. consistent is false when
// the two places name different ids, the bot id included.
func declaredBotAuthor(msg slackMessageEvent) (info companyBotInfo, consistent bool) {
	p := parseBotProfile(msg.BotProfile)
	consistent = true
	pick := func(top, profile string) string {
		if top == "" {
			return profile
		}
		if profile != "" && profile != top {
			consistent = false
		}
		return top
	}
	pick(msg.BotID, p.ID)
	info = companyBotInfo{AppID: pick(msg.AppID, p.AppID), UserID: pick(msg.User, p.UserID)}
	return info, consistent
}

// matchOutsideBot finds the entry that admits a bot bots.info does not know,
// from the ids its event declares. Nothing else vouches for that author, so
// one id is not enough: one entry must name the declared app_id and the
// declared bot_id or bot_user_id, and no other id than the declared ones. A
// user the event names (userNamed) without its bot_profile agreeing may be a
// person posting through the app, so the entry must name that user. reason is
// empty on a match, else why there is none. Nil-safe.
func (r *peerBotsRegistry) matchOutsideBot(botID string, info companyBotInfo, userNamed bool) (entry peerBotEntry, reason string) {
	reason = botOutsideUnlisted
	if r == nil {
		return peerBotEntry{}, reason
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.peers {
		app := p.AppID != "" && p.AppID == info.AppID
		bot := p.BotID != "" && p.BotID == botID
		user := p.BotUserID != "" && p.BotUserID == info.UserID
		if !app && !bot && !user {
			continue
		}
		switch {
		case (p.AppID != "" && info.AppID != "" && !app) ||
			(p.BotID != "" && botID != "" && !bot) ||
			(p.BotUserID != "" && info.UserID != "" && !user):
			reason = botContradicted
		case !app || !(bot || user):
			reason = botOutsidePartial
		case userNamed && !user:
			reason = botOutsideUser
		default:
			return p, ""
		}
	}
	return peerBotEntry{}, reason
}

// immediateChannel exposes the deprecated config value for compatibility
// tests. Delivery no longer consults it: every channel is immediate.
func (r *peerBotsRegistry) immediateChannel(channel string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.immediate[channel]
}

// peerContextItem is one failed forward awaiting recovery. Text is whole;
// this queue has no ambient traffic, item clip or silent eviction.
type peerContextItem struct {
	Label, ActorID, Channel, TS, ThreadTS, Text, Files string
	// Keep the original envelope's attachment capabilities and provenance
	// through recovery and any later held-delivery dead letter.
	inbound externalInboundMessage
}

type peerContextBuffer struct {
	mu      sync.Mutex
	pending map[string][]peerContextItem
}

func newPeerContextBuffer() *peerContextBuffer {
	return &peerContextBuffer{pending: make(map[string][]peerContextItem)}
}

func (b *peerContextBuffer) add(item peerContextItem) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, queued := range b.pending[item.Channel] {
		if queued.TS == item.TS {
			return
		}
	}
	b.pending[item.Channel] = append(b.pending[item.Channel], item)
}

func (b *peerContextBuffer) flush(channel string) ([]peerContextItem, int) {
	if b == nil {
		return nil, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	items := b.pending[channel]
	delete(b.pending, channel)
	return items, 0
}

// Restore precedes concurrent arrivals; same-ts redeliveries cannot duplicate
// the queue. The old dropped parameter is always zero in new deliveries.
func (b *peerContextBuffer) restore(channel string, items []peerContextItem, _ int) {
	if b == nil || len(items) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	combined := append(append([]peerContextItem(nil), items...), b.pending[channel]...)
	seen := map[string]bool{}
	kept := combined[:0]
	for _, item := range combined {
		if !seen[item.TS] {
			kept = append(kept, item)
			seen[item.TS] = true
		}
	}
	b.pending[channel] = kept
}

func (b *peerContextBuffer) contains(channel, ts string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.pending[channel] {
		if item.TS == ts {
			return true
		}
	}
	return false
}

func (b *peerContextBuffer) count(channel string) int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending[channel])
}

func formatPeerContextLine(item peerContextItem) string {
	msg := externalInboundMessage{
		Conversation:      conversationRef{ConversationID: item.Channel},
		Actor:             externalActor{ID: item.ActorID, DisplayName: item.Label, IsBot: true},
		ProviderMessageID: item.TS, ReplyToMessageID: item.ThreadTS,
	}
	anchor := ""
	if item.ThreadTS != "" && item.ThreadTS != item.TS {
		anchor = formatThreadReplyAnchor(item.ThreadTS, "", "")
	}
	return minimalReminder(config{}, msg, item.Text, item.Files, anchor)
}

func formatPeerContextBlock(items []peerContextItem, _ int) string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, formatPeerContextLine(item))
	}
	return strings.Join(lines, "\n\n")
}

func recordRecoveredPeers(cfg config, items []peerContextItem) {
	for _, item := range items {
		cfg.deliveredIDs.record("", item.Channel, item.TS)
		cfg.channelClaims.commit(channelDeliveryClaimKey(item.Channel, item.TS))
	}
}

func attachRecoveredPeers(msg *externalInboundMessage, items []peerContextItem) {
	if len(items) == 0 {
		return
	}
	msg.Attachments = append([]externalAttachment(nil), msg.Attachments...)
	msg.trustedFilePaths = append([]string(nil), msg.trustedFilePaths...)
	for _, item := range items {
		msg.Attachments = append(msg.Attachments, item.inbound.Attachments...)
		msg.trustedFilePaths = append(msg.trustedFilePaths, item.inbound.trustedFilePaths...)
	}
}

func (item peerContextItem) withholdRejectedAttachments(cause error) peerContextItem {
	if permanentDeliveryFailure(cause) && len(item.inbound.Attachments) > 0 {
		p := withholdAttachments(pendingChannelInbound{inbound: item.inbound, body: item.Text, files: item.Files}, cause)
		item.inbound, item.Files = p.inbound, p.files
	}
	return item
}

// postWithPeerRecovery keeps a refused rider from charging an unrelated
// successor's rejection ladder. A payload refusal returns riders to the FIFO
// and retries the new message alone, visibly counting every deferred entry.
func postWithPeerRecovery(cfg config, base externalInboundMessage, items []peerContextItem) (externalInboundMessage, []peerContextItem, deliveryReceipt, error) {
	post := func(msg externalInboundMessage) (deliveryReceipt, error) {
		r, err := postInboundWithReceipt(cfg, msg)
		for attempt := 0; err == nil && r.verdict(cfg.deliveryReceiptGate) == receiptUnconfirmed && attempt < deliveryReceiptRepostAttempts && cfg.inboundRecovery == nil && !cfg.recoveryReplay && receiptRepostAllowed(cfg); attempt++ {
			log.Printf("inbound: chan=%s ts=%s gc did not vouch for delivery — re-posting in place (attempt %d/%d)",
				msg.Conversation.ConversationID, msg.ProviderMessageID, attempt+1, deliveryReceiptRepostAttempts)
			r, err = postInboundWithReceipt(cfg, msg)
		}
		return r, err
	}
	channel := base.Conversation.ConversationID
	env := base
	env.Text, items = peerRecovery(cfg, channel, base.Text, items)
	attachRecoveredPeers(&env, items)
	receipt, err := post(env)
	if !permanentDeliveryFailure(err) || len(items) == 0 {
		return env, items, receipt, err
	}
	for i := range items {
		items[i] = items[i].withholdRejectedAttachments(err)
	}
	cfg.peerContext.restore(channel, items, 0)
	env = base
	env.Text += fmt.Sprintf("\n[%d omitted — awaiting delivery]", cfg.peerContext.count(channel))
	receipt, err = post(env)
	return env, nil, receipt, err
}

// peerAuthorIdentifiers extracts the author-declared identifiers of a
// bot-authored message event: the bot id and the author app id (event-level
// app_id, falling back to bot_profile.app_id).
func peerAuthorIdentifiers(msg slackMessageEvent) (botID, authorAppID string) {
	authorAppID = msg.AppID
	if authorAppID == "" {
		authorAppID = parseBotProfileAppID(msg.BotProfile)
	}
	return msg.BotID, authorAppID
}

// parseBotProfileName extracts bot_profile.name from a raw bot_profile
// object, tolerating absence — display-only input for unknownBotLabel.
func parseBotProfileName(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var bp struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &bp); err != nil {
		return ""
	}
	return bp.Name
}

// unknownBotLabel picks the provenance label for a bot with no allowlist
// entry (gp-9e7 item 3): the event's own bot_profile name, the bots.info
// name, then the resolved bot user id / bot id as last resorts. Display
// only — identity checks ran against the resolution before this point.
func unknownBotLabel(msg slackMessageEvent, botID string, info companyBotInfo) string {
	if name := strings.TrimSpace(parseBotProfileName(msg.BotProfile)); name != "" {
		return name
	}
	if name := strings.TrimSpace(info.Name); name != "" {
		return name
	}
	if info.UserID != "" {
		return info.UserID
	}
	return botID
}

// maybeDeliverPeerBotMessage admits an allowlisted non-self author, or an
// unlisted one's native tag of our bot user under the hourly cap (gp-expz),
// then uses the ordinary single-message composer, delivery receipt and dedup
// path. A bot of another company, which bots.info does not know, is admitted
// in a room shared with it when the list names both its ids, every line under
// the hourly cap of its entry (gp-t13tc). No line is dropped without a log
// line.
// A bot's text does not grant aliases or change channel ownership.
func maybeDeliverPeerBotMessage(cfg config, env slackEventEnvelope, msg slackMessageEvent) {
	// Only plain "message" events. A peer post @-mentioning our bot ALSO
	// fires an app_mention delivery for the same ts (hw-vzd5y edge case 2);
	// admitting both would double-deliver the post since the two carry
	// distinct event_ids that dedup cannot collapse. The app_mention twin
	// is a tag of our bot user, so it still leaves a line (gp-expz).
	if msg.Channel == "" || msg.TS == "" {
		cfg.peerBots.logDroppedBot(botIncompleteEvent, msg, msg.BotID, msg.AppID, msg.User)
		return
	}
	if msg.Type != "message" {
		if msg.Type == "app_mention" {
			log.Printf("peer-bot: app_mention twin of a bot's tag chan=%q ts=%q bot_id=%q — its message event carries the line",
				msg.Channel, msg.TS, msg.BotID)
		}
		return
	}
	if strings.TrimSpace(msg.Text) == "" && len(msg.Files) == 0 {
		cfg.peerBots.logDroppedBot(botNoContent, msg, msg.BotID, msg.AppID, msg.User)
		return
	}

	botID, authorAppID := peerAuthorIdentifiers(msg)
	// A native tag of our own bot user is never dropped or held silently
	// (gp-expz): each such exit below logs every time and alarms hourly.
	// Our bot user is the receiving app's own, and also the configured
	// switchboard identity: a persona app's copy of a tag of the
	// switchboard must see it too (gp-00be item 4).
	tagged := slackTextMentionsUser(msg.Text, env.botUserID()) ||
		(cfg.companySelfBotUserID != "" && slackTextMentionsUser(msg.Text, cfg.companySelfBotUserID))
	tagNotDelivered := func(reason string, info companyBotInfo) {
		if tagged {
			cfg.peerBotTags.notDelivered(reason, msg, botID, unknownBotLabel(msg, botID, info))
		}
	}
	// dropBot writes the hourly line with the author's ids; a tag also gets
	// its own line and alarm.
	dropBot := func(reason string, info companyBotInfo, appID, userID string) {
		tagNotDelivered("dropped ("+reason+")", info)
		cfg.peerBots.logDroppedBot(reason, msg, botID, appID, userID)
	}

	// Self-guard (safety rule 1): our own posts must never come back to us,
	// even when the operator misconfigures the allowlist with our own app.
	// Outside company rooms, a post authored by any loaded directory agent's
	// app is also this adapter's own (gp-bs9bt item 6). Checked on the ids
	// the event declares here, and on the resolved ones below.
	selfAppIDs := make([]string, 0, 2)
	if cfg.slackAppID != "" {
		selfAppIDs = append(selfAppIDs, cfg.slackAppID)
	}
	if env.APIAppID != "" {
		selfAppIDs = append(selfAppIDs, env.APIAppID)
	}
	selfUserIDs := make([]string, 0, 2)
	if own := env.botUserID(); own != "" {
		selfUserIDs = append(selfUserIDs, own)
	}
	if cfg.companySelfBotUserID != "" {
		selfUserIDs = append(selfUserIDs, cfg.companySelfBotUserID)
	}
	var companyDir *CompanyDirectory
	if cfg.companyGateway != nil && cfg.companyGateway.dirStore != nil {
		companyDir = cfg.companyGateway.dirStore.Snapshot()
	}
	ownAuthor := func(appID, userID string) bool {
		if containsString(selfAppIDs, appID) || containsString(selfUserIDs, userID) {
			return true
		}
		if companyDir == nil {
			return false
		}
		if _, ok := companyDir.AgentByAppID(appID); ok {
			return true
		}
		_, ok := companyDir.AgentByBotUserID(userID)
		return ok
	}
	if ownAuthor(authorAppID, msg.User) {
		cfg.peerBots.logDroppedBot(botOwnPost, msg, botID, authorAppID, msg.User)
		return
	}

	allowPriorityBot := cfg.ackedDelivery != nil && cfg.ackedDelivery.AllowPriorityUserBotPost(msg.User)

	entry, matched := cfg.peerBots.matchPeer(botID, authorAppID)

	// Every inbound requires a definitive bots.info resolution of the author's
	// bot user id and can prove it is not our own. Reuses the company
	// gateway's resolver scaffolding (company_authors.go); the per-bot
	// TTL cache keeps this to one API call per bot, not per post. Without
	// a bot_id there is nothing to resolve against — drop.
	if cfg.peerAuthors == nil || botID == "" {
		if allowPriorityBot {
			deliverPriorityUserBotPost(cfg, env, msg, botID, authorAppID)
			return
		}
		dropBot(botUnresolvable, companyBotInfo{}, authorAppID, msg.User)
		return
	}
	info, outcome := cfg.peerAuthors.Resolve(botID)
	// outside: a bot of another company. bots.info knows only the bots
	// installed in this workspace, so in a room shared with another company
	// a definitive "no such bot" is not the end: the ids the event declares
	// stand in for the resolution. Every check below runs on them, and
	// matchOutsideBot then asks for two of them in one list entry. A bot
	// deleted here is known here, and stays dropped.
	outside := false
	if outcome != botResolveOK {
		if allowPriorityBot {
			deliverPriorityUserBotPost(cfg, env, msg, botID, authorAppID)
			return
		}
		if outcome == botResolveTransient {
			log.Printf("peer-bot: bots.info transient failure for bot_id=%s chan=%s ts=%s — bot post dropped (context is best-effort)",
				botID, msg.Channel, msg.TS)
			tagNotDelivered("dropped (author not resolved)", info)
			return
		}
		deleted := info.Deleted
		var consistent bool
		info, consistent = declaredBotAuthor(msg)
		switch {
		case deleted:
			dropBot(botDeleted, info, info.AppID, info.UserID)
			return
		case !env.IsExtSharedChannel:
			dropBot(botUnknownHere, info, info.AppID, info.UserID)
			return
		case !consistent:
			dropBot(botContradicted, info, info.AppID, info.UserID)
			return
		}
		outside = true
	}
	// Self-guard, resolved ids (safety rule 1) — checked BEFORE any priority
	// bot admission so our own adapter posts can never self-loop.
	if ownAuthor(info.AppID, info.UserID) {
		cfg.peerBots.logDroppedBot(botOwnPost, msg, botID, info.AppID, info.UserID)
		return
	}
	// A directory agent's ids do not count here: only the adapter's own app
	// or bot user, compared with the author's, proves the author is not the
	// switchboard itself.
	provenNotSelf := (info.AppID != "" && len(selfAppIDs) > 0) || (info.UserID != "" && len(selfUserIDs) > 0)
	// Corroborate event-declared identifiers against the resolution, same
	// checklist as resolveCompanyAuthor: a mismatch fails closed.
	if msg.AppID != "" && msg.AppID != info.AppID {
		if allowPriorityBot {
			deliverPriorityUserBotPost(cfg, env, msg, botID, authorAppID)
			return
		}
		dropBot(botContradicted, info, msg.AppID, info.UserID)
		return
	}
	if bp := parseBotProfileAppID(msg.BotProfile); bp != "" && bp != info.AppID {
		if allowPriorityBot {
			deliverPriorityUserBotPost(cfg, env, msg, botID, authorAppID)
			return
		}
		dropBot(botContradicted, info, bp, info.UserID)
		return
	}
	// Human corroboration (fix round 3b), completing the
	// resolveCompanyAuthor checklist: a bot-shaped event can carry a
	// `user` field, and when it names anyone the resolution does not
	// corroborate — a different user id, or no resolved user id at all
	// (bots.info may legitimately omit user_id) — this may be a HUMAN
	// message dressed as a bot. A human must never be buffered or woken
	// as a bot: drop — UNLESS guaranteed delivery explicitly enables
	// allow_priority_user_bot_posts for this priority_users human.
	if msg.User != "" && msg.User != info.UserID {
		if allowPriorityBot {
			appID := authorAppID
			if appID == "" {
				appID = info.AppID
			}
			deliverPriorityUserBotPost(cfg, env, msg, botID, appID)
			return
		}
		dropBot(botContradicted, info, info.AppID, msg.User)
		return
	}

	if !provenNotSelf {
		log.Printf("peer-bot: cannot prove bot_id=%s is not self (resolved app=%q user=%q; self ids known: apps=%d users=%d) chan=%s ts=%s — dropped fail-closed",
			botID, info.AppID, info.UserID, len(selfAppIDs), len(selfUserIDs), msg.Channel, msg.TS)
		tagNotDelivered("dropped (cannot prove not self)", info)
		return
	}

	if outside {
		var reason string
		entry, reason = cfg.peerBots.matchOutsideBot(botID, info, msg.User != "" && parseBotProfile(msg.BotProfile).UserID == "")
		if reason != "" {
			dropBot(reason, info, info.AppID, info.UserID)
			return
		}
		matched = true
	}
	if !matched {
		// Re-match with the RESOLVED app id (gp-bhq D): an app_id-only
		// entry can never match a sparse event — one carrying neither
		// app_id nor bot_profile.app_id on the wire — but bots.info just
		// resolved the author's real app id, and the corroboration
		// checks above proved the event contradicts nothing about it.
		// Without this the peer silently degrades to an unknown bot,
		// losing its label and its admission to the inbound path.
		// Deliberately AFTER the fail-closed self-guard: an author that
		// cannot be proven not-self never reaches any match.
		entry, matched = cfg.peerBots.matchPeer(botID, info.AppID)
	}
	if !matched {
		entry, matched = cfg.peerBots.matchPeerByBotUserID(info.UserID)
	}
	unlisted := false
	if matched {
		// Config corroboration: an entry that pins ids the resolution
		// contradicts does not match (fail closed) — and a contradicted
		// author must not slip through as a generic unknown bot either,
		// so this stays a hard drop. matchOutsideBot has already checked an
		// outside bot's entry, where an id the event leaves out is missing,
		// not contradicted.
		if !outside && ((entry.BotID != "" && entry.BotID != botID) ||
			(entry.BotUserID != "" && entry.BotUserID != info.UserID) ||
			(entry.AppID != "" && info.AppID != "" && entry.AppID != info.AppID)) {
			dropBot(botContradicted, info, info.AppID, info.UserID)
			return
		}
	} else {
		if allowPriorityBot {
			appID := authorAppID
			if appID == "" {
				appID = info.AppID
			}
			deliverPriorityUserBotPost(cfg, env, msg, botID, appID)
			return
		}
		if !tagged {
			cfg.peerBots.logDroppedBot("unlisted", msg, botID, info.AppID, info.UserID)
			return // Only the allowlist, or a tag of our bot user, originates an inbound.
		}
		// An unlisted bot that natively tags our bot user asks us, as a
		// human's tag does (gp-expz): admitted under the hourly cap below,
		// and marked as an outside party's words.
		entry = peerBotEntry{Label: unlistedBotLabel(msg, botID, info)}
		unlisted = true
	}

	actorID := info.UserID
	if actorID == "" {
		actorID = botID
	}
	body := rewriteSlackUserMentions(cfg, msg.Text)
	if unlisted {
		body = unlistedBotTagMarker + "\n" + body
	}
	attachments := downloadSlackFiles(cfg, msg.Channel, msg.TS, msg.Files)
	files := formatInboundFilesBlock(msg.Files, attachments)
	inbound := externalInboundMessage{
		ProviderMessageID: msg.TS,
		Conversation: conversationRef{ScopeID: cfg.cityName, Provider: cfg.provider, AccountID: cfg.accountID,
			ConversationID: msg.Channel, Kind: slackKindFromChannelType(msg.ChannelType, msg.Channel)},
		Actor: externalActor{ID: actorID, DisplayName: entry.Label, IsBot: true},
		Text:  body, ReplyToMessageID: msg.ThreadTS, Attachments: attachments,
		DedupKey: "slack-" + msg.TS, ReceivedAt: time.Now().UTC(),
	}
	item := peerContextItem{Label: entry.Label, ActorID: actorID, Channel: msg.Channel,
		TS: msg.TS, ThreadTS: msg.ThreadTS, Text: body, Files: files, inbound: inbound}
	lostForSession := func() { tagNotDelivered("lost for a mention-only session", info) }
	// Every line of a bot of another company, tag or not, is under the hourly
	// cap of its entry: both sides hear each other's every line, so without
	// it two assistants could answer each other without end.
	capped := unlisted || outside
	perHour := cfg.peerBotTags.unlistedPerHour()
	if outside {
		perHour = entry.linesPerHour()
	}
	overCap := func() {
		if !tagged {
			cfg.peerBots.logBotLine(botOutsideOverCap, "held for the channel's next delivery", msg, botID, info.AppID, info.UserID)
			return
		}
		if len(cfg.mentionOnly.ForChannel(msg.Channel)) > 0 {
			cfg.peerBotTags.holdForSessions(item, botID)
		}
		cfg.peerBotTags.overCap(msg, botID, unknownBotLabel(msg, botID, info), perHour)
	}
	// Like an urgent human arrival, deliver older buffered messages first.
	// No twin is withheld: a queued same-ts copy can settle normally, and
	// the delivered-ID check below then suppresses this duplicate. A line
	// over the cap wakes nobody, so it leaves them where they are.
	if !capped || cfg.peerBotTags.wouldAdmit(botID, msg.Channel, msg.TS, perHour) {
		cfg.coalescer.flushAheadOf(msg.Channel, "")
	}
	release := cfg.coalescer.holdDelivery(msg.Channel)
	defer release()
	// The channel copy is delivered, or queued (a queued copy owns
	// recovery), already: another app's copy of this event, or a duplicate
	// Slack event, got here first. A duplicate must not send the line again,
	// as the new message or as a rider. But that first copy may not have
	// seen the tag (a persona app's copy of a tag of the switchboard), so a
	// tag still owes the room's mention-only sessions their copy. It
	// settles on its own per-session claims and records, not on the
	// channel's (gp-00be item 4): a session already reached is skipped. A
	// capped bot's line only when it was admitted. When no copy before this
	// one saw the tag (firstTagged), no session was reached: the tag takes
	// the room's held tags along, and an outside bot's line that was held is
	// held as a tag now, also when it has ridden a channel delivery since.
	if cfg.deliveredIDs.seen("", msg.Channel, msg.TS) || cfg.peerContext.contains(msg.Channel, msg.TS) {
		if !tagged {
			return
		}
		firstTagged := cfg.peerBotTags.takeUntagged(msg.Channel, msg.TS)
		if !capped || cfg.peerBotTags.admittedOrigin(botID, msg.Channel, msg.TS) {
			pending, _ := peerBotPending(cfg, env, msg, inbound, body, files, entry.Label)
			deliverBotTagToMentionOnly(cfg, peerBotSessionCopy(cfg, pending), msg.Files, files, firstTagged, lostForSession)
		} else if firstTagged {
			overCap()
		}
		return
	}
	if !tagged {
		cfg.peerBotTags.noteUntagged(msg.Channel, msg.TS)
	}
	// Over the hourly cap a capped bot's line is held, never a wake: it
	// rides the channel's next delivery, like a failed forward, and a tag
	// also the room's next bot-tag injection into its mention-only sessions
	// (gp-00be item 8).
	if capped && !cfg.peerBotTags.admit(botID, msg.Channel, msg.TS, perHour) {
		cfg.peerContext.add(item)
		overCap()
		return
	}
	pending, complete := peerBotPending(cfg, env, msg, inbound, body, files, entry.Label)
	// A delivered tag also reaches the room's mention-only sessions, which
	// never see the channel copy, as a person's tag does (gp-expz) — with
	// the thread's context, built first (gp-00be item 6).
	if tagged {
		deliverBotTagToMentionOnly(cfg, peerBotSessionCopy(cfg, pending), msg.Files, files, true, lostForSession)
	}
	if err := deliverCoalescedBatch(cfg, msg.Channel, []pendingChannelInbound{pending}); err != nil {
		var unvouched *unvouchedDeliveryError
		if cfg.inboundRecovery != nil && errors.As(err, &unvouched) {
			if holdErr := cfg.inboundRecovery.hold(pending, unvouched.receipt, false); holdErr != nil {
				log.Printf("peer-bot: HOLD retained with receipt in memory; persistence retry needed: %v", holdErr)
			}
			tagNotDelivered("held for delivery proof", info)
			return
		}
		cfg.peerContext.add(item.withholdRejectedAttachments(err))
		log.Printf("peer-bot: immediate forward failed chan=%s ts=%s — queued for recovery", msg.Channel, msg.TS)
		tagNotDelivered("queued after a failed forward", info)
		return
	}
	if complete {
		cfg.threadContextCache.markDelivered("", msg.Channel, msg.ThreadTS, msg.TS)
	}
	log.Printf("peer-bot: delivered immediate post chan=%s ts=%s label=%q", msg.Channel, msg.TS, entry.Label)

}

// peerBotPending is a peer line's channel copy with its thread context: in
// full mode a thread reply's preamble (the parent and the replies since the
// channel audience's last delivery, with the incomplete-context notice when
// the fetch failed) and its anchor. complete says the fetch succeeded.
func peerBotPending(cfg config, env slackEventEnvelope, msg slackMessageEvent, inbound externalInboundMessage, body, files, label string) (pending pendingChannelInbound, complete bool) {
	pending = pendingChannelInbound{inbound: inbound, body: body, files: files}
	if msg.ThreadTS != "" && msg.ThreadTS != msg.TS {
		author, line := cfg.injectionParents.get(msg.Channel, msg.ThreadTS)
		if !cfg.minimalInjection() && cfg.threadContextCache != nil {
			ctx, cancel := context.WithTimeout(context.Background(), threadContextFetchTimeout)
			replies, err := fetchThreadReplies(ctx, cfg.slackBotToken, msg.Channel, msg.ThreadTS, cfg.slackThreadContextLimit, msg.TS)
			cancel()
			window := injectionWindow{MessageTS: msg.TS, ThreadTS: msg.ThreadTS, Known: true}
			classifier := newThreadBotClassifier(cfg, env).classify
			for _, m := range replies {
				if m.TS == msg.ThreadTS {
					author = resolveUserDisplayName(cfg, m.User)
					if m.BotID != "" {
						author, _ = classifier(m)
					}
					line = rewriteSlackUserMentions(cfg, m.Text)
					break
				}
			}
			already := func(ts string) bool {
				// Flush-ahead can fail or defer under backoff. A still-pending
				// message is not evidence of delivery and must remain quoted.
				return cfg.deliveredIDs.seen("", msg.Channel, ts)
			}
			pending.preamble = formatThreadContextPreamble(replies, msg.ThreadTS, msg.TS,
				cfg.threadContextCache.lastDeliveredFor("", msg.Channel, msg.ThreadTS),
				func(id string) string { return resolveUserDisplayName(cfg, id) }, already, classifier, &window)
			if err != nil {
				pending.preamble = threadContextIncompleteNotice + pending.preamble
			} else {
				complete = true
			}
			pending.preamble = rewriteSlackUserMentions(cfg, pending.preamble)
			pending.inbound.injectionWindows = []injectionWindow{window}
		}
		pending.threadAnchor = formatThreadReplyAnchor(msg.ThreadTS, author, line)
	} else if cfg.minimalInjection() {
		cfg.injectionParents.remember(msg.Channel, msg.TS, label, body)
	}
	return pending, complete
}

// peerBotSessionCopy is the mention-only sessions' copy of a peer line: in
// full mode the thread preamble ahead of the line, as a person's tag carries
// it (slack-v0.template.md); minimal mode keeps its own short form, whose
// anchor names the parent.
func peerBotSessionCopy(cfg config, pending pendingChannelInbound) externalInboundMessage {
	in := pending.inbound
	if !cfg.minimalInjection() && pending.preamble != "" {
		in.Text = pending.preamble + in.Text
	}
	return in
}

// sortedPeerLabels returns the loaded allowlist labels, sorted, for tests
// and log lines.
func (r *peerBotsRegistry) sortedPeerLabels() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.peers))
	for _, p := range r.peers {
		out = append(out, p.Label)
	}
	sort.Strings(out)
	return out
}

// deliverPriorityUserBotPost admits a priority_users message carrying an
// unlisted/contradicted bot_id (behind allow_priority_user_bot_posts) with an
// explicit provenance tag and write-ahead acknowledged delivery.
func deliverPriorityUserBotPost(cfg config, env slackEventEnvelope, msg slackMessageEvent, botID, appID string) {
	if cfg.ackedDelivery == nil || !cfg.ackedDelivery.AllowPriorityUserBotPost(msg.User) {
		return
	}
	prov := "via bot_id=" + botID
	if appID != "" {
		prov += " app_id=" + appID
	}
	body := rewriteSlackUserMentions(cfg, msg.Text)
	attachments := downloadSlackFiles(cfg, msg.Channel, msg.TS, msg.Files)
	files := formatInboundFilesBlock(msg.Files, attachments)
	taggedBody := "[" + prov + "] " + body
	if files != "" {
		taggedBody += "\n\n" + files
	}
	inbound := externalInboundMessage{
		ProviderMessageID: msg.TS,
		Conversation: conversationRef{
			ScopeID:        cfg.cityName,
			Provider:       cfg.provider,
			AccountID:      cfg.accountID,
			ConversationID: msg.Channel,
			Kind:           slackKindFromChannelType(msg.ChannelType, msg.Channel),
		},
		Actor: externalActor{
			ID:          msg.User,
			DisplayName: resolveUserDisplayName(cfg, msg.User),
			IsBot:       false,
		},
		Text:             taggedBody,
		ReplyToMessageID: msg.ThreadTS,
		Attachments:      attachments,
		DedupKey:         "slack-" + msg.TS,
		ReceivedAt:       time.Now().UTC(),
	}
	id, taggedInbound, alreadyAcked, err := cfg.ackedDelivery.Admit(
		inbound,
		captureRecoveryParts(pendingChannelInbound{inbound: inbound, body: taggedBody, files: files}),
		msg.User, "priority_user", "", prov,
	)
	if err != nil {
		log.Printf("peer-bot priority user write-ahead failed chan=%s ts=%s: %v", msg.Channel, msg.TS, err)
		return
	}
	if alreadyAcked {
		return
	}
	targetSession := cfg.ackedDelivery.resolveTargetSession(msg.Channel, "")
	inc, running, canonical, probeOK, drainedSelf := cfg.ackedDelivery.PrepareLiveDispatch(context.Background(), targetSession, id)
	if probeOK && !running {
		cfg.ackedDelivery.RecordDispatchResult(id, canonical, "", false, deliveryReceipt{}, nil)
		return
	}
	if drainedSelf || (inc != "" && cfg.ackedDelivery.AlreadyDispatchedTo(id, inc)) {
		return
	}
	if !cfg.ackedDelivery.AcquireDispatchClaim(id) {
		return
	}
	defer cfg.ackedDelivery.ReleaseDispatchClaim(id)
	taggedInbound.ackedIncarnationKey = inc
	receipt, postErr := postInboundWithReceipt(cfg, taggedInbound)
	cfg.ackedDelivery.RecordDispatchResult(id, canonical, inc, running, receipt, postErr)
	log.Printf("peer-bot: admitted priority user post with provenance=%q chan=%s ts=%s user=%s delivery_id=%s",
		prov, msg.Channel, msg.TS, msg.User, id)
}
