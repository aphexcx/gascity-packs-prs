package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"
)

// personRetryPause is the longest pause between two tries to hand a person's
// line to gc (gp-57rt3, gp-1xi0). The pause of the other lines grows to
// minutes, so that an outage costs few posts.
const personRetryPause = 30 * time.Second

func fromPerson(msg externalInboundMessage) bool { return !msg.Actor.IsBot }

const (
	voicePerson   = "person"
	voiceAgent    = "agent"    // another bot's line, and no person's
	voiceReaction = "reaction" // no line at all
)

// postVoice says whose post it is that several lines went out in. The envelope of such a
// post names the sender of its newest part alone, and that can be a reaction.
func postVoice(batch []pendingChannelInbound) string {
	voice := voiceReaction
	for _, p := range batch {
		if !p.reaction && fromPerson(p.inbound) {
			return voicePerson
		}
		if !p.reaction {
			voice = voiceAgent
		}
	}
	return voice
}

func (c inboundHandoffCarry) voice() string {
	switch actor := c.Inbound.Actor; {
	case c.Voice != "":
		return c.Voice
	case !actor.IsBot:
		return voicePerson
	case strings.HasPrefix(actor.DisplayName, reactionActorPrefix):
		return voiceReaction
	}
	return voiceAgent
}

func (c *inboundCoalescer) hasPersonPendingLocked(channel string) bool {
	for _, p := range c.pending[channel] {
		if !p.reaction && fromPerson(p.inbound) {
			return true
		}
	}
	return false
}

// dueForAPerson makes a held line that gc did not take go out soon when a
// person's line waits: this one, or one behind it. An answer of gc keeps the
// slow steps: after a receipt that is unclear about what landed each post could
// leave another fragment, and more posts do not change "no route". So does an
// alias copy: gc does not know a repeated one, and a post that ran out of time
// may have landed.
func (e inboundRecoveryEntry) dueForAPerson(now time.Time, personWaits bool) bool {
	last := e.LastAttemptAt
	if last.IsZero() {
		last = e.HeldAt
	}
	return personWaits && e.Unanswered && e.AliasSessionID == "" && e.DeadLetteredAt.IsZero() && now.Sub(last) >= personRetryPause
}

// stallRun is a run of posts that gc did not take. The lines that waited carry it,
// not their channel: so it ends with them, whatever way they leave the buffer, or
// with an answer of gc (gcAnswered).
type stallRun struct {
	failures int         // guarded by the coalescer's mu
	mailed   bool        // likewise; true also while the mail is on its way
	told     atomic.Bool // the mail went out
	ended    atomic.Bool // gc answered: a line that still waits is in no outage now
}

// toldOperator reports that a mail spoke for the lines of this run.
func (s *stallRun) toldOperator() bool { return s != nil && s.told.Load() }

// failedAgainLocked counts a failed post for the lines that waited for it. Lines
// that join a run become part of it. Caller holds c.mu.
func (c *inboundCoalescer) failedAgainLocked(lines []pendingChannelInbound) {
	run := stallOf(lines)
	if run == nil {
		run = &stallRun{}
	}
	run.failures++
	for i := range lines {
		lines[i].stall = run
	}
}

// stallOf finds the run that lines wait in. A reaction does not tell: it can lie
// in its side lane long after the lines around it are gone.
func stallOf(lines []pendingChannelInbound) *stallRun {
	for _, p := range lines {
		if !p.reaction && p.stall != nil && !p.stall.ended.Load() {
			return p.stall
		}
	}
	return nil
}

// stallNewsLocked returns the call that tells the operator, once for each run
// of failures, that gc does not take a channel's lines: at the second failure,
// and after a mail that failed at the 4th, 8th, ... one. Caller holds c.mu.
func (c *inboundCoalescer) stallNewsLocked(channel string) func() {
	run := stallOf(c.pending[channel])
	if c.stalled == nil || run == nil || run.mailed || run.failures < 2 || run.failures&(run.failures-1) != 0 {
		return nil
	}
	held, oldest := 0, ""
	for _, p := range c.pending[channel] {
		if ts := p.inbound.ProviderMessageID; !p.reaction {
			held++
			if oldest == "" || compareSlackTS(ts, oldest) < 0 {
				oldest = ts
			}
		}
	}
	run.mailed = true
	return func() {
		if err := c.stalled(channel, held, oldest); err != nil {
			log.Printf("coalesce: chan=%s stall mail: %v", channel, err)
			c.mu.Lock()
			run.mailed = false
			c.mu.Unlock()
			return
		}
		run.told.Store(true)
	}
}

func stallMailer(cfg config) func(channel string, held int, oldest string) error {
	bin, city := localMailBinary(), cfg.operatorMailCity()
	return func(channel string, held int, oldest string) error {
		ctx, cancel := context.WithTimeout(context.Background(), operatorMailNotifyTimeout)
		defer cancel()
		body := fmt.Sprintf("channel=%s lines_held=%d oldest_message_ts=%s\ngc did not take these lines twice in a row. The adapter keeps them and goes on trying, every %s at most while a person's line waits. There is no second mail for this stall.",
			channel, held, oldest, personRetryPause)
		return sendOperatorMail(ctx, bin, city, "slack-stall:"+channel+":"+oldest, "Slack lines wait: gc does not take them", body, false)
	}
}
