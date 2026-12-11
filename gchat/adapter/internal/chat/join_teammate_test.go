package chat

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegoogle"
	api "google.golang.org/api/chat/v1"
)

// TestJoinTeammateMembersRead is the join's one read of a space's members
// (C7): one GET that asks for invited and group members too, the same space
// check, error shape and body limit as the identity's own membership read,
// and no answer from a list that has another page. UNPROVEN (C7 premise U3): the scripted
// lists encode what Google may answer an invited account.
func TestJoinTeammateMembersRead(t *testing.T) {
	members := func() []*api.Membership {
		return []*api.Membership{
			{Name: "spaces/AAA/members/123456789", State: "INVITED", Member: &api.User{Name: fakegoogle.UserID, Type: "HUMAN", DomainId: "domain-a"}},
			{Name: "spaces/AAA/members/1001", State: "JOINED", Member: &api.User{Name: "users/1001", Type: "HUMAN", DomainId: "domain-a"}},
		}
	}
	setup := func(t *testing.T, script func(*fakegoogle.Server)) (*Client, *[]string) {
		t.Helper()
		s := fakegoogle.New(t, nil)
		s.Configure(func(s *fakegoogle.Server) {
			s.MemberLists["spaces/AAA"] = members()
			if script != nil {
				script(s)
			}
		})
		seen := &[]string{}
		h := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			*seen = append(*seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := New(context.Background(), h, config.Endpoints{ChatAPIBase: s.URL()})
		if err != nil {
			t.Fatal(err)
		}
		return c, seen
	}
	t.Run("reads_everyone_once", func(t *testing.T) {
		c, seen := setup(t, nil)
		got, err := c.ReadMembers(context.Background(), "spaces/AAA")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, members()) {
			t.Fatalf("members: %+v", got)
		}
		if want := []string{"GET /v1/spaces/AAA/members?showGroups=true&showInvited=true"}; !reflect.DeepEqual(*seen, want) {
			t.Fatalf("requests %q, want %q", *seen, want)
		}
	})
	for _, row := range []struct {
		name   string
		script *fakegoogle.MembershipError
		want   MembershipError
	}{
		{"refusal_keeps_sanitized_fields", &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", Detail: "Access denied for Bearer secret-detail-token person@example.com"}, MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", Message: "Access denied for [REDACTED:bearer] [REDACTED:email]"}},
		{"unknown_status_word", &fakegoogle.MembershipError{HTTP: 500, Status: "not a status", Detail: "Upstream error Bearer secret-detail-token"}, MembershipError{HTTP: 500, Status: "UNKNOWN", Message: "Upstream error [REDACTED:bearer]"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, seen := setup(t, func(s *fakegoogle.Server) { s.MemberListError = row.script })
			got, err := c.ReadMembers(context.Background(), "spaces/AAA")
			var e *MembershipError
			if got != nil || !errors.As(err, &e) || *e != row.want {
				t.Fatalf("members=%v error=%v (%+v), want %+v", got, err, e, row.want)
			}
			if strings.Contains(err.Error(), "secret-detail-token") || strings.Contains(e.Message, "secret-detail-token") || strings.Contains(e.Message, "person@example.com") || len(*seen) != 1 {
				t.Fatalf("error %q msg %q after %d requests", err, e.Message, len(*seen))
			}
		})
	}
	t.Run("invalid_space_sends_nothing", func(t *testing.T) {
		c, seen := setup(t, nil)
		for _, space := range []string{"", "spaces/", "spaces/AAA/members", "spaces/*", "spaces/AAA?x=y", "spaces/..", "rooms/AAA"} {
			if got, err := c.ReadMembers(context.Background(), space); err == nil || got != nil {
				t.Errorf("%q: members=%v error=%v", space, got, err)
			}
		}
		if len(*seen) != 0 {
			t.Fatalf("an invalid space was read: %q", *seen)
		}
	})
	t.Run("oversized_answer_fails", func(t *testing.T) {
		c, _ := setup(t, func(s *fakegoogle.Server) {
			s.MemberLists["spaces/AAA"][1].Member.DisplayName = strings.Repeat("x", 70<<10)
		})
		if got, err := c.ReadMembers(context.Background(), "spaces/AAA"); err == nil || got != nil {
			t.Fatalf("an answer past the body limit was read: %d members, error %v", len(got), err)
		}
	})
	t.Run("more_than_one_page_fails", func(t *testing.T) {
		c, seen := setup(t, func(s *fakegoogle.Server) { s.PageSize = 1 })
		if got, err := c.ReadMembers(context.Background(), "spaces/AAA"); err == nil || got != nil {
			t.Fatalf("one page of several was taken as the list: %d members, error %v", len(got), err)
		}
		if len(*seen) != 1 {
			t.Fatalf("the read made %d requests, want one", len(*seen))
		}
	})
}
