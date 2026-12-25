// Package keyholder asks the box's key holder for Microsoft Graph access
// tokens over its Unix socket. The key holder owns the sign-in and its refresh
// token; the adapter only ever sees short-lived access tokens.
//
//	POST /v1/token {"scopes": [...]} -> 200 {"access_token": "...", "expires_at": <ms since the epoch>}
//	                                 -> 4xx/5xx {"error": "<code>", "detail": "..."}
//	GET  /v1/info                    -> 200 {"signed_in": bool, "client_id": "...", "tenant": "...",
//	                                         "subject": {"id": "...", "user_principal_name": "..."} | null,
//	                                         "lapsed": {"at": "...", "error": "..."} | null}
//
// The box's Microsoft key holder refuses with HTTP 4xx and a code
// (not_signed_in 409, sign_in_lapsed 401, scope_not_granted 403,
// scope_not_allowed 403, token_refused 400), all permanent until something
// changes outside the adapter, and answers an outage it retries itself with
// endpoint_unavailable 502. client_id and tenant name the app registration
// the sign-in goes through, which is the key holder's configuration, never
// this pack's. A subject given as a plain string (gchat's key holder) is read
// too.
package keyholder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// GraphScopes are the delegated Microsoft Graph permissions the adapter asks
// for. offline_access is not among them: it belongs to the sign-in, which the
// key holder owns.
var GraphScopes = []string{
	"https://graph.microsoft.com/Chat.Read",
	"https://graph.microsoft.com/ChatMessage.Send",
	"https://graph.microsoft.com/User.Read",
}

const replyLimit = 64 << 10

// Token is one access token and the moment it stops working.
type Token struct {
	AccessToken string
	ExpiresAt   time.Time
}

// Info is the key holder's account of the sign-in it serves. Every field is
// optional: before the first sign-in there is no subject.
type Info struct {
	SignedIn    *bool
	ClientID    string
	Tenant      string
	Subject     string // the signed-in account's principal name, else its id
	SubjectID   string
	LapsedAt    string
	LapsedError string
}

// Refusal is the key holder's own "no" to a token request. Its detail is never
// kept: it may quote Microsoft's answer, which belongs in the key holder's log.
type Refusal struct {
	Status int
	Code   string
}

func (r *Refusal) Error() string {
	if r.Code == "" {
		return fmt.Sprintf("key holder refused: HTTP %d", r.Status)
	}
	return fmt.Sprintf("key holder refused: %s (HTTP %d)", r.Code, r.Status)
}

// Permanent reports a refusal no retry fixes until something changes outside
// the adapter (a new sign-in, a consent, the key holder's configuration). The
// box's key holder answers its refusals with HTTP 400 and a code, and an
// outage it cannot fix by itself (endpoint_unavailable) with HTTP 502. A 4xx
// without a code, and 408 and 429, are not refusals of the sign-in.
func (r *Refusal) Permanent() bool {
	return r.Status >= 400 && r.Status < 500 && r.Status != http.StatusRequestTimeout &&
		r.Status != http.StatusTooManyRequests && r.Code != ""
}

// Permanent reports whether err is a permanent refusal by the key holder.
func Permanent(err error) bool {
	var r *Refusal
	return errors.As(err, &r) && r.Permanent()
}

// Client talks to one key holder socket.
type Client struct {
	socket string
	http   *http.Client
}

// New returns a client for the key holder at socket.
func New(socket string) (*Client, error) {
	if strings.TrimSpace(socket) == "" {
		return nil, errors.New("TEAMS_KEYHOLDER_SOCKET is empty: name the key holder's socket in the secrets file")
	}
	c := &Client{socket: socket}
	c.http = &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

// Socket is the path the client dials.
func (c *Client) Socket() string { return c.socket }

func (c *Client) unreachable(err error) error {
	if _, statErr := os.Stat(c.socket); errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("no key holder socket at %s (TEAMS_KEYHOLDER_SOCKET): it does not exist", c.socket)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("key holder at %s did not answer: %w", c.socket, err)
	}
	return fmt.Errorf("key holder at %s is not answering", c.socket)
}

// Token asks the key holder for an access token covering scopes.
func (c *Client) Token(ctx context.Context, scopes []string) (Token, error) {
	body, err := json.Marshal(map[string]any{"scopes": scopes})
	if err != nil {
		return Token{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://keyholder/v1/token", strings.NewReader(string(body)))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return Token{}, c.unreachable(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, replyLimit))
	if err != nil {
		return Token{}, c.unreachable(err)
	}
	var reply struct {
		AccessToken string `json:"access_token"`
		ExpiresAt   int64  `json:"expires_at"`
		Error       string `json:"error"`
	}
	decodeErr := json.Unmarshal(raw, &reply)
	if res.StatusCode != http.StatusOK {
		code := reply.Error
		if decodeErr != nil {
			code = ""
		}
		return Token{}, &Refusal{Status: res.StatusCode, Code: code}
	}
	if decodeErr != nil || reply.AccessToken == "" || reply.ExpiresAt <= 0 {
		return Token{}, fmt.Errorf("key holder at %s sent a malformed token reply", c.socket)
	}
	return Token{AccessToken: reply.AccessToken, ExpiresAt: time.UnixMilli(reply.ExpiresAt)}, nil
}

// Info asks the key holder which sign-in it serves.
func (c *Client) Info(ctx context.Context) (Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://keyholder/v1/info", nil)
	if err != nil {
		return Info{}, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return Info{}, c.unreachable(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Info{}, fmt.Errorf("key holder info: HTTP %d", res.StatusCode)
	}
	var reply struct {
		SignedIn *bool           `json:"signed_in"`
		ClientID string          `json:"client_id"`
		Tenant   string          `json:"tenant"`
		Subject  json.RawMessage `json:"subject"`
		Lapsed   *struct {
			At    string `json:"at"`
			Error string `json:"error"`
		} `json:"lapsed"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, replyLimit)).Decode(&reply); err != nil {
		return Info{}, errors.New("key holder info: malformed reply")
	}
	info := Info{SignedIn: reply.SignedIn, ClientID: reply.ClientID, Tenant: reply.Tenant}
	if reply.Lapsed != nil {
		info.LapsedAt, info.LapsedError = reply.Lapsed.At, reply.Lapsed.Error
	}
	var name string
	var account struct {
		ID                string `json:"id"`
		UserPrincipalName string `json:"user_principal_name"`
	}
	switch {
	case len(reply.Subject) == 0 || string(reply.Subject) == "null":
	case json.Unmarshal(reply.Subject, &name) == nil:
		info.Subject = name
	case json.Unmarshal(reply.Subject, &account) == nil:
		info.Subject, info.SubjectID = account.UserPrincipalName, account.ID
		if info.Subject == "" {
			info.Subject = account.ID
		}
	default:
		return Info{}, errors.New("key holder info: malformed subject")
	}
	return info, nil
}

// Explain puts a key holder code in plain words for a person reading a
// notice or the output of gc teams auth --check.
func Explain(code string) string {
	switch code {
	case "not_signed_in":
		return "no account is signed in to Teams on this box yet; the operator signs it in through the box's key holder"
	case "sign_in_lapsed":
		return "Microsoft refused the saved sign-in: it lapsed, was revoked, or its consent was removed; sign the account in again through the box's key holder"
	case "scope_not_granted":
		return "Microsoft did not grant a permission this pack asks for (Chat.Read, ChatMessage.Send, User.Read): the consent is missing; sign in again and consent to them"
	case "scope_not_allowed":
		return "this box's key holder does not hand out a permission that the pack asks for; whoever runs the box adds it to the box's own list first"
	case "scope_exceeds_setting":
		return "the account's consent is wider than the box's own list of permissions; whoever runs the box makes the two agree"
	case "token_refused":
		return "Microsoft refused the app's request; the key holder's log has Microsoft's code; check the app registration the key holder signs in through"
	case "endpoint_unavailable":
		return "the key holder could not reach Microsoft; the adapter tries again"
	case "":
		return "the key holder gave no reason"
	default:
		return "the key holder's own log says why"
	}
}
