package inbound

import (
	"cmp"
	"context"
	"sort"
	"strings"
	"time"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

// A seat that is being restarted, or that cannot take a paste now, gets its
// messages from gc's own queue at its next safe moment. gc's receipt then
// concludes as pending with nothing in a terminal, and gc says no more. The
// adapter holds such a change (IsQueued) and settles it by the session's own
// log, which shows what the seat was given:
//
//   - the log shows the message: delivered;
//   - gc's hour is over and the seat worked on without it, or its log stays
//     unreadable: posted once more, with a line that says it may be a repeat. A
//     message twice beats a message never;
//   - that copy is not shown either, or RetryBound passes: unresolved, one
//     mail to the identity's agent. The mail while it waits goes to the seat.
const (
	// lookEvery is the least time from the end of one look at a session's log
	// to the next. A handoff puts a new log in the place of the old one, so a
	// message read just before it must be seen soon.
	lookEvery = 30 * time.Second
	// looksTimeout bounds all the looks of one poll, which wait on gc.
	looksTimeout = 20 * time.Second
	// workedWithout is how long a seat must have written to its log, without
	// the message, before the message counts as lost. A queue is handed over
	// at a prompt, and a long turn has none. It is also how long a log must
	// have stayed unreadable: a gc under load fails a read now and then.
	workedWithout = 10 * time.Minute
	// seatTimeout bounds the question whose room it is, asked for one mail.
	seatTimeout = 10 * time.Second
)

// IsQueued reports a change that gc keeps in its own queue for a session.
func IsQueued(c *ledger.ChangeState) bool { return c.Status == "pending" && !c.QueuedAt.IsZero() }

func tookWhole(m wire.DeliveryMember) bool {
	return m.Status == "delivered" || (m.Status == "pending" && m.ExpectedBytes > 0 && m.DeliveredBytes == m.ExpectedBytes)
}

// queue holds a change whose receipt concluded as pending without the whole
// text in every terminal. It names the sessions that had not taken it.
func (p *Processor) queue(id string, d wire.Delivery) error {
	var sessions []string
	for _, m := range d.Members {
		if m.SessionID != "" && !tookWhole(m) {
			sessions = append(sessions, m.SessionID)
		}
	}
	// The agent cannot read its owner now. A seat that is back within the
	// notice's own wait clears this by the delivery.
	if err := p.noticeResult(id, "failed", sessions, time.Time{}); err != nil {
		return err
	}
	return p.update(func(l *ledger.Ledger) {
		if c := l.Changes[id]; c != nil && c.Status == "pending" {
			c.QueuedAt, c.QueuedFor, c.Reason = p.opts.Now().UTC(), sessions, reasonQueued
		}
	})
}

// settleQueued looks for the queued changes in their sessions' logs. It runs
// outside the gate, because a log is read over HTTP and an arriving message
// must not wait for it. Each update checks that the change is still the one
// that was judged.
func (p *Processor) settleQueued(ctx context.Context) error {
	if !p.lookMu.TryLock() {
		return nil
	}
	defer p.lookMu.Unlock()
	queued := p.queuedChanges()
	if len(queued) == 0 {
		clear(p.looked)
		clear(p.unread)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, looksTimeout)
	defer cancel()
	since := map[string]time.Time{}
	for _, c := range queued {
		for _, s := range c.QueuedFor {
			if at, ok := since[s]; !ok || c.Created.Before(at) {
				since[s] = c.Created
			}
		}
	}
	logs := map[string]*sessionLog{}
	for s, from := range since {
		if at, ok := p.looked[s]; ok && p.opts.Now().Sub(at) < lookEvery && !p.opts.Now().Before(at) {
			continue
		}
		log := readLog(p.opts.GC.SessionLog(ctx, s, from))
		logs[s], p.looked[s] = log, p.opts.Now()
		if log.err == nil {
			delete(p.unread, s)
		} else if _, failing := p.unread[s]; !failing {
			p.unread[s] = p.looked[s]
		}
	}
	for _, c := range queued {
		if err := p.judgeQueued(c, logs); err != nil {
			return err
		}
	}
	return nil
}

func (p *Processor) queuedChanges() []*ledger.ChangeState {
	p.opts.LedgerMu.Lock()
	defer p.opts.LedgerMu.Unlock()
	var out []*ledger.ChangeState
	for _, c := range p.opts.Ledger.Changes {
		if IsQueued(c) {
			held := *c
			held.QueuedFor = append([]string(nil), c.QueuedFor...)
			out = append(out, &held)
		}
	}
	sort.Slice(out, func(i, j int) bool { return earlier(out[i], out[j]) })
	return out
}

// judgeQueued settles one change by the logs read in this pass. A session
// whose log was not due for a look says nothing either way.
func (p *Processor) judgeQueued(c *ledger.ChangeState, logs map[string]*sessionLog) error {
	now := p.opts.Now()
	// gc refuses a second copy of a concluded pending message for as long as
	// it keeps the receipt, and answers with the first one's.
	refused := now.Before(c.QueuedAt.Add(p.opts.PendingDeadline + time.Minute))
	looked := len(c.QueuedFor) == 0
	lost := looked && !refused
	var missing []string
	for _, s := range c.QueuedFor {
		log := logs[s]
		if log != nil {
			looked = true
			if log.shows(c.Space, c.ID, c.Created) {
				continue
			}
			if !refused && (log.workedPast(c.QueuedAt, workedWithout) || log.err != nil && now.Sub(p.unread[s]) >= workedWithout) {
				lost = true
			}
		}
		missing = append(missing, s)
	}
	switch {
	case !looked:
		return nil
	case len(c.QueuedFor) > 0 && len(missing) == 0:
		if err := p.noticeResult(c.ID, "delivered", c.QueuedFor, time.Time{}); err != nil {
			return err
		}
		return p.updateQueued(c, func(l *ledger.Ledger, c *ledger.ChangeState) {
			l.Counters["turns:"+c.Space]++
			c.Status, c.Reason, c.Cause = "committed", "delivered", ""
			c.QueuedAt, c.QueuedFor, c.NoticeAt = time.Time{}, nil, now
		})
	case !now.Before(c.Created.Add(p.opts.RetryBound)):
		return p.unresolved(c.ID, reasonQueuedUnseen)
	case lost && c.RepeatOf != "" && c.RepeatOf != c.ReceiptID:
		return p.unresolved(c.ID, reasonQueuedUnseen)
	case lost:
		// The same receipt as before means gc refused the copy: try again.
		return p.updateQueued(c, func(_ *ledger.Ledger, c *ledger.ChangeState) {
			c.Status, c.Reason, c.Cause = "intent", reasonRetry, causeQueuedUnseen
			c.RepeatOf, c.NextAttempt = c.ReceiptID, time.Time{}
			c.QueuedAt, c.QueuedFor = time.Time{}, nil
		})
	case len(missing) < len(c.QueuedFor):
		return p.updateQueued(c, func(_ *ledger.Ledger, c *ledger.ChangeState) { c.QueuedFor = missing })
	}
	return nil
}

// updateQueued changes the record only while it is the one that was judged.
func (p *Processor) updateQueued(judged *ledger.ChangeState, fn func(*ledger.Ledger, *ledger.ChangeState)) error {
	return p.update(func(l *ledger.Ledger) {
		if c := l.Changes[judged.ID]; c != nil && IsQueued(c) && c.QueuedAt.Equal(judged.QueuedAt) && c.Created.Equal(judged.Created) {
			fn(l, c)
		}
	})
}

// repeatLine opens the second copy of a message, above the sender's frame,
// where no sender can write.
func repeatLine(l *ledger.Ledger, c *ledger.ChangeState) string {
	at := c.ActAt
	if m := l.Messages[c.Message]; at.IsZero() && m != nil && strings.HasPrefix(c.OriginalKind(), "message.") {
		at = m.Revision
	}
	sent := "sent " + at.UTC().Format(time.RFC3339)
	if at.IsZero() {
		sent = "received " + c.Created.UTC().Format(time.RFC3339)
	}
	return "[possible repeat] The message below, " + sent + ", may be a repeat: it was queued once before, and no session log showed that it arrived.\n"
}

// seat names the agent gc routes a space to. It is empty when that is the
// identity's own agent, when nothing is bound, and when gc does not say.
func (p *Processor) seat(ctx context.Context, l *ledger.Ledger, space string) string {
	s := l.Spaces[space]
	if s == nil || s.Kind == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, seatTimeout)
	defer cancel()
	identity := p.opts.Config.Identity()
	name, err := p.opts.GC.Seat(ctx, wire.Conversation{ScopeID: p.opts.Config.Secrets.CityName, Provider: "gchat",
		AccountID: identity.Name, ConversationID: space, Kind: s.Kind})
	if err != nil {
		p.opts.Logger.Warn("inbound delivery raise goes to the identity's agent; gc did not name the room's seat", "space", space)
		return ""
	}
	if name == cmp.Or(identity.Agent, "mayor") {
		return ""
	}
	return name
}
