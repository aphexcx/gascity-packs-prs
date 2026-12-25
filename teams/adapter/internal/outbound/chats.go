package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"teams-adapter/internal/graph"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/token"
)

type Person = graph.Person

// Chats lists a chat's members, starts chats and adds people. It works beside
// the send queue, not in it. Each verb asks the key holder for its own
// permission when it runs and never touches the standing token, so a refusal
// is the answer to one command and changes nothing else.
type Chats struct {
	holder  token.Minter
	sender  *Sender
	dir     string
	service context.Context
	turn    chan struct{} // one start or add at a time, so a key has one writer
}

func NewChats(ctx context.Context, holder token.Minter, sender *Sender, stateFile string) *Chats {
	return &Chats{holder: holder, sender: sender, dir: stateFile + ".chats", service: ctx, turn: make(chan struct{}, 1)}
}

// ChatResult answers a start or an add. Without Done the reason says whether
// nothing happened or nobody knows.
type ChatResult struct {
	Done   bool   `json:"done"`
	ChatID string `json:"chat_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ChatMember says beside Microsoft's own fields whether the person is of the
// account's company.
type ChatMember struct {
	UserID    string `json:"user_id"`
	CompanyID string `json:"company_id"`
	Company   string `json:"company"`
	Mail      string `json:"mail"`
	Name      string `json:"name"`
}

type MemberList struct {
	Members []ChatMember `json:"members,omitempty"`
	Reason  string       `json:"reason,omitempty"`
}

const (
	prepareBudget = 10 * time.Second // the turn, the token and the account
	askBudget     = 15 * time.Second // one request; both fit the command's 30 seconds
)

// permit asks the key holder for one permission. The error is for people.
func (c *Chats) permit(ctx context.Context, permission string) (string, error) {
	tok, err := c.holder.Token(ctx, []string{"https://graph.microsoft.com/" + permission})
	if err == nil {
		return tok.AccessToken, nil
	}
	var refusal *keyholder.Refusal
	if !errors.As(err, &refusal) {
		return "", fmt.Errorf("no token for %s: %w", permission, err)
	}
	why := keyholder.Explain(refusal.Code)
	switch refusal.Code {
	// These two read otherwise for the service's own token, which needs other
	// permissions and is asked for again without a person.
	case "scope_not_granted":
		why = "the account's consent does not include this permission; the company's admin approves it once the box's own list carries it"
	case "endpoint_unavailable":
		why = "the key holder could not reach Microsoft; run the command again later"
	}
	return "", fmt.Errorf("no token for %s: %w: %s", permission, refusal, why)
}

// Members needs Chat.Read alone.
func (c *Chats) Members(caller context.Context, chat string) MemberList {
	if !validChat(chat) {
		return MemberList{Reason: "a valid chat id is required"}
	}
	ctx, cancel := context.WithTimeout(caller, prepareBudget+askBudget)
	defer cancel()
	tok, err := c.permit(ctx, "Chat.Read")
	if err != nil {
		return MemberList{Reason: err.Error()}
	}
	found, err := graph.Members(ctx, c.sender.base, tok, chat)
	if err != nil {
		return MemberList{Reason: err.Error()}
	}
	// Microsoft names the account's company on the account's own row. The key
	// holder's tenant is the app registration's, which can be another company.
	account := c.sender.source.Status().Account
	own := ""
	for _, m := range found {
		if m.UserID != "" && m.UserID == account.SubjectID && m.CompanyID != "" {
			own = m.CompanyID
		}
	}
	list := MemberList{Members: make([]ChatMember, 0, len(found))}
	for _, m := range found {
		company := "another"
		switch {
		case m.CompanyID == "" || own == "":
			company = "not known"
		case strings.EqualFold(m.CompanyID, own):
			company = "own"
			if slices.Contains(m.Roles, "guest") {
				company = "own, guest"
			}
		}
		list.Members = append(list.Members, ChatMember{m.UserID, m.CompanyID, company, m.Mail, m.DisplayName})
	}
	return list
}

func validChat(chat string) bool { return chatID.MatchString(chat) && chat != "." && chat != ".." }

var (
	signInName = regexp.MustCompile(`^[A-Za-z0-9.!#^~_'-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	entraID    = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
)

func checkPeople(people []Person) error {
	seen := map[string]bool{}
	for _, p := range people {
		switch {
		case p.SignInName != "" && p.UserID == "" && p.CompanyID == "":
			if strings.Contains(strings.ToUpper(p.SignInName), "#EXT#") {
				return errors.New("a guest account in the own company cannot be named")
			}
			if !signInName.MatchString(p.SignInName) {
				return errors.New("a person of the own company is named by sign-in name, such as alex@example.com")
			}
		case p.SignInName != "" || !entraID.MatchString(p.UserID) || !entraID.MatchString(p.CompanyID):
			return errors.New("a person of another company is named by user id and company id, as gc teams members prints them for a chat they are in; Microsoft offers no look-up by mail address")
		}
		who := strings.ToLower(p.SignInName + p.UserID)
		if seen[who] {
			return errors.New("the same person is named twice")
		}
		seen[who] = true
	}
	return nil
}

// Start asks Microsoft once for a chat with people. The account itself is
// always in it.
func (c *Chats) Start(caller context.Context, people []Person, group bool, name, key string) ChatResult {
	const nothing = "; nothing was started"
	group = group || len(people) > 1
	err := checkPeople(people)
	self := c.sender.source.Status().Account
	switch {
	case err != nil:
	case len(people) == 0 || key == "":
		err = errors.New("at least one person and an idempotency key are required")
	case name != "" && !group:
		err = errors.New("only a group has a name")
	case slices.ContainsFunc(people, func(p Person) bool {
		return self.Subject != "" && strings.EqualFold(p.SignInName, self.Subject) || self.SubjectID != "" && strings.EqualFold(p.UserID, self.SubjectID)
	}):
		err = errors.New("the account is always in the chat; name only the others")
	}
	if err != nil {
		return ChatResult{Reason: err.Error() + nothing}
	}
	a := attempt{key: key, permission: "Chat.Create", nothing: nothing, repeatable: !group, people: people,
		unknown: "the outcome is unknown: Microsoft may have started the group, and the adapter does not ask again, because a second request makes a second group. " +
			"Ask someone you named, or whoever can open the account, to look in Teams for it. Use a new key only when it is not there",
		request: []any{"start", group, name, people}}
	if !group {
		a.unknown = "the outcome is unknown. Two people have only one such chat, so run the same command again: Microsoft hands back the chat if it exists"
	}
	var account string
	a.prepare = func(ctx context.Context) error {
		// The key holder names the account of the token it just gave.
		info, err := c.holder.Info(ctx)
		if err == nil && info.SubjectID == "" {
			err = errors.New("the key holder does not say which Teams account is signed in")
		}
		account = info.SubjectID
		return err
	}
	a.ask = func(ctx context.Context, tok string) graph.PostResult {
		return graph.StartChat(ctx, c.sender.base, tok, account, people, group, name)
	}
	a.done = func(r graph.PostResult) (string, bool) { return r.ID, validChat(r.ID) }
	return c.once(caller, a)
}

// Add asks Microsoft once to put one person in a chat.
func (c *Chats) Add(caller context.Context, chat string, people []Person, key string) ChatResult {
	const nothing = "; nobody was added"
	err := checkPeople(people)
	if err == nil && (len(people) != 1 || key == "" || !validChat(chat)) {
		err = errors.New("a valid chat id, one person and an idempotency key are required")
	}
	if err != nil {
		return ChatResult{Reason: err.Error() + nothing}
	}
	return c.once(caller, attempt{key: key, permission: "ChatMember.ReadWrite", nothing: nothing, people: people,
		unknown: "the outcome is unknown: Microsoft may have added the person, and the adapter does not ask again. " +
			"Look with gc teams members --conversation-id " + chat + ". Use a new key only when the person is not there",
		request: []any{"add", chat, people},
		prepare: func(context.Context) error { return nil },
		ask: func(ctx context.Context, tok string) graph.PostResult {
			return graph.AddMember(ctx, c.sender.base, tok, chat, people[0])
		},
		done: func(r graph.PostResult) (string, bool) { return chat, r.Status == http.StatusCreated }})
}

// attempt is one request that must not reach Microsoft twice by itself.
type attempt struct {
	key, permission  string
	nothing, unknown string // how a refusal ends, and what to do in doubt
	repeatable       bool   // Microsoft hands back what the first request made
	request          any
	people           []Person
	prepare          func(context.Context) error
	ask              func(ctx context.Context, tok string) graph.PostResult
	done             func(graph.PostResult) (string, bool)
}

// clearRefusals lists the answers that surely come before Microsoft did anything. Its
// pages name no error answers, so every other one leaves the outcome open.
var clearRefusals = []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests}

// chatRecord exists from just before the request. Without a ChatID the
// outcome is unknown.
type chatRecord struct{ Fingerprint, ChatID string }

// once makes at most one request. The record is on disk before it leaves; an
// answer settles the record, a clear refusal removes it, and anything else
// leaves it in doubt for good, also across a restart.
func (c *Chats) once(caller context.Context, a attempt) ChatResult {
	refuse := func(reason string) ChatResult { return ChatResult{Reason: reason + a.nothing} }
	prepare, cancel := context.WithTimeout(caller, prepareBudget)
	defer cancel()
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-prepare.Done():
		// The one that waits may be an earlier command with this key.
		return ChatResult{Reason: "an earlier start or add is still waiting for Microsoft, and this command asked for nothing; run it again with the same key to learn the outcome"}
	}
	path := filepath.Join(c.dir, digest(a.key)+".json")
	request, _ := json.Marshal(a.request)
	fingerprint := digest(string(request))
	var r chatRecord
	raw, err := os.ReadFile(path)
	inDoubt := !errors.Is(err, os.ErrNotExist)
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	switch {
	case !inDoubt:
	case err == nil && r.Fingerprint != "" && r.Fingerprint != fingerprint:
		if r.ChatID == "" {
			a.nothing = ", and the outcome of that one is unknown; this command asked for nothing. Run that one again as it was, with the same key, to read how to look"
		}
		return refuse("this key belongs to another start or add")
	case err == nil && r.Fingerprint != "" && r.ChatID != "":
		return ChatResult{Done: true, ChatID: r.ChatID}
	case !a.repeatable: // an unreadable record is in doubt too
		return ChatResult{Reason: a.unknown}
	default:
		a.nothing = "; the outcome of the earlier request with this key is still unknown"
	}
	tok, err := c.permit(prepare, a.permission)
	if err == nil {
		err = a.prepare(prepare)
	}
	if err != nil {
		return refuse(err.Error())
	}
	if prepare.Err() != nil {
		return refuse("there was no time left to ask Microsoft; run the same command again")
	}
	r = chatRecord{Fingerprint: fingerprint}
	if err := writeJSON(path, r); err != nil {
		return refuse("the record of this key cannot be written")
	}
	// From here on the caller may leave: the answer still has to be kept.
	ctx, stop := context.WithTimeout(c.service, askBudget)
	defer stop()
	res := a.ask(ctx, tok)
	if id, ok := a.done(res); ok {
		r.ChatID = id
		// If this write fails the record stays in doubt, which is only too
		// careful. The caller has the answer now.
		_ = writeJSON(path, r)
		return ChatResult{Done: true, ChatID: id}
	}
	if !slices.Contains(clearRefusals, res.Status) {
		return ChatResult{Reason: a.unknown}
	}
	if !inDoubt {
		_ = os.Remove(path) // left behind, it reads as unknown, which is only too careful
	}
	reason := strings.TrimSpace(fmt.Sprintf("Graph HTTP %d %s %s", res.Status, res.Code, res.Message))
	switch {
	case res.Status == http.StatusTooManyRequests:
		reason = fmt.Sprintf("%s; wait %s before you run it again", reason, max(time.Second, res.RetryAfter).Round(time.Second))
	case res.Status != http.StatusUnauthorized && slices.ContainsFunc(a.people, func(p Person) bool { return p.SignInName != "" }):
		reason += "; a sign-in name works only for the own company, a person of another company needs --outsider"
	}
	return refuse(reason)
}
