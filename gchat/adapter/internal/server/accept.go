package server

import (
	"context"
	"strings"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/wire"
)

// acceptText is what an agent is told of a direct chat that waits for its
// Accept. Google holds a person's first direct chat with an account as a
// request until that account presses Accept once in Google Chat: the messages
// arrive before that, but every answer, reaction and membership read is
// refused with a 403 that looks like a broken sign-in. It names nobody: the
// person's own name must not stand in a line that says what to press.
const acceptText = "This chat waits for your Accept in Google Chat. Open chat.google.com in your own browser, signed in as yourself, open the message request from the person who wrote here, check the person's address, press Accept once, then answer with a new message. For a person outside your organization, ask the owner first."

// acceptMetadata carries the text through gc beside the failure kind: gc knows
// only its five kinds and hands a receipt's metadata back as it is.
const acceptMetadata = "accept_in_google_chat"

// waitsForAccept reads the adapter's own record: a direct chat with a message
// in it and none from the identity.
func (s *Server) waitsForAccept(ctx context.Context, space string) bool {
	l, err := s.snapshot(ctx)
	if err != nil || l.Spaces[space] == nil || l.Spaces[space].Kind != "dm" {
		return false
	}
	written := false
	for name, m := range l.Messages {
		if strings.HasPrefix(name, space+"/messages/") {
			if m.Mine {
				return false
			}
			written = true
		}
	}
	return written
}

// refusedForAccept reports whether Google's refusal of a call on this chat is
// the one Accept cures. A sentence of Google's not seen before for such a chat
// goes to the log, masked, so that we learn it.
func (s *Server) refusedForAccept(ctx context.Context, space string, err error) bool {
	refused, words := chat.ChatRefused(err)
	if !refused || !s.waitsForAccept(ctx, space) {
		return false
	}
	if words != "" {
		s.opts.Logger.Warn("chat waits for Accept; Google refused it in words not seen before", "operation", "accept", "space", space, "google_words", words)
	}
	return true
}

// refused is failure for a call on one chat.
func (s *Server) refused(ctx context.Context, p wire.PublishRequest, err error) wire.PublishReceipt {
	receipt := s.failure(p, err)
	if s.refusedForAccept(ctx, p.Conversation.ConversationID, err) {
		receipt.Metadata[acceptMetadata] = acceptText
	}
	return receipt
}

// refusalReason is what a refused command says: the text its receipt carries,
// or else today's words.
func refusalReason(metadata map[string]string, today string) string {
	if text := metadata[acceptMetadata]; text != "" {
		return text
	}
	return today
}
