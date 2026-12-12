package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
)

type row struct {
	ID       int64
	Kind     string
	Received int64 `json:"received_at"`
	Payload  struct {
		Value            []json.RawMessage
		ValidationTokens json.RawMessage
	}
}

type notice struct {
	TenantID, SubscriptionID, ClientState string
	LifecycleEvent, ChangeType, Resource  string
	EncryptedContent                      encrypted
}

var (
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9_:.@=-]+$`)
	odataResource = regexp.MustCompile(`^/?chats\('([^']+)'\)/messages\('([^']+)'\)$`)
	pathResource  = regexp.MustCompile(`^/?chats/([^/]+)/messages/([^/]+)$`)
)

func validID(id string) bool { return idPattern.MatchString(id) && id != "." && id != ".." }

func resource(s string) (string, string) {
	m := odataResource.FindStringSubmatch(s)
	if m == nil {
		m = pathResource.FindStringSubmatch(s)
	}
	if m == nil || !validID(m[1]) || !validID(m[2]) {
		return "", ""
	}
	return m[1], m[2]
}

func (r *Reader) inbox(ctx context.Context) ([]row, error) {
	var rows []row
	var after int64
	for {
		var page struct {
			Notifications []row
			Cursor        int64
		}
		if err := r.gateway(ctx, "GET", fmt.Sprintf("inbox?after=%d&limit=200", after), nil, &page); err != nil {
			return nil, err
		}
		if len(page.Notifications) == 0 {
			return rows, nil
		}
		for _, v := range page.Notifications {
			if v.ID <= after {
				return nil, errRemote
			}
			after = v.ID
			rows = append(rows, v)
		}
		if after != page.Cursor {
			return nil, errRemote
		}
	}
}

func (r *Reader) lifecycle(ctx context.Context, n notice) error {
	if n.SubscriptionID == "" || n.SubscriptionID != r.s.Subscription {
		r.drop("obsolete subscription")
		return nil
	}
	switch n.LifecycleEvent {
	case "reauthorizationRequired":
		return r.maintain(ctx, true)
	case "subscriptionRemoved":
		return r.replace(ctx)
	default:
		r.drop("lifecycle")
	}
	return nil
}

func (r *Reader) resolve(ctx context.Context, n notice) (message, error) {
	var m message
	chat, id := resource(n.Resource)
	e := n.EncryptedContent
	if chat == "" || e.EncryptionCertificateID == "" || (n.ChangeType != "created" && n.ChangeType != "updated" && n.ChangeType != "deleted") {
		r.drop("resource")
		return m, nil
	}
	if e.EncryptionCertificateID != digest(r.s.Certificate) {
		// Only Graph supplies content for retired keys. Construct a fresh,
		// constrained resource path from the two ids.
		if err := r.graph(ctx, "GET", "chats/"+url.PathEscape(chat)+"/messages/"+url.PathEscape(id), nil, &m); err != nil {
			return message{}, err
		}
		if m.ID != id || m.ChatID != chat || (m.LastModifiedDateTime.IsZero() && m.ETag == "") {
			return message{}, errRemote
		}
	} else {
		var reason string
		m, reason = e.open(r.key)
		if reason != "" {
			r.drop(reason)
			return message{}, nil
		}
		m.change = n.ChangeType
	}
	if m.ID != id || m.ChatID != chat {
		r.drop("identity")
		return message{}, nil
	}
	return m, nil
}

func (r *Reader) handle(ctx context.Context, v row, batch map[string][]message) error {
	if len(v.Payload.Value) == 0 {
		r.drop("empty collection")
		return nil
	}
	// Decode token shape per collection. A malformed field must never
	// prevent the rest of an inbox page from being read.
	var tokens []string
	if raw := v.Payload.ValidationTokens; len(raw) != 0 && json.Unmarshal(raw, &tokens) != nil {
		for range v.Payload.Value {
			r.drop("validation token")
		}
		return nil
	}
	tenants, err := r.validate(ctx, tokens)
	if err != nil {
		return err
	}
	for _, raw := range v.Payload.Value {
		var n notice
		if json.Unmarshal(raw, &n) != nil || !r.matches(n.ClientState) {
			r.drop("clientState")
			continue
		}
		// Basic lifecycle collections carry clientState without rich data.
		if (v.Kind != "lifecycle" || len(tokens) > 0) && !tenants[n.TenantID] {
			r.drop("validation token")
			continue
		}
		switch v.Kind {
		case "lifecycle":
			if err := r.lifecycle(ctx, n); err != nil {
				return err
			}
		case "notification":
			m, err := r.resolve(ctx, n)
			if err != nil {
				return err
			}
			if m.ID != "" {
				batch[m.ChatID] = append(batch[m.ChatID], m)
			}
		default:
			r.drop("kind")
		}
	}
	return nil
}

func (r *Reader) drain(ctx context.Context) error {
	rows, err := r.inbox(ctx)
	if err != nil {
		return err
	}
	batch := map[string][]message{}
	pending := map[int64]bool{}
	for _, life := range []bool{true, false} {
		for _, v := range rows {
			if (v.Kind == "lifecycle") != life {
				continue
			}
			pending[v.ID] = true
			if r.s.Rows[v.ID] {
				continue
			}
			if err := r.handle(ctx, v, batch); err != nil {
				return err
			}
			if received := time.Unix(v.Received, 0).UTC(); received.After(r.s.LastNotice) {
				r.s.LastNotice = received
			}
		}
	}
	if err := r.reconcile(ctx, batch); err != nil {
		return err
	}
	// A lost ack answer or crash after this save can only repeat the ack.
	r.s.Rows = pending
	if err := r.save(); err != nil {
		return err
	}
	for len(rows) > 0 {
		n := min(500, len(rows))
		ids := make([]int64, n)
		for i, v := range rows[:n] {
			ids[i] = v.ID
		}
		var answer struct{ OK bool }
		if err := r.gateway(ctx, "POST", "inbox/ack", map[string][]int64{"ids": ids}, &answer); err != nil || !answer.OK {
			return errRemote
		}
		r.s.LastAck = r.now()
		for _, id := range ids {
			delete(r.s.Rows, id)
		}
		rows = rows[n:]
		if err := r.save(); err != nil {
			return err
		}
	}
	return nil
}

// Coalesce notice-driven reads, and discover quiet chats on an outage or
// one scheduled reconciliation per day. A failed scan keeps its gap marker.
func (r *Reader) reconcile(ctx context.Context, batch map[string][]message) error {
	s := &r.s
	daily := r.now().Sub(s.LastDaily) >= 24*time.Hour
	scan := s.Gap || daily
	if scan {
		s.Gap = true
		if daily {
			s.LastDaily = r.now()
		}
		if err := r.save(); err != nil {
			return err
		}
		if err := pages(ctx, r, "me/chats", func(c struct{ ID string }) error {
			if validID(c.ID) {
				if _, ok := batch[c.ID]; !ok {
					batch[c.ID] = nil
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for chat, live := range batch {
		if err := r.catchUp(ctx, chat, live); err != nil {
			return err
		}
	}
	s.Gap = false
	return nil
}

func (r *Reader) catchUp(ctx context.Context, chat string, live []message) error {
	cursor := r.s.Cursor[chat]
	if cursor.IsZero() {
		cursor = r.s.Started
	}
	filter := "lastModifiedDateTime gt " + cursor.Add(-time.Millisecond).UTC().Format(time.RFC3339Nano)
	query := url.Values{"$filter": {filter}, "$orderby": {"lastModifiedDateTime desc"}, "$top": {strconv.Itoa(50)}}
	path := "chats/" + url.PathEscape(chat) + "/messages?" + query.Encode()
	all := live
	err := pages(ctx, r, path, func(m message) error {
		if m.ChatID != chat || !validID(m.ID) {
			return errRemote
		}
		all = append(all, m)
		return nil
	})
	if err != nil {
		return err
	}
	// The API orders newest first. Stable sorting prefers an equally recent
	// sealed change (which names its change type) over the list snapshot.
	slices.SortStableFunc(all, func(a, b message) int { return a.LastModifiedDateTime.Compare(b.LastModifiedDateTime) })
	for _, m := range all {
		if err := r.deliver(ctx, m); err != nil {
			return err
		}
		if m.LastModifiedDateTime.After(cursor) {
			cursor = m.LastModifiedDateTime
		}
	}
	r.s.Cursor[chat] = cursor
	return r.save()
}
