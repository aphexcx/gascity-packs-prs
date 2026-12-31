package inbound

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"teams-adapter/internal/graph"
)

func (r *Reader) identify(ctx context.Context) error {
	access, err := r.source.Token(ctx)
	if err != nil {
		return errRemote
	}
	account := r.source.Status().Account
	if account.Tenant == "" {
		return r.findCompany(ctx, "")
	}
	if account.ClientID == "" {
		return errRemote
	}
	if r.me != "" && account == r.account {
		return r.findCompany(ctx, account.Tenant) // known, so nobody is asked
	}
	me, err := graph.GetMe(ctx, r.cfg.GraphBase, access)
	if err != nil {
		return errRemote
	}
	s := &r.s
	// The app and the user say whose state this is. An older version wrote the
	// company's name into its mark too, as the key holder had it.
	person := digest([]byte(account.ClientID + "\x00" + me.ID))
	mark := func(company string) string {
		return digest([]byte(account.ClientID + "\x00" + company + "\x00" + me.ID))
	}
	same := s.Person == person || (s.Person == "" && (s.Account == "" || s.Account == mark(account.Tenant)))
	if same && s.Person == "" {
		// Before the company is looked for: its name may have to be mended.
		s.Person = person
		if err := r.save(); err != nil {
			return err
		}
	}
	if err := r.findCompany(ctx, account.Tenant); err != nil {
		return err
	}
	now := mark(r.company)
	if !same && (s.Person != "" || s.Account != now) {
		return r.otherAccount()
	}
	if s.Account != "" && s.Account != now {
		// Every message was thrown away under the other name. The chats'
		// history still has them.
		r.missed()
	}
	s.Person, s.Account = person, now
	if r.domain != "" {
		s.Domain, s.Company = r.domain, r.company
	}
	r.me, r.account = me.ID, account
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
		s.Retry = time.Time{} // it was for a PATCH of the old one
		// The new one can take minutes. The status does not go on naming the old one.
		r.mu.Lock()
		r.status.Expires = time.Time{}
		r.mu.Unlock()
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
	r.wait = 0
	access, err := r.source.Token(ctx)
	if err != nil {
		return errUnsent
	}
	var sent atomic.Bool
	header, err := exchange(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			sent.Store(true)
		}
	}}), method, r.cfg.GraphBase+"/v1.0/"+path, access, body, &answer)
	switch {
	case header == nil && err != nil && !sent.Load():
		return errUnsent
	case header == nil && err != nil:
		return err
	case header != nil && err == errRemote, err == nil && (answer.ID == "" || !answer.ExpirationDateTime.After(r.now())):
		return errUnusable
	case err != nil:
		r.wait = graph.RetryAfter(header.Get("Retry-After"))
		return err
	}
	s := &r.s
	if r.silent(s.Confirmed) {
		r.missed()
	}
	s.Subscription, s.Expires = answer.ID, answer.ExpirationDateTime
	s.Confirmed, s.TokenEnds, s.Owed, s.Asked, s.Retry = r.wall(), ends, false, false, time.Time{}
	r.mark.Store(int64(r.up()))
	r.answered = r.top
	return r.save()
}

const (
	// The clock is the rule: Microsoft pauses delivery when a subscription is
	// not confirmed again, whatever the subscription's own date says. With a
	// look every 20 seconds no confirmation gets older than 30 minutes. The
	// renewal with every newer token is the net under it, because Microsoft's
	// page names the end of the token as a reason to ask.
	renewAfter = 29 * time.Minute
	look       = 20 * time.Second

	// No request to confirm is answered within this time after a good POST or
	// PATCH of this process. That call has answered those that lay in the inbox
	// then. One that came later is answered when the time is over.
	answers = 10 * time.Minute

	// A failed renewal is not tried again before retryAfter, whatever wakes
	// the reader, or before the time that Microsoft's answer names.
	retryAfter   = 30 * time.Second
	longestRetry = time.Hour

	// quietAfter is the age of the last good POST or PATCH from which on the
	// box says that it does not hear, and looks for missed messages after the
	// next one. Microsoft gives no figure. One measurement on a test box, on
	// 2026-12-25: 44 minutes after the last confirmation something came that
	// is most likely Microsoft's request, and the silence began an hour after
	// it (a line was heard at 59:39 and none at 64:39). So 45 minutes is
	// after the request and a quarter of an hour before the silence. The box
	// also heard after the end of the access token, so that end is no sign.
	quietAfter = 45 * time.Minute
)

// age is the time since the last good POST or PATCH. The box's clock can be
// set back, so the running time of this process counts too. A call that lies
// ahead of the clock can be of any age.
func (r *Reader) age(confirmed time.Time) time.Duration {
	age := r.now().Sub(confirmed)
	if age < 0 {
		return math.MaxInt64
	}
	return max(age, r.up()-time.Duration(r.mark.Load()))
}

// silent says that the last good POST or PATCH is too old, or that there is
// none.
func (r *Reader) silent(confirmed time.Time) bool { return r.age(confirmed) > quietAfter }

// missed has the chats read for what was written while Microsoft was quiet.
func (r *Reader) missed() { r.s.Gap, r.s.Began = true, true }

// The words for a renewal that failed without an HTTP status of its own.
var (
	errUnusable = errors.New("answer without a subscription")
	errUnsent   = errors.New("not sent") // no token, or no connection
)

// wall is the time without Go's monotonic reading, which stands still while
// a machine sleeps.
func (r *Reader) wall() time.Time { return r.now().UTC().Round(0) }

// due says that Microsoft has to hear from the box now: a renewal is owed, a
// newer token is there, or the last good call or the end is near enough.
func (r *Reader) due() bool {
	s := &r.s
	ends := r.source.Status().ExpiresAt
	age := r.age(s.Confirmed)
	// Microsoft may grant less than was asked for. A date that stays near is
	// no reason for a renewal at every look.
	near := s.Expires.Sub(r.now()) <= 2*time.Hour && age >= 5*time.Minute
	return s.Owed || (s.Asked && age >= answers) || (!ends.IsZero() && !ends.Equal(s.TokenEnds)) || age >= renewAfter || near
}

// early says that the last call failed and its wait is not over. A failure
// that lies ahead of the clock, or a wait that is too long, comes from a clock
// that was wrong.
func (r *Reader) early() bool {
	wait := r.s.Retry.Sub(r.now())
	return wait > 0 && wait <= longestRetry && !r.s.RenewalFailed.After(r.now())
}

func (r *Reader) maintain(ctx context.Context) error {
	s := &r.s
	if s.Subscription == "" || !s.Expires.After(r.now()) {
		r.missed() // for as long as there was none
		// A date that has just passed: the wait was for a PATCH.
		if s.Subscription == "" && r.early() {
			return errRemote // nothing arrives before there is a new one
		}
		return r.replace(ctx)
	}
	if !r.registered {
		if err := r.register(ctx); err != nil {
			return err
		}
	}
	if !r.due() || r.early() {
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
	// reading. A later cycle tries again, in a new process too.
	s.Owed = true
	return r.note(err)
}

// failure names a failed call in fixed words.
func failure(err error) string {
	if code, ok := err.(responseCode); ok {
		return "HTTP " + strconv.Itoa(int(code))
	} else if err == errUnusable || err == errUnsent {
		return err.Error()
	}
	return "no answer"
}

// note writes down a failed POST or PATCH in fixed words, and the time before
// which there is no next one.
func (r *Reader) note(err error) error {
	why := failure(err)
	r.s.RenewalFailed, r.s.RenewalFailure = r.wall(), why
	r.s.Retry = r.s.RenewalFailed.Add(min(max(r.wait, retryAfter), longestRetry))
	r.log.Warn("Teams subscription not renewed", "answer", why)
	return r.save()
}

// confirm answers Microsoft's request to confirm the subscription. A request
// that waits behind a failing cycle is met again at every read. The last good
// call has answered it, and all others that lay in the inbox with it. Only a
// call of this process counts: the age of one before the start is known by the
// box's clock alone, and that can have been set back.
func (r *Reader) confirm(ctx context.Context, row int64) error {
	if r.answered >= 0 && r.age(r.s.Confirmed) < answers {
		r.s.Asked = r.s.Asked || row > r.answered
		return nil
	}
	r.s.Owed = true // and stays so when it is too early for another try
	return r.maintain(ctx)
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
