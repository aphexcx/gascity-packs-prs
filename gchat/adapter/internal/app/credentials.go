package app

import (
	"strings"
	"time"

	"gchat-adapter/internal/token"
)

// An outage of the identity's credential runs from Google's first refusal
// (or a missing token at install) until a credential works again: a
// validated replacement, or a generation that reached ready. Each outage
// sends one "gchat: credentials" mail. gc holds a mail back while an
// earlier one with the same dedup key is still in the mailbox, so the key
// names the outage by its start, kept in the state file: a restart within
// the outage reuses it, and the next outage never meets an unread mail of
// an earlier one.

// credentialsRefused starts an outage, if none is running, and mails once
// for it with Google's answer when Google gave one.
func (a *application) credentialsRefused(source *token.Source) {
	a.mu.Lock()
	since := a.l.CredentialOutage
	var saveErr error
	if since.IsZero() {
		since = time.Now().UTC()
		a.l.CredentialOutage = since
		saveErr = a.l.Save(a.cfg.Endpoints.StateFile)
	}
	a.mu.Unlock()
	if saveErr != nil {
		a.log.Warn("credential outage not saved; a restart within it may mail again", "operation", "credentials")
	}
	a.notice("credentials", since.Format(time.RFC3339Nano), source.Refusal())
}

// credentialsRecovered ends the outage, if one is running, with one line.
func (a *application) credentialsRecovered() {
	a.noticeMu.Lock()
	for key := range a.notified {
		if key == "credentials" || strings.HasPrefix(key, "credentials:") {
			delete(a.notified, key)
		}
	}
	a.noticeMu.Unlock()
	a.mu.Lock()
	since := a.l.CredentialOutage
	var saveErr error
	if !since.IsZero() {
		a.l.CredentialOutage = time.Time{}
		if saveErr = a.l.Save(a.cfg.Endpoints.StateFile); saveErr != nil {
			// Keep the outage open where the state file still has it; the
			// next validated reload or ready generation ends it again.
			a.l.CredentialOutage = since
		}
	}
	a.mu.Unlock()
	if since.IsZero() {
		return
	}
	if saveErr != nil {
		a.log.Warn("credential recovery not saved; retried at the next proof", "operation", "credentials")
		return
	}
	a.log.Info("credentials recovered", "operation", "credentials", "outage", time.Since(since).Round(time.Second).String())
}
