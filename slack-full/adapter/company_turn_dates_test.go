package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// company_turn_dates_test.go: a command that names no room refuses when lines of
// more than one were tried or reached the session in the last 4 hours
// (gp-0c48l). It asks the turn records and the mention-only lane's records, so
// each says when its line was last tried, and when it arrived.

const (
	turnTrySession = "ollie-main"
	turnTrySeat    = "seat_channel/" + turnTrySession
	turnTryDM      = "dm/" + turnTrySession
)

type turnTryHarness struct {
	*personRetryHarness
	t  *testing.T
	gc *pasteGC
}

// newTurnTryHarness is one seat whose room lines, channel lines and direct
// messages all wake the same session. gc refuses the posts named in refused.
func newTurnTryHarness(t *testing.T, refused ...int) *turnTryHarness {
	t.Helper()
	no := map[int]bool{}
	for _, n := range refused {
		no[n] = true
	}
	gc, srv := newPasteGC(t, func(n int, _, _ string) string {
		if no[n] {
			return refusedHooksRunning
		}
		return ""
	})
	h := &turnTryHarness{newPersonRetryHarness(t, srv.URL, gc), t, gc}
	h.gw.after = noTimer // the test makes every next try
	h.gw.agentApps = loadAgentAppsStore(t, h.companyHarness, baseAgentAppsFile())
	h.gw.dmBindStore = loadDMBindingsStore(t, h.companyHarness, dmBindingsFile{
		SchemaVersion: 1, DMBindings: []DMBinding{{Agent: "ollie", Session: turnTrySession}}})
	h.gw.secretsDir = writeTokenFile(t, "ollie", "xoxb-ollie", 0o700, 0o600)
	h.gw.hydrateDM = func(string, CompanyMessage) companyHydration {
		return companyHydration{RootProvenance: companyRootProvenanceVerified, ContextStatus: companyContextAvailable}
	}
	return h
}

// hears sends one line of a person by the given road, written now, and returns
// its ts.
func (h *turnTryHarness) hears(pointer, channel string) string {
	h.t.Helper()
	ts := slackTSFromTime(h.now())
	switch pointer {
	case turnTrySeat:
		sendSeatLine(h.t, h.companyHarness, ollieAppID, seatLine(channel, ts, "is the report ready?"))
	case turnTryDM:
		var w *httptest.ResponseRecorder
		w, handled := admitDMViaHandler(h.t, h.companyHarness, dmMessage(seatHumanUser, ts, "is the report ready?"), ollieAppID, 0)
		mustOwn(h.t, w, handled)
		h.wait()
	default:
		h.say(h.t, "is the report ready?")
	}
	return ts
}

// record finds the turn record of a line, and the time of its file.
func (h *turnTryHarness) record(ts string) (turn companyCurrentTurn, dated time.Time) {
	h.t.Helper()
	files, _ := filepath.Glob(filepath.Join(h.turnsDir, "by-ref", "gct-*.json"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal(data, &turn); err != nil {
			h.t.Fatal(err)
		}
		if turn.TS != ts {
			continue
		}
		info, err := os.Stat(file)
		if err != nil {
			h.t.Fatal(err)
		}
		return turn, info.ModTime()
	}
	h.t.Fatalf("no turn record of line %s", ts)
	return
}

func (h *turnTryHarness) wantDate(when, ts string, first, last time.Time) {
	h.t.Helper()
	turn, dated := h.record(ts)
	if !dated.Truncate(time.Second).Equal(last.Truncate(time.Second)) {
		h.t.Errorf("%s: the record is of %s, want %s", when, dated.UTC(), last.UTC())
	}
	if want := first.UTC().Format(time.RFC3339); turn.DeliveredAt != want {
		h.t.Errorf("%s: the record says %s, want its first try %s", when, turn.DeliveredAt, want)
	}
}

// Every road keeps its records alike.
var turnTryRoads = map[string]struct{ pointer, channel string }{
	"a channel of the seat's own app": {turnTrySeat, seatOpenChannel},
	"a directory room":                {turnTrySession, testChannelID},
	"a direct message":                {turnTryDM, testDMChannel},
}

// gc can refuse a line for a while and take it then: the record goes along with
// each try, also while the session does not have the line.
func TestTurnRecordIsDatedByEachTry(t *testing.T) {
	for name, road := range turnTryRoads {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t, 1, 2)
			// While gc has a post, the session may read the line already.
			answer := h.gc.refuse
			h.gc.refuse = func(n int, session, body string) string {
				files, _ := filepath.Glob(filepath.Join(h.turnsDir, "by-ref", "gct-*.json"))
				if len(files) != 1 {
					t.Errorf("post %d: %d turn records, want 1", n, len(files))
				} else if info, err := os.Stat(files[0]); err != nil || h.now().Sub(info.ModTime()) >= time.Second {
					t.Errorf("post %d at %s: the record is of %s (%v)", n, h.now(), info.ModTime(), err)
				}
				return answer(n, session, body)
			}
			first := h.now()
			ts := h.hears(road.pointer, road.channel)
			h.wantDate("refused", ts, first, first)
			for i, when := range []string{"refused again", "landed"} {
				h.sweepAfter(30 * time.Second)
				h.wantDate(when, ts, first, first.Add(time.Duration(i+1)*30*time.Second))
			}
			p := readPointer(t, h.companyHarness, road.pointer)
			if want := h.now().UTC().Format(time.RFC3339); p.TS != ts || p.DeliveredAt != want {
				t.Errorf("the pointer names line %s of %s, want line %s of %s", p.TS, p.DeliveredAt, ts, want)
			}
			h.sweepAfter(time.Hour)
			h.wantDate("an hour after it landed", ts, first, first.Add(time.Minute))
		})
	}
}

// A line that gc typed behind a running turn is read when that turn ends. Until
// then the adapter looks for it, and it can arrive hours after the post.
func TestTurnRecordOfALineBehindARunningTurnIsDatedUntilItIsRead(t *testing.T) {
	for name, road := range turnTryRoads {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t)
			typedOnly(h.gc)
			h.gc.working = true
			first := h.now()
			ts := h.hears(road.pointer, road.channel)
			for i := 0; i < 45; i++ {
				h.sweepAfter(time.Minute)
				if _, dated := h.record(ts); h.now().Sub(dated) > 10*time.Minute {
					t.Fatalf("after %d minutes in the queue the record is of %s, %s ago", i+1, dated.UTC(), h.now().Sub(dated))
				}
			}
			h.gc.readQueue(h.now())
			h.gc.endTurn(h.now())
			read := h.now()
			for i := 0; i < 12; i++ {
				h.sweepAfter(time.Minute)
			}
			turn, dated := h.record(ts)
			if dated.Before(read.Truncate(time.Second)) || dated.After(read.Add(11*time.Minute)) {
				t.Errorf("the record is of %s, want the time the line was read, %s, or the look that found it", dated.UTC(), read.UTC())
			}
			if want := first.UTC().Format(time.RFC3339); turn.DeliveredAt != want {
				t.Errorf("the record says %s, want its first try %s", turn.DeliveredAt, want)
			}
		})
	}
}

// The mention-only lane tells the pack's commands when it last tried a line, from
// the first refusal on.
func TestMentionOnlyRecordIsDatedByEachTry(t *testing.T) {
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedHooksRunning
		}
		return ""
	})
	in := l.line("order twelve more")
	o := l.first(in)
	if got := servedDeliveries(t, l.cfg, "mayor"); len(got) != 1 || !got[0].Provisional || got[0].PostedAt.Before(l.gc.postedAt[0]) {
		t.Fatalf("after the refusal: %+v, want one record of %s", got, l.gc.postedAt[0])
	}
	l.clock.sleep(l.cfg, 40*time.Minute)
	if o = l.goOn(o, in, 1, time.Second); len(o.delivered) != 1 {
		t.Fatalf("delivered = %d, want the line on its second post", len(o.delivered))
	}
	got := servedDeliveries(t, l.cfg, "mayor")
	if len(got) != 1 || got[0].Provisional || !got[0].ReceivedAt.Equal(in.ReceivedAt) || got[0].PostedAt.Before(l.gc.postedAt[1]) {
		t.Errorf("records = %+v, want one that came at %s and was posted at %s", got, in.ReceivedAt, l.gc.postedAt[1])
	}
}

// A line behind a running turn is one the session may read at any moment.
func TestMentionOnlyRecordOfALineBehindARunningTurnIsDatedUntilItIsRead(t *testing.T) {
	l := newOpenLane(t, func(int, string, string) string { return "" })
	l.gc.typedAway(1)
	in := l.line("are you there")
	o := l.first(in)
	date := func() time.Time {
		t.Helper()
		got := servedDeliveries(t, l.cfg, "mayor")
		if len(got) != 1 {
			t.Fatalf("records = %+v, want one", got)
		}
		return got[0].PostedAt
	}
	for i := 0; i < 80; i++ {
		o = l.goOn(o, in, 1, 30*time.Second)
		if age := l.clock.now().Sub(date()); age > 10*time.Minute {
			t.Fatalf("after %d looks the record is of %s ago", i+1, age)
		}
	}
	read := l.clock.now()
	l.gc.readQueue(read)
	l.gc.endTurn(read)
	if o = l.goOn(o, in, 4, 30*time.Second); len(o.delivered) != 1 {
		t.Fatalf("delivered = %d, want 1", len(o.delivered))
	}
	if at := date(); at.Before(read) {
		t.Errorf("the record is of %s, want since it was read, %s", at, read)
	}
}

// A line that names a session by its handle reaches it in a room it is not bound
// to, and leaves a record there as every other line does.
func TestMentionOnlyRecordOfALineByHandleWithoutABinding(t *testing.T) {
	for name, tc := range map[string]struct{ status, records int }{
		"gc takes it": {http.StatusOK, 1}, "gc refuses it for good": {http.StatusBadRequest, 0},
	} {
		t.Run(name, func(t *testing.T) {
			slackStub, _ := newReactionRecordingSlackStub(t)
			withSlackAPIStub(t, slackStub)
			stub := &gcRouterStub{}
			serve := stub.handler()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if isDeliverPost(r) && tc.status != http.StatusOK {
					http.Error(w, "no", tc.status)
					return
				}
				serve.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			cfg := coalescingTestConfig(srv.URL, 0)
			cfg.mentionOnlyDeliveries = newMentionOnlyDeliveryLog()
			aliases := newTestHandleAliasRegistry(t)
			if err := aliases.Set("mayor", "sess-mayor"); err != nil {
				t.Fatal(err)
			}
			processSlackEvent(cfg, aliases, nil, nil, nil, nil, humanEnvelope(t, "Ev1", "C1", "100.000001", "@mayor: ship it"), func() {})
			dispatchInflightWG.Wait()
			got := servedDeliveries(t, cfg, "sess-mayor")
			if len(got) != tc.records || (len(got) == 1 && (got[0].ChannelID != "C1" || got[0].TS != "100.000001" || got[0].Provisional)) {
				t.Fatalf("records = %+v, want %d of the line", got, tc.records)
			}
		})
	}
}

// gc can hold a line for hours and deliver it then.
func TestMentionOnlyRecordOfAHeldLineIsDatedByItsArrival(t *testing.T) {
	clock := virtualLaneClock(t)
	log, b := newMentionOnlyDeliveryLog(), mentionOnlyBinding{SessionID: "mayor-session", SessionName: "mayor"}
	log.record(b, mentionOnlyDelivery{ChannelID: "C1", TS: "100.000001", ReceivedAt: clock.now(), Provisional: true})
	clock.sleep(config{}, 2*time.Hour)
	log.confirm(b, "C1", "100.000001")
	for _, name := range []string{"mayor", "mayor-session"} {
		if got := log.forSession(name); len(got) != 1 || got[0].Provisional || !got[0].PostedAt.Equal(clock.now()) {
			t.Errorf("%s: records = %+v, want one that arrived at %s", name, got, clock.now())
		}
	}
}
