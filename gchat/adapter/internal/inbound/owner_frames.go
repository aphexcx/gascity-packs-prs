package inbound

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/provenance"
	"gchat-adapter/internal/wire"
)

// framesNow asks each frame the adapter wrote into a stored turn the one
// owner function again, as the turn is posted (the contract's C5): a first
// post, a repost, a retry, an operator's replay, a merged turn and a
// deletion or reaction deletion that carries its original's frame all leave
// by the POST that calls it. A frame is asked for the sender its own stored
// change records, never for one read back from the frame's words: a single
// turn's first line for the turn's sender, and a merged turn's frames for
// each member's sender, in the order the merged turn holds them. A change
// the adapter did not frame (an older adapter's) keeps its text as it is.
// A frame no member accounts for keeps no owner label.
func (p *Processor) framesNow(ctx context.Context, l *ledger.Ledger, c *ledger.ChangeState, w wire.InboundMessage) string {
	if len(c.Members) == 0 {
		if !c.ProvenanceFramed {
			return w.Text
		}
		prefix, rest := "", w.Text
		if after, ok := strings.CutPrefix(rest, "[catch-up]\n"); ok {
			prefix, rest = "[catch-up]\n", after
		}
		line, body, more := strings.Cut(rest, "\n")
		if !provenance.IsFrame(line) || strings.HasPrefix(line, " ") {
			return w.Text
		}
		line = p.frameNow(ctx, line, w.Actor.ID)
		if more {
			line += "\n" + body
		}
		return prefix + line
	}
	type member struct {
		frame, sender string
		framed        bool
	}
	changes := make([]*ledger.ChangeState, 0, len(c.Members))
	for _, id := range c.Members {
		if m := l.Changes[id]; m != nil {
			changes = append(changes, m)
		}
	}
	// The order merged() writes its members in.
	sort.SliceStable(changes, func(i, j int) bool {
		if changes[i].ActAt.Equal(changes[j].ActAt) {
			return changes[i].ID < changes[j].ID
		}
		return changes[i].ActAt.Before(changes[j].ActAt)
	})
	var members []member
	for _, m := range changes {
		var event wire.InboundMessage
		if json.Unmarshal([]byte(m.OriginalEvent()), &event) != nil {
			continue
		}
		if frame, ok := provenance.FrameOf(event.Text); ok {
			members = append(members, member{frame: frame, sender: event.Actor.ID, framed: m.ProvenanceFramed})
		}
	}
	lines := strings.Split(w.Text, "\n")
	next := 0
	for i, line := range lines {
		if !strings.HasPrefix(line, "[from: ") || !strings.HasSuffix(line, "]") {
			continue
		}
		if next < len(members) && line == members[next].frame {
			if members[next].framed {
				lines[i] = p.frameNow(ctx, line, members[next].sender)
			}
			next++
			continue
		}
		lines[i] = p.frameNow(ctx, line, "")
	}
	return strings.Join(lines, "\n")
}

// frameNow is one frame line with its class asked again for sender, a Chat
// id ("" when unknown), as principal.Resolver.Reclass says.
func (p *Processor) frameNow(ctx context.Context, line, sender string) string {
	return provenance.Reclass(line, func(_ string, class provenance.Class, bot bool) provenance.Class {
		return p.opts.Principals.Reclass(ctx, sender, class, bot)
	})
}
