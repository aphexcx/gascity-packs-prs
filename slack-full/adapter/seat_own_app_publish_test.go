package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for gp-bs9bt: seats post on their own Slack apps through /publish and
// /publish-file, fall back cleanly to the switchboard on ok:false, report who
// posted in receipt metadata, receive untagged thread replies in both company
// and non-company rooms, and never echo back as an ask.

const (
	seatTestSwitchboardToken = "xoxb-switchboard-test"
	seatTestSwitchboardAppID = "A0SWITCH01"
	seatTestBoxesToken       = "xoxb-seat-boxes-test"
	seatTestBoxesAppID       = "A0BOXES01"
	seatTestBoxesBotUser     = "U0BOXES01"
	seatTestCardsToken       = "xoxb-seat-cards-test"
	seatTestCardsAppID       = "A0CARDS01"
	seatTestCardsBotUser     = "U0CARDS01"
)

type testFileReceipt struct {
	Conversation conversationRef   `json:"conversation"`
	FileID       string            `json:"file_id,omitempty"`
	Delivered    bool              `json:"delivered"`
	FailureKind  string            `json:"failure_kind,omitempty"`
	Error        string            `json:"error,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

type seatPublishFixture struct {
	cfg     config
	ident   *identityRegistry
	dedup   *publishDedupCache
	secrets string
}

func writeSecretsTokens(t *testing.T, tokens map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	sdir := filepath.Join(dir, "secrets")
	if err := os.Mkdir(sdir, 0o700); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(sdir, 0o700) })
	for agent, tok := range tokens {
		p := filepath.Join(sdir, "bot-token-"+agent+".txt")
		if err := os.WriteFile(p, []byte(tok), 0o600); err != nil {
			t.Fatalf("write token %s: %v", agent, err)
		}
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatalf("chmod token %s: %v", agent, err)
		}
	}
	return sdir
}

func newSeatPublishFixture(
	t *testing.T,
	gcURL string,
	df *companyDirectoryFile,
	bf *companyBindingsFile,
	dmf *dmBindingsFile,
	secretsDir string,
) seatPublishFixture {
	t.Helper()
	root := t.TempDir()
	dirStore := &companyDirectoryStore{}
	if df != nil {
		dirPath := filepath.Join(root, "company_directory.json")
		if err := os.WriteFile(dirPath, marshalDirectory(t, *df), 0o600); err != nil {
			t.Fatalf("write dir: %v", err)
		}
		if err := dirStore.Load(dirPath); err != nil {
			t.Fatalf("load dir: %v", err)
		}
	}
	bindStore := &companyBindingsStore{}
	if bf != nil {
		bindPath := filepath.Join(root, "company_bindings.json")
		if err := os.WriteFile(bindPath, marshalBindings(t, *bf), 0o600); err != nil {
			t.Fatalf("write bindings: %v", err)
		}
		if err := bindStore.Load(bindPath, dirStore.Snapshot()); err != nil {
			t.Fatalf("load bindings: %v", err)
		}
	}
	dmPath := filepath.Join(root, "dm_bindings.json")
	if dmf != nil {
		raw, err := json.Marshal(*dmf)
		if err != nil {
			t.Fatalf("marshal dm bindings: %v", err)
		}
		if err := os.WriteFile(dmPath, raw, 0o600); err != nil {
			t.Fatalf("write dm bindings: %v", err)
		}
	}
	own, err := newOwnThreadRegistry(filepath.Join(root, "own_threads.json"))
	if err != nil {
		t.Fatalf("newOwnThreadRegistry: %v", err)
	}
	ident, err := newIdentityRegistry("")
	if err != nil {
		t.Fatalf("newIdentityRegistry: %v", err)
	}
	uploadRoot := filepath.Join(root, "uploads")
	if err := os.MkdirAll(uploadRoot, 0o700); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(uploadRoot); err == nil {
		uploadRoot = resolved
	}
	cfg := config{
		gcAPIBase:             gcURL,
		cityName:              "test-city",
		provider:              "slack",
		accountID:             testTeamID,
		slackBotToken:         seatTestSwitchboardToken,
		slackAppID:            seatTestSwitchboardAppID,
		companySecretsDir:     secretsDir,
		companyDMBindingsPath: dmPath,
		ownThreads:            own,
		fileUploadRoot:        uploadRoot,
		dispatchSem:           make(chan struct{}, 4),
	}
	gw := newCompanyGateway(cfg, dirStore, bindStore, nil)
	gw.assumeRead = true // these fakes of gc keep no transcript: a lane would look for its line for ever
	cfg.companyGateway = gw
	return seatPublishFixture{
		cfg:     cfg,
		ident:   ident,
		dedup:   newPublishDedupCache(publishDedupTTL),
		secrets: secretsDir,
	}
}

func standardSeatDirectory() companyDirectoryFile {
	return companyDirectoryFile{
		SchemaVersion: 1,
		Agents: []CompanyAgent{
			{Name: "boxes-intake", AppID: seatTestBoxesAppID, BotUserID: seatTestBoxesBotUser},
			{Name: "cards", AppID: seatTestCardsAppID, BotUserID: seatTestCardsBotUser},
		},
		Rooms: []CompanyRoom{
			{
				Name:        "example-room",
				TeamID:      testTeamID,
				ChannelID:   "C_COMP_1",
				Members:     []string{"boxes-intake", "cards"},
				AmbientWake: []string{"boxes-intake"},
				MentionWake: []string{"boxes-intake", "cards"},
			},
		},
	}
}

func newSessionInfoGCStub(t *testing.T, records map[string]map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/session/") {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			sid := parts[len(parts)-1]
			if rec, ok := records[sid]; ok {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(rec)
				return
			}
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type recordedSlackPost struct {
	auth string
	req  slackPostMessageReq
}

// Item 1: resolve session to seat via gc session record + dm_bindings.json
// (with canonicalSessionKey dot/dunder matching) and company_bindings.json,
// and treat missing row / no directory / bad token / conflicting rows as non-seat.
func TestSeatPublish_ResolvesViaDMBindingsAndGCSessionRecord(t *testing.T) {
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-example": {
			"id":           "ci-wisp-example",
			"alias":        "boxes.intake",
			"session_name": "boxes__intake",
		},
	})
	df := standardSeatDirectory()
	dmf := dmBindingsFile{
		SchemaVersion: 1,
		DMBindings: []DMBinding{
			{Agent: "boxes-intake", Session: "boxes__intake"},
		},
	}
	sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
	fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
	if err := fix.ident.Set("ci-wisp-example", identityRecord{
		Username:  "Example Seat",
		IconURL:   "https://example.test/example-seat.png",
		IconEmoji: ":owl:",
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var posts []recordedSlackPost
	var readbackAuths []string
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			var req slackPostMessageReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			posts = append(posts, recordedSlackPost{auth: r.Header.Get("Authorization"), req: req})
			mu.Unlock()
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000100","message":{"thread_ts":""}}`)
		case strings.HasSuffix(r.URL.Path, "/conversations.history"):
			mu.Lock()
			readbackAuths = append(readbackAuths, r.Header.Get("Authorization"))
			mu.Unlock()
			_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000100","text":"hello from seat"}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(slackSrv.Close)
	withSlackAPIStub(t, slackSrv)

	handler := handlePublish(fix.cfg, fix.ident, nil, fix.dedup)
	body := `{"session_id":"ci-wisp-example","conversation":{"conversation_id":"C0123","kind":"room"},"text":"hello from seat"}`
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var receipt publishReceipt
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if !receipt.Delivered || receipt.MessageID != "1700.000100" {
		t.Fatalf("receipt = %+v, want delivered 1700.000100", receipt)
	}
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(posts))
	}
	if posts[0].auth != "Bearer "+seatTestBoxesToken {
		t.Errorf("post auth = %q, want seat token", posts[0].auth)
	}
	if posts[0].req.Username != "" || posts[0].req.IconURL != "" || posts[0].req.IconEmoji != "" {
		t.Errorf("seat own-app post must not send username/icon override, got %+v", posts[0].req)
	}
	if len(readbackAuths) != 1 || readbackAuths[0] != "Bearer "+seatTestBoxesToken {
		t.Errorf("readback auths = %v, want a single readback on the seat's own token", readbackAuths)
	}
	if receipt.Metadata["posted_as"] != "boxes-intake" {
		t.Errorf("metadata.posted_as = %q, want boxes-intake (meta=%v)", receipt.Metadata["posted_as"], receipt.Metadata)
	}
	if receipt.Metadata["posted_app_id"] != seatTestBoxesAppID {
		t.Errorf("metadata.posted_app_id = %q, want %s (meta=%v)", receipt.Metadata["posted_app_id"], seatTestBoxesAppID, receipt.Metadata)
	}
	if _, hasOwnApp := receipt.Metadata["own_app"]; hasOwnApp {
		t.Errorf("successful own-app post must not carry own_app error: %v", receipt.Metadata)
	}
	// Item 5(a): confirmed own-app text post writes the thread's row for the posting session.
	posters, known := fix.cfg.ownThreads.posters("C0123", "1700.000100")
	if !known || len(posters) != 1 || posters[0] != "ci-wisp-example" {
		t.Errorf("ownThreads posters = %v (known=%v), want [ci-wisp-example]", posters, known)
	}
}

func TestSeatPublish_ResolvesViaCompanyBindings(t *testing.T) {
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-cards": {
			"id":           "ci-wisp-cards",
			"alias":        "cards",
			"session_name": "cards",
		},
	})
	df := standardSeatDirectory()
	bf := companyBindingsFile{
		SchemaVersion: 1,
		Bindings: []CompanyBinding{
			{Room: "example-room", Agent: "cards", Session: "cards"},
		},
	}
	sdir := writeSecretsTokens(t, map[string]string{"cards": seatTestCardsToken})
	fix := newSeatPublishFixture(t, gcSrv.URL, &df, &bf, nil, sdir)

	var gotAuth string
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			gotAuth = r.Header.Get("Authorization")
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000200"}`)
		case strings.HasSuffix(r.URL.Path, "/conversations.history"):
			_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000200","text":"hi"}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(slackSrv.Close)
	withSlackAPIStub(t, slackSrv)

	w := httptest.NewRecorder()
	handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish",
		strings.NewReader(`{"session_id":"ci-wisp-cards","conversation":{"conversation_id":"C0123","kind":"room"},"text":"hi"}`)))
	var receipt publishReceipt
	_ = json.Unmarshal(w.Body.Bytes(), &receipt)
	if !receipt.Delivered || gotAuth != "Bearer "+seatTestCardsToken || receipt.Metadata["posted_as"] != "cards" || receipt.Metadata["posted_app_id"] != seatTestCardsAppID {
		t.Fatalf("got auth=%q receipt=%+v, want cards own-app delivery", gotAuth, receipt)
	}
}

func TestSeatPublish_NonSeatCasesStayOnSwitchboard(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, gcURL string) seatPublishFixture
		sessionID string
	}{
		{
			name:      "no binding row",
			sessionID: "ci-wisp-worker",
			setup: func(t *testing.T, gcURL string) seatPublishFixture {
				df := standardSeatDirectory()
				dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
				sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
				return newSeatPublishFixture(t, gcURL, &df, nil, &dmf, sdir)
			},
		},
		{
			name:      "no loaded directory",
			sessionID: "ci-wisp-example",
			setup: func(t *testing.T, gcURL string) seatPublishFixture {
				sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
				return newSeatPublishFixture(t, gcURL, nil, nil, nil, sdir)
			},
		},
		{
			name:      "unloadable token (lax mode)",
			sessionID: "ci-wisp-example",
			setup: func(t *testing.T, gcURL string) seatPublishFixture {
				df := standardSeatDirectory()
				dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
				sdir := writeTokenFile(t, "boxes-intake", seatTestBoxesToken, 0o700, 0o644)
				return newSeatPublishFixture(t, gcURL, &df, nil, &dmf, sdir)
			},
		},
		{
			name:      "conflicting rows naming two agents",
			sessionID: "ci-wisp-example",
			setup: func(t *testing.T, gcURL string) seatPublishFixture {
				df := standardSeatDirectory()
				dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
				bf := companyBindingsFile{SchemaVersion: 1, Bindings: []CompanyBinding{{Room: "example-room", Agent: "cards", Session: "boxes-intake"}}}
				sdir := writeSecretsTokens(t, map[string]string{
					"boxes-intake": seatTestBoxesToken,
					"cards":        seatTestCardsToken,
				})
				return newSeatPublishFixture(t, gcURL, &df, &bf, &dmf, sdir)
			},
		},
	}

	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
		"ci-wisp-worker":  {"id": "ci-wisp-worker", "alias": "worker", "session_name": "worker"},
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fix := tc.setup(t, gcSrv.URL)
			_ = fix.ident.Set(tc.sessionID, identityRecord{Username: "Stored Name", IconURL: "https://example.test/i.png"})
			var posts []recordedSlackPost
			slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
					var req slackPostMessageReq
					_ = json.NewDecoder(r.Body).Decode(&req)
					posts = append(posts, recordedSlackPost{auth: r.Header.Get("Authorization"), req: req})
					_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000300"}`)
				case strings.HasSuffix(r.URL.Path, "/conversations.history"):
					_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000300","text":"plain"}]}`)
				default:
					_, _ = fmt.Fprint(w, `{"ok":true}`)
				}
			}))
			t.Cleanup(slackSrv.Close)
			withSlackAPIStub(t, slackSrv)

			body := fmt.Sprintf(`{"session_id":%q,"conversation":{"conversation_id":"C0123","kind":"room"},"text":"plain"}`, tc.sessionID)
			w := httptest.NewRecorder()
			handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(body)))
			var receipt publishReceipt
			_ = json.Unmarshal(w.Body.Bytes(), &receipt)
			if !receipt.Delivered || len(posts) != 1 {
				t.Fatalf("posts=%d receipt=%+v", len(posts), receipt)
			}
			if posts[0].auth != "Bearer "+seatTestSwitchboardToken {
				t.Errorf("auth = %q, want switchboard token", posts[0].auth)
			}
			if posts[0].req.Username != "Stored Name" || posts[0].req.IconURL != "https://example.test/i.png" {
				t.Errorf("non-seat post must preserve identity override, got %+v", posts[0].req)
			}
			if receipt.Metadata["posted_as"] != "switchboard" || receipt.Metadata["posted_app_id"] != seatTestSwitchboardAppID {
				t.Errorf("metadata = %v, want posted_as=switchboard posted_app_id=%s", receipt.Metadata, seatTestSwitchboardAppID)
			}
			if _, hasOwn := receipt.Metadata["own_app"]; hasOwn {
				t.Errorf("non-seat must not report own_app fallback: %v", receipt.Metadata)
			}
		})
	}
}

// Item 2: switchboard readback fails -> receipt stays unconfirmed and no own_threads row is written.
func TestSeatPublish_OwnAppUnconfirmedReadbackWritesNoThreadRow(t *testing.T) {
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
	})
	df := standardSeatDirectory()
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
	fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)

	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000400"}`)
		case strings.HasSuffix(r.URL.Path, "/conversations.history"):
			_, _ = fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`)
		default:
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(slackSrv.Close)
	withSlackAPIStub(t, slackSrv)

	w := httptest.NewRecorder()
	handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish",
		strings.NewReader(`{"session_id":"ci-wisp-example","conversation":{"conversation_id":"C0123","kind":"room"},"text":"blind channel"}`)))
	var receipt publishReceipt
	_ = json.Unmarshal(w.Body.Bytes(), &receipt)
	if !receipt.Delivered || publishReadbackConfirmed(receipt) {
		t.Fatalf("want delivered but unconfirmed receipt, got %+v", receipt)
	}
	if receipt.Metadata["posted_as"] != "boxes-intake" || receipt.Metadata["posted_app_id"] != seatTestBoxesAppID {
		t.Errorf("metadata = %v, want posted_as=boxes-intake posted_app_id=%s", receipt.Metadata, seatTestBoxesAppID)
	}
	if _, known := fix.cfg.ownThreads.posters("C0123", "1700.000400"); known {
		t.Errorf("unconfirmed readback must write no own_threads row")
	}
}

// Item 2 & 3: ok:false from seat's app falls back ONCE to switchboard with override;
// WARN log only for error words other than not_in_channel / channel_not_found.
func TestSeatPublish_OwnAppOKFalseFallsBackOnceToSwitchboard(t *testing.T) {
	for _, tc := range []struct {
		errWord  string
		wantWarn bool
	}{
		{errWord: "not_in_channel", wantWarn: false},
		{errWord: "channel_not_found", wantWarn: false},
		{errWord: "restricted_action", wantWarn: true},
	} {
		t.Run(tc.errWord, func(t *testing.T) {
			logs := captureLogs(t)
			gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
				"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
			})
			df := standardSeatDirectory()
			dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
			sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
			fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
			_ = fix.ident.Set("ci-wisp-example", identityRecord{Username: "Example Seat", IconURL: "https://example.test/example-seat.png"})

			var posts []recordedSlackPost
			slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
					var req slackPostMessageReq
					_ = json.NewDecoder(r.Body).Decode(&req)
					auth := r.Header.Get("Authorization")
					posts = append(posts, recordedSlackPost{auth: auth, req: req})
					if auth == "Bearer "+seatTestBoxesToken {
						_, _ = fmt.Fprintf(w, `{"ok":false,"error":%q}`, tc.errWord)
						return
					}
					_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000500"}`)
				case strings.HasSuffix(r.URL.Path, "/conversations.history"):
					_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000500","text":"fallback msg"}]}`)
				default:
					_, _ = fmt.Fprint(w, `{"ok":true}`)
				}
			}))
			t.Cleanup(slackSrv.Close)
			withSlackAPIStub(t, slackSrv)

			w := httptest.NewRecorder()
			handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish",
				strings.NewReader(`{"session_id":"ci-wisp-example","conversation":{"conversation_id":"C0123","kind":"room"},"text":"fallback msg"}`)))
			var receipt publishReceipt
			_ = json.Unmarshal(w.Body.Bytes(), &receipt)

			if !receipt.Delivered || len(posts) != 2 {
				t.Fatalf("posts=%d receipt=%+v, want 2 posts (seat then switchboard) and delivered", len(posts), receipt)
			}
			if posts[0].auth != "Bearer "+seatTestBoxesToken || posts[0].req.Username != "" {
				t.Errorf("post[0] = %+v, want seat token with no override", posts[0])
			}
			if posts[1].auth != "Bearer "+seatTestSwitchboardToken || posts[1].req.Username != "Example Seat" || posts[1].req.IconURL != "https://example.test/example-seat.png" {
				t.Errorf("post[1] = %+v, want switchboard token with the Example Seat override", posts[1])
			}
			if receipt.Metadata["posted_as"] != "switchboard" || receipt.Metadata["posted_app_id"] != seatTestSwitchboardAppID || receipt.Metadata["own_app"] != tc.errWord {
				t.Errorf("metadata = %v, want posted_as=switchboard posted_app_id=%s own_app=%s", receipt.Metadata, seatTestSwitchboardAppID, tc.errWord)
			}
			warnCount := countLines(logs.String(), "WARN:")
			if tc.wantWarn {
				if warnCount != 1 || !strings.Contains(logs.String(), "boxes-intake") || !strings.Contains(logs.String(), tc.errWord) {
					t.Errorf("want 1 WARN naming boxes-intake and %s, got logs:\n%s", tc.errWord, logs.String())
				}
			} else if warnCount != 0 {
				t.Errorf("want 0 WARN lines for %s, got logs:\n%s", tc.errWord, logs.String())
			}
		})
	}
}

// Item 2: unknown outcome on seat's post (transport error / undecodable answer) -> NO fallback.
func TestSeatPublish_OwnAppUnknownOutcomeNoFallback(t *testing.T) {
	for _, kind := range []string{"transport_close", "bad_json"} {
		t.Run(kind, func(t *testing.T) {
			gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
				"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
			})
			df := standardSeatDirectory()
			dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
			sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
			fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)

			var seatCalls, switchboardCalls atomic.Int64
			slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer "+seatTestBoxesToken {
					seatCalls.Add(1)
					if kind == "transport_close" {
						hj, ok := w.(http.Hijacker)
						if ok {
							conn, _, err := hj.Hijack()
							if err == nil {
								_ = conn.Close()
								return
							}
						}
					}
					_, _ = w.Write([]byte("not-json{{{"))
					return
				}
				switchboardCalls.Add(1)
				_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000600"}`)
			}))
			t.Cleanup(slackSrv.Close)
			withSlackAPIStub(t, slackSrv)

			w := httptest.NewRecorder()
			handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish",
				strings.NewReader(`{"session_id":"ci-wisp-example","conversation":{"conversation_id":"C0123","kind":"room"},"text":"uncertain"}`)))
			var receipt publishReceipt
			_ = json.Unmarshal(w.Body.Bytes(), &receipt)

			if seatCalls.Load() != 1 || switchboardCalls.Load() != 0 {
				t.Fatalf("seatCalls=%d switchboardCalls=%d, want 1 and 0 (no fallback on unknown outcome)", seatCalls.Load(), switchboardCalls.Load())
			}
			if receipt.Delivered || receipt.FailureKind != "transient" {
				t.Fatalf("receipt = %+v, want delivered=false failure_kind=transient", receipt)
			}
		})
	}
}

// Item 2: replay from stored receipt answers whichever app made the original post.
func TestSeatPublish_IdempotentReplayPreservesOriginalApp(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "own_app"
		if fallback {
			name = "switchboard_fallback"
		}
		t.Run(name, func(t *testing.T) {
			gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
				"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
			})
			df := standardSeatDirectory()
			dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
			sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
			fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)

			postCalls := 0
			slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
					postCalls++
					if fallback && r.Header.Get("Authorization") == "Bearer "+seatTestBoxesToken {
						_, _ = fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`)
						return
					}
					_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000700"}`)
				case strings.HasSuffix(r.URL.Path, "/conversations.history"):
					_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000700","text":"replay me"}]}`)
				default:
					_, _ = fmt.Fprint(w, `{"ok":true}`)
				}
			}))
			t.Cleanup(slackSrv.Close)
			withSlackAPIStub(t, slackSrv)

			handler := handlePublish(fix.cfg, fix.ident, nil, fix.dedup)
			reqBody := `{"idempotency_key":"idem-1","session_id":"ci-wisp-example","conversation":{"conversation_id":"C0123","kind":"room"},"text":"replay me"}`
			w1 := httptest.NewRecorder()
			handler(w1, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(reqBody)))
			callsAfterFirst := postCalls

			w2 := httptest.NewRecorder()
			handler(w2, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(reqBody)))
			if postCalls != callsAfterFirst {
				t.Fatalf("replay re-posted: postCalls went %d -> %d", callsAfterFirst, postCalls)
			}
			var r1, r2 publishReceipt
			_ = json.Unmarshal(w1.Body.Bytes(), &r1)
			_ = json.Unmarshal(w2.Body.Bytes(), &r2)
			if r2.Metadata["posted_as"] != r1.Metadata["posted_as"] || r2.Metadata["posted_app_id"] != r1.Metadata["posted_app_id"] || r2.Metadata["own_app"] != r1.Metadata["own_app"] {
				t.Fatalf("replay metadata mismatch: first=%v replay=%v", r1.Metadata, r2.Metadata)
			}
			if fallback && (r2.Metadata["posted_as"] != "switchboard" || r2.Metadata["own_app"] != "not_in_channel") {
				t.Fatalf("fallback replay metadata = %v", r2.Metadata)
			}
			if !fallback && (r2.Metadata["posted_as"] != "boxes-intake" || r2.Metadata["posted_app_id"] != seatTestBoxesAppID) {
				t.Fatalf("own-app replay metadata = %v", r2.Metadata)
			}
		})
	}
}

// Item 4 & 5(a): File uploads via /publish-file.
type fileUploadCounts struct {
	mu       sync.Mutex
	getURL   map[string]int
	putBytes map[string]int
	complete map[string]int
}

func newFileUploadCounts() *fileUploadCounts {
	return &fileUploadCounts{
		getURL:   map[string]int{},
		putBytes: map[string]int{},
		complete: map[string]int{},
	}
}

func TestSeatPublishFile_AllScenarios(t *testing.T) {
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
	})
	df := standardSeatDirectory()
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})

	writeUploadFile := func(t *testing.T, root string) string {
		t.Helper()
		p := filepath.Join(root, "report.txt")
		if err := os.WriteFile(p, []byte("payload bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("lacks files:write scope falls back once to switchboard", func(t *testing.T) {
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
		fpath := writeUploadFile(t, fix.cfg.fileUploadRoot)
		counts := newFileUploadCounts()

		var slackSrv *httptest.Server
		slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			auth := r.Header.Get("Authorization")
			switch {
			case strings.HasSuffix(r.URL.Path, "/files.getUploadURLExternal"):
				counts.mu.Lock()
				counts.getURL[auth]++
				counts.mu.Unlock()
				if auth == "Bearer "+seatTestBoxesToken {
					_, _ = fmt.Fprint(w, `{"ok":false,"error":"missing_scope"}`)
					return
				}
				_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F_SW_1"}`, slackSrv.URL+"/upload/sw")
			case strings.HasPrefix(r.URL.Path, "/upload/"):
				counts.mu.Lock()
				counts.putBytes[r.URL.Path]++
				counts.mu.Unlock()
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = fmt.Fprint(w, "OK - 13")
			case strings.HasSuffix(r.URL.Path, "/files.completeUploadExternal"):
				counts.mu.Lock()
				counts.complete[auth]++
				counts.mu.Unlock()
				_, _ = fmt.Fprint(w, `{"ok":true,"files":[{"id":"F_SW_1"}]}`)
			}
		}))
		t.Cleanup(slackSrv.Close)
		withSlackAPIStub(t, slackSrv)

		body, _ := json.Marshal(publishFileRequest{
			SessionID:    "ci-wisp-example",
			Conversation: conversationRef{ConversationID: "C0123", Kind: "room"},
			FilePath:     fpath,
		})
		w := httptest.NewRecorder()
		handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(body)))
		var receipt testFileReceipt
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)

		if !receipt.Delivered || receipt.FileID != "F_SW_1" {
			t.Fatalf("receipt = %+v, want delivered F_SW_1", receipt)
		}
		if counts.getURL["Bearer "+seatTestBoxesToken] != 1 || counts.putBytes["/upload/seat"] != 0 || counts.complete["Bearer "+seatTestBoxesToken] != 0 {
			t.Errorf("seat upload calls: getURL=%d put=%d complete=%d, want 1/0/0",
				counts.getURL["Bearer "+seatTestBoxesToken], counts.putBytes["/upload/seat"], counts.complete["Bearer "+seatTestBoxesToken])
		}
		if counts.getURL["Bearer "+seatTestSwitchboardToken] != 1 || counts.putBytes["/upload/sw"] != 1 || counts.complete["Bearer "+seatTestSwitchboardToken] != 1 {
			t.Errorf("switchboard upload calls: getURL=%d put=%d complete=%d, want 1/1/1",
				counts.getURL["Bearer "+seatTestSwitchboardToken], counts.putBytes["/upload/sw"], counts.complete["Bearer "+seatTestSwitchboardToken])
		}
		if receipt.Metadata["posted_as"] != "switchboard" || receipt.Metadata["posted_app_id"] != seatTestSwitchboardAppID || receipt.Metadata["own_app"] != "missing_scope" {
			t.Errorf("metadata = %v, want posted_as=switchboard posted_app_id=%s own_app=missing_scope", receipt.Metadata, seatTestSwitchboardAppID)
		}
	})

	t.Run("has scope and in channel runs all three steps on seat token only", func(t *testing.T) {
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
		fpath := writeUploadFile(t, fix.cfg.fileUploadRoot)
		counts := newFileUploadCounts()

		var slackSrv *httptest.Server
		slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			auth := r.Header.Get("Authorization")
			switch {
			case strings.HasSuffix(r.URL.Path, "/files.getUploadURLExternal"):
				counts.mu.Lock()
				counts.getURL[auth]++
				counts.mu.Unlock()
				tag := "sw"
				if auth == "Bearer "+seatTestBoxesToken {
					tag = "seat"
				}
				_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F_SEAT_1"}`, slackSrv.URL+"/upload/"+tag)
			case strings.HasPrefix(r.URL.Path, "/upload/"):
				counts.mu.Lock()
				counts.putBytes[r.URL.Path]++
				counts.mu.Unlock()
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = fmt.Fprint(w, "OK - 13")
			case strings.HasSuffix(r.URL.Path, "/files.completeUploadExternal"):
				counts.mu.Lock()
				counts.complete[auth]++
				counts.mu.Unlock()
				_, _ = fmt.Fprint(w, `{"ok":true,"files":[{"id":"F_SEAT_1"}]}`)
			}
		}))
		t.Cleanup(slackSrv.Close)
		withSlackAPIStub(t, slackSrv)

		body, _ := json.Marshal(publishFileRequest{
			SessionID:    "ci-wisp-example",
			Conversation: conversationRef{ConversationID: "C0123", Kind: "room"},
			FilePath:     fpath,
		})
		w := httptest.NewRecorder()
		handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(body)))
		var receipt testFileReceipt
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)

		if !receipt.Delivered || receipt.FileID != "F_SEAT_1" {
			t.Fatalf("receipt = %+v, want delivered F_SEAT_1", receipt)
		}
		if counts.getURL["Bearer "+seatTestBoxesToken] != 1 || counts.putBytes["/upload/seat"] != 1 || counts.complete["Bearer "+seatTestBoxesToken] != 1 {
			t.Errorf("seat calls = %d/%d/%d, want 1/1/1",
				counts.getURL["Bearer "+seatTestBoxesToken], counts.putBytes["/upload/seat"], counts.complete["Bearer "+seatTestBoxesToken])
		}
		if counts.getURL["Bearer "+seatTestSwitchboardToken] != 0 || counts.putBytes["/upload/sw"] != 0 || counts.complete["Bearer "+seatTestSwitchboardToken] != 0 {
			t.Errorf("switchboard calls = %d/%d/%d, want 0/0/0",
				counts.getURL["Bearer "+seatTestSwitchboardToken], counts.putBytes["/upload/sw"], counts.complete["Bearer "+seatTestSwitchboardToken])
		}
		if receipt.Metadata["posted_as"] != "boxes-intake" || receipt.Metadata["posted_app_id"] != seatTestBoxesAppID {
			t.Errorf("metadata = %v, want posted_as=boxes-intake posted_app_id=%s", receipt.Metadata, seatTestBoxesAppID)
		}
		// Item 5(a): top-level file post still writes no own_threads row.
		if _, known := fix.cfg.ownThreads.posters("C0123", "F_SEAT_1"); known {
			t.Errorf("top-level file post must not write an own_threads row")
		}
	})

	t.Run("not in channel at complete step falls back once to switchboard", func(t *testing.T) {
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
		fpath := writeUploadFile(t, fix.cfg.fileUploadRoot)
		counts := newFileUploadCounts()

		var slackSrv *httptest.Server
		slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			auth := r.Header.Get("Authorization")
			switch {
			case strings.HasSuffix(r.URL.Path, "/files.getUploadURLExternal"):
				counts.mu.Lock()
				counts.getURL[auth]++
				counts.mu.Unlock()
				if auth == "Bearer "+seatTestBoxesToken {
					_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F_SEAT_UNSHARED"}`, slackSrv.URL+"/upload/seat")
					return
				}
				_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F_SW_2"}`, slackSrv.URL+"/upload/sw")
			case strings.HasPrefix(r.URL.Path, "/upload/"):
				counts.mu.Lock()
				counts.putBytes[r.URL.Path]++
				counts.mu.Unlock()
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = fmt.Fprint(w, "OK - 13")
			case strings.HasSuffix(r.URL.Path, "/files.completeUploadExternal"):
				counts.mu.Lock()
				counts.complete[auth]++
				counts.mu.Unlock()
				if auth == "Bearer "+seatTestBoxesToken {
					_, _ = fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"ok":true,"files":[{"id":"F_SW_2"}]}`)
			}
		}))
		t.Cleanup(slackSrv.Close)
		withSlackAPIStub(t, slackSrv)

		body, _ := json.Marshal(publishFileRequest{
			SessionID:    "ci-wisp-example",
			Conversation: conversationRef{ConversationID: "C0123", Kind: "room"},
			FilePath:     fpath,
		})
		w := httptest.NewRecorder()
		handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(body)))
		var receipt testFileReceipt
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)

		if !receipt.Delivered || receipt.FileID != "F_SW_2" {
			t.Fatalf("receipt = %+v, want delivered F_SW_2", receipt)
		}
		if counts.getURL["Bearer "+seatTestBoxesToken] != 1 || counts.putBytes["/upload/seat"] != 1 || counts.complete["Bearer "+seatTestBoxesToken] != 1 {
			t.Errorf("seat calls = %d/%d/%d, want 1/1/1",
				counts.getURL["Bearer "+seatTestBoxesToken], counts.putBytes["/upload/seat"], counts.complete["Bearer "+seatTestBoxesToken])
		}
		if counts.getURL["Bearer "+seatTestSwitchboardToken] != 1 || counts.putBytes["/upload/sw"] != 1 || counts.complete["Bearer "+seatTestSwitchboardToken] != 1 {
			t.Errorf("switchboard calls = %d/%d/%d, want 1/1/1",
				counts.getURL["Bearer "+seatTestSwitchboardToken], counts.putBytes["/upload/sw"], counts.complete["Bearer "+seatTestSwitchboardToken])
		}
		if receipt.Metadata["posted_as"] != "switchboard" || receipt.Metadata["own_app"] != "not_in_channel" {
			t.Errorf("metadata = %v, want posted_as=switchboard own_app=not_in_channel", receipt.Metadata)
		}
	})

	t.Run("unknown outcome on complete step does not fall back", func(t *testing.T) {
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
		fpath := writeUploadFile(t, fix.cfg.fileUploadRoot)
		counts := newFileUploadCounts()

		var slackSrv *httptest.Server
		slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			switch {
			case strings.HasSuffix(r.URL.Path, "/files.getUploadURLExternal"):
				counts.mu.Lock()
				counts.getURL[auth]++
				counts.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F_SEAT_UNKNOWN"}`, slackSrv.URL+"/upload/seat")
			case strings.HasPrefix(r.URL.Path, "/upload/"):
				counts.mu.Lock()
				counts.putBytes[r.URL.Path]++
				counts.mu.Unlock()
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = fmt.Fprint(w, "OK - 13")
			case strings.HasSuffix(r.URL.Path, "/files.completeUploadExternal"):
				counts.mu.Lock()
				counts.complete[auth]++
				counts.mu.Unlock()
				_, _ = w.Write([]byte("corrupt-json{{{"))
			}
		}))
		t.Cleanup(slackSrv.Close)
		withSlackAPIStub(t, slackSrv)

		body, _ := json.Marshal(publishFileRequest{
			SessionID:    "ci-wisp-example",
			Conversation: conversationRef{ConversationID: "C0123", Kind: "room"},
			FilePath:     fpath,
		})
		w := httptest.NewRecorder()
		handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(body)))
		var receipt testFileReceipt
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)

		if receipt.Delivered || receipt.FailureKind != "transient" {
			t.Fatalf("receipt = %+v, want delivered=false failure_kind=transient", receipt)
		}
		if counts.getURL["Bearer "+seatTestSwitchboardToken] != 0 || counts.complete["Bearer "+seatTestSwitchboardToken] != 0 {
			t.Errorf("switchboard must not be called when seat complete outcome is unknown: getURL=%d complete=%d",
				counts.getURL["Bearer "+seatTestSwitchboardToken], counts.complete["Bearer "+seatTestSwitchboardToken])
		}
	})
}

// An ok:false answer that carries no error word is still a refusal: nothing
// was shared, so the receipt must never say delivered for it, and a seat's
// refused upload falls back once to the switchboard like any other refusal.
func TestSeatPublishFile_RefusalWithoutErrorWordIsNotDelivered(t *testing.T) {
	gcSrv := newSessionInfoGCStub(t, map[string]map[string]string{
		"ci-wisp-example": {"id": "ci-wisp-example", "alias": "boxes-intake", "session_name": "boxes-intake"},
		"ci-wisp-plain":   {"id": "ci-wisp-plain", "alias": "plain", "session_name": "plain"},
	})
	df := standardSeatDirectory()
	dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
	const (
		seatAuth  = "Bearer " + seatTestBoxesToken
		swAuth    = "Bearer " + seatTestSwitchboardToken
		firstStep = "/files.getUploadURLExternal"
		lastStep  = "/files.completeUploadExternal"
	)

	for _, step := range []string{firstStep, lastStep} {
		for _, tc := range []struct {
			name          string
			session       string
			refused       []string
			wantDelivered bool
			wantSeatCalls int
			wantOwnApp    string
		}{
			{name: "ordinary session", session: "ci-wisp-plain", refused: []string{swAuth}},
			{name: "seat falls back once", session: "ci-wisp-example", refused: []string{seatAuth}, wantDelivered: true, wantSeatCalls: 1, wantOwnApp: "unknown"},
			{name: "seat and switchboard both refused", session: "ci-wisp-example", refused: []string{seatAuth, swAuth}, wantSeatCalls: 1, wantOwnApp: "unknown"},
		} {
			t.Run(strings.TrimPrefix(step, "/")+"/"+tc.name, func(t *testing.T) {
				fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
				fpath := filepath.Join(fix.cfg.fileUploadRoot, "report.txt")
				if err := os.WriteFile(fpath, []byte("payload bytes"), 0o600); err != nil {
					t.Fatal(err)
				}
				var mu sync.Mutex
				calls := map[string]int{} // calls to the refusing step, by token

				var slackSrv *httptest.Server
				slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					auth := r.Header.Get("Authorization")
					w.Header().Set("Content-Type", "application/json")
					if strings.HasSuffix(r.URL.Path, step) {
						mu.Lock()
						calls[auth]++
						mu.Unlock()
						for _, refused := range tc.refused {
							if auth == refused {
								_, _ = fmt.Fprint(w, `{"ok":false}`)
								return
							}
						}
					}
					fileID := "F_SW"
					if auth == seatAuth {
						fileID = "F_SEAT"
					}
					switch {
					case strings.HasSuffix(r.URL.Path, firstStep):
						_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":%q}`, slackSrv.URL+"/upload/x", fileID)
					case strings.HasPrefix(r.URL.Path, "/upload/"):
						_, _ = io.Copy(io.Discard, r.Body)
						_, _ = fmt.Fprint(w, "OK - 13")
					case strings.HasSuffix(r.URL.Path, lastStep):
						_, _ = fmt.Fprintf(w, `{"ok":true,"files":[{"id":%q}]}`, fileID)
					}
				}))
				t.Cleanup(slackSrv.Close)
				withSlackAPIStub(t, slackSrv)

				body, err := json.Marshal(publishFileRequest{
					SessionID:    tc.session,
					Conversation: conversationRef{ConversationID: "C0123", Kind: "room"},
					FilePath:     fpath,
				})
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(body)))
				var receipt testFileReceipt
				if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
					t.Fatalf("decode receipt %q: %v", w.Body.String(), err)
				}

				wantFileID, wantPostedAs := "", ""
				if tc.wantDelivered {
					wantFileID, wantPostedAs = "F_SW", "switchboard"
				}
				if receipt.Delivered != tc.wantDelivered || receipt.FileID != wantFileID {
					t.Errorf("receipt = %+v, want delivered=%t file_id=%q", receipt, tc.wantDelivered, wantFileID)
				}
				if receipt.Metadata["posted_as"] != wantPostedAs || receipt.Metadata["own_app"] != tc.wantOwnApp {
					t.Errorf("metadata = %v, want posted_as=%q own_app=%q", receipt.Metadata, wantPostedAs, tc.wantOwnApp)
				}
				mu.Lock()
				defer mu.Unlock()
				if calls[seatAuth] != tc.wantSeatCalls || calls[swAuth] != 1 {
					t.Errorf("calls to %s: seat=%d switchboard=%d, want %d/1", step, calls[seatAuth], calls[swAuth], tc.wantSeatCalls)
				}
			})
		}
	}
}

// Item 5(b): Company rooms: a member agent's own-app ROOT post enrols that
// agent for the thread it roots, surviving restart; human/unknown-bot/switchboard
// roots enrol nobody; an ambient-wake agent gets the reply once.
func TestCompanyThreadAmbient_SeatOwnAppRootEnrolsAndSurvivesRestart(t *testing.T) {
	gc := newFakeGC(t)
	df := companyDirectoryFile{
		SchemaVersion: 1,
		Agents: []CompanyAgent{
			{Name: "ollie", AppID: "A0AAAAAA1", BotUserID: botOllie},
		},
		Rooms: []CompanyRoom{
			{
				Name:        "eng",
				TeamID:      testTeamID,
				ChannelID:   testChannelID,
				Members:     []string{"ollie"},
				AmbientWake: []string{},
				MentionWake: []string{"ollie"},
			},
		},
	}
	bf := companyBindingsFile{
		SchemaVersion: 1,
		Bindings: []CompanyBinding{
			{Room: "eng", Agent: "ollie", Session: "ollie-main"},
		},
	}
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
	}}
	h.openBarrier()

	rootTS := "1700000000.050000"
	// Ollie's own-app ROOT post (thread_ts empty).
	rootPost := botEvent("B0OLLIE", botOllie, "A0AAAAAA1", rootTS, "", "Starting a thread myself", nil)
	if w, handled := h.admitViaHandler(t, rootPost, 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("root admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()
	rootReceipt, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: rootTS})
	if rootReceipt == nil || rootReceipt.ThreadParticipantAgent != "ollie" {
		t.Fatalf("root receipt ThreadParticipantAgent = %q, want ollie", func() string {
			if rootReceipt == nil {
				return "<nil>"
			}
			return rootReceipt.ThreadParticipantAgent
		}())
	}

	// Simulate adapter restart.
	h.reopen(t, gc.server.URL, 4)
	h.openBarrier()

	reply := humanMessage("1700000000.050100", "following up without a tag")
	reply.ThreadTS = rootTS
	if w, handled := h.admitViaHandler(t, reply, 0); !handled || w.Code != http.StatusOK {
		t.Fatalf("reply admit: handled=%v status=%d", handled, w.Code)
	}
	h.wait()

	calls := gc.sessionCalls()
	if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie-main/messages") {
		t.Fatalf("calls = %+v, want exactly 1 delivery to ollie-main", calls)
	}
	r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: reply.TS})
	if r == nil || len(r.Targets) != 1 {
		t.Fatalf("targets = %+v, want 1 thread_ambient target", r)
	}
	for _, td := range r.Targets {
		if td.Agent != "ollie" || td.Kind != wakeKindThreadAmbient {
			t.Errorf("target = %+v, want agent=ollie kind=thread_ambient", td)
		}
	}
}

func TestCompanyThreadAmbient_RootNegativeCasesAndAmbientDedup(t *testing.T) {
	t.Run("human, unknown bot, and switchboard roots enrol nobody", func(t *testing.T) {
		gc := newFakeGC(t)
		df := companyDirectoryFile{
			SchemaVersion: 1,
			Agents:        []CompanyAgent{{Name: "ollie", AppID: "A0AAAAAA1", BotUserID: botOllie}},
			Rooms: []CompanyRoom{{
				Name:        "eng",
				TeamID:      testTeamID,
				ChannelID:   testChannelID,
				Members:     []string{"ollie"},
				AmbientWake: []string{},
				MentionWake: []string{"ollie"},
			}},
		}
		bf := companyBindingsFile{
			SchemaVersion: 1,
			Bindings:      []CompanyBinding{{Room: "eng", Agent: "ollie", Session: "ollie-main"}},
		}
		h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
		h.gw.cfg.companySelfBotUserID = "U0SWITCH"
		h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
			"B0SWITCH": {UserID: "U0SWITCH", AppID: "A0SWITCH"},
		}}
		h.openBarrier()

		roots := []slackMessageEvent{
			humanMessage("1700000000.060000", "human root"),
			botEvent("B0UNKNOWN", "U0UNKNOWN", "A0UNKNOWN", "1700000000.061000", "", "unknown bot root", nil),
			botEvent("B0SWITCH", "U0SWITCH", "A0SWITCH", "1700000000.062000", "", "switchboard fallback root", nil),
		}
		for i, root := range roots {
			if _, handled := h.admitViaHandler(t, root, 0); !handled {
				t.Fatalf("root %d not handled", i)
			}
			h.wait()
			reply := humanMessage(fmt.Sprintf("1700000000.06%d100", i), "untagged reply")
			reply.ThreadTS = root.TS
			if _, handled := h.admitViaHandler(t, reply, 0); !handled {
				t.Fatalf("reply %d not handled", i)
			}
			h.wait()
		}
		if calls := gc.sessionCalls(); len(calls) != 0 {
			t.Fatalf("calls = %+v, want 0 (human/unknown-bot/switchboard roots enrol nobody)", calls)
		}
	})

	t.Run("ambient member gets reply once after own-app root", func(t *testing.T) {
		gc := newFakeGC(t)
		df := baseDirectoryFile()
		bf := baseBindingsFile()
		h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
		h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
			"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
		}}
		h.openBarrier()

		rootTS := "1700000000.070000"
		if _, handled := h.admitViaHandler(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", rootTS, "", "ollie root", nil), 0); !handled {
			t.Fatal("root not handled")
		}
		h.wait()
		reply := humanMessage("1700000000.070100", "reply")
		reply.ThreadTS = rootTS
		if _, handled := h.admitViaHandler(t, reply, 0); !handled {
			t.Fatal("reply not handled")
		}
		h.wait()

		calls := gc.sessionCalls()
		if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/ollie-main/messages") {
			t.Fatalf("calls = %+v, want exactly 1 delivery to ollie-main", calls)
		}
	})
}

// Item 5(c): Non-company channels only — untagged human thread reply reaches a
// seat on the thread's own_threads row with reason own_thread, whether or not
// the channel has mention-only bindings, deduplicated across identifiers, and
// skipped if the seat is already a gc participant or in a company room.
func TestSeatOwnThread_UntaggedReplyInNonCompanyRoom(t *testing.T) {
	setupSeatMentionOnly := func(t *testing.T, withMayorBinding, withSeatNameBinding, seatIsGCParticipant bool) (config, *mentionOnlyGCStub) {
		t.Helper()
		slackStub, _ := newReactionRecordingSlackStub(t)
		withSlackAPIStub(t, slackStub)

		gc := &mentionOnlyGCStub{}
		baseHandler := gc.handler()
		gcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/ci-wisp-example") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"id":"ci-wisp-example","alias":"boxes-intake","session_name":"boxes-intake"}`)
				return
			}
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/session/boxes-intake") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"id":"ci-wisp-example","alias":"boxes-intake","session_name":"boxes-intake"}`)
				return
			}
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/extmsg/bindings") {
				w.Header().Set("Content-Type", "application/json")
				if seatIsGCParticipant && (r.URL.Query().Get("session_id") == "ci-wisp-example" || r.URL.Query().Get("session_id") == "boxes-intake") {
					_, _ = fmt.Fprint(w, `{"items":[{"Status":"active","Conversation":{"Provider":"slack","ConversationID":"C_NONCOMP"}}]}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"items":[]}`)
				return
			}
			baseHandler(w, r)
		}))
		t.Cleanup(gcSrv.Close)

		cfg := mentionOnlyTestConfig(t, gcSrv.URL)
		// Clear default C1 binding so each subtest controls bindings explicitly.
		reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mo.json"))
		if err != nil {
			t.Fatal(err)
		}
		if withMayorBinding {
			if err := reg.Set("C_NONCOMP", mentionOnlyBinding{SessionID: "mayor-session", SessionName: "mayor", Handle: "mayor"}); err != nil {
				t.Fatal(err)
			}
		}
		if withSeatNameBinding {
			if err := reg.Set("C_NONCOMP", mentionOnlyBinding{SessionID: "boxes-intake", Handle: "boxes-intake"}); err != nil {
				t.Fatal(err)
			}
		}
		cfg.mentionOnly = reg
		cfg.bindingCheck = newBindingCheckCache()

		df := standardSeatDirectory()
		dmf := dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
		sdir := writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken})
		fix := newSeatPublishFixture(t, gcSrv.URL, &df, nil, &dmf, sdir)
		cfg.companyGateway = fix.cfg.companyGateway
		cfg.companySecretsDir = sdir
		cfg.ownThreads.record("C_NONCOMP", "100.000800", "ci-wisp-example")
		return cfg, gc
	}

	t.Run("(i) seat with no binding, mayor has mention-only binding", func(t *testing.T) {
		cfg, gc := setupSeatMentionOnly(t, true, false, false)
		env := plainRoomEnvelope(t, "Ev-i", "C_NONCOMP", "100.000801", "100.000800", "reply to the seat")
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

		_, injections := gc.snapshot()
		if len(injections) != 1 || injections[0].sessionID != "ci-wisp-example" {
			t.Fatalf("injections = %+v, want 1 injection to ci-wisp-example (none to mayor)", injections)
		}
		got := cfg.mentionOnlyDeliveries.forSession("ci-wisp-example")
		if len(got) != 1 || got[0].Reason != mentionOnlyReasonOwnThread || got[0].ThreadTS != "100.000800" {
			t.Errorf("delivery log = %+v, want own_thread record", got)
		}
	})

	t.Run("(ii) seat with no mention-only bindings on channel at all", func(t *testing.T) {
		cfg, gc := setupSeatMentionOnly(t, false, false, false)
		env := plainRoomEnvelope(t, "Ev-ii", "C_NONCOMP", "100.000802", "100.000800", "reply in unbound room")
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

		_, injections := gc.snapshot()
		if len(injections) != 1 || injections[0].sessionID != "ci-wisp-example" {
			t.Fatalf("injections = %+v, want 1 injection to ci-wisp-example", injections)
		}
		got := cfg.mentionOnlyDeliveries.forSession("boxes-intake")
		if len(got) != 1 || got[0].Reason != mentionOnlyReasonOwnThread {
			t.Errorf("delivery log under seat name = %+v, want own_thread record", got)
		}
	})

	t.Run("(iii) seat on row also holds mention-only binding under its name: one injection", func(t *testing.T) {
		cfg, gc := setupSeatMentionOnly(t, false, true, false)
		env1 := plainRoomEnvelope(t, "Ev-iii-a", "C_NONCOMP", "100.000803", "100.000800", "reply once")
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env1, func() {})
		_, afterUntagged := gc.snapshot()
		if len(afterUntagged) != 1 {
			t.Fatalf("after untagged reply: injections = %d (%+v), want 1", len(afterUntagged), afterUntagged)
		}
		env2 := botMentionEnvelope(t, "app_mention", "Ev-iii-b", "C_NONCOMP", "100.000803", "100.000800", "reply once", false)
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env2, func() {})

		_, injections := gc.snapshot()
		if len(injections) != 1 {
			t.Fatalf("injections = %d (%+v), want exactly 1 injection across name binding + seat row + twin", len(injections), injections)
		}
	})

	t.Run("seat already gc participant of room gets no mention-only injection", func(t *testing.T) {
		cfg, gc := setupSeatMentionOnly(t, false, false, true)
		env := plainRoomEnvelope(t, "Ev-part", "C_NONCOMP", "100.000804", "100.000800", "already bound")
		processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

		_, injections := gc.snapshot()
		if len(injections) != 0 {
			t.Fatalf("injections = %+v, want 0 when seat is already a gc participant", injections)
		}
	})

	t.Run("(iv) same row and reply in a company room: gateway delivery only, no second copy", func(t *testing.T) {
		gc := newFakeGC(t)
		df := companyDirectoryFile{
			SchemaVersion: 1,
			Agents:        []CompanyAgent{{Name: "boxes-intake", AppID: seatTestBoxesAppID, BotUserID: seatTestBoxesBotUser}},
			Rooms: []CompanyRoom{{
				Name:        "example-room",
				TeamID:      testTeamID,
				ChannelID:   testChannelID,
				Members:     []string{"boxes-intake"},
				AmbientWake: []string{},
				MentionWake: []string{"boxes-intake"},
			}},
		}
		bf := companyBindingsFile{
			SchemaVersion: 1,
			Bindings:      []CompanyBinding{{Room: "example-room", Agent: "boxes-intake", Session: "boxes-intake"}},
		}
		h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
		h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
			"B0BOXES": {UserID: seatTestBoxesBotUser, AppID: seatTestBoxesAppID},
		}}
		own, err := newOwnThreadRegistry(filepath.Join(t.TempDir(), "own_threads.json"))
		if err != nil {
			t.Fatal(err)
		}
		own.record(testChannelID, "1700000000.080000", "boxes-intake")
		h.gw.cfg.ownThreads = own
		h.gw.cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
		h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
		h.openBarrier()

		// Seat posted root on its own app in the company room.
		root := botEvent("B0BOXES", seatTestBoxesBotUser, seatTestBoxesAppID, "1700000000.080000", "", "company root", nil)
		if _, handled := h.admitViaHandler(t, root, 0); !handled {
			t.Fatal("root not handled")
		}
		h.wait()

		// Human replies untagged; route through handleSlackEvents to prove legacy lane does not fire.
		reply := humanMessage("1700000000.080100", "untagged company reply")
		reply.ThreadTS = "1700000000.080000"
		env := companyEnvelope(t, reply)
		rawEnv, _ := json.Marshal(env)
		cfg := h.gw.cfg
		cfg.companyGateway = h.gw
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(rawEnv))
		req = req.WithContext(withTrustedTransport(req.Context(), "socket_mode"))
		w := httptest.NewRecorder()
		handleSlackEvents(cfg, nil, nil, nil, nil, nil)(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		h.wait()
		h.gw.mentionOnlyWG.Wait()

		calls := gc.sessionCalls()
		if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/boxes-intake/messages") {
			t.Fatalf("company room calls = %+v, want exactly 1 gateway delivery and no mention-only duplicate", calls)
		}
	})
}

// Item 6 (outside directory): a loaded directory agent's app posting a message
// that tags the switchboard's bot user is treated as the adapter's own post and
// makes zero inbounds and zero injections into any session.
func TestPeerBot_DirectorySeatAppTaggingSwitchboardIsDropped(t *testing.T) {
	df := standardSeatDirectory()
	for _, tc := range []struct {
		name        string
		declaredApp string
		botID       string
		resolver    *stubAuthorResolver
	}{
		{
			name:        "declared directory app_id",
			declaredApp: seatTestBoxesAppID,
			botID:       "B0BOXES",
			resolver: &stubAuthorResolver{
				info:    companyBotInfo{UserID: seatTestBoxesBotUser, AppID: seatTestBoxesAppID, Name: "Example Seat"},
				outcome: botResolveOK,
			},
		},
		{
			name:        "resolved directory app_id and bot_user_id",
			declaredApp: "",
			botID:       "B0BOXES",
			resolver: &stubAuthorResolver{
				info:    companyBotInfo{UserID: seatTestBoxesBotUser, AppID: seatTestBoxesAppID, Name: "Example Seat"},
				outcome: botResolveOK,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := &mentionOnlyGCStub{}
			gcSrv := httptest.NewServer(gc.handler())
			t.Cleanup(gcSrv.Close)
			alarms := &botTagAlarmCapture{}

			cfg := peerTestConfig(gcSrv.URL, newTestPeerBotsRegistry(t, peerTestAllowlist), tc.resolver)
			cfg.peerBotTags = newPeerBotTags(defaultUnlistedBotTagsPerHour, alarms.send)
			reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mo.json"))
			if err != nil {
				t.Fatal(err)
			}
			_ = reg.Set("C_OUTSIDE", mentionOnlyBinding{SessionID: "mayor-session", SessionName: "mayor", Handle: "mayor"})
			_ = reg.Set("C_OUTSIDE", mentionOnlyBinding{SessionID: "boxes-intake", SessionName: "boxes-intake", Handle: "boxes-intake"})
			cfg.mentionOnly = reg
			cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()

			// Wire a loaded company directory (C_OUTSIDE is NOT a company room).
			dirPath := filepath.Join(t.TempDir(), "company_directory.json")
			if err := os.WriteFile(dirPath, marshalDirectory(t, df), 0o600); err != nil {
				t.Fatal(err)
			}
			dirStore := &companyDirectoryStore{}
			if err := dirStore.Load(dirPath); err != nil {
				t.Fatal(err)
			}
			cfg.companyGateway = newCompanyGateway(cfg, dirStore, &companyBindingsStore{}, nil)
			cfg.companyGateway.assumeRead = true

			text := tagOfOurBot("checking in from seat app")
			env := peerBotEnvelope(t, "message", "Ev-seat-tag", "C_OUTSIDE", "100.9", "100.1", text, tc.botID, tc.declaredApp)
			processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})

			inbounds, injections := gc.snapshot()
			if len(inbounds) != 0 || len(injections) != 0 {
				t.Fatalf("directory seat post tagging switchboard leaked: inbounds=%d injections=%d", len(inbounds), len(injections))
			}
			if gotAlarms := alarms.snapshot(); len(gotAlarms) != 0 {
				t.Fatalf("directory seat post must not alarm as unlisted bot tag: %+v", gotAlarms)
			}
		})
	}
}

// Item 6 (company room): router unchanged — pin that a seat's own-app post
// (tag or no tag) never wakes the posting seat itself, and pin what tagging
// ANOTHER seat's app does (wakes the other eligible member as peer_input).
func TestCompanyRoom_SeatOwnAppPostNeverWakesSelfAndTagsOtherSeat(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	// Make both ollie and riley ambient + mention eligible to prove self is never woken even with ambient_wake.
	df.Rooms[0].AmbientWake = []string{"ollie", "riley"}
	df.Rooms[0].MentionWake = []string{"ollie", "riley"}
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0OLLIE": {UserID: botOllie, AppID: "A0AAAAAA1"},
	}}
	h.openBarrier()

	// 1. Untagged own-app post by Ollie -> wakes nobody.
	if _, handled := h.admitViaHandler(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", "1700000000.090000", "", "untagged update", nil), 0); !handled {
		t.Fatal("untagged post not handled")
	}
	h.wait()
	if calls := gc.sessionCalls(); len(calls) != 0 {
		t.Fatalf("untagged own-app post woke %+v, want 0", calls)
	}

	// 2. Self-tagged own-app post by Ollie -> wakes nobody (never wakes Ollie).
	if _, handled := h.admitViaHandler(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", "1700000000.090100", "", "<@"+botOllie+"> note to self", nil), 0); !handled {
		t.Fatal("self-tagged post not handled")
	}
	h.wait()
	if calls := gc.sessionCalls(); len(calls) != 0 {
		t.Fatalf("self-tagged own-app post woke %+v, want 0", calls)
	}

	// 3. Own-app post by Ollie tagging ANOTHER member seat (Riley) without delegation metadata ->
	// wakes Riley as peer_input and never wakes Ollie.
	tagOtherTS := "1700000000.090200"
	if _, handled := h.admitViaHandler(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", tagOtherTS, "", "<@"+botRiley+"> please take a look", nil), 0); !handled {
		t.Fatal("tag-other post not handled")
	}
	h.wait()
	calls := gc.sessionCalls()
	if len(calls) != 1 || !strings.Contains(calls[0].path, "/session/riley-main/messages") {
		t.Fatalf("tag-other calls = %+v, want exactly 1 delivery to riley-main (never ollie-main)", calls)
	}
	r, _ := h.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: tagOtherTS})
	if r == nil || len(r.Targets) != 1 {
		t.Fatalf("receipt targets = %+v, want 1 peer_input target", r)
	}
	for _, td := range r.Targets {
		if td.Agent != "riley" || td.Kind != wakeKindPeerInput {
			t.Errorf("target = %+v, want agent=riley kind=peer_input", td)
		}
	}
}
