package keyholder

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"teams-adapter/internal/fakes/fakekeyholder"
)

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestTokenIsServedForTheGraphScopes(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c, err := New(kh.Socket)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	tok, err := c.Token(ctx(t), GraphScopes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.AccessToken, "fake-access-") {
		t.Fatalf("access token %q", tok.AccessToken)
	}
	if tok.ExpiresAt.Before(before.Add(59*time.Minute)) || tok.ExpiresAt.After(time.Now().Add(61*time.Minute)) {
		t.Fatalf("expires_at %v is not the key holder's milliseconds since the epoch", tok.ExpiresAt)
	}
	asked := kh.Scopes()
	if len(asked) != 1 || !slices.Equal(asked[0], GraphScopes) {
		t.Fatalf("asked for %v, want %v", asked, GraphScopes)
	}
}

func TestGraphScopesAreTheDesignsThreeAndNoSignInScope(t *testing.T) {
	want := []string{
		"https://graph.microsoft.com/Chat.Read",
		"https://graph.microsoft.com/ChatMessage.Send",
		"https://graph.microsoft.com/User.Read",
	}
	if !slices.Equal(GraphScopes, want) {
		t.Fatalf("GraphScopes = %v, want %v", GraphScopes, want)
	}
	for _, s := range GraphScopes {
		if strings.Contains(s, "offline_access") {
			t.Fatalf("offline_access belongs to the key holder's sign-in, not the adapter: %v", GraphScopes)
		}
	}
}

// The box's Microsoft key holder's refusals (bx-1vgw), each permanent, and a
// code it may add later, which is permanent by its 4xx status alone.
func TestA4xxRefusalWithACodeIsPermanent(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c, _ := New(kh.Socket)
	for _, a := range []fakekeyholder.Answer{
		{Status: 409, Code: "not_signed_in"},
		{Status: 401, Code: "sign_in_lapsed"},
		{Status: 403, Code: "scope_not_granted"},
		{Status: 403, Code: "scope_not_allowed"},
		{Status: 400, Code: "token_refused"},
		{Status: 400, Code: "a_code_added_later"},
	} {
		kh.Answer(a)
		_, err := c.Token(ctx(t), GraphScopes)
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("%+v: error %v is not a Refusal", a, err)
		}
		if !refusal.Permanent() || !Permanent(err) {
			t.Fatalf("%+v: not permanent", a)
		}
		if refusal.Code != a.Code || refusal.Status != a.Status {
			t.Fatalf("refusal %+v for %+v", refusal, a)
		}
		if strings.Contains(err.Error(), "scripted refusal") {
			t.Fatalf("the key holder's detail leaked into the error: %v", err)
		}
	}
}

func TestOutagesAndUncodedAnswersAreTransient(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c, _ := New(kh.Socket)
	for _, a := range []fakekeyholder.Answer{
		{Status: 502, Code: "endpoint_unavailable"},
		{Status: 500, Code: "grant_rejected"},
		{Status: 503},
		{Status: 400},
		{Status: 429, Code: "rate_limited"},
		{Status: 408, Code: "timeout"},
		{Body: `{"access_token": ""}`},
		{Body: `not json`},
		{Body: `{"access_token": "t", "expires_at": 0}`},
	} {
		kh.Answer(a)
		_, err := c.Token(ctx(t), GraphScopes)
		if err == nil {
			t.Fatalf("%+v: no error", a)
		}
		if Permanent(err) {
			t.Fatalf("%+v: %v counted as permanent", a, err)
		}
	}
}

func TestAMissingSocketIsNamedPlainly(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "teams-kh-missing-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "absent.sock")
	c, err := New(socket)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Token(ctx(t), GraphScopes)
	if err == nil || Permanent(err) {
		t.Fatalf("missing socket: %v", err)
	}
	want := "no key holder socket at " + socket + " (TEAMS_KEYHOLDER_SOCKET): it does not exist"
	if err.Error() != want {
		t.Fatalf("error %q, want %q", err, want)
	}
	if _, err := c.Info(ctx(t)); err == nil || err.Error() != want {
		t.Fatalf("info error %v, want %q", err, want)
	}
}

func TestASocketNobodyListensOnIsNamedToo(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "teams-kh-dead-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "dead.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	c, _ := New(socket)
	_, err = c.Token(ctx(t), GraphScopes)
	if err == nil || Permanent(err) || !strings.Contains(err.Error(), "key holder at "+socket+" is not answering") {
		t.Fatalf("dead socket: %v", err)
	}
}

func TestEmptySocketIsRefusedAtConstruction(t *testing.T) {
	if _, err := New("  "); err == nil || !strings.Contains(err.Error(), "TEAMS_KEYHOLDER_SOCKET") {
		t.Fatalf("New(blank) = %v", err)
	}
}

func TestInfoReadsTheKeyHoldersAccountOfTheSignIn(t *testing.T) {
	kh := fakekeyholder.Start(t)
	c, _ := New(kh.Socket)
	yes, no := true, false
	for _, tc := range []struct {
		reply map[string]any
		want  Info
	}{
		{map[string]any{"signed_in": true, "client_id": "example-client", "tenant": "example-tenant",
			"scopes":  []string{"offline_access", "User.Read", "Chat.Read", "ChatMessage.Send"},
			"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}, "lapsed": nil},
			Info{SignedIn: &yes, ClientID: "example-client", Tenant: "example-tenant", Subject: "agent@example.com", SubjectID: "example-user-id"}},
		{map[string]any{"signed_in": false, "client_id": "example-client", "tenant": "example-tenant", "subject": nil,
			"lapsed": map[string]any{"at": "2030-01-02T03:00:00Z", "error": "invalid_grant"}},
			Info{SignedIn: &no, ClientID: "example-client", Tenant: "example-tenant", LapsedAt: "2030-01-02T03:00:00Z", LapsedError: "invalid_grant"}},
		{map[string]any{"subject": map[string]any{"id": "example-user-id"}},
			Info{Subject: "example-user-id", SubjectID: "example-user-id"}},
		{map[string]any{"subject": "agent@example.com"}, Info{Subject: "agent@example.com"}},
		{map[string]any{}, Info{}},
	} {
		kh.SetInfo(tc.reply)
		info, err := c.Info(ctx(t))
		if err != nil {
			t.Fatalf("%v: %v", tc.reply, err)
		}
		same := (info.SignedIn == nil) == (tc.want.SignedIn == nil) && (info.SignedIn == nil || *info.SignedIn == *tc.want.SignedIn)
		info.SignedIn, tc.want.SignedIn = nil, nil
		if !same || info != tc.want {
			t.Fatalf("%v: info %+v, want %+v", tc.reply, info, tc.want)
		}
	}
	kh.SetInfo(map[string]any{"subject": 7})
	if _, err := c.Info(ctx(t)); err == nil {
		t.Fatal("a malformed subject was accepted")
	}
}

func TestExplainPutsEachCodeInPlainWords(t *testing.T) {
	for code, want := range map[string]string{
		"not_signed_in":         "no account is signed in",
		"sign_in_lapsed":        "sign the account in again",
		"scope_not_granted":     "the consent is missing",
		"scope_not_allowed":     "adds it to the box's own list",
		"scope_exceeds_setting": "wider than the box's own list",
		"token_refused":         "check the app registration",
		"endpoint_unavailable":  "could not reach Microsoft",
		"":                      "gave no reason",
		"some_new_code":         "own log says why",
	} {
		if got := Explain(code); !strings.Contains(got, want) {
			t.Errorf("Explain(%q) = %q, want it to say %q", code, got, want)
		}
	}
}
