package inbound

import (
	"context"
	"encoding/base64"
	"net/url"
	"slices"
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
	return r.subscribe(ctx, "POST", "subscriptions", body)
}

func (r *Reader) subscribe(ctx context.Context, method, path string, body map[string]any) error {
	body["expirationDateTime"] = r.now().UTC().Add(23 * time.Hour).Format(time.RFC3339)
	var answer struct {
		ID                 string
		ExpirationDateTime time.Time
	}
	if err := r.graph(ctx, method, path, body, &answer); err != nil {
		return err
	}
	if answer.ID == "" || !answer.ExpirationDateTime.After(r.now()) {
		return errRemote
	}
	r.s.Subscription, r.s.Expires = answer.ID, answer.ExpirationDateTime
	return r.save()
}

func (r *Reader) maintain(ctx context.Context, force bool) error {
	s := &r.s
	if s.Subscription == "" || !s.Expires.After(r.now()) {
		return r.replace(ctx)
	}
	if !r.registered {
		if err := r.register(ctx); err != nil {
			return err
		}
	}
	if force || s.Expires.Sub(r.now()) <= 2*time.Hour {
		err := r.subscribe(ctx, "PATCH", "subscriptions/"+url.PathEscape(s.Subscription), map[string]any{})
		if err == responseCode(404) {
			return r.replace(ctx)
		}
		return err
	}
	return nil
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
