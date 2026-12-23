package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Two seats can be bound to sessions of the same name in two cities. These
// tests pin that each keeps a delivery of its own on every road that files a
// target: routing, self-heal, redrive and group direct messages.

const (
	cityTestCasey    = "U0AAAAAA3"
	cityTestCaseyApp = "A0AAAAAA3"
	cityTestRequest  = "req-earlier"
)

// cityGC answers for every city. posts lists "city/session" per message taken;
// a session in gone answers 404.
type cityGC struct {
	server *httptest.Server
	mu     sync.Mutex
	gone   map[string]bool
	posts  []string
	idem   map[string]string // the last Idempotency-Key a session was sent
}

func newCityGC(t *testing.T, gone ...string) *cityGC {
	t.Helper()
	f := &cityGC{gone: map[string]bool{}, idem: map[string]string{}}
	f.setGone(true, gone...)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":%q,\"payload\":{\"request_id\":%q}}\n\n", companyAsyncSuccessEvent, cityTestRequest)
			return
		}
		// v0/city/{city}/session/{session}/messages
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) != 6 || parts[3] != "session" || parts[5] != "messages" {
			w.WriteHeader(http.StatusAccepted) // a session create or wake
			return
		}
		place := parts[2] + "/" + parts[4]
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.gone[place] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.posts = append(f.posts, place)
		f.idem[place] = r.Header.Get("Idempotency-Key")
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *cityGC) setGone(gone bool, places ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range places {
		f.gone[p] = gone
	}
}

func (f *cityGC) wantPosts(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	got := slices.Sorted(slices.Values(f.posts))
	f.mu.Unlock()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("messages posted to %v, want %v", got, want)
	}
}

func (f *cityGC) serve(h *companyHarness) {
	h.gw.cfg.gcAPIBase = f.server.URL
	h.gw.cfg.companyCityAPIs = map[string]string{"one": f.server.URL, "two": f.server.URL}
}

// newCityHarness is a room of ollie, riley and casey; riley's posts resolve.
// The adapter's own city is "test-city".
func newCityHarness(t *testing.T, gc *cityGC) *companyHarness {
	t.Helper()
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "casey", AppID: cityTestCaseyApp, BotUserID: cityTestCasey})
	df.Rooms[0].Members = append(df.Rooms[0].Members, "casey")
	df.Rooms[0].MentionWake = append(df.Rooms[0].MentionWake, "casey")
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	gc.serve(h)
	h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{
		"B0RILEY": {UserID: botRiley, AppID: "A0AAAAAA2"},
	}}
	h.openBarrier()
	return h
}

// citySeat is a binding's session and city.
type citySeat struct{ session, city string }

func bindCitySeats(t *testing.T, h *companyHarness, ollie, casey citySeat) {
	t.Helper()
	reloadRoomBindings(t, h, companyBindingsFile{SchemaVersion: 1, Bindings: []CompanyBinding{
		{Room: "orchestrator-team", Agent: "ollie", Session: ollie.session, City: ollie.city},
		{Room: "orchestrator-team", Agent: "casey", Session: casey.session, City: casey.city},
		{Room: "orchestrator-team", Agent: "riley", Session: "riley-main"},
	}})
}

func wantReceipt(t *testing.T, h *companyHarness, origin ReceiptOrigin, status string) *IngressReceipt {
	t.Helper()
	r, err := h.gw.store().Get(origin)
	if err != nil || r == nil {
		t.Fatalf("receipt = %v, err = %v", r, err)
	}
	if r.Status != status {
		t.Fatalf("receipt status = %q, want %q; targets %+v", r.Status, status, r.Targets)
	}
	return r
}

func wantDelivered(t *testing.T, h *companyHarness, origin ReceiptOrigin, agents ...string) *IngressReceipt {
	t.Helper()
	r := wantReceipt(t, h, origin, ingressStatusDelivered)
	var got []string
	for _, td := range r.Targets {
		if td.Status == companyTargetDelivered {
			got = append(got, td.Agent)
		}
	}
	slices.Sort(got)
	slices.Sort(agents)
	if !slices.Equal(got, agents) {
		t.Fatalf("delivered for %v, want %v; targets %+v", got, agents, r.Targets)
	}
	return r
}

// TestCompanyReboundSeatBesideTheSameNameInAnotherCity: casey has the message
// in city two. ollie's old session is gone, and ollie is bound to a session
// with the name of casey's in another city. ollie gets the message too, and the
// receipt is delivered only then.
func TestCompanyReboundSeatBesideTheSameNameInAnotherCity(t *testing.T) {
	posts := []struct {
		name, ts, kind string
		metadata       json.RawMessage
	}{
		{"result", resultTS, wakeKindPeerResult, resultMetadata(fixtureNonce, delegationTS)},
		{"delegation", "1700000000.000700", wakeKindPeerDelegation, json.RawMessage(
			`{"event_type":"gc_delegation","event_payload":{"v":1,"nonce":"n","root_ts":"` + humanRootTS + `","requester":"riley","target":"ollie"}}`)},
	}
	for _, post := range posts {
		for _, city := range []string{"", "test-city", "one"} {
			t.Run(post.name+" to city "+city, func(t *testing.T) {
				gc := newCityGC(t, "test-city/ollie-old")
				h := newCityHarness(t, gc)
				writeHarnessRecord(t, h, pendingRecord(delegationTS))
				casey := citySeat{"teams.pm", "two"}
				bindCitySeats(t, h, citySeat{"ollie-old", ""}, casey)

				origin := roomOrigin(post.ts)
				ev := botEvent("B0RILEY", botRiley, "A0AAAAAA2", post.ts, humanRootTS,
					"<@"+botOllie+"> here it is, cc <@"+cityTestCasey+">", post.metadata)
				if _, handled := h.admitViaHandler(t, ev, 0); !handled {
					t.Fatal("not handled")
				}
				h.wait()
				gc.wantPosts(t, "two/teams.pm")
				wantReceipt(t, h, origin, ingressStatusRouting)

				bindCitySeats(t, h, citySeat{"teams.pm", city}, casey)
				h.gw.deliverReceipt(origin)
				wantReceipt(t, h, origin, ingressStatusRouting)
				h.gw.deliverReceipt(origin)

				r := wantDelivered(t, h, origin, "ollie", "casey")
				home := city
				if home == "" {
					home = "test-city"
				}
				gc.wantPosts(t, "two/teams.pm", home+"/teams.pm")
				for _, td := range r.Targets {
					if want := map[string]string{"ollie": post.kind, "casey": wakeKindPeerInput}[td.Agent]; td.Kind != want {
						t.Errorf("%s woke as %s, want %s", td.Agent, td.Kind, want)
					}
				}
			})
		}
	}
}

// TestCompanySeatsBoundToOneNameInTwoCities: bound that way from the start,
// both seats get the message, and the receipt waits for the slower one.
func TestCompanySeatsBoundToOneNameInTwoCities(t *testing.T) {
	for _, city := range []string{"", "test-city", "one"} {
		t.Run("ollie in city "+city, func(t *testing.T) {
			gc := newCityGC(t, "two/teams.pm")
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"teams.pm", city}, citySeat{"teams.pm", "two"})
			home := city
			if home == "" {
				home = "test-city"
			}

			origin := roomOrigin("1700000000.092000")
			if _, handled := h.admitViaHandler(t, humanMessage(origin.TS, "<@"+botOllie+"> <@"+cityTestCasey+"> morning"), 0); !handled {
				t.Fatal("not handled")
			}
			h.wait()
			gc.wantPosts(t, home+"/teams.pm")
			wantReceipt(t, h, origin, ingressStatusRouting)

			gc.setGone(false, "two/teams.pm")
			h.gw.deliverReceipt(origin)
			r := wantDelivered(t, h, origin, "ollie", "casey")
			gc.wantPosts(t, home+"/teams.pm", "two/teams.pm")
			for place, key := range gc.idem {
				if want := companyIdempotencyKey(r.ID, "teams.pm"); key != want {
					t.Errorf("Idempotency-Key for %s = %q, want %q", place, key, want)
				}
			}
		})
	}
}

// TestCompanyOwnCityWrittenOutIsOneSession: a binding with no city and one that
// names the adapter's own city are the same place, so one message is posted.
func TestCompanyOwnCityWrittenOutIsOneSession(t *testing.T) {
	for _, cities := range [][2]string{{"", "test-city"}, {"test-city", ""}} {
		t.Run(fmt.Sprintf("%q and %q", cities[0], cities[1]), func(t *testing.T) {
			gc := newCityGC(t)
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"teams.pm", cities[0]}, citySeat{"teams.pm", cities[1]})
			origin := roomOrigin("1700000000.092100")
			if _, handled := h.admitViaHandler(t, humanMessage(origin.TS, "<@"+botOllie+"> <@"+cityTestCasey+"> morning"), 0); !handled {
				t.Fatal("not handled")
			}
			h.wait()
			h.gw.deliverReceipt(origin)
			wantReceipt(t, h, origin, ingressStatusDelivered)
			gc.wantPosts(t, "test-city/teams.pm")
		})
	}
}

// oldTarget files a target the way an adapter from before this change saved it:
// under the session name alone, whatever the city.
func oldTarget(targets map[string]TargetDelivery, agent string, at citySeat, status string) {
	targets["s\x00"+at.session] = TargetDelivery{
		Session: at.session, City: at.city, Agent: agent, Kind: wakeKindTargeted, Status: status,
		IdempotencyKey: "ingress:saved:target:" + at.session,
	}
}

// TestCompanyRebindOntoADeliveredSessionPostsOnce: ollie is rebound to casey's
// own session while casey's delivery settles. Targets are walked in random
// order, so many receipts are tried.
func TestCompanyRebindOntoADeliveredSessionPostsOnce(t *testing.T) {
	gc := newCityGC(t, "test-city/ollie-old")
	h := newCityHarness(t, gc)
	bindCitySeats(t, h, citySeat{"teams.pm", "test-city"}, citySeat{"teams.pm", ""})
	var want []string
	for i := range 10 {
		targets := map[string]TargetDelivery{}
		oldTarget(targets, "ollie", citySeat{"ollie-old", ""}, companyTargetPending)
		oldTarget(targets, "casey", citySeat{"teams.pm", ""}, companyTargetPending)
		r := admitTargetsReceipt(t, h, fmt.Sprintf("1700000000.0930%02d", i), targets)
		for range 3 {
			h.gw.deliverReceipt(r.Origin)
		}
		wantReceipt(t, h, r.Origin, ingressStatusDelivered)
		want = append(want, "test-city/teams.pm")
	}
	gc.wantPosts(t, want...)
}

// TestCompanyReceiptSavedUnderTheOldKey: casey's target in city two was saved
// under the session name alone, and ollie is then bound to that name in the
// adapter's own city. A delivered or accepted target is not posted again, a
// pending one still ends, and ollie's is not lost.
func TestCompanyReceiptSavedUnderTheOldKey(t *testing.T) {
	const own, two = "test-city/teams.pm", "two/teams.pm"
	for _, tc := range []struct {
		name, status, request string
		posts                 []string
	}{
		{"delivered", companyTargetDelivered, "", []string{own}},
		{"pending", companyTargetPending, "", []string{own, two}},
		{"accepted", companyTargetPending, cityTestRequest, []string{own}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newCityGC(t, "test-city/ollie-old")
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"teams.pm", ""}, citySeat{"teams.pm", "two"})
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", citySeat{"ollie-old", ""}, companyTargetPending)
			oldTarget(targets, "casey", citySeat{"teams.pm", "two"}, tc.status)
			saved := targets["s\x00teams.pm"]
			saved.RequestID = tc.request
			targets["s\x00teams.pm"] = saved
			r := admitTargetsReceipt(t, h, "1700000000.094000", targets)
			for range 3 {
				h.gw.deliverReceipt(r.Origin)
			}
			wantDelivered(t, h, r.Origin, "ollie", "casey")
			gc.wantPosts(t, tc.posts...)
		})
	}
}

// TestCompanyOldKeyReadAgainAfterAStaleWrite: another writer advances the
// receipt between the post and the finalize commit, so the commit starts over
// from the copy on disk, which still has the old key. That commit settles the
// receipt: no second target is left waiting.
func TestCompanyOldKeyReadAgainAfterAStaleWrite(t *testing.T) {
	gc := newCityGC(t)
	h := newCityHarness(t, gc)
	bindCitySeats(t, h, citySeat{"ollie-main", ""}, citySeat{"teams.pm", "two"})
	targets := map[string]TargetDelivery{}
	oldTarget(targets, "casey", citySeat{"teams.pm", "two"}, companyTargetPending)
	r := admitTargetsReceipt(t, h, "1700000000.094100", targets)
	r.Hydration = json.RawMessage(`{}`) // frozen already: finalize is the first commit
	if err := h.gw.store().Update(r); err != nil {
		t.Fatal(err)
	}
	raced := false
	h.gw.beforeReceiptUpdate = func() {
		if raced {
			return
		}
		raced = true
		disk, err := h.gw.store().Get(r.Origin)
		if err != nil {
			t.Error(err)
			return
		}
		if _, old := disk.Targets["s\x00teams.pm"]; !old {
			t.Errorf("the copy on disk lost its old key before finalize: %+v", disk.Targets)
		}
		if err := h.gw.store().Update(disk); err != nil {
			t.Error(err)
		}
	}
	h.gw.deliverReceipt(r.Origin)
	if !raced {
		t.Fatal("no commit was raced")
	}
	if r := wantDelivered(t, h, r.Origin, "casey"); len(r.Targets) != 1 {
		t.Errorf("targets = %+v, want one", r.Targets)
	}
	gc.wantPosts(t, "two/teams.pm")
}

// TestCompanyRedriveKeepsEverySeatsTarget: the operator's redrive moves failed
// targets to the sessions bound now. None of them writes over another seat's.
func TestCompanyRedriveKeepsEverySeatsTarget(t *testing.T) {
	const failed, delivered = companyTargetFailed, companyTargetDelivered
	for _, tc := range []struct {
		name                 string
		ollieWas, ollieNow   citySeat
		caseyWas, caseyNow   citySeat
		caseyStatus          string
		posts, deliveredWith []string
	}{
		{
			"beside a delivered seat of that name in another city",
			citySeat{"ollie-old", ""}, citySeat{"teams.pm", ""}, citySeat{"teams.pm", "two"}, citySeat{"teams.pm", "two"}, delivered,
			[]string{"test-city/teams.pm"}, []string{"ollie", "casey"},
		},
		{
			"beside a failed seat of that name in another city",
			citySeat{"ollie-old", ""}, citySeat{"teams.pm", "one"}, citySeat{"teams.pm", "two"}, citySeat{"teams.pm", "two"}, failed,
			[]string{"one/teams.pm", "two/teams.pm"}, []string{"ollie", "casey"},
		},
		{
			"two failed seats that changed places",
			citySeat{"desk-a", ""}, citySeat{"desk-b", ""}, citySeat{"desk-b", ""}, citySeat{"desk-a", ""}, failed,
			[]string{"test-city/desk-a", "test-city/desk-b"}, []string{"ollie", "casey"},
		},
		{
			"onto a session that has the message",
			citySeat{"ollie-old", ""}, citySeat{"teams.pm", "test-city"}, citySeat{"teams.pm", ""}, citySeat{"teams.pm", ""}, delivered,
			nil, []string{"casey"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newCityGC(t, "test-city/ollie-old")
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, tc.ollieNow, tc.caseyNow)
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", tc.ollieWas, failed)
			oldTarget(targets, "casey", tc.caseyWas, tc.caseyStatus)
			r := admitTargetsReceipt(t, h, "1700000000.095000", targets)
			if code, out := doRedrive(t, h, map[string]any{"receipt": r.ID, "include_failed": true}); code != http.StatusOK {
				t.Fatalf("redrive HTTP %d: %+v", code, out)
			} else {
				// The answer names the sessions that are posted to, and no other.
				want := map[string]bool{}
				for _, post := range tc.posts {
					want[filepath.Base(post)] = true
				}
				if got := resetTargetSet(out); !maps.Equal(got, want) {
					t.Errorf("reset_targets = %v, want %v", got, want)
				}
			}
			h.wait()
			h.gw.deliverReceipt(r.Origin)
			wantDelivered(t, h, r.Origin, tc.deliveredWith...)
			gc.wantPosts(t, tc.posts...)
		})
	}
}

// TestCompanyRedriveKeepsASeatItWasNotAskedToReset: ollie is bound now to the
// session casey's failed target names, and casey to another. A redrive that
// leaves casey out delivers ollie's; casey's still stands as failed, and a
// later redrive finds where casey is bound.
func TestCompanyRedriveKeepsASeatItWasNotAskedToReset(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"exhausted":       {},
		"not in --target": {"targets": []string{"desk-a"}, "include_failed": true},
	} {
		t.Run(name, func(t *testing.T) {
			gc := newCityGC(t)
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"desk-b", ""}, citySeat{"desk-c", ""})
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", citySeat{"desk-a", ""}, companyTargetFailed)
			oldTarget(targets, "casey", citySeat{"desk-b", ""}, companyTargetFailed)
			casey := targets["s\x00desk-b"]
			casey.Attempts, casey.Detail = companyMaxDeliveryAttempts, companyReasonAttemptsExhausted+" after 12 attempts"
			targets["s\x00desk-b"] = casey
			r := admitTargetsReceipt(t, h, "1700000000.095100", targets)

			body["receipt"] = r.ID
			if code, out := doRedrive(t, h, body); code != http.StatusOK || !maps.Equal(resetTargetSet(out), map[string]bool{"desk-b": true}) {
				t.Fatalf("redrive HTTP %d: %+v", code, out)
			}
			h.wait()
			gc.wantPosts(t, "test-city/desk-b")
			got := map[string]string{}
			for _, td := range wantReceipt(t, h, r.Origin, ingressStatusFailed).Targets {
				got[td.Agent] = td.Status
			}
			if want := map[string]string{"ollie": companyTargetDelivered, "casey": companyTargetFailed}; !maps.Equal(got, want) {
				t.Fatalf("targets = %v, want %v", got, want)
			}

			// casey's attempts ran out, so casey still needs include_failed.
			if code, out := doRedrive(t, h, map[string]any{"receipt": r.ID}); code != http.StatusOK || len(resetTargetSet(out)) != 0 {
				t.Fatalf("second redrive HTTP %d: %+v, want nothing reset", code, out)
			}
			if code, out := doRedrive(t, h, map[string]any{"receipt": r.ID, "include_failed": true}); code != http.StatusOK {
				t.Fatalf("third redrive HTTP %d: %+v", code, out)
			}
			h.wait()
			wantDelivered(t, h, r.Origin, "ollie", "casey")
			gc.wantPosts(t, "test-city/desk-b", "test-city/desk-c")
		})
	}
}

// TestCompanyRedriveStillRefusesForAnUnboundSeat: the only seat with a binding
// is bound to a session that has the message, so nothing is reset, and casey
// has no binding. The operator gets the refusal that names casey.
func TestCompanyRedriveStillRefusesForAnUnboundSeat(t *testing.T) {
	gc := newCityGC(t)
	h := newCityHarness(t, gc)
	reloadRoomBindings(t, h, roomBinding("desk-b"))
	targets := map[string]TargetDelivery{
		companyUnboundTargetKeyPrefix + "casey": {Agent: "casey", Kind: wakeKindTargeted, Status: companyTargetFailed},
	}
	oldTarget(targets, "ollie", citySeat{"desk-a", ""}, companyTargetFailed)
	oldTarget(targets, "riley", citySeat{"desk-b", ""}, companyTargetDelivered)
	r := admitTargetsReceipt(t, h, "1700000000.095300", targets)
	code, out := doRedrive(t, h, map[string]any{"receipt": r.ID})
	if left, _ := out["unresolvable"].([]any); code != http.StatusUnprocessableEntity || len(left) != 1 || left[0] != "casey" {
		t.Fatalf("redrive HTTP %d: %+v, want 422 naming casey", code, out)
	}
	gc.wantPosts(t)
}

// TestCompanySeatWaitsForTheTargetOnItsNewSession: ollie's old session is gone
// and ollie is bound to the session casey's target names, while casey's is not
// delivered. ollie's target waits as it is, in a retry and in a redrive: moved
// now, it would be lost if casey's then failed or followed casey elsewhere.
func TestCompanySeatWaitsForTheTargetOnItsNewSession(t *testing.T) {
	for i, status := range []string{companyTargetPending, companyTargetPending, companyTargetPending, companyTargetFailed} {
		t.Run(fmt.Sprintf("ollie %s %d", status, i), func(t *testing.T) {
			gc := newCityGC(t, "test-city/ollie-old")
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"desk-b", ""}, citySeat{"desk-c", ""})
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", citySeat{"ollie-old", ""}, status)
			oldTarget(targets, "casey", citySeat{"desk-b", ""}, companyTargetPending)
			casey := targets["s\x00desk-b"]
			casey.Attempts = companyMaxDeliveryAttempts // the next pass fails it
			targets["s\x00desk-b"] = casey
			r := admitTargetsReceipt(t, h, "1700000000.095200", targets)

			redrive := map[string]any{"receipt": r.ID, "include_failed": true}
			if status == companyTargetFailed {
				if code, out := doRedrive(t, h, redrive); code != http.StatusOK || len(resetTargetSet(out)) != 0 {
					t.Fatalf("redrive HTTP %d: %+v, want nothing reset", code, out)
				}
			}
			h.gw.deliverReceipt(r.Origin)
			gc.wantPosts(t)

			if code, out := doRedrive(t, h, redrive); code != http.StatusOK {
				t.Fatalf("redrive HTTP %d: %+v", code, out)
			}
			h.wait()
			for range 2 {
				h.gw.deliverReceipt(r.Origin)
			}
			wantDelivered(t, h, r.Origin, "ollie", "casey")
			gc.wantPosts(t, "test-city/desk-b", "test-city/desk-c")
		})
	}
}

// TestCompanyGroupMessageToOneNameInTwoCities: the same two rules for the
// agents tagged in a group direct message.
func TestCompanyGroupMessageToOneNameInTwoCities(t *testing.T) {
	for _, tc := range []struct {
		city  string
		posts []string
	}{
		{"two", []string{"test-city/teams.pm", "two/teams.pm"}},
		{"test-city", []string{"test-city/teams.pm"}},
	} {
		t.Run("riley in city "+tc.city, func(t *testing.T) {
			gc := newCityGC(t)
			h, _, _, _ := setupMpim(t)
			gc.serve(h)
			h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{
				{Agent: "ollie", Session: "teams.pm"},
				{Agent: "riley", Session: "teams.pm", City: tc.city},
			}})
			if err := os.WriteFile(filepath.Join(h.gw.secretsDir, "bot-token-riley.txt"), []byte("xoxb-riley"), 0o600); err != nil {
				t.Fatal(err)
			}
			ts := "1700000000.096000"
			ev := mpimMessage("U0HUMAN01", ts, "<@"+botOllie+"> <@"+botRiley+"> hi")
			if _, handled := admitMpimViaHandler(t, h, ev, ollieAppID, 0); !handled {
				t.Fatal("not handled")
			}
			h.wait()
			h.gw.deliverReceipt(mpimOrigin(ts))
			wantReceipt(t, h, mpimOrigin(ts), ingressStatusDelivered)
			gc.wantPosts(t, tc.posts...)
		})
	}
}

// TestCompanyRebindToTheSameNameInAnotherCity: the session name stays and only
// the city changes. The held delivery follows the binding, in a room and in a
// direct message.
func TestCompanyRebindToTheSameNameInAnotherCity(t *testing.T) {
	const ts = "1700000000.097000"
	t.Run("room", func(t *testing.T) {
		gc := newCityGC(t, "two/teams.pm")
		h := newCityHarness(t, gc)
		casey := citySeat{"casey-main", ""}
		bindCitySeats(t, h, citySeat{"teams.pm", "two"}, casey)
		if _, handled := h.admitViaHandler(t, humanMessage(ts, "<@"+botOllie+"> morning"), 0); !handled {
			t.Fatal("not handled")
		}
		h.wait()
		wantReceipt(t, h, roomOrigin(ts), ingressStatusRouting)
		bindCitySeats(t, h, citySeat{"teams.pm", ""}, casey)
		h.gw.deliverReceipt(roomOrigin(ts))
		h.gw.deliverReceipt(roomOrigin(ts))
		wantDelivered(t, h, roomOrigin(ts), "ollie")
		gc.wantPosts(t, "test-city/teams.pm")
	})
	t.Run("direct message", func(t *testing.T) {
		gc := newCityGC(t, "test-city/teams.pm")
		h, _, _ := setupDM(t)
		gc.serve(h)
		bind := func(city string) {
			h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{
				SchemaVersion: 1,
				DMBindings:    []DMBinding{{Agent: "ollie", Session: "teams.pm", City: city}},
			})
		}
		bind("")
		if _, handled := admitDMViaHandler(t, h, dmMessage("U0HUMAN01", ts, "hi"), ollieAppID, 0); !handled {
			t.Fatal("not handled")
		}
		h.wait()
		wantReceipt(t, h, dmOrigin(ts), ingressStatusRouting)
		bind("two")
		h.gw.deliverReceipt(dmOrigin(ts))
		h.gw.deliverReceipt(dmOrigin(ts))
		wantDelivered(t, h, dmOrigin(ts), "ollie")
		gc.wantPosts(t, "two/teams.pm")
	})
}
