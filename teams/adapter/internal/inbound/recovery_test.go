package inbound

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"teams-adapter/internal/config"
)

func TestGrowingRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var times []time.Duration
		reason, err := retryRefusal(t.Context(), 3, func() (string, error) {
			times = append(times, time.Since(start))
			return "gc failed", nil
		})
		if err != nil || reason != "gc failed" || !slices.Equal(times, []time.Duration{0, time.Second, 3 * time.Second}) {
			t.Fatalf("unexpected refusal schedule %v", times)
		}
	})
}

func TestNoRedirect(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/" {
			t.Error("followed redirect")
			return
		}
		http.Redirect(w, req, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	if request(t.Context(), "GET", s.URL, "fake", nil, nil) != responseCode(307) {
		t.Fatal("redirect was not refused")
	}
}

func TestPrivateStateRequired(t *testing.T) {
	f := setup(t)
	must(t, os.Chmod(f.r.path, 0644))
	f.restart()
	if f.r.load() == nil {
		t.Fatal("accepted readable inbound state")
	}
}

func TestUnknownSigningKeyCooldown(t *testing.T) {
	f := setup(t)
	f.events = nil
	for _, elapsed := range []time.Duration{0, time.Second, 59 * time.Second, 61 * time.Second} {
		_, err := f.r.keys.lookup(t.Context(), f.now.Add(elapsed), "unknown")
		if err == nil {
			t.Fatal("accepted unknown signing key")
		}
	}
	if !slices.Equal(f.events, []string{"GET /keys", "GET /keys"}) {
		t.Fatal("signing key fetches were not rate limited")
	}
}

func TestWake(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wakes := make(chan struct{}, 2)
	f.r.socket(ctx, f.r.bearer, wakes)
	if len(wakes) != 2 {
		t.Fatal("expected a read on connection and another on wake")
	}
}

func TestPendingReceiptAcrossRestart(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("42"), "created")
	f.pending = true
	f.fail = "GET /v0/city/test/extmsg/inbound/receipts/receipt"
	if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || len(f.sent) != 1 {
		t.Fatal("pending delivery was not retained")
	}
	f.restart()
	f.fail = ""
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 {
		t.Fatal("pending receipt caused another POST")
	}
}

func TestDeniedChatStillResumesPendingReceipt(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("42"), "created")
	f.pending = true
	receipt := "GET /v0/city/test/extmsg/inbound/receipts/receipt"
	f.fail = receipt
	if f.r.cycle(t.Context()) == nil {
		t.Fatal("expected unavailable receipt")
	}
	f.restart()
	f.events = nil
	f.fail, f.failCode = read, 403
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 || slices.Index(f.events, receipt) < 0 ||
		slices.Index(f.events, receipt) > slices.Index(f.events, ack) || f.r.Status().Rejected != 0 {
		t.Fatal("acknowledged a pending delivery without checking its receipt")
	}
}

func TestCityNotRunningKeepsBacklog(t *testing.T) {
	f := setup(t)
	ids := []string{"41", "42", "43", "44"}
	for i, id := range ids {
		f.notice(i+1, f.message(id), "created")
	}
	f.fail, f.failCode = post, 404
	err := f.r.cycle(t.Context())
	if err == nil || !slices.Contains(f.events, post) || slices.Contains(f.events, ack) ||
		len(f.rows) != len(ids) || len(f.sent) != 0 || f.r.Status().Rejected != 0 {
		t.Errorf("city down: held=%d delivered=%d drops=%v", len(f.rows), len(f.sent), f.r.s.Drops)
	}

	f.restart()
	f.fail = ""
	f.poll()
	var got []string
	for _, m := range f.sent {
		item, _, _ := strings.Cut(m["provider_message_id"].(string), "#")
		got = append(got, strings.TrimPrefix(item, "teams:"+chat+"/"))
	}
	slices.Sort(got)
	if !slices.Equal(got, ids) || len(f.rows) != 0 || f.r.Status().Rejected != 0 {
		t.Fatalf("city back: held=%d delivered=%d drops=%v", len(f.rows), len(got), f.r.s.Drops)
	}
}

func TestGCServiceErrorsKeepDelivery(t *testing.T) {
	const receipt = "GET /v0/city/test/extmsg/inbound/receipts/receipt"
	for _, endpoint := range []string{post, receipt} {
		t.Run(endpoint, func(t *testing.T) {
			f := setup(t)
			f.notice(1, f.message("42"), "created")
			f.pending = endpoint == receipt
			f.fail = endpoint
			codes := []int{404, 401, 403, 408, 429, 500, 503}
			if f.pending {
				// A failed lookup cannot reject the body of an earlier POST.
				codes = append(codes, 400, 409, 413, 422)
			}
			for _, code := range codes {
				f.events = nil
				f.failCode = code
				if f.r.cycle(t.Context()) == nil || !slices.Contains(f.events, endpoint) ||
					slices.Contains(f.events, ack) || len(f.rows) != 1 || f.r.Status().Rejected != 0 {
					t.Fatalf("gc %d: held=%d drops=%v", code, len(f.rows), f.r.s.Drops)
				}
				f.restart()
			}
			f.fail = ""
			offline := httptest.NewServer(http.NotFoundHandler())
			offline.Close()
			f.r.cfg.GCBase = offline.URL
			if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || f.r.Status().Rejected != 0 {
				t.Fatal("connection refusal lost the delivery")
			}
			f.restart()
			f.poll()
			if len(f.sent) != 1 || len(f.rows) != 0 || f.r.Status().Rejected != 0 {
				t.Fatal("expected one POST and a completed delivery after recovery")
			}
		})
	}
}

func TestGCDeadlineKeepsDeliveryKeyOpen(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if f.r.handoff(ctx, "key", object{}) == nil || f.r.Status().Rejected != 0 {
		t.Fatal("expired deadline treated as a refusal")
	}
	f.restart()
	if _, ok := f.r.s.Results["key"]; ok {
		t.Fatal("deadline recorded a permanent result")
	}
}

func TestRefusalDoesNotBlockAnotherChat(t *testing.T) {
	for _, tc := range []struct{ failure, reason string }{
		{"400", "gc 400"}, {"409", "gc 409"}, {"413", "gc 413"}, {"422", "gc 422"},
		{"old", "gc no_route"}, {"no_route", "gc no_route"},
		{"failed", "gc failed"}, {"unexpected", "gc unknown"}, {"receipt", "gc failed"},
		{"pending", "gc pending"}, {"chat", "Graph 403"}, {"message", "Graph 404"},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.events = nil
			first := f.notice(1, f.message("42"), "created")
			good := f.message("43")
			good["chatId"] = "second"
			f.notice(2, good, "created")
			attempt := post
			switch tc.failure {
			case "chat":
				f.fail, f.failCode, attempt = read, 403, read
			case "message":
				first["encryptedContent"].(object)["encryptionCertificateId"] = "old"
				f.fail, f.failCode, attempt = read+"/42", 404, read+"/42"
			default:
				f.refusal = tc.failure
				if tc.failure == "receipt" || tc.failure == "pending" {
					attempt = "GET /v0/city/test/extmsg/inbound/receipts/receipt"
				}
			}
			f.poll()
			attempts, delivered := 0, 0
			for _, event := range f.events {
				if event == attempt {
					attempts++
				}
			}
			for _, m := range f.sent {
				if m["conversation"].(object)["conversation_id"] == "second" {
					delivered++
				}
			}
			if attempt == post {
				attempts -= delivered
			}
			if attempts < 2 || attempts > 5 || delivered != 1 || len(f.rows) != 0 || f.r.Status().Rejected != 1 ||
				f.r.s.Drops[tc.reason] != 1 || !strings.Contains(f.log.String(), tc.reason) || strings.Contains(f.log.String(), "private") {
				t.Fatalf("attempts=%d delivered=%d left=%d drops=%v", attempts, delivered, len(f.rows), f.r.s.Drops)
			}
			if strings.Contains(attempt, "receipts") && len(f.sent) != 2 {
				t.Fatal("reposted pending message")
			}
			f.restart()
			f.poll()
			if f.r.Status().Rejected != 1 {
				t.Fatal("lost durable drop count")
			}
		})
	}
}

func TestDailyLimitDuringFailures(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(25 * time.Hour)
	f.events = nil
	f.notice(1, f.message("42"), "created")
	f.fail = post
	for range 10 {
		if f.r.cycle(t.Context()) == nil {
			t.Fatal("expected transient failure")
		}
		f.now = f.now.Add(30 * time.Second)
		f.restart()
	}
	if n := len(slices.DeleteFunc(f.events, func(e string) bool { return e != list })); n != 1 {
		t.Fatalf("all-chat scans during ten failed cycles: %d", n)
	}
}

func TestCountRejectedItemOnce(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("41"), "created")["clientState"] = "wrong"
	f.notice(2, f.message("42"), "created")
	f.fail = post
	for range 3 {
		if f.r.cycle(t.Context()) == nil || f.r.Status().Rejected != 1 {
			t.Fatalf("failed cycle counted %d drops", f.r.Status().Rejected)
		}
		f.restart()
	}
	f.fail = ""
	f.poll()
	if f.r.Status().Rejected != 1 || len(f.rows) != 0 || strings.Count(f.log.String(), "Teams item dropped") != 1 {
		t.Fatal("repeated a rejection across restart")
	}
}

func TestKeyServerUnavailable(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("42"), "created")
	f.fail = "GET /keys"
	if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || len(f.sent) != 0 {
		t.Fatal("lost notice while signing keys unavailable")
	}
	f.fail = ""
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 {
		t.Fatal("failed retry")
	}
}

func TestTrustBoundary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "owners.json")
	must(t, os.WriteFile(path, []byte(`{"owners":[{"tenantId":"local","userId":"member"}]}`), 0600))
	r := New(config.Config{Owners: path}, nil, nil)
	r.isRoot = func(fs.FileInfo) bool { return false }
	if r.owner("local", "member") {
		t.Fatal("accepted untrusted owner")
	}
	r.isRoot = func(fs.FileInfo) bool { return true }
	if !r.owner("local", "member") {
		t.Fatal("ignored trusted owner")
	}
	must(t, os.Chmod(path, 0666))
	if r.owner("local", "member") {
		t.Fatal("accepted writable file")
	}
	must(t, os.Chmod(path, 0600))
	must(t, os.Chmod(dir, 0777))
	if r.owner("local", "member") {
		t.Fatal("accepted writable directory")
	}
	must(t, os.Chmod(dir, 0700))
	r.cfg.Owners = filepath.Join(dir, "link")
	must(t, os.Symlink(path, r.cfg.Owners))
	if r.owner("local", "member") {
		t.Fatal("followed link")
	}
}

func TestOptionalIngress(t *testing.T) {
	for _, c := range []config.Config{{Credential: "path"}, {GatewayURL: "https://ingress.invalid"}} {
		r := New(c, nil, nil)
		if r.Status().Enabled || r.cycle(t.Context()) != nil {
			t.Error("missing setting enabled inbound")
		}
	}
	if validBase("http://ingress.invalid") || validBase("https://name@ingress.invalid") {
		t.Fatal("unsafe gateway address")
	}
}

func TestBadTokenShapeDoesNotBlockOtherRows(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("41"), "created")
	f.rows[0]["payload"].(object)["validationTokens"] = []any{123}
	f.notice(2, f.message("42"), "created")
	f.poll()
	if len(f.sent) != 1 || len(f.rows) != 0 || f.r.Status().Rejected != 1 {
		t.Fatal("invalid token collection should be dropped independently")
	}
}

func TestRetiredCertificateNeedsMatchingGraphResource(t *testing.T) {
	f := setup(t)
	f.single = f.message("other")
	item := f.notice(1, f.message("42"), "created")
	item["encryptedContent"].(object)["encryptionCertificateId"] = "retired"
	if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || len(f.sent) != 0 {
		t.Fatal("acked an unread resource")
	}
}

func TestBoundedHistory(t *testing.T) {
	f := setup(t)
	for i := range maxVersions {
		id := string(rune(100 + i))
		f.r.s.Order = append(f.r.s.Order, id)
		f.r.s.Results[id] = "delivered"
	}
	must(t, f.r.remember("latest", "delivered"))
	f.restart()
	must(t, f.r.load())
	if len(f.r.s.Results) != maxVersions || f.r.s.Results["d"] != "" || f.r.s.Results["latest"] != "delivered" {
		t.Fatal("dedup history did not retire the oldest entry")
	}
}
