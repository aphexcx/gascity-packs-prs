package main

import (
	"cmp"
	"log"
	"slices"
	"strings"
)

// company_outside_bot.go: tags of seats by a bot that is no company agent of the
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
//   - over all threads, so also when each post opens a new one, the hourly cap of
//     peer_bot_tags.go for each outside bot, one count with its tags of the
//     adapter's own bot user. A bot listed in peer_bots.json has none.
//
// A tag that a limit withholds from a seat is told: one log line each time, and
// the hourly alarm mail of peer_bot_tags.go.

// outsideBotWakes routes a bot's post whose author is no company agent of the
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

// wakeSet is ComputeWakeSet for a receipt: it also knows the switchboard's own
// app, whose posts are no outside bot's.
func (g *companyGateway) wakeSet(dir *CompanyDirectory, r *IngressReceipt, msg CompanyMessage) RouteDecision {
	for _, app := range []string{msg.AppID, msg.BotProfileAppID} {
		// The app that got the event is ours: the switchboard, or an agent's.
		if app != "" && (app == g.cfg.slackAppID || app == r.APIAppID && !dir.hasAppID(app)) {
			msg.BySwitchboard = true
		}
	}
	return ComputeWakeSet(dir, msg, g.cfg.companySelfBotUserID)
}

// outsideBotKey names a bot in the hourly count, the log and the alarm.
func outsideBotKey(msg CompanyMessage) string {
	return cmp.Or(msg.BotID, msg.AppID, msg.BotProfileAppID, "webhook")
}

// listedBot returns the bot's entry in peer_bots.json. An entry that names
// another id than the post does is not its entry.
func (g *companyGateway) listedBot(msg CompanyMessage) (peerBotEntry, bool) {
	app, user := cmp.Or(msg.AppID, msg.BotProfileAppID), cmp.Or(msg.UserID, msg.BotProfileUser)
	entry, ok := g.cfg.peerBots.matchPeer(msg.BotID, app)
	if !ok {
		entry, ok = g.cfg.peerBots.matchPeerByBotUserID(user)
	}
	agrees := func(listed, seen string) bool { return listed == "" || seen == "" || listed == seen }
	return entry, ok && agrees(entry.BotID, msg.BotID) && agrees(entry.AppID, app) && agrees(entry.BotUserID, user)
}

// admitBotTag takes a place for an outside bot's tag under its hourly cap, and
// reports whether there was one. The same post takes one place however often it
// is handled.
func (g *companyGateway) admitBotTag(msg CompanyMessage) bool {
	if _, listed := g.listedBot(msg); listed {
		return true
	}
	return g.cfg.peerBotTags.admit(outsideBotKey(msg), msg.ChannelID, msg.TS)
}

// outsideBotName is the name a post by an outside bot is shown under: the one
// listed in peer_bots.json, or the bot's own behind the adapter's mark, since a
// bot chooses its name.
func (g *companyGateway) outsideBotName(msg CompanyMessage) string {
	if entry, listed := g.listedBot(msg); listed {
		return collapseLabel(entry.Label)
	}
	return markUnlistedBot(outsideBotOwnName(msg))
}

func outsideBotOwnName(msg CompanyMessage) string {
	return cmp.Or(msg.BotProfileName, msg.UserID, msg.BotProfileUser, outsideBotKey(msg))
}

// tellBotTagWithheld says that a limit kept an outside bot's tag from the seats
// it tagged.
func (g *companyGateway) tellBotTagWithheld(r *IngressReceipt, msg CompanyMessage, reason string, withheld []frozenWake) {
	why := "the thread had its turns without a human"
	if reason == wakeReasonBotTagCap {
		why = "over the hourly cap"
		log.Printf("company: bot tag cap: thread=%s/%s author=%s not_woken=%s receipt=%s: the bot used up its tags of the hour (SLACK_UNLISTED_BOT_TAGS_PER_HOUR)",
			r.Origin.ChannelID, receiptRootTS(r, msg), outsideBotKey(msg), wakeAgents(withheld), r.ID)
	}
	label := collapseLabel(outsideBotOwnName(msg))
	if entry, listed := g.listedBot(msg); listed {
		label = collapseLabel(entry.Label)
	}
	g.cfg.peerBotTags.alarm("not given to "+wakeAgents(withheld)+" ("+reason+": "+why+")",
		r.Origin.ChannelID, r.Origin.TS, outsideBotKey(msg), label)
}

// wakeAgents lists the agents of wakes by name.
func wakeAgents(wakes []frozenWake) string {
	names := make([]string, 0, len(wakes))
	for _, fw := range wakes {
		names = append(names, fw.Agent.Name)
	}
	return strings.Join(names, ",")
}
