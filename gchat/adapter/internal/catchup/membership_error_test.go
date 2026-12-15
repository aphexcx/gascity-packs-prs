package catchup

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
)

func TestFreezeLogsGoogleDetailsOnMembership403(t *testing.T) {
	f := setup(t)
	f.freeze(t)
	f.logs.Reset()
	f.addSpace("spaces/dm", false)

	const body403 = `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"secret-membership-prose for alice@example.com","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MEMBERSHIP_READ_FORBIDDEN"}]}}`
	h := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/spaces/dm/members/123" {
			return &http.Response{
				StatusCode: 403,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body403)),
				Request:    r,
			}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := chat.New(context.Background(), h, f.opts.Config.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	f.opts.Chat = c
	f.newRunner(t)

	if err := f.r.Freeze(t.Context(), frozen.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	logged := f.logs.String()
	for _, want := range []string{
		`msg="membership read failed"`,
		"operation=membership_read",
		"space=spaces/dm",
		"failure_kind=auth",
		"google_http_status=403",
		"google_status=PERMISSION_DENIED",
		"google_reason=MEMBERSHIP_READ_FORBIDDEN",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("missing %q in catchup log:\n%s", want, logged)
		}
	}
	for _, forbidden := range []string{"secret-membership-prose", "alice@example.com", "google_message"} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("forbidden %q leaked in catchup log:\n%s", forbidden, logged)
		}
	}
}
