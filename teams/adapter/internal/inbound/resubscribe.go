package inbound

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"teams-adapter/internal/token"
)

// Resubscribed is what came of gc teams resubscribe. It holds no id.
type Resubscribed struct {
	Ended   bool      `json:"ended"`            // the old subscription is over
	Done    bool      `json:"done"`             // and there is a new one
	Expires time.Time `json:"expires,omitzero"` // until then
	Reason  string    `json:"reason,omitempty"` // why it is not done, in plain words
}

const (
	resubscribeAfter = 10 * time.Minute // from one use to the next

	// The ingress takes eight client states of a box, and each replacement
	// keeps the old one for four hours. With five old ones there is room left
	// for replacements that come by themselves.
	resubscribeMost = 5

	// A reader at rest takes a request up at once. One that is reading may
	// need minutes, and nobody waits so long for a command.
	takeUp  = 8 * time.Second
	outcome = time.Minute
)

// Resubscribe asks the reader, which alone has the state, to end the box's
// subscription and to make a new one. A request that the reader has not taken
// up is void, so nothing happens after its sender was told so.
func (r *Reader) Resubscribe(ctx context.Context) Resubscribed {
	signIn, st := r.source.Status(), r.Status()
	switch {
	case signIn.State != token.Ready:
		return Resubscribed{Reason: "the box is not signed in, so nothing was changed: " + signIn.Reason}
	case !st.Enabled:
		return Resubscribed{Reason: "inbound is off on this box, so there is no subscription"}
	case !st.Enrolled:
		return Resubscribed{Reason: "the box is not enrolled with the Teams ingress, so there is no subscription"}
	}
	answer := make(chan Resubscribed, 1)
	select {
	case r.asks <- answer:
	case <-ctx.Done():
		return Resubscribed{Reason: "the request was given up, so nothing was changed"}
	case <-time.After(takeUp):
		return Resubscribed{Reason: "the service is busy with messages, so nothing was changed. Run the command again in a minute"}
	}
	select {
	case got := <-answer:
		return got
	case <-time.After(outcome):
		return Resubscribed{Reason: "there is no outcome yet. The service goes on by itself, and gc teams status shows when Microsoft last confirmed a subscription"}
	}
}

// reply answers the request of this cycle, once.
func (r *Reader) reply(v Resubscribed) {
	if r.ask != nil {
		r.ask <- v
		r.ask = nil
	}
}

// resubscribe ends the one subscription that the box knows. Microsoft allows
// no second one beside it. Then replace makes the new one, as it does after a
// removal.
func (r *Reader) resubscribe(ctx context.Context) error {
	s := &r.s
	if s.Subscription == "" {
		r.reply(Resubscribed{Reason: "there is no subscription to end. The service makes a new one by itself"})
		return nil
	}
	var from time.Time // of the two limits the later one is named
	var why string
	if since := r.now().Sub(s.Resubscribed); since >= 0 && since < resubscribeAfter {
		from, why = s.Resubscribed.Add(resubscribeAfter), "the last use was less than ten minutes ago"
	}
	old := slices.DeleteFunc(slices.Clone(s.Retiring), func(o retiring) bool { return !r.now().Before(o.Until) })
	if n := len(old); n >= resubscribeMost && old[n-resubscribeMost].Until.After(from) {
		from, why = old[n-resubscribeMost].Until, fmt.Sprintf("the box has had %d new subscriptions within four hours, and the ingress has no room for many more", n)
	}
	if why != "" {
		r.reply(Resubscribed{Reason: why + ", so nothing was changed. It can be used again from " + from.UTC().Format(time.RFC3339) + " on"})
		return nil
	}
	access, err := r.source.Token(ctx)
	if err != nil {
		r.reply(Resubscribed{Reason: "the key holder gave no token, so nothing was changed"})
		return nil
	}
	// Written down before Microsoft is asked. A service that stops after the
	// end owes a renewal at its next start, and the 404 to that one makes the
	// new subscription. The chats' history has the lines that were dropped,
	// also in a chat that began since the last look at the list of chats.
	before := *s
	s.Resubscribed, s.Owed, s.Retry, s.LastExtra = r.wall(), true, time.Time{}, time.Time{}
	r.missed()
	if err := r.save(); err != nil {
		*s = before
		return err
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = request(call, "DELETE", r.cfg.GraphBase+"/v1.0/subscriptions/"+url.PathEscape(s.Subscription), access, nil, nil)
	cancel()
	if code, ok := err.(responseCode); ok && code != 404 {
		*s = before
		r.reply(Resubscribed{Reason: fmt.Sprintf("Microsoft answered HTTP %d and did not say that the old subscription has ended, so nothing was changed on the box", code)})
		return r.save()
	} else if err != nil && !ok {
		// The renewal that is owed comes next, and tells whether it has ended.
		r.reply(Resubscribed{Reason: "Microsoft did not answer, so the old subscription may have ended or not. The service looks by itself and makes a new one if it has. The command can be used again in ten minutes"})
		return nil
	}
	if err := r.replace(ctx); err != nil {
		why := failure(err)
		if err == errRemote { // replace asks the ingress first
			why = "no good answer from the ingress or from Microsoft"
		}
		r.reply(Resubscribed{Ended: true, Reason: "there is no new subscription yet (" + why + "). The service keeps trying by itself, and gc teams status shows when there is one"})
		return err
	}
	r.reply(Resubscribed{Ended: true, Done: true, Expires: s.Expires.UTC()})
	return nil
}
