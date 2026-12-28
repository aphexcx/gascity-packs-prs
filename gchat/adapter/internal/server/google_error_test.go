package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/wire"
)

func googleErrorResponse(r *http.Request, code int, headers http.Header, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for k, vals := range headers {
		h[k] = append([]string(nil), vals...)
	}
	return &http.Response{
		StatusCode: code,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

func jsonLogRecords(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, decode[map[string]any](t, []byte(line)))
	}
	return out
}

func findLogRecord(records []map[string]any, op, level string) map[string]any {
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r["operation"] == op && (level == "" || r["level"] == level) {
			return r
		}
	}
	return nil
}

func TestWrappedMembershipRefusal(t *testing.T) {
	for _, message := range []string{"Caller is not\na member of the space", "Caller is NOT  a\tmember of the space"} {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"error":{"code":403,"status":"PERMISSION_DENIED","message":` + string(encoded) + `}}`
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			return googleErrorResponse(r, 403, nil, body), nil
		})}
		c, err := chat.New(t.Context(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.ReadOwnMembership(t.Context(), "spaces/dm", fakegoogle.UserID)
		if err == nil || err.Error() != "Google HTTP 403 PERMISSION_DENIED" {
			t.Fatalf("unexpected membership error: %v", err)
		}
		p := wire.PublishRequest{Conversation: conversation("spaces/dm")}
		receipt := f.s.failure(p, err)
		f.s.logPublish(p, receipt, err)
		rec := findLogRecord(jsonLogRecords(t, logs.String()), "publish", "WARN")
		if rec["failure_kind"] != "not_found" || rec["google_http_status"] != float64(403) {
			t.Errorf("log = %v, want not_found with HTTP 403", rec)
		}
		if receipt.FailureKind != "not_found" || receipt.Metadata["google_http_status"] != "403" {
			t.Errorf("receipt = %+v, want not_found with HTTP 403", receipt)
		}
		raw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"Caller", "member of the space", "google_message"} {
			if strings.Contains(string(raw), forbidden) || strings.Contains(logs.String(), forbidden) {
				t.Errorf("membership prose or field %q leaked into receipt or log", forbidden)
			}
		}
	}
}

func TestGoogleRefusal403WithDetails(t *testing.T) {
	const privateProse = "The caller does not have permission to post in spaces/dm."
	const body403 = `{"error":{"code":403,"message":"` + privateProse + `","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"CHAT_SPACE_WRITE_FORBIDDEN","domain":"chat.googleapis.com","metadata":{"user":"person@example.com"}}]}}`

	t.Run("send_publish_callback", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		var posts atomic.Int32
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") {
				posts.Add(1)
				return googleErrorResponse(r, 403, nil, body403), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		p := wire.PublishRequest{Conversation: conversation("spaces/dm"), Text: "private-human-message", IdempotencyKey: "dm-403"}
		code, raw, _ := f.call(t, "/publish", p)
		if code != 200 {
			t.Fatalf("publish status=%d body=%s", code, raw)
		}
		receipt := decode[wire.PublishReceipt](t, raw)
		if receipt.Delivered || receipt.FailureKind != "auth" {
			t.Fatalf("receipt=%+v, want undelivered failure_kind=auth", receipt)
		}
		if receipt.Metadata["google_http_status"] != "403" ||
			receipt.Metadata["google_status"] != "PERMISSION_DENIED" ||
			receipt.Metadata["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("receipt metadata=%v, want google fields for 403 PERMISSION_DENIED CHAT_SPACE_WRITE_FORBIDDEN", receipt.Metadata)
		}
		if _, hasMsg := receipt.Metadata["google_message"]; hasMsg {
			t.Fatalf("receipt metadata must not retain google_message: %v", receipt.Metadata)
		}
		if posts.Load() != 1 {
			t.Fatalf("google POST count=%d, want 1 (no retry or extra call)", posts.Load())
		}

		rec := findLogRecord(jsonLogRecords(t, logs.String()), "publish", "WARN")
		if rec == nil {
			t.Fatalf("missing publish WARN log: %s", logs.String())
		}
		if rec["cause_kind"] != "auth" || rec["failure_kind"] != "auth" ||
			rec["http_status"] != float64(403) || rec["google_http_status"] != float64(403) ||
			rec["google_status"] != "PERMISSION_DENIED" ||
			rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("publish log=%v", rec)
		}
		if _, hasMsg := rec["google_message"]; hasMsg {
			t.Fatalf("publish log must not retain google_message: %v", rec)
		}
		for _, forbidden := range []string{"private-human-message", "person@example.com", privateProse} {
			if strings.Contains(string(raw), forbidden) || strings.Contains(logs.String(), forbidden) {
				t.Fatalf("forbidden text %q leaked in response or logs", forbidden)
			}
		}
	})

	t.Run("send_command_via_gc", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		f.gc.Bind(conversation("spaces/dm"), "session-1")
		var posts atomic.Int32
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") {
				posts.Add(1)
				return googleErrorResponse(r, 403, nil, body403), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		cmd := map[string]any{
			"session_id":      "session-1",
			"conversation_id": "spaces/dm",
			"text":            "private-human-message",
			"idempotency_key": "cmd-dm-403",
		}
		code, raw, _ := f.call(t, "/commands/publish", cmd)
		if code != 200 {
			t.Fatalf("command status=%d body=%s", code, raw)
		}
		got := decode[map[string]any](t, raw)
		if got["delivered"] != false || got["failure_kind"] != "auth" ||
			got["google_http_status"] != float64(403) ||
			got["google_status"] != "PERMISSION_DENIED" ||
			got["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("command response=%v", got)
		}
		if _, hasMsg := got["google_message"]; hasMsg {
			t.Fatalf("command response must not retain google_message: %v", got)
		}
		if posts.Load() != 1 {
			t.Fatalf("google POST count=%d, want 1", posts.Load())
		}
		rec := findLogRecord(jsonLogRecords(t, logs.String()), "publish", "WARN")
		if rec == nil || rec["google_status"] != "PERMISSION_DENIED" || rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("publish log=%v (all=%s)", rec, logs.String())
		}
		for _, forbidden := range []string{"private-human-message", "person@example.com", privateProse} {
			if strings.Contains(string(raw), forbidden) || strings.Contains(logs.String(), forbidden) {
				t.Fatalf("forbidden text %q leaked", forbidden)
			}
		}

		// Saved failed receipt in the ledger preserves the Google fields across reloads.
		loaded, err := ledger.Load(f.options.LedgerPath, true)
		if err != nil {
			t.Fatal(err)
		}
		cached := commandOutcome(loaded.Sends["cmd-dm-403"])
		if cached.FailureKind != "auth" ||
			cached.GoogleHTTPStatus != 403 ||
			cached.GoogleStatus != "PERMISSION_DENIED" ||
			cached.GoogleReason != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("persisted commandOutcome=%+v", cached)
		}
	})

	t.Run("send_command_direct", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		var posts atomic.Int32
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") {
				posts.Add(1)
				return googleErrorResponse(r, 403, nil, body403), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		// Empty session_id takes the direct() path without gc outbound.
		code, raw, _ := f.call(t, "/commands/publish", map[string]any{
			"conversation_id": "spaces/dm",
			"text":            "private-human-message",
			"idempotency_key": "direct-dm-403",
		})
		if code != 200 {
			t.Fatalf("direct status=%d body=%s", code, raw)
		}
		got := decode[map[string]any](t, raw)
		if got["delivered"] != false || got["failure_kind"] != "auth" ||
			got["google_http_status"] != float64(403) ||
			got["google_status"] != "PERMISSION_DENIED" ||
			got["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("direct command response=%v", got)
		}
		if posts.Load() != 1 {
			t.Fatalf("google POST count=%d, want 1", posts.Load())
		}
		for _, forbidden := range []string{"private-human-message", "person@example.com", privateProse} {
			if strings.Contains(string(raw), forbidden) || strings.Contains(logs.String(), forbidden) {
				t.Fatalf("forbidden text %q leaked", forbidden)
			}
		}
	})

	t.Run("reaction", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		var posts atomic.Int32
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/reactions") {
				posts.Add(1)
				return googleErrorResponse(r, 403, nil, body403), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		msgName := "spaces/dm/messages/msg-123"
		code, raw, _ := f.call(t, "/react", map[string]any{"message": msgName, "emoji": "👍"})
		if code != 502 {
			t.Fatalf("react status=%d body=%s", code, raw)
		}
		got := decode[map[string]any](t, raw)
		if got["failure_kind"] != "auth" ||
			got["google_http_status"] != float64(403) ||
			got["google_status"] != "PERMISSION_DENIED" ||
			got["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("react response=%v", got)
		}
		if _, hasMsg := got["google_message"]; hasMsg {
			t.Fatalf("react response must not retain google_message: %v", got)
		}
		if posts.Load() != 1 {
			t.Fatalf("google reaction POST count=%d, want 1", posts.Load())
		}
		rec := findLogRecord(jsonLogRecords(t, logs.String()), "react", "WARN")
		if rec == nil {
			t.Fatalf("missing react WARN log: %s", logs.String())
		}
		if rec["space"] != "spaces/dm" || rec["failure_kind"] != "auth" ||
			rec["google_http_status"] != float64(403) ||
			rec["google_status"] != "PERMISSION_DENIED" ||
			rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("react log=%v", rec)
		}
		for _, forbidden := range []string{"person@example.com", "msg-123", privateProse} {
			if strings.Contains(logs.String(), forbidden) || strings.Contains(string(raw), forbidden) {
				t.Fatalf("forbidden detail %q leaked in react response or log", forbidden)
			}
		}

		// Reaction removal refusal also returns and logs Google's fields without retrying.
		logs.Reset()
		var listCalls atomic.Int32
		rmClient := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/reactions") {
				listCalls.Add(1)
				return googleErrorResponse(r, 403, nil, body403), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		rmChat, err := chat.New(context.Background(), rmClient, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		if err := rmChat.SetIdentityUserID(fakegoogle.UserID); err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(rmChat, f.options.GC)
		code, raw, _ = f.call(t, "/react", map[string]any{"message": msgName, "emoji": "👍", "remove": true})
		if code != 502 {
			t.Fatalf("react remove status=%d body=%s", code, raw)
		}
		rgot := decode[map[string]any](t, raw)
		if rgot["failure_kind"] != "auth" || rgot["google_http_status"] != float64(403) ||
			rgot["google_status"] != "PERMISSION_DENIED" || rgot["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" ||
			listCalls.Load() != 1 {
			t.Fatalf("react remove response=%v calls=%d", rgot, listCalls.Load())
		}
		rmRec := findLogRecord(jsonLogRecords(t, logs.String()), "react", "WARN")
		if rmRec == nil || rmRec["remove"] != true || rmRec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("react remove log=%v", rmRec)
		}
	})

	t.Run("join_write", func(t *testing.T) {
		f := setupJoin(t)
		code := f.request(t, "spaces/room")
		yes := f.yes(code)
		f.logs.Reset()

		// Intercept POST /v1/spaces/room/members with a 403 details body.
		// PrepareJoinSelf creates its own http.Client using http.DefaultTransport, so use a dedicated httptest server.
		var writes atomic.Int32
		baseURL := f.g.URL()
		proxy := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/spaces/room/members" {
				writes.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_, _ = io.WriteString(w, body403)
				return
			}
			forwardTo(w, r, baseURL)
		})
		f.cfg.Endpoints.ChatAPIBase = proxy
		f.s.SetConfig(*f.cfg)
		c, err := chat.New(context.Background(), http.DefaultClient, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SetIdentityUserID(fakegoogle.UserID); err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		v := f.join(t, map[string]any{"space": "spaces/room", "yes": yes})
		if v["result"] != "refused_invited" || v["failure_kind"] != "auth" ||
			v["google_http_status"] != float64(403) ||
			v["google_status"] != "PERMISSION_DENIED" ||
			v["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("join write response=%v", v)
		}
		if _, hasMsg := v["google_message"]; hasMsg {
			t.Fatalf("join write response must not retain google_message: %v", v)
		}
		if writes.Load() != 1 {
			t.Fatalf("join writes=%d, want 1", writes.Load())
		}
		rec := findLogRecord(jsonLogRecords(t, f.logs.String()), "join", "")
		if rec == nil || rec["failure_kind"] != "auth" ||
			rec["google_http_status"] != float64(403) ||
			rec["google_status"] != "PERMISSION_DENIED" ||
			rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("join write log=%v (all=%s)", rec, f.logs.String())
		}
		for _, forbidden := range []string{"person@example.com", privateProse} {
			if strings.Contains(f.logs.String(), forbidden) {
				t.Fatalf("forbidden %q leaked in join write log: %s", forbidden, f.logs.String())
			}
		}
	})

	t.Run("membership_read", func(t *testing.T) {
		f := setupJoin(t)
		f.logs.Reset()
		var reads atomic.Int32
		baseURL := f.g.URL()
		proxy := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/spaces/room/members/") {
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_, _ = io.WriteString(w, body403)
				return
			}
			forwardTo(w, r, baseURL)
		})
		f.cfg.Endpoints.ChatAPIBase = proxy
		f.s.SetConfig(*f.cfg)
		c, err := chat.New(context.Background(), http.DefaultClient, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SetIdentityUserID(fakegoogle.UserID); err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		v := f.join(t, map[string]any{"space": "spaces/room", "request": true})
		if v["result"] != "google_unknown" || v["failure_kind"] != "auth" ||
			v["google_http_status"] != float64(403) ||
			v["google_status"] != "PERMISSION_DENIED" ||
			v["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("membership read response=%v", v)
		}
		if _, hasMsg := v["google_message"]; hasMsg {
			t.Fatalf("membership read response must not retain google_message: %v", v)
		}
		if reads.Load() != 1 {
			t.Fatalf("membership reads=%d, want 1", reads.Load())
		}
		rec := findLogRecord(jsonLogRecords(t, f.logs.String()), "join", "")
		if rec == nil || rec["failure_kind"] != "auth" ||
			rec["google_http_status"] != float64(403) ||
			rec["google_status"] != "PERMISSION_DENIED" ||
			rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("membership read log=%v (all=%s)", rec, f.logs.String())
		}
		for _, forbidden := range []string{"person@example.com", privateProse} {
			if strings.Contains(f.logs.String(), forbidden) {
				t.Fatalf("forbidden %q leaked in membership read log: %s", forbidden, f.logs.String())
			}
		}
	})

	t.Run("membership_list_read", func(t *testing.T) {
		f := setupTeammate(t)
		f.logs.Reset()
		var listReads atomic.Int32
		baseURL := f.g.URL()
		proxy := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/spaces/AAA/members" {
				listReads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_, _ = io.WriteString(w, body403)
				return
			}
			forwardTo(w, r, baseURL)
		})
		f.cfg.Endpoints.ChatAPIBase = proxy
		f.s.SetConfig(*f.cfg)
		c, err := chat.New(context.Background(), http.DefaultClient, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SetIdentityUserID(fakegoogle.UserID); err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		v := f.join(t, map[string]any{"space": "spaces/AAA"})
		// Join decision must remain unchanged (no_owner_yes, no write).
		if v["result"] != "no_owner_yes" {
			t.Fatalf("unexpected join decision change: %v", v)
		}
		if listReads.Load() != 1 {
			t.Fatalf("member list reads=%d, want 1", listReads.Load())
		}
		rec := findLogRecord(jsonLogRecords(t, f.logs.String()), "membership_read", "WARN")
		if rec == nil || rec["space"] != "spaces/AAA" || rec["failure_kind"] != "auth" ||
			rec["google_http_status"] != float64(403) ||
			rec["google_status"] != "PERMISSION_DENIED" ||
			rec["google_reason"] != "CHAT_SPACE_WRITE_FORBIDDEN" {
			t.Fatalf("membership_read log=%v (all=%s)", rec, f.logs.String())
		}
		for _, forbidden := range []string{"person@example.com", privateProse} {
			if strings.Contains(f.logs.String(), forbidden) {
				t.Fatalf("forbidden %q leaked in membership_read log: %s", forbidden, f.logs.String())
			}
		}
	})
}

func TestGoogleRefusalPreservesFailureKindAcrossStatuses(t *testing.T) {
	cases := []struct {
		name           string
		httpCode       int
		headers        http.Header
		googleStatus   string
		googleReason   string
		googleMessage  string
		wantKind       string
		wantRetryAfter bool
	}{
		{
			name:          "401_unauthenticated",
			httpCode:      401,
			googleStatus:  "UNAUTHENTICATED",
			googleReason:  "AUTH_TOKEN_EXPIRED",
			googleMessage: "Request had invalid authentication credentials.",
			wantKind:      "auth",
		},
		{
			name:          "403_not_a_member",
			httpCode:      403,
			googleStatus:  "PERMISSION_DENIED",
			googleReason:  "NOT_A_MEMBER",
			googleMessage: "The caller is not a member of the space.",
			wantKind:      "not_found",
		},
		{
			name:          "404_not_found",
			httpCode:      404,
			googleStatus:  "NOT_FOUND",
			googleReason:  "SPACE_NOT_FOUND",
			googleMessage: "Requested entity was not found.",
			wantKind:      "not_found",
		},
		{
			name:           "429_rate_limited",
			httpCode:       429,
			headers:        http.Header{"Retry-After": []string{"60"}},
			googleStatus:   "RESOURCE_EXHAUSTED",
			googleReason:   "RATE_LIMIT_EXCEEDED",
			googleMessage:  "Quota exceeded for quota metric.",
			wantKind:       "rate_limited",
			wantRetryAfter: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bodyBytes, err := json.Marshal(map[string]any{
				"error": map[string]any{
					"code":    tc.httpCode,
					"status":  tc.googleStatus,
					"message": tc.googleMessage,
					"details": []map[string]any{{
						"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
						"reason": tc.googleReason,
					}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			body := string(bodyBytes)

			// 1. Send via /commands/publish through gc callback.
			f := setup(t)
			var logs bytes.Buffer
			f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			f.gc.Bind(conversation("spaces/dm"), "session-1")
			var calls atomic.Int32
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") {
					calls.Add(1)
					return googleErrorResponse(r, tc.httpCode, tc.headers, body), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
			if err != nil {
				t.Fatal(err)
			}
			f.s.SetClients(c, f.options.GC)

			code, raw, _ := f.call(t, "/commands/publish", map[string]any{
				"session_id":      "session-1",
				"conversation_id": "spaces/dm",
				"text":            "hello",
				"idempotency_key": "status-" + tc.name,
			})
			if code != 200 {
				t.Fatalf("command status=%d body=%s", code, raw)
			}
			got := decode[map[string]any](t, raw)
			if got["delivered"] != false || got["failure_kind"] != tc.wantKind ||
				got["google_http_status"] != float64(tc.httpCode) ||
				got["google_status"] != tc.googleStatus ||
				got["google_reason"] != tc.googleReason {
				t.Fatalf("send result=%v, want kind=%s http=%d status=%s reason=%s", got, tc.wantKind, tc.httpCode, tc.googleStatus, tc.googleReason)
			}
			if _, hasMsg := got["google_message"]; hasMsg {
				t.Fatalf("send result must not retain google_message: %v", got)
			}
			if tc.wantRetryAfter {
				if got["retry_after"] == nil || got["retry_after"] == float64(0) {
					t.Fatalf("expected non-zero retry_after, got %v", got)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("send google calls=%d, want 1", calls.Load())
			}

			// 2. Reaction via /react.
			var reactCalls atomic.Int32
			reactClient := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/reactions") {
					reactCalls.Add(1)
					return googleErrorResponse(r, tc.httpCode, tc.headers, body), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			rc, err := chat.New(context.Background(), reactClient, f.cfg.Endpoints)
			if err != nil {
				t.Fatal(err)
			}
			f.s.SetClients(rc, f.options.GC)
			logs.Reset()
			code, raw, _ = f.call(t, "/react", map[string]any{"message": "spaces/dm/messages/m1", "emoji": "👍"})
			if code != 502 {
				t.Fatalf("react status=%d body=%s", code, raw)
			}
			rgot := decode[map[string]any](t, raw)
			if rgot["failure_kind"] != tc.wantKind ||
				rgot["google_http_status"] != float64(tc.httpCode) ||
				rgot["google_status"] != tc.googleStatus ||
				rgot["google_reason"] != tc.googleReason {
				t.Fatalf("react result=%v", rgot)
			}
			if _, hasMsg := rgot["google_message"]; hasMsg {
				t.Fatalf("react result must not retain google_message: %v", rgot)
			}
			if reactCalls.Load() != 1 {
				t.Fatalf("react google calls=%d, want 1", reactCalls.Load())
			}
		})
	}
}

func TestGoogleRefusalNonJSONAndOversizedBodyOmitted(t *testing.T) {
	t.Run("non_json_oversized_body_never_logged_or_returned", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		f.gc.Bind(conversation("spaces/dm"), "session-1")

		rawBody := "<html><body>403 Forbidden\nunmarked-raw-html-secret alice@example.com " +
			strings.Repeat("overflow-payload-", 40) + "</body></html>"

		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") || strings.Contains(r.URL.Path, "/reactions")) {
				return &http.Response{
					StatusCode: 403,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader(rawBody)),
					Request:    r,
				}, nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		personText := "do-not-ever-log-this-person-message-text"
		code, raw, _ := f.call(t, "/commands/publish", map[string]any{
			"session_id":      "session-1",
			"conversation_id": "spaces/dm",
			"text":            personText,
			"idempotency_key": "non-json-403",
		})
		if code != 200 {
			t.Fatalf("status=%d body=%s", code, raw)
		}
		got := decode[map[string]any](t, raw)
		if got["failure_kind"] != "auth" || got["google_http_status"] != float64(403) {
			t.Fatalf("unexpected non-JSON response: %v", got)
		}
		if _, hasMsg := got["google_message"]; hasMsg {
			t.Fatalf("non-JSON response must not retain google_message: %v", got)
		}

		// Also exercise /react with the same non-JSON oversized body.
		code, reactRaw, _ := f.call(t, "/react", map[string]any{"message": "spaces/dm/messages/m1", "emoji": "👍"})
		if code != 502 {
			t.Fatalf("react status=%d body=%s", code, reactRaw)
		}
		rgot := decode[map[string]any](t, reactRaw)
		if rgot["failure_kind"] != "auth" || rgot["google_http_status"] != float64(403) {
			t.Fatalf("unexpected react non-JSON response: %v", rgot)
		}
		if _, hasMsg := rgot["google_message"]; hasMsg {
			t.Fatalf("react non-JSON response must not retain google_message: %v", rgot)
		}

		// Also verify join membership read handles non-JSON oversized body safely without crashing or leaking.
		jf := setupJoin(t)
		jf.logs.Reset()
		baseURL := jf.g.URL()
		proxy := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/spaces/room/members/") {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(403)
				_, _ = io.WriteString(w, rawBody)
				return
			}
			forwardTo(w, r, baseURL)
		})
		jf.cfg.Endpoints.ChatAPIBase = proxy
		jf.s.SetConfig(*jf.cfg)
		jc, err := chat.New(context.Background(), http.DefaultClient, jf.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		if err := jc.SetIdentityUserID(fakegoogle.UserID); err != nil {
			t.Fatal(err)
		}
		jf.s.SetClients(jc, jf.options.GC)
		jv := jf.join(t, map[string]any{"space": "spaces/room", "request": true})
		if jv["result"] != "google_unknown" || jv["failure_kind"] != "auth" || jv["google_http_status"] != float64(403) {
			t.Fatalf("unexpected join non-JSON response: %v", jv)
		}
		if _, hasMsg := jv["google_message"]; hasMsg {
			t.Fatalf("join non-JSON response must not retain google_message: %v", jv)
		}

		combined := string(raw) + "\n" + string(reactRaw) + "\n" + logs.String() + "\n" + jf.logs.String()
		for _, forbidden := range []string{
			personText,
			"unmarked-raw-html-secret",
			"alice@example.com",
			"overflow-payload",
			"<html>",
		} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("forbidden string %q leaked in output or logs:\n%s", forbidden, combined)
			}
		}
	})

	t.Run("json_oversized_message_omitted_while_status_and_reason_kept", func(t *testing.T) {
		f := setup(t)
		var logs bytes.Buffer
		f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		f.gc.Bind(conversation("spaces/dm"), "session-1")

		longMsg := "unmarked-private-policy-prose " + strings.Repeat("é", 200)
		payload, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"code":    403,
				"status":  "PERMISSION_DENIED",
				"message": longMsg,
				"details": []map[string]any{{
					"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
					"reason": "POLICY_BLOCKED",
				}},
			},
		})
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/spaces/dm/messages") {
				return googleErrorResponse(r, 403, nil, string(payload)), nil
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
		if err != nil {
			t.Fatal(err)
		}
		f.s.SetClients(c, f.options.GC)

		personText := "person-written-secret-content"
		_, raw, _ := f.call(t, "/commands/publish", map[string]any{
			"session_id":      "session-1",
			"conversation_id": "spaces/dm",
			"text":            personText,
			"idempotency_key": "json-over-bound",
		})
		got := decode[map[string]any](t, raw)
		if got["failure_kind"] != "auth" || got["google_http_status"] != float64(403) ||
			got["google_status"] != "PERMISSION_DENIED" || got["google_reason"] != "POLICY_BLOCKED" {
			t.Fatalf("unexpected JSON response: %v", got)
		}
		if _, hasMsg := got["google_message"]; hasMsg {
			t.Fatalf("response must not retain google_message: %v", got)
		}
		combined := string(raw) + "\n" + logs.String()
		for _, forbidden := range []string{personText, "unmarked-private-policy-prose"} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("forbidden string %q leaked:\n%s", forbidden, combined)
			}
		}
		rec := findLogRecord(jsonLogRecords(t, logs.String()), "publish", "WARN")
		if rec == nil || rec["google_reason"] != "POLICY_BLOCKED" {
			t.Fatalf("publish log missing google fields: %s", logs.String())
		}
		if _, hasMsg := rec["google_message"]; hasMsg {
			t.Fatalf("publish log must not retain google_message: %v", rec)
		}
	})
}

func TestGoogleRefusalSuppressesPrivateErrorMessageInLogsAndReceipts(t *testing.T) {
	f := setup(t)
	var logs bytes.Buffer
	f.s.opts.Logger = slog.New(slog.NewJSONHandler(&logs, nil))

	const unmarkedPrivate = "secret-response-token"
	const body429 = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"` + unmarkedPrivate + `","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`

	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			return googleErrorResponse(r, 429, http.Header{"Retry-After": []string{"60"}}, body429), nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := chat.New(context.Background(), client, f.cfg.Endpoints)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetClients(c, f.options.GC)

	p := wire.PublishRequest{Conversation: conversation("spaces/room"), Text: "private-message-body", IdempotencyKey: "r2-private-429"}
	code, raw, _ := f.call(t, "/publish", p)
	if code != 200 {
		t.Fatalf("publish status=%d body=%s", code, raw)
	}
	receipt := decode[wire.PublishReceipt](t, raw)
	if receipt.Delivered || receipt.FailureKind != "rate_limited" {
		t.Fatalf("receipt=%+v, want undelivered rate_limited", receipt)
	}
	if receipt.Metadata["google_http_status"] != "429" ||
		receipt.Metadata["google_status"] != "RESOURCE_EXHAUSTED" ||
		receipt.Metadata["google_reason"] != "RATE_LIMIT_EXCEEDED" {
		t.Fatalf("receipt metadata=%v, want google status and reason", receipt.Metadata)
	}
	if _, hasMsg := receipt.Metadata["google_message"]; hasMsg {
		t.Fatalf("receipt metadata must not retain google_message: %v", receipt.Metadata)
	}
	if strings.Contains(string(raw), unmarkedPrivate) || strings.Contains(string(raw), p.Text) {
		t.Fatalf("private content leaked into receipt: %s", raw)
	}
	rec := findLogRecord(jsonLogRecords(t, logs.String()), "publish", "WARN")
	if rec == nil {
		t.Fatalf("missing publish WARN log: %s", logs.String())
	}
	if rec["google_http_status"] != float64(429) ||
		rec["google_status"] != "RESOURCE_EXHAUSTED" ||
		rec["google_reason"] != "RATE_LIMIT_EXCEEDED" {
		t.Fatalf("publish log=%v, want google status and reason", rec)
	}
	if _, hasMsg := rec["google_message"]; hasMsg {
		t.Fatalf("publish log must not retain google_message: %v", rec)
	}
	if strings.Contains(logs.String(), unmarkedPrivate) || strings.Contains(logs.String(), p.Text) {
		t.Fatalf("private content leaked into warning log: %s", logs.String())
	}
}

func newTestProxy(t *testing.T, fn http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return srv.URL
}

func forwardTo(w http.ResponseWriter, r *http.Request, baseURL string) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, baseURL+r.URL.RequestURI(), r.Body)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	for k, vals := range resp.Header {
		w.Header()[k] = append([]string(nil), vals...)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
