package inbound

import (
	"context"
	"slices"
	"time"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
)

// notes are the messages that were passed over for the other account and that
// nobody is known to have told, each once, the oldest first.
func (p *Processor) notes() []ledger.ChangeState {
	p.opts.LedgerMu.Lock()
	defer p.opts.LedgerMu.Unlock()
	var notes []ledger.ChangeState
	for _, c := range p.opts.Ledger.Changes {
		if c.LeftTo != "" {
			notes = append(notes, *c)
		}
	}
	slices.SortFunc(notes, func(a, b ledger.ChangeState) int { return a.Created.Compare(b.Created) })
	seen := map[string]bool{}
	return slices.DeleteFunc(notes, func(c ledger.ChangeState) bool {
		again := seen[c.Message]
		seen[c.Message] = true
		return again
	})
}

// SettleLeft looks at each note. The other account has told the message: the
// note goes. It does not hear of it: this account tells it.
func (p *Processor) SettleLeft(ctx context.Context) error {
	var told []string
	var failed error
	for _, note := range p.notes() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		done, waits := p.opts.Accounts.Left(note.Message, note.LeftTo, note.Created)
		if done {
			told = append(told, note.Message)
		} else if !waits && !p.opts.Now().Before(p.leftNext) {
			if err := p.takeBack(ctx, note); err != nil {
				failed = err
			}
		}
	}
	if err := p.forget(told...); err != nil {
		return err
	}
	return failed
}

// takeBack tells a message as it stands at Google now.
func (p *Processor) takeBack(ctx context.Context, note ledger.ChangeState) error {
	reading, cancel := context.WithTimeout(ctx, looksTimeout)
	m, err := p.opts.Chat.GetMessage(reading, note.Message)
	cancel()
	gone := err != nil && unavailableParent(err) || err == nil && m.DeleteTime != ""
	if err != nil && !gone {
		p.leftDelay = min(max(2*p.leftDelay, 10*time.Second), 5*time.Minute)
		p.leftNext = p.opts.Now().Add(p.leftDelay)
		return lookupError("message", err)
	}
	p.leftDelay = 0
	if gone {
		p.opts.Logger.Info("a message left to the other account is gone at Google; nobody told it", "message", note.Message)
		return p.forget(note.Message)
	}
	if err := p.enter(ctx); err != nil {
		return err
	}
	defer p.leave()
	p.hand()
	if p.opts.Accounts.Take(note.Message) {
		p.back = note.Message
		defer func() { p.back = "" }()
		if err := p.message(ctx, puller.Change{Kind: note.Kind, Space: note.Space, Message: m}, note.CatchUp, nil); err != nil {
			return err
		}
		if note.CatchUp {
			if err := p.flushSpace(ctx, note.Space, true, true, ""); err != nil {
				return err
			}
		}
	}
	return p.forget(note.Message)
}

// untold takes what was noted of a message out of a copy of the ledger, so that
// it reads as one this account sees for the first time.
func untold(l *ledger.Ledger, message string) {
	for id, c := range l.Changes {
		if c.Message == message && c.LeftTo != "" {
			delete(l.Changes, id)
		}
	}
	if m := l.Messages[message]; m != nil {
		m.Revision = time.Time{}
	}
}

func forget(l *ledger.Ledger, message string) {
	for _, c := range l.Changes {
		if c.Message == message {
			c.LeftTo = ""
		}
	}
}

func (p *Processor) forget(messages ...string) error {
	noted := false
	for _, note := range p.notes() {
		noted = noted || slices.Contains(messages, note.Message)
	}
	if !noted {
		return nil
	}
	return p.update(func(l *ledger.Ledger) {
		for _, message := range messages {
			forget(l, message)
		}
	})
}
