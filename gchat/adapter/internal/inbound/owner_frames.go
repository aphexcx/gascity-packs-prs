package inbound

import (
	"encoding/json"
	"strings"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/provenance"
	"gchat-adapter/internal/wire"
)

// framesNow asks every frame of a stored turn the one owner function again
// as the turn is delivered (the contract's C5): a first delivery, a retry,
// an operator's replay, a merged turn and a deletion or reaction deletion
// that carries its original's frame all leave here. Each "[from: ...]" line
// the adapter wrote is asked for by its sender's Chat id: the turn's own
// sender, or the member whose stored event has that frame. Render quotes a
// body line that reads as a frame, so every such line at a line's start is
// the adapter's. A frame whose sender is not known keeps no owner label.
func (p *Processor) framesNow(l *ledger.Ledger, c *ledger.ChangeState, w wire.InboundMessage) string {
	senders := map[string]string{}
	know := func(event wire.InboundMessage) {
		if frame, ok := provenance.FrameOf(event.Text); ok {
			senders[frame] = event.Actor.ID
		}
	}
	know(w)
	for _, id := range c.Members {
		if member := l.Changes[id]; member != nil {
			var event wire.InboundMessage
			if json.Unmarshal([]byte(member.OriginalEvent()), &event) == nil {
				know(event)
			}
		}
	}
	lines := strings.Split(w.Text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "[from: ") && strings.HasSuffix(line, "]") {
			lines[i] = p.frameNow(line, senders[line])
		}
	}
	return strings.Join(lines, "\n")
}

// frameNow is one frame line with its class asked again for sender, a Chat
// id ("" when unknown): the owner function decides owner, and a label it no
// longer gives falls as principal.Resolver.Reclass says.
func (p *Processor) frameNow(line, sender string) string {
	return provenance.Reclass(line, func(address string, class provenance.Class, bot bool) provenance.Class {
		return p.opts.Principals.Reclass(sender, address, class, bot)
	})
}
