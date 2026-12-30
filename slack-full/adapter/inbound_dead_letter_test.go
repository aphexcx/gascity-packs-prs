package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestDeadLetterOperatorMail(t *testing.T) {
	for _, mode := range []string{"accepted", "failed"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			t.Setenv("GC_BIN", filepath.Join(dir, "gc"))
			t.Setenv("MAIL_DIR", dir)
			t.Setenv("MAIL_MODE", mode)
			t.Setenv("GC_CITY", "example-ambient")
			// Model gc's live mailbox. A repeated key returns the original ID.
			const script = `#!/bin/sh
printf '%s\0' "$@" >> "$MAIL_DIR/argv"
city=$GC_CITY
if [ "$1" = --city ] && [ -n "$2" ]; then city=$2; fi
[ "$city" = example-target ] || exit 2
if [ "$MAIL_MODE" = failed ]; then
    echo 'fixture failure with private-inbound-marker' >&2
    exit 1
fi
while [ "$1" != --dedup ]; do shift || exit 2; done
shift
if [ -f "$MAIL_DIR/$1" ]; then
    echo '{"id":"example-mail","already_done":true}'
else
    echo delivered >> "$MAIL_DIR/$1"
    echo '{"id":"example-mail","notified":true}'
fi
`
			if err := os.WriteFile(filepath.Join(dir, "gc"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := config{inboundDeadLetterDir: filepath.Join(dir, "dead"), cityName: "example-target"}
			cfg.deadLetterAlerts = newDeadLetterAlerts(cfg.operatorMailCity())
			sink := inboundDeadLetterSink(cfg)
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(old) })
			const channel, marker, user = "C_EXAMPLE", "private-inbound-marker", "example-sender-name"
			rejection := &inboundPostError{Status: 422, StatusText: "422 Unprocessable Entity", Body: marker + " " + user}
			timestamps := []string{"100.1"}
			if mode == "accepted" {
				timestamps = append(timestamps, "100.2", "100.1")
			}
			for _, ts := range timestamps {
				entry := testPending(channel, ts, marker)
				entry.inbound.Actor.DisplayName = user
				if !sink(channel, []pendingChannelInbound{entry}, rejection) {
					t.Fatal("mail affected durable write")
				}
				cfg.deadLetterAlerts.wait()
			}
			path := filepath.Join(cfg.inboundDeadLetterDir, channel+".jsonl")
			rows, err := os.ReadFile(path)
			if err != nil || bytes.Count(rows, []byte("\n")) != len(timestamps) || !bytes.Contains(rows, []byte(marker)) {
				t.Fatalf("durable dead-letter record missing (%v)", err)
			}
			argv, err := os.ReadFile(filepath.Join(dir, "argv"))
			if err != nil {
				t.Fatal(err)
			}
			keyPrefix := "dead-letter:" + channel + ".jsonl:"
			var want strings.Builder
			for _, ts := range timestamps {
				want.WriteString(strings.Join([]string{"--city", "example-target", "mail", "send", "mayor", "-s", "Slack inbound message could not be delivered",
					"-m", "File: " + path + "\nReason: 422 Unprocessable Entity\nchannel: " + channel + "\nthread_ts: " + ts + "\nmessage_ts: " + ts + "\n" + deadLetterRecoveryGuidance(channel, ts, unreadReplyRange{}), "--dedup", keyPrefix + ts, "--notify", "--json", ""}, "\x00"))
			}
			if string(argv) != want.String() {
				t.Fatalf("unexpected dead-letter argv %q", argv)
			}
			for _, private := range []string{marker, user} {
				if strings.Contains(logs.String(), private) {
					t.Fatal("operator log disclosed inbound data")
				}
			}
			if mode == "failed" {
				if strings.Count(logs.String(), "operator mail failed") != 1 {
					t.Fatalf("missing failure outcome: %s", &logs)
				}
				return
			}
			for _, ts := range []string{"100.1", "100.2"} {
				key := keyPrefix + ts
				mail, err := os.ReadFile(filepath.Join(dir, key))
				if err != nil || string(mail) != "delivered\n" ||
					strings.Count(logs.String(), `notified=true key="`+key+`" already_done=false`) != 1 {
					t.Fatalf("mailbox or turn request incorrect for %s: %q, %v, %s", key, mail, err, &logs)
				}
			}
			if !strings.Contains(logs.String(), `notified=false key="`+keyPrefix+`100.1" already_done=true`) {
				t.Fatalf("missing duplicate receipt: %s", &logs)
			}
		})
	}
}

func TestDeadLetterConcurrentWriteChecksMailboxAgain(t *testing.T) {
	for _, outcome := range []string{"refused", "accepted"} {
		t.Run(outcome, func(t *testing.T) {
			a := newDeadLetterAlerts(t.TempDir())
			started, finish := make(chan struct{}), make(chan struct{})
			var attempts []string
			a.send = func(key, body string) (operatorMailReceipt, error) {
				attempts = append(attempts, body)
				if len(attempts) == 1 {
					close(started)
					<-finish
					if outcome == "refused" {
						return operatorMailReceipt{}, errors.New("mail refused")
					}
				}
				return operatorMailReceipt{ID: "example-mail"}, nil
			}
			msg := testPending("example", "100.1", "").inbound
			a.notify("example.jsonl", msg, "first")
			<-started
			a.notify("example.jsonl", msg, "second")
			a.notify("example.jsonl", msg, "third")
			close(finish)
			a.wait()
			if len(attempts) != 2 || !strings.Contains(attempts[0], "Reason: first\n") || !strings.Contains(attempts[1], "Reason: third\n") {
				t.Fatalf("expected the first and latest notices, got %v", attempts)
			}
		})
	}
}

func TestDeadLetterDistinctLossesDrainTogether(t *testing.T) {
	alerts := newDeadLetterAlerts(t.TempDir())
	const count = 3
	started := make(chan string, count)
	release := make(chan struct{})
	alerts.send = func(key, body string) (operatorMailReceipt, error) {
		started <- key
		<-release
		return operatorMailReceipt{ID: "example-mail"}, nil
	}
	for _, ts := range []string{"100.1", "100.2", "100.3"} {
		alerts.notify("example.jsonl", testPending("example", ts, "").inbound, "delivery refused")
	}
	drained := make(chan struct{})
	go func() {
		alerts.wait()
		close(drained)
	}()
	defer func() {
		close(release)
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Error("shutdown did not finish after the sends returned")
		}
	}()
	got := make(map[string]bool)
	deadline := time.After(5 * time.Second)
	for len(got) < count {
		select {
		case key := <-started:
			got[key] = true
		case <-drained:
			t.Fatal("shutdown finished with notifications in flight")
		case <-deadline:
			t.Fatalf("slow sends blocked later losses in the same file: started %v", got)
		}
	}
}

func TestDeadLetterMailWaitsForTurn(t *testing.T) {
	dir := t.TempDir()
	const script = `#!/bin/sh
sleep 35 || exit 1
echo '{"id":"example-mail","notified":true}'
`
	if err := os.WriteFile(filepath.Join(dir, "gc"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GC_BIN", filepath.Join(dir, "gc"))
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	alerts := newDeadLetterAlerts(dir)
	alerts.notify("example.jsonl", testPending("example", "100.1", "").inbound, "delivery refused")
	alerts.wait()
	if !strings.Contains(logs.String(), `id="example-mail" notified=true key="dead-letter:example.jsonl:100.1" already_done=false`) {
		t.Fatalf("missing turn request after gc waited for the busy session: %s", &logs)
	}
}

func TestOperatorMailOldGC(t *testing.T) {
	for _, flag := range []string{"notify", "dedup", "json"} {
		t.Run(flag, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("MAIL_ARGS", filepath.Join(dir, "calls"))
			t.Setenv("OLD_FLAG", flag)
			bin := filepath.Join(dir, "gc")
			const script = `#!/bin/sh
printf '%s\0' "$@" >> "$MAIL_ARGS"
for arg do
    if [ "$arg" = "--$OLD_FLAG" ]; then
        echo "gc: unknown flag: --$OLD_FLAG" >&2
        exit 1
    fi
done
echo 'Sent message example-mail to mayor'
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(old) })
			if err := sendOperatorMail(context.Background(), bin, dir, "example-key", "subject", "body", true); err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(os.Getenv("MAIL_ARGS"))
			base := strings.Join([]string{"--city", dir, "mail", "send", "mayor", "-s", "subject", "-m", "body", ""}, "\x00")
			fallback := base
			if flag == "json" {
				fallback += "--dedup\x00example-key\x00--notify\x00"
			}
			if err != nil || string(calls) != base+"--dedup\x00example-key\x00--notify\x00--json\x00"+fallback ||
				!strings.Contains(logs.String(), "falling back to plain mail") ||
				!strings.Contains(logs.String(), `id="example-mail" notified=false key="example-key" plain=true`) {
				t.Fatalf("old gc fallback: %v %q %s", err, calls, &logs)
			}
		})
	}
}

// --- gp-xnc: poison-batch handling for the inbound coalescer ---------------
//
// Incident 2026-08-26 09:48Z: one inbound whose attachment gc rejected
// (422, deterministic) was restored and retried every window forever,
// and because restore re-queues ahead of newer messages the poison
// rode in every later batch — the whole channel was head-of-line
// blocked and the log carried one 422 line per 8s. These tests pin the
// contract that replaces that: a PERMANENT failure (HTTP 4xx other than
// 408/429) is never re-posted as-is — the rejection ladder
// (inbound_rejection_ladder_test.go, gp-sgu7) allows one retry WITHOUT
// the entry's attachments and then dead-letters; a TRANSIENT failure
// (network error, 5xx, 429) keeps the pre-existing retry-forever
// durability (on a backoff); later innocent messages are never dropped
// with the poison.

func TestPermanentDeliveryFailureClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"422 validation", &inboundPostError{Status: 422}, true},
		{"400 bad request", &inboundPostError{Status: 400}, true},
		{"413 payload too large", &inboundPostError{Status: 413}, true},
		{"415 unsupported media type", &inboundPostError{Status: 415}, true},
		{"401 unauthorized is operational, not payload", &inboundPostError{Status: 401}, false},
		{"403 forbidden is operational, not payload", &inboundPostError{Status: 403}, false},
		{"404 not found (wrong city / route mid-rollout) keeps retrying", &inboundPostError{Status: 404}, false},
		{"405 method not allowed keeps retrying", &inboundPostError{Status: 405}, false},
		{"408 request timeout is transient", &inboundPostError{Status: 408}, false},
		{"429 rate limited is transient", &inboundPostError{Status: 429}, false},
		{"500 is transient", &inboundPostError{Status: 500}, false},
		{"503 is transient", &inboundPostError{Status: 503}, false},
		{"network error is transient", errors.New("dial tcp 127.0.0.1:8080: connect: connection refused"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := permanentDeliveryFailure(tc.err); got != tc.want {
				t.Fatalf("permanentDeliveryFailure(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

// postInbound's error must carry the HTTP status so the coalescer can
// classify it, while its text stays byte-identical to the historical
// "<status line>: <body>" form operators grep for.
func TestPostInboundReturnsTypedStatusError(t *testing.T) {
	const body = `{"code":"validation-failed","errors":[{"message":"expected required property mime_type to be present"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	cfg := config{gcAPIBase: srv.URL, cityName: "citadel"}
	err := postInbound(cfg, externalInboundMessage{ProviderMessageID: "1.0"})
	if err == nil {
		t.Fatal("expected an error for a 422 response")
	}
	var pe *inboundPostError
	if !errors.As(err, &pe) {
		t.Fatalf("error %T is not *inboundPostError: %v", err, err)
	}
	if pe.Status != 422 {
		t.Fatalf("status = %d, want 422", pe.Status)
	}
	if !strings.Contains(pe.Body, "validation-failed") {
		t.Fatalf("body not carried: %q", pe.Body)
	}
	if want := "422 Unprocessable Entity: " + body; err.Error() != want {
		t.Fatalf("error text = %q, want %q", err.Error(), want)
	}
}

type deadLetterCall struct {
	channel string
	batch   []pendingChannelInbound
	cause   error
}

func permanent422() error {
	return &inboundPostError{Status: 422, StatusText: "422 Unprocessable Entity", Body: `{"code":"validation-failed"}`}
}

func TestCoalescerDeadLetterSparesLaterMessages(t *testing.T) {
	var mu sync.Mutex
	attempts := make(chan []pendingChannelInbound, 32)
	delivered := make(chan []pendingChannelInbound, 8)
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(20*time.Millisecond, nil)
	c.deliver = func(channel string, batch []pendingChannelInbound) error {
		mu.Lock()
		defer mu.Unlock()
		attempts <- batch
		for _, p := range batch {
			if p.inbound.ProviderMessageID == "1.0" {
				return permanent422()
			}
		}
		delivered <- batch
		return nil
	}
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	c.enqueue("C1", testPending("C1", "1.0", "poison"))
	// Let the poison fail once, then queue an innocent message behind it.
	select {
	case <-attempts:
	case <-time.After(2 * time.Second):
		t.Fatal("first attempt did not fire")
	}
	c.enqueue("C1", testPending("C1", "2.0", "innocent"))

	select {
	case call := <-dead:
		if len(call.batch) != 1 || call.batch[0].inbound.ProviderMessageID != "1.0" {
			t.Fatalf("only the poison must be dead-lettered, got %+v", call.batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poison was never dead-lettered")
	}
	select {
	case batch := <-delivered:
		if len(batch) != 1 || batch[0].inbound.ProviderMessageID != "2.0" {
			t.Fatalf("innocent message must deliver alone after the poison is removed, got %+v", batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("innocent message behind the poison was never delivered")
	}
	select {
	case call := <-dead:
		t.Fatalf("unexpected second dead-letter: %+v", call.batch)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestCoalescerTransientFailureRetriesBeyondPermanentCap(t *testing.T) {
	var mu sync.Mutex
	fails := maxCoalesceDeliveryAttempts + 1 // strictly more than the permanent cap
	calls := 0
	delivered := make(chan []pendingChannelInbound, 4)
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(15*time.Millisecond, nil)
	c.deliver = func(channel string, batch []pendingChannelInbound) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fails > 0 {
			fails--
			return errors.New("dial tcp 127.0.0.1:8080: connect: connection refused")
		}
		delivered <- batch
		return nil
	}
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	c.enqueue("C1", testPending("C1", "1.0", "x"))
	select {
	case batch := <-delivered:
		if len(batch) != 1 || batch[0].inbound.ProviderMessageID != "1.0" {
			t.Fatalf("unexpected batch %+v", batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transient failures must keep retrying until delivery succeeds")
	}
	select {
	case call := <-dead:
		t.Fatalf("transient failures must never dead-letter: %+v", call.batch)
	default:
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != maxCoalesceDeliveryAttempts+2 {
		t.Fatalf("deliver called %d times, want %d", calls, maxCoalesceDeliveryAttempts+2)
	}
}

// A nil hook (bare test configs) must still stop the storm.
func TestCoalescerPermanentFailureWithoutHookStopsRetrying(t *testing.T) {
	attempts := make(chan []pendingChannelInbound, 16)
	c := newInboundCoalescer(15*time.Millisecond, nil)
	c.deliver = func(channel string, batch []pendingChannelInbound) error {
		attempts <- batch
		return permanent422()
	}
	c.enqueue("C1", testPending("C1", "1.0", "x"))
	select {
	case <-attempts:
	case <-time.After(2 * time.Second):
		t.Fatal("the one attempt did not fire")
	}
	select {
	case <-attempts:
		t.Fatal("a 4xx with nothing to strip was re-posted as-is with no dead-letter hook")
	case <-time.After(100 * time.Millisecond):
	}
	if c.pendingContains("C1", "1.0") {
		t.Fatal("message must be dropped from pending once the ladder retires it")
	}
}

func TestWriteInboundDeadLetterAppendsJSONL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inbound-dead-letter")
	batch := []pendingChannelInbound{
		{inbound: testPending("C1", "1.0", "first").inbound, attempts: 3},
		{inbound: testPending("C1", "2.0", "second").inbound, attempts: 3},
	}
	path, err := writeInboundDeadLetter(dir, "C1", batch, permanent422())
	if err != nil {
		t.Fatalf("writeInboundDeadLetter: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("dead-letter file %s must live directly under %s", path, dir)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 JSONL records, got %d:\n%s", len(lines), raw)
	}
	for i, line := range lines {
		var rec inboundDeadLetterRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d not JSON: %v\n%s", i, err, line)
		}
		if rec.Channel != "C1" || rec.Attempts != 3 || rec.Inbound.ProviderMessageID != batch[i].inbound.ProviderMessageID {
			t.Fatalf("line %d fields wrong: %+v", i, rec)
		}
		if !strings.Contains(rec.Reason, "422") {
			t.Fatalf("line %d reason must carry the final error, got %q", i, rec.Reason)
		}
		if rec.DeadLetteredAt.IsZero() {
			t.Fatalf("line %d missing dead_lettered_at", i)
		}
	}
	// Second write appends rather than truncating.
	if _, err := writeInboundDeadLetter(dir, "C1", batch[:1], permanent422()); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if n := len(strings.Split(strings.TrimSpace(string(raw)), "\n")); n != 3 {
		t.Fatalf("want 3 records after append, got %d", n)
	}
	// Store discipline matches the inbound file store: 0o700 dir, 0o600 file.
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v (err %v), want 0o700", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v (err %v), want 0o600", info.Mode().Perm(), err)
	}
}

// The channel id is Slack-controlled: it must be sanitized into the
// file name so it cannot escape the dead-letter directory.
func TestWriteInboundDeadLetterSanitizesChannel(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dl")
	path, err := writeInboundDeadLetter(dir, "../../escape", []pendingChannelInbound{testPending("x", "1.0", "x")}, permanent422())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("hostile channel escaped the store: %s", path)
	}
}

// A rejected MULTI-message batch is isolated — each member re-delivered
// alone under the same flush — so only the member gc actually rejects
// accrues attempts. In the incident the text message buffered 5s after
// the voice memo shared its batch; it must deliver, not die with it.
func TestCoalescerRejectedBatchIsolatesPoisonAndDeliversInnocents(t *testing.T) {
	var mu sync.Mutex
	delivered := make(chan []pendingChannelInbound, 8)
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(30*time.Millisecond, nil)
	c.deliver = func(channel string, batch []pendingChannelInbound) error {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range batch {
			if p.inbound.ProviderMessageID == "1.0" {
				return permanent422()
			}
		}
		delivered <- batch
		return nil
	}
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	// Both land inside one window: the first flush is a batch of two.
	c.enqueue("C1", testPending("C1", "1.0", "voice memo (poison)"))
	c.enqueue("C1", testPending("C1", "2.0", "text that shared the window"))

	select {
	case batch := <-delivered:
		if len(batch) != 1 || batch[0].inbound.ProviderMessageID != "2.0" {
			t.Fatalf("innocent batch-mate must deliver alone, got %+v", batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("innocent batch-mate of the poison was never delivered")
	}
	select {
	case call := <-dead:
		if len(call.batch) != 1 || call.batch[0].inbound.ProviderMessageID != "1.0" {
			t.Fatalf("only the poison must be dead-lettered, got %+v", call.batch)
		}
		if call.batch[0].attempts != 1 {
			t.Fatalf("poison attempts = %d, want 1 (no attachments to strip: dead-lettered at the first refusal)", call.batch[0].attempts)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poison was never dead-lettered")
	}
	if c.pendingContains("C1", "1.0") || c.pendingContains("C1", "2.0") {
		t.Fatal("nothing should remain pending")
	}
}

func TestInboundDeadLetterDirConfig(t *testing.T) {
	env := baseSlackEnv()
	env["GC_CITY_PATH"] = "/city"
	lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
	cfg, err := loadConfigFromLookup(lookup)
	if err != nil {
		t.Fatalf("loadConfigFromLookup: %v", err)
	}
	if want := "/city/.gc/slack/inbound_dead_letter"; cfg.inboundDeadLetterDir != want {
		t.Fatalf("default inboundDeadLetterDir = %q, want %q", cfg.inboundDeadLetterDir, want)
	}
	env["SLACK_INBOUND_DEAD_LETTER_DIR"] = "/elsewhere/dl"
	if cfg, err = loadConfigFromLookup(lookup); err != nil {
		t.Fatalf("loadConfigFromLookup: %v", err)
	}
	if cfg.inboundDeadLetterDir != "/elsewhere/dl" {
		t.Fatalf("SLACK_INBOUND_DEAD_LETTER_DIR override ignored: %q", cfg.inboundDeadLetterDir)
	}
}

// --- codex round 1 (gp-xnc) -------------------------------------------------

// recordingDeliver returns a deliver hook that appends every batch's
// member ids (as one string per call) to an ordered log, and delegates
// the verdict to decide. Members are rendered "ts" or "ts(r)" for
// reactions.
func recordingDeliver(decide func(batch []pendingChannelInbound) error) (func(string, []pendingChannelInbound) error, func() []string) {
	var mu sync.Mutex
	var calls []string
	render := func(batch []pendingChannelInbound) string {
		parts := make([]string, 0, len(batch))
		for _, p := range batch {
			id := p.inbound.ProviderMessageID
			if p.reaction {
				id += "(r)"
			}
			parts = append(parts, id)
		}
		return strings.Join(parts, ",")
	}
	return func(channel string, batch []pendingChannelInbound) error {
			mu.Lock()
			calls = append(calls, render(batch))
			mu.Unlock()
			return decide(batch)
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), calls...)
		}
}

func waitForCalls(t *testing.T, calls func() []string, want []string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := calls()
		if len(got) >= len(want) {
			if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
				t.Fatalf("delivery sequence\n got %v\nwant %v", got, want)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery sequence never reached %v; got %v", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Finding 1: isolation must stop at the first TRANSIENT single — gc
// that hangs after rejecting a batch must not cost one client timeout
// per member under the channel flush mutex. The untested members and
// the reactions are restored together, uncharged, and the whole batch
// retries on the next window.
// On a fake clock, so that the window cannot end between two enqueues.
func TestCoalescerIsolationStopsAtFirstTransientError(t *testing.T) {
	synctest.Test(t, coalescerIsolationStopsAtFirstTransientError)
}

func coalescerIsolationStopsAtFirstTransientError(t *testing.T) {
	var mu sync.Mutex
	transientOnce := true
	deliver, calls := recordingDeliver(func(batch []pendingChannelInbound) error {
		if len(batch) > 1 {
			return permanent422()
		}
		mu.Lock()
		defer mu.Unlock()
		if batch[0].inbound.ProviderMessageID == "1.0" && transientOnce {
			transientOnce = false
			return errors.New("dial tcp: connection refused")
		}
		return nil
	})
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(20*time.Millisecond, nil)
	c.deliver = deliver
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	c.enqueue("C1", testPending("C1", "1.0", "a"))
	c.enqueue("C1", testPending("C1", "2.0", "b"))
	c.enqueue("C1", testPending("C1", "3.0", "c"))
	// Pass 1: batch rejected, first single hits a transient error → stop.
	// Pass 2 (gp-sgu7, codex r1 finding 3): the probes RESUME as singles —
	// the refused batch is never re-posted as-is.
	waitForCalls(t, calls, []string{"1.0,2.0,3.0", "1.0", "1.0", "2.0", "3.0"})
	synctest.Wait() // the last delivery is through
	if got := calls(); len(got) != 5 {
		t.Fatalf("unexpected extra deliveries: %v", got)
	}
	for _, call := range calls()[1:] {
		if strings.Contains(call, ",") {
			t.Fatalf("a refused batch was re-posted as a batch after the probe paused: %v", calls())
		}
	}
	select {
	case call := <-dead:
		t.Fatalf("nothing may be dead-lettered on transient evidence: %+v", call.batch)
	default:
	}
	for _, ts := range []string{"1.0", "2.0", "3.0"} {
		if c.pendingContains("C1", ts) {
			t.Fatalf("%s still pending after delivery", ts)
		}
	}
	// A delivered probe ends the transient run (codex r2 finding 4): the
	// next unrelated failure starts at the window, not at a stale count.
	c.mu.Lock()
	n, inBackoff := c.transientFailures["C1"], c.inBackoffLocked("C1")
	c.mu.Unlock()
	if n != 0 || inBackoff {
		t.Fatalf("backoff state must reset after the probes delivered: failures=%d inBackoff=%v", n, inBackoff)
	}
}

// Finding 2: reactions are charged ONLY when their own group was
// submitted and rejected. Here the reaction is the poison: the message
// single delivers, then the reaction group is posted behind it (never
// solo) and rejected — one charge, back to the side-buffer.
func TestCoalescerReactionsChargedOnlyWhenTheirGroupIsRejected(t *testing.T) {
	deliver, calls := recordingDeliver(func(batch []pendingChannelInbound) error {
		for _, p := range batch {
			if p.reaction && p.inbound.ProviderMessageID == "2.0" {
				return permanent422()
			}
		}
		return nil
	})
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(20*time.Millisecond, nil)
	c.deliver = deliver
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	c.admitReaction("C1", testPending("C1", "2.0", "reaction"), false)
	c.enqueue("C1", testPending("C1", "1.0", "msg"))
	waitForCalls(t, calls, []string{"1.0,2.0(r)", "1.0", "2.0(r)"})
	time.Sleep(60 * time.Millisecond) // a reaction alone arms no timer: nothing else may fire
	if got := calls(); len(got) != 3 {
		t.Fatalf("unexpected extra deliveries: %v", got)
	}
	// gp-sgu7: a rejected reaction has nothing to strip, so its one charge
	// retires it — never re-posted as-is, never left in the side lane.
	select {
	case call := <-dead:
		if len(call.batch) != 1 || !call.batch[0].reaction || call.batch[0].inbound.ProviderMessageID != "2.0" || call.batch[0].attempts != 1 {
			t.Fatalf("the rejected reaction alone must be dead-lettered with one charge, got %+v", call.batch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rejected reaction group was never dead-lettered")
	}
	c.mu.Lock()
	rs := append([]pendingChannelInbound(nil), c.reactions["C1"]...)
	c.mu.Unlock()
	if len(rs) != 0 {
		t.Fatalf("side-buffer must be empty after the dead-letter, got %+v", rs)
	}
}

// Finding 2 (other half): a rejection caused by the BATCH (e.g. its
// combined size), where every single and the reaction group then
// succeed, charges nothing.
func TestCoalescerBatchLevelRejectionChargesNothing(t *testing.T) {
	deliver, calls := recordingDeliver(func(batch []pendingChannelInbound) error {
		if len(batch) > 1 {
			return permanent422()
		}
		return nil
	})
	dead := make(chan deadLetterCall, 4)
	c := newInboundCoalescer(20*time.Millisecond, nil)
	c.deliver = deliver
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		dead <- deadLetterCall{channel, batch, cause}
		return true
	}
	c.admitReaction("C1", testPending("C1", "2.0", "reaction"), false)
	c.enqueue("C1", testPending("C1", "1.0", "msg"))
	waitForCalls(t, calls, []string{"1.0,2.0(r)", "1.0", "2.0(r)"})
	time.Sleep(60 * time.Millisecond)
	if got := calls(); len(got) != 3 {
		t.Fatalf("unexpected extra deliveries: %v", got)
	}
	c.mu.Lock()
	leftover := len(c.reactions["C1"]) + len(c.pending["C1"])
	c.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("everything delivered, yet %d entries remain buffered", leftover)
	}
	select {
	case call := <-dead:
		t.Fatalf("nothing was rejected alone, yet dead-lettered: %+v", call.batch)
	default:
	}
}

// A dead-letter write that does not confirm (disk full) keeps the entry
// — but OUT of the delivery path (gp-sgu7, codex r1 finding 1): the
// refused bytes are never POSTed again; only the WRITE retries, on a
// backoff, while later messages in the channel keep flowing.
func TestCoalescerDeadLetterWriteFailureParksEntryWithoutRepost(t *testing.T) {
	var mu sync.Mutex
	var hookAttempts []int
	deliver, calls := recordingDeliver(func(batch []pendingChannelInbound) error {
		if batch[0].inbound.ProviderMessageID == "1.0" {
			return permanent422()
		}
		return nil
	})
	c := newInboundCoalescer(15*time.Millisecond, nil)
	c.deliver = deliver
	c.deadLetter = func(channel string, batch []pendingChannelInbound, cause error) bool {
		mu.Lock()
		defer mu.Unlock()
		hookAttempts = append(hookAttempts, batch[0].attempts)
		return len(hookAttempts) > 2 // two writes "fail" (disk full), the third succeeds
	}
	c.enqueue("C1", testPending("C1", "1.0", "poison"))
	waitForCalls(t, calls, []string{"1.0"})
	waitFor(t, "entry parked", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.parkedDeadLetters["C1"]) == 1
	})
	if c.pendingContains("C1", "1.0") {
		t.Fatal("a parked entry must not sit in the pending buffer")
	}
	// A later message flows while the write is still failing.
	c.enqueue("C1", testPending("C1", "2.0", "later"))
	waitForCalls(t, calls, []string{"1.0", "2.0"})
	waitFor(t, "dead-letter write retried to success", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(hookAttempts) == 3
	})
	time.Sleep(60 * time.Millisecond)
	if got := calls(); len(got) != 2 {
		t.Fatalf("the refused entry must never be re-posted (want exactly 2 deliveries), got %v", got)
	}
	mu.Lock()
	got := append([]int(nil), hookAttempts...)
	mu.Unlock()
	// The record counts the refusals the entry actually took: ONE — the
	// write retries are not deliveries.
	for i, a := range got {
		if a != 1 {
			t.Fatalf("hook call %d saw attempts=%d, want 1", i+1, a)
		}
	}
	c.mu.Lock()
	parked, timers := len(c.parkedDeadLetters["C1"]), len(c.deadLetterTimers)
	c.mu.Unlock()
	if parked != 0 || timers != 0 {
		t.Fatalf("entry must retire once the write is confirmed: parked=%d timers=%d", parked, timers)
	}
}

// The shutdown drain gives a parked entry one last write and spools it
// when that fails too — the process may not exit holding it in memory.
func TestFlushAllSpoolsParkedDeadLettersWhenTheWriteKeepsFailing(t *testing.T) {
	var mu sync.Mutex
	var spilled []string
	deliver, calls := recordingDeliver(func(batch []pendingChannelInbound) error { return permanent422() })
	c := newInboundCoalescer(time.Hour, nil)
	c.deliver = deliver
	c.deadLetter = func(string, []pendingChannelInbound, error) bool { return false }
	c.spill = func(channel string, batch []pendingChannelInbound) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range batch {
			spilled = append(spilled, channel+":"+p.inbound.ProviderMessageID)
		}
		return true
	}
	c.enqueue("C1", testPending("C1", "1.0", "poison"))
	c.flushAll() // the drain refuses it, the write fails, it parks — then the backstop spools it
	waitForCalls(t, calls, []string{"1.0"})
	mu.Lock()
	got := append([]string(nil), spilled...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "C1:1.0" {
		t.Fatalf("parked entry must be spooled at shutdown, spilled=%v", got)
	}
	if n := len(calls()); n != 1 {
		t.Fatalf("the refused entry must not be re-posted by the drain: %v", calls())
	}
	c.mu.Lock()
	parked := len(c.parkedDeadLetters)
	c.mu.Unlock()
	if parked != 0 {
		t.Fatalf("parked map must be empty after the shutdown flush, got %d channel(s)", parked)
	}
}

// Finding 6: the stored reason is bounded INCLUDING the marker and never
// splits a multi-byte rune.
func TestWriteInboundDeadLetterTruncatesReasonOnRuneBoundary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dl")
	long := strings.Repeat("é", maxDeadLetterReasonBytes) // 2 bytes each: far over the bound
	path, err := writeInboundDeadLetter(dir, "C1", []pendingChannelInbound{testPending("C1", "1.0", "x")}, errors.New(long))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var rec inboundDeadLetterRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Reason) > maxDeadLetterReasonBytes {
		t.Fatalf("reason is %d bytes, bound is %d", len(rec.Reason), maxDeadLetterReasonBytes)
	}
	if !utf8.ValidString(rec.Reason) {
		t.Fatal("truncation split a rune")
	}
	if !strings.HasSuffix(rec.Reason, "(truncated)") {
		t.Fatalf("truncation marker missing: %q", rec.Reason[len(rec.Reason)-20:])
	}
}

// Finding 5: a pre-planted symlink at <dir>/<channel>.jsonl must not
// redirect the append elsewhere.
func TestWriteInboundDeadLetterRefusesSymlinkTarget(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "victim.jsonl")
	if err := os.WriteFile(elsewhere, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "C1.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeInboundDeadLetter(dir, "C1", []pendingChannelInbound{testPending("C1", "1.0", "x")}, permanent422()); err == nil {
		t.Fatal("append through a symlinked dead-letter file must be refused")
	}
	if raw, _ := os.ReadFile(elsewhere); len(raw) != 0 {
		t.Fatalf("symlink target was written: %q", raw)
	}
}

// codex r2 finding 1: a pre-planted FIFO at <dir>/<channel>.jsonl must
// not block the open (and with it the channel flush mutex) waiting for
// a reader that never comes — it is refused promptly like any other
// non-regular file.
func TestWriteInboundDeadLetterRefusesFIFOWithoutBlocking(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "C1.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := writeInboundDeadLetter(dir, "C1", []pendingChannelInbound{testPending("C1", "1.0", "x")}, permanent422())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("append into a FIFO must be refused")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("open blocked on the FIFO — the channel flush mutex would hang")
	}
}

// codex r3 nit: a FIFO WITH a reader opens successfully (no ENXIO) and
// must then be rejected by the regular-file check on the open
// descriptor, promptly.
func TestWriteInboundDeadLetterRefusesFIFOWithReader(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "C1.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	rfd, err := syscall.Open(fifo, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(rfd)
	done := make(chan error, 1)
	go func() {
		_, err := writeInboundDeadLetter(dir, "C1", []pendingChannelInbound{testPending("C1", "1.0", "x")}, permanent422())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("FIFO with a reader must be refused as non-regular, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("writer blocked on a FIFO that has a reader")
	}
	// Nothing may have been written into the FIFO.
	buf := make([]byte, 16)
	if n, err := syscall.Read(rfd, buf); err == nil && n > 0 {
		t.Fatalf("bytes were written into the FIFO: %q", buf[:n])
	}
}

// A dead-letter directory whose parent chain is missing is created and
// every created level is synced (codex r3 finding 1 path).
func TestWriteInboundDeadLetterCreatesMissingChain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b", "dl")
	path, err := writeInboundDeadLetter(dir, "C1", []pendingChannelInbound{testPending("C1", "1.0", "x")}, permanent422())
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("record file missing after chain creation: %v", err)
	}
	for _, d := range []string{dir, filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("chain level %s missing: %v", d, err)
		}
	}
}
