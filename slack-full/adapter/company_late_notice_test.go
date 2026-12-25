package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// noticeSpy records the mails about late lines; fail makes the n-th one fail.
type noticeSpy struct {
	mu   sync.Mutex
	sent []lateNotice
	fail func(n int) bool
}

func (s *noticeSpy) send(_ context.Context, n lateNotice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, n)
	if s.fail != nil && s.fail(len(s.sent)) {
		return errors.New("no mail")
	}
	return nil
}

func (s *noticeSpy) all() []lateNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]lateNotice(nil), s.sent...)
}

// watchNotices records what a gateway mails and which signs it sets.
func (h *personRetryHarness) watchNotices(spy *noticeSpy, acks *ackSpy) {
	h.gw.sendLateNotice = spy.send
	h.gw.cfg.companyLateLineReaders = map[string]string{"ollie-main": "second-reader", "*": "mayor"}
	h.gw.slackToken = "test-token"
	h.gw.reactHook = acks.react
}

func signs(acks *ackSpy) (out []string) {
	calls, _ := acks.snapshot()
	for _, c := range calls {
		if c.name == ackEmojiWarning {
			out = append(out, c.method)
		}
	}
	return out
}

// Ten minutes after it came in, a line that has not landed is told about once:
// to its session without a wake, and to a second reader with one. The line
// carries a warning sign until it lands.
func TestLateLineIsToldAboutOnce(t *testing.T) {
	var mu sync.Mutex
	refusing := true
	gc, srv := newPasteGC(t, func(int, string, string) string {
		mu.Lock()
		defer mu.Unlock()
		if refusing {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	origin := h.say(t, "please stop the rollout")
	for i := 0; i < 9; i++ {
		h.sweepAfter(time.Minute)
	}
	if n := len(spy.all()); n != 0 {
		t.Fatalf("%d mail(s) before ten minutes, want none", n)
	}
	for i := 0; i < 3; i++ {
		h.sweepAfter(time.Minute)
	}
	sent := spy.all()
	if len(sent) != 2 || sent[1].To != "ollie-main" || sent[1].Wake || sent[0].To != "second-reader" || !sent[0].Wake {
		t.Fatalf("mails = %+v, want one without a wake to the session and one with a wake to its reader", sent)
	}
	for _, want := range []string{"ollie-main", origin.ChannelID, origin.TS, "minutes ago", "goes on posting it until it lands"} {
		if !strings.Contains(sent[1].Body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, sent[1].Body)
		}
	}
	if strings.Contains(sent[0].Body, "stop the rollout") {
		t.Error("the mail repeats the line's text")
	}
	if stands, may := h.lineMatchOf(t, origin).in("\n" + sent[0].Body + "\n"); stands || may {
		t.Error("the mail in the session's prompt reads as the line itself")
	}

	// A restart does not tell again.
	h.reopen(t, srv.URL, 4)
	h.gw.now = h.now
	h.watchNotices(spy, acks)
	if err := h.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	h.openBarrier()
	h.wait()
	for i := 0; i < 2; i++ {
		h.sweepAfter(time.Minute)
	}
	if n := len(spy.all()); n != 2 {
		t.Fatalf("%d mails after a restart, want still 2", n)
	}
	if got := signs(acks); !reflect.DeepEqual(got, []string{"reactions.add"}) {
		t.Fatalf("warning signs = %v, want it set once", got)
	}

	mu.Lock()
	refusing = false
	mu.Unlock()
	h.sweepAfter(30 * time.Second)
	if got := h.status(t, origin); got != ingressStatusDelivered {
		t.Fatalf("receipt = %q, want delivered", got)
	}
	if got := signs(acks); !reflect.DeepEqual(got, []string{"reactions.add", "reactions.remove"}) {
		t.Fatalf("warning signs = %v, want it taken off when the line landed", got)
	}
}

// A line that ends without landing is told about once, and the mail says what
// is known.
func TestEndedLineIsToldAboutOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse string
		arm    func(gc *pasteGC)
		want   string
	}{
		"may stand in the input line": {refusedForGood, nil, "may stand in the session's input line"},
		"nobody knows": {"timeout|", func(gc *pasteGC) { gc.transcript = "unreadable" },
			"Nobody can say"},
	} {
		t.Run(name, func(t *testing.T) {
			gc, srv := newPasteGC(t, func(int, string, string) string { return tc.refuse })
			if tc.arm != nil {
				tc.arm(gc)
			}
			h := newPersonRetryHarness(t, srv.URL, gc)
			spy, acks := &noticeSpy{}, &ackSpy{}
			h.watchNotices(spy, acks)
			origin := h.say(t, "order twelve more")
			for i := 0; i < 13; i++ {
				h.sweepAfter(time.Minute)
			}
			if got := h.status(t, origin); got != ingressStatusFailed {
				t.Fatalf("receipt = %q, want failed", got)
			}
			sent := spy.all()
			if len(sent) != 2 {
				t.Fatalf("%d mails, want one to the session and one to its reader", len(sent))
			}
			if !strings.Contains(sent[1].Body, tc.want) && !strings.Contains(sent[1].Body, "Nobody can say whether it landed") {
				t.Fatalf("the mail does not say %q:\n%s", tc.want, sent[1].Body)
			}
			if got := signs(acks); !reflect.DeepEqual(got, []string{"reactions.add"}) {
				t.Fatalf("warning signs = %v, want one that stays", got)
			}
		})
	}
}

// Lines that wait behind a late one share its mail. Each carries its own sign.
func TestLinesBehindALateOneShareItsMail(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "line one")
	h.advance(time.Second)
	h.say(t, "line two")
	h.advance(time.Second)
	h.say(t, "line three")
	for i := 0; i < 12; i++ {
		h.sweepAfter(time.Minute)
	}
	sent := spy.all()
	if len(sent) != 2 || !strings.Contains(sent[1].Body, "Newer lines that wait behind it: 2.") {
		t.Fatalf("%d mails, want the two of the oldest line, which count the lines behind it", len(sent))
	}
	if got := signs(acks); len(got) != 3 {
		t.Fatalf("warning signs = %v, want one on each line", got)
	}
}

// So is the mail about a line that ended: nothing works on that receipt any
// more, so the sweep sends it.
func TestEndedLineMailIsRepeatedUntilItIsSent(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedForGood })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{fail: func(n int) bool { return n <= 4 }}, &ackSpy{}
	h.watchNotices(spy, acks)
	origin := h.say(t, "order twelve more")
	for i := 0; i < 18; i++ {
		h.sweepAfter(time.Minute)
	}
	if got := h.status(t, origin); got != ingressStatusFailed {
		t.Fatalf("receipt = %q, want failed", got)
	}
	if sent := spy.all(); len(sent) != 6 || !strings.Contains(sent[5].Body, "gc slack company-redrive --receipt ") {
		t.Fatalf("%d mails tried, want 6: four that failed, then the reader's and the session's", len(sent))
	}
}

// A line told about while it was tried is told about once more when it ends
// without landing.
func TestLateLineThatEndsIsToldAboutAgain(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n <= 12 {
			return refusedHooksRunning
		}
		return refusedForGood
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "order twelve more")
	for i := 0; i < 24; i++ {
		h.sweepAfter(time.Minute)
	}
	sent := spy.all()
	if len(sent) != 4 || !strings.Contains(sent[1].Body, "goes on posting it") || !strings.Contains(sent[3].Body, "not posted again") || sent[1].Key == sent[3].Key {
		t.Fatalf("%d mails, want two while it is tried and two at its end, under another key", len(sent))
	}
}

// The mail about an older line speaks for a newer one only while that waits
// behind it.
func TestLineLeftAloneByTheOlderOneGetsItsOwnMail(t *testing.T) {
	var mu sync.Mutex
	olderLands := false
	gc, srv := newPasteGC(t, func(_ int, _, body string) string {
		mu.Lock()
		defer mu.Unlock()
		if olderLands && strings.Contains(body, "line one") {
			return ""
		}
		return refusedHooksRunning
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "line one")
	h.advance(2 * time.Minute)
	newer := h.say(t, "line two")
	for i := 0; i < 10; i++ {
		h.sweepAfter(time.Minute)
	}
	if sent := spy.all(); len(sent) != 2 || !strings.Contains(sent[0].Body, "wait behind it: 1.") {
		t.Fatalf("%d mails, want the two about line one, which count line two", len(sent))
	}
	mu.Lock()
	olderLands = true
	mu.Unlock()
	for i := 0; i < 6; i++ {
		h.sweepAfter(time.Minute)
	}
	if sent := spy.all(); len(sent) != 4 || !strings.Contains(sent[2].Body, newer.TS) {
		t.Fatalf("%d mails, want two more about line two, which is refused by itself now", len(sent))
	}
}

func TestNoticeOfALineTheNextStartTriesAgain(t *testing.T) {
	f := lateLineFacts{sessions: []string{"one"}, ts: "100.1", stopped: true, untilRestart: true}
	if body := f.body(time.Now()); !strings.Contains(body, "not posted again before the adapter's next start") {
		t.Errorf("the mail does not say that the next start tries again:\n%s", body)
	}
}

// A mail that failed is sent again; one that went out is not.
func TestLateLineMailIsRepeatedUntilItIsSent(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return refusedHooksRunning })
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{fail: func(n int) bool { return n <= 4 }}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "are you there?")
	for i := 0; i < 15; i++ {
		h.sweepAfter(time.Minute)
	}
	sent := spy.all()
	if len(sent) != 6 { // four that failed, then the reader's and the session's
		t.Fatalf("%d mails tried, want 6", len(sent))
	}
	for _, n := range sent {
		if n.Key != sent[0].Key {
			t.Fatalf("a repeated mail has another key, so gc cannot tell that it is the same: %q and %q", n.Key, sent[0].Key)
		}
	}
}

// A line that lands in time, or one of a company bot, is not told about.
func TestNoMailForALineInTimeOrOfABot(t *testing.T) {
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if n <= 3 {
			return refusedHooksRunning
		}
		return ""
	})
	h := newPersonRetryHarness(t, srv.URL, gc)
	spy, acks := &noticeSpy{}, &ackSpy{}
	h.watchNotices(spy, acks)
	h.say(t, "are you there?")
	for i := 0; i < 15; i++ {
		h.sweepAfter(time.Minute)
	}
	r := &IngressReceipt{ID: "in-x", ReceivedAt: h.now().Add(-time.Hour), Targets: map[string]TargetDelivery{
		"a": {Session: "ollie-main", Kind: wakeKindPeerInput, Status: companyTargetFailed},
		"b": {Session: "", Kind: wakeKindTargeted, Status: companyTargetFailed},                              // an agent without a session
		"c": {Session: "ollie-main", Kind: wakeKindPeerInput, Status: companyTargetPending, BehindCut: true}, // told about when it ends
	}}
	if due, late := lateTargets(r, h.now()); len(due) != 0 || late {
		t.Errorf("due = %+v, late = %t, want nobody told and no sign", due, late)
	}
	if sent := spy.all(); len(sent) != 0 || len(signs(acks)) != 0 {
		t.Fatalf("mails = %+v, signs = %v, want none", sent, signs(acks))
	}
}

func TestLateLineReader(t *testing.T) {
	readers, err := parseLateLineReaders(" one=two , two=one ")
	if err != nil {
		t.Fatal(err)
	}
	for session, want := range map[string][]string{
		"one": {"two!", "one"}, "two": {"one!", "two"}, "other": {"mayor!", "other"},
		"mayor": {"mayor"}, // no second reader is named for it, and its own pane is not woken
	} {
		spy := &noticeSpy{}
		g := &companyGateway{cfg: config{companyLateLineReaders: readers}, sendLateNotice: spy.send}
		if !g.mailLateLine(g.lateTarget(&IngressReceipt{ID: "in-x"}, TargetDelivery{Session: session, Status: companyTargetFailed}), time.Now()) {
			t.Errorf("%s: not told", session)
		}
		var got []string
		for _, n := range spy.all() {
			to := n.To
			if n.Wake {
				to += "!"
			}
			got = append(got, to)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: mails to %v, want %v (! wakes)", session, got, want)
		}
	}
	// A session of another city is another one, also under its reader's name.
	spy := &noticeSpy{}
	g := &companyGateway{cfg: config{cityName: "here", companyLateLineReaders: readers}, sendLateNotice: spy.send}
	if !g.mailLateLine(g.lateTarget(&IngressReceipt{ID: "in-x"}, TargetDelivery{Session: "mayor", City: "far", Status: companyTargetFailed}), time.Now()) ||
		len(spy.all()) != 1 || !spy.all()[0].Wake {
		t.Errorf("a line for another city's session: mails %+v, want one to the reader here", spy.all())
	}
	for _, bad := range []string{"one", "one=", "=two", "one=--all", "one=a b"} {
		if _, err := parseLateLineReaders(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The mail to the session asks for no wake; the one to the reader does.
func TestLateNoticeMailCommand(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gc")
	const script = "#!/bin/sh\nprintf '%s ' \"$@\" >> \"$MAIL_ARGS\"\necho >> \"$MAIL_ARGS\"\necho '{\"id\":\"example-mail\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", bin)
	t.Setenv("MAIL_ARGS", filepath.Join(dir, "calls"))
	send := lateNoticeMailer(config{cityPath: dir})
	for _, n := range []lateNotice{{To: "one", Key: "k", Subject: "s", Body: "b"}, {To: "two", Wake: true, Key: "k", Subject: "s", Body: "b"}} {
		if err := send(context.Background(), n); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(filepath.Join(dir, "calls"))
	want := "--city " + dir + " mail send one --dedup k -s s -m b \n--city " + dir + " mail send two -s s -m b --dedup k --notify --json \n"
	if string(got) != want {
		t.Fatalf("gc was called with\n%s\nwant\n%s", got, want)
	}
}

// The reply in the thread does not call a line lost that may have landed.
func TestFailureReplyForAnUnknownEnd(t *testing.T) {
	failed := func(detail string) TargetDelivery {
		return TargetDelivery{Status: companyTargetFailed, Detail: detail}
	}
	for name, tc := range map[string]struct {
		targets map[string]TargetDelivery
		want    bool
	}{
		"unknown":            {map[string]TargetDelivery{"a": failed("unknown: x"), "b": {Status: companyTargetDelivered}}, true},
		"failed":             {map[string]TargetDelivery{"a": failed("400: x")}, false},
		"unknown and failed": {map[string]TargetDelivery{"a": failed("unknown: x"), "b": failed("400: x")}, false},
	} {
		if got := endedUnknown(&IngressReceipt{Targets: tc.targets}); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// The harness ends a test only when the notices it started are on record: they run
// beside the delivery, and write into the test's folder.
func TestHarnessWaitsForTheNotices(t *testing.T) {
	var told atomic.Bool
	t.Run("a line ends, and the mail about it is slow", func(t *testing.T) {
		gc, srv := newPasteGC(t, func(int, string, string) string { return "session is closed: gc-1" })
		h := newPersonRetryHarness(t, srv.URL, gc)
		over := make(chan struct{})
		defer close(over)
		h.gw.sendLateNotice = func(context.Context, lateNotice) error {
			<-over // the mail is still under way when the test's last line is done
			time.Sleep(100 * time.Millisecond)
			told.Store(true)
			return nil
		}
		origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: slackTSFromTime(h.now())}
		if _, handled := h.admitViaHandler(t, humanMessage(origin.TS, "order twelve more"), 0); !handled {
			t.Fatal("the line was not admitted")
		}
		waitFor(t, "the line's end", func() bool { return h.status(t, origin) == ingressStatusFailed })
	})
	if !told.Load() {
		t.Error("the test was over while the notice was still under way")
	}
}
