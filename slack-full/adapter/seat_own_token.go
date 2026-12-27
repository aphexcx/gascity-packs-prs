package main

import (
	"errors"
	"fmt"
	"log"
	"time"
)

// seat_own_token.go: which app's token a seat session's Slack call uses besides
// posting (gp-rhakg item 3). The rule: the seat's own token wherever its app
// sits. A seat whose token cannot be loaded is refused, never served by the
// switchboard: in a channel shared with another company the two apps may reach
// different things. A seat also works in rooms its app was never invited into,
// or where the app may not do this; Slack says so, and there the switchboard
// acts as it always did.

// errSlackMissingScope is Slack's refusal of a call the app has no scope for.
var errSlackMissingScope = errors.New("missing_scope")

// seatBotToken loads one agent's bot token from the company secrets folder.
func seatBotToken(cfg config, agent string) (string, error) {
	dir := cfg.companySecretsDir
	if cfg.companyGateway != nil && cfg.companyGateway.secretsDir != "" {
		dir = cfg.companyGateway.secretsDir
	}
	return loadOwnerBotToken(dir, agent)
}

// sessionSlackToken returns the token a session's own Slack call uses and the
// seat it belongs to. seat is "" for a session that is no seat, whose calls are
// the switchboard's. took is how long gc needed to name the session, zero in
// an install with no seats, where nothing is asked. An error means a seat
// without a usable token.
func sessionSlackToken(cfg config, sessionID string) (token, seat string, took time.Duration, err error) {
	if cfg.companyGateway == nil || cfg.companyGateway.dirStore == nil || cfg.companyGateway.dirStore.Snapshot() == nil {
		return cfg.slackBotToken, "", 0, nil
	}
	asked := time.Now()
	s, ok := resolveSeatAgent(cfg, sessionID)
	took = time.Since(asked)
	if !ok || s.PostsOnly { // a posts-only row gives the session the app for its posts alone
		if !ok && len(s.Identifiers) == 1 && s.Identifiers[0] != "" {
			// Only the id the caller gave: gc named no session for it.
			log.Printf("seat lookup: gc named no session for %s; if it is a seat, the switchboard's app acts for this call", sessionID)
		}
		return cfg.slackBotToken, "", took, nil
	}
	token, err = seatBotToken(cfg, s.Agent.Name)
	if err != nil {
		log.Printf("seat token unavailable agent=%s session=%s: %v", s.Agent.Name, sessionID, err)
		return "", s.Agent.Name, took, fmt.Errorf("the Slack app of seat %q has no usable bot token in this city; nothing was sent, and the switchboard's app does not act for it", s.Agent.Name)
	}
	return token, s.Agent.Name, took, nil
}

// seatAppDoesNotSit reports whether Slack's error word means that the seat's
// app is not in the conversation, or may not do this anywhere.
func seatAppDoesNotSit(slackError string) bool {
	switch slackError {
	case "not_in_channel", "channel_not_found", errSlackMissingScope.Error():
		return true
	}
	return false
}

// postedAppTokens returns the token to read a post back with: that of the app
// the receipt says posted it. noScope is asked only if that app may post but
// not read. An own-app post whose token is gone gets an empty token, which
// reads nothing.
func postedAppTokens(cfg config, metadata map[string]string) (token string, noScope []string) {
	poster := metadata["posted_as"]
	if poster == "" || poster == "switchboard" {
		return cfg.slackBotToken, nil
	}
	token, err := seatBotToken(cfg, poster)
	if err != nil {
		log.Printf("slack readback: token of the posting seat unavailable agent=%s: %v", poster, err)
		return "", nil
	}
	return token, []string{cfg.slackBotToken}
}

// replayPublishReceiptAsPoster is replayPublishReceipt with the token of the
// app that made the remembered post.
func replayPublishReceiptAsPoster(cfg config, dedup *publishDedupCache, key string, target slackReadbackTarget) (publishReplay, bool) {
	token, noScope := cfg.slackBotToken, []string(nil)
	if cached, ok := dedup.Get(key); ok {
		token, noScope = postedAppTokens(cfg, cached.Metadata)
	}
	return replayPublishReceipt(token, dedup, key, target, noScope...)
}
