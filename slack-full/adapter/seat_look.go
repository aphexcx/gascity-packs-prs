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

// The room's copy of several lines at once (formatCoalescedBlock): its first line says how
// many there are, and each line begins with its own mark.
var (
	batchHead = regexp.MustCompile(`\[(\d+) messages in [^\n]*, coalesced\. Reply with `)
	batchMark = regexp.MustCompile(`\n\n\[(\d+\.\d+)\] `)
)

// inBatch reports whether the line ts can stand in the text of a room's copy whose own last
// line names newest. gc puts the newest line of a batch there, and nobody can quote that
// one. Everything else stands inside the words of a message, where anybody can put it by
// quoting: a head, a count and a mark for each line. So the text alone never proves it. The
// adapter's own note does, which says that the batch of newest had this line.
func inBatch(text, newest, ts string) (may bool) {
	head := batchHead.FindStringIndex(text)
	if head == nil {
		return false
	}
	var marks []string
	for _, m := range batchMark.FindAllStringSubmatch(text[head[1]:], -1) {
		marks = append(marks, m[1])
	}
	return slices.Contains(marks, newest) && slices.Contains(marks, ts)
}

// roomCopyMatch recognizes the room's own copy of a line in gc's reminder, and the one of a
// company room, which has the same form: by the message that its last footer names, or as one
// line of a batch. batch gives the adapter's note of the newest line of the batch that this
// one went in, "" without a note (inBatch). The footer stands behind the text, so a reminder
// that was cut can be this line.
func roomCopyMatch(channel, ts string, batch func() string) lineMatch {
	channel, ts = neutralizeMarkupBoundaries(channel), neutralizeMarkupBoundaries(ts)
	mark := "\n[" + ts + "] "
	footer := regexp.MustCompile("(?:" + regexp.QuoteMeta(extmsgEnvelopeShort.footerLabel()) + "|" + regexp.QuoteMeta(extmsgEnvelopeLong.footerLabel()) + ")" + regexp.QuoteMeta(ts) + "(?:[\n ]|$)")
	own := func(reminder string, whole bool) (is, may bool) {
		for _, env := range extmsgEnvelopes {
			if !strings.HasPrefix(reminder, env.header("slack", channel)) {
				continue
			}
			if !whole {
				return false, true
			}
			end := strings.LastIndex(reminder, env.footerLabel())
			if end < 0 {
				return false, false
			}
			if at := footer.FindStringIndex(reminder[end:]); at != nil && at[0] == 0 {
				return true, false
			}
			newest := strings.Fields(reminder[end+len(env.footerLabel()):] + " -")[0]
			may = inBatch(reminder[:end], newest, ts)
			if note := batch(); may && note != "" && neutralizeMarkupBoundaries(note) == newest {
				return true, false
			}
			return false, may
		}
		return false, false
	}
	anywhere := func(s string) bool { return footer.MatchString(s) || strings.Contains(s, mark) }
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
// copy and a listener's, the room's, and the handle address's. batch is the adapter's note
// of the room's batch that had the line (roomCopyMatch).
func seatLineMatch(inbound externalInboundMessage, batch func() string) *lineMatch {
	channel, ts := inbound.Conversation.ConversationID, inbound.ProviderMessageID
	m := anyLine(mentionOnlyMatch(inbound), roomCopyMatch(channel, ts, batch), handleAddressMatch(channel, ts))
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
	member, whole := g.seatAppNoted(ev.Channel)
	// A live one passed the gateway, which found no seat in it among the apps that it could ask.
	live := func() bool { return ev.Kind == "" && ev.ChannelType == "mpim" && !g.seatAppUnread() }
	switch {
	case kind == "channel" || kind == "group":
		return noGroup // Slack's own word for a live line, whatever was noted before
	case member:
		return groupOfSeat
	case kind != "mpim" && kind != kindUnknown:
		return noGroup
	case g == nil || live() || whole():
		return groupOfPeople
	case kind == "mpim" && len(g.agentAppsSnapshot().AppIDs()) == 0:
		return groupOfPeople
	}
	return groupUnread
}

// seatAppNoted reports whether the adapter ever learned that a seat's own app is in the
// conversation. whole says whether it knows that of every app that could be: one app that
// is not there says nothing about the next. Slack opens a new conversation when somebody
// joins a group direct message, so an old answer holds.
func (g *companyGateway) seatAppNoted(channel string) (member bool, whole func() bool) {
	if g == nil {
		return false, func() bool { return false }
	}
	g.mpimMembersMu.Lock()
	defer g.mpimMembersMu.Unlock()
	answered := map[string]bool{}
	for key, app := range g.mpimMembers {
		if id, of := strings.CutPrefix(key, channel+"|"); of {
			member, answered[id] = member || app.member, true
		}
	}
	return member, func() bool {
		if len(answered) == 0 {
			return false
		}
		could, unread := g.mpimSeatApps(g.agentAppsSnapshot())
		return !slices.ContainsFunc(append(could, unread...), func(app mpimApp) bool { return !answered[app.id] })
	}
}

// seatAppUnread reports a registered app that nobody can ask for whether it is in a
// conversation, because its sign-in cannot be read. That is not the same as an app that is
// not there.
func (g *companyGateway) seatAppUnread() bool {
	if g == nil {
		return false
	}
	apps := g.agentAppsSnapshot()
	if len(apps.AppIDs()) == 0 {
		return false
	}
	_, unread := g.mpimSeatApps(apps)
	return len(unread) > 0
}
