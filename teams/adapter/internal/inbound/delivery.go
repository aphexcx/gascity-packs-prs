package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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
	return r.submit(ctx, key, "POST", r.gcEndpoint(), map[string]any{"message": msg}, 3)
}

// Once gc returns a receipt, retry only the GET, including after restart.
func (r *Reader) receipt(ctx context.Context, key, id string) error {
	endpoint := r.gcEndpoint() + "/receipts/" + url.PathEscape(id)
	return r.submit(ctx, key, "GET", endpoint, nil, 5)
}

func (r *Reader) submit(ctx context.Context, key, method, endpoint string, body any, attempts int) error {
	reason, err := retryRefusal(ctx, attempts, func() (string, error) {
		var out answer
		if err := request(ctx, method, endpoint, "", body, &out); err != nil {
			// Only the POST can reject the message body or report a duplicate.
			// A stopped city answers 404 on both endpoints. Keep the row and
			// any pending receipt until gc can answer again.
			if code, ok := err.(responseCode); ok && method == "POST" {
				switch code {
				case 400, 409, 413, 422:
					return fmt.Sprintf("gc %d", code), nil
				}
			}
			return "", err
		}
		d := out.Delivery
		if method == "POST" && d.Status == "" && len(out.Message) > 0 {
			// Synchronous gc replies have no delivery object.
			if out.TargetSessionID == "" && out.TargetAgentName == "" && (len(out.TranscriptEntry) == 0 || string(out.TranscriptEntry) == "null") {
				return "gc no_route", nil
			}
			return "", r.remember(key, "delivered")
		}
		switch d.Status {
		case "held", "delivered":
			return "", r.remember(key, d.Status)
		case "pending":
			if method == "POST" && d.Receipt != "" {
				if err := r.remember(key, "pending/"+d.Receipt); err != nil {
					return "", err
				}
				return "", r.receipt(ctx, key, d.Receipt)
			}
			return "gc pending", nil
		case "failed", "no_route":
			return "gc " + d.Status, nil
		default:
			return "gc unknown", nil
		}
	})
	if err != nil || reason == "" {
		return err
	}
	r.drop(reason)
	return r.remember(key, reason)
}
