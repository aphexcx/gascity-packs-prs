package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/server"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const bothRoom = "spaces/both"

// googleUser is one Google account: its own events, its own view of Chat.
type googleUser struct {
	service, account, id string
	google               *fakegoogle.Server
	pub                  *pubsub.Publisher
	env, settings, token string
}

// sent is what the account itself has posted.
func (u *googleUser) sent() (texts []string) {
	u.google.Configure(func(g *fakegoogle.Server) {
		for _, m := range g.Messages {
			texts = append(texts, m.Text)
		}
	})
	return texts
}

func (u *googleUser) emit(t *testing.T, m *api.Message) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"message": m})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.pub.Publish(t.Context(), &pubsub.Message{Data: data, Attributes: map[string]string{
		"ce-type": "google.workspace.chat.message.v1.created", "ce-id": u.service + m.Name}}).Get(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func newGoogleUsers(t *testing.T) []*googleUser {
	t.Helper()
	ps := pstest.NewServer()
	t.Cleanup(func() { _ = ps.Close() })
	pc, err := pubsub.NewClient(context.Background(), "example", option.WithEndpoint(ps.Addr), option.WithoutAuthentication(), option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	users := []*googleUser{{service: "gchat", account: "one", id: fakegoogle.UserID}, {service: "gchat-2", account: "two", id: "users/222222222"}}
	for _, u := range users {
		topic, sub := "projects/example/topics/"+u.account, "projects/example/subscriptions/"+u.account
		if _, err := pc.TopicAdminClient.CreateTopic(t.Context(), &pubsubpb.Topic{Name: topic}); err != nil {
			t.Fatal(err)
		}
		if _, err := pc.SubscriptionAdminClient.CreateSubscription(t.Context(), &pubsubpb.Subscription{Name: sub, Topic: topic, AckDeadlineSeconds: 60}); err != nil {
			t.Fatal(err)
		}
		u.pub = pc.Publisher(topic)
		t.Cleanup(u.pub.Stop)
		u.google = fakegoogle.New(t, u.pub)
		joined := &api.Membership{State: "JOINED", CreateTime: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
		u.google.Configure(func(g *fakegoogle.Server) {
			for _, space := range []string{bothRoom, "spaces/only-" + u.account} {
				g.Spaces[space] = &api.Space{Name: space, SpaceType: "SPACE"}
				g.Memberships[space+"/members/"+strings.TrimPrefix(fakegoogle.UserID, "users/")] = joined
			}
		})
		// The stand-in knows one user; the other account is given its own id
		// on the way, of the same length.
		theirs, own := []byte(strings.TrimPrefix(fakegoogle.UserID, "users/")), []byte(strings.TrimPrefix(u.id, "users/"))
		target, err := url.Parse(u.google.URL())
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = func(r *http.Response) error {
			data, err := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(bytes.ReplaceAll(data, theirs, own)))
			return err
		}
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path = strings.ReplaceAll(r.URL.Path, string(own), string(theirs))
			proxy.ServeHTTP(w, r)
		}))
		t.Cleanup(front.Close)
		u.env = "GCHAT_PROJECT_ID=example\nGCHAT_PUBSUB_TOPIC=" + topic + "\nGCHAT_PUBSUB_SUBSCRIPTION=" + sub +
			"\nGC_CITY_NAME=examplecity\nGC_API_BASE_URL=@GC@\nGCHAT_OAUTH_CLIENT_FILE=@SECRETS@/client.json\nGCHAT_PUBSUB_ENDPOINT=" + ps.Addr +
			"\nGCHAT_CHAT_API_BASE=" + front.URL + "\nGCHAT_EVENTS_API_BASE=" + front.URL + "\nGCHAT_OAUTH_TOKEN_URL=" + front.URL + "/token\n"
		u.settings = "coalesce_window = \"0s\"\n[[identity]]\nname = \"" + u.account + "\"\nagent = \"example\"\n"
		u.token = `{"access_token":"example","refresh_token":"example-refresh","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","identity_user_id":"` + u.id + `"}`
	}
	return users
}

// installPacks copies both packs as an import from one commit has them, builds
// the first one's adapter, and gives each user's service its folder.
func installPacks(t *testing.T, root, city string, users []*googleUser) {
	t.Helper()
	source, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	packs := filepath.Join(root, "packs")
	for _, part := range []string{"gchat/commands", "gchat/doctor", "gchat-2"} {
		if err := os.CopyFS(filepath.Join(packs, part), os.DirFS(filepath.Join(source, part))); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(packs, "gchat/adapter"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"gchat/pack.toml", "gchat/adapter/run.sh"} {
		data, err := os.ReadFile(filepath.Join(source, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(packs, file), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(packs, "gchat/adapter/gc-gchat-adapter"), "./cmd/gc-gchat-adapter")
	build.Dir = filepath.Join(source, "gchat/adapter")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	manifest := filepath.Join(city, "pack.toml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		data = fmt.Appendf(data, "\n[imports.%s]\nsource = %q\n", u.service, filepath.Join(packs, u.service))
		service := filepath.Join(city, ".gc/services", u.service)
		secrets := filepath.Join(service, "secrets")
		if err := os.MkdirAll(secrets, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(secrets, "env"), strings.ReplaceAll(u.env, "@SECRETS@", secrets))
		writeFile(t, filepath.Join(secrets, "client.json"), `{"installed":{"client_id":"example","client_secret":"example","auth_uri":"http://127.0.0.1/authorize","token_uri":"http://127.0.0.1/token"}}`)
		writeFile(t, filepath.Join(secrets, "token.json"), u.token)
		writeFile(t, filepath.Join(service, "config.toml"), u.settings)
	}
	writeFile(t, manifest, string(data))
}

// waitReady reads the services' health through gc's own proxy.
func waitReady(t *testing.T, gc *gcProcess, users []*googleUser) {
	t.Helper()
	last := ""
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		ready := 0
		last = ""
		for _, u := range users {
			resp, err := gc.client.Get(gc.base + "/v0/city/examplecity/svc/" + u.service + "/healthz")
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			var h server.Health
			if json.Unmarshal(data, &h) == nil && h.State == "ready" {
				ready++
			}
			last += u.service + ": " + string(data) + "\n"
		}
		if ready == len(users) {
			return
		}
	}
	for _, u := range users {
		log, _ := os.ReadFile(filepath.Join(gc.root, "examplecity/.gc/services", u.service, "logs/service.log"))
		last += string(log[max(0, len(log)-3000):])
	}
	t.Fatalf("not ready:\n%s", last)
}

func startPacks(t *testing.T, bin string, users []*googleUser) *gcProcess {
	t.Helper()
	return startCity(t, bin, true, func(root, city string) { installPacks(t, root, city, users) })
}

func TestRealGCRunsTwoAccounts(t *testing.T) {
	bin := os.Getenv("GC_BIN")
	if bin == "" {
		t.Skip("set GC_BIN to a real gc binary to run two accounts in one city")
	}
	users := newGoogleUsers(t)
	one, two := users[0], users[1]
	// Each env file names gc's address, which is known only once gc runs.
	base := make(chan *url.URL, 1)
	var known *url.URL
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if known == nil {
			select {
			case known = <-base:
			default:
				http.Error(w, "gc is starting", http.StatusServiceUnavailable)
				return
			}
		}
		httputil.NewSingleHostReverseProxy(known).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	for _, u := range users {
		u.env = strings.ReplaceAll(u.env, "@GC@", front.URL)
	}
	gc := startPacks(t, bin, users)
	address, err := url.Parse(gc.base)
	if err != nil {
		t.Fatal(err)
	}
	base <- address
	waitReady(t, gc, users)
	city := filepath.Join(gc.root, "examplecity")
	services := filepath.Join(city, ".gc/services")

	// One session answers for both accounts.
	gc.request(t, http.MethodPost, "/v0/city/examplecity/sessions", map[string]string{"kind": "provider", "name": "example", "alias": "both"}, http.StatusAccepted)
	session := ""
	for deadline := time.Now().Add(15 * time.Second); session == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		rows := decode[struct {
			Items []struct{ ID, Alias, State string }
		}](t, gc.get(t, "/v0/city/examplecity/sessions"))
		for _, row := range rows.Items {
			if row.Alias == "both" && row.State != "creating" && row.State != "closed" {
				session = row.ID
			}
		}
	}
	if session == "" {
		t.Fatal("the session did not start")
	}
	for _, u := range users {
		for _, space := range []string{bothRoom, "spaces/only-" + u.account} {
			gc.post(t, "bind", map[string]any{"session_id": session, "conversation": wire.Conversation{
				ScopeID: "examplecity", Provider: "gchat", AccountID: u.account, ConversationID: space, Kind: "room"}}, http.StatusOK)
		}
	}
	run := func(args ...string) (string, string, error) {
		cmd := exec.CommandContext(t.Context(), bin, append([]string{"gchat"}, args...)...)
		cmd.Dir = city
		cmd.Env = append(append([]string{}, gc.env...), "GC_API_BASE_URL="+gc.base, "GC_SESSION_ID="+session)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	outcome := func(u *googleUser, message string) string {
		l, err := ledger.Load(filepath.Join(services, u.service, "state.json"), true)
		if err != nil || l.Changes[message] == nil || l.Changes[message].Status != "committed" {
			return ""
		}
		return l.Changes[message].Reason + " " + l.Changes[message].Cause
	}
	reminder := filepath.Join(gc.root, "runtime-state/reminder")

	for i, tc := range []struct {
		name   string
		tagged *googleUser
		teller *googleUser
		answer string
	}{
		{"tagged for the first", one, one, "gc gchat reply-current --to "},
		{"tagged for the second", two, two, "gc gchat reply-current --account two --to "},
	} {
		id := fmt.Sprintf("%s/messages/m%d", bothRoom, i)
		m := &api.Message{Name: id, Text: "question " + tc.name, CreateTime: time.Now().UTC().Format(time.RFC3339Nano),
			Sender: &api.User{Name: "users/9", DisplayName: "Reader", Type: "HUMAN"}, Thread: &api.Thread{Name: fmt.Sprintf("%s/threads/m%d", bothRoom, i)},
			Annotations: []*api.Annotation{{Type: "USER_MENTION", UserMention: &api.UserMentionMetadata{User: &api.User{Name: tc.tagged.id}}}}}
		for _, u := range users {
			u.google.Configure(func(g *fakegoogle.Server) { g.Messages[id] = m })
			u.emit(t, m)
		}
		got := [2]string{}
		for deadline := time.Now().Add(20 * time.Second); (got[0] == "" || got[1] == "") && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			got = [2]string{outcome(one, id), outcome(two, id)}
		}
		want := [2]string{"delivered ", "local other_account"}
		if tc.teller == two {
			want[0], want[1] = want[1], want[0]
		}
		if got != want {
			t.Fatalf("%s: outcomes %q, want %q", tc.name, got, want)
		}
		// The line gc printed into the session names the account when it must.
		text, _ := os.ReadFile(reminder)
		if !strings.Contains(string(text), tc.answer+id) {
			t.Fatalf("%s: the turn does not hold %q:\n%s", tc.name, tc.answer+id, text)
		}
		// The answer goes out by the account of its message, also unnamed.
		for _, args := range [][]string{{"--account", tc.teller.account}, nil} {
			body := fmt.Sprintf("answer %d %d", i, len(args))
			if out, errs, err := run(append([]string{"reply-current", "--to", id, "--body", body}, args...)...); err != nil {
				t.Fatalf("%s %v: %v\n%s%s", tc.name, args, err, out, errs)
			}
			other := one
			if tc.teller == one {
				other = two
			}
			if !strings.Contains(strings.Join(tc.teller.sent(), "|"), body) || strings.Contains(strings.Join(other.sent(), "|"), body) {
				t.Fatalf("%s: %q went out by the wrong account", tc.name, body)
			}
		}
	}

	if out, errs, err := run("publish", "--conversation-id", bothRoom, "--body", "who?"); err == nil || !strings.Contains(errs, "any of these accounts: one, two") {
		t.Fatalf("a send that means two was not refused: %v\n%s%s", err, out, errs)
	}
	if out, errs, err := run("publish", "--conversation-id", "spaces/only-two", "--body", "second alone"); err != nil || !strings.Contains(strings.Join(two.sent(), "|"), "second alone") {
		t.Fatalf("a send to a room of the second alone: %v\n%s%s", err, out, errs)
	}
	if out, errs, err := run("status"); err != nil || strings.Count(out, "Health: ready") != 2 || !strings.HasPrefix(out, "Health: ready") {
		t.Fatalf("status of both: %v\n%s%s", err, out, errs)
	}
	for _, u := range users {
		if strings.Contains(strings.Join(u.sent(), "|"), "who?") {
			t.Fatal("the refused send went out")
		}
	}
	t.Logf("real gc %s ran both services; each message told once, each answer by its own account", bin)
}

// One account: the same packs' first service alone, and nothing of the second.
func TestRealGCOneAccountSeesNothingOfTheSecondPack(t *testing.T) {
	bin := os.Getenv("GC_BIN")
	if bin == "" {
		t.Skip("set GC_BIN to a real gc binary")
	}
	users := newGoogleUsers(t)[:1]
	users[0].env = strings.ReplaceAll(users[0].env, "@GC@", "http://127.0.0.1:1")
	gc := startPacks(t, bin, users)
	// Without gc's address the adapter runs and waits; that is enough here.
	service := filepath.Join(gc.root, "examplecity/.gc/services/gchat")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(service, "state.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the adapter did not start")
		}
	}
	time.Sleep(6 * time.Second) // one round of its look for other accounts
	if _, err := os.Stat(filepath.Join(gc.root, "examplecity/.gc/gchat-accounts")); !os.IsNotExist(err) {
		t.Fatal("a city with one account got the shared folder")
	}
	// Not the folders with a dot: gc keeps one of its own there, .published.
	if left, err := filepath.Glob(filepath.Join(gc.root, "examplecity/.gc/services/[^.]*")); err != nil || len(left) != 1 {
		t.Fatalf("services: %v %v", left, err)
	}
}
