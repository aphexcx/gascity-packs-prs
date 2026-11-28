package inbound

import (
	"testing"

	"gchat-adapter/internal/fakes/fakegoogle"
)

// TestChatOwnerOwnAccountAfterACredentialChange: the adapter's state carries
// the identity of its earlier credential, and its new credential, a sign-in
// that names no account, signs in as another account: the mayor's own
// account now. Before any Chat answer has shown that account, a code-shaped
// direct message from it arrives. The mayor's own account is never an owner
// (C4), so the door gets no take from it.
func TestChatOwnerOwnAccountAfterACredentialChange(t *testing.T) {
	cf := setupClaim(t, nil, false)
	cf.door.Answer(func(map[string]string) string { return `{"result":"taken","claim":"` + claimID + `"}` })
	// As the app wires it: inbound reads who it is from its Chat client, and
	// the client holds the identity the state carried over.
	cf.opts.IdentityUserID = ""
	if err := cf.opts.Chat.SetIdentityUserID(identity); err != nil {
		t.Fatal(err)
	}
	p, err := New(cf.opts)
	if err != nil {
		t.Fatal(err)
	}
	cf.p = p
	m := dmMessage("own1", claimText)
	m.Sender.Name = fakegoogle.UserID // the account the new credential signs in as
	cf.deliver(t, "own1", "message.created", m)
	for _, r := range cf.door.Requests() {
		if r["sender"] == fakegoogle.UserID {
			t.Fatal("the door got a take from the mayor's own account under its new credential")
		}
	}
}
