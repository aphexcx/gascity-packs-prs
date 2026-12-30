package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/markdown"
	"gchat-adapter/internal/wire"
)

// A send saves its post text twice: as the caller wrote it, for gc, and
// converted in parts, for Google. A post can carry something short-lived, so
// the save that finishes a send leaves only a digest of each. A digest proves
// that a later retry with the same key brings the same text.

var (
	errOtherText  = errors.New("idempotency key already belongs to another text; retry with the first text, or send this one with a new key")
	errOtherParts = errors.New("this text no longer gives the parts first sent under this idempotency key, and some may be posted; send it with a new key")
)

// The same refusals when the first message may be in the room: a new key at
// once could say it twice.
var (
	errOpenText    = errors.New("idempotency key already belongs to another text, which may be in the room; look there before you send this one with a new key")
	errOpenSession = errors.New("idempotency key belongs to another session, whose message may be in the room; look there before you send this one with a new key")
)

func textDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// settleText runs in every save that settles a send, after its other fields.
// A send the sweep will run again keeps its text, or gets back the one its
// caller holds: a callback can deliver after its command returned a failure.
// Any other send is finished.
func settleText(v *ledger.SendState, text string) {
	if !v.RecordPending {
		dropText(v)
	} else if v.TextSHA256 != "" {
		v.Request.Text, v.TextSHA256 = text, ""
	}
}

func dropText(v *ledger.SendState) {
	if v.Request != nil && v.Request.Text != "" {
		v.Request.Text, v.TextSHA256 = "", textDigest(v.Request.Text)
	}
	for i := range v.Parts {
		if part := &v.Parts[i]; strings.TrimSpace(part.Text) != "" {
			part.Text, part.TextSHA256 = "", textDigest(part.Text)
		}
	}
}

// endFailedSend drops the text of a send whose failure goes back to a caller
// that owns the retry. A pending one is its command's or the sweep's to settle.
func (s *Server) endFailedSend(ctx context.Context, key string) {
	pending := errors.New("still pending")
	err := s.settle(ctx, func(l *ledger.Ledger) error {
		v := l.Sends[key]
		if v == nil || v.RecordPending {
			return pending
		}
		dropText(v)
		return nil
	})
	if err != nil && !errors.Is(err, pending) {
		s.opts.Logger.Warn("could not drop the text of a failed send", "key", key)
	}
}

// savedRequest is the request first saved under this key. When its text was
// dropped, the retry's own text stands in, if it is the same one.
func savedRequest(v *ledger.SendState, retry wire.PublishRequest) (wire.PublishRequest, error) {
	if v.Request == nil {
		return retry, nil
	}
	p := *v.Request
	if v.TextSHA256 != "" {
		if textDigest(retry.Text) != v.TextSHA256 {
			return retry, errOtherText
		}
		p.Text = retry.Text
	}
	return p, nil
}

// refuseText answers a command whose text is not the one its key was first used
// with. The record stays as it is, for a retry with the first text.
func refuseText(result CommandResult, err error) (CommandResult, error) {
	result.Reason, result.FailureKind, result.RetryAfter = err.Error(), "permanent", 0
	clearGoogleFields(&result)
	return result, err
}

// restoreText readies an undelivered send for another attempt: its text and the
// parts not yet posted come from the retry. A message of several parts must be
// cut as it was at first, also when none of them is known to be posted: Google
// may hold one whose answer was lost, and gives that one back for its request id.
func (s *Server) restoreText(v *ledger.SendState, retry wire.PublishRequest) error {
	p, err := savedRequest(v, retry)
	if err != nil {
		return err
	}
	if v.TextSHA256 != "" {
		v.Request.Text, v.TextSHA256 = p.Text, ""
	}
	dropped := func(part ledger.SendPart) bool { return part.MessageName == "" && part.TextSHA256 != "" }
	if !slices.ContainsFunc(v.Parts, dropped) {
		return nil
	}
	parts := s.sendParts(v.Key, p)
	if len(parts) != len(v.Parts) {
		return errOtherParts
	}
	for i, part := range v.Parts {
		// Without a saved request, only the parts tell which text was sent.
		same := part.TextSHA256 == "" || part.TextSHA256 == textDigest(parts[i].Text)
		if !same && (len(parts) > 1 || v.Request == nil) {
			return errOtherParts
		}
		if dropped(part) {
			v.Parts[i] = parts[i]
		}
	}
	return nil
}

// sendParts converts a request's text and cuts it to Chat's message size.
func (s *Server) sendParts(key string, p wire.PublishRequest) []ledger.SendPart {
	// gc's reply reminder leads with the agent's handle; the speaker in
	// Chat is already the identity, so the prefix is dropped.
	cfg := s.configuration()
	texts := markdown.Split(markdown.ToChat(markdown.StripHandle(p.Text, cfg.Identity().Agent, p.SessionID)), 32000)
	if len(texts) == 0 {
		texts = []string{""}
	}
	parts := make([]ledger.SendPart, len(texts))
	for i, text := range texts {
		parts[i] = ledger.SendPart{RequestID: fmt.Sprintf("%s-%d", key, i+1), Text: text}
	}
	return parts
}
