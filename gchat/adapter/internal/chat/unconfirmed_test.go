package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"gchat-adapter/internal/config"
	"gchat-adapter/internal/token"
	"google.golang.org/api/googleapi"
)

func TestOnlyARefusalOrNoRequestRulesOutAPost(t *testing.T) {
	for name, row := range map[string]struct {
		err  error
		want bool
	}{
		"success":         {nil, false},
		"answer lost":     {&url.Error{Op: "Post", Err: io.EOF}, true},
		"time is up":      {context.DeadlineExceeded, true},
		"server error":    {&googleapi.Error{Code: 500}, true},
		"gateway timeout": {&googleapi.Error{Code: 504}, true},
		"not connected":   {&url.Error{Op: "Post", Err: &net.OpError{Op: "dial", Err: errors.New("no route")}}, false},
		"connection cut":  {&url.Error{Op: "Post", Err: &net.OpError{Op: "read", Err: errors.New("reset")}}, true},
		"bad request":     {&googleapi.Error{Code: 400}, false},
		"not a member":    {&googleapi.Error{Code: 404}, false},
		"quota":           {&googleapi.Error{Code: 429}, false},
	} {
		if got := mayHavePosted(row.err); got != row.want {
			t.Errorf("%s: may have posted = %v, want %v", name, got, row.want)
		}
	}
}

// An earlier attempt of the same create stays open when a later one is refused.
func TestCreateRemembersAnUnansweredAttempt(t *testing.T) {
	attempts := 0
	c, err := New(t.Context(), &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if attempts++; attempts == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 400, Body: http.NoBody, Request: r}, nil
	})}, config.Endpoints{ChatAPIBase: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	useTestClock(c)
	if _, _, err = c.CreateMessage(t.Context(), "spaces/room", "hello", "", "key", true); err == nil || attempts != 2 || !Unconfirmed(err) {
		t.Fatalf("attempts=%d unconfirmed=%v err=%v", attempts, Unconfirmed(err), err)
	}
}

// Without a credential the create never leaves this machine.
func TestCreateWithoutACredentialPostedNothing(t *testing.T) {
	creates := 0
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		creates++
		w.WriteHeader(http.StatusUnauthorized) // the source drops its token
	}))
	defer google.Close()
	dir := t.TempDir()
	client, file := filepath.Join(dir, "client"), filepath.Join(dir, "credential")
	for path, body := range map[string]string{client: `{"installed":{"client_id":"example","client_secret":"example"}}`, file: `{"access_token":"example"}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ep := config.Endpoints{ChatAPIBase: google.URL, OAuthAuthURL: google.URL, OAuthTokenURL: google.URL}
	source, err := token.New(client, file, ep, token.Scopes)
	if err != nil {
		t.Fatal(err)
	}
	h, err := source.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(t.Context(), h, ep)
	if err != nil {
		t.Fatal(err)
	}
	useTestClock(c)
	for i := range 2 {
		if _, _, err = c.CreateMessage(t.Context(), "spaces/room", "hello", "", fmt.Sprint(i), true); err == nil || Unconfirmed(err) {
			t.Fatalf("create %d: unconfirmed=%v err=%v", i, Unconfirmed(err), err)
		}
	}
	if !token.NotSent(err) || creates != 1 {
		t.Fatalf("not sent=%v creates=%d err=%v", token.NotSent(err), creates, err)
	}
}
