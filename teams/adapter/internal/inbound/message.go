package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
)

type identity struct{ ID, DisplayName, TenantID, UserIdentityType string }
type member struct {
	UserID, TenantID, Email string
	Roles                   []string
}
type message struct {
	ID, ChatID, MessageType, ETag       string
	CreatedDateTime                     time.Time
	LastModifiedDateTime                time.Time
	LastEditedDateTime, DeletedDateTime string
	From                                struct{ User, Application *identity }
	Body                                struct{ Content, ContentType string }
	Attachments                         []struct{ Name, ContentType string }
	Reactions                           []struct{ ReactionType string }
	EventDetail                         json.RawMessage // only a chat's own event has it
	change                              string
	row                                 int64 // at the ingress; 0 for one from the chat's history
	told                                bool  // Microsoft's notice says that it is new
}

// event says that this is an event of the chat, such as a new member or a new
// name, and nothing that somebody wrote. Its type alone does not say it:
// Microsoft gives "unknownFutureValue" to a request that does not ask for the
// real name, and may give that to a new kind of message too.
func (m message) event() bool {
	detail := string(m.EventDetail)
	return m.MessageType == "systemEventMessage" || m.MessageType == "chatEvent" || (detail != "" && detail != "null")
}

func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if c == '\u2028' || c == '\u2029' {
			return '\n'
		}
		if unicode.Is(unicode.Cf, c) && c != '\u200d' || c == '\u00ad' {
			return -1
		}
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			return -1
		}
		return c
	}, s))
}
func field(s string) string {
	return strings.Join(strings.FieldsFunc(clean(s), func(c rune) bool {
		return unicode.IsSpace(c) || strings.ContainsRune("[]<>|", c)
	}), " ")
}

func (r *Reader) speaker(ctx context.Context, m message) (identity, string, string, bool) {
	who := m.From.User
	bot := m.From.Application != nil
	if bot {
		who = m.From.Application
	}
	if who == nil {
		who = &identity{}
	}
	u := *who
	class := "external"
	address := ""
	if !bot && u.ID != "" && !strings.EqualFold(u.UserIdentityType, "anonymousGuest") {
		var found *member
		own := "" // the account's company. The key holder's can be another one: it is the app's
		err := pages(ctx, r, "chats/"+url.PathEscape(m.ChatID)+"/members", func(v member) error {
			if v.UserID == r.me {
				own = v.TenantID
			}
			if v.UserID == u.ID && (u.TenantID == "" || strings.EqualFold(u.TenantID, v.TenantID)) {
				if found != nil {
					return errRemote
				}
				found = &v
			}
			return nil
		})
		if err == nil && found != nil && found.TenantID != "" {
			u.TenantID = found.TenantID
			address = found.Email
			guest := found.Roles == nil
			for _, role := range found.Roles {
				if strings.EqualFold(role, "guest") {
					guest = true
				}
			}
			switch {
			case r.owner(u.TenantID, u.ID):
				class = "owner"
			case own != "" && strings.EqualFold(u.TenantID, own) && !guest:
				class = "organization"
			}
		}
	}
	if address == "" {
		address = "teams:" + u.TenantID + "/" + u.ID
	}
	if u.DisplayName == "" {
		u.DisplayName = "unknown"
	}
	if u.ID == "" {
		u.ID = "unknown"
	}
	return u, strings.ReplaceAll(field(address), " ", ""), class, bot
}

func plain(body string) string {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "head":
				return
			case "br":
				b.WriteByte('\n')
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "a":
				for _, attr := range n.Attr {
					if attr.Key == "href" && attr.Val != "" {
						b.WriteString(": " + attr.Val)
					}
				}
			case "p", "div", "li", "tr":
				b.WriteByte('\n')
			}
		}
	}
	visit(doc)
	return strings.TrimSpace(b.String())
}

func (m message) text() string {
	if m.change == "deleted" || m.DeletedDateTime != "" {
		return "deleted"
	}
	body := m.Body.Content
	if strings.EqualFold(m.Body.ContentType, "html") {
		body = plain(body)
	}
	if m.change == "updated" || m.LastEditedDateTime != "" {
		body = "edited: " + body
	}
	for _, a := range m.Attachments {
		body += "\nattachment: " + field(a.Name+" "+a.ContentType)
	}
	for _, v := range m.Reactions {
		body += "\nreaction: " + field(v.ReactionType)
	}
	lines := strings.Split(clean(body), "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "[from:") {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

func (m message) version() string {
	if !m.LastModifiedDateTime.IsZero() {
		return m.LastModifiedDateTime.UTC().Format(time.RFC3339Nano)
	}
	return m.ETag
}

func (m message) deliveryKey() string {
	return digest([]byte("teams:" + m.ChatID + "/" + m.ID + "\x00" + m.version()))
}

func (r *Reader) deliver(ctx context.Context, m message) error {
	if !validID(m.ID) || !validID(m.ChatID) {
		r.drop("message id")
		return nil
	}
	version := m.version()
	if version == "" {
		r.drop("version")
		return nil
	}
	item := "teams:" + m.ChatID + "/" + m.ID
	key := m.deliveryKey()
	if w, ok := r.s.Waiting[key]; ok {
		// This cycle has asked for the receipt already. A row that holds the
		// message again waits with the first one. An older state file did not
		// name the chat.
		w.Chat, w.Modified = m.ChatID, m.LastModifiedDateTime
		if m.row != 0 && !slices.Contains(w.Rows, m.row) {
			w.Rows = append(w.Rows, m.row)
		}
		r.s.Waiting[key] = w
		return nil
	}
	if r.known(m.ChatID, key) {
		return nil
	}
	if m.event() {
		r.drop("system event")
		return r.remember(key, "system event")
	}
	if m.From.User != nil && m.From.User.ID == r.me {
		r.drop("self")
		return r.remember(key, "self")
	}
	who, address, class, bot := r.speaker(ctx, m)
	name := field(who.DisplayName)
	frame := fmt.Sprintf("[from: %s <%s> | %s | item %s]", name, address, class, item)
	msg := map[string]any{
		"conversation":        map[string]string{"scope_id": r.cfg.City, "provider": "teams", "account_id": r.me, "conversation_id": m.ChatID, "kind": "room"},
		"actor":               map[string]any{"id": who.ID, "display_name": name, "is_bot": bot},
		"provider_message_id": item + "#" + version, "dedup_key": "teams-" + key,
		"text": frame + "\n" + m.text(), "received_at": r.now().UTC(),
	}
	w := waiting{Since: r.now(), Chat: m.ChatID, Modified: m.LastModifiedDateTime}
	if m.row != 0 {
		w.Rows = []int64{m.row}
	}
	return r.handoff(ctx, key, msg, w)
}
