package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ackedHandoffGC answers acknowledged delivery's session probe for the fake
// city's one session bead, by its id or its alias: the session is running and
// its instance token names the current incarnation. Every other request goes
// to the fake city.
type ackedHandoffGC struct {
	city        *fakeHandoffCity
	inner       http.Handler
	mu          sync.Mutex
	incarnation string
}

func (g *ackedHandoffGC) setIncarnation(inc string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.incarnation = inc
}

func (g *ackedHandoffGC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		for _, name := range []string{g.city.sessionBead, "mayor"} {
			if !strings.HasSuffix(r.URL.Path, "/session/"+name) {
				continue
			}
			g.mu.Lock()
			inc := g.incarnation
			g.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":%q,"alias":"mayor","session_name":"mayor","running":true,"state":"active","activity":"idle","instance_token":%q}`, g.city.sessionBead, inc)
			return
		}
	}
	g.inner.ServeHTTP(w, r)
}

// newAckedHandoffHarness is the replay harness with SLACK_ACKED_DELIVERY on:
// gc is the fake city behind ackedHandoffGC, and the observer and the
// acknowledged delivery manager share one config, as main wires them.
func newAckedHandoffHarness(t *testing.T, city *fakeHandoffCity, now *time.Time, incarnation string) (config, *ingestionObserver, *ackedHandoffGC) {
	t.Helper()
	cfg, obs, _ := newHandoffTestHarness(t, city, now)
	fakeGC := &ackedHandoffGC{city: city, inner: city.handler(), incarnation: incarnation}
	srv := httptest.NewServer(fakeGC)
	t.Cleanup(srv.Close)
	cfg.gcAPIBase = srv.URL
	cfg.ackedDeliveryEnabled = true
	m, err := newAckedDeliveryManager(cfg)
	if err != nil {
		t.Fatalf("newAckedDeliveryManager: %v", err)
	}
	m.now = func() time.Time { return *now }
	cfg.ackedDelivery = m
	m.cfg = cfg
	obs.cfg = cfg
	return cfg, obs, fakeGC
}

// ackedLiveDispatch sends one guaranteed line the way the live Slack path
// does: admitted to the ledger first, then the probe, the dispatch claim, the
// post to gc and the recorded result. It returns the line's delivery id.
func ackedLiveDispatch(t *testing.T, cfg config, msg externalInboundMessage) string {
	t.Helper()
	m := cfg.ackedDelivery
	id, tagged, alreadyAcked, err := m.Admit(msg, nil, msg.Actor.ID, "priority_user", "", "")
	if err != nil || alreadyAcked {
		t.Fatalf("Admit: id=%q alreadyAcked=%v err=%v", id, alreadyAcked, err)
	}
	target := m.resolveTargetSession(msg.Conversation.ConversationID, "")
	inc, running, canonical, probeOK, drainedSelf := m.PrepareLiveDispatch(context.Background(), target, id)
	if !probeOK || !running || inc == "" || drainedSelf {
		t.Fatalf("PrepareLiveDispatch: inc=%q running=%v probeOK=%v drainedSelf=%v", inc, running, probeOK, drainedSelf)
	}
	if !m.AcquireDispatchClaim(id) {
		t.Fatalf("AcquireDispatchClaim(%s) refused", id)
	}
	tagged.ackedIncarnationKey = inc
	receipt, postErr := postInboundWithReceipt(cfg, tagged)
	m.RecordDispatchResult(id, canonical, inc, running, receipt, postErr)
	m.ReleaseDispatchClaim(id)
	if postErr != nil {
		t.Fatalf("live post: %v", postErr)
	}
	return id
}

// TestHandoffCarryStandsDownForAckedDelivery pins the carry's stand-down with
// SLACK_ACKED_DELIVERY on. A line admitted to the ledger and delivered just
// before a handoff, never ingested in the ending conversation, reaches the
// successor exactly once: acknowledged delivery's drain posts it at the new
// incarnation's start and the carry posts nothing, whichever runs first. The
// paste never shows in a transcript here, so no proof settles the line early
// and every observer pass sees it owed. A line the ledger does not hold is
// still carried once, so the stand-down is per line, not a switch. A line
// acknowledged delivery's own transcript check acked off the ending
// conversation's queued command is one its drain no longer owes: the carry
// takes it to the successor once.
func TestHandoffCarryStandsDownForAckedDelivery(t *testing.T) {
	const (
		sessionBead = "sess-mayor-acked"
		convOld     = "conv-old-acked"
		convNew     = "conv-new-acked"
		channel     = "DTEST01"
		msgTS       = "1700000900.000100"
		msgText     = "first dm during handoff restart"
	)
	cases := []struct {
		name           string
		admitted       bool
		ackedOffEnding bool
		drainFirst     bool
		wantDrain      int
		wantCarry      int
	}{
		{name: "admitted line, drain at session start then carry passes", admitted: true, drainFirst: true, wantDrain: 1},
		{name: "admitted line, carry passes then drain", admitted: true, wantDrain: 1},
		{name: "line the ledger does not hold is carried once", wantCarry: 1},
		{name: "admitted line acked off the ending conversation is carried once", admitted: true, ackedOffEnding: true, drainFirst: true, wantCarry: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Date(2026, 1, 17, 9, 0, 0, 0, time.UTC)
			now := base

			city := newFakeHandoffCity(sessionBead, convOld, func() time.Time { return now })
			city.autoAppendNewConv = false
			city.inboundReceipts[msgTS] = fmt.Sprintf(
				`{"delivery":{"receipt_id":"rcpt-acked-live","status":"delivered","members":[{"session_id":%q,"status":"delivered"}]}}`,
				sessionBead,
			)
			city.appendEntry(convOld, fakeUserEntry(convOld, "old-start-acked", base.Add(-10*time.Minute), "mayor boot prompt"))
			city.appendEntry(convOld, fakeAssistantEntry(convOld, "old-boot-done-acked", base.Add(-9*time.Minute), "end_turn"))
			for _, e := range fakeHandoffRequestEntries(convOld, base.Add(-2*time.Second)) {
				city.appendEntry(convOld, e)
			}

			cfg, obs, fakeGC := newAckedHandoffHarness(t, city, &now, "inc-old")
			m := cfg.ackedDelivery

			msg := externalInboundMessage{
				ProviderMessageID:  msgTS,
				Conversation:       conversationRef{Provider: "slack", ConversationID: channel, Kind: "dm"},
				Actor:              externalActor{ID: "UEXAMPLE1", DisplayName: "Founder One"},
				Text:               msgText,
				DedupKey:           "slack-" + msgTS,
				ReceivedAt:         now,
				injectionStartedAt: now,
			}
			id := ""
			if tc.admitted {
				id = ackedLiveDispatch(t, cfg, msg)
			} else if _, err := postInboundWithReceipt(cfg, msg); err != nil {
				t.Fatalf("post msg: %v", err)
			}
			// The ending conversation queues the line and never runs it. gc
			// renders the text it was given, the ledger's tag included.
			rendered := fakeExtmsgReminder(channel, "Founder One", msgText, msgTS, "")
			if tc.admitted {
				rendered = strings.Replace(rendered, msgText, msgText+"\n"+ackedDeliveryTag(id), 1)
			}
			city.appendEntry(convOld, fakeQueuedCommandEntry(convOld, "old-queued-acked", now.Add(time.Second), rendered))

			now = base.Add(5 * time.Second)
			if tc.ackedOffEnding {
				// Acknowledged delivery's poll checks the transcript of the
				// incarnation it dispatched to, before the restart.
				m.verifyRenderedTranscripts(context.Background(), sessionBead, "inc-old")
				m.mu.Lock()
				state := m.state.Entries[id].State
				m.mu.Unlock()
				if state != "acked" {
					t.Fatalf("acknowledged delivery left the line %q, want it acked off the ending conversation's queued command", state)
				}
			}
			if err := obs.step(context.Background()); err != nil {
				t.Fatalf("obs.step (old conv): %v", err)
			}
			if row, ok := journalHasStatus(t, cfg.inboundJournal, channel, msgTS, "ingested"); ok {
				t.Fatalf("line marked ingested in the ending conversation: %+v", row)
			}

			// The posts of the line gc has received so far, by road.
			posts := func() (extmsg, direct []string) {
				city.mu.Lock()
				defer city.mu.Unlock()
				for _, p := range city.extmsgPosts {
					if p.ProviderMessageID == msgTS {
						extmsg = append(extmsg, p.DedupKey)
					}
				}
				for _, body := range city.sessionDirectPosts {
					if strings.Contains(body, msgTS) {
						direct = append(direct, body)
					}
				}
				return extmsg, direct
			}
			beforeExt, beforeDirect := posts()
			if len(beforeExt) != 1 || len(beforeDirect) != 0 {
				t.Fatalf("posts before the handoff: extmsg=%d direct=%d, want 1 and 0", len(beforeExt), len(beforeDirect))
			}

			// The handoff: the bead's conversation and incarnation change, and
			// the successor shows its first prompt.
			now = base.Add(30 * time.Second)
			city.setActiveConv(convNew)
			fakeGC.setIncarnation("inc-new")
			city.appendEntry(convNew, fakeUserEntry(convNew, "new-boot-acked", now, "new mayor startup prompt"))

			drain := func() {
				drained, err := m.HandleSessionStart(context.Background(), sessionBead, "inc-new")
				if err != nil {
					t.Fatalf("HandleSessionStart: %v", err)
				}
				if drained != tc.wantDrain {
					t.Fatalf("drained %d lines at the new incarnation's start, want %d", drained, tc.wantDrain)
				}
			}
			passes := func(from time.Duration, n int) {
				for i := 1; i <= n; i++ {
					now = base.Add(from + time.Duration(i)*5*time.Second)
					if err := obs.step(context.Background()); err != nil {
						t.Fatalf("obs.step (new conv #%d): %v", i, err)
					}
				}
			}
			if tc.drainFirst {
				drain()
				passes(30*time.Second, 4)
			} else {
				passes(30*time.Second, 4)
				drain()
				passes(50*time.Second, 2)
			}

			afterExt, afterDirect := posts()
			drainPosts := afterExt[len(beforeExt):]
			redelivered := 0
			for _, row := range ingestionJournalRows(t, cfg.inboundJournal) {
				if row.MessageTS == msgTS && row.Status == "handoff_redelivered" {
					redelivered++
				}
			}
			if got := len(drainPosts) + len(afterDirect); got != 1 {
				t.Fatalf("the line reached the successor %d times (drain %d, carry %d), want exactly 1", got, len(drainPosts), len(afterDirect))
			}
			if len(drainPosts) != tc.wantDrain || len(afterDirect) != tc.wantCarry || redelivered != tc.wantCarry {
				t.Fatalf("posts after the handoff: drain=%d carry=%d handoff_redelivered rows=%d, want drain=%d carry=%d rows=%d",
					len(drainPosts), len(afterDirect), redelivered, tc.wantDrain, tc.wantCarry, tc.wantCarry)
			}
			if tc.wantDrain == 1 {
				if want := "slack-" + msgTS + "-inc-inc-new"; drainPosts[0] != want {
					t.Fatalf("the one post after the handoff has dedup key %q, want the drain's %q", drainPosts[0], want)
				}
				if !m.AlreadyDispatchedTo(id, "inc-new") {
					t.Fatalf("the ledger has no attempt of %s at the new incarnation", id)
				}
			}
		})
	}
}
