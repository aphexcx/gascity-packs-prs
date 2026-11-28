package inbound

import (
	"context"
	"time"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/puller"
	api "google.golang.org/api/chat/v1"
)

// The fixed lines of the turn, from the door's answer to a take. The door
// decides; the adapter only tells the mayor what it answered.
var claimLines = map[string]string{
	"taken":         "[gchat: this sender has just become an owner of this box, by the one-time code from the owner page]",
	"already_owner": "[gchat: this message carried the live owner code and this sender was already an owner of this box; that code is now spent and nothing else changed]",
	"wrong":         "[gchat: this message has the shape of an owner code and is not the live one]",
	"tries_ended":   "[gchat: this message has the shape of an owner code and is not the live one; that code is now ended, a new one comes from the owner page]",
	"not_live":      "[gchat: this message has the shape of an owner code and no owner code is live; a new one comes from the owner page]",
	"full":          "[gchat: this message carried the live owner code and this box already has 50 owners; nobody was added and that code is now spent; one owner must be removed in Chat, and a new code comes from the owner page]",
	"no_answer":     "[gchat: this message has the shape of an owner code and this box could not check it]",
}

// ownerCode answers the 12 characters of a code-shaped message: newly
// created, never an edit (a catch-up snapshot edited after its creation is
// an edit), alone (no attachment), in a direct chat, from a human who is not
// the identity, not a bot and not a deleted user, and only where root's
// directory is present. Every other message is untouched (ok false). While
// Chat has shown an account other than the identity (a conflict the app
// rebuilds after), the adapter cannot vouch that a sender is not its own
// account: no knock. refused: a code-shaped message the adapter cannot vouch
// for at the time of the take because it cannot yet tell which account is
// its own (takeIdentity): it is not handed to the door either, and its turn
// says the box could not check it.
func (p *Processor) ownerCode(c puller.Change, m *api.Message, kind, local string, edited bool) (code string, refused, ok bool) {
	identity := p.identity()
	observed, conflicted := p.opts.Chat.ObservedIdentityUserID()
	u := m.Sender
	if c.Kind != "message.created" || edited || local != "" || kind != "dm" || len(m.Attachment) != 0 ||
		u == nil || u.Type != "HUMAN" || u.IsAnonymous || identity == "" || u.Name == identity ||
		conflicted || u.Name == observed ||
		!owners.ChatUserID.MatchString(u.Name) || !owners.ValidMessage(m.Name) {
		return "", false, false
	}
	code, shaped := owners.CodeShaped(m.Text)
	if !shaped || !p.opts.Principals.Book().Present() {
		return "", false, false
	}
	if own, known := p.takeIdentity(); !known || u.Name == own {
		return "", true, true
	}
	return code, false, true
}

// takeIdentity is who the adapter is at the time of a take: the identity its
// options name, or the one its Chat client vouches is its own credential's
// (chat.Client.ConfirmedIdentityUserID). known is false while neither does.
func (p *Processor) takeIdentity() (string, bool) {
	if p.opts.IdentityUserID != "" {
		return p.opts.IdentityUserID, true
	}
	return p.opts.Chat.ConfirmedIdentityUserID()
}

// refuseTake records a code-shaped message that is not handed to the door
// because the adapter cannot tell, at the time of the take, that its sender
// is not the mayor's own account. It returns the turn's fixed last line.
func (p *Processor) refuseTake(m *api.Message) string {
	p.opts.Logger.Info("gchat owner claim", "at", p.opts.Now().UTC(), "result", "no_answer", "sender", m.Sender.Name, "message", m.Name, "refused", "identity_unconfirmed")
	return claimLines["no_answer"]
}

// knock hands the code, the sender's Chat id and the message's name to the
// door, once, before the message is framed and handed to the mayor. It
// returns the turn's fixed last line and, for taken and tries_ended, the
// event the turn's own save records.
func (p *Processor) knock(ctx context.Context, code string, m *api.Message) (string, func(*ledger.Ledger)) {
	book := p.opts.Principals.Book()
	answer := book.Take(ctx, code, m.Sender.Name, m.Name)
	result := answer.Result
	if claimLines[result] == "" {
		result = "no_answer"
	}
	// The door writes its copy before it answers taken; the frame reads the
	// copy again, as every owner answer does.
	at := p.opts.Now().UTC()
	fields := []any{"at", at, "result", result, "sender", m.Sender.Name, "message", m.Name}
	if answer.Claim != "" {
		fields = append(fields, "claim", answer.Claim)
	}
	p.opts.Logger.Info("gchat owner claim", fields...)
	var event func(*ledger.Ledger)
	if result == "taken" || result == "tries_ended" {
		e := ledger.OwnerEvent{At: at.Truncate(time.Second), Event: result, Claim: answer.Claim, Owner: m.Sender.Name, Message: m.Name}
		event = func(l *ledger.Ledger) { l.AddOwnerEvent(e) }
	}
	return claimLines[result], event
}
