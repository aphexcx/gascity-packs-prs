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

// slowIdentityGC answers session lookups after a delay and counts them.
type slowIdentityGC struct {
	delay   atomic.Int64 // nanoseconds
	status  atomic.Int64 // 0 means 200
	lookups atomic.Int64
	record  atomic.Value // string, the session record; unset means the front desk's
}

func (g *slowIdentityGC) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/session/") {
			_, _ = fmt.Fprint(w, `{"items":[]}`)
			return
		}
		g.lookups.Add(1)
		time.Sleep(time.Duration(g.delay.Load()))
		w.Header().Set("Content-Type", "application/json")
		if code := g.status.Load(); code != 0 {
			w.WriteHeader(int(code))
			return
		}
		if rec, ok := g.record.Load().(string); ok {
			_, _ = fmt.Fprint(w, rec)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":"ci-front","alias":"boxes-intake","session_name":"boxes-intake"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// untilSeat resolves ci-front until it is a seat, or is none.
func untilSeat(t *testing.T, cfg config, seat bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, ok := resolvePublishSeat(cfg, "ci-front"); ok == seat {
			return
		}
	}
	t.Fatal(what)
}

func identityFixture(t *testing.T, gcURL string, withRow bool) seatPublishFixture {
	t.Helper()
	df := standardSeatDirectory()
	var dmf *dmBindingsFile
	if withRow {
		dmf = &dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "boxes-intake", Session: "boxes-intake"}}}
	}
	fix := newSeatPublishFixture(t, gcURL, &df, nil, dmf, writeSecretsTokens(t, map[string]string{"boxes-intake": seatTestBoxesToken}))
	fix.cfg.sessionIdentities = newSessionIdentities()
	return fix
}

func shortSeatLookupWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := seatSessionLookupTimeout
	seatSessionLookupTimeout = d
	t.Cleanup(func() { seatSessionLookupTimeout = old })
}

func TestSessionIdentity_AskedOncePerSession(t *testing.T) {
	gc := &slowIdentityGC{}
	fix := identityFixture(t, gc.serve(t).URL, true)
	for i := 0; i < 3; i++ {
		if _, ok := resolvePublishSeat(fix.cfg, "ci-front"); !ok {
			t.Fatalf("resolve %d: not a seat", i)
		}
	}
	if n := gc.lookups.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1: a session id always names the same session", n)
	}
	// A name can move to a new session, so it is asked every time.
	for i := 0; i < 2; i++ {
		_, _ = resolvePublishSeat(fix.cfg, "boxes-intake")
	}
	if n := gc.lookups.Load(); n != 3 {
		t.Fatalf("lookups = %d, want 3: a name is never remembered", n)
	}
}

// A gc slower than the wait costs the first post its name, not every post: the
// lookup goes on in the background and the next post finds its answer.
func TestSessionIdentity_SlowAnswerIsKeptForTheNextPost(t *testing.T) {
	shortSeatLookupWait(t, 20*time.Millisecond)
	gc := &slowIdentityGC{}
	gc.delay.Store(int64(300 * time.Millisecond))
	fix := identityFixture(t, gc.serve(t).URL, true)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if seat, ok := resolvePublishSeat(fix.cfg, "ci-front"); ok || !seat.LookupFailed {
				t.Errorf("seat = %+v ok=%v, want no seat and LookupFailed", seat, ok)
			}
		}()
	}
	wg.Wait()
	untilSeat(t, fix.cfg, true, "the slow answer was never kept")
	if n := gc.lookups.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1: posts of one session share the lookup in flight", n)
	}
}

// The id stays, the names can change: an old answer is served at once and asked
// again, and one without an alias is asked again every time.
func TestSessionIdentity_ChangedNamesAreNoticed(t *testing.T) {
	const full = `{"id":"ci-front","alias":"boxes-intake","session_name":"boxes-intake"}`
	const noAlias = `{"id":"ci-front","alias":"","session_name":"s-ci-front"}`
	age := func(cfg config) {
		s := cfg.sessionIdentities
		s.mu.Lock()
		defer s.mu.Unlock()
		k := s.known["ci-front"]
		k.at = k.at.Add(-sessionIdentityMaxAge)
		s.known["ci-front"] = k
	}

	t.Run("an alias that comes late", func(t *testing.T) {
		gc := &slowIdentityGC{}
		gc.record.Store(noAlias)
		fix := identityFixture(t, gc.serve(t).URL, true)
		if _, ok := resolvePublishSeat(fix.cfg, "ci-front"); ok {
			t.Fatal("a seat before gc names it")
		}
		gc.record.Store(full)
		untilSeat(t, fix.cfg, true, "the late alias was never noticed")
	})
	t.Run("a name that moved away", func(t *testing.T) {
		gc := &slowIdentityGC{}
		fix := identityFixture(t, gc.serve(t).URL, true)
		untilSeat(t, fix.cfg, true, "not a seat at first")
		gc.record.Store(noAlias)
		age(fix.cfg)
		if _, ok := resolvePublishSeat(fix.cfg, "ci-front"); !ok {
			t.Fatal("an old answer must be served while gc is asked again")
		}
		untilSeat(t, fix.cfg, false, "the change was never noticed")
	})
	t.Run("gc fails, then knows no such session", func(t *testing.T) {
		gc := &slowIdentityGC{}
		fix := identityFixture(t, gc.serve(t).URL, true)
		untilSeat(t, fix.cfg, true, "not a seat at first")
		gc.status.Store(http.StatusServiceUnavailable)
		age(fix.cfg)
		for i := 0; i < 3; i++ {
			if _, ok := resolvePublishSeat(fix.cfg, "ci-front"); !ok {
				t.Fatal("a failed question must not cost what is known")
			}
			time.Sleep(20 * time.Millisecond)
		}
		gc.status.Store(http.StatusNotFound)
		untilSeat(t, fix.cfg, false, "a session gc does not know was still remembered")
	})
}

func TestSessionIdentity_FailureIsNotRemembered(t *testing.T) {
	gc := &slowIdentityGC{}
	gc.status.Store(http.StatusServiceUnavailable)
	fix := identityFixture(t, gc.serve(t).URL, true)
	if seat, ok := resolvePublishSeat(fix.cfg, "ci-front"); ok || !seat.LookupFailed {
		t.Fatalf("seat = %+v ok=%v, want LookupFailed on a 503", seat, ok)
	}
	gc.status.Store(http.StatusNotFound)
	if seat, ok := resolvePublishSeat(fix.cfg, "ci-front"); ok || seat.LookupFailed {
		t.Fatalf("seat = %+v ok=%v, want a plain non-seat: gc said there is no such session", seat, ok)
	}
	gc.status.Store(0)
	if _, ok := resolvePublishSeat(fix.cfg, "ci-front"); !ok {
		t.Fatal("a failed lookup was remembered")
	}
}

func TestSessionIdentity_FailedLookupIsSaidInTheReceipt(t *testing.T) {
	gc := &slowIdentityGC{}
	gc.status.Store(http.StatusServiceUnavailable)
	gcURL := gc.serve(t).URL
	var slackSrv *httptest.Server
	slackSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			_, _ = fmt.Fprint(w, `{"ok":true,"ts":"1700.000300"}`)
		case strings.HasSuffix(r.URL.Path, "/conversations.history"):
			_, _ = fmt.Fprint(w, `{"ok":true,"messages":[{"ts":"1700.000300","text":"plain"}]}`)
		case strings.HasSuffix(r.URL.Path, "/files.getUploadURLExternal"):
			_, _ = fmt.Fprintf(w, `{"ok":true,"upload_url":%q,"file_id":"F1"}`, slackSrv.URL+"/upload/1")
		case strings.HasSuffix(r.URL.Path, "/files.completeUploadExternal"):
			_, _ = fmt.Fprint(w, `{"ok":true,"files":[{"id":"F1"}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(slackSrv.Close)
	withSlackAPIStub(t, slackSrv)

	for name, c := range map[string]struct {
		row  bool
		want string
	}{
		"a city with seats":    {true, "session_lookup_failed"},
		"a city with no seats": {false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fix := identityFixture(t, gcURL, c.row)
			w := httptest.NewRecorder()
			body := `{"session_id":"ci-front","conversation":{"conversation_id":"C0123","kind":"room"},"text":"plain"}`
			handlePublish(fix.cfg, fix.ident, nil, fix.dedup)(w, httptest.NewRequest(http.MethodPost, "/publish", strings.NewReader(body)))
			var post publishReceipt
			_ = json.Unmarshal(w.Body.Bytes(), &post)
			if !post.Delivered || post.Metadata["posted_as"] != "switchboard" || post.Metadata["own_app"] != c.want {
				t.Errorf("post receipt = %+v, want delivered, posted_as=switchboard, own_app=%q", post, c.want)
			}

			file := filepath.Join(fix.cfg.fileUploadRoot, "report.txt")
			if err := os.WriteFile(file, []byte("bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(publishFileRequest{SessionID: "ci-front", Conversation: conversationRef{ConversationID: "C0123", Kind: "room"}, FilePath: file})
			w = httptest.NewRecorder()
			handlePublishFile(fix.cfg, fix.ident)(w, httptest.NewRequest(http.MethodPost, "/publish-file", bytes.NewReader(raw)))
			var upload testFileReceipt
			_ = json.Unmarshal(w.Body.Bytes(), &upload)
			if !upload.Delivered || upload.Metadata["posted_as"] != "switchboard" || upload.Metadata["own_app"] != c.want {
				t.Errorf("file receipt = %+v, want delivered, posted_as=switchboard, own_app=%q", upload, c.want)
			}
		})
	}
}
