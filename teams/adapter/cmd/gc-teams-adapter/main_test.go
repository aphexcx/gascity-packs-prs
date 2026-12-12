package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/fakes/fakekeyholder"
)

// fakeGraph answers GET /v1.0/me and counts every request.
func fakeGraph(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1.0/me" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer fake-access-") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func envOf(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func runCheck(t *testing.T, values map[string]string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"auth", "--check"}, &out, &errOut, envOf(values))
	return code, out.String() + errOut.String()
}

const meBody = `{"id":"example-user-id","userPrincipalName":"agent@example.com"}`

func TestAuthCheckPrintsTheSignedInUsersIDAndPrincipalName(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": "example-tenant",
		"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	graph, calls := fakeGraph(t, 200, meBody)
	code, out := runCheck(t, map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "TEAMS_GRAPH_API_BASE": graph.URL, "HOME": t.TempDir()})
	want := "ready\nid: example-user-id\nprincipal name: agent@example.com\nclient id: example-client\ntenant: example-tenant\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, output %q; want 0, %q", code, out, want)
	}
	if calls.Load() != 1 || kh.Mints() != 1 {
		t.Fatalf("graph calls %d, mints %d", calls.Load(), kh.Mints())
	}
}

func TestAuthCheckSaysWhenTheKeyHolderReportsNoApp(t *testing.T) {
	kh := fakekeyholder.Start(t)
	graph, _ := fakeGraph(t, 200, meBody)
	code, out := runCheck(t, map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "TEAMS_GRAPH_API_BASE": graph.URL, "HOME": t.TempDir()})
	if code != 0 || !strings.HasSuffix(out, "client id: not reported by the key holder\ntenant: not reported by the key holder\n") {
		t.Fatalf("exit %d, output %q", code, out)
	}
}

func TestAuthCheckPutsTheKeyHoldersCodeInPlainWords(t *testing.T) {
	kh := fakekeyholder.Start(t)
	graph, calls := fakeGraph(t, 200, meBody)
	values := map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "TEAMS_GRAPH_API_BASE": graph.URL, "HOME": t.TempDir()}
	for _, tc := range []struct {
		answer fakekeyholder.Answer
		want   string
	}{
		{fakekeyholder.Answer{Status: 401, Code: "sign_in_lapsed"},
			"needs-sign-in: the key holder refused with sign_in_lapsed: Microsoft refused the saved sign-in: it lapsed, was revoked, or its consent was removed; sign the account in again through the box's key holder\n"},
		{fakekeyholder.Answer{Status: 409, Code: "not_signed_in"},
			"needs-sign-in: the key holder refused with not_signed_in: no account is signed in to Teams on this box yet; the operator signs it in through the box's key holder\n"},
		{fakekeyholder.Answer{Status: 403, Code: "scope_not_granted"},
			"needs-sign-in: the key holder refused with scope_not_granted: Microsoft did not grant a permission this pack asks for (Chat.Read, ChatMessage.Send, User.Read): the consent is missing; sign in again and consent to them\n"},
		{fakekeyholder.Answer{Status: 400, Code: "token_refused"},
			"needs-sign-in: the key holder refused with token_refused: Microsoft refused the app's request; the key holder's log has Microsoft's code; check the app registration the key holder signs in through\n"},
		{fakekeyholder.Answer{Status: 502, Code: "endpoint_unavailable"},
			"initializing: the key holder answered HTTP 502 with endpoint_unavailable: the key holder could not reach Microsoft; the adapter tries again\n"},
		{fakekeyholder.Answer{Status: 503},
			"initializing: the key holder answered HTTP 503 with no code: the key holder gave no reason\n"},
	} {
		kh.Answer(tc.answer)
		code, out := runCheck(t, values)
		if code != 1 || out != tc.want {
			t.Errorf("%+v: exit %d, output %q; want 1, %q", tc.answer, code, out, tc.want)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("Graph was called %d times without a token", calls.Load())
	}
}

func TestAuthCheckNamesAMissingSocketAndAGraphRefusal(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "teams-main-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	missing := filepath.Join(dir, "absent.sock")
	code, out := runCheck(t, map[string]string{"TEAMS_KEYHOLDER_SOCKET": missing, "HOME": dir})
	if want := "initializing: no key holder socket at " + missing + " (TEAMS_KEYHOLDER_SOCKET): it does not exist\n"; code != 1 || out != want {
		t.Fatalf("exit %d, output %q; want 1, %q", code, out, want)
	}
	kh := fakekeyholder.Start(t)
	graph, _ := fakeGraph(t, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"detail"}}`)
	code, out = runCheck(t, map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "TEAMS_GRAPH_API_BASE": graph.URL, "HOME": dir})
	if want := "the key holder served a token, but Microsoft Graph /me: HTTP 401 InvalidAuthenticationToken\n"; code != 1 || out != want {
		t.Fatalf("exit %d, output %q; want 1, %q", code, out, want)
	}
}

func TestAuthWithoutCheckPointsAtTheKeyHolder(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"auth"}, &out, &errOut, envOf(nil))
	if code != 2 || !strings.Contains(errOut.String(), "The box's key holder signs the account in") {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
}

func TestAMissingKeyIsNamedByEveryVerb(t *testing.T) {
	for _, args := range [][]string{{"serve"}, {"auth", "--check"}} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), args, &out, &errOut, envOf(map[string]string{"HOME": t.TempDir()}))
		if code != 1 || !strings.Contains(errOut.String(), "missing required key TEAMS_KEYHOLDER_SOCKET") {
			t.Fatalf("%v: exit %d, stderr %q", args, code, errOut.String())
		}
	}
}

func get(t *testing.T, socket, path string) (*http.Response, map[string]any) {
	t.Helper()
	c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	res, err := c.Get("http://teams" + path)
	if err != nil {
		return nil, nil
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res, body
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type mails struct {
	mu  sync.Mutex
	all []string
}

func (m *mails) send(_ context.Context, agent, subject, _, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.all = append(m.all, agent+" "+subject)
	return nil
}

func (m *mails) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.all)
}

// A box with the pack and no sign-in yet: the service is up, health says
// needs-sign-in, one notice goes out however often the key holder refuses,
// and the first token makes it ready, with no restart and no Graph call.
func TestServeWithoutASignInStaysUpWithOneNoticeAndRecovers(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.Answer(fakekeyholder.Answer{Status: 409, Code: "not_signed_in"})
	kh.SetInfo(map[string]any{"signed_in": false, "client_id": "example-client", "tenant": "example-tenant", "subject": nil})
	_, graphCalls := fakeGraph(t, 200, meBody)
	dir, err := os.MkdirTemp("/tmp", "teams-serve-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "svc.sock")
	sent := &mails{}
	cfg := mustConfig(t, map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "GC_SERVICE_SOCKET": socket,
		"TEAMS_STATE_FILE": filepath.Join(dir, "state.json")})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), sent.send, 20*time.Millisecond)
	}()
	eventually(t, "needs-sign-in on /healthz after five refusals", func() bool {
		res, body := get(t, socket, "/healthz")
		return res != nil && res.StatusCode == 200 && body["state"] == "needs-sign-in" && kh.Mints() >= 5
	})
	if sent.count() != 1 || sent.all[0] != "mayor teams: credentials" {
		t.Fatalf("notices %v after %d refusals; want exactly one to mayor", sent.all, kh.Mints())
	}
	// Before any sign-in, status already shows which app and tenant the box
	// signs in through, as the key holder reports them.
	if _, status := get(t, socket, "/status"); status["refusal"] != "not_signed_in" ||
		status["client_id"] != "example-client" || status["tenant"] != "example-tenant" {
		t.Fatalf("status before sign-in %v", status)
	}
	select {
	case err := <-done:
		t.Fatalf("serve stopped while waiting for a sign-in: %v", err)
	default:
	}
	// The operator signs in: the key holder now names the account and mints.
	kh.SetInfo(map[string]any{"signed_in": true, "client_id": "example-client", "tenant": "example-tenant",
		"subject": map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}})
	kh.Mint()
	eventually(t, "ready on /healthz", func() bool {
		res, body := get(t, socket, "/healthz")
		return res != nil && body["state"] == "ready" && res.Header.Get("X-GC-Health") == "ok"
	})
	_, status := get(t, socket, "/status")
	if status["subject"] != "agent@example.com" || status["client_id"] != "example-client" {
		t.Fatalf("status %v", status)
	}
	if sent.count() != 1 {
		t.Fatalf("recovery sent a notice: %v", sent.all)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve returned %v at shutdown", err)
	}
	if graphCalls.Load() != 0 {
		t.Fatalf("serve called Graph %d times", graphCalls.Load())
	}
}

// The production path: run serve, which mails through GC_BIN.
func TestServeMailsTheNoticeWithGCMail(t *testing.T) {
	kh := fakekeyholder.Start(t)
	kh.Answer(fakekeyholder.Answer{Status: 409, Code: "not_signed_in"})
	dir, err := os.MkdirTemp("/tmp", "teams-serve-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	log := filepath.Join(dir, "mail.log")
	gc := filepath.Join(dir, "gc")
	if err := os.WriteFile(gc, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> \""+log+"\"\nprintf '\\n' >> \""+log+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", gc)
	socket := filepath.Join(dir, "svc.sock")
	values := map[string]string{"TEAMS_KEYHOLDER_SOCKET": kh.Socket, "GC_SERVICE_SOCKET": socket,
		"TEAMS_STATE_FILE": filepath.Join(dir, "state.json"), "TEAMS_AGENT": "ops"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- run(ctx, []string{"serve"}, io.Discard, &stderr, envOf(values)) }()
	eventually(t, "one mail", func() bool {
		raw, _ := os.ReadFile(log)
		return strings.Count(string(raw), "\n") == 1
	})
	raw, _ := os.ReadFile(log)
	fields := strings.Split(strings.TrimSuffix(string(raw), "|\n"), "|")
	if len(fields) != 9 || fields[0] != "mail" || fields[1] != "send" || fields[2] != "ops" || fields[3] != "--dedup" ||
		!strings.HasPrefix(fields[4], "teams:credentials:") || fields[6] != "teams: credentials" || !strings.Contains(fields[8], "not_signed_in") {
		t.Fatalf("mail argv %q", fields)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("serve exit %d: %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "fake-access") {
		t.Fatal("a token reached the log")
	}
}

func mustConfig(t *testing.T, values map[string]string) config.Config {
	t.Helper()
	cfg, err := config.Load(envOf(values))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
