package main

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// seat_look.go: how a named seat's line looks in its session's transcript, whichever road
// brought it there, and what kind of conversation a line was written in.

// anyLine recognizes a line in each of the forms that ms know.
func anyLine(ms ...lineMatch) lineMatch {
	some := func(of func(lineMatch) func(string) bool) func(string) bool {
		return func(s string) bool {
			return slices.ContainsFunc(ms, func(m lineMatch) bool { return of(m)(s) })
		}
	}
	out := lineMatch{
		own: func(reminder string, whole bool) (is, may bool) {
			for _, m := range ms {
				i, y := m.own(reminder, whole)
				is, may = is || i, may || y
			}
			return is, may && !is
		},
		begins:   some(func(m lineMatch) func(string) bool { return m.begins }),
		anywhere: some(func(m lineMatch) func(string) bool { return m.anywhere }),
	}
	for _, m := range ms {
		out.names = append(out.names, m.names...)
	}
	return out
}

// batchHeader opens the room's copy of several lines at once (formatCoalescedBlock).
var batchHeader = regexp.MustCompile(` \((?:human|agent)\): (?:[^\n]*\n)*?\[\d+ messages in [^\n]*, coalesced\. Reply with `)

// roomCopyMatch recognizes the room's own copy of a line in gc's reminder, and the one of a
// company room, which has the same form: by the message that its last footer names, or by the
// line's own mark in a batch. Both stand behind the text, so a reminder that was cut can be
// this line.
func roomCopyMatch(channel, ts string) lineMatch {
	channel, ts = neutralizeMarkupBoundaries(channel), neutralizeMarkupBoundaries(ts)
	inBatch := "\n[" + ts + "] "
	footer := regexp.MustCompile("(?:" + regexp.QuoteMeta(extmsgEnvelopeShort.footerLabel()) + "|" + regexp.QuoteMeta(extmsgEnvelopeLong.footerLabel()) + ")" + regexp.QuoteMeta(ts) + "(?:[\n ]|$)")
	own := func(reminder string, whole bool) (is, may bool) {
		for _, env := range extmsgEnvelopes {
			if !strings.HasPrefix(reminder, env.header("slack", channel)) {
				continue
			}
			if !whole {
				return false, true
			}
			at := footer.FindStringIndex(reminder[max(0, strings.LastIndex(reminder, env.footerLabel())):])
			return (at != nil && at[0] == 0) || (batchHeader.MatchString(reminder) && strings.Contains(reminder, inBatch)), false
		}
		return false, false
	}
	anywhere := func(s string) bool { return footer.MatchString(s) || strings.Contains(s, inBatch) }
	return lineMatch{own: own, begins: func(string) bool { return false }, names: []string{ts}, anywhere: anywhere}
}

// handleAddressMatch recognizes the copy that a line's own handle address sent
// (renderAliasDispatch).
func handleAddressMatch(channel, ts string) lineMatch {
	head := regexp.MustCompile(`^Slack address-by-handle: [^\n]* from channel (?:[^\n]* \()?` + regexp.QuoteMeta(neutralizeMarkupBoundaries(channel)) +
		`\)? \(Slack ts ` + regexp.QuoteMeta(neutralizeMarkupBoundaries(ts)) + `[,)]`)
	return lineMatch{own: func(s string, _ bool) (is, may bool) { return head.MatchString(s), false }, begins: head.MatchString,
		anywhere: func(s string) bool { return strings.Contains(s, "(Slack ts "+ts) }}
}

// seatLineMatch recognizes a line in every form that a road gives it: a named seat's own
// copy and a listener's, the room's, and the handle address's.
func seatLineMatch(inbound externalInboundMessage) *lineMatch {
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	m := anyLine(mentionOnlyMatch(inbound), roomCopyMatch(channel, ts), handleAddressMatch(channel, ts))
	return &m
}

// ---- whose a conversation is ----

// groupKind is whose a conversation is, when it can be a group direct message.
type groupKind int

const (
	noGroup       groupKind = iota
	groupOfPeople           // no seat's own app is in it
	groupOfSeat             // one is, and its lines go by company_mpim.go
	groupUnread             // nobody said
)

// kindUnknown marks a recovered line whose conversation the adapter never saw live. By
// its id alone a group direct message cannot be told from a private channel.
const kindUnknown = "unknown"

// groupOf says whose the conversation of ev is, by what the adapter knows. It asks Slack
// nothing. A live message says what kind it is. An app_mention does not, nor does a line
// read back from Slack's history: for those the adapter's own record of the conversation
// decides, and without one it stays open.
func groupOf(cfg config, ev slackMessageEvent) groupKind {
	g := cfg.companyGateway
	kind := cmp.Or(ev.Kind, ev.ChannelType, kindUnknown)
	if kind == kindUnknown {
		kind = cmp.Or(cfg.inboundLiveness.channelKind(ev.Channel), kindUnknown)
	}
	live := ev.Kind == "" && ev.ChannelType == "mpim"
	member, noted := g.seatAppNoted(ev.Channel)
	switch {
	case kind == "channel" || kind == "group":
		return noGroup // Slack's own word for a live line, whatever was noted before
	case member:
		return groupOfSeat
	case kind != "mpim" && kind != kindUnknown:
		return noGroup
	case live || noted || g == nil: // a live one passed the gateway, which had found no seat in it
		return groupOfPeople
	case kind == "mpim" && len(g.agentAppsSnapshot().AppIDs()) == 0:
		return groupOfPeople
	}
	return groupUnread
}

// seatAppNoted reports whether the adapter ever learned that a seat's own app is in the
// conversation, and whether it ever had to ask. Slack opens a new conversation when
// somebody joins a group direct message, so an old answer holds.
func (g *companyGateway) seatAppNoted(channel string) (member, noted bool) {
	if g == nil {
		return false, false
	}
	g.mpimMembersMu.Lock()
	defer g.mpimMembersMu.Unlock()
	for key, app := range g.mpimMembers {
		if strings.HasPrefix(key, channel+"|") {
			member, noted = member || app.member, true
		}
	}
	return member, noted
}
