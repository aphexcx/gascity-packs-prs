package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// company_turn_try_test.go: a command without a turn reference takes its room
// from the session's pointer files, so they name the last line the session
// really got, at the time it got it (gp-0c48l). gc refuses a post when the
// session's pane is busy for a moment, and the line comes through later.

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

func (h *turnTryHarness) wantPointer(when, pointer, ts string, at time.Time) companyCurrentTurn {
	h.t.Helper()
	p := readPointer(h.t, h.companyHarness, pointer)
	if want := at.UTC().Format(time.RFC3339); p.TS != ts || p.DeliveredAt != want {
		h.t.Fatalf("%s: %s names line %s of %s, want line %s of %s", when, pointer, p.TS, p.DeliveredAt, ts, want)
	}
	return p
}

func (h *turnTryHarness) wantNoPointer(when, pointer string) {
	h.t.Helper()
	if data, err := os.ReadFile(filepath.Join(h.turnsDir, pointer+".json")); !errors.Is(err, os.ErrNotExist) {
		h.t.Fatalf("%s: the pointer %s is there (%v): %s", when, pointer, err, data)
	}
}

func (h *turnTryHarness) wantFirstTime(p companyCurrentTurn, at time.Time) {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.turnsDir, "by-ref", p.TurnRef+".json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var fixed companyCurrentTurn
	if err := json.Unmarshal(data, &fixed); err != nil {
		h.t.Fatal(err)
	}
	if want := at.UTC().Format(time.RFC3339); fixed.DeliveredAt != want {
		h.t.Errorf("the fixed record is of %s, want its first time %s", fixed.DeliveredAt, want)
	}
}

// Every road writes its pointer alike.
var turnTryRoads = map[string]struct{ pointer, channel, other string }{
	"a channel of the seat's own app": {turnTrySeat, seatOpenChannel, seatOpenGroup},
	"a directory room":                {turnTrySession, testChannelID, testChannelID},
	"a direct message":                {turnTryDM, testDMChannel, testDMChannel},
}

// A line refused at first counts from the post that brought it: a line another
// lane gave the session in between is older.
func TestTurnOfALineRefusedFirstCountsFromItsDelivery(t *testing.T) {
	for name, road := range turnTryRoads {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t, 1, 2)
			first := h.now()
			ts := h.hears(road.pointer, road.channel)
			h.wantNoPointer("nothing has reached the session", road.pointer)
			h.sweepAfter(30 * time.Second)
			h.wantNoPointer("refused twice", road.pointer)
			h.sweepAfter(30 * time.Second)
			p := h.wantPointer("landed", road.pointer, ts, first.Add(time.Minute))
			h.wantFirstTime(p, first)
		})
	}
}

// While gc refuses a newer line, the session still answers the one it has.
func TestTurnOfARefusedLineDoesNotReplaceTheOneTheSessionHas(t *testing.T) {
	for name, road := range turnTryRoads {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t, 2, 3)
			start := h.now()
			has := h.hears(road.pointer, road.channel)
			h.wantPointer("the first line landed", road.pointer, has, start)
			h.advance(time.Minute)
			next := h.hears(road.pointer, road.other)
			h.wantPointer("the second line was refused", road.pointer, has, start)
			h.sweepAfter(30 * time.Second)
			h.wantPointer("and refused again", road.pointer, has, start)
			h.sweepAfter(30 * time.Second)
			p := h.wantPointer("the second line landed", road.pointer, next, start.Add(2*time.Minute))
			h.wantFirstTime(p, start.Add(time.Minute))
		})
	}
}

const enteredNeverBusy = `sending message to session: nudge: submit Enter delivered and composer drained but busy state was never observed: session "ollie-main"`

// A line that may be in the session keeps the pointer, also when the adapter
// has given it up: the pointer is what stops an upload into an older room.
func TestTurnOfALineThatMayBeInTheSessionStays(t *testing.T) {
	for name, arm := range map[string]func(gc *pasteGC){
		"gc never answered and nothing can be read": func(gc *pasteGC) {
			gc.drop = func(n int) bool { return n == 2 }
			gc.transcript = "unreadable"
		},
		"entered, never seen busy": func(gc *pasteGC) {
			gc.refuse = func(int, string, string) string { return enteredNeverBusy }
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t)
			h.hears(turnTrySeat, seatOpenChannel)
			h.advance(time.Minute)
			arm(h.gc)
			posted := h.now()
			ts := h.hears(turnTrySeat, seatOpenGroup)
			for i := 0; i < 14; i++ {
				h.wantPointer(fmt.Sprintf("after %d minutes", i), turnTrySeat, ts, posted)
				h.sweepAfter(time.Minute)
			}
			origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: seatOpenGroup, TS: ts, AppID: ollieAppID}
			if got := h.status(t, origin); got != ingressStatusFailed {
				t.Fatalf("receipt = %q, want given up", got)
			}
			h.wantPointer("given up", turnTrySeat, ts, posted)
		})
	}
}

// A company bot's line has one try. It fails at once, whether gc's words prove
// that nothing was pasted or leave its end open.
func TestTurnOfABotsLineGoesByGCsWords(t *testing.T) {
	for name, tc := range map[string]struct {
		words string
		stays bool
	}{
		"refused before the paste": {refusedHooksRunning, false},
		"entered, never seen busy": {enteredNeverBusy, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTurnTryHarness(t)
			h.gw.authors = fakeAuthorResolver{byBot: map[string]companyBotInfo{"B0RILEY": {UserID: botRiley, AppID: rileyAppID}}}
			want, at := h.hears(turnTrySession, testChannelID), h.now()
			h.advance(time.Minute)
			h.gc.refuse = func(int, string, string) string { return tc.words }
			ts := slackTSFromTime(h.now())
			if _, handled := h.admitViaHandler(t, botEvent("B0RILEY", botRiley, rileyAppID, ts, "", "<@"+botOllie+"> quick question", nil), 0); !handled {
				t.Fatal("the bot's line was not taken")
			}
			h.wait()
			if got := h.status(t, ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: ts}); got != ingressStatusFailed {
				t.Fatalf("receipt = %q, want failed", got)
			}
			if tc.stays {
				want, at = ts, h.now()
			}
			h.wantPointer("the bot's line failed", turnTrySession, want, at)
		})
	}
}

// gc typed the line to a conversation that ended and refuses it to the next one.
// It may still hand over its own first copy.
func TestTurnOfALineWithAnEarlierCopyStays(t *testing.T) {
	h := newTurnTryHarness(t)
	h.gc.leave()
	origin := h.say(t, "is the report ready?")
	h.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
	h.sweepAfter(time.Minute)
	h.gc.handoff(h.now())
	for i := 0; i < 12 && h.target(t, origin).Refusals < 2; i++ {
		h.sweepAfter(time.Minute)
	}
	if td := h.target(t, origin); !td.EarlierSession || !td.PostedAt.IsZero() {
		t.Fatalf("target = %+v, want one refused after an earlier copy", td)
	}
	if p := readPointer(t, h.companyHarness, turnTrySession); p.TS != origin.TS {
		t.Fatalf("the pointer names %s, want %s", p.TS, origin.TS)
	}
}

// A restart keeps no memory of earlier turns, but the file does.
func TestTurnOfARefusedLineAfterARestart(t *testing.T) {
	h := newTurnTryHarness(t, 2)
	start := h.now()
	has := h.hears(turnTrySeat, seatOpenChannel)
	h.gw.turns = currentTurns{}
	h.advance(time.Minute)
	h.hears(turnTrySeat, seatOpenGroup)
	h.wantPointer("the second line was refused", turnTrySeat, has, start)
}

// The tries of one pointer end in any order, and one turn can be tried again
// after it reached the session (a redrive) or after an end nobody knew.
func TestTurnOfEachTryAsTheyEnd(t *testing.T) {
	dir, c := t.TempDir(), &currentTurns{}
	ref := map[string]string{"a": "gct-aaaaaaaaaaaaaaaaaaaa", "b": "gct-bbbbbbbbbbbbbbbbbbbb"}
	for _, step := range []struct{ line, does, at, want string }{
		{"a", "tried", "12:00", "a 12:00"},
		{"b", "tried", "12:01", "b 12:01"},
		{"a", "refused", "", "b 12:01"},
		{"b", "refused", "", "none"},
		{"a", "tried", "12:02", "a 12:02"},
		{"a", "reached", "", "a 12:02"},
		{"a", "tried", "12:03", "a 12:03"},
		{"a", "refused", "", "a 12:02"},
		{"b", "tried", "12:04", "b 12:04"},
		{"b", "tried", "12:05", "b 12:05"},
		{"b", "refused", "", "a 12:02"},
	} {
		if step.does == "tried" {
			if _, err := c.hand(dir, companyCurrentTurn{SchemaVersion: 1, TurnRef: ref[step.line], Session: turnTrySession, TS: step.line, Kind: wakeKindSeatChannel, DeliveredAt: step.at}); err != nil {
				t.Fatal(err)
			}
		} else {
			c.settle(dir, ref[step.line], wakeKindSeatChannel, turnTrySession, step.does == "reached")
		}
		got, p := "none", companyCurrentTurn{}
		if data, err := os.ReadFile(filepath.Join(dir, turnTrySeat+".json")); err == nil && json.Unmarshal(data, &p) == nil {
			got = p.TS + " " + p.DeliveredAt
		}
		if got != step.want {
			t.Fatalf("%s %s %s: the pointer names %s, want %s", step.line, step.does, step.at, got, step.want)
		}
	}
}

// The mention-only lane tells the pack commands when it posted the line that
// landed, beside the time the line came from Slack.
func TestMentionOnlyRecordSaysWhenTheLineWasPosted(t *testing.T) {
	l := newOpenLane(t, func(n int, _, _ string) string {
		if n == 1 {
			return refusedHooksRunning
		}
		return ""
	})
	in := l.line("order twelve more")
	if o := retryMentionOnlyFailed(l.cfg, l.lane, l.first(in), in); len(o.delivered) != 1 {
		t.Fatalf("delivered = %d, want the line on its second post", len(o.delivered))
	}
	got := servedDeliveries(t, l.cfg, "mayor")
	if len(got) != 1 || !got[0].ReceivedAt.Equal(in.ReceivedAt) || !got[0].PostedAt.Equal(l.gc.postedAt[1]) || !got[0].PostedAt.After(in.ReceivedAt) {
		t.Fatalf("records = %+v, want one that came at %s and was posted at %s", got, in.ReceivedAt, l.gc.postedAt[1])
	}
}

// gc held the injection and lost it: the session has the line since the
// follow-up's recovery copy.
func TestMentionOnlyRecordIsDatedByTheRecoveryCopy(t *testing.T) {
	slackStub, _ := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	gc := &laneGCStub{
		postReplies:    []gcReply{syncReceipt("r1", "pending"), syncReceipt("r2", "delivered")},
		receiptReplies: map[string][]gcReply{"r1": {polledReceipt("r1", "concluded", "failed")}},
	}
	// Every reading of the clock is a second later than the one before.
	var ticks atomic.Int64
	start, before := time.Now(), mentionOnlyNow
	mentionOnlyNow = func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Second) }
	t.Cleanup(func() { mentionOnlyNow = before })
	var mu sync.Mutex
	var posts []time.Time
	serve := gc.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isDeliverPost(r) {
			mu.Lock()
			posts = append(posts, mentionOnlyNow())
			mu.Unlock()
		}
		serve.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := laneTestConfig(t, srv.URL, &botTagAlarmCapture{})
	env := peerBotEnvelope(t, "message", "Ev1", "C1", "300.001500", "", tagOfOurBot("please check the key"), tagTestBotID, "")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	awaitLane(t, cfg)

	d, ok := deliveryFor(servedDeliveries(t, cfg, "mayor-session"), "C1", "300.001500")
	mu.Lock()
	defer mu.Unlock()
	if !ok || d.Provisional || len(posts) != 2 {
		t.Fatalf("record %+v (found %v) after %d posts, want it confirmed by the second", d, ok, len(posts))
	}
	if !d.PostedAt.After(posts[0]) || !d.PostedAt.Before(posts[1]) {
		t.Errorf("the record is of %s, want the start of the second post, between %s and %s", d.PostedAt, posts[0], posts[1])
	}
}

// A post that gc refuses, or has not answered yet, dates nothing: the session
// has the line since an earlier post, or not at all.
func TestMentionOnlyRecordIsNotDatedByARefusedPost(t *testing.T) {
	var l *openLane
	var in externalInboundMessage
	dates := map[int]time.Time{} // the record's date while gc has the n-th post
	l = newOpenLane(t, func(n int, _, _ string) string {
		if got := l.cfg.mentionOnlyDeliveries.forSession("mayor"); len(got) == 1 {
			dates[n] = got[0].PostedAt
		}
		if n > 1 {
			return refusedHooksRunning
		}
		return ""
	})
	l.gc.typedAway(1)
	in = l.line("line one")
	o := l.first(in)
	first := l.gc.postedAt[0]
	l.clock.sleep(l.cfg, time.Minute)
	l.gc.handoff(l.clock.now())
	for i := 0; i < 20; i++ {
		if posts, _ := l.gc.counts(); posts > 1 {
			break
		}
		o = l.goOn(o, in, 1, 5*time.Second)
	}
	if posts, landed := l.gc.counts(); posts != 2 || landed != 0 {
		t.Fatalf("posts=%d landed=%d, want a second post that gc refused", posts, landed)
	}
	got := servedDeliveries(t, l.cfg, "mayor")
	if len(got) != 1 || !got[0].PostedAt.Equal(first) {
		t.Errorf("records = %+v, want one of the first post, %s", got, first)
	}
	if !dates[1].IsZero() || !dates[2].Equal(first) {
		t.Errorf("while gc had the posts the record was of %s and %s, want no date and %s", dates[1], dates[2], first)
	}
}
