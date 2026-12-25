package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
)

// The words are written out here, not taken from the code: they are what the
// agent reads.
const acceptWords = "This chat waits for your Accept in Google Chat. Open chat.google.com in your own browser, signed in as yourself, open the message request from the person who wrote here, check the person's address, press Accept once, then answer with a new message. For a person outside your organization, ask the owner first."

// googleRefusal is one answer of Google's. reason is the machine-readable
// cause in its details, legacy the older errors[].reason.
type googleRefusal struct {
	code                            int
	status, message, reason, legacy string
}

// stillWaiting is Google's answer, as seen live, for a direct message the
// identity was invited to and never accepted.
var stillWaiting = &googleRefusal{code: 403, status: "PERMISSION_DENIED",
	message: "Permission denied to perform the requested action on the specified resource, or the resource doesn't exist."}

func (g googleRefusal) body() (string, error) {
	fields := map[string]any{"code": g.code, "message": g.message}
	if g.status != "" {
		fields["status"] = g.status
	}
	if g.reason != "" {
		fields["details"] = []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": g.reason, "domain": "googleapis.com"}}
	}
	if g.legacy != "" {
		fields["errors"] = []any{map[string]any{"reason": g.legacy, "message": g.message, "domain": "global"}}
	}
	b, err := json.Marshal(map[string]any{"error": fields})
	return string(b), err
}

// today is what the adapter says of a refusal that has nothing to do with Accept.
func (g googleRefusal) today() string {
	return chat.GoogleError{HTTPStatus: g.code, Status: g.status, Reason: g.reason + g.legacy}.Summary()
}

// acceptFixture is an adapter whose Google refuses every call on one chat
// while refusal is set: its messages, reactions, uploads and memberships. The
// inventory and every other chat answer as before.
type acceptFixture struct {
	*joinFixture
	space   string
	refusal atomic.Pointer[googleRefusal]
	calls   atomic.Int32 // to Google, of every kind, since the refusals began
	inbound *inbound.Processor
	logs    *lockedLog
}

// lockedLog is the adapter's whole log, at every level.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func setupAccept(t *testing.T, space string) *acceptFixture {
	t.Helper()
	f := &acceptFixture{joinFixture: setupJoin(t), space: space, logs: new(lockedLog)}
	logger := slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.s.opts.Logger = logger
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		refusal := f.refusal.Load()
		if refusal == nil {
			return http.DefaultTransport.RoundTrip(r)
		}
		f.calls.Add(1)
		if !strings.Contains(r.URL.Path, "/v1/"+space+"/") {
			return http.DefaultTransport.RoundTrip(r)
		}
		body, err := refusal.body()
		if err != nil {
			return nil, err
		}
		return googleErrorResponse(r, refusal.code, nil, body), nil
	})}
	c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetIdentityUserID(fakegoogle.UserID); err != nil {
		t.Fatal(err)
	}
	f.s.SetClients(c, f.options.GC)
	f.inbound, err = inbound.New(inbound.Options{Config: f.cfg, Ledger: f.l, LedgerMu: f.mu, LedgerPath: f.options.LedgerPath, Chat: c, GC: f.options.GC, IdentityUserID: fakegoogle.UserID, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// receive hands the adapter a message as Google's event stream does.
func (f *acceptFixture) receive(t *testing.T, id string, sender *api.User) string {
	t.Helper()
	name := f.space + "/messages/" + id
	var space *api.Space
	f.g.Configure(func(g *fakegoogle.Server) { space = g.Spaces[f.space] })
	m := &api.Message{Name: name, Text: "private words", CreateTime: time.Now().UTC().Format(time.RFC3339Nano), Sender: sender,
		Space: space, Thread: &api.Thread{Name: f.space + "/threads/" + id}}
	out, err := f.inbound.Handle(t.Context(), &puller.Event{Changes: []puller.Change{{Kind: "message.created", Space: f.space, Message: m}}})
	if out != puller.Ack || err != nil {
		t.Fatal(out, err)
	}
	return name
}

func pat() *api.User { return &api.User{Name: "users/444", DisplayName: "Pat Example", Type: "HUMAN"} }

// waiting is a chat in which Pat has written, nothing has been answered, and
// Google refuses every call.
func waiting(t *testing.T, space string, refusal *googleRefusal) (*acceptFixture, string) {
	t.Helper()
	f := setupAccept(t, space)
	message := f.receive(t, "first", pat())
	f.refusal.Store(refusal)
	return f, message
}

func (f *acceptFixture) post(t *testing.T, path string, value any) map[string]any {
	t.Helper()
	_, raw, _ := f.call(t, path, value)
	return decode[map[string]any](t, raw)
}

func (f *acceptFixture) desktop() {
	f.cfg.Secrets.TokenSource = config.TokenSourceOAuth
	f.s.SetConfig(*f.cfg)
}

// refusedCall is one way an agent's answer, file or reaction reaches Google,
// and the field in which the command tells the agent of a refusal.
type refusedCall struct {
	name, field string
	calls       int32 // to Google, as on main: a first answer also lists the chats
	do          func(t *testing.T, f *acceptFixture, message, key string) map[string]any
}

// today is what the command says of a refusal Accept would not cure.
func (c refusedCall) today(g *googleRefusal) string {
	if c.name == throughGC {
		return "gc did not deliver the message"
	}
	return g.today()
}

const throughGC = "answer through gc"

func refusedCalls() []refusedCall {
	answer := func(path, session string, file bool) func(*testing.T, *acceptFixture, string, string) map[string]any {
		return func(t *testing.T, f *acceptFixture, message, key string) map[string]any {
			t.Helper()
			if session != "" {
				f.gc.Bind(conversation(f.space), session)
			}
			cmd := map[string]any{"session_id": session, "to": message, "text": "private answer", "idempotency_key": key}
			if file {
				path := filepath.Join(f.cfg.Endpoints.UploadRoot, "report.txt")
				if err := os.WriteFile(path, []byte("report"), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd["path"] = path
			}
			return f.post(t, path, cmd)
		}
	}
	react := func(remove bool) func(*testing.T, *acceptFixture, string, string) map[string]any {
		return func(t *testing.T, f *acceptFixture, message, _ string) map[string]any {
			t.Helper()
			return f.post(t, "/react", map[string]any{"message": message, "emoji": "👍", "remove": remove})
		}
	}
	return []refusedCall{
		{throughGC, "reason", 2, answer("/commands/publish", "session", false)},
		{"answer without a session", "reason", 2, answer("/commands/publish", "", false)},
		{"file from a session", "reason", 2, answer("/commands/upload", "session", true)},
		{"file without a session", "reason", 2, answer("/commands/upload", "", true)},
		{"reaction", "error", 1, react(false)},
		{"reaction taken back", "error", 1, react(true)},
	}
}

func assertRefused(t *testing.T, got map[string]any, field, words, kind string, status int) {
	t.Helper()
	if got[field] != words || got["failure_kind"] != kind || got["google_http_status"] != float64(status) || got["delivered"] == true {
		t.Errorf("answer:\n got %v\nwant %s=%q failure_kind=%q google_http_status=%d", got, field, words, kind, status)
	}
}

// assertNoPerson looks through the whole log for the person, the message and
// the answer, and for the steps, which are for the agent.
func (f *acceptFixture) assertNoPerson(t *testing.T) {
	t.Helper()
	all := f.logs.String()
	for _, private := range []string{"Pat", "Example", "users/444", "outside@", "agent@example.com", "private", "chat.google.com"} {
		if strings.Contains(all, private) {
			t.Errorf("a log line carries %q:\n%s", private, all)
		}
	}
}

// googleWords is what the log keeps of a sentence of Google's not seen before.
func (f *acceptFixture) googleWords(t *testing.T) []string {
	t.Helper()
	var words []string
	for _, line := range jsonLogRecords(t, f.logs.String()) {
		if v, ok := line["google_words"].(string); ok {
			if line["space"] != f.space || line["level"] != "WARN" {
				t.Errorf("log line: %v", line)
			}
			words = append(words, v)
		}
	}
	return words
}

// 1. The refusal says that the chat waits, and how to accept it.
func TestRefusedAnswerInWaitingChatNamesTheSteps(t *testing.T) {
	for _, call := range refusedCalls() {
		t.Run(call.name, func(t *testing.T) {
			t.Parallel()
			f, message := waiting(t, "spaces/dm", stillWaiting)
			assertRefused(t, call.do(t, f, message, "key"), call.field, acceptWords, "auth", 403)
			if f.calls.Load() != call.calls {
				t.Errorf("Google was called %d times, want %d", f.calls.Load(), call.calls)
			}
			if !strings.Contains(f.logs.String(), `"failure_kind":"auth"`) {
				t.Errorf("the refusal left no log line:\n%s", f.logs.String())
			}
			f.assertNoPerson(t)
			if words := f.googleWords(t); words != nil {
				t.Errorf("a known sentence was logged as new: %q", words)
			}
		})
	}
	// gc posts to the adapter for a session, and hands the receipt's metadata
	// back; its kinds are fixed, so the text goes beside the kind.
	t.Run("gc's callback", func(t *testing.T) {
		t.Parallel()
		f, _ := waiting(t, "spaces/dm", stillWaiting)
		receipt := f.send(t, wire.PublishRequest{Conversation: conversation("spaces/dm"), Text: "private answer", IdempotencyKey: "key"})
		if receipt.Delivered || receipt.FailureKind != "auth" || receipt.Metadata["google_http_status"] != "403" {
			t.Fatalf("receipt: %+v", receipt)
		}
		found := false
		for _, value := range receipt.Metadata {
			found = found || value == acceptWords
		}
		if !found {
			t.Fatalf("no metadata value holds the steps: %v", receipt.Metadata)
		}
		f.assertNoPerson(t)
	})
	// --to a message this adapter never saw is looked up at Google first, and
	// a waiting chat refuses that read as well.
	t.Run("answer to a message not seen here", func(t *testing.T) {
		t.Parallel()
		f, _ := waiting(t, "spaces/dm", stillWaiting)
		got := f.post(t, "/commands/publish", map[string]any{"to": "spaces/dm/messages/unseen", "text": "private answer", "idempotency_key": "key"})
		assertRefused(t, got, "reason", acceptWords, "auth", 403)
		f.assertNoPerson(t)
	})
}

// 2. join says the same, on either sign-in, for a direct chat only. Its result
// words and its calls to Google stay as they are.
func TestJoinInWaitingChatNamesTheSteps(t *testing.T) {
	const (
		today403     = "Google answered HTTP 403 PERMISSION_DENIED. Nothing changed."
		todayDesktop = "Not available on this sign-in. This box uses desktop sign-in."
	)
	for _, tc := range []struct {
		name, space, result, message string
		desktop, answered            bool
	}{
		{"direct chat, key holder", "spaces/dm", "google_unknown", acceptWords, false, false},
		{"direct chat, desktop", "spaces/dm", "not_available", acceptWords, true, false},
		{"room, key holder", "spaces/room", "google_unknown", today403, false, false},
		{"room, desktop", "spaces/room", "not_available", todayDesktop, true, false},
		{"group chat, key holder", "spaces/group", "google_unknown", today403, false, false},
		{"group chat, desktop", "spaces/group", "not_available", todayDesktop, true, false},
		{"answered direct chat, key holder", "spaces/dm", "google_unknown", today403, false, true},
		{"answered direct chat, desktop", "spaces/dm", "not_available", todayDesktop, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := setupAccept(t, tc.space)
			f.receive(t, "first", pat())
			if tc.answered {
				f.land(t)
			}
			f.refusal.Store(stillWaiting)
			if tc.desktop {
				f.desktop()
			}
			for _, input := range []map[string]any{{"space": tc.space}, {"space": tc.space, "request": true}} {
				got := f.join(t, input)
				if got["result"] != tc.result || got["message"] != tc.message {
					t.Errorf("join %v:\n got %v\nwant %s %q", input, got, tc.result, tc.message)
				}
				if !tc.desktop && (got["failure_kind"] != "auth" || got["google_http_status"] != float64(403)) {
					t.Errorf("join lost Google's own fields: %v", got)
				}
			}
			if want := map[bool]int32{false: 2, true: 0}[tc.desktop]; f.calls.Load() != want {
				t.Errorf("Google was called %d times, want %d", f.calls.Load(), want)
			}
			if len(f.writes()) != 0 {
				t.Errorf("join wrote: %v", f.writes())
			}
			f.assertNoPerson(t)
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.l.JoinAttempts) != 2 {
				t.Errorf("audit: %+v", f.l.JoinAttempts)
			}
			for _, attempt := range f.l.JoinAttempts {
				if attempt.Result != tc.result {
					t.Errorf("the audit's word changed: %+v", attempt)
				}
			}
		})
	}
	// Seen live: one press of Accept, and the same command says so.
	t.Run("after Accept", func(t *testing.T) {
		t.Parallel()
		f, _ := waiting(t, "spaces/dm", stillWaiting)
		f.join(t, map[string]any{"space": "spaces/dm"})
		f.g.Configure(func(g *fakegoogle.Server) {
			g.Memberships["spaces/dm/members/123456789"] = &api.Membership{Name: "spaces/dm/members/123456789", State: "JOINED"}
		})
		f.refusal.Store(nil)
		if got := f.join(t, map[string]any{"space": "spaces/dm"}); got["result"] != "already_member" || got["message"] != "Already a member of this room. Nothing changed." {
			t.Fatalf("join: %v", got)
		}
	})
	// --check asks about the sign-in and names no chat.
	t.Run("check", func(t *testing.T) {
		t.Parallel()
		f, _ := waiting(t, "spaces/dm", stillWaiting)
		f.desktop()
		if got := f.join(t, map[string]any{"check": true}); got["message"] != todayDesktop {
			t.Fatalf("check: %v", got)
		}
	})
}

// land sends an answer that Google takes.
func (f *acceptFixture) land(t *testing.T) {
	t.Helper()
	if r := f.send(t, wire.PublishRequest{Conversation: conversation(f.space), Text: "hello", IdempotencyKey: "landed"}); !r.Delivered {
		t.Fatalf("answer: %+v", r)
	}
}

// 3a. A chat that was answered before is accepted: its 403 has another cause.
func TestRefusalInAnsweredChatKeepsItsWords(t *testing.T) {
	for _, call := range refusedCalls() {
		for _, how := range []string{"from here", "by hand"} {
			t.Run(call.name+", answered "+how, func(t *testing.T) {
				t.Parallel()
				f := setupAccept(t, "spaces/dm")
				message := f.receive(t, "first", pat())
				if how == "from here" {
					f.land(t)
				} else {
					f.receive(t, "typed", &api.User{Name: fakegoogle.UserID, DisplayName: "Agent", Type: "HUMAN"})
				}
				f.refusal.Store(stillWaiting)
				assertRefused(t, call.do(t, f, message, "key"), call.field, call.today(stillWaiting), "auth", 403)
			})
		}
	}
}

// 3b. What Google marks as a broken sign-in, a missing scope, a policy or an
// API that is off keeps its words in a chat that waits: Accept cures none of
// them. Google marks it in its sentence, in its reason, or in both.
func TestOtherRefusalsInWaitingChatKeepTheirWords(t *testing.T) {
	const bland = "The caller does not have permission"
	for name, refusal := range map[string]*googleRefusal{
		"sign-in":              {code: 401, status: "UNAUTHENTICATED", message: "Request had invalid authentication credentials."},
		"scope":                {code: 403, status: "PERMISSION_DENIED", message: "Request had insufficient authentication scopes."},
		"scope, by reason":     {code: 403, status: "PERMISSION_DENIED", message: bland, reason: "ACCESS_TOKEN_SCOPE_INSUFFICIENT"},
		"scope, older reason":  {code: 403, status: "PERMISSION_DENIED", message: bland, legacy: "insufficientPermissions"},
		"API off":              {code: 403, status: "PERMISSION_DENIED", message: "Google Chat API has not been used in project 123 before or it is disabled."},
		"API off, by reason":   {code: 403, status: "PERMISSION_DENIED", message: bland, reason: "SERVICE_DISABLED"},
		"API off, older":       {code: 403, status: "PERMISSION_DENIED", message: bland, legacy: "accessNotConfigured"},
		"project":              {code: 403, status: "PERMISSION_DENIED", message: "Permission denied on consumer project 123."},
		"policy":               {code: 403, status: "PERMISSION_DENIED", message: "Request is prohibited by organization's policy."},
		"policy, over a line":  {code: 403, status: "PERMISSION_DENIED", message: "Request is prohibited by\norganization's\npolicies."},
		"policy, by reason":    {code: 403, status: "PERMISSION_DENIED", message: bland, reason: "SECURITY_POLICY_VIOLATED"},
		"policy, older reason": {code: 403, status: "PERMISSION_DENIED", message: bland, legacy: "domainPolicy"},
		"another status":       {code: 403, status: "FAILED_PRECONDITION", message: bland},
		"no status":            {code: 403, message: bland},
	} {
		for _, call := range refusedCalls() {
			t.Run(name+", "+call.name, func(t *testing.T) {
				t.Parallel()
				f, message := waiting(t, "spaces/dm", refusal)
				assertRefused(t, call.do(t, f, message, "key"), call.field, call.today(refusal), "auth", refusal.code)
				if words := f.googleWords(t); words != nil {
					t.Errorf("logged as a waiting chat: %q", words)
				}
			})
		}
		t.Run(name+", join", func(t *testing.T) {
			t.Parallel()
			f, _ := waiting(t, "spaces/dm", refusal)
			if got := f.join(t, map[string]any{"space": "spaces/dm"}); !strings.HasPrefix(asText(got["message"]), "Google answered HTTP ") {
				t.Errorf("join: %v", got)
			}
		})
	}
}

// Only a direct chat waits for Accept in this way, and only one in which a
// person has written.
func TestOnlyWaitingDirectChatNamesTheSteps(t *testing.T) {
	for _, call := range refusedCalls() {
		for _, space := range []string{"spaces/room", "spaces/group"} {
			t.Run(call.name+", "+space, func(t *testing.T) {
				t.Parallel()
				f, message := waiting(t, space, stillWaiting)
				assertRefused(t, call.do(t, f, message, "key"), call.field, call.today(stillWaiting), "auth", 403)
			})
		}
	}
	t.Run("direct chat with no message in", func(t *testing.T) {
		t.Parallel()
		f := setupAccept(t, "spaces/dm")
		f.refusal.Store(stillWaiting)
		got := f.post(t, "/commands/publish", map[string]any{"conversation_id": "spaces/dm", "text": "hello", "idempotency_key": "key"})
		assertRefused(t, got, "reason", stillWaiting.today(), "auth", 403)
	})
}

// A sentence of Google's that nobody has seen for a waiting chat gets the
// steps too, and the log keeps its plain words, so that we learn it. Names,
// addresses, ids and links are masked. The kind stays what it is today.
func TestUnknownRefusalInWaitingChatIsLearned(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal googleRefusal
		kind    string
		words   []string
	}{
		"known, wrapped over lines":  {googleRefusal{message: strings.Replace(stillWaiting.message, " the resource doesn't", "\nthe  resource doesn't", 1)}, "auth", nil},
		"known, not a member":        {googleRefusal{message: "The caller is not a member of the space."}, "not_found", nil},
		"unknown":                    {googleRefusal{message: "The caller does not have permission"}, "auth", []string{"The caller does not have permission"}},
		"unknown, with a reason":     {googleRefusal{message: "Forbidden", reason: "CHAT_SPACE_WRITE_FORBIDDEN"}, "auth", []string{"Forbidden"}},
		"unknown, about permissions": {googleRefusal{message: "You have insufficient permissions to write in this chat."}, "auth", []string{"You have insufficient permissions to write in this chat."}},
		"no sentence":                {googleRefusal{}, "auth", []string{"(none)"}},
		"private":                    {googleRefusal{message: `Pat Example <outside@partner.example> (users/444) has not let agent@example.com write in spaces/dm: "private words", see https://chat.google.com/dm/AbC123 now.`}, "auth", []string{"[...] has not let [...] write in [...] see [...] now."}},
	} {
		refusal := tc.refusal
		refusal.code, refusal.status = 403, "PERMISSION_DENIED"
		check := func(t *testing.T, f *acceptFixture) {
			t.Helper()
			if got := f.googleWords(t); strings.Join(got, "|") != strings.Join(tc.words, "|") {
				t.Errorf("logged words = %q, want %q", got, tc.words)
			}
			f.assertNoPerson(t)
		}
		for _, call := range refusedCalls() {
			t.Run(name+", "+call.name, func(t *testing.T) {
				t.Parallel()
				f, message := waiting(t, "spaces/dm", &refusal)
				assertRefused(t, call.do(t, f, message, "key"), call.field, acceptWords, tc.kind, 403)
				check(t, f)
			})
		}
		t.Run(name+", join", func(t *testing.T) {
			t.Parallel()
			f, _ := waiting(t, "spaces/dm", &refusal)
			if got := f.join(t, map[string]any{"space": "spaces/dm"}); got["message"] != acceptWords || got["failure_kind"] != tc.kind {
				t.Errorf("join: %v", got)
			}
			check(t, f)
		})
		t.Run(name+", answered chat", func(t *testing.T) {
			t.Parallel()
			f := setupAccept(t, "spaces/dm")
			message := f.receive(t, "first", pat())
			f.land(t)
			f.refusal.Store(&refusal)
			f.post(t, "/react", map[string]any{"message": message, "emoji": "👍"})
			if words := f.googleWords(t); words != nil {
				t.Errorf("logged for a chat that does not wait: %q", words)
			}
		})
	}
}

// After Accept an answer lands, and the text is gone: from that answer, from
// a later refusal, and from the saved record.
func TestLandedAnswerLosesTheSteps(t *testing.T) {
	for _, call := range refusedCalls()[:4] {
		for _, second := range []string{"key", "another key"} {
			t.Run(call.name+", "+second, func(t *testing.T) {
				t.Parallel()
				f, message := waiting(t, "spaces/dm", stillWaiting)
				assertRefused(t, call.do(t, f, message, "key"), call.field, acceptWords, "auth", 403)
				f.refusal.Store(nil)
				got := call.do(t, f, message, second)
				if got["delivered"] != true || got["failure_kind"] != nil || strings.Contains(asText(got["reason"]), "Accept") {
					t.Fatalf("the answer after Accept: %v", got)
				}
				f.refusal.Store(stillWaiting)
				assertRefused(t, call.do(t, f, message, "third"), call.field, call.today(stillWaiting), "auth", 403)
				saved, err := ledger.Load(f.options.LedgerPath, true)
				if err != nil {
					t.Fatal(err)
				}
				if send := saved.Sends[second]; send == nil || strings.Contains(send.RecordingReason, "Accept") {
					t.Fatalf("the delivered send keeps the steps: %+v", send)
				}
			})
		}
	}
}

func asText(v any) string { s, _ := v.(string); return s }
