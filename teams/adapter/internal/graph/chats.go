package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Person is someone to put in a chat, named the way Microsoft asks: a person
// of the account's own company by sign-in name, a person of another company
// by user id together with that company's id. Graph takes no mail address for
// the second.
type Person struct {
	SignInName string `json:"sign_in_name,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	CompanyID  string `json:"company_id,omitempty"`
}

func (p Person) user() string {
	if p.SignInName != "" {
		return url.PathEscape(p.SignInName)
	}
	return p.UserID
}

// member is Graph's aadUserConversationMember. Microsoft gives everyone but
// an in-tenant guest the owner role, a person of another company included.
func (p Person) member(bind string) map[string]any {
	m := map[string]any{"@odata.type": "#microsoft.graph.aadUserConversationMember",
		"roles": []string{"owner"}, "user@odata.bind": bind}
	if p.CompanyID != "" {
		m["tenantId"] = p.CompanyID
	}
	return m
}

// StartChat makes one POST /chats. Every member is named, the account that
// asks among them. A one-to-one chat that already exists comes back as it is;
// a group is a new one on every request.
func StartChat(ctx context.Context, base, token, account string, people []Person, group bool, name string) PostResult {
	members := make([]any, 0, len(people)+1)
	for _, p := range append([]Person{{UserID: account}}, people...) {
		// Inside the quotes a quote is written twice.
		user := strings.ReplaceAll(p.user(), "%27", "%27%27")
		members = append(members, p.member(base+"/v1.0/users('"+user+"')"))
	}
	payload := map[string]any{"chatType": "oneOnOne", "members": members}
	if group {
		payload["chatType"] = "group"
		if name != "" {
			payload["topic"] = name
		}
	}
	return post(ctx, base+"/v1.0/chats", token, payload)
}

func members(base, chat string) string {
	return base + "/v1.0/chats/" + url.PathEscape(chat) + "/members"
}

// AddMember makes one POST /chats/{id}/members and shares no earlier history.
// Microsoft answers 201 without a body.
func AddMember(ctx context.Context, base, token, chat string, p Person) PostResult {
	return post(ctx, members(base, chat), token, p.member(base+"/v1.0/users/"+p.user()))
}

// Member is one person of a chat as Graph lists them. Ids can be absent: a
// chat may hold people Microsoft Entra does not know.
type Member struct {
	UserID      string   `json:"userId"`
	CompanyID   string   `json:"tenantId"`
	Mail        string   `json:"email"`
	DisplayName string   `json:"displayName"`
	Roles       []string `json:"roles"`
}

// Members reads the whole list or fails: a list cut short would hide someone.
func Members(ctx context.Context, base, token, chat string) ([]Member, error) {
	endpoint := members(base, chat)
	all := []Member{}
	next := endpoint
	for range 100 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, errors.New("the chat's address is not usable")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			return nil, errors.New("Microsoft Graph did not answer")
		}
		var page struct {
			Value []Member
			Next  string `json:"@odata.nextLink"`
			Error struct{ Code, Message string }
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&page)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, errors.New(strings.TrimSpace(fmt.Sprintf("Graph HTTP %d %s %s", res.StatusCode, page.Error.Code, page.Error.Message)))
		}
		if err != nil || page.Value == nil {
			return nil, errors.New("Microsoft Graph sent an incomplete list of members")
		}
		all = append(all, page.Value...)
		if page.Next == "" {
			return all, nil
		}
		// A nextLink can supply a fresh query, never a different token recipient.
		address, query, _ := strings.Cut(page.Next, "?")
		if address != endpoint || page.Next == next {
			break
		}
		next = endpoint + "?" + query
	}
	return nil, errors.New("Microsoft Graph sent an incomplete list of members")
}
