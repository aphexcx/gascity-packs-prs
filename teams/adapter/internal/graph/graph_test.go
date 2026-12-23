package graph

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMeReadsTheSignedInUsersIDAndPrincipalName(t *testing.T) {
	var auth, path, query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path, query = r.Header.Get("Authorization"), r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"example-user-id","userPrincipalName":"agent@example.com","displayName":"Example"}`))
	}))
	defer srv.Close()
	me, err := GetMe(context.Background(), srv.URL, "access-example")
	if err != nil {
		t.Fatal(err)
	}
	if me != (Me{ID: "example-user-id", UserPrincipalName: "agent@example.com"}) {
		t.Fatalf("me %+v", me)
	}
	if auth != "Bearer access-example" || path != "/v1.0/me" || query != "$select=id,userPrincipalName" {
		t.Fatalf("request auth=%q path=%q query=%q", auth, path, query)
	}
}

func TestMeNamesGraphsErrorCodeAndNotItsMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"InvalidAuthenticationToken","message":"secret-ish detail"}}`))
	}))
	defer srv.Close()
	_, err := GetMe(context.Background(), srv.URL, "access-example")
	if err == nil || err.Error() != "Microsoft Graph /me: HTTP 401 InvalidAuthenticationToken" {
		t.Fatalf("error %v", err)
	}
}

func TestMeNeverFollowsARedirectWithTheToken(t *testing.T) {
	var leaked bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1.0/me", http.StatusFound)
	}))
	defer srv.Close()
	_, err := GetMe(context.Background(), srv.URL, "access-example")
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") || leaked {
		t.Fatalf("redirect: err=%v leaked=%v", err, leaked)
	}
}

func TestMeRefusesAnAnswerWithoutAnID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"userPrincipalName":"agent@example.com"}`))
	}))
	defer srv.Close()
	if _, err := GetMe(context.Background(), srv.URL, "access-example"); err == nil {
		t.Fatal("an answer without an id was accepted")
	}
}

func TestBaseIsHTTPSOrLoopback(t *testing.T) {
	for base, ok := range map[string]bool{
		"":                            true,
		"https://graph.microsoft.com": true,
		"https://graph.example.test/": true,
		"http://127.0.0.1:8080":       true,
		"http://localhost:9":          true,
		"http://[::1]:9":              true,
		"http://graph.example.test":   false,
		"ftp://graph.example.test":    false,
		"https://":                    false,
		"https://graph.example.test?": false,
	} {
		got, err := Base(base)
		if (err == nil) != ok {
			t.Errorf("Base(%q) = %q, %v; want ok=%v", base, got, err, ok)
		}
		if base == "" && got != DefaultBase {
			t.Errorf("Base(\"\") = %q, want %q", got, DefaultBase)
		}
	}
}
