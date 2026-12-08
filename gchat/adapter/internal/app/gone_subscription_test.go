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
