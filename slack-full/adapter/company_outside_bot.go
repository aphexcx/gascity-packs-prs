package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
//     the author a name and does not free it. All ids that were seen together are
//     one author's (peerBotTags.oneAuthor).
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

// wakeSet is ComputeWakeSet of a gateway: it also knows the switchboard's own app,
// whose posts are no outside bot's.
func (g *companyGateway) wakeSet(dir *CompanyDirectory, msg CompanyMessage) RouteDecision {
	msg.BySwitchboard = g.bySwitchboard(msg)
	return ComputeWakeSet(dir, msg, g.cfg.companySelfBotUserID)
}

// switchboardIDs is what Slack calls the switchboard's own app.
type switchboardIDs struct{ App, User, Bot string }

// bySwitchboard reports whether the post names the switchboard's app as its
// author, by a setting or by what Slack says of the adapter's own bot token.
// Which app got the event says nothing: an app of the city can get it too.
func (g *companyGateway) bySwitchboard(msg CompanyMessage) bool {
	known := []switchboardIDs{{App: g.cfg.slackAppID, User: g.cfg.companySelfBotUserID}}
	if said := g.switchboard.Load(); said != nil {
		known = append(known, *said)
	}
	return slices.ContainsFunc(known, func(own switchboardIDs) bool {
		return own.App != "" && (msg.AppID == own.App || msg.BotProfileAppID == own.App) ||
			own.User != "" && (msg.UserID == own.User || msg.BotProfileUser == own.User) ||
			own.Bot != "" && msg.BotID == own.Bot
	})
}

// learnSwitchboard asks Slack once whose the adapter's bot token is.
func (g *companyGateway) learnSwitchboard(ctx context.Context) error {
	if g.slackToken == "" {
		return errors.New("SLACK_BOT_TOKEN is empty")
	}
	self, err := (&installChecker{botToken: g.slackToken, httpClient: g.slackClient}).callAuthTest(ctx)
	if err != nil {
		return fmt.Errorf("auth.test: %w", err)
	}
	info, _ := g.authors.Resolve(self.BotID) // the app is one more way to know a post, not the only one
	g.switchboard.Store(&switchboardIDs{App: info.AppID, User: self.UserID, Bot: self.BotID})
	log.Printf("company: the switchboard is app=%q bot_user=%q bot=%q, by its bot token", info.AppID, self.UserID, self.BotID)
	return nil
}

// startSwitchboard learns the switchboard's own app before the first event is
// taken. Without an answer it says what is missing and asks on until ctx ends.
func (g *companyGateway) startSwitchboard(ctx context.Context) {
	first, cancel := context.WithTimeout(ctx, installCheckStartArmTimeout)
	err := g.learnSwitchboard(first)
	cancel()
	if err == nil {
		return
	}
	if g.cfg.slackAppID == "" && g.cfg.companySelfBotUserID == "" {
		log.Printf("WARN: company: which app is the switchboard is not known (%v). Until it is, a tag of a seat in the switchboard's own post wakes that seat, like another app's. Set SLACK_APP_ID", err)
	} else {
		log.Printf("company: the switchboard is known by its settings alone: %v", err)
	}
	if g.slackToken == "" {
		return
	}
	go func() {
		for wait := installCheckDefaultArmRetry; livenessPause(ctx, wait); wait = min(2*wait, installCheckMaxArmRetry) {
			if g.learnSwitchboard(ctx) == nil {
				return
			}
		}
	}()
}

// tagAuthor is an author whose tags of seats have the hourly limit.
type tagAuthor struct {
	IDs  []string // every id by which it is known here, never empty
	ID   string   // its count, and its name in the log and the mail (peerBotTags.oneAuthor)
	Name string   // what a seat and the mail show
}

// noTagAuthorID is the count of all posts that name neither a bot, an app nor a
// bot user: nobody can tell their senders apart.
const noTagAuthorID = "webhook"

// outsideAuthor returns the author of a post under the hourly limit, and false
// for a person and for a member seat, which have none.
func (g *companyGateway) outsideAuthor(dir *CompanyDirectory, room *CompanyRoom, msg CompanyMessage, class AuthorClass, agent *CompanyAgent) (author tagAuthor, outside bool) {
	switch {
	case class == AuthorBot:
		author = g.outsideBot(msg)
	case class == AuthorCompanyBot && !dir.IsMember(room, agent.Name):
		// Its name alone could be the common one, noTagAuthorID.
		author = tagAuthor{IDs: knownIDs("agent:"+agent.Name, agent.BotUserID, agent.AppID, msg.BotID), Name: agent.Name}
	default:
		return tagAuthor{}, false
	}
	author.ID = g.cfg.seatTags.oneAuthor(author.IDs)
	return author, true
}

func knownIDs(ids ...string) []string {
	return slices.DeleteFunc(ids, func(id string) bool { return id == "" })
}

// outsideBot returns a bot that is no agent of the company, by the ids of its post
// and those of its entry in peer_bots.json, which also gives it a name. The post's
// user counts only where the post names no bot and no app: an app can post with a
// person's token, and that person's id would connect all apps of that person. A bot
// chooses its own name, so that one stands behind the adapter's mark.
func (g *companyGateway) outsideBot(msg CompanyMessage) tagAuthor {
	ids := knownIDs(msg.BotID, msg.authorApp(), msg.BotProfileUser)
	if len(ids) == 0 {
		ids = []string{cmp.Or(msg.UserID, noTagAuthorID)}
	}
	if entry, listed := g.listedBot(msg); listed {
		return tagAuthor{IDs: knownIDs(append(ids, entry.BotID, entry.AppID, entry.BotUserID)...), Name: collapseLabel(entry.Label)}
	}
	return tagAuthor{IDs: ids, Name: markUnlistedBot(cmp.Or(msg.BotProfileName, msg.authorUser(), ids[0]))}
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
