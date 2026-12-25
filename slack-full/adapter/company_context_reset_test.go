package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// company_context_reset_test.go — the company record follows the session's
// context: a handoff, a reset, a pending reset, a shrunk context or the
// context-reset verb drops it, so the next reminder quotes the lines (and the
// session's own posts) whole once more; a failed read quotes; a resume that
// keeps the context keeps the record.

const companyRulesHeading = "[company turn rules"

var (
	resetLine = companyExcerptLine{TS: "1700000000.000101", User: "U0OTHER1", Text: "first line"}
	resetOwn  = companyExcerptLine{TS: "1700000000.000102", User: botOllie, Text: "ollie's own post"}
)

// resetHarness delivers four ambient lines whose context is resetLine and
// resetOwn, with a clock that starts before both.
func resetHarness(t *testing.T) (*companyHarness, *fakeGC, *selfHealClock) {
	t.Helper()
	excerpt := []companyExcerptLine{resetLine, resetOwn}
	h, gc := companyContextHarness(t, map[string][]companyExcerptLine{
		"1700000000.000700": excerpt,
		"1700000000.000710": excerpt,
		"1700000000.000720": excerpt,
		"1700000000.000722": excerpt,
		"1700000000.000725": excerpt,
		"1700000000.000730": excerpt,
	})
	clk := &selfHealClock{t: time.Unix(1700000000-100, 0).UTC()}
	h.gw.now = clk.now
	return h, gc, clk
}

func quotesResetContext(body string) (line, own bool) {
	return strings.Contains(body, "@U0OTHER1: first line"), strings.Contains(body, "ollie's own post")
}

// TestCompanyContextResetQuotesAgainOnce — after a handoff, a gc session
// reset, a pending reset, a shrunk context (a compaction before the hook line
// is live) or the context-reset verb, the next reminder quotes the line the
// session had and its own earlier post whole, once, and carries the turn rules
// again; the reminder after it counts them. A resume that keeps the session
// key and epoch is no reset.
func TestCompanyContextResetQuotesAgainOnce(t *testing.T) {
	pct := func(n int) *int { return &n }
	cases := []struct {
		name  string
		reset func(t *testing.T, h *companyHarness, gc *fakeGC)
		quote bool
	}{
		{"handoff", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			gc.setContext("ollie-main", fakeGCContext{key: "key-2", epoch: "2"})
		}, true},
		{"gc session reset", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			gc.setContext("ollie-main", fakeGCContext{key: "key-3", epoch: "2"})
		}, true},
		{"reset pending", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			gc.setContext("ollie-main", fakeGCContext{key: "key-1", epoch: "1", pending: true})
		}, true},
		{"context shrank", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			gc.setContext("ollie-main", fakeGCContext{key: "key-1", epoch: "1", pct: pct(12)})
		}, true},
		{"context-reset verb", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			if got := postContextReset(t, h, `{"session_id":"id-ollie-main"}`); got.Company != 1 {
				t.Fatalf("verb dropped %d records, want 1", got.Company)
			}
		}, true},
		{"resume keeps the context", func(t *testing.T, h *companyHarness, gc *fakeGC) {
			gc.setContext("ollie-main", fakeGCContext{key: "key-1", epoch: "1", pct: pct(55)})
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, gc, clk := resetHarness(t)
			gc.setContext("ollie-main", fakeGCContext{key: "key-1", epoch: "1", pct: pct(40)})
			admitAmbient(t, h, "1700000000.000700", "one")
			admitAmbient(t, h, "1700000000.000710", "two")
			// The reset comes after the session's own post.
			clk.advance(time.Hour)
			tc.reset(t, h, gc)
			admitAmbient(t, h, "1700000000.000720", "three")
			if tc.name == "reset pending" {
				// While the reset stays pending, which context a reminder
				// lands in is unknown, so each one quotes; so does the first
				// one after the wake that starts the new context.
				admitAmbient(t, h, "1700000000.000722", "still pending")
				gc.setContext("ollie-main", fakeGCContext{key: "key-2", epoch: "2"})
				admitAmbient(t, h, "1700000000.000725", "the wake")
				for _, i := range []int{3, 4} {
					if line, own := quotesResetContext(gc.sessionCalls()[i].body); !line || !own {
						t.Errorf("reminder %d (pending, then the wake) should quote again:\n%s", i, gc.sessionCalls()[i].body)
					}
				}
			}
			admitAmbient(t, h, "1700000000.000730", "four")
			calls := gc.sessionCalls()
			first, second, third, last := calls[0].body, calls[1].body, calls[2].body, calls[len(calls)-1].body

			if line, own := quotesResetContext(first); !line || own {
				t.Errorf("first reminder: line quoted %v (want true), own post quoted %v (want false):\n%s", line, own, first)
			}
			if line, own := quotesResetContext(second); line || own || strings.Contains(second, companyRulesHeading) {
				t.Errorf("second reminder should quote nothing and carry no rules:\n%s", second)
			}
			line, own := quotesResetContext(third)
			rules := strings.Contains(third, companyRulesHeading)
			if line != tc.quote || own != tc.quote || rules != tc.quote {
				t.Errorf("after %s: line %v own %v rules %v, want all %v:\n%s", tc.name, line, own, rules, tc.quote, third)
			}
			if line, own := quotesResetContext(last); line || own || strings.Contains(last, companyRulesHeading) {
				t.Errorf("the reminder after the re-quote should count both again:\n%s", last)
			}
		})
	}
}

// postContextReset calls the adapter side of `gc slack context-reset`.
func postContextReset(t *testing.T, h *companyHarness, body string) contextResetResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	handleContextReset(config{companyGateway: h.gw})(rec, httptest.NewRequest(http.MethodPost, "/internal/session/context-reset", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("context-reset %s: HTTP %d %s", body, rec.Code, rec.Body.String())
	}
	var resp contextResetResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK {
		t.Fatalf("context-reset response %q: %v", rec.Body.String(), err)
	}
	return resp
}

// TestCompanyContextResetVerbContract — the verb answers ok for a session the
// gateway has not seen (nothing to drop), names a session by its gc id or its
// bound name, and refuses a request with no session.
func TestCompanyContextResetVerbContract(t *testing.T) {
	h, _, _ := resetHarness(t)
	if got := postContextReset(t, h, `{"session_id":"id-someone-else"}`); got.Company != 0 {
		t.Errorf("unseen session dropped %d", got.Company)
	}
	admitAmbient(t, h, "1700000000.000700", "one")
	if got := postContextReset(t, h, `{"session_id":"ollie-main"}`); got.Company != 1 {
		t.Errorf("by bound name dropped %d, want 1", got.Company)
	}
	if h.gw.deliveredLines.seen("ollie-main", testChannelID, resetLine.TS) {
		t.Error("the verb left the record")
	}
	rec := httptest.NewRecorder()
	handleContextReset(config{companyGateway: h.gw})(rec, httptest.NewRequest(http.MethodPost, "/internal/session/context-reset", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("no session: HTTP %d, want 400", rec.Code)
	}
	// No company gateway (company rooms off): still ok, nothing dropped.
	rec = httptest.NewRecorder()
	handleContextReset(config{})(rec, httptest.NewRequest(http.MethodPost, "/internal/session/context-reset", strings.NewReader(`{"session_id":"x"}`)))
	if rec.Code != http.StatusOK {
		t.Errorf("gateway off: HTTP %d, want 200", rec.Code)
	}
}

// TestCompanyContextReadFailureQuotes — when gc cannot say which context the
// session holds, the reminder counts nothing as delivered (own posts too) and
// records nothing; the record of the known context is kept for the next read.
func TestCompanyContextReadFailureQuotes(t *testing.T) {
	h, gc, _ := resetHarness(t)
	admitAmbient(t, h, "1700000000.000700", "one")
	admitAmbient(t, h, "1700000000.000710", "two")
	gc.mu.Lock()
	gc.contextFail = true
	gc.mu.Unlock()
	admitAmbient(t, h, "1700000000.000720", "three")
	gc.mu.Lock()
	gc.contextFail = false
	gc.mu.Unlock()
	admitAmbient(t, h, "1700000000.000730", "four")
	calls := gc.sessionCalls()
	if line, own := quotesResetContext(calls[2].body); !line || !own {
		t.Errorf("a failed read should quote the line and the own post:\n%s", calls[2].body)
	}
	if line, own := quotesResetContext(calls[3].body); line || own {
		t.Errorf("after the read recovers the kept record counts both:\n%s", calls[3].body)
	}
	if h.gw.deliveredLines.seen("ollie-main", testChannelID, "1700000000.000720") {
		t.Error("the reminder sent under a failed read was recorded")
	}
}

// TestCompanyFrozenViewRekeyedAcrossContextChange — a body frozen before a
// handoff and retried after it is re-keyed and re-rendered for the new
// context (it quotes the line the old context had); without the handoff the
// redrive repeats the frozen bytes under the same key
// (TestCompanyFrozenViewAcrossRecordChange).
func TestCompanyFrozenViewRekeyedAcrossContextChange(t *testing.T) {
	h, gc := companyContextHarness(t, map[string][]companyExcerptLine{
		"1700000000.000700": {resetLine},
		"1700000000.000710": {resetLine},
	})
	clk := laterTries(h)
	admitAmbient(t, h, "1700000000.000700", "one")
	gc.mu.Lock()
	gc.respStatus = func(n int) int {
		if n == 1 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}
	gc.mu.Unlock()
	origin := roomOrigin("1700000000.000710")
	admitAmbient(t, h, origin.TS, "two")
	r, err := h.receipts.Get(origin)
	if err != nil || r == nil {
		t.Fatalf("receipt: %v", err)
	}
	td := r.Targets[companyBoundTargetKeyPrefix+"ollie-main"]
	if td.View == nil || td.View.Mark == "" || !td.View.delivered(resetLine.TS) {
		t.Fatalf("view not frozen for the first context: %+v", td.View)
	}
	gc.setContext("ollie-main", fakeGCContext{key: "key-2", epoch: "2"})
	clk.advance(time.Minute)
	h.gw.deliverReceipt(origin)
	h.wait()
	calls := gc.sessionCalls()
	if len(calls) != 3 {
		t.Fatalf("session POSTs = %d, want 3", len(calls))
	}
	failed, retry := calls[1], calls[2]
	if retry.idemKey == failed.idemKey {
		t.Errorf("the retry kept the key of a body frozen for a replaced context: %q", retry.idemKey)
	}
	if line, _ := quotesResetContext(failed.body); line {
		t.Errorf("the first attempt should count the line:\n%s", failed.body)
	}
	if line, _ := quotesResetContext(retry.body); !line {
		t.Errorf("the retry should quote the line for the new context:\n%s", retry.body)
	}
	r, _ = h.receipts.Get(origin)
	if got := r.Targets[companyBoundTargetKeyPrefix+"ollie-main"]; got.IdempotencyKey != retry.idemKey || got.Status != companyTargetDelivered {
		t.Errorf("receipt does not hold the re-keyed delivery: %+v", got)
	}
}

// TestCompanyViewStaysWithARequestInFlight — another pass had gc accept the line
// meanwhile. Its view and key are what gc has, so a pass that still holds the line
// without that request neither changes them nor posts.
func TestCompanyViewStaysWithARequestInFlight(t *testing.T) {
	h, _ := companyContextHarness(t, nil)
	origin := roomOrigin("1700000000.000700")
	key := companyBoundTargetKeyPrefix + "ollie-main"
	held := TargetDelivery{Session: "ollie-main", Agent: "ollie", Kind: wakeKindAmbient, Status: companyTargetPending, Attempts: 1,
		IdempotencyKey: "first", View: &companyRenderView{Mark: "an older context"}}
	accepted := held
	accepted.RequestID, accepted.PostedAt = "req-1", h.gw.now()
	raw, _ := json.Marshal(humanMessage(origin.TS, "one"))
	r := &IngressReceipt{Origin: origin, Event: raw, Status: ingressStatusRouting, Targets: map[string]TargetDelivery{key: accepted}}
	if created, _, err := h.receipts.Admit(r); err != nil || !created {
		t.Fatalf("admit: %v %v", created, err)
	}
	if _, err := h.gw.freezeCompanyTargetView(r, key, held, h.gw.dirStore.Snapshot(), companyHydration{}); err == nil {
		t.Error("the pass may post although gc has the line")
	}
	r, _ = h.receipts.Get(origin)
	if got := r.Targets[key]; got.IdempotencyKey != "first" || got.View == nil || got.View.Mark != "an older context" {
		t.Errorf("the target on record changed: %+v", got)
	}
}

// TestCompanyContextRekeyNeverReusesAKey — a mark that comes back (a reset
// flag set, then cleared without a new epoch) re-keys again with a key never
// used before: gc may hold a body under an earlier key and answer 422 to new
// bytes under it.
func TestCompanyContextRekeyNeverReusesAKey(t *testing.T) {
	h, gc := companyContextHarness(t, map[string][]companyExcerptLine{"1700000000.000700": {resetLine}})
	clk := laterTries(h)
	gc.mu.Lock()
	gc.respStatus = func(n int) int {
		if n < 4 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}
	gc.mu.Unlock()
	origin := roomOrigin("1700000000.000700")
	admitAmbient(t, h, origin.TS, "one")
	plain := fakeGCContext{key: "key-1", epoch: "1"}
	pending := fakeGCContext{key: "key-1", epoch: "1", pending: true}
	for _, c := range []fakeGCContext{pending, plain, pending, plain} {
		gc.setContext("ollie-main", c)
		clk.advance(time.Minute)
		h.gw.deliverReceipt(origin)
		h.wait()
	}
	calls := gc.sessionCalls()
	if len(calls) != 5 {
		t.Fatalf("session POSTs = %d, want 5", len(calls))
	}
	seen := map[string]int{}
	for i, c := range calls {
		if j, dup := seen[c.idemKey]; dup {
			t.Errorf("attempt %d reused the key of attempt %d after its context changed: %q", i, j, c.idemKey)
		}
		seen[c.idemKey] = i
	}
}

// TestCompanyResetPendingReadsAnySetValue — gc writes "true" and clears the
// flag to ""; any other set value counts as pending, the side that quotes.
func TestCompanyResetPendingReadsAnySetValue(t *testing.T) {
	for v, want := range map[string]bool{"": false, " ": false, "false": false, "true": true, "1": true, "yes": true} {
		if got := companyResetPending(v); got != want {
			t.Errorf("companyResetPending(%q) = %v, want %v", v, got, want)
		}
	}
}

// TestCompanyContextsBounded — the held contexts stay within their bound, the
// oldest evicted first, and an evicted audience loses its record (only the
// first few sessions record a line, so the record's own audience bound never
// evicts one) and starts a new one on its next read.
func TestCompanyContextsBounded(t *testing.T) {
	h, _ := companyContextHarness(t, nil)
	h.gw.contextRead = func(td TargetDelivery) (companySessionContextRead, error) {
		return companySessionContextRead{ID: "id-" + td.Session, SessionKey: "k", Epoch: "1"}, nil
	}
	const line = "1700000000.000100"
	session := func(i int) TargetDelivery { return TargetDelivery{Session: "s" + strconv.Itoa(i)} }
	for i := 0; i <= companyContextsMaxKeys; i++ {
		obs := h.gw.observeCompanyContext(session(i))
		if i < 4 {
			h.gw.recordCompanyContextLines(companySessionAudience(session(i)), obs.token, testChannelID, line)
		}
	}
	h.gw.contextsMu.Lock()
	n := len(h.gw.contexts)
	_, firstHeld := h.gw.contexts["s0"]
	h.gw.contextsMu.Unlock()
	if n > companyContextsMaxKeys || firstHeld {
		t.Fatalf("contexts held = %d (bound %d), oldest still held = %v", n, companyContextsMaxKeys, firstHeld)
	}
	if h.gw.deliveredLines.seen("s0", testChannelID, line) {
		t.Error("the evicted context kept its record")
	}
	if !h.gw.deliveredLines.seen("s1", testChannelID, line) {
		t.Error("a held context lost its record")
	}
	obs := h.gw.observeCompanyContext(session(0))
	if !obs.ok || !h.gw.recordCompanyContextLines("s0", obs.token, testChannelID, line) {
		t.Error("the evicted audience did not start a new record on its next read")
	}
}
