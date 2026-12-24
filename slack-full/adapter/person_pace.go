package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

// personRetryPause is the longest pause between two tries to hand a person's
// line to gc (gp-57rt3, gp-1xi0). The pause of the other lines grows to
// minutes, so that an outage costs few posts.
const personRetryPause = 30 * time.Second

func fromPerson(msg externalInboundMessage) bool { return !msg.Actor.IsBot }

func (c *inboundCoalescer) hasPersonPendingLocked(channel string) bool {
	for _, p := range c.pending[channel] {
		if !p.reaction && fromPerson(p.inbound) {
			return true
		}
	}
	return false
}

// heldRetryDelay is the pause before the next post of a held line. A person's
// line is posted again soon when gc did not answer or reached nobody. A receipt
// that is unclear about what landed keeps the slow steps: each post could leave
// another fragment.
func (r *inboundRecovery) heldRetryDelay(e inboundRecoveryEntry, receipt deliveryReceipt, err error) time.Duration {
	delay := r.retryDelay(e.RetryStep, receipt, err)
	unanswered := err != nil && !errors.Is(err, errDeliveryUnvouched)
	if !e.Reaction && fromPerson(e.Inbound) && (unanswered || receipt.verdict(r.gated) == receiptNoRoute) {
		return min(delay, personRetryPause)
	}
	return delay
}

// stallNewsLocked returns the call that tells the operator, once for each run
// of failures, that gc does not take a channel's lines: at the second failure,
// and after a mail that failed at the 4th, 8th, ... one. Caller holds c.mu.
func (c *inboundCoalescer) stallNewsLocked(channel string) func() {
	n := c.transientFailures[channel]
	if c.stalled == nil || c.stallTold[channel] || n < 2 || n&(n-1) != 0 {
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
	if held == 0 {
		return nil
	}
	c.stallTold[channel] = true
	return func() {
		if err := c.stalled(channel, held, oldest); err != nil {
			log.Printf("coalesce: chan=%s stall mail: %v", channel, err)
			c.mu.Lock()
			delete(c.stallTold, channel)
			c.mu.Unlock()
		}
	}
}

// toldStall reports that the operator already knows about a channel's stall.
func (c *inboundCoalescer) toldStall(channel string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stallTold[channel]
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
