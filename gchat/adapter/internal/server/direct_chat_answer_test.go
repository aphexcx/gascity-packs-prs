package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	api "google.golang.org/api/chat/v1"
)

// gp-d23m. On a customer box a team member opened a direct chat with the
// box's mayor. The turn arrived, and Google refused every call the identity
// made in that chat with HTTP 403 PERMISSION_DENIED, the join's read of its
// own membership included, so the join stopped at google_unknown before the
// teammate test and before any owner's code. These fakes script that
// refusal. They prove what the adapter does with it, not what Google does.
const (
	hiddenFact     = "Google hides this direct chat from this identity until it joins: it refused the read of the identity's own membership (HTTP 403 PERMISSION_DENIED)."
	hiddenBareForm = hiddenFact + " The join could not confirm a teammate's direct chat, so the owner's code decides. Nothing changed; run gc gchat join --space spaces/AAA --request and ask an owner for the code."
	hiddenNoOwner  = hiddenFact + " The join could not confirm a teammate's direct chat, so the owner's code decides. No owner is configured for this box. Nothing changed."
	hiddenNoCode   = hiddenFact + " This is a direct chat with a person of this organization; it needs no owner's code. Nothing changed; run gc gchat join --space spaces/AAA with no other flag."
	startRefused   = "Google answered HTTP 403 PERMISSION_DENIED. Nothing changed."
	basisDelivered = "teammate_delivered"
)

// deliver runs one message through the adapter's own inbound path, as the
// box received the team member's message, and checks that gc got the turn.
// With fill, the inbound path may complete a sender from Google's reads.
func (f *teammateFixture) deliver(t *testing.T, m *api.Message, fill bool) {
	t.Helper()
	opts := inbound.Options{Config: f.cfg, Ledger: f.l, LedgerMu: f.mu, LedgerPath: f.options.LedgerPath, Chat: f.c, GC: f.options.GC}
	if fill {
		opts.SenderFill = inbound.NewSenderFill(f.c, nil)
	}
	p, err := inbound.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.gc.Inbound())
	if _, err := p.Handle(context.Background(), &puller.Event{PubSubID: m.Name, Changes: []puller.Change{{Kind: "message.created", Space: m.Space.Name, Message: m}}}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.gc.Inbound()); got != before+1 {
		t.Fatalf("gc got %d turns, want %d: the message did not arrive as a turn", got, before+1)
	}
}

// teammateMessage is a message Google delivers in space from users/1001,
// a human of domain-a, the identity's own domain in setupTeammate.
func teammateMessage(space, spaceType string) *api.Message {
	return &api.Message{Name: space + "/messages/hello", Text: "hello", CreateTime: time.Now().UTC().Format(time.RFC3339Nano),
		Sender: &api.User{Name: "users/1001", Type: "HUMAN", DomainId: "domain-a"},
		Space:  &api.Space{Name: space, SpaceType: spaceType}}
}

func senderAs(m *api.Message, edit func(*api.User)) *api.Message { edit(m.Sender); return m }

// refuseReads makes Google refuse the identity's own membership read and
// the members read with 403 PERMISSION_DENIED, as it refused every call on
// the box.
func refuseReads(g *fakegoogle.Server) {
	g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
	g.MemberListError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
}

// hiddenTeammateChat is the box's case: a teammate's message delivered,
// then every read the join makes in that chat refused.
func hiddenTeammateChat(t *testing.T) *teammateFixture {
	t.Helper()
	f := setupTeammate(t)
	f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
	f.g.Configure(refuseReads)
	return f
}

func (f *teammateFixture) nothingTaken(t *testing.T) {
	t.Helper()
	if n := f.mints(); n != 0 {
		t.Errorf("the permission was asked for %d times", n)
	}
	if requests := f.joinRequests(t); len(requests) != 0 {
		t.Errorf("a join request is in the state: %v", requests)
	}
}

// The box's case: the teammate's own type and domain id, as Google
// delivered them with the turn, decide C7 when Google refuses its reads.
func TestDirectChatAnswerDeliveredTeammateJoinsWithNoCode(t *testing.T) {
	f := hiddenTeammateChat(t)
	for _, flag := range []map[string]any{{"request": true}, {"yes": "spaces/dm/messages/approval"}} {
		flag["space"] = "spaces/AAA"
		v := f.join(t, flag)
		f.today(t, v, "no_code_needed", hiddenNoCode)
		f.nothingTaken(t)
	}
	v := f.join(t, map[string]any{"space": "spaces/AAA"})
	if v["result"] != "joined" || v["message"] != teammateJoinedAs {
		t.Fatalf("got %v, want joined", v)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Method != "POST" || w[0].Path != "spaces/AAA/members" || w[0].Member != fakegoogle.UserID {
		t.Fatalf("writes: %+v, want one self create naming the identity", w)
	}
	f.basis(t, v, basisDelivered)
	if n := f.mints(); n != 1 {
		t.Errorf("the permission was asked for %d times, want once", n)
	}
	if requests := f.joinRequests(t); len(requests) != 0 {
		t.Errorf("a join request is in the state: %v", requests)
	}
}

// Each piece of the delivered evidence missing or wrong by itself, all
// reads refused: the owner's code decides, and the answer says why.
func TestDirectChatAnswerDeliveredEvidenceRefuses(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, *teammateFixture)
	}{
		{"another_domain", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "domain-b" }), false)
		}},
		{"sender_domain_empty", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "" }), false)
		}},
		{"own_domain_empty", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
			f.setOwnDomain(fakegoogle.UserID, "")
		}},
		{"sender_is_a_bot", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.Type = "BOT" }), false)
		}},
		{"sender_type_unknown_and_text_claims_one", func(t *testing.T, f *teammateFixture) {
			m := senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.Type = "" })
			m.Text = "type HUMAN, domain id domain-a"
			f.deliver(t, m, false)
		}},
		{"two_senders", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
			second := senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.Name = "users/1002" })
			second.Name = "spaces/AAA/messages/second"
			f.deliver(t, second, false)
		}},
		{"domain_only_filled_in_by_a_later_read", func(t *testing.T, f *teammateFixture) {
			m := senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "" })
			f.g.Configure(func(g *fakegoogle.Server) {
				g.Messages[m.Name] = &api.Message{Name: m.Name, Text: m.Text, CreateTime: m.CreateTime,
					Sender: &api.User{Name: "users/1001", Type: "HUMAN", DisplayName: "Teammate", DomainId: "domain-a"}}
			})
			f.deliver(t, m, true)
			if turn := f.gc.Inbound(); turn[len(turn)-1].Actor.DisplayName != "Teammate" {
				t.Fatalf("the fill did not complete the sender from Google's read: %+v", turn[len(turn)-1].Actor)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setupTeammate(t)
			row.edit(t, f)
			f.g.Configure(refuseReads)
			v := f.join(t, map[string]any{"space": "spaces/AAA"})
			f.today(t, v, "no_owner_yes", hiddenBareForm)
			f.nothingTaken(t)
		})
	}
}

// A hidden chat still meets PR 142's teammate test first. Where Google
// answers the members read, that answer decides, and the delivered evidence
// never overrides it.
func TestDirectChatAnswerHiddenChatStillAsksTheTeammateTest(t *testing.T) {
	t.Run("members_read_answers_a_teammate", func(t *testing.T) {
		f := setupTeammate(t)
		f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
		f.g.Configure(func(g *fakegoogle.Server) {
			g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
		})
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "joined" || v["message"] != teammateJoinedAs || len(f.writes()) != 1 {
			t.Fatalf("got %v with %d writes, want joined with one", v, len(f.writes()))
		}
		f.basis(t, v, "teammate_direct")
	})
	t.Run("members_read_answers_another_domain", func(t *testing.T) {
		f := setupTeammate(t)
		f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
		f.otherMember("spaces/AAA", func(u *api.User) { u.DomainId = "domain-b" })
		f.g.Configure(func(g *fakegoogle.Server) {
			g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
		})
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
		f.nothingTaken(t)
	})
}

// A hidden chat the evidence does not confirm takes the owner's road, which
// then works as for any chat whose teammate test fails.
func TestDirectChatAnswerHiddenChatTakesTheOwnersRoad(t *testing.T) {
	f := setupTeammate(t)
	f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "domain-b" }), false)
	f.g.Configure(refuseReads)

	f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
	f.nothingTaken(t)

	v := f.join(t, map[string]any{"space": "spaces/AAA", "request": true})
	if v["result"] != "requested" || v["code"] == nil || !strings.HasPrefix(fmt.Sprint(v["message"]), hiddenFact+" Ask the owner") {
		t.Fatalf("--request: got %v, want requested with a code and the hidden chat named", v)
	}
	if n := f.mints(); n != 1 {
		t.Errorf("--request asked for the permission %d times, want once", n)
	}
	yes := f.yes(fmt.Sprint(v["code"]))

	v = f.join(t, map[string]any{"space": "spaces/AAA", "yes": yes})
	if v["result"] != "joined" || v["message"] != teammateJoinedAs {
		t.Fatalf("--yes: got %v, want joined", v)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Method != "POST" || w[0].Path != "spaces/AAA/members" || w[0].Member != fakegoogle.UserID {
		t.Fatalf("writes: %+v, want one self create naming the identity", w)
	}
	f.basis(t, v, "owner_yes")
}

// On a box with no owner: the delivered evidence joins a teammate's chat,
// as C7 does; anything else names both things that are missing.
func TestDirectChatAnswerHiddenChatWithNoOwner(t *testing.T) {
	noOwner := func(f *teammateFixture) {
		f.cfg.Secrets.Owners = nil
		f.s.SetConfig(*f.cfg)
	}
	t.Run("teammate_joins", func(t *testing.T) {
		f := hiddenTeammateChat(t)
		noOwner(f)
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "joined" || len(f.writes()) != 1 {
			t.Fatalf("got %v with %d writes, want joined with one", v, len(f.writes()))
		}
		f.basis(t, v, basisDelivered)
	})
	t.Run("another_domain_refused", func(t *testing.T) {
		f := setupTeammate(t)
		noOwner(f)
		f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "domain-b" }), false)
		f.g.Configure(refuseReads)
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenNoOwner)
		f.nothingTaken(t)
	})
}

// Every hidden-chat answer that ends without a join says the chat is hidden.
func TestDirectChatAnswerRefusalNamesTheHiddenChat(t *testing.T) {
	f := hiddenTeammateChat(t)
	f.kmu.Lock()
	f.refusal = "delegation_not_authorized"
	f.kmu.Unlock()
	v := f.join(t, map[string]any{"space": "spaces/AAA"})
	if v["result"] != "permission_missing" || v["message"] != hiddenFact+" "+joinAdminStep {
		t.Fatalf("got %v, want permission_missing naming the hidden chat", v)
	}
	if w := f.writes(); len(w) != 0 {
		t.Errorf("the fake Google received a write: %v", w)
	}
	f.basis(t, v, basisDelivered)
}

// Only that case changes. A refused read keeps START's answer, with no
// members read and no permission asked, unless Google delivered someone
// else's message from that very chat, typed it a direct chat, and the state
// names the identity the join reads.
func TestDirectChatAnswerOnlyADeliveredDirectChat(t *testing.T) {
	for _, row := range []struct {
		name, space, message string
		edit                 func(*testing.T, *teammateFixture)
	}{
		{"nothing_delivered", "spaces/AAA", startRefused, func(*testing.T, *teammateFixture) {}},
		{"delivered_in_a_room", "spaces/room", startRefused, func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/room", "SPACE"), false)
		}},
		{"delivered_in_a_group_chat", "spaces/group", startRefused, func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/group", "GROUP_CHAT"), false)
		}},
		{"delivered_in_another_direct_chat", "spaces/AAA", startRefused, func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/BBB", "DIRECT_MESSAGE"), false)
		}},
		{"only_the_identitys_own_message", "spaces/AAA", startRefused, func(t *testing.T, f *teammateFixture) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.l.Spaces["spaces/AAA"] = &ledger.SpaceState{Kind: "dm"}
			f.l.Messages["spaces/AAA/messages/own"] = &ledger.MessageState{Mine: true}
		}},
		{"state_learned_for_another_account", "spaces/AAA", startRefused, func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
			f.setOwnDomain("users/999", "domain-a")
		}},
		{"refused_with_another_status", "spaces/AAA", "Google answered HTTP 401 UNAUTHENTICATED. Nothing changed.", func(t *testing.T, f *teammateFixture) {
			f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
			f.g.Configure(func(g *fakegoogle.Server) {
				g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 401, Status: "UNAUTHENTICATED"}
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setupTeammate(t)
			f.g.Configure(func(g *fakegoogle.Server) {
				g.Spaces["spaces/BBB"] = &api.Space{Name: "spaces/BBB", SpaceType: "DIRECT_MESSAGE"}
				refuseReads(g)
			})
			row.edit(t, f)
			v := f.join(t, map[string]any{"space": row.space})
			f.today(t, v, "google_unknown", row.message)
			if reads := f.memberReads(); len(reads) != 0 {
				t.Errorf("a members read was made: %q", reads)
			}
			if n := f.mints(); n != 0 {
				t.Errorf("the permission was asked for %d times", n)
			}
		})
	}
}

// refuseSpaceRead gives the join a client whose read of spaces/AAA itself
// Google refuses with 403 PERMISSION_DENIED, as it may refuse every read in
// a hidden chat. The members read is then never made.
func (f *teammateFixture) refuseSpaceRead(t *testing.T) {
	t.Helper()
	h := &http.Client{Transport: teammateTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/v1/spaces/AAA") {
			body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"permission denied"}}`
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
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
}

// Google refuses the space read itself: the delivered evidence decides, and
// no members read is made. A failure that is not Google's refusal never lets
// the delivered evidence speak.
func TestDirectChatAnswerEveryTeammateReadRefused(t *testing.T) {
	t.Run("space_read_refused_teammate_joins", func(t *testing.T) {
		f := hiddenTeammateChat(t)
		f.refuseSpaceRead(t)
		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		if v["result"] != "joined" || len(f.writes()) != 1 {
			t.Fatalf("got %v with %d writes, want joined with one", v, len(f.writes()))
		}
		f.basis(t, v, basisDelivered)
		if reads := f.memberReads(); len(reads) != 0 {
			t.Errorf("a members read was made: %q", reads)
		}
	})
	t.Run("space_read_refused_another_domain", func(t *testing.T) {
		f := setupTeammate(t)
		f.deliver(t, senderAs(teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), func(u *api.User) { u.DomainId = "domain-b" }), false)
		f.g.Configure(refuseReads)
		f.refuseSpaceRead(t)
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
		f.nothingTaken(t)
	})
	t.Run("members_read_fails_unrefused", func(t *testing.T) {
		f := setupTeammate(t)
		f.deliver(t, teammateMessage("spaces/AAA", "DIRECT_MESSAGE"), false)
		f.g.Configure(func(g *fakegoogle.Server) {
			g.MembershipReadError = &fakegoogle.MembershipError{HTTP: 403, Status: "PERMISSION_DENIED"}
			g.MemberListError = &fakegoogle.MembershipError{HTTP: 503, Status: "UNAVAILABLE"}
		})
		f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
		f.nothingTaken(t)
	})
}

// The delivered evidence belongs to the identity that received it. After
// the box changes identity, the evidence another identity received never
// joins a chat with no code.
func TestDirectChatAnswerEvidenceBelongsToItsIdentity(t *testing.T) {
	f := hiddenTeammateChat(t)
	c, err := chat.New(context.Background(), http.DefaultClient, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.SetIdentityUserID("users/999"); err != nil {
		t.Fatal(err)
	}
	f.c = c
	f.s.SetClients(c, f.options.GC)
	f.setOwnDomain("users/999", "domain-a")
	f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
	f.nothingTaken(t)
}

// A state restore never brings the delivered evidence: only inbound, from
// what Google delivered, writes it.
func TestDirectChatAnswerRestoreDropsTheEvidence(t *testing.T) {
	f := setupTeammate(t)
	backup := ledger.New()
	backup.IdentityUserID, backup.IdentityDomainID = fakegoogle.UserID, "domain-a"
	backup.Spaces["spaces/AAA"] = &ledger.SpaceState{Kind: "dm", Wake: "all"}
	backup.Messages["spaces/AAA/messages/hello"] = &ledger.MessageState{}
	raw, err := json.Marshal(backup)
	if err != nil {
		t.Fatal(err)
	}
	var hand map[string]any
	if err = json.Unmarshal(raw, &hand); err != nil {
		t.Fatal(err)
	}
	// What a hand-made backup might try: a teammate's evidence of its own.
	hand["spaces"].(map[string]any)["spaces/AAA"].(map[string]any)["direct_peer"] = map[string]any{"identity": fakegoogle.UserID, "user": "users/1001", "type": "HUMAN", "domain_id": "domain-a"}
	raw, _ = json.Marshal(hand)
	f.s.SetHealth(Health{State: "recovery-required"})
	status, b, _ := f.call(t, "/state", map[string]string{"action": "restore", "ledger": string(raw)})
	if status != 200 {
		t.Fatalf("restore: %d %s", status, shownBody(b))
	}
	f.s.SetHealth(Health{State: "ready"})
	saved, err := os.ReadFile(f.options.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "direct_peer") || !strings.Contains(string(saved), "spaces/AAA") {
		t.Errorf("the restored state kept the backup's evidence or lost the chat")
	}
	f.g.Configure(refuseReads)
	f.today(t, f.join(t, map[string]any{"space": "spaces/AAA"}), "no_owner_yes", hiddenBareForm)
	f.nothingTaken(t)
}

// Inbound records only another person's sender, as Google delivered it:
// the identity's own message records nothing, and an edit or a deletion of
// the teammate's message leaves the record as it was.
func TestDirectChatAnswerInboundRecordsOnlyTheOtherSender(t *testing.T) {
	f := setupTeammate(t)
	p, err := inbound.New(inbound.Options{Config: f.cfg, Ledger: f.l, LedgerMu: f.mu, LedgerPath: f.options.LedgerPath, Chat: f.c, GC: f.options.GC})
	if err != nil {
		t.Fatal(err)
	}
	handle := func(kind string, m *api.Message) {
		t.Helper()
		if _, err := p.Handle(context.Background(), &puller.Event{PubSubID: kind + m.Name, Changes: []puller.Change{{Kind: kind, Space: "spaces/AAA", Message: m}}}); err != nil {
			t.Fatal(err)
		}
	}
	peer := func() *ledger.DirectPeer {
		f.mu.Lock()
		defer f.mu.Unlock()
		if v := f.l.Spaces["spaces/AAA"]; v != nil && v.DirectPeer != nil {
			copied := *v.DirectPeer
			return &copied
		}
		return nil
	}
	own := teammateMessage("spaces/AAA", "DIRECT_MESSAGE")
	own.Name = "spaces/AAA/messages/own"
	own.Sender = &api.User{Name: fakegoogle.UserID, Type: "HUMAN", DomainId: "domain-a"}
	handle("message.created", own)
	if got := peer(); got != nil {
		t.Fatalf("the identity's own message was recorded: %+v", got)
	}
	m := teammateMessage("spaces/AAA", "DIRECT_MESSAGE")
	handle("message.created", m)
	edited := *m
	edited.Text = "edited"
	edited.LastUpdateTime = time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	handle("message.updated", &edited)
	handle("message.deleted", &api.Message{Name: m.Name, Space: m.Space})
	got := peer()
	if got == nil || got.User != "users/1001" || got.Type != "HUMAN" || got.DomainID != "domain-a" || got.Mixed {
		t.Fatalf("record: %+v, want the teammate, not mixed", got)
	}
}
