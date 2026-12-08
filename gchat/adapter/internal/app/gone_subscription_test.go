package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/events"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
	api "google.golang.org/api/chat/v1"
)

// The state names a subscription Google has deleted after it expired, and
// Google answers its Get with 403 "(or it may not exist)". The List shows no
// live subscription, so the adapter makes a new one, says so in one log line
// and mails nothing about IAM.
func TestGoneSubscriptionIsMadeAgainWithoutAnIAMNotice(t *testing.T) {
	f := newFixture(t, false)
	f.replaceIdentityToken(t, "users/123456")
	l := ledger.New()
	l.IdentityUserID = "users/123456"
	l.Subscription = ledger.SubscriptionState{Name: "subscriptions/gone", State: "ACTIVE", Target: events.Target, Expiry: time.Now().Add(-time.Hour).UTC()}
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	f.google.Configure(func(g *fakegoogle.Server) { g.MissingSubscriptionForbidden = true })
	var logs logBuffer
	notices := make(chan string, 4)
	f.startOptions(t, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil)), Notify: func(_ context.Context, subject, body string) error { notices <- subject + ": " + body; return nil }})
	f.health(t, "ready", 5*time.Second)
	if len(notices) != 0 {
		t.Fatalf("a gone subscription mailed: %s", <-notices)
	}
	var state ledger.SubscriptionState
	_ = json.Unmarshal(f.status(t)["subscription"], &state)
	if state.State != "ACTIVE" || state.Name == "" || state.Name == "subscriptions/gone" {
		t.Fatalf("subscription not made again: %+v", state)
	}
	text := logs.String()
	if strings.Count(text, "subscription made again") != 1 || !strings.Contains(text, "gone=subscriptions/gone") || strings.Contains(text, "Publisher IAM") {
		t.Fatalf("want one line saying the subscription was gone and made again, and no IAM text:\n%s", text)
	}
}

// A Get answered 403 and a List refused too is a real permission fault: the
// mail and the status keep the IAM text.
func TestRefusedListKeepsTheIAMText(t *testing.T) {
	f := newFixture(t, false)
	f.replaceIdentityToken(t, "users/123456")
	l := ledger.New()
	l.IdentityUserID = "users/123456"
	l.Subscription = ledger.SubscriptionState{Name: "subscriptions/gone", State: "ACTIVE", Target: events.Target, Expiry: time.Now().Add(-time.Hour).UTC()}
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	f.google.Configure(func(g *fakegoogle.Server) { g.MissingSubscriptionForbidden = true })
	u, _ := url.Parse(f.cfg.Endpoints.EventsAPIBase)
	proxy := httputil.NewSingleHostReverseProxy(u)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"private-provider-message"}}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	f.cfg.Endpoints.EventsAPIBase = endpoint.URL
	notices := make(chan string, 4)
	f.startOptions(t, Options{Notify: func(_ context.Context, subject, body string) error { notices <- subject + ": " + body; return nil }})
	select {
	case notice := <-notices:
		if !strings.Contains(notice, "gchat: subscription") || !strings.Contains(notice, "topic Publisher IAM") || strings.Contains(notice, "private-provider-message") {
			t.Fatalf("incorrect notice: %s", notice)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no subscription notice")
	}
	h := f.health(t, "catching-up", time.Second)
	if !strings.Contains(h.Reason, "subscription refused: permission denied; check enabled APIs and topic Publisher IAM") {
		t.Fatalf("health: %+v", h)
	}
}

// The startup path of 12/8: the adapter was down past the saved expiry,
// Google deleted the subscription, and the adapter makes it again under the
// old name. The saved expiry had passed, so the startup reconcile signals
// recovery, and the app empties that signal before its startup freeze, which
// already covers the lapse. The lapse is read once, and each of its messages
// reaches gc once.
func TestSameNameMadeAgainAtStartupRecoversTheLapseOnce(t *testing.T) {
	f := newFixture(t, false)
	f.replaceIdentityToken(t, fakegoogle.UserID)
	f.google.Configure(func(g *fakegoogle.Server) {
		g.Spaces["spaces/room"] = &api.Space{Name: "spaces/room", SpaceType: "SPACE"}
	})
	stop := runHistoryFixture(t, f)
	stop()
	l, _ := historyState(t, f)
	saved := l.Subscription
	if saved.Name == "" || saved.State != "ACTIVE" {
		t.Fatalf("first run saved no subscription: %+v", saved)
	}
	l.Subscription.Expiry = time.Now().Add(-time.Minute).UTC()
	if err := l.Save(f.cfg.Endpoints.StateFile); err != nil {
		t.Fatal(err)
	}
	lapse := map[string]int{}
	f.google.Configure(func(g *fakegoogle.Server) {
		delete(g.Subscriptions, saved.Name)
		g.MissingSubscriptionForbidden = true
		g.CreateName = saved.Name
		for i := range 3 {
			m := historyMessage("spaces/room", fmt.Sprintf("lapse%d", i), time.Now())
			g.Messages[m.Name] = m
			lapse[m.Name] = 0
		}
		g.HistoryRequests = nil
	})
	creates := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, r := range f.requests {
			if r == "google POST /v1/subscriptions" {
				n++
			}
		}
		return n
	}
	before := creates()
	runHistoryFixture(t, f)
	// A recovery freeze from a signal left in the channel reads the room
	// again at once. Give it time to.
	time.Sleep(500 * time.Millisecond)
	now, _ := historyState(t, f)
	if got := now.Subscription; got.Name != saved.Name || got.State != "ACTIVE" || !got.Expiry.After(time.Now()) || creates()-before != 1 {
		t.Fatalf("not made again once under the same name: creates=%d state=%+v", creates()-before, got)
	}
	var reads []fakegoogle.HistoryRequest
	f.google.Configure(func(g *fakegoogle.Server) {
		reads = append(reads, g.HistoryRequests...)
		for _, r := range reads {
			for name := range lapse {
				at, _ := time.Parse(time.RFC3339Nano, g.Messages[name].CreateTime)
				if r.Space != "spaces/room" || !at.After(r.Lower) || !at.Before(r.Upper) {
					t.Errorf("read %+v does not hold %s", r, name)
				}
			}
		}
	})
	if len(reads) != 1 {
		t.Fatalf("the lapse was read %d times, want once: %+v", len(reads), reads)
	}
	turns := f.gc.Inbound()
	for _, m := range turns {
		if _, ok := lapse[m.ProviderMessageID]; !ok || !strings.Contains(m.Text, "[catch-up]") {
			t.Errorf("unexpected turn: %+v", m)
		}
		lapse[m.ProviderMessageID]++
	}
	for name, n := range lapse {
		if n != 1 {
			t.Errorf("%s reached gc %d times, want 1", name, n)
		}
	}
}
