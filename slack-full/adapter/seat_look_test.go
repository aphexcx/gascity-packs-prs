package main

import (
	"strings"
	"testing"
)

// The look for a named seat's line knows the line in every form that a road gives it, and
// takes no other line for it. Where a text is cut or holds the line among others, it says
// that the line may be there, and never that it is not.
func TestSeatLineMatch_KnowsEveryForm(t *testing.T) {
	const ts, newer, root = "1700000000.000200", "1700000000.000300", "1700000000.000100"
	line := func(ts, root, text string) externalInboundMessage {
		return externalInboundMessage{ProviderMessageID: ts, ReplyToMessageID: root, Text: text, Actor: externalActor{ID: "U_PERSON", DisplayName: "A Person"},
			Conversation: conversationRef{Provider: "slack", ConversationID: seatRoom, Kind: "room"}}
	}
	gcs := func(env extmsgEnvelope) func(externalInboundMessage) string {
		return func(in externalInboundMessage) string {
			return env.header("slack", seatRoom) + in.Actor.ID + " (human): " + in.Text + env.footer(in.ProviderMessageID, in.ReplyToMessageID) + "\n\nReply: example\n"
		}
	}
	forms := map[string]func(externalInboundMessage) string{
		"the seat's own copy": func(in externalInboundMessage) string {
			return formatMentionOnlyReminder(config{}, in, mentionOnlyReasonNamed, "")
		},
		"the room's copy":            gcs(extmsgEnvelopeShort),
		"the room's copy, long form": gcs(extmsgEnvelopeLong),
		"the handle's copy":          func(in externalInboundMessage) string { return renderAliasDispatch(config{}, in, "ops") },
		"a company room's own form": func(in externalInboundMessage) string {
			return renderCompanyReminder(companyReminderInput{Kind: wakeKindTargeted, AuthorID: "U_PERSON", Text: in.Text, ChannelID: seatRoom, OriginTS: in.ProviderMessageID, ThreadRootTS: in.ReplyToMessageID})
		},
		"the room's copy of several": func(in externalInboundMessage) string {
			last := line(newer, "", "one more")
			last.Text = formatCoalescedBlock(config{}, seatRoom, []pendingChannelInbound{{inbound: in}, {inbound: last}})
			return gcs(extmsgEnvelopeShort)(last)
		},
	}
	const text = "please ask @ops about the oranges, and say when it is done"
	none, noted := func() string { return "" }, func() string { return newer }
	for name, form := range forms {
		for _, thread := range []string{"", root} {
			body := form(line(ts, thread, text))
			body = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(body), reminderOpen), reminderClose)
			whole := reminderOpen + body + "\n" + reminderClose
			m, another := seatLineMatch(line(ts, thread, text), noted), seatLineMatch(line("1700000000.000199", thread, text), none)
			if is, _ := m.in(whole); !is {
				t.Errorf("%s (thread %q) is not known:\n%s", name, thread, whole)
			}
			if is, may := another.in(whole); is || may {
				t.Errorf("%s (thread %q) is taken for another line: %v, %v", name, thread, is, may)
			}
			if is, may := m.in("typed before it\n" + whole); is || !may {
				t.Errorf("%s (thread %q) behind other text: %v, %v; want that it may be there", name, thread, is, may)
			}
			if is, may := m.in(whole[:strings.Index(whole, "and say when")]); !is && !may {
				t.Errorf("%s (thread %q) cut in the middle of its text counts as not there", name, thread)
			}
		}
	}
	quoted := reminderOpen + gcs(extmsgEnvelopeShort)(line(newer, "", "you wrote:\n\nts="+ts+"\n\nis that done?")) + reminderClose
	if is, _ := seatLineMatch(line(ts, "", text), noted).in(quoted); is {
		t.Error("a newer line that quotes the older one's last line is taken for it")
	}
}
