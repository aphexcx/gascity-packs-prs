package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A receipt goes on naming the earlier run until its line was looked for: when the
// switchboard's copy takes the lane over, and when the lane writes its choice down
// (gp-df84w).
func TestReceiptKeepsTheRunThatMayHavePosted(t *testing.T) {
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, "http://127.0.0.1:1", &df, &bf, 4)
	h.gw.cfg.slackAppID = "A0SWITCH"
	origin := baseOrigin()
	raw, _ := json.Marshal(humanMessage(origin.TS, "hi"))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusReceived, MentionOnlyLane: &MentionOnlyLaneIntent{AppID: "A0PERSONA", Run: "earlier"}}
	if created, _, err := h.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	replayed := func() bool {
		targets := h.gw.mentionOnlyAlreadyReached(origin, []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "one"}}})
		return len(targets) == 1 && targets[0].replayed
	}
	if err := h.gw.adoptMentionOnlyIntent(slackEventEnvelope{APIAppID: "A0SWITCH"}, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.receipts.Get(origin); got.MentionOnlyLane == nil || got.MentionOnlyLane.AppID != "A0SWITCH" || !replayed() {
		t.Errorf("after the switchboard's copy: lane=%+v, want its app and the earlier run", got.MentionOnlyLane)
	}
	h.gw.recordMentionOnlyOutcome(origin, nil, h.gw.mentionOnlyAlreadyReached(origin, []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "one"}}}), false, false)
	if got, _ := h.receipts.Get(origin); got.MentionOnlyLane != nil || len(got.MentionOnlyPending) != 1 || !replayed() {
		t.Errorf("after the lane's choice: lane=%+v pending=%+v, want one entry that is looked for", got.MentionOnlyLane, got.MentionOnlyPending)
	}
}

// A run that does not finish its selection says that it posted nothing, but not
// when another copy of the message has the line in hand.
func TestUnfinishedSelectionDoesNotSpeakForAnotherCopy(t *testing.T) {
	for name, posting := range map[string]bool{"nobody has it": false, "the mention copy posts it": true} {
		t.Run(name, func(t *testing.T) {
			df, bf := baseDirectoryFile(), baseBindingsFile()
			h := newCompanyHarness(t, "http://127.0.0.1:1", &df, &bf, 4)
			h.gw.cfg.channelClaims = newEventDedupCache(time.Minute)
			origin, one := baseOrigin(), mentionOnlyBinding{SessionID: "one"}
			raw, _ := json.Marshal(humanMessage(origin.TS, "hi"))
			r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusReceived, MentionOnlyLane: &MentionOnlyLaneIntent{Run: adapterRun}}
			if created, _, err := h.receipts.Admit(r); err != nil || !created {
				t.Fatalf("admit: %v %v", created, err)
			}
			if posting {
				h.gw.cfg.channelClaims.begin(mentionOnlyDeliveryClaimKey("one", origin.ChannelID, origin.TS))
			}
			h.gw.noteNothingPosted(origin, []mentionOnlyBinding{one, {SessionID: "two"}})
			prev := adapterRun
			adapterRun = "the next run"
			t.Cleanup(func() { adapterRun = prev })
			if got := h.gw.mentionOnlyAlreadyReached(origin, []mentionOnlyTarget{{binding: one}}); len(got) != 1 || got[0].replayed != posting {
				t.Errorf("the next run looks first = %v, want %v", got[0].replayed, posting)
			}
		})
	}
}

// The doubt about a copy behind a cut stays on record over a restart, also when gc
// certainly refused the last post.
func TestDoubtAboutACutStaysOnRecord(t *testing.T) {
	df, bf := baseDirectoryFile(), baseBindingsFile()
	h := newCompanyHarness(t, "http://127.0.0.1:1", &df, &bf, 4)
	origin := baseOrigin()
	raw, _ := json.Marshal(humanMessage(origin.TS, "hi"))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusReceived, MentionOnlyPending: []MentionOnlyPendingTarget{{SessionID: "one", Run: adapterRun}}}
	if created, _, err := h.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	targets := []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "one"}, open: &mentionOnlyOpen{behindCut: true}},
		{binding: mentionOnlyBinding{SessionID: "two"}, open: &mentionOnlyOpen{behindCut: true}}}
	h.gw.recordMentionOnlyOutcome(origin, nil, targets, true, false)
	// The next run writes its choice down before it posts.
	prev := adapterRun
	adapterRun = "the next run"
	t.Cleanup(func() { adapterRun = prev })
	fresh := []mentionOnlyTarget{{binding: mentionOnlyBinding{SessionID: "one"}}, {binding: mentionOnlyBinding{SessionID: "two"}}}
	h.gw.recordMentionOnlyOutcome(origin, nil, h.gw.mentionOnlyAlreadyReached(origin, fresh), false, false)
	for _, target := range h.gw.mentionOnlyAlreadyReached(origin, fresh) {
		if openMentionOnly(&target, origin.TS, "x"); target.replayed || !target.open.behindCut {
			t.Errorf("%s: replayed=%v open=%+v, want the doubt and no look", target.binding.SessionID, target.replayed, target.open)
		}
	}
}

// A copy behind a cut stands in the session it was posted to. When the line goes to
// another session, that one is not told that it may have it.
func TestDoubtAboutACutStaysWithItsSession(t *testing.T) {
	gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
	h := newPersonRetryHarness(t, srv.URL, gc)
	origin := h.say(t, "are you there?")
	r, _ := h.receipts.Get(origin)
	old := TargetDelivery{Session: "ollie-old", Kind: wakeKindTargeted, Agent: "ollie", Status: companyTargetFailed, Detail: "unknown: x", Attempts: 3, BehindCut: true}
	r.Targets, r.Status = map[string]TargetDelivery{companyBoundTargetKeyPrefix + "ollie-old": old}, ingressStatusFailed
	if err := h.receipts.Update(r); err != nil {
		t.Fatal(err)
	}
	room, _ := h.gw.dirStore.Snapshot().RoomByChannel(testTeamID, testChannelID)
	if healed := h.gw.healSessionMissing(r, room, "x", old, false).td; healed.Session != "ollie-main" || healed.BehindCut {
		t.Errorf("found by itself: %+v, want ollie-main without the doubt", healed)
	}
	if _, err := h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID, IncludeFailed: true}); err != nil {
		t.Fatal(err)
	}
	r, _ = h.receipts.Get(origin)
	if td := r.Targets[companyBoundTargetKeyPrefix+"ollie-main"]; td.Session != "ollie-main" || td.BehindCut {
		t.Errorf("redriven: %+v, want ollie-main without the doubt", r.Targets)
	}
	h.wait()
}

// Tags of a bot that were held back ride on the next one. In the minimal form
// the reminder still begins with the message it is about, so that a look
// recognizes it (gp-df84w).
func TestLookKnowsABotTagThatCarriesHeldOnes(t *testing.T) {
	for _, mode := range []string{"", "minimal"} {
		l := newOpenLane(t, func(int, string, string) string { return "" })
		l.cfg.injectionMode = mode
		in := l.line("the report is done")
		if mode == "minimal" {
			in.Text, in.injectionPrepared = minimalDispatchParts(l.cfg, in, ""), true
		}
		held := heldSessionTag{item: peerContextItem{Label: "peer", ActorID: "U9", Channel: "C1", TS: "99.000100", Text: "held back"}}
		deliverBotTagToSession(l.cfg, l.target("mayor-session"), in, []heldSessionTag{held}, func() {})
		dispatchInflightWG.Wait()
		if len(l.gc.posts) != 1 {
			t.Fatalf("mode %q: %d posts, want 1", mode, len(l.gc.posts))
		}
		if stands, _ := mentionOnlyMatch(in).in(pasted(l.gc.posts[0])); !stands || !strings.Contains(l.gc.posts[0], "held back") {
			t.Errorf("mode %q: a look does not know the tag, or the held one is missing:\n%s", mode, l.gc.posts[0])
		}
	}
}

// A sender's name stands on one line of the reminder, on every road.
func TestAliasReminderKeepsANameOnOneLine(t *testing.T) {
	in := mentionLine("100.000100", "hi")
	in.Actor.DisplayName = "Ann\nLee"
	if got := renderAliasDispatch(config{}, in, "ollie"); !strings.Contains(got, "by user Ann Lee (U1).\n") {
		t.Errorf("the name breaks the line:\n%s", got)
	}
}

// When the start cannot read everything it tries again. Lines that it put on
// record before are taken off: one that is too old by the next try would hold the
// newer ones for good.
func TestStartThatFailsHoldsNoLine(t *testing.T) {
	l := newRestartedLane(t, func(int, string, string) string { return "" })
	l.left(t, "line one", pendingEntry(true))
	newer := slackTSFromTime(l.clock.now().Add(time.Second))
	order := l.gw.cfg.mentionOnlyOrder
	if _, err := l.gw.readLastRun(func() error {
		if !order.olderOpen("outsider-session", newer) {
			t.Error("line one is not on record while the start reads on")
		}
		return errors.New("unreadable")
	}); err == nil {
		t.Fatal("the failure is not reported")
	}
	if order.olderOpen("outsider-session", newer) {
		t.Error("line one still holds the newer lines")
	}
	if replays, err := l.gw.readLastRun(func() error { return nil }); err != nil || len(replays) != 1 || !order.olderOpen("outsider-session", newer) {
		t.Errorf("the next try: replays=%d err=%v, want line one on record again", len(replays), err)
	}
}

// A line that did not land at once says when it was written, also when the
// adapter was started again meanwhile, and when gc did not know the session.
func TestLineThatWasTriedBeforeSaysWhenItWasWritten(t *testing.T) {
	t.Run("before a restart", func(t *testing.T) {
		l := newRestartedLane(t, func(int, string, string) string { return "" })
		l.left(t, "<@"+companyMOBotUserID+"> line one", pendingEntry(true))
		l.start(t)
		l.landedLines(1)
		l.gc.mu.Lock()
		defer l.gc.mu.Unlock()
		if got := l.gc.entries["outsider-session"][0].text; !strings.Contains(got, "was written at") {
			t.Errorf("no word of it:\n%s", got)
		}
	})
	t.Run("for a session that gc did not know", func(t *testing.T) {
		gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
		gc.status = func(n int) int {
			if n == 1 {
				return http.StatusNotFound
			}
			return 0
		}
		h := newPersonRetryHarness(t, srv.URL, gc)
		h.say(t, "are you there?")
		h.sweepAfter(70 * time.Second)
		if len(gc.landed) != 1 || !strings.Contains(gc.landed[0], triedAgainMark) {
			t.Fatalf("landed = %q, want the line once and when it was written", gc.landed)
		}
	})
}
