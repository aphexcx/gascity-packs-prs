package events

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegoogle"
	"google.golang.org/api/googleapi"
)

// Google checks permission before existence (AIP-211): a Get of a
// subscription it has deleted, as it deletes every expired one, can answer
// 403 PERMISSION_DENIED "(or it may not exist)" instead of 404. The List
// with the adapter's own filter decides which of the two the 403 was.
func TestSavedSubscriptionLookup(t *testing.T) {
	for _, tc := range []struct {
		name string
		// forbidden makes the fake answer 403 for a subscription it does not
		// hold; gone deletes the saved subscription at Google.
		forbidden, gone, listRefused bool
		created, permissionError     bool
	}{
		{name: "get 403 with an empty list creates", forbidden: true, gone: true, created: true},
		{name: "get 403 with a refused list returns the permission error", forbidden: true, gone: true, listRefused: true, permissionError: true},
		{name: "get 404 creates", gone: true, created: true},
		{name: "get 200 of a live subscription is adopted", forbidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			first := f.reconcile()
			var logs bytes.Buffer
			f.manager.log = slog.New(slog.NewTextHandler(&logs, nil))
			f.server.Configure(func(s *fakegoogle.Server) {
				s.MissingSubscriptionForbidden = tc.forbidden
				if tc.gone {
					delete(s.Subscriptions, first.Name)
				}
			})
			if tc.listRefused {
				f.hook = func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions" {
						return jsonResponse(403, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"The caller does not have permission"}}`), nil
					}
					return http.DefaultTransport.RoundTrip(r)
				}
			}
			lists := f.count(http.MethodGet, "/v1/subscriptions")
			state, err := f.manager.Reconcile(context.Background())
			creates := f.count(http.MethodPost, "/v1/subscriptions") - 1
			switch {
			case tc.permissionError:
				if err == nil || !isHTTP(err, http.StatusForbidden) || !strings.Contains(err.Error(), "events: discover:") {
					t.Fatalf("want the List's permission error, got %v", err)
				}
				if creates != 0 || f.ledger.Subscription != first {
					t.Fatalf("a permission fault created or forgot: creates=%d ledger=%+v", creates, f.ledger.Subscription)
				}
			case tc.created:
				if err != nil {
					t.Fatalf("a gone subscription was not made again: %v", err)
				}
				if creates != 1 || state.Name == "" || state.Name == first.Name || state.State != "ACTIVE" || f.ledger.Subscription != state {
					t.Fatalf("creates=%d state=%+v ledger=%+v", creates, state, f.ledger.Subscription)
				}
				code := map[bool]int{true: 403, false: 404}[tc.forbidden]
				line := logs.String()
				if strings.Count(line, "subscription made again") != 1 || !strings.Contains(line, "gone="+first.Name) ||
					!strings.Contains(line, fmt.Sprintf("HTTP %d", code)) || !strings.Contains(line, "name="+state.Name) {
					t.Fatalf("want one line naming the gone subscription, its answer and the new one:\n%s", line)
				}
			default:
				if err != nil || creates != 0 || state.Name != first.Name || f.count(http.MethodGet, "/v1/subscriptions") != lists {
					t.Fatalf("live subscription not adopted from its Get: err=%v creates=%d state=%+v", err, creates, state)
				}
			}
		})
	}
}

// Every other call on a saved name. Operations have only a Get, so for an
// operation the subscription's own lookup is the arbiter: a 403 on a pending
// operation drops it as a 404 does, and the next attempt reads the
// subscription. The error says nothing that reads as a permission refusal.
func TestUnreadableOperationIsDropped(t *testing.T) {
	answer := func(code int) func(*http.Request) (*http.Response, error) {
		return func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/v1/operations/") {
				return jsonResponse(code, fmt.Sprintf(`{"error":{"code":%d,"message":"operation is not readable"}}`, code)), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		}
	}
	notAPermissionRefusal := func(t *testing.T, err error) {
		t.Helper()
		var ge *googleapi.Error
		if err == nil || errors.As(err, &ge) {
			t.Errorf("want an error that is not Google's refusal, got %v", err)
		}
	}
	for _, code := range []int{403, 404} {
		t.Run(fmt.Sprintf("resumed create %d", code), func(t *testing.T) {
			f := setup(t)
			f.server.OperationDelay = 3 * time.Minute
			if _, err := f.manager.Reconcile(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			f.clock.advance(time.Minute)
			f.hook = answer(code)
			_, err := f.manager.Reconcile(context.Background())
			notAPermissionRefusal(t, err)
			got := f.reconcile()
			if got.Name == "" || f.count(http.MethodPost, "/v1/subscriptions") != 1 {
				t.Fatalf("unreadable create operation prevented discovery: %+v", got)
			}
		})
		t.Run(fmt.Sprintf("polled create %d", code), func(t *testing.T) {
			f := setup(t)
			f.server.OperationDelay = 3 * time.Minute
			f.hook = answer(code)
			_, err := f.manager.Reconcile(context.Background())
			notAPermissionRefusal(t, err)
			f.clock.advance(3 * time.Minute)
			got := f.reconcile()
			if got.Name == "" || f.count(http.MethodPost, "/v1/subscriptions") != 1 {
				t.Fatalf("unreadable polled operation prevented discovery: %+v", got)
			}
		})
		t.Run(fmt.Sprintf("resumed renewal %d", code), func(t *testing.T) {
			f := setup(t)
			first := f.reconcile()
			f.clock.advance(3 * time.Hour)
			f.hook = func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPatch || r.URL.Path == "/v1/operations/stuck" {
					return jsonResponse(200, `{"name":"operations/stuck","done":false}`), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			}
			if _, err := f.manager.Reconcile(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stuck renewal: %v", err)
			}
			f.hook = answer(code)
			_, err := f.manager.Reconcile(context.Background())
			notAPermissionRefusal(t, err)
			got := f.reconcile()
			if f.count(http.MethodPatch, "/v1/"+first.Name) != 2 || !got.Expiry.After(first.Expiry) {
				t.Fatalf("unreadable renewal operation blocked the next renewal: patches=%d state=%+v", f.count(http.MethodPatch, "/v1/"+first.Name), got)
			}
		})
	}
}

// A renewal or reactivation is sent on a name a Get or List has just shown
// live, so a 403 there means gone only when Google deleted the subscription
// in between, at its expiry. The List decides, as in the lookup: none live
// and the subscription is made again at once; still live and the refusal is
// real, held and returned.
func TestRenewalRefusedWithA403AsksTheList(t *testing.T) {
	for _, deleted := range []bool{true, false} {
		t.Run(map[bool]string{true: "deleted in between", false: "still live"}[deleted], func(t *testing.T) {
			f := setup(t)
			first := f.reconcile()
			var logs bytes.Buffer
			f.manager.log = slog.New(slog.NewTextHandler(&logs, nil))
			f.clock.advance(3 * time.Hour)
			f.hook = func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPatch {
					if !deleted {
						return jsonResponse(403, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"The caller does not have permission"}}`), nil
					}
					f.server.Configure(func(s *fakegoogle.Server) {
						delete(s.Subscriptions, first.Name)
						s.MissingSubscriptionForbidden = true
					})
				}
				return http.DefaultTransport.RoundTrip(r)
			}
			state, err := f.manager.Reconcile(context.Background())
			if !deleted {
				if !isHTTP(err, http.StatusForbidden) || f.count(http.MethodPost, "/v1/subscriptions") != 1 {
					t.Fatalf("a real refusal must be kept: err=%v", err)
				}
				return
			}
			if err != nil || state.Name == first.Name || f.count(http.MethodPost, "/v1/subscriptions") != 2 {
				t.Fatalf("not made again at once: err=%v state=%+v", err, state)
			}
			if line := logs.String(); strings.Count(line, "subscription made again") != 1 || !strings.Contains(line, "renew answered HTTP 403") {
				t.Fatalf("want one line saying why:\n%s", line)
			}
		})
	}
}

// A create whose operation Google no longer shows may still be running and
// not yet listed: it holds, so no second Create follows a second later.
func TestDroppedCreateHoldsBeforeCreatingAgain(t *testing.T) {
	f := setup(t)
	f.server.OperationDelay = 3 * time.Minute
	f.hook = func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/v1/operations/") {
			return jsonResponse(403, `{"error":{"code":403,"message":"operation is not readable"}}`), nil
		}
		return http.DefaultTransport.RoundTrip(r)
	}
	if _, err := f.manager.Reconcile(context.Background()); err == nil {
		t.Fatal("an unreadable create operation must fail the attempt")
	}
	f.clock.advance(2 * time.Second)
	if _, err := f.manager.Reconcile(context.Background()); err == nil || f.count(http.MethodPost, "/v1/subscriptions") != 1 {
		t.Fatalf("created again while the first create may still run: err=%v creates=%d", err, f.count(http.MethodPost, "/v1/subscriptions"))
	}
	f.clock.advance(3 * time.Minute)
	if got := f.reconcile(); got.Name == "" || f.count(http.MethodPost, "/v1/subscriptions") != 1 {
		t.Fatalf("the first create was not found: %+v", got)
	}
}
