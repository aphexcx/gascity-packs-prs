package main

import (
	"fmt"
	"slices"
	"strings"
)

// postedLine is one line of a post of several. The adapter keeps each as the post shows it,
// so that a second copy can leave out one that was deleted or answered since (gp-fw79y).
type postedLine struct {
	MessageTS string        `json:"message_ts"`
	ThreadTS  string        `json:"thread_ts,omitempty"`
	Actor     externalActor `json:"actor"`
	Shown     string        `json:"shown"`
}

func postedLineOf(msg externalInboundMessage, shown string) postedLine {
	return postedLine{MessageTS: msg.ProviderMessageID, ThreadTS: msg.ReplyToMessageID, Actor: msg.Actor, Shown: shown}
}

// digestLine is a line of a digest: "[ts] sender: text".
func digestLine(m externalInboundMessage) string {
	sender := m.Actor.DisplayName
	if sender == "" {
		sender = m.Actor.ID
	}
	thread := ""
	if m.ReplyToMessageID != "" && m.ReplyToMessageID != m.ProviderMessageID {
		thread = fmt.Sprintf(" (in thread %s)", neutralizeMarkupBoundaries(m.ReplyToMessageID))
	}
	return digestStart(m.ProviderMessageID) + neutralizeMarkupBoundaries(sender) + thread + ": " + m.Text
}

func digestStart(ts string) string { return "[" + neutralizeMarkupBoundaries(ts) + "] " }

// textOfLines puts lines into one text, as the post had them. One line needs no header.
func textOfLines(cfg config, channel string, lines []postedLine) string {
	shown := make([]string, 0, len(lines)+1)
	if len(lines) > 1 && strings.HasPrefix(lines[0].Shown, digestStart(lines[0].MessageTS)) {
		shown = append(shown, digestHeader(cfg, channel, lines))
	}
	for _, l := range lines {
		shown = append(shown, l.Shown)
	}
	return strings.Join(shown, "\n\n")
}

const (
	voicePerson   = "person"
	voiceAgent    = "agent"    // another bot's line, and no person's
	voiceReaction = "reaction" // no line at all
)

// voice says whose post this is. The envelope of a post of several lines names the sender
// of its newest part alone, and that can be a reaction.
func (c inboundHandoffCarry) voice() string {
	senders := []externalActor{c.Inbound.Actor}
	if len(c.PostLines) > 0 {
		senders = nil
		for _, l := range c.PostLines {
			senders = append(senders, l.Actor)
		}
	}
	voice := voiceReaction
	for _, a := range senders {
		if !a.IsBot {
			return voicePerson
		}
		if !strings.HasPrefix(a.DisplayName, reactionActorPrefix) {
			voice = voiceAgent
		}
	}
	return voice
}

// carriedPart identifies a second copy that had only some lines of its post.
type carriedPart struct {
	MessageTS     string `json:"message_ts"`
	ThreadTS      string `json:"thread_ts,omitempty"`
	PayloadSHA256 string `json:"payload_sha256"`
}

// row is the row of the post with this copy in its place.
func (p *carriedPart) row(r inboundJournalRecord) inboundJournalRecord {
	if p != nil {
		r.MessageTS, r.ThreadTS, r.PayloadSHA256 = p.MessageTS, p.ThreadTS, p.PayloadSHA256
	}
	return r
}

func partOf(c inboundHandoffCarry) *carriedPart {
	return &carriedPart{MessageTS: c.MessageTS, ThreadTS: c.ThreadTS, PayloadSHA256: lineDigest(ingestionSanitize(redactInboundMessage(c.Inbound).Text))}
}

// lastPart is the last second copy of a post, when it was not the post itself.
func (r *inboundRecovery) lastPart(rec inboundJournalRecord) *carriedPart {
	if r == nil || len(rec.TargetSessions) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.HandoffCarry[ingestionKey(rec, rec.TargetSessions[0])].Part
}

// open is what a second copy still has to say. A line that was deleted or answered since is
// not in it, and the copy has the number and the sender of the newest line that is left.
// left is false when no line is.
func (c inboundHandoffCarry) open(cfg config, r inboundJournalRecord) (open inboundHandoffCarry, left bool) {
	c.Part = nil
	if deleted := c.Inbound.Text == deletedBySenderNotice; len(c.PostLines) == 0 {
		if deleted && c.ProofKind == "extmsg" {
			c.Part = partOf(c) // one line, and the notice goes out in its place
		}
		return c, !deleted || len(ingestionMessageWindows(r)) == 1
	}
	lines := slices.DeleteFunc(slices.Clone(c.PostLines), func(l postedLine) bool {
		return len(r.UnseenWindows) > 0 && !slices.ContainsFunc(r.UnseenWindows, func(w injectionWindow) bool { return w.MessageTS == l.MessageTS })
	})
	if len(lines) == len(ingestionMessageWindows(r)) {
		return c, true
	}
	if len(lines) == 0 {
		return c, false
	}
	last := lines[len(lines)-1]
	c.PostLines, c.MessageTS, c.ThreadTS = lines, last.MessageTS, last.ThreadTS
	c.Inbound.ProviderMessageID, c.Inbound.ReplyToMessageID, c.Inbound.Actor = last.MessageTS, last.ThreadTS, last.Actor
	c.Inbound.Text = textOfLines(cfg, c.Channel, lines)
	c.Part = partOf(c)
	return c, true
}
