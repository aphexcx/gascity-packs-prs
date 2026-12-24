package main

import (
	"context"
	"errors"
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
			c.noteTransientFailure("C1", errGCDown, "test failure")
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

// A held line of a person is tried again at the same pace when gc did not
// answer or reached nobody. A receipt that is unclear about what landed keeps
// the slow steps: each post could leave another fragment.
func TestAPersonsHeldLineIsTriedAgainWithinHalfAMinute(t *testing.T) {
	noRoute := deliveryReceipt{present: true, id: "nobody", status: "no_route", postStatus: 200}
	for _, tc := range []struct {
		name    string
		bot     bool
		receipt deliveryReceipt
		err     error
		soon    bool
	}{
		{name: "gc does not answer", err: errGCDown, soon: true},
		{name: "gc reaches nobody", receipt: noRoute, soon: true},
		{name: "an unclear receipt", receipt: recoveryReceipt("unclear", "s1", false)},
		{name: "a bot's line", bot: true, err: errGCDown},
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
			if err := r.hold(p, deliveryReceipt{}, true); err != nil {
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

// A receipt that waited and then ended with nobody to deliver to says that
// nothing landed: a session that restarted in between. The line is posted again
// while its hold lasts (gp-ccy7). It used to wait for the end of the hold and
// become a dead letter that nothing replayed.
func TestAHeldLineWhoseReceiptReachedNobodyIsPostedAgain(t *testing.T) {
	r, now := round2Recovery(t)
	start := *now
	var posts []time.Duration
	r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
		if now.Sub(start) < time.Minute {
			return receiptPollPending, deliveryReceipt{}, nil
		}
		return receiptPollConcluded, deliveryReceipt{present: true, id: "waits", status: "no_route"}, nil
	}
	r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
		posts = append(posts, now.Sub(start))
		return recoveryReceipt("landed", "s2", true), nil
	}
	if err := r.hold(testPending("D1", "100.000001", "a line"), deliveryReceipt{present: true, id: "waits", status: "pending"}, true); err != nil {
		t.Fatal(err)
	}
	for now.Sub(start) < 35*time.Minute {
		*now = now.Add(time.Second)
		r.tick(false)
	}
	if len(posts) != 1 || posts[0] > 2*time.Minute {
		t.Errorf("posts at %v, want one within two minutes", posts)
	}
	if c := r.counts()["D1"]; c != (inboundRecoveryCounts{}) {
		t.Errorf("counts = %+v, want the line settled", c)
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
	lines := []pendingChannelInbound{testPending("C1", "100.000002", "the second"), testPending("C1", "100.000001", "the first"), reaction}
	fail := func() {
		c.mu.Lock()
		delete(c.pending, "C1")
		delete(c.reactions, "C1")
		c.mu.Unlock()
		c.noteTransientFailure("C1", errGCDown, "test failure")
		c.restore("C1", lines)
	}
	sent := func(failures int) (out []mail) {
		for i := 0; i < failures; i++ {
			fail()
			select {
			case m := <-mails:
				out = append(out, m)
				waitFor(t, "the end of the mail", func() bool { return c.toldStall("C1") != refuse.Load() })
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
	refuse.Store(true)
	if got := sent(9); len(got) != 3 {
		t.Fatalf("tries of a mail that fails, in nine failures = %d, want 3: at the 2nd, 4th and 8th", len(got))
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
	for _, told := range []bool{false, true} {
		r, now := round2Recovery(t)
		r.coalescer = newInboundCoalescer(time.Hour, nil)
		r.coalescer.stallTold["C1"] = told
		var phases []string
		r.recordNotice = func(_ string, report holdNoticeReport) error {
			phases = append(phases, report.Phase)
			return nil
		}
		round2Hold(t, r, "100.000001")
		*now = now.Add(2 * time.Minute)
		r.updateNotices()
		if want := 1; told && len(phases) != 0 || !told && len(phases) != want {
			t.Errorf("told=%t: hold notices = %q", told, phases)
		}
	}
}
