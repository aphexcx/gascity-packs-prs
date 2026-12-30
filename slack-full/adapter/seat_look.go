package main

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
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

// inBatch looks for the line ts in the text of a room's copy whose own last line names
// newest. gc puts the newest line of a batch there, and nobody can quote that one: a text
// without its mark is one message, whatever it quotes. The batch itself is proven when it
// has one head and as many marks as that says, from the oldest line to the newest. With more
// of either somebody quotes a batch in it, and may is all that can be said.
func inBatch(text, newest, ts string) (is, may bool) {
	heads := batchHead.FindAllStringSubmatchIndex(text, -1)
	if len(heads) == 0 {
		return false, false
	}
	var marks []string
	for _, m := range batchMark.FindAllStringSubmatch(text[heads[0][1]:], -1) {
		marks = append(marks, m[1])
	}
	if !slices.Contains(marks, newest) || !slices.Contains(marks, ts) {
		return false, false
	}
	count, _ := strconv.Atoi(text[heads[0][2]:heads[0][3]])
	proven := len(heads) == 1 && len(marks) == count && marks[count-1] == newest &&
		slices.IsSortedFunc(marks, compareSlackTS)
	return proven, !proven
}

// roomCopyMatch recognizes the room's own copy of a line in gc's reminder, and the one of a
// company room, which has the same form: by the message that its last footer names, or as one
// line of a batch (inBatch). The footer stands behind the text, so a reminder that was cut
// can be this line.
func roomCopyMatch(channel, ts string) lineMatch {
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
			return inBatch(reminder[:end], newest, ts)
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
	member, whole := g.seatAppNoted(ev.Channel)
	switch {
	case kind == "channel" || kind == "group":
		return noGroup // Slack's own word for a live line, whatever was noted before
	case member:
		return groupOfSeat
	case kind != "mpim" && kind != kindUnknown:
		return noGroup
	case live || g == nil || whole(): // a live one passed the gateway, which had found no seat in it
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
		return !slices.ContainsFunc(g.mpimSeatApps(g.agentAppsSnapshot()), func(app mpimApp) bool { return !answered[app.id] })
	}
}
