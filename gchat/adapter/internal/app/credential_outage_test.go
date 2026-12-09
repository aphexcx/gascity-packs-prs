package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
)

// gcMailbox stands in for gc: it records each mail send and, as gc does for
// --dedup, holds a send back while a message with the same key is still in
// the mailbox. Nobody archives anything here, as nobody did on 12/8.
type gcMailbox struct{ dir string }

func newGCMailbox(t *testing.T) gcMailbox {
	t.Helper()
	m := gcMailbox{dir: t.TempDir()}
	script := "#!/bin/sh\n" +
		"[ \"$1\" = mail ] && [ \"$2\" = send ] || exit 0\n" +
		"[ \"$4\" = --dedup ] || exit 3\n" +
		"printf '%s|%s\\n' \"$7\" \"$5\" >> '" + m.dir + "/attempts'\n" +
		"grep -qxF -- \"$5\" '" + m.dir + "/live' 2>/dev/null && exit 0\n" +
		"printf '%s\\n' \"$5\" >> '" + m.dir + "/live'\n" +
		"printf '%s|%s|%s\\n' \"$7\" \"$5\" \"$9\" >> '" + m.dir + "/sent'\n"
	stub := filepath.Join(m.dir, "gc")
	if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", stub)
	return m
}

// lines returns the rows of one file whose subject is subject.
func (m gcMailbox) lines(file, subject string) []string {
	data, _ := os.ReadFile(filepath.Join(m.dir, file))
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, subject+"|") {
			out = append(out, line)
		}
	}
	return out
}

// runAdapter runs the service with the real mail path (no Notify) until the
// returned stop is called or the test ends.
func runAdapter(t *testing.T, f *fixture, logs *logBuffer) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunWithOptions(ctx, f.cfg, Options{Logger: slog.New(slog.NewTextHandler(logs, nil)), RetryDelay: time.Millisecond})
	}()
	var stopped atomic.Bool
	stop := func() {
		if stopped.Swap(true) {
			return
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not shut down")
		}
	}
	t.Cleanup(stop)
	return stop
}

// The 12/8 sequence: the install mail is still in the mailbox when, after a
// sign-in and hours of work, Google refuses the token with invalid_rapt.
// Each outage gets its own "gchat: credentials" mail, carrying Google's
// error_subtype; a restart within one outage mails nothing more; recovery is
// one log line. Neither the token nor the client secret is ever in a mail
// or the log.
func TestCredentialsMailOncePerOutage(t *testing.T) {
	const subject = "gchat: credentials"
	f := newFixture(t, false)
	mailbox := newGCMailbox(t)
	var refused atomic.Bool
	upstream, _ := url.Parse(f.cfg.Endpoints.ChatAPIBase)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refused.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":401,"message":"credential rejected","status":"UNAUTHENTICATED"}}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer google.Close()
	f.cfg.Endpoints.ChatAPIBase, f.cfg.Endpoints.EventsAPIBase = google.URL, google.URL
	refuse := func(on bool) {
		f.google.Configure(func(g *fakegoogle.Server) {
			g.TokenError, g.TokenErrorSubtype = "", ""
			if on {
				g.TokenError, g.TokenErrorSubtype = "invalid_grant", "invalid_rapt"
			}
		})
		refused.Store(on)
	}
	// A lifecycle delivery makes the running adapter call Google, as the
	// next call after a lapse would.
	nudge := func() {
		t.Helper()
		var state ledger.SubscriptionState
		_ = json.Unmarshal(f.status(t)["subscription"], &state)
		data := fmt.Sprintf(`{"subscription":{"name":%q}}`, state.Name)
		attrs := map[string]string{"ce-type": "google.workspace.events.subscription.v1.expirationReminder", "ce-id": fmt.Sprint("reminder-", time.Now().UnixNano()), "ce-subject": "//workspaceevents.googleapis.com/" + state.Name}
		if _, err := f.pub.Publish(t.Context(), &pubsub.Message{Data: []byte(data), Attributes: attrs}).Get(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var logs logBuffer
	stop := runAdapter(t, f, &logs)

	// Install: no token yet. This mail stays in the mailbox.
	f.health(t, "needs-sign-in", 5*time.Second)
	waitFor(t, 5*time.Second, func() bool { return len(mailbox.lines("sent", subject)) == 1 })

	// Sign-in ends the install's outage with one line; work; then Google
	// ends the sign-in.
	f.replaceIdentityToken(t, "users/123456")
	f.health(t, "ready", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return strings.Count(logs.String(), "credentials recovered") == 1 })
	refuse(true)
	nudge()
	f.health(t, "needs-sign-in", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return len(mailbox.lines("sent", subject)) == 2 })
	if body := strings.SplitN(mailbox.lines("sent", subject)[1], "|", 3)[2]; !strings.Contains(body, "invalid_rapt") || strings.Contains(body, "example") {
		t.Fatalf("the outage mail must carry Google's error_subtype and no secret: %s", body)
	}

	// A restart within the outage tries again with the same key: gc holds it back.
	stop()
	attempts := len(mailbox.lines("attempts", subject))
	stop = runAdapter(t, f, &logs)
	f.health(t, "needs-sign-in", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return len(mailbox.lines("attempts", subject)) > attempts })
	tries := mailbox.lines("attempts", subject)
	if len(mailbox.lines("sent", subject)) != 2 || tries[len(tries)-1] != tries[attempts-1] {
		t.Fatalf("a restart within one outage must reuse its key:\n%s", strings.Join(tries, "\n"))
	}

	// Sign in again: one more recovery line.
	refuse(false)
	f.replaceIdentityToken(t, "users/123456")
	f.health(t, "ready", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return strings.Count(logs.String(), "credentials recovered") == 2 })

	// The next outage mails again, though every earlier mail is still live.
	refuse(true)
	nudge()
	f.health(t, "needs-sign-in", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return len(mailbox.lines("sent", subject)) == 3 })
	keys := map[string]bool{}
	for _, line := range mailbox.lines("sent", subject) {
		keys[strings.Split(line, "|")[1]] = true
	}
	if len(keys) != 3 {
		t.Fatalf("each outage needs its own key: %v", keys)
	}
	if strings.Contains(logs.String(), "example-refresh") || strings.Contains(logs.String(), "client_secret") {
		t.Fatal("a secret reached the log")
	}
	stop()
}

// Chat refuses the refreshed token twice in five minutes while the Events
// API still accepts it. A restart within that outage must not end it on the
// Events answer alone: the mail reuses the outage's key and no recovery
// line is logged.
func TestRestartInAChatRefusalOutageKeepsItsKey(t *testing.T) {
	f := newFixture(t, false)
	f.replaceIdentityToken(t, "users/123456")
	mailbox := newGCMailbox(t)
	since := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	l := ledger.New()
	l.IdentityUserID = "users/123456"
	l.CredentialOutage = since
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	upstream, _ := url.Parse(f.cfg.Endpoints.ChatAPIBase)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/spaces") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":401,"message":"credential rejected","status":"UNAUTHENTICATED"}}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer google.Close()
	f.cfg.Endpoints.ChatAPIBase, f.cfg.Endpoints.EventsAPIBase = google.URL, google.URL
	var logs logBuffer
	runAdapter(t, f, &logs)
	f.health(t, "needs-sign-in", 10*time.Second)
	waitFor(t, 5*time.Second, func() bool { return len(mailbox.lines("attempts", "gchat: credentials")) == 1 })
	want := fmt.Sprintf(":credentials:%x", sha256.Sum256([]byte(since.Format(time.RFC3339Nano))))
	if attempt := mailbox.lines("attempts", "gchat: credentials")[0]; !strings.HasSuffix(attempt, want) {
		t.Fatalf("the restart started a new outage: %s, want a key ending %s", attempt, want)
	}
	if strings.Contains(logs.String(), "credentials recovered") {
		t.Fatalf("an Events answer ended an outage Chat still refuses:\n%s", logs.String())
	}
}
