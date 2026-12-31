package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// company_roster_drift_test.go — live-membership eligibility overlay coverage.
// A stale directory roster that would terminalize a native mention as
// mentioned_no_eligible still wakes a mentioned directory agent whose bot is a
// GENUINE live channel member. The overlay only ADDS availability: a non-member,
// a membership-probe failure, and every ambient path are unaffected. It resolves
// the session via an existing room binding first and dm_bindings otherwise,
// increments company_roster_drift_wakes, and honors a 5-minute per-channel
// membership cache (one Slack call per channel per TTL under a mention burst).

// countingMembersProbe returns a channelMembersProbe that hands back a fixed live
// member set (or a failure) and counts its invocations, so a test can assert both
// the eligibility outcome and the cache behavior.
func countingMembersProbe(members map[string]bool, ok bool, calls *int32) func(context.Context, string) (map[string]bool, bool) {
	return func(context.Context, string) (map[string]bool, bool) {
		atomic.AddInt32(calls, 1)
		if !ok {
			return nil, false
		}
		return members, true
	}
}

func driftMention(botUserID string) string {
	return "<@" + botUserID + "> please take a look"
}

// TestRosterDriftOverlayWakesViaRoomBinding — a member excluded only by a stale
// mention_wake, mentioned and live, wakes via its EXISTING room binding (room
// bindings win over dm_bindings).
func TestRosterDriftOverlayWakesViaRoomBinding(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Rooms[0].MentionWake = []string{"ollie"} // riley is a member but NOT mention-eligible
	bf := baseBindingsFile()                    // riley-main room binding present
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botRiley: true}, true, &calls)
	h.openBarrier()

	ts := "1700000000.020010"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention(botRiley)), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusDelivered {
		t.Fatalf("status = %q, want delivered (live member admitted)", r.Status)
	}
	sc := gc.sessionCalls()
	if len(sc) != 1 || !strings.Contains(sc[0].path, "/session/riley-main/") {
		t.Fatalf("session calls = %+v, want one to riley-main (existing room binding wins)", sc)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 1 {
		t.Errorf("company_roster_drift_wakes = %d, want 1", got)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("membership probes = %d, want 1", n)
	}
}

// TestRosterDriftOverlayWakesViaDMBindingFallback — a directory agent that is NOT
// a room member (the workspace-admin-invited-a-new-app case), mentioned and live,
// with no room binding, wakes via its canonical dm_bindings session.
func TestRosterDriftOverlayWakesViaDMBindingFallback(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
	bf := baseBindingsFile() // no room binding for quinn
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
		SchemaVersion: 1,
		DMBindings:    []DMBinding{{Agent: "quinn", Session: "quinn-dm"}},
	})
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": true}, true, &calls)
	h.openBarrier()

	ts := "1700000000.020020"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention("U0AAAAAA3")), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusDelivered {
		t.Fatalf("status = %q, want delivered (dm-binding session)", r.Status)
	}
	sc := gc.sessionCalls()
	if len(sc) != 1 || !strings.Contains(sc[0].path, "/session/quinn-dm/") {
		t.Fatalf("session calls = %+v, want one to quinn-dm (dm_bindings fallback)", sc)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 1 {
		t.Errorf("company_roster_drift_wakes = %d, want 1", got)
	}
}

// TestRosterDriftOverlayUnboundStaysFailedDMUnbound — an overlay-admitted agent
// with neither a room binding nor a dm binding fails failed_dm_unbound
// (redrive-recoverable), never a silent drop; the admission is still counted.
func TestRosterDriftOverlayUnboundStaysFailedDMUnbound(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "quinn", AppID: "A0AAAAAA3", BotUserID: "U0AAAAAA3"})
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{"U0AAAAAA3": true}, true, &calls)
	h.openBarrier()

	ts := "1700000000.020025"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention("U0AAAAAA3")), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusFailed {
		t.Fatalf("status = %q, want failed (overlay-admitted but unbound)", r.Status)
	}
	if n := len(gc.sessionCalls()); n != 0 {
		t.Fatalf("delivered %d sessions, want 0 (no binding anywhere)", n)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 1 {
		t.Errorf("company_roster_drift_wakes = %d, want 1 (drift is real even when unbound)", got)
	}
	if len(r.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(r.Targets))
	}
	for _, td := range r.Targets {
		if td.Detail != companyReasonFailedDMUnbound {
			t.Errorf("target detail = %q, want %q", td.Detail, companyReasonFailedDMUnbound)
		}
	}
}

// TestRosterDriftOverlayNonMemberStaysNoEligible — a mentioned agent that is NOT
// a live channel member stays fail-closed mentioned_no_eligible even though the
// membership check ran.
func TestRosterDriftOverlayNonMemberStaysNoEligible(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Rooms[0].MentionWake = []string{"ollie"}
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botOllie: true}, true, &calls) // riley NOT live
	h.openBarrier()

	ts := "1700000000.020030"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention(botRiley)), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusNoDelivery || r.Reason != wakeReasonMentionedNoEligible {
		t.Fatalf("status/reason = %q/%q, want no_delivery/mentioned_no_eligible", r.Status, r.Reason)
	}
	if n := len(gc.sessionCalls()); n != 0 {
		t.Fatalf("woke %d sessions, want 0", n)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 0 {
		t.Errorf("company_roster_drift_wakes = %d, want 0 (not a live member)", got)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("membership probes = %d, want 1 (checked, then fell closed)", n)
	}
}

// TestRosterDriftOverlayProbeFailureFallsClosed — a membership-check failure
// (network, 429, missing scope) falls back to today's mentioned_no_eligible; the
// check can only add availability, never block.
func TestRosterDriftOverlayProbeFailureFallsClosed(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Rooms[0].MentionWake = []string{"ollie"}
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(nil, false, &calls) // membership API failure
	h.openBarrier()

	ts := "1700000000.020040"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention(botRiley)), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusNoDelivery || r.Reason != wakeReasonMentionedNoEligible {
		t.Fatalf("status/reason = %q/%q, want no_delivery/mentioned_no_eligible (probe failure → old behavior)", r.Status, r.Reason)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 0 {
		t.Errorf("company_roster_drift_wakes = %d, want 0", got)
	}
}

// TestRosterDriftOverlayAmbientUnaffected — an unmentioned human message routes
// the roster-only ambient set and NEVER fires the live-membership probe.
func TestRosterDriftOverlayAmbientUnaffected(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botRiley: true}, true, &calls)
	h.openBarrier()

	ts := "1700000000.020050"
	if _, handled := h.admitViaHandler(t, humanMessage(ts, "good morning team"), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	r, _ := h.gw.store().Get(roomOrigin(ts))
	if r.Status != ingressStatusDelivered {
		t.Fatalf("status = %q, want delivered (ambient ollie)", r.Status)
	}
	sc := gc.sessionCalls()
	if len(sc) != 1 || !strings.Contains(sc[0].path, "/session/ollie-main/") {
		t.Fatalf("session calls = %+v, want one to ollie-main (ambient)", sc)
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Errorf("membership probes = %d, want 0 (ambient path never probes)", n)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 0 {
		t.Errorf("company_roster_drift_wakes = %d, want 0 (ambient)", got)
	}
}

// TestRosterDriftOverlayMembershipCacheTTL — a burst of stale-roster mentions to
// the same channel fires ONE probe within the TTL; a mention past the TTL
// re-probes.
func TestRosterDriftOverlayMembershipCacheTTL(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Rooms[0].MentionWake = []string{"ollie"}
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	now, _ := time.Parse(time.RFC3339, fixedNow)
	clk := &selfHealClock{t: now}
	h.gw.now = clk.now
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botRiley: true}, true, &calls)
	h.openBarrier()

	for i, ts := range []string{"1700000000.020060", "1700000000.020061"} {
		if _, handled := h.admitViaHandler(t, humanMessage(ts, driftMention(botRiley)), 0); !handled {
			t.Fatalf("mention %d not handled", i)
		}
		h.wait()
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("membership probes within TTL = %d, want 1 (second mention hits cache)", n)
	}

	clk.advance(companyChannelMembersTTL + time.Second)
	if _, handled := h.admitViaHandler(t, humanMessage("1700000000.020062", driftMention(botRiley)), 0); !handled {
		t.Fatal("third mention not handled")
	}
	h.wait()
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("membership probes after TTL = %d, want 2 (cache expired)", n)
	}
	if got := h.gw.rosterDriftWakes.Load(); got != 3 {
		t.Errorf("company_roster_drift_wakes = %d, want 3 (all three admitted)", got)
	}
}

// TestRosterDriftOverlayHealthzCounter — the admitted-wake counter surfaces on
// /healthz for operators.
func TestRosterDriftOverlayHealthzCounter(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	df.Rooms[0].MentionWake = []string{"ollie"}
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	var calls int32
	h.gw.channelMembersProbe = countingMembersProbe(map[string]bool{botRiley: true}, true, &calls)
	h.openBarrier()

	if _, handled := h.admitViaHandler(t, humanMessage("1700000000.020070", driftMention(botRiley)), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()

	if detail := h.gw.healthzDetail(); !strings.Contains(detail, "company_roster_drift_wakes=1") {
		t.Errorf("healthz missing company_roster_drift_wakes=1: %q", detail)
	}
}

// ---- direct conversations.members probe (pagination / scope / rate limit) ----

func TestFetchChannelMembersPaginates(t *testing.T) {
	var reqs int32
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqs, 1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"ok":true,"members":["U1","U2"],"response_metadata":{"next_cursor":"page2"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"members":["U3"],"response_metadata":{"next_cursor":""}}`))
	})
	members, ok := fetchChannelMembers(t.Context(), "xoxb-t", &http.Client{}, "C0AAAAAAA")
	if !ok {
		t.Fatal("ok=false, want true")
	}
	if !members["U1"] || !members["U2"] || !members["U3"] {
		t.Errorf("members = %v, want U1,U2,U3", members)
	}
	if n := atomic.LoadInt32(&reqs); n != 2 {
		t.Errorf("requests = %d, want 2 (two cursor pages)", n)
	}
}

func TestFetchChannelMembersMissingScopeFailsClosed(t *testing.T) {
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
	})
	if _, ok := fetchChannelMembers(t.Context(), "xoxb-t", &http.Client{}, "C0AAAAAAA"); ok {
		t.Error("ok=true on missing_scope, want false (fail closed)")
	}
}

func TestFetchChannelMembersHonorsOneRetryAfter(t *testing.T) {
	var reqs int32
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if atomic.AddInt32(&reqs, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"members":["U1"],"response_metadata":{"next_cursor":""}}`))
	})
	members, ok := fetchChannelMembers(t.Context(), "xoxb-t", &http.Client{}, "C0AAAAAAA")
	if !ok || !members["U1"] {
		t.Fatalf("ok=%v members=%v, want true with U1 (retried after 429)", ok, members)
	}
	if n := atomic.LoadInt32(&reqs); n != 2 {
		t.Errorf("requests = %d, want 2 (429 then success)", n)
	}
}

func TestFetchChannelMembersSecond429FailsClosed(t *testing.T) {
	var reqs int32
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reqs, 1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if _, ok := fetchChannelMembers(t.Context(), "xoxb-t", &http.Client{}, "C0AAAAAAA"); ok {
		t.Error("ok=true after repeated 429, want false (one Retry-After honored, then fail closed)")
	}
	if n := atomic.LoadInt32(&reqs); n != 2 {
		t.Errorf("requests = %d, want 2 (initial + one retry)", n)
	}
}

// Where a message's other readers wait for this look, all its pages and its one
// repeat share one limit, however slow Slack is. Where nobody else waits, only
// each request has one. The clock is a test clock.
func TestFetchChannelMembersKeepsOneLimit(t *testing.T) {
	const lastPage = `{"ok":true,"members":["U1"]}`
	for _, tc := range []struct {
		name  string
		alone bool          // nobody else waits
		slow  time.Duration // how long each answer takes
		page  func(call int) (status int, retryAfter, body string)
		found bool
		took  time.Duration // zero: only the limit is asked for
	}{
		{name: "each page is slow", slow: 6 * time.Second, page: func(int) (int, string, string) {
			return http.StatusOK, "", `{"ok":true,"members":["U1"],"response_metadata":{"next_cursor":"more"}}`
		}},
		{name: "no answer at all", slow: time.Hour, page: func(int) (int, string, string) {
			return http.StatusOK, "", lastPage
		}},
		{name: "the repeat would end too late", slow: 6 * time.Second, page: func(call int) (int, string, string) {
			if call == 1 {
				return http.StatusTooManyRequests, "10", ""
			}
			return http.StatusOK, "", lastPage
		}},
		{name: "one slow page", slow: 14 * time.Second, found: true, page: func(int) (int, string, string) {
			return http.StatusOK, "", lastPage
		}},
		{name: "the longest wait before a repeat", slow: time.Second, found: true, page: func(call int) (int, string, string) {
			if call == 1 {
				return http.StatusTooManyRequests, "10", ""
			}
			return http.StatusOK, "", lastPage
		}},
		{name: "nobody waits, each page is slow", alone: true, slow: 6 * time.Second, found: true, took: 18 * time.Second, page: func(call int) (int, string, string) {
			if call < 3 {
				return http.StatusOK, "", `{"ok":true,"members":["U2"],"response_metadata":{"next_cursor":"more"}}`
			}
			return http.StatusOK, "", lastPage
		}},
		{name: "nobody waits, a late repeat", alone: true, slow: 6 * time.Second, found: true, took: 22 * time.Second, page: func(call int) (int, string, string) {
			if call == 1 {
				return http.StatusTooManyRequests, "10", ""
			}
			return http.StatusOK, "", lastPage
		}},
		{name: "nobody waits, no answer at all", alone: true, slow: time.Hour, took: companyDeliverTimeout, page: func(int) (int, string, string) {
			return http.StatusOK, "", lastPage
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				client := &http.Client{Timeout: companyDeliverTimeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					select {
					case <-time.After(tc.slow):
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					status, retryAfter, body := tc.page(calls)
					header := http.Header{}
					if retryAfter != "" {
						header.Set("Retry-After", retryAfter)
					}
					return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})}
				ctx := t.Context()
				if !tc.alone {
					limited, cancel := context.WithTimeout(ctx, companyChannelMembersMaxWait)
					defer cancel()
					ctx = limited
				}
				begun := time.Now()
				members, ok := fetchChannelMembers(ctx, "test-token", client, testChannelID)
				if took := time.Since(begun); !tc.alone && took > 15*time.Second || tc.took != 0 && took != tc.took {
					t.Errorf("the look took %s, want %s (15s at most when others wait)", took, tc.took)
				}
				if ok != tc.found || members["U1"] != tc.found {
					t.Errorf("ok=%t members=%v, want found=%t", ok, members, tc.found)
				}
			})
		})
	}
}

// Slack's member list of a large channel can be good and still take longer than
// the limit above, which is there for a reply's other readers. A tagged agent,
// and a participant that a reply would wake alone, get their turn from the whole
// list. The requests go through the adapter's own reader of the list, on a test
// clock.
func TestLongMemberListKeepsTheAgentsTurn(t *testing.T) {
	const (
		pages = 20
		slow  = 800 * time.Millisecond // for each page: 16 seconds in all
		root  = "1700000000.060000"
	)
	for _, tc := range []struct {
		name             string
		tag, withAmbient bool
		beside           string // a tag of another agent in the same message
		want             []string
		limit            time.Duration // the longest that the message may wait
	}{
		{name: "a tag", tag: true, want: []string{"riley " + wakeKindTargeted}, limit: pages * slow},
		{name: "a tag in a room with a configured reader", tag: true, withAmbient: true, want: []string{"riley " + wakeKindTargeted}, limit: pages * slow},
		{name: "a tag beside a member's", tag: true, beside: "<@" + botOllie + "> ", want: []string{"ollie " + wakeKindTargeted, "riley " + wakeKindTargeted}, limit: pages * slow},
		{name: "a lone participant", want: []string{"riley " + wakeKindThreadAmbient}, limit: pages * slow},
		{name: "a participant beside a configured reader", withAmbient: true, want: []string{"ollie " + wakeKindAmbient}, limit: 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newFakeGC(t) // its server stays outside the bubble; its handler is called in it
			synctest.Test(t, func(t *testing.T) {
				h, connect := unlistedRileyHarness(t, gc.server.URL, tc.withAmbient)
				connect()
				inProcess := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Body == nil {
						r.Body = http.NoBody
					}
					w := httptest.NewRecorder()
					gc.server.Config.Handler.ServeHTTP(w, r)
					return w.Result(), nil
				})}
				h.gw.deliverClient, h.gw.postClient, h.gw.eventClient = inProcess, inProcess, inProcess
				h.gw.slackToken = "test-token"
				h.gw.slackClient = &http.Client{Timeout: companyDeliverTimeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if !strings.HasSuffix(r.URL.Path, "/conversations.members") {
						t.Errorf("unexpected Slack call %s", r.URL.Path)
					}
					select {
					case <-time.After(slow):
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					page, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
					body := fmt.Sprintf(`{"ok":true,"members":["U0OTHER%02d"],"response_metadata":{"next_cursor":"%d"}}`, page, page+1)
					if page == pages-1 {
						body = `{"ok":true,"members":["` + botRiley + `"]}`
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})}

				msg := humanMessage(root, tc.beside+driftMention(botRiley))
				if !tc.tag {
					begun := time.Now()
					admitCompanyRoomMessage(t, h, rileyThreadPost("1700000001.060000", root, "on it"))
					h.wait()
					if took := time.Since(begun); took > 15*time.Second {
						t.Errorf("the agent's own post counted after %s, want 15s at most", took)
					}
					if calls := gc.sessionCalls(); len(calls) != 0 {
						t.Fatalf("the agent's own post woke %v", callTargets(calls))
					}
					msg = humanMessage("1700000002.060000", "any update?")
					msg.ThreadTS = root
				}
				begun := time.Now()
				admitCompanyRoomMessage(t, h, msg)
				h.wait()
				if took := time.Since(begun); took > tc.limit {
					t.Errorf("the message waited %s, want %s at most", took, tc.limit)
				}
				h.gw.sweepOnce() // nothing is left over that wakes anyone a second time
				h.wait()
				r, err := h.receipts.Get(roomOrigin(msg.TS))
				if err != nil || r == nil {
					t.Fatalf("missing receipt: %v", err)
				}
				var got []string
				for _, td := range r.Targets {
					got = append(got, td.Agent+" "+td.Kind)
				}
				slices.Sort(got)
				if calls := gc.sessionCalls(); !slices.Equal(got, tc.want) || len(calls) != len(tc.want) {
					t.Fatalf("turns = %v with %d calls (%s %s), want %v", got, len(calls), r.Status, r.Reason, tc.want)
				}
			})
		})
	}
}
