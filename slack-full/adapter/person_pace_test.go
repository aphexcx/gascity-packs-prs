package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var errGCDown = errors.New("dial tcp: connection refused")

// When gc cannot take a channel's lines, the pause between tries grows to five
// minutes. A line of a person does not wait for that (gp-57rt3, gp-1xi0): it is
// tried again within half a minute, also when it joins a channel that already
// waits. A bot's line keeps the long pause.
func TestAPersonsBufferedLineIsTriedAgainWithinHalfAMinute(t *testing.T) {
	person := testPending("C1", "100.000001", "a person's line")
	bot := testPending("C1", "100.000002", "a bot's line")
	bot.inbound.Actor.IsBot = true
	reaction := testPending("C1", "100.000003", "a reaction")
	reaction.reaction = true
	for _, tc := range []struct {
		name           string
		failed, joined []pendingChannelInbound
		soon           bool
	}{
		{name: "a person's line", failed: []pendingChannelInbound{person}, soon: true},
		{name: "a person's line among a bot's", failed: []pendingChannelInbound{bot, person}, soon: true},
		{name: "a person's line that joins", failed: []pendingChannelInbound{bot}, joined: []pendingChannelInbound{person}, soon: true},
		{name: "a bot's line", failed: []pendingChannelInbound{bot}},
		{name: "a bot's line and a reaction", failed: []pendingChannelInbound{bot, reaction}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newInboundCoalescer(8*time.Second, nil)
			c.deliver = func(string, []pendingChannelInbound) error { return errGCDown }
			c.transientFailures["C1"] = 9 // the pause is at its limit
			c.noteTransientFailure("C1", errGCDown, "test failure", tc.failed)
			c.restore("C1", tc.failed)
			for _, p := range tc.joined {
				c.enqueue("C1", p)
			}
			c.mu.Lock()
			wait := time.Until(c.due["C1"])
			c.disarmLocked("C1")
			c.mu.Unlock()
			if tc.soon && (wait > 30*time.Second || wait < 20*time.Second) {
				t.Errorf("the next try is in %s, want half a minute", wait)
			}
			if !tc.soon && wait < 4*time.Minute {
				t.Errorf("the next try is in %s, want five minutes", wait)
			}
		})
	}
}

// A held line of a person is tried again at the same pace when gc did not take
// it. An answer of gc keeps the slow steps: after an unclear receipt each post
// could leave another fragment, and more posts do not change "no route". An
// alias copy keeps them too, because gc does not know a repeated one. A bot's
// line goes at a person's pace while a person's line waits behind it.
func TestAPersonsHeldLineIsTriedAgainWithinHalfAMinute(t *testing.T) {
	noRoute := deliveryReceipt{present: true, id: "nobody", status: "no_route", postStatus: 200}
	for _, tc := range []struct {
		name    string
		bot     bool
		behind  bool // a person's line waits behind this one
		alias   bool
		receipt deliveryReceipt
		err     error
		soon    bool
	}{
		{name: "gc does not answer", err: errGCDown, soon: true},
		{name: "gc reaches nobody", receipt: noRoute},
		{name: "an unclear receipt", receipt: recoveryReceipt("unclear", "s1", false)},
		{name: "a bot's line", bot: true, err: errGCDown},
		{name: "a bot's line ahead of a person's", bot: true, behind: true, err: errGCDown, soon: true},
		{name: "an alias copy", alias: true, err: errGCDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, now := round2Recovery(t)
			start := *now
			var tries []time.Duration
			r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
				tries = append(tries, now.Sub(start))
				return tc.receipt, tc.err
			}
			p := testPending("D1", "100.000001", "a line")
			p.inbound.Actor.IsBot = tc.bot
			err := r.hold(p, deliveryReceipt{}, true)
			if tc.alias {
				delete(r.state.Entries, recoveryKey(p.inbound))
				err = r.holdAlias(p.inbound, "s1", "", "a line", deliveryReceipt{})
			}
			if tc.behind {
				err = r.hold(testPending("D1", "100.000002", "a person's line"), deliveryReceipt{}, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			for now.Sub(start) < 25*time.Minute {
				*now = now.Add(time.Second)
				r.tick(false)
			}
			longest, last := time.Duration(0), time.Duration(0)
			for _, at := range append(tries, now.Sub(start)) {
				longest, last = max(longest, at-last), at
			}
			if tc.soon && longest > 30*time.Second {
				t.Errorf("%s between two tries, want 30s at most; tries at %v", longest, tries)
			}
			if !tc.soon && longest < 5*time.Minute {
				t.Errorf("%s between two tries, want the slow steps; tries at %v", longest, tries)
			}
		})
	}
}

// The operator hears once for each run of failures that gc does not take a
// channel's lines: at the second failure, with the channel and the count
// (gp-1xi0). A mail that failed is tried again, but not at every failure.
func TestASecondFailedHandOffIsMailedOnce(t *testing.T) {
	type mail struct {
		channel, oldest string
		held            int
	}
	mails := make(chan mail, 20)
	var refuse atomic.Bool
	c := newInboundCoalescer(time.Hour, nil)
	c.stalled = func(channel string, held int, oldest string) error {
		mails <- mail{channel, oldest, held}
		if refuse.Load() {
			return errGCDown
		}
		return nil
	}
	reaction := testPending("C1", "100.000003", "a reaction")
	reaction.reaction = true
	var lines []pendingChannelInbound
	wait := func() {
		lines = []pendingChannelInbound{testPending("C1", "100.000002", "the second"), testPending("C1", "100.000001", "the first"), reaction}
	}
	wait()
	fail := func() {
		c.mu.Lock()
		delete(c.pending, "C1")
		delete(c.reactions, "C1")
		c.mu.Unlock()
		c.noteTransientFailure("C1", errGCDown, "test failure", lines)
		c.restore("C1", lines)
	}
	mailEnded := func() bool {
		run := stallOf(lines)
		c.mu.Lock()
		defer c.mu.Unlock()
		return run.toldOperator() || !run.mailed
	}
	sent := func(failures int) (out []mail) {
		for i := 0; i < failures; i++ {
			fail()
			select {
			case m := <-mails:
				out = append(out, m)
				waitFor(t, "the end of the mail", mailEnded)
			case <-time.After(50 * time.Millisecond):
			}
		}
		return out
	}
	if got := sent(1); len(got) != 0 {
		t.Fatalf("mails after one failure = %+v, want none", got)
	}
	if got := sent(8); len(got) != 1 || got[0] != (mail{"C1", "100.000001", 2}) {
		t.Fatalf("mails after nine failures = %+v, want one with two lines, the first the oldest", got)
	}
	c.deliveredOK("C1")
	wait() // other lines, in another outage
	refuse.Store(true)
	if got := sent(9); len(got) != 3 {
		t.Fatalf("tries of a mail that fails, in nine failures = %d, want 3: at the 2nd, 4th and 8th", len(got))
	}
}

// Each outage is told, at its own second failure. The line of the outage before
// can have left the buffer in any way: a run of failures ends with its lines, or
// with an answer of gc. A reaction that waited beside them goes on waiting.
func TestEachOutageOfAChannelIsMailed(t *testing.T) {
	take := func(c *inboundCoalescer) []pendingChannelInbound {
		c.mu.Lock()
		defer c.mu.Unlock()
		batch := c.pending["C1"]
		delete(c.pending, "C1")
		return batch
	}
	refused := func(c *inboundCoalescer) { c.failed("C1", take(c), permanent422()) }
	first, second := testPending("C1", "100.000001", "a line"), testPending("C1", "200.000001", "another line")
	for name, tc := range map[string]struct {
		line   pendingChannelInbound
		leave  func(c *inboundCoalescer)
		oldest string // of the lines that wait in the second outage
	}{
		"gc delivers it": {first, func(c *inboundCoalescer) { take(c); c.deliveredOK("C1") }, "200.000001"},
		"gc takes it and does not land it": {first, func(c *inboundCoalescer) {
			c.failed("C1", take(c), &unvouchedDeliveryError{receipt: recoveryReceipt("r1", "s1", false)})
		}, "200.000001"},
		"gc refuses it": {first, refused, "200.000001"},
		"gc refuses its file, the text is tried again": {testPendingWithAttachment("C1", "100.000001", "a line", "/tmp/a.m4a"), refused, "100.000001"},
		"its copy with a mention carries it": {first, func(c *inboundCoalescer) {
			if withheld := c.flushAheadOf("C1", "100.000001"); len(withheld) != 1 {
				t.Errorf("withheld = %d lines, want 1", len(withheld))
			}
		}, "200.000001"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newInboundCoalescer(time.Hour, nil)
			c.recovery, _ = round2Recovery(t)
			c.recovery.coalescer = c
			c.deadLetter = func(string, []pendingChannelInbound, error) bool { return true }
			mails := make(chan string, 20)
			c.stalled = func(_ string, _ int, oldest string) error { mails <- oldest; return nil }
			reaction := testPending("C1", "100.000002", "a reaction")
			reaction.reaction = true
			c.restore("C1", []pendingChannelInbound{reaction})
			outage := func(line pendingChannelInbound, failures int) (told []string) {
				c.enqueue("C1", line)
				for i := 0; i < failures; i++ {
					batch := take(c)
					c.mu.Lock()
					batch = append(batch, c.reactions["C1"]...)
					delete(c.reactions, "C1")
					c.mu.Unlock()
					c.failed("C1", batch, errGCDown)
					select {
					case oldest := <-mails:
						told = append(told, oldest)
					case <-time.After(50 * time.Millisecond):
					}
				}
				return told
			}
			if told := outage(tc.line, 3); len(told) != 1 || told[0] != "100.000001" {
				t.Fatalf("mails in the first outage = %q, want one", told)
			}
			tc.leave(c)
			if told := outage(second, 2); len(told) != 1 || told[0] != tc.oldest {
				t.Fatalf("mails in the second outage = %q, want one, at its second failure, with %s", told, tc.oldest)
			}
		})
	}
}

// The mail names the channel, the count and the pace, and nobody's words. A
// line that was told this way gets no second hold notice when gc takes it but
// does not land it.
func TestTheStallMailAndTheHoldNoticeAreOne(t *testing.T) {
	cfg := recoveryTestConfig(t, "http://unused.invalid")
	args := filepath.Join(t.TempDir(), "args")
	bin := filepath.Join(t.TempDir(), "gc")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> "+args+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GC_BIN", bin)
	if err := stallMailer(cfg)("C1", 2, "100.000001"); err != nil {
		t.Fatal(err)
	}
	got := readFileString(t, args)
	for _, want := range []string{"mail\nsend\nmayor\n", "slack-stall:C1:100.000001", "channel=C1 lines_held=2", "30s at most"} {
		if !strings.Contains(got, want) {
			t.Errorf("the mail %q lacks %q", got, want)
		}
	}
	told := &stallRun{}
	told.told.Store(true)
	for name, tc := range map[string]struct {
		runs    []*stallRun // of the lines that gc holds
		notices int
	}{
		"a line that was told":           {[]*stallRun{told}, 0},
		"a line whose mail did not go":   {[]*stallRun{{mailed: true}}, 1},
		"a line that never stalled":      {[]*stallRun{nil}, 1},
		"one that was told, one was not": {[]*stallRun{told, nil}, 1},
	} {
		r, now := round2Recovery(t)
		r.coalescer = newInboundCoalescer(time.Hour, nil)
		var phases []string
		r.recordNotice = func(_ string, report holdNoticeReport) error {
			phases = append(phases, report.Phase)
			return nil
		}
		for i, run := range tc.runs {
			p := testPending("C1", fmt.Sprintf("100.00000%d", i+1), "a line")
			p.stall = run
			r.coalescer.failed("C1", []pendingChannelInbound{p}, errGCDown) // as in the buffer: the line keeps its run
			if err := r.hold(p, recoveryReceipt("original", "s1", false), false); err != nil {
				t.Fatal(err)
			}
		}
		*now = now.Add(2 * time.Minute)
		r.updateNotices()
		if len(phases) != tc.notices {
			t.Errorf("%s: hold notices = %q, want %d", name, phases, tc.notices)
		}
	}
}

// A line that was told stays told when another road takes it to the hold loop: its
// copy with a mention, whose post failed too, or the copy for the one session of a
// room that missed it.
func TestAToldLineStaysToldOnItsWayToTheHoldLoop(t *testing.T) {
	told := &stallRun{}
	told.told.Store(true)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gc is down", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	cfg := recoveryTestConfig(t, down.URL)
	if err := installInboundRecovery(&cfg); err != nil {
		t.Fatal(err)
	}
	r, c := cfg.inboundRecovery, cfg.coalescer
	ts := slackTSFromTime(time.Now())
	line := testPending("C1", ts, "a line")
	line.stall = told
	c.restore("C1", []pendingChannelInbound{line})
	enterBackoff(c, "C1", 3)
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, botMentionEnvelope(t, "app_mention", "Ev1", "C1", ts, "", "<@UBOT> a line", true), func() {})
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.state.Entries["C1|"+ts]; !ok || e.stall != told {
		t.Errorf("held = %t: the line forgot its run on the way of its mention copy", ok)
	}
	r.holdRoomMembersLocked(inboundRecoveryEntry{Inbound: testPending("C2", "100.000001", "a line").inbound, stall: told}, []string{"s2"})
	if e, ok := r.state.Entries["C2|100.000001|alias:s2"]; !ok || e.stall != told {
		t.Errorf("held = %t: the line forgot its run on the way to one session", ok)
	}
}
