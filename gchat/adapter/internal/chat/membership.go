package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"gchat-adapter/internal/owners"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/provenance"
	"golang.org/x/oauth2"
	api "google.golang.org/api/chat/v1"
)

// MembershipError retains only Google's HTTP code, status word, and
// structured detail reason, never error.message prose or raw response bodies.
type MembershipError struct {
	HTTP      int
	Status    string
	Reason    string
	notMember bool
}

func (e *MembershipError) Error() string { return fmt.Sprintf("Google HTTP %d %s", e.HTTP, e.Status) }

var membershipSpace = regexp.MustCompile(`^spaces/[A-Za-z0-9_-]+$`)
var googleStatus = regexp.MustCompile(`^[A-Z][A-Z_0-9]{0,63}$`)

func (c *Client) JoinIdentity() (string, error) { return c.reactionIdentity() }

func (c *Client) GetSpace(ctx context.Context, name string) (*api.Space, error) {
	return c.api.Spaces.Get(name).Context(ctx).Do()
}

// JoinOwner asks the one owner function, through the frame's class rule. The
// directory is asked for an address only where the settings decide; where
// root's copy decides, the Chat id alone does. It also answers the address
// the rule was asked with, so a caller can ask the same question again.
func (c *Client) JoinOwner(ctx context.Context, book *owners.Book, sender *api.User) (bool, string) {
	o := principal.Options{Book: book}
	if !book.Present() {
		o.Lookup = principal.DirectoryLookup(c.httpClient, c.ep.PeopleAPIBase)
	}
	s := principal.New(o).Speaker(ctx, sender, "")
	return s.Class == provenance.Owner, s.Address
}

func (c *Client) ReadOwnMembership(ctx context.Context, space, identity string) (*api.Membership, error) {
	if !membershipSpace.MatchString(space) || !validUserID.MatchString(identity) {
		return nil, errors.New("invalid membership resource")
	}
	return membershipCall(ctx, c.httpClient, c.ep.ChatAPIBase, http.MethodGet, space+"/members/"+strings.TrimPrefix(identity, "users/"), nil)
}

// ReadMembers is the join's one read of a space's members (C7). It asks for
// invited and Google Group members too, so no member is left out of the
// count, and it refuses an answer that has a further page: one read must
// give the whole list. It reads and never writes. UNPROVEN (C7 premise U3): Google
// documents the list read, not that it answers an invited account or that
// it carries each member's domainId.
func (c *Client) ReadMembers(ctx context.Context, space string) ([]*api.Membership, error) {
	if !membershipSpace.MatchString(space) {
		return nil, errors.New("invalid membership resource")
	}
	var list api.ListMembershipsResponse
	if err := membershipRequest(ctx, c.httpClient, c.ep.ChatAPIBase, http.MethodGet, space+"/members?showGroups=true&showInvited=true", nil, &list); err != nil {
		return nil, err
	}
	if list.NextPageToken != "" {
		return nil, errors.New("the member list has more than one page")
	}
	return list.Memberships, nil
}

// PrepareJoinSelf validates the candidate acceptance call before approval is
// consumed. The returned function sends it after consumption is durable, without
// a second local expiry check that could spend approval without sending a write.
// UNPROVEN: Google documents
// create's shape (G3/G4), not whether an invited user can accept by naming herself
// (U1). There is exactly one POST: no retries, refresh, or redirects.
func (c *Client) PrepareJoinSelf(ctx context.Context, space, identity string, tok *oauth2.Token) (func() (*api.Membership, error), error) {
	if !membershipSpace.MatchString(space) || !validUserID.MatchString(identity) || tok == nil || !tok.Valid() {
		return nil, errors.New("invalid self join")
	}
	body, err := json.Marshal(&api.Membership{Member: &api.User{Name: identity, Type: "HUMAN"}})
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: &oauth2.Transport{Source: oauth2.StaticTokenSource(tok)}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func() (*api.Membership, error) {
		return membershipCall(ctx, client, c.ep.ChatAPIBase, http.MethodPost, space+"/members", body)
	}, nil
}

func membershipCall(ctx context.Context, client *http.Client, base, method, name string, body []byte) (*api.Membership, error) {
	var membership api.Membership
	if err := membershipRequest(ctx, client, base, method, name, body, &membership); err != nil {
		return nil, err
	}
	return &membership, nil
}

// membershipRequest makes one membership call and decodes its answer into
// out. A refusal keeps only Google's HTTP code, status word, and structured
// detail reason, and no body is read past 64 KiB.
func membershipRequest(ctx context.Context, client *http.Client, base, method, name string, body []byte, out any) error {
	if base == "" {
		base = "https://chat.googleapis.com"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+"/v1/"+name, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, maxGoogleErrorBodyBytes))
		ge, sentence := parseGoogleError(res.StatusCode, raw)
		status := ge.Status
		if status == "" {
			status = "UNKNOWN"
		}
		refusal := &MembershipError{HTTP: res.StatusCode, Status: status, Reason: ge.Reason, notMember: strings.Contains(strings.ToLower(sentence), notAMember)}
		if refused, words := chatRefused(ge, sentence); refused {
			return &chatRefusal{refusal, words}
		}
		return refusal
	}
	return json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(out)
}
