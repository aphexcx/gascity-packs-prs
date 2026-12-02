package server

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/fakes/fakegoogle"
	api "google.golang.org/api/chat/v1"
)

// START's words for the answers these tests compare, to the word.
const (
	startBareForm    = "Supply the owner's direct message with --yes MESSAGE."
	startNoOwner     = "No owner is configured for this box."
	startWrongCode   = "The owner must reply with this room's code alone, nothing else."
	startIdentity    = "The identity is not known safely yet. Nothing changed; try again after the adapter learns its identity."
	teammateJoinedAs = "Joined spaces/AAA. People in this room can now write to this identity."
)

type teammateTransport func(*http.Request) (*http.Response, error)

func (f teammateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// teammateFixture is setupJoin's box with A1's chat. Every id is made up.
type teammateFixture struct {
	*joinFixture
	c             *chat.Client
	rmu           sync.Mutex
	reads         []string // every request of the standing client, "METHOD /path"
	onMembersRead func()
}

// teammateMembers is the one read of a direct chat's members as the fakes
// script it: the identity, invited, and users/1001, a human of domain.
// UNPROVEN (C7 premise U3): that Google answers this read for an invited account and
// carries each member's domainId is not known.
func teammateMembers(space, domain string) []*api.Membership {
	return []*api.Membership{
		{Name: space + "/members/123456789", State: "INVITED", Member: &api.User{Name: fakegoogle.UserID, Type: "HUMAN", DomainId: "domain-a"}},
		{Name: space + "/members/1001", State: "JOINED", Member: &api.User{Name: "users/1001", Type: "HUMAN", DomainId: domain}},
	}
}

func setupTeammate(t *testing.T) *teammateFixture {
	t.Helper()
	f := &teammateFixture{joinFixture: setupJoin(t)}
	h := &http.Client{Transport: teammateTransport(func(r *http.Request) (*http.Response, error) {
		f.rmu.Lock()
		f.reads = append(f.reads, r.Method+" "+r.URL.Path)
		hook := f.onMembersRead
		f.rmu.Unlock()
		if hook != nil && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/members") {
			hook()
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := chat.New(context.Background(), h, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.SetIdentityUserID(fakegoogle.UserID); err != nil {
		t.Fatal(err)
	}
	f.c = c
	f.s.SetClients(c, f.options.GC)
	f.g.Configure(func(g *fakegoogle.Server) {
		g.Spaces["spaces/AAA"] = &api.Space{Name: "spaces/AAA", SpaceType: "DIRECT_MESSAGE"}
		// UNPROVEN (C7 premise U2): that a teammate's new direct chat shows
		// the identity INVITED is not known.
		g.Memberships["spaces/AAA/members/123456789"] = &api.Membership{Name: "spaces/AAA/members/123456789", State: "INVITED", Member: &api.User{Name: fakegoogle.UserID, Type: "HUMAN"}}
		g.MemberLists["spaces/AAA"] = teammateMembers("spaces/AAA", "domain-a") // UNPROVEN (C7 premise U3)
		g.People["users/1001"] = "teammate@example.com"
	})
	// UNPROVEN (C7 premise U4): that the identity's own domain id is known
	// on a box is not known; here the adapter has learned it.
	f.setOwnDomain(fakegoogle.UserID, "domain-a")
	return f
}

// setOwnDomain sets the identity and the domain id the adapter has learned
// as its own. UNPROVEN (C7 premise U4): that a box learns it is not known.
func (f *teammateFixture) setOwnDomain(identity, domain string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l.IdentityUserID, f.l.IdentityDomainID = identity, domain
}

// otherMember edits users/1001 in a space's scripted list.
func (f *teammateFixture) otherMember(space string, edit func(*api.User)) {
	f.g.Configure(func(g *fakegoogle.Server) {
		for _, m := range g.MemberLists[space] {
			if m.Member != nil && m.Member.Name == "users/1001" {
				edit(m.Member)
			}
		}
	})
}

func (f *teammateFixture) memberReads() []string {
	var out []string
	f.g.Configure(func(g *fakegoogle.Server) { out = append(out, g.MemberListQueries...) })
	return out
}

func (f *teammateFixture) requested(fragment string) bool {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	for _, r := range f.reads {
		if strings.Contains(r, fragment) {
			return true
		}
	}
	return false
}

func (f *teammateFixture) mints() int {
	f.kmu.Lock()
	defer f.kmu.Unlock()
	n := 0
	for _, s := range f.scopes {
		if reflect.DeepEqual(s, []string{joinScopeTest}) {
			n++
		}
	}
	return n
}

// stored is the state file as saved.
func (f *teammateFixture) stored(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(f.options.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	return decode[map[string]any](t, b)
}

func (f *teammateFixture) lastAttempt(t *testing.T) map[string]any {
	t.Helper()
	attempts, _ := f.stored(t)["join_attempts"].([]any)
	if len(attempts) == 0 {
		t.Fatal("no join attempt was recorded")
	}
	return attempts[len(attempts)-1].(map[string]any)
}

func (f *teammateFixture) lastJoinLine(t *testing.T) map[string]any {
	t.Helper()
	lines := operationLogLines(t, f.logs.String(), "join")
	if len(lines) == 0 {
		t.Fatal("no gchat join log line")
	}
	return decode[map[string]any](t, []byte(lines[len(lines)-1]))
}

// basis checks the last attempt's record and log line: basis is want, or
// absent from both when want is empty. The HTTP answer never carries it.
func (f *teammateFixture) basis(t *testing.T, v adapterAnswer, want string) {
	t.Helper()
	if _, ok := v["basis"]; ok {
		t.Errorf("the join's answer carries basis: %v", v)
	}
	for where, got := range map[string]map[string]any{"record": f.lastAttempt(t), "log line": f.lastJoinLine(t)} {
		value, ok := got["basis"]
		if want == "" && ok {
			t.Errorf("the %s has basis %v, want none", where, value)
		}
		if want != "" && value != want {
			t.Errorf("the %s has basis %v, want %s", where, value, want)
		}
	}
}

// today checks an answer that must be START's for that request: its result
// and message to the word, no write and no basis.
func (f *teammateFixture) today(t *testing.T, v adapterAnswer, result, message string) {
	t.Helper()
	if v["result"] != result || v["message"] != message {
		t.Errorf("got %v, want START's %s %q", v, result, message)
	}
	if w := f.writes(); len(w) != 0 {
		t.Errorf("the fake Google received a write: %v", w)
	}
	f.basis(t, v, "")
}

func (f *teammateFixture) joinRequests(t *testing.T) map[string]any {
	t.Helper()
	requests, _ := f.stored(t)["join_requests"].(map[string]any)
	return requests
}

// A1: the road that opens.
func TestJoinTeammateRoadOpens(t *testing.T) {
	f := setupTeammate(t)
	v := f.join(t, map[string]any{"space": "spaces/AAA"})
	if v["result"] != "joined" || v["message"] != teammateJoinedAs {
		t.Fatalf("got %v, want joined", v)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Method != "POST" || w[0].Path != "spaces/AAA/members" || w[0].Member != fakegoogle.UserID {
		t.Fatalf("writes: %+v, want one self create naming the identity", w)
	}
	f.basis(t, v, "teammate_direct")
	if requests := f.joinRequests(t); len(requests) != 0 {
		t.Errorf("a join request is in the state: %v", requests)
	}
	attempt := f.lastAttempt(t)
	if attempt["space"] != "spaces/AAA" || attempt["owner_message"] != "" || attempt["result"] != "joined" {
		t.Errorf("record: %v", attempt)
	}
	if got := f.memberReads(); !reflect.DeepEqual(got, []string{"showGroups=true&showInvited=true"}) {
		t.Errorf("members reads %q, want one asking for every member", got)
	}
	if n := f.mints(); n != 1 {
		t.Errorf("the permission was asked for %d times, want once", n)
	}
	for _, fragment := range []string{"/messages/", "/people/"} {
		if f.requested(fragment) {
			t.Errorf("the teammate's road read %s", fragment)
		}
	}
}

// A2, and the rows this ticket adds beside it: each condition missing by
// itself, every other condition holding, refuses the road.
func TestJoinTeammateEachConditionRefuses(t *testing.T) {
	invite := func(g *fakegoogle.Server, space string) {
		g.Memberships[space+"/members/123456789"] = &api.Membership{Name: space + "/members/123456789", State: "INVITED", Member: &api.User{Name: fakegoogle.UserID, Type: "HUMAN"}}
		g.MemberLists[space] = teammateMembers(space, "domain-a") // UNPROVEN (C7 premise U3)
	}
	for _, row := range []struct {
		name  string
		space string
		edit  func(*teammateFixture)
	}{
		{"room", "spaces/room", func(f *teammateFixture) { f.g.Configure(func(g *fakegoogle.Server) { invite(g, "spaces/room") }) }},
		{"group_chat", "spaces/group", func(f *teammateFixture) { f.g.Configure(func(g *fakegoogle.Server) { invite(g, "spaces/group") }) }},
		{"members_read_fails", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) {
				g.MemberListError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
			})
		}},
		{"members_read_empty", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) { g.MemberLists["spaces/AAA"] = []*api.Membership{} })
		}},
		{"no_other_member", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) { g.MemberLists["spaces/AAA"] = g.MemberLists["spaces/AAA"][:1] })
		}},
		{"two_other_members", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) {
				g.MemberLists["spaces/AAA"] = append(g.MemberLists["spaces/AAA"], &api.Membership{Name: "spaces/AAA/members/1002", State: "JOINED", Member: &api.User{Name: "users/1002", Type: "HUMAN", DomainId: "domain-a"}})
			})
		}},
		{"other_is_a_bot", "spaces/AAA", func(f *teammateFixture) { f.otherMember("spaces/AAA", func(u *api.User) { u.Type = "BOT" }) }},
		{"other_domain_empty", "spaces/AAA", func(f *teammateFixture) { f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "" }) }},
		{"own_domain_empty", "spaces/AAA", func(f *teammateFixture) { f.setOwnDomain(fakegoogle.UserID, "") }},
		{"domains_differ", "spaces/AAA", func(f *teammateFixture) { f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "domain-b" }) }},
		// Added by this ticket beside A2.
		{"both_domains_empty", "spaces/AAA", func(f *teammateFixture) {
			f.setOwnDomain(fakegoogle.UserID, "")
			f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "" })
		}},
		{"own_domain_learned_for_another_account", "spaces/AAA", func(f *teammateFixture) { f.setOwnDomain("users/999", "domain-a") }},
		{"second_other_member_only_invited", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) {
				g.MemberLists["spaces/AAA"] = append(g.MemberLists["spaces/AAA"], &api.Membership{Name: "spaces/AAA/members/1002", State: "INVITED", Member: &api.User{Name: "users/1002", Type: "HUMAN", DomainId: "domain-a"}})
			})
		}},
		{"group_member_present", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) {
				g.MemberLists["spaces/AAA"] = append(g.MemberLists["spaces/AAA"], &api.Membership{Name: "spaces/AAA/members/group-1", State: "JOINED", GroupMember: &api.Group{Name: "groups/group-1"}})
			})
		}},
		{"members_on_more_than_one_page", "spaces/AAA", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) {
				g.PageSize = 1
				g.MemberLists["spaces/AAA"] = []*api.Membership{g.MemberLists["spaces/AAA"][1], {Name: "spaces/AAA/members/1002", State: "JOINED", Member: &api.User{Name: "users/1002", Type: "HUMAN", DomainId: "domain-a"}}}
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setupTeammate(t)
			row.edit(f)
			v := f.join(t, map[string]any{"space": row.space})
			f.today(t, v, "no_owner_yes", startBareForm)
			if n := f.mints(); n != 0 {
				t.Errorf("the permission was asked for %d times", n)
			}
		})
	}
}

// A3: a join Google does not show INVITED is untouched, and no members
// read is made.
func TestJoinTeammateNotInvitedIsUntouched(t *testing.T) {
	for _, row := range []struct {
		name, result, message string
		edit                  func(*fakegoogle.Server)
	}{
		{"already_member", "already_member", "Already a member of this room. Nothing changed.", func(g *fakegoogle.Server) {
			g.Memberships["spaces/AAA/members/123456789"].State = "JOINED"
		}},
		{"no_invitation", "no_invitation", "Google shows no invitation for this identity in this room. Check the room id with the person who invited you.", func(g *fakegoogle.Server) {
			g.Memberships["spaces/AAA/members/123456789"].State = "NOT_A_MEMBER"
		}},
		{"no_membership_at_all", "no_invitation", "Google shows no invitation for this identity in this room. Check the room id with the person who invited you.", func(g *fakegoogle.Server) {
			delete(g.Memberships, "spaces/AAA/members/123456789")
		}},
		{"membership_read_fails", "google_unknown", "Google answered HTTP 403 PERMISSION_DENIED. Nothing changed.", func(g *fakegoogle.Server) {
			g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setupTeammate(t)
			f.g.Configure(row.edit)
			v := f.join(t, map[string]any{"space": "spaces/AAA"})
			f.today(t, v, row.result, row.message)
			if reads := f.memberReads(); len(reads) != 0 {
				t.Errorf("a members read was made: %q", reads)
			}
		})
	}
}

// A4: where no code is needed, --request mints none and --yes uses none.
func TestJoinTeammateNoCodeTaken(t *testing.T) {
	const noCode = "This is a direct chat with a person of this organization; it needs no owner's code. Nothing changed; run gc gchat join --space spaces/AAA with no other flag."
	t.Run("request", func(t *testing.T) {
		f := setupTeammate(t)
		v := f.join(t, map[string]any{"space": "spaces/AAA", "request": true})
		f.today(t, v, "no_code_needed", noCode)
		if _, ok := v["code"]; ok {
			t.Errorf("a code was minted: %v", v)
		}
		if requests := f.joinRequests(t); len(requests) != 0 {
			t.Errorf("a join request is in the state: %v", requests)
		}
		if n := f.mints(); n != 0 {
			t.Errorf("the permission was asked for %d times", n)
		}
	})
	// The shell refuses an empty --yes; a request sent straight to the route
	// with an empty yes still names a yes, and still joins nothing.
	t.Run("empty_yes", func(t *testing.T) {
		f := setupTeammate(t)
		v := f.join(t, map[string]any{"space": "spaces/AAA", "yes": ""})
		f.today(t, v, "no_code_needed", noCode)
		if n := f.mints(); n != 0 {
			t.Errorf("the permission was asked for %d times", n)
		}
	})
	t.Run("yes", func(t *testing.T) {
		f := setupTeammate(t)
		// While the identity's domain id is not known, the chat is not a
		// teammate's: --request mints a code, and the owner says yes.
		f.setOwnDomain(fakegoogle.UserID, "")
		code := f.request(t, "spaces/AAA")
		yes := f.yes(code)
		before, _ := f.joinRequests(t)["spaces/AAA"].(map[string]any)
		f.setOwnDomain(fakegoogle.UserID, "domain-a")
		f.rmu.Lock()
		f.reads = nil
		f.rmu.Unlock()
		v := f.join(t, map[string]any{"space": "spaces/AAA", "yes": yes})
		f.today(t, v, "no_code_needed", noCode)
		if after, _ := f.joinRequests(t)["spaces/AAA"].(map[string]any); before == nil || !reflect.DeepEqual(after, before) || after["used"] != false {
			t.Errorf("the request changed: before %v, after %v", before, after)
		}
		if f.requested("/messages/") {
			t.Error("the owner's message was read")
		}
		if n := f.mints(); n != 1 {
			t.Errorf("the permission was asked for %d times, want only the request's once", n)
		}
	})
}

// A5: another organization's direct chat and a room keep START's full road.
func TestJoinTeammateOtherOrganizationKeepsTheCode(t *testing.T) {
	for _, chatRow := range []struct {
		name, space string
		edit        func(*teammateFixture)
	}{
		{"other_domain_direct_chat", "spaces/AAA", func(f *teammateFixture) {
			f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "domain-b" })
		}},
		{"room", "spaces/room", func(f *teammateFixture) {
			f.g.Configure(func(g *fakegoogle.Server) { g.MemberLists["spaces/room"] = teammateMembers("spaces/room", "domain-a") }) // UNPROVEN (C7 premise U3)
		}},
	} {
		t.Run(chatRow.name, func(t *testing.T) {
			t.Run("request", func(t *testing.T) {
				f := setupTeammate(t)
				chatRow.edit(f)
				f.request(t, chatRow.space)
				if pending, _ := f.joinRequests(t)[chatRow.space].(map[string]any); pending == nil || pending["used"] != false {
					t.Fatalf("no unused request in the state: %v", f.joinRequests(t))
				}
				f.basis(t, adapterAnswer{}, "")
				if w := f.writes(); len(w) != 0 {
					t.Fatalf("writes: %v", w)
				}
			})
			t.Run("no_yes", func(t *testing.T) {
				f := setupTeammate(t)
				chatRow.edit(f)
				f.request(t, chatRow.space)
				f.today(t, f.join(t, map[string]any{"space": chatRow.space}), "no_owner_yes", startBareForm)
			})
			t.Run("bad_yes", func(t *testing.T) {
				f := setupTeammate(t)
				chatRow.edit(f)
				f.request(t, chatRow.space)
				f.today(t, f.join(t, map[string]any{"space": chatRow.space, "yes": f.yes("WRONGCODE")}), "no_owner_yes", startWrongCode)
			})
			t.Run("good_yes", func(t *testing.T) {
				f := setupTeammate(t)
				chatRow.edit(f)
				v := f.join(t, map[string]any{"space": chatRow.space, "yes": f.yes(f.request(t, chatRow.space))})
				if v["result"] != "joined" {
					t.Fatalf("got %v, want joined", v)
				}
				if w := f.writes(); len(w) != 1 || w[0].Path != chatRow.space+"/members" || w[0].Member != fakegoogle.UserID {
					t.Fatalf("writes: %+v", w)
				}
				f.basis(t, v, "owner_yes")
				if pending := f.joinRequests(t)[chatRow.space].(map[string]any); pending["used"] != true {
					t.Errorf("the owner's yes was not used: %v", pending)
				}
			})
		})
	}
}

// A6: the identity is read again immediately before the write.
func TestJoinTeammateIdentityBeforeWrite(t *testing.T) {
	for _, at := range []string{"members_read", "permission"} {
		t.Run(at, func(t *testing.T) {
			f := setupTeammate(t)
			change := func() { _ = f.c.SetIdentityUserID("users/999") }
			if at == "members_read" {
				f.rmu.Lock()
				f.onMembersRead = change
				f.rmu.Unlock()
			} else {
				f.kmu.Lock()
				f.onMint = change
				f.kmu.Unlock()
			}
			v := f.join(t, map[string]any{"space": "spaces/AAA"})
			if v["result"] != "no_owner_yes" || v["message"] != startIdentity {
				t.Fatalf("got %v, want START's identity refusal", v)
			}
			if w := f.writes(); len(w) != 0 {
				t.Fatalf("a write reached the fake: %v", w)
			}
			f.basis(t, v, "teammate_direct")
		})
	}
}

// A7: no setting decides; Google's domain id alone does.
func TestJoinTeammateNoSettingDecides(t *testing.T) {
	t.Run("matching_mail_domain_does_not_open", func(t *testing.T) {
		t.Setenv("GCHAT_ORGANIZATION_DOMAIN", "example.com")
		f := setupTeammate(t)
		f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "domain-b" })
		f.cfg.Secrets.OrganizationDomain = "example.com" // users/1001 is teammate@example.com
		f.s.SetConfig(*f.cfg)
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", startBareForm)
		if f.requested("/people/") {
			t.Error("the teammate test asked the directory for an address")
		}
	})
	t.Run("other_mail_domain_does_not_close", func(t *testing.T) {
		t.Setenv("GCHAT_ORGANIZATION_DOMAIN", "other.example")
		f := setupTeammate(t)
		f.cfg.Secrets.OrganizationDomain = "other.example"
		f.s.SetConfig(*f.cfg)
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "joined" || len(f.writes()) != 1 {
			t.Fatalf("got %v with %d writes, want joined with one", v, len(f.writes()))
		}
		f.basis(t, v, "teammate_direct")
		if f.requested("/people/") {
			t.Error("the teammate test asked the directory for an address")
		}
	})
}

// RULING 1: the teammate test comes before "no owner is configured".
func TestJoinTeammateNoOwnerConfigured(t *testing.T) {
	noOwner := func(f *teammateFixture) {
		f.cfg.Secrets.Owners = nil
		f.s.SetConfig(*f.cfg)
	}
	t.Run("teammate_chat_joins", func(t *testing.T) {
		f := setupTeammate(t)
		noOwner(f)
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "joined" || v["message"] != teammateJoinedAs || len(f.writes()) != 1 {
			t.Fatalf("got %v with %d writes, want joined with one", v, len(f.writes()))
		}
		f.basis(t, v, "teammate_direct")
	})
	t.Run("other_organization_refused", func(t *testing.T) {
		f := setupTeammate(t)
		noOwner(f)
		f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "domain-b" })
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", startNoOwner)
	})
	t.Run("room_refused", func(t *testing.T) {
		f := setupTeammate(t)
		noOwner(f)
		f.g.Configure(func(g *fakegoogle.Server) { g.MemberLists["spaces/room"] = teammateMembers("spaces/room", "domain-a") }) // UNPROVEN (C7 premise U3)
		f.today(t, f.join(t, map[string]any{"space": "spaces/room"}), "no_owner_yes", startNoOwner)
	})
}

// G6: basis is recorded only for an attempt on one of the two roads: once
// all five conditions held (the bare form), or once an owner's yes was used.
func TestJoinTeammateBasisOnlyOnARoad(t *testing.T) {
	t.Run("teammate_road_permission_missing", func(t *testing.T) {
		f := setupTeammate(t)
		f.kmu.Lock()
		f.refusal = "delegation_not_authorized"
		f.kmu.Unlock()
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "permission_missing" || v["message"] != joinAdminStep || len(f.writes()) != 0 {
			t.Fatalf("got %v", v)
		}
		f.basis(t, v, "teammate_direct")
	})
	t.Run("teammate_road_short_lived_permission", func(t *testing.T) {
		f := setupTeammate(t)
		f.kmu.Lock()
		f.tokenLife = 5 * time.Second
		f.kmu.Unlock()
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "google_no_answer" || v["message"] != "The permission could not be used to join. Nothing changed; run it again." || len(f.writes()) != 0 {
			t.Fatalf("got %v", v)
		}
		f.basis(t, v, "teammate_direct")
	})
	t.Run("teammate_road_google_refuses_the_write", func(t *testing.T) {
		f := setupTeammate(t)
		f.g.Configure(func(g *fakegoogle.Server) {
			g.MembershipWriteError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
		})
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "refused_invited" || v["message"] != "An invitation exists, but Google refused the join. Google answered HTTP 403 PERMISSION_DENIED. The cause is not known yet." {
			t.Fatalf("got %v", v)
		}
		f.basis(t, v, "teammate_direct")
	})
	t.Run("owner_road_permission_missing_before_the_yes_is_used", func(t *testing.T) {
		f := setupTeammate(t)
		yes := f.yes(f.request(t, "spaces/room"))
		f.kmu.Lock()
		f.refusal = "delegation_not_authorized"
		f.kmu.Unlock()
		v := f.join(t, map[string]any{"space": "spaces/room", "yes": yes})
		if v["result"] != "permission_missing" {
			t.Fatalf("got %v", v)
		}
		f.basis(t, v, "")
	})
	t.Run("owner_road_identity_changes_before_the_yes_is_used", func(t *testing.T) {
		f := setupTeammate(t)
		yes := f.yes(f.request(t, "spaces/room"))
		f.kmu.Lock()
		f.onMint = func() { _ = f.c.SetIdentityUserID("users/999") }
		f.kmu.Unlock()
		v := f.join(t, map[string]any{"space": "spaces/room", "yes": yes})
		if v["result"] != "no_owner_yes" || v["message"] != startIdentity || len(f.writes()) != 0 {
			t.Fatalf("got %v", v)
		}
		if pending := f.joinRequests(t)["spaces/room"].(map[string]any); pending["used"] != false {
			t.Fatalf("the yes was used: %v", pending)
		}
		f.basis(t, v, "")
	})
	t.Run("owner_road_google_refuses_after_the_yes_is_used", func(t *testing.T) {
		f := setupTeammate(t)
		yes := f.yes(f.request(t, "spaces/room"))
		f.g.Configure(func(g *fakegoogle.Server) {
			g.MembershipWriteError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
		})
		v := f.join(t, map[string]any{"space": "spaces/room", "yes": yes})
		if v["result"] != "refused_invited" {
			t.Fatalf("got %v", v)
		}
		f.basis(t, v, "owner_yes")
	})
}
