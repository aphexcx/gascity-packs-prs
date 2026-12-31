package main

import (
	"cmp"
	"log"
	"slices"
	"strings"
)

// company_outside_bot.go: tags of seats by a bot that is no member seat of the
// room.
//
// A native tag of a seat reaches that seat whoever wrote it. The author need not
// stand in the directory: an app that somebody else runs, a webhook, or an agent
// of the company that is no member of this room wakes the tagged seat as
// peer_input, the kind of an ordinary tag by another seat. What only a proven
// member may do stays with it: metadata on such a post starts no delegation and
// settles none.
//
// So two bots that tag each other in every answer must come to an end in another
// way than by not hearing each other. Two limits see to that:
//
//   - in a thread, the limit that holds for seats too: after peerTurnLimit bot
//     posts in a row that woke a seat, the next wakes nobody until a human writes
//     there (company_peer_limit.go);
//   - over all threads, so also when each post opens a new one, one hourly limit
//     for every such author: outsideTagsPerHour. An entry in peer_bots.json gives
//     the author a name and does not free it.
//
// A tag that a limit withholds from a seat is told: a log line each time, and a
// mail to the mayor (config.seatTags, peer_bot_tags.go). That mail comes at once,
// or at the end of the hour after the author's last one.

// outsideTagsPerHour is how many posts of one author that is no member seat may
// wake seats of company rooms in an hour. Ordinary work between two mayors stays
// far below it: in the seven days before it was chosen, one of them tagged the
// other in at most 14 posts in any hour, one way, and in 4 the other way. Two bots
// that answer each other without end meet it within the hour when a round takes
// under two minutes.
const outsideTagsPerHour = 30

// outsideBotWakes routes a bot's post whose author is no member seat of the
// room. A tag of a seat wakes it; untagged is the reason when it tags none.
func outsideBotWakes(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, dec RouteDecision, untagged string) RouteDecision {
	mentioned := companyMentionAgents(dir, msg)
	if len(mentioned) == 0 {
		dec.Reason = untagged
		return dec
	}
	// The author is not proven, so whoever the post says it is counts here: a
	// bot never wakes itself.
	mentioned = slices.DeleteFunc(mentioned, msg.saysItIsBy)
	dec.Wakes, dec.OverlayCandidates = mentionWakes(dir, room, mentioned, wakeKindPeerInput)
	if len(dec.Wakes) == 0 {
		dec.Reason = wakeReasonMentionedNoEligible
	}
	return dec
}

// saysItIsBy reports whether the post names a as its author in any of its fields.
func (m CompanyMessage) saysItIsBy(a *CompanyAgent) bool {
	return slices.Contains([]string{m.ResolvedBotUserID, m.UserID, m.BotProfileUser}, a.BotUserID) ||
		slices.Contains([]string{m.AppID, m.BotProfileAppID}, a.AppID)
}

// authorApp and authorUser are the app and the bot user that a bot's post names.
func (m CompanyMessage) authorApp() string  { return cmp.Or(m.AppID, m.BotProfileAppID) }
func (m CompanyMessage) authorUser() string { return cmp.Or(m.UserID, m.BotProfileUser) }

// idsAgree reports whether two ids can be the same one: an unknown id agrees
// with any.
func idsAgree(a, b string) bool { return a == "" || b == "" || a == b }

// withBotInfo adds what Slack says about the bot of a post, when the post does
// not name its app or its bot user: Slack can send the bot id alone, and a post
// under another name has no user. An answer that contradicts the post adds
// nothing, and so does no answer. It never proves an agent: that is
// resolveCompanyAuthor's word.
func (g *companyGateway) withBotInfo(msg CompanyMessage) CompanyMessage {
	if g.authors == nil || msg.BotID == "" || msg.authorApp() != "" && msg.authorUser() != "" {
		return msg
	}
	info, outcome := g.authors.Resolve(msg.BotID)
	if outcome == botResolveOK && idsAgree(info.AppID, msg.authorApp()) && idsAgree(info.UserID, msg.authorUser()) {
		msg.BotProfileAppID = cmp.Or(msg.BotProfileAppID, info.AppID)
		msg.BotProfileUser = cmp.Or(msg.BotProfileUser, info.UserID)
		msg.BotProfileName = cmp.Or(msg.BotProfileName, collapseLabel(info.Name))
	}
	return msg
}

// wakeSet is ComputeWakeSet for a receipt: it also knows the switchboard's own
// app, whose posts are no outside bot's.
func (g *companyGateway) wakeSet(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage) RouteDecision {
	msg.BySwitchboard = g.bySwitchboard(dir, r, msg)
	return ComputeWakeSet(dir, msg, g.cfg.companySelfBotUserID)
}

// bySwitchboard reports whether the post names the switchboard's app as its
// author. SLACK_APP_ID says which app that is. Without it, it is the app that got
// this event, or, when an agent's app got this copy, an app that got an earlier one.
// An app known for another is not it: an agent's, one registered in
// agent_apps.json, or one whose post names another bot user than
// SLACK_SWITCHBOARD_BOT_USER_ID.
func (g *companyGateway) bySwitchboard(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage) bool {
	if own := g.cfg.slackAppID; own != "" {
		return msg.AppID == own || msg.BotProfileAppID == own
	}
	anothers := func(app string) bool {
		_, registered := g.agentAppsSnapshot().Get(app)
		return registered || dir.hasAppID(app)
	}
	app := msg.authorApp()
	if app == "" || anothers(app) || !idsAgree(g.cfg.companySelfBotUserID, msg.authorUser()) {
		return false
	}
	return app == r.APIAppID || anothers(r.APIAppID) && g.store().ReceivedByApp(app)
}

// tagAuthor is an author whose tags of seats have the hourly limit.
type tagAuthor struct {
	ID   string // counts its tags, and names it in the log and the mail
	Name string // what a seat and the mail show
}

// outsideAuthor returns the author of a post under the hourly limit, and false
// for a person and for a member seat, which have none.
func (g *companyGateway) outsideAuthor(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, class AuthorClass, agent *CompanyAgent) (tagAuthor, bool) {
	switch {
	case class == AuthorBot:
		return g.outsideBot(msg), true
	case class == AuthorCompanyBot && !dir.IsMember(room, agent.Name):
		return tagAuthor{ID: agent.Name, Name: agent.Name}, true
	}
	return tagAuthor{}, false
}

// outsideBot returns a bot that is no agent of the company: by its entry in
// peer_bots.json, which gives it one count and one name whichever of its ids a
// post has, or by its own ids. The bot id comes first there: Slack puts it on every
// post of an app, while the app and the user can be missing, and Slack can refuse
// to tell them. A bot chooses its own name, so that one stands behind the adapter's
// mark.
func (g *companyGateway) outsideBot(msg CompanyMessage) tagAuthor {
	if entry, listed := g.listedBot(msg); listed {
		return tagAuthor{ID: cmp.Or(entry.BotID, entry.AppID, entry.BotUserID), Name: collapseLabel(entry.Label)}
	}
	id := cmp.Or(msg.BotID, msg.authorApp(), "webhook")
	return tagAuthor{ID: id, Name: markUnlistedBot(cmp.Or(msg.BotProfileName, msg.authorUser(), id))}
}

// listedBot returns the bot's entry in peer_bots.json. An entry that names
// another id than the post does is not its entry.
func (g *companyGateway) listedBot(msg CompanyMessage) (peerBotEntry, bool) {
	app, user := msg.authorApp(), msg.authorUser()
	entry, ok := g.cfg.peerBots.matchPeer(msg.BotID, app)
	if !ok {
		entry, ok = g.cfg.peerBots.matchPeerByBotUserID(user)
	}
	return entry, ok && idsAgree(entry.BotID, msg.BotID) && idsAgree(entry.AppID, app) && idsAgree(entry.BotUserID, user)
}

// tellTagWithheld says that a limit kept a tag by an author that is no member
// seat from the seats it tagged.
func (g *companyGateway) tellTagWithheld(r *IngressReceipt, msg CompanyMessage, author tagAuthor, reason string, withheld []frozenWake) {
	why := "the thread had its turns without a human"
	if reason == wakeReasonHourlyTagLimit {
		why = "the author had its tags of the hour"
		log.Printf("company: hourly tag limit: thread=%s/%s author=%s not_woken=%s receipt=%s: the author is no member seat and had its %d tags of the hour",
			r.Origin.ChannelID, receiptRootTS(r, msg), author.ID, wakeAgents(withheld), r.ID, outsideTagsPerHour)
	}
	g.cfg.seatTags.alarm("not given to "+wakeAgents(withheld)+" ("+reason+": "+why+")",
		r.Origin.ChannelID, r.Origin.TS, author.ID, author.Name)
}

// wakeAgents lists the agents of wakes by name.
func wakeAgents(wakes []frozenWake) string {
	names := make([]string, 0, len(wakes))
	for _, fw := range wakes {
		names = append(names, fw.Agent.Name)
	}
	return strings.Join(names, ",")
}
