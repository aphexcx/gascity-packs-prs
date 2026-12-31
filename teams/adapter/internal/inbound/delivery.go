package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

type delivery struct {
	Status   string
	Receipt  string `json:"receipt_id"`
	Terminal bool
	Members  []struct {
		Status    string
		Terminal  bool
		Delivered int `json:"delivered_bytes"`
		Expected  int `json:"expected_bytes"`
	}
}

// answer is what gc says to the POST and to a later look at its receipt.
// Only the receipt has a State, and it has a Delivery only once gc is done.
type answer struct {
	State                            string
	Delivery                         delivery
	Message                          json.RawMessage
	TargetSessionID, TargetAgentName string
	TranscriptEntry                  json.RawMessage
}

// waiting is a message that gc has taken and is still working on.
type waiting struct {
	Receipt  string
	Since    time.Time // the POST
	Chat     string
	Modified time.Time
	Rows     []int64 // ingress rows that hold the message, kept until gc is done
}

const (
	pendingPrefix = "pending/"
	// maxWait is how long gc itself remembers a finished receipt. The gchat
	// pack waits as long.
	maxWait = time.Hour
)

// errHeld says that nothing was delivered: a draft in the session's input
// line is in the way. gc asks to keep the message and send it again later.
var errHeld = errors.New("gc holds the message")

// whole reports that the complete text is in every terminal. gc calls such a
// delivery pending when it did not see the agent start on it, as with a busy
// one. That word is final, and sending again would show the text twice.
func (d delivery) whole() bool {
	for _, m := range d.Members {
		pasted := m.Status == "pending" && m.Expected > 0 && m.Delivered == m.Expected
		if m.Terminal || (m.Status != "delivered" && !pasted) {
			return false
		}
	}
	return len(d.Members) > 0 && !d.Terminal
}

func (r *Reader) gcEndpoint() string {
	return r.cfg.GCBase + "/v0/city/" + url.PathEscape(r.cfg.City) + "/extmsg/inbound"
}

func (r *Reader) handoff(ctx context.Context, key string, msg map[string]any, w waiting) error {
	var d delivery
	reason, err := retryRefusal(ctx, 3, func() (string, error) {
		d = delivery{}
		var out answer
		if err := request(ctx, "POST", r.gcEndpoint(), "", map[string]any{"message": msg}, &out); err != nil {
			// A stopped city answers 404. Keep the row until gc can answer.
			if code, ok := err.(responseCode); ok {
				switch code {
				case 400, 409, 413, 422:
					return fmt.Sprintf("gc %d", code), nil
				}
			}
			return "", err
		}
		d = out.Delivery
		if d.Status == "" && len(out.Message) > 0 {
			// Synchronous gc replies have no delivery object.
			if out.TargetSessionID == "" && out.TargetAgentName == "" && (len(out.TranscriptEntry) == 0 || string(out.TranscriptEntry) == "null") {
				return "gc no_route", nil
			}
			d.Status = "delivered"
		}
		return d.refusal(), nil
	})
	if err != nil {
		return err
	}
	if reason == "" && d.Status == "pending" && d.Receipt != "" && len(d.Members) == 0 {
		// gc is still at work. From here on only the receipt is asked for,
		// also after a restart, and the message is never posted again.
		w.Receipt = d.Receipt
		r.s.Waiting[key] = w
		if err := r.remember(key, pendingPrefix+d.Receipt); err != nil {
			return err
		}
		return r.receipt(ctx, key)
	}
	return r.conclude(key, d, reason)
}

// refusal names an answer that says the message did not get through. After
// "partial" the agent has a part of it, so it is not one to send again.
func (d delivery) refusal() string {
	switch d.Status {
	case "delivered", "held", "partial", "pending":
		return ""
	case "failed", "no_route":
		return "gc " + d.Status
	default:
		return "gc unknown"
	}
}

// receipt looks once at a message that gc had not finished with. A failed
// look leaves it waiting: gc is the only one who knows.
func (r *Reader) receipt(ctx context.Context, key string) error {
	w := r.s.Waiting[key]
	var out answer
	if err := request(ctx, "GET", r.gcEndpoint()+"/receipts/"+url.PathEscape(w.Receipt), "", nil, &out); err != nil {
		return err
	}
	switch out.State {
	case "pending":
		if r.now().Sub(w.Since) < maxWait {
			return nil
		}
		return r.unconfirmed(key, "gc still at work after "+maxWait.String())
	case "unknown":
		// gc started again, or forgot the receipt. The message may be there.
		return r.unconfirmed(key, "gc lost the receipt")
	case "concluded":
		return r.conclude(key, out.Delivery, out.Delivery.refusal())
	}
	return errRemote
}

// conclude records gc's last word on a message.
func (r *Reader) conclude(key string, d delivery, refusal string) error {
	switch {
	case d.Status == "held":
		return r.release(key)
	case d.Status == "partial" || (d.Status == "pending" && !d.whole()):
		return r.unconfirmed(key, "gc "+d.Status)
	case refusal != "":
		r.drop(refusal)
		return r.remember(key, refusal)
	}
	return r.remember(key, "delivered")
}

func (r *Reader) unconfirmed(key, reason string) error {
	r.s.Unconfirmed++
	r.log.Warn("Teams item unconfirmed", "reason", reason)
	return r.remember(key, "unconfirmed")
}

// release forgets a message that gc took and then could not put down, so that
// its rows and its chat are read again. errHeld tells the caller.
func (r *Reader) release(key string) error {
	w, taken := r.s.Waiting[key]
	if !taken {
		return errHeld
	}
	if w.Chat == "" {
		// From an older state file, and no row holds it: it cannot be read again.
		r.drop("gc held")
		return r.remember(key, "gc held")
	}
	for _, row := range w.Rows {
		delete(r.s.Rows, row)
	}
	if w.Modified.Before(r.s.Cursor[w.Chat]) {
		r.s.Cursor[w.Chat] = w.Modified
	}
	if t, ok := r.s.Trail[w.Chat]; ok {
		delete(t.Seen, key)
		if from := w.Modified.Add(-time.Millisecond); from.Before(t.From) && !w.Modified.IsZero() {
			t.From = from
			r.s.Trail[w.Chat] = t
		}
	}
	r.s.Kept[w.Chat] = true
	delete(r.s.Waiting, key)
	r.forget(key)
	if err := r.save(); err != nil {
		return err
	}
	return errHeld
}
