package inbound

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"teams-adapter/internal/config"
)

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
