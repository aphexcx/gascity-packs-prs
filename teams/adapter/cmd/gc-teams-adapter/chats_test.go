package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"teams-adapter/internal/fakes/fakegraph"
	"teams-adapter/internal/fakes/fakekeyholder"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/outbound"
	"teams-adapter/internal/token"
)

const (
	scopeRead   = "https://graph.microsoft.com/Chat.Read"
	scopeCreate = "https://graph.microsoft.com/Chat.Create"
	scopeAdd    = "https://graph.microsoft.com/ChatMember.ReadWrite"
	// The standing request, to the byte. A box without the new permissions
	// must never see another one.
	standingRequest = `{"scopes":["https://graph.microsoft.com/Chat.Read","https://graph.microsoft.com/ChatMessage.Send","https://graph.microsoft.com/User.Read"]}`
	groupChat       = "19:cf66807577b149cca1b7af0c32eec122@thread.v2"
)

func startChatBox(t *testing.T) (*box, *fakegraph.Graph) {
	t.Helper()
	t.Parallel()
	g := &fakegraph.Graph{}
	return startBox(t, g.ServeHTTP), g
}

// verb runs a real pack command and keeps its two outputs apart.
func (b *box) verb(name string, args ...string) (stdout, stderr string, code int) {
	b.t.Helper()
	pack, _ := filepath.Abs("../../..")
	cmd := exec.Command("sh", append([]string{filepath.Join(pack, "commands", name+".sh")}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GC_CITY_NAME=test", "GC_API_BASE_URL=" + b.proxy.URL, "GC_PACK_DIR=" + pack}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	_ = cmd.Run()
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// example is Microsoft's request as this box would send it: to this Graph,
// with the box's own account in place of the example's first member.
func (b *box) example(name string) map[string]any {
	b.t.Helper()
	v := fakegraph.Example(b.t, name+".request")
	if members, ok := v["members"].([]any); ok {
		members[0].(map[string]any)["user@odata.bind"] = "https://graph.microsoft.com/v1.0/users('example-user-id')"
	}
	raw, _ := json.Marshal(v)
	var out map[string]any
	if err := json.Unmarshal(bytes.ReplaceAll(raw, []byte("https://graph.microsoft.com/"), []byte(b.graph.URL+"/")), &out); err != nil {
		b.t.Fatal(err)
	}
	return out
}

var userOf = regexp.MustCompile(`users(?:\('|/)([^')]+)`)

// outsider is the example's member of another company, as --outsider takes it.
func outsider(t *testing.T, member any) string {
	t.Helper()
	m := member.(map[string]any)
	return userOf.FindStringSubmatch(m["user@odata.bind"].(string))[1] + "/" + m["tenantId"].(string)
}

func (b *box) federated() string {
	b.t.Helper()
	return outsider(b.t, fakegraph.Example(b.t, "start-one-to-one-with-outsider.request")["members"].([]any)[1])
}

// asked returns the token requests made after the first n.
func (b *box) asked(n int) string { return strings.Join(b.kh.Bodies()[n:], "\n") }

func only(scope string) string { return `{"scopes":["` + scope + `"]}` }

func TestMembersListsIDsAndMarksOtherCompanies(t *testing.T) {
	b, g := startChatBox(t)
	theirs := fakegraph.Example(t, "members.response")["value"].([]any)[0].(map[string]any)
	g.SetMembers([]any{
		map[string]any{"displayName": "Agent", "userId": "example-user-id", "tenantId": "example-own", "email": "agent@example.com", "roles": []string{"owner"}},
		map[string]any{"displayName": "Alex", "userId": "example-alex", "tenantId": "example-own", "roles": []string{}},
		map[string]any{"displayName": "Visitor", "userId": "example-visitor", "tenantId": "example-own", "roles": []string{"guest"}},
		theirs,
		map[string]any{"displayName": "Eve\nexample-alex\texample-own\town", "userId": nil, "tenantId": nil},
	})
	n := b.kh.Mints()
	out, errOut, code := b.verb("members", "--conversation-id", groupChat)
	want := "USER ID\tCOMPANY ID\tCOMPANY\tMAIL\tNAME\n" +
		"example-user-id\texample-own\town\tagent@example.com\t\"Agent\"\n" +
		"example-alex\texample-own\town\t-\t\"Alex\"\n" +
		"example-visitor\texample-own\town, guest\t-\t\"Visitor\"\n" +
		fmt.Sprintf("%s\t%s\tanother\tMeganB@contoso.com\t\"Megan Bowen\"\n", theirs["userId"], theirs["tenantId"]) +
		"-\t-\tnot known\t-\t\"Eve\\nexample-alex\\texample-own\\town\"\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("exit %d, stderr %q\n got %q\nwant %q", code, errOut, out, want)
	}
	if got := b.asked(n); got != only(scopeRead) {
		t.Errorf("asked the key holder for %s", got)
	}
	if len(g.Calls()) != 0 {
		t.Error("a listing changed something")
	}
}

// The key holder's tenant is the app registration's, which can be another
// company. Without the account's own row nobody is called own or another.
func TestMembersWithoutTheAccountsCompanyMarksNobody(t *testing.T) {
	own := map[string]any{"displayName": "Agent", "userId": "example-user-id", "tenantId": "example-home"}
	noCompany := map[string]any{"displayName": "Agent", "userId": "example-user-id"}
	for name, c := range map[string]struct {
		account map[string]any
		subject any
	}{
		"the account's row has no company": {noCompany, map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}},
		"the account is not in the list":   {nil, map[string]any{"id": "example-user-id", "user_principal_name": "agent@example.com"}},
		"the key holder names no user id":  {own, "agent@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			b, g := startChatBox(t)
			b.kh.SetInfo(map[string]any{"signed_in": true, "tenant": "example-app", "subject": c.subject})
			b.stop()
			b.start()
			list := []any{
				map[string]any{"displayName": "Stranger", "userId": "example-stranger", "tenantId": "example-app"},
				map[string]any{"displayName": "Colleague", "userId": "example-colleague", "tenantId": "example-home"},
			}
			if c.account != nil {
				list = append(list, c.account)
			}
			g.SetMembers(list)
			out, errOut, code := b.verb("members", "--conversation-id", groupChat)
			if code != 0 || strings.Contains(out, "\town") || strings.Contains(out, "\tanother") || strings.Count(out, "\tnot known\t") != len(list) {
				t.Errorf("exit %d %q\n%s", code, errOut, out)
			}
		})
	}
}

func TestMembersReadsEveryPageAndNeverFollowsAnotherAddress(t *testing.T) {
	t.Parallel()
	var b *box
	next := "/v1.0/chats/" + groupChat + "/members?$skiptoken=2"
	b = startBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"displayName": "One", "userId": "one"}},
				"@odata.nextLink": b.graph.URL + next})
			return
		}
		io.WriteString(w, `{"value":[{"displayName":"Two","userId":"two"}]}`)
	})
	if out, _, code := b.verb("members", "--conversation-id", groupChat); code != 0 || !strings.Contains(out, `"One"`) || !strings.Contains(out, `"Two"`) {
		t.Errorf("a page is missing: exit %d %q", code, out)
	}
	next = "/v1.0/elsewhere?$skiptoken=2"
	if out, errOut, code := b.verb("members", "--conversation-id", groupChat); code != 1 || out != "" || !strings.Contains(errOut, "incomplete") {
		t.Errorf("another address: exit %d %q %q", code, out, errOut)
	}
}

func TestStartOneToOneWithAnOutsiderIsMicrosoftsExample(t *testing.T) {
	b, g := startChatBox(t)
	n := b.kh.Mints()
	out, errOut, code := b.verb("start-chat", "--outsider", b.federated())
	if want := fakegraph.Example(t, "start-one-to-one-with-outsider.response")["id"].(string) + "\n"; code != 0 || out != want {
		t.Fatalf("exit %d, %q %q; want the chat id %q alone", code, out, errOut, want)
	}
	if !strings.Contains(errOut, "Idempotency key: ") {
		t.Errorf("no key to ask again with: %q", errOut)
	}
	calls := g.Calls()
	if len(calls) != 1 || calls[0].Path != "/v1.0/chats" || !reflect.DeepEqual(calls[0].Body, b.example("start-one-to-one-with-outsider")) {
		t.Errorf("not Microsoft's example 7: %v", calls)
	}
	if got := b.asked(n); got != only(scopeCreate) {
		t.Errorf("asked the key holder for %s", got)
	}
}

// The page promises the existing chat back, and shows only 201.
func TestAnExistingOneToOneChatIsAResult(t *testing.T) {
	b, g := startChatBox(t)
	g.Answer(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"id":"19:existing@unq.gbl.spaces"}`) })
	if out, errOut, code := b.verb("start-chat", "--member", "alex@contoso.com"); code != 0 || out != "19:existing@unq.gbl.spaces\n" {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
}

func TestStartOneToOneBySignInName(t *testing.T) {
	b, g := startChatBox(t)
	if out, errOut, code := b.verb("start-chat", "--member", "alex@contoso.com"); code != 0 {
		t.Fatalf("exit %d, %q %q", code, out, errOut)
	}
	if calls := g.Calls(); len(calls) != 1 || !reflect.DeepEqual(calls[0].Body, b.example("start-one-to-one-by-sign-in-name")) {
		t.Errorf("not Microsoft's example 5: %v", calls)
	}
	// A quote and a hash stay inside the name.
	if out, errOut, code := b.verb("start-chat", "--member", "pat.o'neil#1@contoso.com"); code != 0 {
		t.Fatalf("exit %d, %q %q", code, out, errOut)
	}
	bound := g.Calls()[1].Body["members"].([]any)[1].(map[string]any)["user@odata.bind"]
	if want := b.graph.URL + "/v1.0/users('pat.o%27%27neil%231@contoso.com')"; bound != want {
		t.Errorf("bound %q, want %q", bound, want)
	}
}

func TestStartGroupIsMicrosoftsExample(t *testing.T) {
	b, g := startChatBox(t)
	out, errOut, code := b.verb("start-chat", "--name", "Group chat title", "--member", "alex@contoso.com", "--outsider", b.federated())
	if want := fakegraph.Example(t, "start-group.response")["id"].(string) + "\n"; code != 0 || out != want {
		t.Fatalf("exit %d, %q %q; want %q", code, out, errOut, want)
	}
	want := b.example("start-group")
	want["members"].([]any)[1] = b.example("start-one-to-one-by-sign-in-name")["members"].([]any)[1]
	want["members"].([]any)[2] = b.example("start-one-to-one-with-outsider")["members"].([]any)[1]
	if calls := g.Calls(); len(calls) != 1 || !reflect.DeepEqual(calls[0].Body, want) {
		t.Fatalf("not Microsoft's example 2: %v", calls)
	}
	// Without a name there is no topic, and --group makes a group of two.
	if _, errOut, code := b.verb("start-chat", "--group", "--member", "alex@contoso.com"); code != 0 {
		t.Fatalf("exit %d, %q", code, errOut)
	}
	body := g.Calls()[1].Body
	if _, named := body["topic"]; named || body["chatType"] != "group" || len(body["members"].([]any)) != 2 {
		t.Errorf("a group of two without a name: %v", body)
	}
}

// lost are the answers that leave a start or an add in doubt.
var lost = map[string]http.HandlerFunc{
	"broken connection": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	"HTTP 503":          func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) },
	"HTTP 408":          func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(408) },
	"HTTP 302": func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/v1.0/chats")
		w.WriteHeader(302)
	},
}

func TestALostGroupStartIsNeverSentAgain(t *testing.T) {
	t.Parallel()
	answers := map[string]http.HandlerFunc{"no id": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201); io.WriteString(w, `{}`) }}
	for name, h := range lost {
		answers[name] = h
	}
	for name, h := range answers {
		t.Run(name, func(t *testing.T) {
			b, g := startChatBox(t)
			g.Answer(h)
			start := []string{"--idempotency-key", "k", "--member", "alex@contoso.com", "--member", "sam@contoso.com"}
			for round := range 3 {
				if round == 1 {
					g.Answer(nil)
				} else if round == 2 {
					b.stop()
					b.start()
				}
				out, errOut, code := b.verb("start-chat", start...)
				for _, words := range []string{"outcome is unknown", "second group", "look in Teams"} {
					if code != 1 || out != "" || !strings.Contains(errOut, words) {
						t.Fatalf("round %d: exit %d %q %q, want %q", round, code, out, errOut, words)
					}
				}
			}
			if n := len(g.Calls()); n != 1 {
				t.Fatalf("asked Microsoft %d times for one group", n)
			}
		})
	}
}

func TestALostOneToOneStartIsAskedAgainOnlyByTheCaller(t *testing.T) {
	b, g := startChatBox(t)
	g.Answer(lost["broken connection"])
	start := []string{"--idempotency-key", "k", "--member", "alex@contoso.com"}
	_, errOut, code := b.verb("start-chat", start...)
	if code != 1 || !strings.Contains(errOut, "outcome is unknown") || !strings.Contains(errOut, "run the same command again") || len(g.Calls()) != 1 {
		t.Fatalf("exit %d after %d calls: %q", code, len(g.Calls()), errOut)
	}
	g.Answer(nil)
	if out, errOut, code := b.verb("start-chat", start...); code != 0 || !strings.HasPrefix(out, "19:") || len(g.Calls()) != 2 {
		t.Fatalf("exit %d after %d calls: %q %q", code, len(g.Calls()), out, errOut)
	}
}

func TestTheSameKeyGivesTheStartedChatBack(t *testing.T) {
	b, g := startChatBox(t)
	start := []string{"--idempotency-key", "k", "--name", "Plans", "--member", "alex@contoso.com", "--member", "sam@contoso.com"}
	first, errOut, code := b.verb("start-chat", start...)
	if code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	b.stop()
	b.start()
	if again, _, code := b.verb("start-chat", start...); code != 0 || again != first || len(g.Calls()) != 1 {
		t.Fatalf("exit %d, %q after %q, %d calls", code, again, first, len(g.Calls()))
	}
	for _, other := range [][]string{
		{"--idempotency-key", "k", "--name", "Other", "--member", "alex@contoso.com", "--member", "sam@contoso.com"},
		{"--idempotency-key", "k", "--member", "alex@contoso.com"},
	} {
		if _, errOut, code := b.verb("start-chat", other...); code != 1 || !strings.Contains(errOut, "belongs to another") {
			t.Errorf("exit %d %q", code, errOut)
		}
	}
	if _, errOut, code := b.verb("add-member", "--conversation-id", groupChat, "--idempotency-key", "k", "--member", "alex@contoso.com"); code != 1 || !strings.Contains(errOut, "belongs to another") {
		t.Errorf("exit %d %q", code, errOut)
	}
	if len(g.Calls()) != 1 {
		t.Error("a taken key reached Microsoft")
	}
}

// The command can give up while Microsoft still works on the request.
func TestAnAnswerAfterTheCallerLeftIsKept(t *testing.T) {
	b, g := startChatBox(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	g.Answer(func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		created(w, "19:late@thread.v2")
	})
	payload := `{"idempotency_key":"k","people":[{"sign_in_name":"alex@contoso.com"},{"sign_in_name":"sam@contoso.com"}],"group":true}`
	ctx, leave := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, b.proxy.URL+proxyPath+"/commands/start-chat", strings.NewReader(payload))
	req.Header.Set("X-GC-Request", "1")
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		leave()
		t.Fatal("the start never reached Graph")
	}
	leave()
	<-gone
	time.Sleep(50 * time.Millisecond) // let the service see the caller leave
	close(release)
	out, errOut, code := b.verb("start-chat", "--idempotency-key", "k", "--member", "alex@contoso.com", "--member", "sam@contoso.com")
	if code != 0 || out != "19:late@thread.v2\n" || len(g.Calls()) != 1 {
		t.Fatalf("exit %d after %d calls: %q %q", code, len(g.Calls()), out, errOut)
	}
}

func TestAClearRefusalStartsNothingAndFreesTheKey(t *testing.T) {
	b, g := startChatBox(t)
	start := []string{"--idempotency-key", "k", "--name", "Plans", "--member", "robin@example.net", "--member", "sam@contoso.com"}
	for _, c := range []struct {
		status int
		words  []string
	}{
		{404, []string{"HTTP 404", "NotFound", "No such user", "nothing was started", "--outsider"}},
		{400, []string{"HTTP 400", "nothing was started"}},
		{401, []string{"HTTP 401", "nothing was started"}},
		{403, []string{"HTTP 403", "NotFound", "No such user", "nothing was started"}},
		{429, []string{"HTTP 429", "7s", "nothing was started"}},
	} {
		g.Answer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(c.status)
			io.WriteString(w, `{"error":{"code":"NotFound","message":"No such user"}}`)
		})
		calls := len(g.Calls())
		out, errOut, code := b.verb("start-chat", start...)
		if code != 1 || out != "" || len(g.Calls()) != calls+1 {
			t.Errorf("%d: exit %d %q, %d calls", c.status, code, out, len(g.Calls())-calls)
		}
		for _, w := range c.words {
			if !strings.Contains(errOut, w) {
				t.Errorf("%d: %q lacks %q", c.status, errOut, w)
			}
		}
	}
	g.Answer(nil)
	if out, errOut, code := b.verb("start-chat", start...); code != 0 || !strings.HasPrefix(out, "19:") {
		t.Errorf("the key stayed taken: exit %d %q", code, errOut)
	}
}

// Microsoft lists no error answers for a start. Only the answers that surely
// come before any work free the key.
func TestAnUnclearRefusalKeepsTheKey(t *testing.T) {
	t.Parallel()
	for _, status := range []int{405, 409, 410, 412, 422, 423, 424, 499} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			b, g := startChatBox(t)
			for _, args := range [][]string{
				{"start-chat", "--idempotency-key", "start", "--member", "alex@contoso.com", "--member", "sam@contoso.com"},
				{"add-member", "--idempotency-key", "add", "--conversation-id", groupChat, "--member", "alex@contoso.com"},
			} {
				g.Answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
				calls := len(g.Calls())
				for round := range 2 {
					_, errOut, code := b.verb(args[0], args[1:]...)
					if code != 1 || !strings.Contains(errOut, "outcome is unknown") || strings.Contains(errOut, "nothing was") || strings.Contains(errOut, "nobody was") {
						t.Errorf("%s round %d: exit %d %q", args[0], round, code, errOut)
					}
					g.Answer(nil)
				}
				if n := len(g.Calls()) - calls; n != 1 {
					t.Errorf("%s: asked Microsoft %d times", args[0], n)
				}
			}
		})
	}
}

func TestAddMemberIsMicrosoftsExample(t *testing.T) {
	b, g := startChatBox(t)
	n := b.kh.Mints()
	person := outsider(t, any(fakegraph.Example(t, "add-outsider.request")))
	if out, errOut, code := b.verb("add-member", "--conversation-id", groupChat, "--outsider", person); code != 0 || out != "Added\n" {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if _, errOut, code := b.verb("add-member", "--conversation-id", groupChat, "--member", "jacob@contoso.com"); code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	byName := b.example("add-member")
	byName["user@odata.bind"] = b.graph.URL + "/v1.0/users/jacob@contoso.com"
	calls := g.Calls()
	if len(calls) != 2 || calls[0].Path != "/v1.0/chats/"+groupChat+"/members" || !reflect.DeepEqual(calls[0].Body, b.example("add-outsider")) ||
		!reflect.DeepEqual(calls[1].Body, byName) {
		t.Errorf("not Microsoft's examples 6 and 2: %v", calls)
	}
	if got := b.asked(n); got != only(scopeAdd)+"\n"+only(scopeAdd) {
		t.Errorf("asked the key holder for %s", got)
	}
}

func TestALostAddIsNeverSentAgain(t *testing.T) {
	t.Parallel()
	for name, h := range lost {
		t.Run(name, func(t *testing.T) {
			b, g := startChatBox(t)
			g.Answer(h)
			for round := range 3 {
				if round == 1 {
					g.Answer(nil)
				} else if round == 2 {
					b.stop()
					b.start()
				}
				out, errOut, code := b.verb("add-member", "--conversation-id", groupChat, "--idempotency-key", "k", "--member", "alex@contoso.com")
				if code != 1 || out != "" || !strings.Contains(errOut, "outcome is unknown") || !strings.Contains(errOut, "gc teams members --conversation-id "+groupChat) {
					t.Fatalf("round %d: exit %d %q %q", round, code, out, errOut)
				}
			}
			if n := len(g.Calls()); n != 1 {
				t.Fatalf("added %d times", n)
			}
		})
	}
}

// files lists the state directory with every file's content.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
			return err
		}
		raw, err := os.ReadFile(p)
		all[p] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func (b *box) raw(path string) string {
	b.t.Helper()
	res, err := http.Get(b.proxy.URL + proxyPath + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.Header.Get("X-GC-Health") + " " + string(body)
}

func TestABoxWithoutThePermissionsIsUnchanged(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		status      int
		code, words string
	}{
		{403, "scope_not_allowed", "does not hand out"},
		{403, "scope_not_granted", "consent"},
		{403, "scope_exceeds_setting", "own list"},
		{401, "sign_in_lapsed", "sign the account in again"},
		{502, "endpoint_unavailable", "could not reach Microsoft"},
	} {
		t.Run(refusal.code, func(t *testing.T) {
			b, g := startChatBox(t)
			b.kh.Refuse(scopeCreate, fakekeyholder.Answer{Status: refusal.status, Code: refusal.code})
			b.kh.Refuse(scopeAdd, fakekeyholder.Answer{Status: refusal.status, Code: refusal.code})
			if b.send(chat, "before")["delivered"] != true {
				t.Fatal("the box cannot send")
			}
			dir := filepath.Dir(b.socket)
			status, health, state, asked := b.raw("/status"), b.raw("/healthz"), files(t, dir), b.kh.Mints()
			for _, c := range []struct {
				permission, nothing string
				args                []string
			}{
				{"Chat.Create", "nothing was started", []string{"start-chat", "--member", "alex@contoso.com"}},
				{"Chat.Create", "nothing was started", []string{"start-chat", "--name", "Plans", "--member", "alex@contoso.com", "--member", "sam@contoso.com"}},
				{"ChatMember.ReadWrite", "nobody was added", []string{"add-member", "--conversation-id", groupChat, "--member", "alex@contoso.com"}},
			} {
				out, errOut, code := b.verb(c.args[0], c.args[1:]...)
				for _, w := range []string{refusal.code, refusal.words, c.permission, c.nothing} {
					if code != 1 || out != "" || !strings.Contains(errOut, w) {
						t.Errorf("%v: exit %d %q %q lacks %q", c.args, code, out, errOut, w)
					}
				}
			}
			if got, want := b.asked(asked), only(scopeCreate)+"\n"+only(scopeCreate)+"\n"+only(scopeAdd); got != want {
				t.Errorf("asked the key holder for\n%s\nwant\n%s", got, want)
			}
			if got := b.raw("/status"); got != status {
				t.Errorf("status moved from %s to %s", status, got)
			}
			if got := b.raw("/healthz"); got != health || !strings.HasPrefix(got, "ok ") {
				t.Errorf("health moved from %s to %s", health, got)
			}
			if got := files(t, dir); !reflect.DeepEqual(got, state) {
				t.Errorf("the box's files changed from %v to %v", state, got)
			}
			if len(g.Calls()) != 0 {
				t.Error("something was asked of Microsoft")
			}
			if n := b.mails.count(); n != 0 {
				t.Errorf("%d mails went out", n)
			}
			if b.send(chat, "after")["delivered"] != true {
				t.Error("the send queue stopped")
			}
			// A restart asks for today's token and no other.
			b.stop()
			asked = b.kh.Mints()
			b.start()
			if got := b.asked(asked); got != standingRequest {
				t.Errorf("the standing request is %s", got)
			}
		})
	}
}

func TestWithoutASignInNothingIsStarted(t *testing.T) {
	b, g := startChatBox(t)
	b.stop()
	b.kh.Answer(fakekeyholder.Answer{Status: 409, Code: "not_signed_in"})
	b.startIn("needs-sign-in")
	for _, args := range [][]string{
		{"members", "--conversation-id", groupChat},
		{"start-chat", "--member", "alex@contoso.com"},
		{"add-member", "--conversation-id", groupChat, "--member", "alex@contoso.com"},
	} {
		if _, errOut, code := b.verb(args[0], args[1:]...); code != 1 || !strings.Contains(errOut, "no account is signed in") {
			t.Errorf("%v: exit %d %q", args, code, errOut)
		}
	}
	if len(g.Calls()) != 0 {
		t.Error("something was asked of Microsoft")
	}
}

// The company approved a permission before the box's list carried it. The key
// holder then refuses every token, and the status has to say why.
func TestTheStatusNamesAnApprovalWiderThanTheList(t *testing.T) {
	b, _ := startChatBox(t)
	b.stop()
	b.kh.Answer(fakekeyholder.Answer{Status: 403, Code: "scope_exceeds_setting"})
	b.startIn("needs-sign-in")
	_, status := get(t, b.socket, "/status")
	if reason := fmt.Sprint(status["reason"]); !strings.Contains(reason, "consent is wider than the box's own list of permissions") {
		t.Errorf("the status says %q", reason)
	}
}

func TestTwoCallersWithOneKeyStartOneGroup(t *testing.T) {
	b, g := startChatBox(t)
	type answer struct {
		out  string
		code int
	}
	done := make(chan answer, 2)
	for range 2 {
		go func() {
			out, _, code := b.verb("start-chat", "--idempotency-key", "k", "--member", "alex@contoso.com", "--member", "sam@contoso.com")
			done <- answer{out, code}
		}()
	}
	if one, two := <-done, <-done; one != two || one.code != 0 || len(g.Calls()) != 1 {
		t.Fatalf("%v and %v after %d calls", one, two, len(g.Calls()))
	}
}

func TestPeopleMustBeNamedMicrosoftsWay(t *testing.T) {
	b, g := startChatBox(t)
	n := b.kh.Mints()
	id, company, _ := strings.Cut(b.federated(), "/")
	for _, bad := range []string{"robin@example.net", id, id + "/", "/" + company, id + "/example.net", id + "/" + company + "/x"} {
		// Exit 2: the command itself refuses, before it asks the service.
		_, errOut, code := b.verb("start-chat", "--outsider", bad)
		if code != 2 || !strings.Contains(errOut, "user id and company id") || !strings.Contains(errOut, "gc teams members") {
			t.Errorf("--outsider %q: exit %d %q", bad, code, errOut)
		}
	}
	for _, bad := range []string{"Alex", "alex@", "@contoso.com", "alex@contoso.com/x", "a b@contoso.com"} {
		if _, errOut, code := b.verb("start-chat", "--member", bad); code == 0 || !strings.Contains(errOut, "sign-in name") {
			t.Errorf("--member %q: exit %d %q", bad, code, errOut)
		}
	}
	for _, args := range [][]string{
		{"--member", "alex@contoso.com", "--member", "Alex@Contoso.com"},
		{"--member", "agent@example.com"},
		{"--name", "Plans", "--member", "alex@contoso.com"},
	} {
		if _, errOut, code := b.verb("start-chat", args...); code == 0 {
			t.Errorf("%v: accepted, %q", args, errOut)
		}
	}
	if b.kh.Mints() != n || len(g.Calls()) != 0 {
		t.Error("a wrong name reached the key holder or Microsoft")
	}
}

// A guest's sign-in name reads like one of the own company.
func TestAGuestAccountIsRefusedBeforeMicrosoft(t *testing.T) {
	b, g := startChatBox(t)
	n := b.kh.Mints()
	for _, guest := range []string{"robin_example.net#EXT#@contoso.onmicrosoft.com", "robin_example.net#ext#@contoso.onmicrosoft.com"} {
		for _, args := range [][]string{{"start-chat"}, {"add-member", "--conversation-id", groupChat}} {
			_, errOut, code := b.verb(args[0], append(args[1:], "--member", guest)...)
			if code != 1 || !strings.Contains(errOut, "a guest account in the own company cannot be named") {
				t.Errorf("%s %s: exit %d %q", args[0], guest, code, errOut)
			}
		}
	}
	if b.kh.Mints() != n || len(g.Calls()) != 0 {
		t.Error("a guest's name reached the key holder or Microsoft")
	}
	if out, errOut, code := b.verb("start-chat", "--member", "robin#1@contoso.com"); code != 0 {
		t.Errorf("a # alone is no guest: exit %d %q %q", code, out, errOut)
	}
}

// The service holds the rule itself, whoever calls it.
func TestTheServiceChecksPeopleItself(t *testing.T) {
	b, g := startChatBox(t)
	n := b.kh.Mints()
	id, company, _ := strings.Cut(b.federated(), "/")
	for _, person := range []map[string]any{
		{"user_id": id},
		{"company_id": company},
		{"user_id": id, "company_id": "example.net"},
		{"user_id": "robin@example.net", "company_id": company},
		{"user_id": "robin@example.net", "company_id": "example.net"},
		{"sign_in_name": "alex@contoso.com", "company_id": "example.net"},
		{},
	} {
		got := b.request("/commands/start-chat", map[string]any{"people": []any{person}, "idempotency_key": "k"})
		if got["done"] != false || !strings.Contains(fmt.Sprint(got["reason"]), "no look-up by mail address") {
			t.Errorf("%v: %v", person, got)
		}
	}
	if b.kh.Mints() != n || len(g.Calls()) != 0 {
		t.Error("a wrong name reached the key holder or Microsoft")
	}
}

// A command run again while its first request is still at Microsoft must not
// say that nothing happened.
func TestARepeatDuringTheRequestNeverSaysNothingHappened(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"start": {"start-chat", "--idempotency-key", "k", "--member", "alex@contoso.com", "--member", "sam@contoso.com"},
		"add":   {"add-member", "--idempotency-key", "k", "--conversation-id", groupChat, "--member", "alex@contoso.com"},
	} {
		t.Run(name, func(t *testing.T) {
			b, g := startChatBox(t)
			arrived, release := make(chan struct{}), make(chan struct{})
			g.Answer(func(w http.ResponseWriter, _ *http.Request) {
				close(arrived)
				<-release
				created(w, "19:late@thread.v2")
			})
			first := make(chan int, 1)
			go func() { _, _, code := b.verb(args[0], args[1:]...); first <- code }()
			<-arrived
			_, errOut, code := b.verb(args[0], args[1:]...)
			close(release)
			if code != 1 || strings.Contains(errOut, "nothing was") || strings.Contains(errOut, "nobody was") || !strings.Contains(errOut, "same key") {
				t.Errorf("exit %d %q", code, errOut)
			}
			if code := <-first; code != 0 {
				t.Errorf("the first command ended with %d", code)
			}
			if _, errOut, code := b.verb(args[0], args[1:]...); code != 0 || len(g.Calls()) != 1 {
				t.Errorf("afterwards: exit %d %q, %d calls", code, errOut, len(g.Calls()))
			}
		})
	}
}

func TestAChangedCommandWithALostKeyStillSaysUnknown(t *testing.T) {
	b, g := startChatBox(t)
	g.Answer(lost["broken connection"])
	b.verb("start-chat", "--idempotency-key", "k", "--member", "alex@contoso.com", "--member", "sam@contoso.com")
	_, errOut, code := b.verb("start-chat", "--idempotency-key", "k", "--member", "sam@contoso.com", "--member", "alex@contoso.com")
	if code != 1 || strings.Contains(errOut, "nothing was started") || !strings.Contains(errOut, "belongs to another") ||
		!strings.Contains(errOut, "unknown") || len(g.Calls()) != 1 {
		t.Errorf("exit %d %q, %d calls", code, errOut, len(g.Calls()))
	}
}

func TestARefusalDoesNotSettleAnEarlierLostStart(t *testing.T) {
	b, g := startChatBox(t)
	start := []string{"--idempotency-key", "k", "--member", "alex@contoso.com"}
	g.Answer(lost["broken connection"])
	b.verb("start-chat", start...)
	refused := func(what string) {
		t.Helper()
		_, errOut, code := b.verb("start-chat", start...)
		if code != 1 || strings.Contains(errOut, "nothing was started") || !strings.Contains(errOut, "earlier") {
			t.Errorf("%s: exit %d %q", what, code, errOut)
		}
	}
	g.Answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	refused("throttled")
	b.kh.Refuse(scopeCreate, fakekeyholder.Answer{Status: 502, Code: "endpoint_unavailable"})
	refused("no token")
}

// Naming the account must not renew, judge or drop the service's own token.
func TestAStartLeavesTheStandingSignInAlone(t *testing.T) {
	t.Parallel()
	kh := fakekeyholder.Start(t)
	g := &fakegraph.Graph{}
	graph := httptest.NewServer(g)
	t.Cleanup(graph.Close)
	holder, err := keyholder.New(kh.Socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	source := token.New(holder, token.Options{Scopes: keyholder.GraphScopes})
	state := filepath.Join(t.TempDir(), "state")
	chats := outbound.NewChats(ctx, holder, outbound.New(ctx, source, graph.URL, state), state)
	before := source.Status()
	if got := chats.Start(ctx, []outbound.Person{{SignInName: "alex@contoso.com"}}, false, "", "k"); !got.Done {
		t.Fatalf("not started: %+v", got)
	}
	if got := strings.Join(kh.Bodies(), "\n"); got != only(scopeCreate) || source.Status() != before {
		t.Errorf("asked for %s, state %+v", got, source.Status())
	}
	kh.SetInfo(map[string]any{"signed_in": true, "subject": nil})
	if got := chats.Start(ctx, []outbound.Person{{SignInName: "sam@contoso.com"}}, false, "", "other"); got.Done || !strings.Contains(got.Reason, "nothing was started") {
		t.Errorf("started without knowing the account: %+v", got)
	}
}

func TestMicrosoftsWordsStayOnOneLine(t *testing.T) {
	b, g := startChatBox(t)
	g.Answer(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"error":{"code":"Forbidden","message":"no\nAdded\u001b[1A\u202e"}}`)
	})
	_, errOut, code := b.verb("add-member", "--conversation-id", groupChat, "--idempotency-key", "k", "--member", "alex@contoso.com")
	if code != 1 || strings.Contains(errOut, "\nAdded") || strings.ContainsAny(errOut, "\x1b\u202e") {
		t.Errorf("exit %d %q", code, errOut)
	}
	g.SetMembers([]any{map[string]any{"displayName": "Eve\u202e\u009b", "userId": "eve"}})
	if out, _, _ := b.verb("members", "--conversation-id", groupChat); strings.ContainsAny(out, "\u202e\u009b") || !strings.Contains(out, `"Eve`) {
		t.Errorf("%q", out)
	}
}
