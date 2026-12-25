package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func lines(text string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
}

func messages(base, chat string) string {
	return base + "/v1.0/chats/" + url.PathEscape(chat) + "/messages"
}

// PostResult distinguishes an explicit rejection from an uncertain outcome.
// Do not propagate transport errors, response dumps or innerError details.
type PostResult struct {
	ID            string
	Status        int
	Code, Message string
	RetryAfter    time.Duration
}

// RetryAfter reads the header of that name, in seconds or as a date.
func RetryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return time.Until(until)
	}
	return 0
}

func Post(ctx context.Context, base, token, chat, text string) PostResult {
	content := strings.ReplaceAll(html.EscapeString(lines(text)), "\n", "<br>")
	result := post(ctx, messages(base, chat), token, map[string]any{"body": map[string]string{"contentType": "html", "content": content}})
	if result.Status != http.StatusCreated {
		result.ID = ""
	}
	return result
}

// post makes one request. The HTTP client never repeats a POST that may have
// reached Microsoft, and never follows a redirect.
func post(ctx context.Context, address, token string, payload any) PostResult {
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return PostResult{}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return PostResult{}
	}
	defer res.Body.Close()
	result := PostResult{Status: res.StatusCode, RetryAfter: RetryAfter(res.Header.Get("Retry-After"))}
	var reply struct {
		ID    string
		Error struct{ Code, Message string }
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply) == nil {
		if res.StatusCode/100 == 2 {
			result.ID = reply.ID
		} else if res.StatusCode >= 400 && res.StatusCode < 500 {
			result.Code, result.Message = reply.Error.Code, reply.Error.Message
		}
	}
	return result
}

type chatMessage struct {
	ID              string
	CreatedDateTime time.Time
	From            struct{ User struct{ ID string } }
	Body            struct{ ContentType, Content string }
}

var breaks = regexp.MustCompile(`(?i)<br\s*/?>`)

func (m chatMessage) text() string {
	s := m.Body.Content
	if strings.EqualFold(m.Body.ContentType, "html") {
		// Graph can wrap the posted fragment in a paragraph or vary its
		// break spelling. Decode entities last so literal tags stay literal.
		if strings.HasPrefix(s, "<p>") && strings.HasSuffix(s, "</p>") {
			s = s[3 : len(s)-4]
		}
		s = html.UnescapeString(breaks.ReplaceAllString(s, "\n"))
	}
	return lines(s)
}

var errRead = errors.New("could not verify delivery in the chat; retry with the same key")

// Boundary describes the newest creation time Graph returned before a POST.
// Several messages can share it. A zero time with no IDs means an empty chat.
type Boundary struct {
	Created time.Time
	IDs     map[string]bool
}

func Snapshot(ctx context.Context, base, token, chat string) (*Boundary, error) {
	b := &Boundary{IDs: make(map[string]bool)}
	_, err := scanChat(ctx, base, token, chat, func(m chatMessage) (string, bool, error) {
		if b.Created.IsZero() {
			b.Created = m.CreatedDateTime
		}
		if m.CreatedDateTime.Before(b.Created) {
			return "", true, nil
		}
		b.IDs[m.ID] = true
		return "", false, nil
	})
	return b, err
}

// Find requires two complete negative reads spaced at least a second apart
// before permitting a resend. A just-created message may not be visible yet.
func Find(ctx context.Context, base, token, chat, account, text string, before *Boundary, taken func(string) bool) (string, error) {
	match := func(m chatMessage) (string, bool, error) {
		if m.CreatedDateTime.Before(before.Created) {
			return "", true, nil
		}
		if before.IDs[m.ID] || m.From.User.ID != account || taken(m.ID) {
			return "", false, nil
		}
		if m.Body.Content == "" {
			return "", true, errRead
		}
		if m.text() == lines(text) {
			return m.ID, true, nil
		}
		return "", false, nil
	}
	id, err := scanChat(ctx, base, token, chat, match)
	if err != nil || id != "" {
		return id, err
	}
	select {
	case <-ctx.Done():
		return "", errRead
	case <-time.After(time.Second):
		return scanChat(ctx, base, token, chat, match)
	}
}

// A nextLink can supply a fresh query, never a different token recipient.
func scanChat(ctx context.Context, base, token, chat string, visit func(chatMessage) (string, bool, error)) (string, error) {
	endpoint := messages(base, chat)
	next := endpoint + "?$top=50&$orderby=createdDateTime%20desc"
	for page := 0; page < 100; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return "", errRead
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			return "", errRead
		}
		if res.StatusCode == http.StatusTooManyRequests {
			res.Body.Close()
			select {
			case <-ctx.Done():
				return "", errRead
			case <-time.After(max(time.Second, RetryAfter(res.Header.Get("Retry-After")))):
				continue
			}
		}
		var batch struct {
			Value []chatMessage
			Next  string `json:"@odata.nextLink"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&batch)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || batch.Value == nil {
			return "", errRead
		}
		for _, m := range batch.Value {
			if m.CreatedDateTime.IsZero() || m.ID == "" {
				return "", errRead
			}
			if id, done, err := visit(m); done || err != nil {
				return id, err
			}
		}
		if batch.Next == "" {
			return "", nil
		}
		path, query, ok := strings.Cut(batch.Next, "?")
		if !ok || path != endpoint || batch.Next == next {
			return "", errRead
		}
		next = endpoint + "?" + query
		select {
		case <-ctx.Done():
			return "", errRead
		case <-time.After(time.Second):
		}
	}
	return "", errRead
}
