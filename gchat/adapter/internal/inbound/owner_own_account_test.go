package inbound

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/puller"
	api "google.golang.org/api/chat/v1"
)

// TestChatOwnerOwnAccountAfterACredentialChange: the adapter's state carries
// the identity of its earlier credential, and its new credential, a sign-in
// that names no account, signs in as another account: the mayor's own
// account now. Before any Chat answer has shown that account, a code-shaped
// direct message from it arrives. The mayor's own account is never an owner
// (C4), so the door gets no take from it. Who the adapter is is read at the
// time of the take: while its client cannot vouch for its identity, no
// code-shaped message is taken, whoever sent it; the turn says the box
// could not check it, and one log line records the refusal. Once the
// credential names the identity, or a create response shows it, a take
// from another person is handed to the door as before.
func TestChatOwnerOwnAccountAfterACredentialChange(t *testing.T) {
	for _, tc := range []struct {
		name, sender string
		bind         func(t *testing.T, cf *claimFixture)
		knock        bool
	}{
		{"the mayor's own account, identity carried over", fakegoogle.UserID, func(t *testing.T, cf *claimFixture) {
			must(t, cf.opts.Chat.SetIdentityUserID(identity))
		}, false},
		{"another person, identity carried over", claimSender, func(t *testing.T, cf *claimFixture) {
			must(t, cf.opts.Chat.SetIdentityUserID(identity))
		}, false},
		{"another person, identity named by the credential", claimSender, func(t *testing.T, cf *claimFixture) {
			must(t, cf.opts.Chat.SetCredentialIdentityUserID(fakegoogle.UserID, nil))
		}, true},
		{"another person, identity shown by a create response", claimSender, func(t *testing.T, cf *claimFixture) {
			must(t, cf.opts.Chat.SetIdentityUserID(fakegoogle.UserID))
			cf.google.Configure(func(s *fakegoogle.Server) {
				s.Spaces["spaces/room"] = &api.Space{Name: "spaces/room", SpaceType: "SPACE"}
			})
			if _, _, err := cf.opts.Chat.CreateMessage(context.Background(), "spaces/room", "hello", "", "", false); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cf := setupClaim(t, nil, false)
			cf.door.Answer(func(map[string]string) string { return `{"result":"taken","claim":"` + claimID + `"}` })
			// As the app wires it: inbound reads who it is from its Chat
			// client, which holds the identity the app bound.
			cf.opts.IdentityUserID = ""
			tc.bind(t, cf)
			p, err := New(cf.opts)
			if err != nil {
				t.Fatal(err)
			}
			cf.p = p
			m := dmMessage("own1", claimText)
			m.Sender.Name = tc.sender
			cf.deliver(t, "own1", "message.created", m)
			for _, r := range cf.door.Requests() {
				if r["sender"] == fakegoogle.UserID {
					t.Fatal("the door got a take from the mayor's own account under its new credential")
				}
			}
			if got := len(cf.door.Requests()); got != map[bool]int{false: 0, true: 1}[tc.knock] {
				t.Fatalf("%d takes, want knock=%v", got, tc.knock)
			}
			lines := cf.turn(t, "own1")
			last := lines[len(lines)-1]
			logs := cf.claimLogs(t)
			if len(logs) != 1 {
				t.Fatalf("%d claim lines, want 1", len(logs))
			}
			if tc.knock {
				if last != claimLines["taken"] || logs[0]["refused"] != nil {
					t.Fatalf("a take that knocked: last line %q, log %v", shown(last), logs[0])
				}
			} else {
				if last != claimLines["no_answer"] {
					t.Fatalf("a refused take: last line %q", shown(last))
				}
				if logs[0]["result"] != "no_answer" || logs[0]["refused"] != "identity_unconfirmed" || logs[0]["sender"] != tc.sender || logs[0]["message"] != dmSpace+"/messages/own1" {
					t.Fatalf("a refused take is not recorded: %v", logs[0])
				}
				if strings.Contains(strings.Join(lines, "\n"), "| owner") {
					t.Fatal("a refused take's frame says owner")
				}
			}
			cf.noOwnerInState(t)
			cf.noSecretsLogged(t)
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestChatOwnerCarriedAccountConfirmedOwn(t *testing.T) {
	cf := setupClaim(t, nil, false)
	cf.opts.IdentityUserID = ""
	must(t, cf.opts.Chat.SetIdentityUserID(identity))
	p, err := New(cf.opts)
	must(t, err)
	m := dmMessage("ownwait", claimText)
	m.Sender.Name = identity
	ev := &puller.Event{PubSubID: "ownwait", Changes: []puller.Change{{Kind: "message.created", Message: m, Space: dmSpace, PublishTime: time.Now()}}}
	if out, err := p.Handle(context.Background(), ev); out == puller.Ack || err == nil || cf.l.Changes[m.Name] != nil || m.Text != claimText {
		t.Fatal("unconfirmed account must wait with the original input intact")
	}
	must(t, cf.opts.Chat.SetCredentialIdentityUserID(identity, nil))
	if out, err := p.Handle(context.Background(), ev); out != puller.Ack || err != nil {
		t.Fatalf("confirmed redelivery = %v, %v", out, err)
	}
	_, saved := cf.saved(t)
	c := saved.Changes[m.Name]
	if c == nil || c.Status != "committed" || c.Reason != "own" || c.Event != "" || len(cf.door.Requests()) != 0 || len(cf.gc.Inbound()) != 0 {
		t.Fatal("confirmed own code must commit without a payload, knock or wake")
	}
}

// TestChatOwnerCarriedAccountCodeWaits: the state carries account A and the
// sign-in names no account, so A may be the mayor's own account still, or
// the account of the earlier credential. A code-shaped direct message from
// A is then neither taken as the mayor's own nor knocked: it waits (the
// event is not acknowledged and nothing is recorded). Once the rebuilt
// client vouches for another account, the same event knocks for A.
func TestChatOwnerCarriedAccountCodeWaits(t *testing.T) {
	cf := setupClaim(t, nil, false)
	cf.door.Answer(func(map[string]string) string { return `{"result":"taken","claim":"` + claimID + `"}` })
	cf.opts.IdentityUserID = ""
	must(t, cf.opts.Chat.SetIdentityUserID(identity))
	p, err := New(cf.opts)
	if err != nil {
		t.Fatal(err)
	}
	cf.p = p
	m := dmMessage("prev1", claimText)
	m.Sender.Name = identity
	ev := func() *puller.Event {
		return &puller.Event{PubSubID: "prev1", Changes: []puller.Change{{Kind: "message.created", Message: m, Space: dmSpace, PublishTime: time.Now()}}}
	}
	if out, err := cf.p.Handle(context.Background(), ev()); out == puller.Ack || err == nil {
		t.Fatal("a code from the carried account was taken while the account is not vouched for")
	}
	if c := cf.l.Changes[m.Name]; c != nil {
		t.Fatalf("it was recorded (reason %q)", c.Reason)
	}
	if n := len(cf.door.Requests()); n != 0 {
		t.Fatalf("knocks = %d", n)
	}
	// The app rebuilds with a credential that names another account.
	c, err := chat.New(context.Background(), http.DefaultClient, cf.opts.Config.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	must(t, c.SetCredentialIdentityUserID(fakegoogle.UserID, nil))
	cf.opts.Chat = c
	if cf.p, err = New(cf.opts); err != nil {
		t.Fatal(err)
	}
	if out, err := cf.p.Handle(context.Background(), ev()); out != puller.Ack || err != nil {
		t.Fatalf("redelivery = %v, %v", out, err)
	}
	if got := cf.door.Requests(); len(got) != 1 || got[0]["sender"] != identity {
		t.Fatalf("door lines = %v", got)
	}
	cf.turn(t, "prev1")
}
