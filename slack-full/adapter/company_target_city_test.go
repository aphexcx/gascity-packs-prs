package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// company_target_city_test.go: two seats can be bound to sessions of one name in
// two cities. Each keeps a delivery of its own on every road that files a target:
// the first delivery, the retry after a missing session, the redrive and a group
// direct message. A target that an older adapter saved still works.

const (
	cityTestCasey   = "U0AAAAAA3"
	cityTestRequest = "req-earlier"
)

// cityGC answers for every city. posts lists "city/session" for each message
// taken; a session in gone answers 404.
type cityGC struct {
	server *httptest.Server
	mu     sync.Mutex
	gone   map[string]bool
	posts  []string
}

func newCityGC(t *testing.T, gone ...string) *cityGC {
	t.Helper()
	f := &cityGC{gone: map[string]bool{}}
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

// newCityHarness is a room of ollie, riley and casey. The adapter's own city is
// "test-city".
func newCityHarness(t *testing.T, gc *cityGC) *companyHarness {
	t.Helper()
	df := baseDirectoryFile()
	df.Agents = append(df.Agents, CompanyAgent{Name: "casey", AppID: "A0AAAAAA3", BotUserID: cityTestCasey})
	df.Rooms[0].Members = append(df.Rooms[0].Members, "casey")
	df.Rooms[0].MentionWake = append(df.Rooms[0].MentionWake, "casey")
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	gc.serve(h)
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
	}})
}

func wantStatus(t *testing.T, h *companyHarness, origin ReceiptOrigin, status string) *IngressReceipt {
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

// wantDelivered asserts that the receipt has one delivered target for each agent,
// and no other target.
func wantDelivered(t *testing.T, h *companyHarness, origin ReceiptOrigin, agents ...string) {
	t.Helper()
	var got []string
	for _, td := range wantStatus(t, h, origin, ingressStatusDelivered).Targets {
		got = append(got, td.Agent)
	}
	slices.Sort(got)
	slices.Sort(agents)
	if !slices.Equal(got, agents) {
		t.Fatalf("delivered for %v, want %v", got, agents)
	}
}

func tagBoth(t *testing.T, h *companyHarness, ts string) ReceiptOrigin {
	t.Helper()
	if _, handled := h.admitViaHandler(t, humanMessage(ts, "<@"+botOllie+"> <@"+cityTestCasey+"> morning"), 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()
	return roomOrigin(ts)
}

// TestSeatsOfOneSessionNameInTwoCitiesBothGetTheLine: bound that way from the
// start. The receipt waits for the slower one.
func TestSeatsOfOneSessionNameInTwoCitiesBothGetTheLine(t *testing.T) {
	for _, city := range []string{"", "test-city", "one"} {
		t.Run("ollie in city "+cmpOr(city, "not given"), func(t *testing.T) {
			gc := newCityGC(t, "two/pm")
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, citySeat{"pm", city}, citySeat{"pm", "two"})
			home := cmpOr(city, "test-city")

			origin := tagBoth(t, h, "1700000000.092000")
			gc.wantPosts(t, home+"/pm")
			wantStatus(t, h, origin, ingressStatusRouting)

			gc.setGone(false, "two/pm")
			h.gw.deliverReceipt(origin)
			wantDelivered(t, h, origin, "ollie", "casey")
			gc.wantPosts(t, home+"/pm", "two/pm")
		})
	}
	// A binding with no city and one that names the adapter's own are one place.
	t.Run("the own city written out is the same session", func(t *testing.T) {
		gc := newCityGC(t)
		h := newCityHarness(t, gc)
		bindCitySeats(t, h, citySeat{"pm", ""}, citySeat{"pm", "test-city"})
		wantStatus(t, h, tagBoth(t, h, "1700000000.092100"), ingressStatusDelivered)
		gc.wantPosts(t, "test-city/pm")
	})
}

// TestRetryFollowsABindingByNameAndCity: ollie's session is gone, and ollie is
// bound to another one: of the name that casey's has in another city, or of its own
// name in another city.
func TestRetryFollowsABindingByNameAndCity(t *testing.T) {
	casey := citySeat{"pm", "two"}
	for _, tc := range []struct {
		name     string
		was, now citySeat
	}{
		{"beside casey's of that name in another city", citySeat{"ollie-old", ""}, citySeat{"pm", ""}},
		{"the own city written out", citySeat{"ollie-old", ""}, citySeat{"pm", "test-city"}},
		{"in a third city", citySeat{"ollie-old", ""}, citySeat{"pm", "one"}},
		{"the same name in another city", citySeat{"pm", ""}, citySeat{"pm", "one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newCityGC(t, "test-city/"+tc.was.session)
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, tc.was, casey)
			origin := tagBoth(t, h, "1700000000.093000")
			gc.wantPosts(t, "two/pm")
			wantStatus(t, h, origin, ingressStatusRouting)

			gc.setGone(false, "test-city/"+tc.was.session) // to show that nothing is posted there
			gc.setGone(true, "test-city/ollie-old")
			gc.setGone(tc.now.city != "" && tc.now.city != "test-city", "test-city/pm")
			bindCitySeats(t, h, tc.now, casey)
			h.gw.deliverReceipt(origin)
			h.gw.deliverReceipt(origin)
			wantDelivered(t, h, origin, "ollie", "casey")
			gc.wantPosts(t, "two/pm", cmpOr(tc.now.city, "test-city")+"/"+tc.now.session)
		})
	}
}

// oldTarget files a target as an adapter from before this change saved it: under
// the session name alone, whatever the city.
func oldTarget(targets map[string]TargetDelivery, agent string, at citySeat, status string) {
	targets["s\x00"+at.session] = TargetDelivery{
		Session: at.session, City: at.city, Agent: agent, Kind: wakeKindTargeted, Status: status,
		IdempotencyKey: "ingress:saved:target:" + at.session,
	}
}

// TestTargetSavedUnderTheOldKeyStillWorks: casey's target in city two was saved
// under the session name alone, and ollie is then bound to that name in the
// adapter's own city. A delivered or accepted target is not posted again, a pending
// one still ends, and ollie's is not lost.
func TestTargetSavedUnderTheOldKeyStillWorks(t *testing.T) {
	const own, two = "test-city/pm", "two/pm"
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
			bindCitySeats(t, h, citySeat{"pm", ""}, citySeat{"pm", "two"})
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", citySeat{"ollie-old", ""}, companyTargetPending)
			oldTarget(targets, "casey", citySeat{"pm", "two"}, tc.status)
			saved := targets["s\x00pm"]
			saved.RequestID = tc.request
			targets["s\x00pm"] = saved
			r := admitTargetsReceipt(t, h, "1700000000.094000", targets)
			for range 3 {
				h.gw.deliverReceipt(r.Origin)
			}
			wantDelivered(t, h, r.Origin, "ollie", "casey")
			gc.wantPosts(t, tc.posts...)
		})
	}
}

// TestOldKeyReadAgainAfterAStaleWrite: another writer advances the receipt before
// the pass's last commit, which starts over from the copy on disk. That copy still
// has the old key, and no second target is left waiting.
func TestOldKeyReadAgainAfterAStaleWrite(t *testing.T) {
	gc := newCityGC(t)
	h := newCityHarness(t, gc)
	bindCitySeats(t, h, citySeat{"ollie-main", ""}, citySeat{"pm", "two"})
	targets := map[string]TargetDelivery{}
	oldTarget(targets, "casey", citySeat{"pm", "two"}, companyTargetPending)
	r := admitTargetsReceipt(t, h, "1700000000.094100", targets)
	r.Hydration = json.RawMessage(`{}`)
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
		if _, old := disk.Targets["s\x00pm"]; !old {
			t.Errorf("the copy on disk has no old key any more: %+v", disk.Targets)
		}
		if err := h.gw.store().Update(disk); err != nil {
			t.Error(err)
		}
	}
	h.gw.deliverReceipt(r.Origin)
	wantDelivered(t, h, r.Origin, "casey")
	gc.wantPosts(t, "two/pm")
}

// TestRedriveKeepsEverySeatsTarget: the operator's redrive moves failed targets to
// the sessions that are bound now. None of them writes over another seat's of the
// same name in another city, nor two that changed places over each other.
func TestRedriveKeepsEverySeatsTarget(t *testing.T) {
	const failed, delivered = companyTargetFailed, companyTargetDelivered
	pm := func(city string) citySeat { return citySeat{"pm", city} }
	for _, tc := range []struct {
		name               string
		ollieWas, ollieNow citySeat
		caseyWas, caseyNow citySeat
		caseyStatus        string
		posts              []string
	}{
		{"beside a delivered one", citySeat{"ollie-old", ""}, pm(""), pm("two"), pm("two"), delivered, []string{"test-city/pm"}},
		{"beside a failed one", citySeat{"ollie-old", ""}, pm("one"), pm("two"), pm("two"), failed, []string{"one/pm", "two/pm"}},
		{"two that changed places", citySeat{"desk", ""}, pm("two"), pm("two"), citySeat{"desk", ""}, failed, []string{"test-city/desk", "two/pm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc := newCityGC(t)
			h := newCityHarness(t, gc)
			bindCitySeats(t, h, tc.ollieNow, tc.caseyNow)
			targets := map[string]TargetDelivery{}
			oldTarget(targets, "ollie", tc.ollieWas, failed)
			oldTarget(targets, "casey", tc.caseyWas, tc.caseyStatus)
			r := admitTargetsReceipt(t, h, "1700000000.095000", targets)
			if code, out := doRedrive(t, h, map[string]any{"receipt": r.ID, "include_failed": true}); code != http.StatusOK {
				t.Fatalf("redrive HTTP %d: %+v", code, out)
			}
			h.wait()
			h.gw.deliverReceipt(r.Origin)
			wantDelivered(t, h, r.Origin, "ollie", "casey")
			gc.wantPosts(t, tc.posts...)
		})
	}
}

// TestGroupMessageToOneSessionNameInTwoCities: the same for the agents tagged in a
// group direct message.
func TestGroupMessageToOneSessionNameInTwoCities(t *testing.T) {
	gc := newCityGC(t)
	h, _, _, _ := setupMpim(t)
	gc.serve(h)
	h.gw.dmBindStore = loadDMBindingsStore(t, h, dmBindingsFile{SchemaVersion: 1, DMBindings: []DMBinding{
		{Agent: "ollie", Session: "pm"},
		{Agent: "riley", Session: "pm", City: "two"},
	}})
	if err := os.WriteFile(filepath.Join(h.gw.secretsDir, "bot-token-riley.txt"), []byte("made-up"), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := "1700000000.096000"
	if _, handled := admitMpimViaHandler(t, h, mpimMessage("U0HUMAN01", ts, "<@"+botOllie+"> <@"+botRiley+"> hi"), ollieAppID, 0); !handled {
		t.Fatal("not handled")
	}
	h.wait()
	h.gw.deliverReceipt(mpimOrigin(ts))
	wantDelivered(t, h, mpimOrigin(ts), "ollie", "riley")
	gc.wantPosts(t, "test-city/pm", "two/pm")
}
