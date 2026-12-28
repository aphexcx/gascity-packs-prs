package notice

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type sent struct{ agent, subject, message, dedup string }

type recorder struct {
	mu   sync.Mutex
	all  []sent
	fail error
}

func (r *recorder) send(_ context.Context, agent, subject, message, dedup string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.all = append(r.all, sent{agent, subject, message, dedup})
	return nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.all)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newNotifier(t *testing.T, path string, r *recorder) *Notifier {
	t.Helper()
	n, err := New(path, "mayor", r.send, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOneNoticePerOutage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	r := &recorder{}
	n := newNotifier(t, path, r)
	for range 5 {
		n.Refused(context.Background(), "sign_in_lapsed")
	}
	if r.count() != 1 {
		t.Fatalf("%d notices for one outage, want 1", r.count())
	}
	got := r.all[0]
	if got.agent != "mayor" || got.subject != "teams: credentials" {
		t.Fatalf("notice %+v", got)
	}
	if !strings.Contains(got.message, "sign_in_lapsed") || !strings.Contains(got.message, "sign the account in again") {
		t.Fatalf("message does not name the code in plain words: %q", got.message)
	}
	start := n.Outage()
	if start.IsZero() || got.dedup != "teams:credentials:"+start.Format("2006-01-02T15:04:05.999999999Z07:00") {
		t.Fatalf("dedup %q does not name the outage start %v", got.dedup, start)
	}
	n.Recovered()
	if !n.Outage().IsZero() {
		t.Fatal("recovery did not end the outage")
	}
	n.Refused(context.Background(), "sign_in_lapsed")
	if r.count() != 2 {
		t.Fatalf("a second outage sent %d notices in all, want 2", r.count())
	}
	if r.all[1].dedup == r.all[0].dedup {
		t.Fatal("the second outage reused the first outage's dedup key")
	}
}

func TestARestartInsideTheOutageSendsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	r := &recorder{}
	newNotifier(t, path, r).Refused(context.Background(), "sign_in_lapsed")
	again := newNotifier(t, path, r)
	again.Refused(context.Background(), "sign_in_lapsed")
	if r.count() != 1 {
		t.Fatalf("%d notices across a restart inside one outage, want 1", r.count())
	}
	again.Recovered()
	third := newNotifier(t, path, r)
	if !third.Outage().IsZero() {
		t.Fatal("the ended outage came back after a restart")
	}
}

// The sign-in is fine here. The mail must not send anybody to sign in again.
func TestTheNoticeNamesAnApprovalWiderThanTheList(t *testing.T) {
	r := &recorder{}
	newNotifier(t, filepath.Join(t.TempDir(), "state.json"), r).Refused(context.Background(), "scope_exceeds_setting")
	if r.count() != 1 || !strings.Contains(r.all[0].message, "consent is wider than the box's own list of permissions") {
		t.Fatalf("%+v", r.all)
	}
}

func TestAFailedSendIsRetriedAtTheNextRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	r := &recorder{fail: errors.New("gc down")}
	n := newNotifier(t, path, r)
	n.Refused(context.Background(), "sign_in_lapsed")
	if r.count() != 0 {
		t.Fatal("a failed send was counted")
	}
	r.fail = nil
	n.Refused(context.Background(), "sign_in_lapsed")
	n.Refused(context.Background(), "sign_in_lapsed")
	if r.count() != 1 {
		t.Fatalf("%d notices after one failed send, want 1", r.count())
	}
}

func TestAnUnreadableStateFileStartsFreshInsteadOfStopping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	n := newNotifier(t, path, r)
	n.Refused(context.Background(), "sign_in_lapsed")
	if r.count() != 1 {
		t.Fatalf("%d notices, want 1", r.count())
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file %v, %v; want mode 600", info, err)
	}
}

func TestGCMailSendsThroughGCBin(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	script := filepath.Join(dir, "gc")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \""+argv+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", script)
	if err := GCMail(context.Background(), "mayor", "teams: credentials", "body text", "teams:credentials:x"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	want := "mail\nsend\nmayor\n--dedup\nteams:credentials:x\n-s\nteams: credentials\n-m\nbody text\n"
	if string(got) != want {
		t.Fatalf("argv %q, want %q", got, want)
	}
}
