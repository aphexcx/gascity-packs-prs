package catchup

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/chat"
)

func TestFreezeLogsGoogleDetailsOnMembershipRefusal(t *testing.T) {
	for _, tc := range []struct {
		code                int
		status, kind, level string
		wantErr             bool
	}{
		{401, "UNAUTHENTICATED", "auth", "WARN", true},
		{403, "PERMISSION_DENIED", "auth", "WARN", false},
		{404, "NOT_FOUND", "not_found", "INFO", false},
		{429, "RESOURCE_EXHAUSTED", "rate_limited", "WARN", true},
		{503, "UNAVAILABLE", "transient", "WARN", true},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := setup(t)
			f.freeze(t)
			f.logs.Reset()
			f.addSpace("spaces/dm", false)

			body := fmt.Sprintf(`{"error":{"code":%d,"status":"%s","message":"secret-membership-prose for private@example.com",`+
				`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MEMBERSHIP_READ_FAILED"}]}}`, tc.code, tc.status)
			h := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/spaces/dm/members/123" {
					return &http.Response{
						StatusCode: tc.code,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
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

			err = f.r.Freeze(t.Context(), frozen.Add(time.Hour))
			if (err != nil) != tc.wantErr {
				t.Fatalf("Freeze error = %v, want error = %t", err, tc.wantErr)
			}
			logged := f.logs.String()
			for _, want := range []string{
				"level=" + tc.level + ` msg="membership read failed"`,
				"operation=membership_read",
				"space=spaces/dm",
				"failure_kind=" + tc.kind,
				fmt.Sprintf("google_http_status=%d", tc.code),
				"google_status=" + tc.status,
				"google_reason=MEMBERSHIP_READ_FAILED",
			} {
				if !strings.Contains(logged, want) {
					t.Fatalf("missing %q in catchup log:\n%s", want, logged)
				}
			}
			for _, forbidden := range []string{"secret-membership-prose", "private@example.com", "google_message"} {
				if strings.Contains(logged, forbidden) {
					t.Fatalf("forbidden %q leaked in catchup log:\n%s", forbidden, logged)
				}
			}
		})
	}
}
