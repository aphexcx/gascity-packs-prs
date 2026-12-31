package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/inbound"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/wire"
)

// secret is in every text these tests send. JSON writes it unchanged, so a
// plain search of the state file finds each saved copy.
const secret = "sentinel-text-7c1e"

// longText is split into two parts, with the sentinel in both.
var longText = strings.Repeat(secret+" ", 40000/(len(secret)+1))

// assertSavedText also runs inside a handler, so it never stops the test.
func (f *fixture) assertSavedText(t *testing.T, when string, want bool) {
	t.Helper()
	data, err := os.ReadFile(f.options.LedgerPath)
	if err != nil {
		t.Error(err)
	}
	if got := strings.Contains(string(data), secret); got != want {
		t.Errorf("%s: post text in the state file = %v, want %v", when, got, want)
	}
}

// onCreate runs fn before each create reaches Google. An answer from fn takes
// Google's place.
func (f *fixture) onCreate(t *testing.T, fn func(r *http.Request) *http.Response) {
	t.Helper()
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
			if resp := fn(r); resp != nil {
				return resp, nil
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := chat.New(t.Context(), client, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetClients(c, f.options.GC)
}

// failPart limits the create of the part with this request-id suffix, for
// longer than the Chat client itself waits.
func failPart(suffix string) func(*http.Request) *http.Response {
	return func(r *http.Request) *http.Response {
		if !strings.HasSuffix(r.URL.Query().Get("requestId"), suffix) {
			return nil
		}
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": []string{"60"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":429,"message":"quota"}}`)), Request: r}
	}
}

// posted joins the texts Google holds, in the order of their parts.
func (f *fixture) posted(t *testing.T, key string) string {
	t.Helper()
	l, err := ledger.Load(f.options.LedgerPath, true)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	f.g.Configure(func(g *fakegoogle.Server) {
		for _, part := range l.Sends[key].Parts {
			if m := g.Messages[part.MessageName]; m != nil {
				out.WriteString(m.Text)
			}
		}
	})
	return out.String()
}

func (f *fixture) runCommand(t *testing.T, path string, cmd map[string]any) CommandResult {
	t.Helper()
	code, raw, _ := f.call(t, path, cmd)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	return decode[CommandResult](t, raw)
}

func textCommand(key, text string) map[string]any {
	cmd := command(key)
	cmd["text"] = text
	return cmd
}

func words(s string) string { return strings.Join(strings.Fields(s), " ") }

func (f *fixture) uploadFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(f.cfg.Endpoints.UploadRoot, "data.txt")
	if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestFinishedSendKeepsNoText(t *testing.T) {
	short := "see " + secret
	for _, tc := range []struct {
		name, text      string
		callback, bound bool
		upload, session bool
		recorded        bool
	}{
		{name: "callback", text: short, callback: true},
		{name: "callback of several parts", text: longText, callback: true},
		{name: "recorded in gc", text: short, session: true, bound: true, recorded: true},
		{name: "several parts recorded in gc", text: longText, session: true, bound: true, recorded: true},
		{name: "no session", text: short},
		{name: "no binding", text: short, session: true},
		{name: "upload with words", text: short, upload: true, session: true, bound: true, recorded: true},
		{name: "upload with words and no session", text: short, upload: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			if tc.bound {
				f.gc.Bind(conversation("spaces/room"), "session")
			}
			creates := 0
			f.onCreate(t, func(*http.Request) *http.Response {
				creates++
				f.assertSavedText(t, "in flight", true)
				return nil
			})
			if tc.callback {
				if r := f.send(t, wire.PublishRequest{Conversation: conversation("spaces/room"), Text: tc.text, IdempotencyKey: "done"}); !r.Delivered {
					t.Fatalf("%+v", r)
				}
			} else {
				cmd, path := textCommand("done", tc.text), "/commands/publish"
				if !tc.session {
					cmd["session_id"] = ""
				}
				if tc.upload {
					cmd["path"], path = f.uploadFile(t), "/commands/upload"
				}
				if r := f.runCommand(t, path, cmd); !r.Delivered || r.Recorded != tc.recorded {
					t.Fatalf("%+v", r)
				}
			}
			if creates == 0 || f.count() != creates || words(f.posted(t, "done")) != words(tc.text) {
				t.Fatalf("posted %d of %d creates, or another text", f.count(), creates)
			}
			f.assertSavedText(t, "finished", false)
		})
	}
}

func TestSendInterruptedAtPartTwoResumesItsText(t *testing.T) {
	for _, mode := range []string{"callback", "command", "sweep"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			f.gc.Bind(conversation("spaces/room"), "session")
			p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: longText, IdempotencyKey: "parts"}
			f.onCreate(t, failPart("-2"))
			switch mode {
			case "callback":
				if r := f.send(t, p); r.Delivered || r.FailureKind != "rate_limited" {
					t.Fatalf("%+v", r)
				}
			case "command":
				// Part 1 is in the room, so the caller is not told "not delivered".
				if r := f.runCommand(t, "/commands/publish", textCommand("parts", longText)); r.Delivered || r.FailureKind != "unknown" {
					t.Fatalf("%+v", r)
				}
			case "sweep":
				if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
					t.Fatal(err)
				}
				if err := f.s.RetryPending(t.Context()); err == nil {
					t.Fatal("the limited sweep succeeded")
				}
			}
			if f.count() != 1 {
				t.Fatalf("posted %d parts, want 1", f.count())
			}
			// Only the sweep still owes this post by itself.
			f.assertSavedText(t, "after part 1", mode == "sweep")
			f.restart(t)
			switch mode {
			case "callback":
				if r := f.send(t, p); !r.Delivered {
					t.Fatalf("%+v", r)
				}
			case "command":
				if r := f.runCommand(t, "/commands/publish", textCommand("parts", longText)); !r.Delivered || !r.Recorded {
					t.Fatalf("%+v", r)
				}
			case "sweep":
				if err := f.s.RetryPending(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if f.count() != 2 || words(f.posted(t, "parts")) != words(longText) {
				t.Fatalf("posted %d messages, or another text", f.count())
			}
			if sent := f.gc.Published(); mode != "callback" && sent[len(sent)-1].Text != longText {
				t.Fatal("gc recorded another text")
			}
			f.assertSavedText(t, "finished", false)
		})
	}
}

func TestLaterSweepRecordsTheFullText(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	f.gc.Configure(func(g *fakegc.Server) { g.FailTranscript = true })
	if r := f.runCommand(t, "/commands/publish", textCommand("later", longText)); !r.Delivered || r.Recorded {
		t.Fatalf("%+v", r)
	}
	f.assertSavedText(t, "waiting to be recorded", true)
	f.gc.Configure(func(g *fakegc.Server) { g.FailTranscript = false })
	f.restart(t)
	before := len(f.gc.Published())
	if err := f.s.RetryPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := f.gc.Published()
	if len(sent) != before+1 || sent[before].Text != longText || !f.l.Sends["later"].Recorded || f.count() != 2 {
		t.Fatalf("recorded %d times, or another text; posts=%d", len(sent)-before, f.count())
	}
	f.assertSavedText(t, "recorded", false)
}

func TestReturnedFailureRetriesWithItsText(t *testing.T) {
	text := "see " + secret
	for _, mode := range []string{"callback", "gc refusal", "no session", "upload"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			owner := "session"
			if mode == "gc refusal" {
				owner = "someone-else"
			}
			f.gc.Bind(conversation("spaces/room"), owner)
			f.onCreate(t, failPart("-1"))
			cmd, path := textCommand("again", text), "/commands/publish"
			if mode == "no session" {
				cmd["session_id"] = ""
			}
			if mode == "upload" {
				cmd["path"], path = f.uploadFile(t), "/commands/upload"
			}
			attempt := func() bool {
				if mode == "callback" {
					return f.send(t, wire.PublishRequest{Conversation: conversation("spaces/room"), Text: text, IdempotencyKey: "again"}).Delivered
				}
				return f.runCommand(t, path, cmd).Delivered
			}
			if attempt() || f.count() != 0 {
				t.Fatal("the failing attempt was delivered")
			}
			f.assertSavedText(t, "returned failure", false)
			f.restart(t)
			// No sweep may take up a failure its caller owns.
			if err := f.s.RetryPending(t.Context()); err != nil || f.count() != 0 {
				t.Fatalf("sweep: %v posts=%d", err, f.count())
			}
			f.gc.Bind(conversation("spaces/room"), "session")
			if !attempt() || f.count() != 1 || f.posted(t, "again") != text {
				t.Fatalf("retry posted %d messages, or another text", f.count())
			}
			if sent := f.gc.Published(); (mode == "gc refusal" || mode == "upload") && (len(sent) == 0 || sent[len(sent)-1].Text != text) {
				t.Fatal("gc recorded another text")
			}
			f.assertSavedText(t, "retried", false)
		})
	}
}

// refuseRecording delivers a post whose recording gc definitely refuses.
func refuseRecording(t *testing.T, f *fixture, text string) CommandResult {
	t.Helper()
	p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: text, IdempotencyKey: "refused"}
	if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
		t.Fatal(err)
	}
	if !f.send(t, p).Delivered {
		t.Fatal("not delivered")
	}
	f.assertSavedText(t, "delivered and still to be recorded", true)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 403, map[string]any{"code": "forbidden", "detail": "not yours"})
	}))
	defer h.Close()
	f.s.SetClients(f.options.Chat, gcclient.New(h.URL, "examplecity"))
	r := f.runCommand(t, "/commands/publish", textCommand("refused", text))
	if !r.Delivered || r.Recorded || r.FailureKind == "" {
		t.Fatalf("%+v", r)
	}
	return r
}

func TestRefusedRecordingRetriesWithItsText(t *testing.T) {
	f := setup(t)
	first := refuseRecording(t, f, longText)
	f.assertSavedText(t, "refused", false)
	f.restart(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	// A passing failure of the retry hands the recording to the sweep, which
	// has only the saved text.
	f.gc.Configure(func(g *fakegc.Server) { g.FailTranscript = true })
	if r := f.runCommand(t, "/commands/publish", textCommand("refused", longText)); !r.Delivered || r.Recorded || r.MessageID != first.MessageID {
		t.Fatalf("%+v", r)
	}
	f.assertSavedText(t, "waiting for the sweep", true)
	f.gc.Configure(func(g *fakegc.Server) { g.FailTranscript = false })
	f.restart(t)
	if err := f.s.RetryPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := f.gc.Published()
	if len(sent) != 2 || sent[0].Text != longText || sent[1].Text != longText || !f.l.Sends["refused"].Recorded || f.count() != 2 {
		t.Fatalf("recorded %d times, or another text; posts=%d", len(sent), f.count())
	}
	f.assertSavedText(t, "recorded", false)
}

func TestRetryWithAnotherTextPostsAndRecordsNothing(t *testing.T) {
	other := "another " + secret
	t.Run("nothing posted", func(t *testing.T) {
		f := setup(t)
		f.gc.Bind(conversation("spaces/room"), "session")
		f.onCreate(t, failPart("-1"))
		if f.runCommand(t, "/commands/publish", textCommand("key", longText)).Delivered {
			t.Fatal("delivered")
		}
		f.restart(t)
		if r := f.runCommand(t, "/commands/publish", textCommand("key", other)); r.Delivered || r.FailureKind != "permanent" || r.RetryAfter != 0 || r.Reason == "" || f.count() != 0 {
			t.Fatalf("%+v posts=%d", r, f.count())
		}
		if r := f.runCommand(t, "/commands/publish", textCommand("key", longText)); !r.Delivered || !r.Recorded || f.count() != 2 {
			t.Fatalf("the first text no longer goes: %+v", r)
		}
	})
	t.Run("part 1 posted", func(t *testing.T) {
		f := setup(t)
		p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: longText, IdempotencyKey: "key"}
		f.onCreate(t, failPart("-2"))
		if f.send(t, p).Delivered {
			t.Fatal("delivered")
		}
		f.restart(t)
		p.Text = longText + "more"
		if r := f.send(t, p); r.Delivered || r.FailureKind != "permanent" || f.count() != 1 {
			t.Fatalf("%+v posts=%d", r, f.count())
		}
		p.Text = longText
		if r := f.send(t, p); !r.Delivered || f.count() != 2 || words(f.posted(t, "key")) != words(longText) {
			t.Fatalf("the first text no longer finishes: %+v posts=%d", r, f.count())
		}
	})
	t.Run("recording refused", func(t *testing.T) {
		f := setup(t)
		first := refuseRecording(t, f, longText)
		f.restart(t)
		f.gc.Bind(conversation("spaces/room"), "session")
		if r := f.runCommand(t, "/commands/publish", textCommand("refused", other)); !r.Delivered || r.Recorded || r.MessageID != first.MessageID || r.FailureKind != "permanent" || r.Reason == "" || len(f.gc.Published()) != 0 {
			t.Fatalf("%+v recorded=%d", r, len(f.gc.Published()))
		}
		if r := f.runCommand(t, "/commands/publish", textCommand("refused", longText)); !r.Recorded {
			t.Fatalf("%+v", r)
		}
	})
}

// The parts of a message were cut from its text by the adapter that first sent
// it. A retry must not add a part cut in another way to one Google already has,
// also when Google's answer to that one was lost.
func TestRetryNeverJoinsPartsCutDifferently(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		fail       func(*testing.T, *fixture)
		delivered  bool
	}{
		{name: "part 1 posted", text: "mayor: " + longText, fail: func(t *testing.T, f *fixture) { f.onCreate(t, failPart("-2")) }},
		{name: "answer to part 1 lost", text: "mayor: " + longText, fail: func(t *testing.T, f *fixture) { f.loseAnswers(t) }},
		{name: "one part", text: "mayor: see " + secret, fail: func(t *testing.T, f *fixture) { f.onCreate(t, failPart("-1")) }, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: tc.text, IdempotencyKey: "cut"}
			tc.fail(t, f)
			if f.send(t, p).Delivered {
				t.Fatal("delivered")
			}
			f.restart(t)
			f.s.SetClients(f.options.Chat, f.options.GC)
			cfg := *f.cfg
			cfg.Settings.Identities = []config.Identity{{Name: "example", Agent: "renamed"}}
			f.s.SetConfig(cfg)
			posts := f.count()
			r := f.send(t, p)
			if tc.delivered && (!r.Delivered || f.posted(t, "cut") != tc.text) {
				t.Fatalf("a message of one part was not sent whole: %+v", r)
			}
			if !tc.delivered && (r.Delivered || r.FailureKind != "permanent" || f.count() != posts) {
				t.Fatalf("joined unlike parts: %+v posts=%d", r, f.count())
			}
			f.assertSavedText(t, "answered", false)
		})
	}
}

// loseAnswers lets Google store each create and cuts off its answer.
func (f *fixture) loseAnswers(t *testing.T) {
	t.Helper()
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
			resp.Body.Close()
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": []string{"60"}}, Body: io.NopCloser(strings.NewReader("lost")), Request: r}, nil
		}
		return resp, err
	})}
	c, err := chat.New(t.Context(), client, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetClients(c, f.options.GC)
}

// A callback retry brings its text with it, so none of it goes back to disk:
// a crash before the answer would leave it there with nobody to finish it.
func TestCallbackRetryKeepsItsTextInMemory(t *testing.T) {
	f := setup(t)
	p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: longText, IdempotencyKey: "memory"}
	f.onCreate(t, failPart("-1"))
	if f.send(t, p).Delivered {
		t.Fatal("delivered")
	}
	creates := 0
	f.onCreate(t, func(*http.Request) *http.Response {
		creates++
		f.assertSavedText(t, "during the retry", false)
		return nil
	})
	if r := f.send(t, p); !r.Delivered || creates != 2 || words(f.posted(t, "memory")) != words(longText) {
		t.Fatalf("%+v creates=%d", r, creates)
	}
	f.assertSavedText(t, "finished", false)
}

// The oldest records have no request. Their parts alone tell what was sent.
func TestRecordWithoutRequestRefusesAnotherText(t *testing.T) {
	f := setup(t)
	f.l.Sends["old"] = &ledger.SendState{Key: "old", Space: "spaces/room", Parts: []ledger.SendPart{{RequestID: "old-1", Text: "see " + secret}}}
	p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: "see " + secret, IdempotencyKey: "old"}
	f.onCreate(t, failPart("-1"))
	if f.send(t, p).Delivered {
		t.Fatal("delivered")
	}
	f.assertSavedText(t, "returned failure", false)
	f.restart(t)
	first := p.Text
	p.Text = "another " + secret
	if r := f.send(t, p); r.Delivered || r.FailureKind != "permanent" || f.count() != 0 {
		t.Fatalf("%+v posts=%d", r, f.count())
	}
	p.Text = first
	if r := f.send(t, p); !r.Delivered || f.posted(t, "old") != first {
		t.Fatalf("%+v", r)
	}
	f.assertSavedText(t, "finished", false)
}

func TestReplayOfFinishedSendReturnsItsReceipt(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: longText, IdempotencyKey: "callback"}
	receipt := f.send(t, p)
	first := f.runCommand(t, "/commands/publish", textCommand("command", longText))
	if !receipt.Delivered || !first.Recorded || f.count() != 4 {
		t.Fatalf("%+v %+v posts=%d", receipt, first, f.count())
	}
	recorded := len(f.gc.Published())
	f.restart(t)
	again, _ := json.Marshal(f.send(t, p))
	want, _ := json.Marshal(receipt)
	if string(again) != string(want) {
		t.Fatalf("receipt %s, want %s", again, want)
	}
	if r := f.runCommand(t, "/commands/publish", textCommand("command", longText)); r != first {
		t.Fatalf("result %+v, want %+v", r, first)
	}
	if f.count() != 4 || len(f.gc.Published()) != recorded {
		t.Fatalf("a replay posted or recorded: posts=%d recorded=%d", f.count(), len(f.gc.Published()))
	}
	f.assertSavedText(t, "replayed", false)
}

// A command can return a failure while gc's callback is still posting. The
// callback's success then hands the recording to the sweep, with the text.
func TestCallbackOutlivingItsCommandKeepsTheText(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	p := wire.PublishRequest{SessionID: "session", Conversation: conversation("spaces/room"), Text: longText, IdempotencyKey: "late"}
	if err := f.s.prepare(t.Context(), p, nil, true); err != nil {
		t.Fatal(err)
	}
	f.onCreate(t, func(r *http.Request) *http.Response {
		if strings.HasSuffix(r.URL.Query().Get("requestId"), "-1") {
			if err := f.s.stopRetry(context.Background(), p, f.s.failure(p, errors.New("gc unavailable")), "gc unavailable"); err != nil {
				t.Error(err)
			}
			f.assertSavedText(t, "failure returned", false)
		}
		return nil
	})
	if !f.send(t, p).Delivered || f.count() != 2 || words(f.posted(t, "late")) != words(longText) {
		t.Fatalf("the callback posted %d messages, or another text", f.count())
	}
	f.assertSavedText(t, "delivered late", true)
	f.restart(t)
	if err := f.s.RetryPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sent := f.gc.Published(); len(sent) != 1 || sent[0].Text != longText || !f.l.Sends["late"].Recorded || f.count() != 2 {
		t.Fatalf("recorded %d times, or another text; posts=%d", len(sent), f.count())
	}
	f.assertSavedText(t, "recorded", false)
}

func TestNeverSilentAfterRestartTellsWordsFromFile(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		upload     bool
		notices    int
	}{
		{name: "post with words", text: "see " + secret},
		{name: "file with words", text: "see " + secret, upload: true},
		{name: "file without words", upload: true, notices: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.gc.Bind(conversation("spaces/room"), "session")
			now := time.Now()
			// The notices file of the first run is lost: only the ledger can say
			// that the session answered.
			cmd, path := textCommand("answer", tc.text), "/commands/publish"
			if tc.upload {
				cmd["path"], path = f.uploadFile(t), "/commands/upload"
			}
			if r := f.runCommand(t, path, cmd); !r.Delivered || !r.Recorded {
				t.Fatalf("%+v", r)
			}
			f.assertSavedText(t, "finished", false)
			f.restart(t)
			posts := 0
			e, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "notices.json"), Now: func() time.Time { return now },
				Post: func(context.Context, neversilent.Message, string) error { posts++; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.Track(neversilent.Message{ID: "question", Conversation: "spaces/room", Targets: []string{"session"}, Created: now.Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			if err := e.Stop("question", false); err != nil {
				t.Fatal(err)
			}
			if err := inbound.ReconcileNeverSilent(f.l, e); err != nil {
				t.Fatal(err)
			}
			now = now.Add(5 * time.Minute)
			if err := e.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if posts != tc.notices {
				t.Fatalf("notices=%d, want %d", posts, tc.notices)
			}
		})
	}
}

// oldSends are records in the shape written before a finished send lost its
// text: one finished, one broken off after part 1, one waiting to be recorded,
// and one whose failure its caller holds.
const oldSends = `{
 "finished": {"key":"finished","space":"spaces/room","thread":"spaces/room/threads/one","parts":[{"request_id":"finished-1","text":"old finished","message_name":"spaces/room/messages/one","sent_at":"2026-10-22T10:00:00Z"}],
  "receipt":{"message_id":"spaces/room/messages/one","conversation":CONV,"delivered":true,"metadata":{"parts":"1","thread":"spaces/room/threads/one"}},"recorded":true,"created":"2026-10-22T10:00:00Z",
  "request":{"session_id":"session","conversation":CONV,"text":"old finished","idempotency_key":"finished"}},
 "broken": {"key":"broken","space":"spaces/room","thread":"","parts":[{"request_id":"broken-1","text":"old part one","message_name":"spaces/room/messages/two","sent_at":"2026-10-22T10:00:00Z"},{"request_id":"broken-2","text":"old part two","message_name":""}],
  "receipt":null,"recorded":false,"created":"2026-10-22T10:00:00Z","record_pending":true,
  "request":{"session_id":"session","conversation":CONV,"text":"old broken","idempotency_key":"broken"}},
 "waiting": {"key":"waiting","space":"spaces/room","thread":"spaces/room/threads/three","parts":[{"request_id":"waiting-1","text":"old waiting","message_name":"spaces/room/messages/three","sent_at":"2026-10-22T10:00:00Z"}],
  "receipt":{"message_id":"spaces/room/messages/three","conversation":CONV,"delivered":true,"metadata":{"parts":"1","thread":"spaces/room/threads/three"}},"recorded":false,"created":"2026-10-22T10:00:00Z","record_pending":true,
  "request":{"session_id":"session","conversation":CONV,"text":"old waiting","idempotency_key":"waiting"}},
 "failed": {"key":"failed","space":"spaces/room","thread":"","parts":[{"request_id":"failed-1","text":"old failed","message_name":""}],
  "receipt":{"conversation":CONV,"delivered":false,"failure_kind":"transient"},"recorded":false,"created":"2026-10-22T10:00:00Z",
  "request":{"session_id":"session","conversation":CONV,"text":"old failed","idempotency_key":"failed"}}
}`

func TestSendsSavedBeforeThisChangeBehaveAsBefore(t *testing.T) {
	f := setup(t)
	f.gc.Bind(conversation("spaces/room"), "session")
	conv, err := json.Marshal(conversation("spaces/room"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.l.Save(f.options.LedgerPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.options.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	state := decode[map[string]json.RawMessage](t, data)
	state["sends"] = json.RawMessage(strings.ReplaceAll(oldSends, "CONV", string(conv)))
	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.options.LedgerPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	if err := f.s.RetryPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	texts := map[string]bool{}
	for _, sent := range f.gc.Published() {
		texts[sent.Text] = true
	}
	if f.count() != 1 || f.posted(t, "broken") != "old part two" || len(texts) != 2 || !texts["old broken"] || !texts["old waiting"] {
		t.Fatalf("in-flight records: posts=%d recorded=%v", f.count(), texts)
	}
	if r := f.runCommand(t, "/commands/publish", textCommand("finished", "old finished")); !r.Delivered || !r.Recorded || r.MessageID != "spaces/room/messages/one" || f.count() != 1 {
		t.Fatalf("finished record: %+v posts=%d", r, f.count())
	}
	// Its saved text still answers for a failure kept from before.
	if r := f.runCommand(t, "/commands/publish", textCommand("failed", "ignored")); !r.Delivered || !r.Recorded || f.posted(t, "failed") != "old failed" {
		t.Fatalf("failed record: %+v", r)
	}
	saved, err := os.ReadFile(f.options.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"old part two", "old broken", "old waiting", "old failed"} {
		if strings.Contains(string(saved), text) {
			t.Errorf("%q outlived its send", text)
		}
	}
}
