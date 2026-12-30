package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slack-go/slack/socketmode"
)

// Tests for the rooms without a mark (inbound_liveness_rooms.go). They run the
// real history client against a stand-in for Slack.

// roomsSlack answers users.conversations, conversations.history and auth.test.
type roomsSlack struct {
	mu      sync.Mutex
	rooms   map[string][]string // kind → room ids, the oldest room first
	refuse  map[string]string   // "kind", "history:<room>" or "auth.test" → Slack's error
	refusal map[string]int      // how often a refusal is still given; absent = always
	msgs    map[string][]map[string]any
	calls   []string
	onRead  func(room string) // runs before a room's history is answered
}

func newRoomsSlack(t *testing.T) *roomsSlack {
	t.Helper()
	s := &roomsSlack{rooms: map[string][]string{}, refuse: map[string]string{}, refusal: map[string]int{}, msgs: map[string][]map[string]any{}}
	srv := httptest.NewServer(s)
	base, every, after := slackAPIBase, livenessRoomEvery, livenessRoomRetryAfter
	slackAPIBase, livenessRoomEvery, livenessRoomRetryAfter = srv.URL, time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		slackAPIBase, livenessRoomEvery, livenessRoomRetryAfter = base, every, after
		srv.Close()
	})
	return s
}

func (s *roomsSlack) say(room, ts, user, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs[room] = append(s.msgs[room], map[string]any{"type": "message", "ts": ts, "user": user, "text": text})
}

func (s *roomsSlack) refusedLocked(key string) string {
	why := s.refuse[key]
	if left, counted := s.refusal[key]; why != "" && counted {
		if left == 0 {
			return ""
		}
		s.refusal[key] = left - 1
	}
	return why
}

func (s *roomsSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	room, kind := q.Get("channel"), q.Get("types")
	s.mu.Lock()
	hook := s.onRead
	s.mu.Unlock()
	if hook != nil && r.URL.Path == "/conversations.history" {
		hook(room)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := map[string]any{"ok": true}
	switch r.URL.Path {
	case "/auth.test":
		s.calls = append(s.calls, "auth.test")
		answer["team_id"], answer["user_id"] = "T1", "UBOT"
		if why := s.refusedLocked("auth.test"); why != "" {
			answer = map[string]any{"ok": false, "error": why}
		}
	case "/users.conversations":
		s.calls = append(s.calls, "list:"+kind)
		if why := s.refusedLocked(kind); why != "" {
			answer = map[string]any{"ok": false, "error": why}
			break
		}
		// One room a page, so a reader that drops the cursor misses rooms.
		at := 0
		if c := q.Get("cursor"); c != "" {
			at = slices.Index(s.rooms[kind], c)
		}
		if at < len(s.rooms[kind]) {
			answer["channels"] = []any{map[string]any{"id": s.rooms[kind][at], "created": 1000 + at}}
			if at+1 < len(s.rooms[kind]) {
				answer["response_metadata"] = map[string]any{"next_cursor": s.rooms[kind][at+1]}
			}
		}
	case "/conversations.history":
		s.calls = append(s.calls, "history:"+room)
		if why := s.refusedLocked("history:" + room); why != "" {
			answer = map[string]any{"ok": false, "error": why}
			break
		}
		var out []map[string]any
		for _, m := range s.msgs[room] {
			ts := m["ts"].(string)
			if compareSlackTS(ts, q.Get("oldest")) > 0 && (q.Get("latest") == "" || compareSlackTS(ts, q.Get("latest")) < 0) {
				out = append(out, m)
			}
		}
		slices.SortFunc(out, func(a, b map[string]any) int { return compareSlackTS(b["ts"].(string), a["ts"].(string)) })
		if len(out) > livenessHistoryLimit {
			out, answer["has_more"] = out[:livenessHistoryLimit], true
		}
		answer["messages"] = out
	default:
		answer = map[string]any{"ok": false, "error": "unexpected call " + r.URL.Path}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (s *roomsSlack) called(prefix string) (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// roomsConfig is a config whose state file says: CKNOWN is watched up to the
// moment the last event came in, lastInbound ago.
func roomsConfig(t *testing.T, now time.Time, lastInbound time.Duration) config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inbound_liveness.json")
	last := now.Add(-lastInbound)
	state, _ := json.Marshal(livenessState{LastInboundAt: last, Channels: map[string]*livenessChannel{
		"CKNOWN": {TeamID: "T1", WatermarkTS: slackTSFromTime(last), LastSeenAt: last},
	}})
	if err := os.WriteFile(path, state, 0o600); err != nil {
		t.Fatal(err)
	}
	return config{accountID: "T1", livenessStallAfter: 10 * time.Minute, backfillMaxWindow: time.Hour, livenessStatePath: path}
}

// startAdapter runs one adapter's tracker until stop is called; stop returns
// once the watchdog has ended and saved its state, and the reader is gone.
func startAdapter(t *testing.T, cfg config) (l *inboundLiveness, rec *deliveryRecorder, stop func()) {
	t.Helper()
	l = newInboundLiveness(cfg, newSlackHistoryClient("xoxb-made-up"))
	rec = &deliveryRecorder{}
	l.deliver = rec.deliver
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.runWatchdog(ctx); close(done) }()
	stop = func() {
		cancel()
		<-done
		waitRooms(t, "the reader to end", func() bool {
			var stacks strings.Builder
			_ = pprof.Lookup("goroutine").WriteTo(&stacks, 1)
			return !strings.Contains(stacks.String(), "watchUnmarkedRooms")
		})
	}
	t.Cleanup(stop)
	return l, rec, stop
}

func waitRooms(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited 20 s for %s", what)
		}
	}
}

func roomLines(rec *deliveryRecorder) (ids []string) {
	for _, env := range rec.all() {
		ids = append(ids, env.EventID)
	}
	return ids
}

// The first line of a new direct chat and the first mention in a new channel,
// both written while the adapter was down, are delivered once and in order
// after the start; a second start delivers nothing again.
func TestFirstLinesOfNewRoomsAreDeliveredAfterAStart(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	slack.rooms["public_channel"] = []string{"CKNOWN", "CNEW"}
	first, second := tsAt(now, -10*time.Minute), tsAt(now, -5*time.Minute)
	slack.say("DNEW", first, "U1", "hello, are you there?")
	slack.say("CNEW", second, "U2", "<@UBOT> please look at this")
	cfg := roomsConfig(t, now, 20*time.Minute)

	l, rec, stop := startAdapter(t, cfg)
	waitRooms(t, "both first lines", func() bool { return len(rec.all()) >= 2 })
	want := []string{"backfill:DNEW:" + first, "backfill:CNEW:" + second}
	if got := roomLines(rec); !slices.Equal(got, want) {
		t.Fatalf("delivered %v, want %v", got, want)
	}
	envs := rec.all()
	var dm map[string]any
	_ = json.Unmarshal(envs[0].Event, &dm)
	if dm["channel_type"] != "im" || dm["text"] != "hello, are you there?" {
		t.Errorf("the direct line came in as %v", dm)
	}
	waitRooms(t, "both marks in the state file, before any orderly stop", func() bool {
		state, _ := os.ReadFile(cfg.livenessStatePath)
		return strings.Contains(string(state), "DNEW") && strings.Contains(string(state), "CNEW")
	})
	if envs[1].botUserID() != "UBOT" {
		t.Errorf("the mention's envelope names bot %q: the handler would not see it as a mention", envs[1].botUserID())
	}
	// Slack redelivers the direct line now: the copy is known.
	if got := l.noteInboundEnvelope(liveMessageEnvelope(t, "EvLate", "DNEW", first, "U1", "hello, are you there?"), ""); got != inboundOriginBackfilled {
		t.Errorf("Slack's late copy = %v, want it known as delivered", got)
	}
	stop()

	l2, again, stopAgain := startAdapter(t, cfg)
	waitPass(t, l2)
	stopAgain()
	if got := roomLines(again); len(got) != 0 {
		t.Errorf("the second start delivered %v again", got)
	}
}

// waitPass returns once the reader has gone through every gap queued before.
func waitPass(t *testing.T, l *inboundLiveness) {
	t.Helper()
	// The slot is free once the reader took the gap before; an empty gap is
	// read in no time, so a second one is taken only after the first is done.
	for range 2 {
		select {
		case l.roomGaps <- roomGap{}:
		case <-time.After(20 * time.Second):
			t.Fatal("the reader did not take the next gap in 20 s")
		}
	}
	waitRooms(t, "the slot to be free", func() bool { return len(l.roomGaps) == 0 })
}

func join(ts, user string) map[string]any {
	return map[string]any{"type": "message", "subtype": "channel_join", "ts": ts, "user": user, "text": "<@" + user + "> has joined the channel"}
}

// Nothing older than the last event the adapter took in is delivered, and
// nothing from before the bot was in the room.
func TestOldLinesOfANewRoomAreNotDelivered(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["private_channel"] = []string{"COLD", "CJOINED"}
	slack.say("COLD", tsAt(now, -30*time.Minute), "U1", "written while the adapter was up")
	slack.say("COLD", tsAt(now, -21*time.Minute), "U1", "this one too")
	slack.say("CJOINED", tsAt(now, -15*time.Minute), "U1", "among ourselves")
	slack.msgs["CJOINED"] = append(slack.msgs["CJOINED"], join(tsAt(now, -10*time.Minute), "UBOT"), join(tsAt(now, -8*time.Minute), "U3"))
	first := tsAt(now, -9*time.Minute)
	slack.say("CJOINED", first, "U1", "welcome, and a question")

	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:CJOINED:" + first}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
}

// After an outage longer than the window only its last part is read, without
// an alarm about the rest.
func TestNewRoomsAreReadInsideTheWindowOnly(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	late := tsAt(now, -57*time.Minute)
	slack.say("DNEW", tsAt(now, -90*time.Minute), "U1", "too long ago")
	slack.say("DNEW", late, "U1", "anyone?")
	read, cleanup := captureLog(t)
	t.Cleanup(cleanup)

	l, rec, stop := startAdapter(t, roomsConfig(t, now, 3*time.Hour))
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + late}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	if strings.Contains(read(), "NEVER READ") {
		t.Errorf("a false alarm:\n%s", read())
	}
}

// Slack refuses every list for good: the room with a mark is read as ever, and
// the log names each refusal once.
func TestRefusedListsLeaveTheKnownRoomsAlone(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.refuse["im"], slack.refuse["public_channel"], slack.refuse["private_channel"] = "missing_scope", "ratelimited", "internal_error"
	missed := tsAt(now, -5*time.Minute)
	slack.say("CKNOWN", missed, "U1", "written during the restart")
	read, cleanup := captureLog(t)
	t.Cleanup(cleanup)

	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:CKNOWN:" + missed}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	for _, kind := range livenessRoomKinds {
		if n := len(slack.called("list:" + kind)); n != livenessRoomTries {
			t.Errorf("%s was asked for %d times, want %d", kind, n, livenessRoomTries)
		}
		if n := strings.Count(read(), "could not read the list of "+kind+" rooms"); n != 1 {
			t.Errorf("the refused list of %s rooms is in the log %d times, want 1", kind, n)
		}
	}
}

// What Slack refuses at first (its lists, a room, the bot's own user) is asked
// for again; a kind the app has no scope for holds up no other.
func TestARefusedReadIsTriedAgain(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["public_channel"] = []string{"CONE", "CTWO"}
	slack.refuse["im"] = "missing_scope"
	for _, what := range []string{"auth.test", "public_channel", "history:CONE"} {
		slack.refuse[what], slack.refusal[what] = "ratelimited", 1
	}
	one, two := tsAt(now, -6*time.Minute), tsAt(now, -5*time.Minute)
	slack.say("CONE", one, "U1", "hello")
	slack.say("CTWO", two, "U1", "hello here too")

	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	got := roomLines(rec)
	slices.Sort(got)
	if want := []string{"backfill:CONE:" + one, "backfill:CTWO:" + two}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v once each", got, want)
	}
	if one, two := len(slack.called("history:CONE")), len(slack.called("history:CTWO")); two != one-1 {
		t.Errorf("CONE was read %d times and CTWO %d: want one more try for the refused room alone", one, two)
	}
}

// Somebody writes again after the start, before the room was read. That line
// gives the room its mark; the first one is still found, and nothing comes
// twice.
func TestALiveLineBeforeTheReadHidesNothing(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	first, again := tsAt(now, -10*time.Minute), tsAt(now, -time.Second)
	slack.say("DNEW", first, "U1", "hello?")
	slack.say("DNEW", again, "U1", "hello??")
	var l *inboundLiveness
	var once sync.Once
	ready := make(chan struct{})
	slack.onRead = func(room string) {
		if <-ready; room == "DNEW" {
			once.Do(func() {
				l.noteInboundEnvelope(liveMessageEnvelope(t, "EvAgain", "DNEW", again, "U1", "hello??"), "")
			})
		}
	}
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	close(ready)
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first}; !slices.Equal(got, want) {
		t.Errorf("replayed %v, want %v (the second line came in live)", got, want)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if mark := l.channels["DNEW"].WatermarkTS; mark != again {
		t.Errorf("the room's mark = %s, want the live line's %s", mark, again)
	}
}

// The socket was down. The first line of a new room is found after the
// reconnect, though the first event of the new connection is one of that room.
func TestFirstLineOfANewRoomIsDeliveredAfterAReconnect(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	runner := newSocketModeRunner(config{}, nil, nil, l)
	connected := socketmode.Event{Type: socketmode.EventTypeConnected}
	lists := len(slack.called("list:"))
	runner.handleClientEvent(context.Background(), &recordingAcker{}, connected)
	waitPass(t, l)
	if n := len(slack.called("list:")); n != lists {
		t.Errorf("the first connection right after the start made %d more list calls, want none", n-lists)
	}

	slack.mu.Lock()
	slack.rooms["public_channel"] = []string{"CNEW"}
	slack.mu.Unlock()
	first, again := tsAt(now, -3*time.Minute), tsAt(now, -time.Second)
	slack.say("CNEW", first, "U1", "<@UBOT> are you there?")
	slack.say("CNEW", again, "U1", "<@UBOT> hello?")
	runner.handleClientEvent(context.Background(), &recordingAcker{}, connected)
	l.noteInboundEnvelope(liveMessageEnvelope(t, "EvAgain", "CNEW", again, "U1", "<@UBOT> hello?"), "")
	waitPass(t, l)
	// The reconnect's own probe may be in flight just then; the watchdog's
	// retry replays what is owed.
	l.mu.Lock()
	l.lastProbeAt = time.Time{}
	l.mu.Unlock()
	l.tick(context.Background())
	waitRooms(t, "the first line", func() bool { return len(rec.all()) > 0 })
	stop()
	if got, want := roomLines(rec), []string{"backfill:CNEW:" + first}; !slices.Equal(got, want) {
		t.Errorf("replayed %v, want %v", got, want)
	}
}

// A network that comes up long after the start: the first connection counts
// as the end of a gap.
func TestALateFirstConnectionIsTheEndOfAGap(t *testing.T) {
	now := time.Now()
	clock := &fakeClock{t: now}
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newFakeHistory())
	l.now = clock.now
	<-l.roomGaps // the start's own
	clock.advance(livenessTick - time.Second)
	l.noteTransportUp(false)
	if len(l.roomGaps) != 0 {
		t.Error("a first connection right after the start queued a gap of its own")
	}
	clock.advance(2 * time.Second)
	l.noteTransportUp(false)
	if len(l.roomGaps) != 1 {
		t.Fatal("a late first connection queued no gap")
	}
	if gap := <-l.roomGaps; gap.from != tsAt(now, -20*time.Minute) || !gap.done["CKNOWN"] {
		t.Errorf("the gap = %+v, want it from the last event on, without the known room", gap)
	}
	(*inboundLiveness)(nil).noteTransportUp(true)
}

// No event was ever taken in, or replay is switched off: Slack is asked for no
// room.
func TestNoRoomIsReadWithoutALastEventOrAWindow(t *testing.T) {
	now := time.Now()
	for name, change := range map[string]func(*config){
		"a first start ever": func(c *config) { c.livenessStatePath = filepath.Join(t.TempDir(), "none.json") },
		"replay off":         func(c *config) { c.backfillMaxWindow = 0 },
	} {
		slack := newRoomsSlack(t)
		slack.rooms["im"] = []string{"DNEW"}
		slack.say("DNEW", tsAt(now, -5*time.Minute), "U1", "hello")
		cfg := roomsConfig(t, now, 20*time.Minute)
		change(&cfg)
		l, rec, stop := startAdapter(t, cfg)
		waitPass(t, l)
		stop()
		if lists, got := slack.called("list:"), roomLines(rec); len(lists) != 0 || len(got) != 0 {
			t.Errorf("%s: asked for %v and delivered %v, want neither", name, lists, got)
		}
	}
}

// Many rooms: the newest is read first, what is found goes out batch by batch,
// and the room with a mark is read by the start's probe alone.
func TestRoomsAreReadNewestFirstAndReplayedInBatches(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	var want []string
	for i := range livenessRoomBatch + 2 {
		room := fmt.Sprintf("C%03d", i)
		slack.rooms["public_channel"] = append(slack.rooms["public_channel"], room)
		slack.say(room, tsAt(now, time.Duration(i-15)*time.Minute), "U1", "hello")
		want = append(want, "history:"+room)
	}
	slices.Reverse(want)
	var l *inboundLiveness
	var rec *deliveryRecorder
	ready := make(chan struct{})
	sent := -1
	slack.onRead = func(room string) {
		if <-ready; room == "C000" && sent < 0 {
			sent = len(rec.all())
		}
	}
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	close(ready)
	waitPass(t, l)
	stop()
	var order []string
	for _, c := range slack.called("history:C0") {
		if !slices.Contains(order, c) {
			order = append(order, c)
		}
	}
	if !slices.Equal(order, want) {
		t.Errorf("read in the order %v, want %v", order, want)
	}
	if sent != livenessRoomBatch {
		t.Errorf("%d lines were out when the oldest room was read, want the first batch's %d", sent, livenessRoomBatch)
	}
	if n := len(rec.all()); n != livenessRoomBatch+2 {
		t.Errorf("%d lines delivered, want %d", n, livenessRoomBatch+2)
	}
	if n := len(slack.called("history:CKNOWN")); n != 1 {
		t.Errorf("the room with a mark was read %d times, want 1", n)
	}
}

// Another probe is in flight when the reader has found something: the
// watchdog's retry delivers it.
func TestARoomFoundDuringAProbeIsDeliveredByTheRetry(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	first := tsAt(now, -5*time.Minute)
	slack.say("DNEW", first, "U1", "hello")
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newSlackHistoryClient("xoxb-made-up"))
	rec := &deliveryRecorder{}
	l.deliver = rec.deliver
	l.probing = true
	if !l.readUnmarkedRooms(context.Background(), <-l.roomGaps) || len(rec.all()) != 0 {
		t.Fatalf("the read did not go through, or delivered %v beside a probe", roomLines(rec))
	}
	l.probing = false
	l.tick(context.Background())
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
}

// A pinned room is watched from the start on. It had no mark before, so what
// was written in it during the restart is found like in any other new room.
func TestAPinnedRoomWithoutAMarkIsReadToo(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["public_channel"] = []string{"CPINNED"}
	first := tsAt(now, -5*time.Minute)
	slack.say("CPINNED", first, "U1", "hello")
	cfg := roomsConfig(t, now, 20*time.Minute)
	cfg.livenessChannels = []string{"CPINNED"}
	l, rec, stop := startAdapter(t, cfg)
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:CPINNED:" + first}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
}

// What the reader leaves out it says: a room it has no place for, and the
// lines below the newest page of a busy one.
func TestWhatIsNotReadIsInTheLog(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["public_channel"] = []string{"CBUSY"}
	for i := range livenessHistoryLimit + 1 {
		slack.say("CBUSY", tsAt(now, time.Duration(i-1000)*time.Second), "U1", "hello")
	}
	oldest := tsAt(now, -1000*time.Second)
	read, cleanup := captureLog(t)
	t.Cleanup(cleanup)
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if got := roomLines(rec); len(got) == 0 || slices.Contains(got, "backfill:CBUSY:"+oldest) {
		t.Errorf("%d lines delivered, want the newest ones without %s", len(got), oldest)
	}
	if !strings.Contains(read(), "channel=CBUSY has no mark and more than 200 messages") {
		t.Errorf("the log does not name the lines left out:\n%s", read())
	}

	cfg := roomsConfig(t, now, 20*time.Minute)
	for i := range livenessMaxChannels {
		cfg.livenessChannels = append(cfg.livenessChannels, fmt.Sprintf("CPIN%d", i))
	}
	l, rec, stop = startAdapter(t, cfg)
	waitPass(t, l)
	stop()
	if got := roomLines(rec); len(got) != 0 {
		t.Errorf("delivered %d lines of a room with no place", len(got))
	}
	if !strings.Contains(read(), "could not read room CBUSY: no place among the watched rooms") {
		t.Errorf("the log does not name the room left out:\n%s", read())
	}
}
