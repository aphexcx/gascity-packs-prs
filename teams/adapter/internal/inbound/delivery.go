package inbound

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
)

type delivery struct {
	Status  string
	Receipt string `json:"receipt_id"`
}
type answer struct {
	Delivery                         delivery
	Message                          json.RawMessage
	TargetSessionID, TargetAgentName string
	TranscriptEntry                  json.RawMessage
}

func (r *Reader) gcEndpoint() string {
	return r.cfg.GCBase + "/v0/city/" + url.PathEscape(r.cfg.City) + "/extmsg/inbound"
}

func (r *Reader) handoff(ctx context.Context, key string, msg map[string]any) error {
	var out answer
	if err := request(ctx, "POST", r.gcEndpoint(), "", map[string]any{"message": msg}, &out); err != nil {
		return err
	}
	d := out.Delivery
	if d.Status == "" && len(out.Message) > 0 && (out.TargetSessionID != "" || out.TargetAgentName != "" || len(out.TranscriptEntry) > 0 && string(out.TranscriptEntry) != "null") {
		return r.remember(key, "delivered")
	}
	if d.Status == "pending" && d.Receipt != "" {
		if err := r.remember(key, "pending/"+d.Receipt); err != nil {
			return err
		}
		return r.receipt(ctx, key, d.Receipt)
	}
	if d.Status == "held" || d.Status == "delivered" {
		return r.remember(key, d.Status)
	}
	return errRemote
}

// A disconnect after gc accepted a POST must resume its receipt, including
// after a restart. Retrying the POST could enqueue the same turn twice.
func (r *Reader) receipt(ctx context.Context, key, id string) error {
	endpoint := r.gcEndpoint() + "/receipts/" + url.PathEscape(id)
	for range 15 {
		var res answer
		if err := request(ctx, "GET", endpoint, "", nil, &res); err != nil {
			return err
		}
		switch res.Delivery.Status {
		case "held", "delivered":
			return r.remember(key, res.Delivery.Status)
		case "", "pending":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		default:
			return errRemote
		}
	}
	return errRemote
}
