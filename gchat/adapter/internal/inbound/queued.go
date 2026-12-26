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

// beforeToolCall begins gc's word on a session at work that gets the message
// when its tool call ends. Its agent can read its owner.
const beforeToolCall = "waits for the session's next tool call"

// queue holds a change whose receipt concluded as pending without the whole
// text in every terminal. It names the sessions that had not taken it.
func (p *Processor) queue(id string, d wire.Delivery) error {
	var sessions []string
	away := len(d.Members) == 0
	for _, m := range d.Members {
		if tookWhole(m) {
			continue
		}
		away = away || !strings.HasPrefix(m.Error, beforeToolCall)
		if m.SessionID != "" {
			sessions = append(sessions, m.SessionID)
		}
	}
	// The agent cannot read its owner now. A seat that is back within the
	// notice's own wait clears this by the delivery.
	if away {
		if err := p.noticeResult(id, "failed", sessions, time.Time{}); err != nil {
			return err
		}
	}
	return p.update(func(l *ledger.Ledger) {
		if c := l.Changes[id]; c != nil && c.Status == "pending" {
			c.QueuedAt, c.QueuedFor, c.Reason = p.opts.Now().UTC(), sessions, reasonQueued
		}
	})
}

// SettleQueued looks for the queued changes in their sessions' logs. The app
// calls it from a worker of its own: a log is read over HTTP and searched, and
// neither an arriving message nor a retry must wait for that. What it found is
// applied under the gate, as every other outcome is, and only to a change that
// is still the one it judged. A change that is to be posted again is left to
// the next Pass.
func (p *Processor) SettleQueued(ctx context.Context) error {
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
	reading, cancel := context.WithTimeout(ctx, looksTimeout)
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
		log := readLog(p.opts.GC.SessionLog(reading, s, from))
		logs[s], p.looked[s] = log, p.opts.Now()
		if log.err == nil {
			delete(p.unread, s)
		} else if _, failing := p.unread[s]; !failing {
			p.unread[s] = p.looked[s]
		}
	}
	if ctx.Err() != nil || len(since) > 0 && len(logs) == 0 {
		return ctx.Err()
	}
	verdicts := make([]verdict, len(queued))
	for i, c := range queued {
		verdicts[i] = p.judgeQueued(c, logs)
	}
	if err := p.enter(ctx); err != nil {
		return err
	}
	defer p.leave()
	for i, c := range queued {
		if err := p.settle(c, verdicts[i]); err != nil {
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

// verdict is what the logs of one pass say of a queued change.
type verdict struct {
	// looked: a log of one of its sessions was read, or it names no session.
	looked bool
	// missing are its sessions that have not shown it.
	missing []string
	// lost: it is time to give up waiting for one of them.
	lost bool
}

// judgeQueued reads the logs for one change. A session whose log was not due
// for a look says nothing either way.
func (p *Processor) judgeQueued(c *ledger.ChangeState, logs map[string]*sessionLog) verdict {
	now := p.opts.Now()
	// gc refuses a second copy of a concluded pending message for as long as
	// it keeps the receipt, and answers with the first one's.
	refused := now.Before(c.QueuedAt.Add(p.opts.PendingDeadline + time.Minute))
	v := verdict{looked: len(c.QueuedFor) == 0}
	v.lost = v.looked && !refused
	for _, s := range c.QueuedFor {
		if log := logs[s]; log != nil {
			v.looked = true
			if log.shows(c.Space, c.ID, c.Created) {
				continue
			}
			if !refused && (log.workedPast(c.QueuedAt, workedWithout) || log.err != nil && now.Sub(p.unread[s]) >= workedWithout) {
				v.lost = true
			}
		}
		v.missing = append(v.missing, s)
	}
	return v
}

// settle applies a verdict under the gate.
func (p *Processor) settle(judged *ledger.ChangeState, v verdict) error {
	l, err := p.snapshot()
	if err != nil {
		return err
	}
	c, now := l.Changes[judged.ID], p.opts.Now()
	if !v.looked || !sameHold(c, judged) {
		return nil
	}
	switch {
	case len(c.QueuedFor) > 0 && len(v.missing) == 0:
		if err := p.noticeResult(c.ID, "delivered", c.QueuedFor, time.Time{}); err != nil {
			return err
		}
		return p.updateQueued(judged, func(l *ledger.Ledger, c *ledger.ChangeState) {
			shownDelivered(l, c, now)
		})
	case !now.Before(c.Created.Add(p.opts.RetryBound)):
		return p.unresolved(c.ID, reasonQueuedUnseen)
	case v.lost && c.RepeatOf != "" && c.RepeatOf != c.ReceiptID:
		return p.unresolved(c.ID, reasonQueuedUnseen)
	case v.lost:
		// The same receipt as before means gc refused the copy: try again.
		return p.updateQueued(judged, func(_ *ledger.Ledger, c *ledger.ChangeState) {
			c.Status, c.Reason, c.Cause = "intent", reasonRetry, causeQueuedUnseen
			c.RepeatOf, c.NextAttempt = c.ReceiptID, time.Time{}
			c.QueuedAt, c.QueuedFor = time.Time{}, nil
		})
	case len(v.missing) < len(c.QueuedFor):
		return p.updateQueued(judged, func(_ *ledger.Ledger, c *ledger.ChangeState) { c.QueuedFor = v.missing })
	}
	return nil
}

// sameHold reports whether a change is still in the hold that was judged.
func sameHold(c, judged *ledger.ChangeState) bool {
	return c != nil && IsQueued(c) && c.QueuedAt.Equal(judged.QueuedAt) && c.Created.Equal(judged.Created)
}

// updateQueued changes the record only while it is the one that was judged.
func (p *Processor) updateQueued(judged *ledger.ChangeState, fn func(*ledger.Ledger, *ledger.ChangeState)) error {
	return p.update(func(l *ledger.Ledger) {
		if c := l.Changes[judged.ID]; sameHold(c, judged) {
			fn(l, c)
		}
	})
}

// repeatLine opens a further copy of a message, above the sender's frame,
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
	before := "it was queued once before, and no session log showed"
	if c.RepeatOf == "" {
		before = "it was posted before, gc did not answer, and nothing showed"
	}
	return "[possible repeat] The message below, " + sent + ", may be a repeat: " + before + " that it arrived.\n"
}

// seat names the agent gc routes a space to. It is empty when that is the
// identity's own agent, when nothing is bound, and when gc does not say.
func (p *Processor) seat(ctx context.Context, l *ledger.Ledger, space string) string {
	conv, known := p.conversation(l, space)
	if !known {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, seatTimeout)
	defer cancel()
	name, err := p.opts.GC.Seat(ctx, conv)
	if err != nil {
		p.opts.Logger.Warn("inbound delivery raise goes to the identity's agent; gc did not name the room's seat", "space", space)
		return ""
	}
	if name == cmp.Or(p.opts.Config.Identity().Agent, "mayor") {
		return ""
	}
	return name
}

// conversation is gc's name for a space whose kind is known.
func (p *Processor) conversation(l *ledger.Ledger, space string) (wire.Conversation, bool) {
	s := l.Spaces[space]
	if s == nil || s.Kind == "" {
		return wire.Conversation{}, false
	}
	return wire.Conversation{ScopeID: p.opts.Config.Secrets.CityName, Provider: "gchat",
		AccountID: p.opts.Config.Identity().Name, ConversationID: space, Kind: s.Kind}, true
}
