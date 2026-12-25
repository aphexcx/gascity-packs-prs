package inbound

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"

	"teams-adapter/internal/graph"
)

func (r *Reader) identify(ctx context.Context) error {
	access, err := r.source.Token(ctx)
	if err != nil {
		return errRemote
	}
	account := r.source.Status()
	if account.ClientID == "" || account.Tenant == "" {
		return errRemote
	}
	if r.me != "" && account.Account == r.account {
		return nil
	}
	me, err := graph.GetMe(ctx, r.cfg.GraphBase, access)
	if err != nil {
		return errRemote
	}
	identity := digest([]byte(account.ClientID + "\x00" + account.Tenant + "\x00" + me.ID))
	if r.s.Account != "" && r.s.Account != identity {
		return errRemote
	}
	r.s.Account = identity
	r.me, r.account = me.ID, account.Account
	return r.save()
}

// Replacement happens only after removal or expiry. Register both states
// before Graph can send anything, then prune the old one after its retries.
func (r *Reader) register(ctx context.Context) error {
	states := []string{digest([]byte(r.s.ClientState))}
	for _, old := range r.s.Retiring {
		if r.now().Before(old.Until) {
			states = append(states, digest([]byte(old.State)))
		}
	}
	var answer struct {
		OK    bool
		Count int
	}
	if err := r.gateway(ctx, "PUT", "client-states", map[string][]string{"sha256": states}, &answer); err != nil || !answer.OK || answer.Count != len(states) {
		return errRemote
	}
	r.registered = true
	return nil
}

func (r *Reader) replace(ctx context.Context) error {
	s := &r.s
	if s.Subscription != "" {
		s.Retiring = append(s.Retiring, retiring{s.ClientState, r.now().Add(4 * time.Hour)})
		s.ClientState = randomState()
		s.Subscription = ""
		s.Expires = time.Time{}
	}
	s.Gap = true
	if err := r.save(); err != nil {
		return err
	}
	var addresses struct {
		Notice    string `json:"notification_url"`
		Lifecycle string `json:"lifecycle_url"`
	}
	if err := r.gateway(ctx, "GET", "addresses", nil, &addresses); err != nil || !validBase(addresses.Notice) || !validBase(addresses.Lifecycle) {
		return errRemote
	}
	if err := r.register(ctx); err != nil {
		return err
	}
	body := map[string]any{
		"resource":        "/users/" + url.PathEscape(r.me) + "/chats/getAllMessages",
		"notificationUrl": addresses.Notice, "lifecycleNotificationUrl": addresses.Lifecycle,
		"changeType": "created,updated,deleted", "clientState": s.ClientState, "includeResourceData": true,
		"encryptionCertificate":   base64.StdEncoding.EncodeToString(s.Certificate),
		"encryptionCertificateId": digest(s.Certificate),
	}
	err := r.subscribe(ctx, "POST", "subscriptions", body)
	if err != nil && ctx.Err() == nil {
		if err := r.note(err); err != nil {
			return err
		}
	}
	return err
}

func (r *Reader) subscribe(ctx context.Context, method, path string, body map[string]any) error {
	// Read before the call: if the token changes in between, the next look
	// sends one renewal too many and never one too few.
	ends := r.source.Status().ExpiresAt
	body["expirationDateTime"] = r.now().UTC().Add(23 * time.Hour).Format(time.RFC3339)
	var answer struct {
		ID                 string
		ExpirationDateTime time.Time
	}
	if err := r.graph(ctx, method, path, body, &answer); err != nil {
		return err
	}
	if answer.ID == "" || !answer.ExpirationDateTime.After(r.now()) {
		return errUnusable
	}
	s := &r.s
	s.Subscription, s.Expires = answer.ID, answer.ExpirationDateTime
	s.Confirmed, s.TokenEnds, s.Owed = r.wall(), ends, false
	return r.save()
}

const (
	// Microsoft wants a confirmation before the access token ends, whatever
	// the subscription's own date says, and pauses delivery without one. Each
	// newer token is therefore followed by a renewal. This is the net under
	// that rule: with a look every 20 seconds, none is older than 30 minutes.
	renewAfter = 29 * time.Minute
	look       = 20 * time.Second
)

var errUnusable = errors.New("answer without a subscription")

// wall is the time without Go's monotonic reading, which stands still while
// a machine sleeps.
func (r *Reader) wall() time.Time { return r.now().UTC().Round(0) }

// due says that Microsoft has to hear from the box now: a renewal is owed, a
// newer token is there, or the last good call or the end is near enough.
func (r *Reader) due() bool {
	s := &r.s
	ends := r.source.Status().ExpiresAt
	age := r.now().Sub(s.Confirmed)
	// Microsoft may grant less than was asked for. A date that stays near is
	// no reason for a renewal at every look.
	near := s.Expires.Sub(r.now()) <= 2*time.Hour && age >= 5*time.Minute
	return s.Owed || (!ends.IsZero() && !ends.Equal(s.TokenEnds)) || age >= renewAfter || near
}

func (r *Reader) maintain(ctx context.Context) error {
	s := &r.s
	if s.Subscription == "" || !s.Expires.After(r.now()) {
		return r.replace(ctx)
	}
	if !r.registered {
		if err := r.register(ctx); err != nil {
			return err
		}
	}
	if r.failed || !r.due() {
		return nil
	}
	// One PATCH with a new date confirms and renews. Microsoft asks not to
	// mix it with /reauthorize, so that one is never sent.
	// Messages wait behind this call, so it gets half a minute.
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := r.subscribe(call, "PATCH", "subscriptions/"+url.PathEscape(s.Subscription), map[string]any{})
	cancel()
	if err == responseCode(404) {
		return r.replace(ctx)
	}
	if err == nil || ctx.Err() != nil {
		return err
	}
	// The subscription still stands, and messages may be waiting. Go on
	// reading. The next cycle tries again, in a new process too.
	r.failed, s.Owed = true, true
	return r.note(err)
}

// note writes down a failed POST or PATCH in fixed words.
func (r *Reader) note(err error) error {
	why := "no answer"
	if code, ok := err.(responseCode); ok {
		why = "HTTP " + strconv.Itoa(int(code))
	} else if err == errUnusable {
		why = err.Error()
	}
	r.s.RenewalFailed, r.s.RenewalFailure = r.wall(), why
	r.log.Warn("Teams subscription not renewed", "answer", why)
	return r.save()
}

// confirm answers Microsoft's request to confirm the subscription. One good
// renewal answers all requests that lay in the inbox together.
func (r *Reader) confirm(ctx context.Context) error {
	if r.answered || r.failed {
		return nil // after a failure one is owed already
	}
	r.s.Owed = true
	err := r.maintain(ctx)
	r.answered = err == nil && !r.failed
	return err
}

func (r *Reader) retire(ctx context.Context) error {
	// Keep old values for as long as held rows can still need them. Only
	// live hashes remain registered at the gateway.
	for _, old := range r.s.Retiring {
		if !r.now().Before(old.Until) {
			if err := r.register(ctx); err != nil {
				return err
			}
			r.s.Retiring = slices.DeleteFunc(r.s.Retiring, func(s retiring) bool { return !r.now().Before(s.Until) })
			return r.save()
		}
	}
	return nil
}
