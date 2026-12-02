package fakegoogle

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	chat "google.golang.org/api/chat/v1"
)

// TestJoinTeammateMemberListModel pins the fake's list read of a space's
// members: scripted members, Google's documented filters for invited and
// group members, a scripted failure, and the 405 of an unscripted space.
// UNPROVEN (C7 premise U3): the scripted list encodes what Google may answer
// an invited account; it proves nothing about Google.
func TestJoinTeammateMemberListModel(t *testing.T) {
	s := New(t, nil)
	s.Configure(func(s *Server) {
		s.MemberLists["spaces/AAA"] = []*chat.Membership{
			{Name: "spaces/AAA/members/123456789", State: "INVITED", Member: &chat.User{Name: UserID, Type: "HUMAN", DomainId: "domain-a"}},
			{Name: "spaces/AAA/members/1001", State: "JOINED", Member: &chat.User{Name: "users/1001", Type: "HUMAN", DomainId: "domain-a"}},
			{Name: "spaces/AAA/members/group-1", State: "JOINED", GroupMember: &chat.Group{Name: "groups/group-1"}},
		}
	})
	read := func(query string) (int, []string, string) {
		t.Helper()
		res, err := http.Get(s.URL() + "/v1/spaces/AAA/members" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var answer struct {
			Memberships []*chat.Membership `json:"memberships"`
			Error       struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, m := range answer.Memberships {
			names = append(names, m.Name)
		}
		return res.StatusCode, names, answer.Error.Status
	}
	for _, row := range []struct {
		name, query string
		want        []string
	}{
		{"joined_people_only", "", []string{"spaces/AAA/members/1001"}},
		{"with_invited", "?showInvited=true", []string{"spaces/AAA/members/123456789", "spaces/AAA/members/1001"}},
		{"with_groups", "?showGroups=true", []string{"spaces/AAA/members/1001", "spaces/AAA/members/group-1"}},
		{"everyone", "?showGroups=true&showInvited=true", []string{"spaces/AAA/members/123456789", "spaces/AAA/members/1001", "spaces/AAA/members/group-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, names, _ := read(row.query)
			if status != 200 || !reflect.DeepEqual(names, row.want) {
				t.Fatalf("status=%d members=%v, want %v", status, names, row.want)
			}
		})
	}
	t.Run("unscripted_space", func(t *testing.T) {
		res, err := http.Get(s.URL() + "/v1/spaces/BBB/members")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 405 {
			t.Fatalf("unscripted list read: status=%d", res.StatusCode)
		}
	})
	t.Run("scripted_failure", func(t *testing.T) {
		s.Configure(func(s *Server) {
			s.MemberListError = &MembershipError{HTTP: 403, Status: "PERMISSION_DENIED", Detail: "private-detail"}
		})
		defer s.Configure(func(s *Server) { s.MemberListError = nil })
		if status, names, code := read(""); status != 403 || code != "PERMISSION_DENIED" || names != nil {
			t.Fatalf("scripted failure: status=%d status word=%s members=%v", status, code, names)
		}
	})
	s.Configure(func(s *Server) {
		want := []string{"", "showInvited=true", "showGroups=true", "showGroups=true&showInvited=true", "", ""}
		if !reflect.DeepEqual(s.MemberListQueries, want) {
			t.Errorf("list reads recorded: %q, want %q", s.MemberListQueries, want)
		}
		for _, c := range s.MembershipCalls {
			if c.Method != http.MethodGet || c.Path != "spaces/AAA/members" && c.Path != "spaces/BBB/members" {
				t.Errorf("a list read was recorded as %+v", c)
			}
		}
	})
}
