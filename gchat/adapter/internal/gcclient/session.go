package gcclient

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"gchat-adapter/internal/wire"
)

const (
	// A log is read back to one message's arrival, so a normal read is one
	// page. The bounds only stop a log that never ends.
	sessionLogPages = 16
	sessionLogBytes = 64 << 20
)

// SessionLog reads a session's own log as its provider wrote it, oldest entry
// first, back to the given time. gc's default format leaves out what a session
// took in mid-turn, so this asks for the raw one. gc answers an empty raw log
// both for a session that has written nothing and for one whose log it cannot
// find. The first is silent, the second says nothing: a session that runs has
// written, so its empty log is an error.
func (c *Client) SessionLog(ctx context.Context, session string, since time.Time) ([]json.RawMessage, error) {
	var log []json.RawMessage
	budget, before := int64(sessionLogBytes), ""
	for range sessionLogPages {
		q := url.Values{"format": {"raw"}, "tail": {"1"}}
		if before != "" {
			q.Set("before", before)
		}
		var page struct {
			Format     string            `json:"format"`
			Messages   []json.RawMessage `json:"messages"`
			Pagination struct {
				Older  bool   `json:"has_older_messages"`
				Before string `json:"truncated_before_message"`
			} `json:"pagination"`
		}
		n, err := c.read(ctx, "session/"+url.PathEscape(session)+"/transcript?"+q.Encode(), budget, &page)
		if err != nil {
			return nil, err
		}
		if page.Format != "raw" {
			return nil, errors.New("gc GET session transcript: no raw log")
		}
		if before == "" && len(page.Messages) == 0 {
			var state struct {
				Running bool `json:"running"`
			}
			if _, err := c.read(ctx, "session/"+url.PathEscape(session), 1<<20, &state); err != nil {
				return nil, err
			}
			if state.Running {
				return nil, errors.New("gc GET session transcript: a running session without a log")
			}
		}
		budget -= n
		log = append(page.Messages, log...)
		if !page.Pagination.Older || startsBefore(page.Messages, since) {
			return log, nil
		}
		if page.Pagination.Before == "" || page.Pagination.Before == before {
			return nil, errors.New("gc GET session transcript: no cursor to the older entries")
		}
		before = page.Pagination.Before
	}
	return nil, errors.New("gc GET session transcript: the log is too long")
}

func startsBefore(entries []json.RawMessage, since time.Time) bool {
	for _, raw := range entries {
		var e struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(raw, &e) == nil && !e.Timestamp.IsZero() {
			return e.Timestamp.Before(since)
		}
	}
	return false
}

// Seats names the agents or sessions bound to a conversation. gc finds a
// session's log by any of these names. An agent's or a session's name comes
// before its ID, because a new session of the same name takes the messages.
func (c *Client) Seats(ctx context.Context, conv wire.Conversation) ([]string, error) {
	bound, err := c.bindings(ctx, conv)
	var seats []string
	for _, b := range bound {
		if seat := cmp.Or(b.AgentName, b.SessionName, b.SessionID); seat != "" {
			seats = append(seats, seat)
		}
	}
	return seats, err
}

// Seat names the agent or session bound to a conversation, or "" for none. A
// binding that holds only a session's ID names nobody a mail can go to.
func (c *Client) Seat(ctx context.Context, conv wire.Conversation) (string, error) {
	bound, err := c.bindings(ctx, conv)
	if err != nil || len(bound) == 0 {
		return "", err
	}
	return cmp.Or(bound[0].AgentName, bound[0].SessionName), nil
}

type binding struct{ AgentName, SessionID, SessionName, Status string }

// bindings lists a conversation's active bindings.
func (c *Client) bindings(ctx context.Context, conv wire.Conversation) ([]binding, error) {
	q := url.Values{"scope_id": {conv.ScopeID}, "provider": {conv.Provider}, "account_id": {conv.AccountID}, "kind": {conv.Kind}, "conversation_id": {conv.ConversationID}}
	var list struct {
		Items []binding `json:"items"`
	}
	if _, err := c.read(ctx, "extmsg/bindings?"+q.Encode(), 1<<20, &list); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list.Items, func(b binding) bool { return b.Status != "active" }), nil
}

// read GETs a path of the city and decodes an answer of at most limit bytes.
// Its errors name the status, and whether the city runs, never the answer's text.
func (c *Client) read(ctx context.Context, path string, limit int64, result any) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v0/city/"+url.PathEscape(c.city)+"/"+path, nil)
	if err != nil {
		return 0, errors.New("gc GET: create request")
	}
	req.Header.Set(wire.RequestHeader, "gc-gchat-adapter")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("gc GET: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		answer := &HTTPError{StatusCode: resp.StatusCode}
		var problem Problem
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(body, &problem) == nil && problem.Code == "city-not-found" {
			answer.Problem = &Problem{Code: problem.Code}
		}
		return 0, answer
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, fmt.Errorf("gc GET: read response: %w", err)
	}
	if int64(len(data)) > limit {
		return 0, errors.New("gc GET: the answer is too long")
	}
	if json.Unmarshal(data, result) != nil {
		return 0, errors.New("gc GET: decode response")
	}
	return int64(len(data)), nil
}
