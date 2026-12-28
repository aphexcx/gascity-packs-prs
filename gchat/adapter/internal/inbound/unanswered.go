package inbound

import (
	"context"
	"errors"
	"net"
	"sort"
	"time"

	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
)

// A POST can end without gc's answer: gc is slow or restarts, or the adapter
// stops. The agent may then have the message or not. Such a change stays in
// intent, in doubt (UnansweredAt), and is settled in this order:
//
//   - the log of the agent the room is bound to shows it: delivered;
//   - no log shows it: posted again, under a line that says it may be a
//     repeat. gc refuses the copy if it still knows the first one, and its
//     answer settles the change. A message twice beats a message never;
//   - RetryBound passes: unresolved, one mail to the identity's agent.
//
// SettleUnanswered looks, and posts or ends the change right after its look.
// Nothing else does either: gc can restart between a look and a later POST, and
// then only a new look keeps it from giving the agent a second copy.
const (
	reasonUnanswered = "gc did not answer the POST"
	// unreadableFor is how long the next copy waits for a log that gc, which
	// answers again, cannot show.
	unreadableFor = 2 * time.Minute
)

// IsUnanswered reports a change that waits because gc gave no clear answer to
// one of its POSTs.
func IsUnanswered(c *ledger.ChangeState) bool {
	return c.Status == "intent" && !c.UnansweredAt.IsZero()
}

// doubt is the first of the failed looks for one life of a change since a good
// one, or since gc was away. It is process memory only.
type doubt struct{ life, unread time.Time }

// inDoubt keeps a change whose latest POST got no clear answer.
func (p *Processor) inDoubt(id string) error {
	if err := p.noticeResult(id, "unreachable", nil, time.Time{}); err != nil {
		return err
	}
	first := false
	err := p.update(func(l *ledger.Ledger) {
		if c := l.Changes[id]; acceptingResult(c) {
			// saveAttempt marks the doubt itself with a second POST at once.
			first = c.UnansweredAt.IsZero() || c.UnansweredAt.Equal(c.Posted)
			c.Cause = causeUnanswered
			p.awaitLook(c)
		}
	})
	if err == nil && first {
		p.opts.Logger.Warn("inbound delivery in doubt; looking for proof before the next POST", "change", id)
	}
	return err
}

// awaitLook puts a change in doubt before its next look, with the wait that
// grows with its POSTs.
func (p *Processor) awaitLook(c *ledger.ChangeState) {
	now := p.opts.Now().UTC()
	if c.UnansweredAt.IsZero() {
		c.UnansweredAt = now
	}
	c.Status, c.Reason = "intent", reasonUnanswered
	c.NextAttempt = now.Add(p.retryWait(c.Attempts))
}

// unclear ends a change whose outcome gc does not tell, unless an earlier POST
// of it is in doubt already: then this is no end either.
func (p *Processor) unclear(id, reason string) error {
	p.opts.LedgerMu.Lock()
	c := p.opts.Ledger.Changes[id]
	doubted := c != nil && !c.UnansweredAt.IsZero()
	p.opts.LedgerMu.Unlock()
	if doubted {
		return p.inDoubt(id)
	}
	return p.unresolved(id, reason)
}

// SettleUnanswered looks for the changes in doubt in the logs of the agents
// their rooms are bound to. A change that is shown is delivered, and one that
// is not is posted again. The logs are read outside the gate, and each change
// is settled under the gate by itself, so arrivals pass between two POSTs. The
// app calls it from a worker of its own: a POST can hang for two minutes, and
// neither the looks for queued changes nor the retries wait for that.
func (p *Processor) SettleUnanswered(ctx context.Context) error {
	if !p.doubtMu.TryLock() {
		return nil
	}
	defer p.doubtMu.Unlock()
	due := p.doubtsDue()
	if len(due) == 0 {
		return ctx.Err()
	}
	reading, cancel := context.WithTimeout(ctx, looksTimeout)
	defer cancel()
	look := p.lookInRooms(reading, due)
	read := p.opts.Now()
	var failures []error
	for _, c := range due {
		if err := ctx.Err(); err != nil {
			return err
		}
		// At its end a change needs no readable log: it is not posted then.
		shown, err := look(c)
		if !shown && !p.ends(c, read) && !p.mayRepeat(c, err, read) {
			if gcAway(err) {
				failures = append(failures, ErrUnavailable)
			}
			continue
		}
		if err := p.settleDoubt(ctx, c, shown, read); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// doubtsDue lists the changes in doubt that are due for a look, and forgets the
// failed looks for all that are not in doubt. The one that has waited longest
// comes first, not the oldest: where gc hangs on two rooms, their messages
// would else take every turn from a third. One whose POST is under way has no
// reason yet. One behind an earlier change of its room is looked for when its
// turn comes, or when it ends.
func (p *Processor) doubtsDue() []*ledger.ChangeState {
	now := p.opts.Now()
	doubts := map[string]doubt{}
	var due []*ledger.ChangeState
	p.opts.LedgerMu.Lock()
	for id, c := range p.opts.Ledger.Changes {
		if !IsUnanswered(c) {
			continue
		}
		d := p.doubts[id]
		if !d.life.Equal(c.Created) {
			d = doubt{life: c.Created}
		}
		doubts[id] = d
		if c.Reason != "" && (p.ends(c, now) || !p.waits(c, now) && !heldBack(p.opts.Ledger, c)) {
			judged := *c
			due = append(due, &judged)
		}
	}
	p.opts.LedgerMu.Unlock()
	p.doubts = doubts
	sort.Slice(due, func(i, j int) bool {
		if due[i].NextAttempt.Equal(due[j].NextAttempt) {
			return earlier(due[i], due[j])
		}
		return due[i].NextAttempt.Before(due[j].NextAttempt)
	})
	return due
}

// mayRepeat judges a look that did not show the change. A good look allows a
// copy, and so do failed ones for unreadableFor. While gc is not there, no copy
// could land, and once it is back its log can show the message: that time
// allows nothing.
func (p *Processor) mayRepeat(c *ledger.ChangeState, lookErr error, read time.Time) bool {
	d := p.doubts[c.ID]
	switch {
	case lookErr == nil || gcAway(lookErr):
		d.unread = time.Time{}
	case d.unread.IsZero():
		d.unread = read
	}
	p.doubts[c.ID] = d
	if lookErr == nil {
		return true
	}
	if d.unread.IsZero() || read.Sub(d.unread) < unreadableFor {
		return false
	}
	p.opts.Logger.Warn("inbound delivery goes on without a look; the agent's log cannot be read", "change", c.ID)
	return true
}

// gcAway reports a call that found no gc, or a gc without its city.
func gcAway(err error) bool {
	var op *net.OpError
	var answer *gcclient.HTTPError
	return errors.As(err, &op) && op.Op == "dial" || errors.As(err, &answer) && stoppedCity(answer)
}

// lookInRooms reads the logs the changes can stand in and returns the answer
// for each. gc gave no receipt, so no session is named: the log is that of the
// agent, or session, the room is bound to. One fan-out serves a whole room, so
// one session that was given the message proves it. A room nobody is bound to
// has no log to wait for.
func (p *Processor) lookInRooms(ctx context.Context, changes []*ledger.ChangeState) func(*ledger.ChangeState) (bool, error) {
	type room struct {
		seats []string
		err   error
	}
	rooms, since := map[string]room{}, map[string]time.Time{}
	for _, c := range changes {
		r, asked := rooms[c.Space]
		if !asked {
			p.opts.LedgerMu.Lock()
			conv, known := p.conversation(p.opts.Ledger, c.Space)
			p.opts.LedgerMu.Unlock()
			if known {
				r.seats, r.err = p.opts.GC.Seats(ctx, conv)
			}
			rooms[c.Space] = r
		}
		for _, s := range r.seats {
			if at, ok := since[s]; !ok || c.Created.Before(at) {
				since[s] = c.Created
			}
		}
	}
	logs := map[string]*sessionLog{}
	for s, from := range since {
		logs[s] = readLog(p.opts.GC.SessionLog(ctx, s, from))
	}
	return func(c *ledger.ChangeState) (bool, error) {
		r := rooms[c.Space]
		err := r.err
		for _, s := range r.seats {
			if logs[s].shows(c.Space, c.ID, c.Created) {
				return true, nil
			}
			err = errors.Join(err, logs[s].err)
		}
		return false, err
	}
}

// settleDoubt applies a look under the gate. What the log shows holds for the
// whole life of the change. That it shows nothing holds for a short time, and
// only for a change that was not posted since.
func (p *Processor) settleDoubt(ctx context.Context, judged *ledger.ChangeState, shown bool, read time.Time) error {
	if err := p.enter(ctx); err != nil {
		return err
	}
	defer p.leave()
	l, err := p.snapshot()
	if err != nil {
		return err
	}
	c := l.Changes[judged.ID]
	if c == nil || !IsUnanswered(c) || !c.Created.Equal(judged.Created) {
		return nil
	}
	if shown {
		if err := p.noticeResult(c.ID, "delivered", nil, time.Time{}); err != nil {
			return err
		}
	} else if p.opts.Now().Sub(read) > lookEvery || c.Attempts != judged.Attempts || !c.Posted.Equal(judged.Posted) {
		return nil
	}
	if err := p.update(func(l *ledger.Ledger) {
		c := l.Changes[judged.ID]
		if c == nil || !IsUnanswered(c) || !c.Created.Equal(judged.Created) {
			return
		}
		if shown {
			shownDelivered(l, c, p.opts.Now())
		} else {
			c.Reason = reasonRetry
		}
	}); err != nil || shown {
		return err
	}
	return p.post(ctx, c.ID, true)
}

// shownDelivered commits a change that a session's log shows.
func shownDelivered(l *ledger.Ledger, c *ledger.ChangeState, at time.Time) {
	l.Counters["turns:"+c.Space]++
	c.Status, c.Reason, c.Cause = "committed", "delivered", ""
	c.NextAttempt, c.QueuedAt, c.QueuedFor, c.NoticeAt = time.Time{}, time.Time{}, nil, at
}
