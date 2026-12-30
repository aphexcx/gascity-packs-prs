package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strconv"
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
	page    int               // the most lines of a history page, whatever was asked for; 0 = as asked for
	hollow  string            // a room whose history is an empty page with more to come
	team    string            // the workspace auth.test names; "" = T1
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
		answer["team_id"], answer["user_id"] = cmp.Or(s.team, "T1"), "UBOT"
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
	case "/conversations.replies":
		s.calls = append(s.calls, "replies:"+room)
		answer["messages"] = s.msgs[room+"|"+q.Get("ts")]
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
		limit, _ := strconv.Atoi(q.Get("limit"))
		if s.page > 0 {
			limit = min(limit, s.page)
		}
		if len(out) > limit {
			out, answer["has_more"] = out[:limit], true
		}
		if room == s.hollow {
			answer["has_more"] = true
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

// rewriteState changes the state file of cfg before a start.
func rewriteState(t *testing.T, cfg config, change func(*livenessState)) {
	t.Helper()
	data, err := os.ReadFile(cfg.livenessStatePath)
	if err != nil {
		t.Fatal(err)
	}
	var st livenessState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	change(&st)
	if data, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.livenessStatePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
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
	// A line that names a seat waits until somebody knows what kind of conversation it is in.
	if im, channel := l.channelKind("DNEW"), l.channelKind("CNEW"); im != "im" || channel != "channel" {
		t.Errorf("the rooms are of the kinds %q and %q, and Slack listed them as im and public_channel", im, channel)
	}
	var said slackMessageEvent
	if err := json.Unmarshal(envs[1].Event, &said); err != nil || groupOf(config{inboundLiveness: l}, said) != noGroup {
		t.Errorf("the line of the new channel is in a conversation of kind %q for a seat it names (%v)", said.Kind, err)
	}
	if ch := l.channels["DNEW"]; ch == nil || ch.Extra {
		t.Errorf("the new room = %+v, want it watched like any other while there is place", ch)
	}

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

// Slack may answer with fewer lines than it was asked for and say that there
// are more. The reader goes on: the first line of a room is found below a newer
// one, and so is the bot's own join line, with nothing from before it.
func TestAShortHistoryPageHidesNoFirstLine(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.page = 1
	slack.rooms["public_channel"] = []string{"CJOINED", "CNEW"}
	first, second := tsAt(now, -10*time.Minute), tsAt(now, -9*time.Minute)
	slack.say("CNEW", first, "U1", "hello")
	slack.say("CNEW", second, "U1", "is anybody there?")
	slack.say("CJOINED", tsAt(now, -8*time.Minute), "U1", "among ourselves")
	slack.msgs["CJOINED"] = append(slack.msgs["CJOINED"], join(tsAt(now, -7*time.Minute), "UBOT"))
	third, fourth := tsAt(now, -6*time.Minute), tsAt(now, -5*time.Minute)
	slack.say("CJOINED", third, "U1", "welcome")
	slack.say("CJOINED", fourth, "U1", "and a question")

	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	want := []string{"backfill:CNEW:" + first, "backfill:CNEW:" + second, "backfill:CJOINED:" + third, "backfill:CJOINED:" + fourth}
	if got := roomLines(rec); !slices.Equal(got, want) {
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

// The bot token is one of another workspace than the configured one: that
// workspace's rooms are none of ours. No room is listed, whether or not a live
// event named the bot before; the log says so once, also after another refusal,
// and it is not tried again.
func TestATokenOfAnotherWorkspaceListsNoRoom(t *testing.T) {
	now := time.Now()
	for _, live := range []bool{false, true} {
		slack := newRoomsSlack(t)
		slack.team = "T2"
		slack.refuse["auth.test"], slack.refusal["auth.test"] = "ratelimited", 1
		slack.rooms["public_channel"] = []string{"CTHEIRS"}
		slack.say("CTHEIRS", tsAt(now, -5*time.Minute), "U1", "not for us")
		read, cleanup := captureLog(t)
		l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newSlackHistoryClient("xoxb-made-up"))
		rec := &deliveryRecorder{}
		l.deliver = rec.deliver
		if live {
			l.botUserID = "UBOT"
		}
		gap := <-l.roomGaps
		for i := range 3 {
			if done := l.readUnmarkedRooms(context.Background(), gap); done != (i > 0) {
				t.Errorf("live=%v: pass %d is the last one = %v; want another only after the rate limit", live, i+1, done)
			}
		}
		cleanup()
		if lists, got := slack.called("list:"), roomLines(rec); len(lists) != 0 || len(got) != 0 {
			t.Errorf("live=%v: asked for %v and delivered %v, want neither", live, lists, got)
		}
		if n := strings.Count(read(), "T2"); n != 1 {
			t.Errorf("live=%v: the log names the token's workspace %d times, want 1:\n%s", live, n, read())
		}
		if !live && l.botUserID != "" {
			t.Errorf("the other workspace's bot %q was taken for ours", l.botUserID)
		}
	}
}

// A scope the app does not have will not be there a minute later: the pass ends,
// and a reconnect's pass need not wait for it.
func TestAMissingScopeIsNotTriedAgain(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.refuse["im"] = "missing_scope"
	l, _, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if n := len(slack.called("list:im")); n != 1 {
		t.Errorf("the direct chats were asked for %d times, want 1", n)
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
	runner.handleClientEvent(context.Background(), &recordingAcker{}, connected)
	waitPass(t, l)

	slack.mu.Lock()
	slack.rooms["public_channel"] = []string{"CNEW"}
	slack.mu.Unlock()
	first, again := tsAt(now, -3*time.Minute), tsAt(now, -time.Second)
	slack.say("CNEW", first, "U1", "<@UBOT> are you there?")
	slack.say("CNEW", again, "U1", "<@UBOT> hello?")
	runner.handleClientEvent(context.Background(), &recordingAcker{}, connected)
	l.noteInboundEnvelope(liveMessageEnvelope(t, "EvAgain", "CNEW", again, "U1", "<@UBOT> hello?"), "")
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:CNEW:" + first}; !slices.Equal(got, want) {
		t.Errorf("replayed %v, want %v", got, want)
	}
}

// The first connection ends a gap like any other. While the start's own gap is
// still to be read, that one covers it.
func TestTheFirstConnectionIsCoveredByAnUnreadStart(t *testing.T) {
	now := time.Now()
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newFakeHistory())
	l.noteInboundEnvelope(liveMessageEnvelope(t, "Ev1", "COTHER", tsAt(now, 0), "U1", "hi"), "")
	l.noteTransportUp()
	if gap := <-l.roomGaps; gap.from != tsAt(now, -20*time.Minute) || !gap.done["CKNOWN"] || gap.done["COTHER"] {
		t.Errorf("the gap = %+v, want the start's: from the last event of the run before, without the known room", gap)
	}
	l.noteTransportUp()
	if len(l.roomGaps) != 1 {
		t.Error("a first connection after the start's read began queued no gap")
	}
	(*inboundLiveness)(nil).noteTransportUp()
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

// What the reader leaves out it says: the lines below the newest page of a busy
// room.
func TestWhatIsNotReadIsInTheLog(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.page = 90 // the allowance counts lines, not pages
	slack.hollow = "CHOLLOW"
	slack.rooms["public_channel"] = []string{"CHOLLOW", "CBUSY"}
	for i := range livenessHistoryLimit + 1 {
		slack.say("CBUSY", tsAt(now, time.Duration(i-1000)*time.Second), "U1", "hello")
	}
	oldest := tsAt(now, -1000*time.Second)
	read, cleanup := captureLog(t)
	t.Cleanup(cleanup)
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if got := roomLines(rec); len(got) == 0 || got[0] != "backfill:CBUSY:"+tsAt(now, -999*time.Second) || slices.Contains(got, "backfill:CBUSY:"+oldest) {
		t.Errorf("delivered %v, want the newest %d lines, so none before %s", got, livenessHistoryLimit, tsAt(now, -999*time.Second))
	}
	for _, want := range []string{"channel=CBUSY has no mark and more than 200 messages", "channel=CHOLLOW has no mark and more than 0 messages"} {
		if !strings.Contains(read(), want) {
			t.Errorf("the log does not say %q:\n%s", want, read())
		}
	}
}

// Fifty rooms are watched, the most there is place for. A new room's first line
// is delivered all the same, and costs no watched room its mark or what it is
// owed. The new room goes from the set once nothing can bring its line again.
func TestANewRoomTakesNoWatchedRoomsPlace(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	first, owed := tsAt(now, -5*time.Minute), tsAt(now, -10*time.Minute)
	slack.say("DNEW", first, "U1", "hello")
	cfg := roomsConfig(t, now, 20*time.Minute)
	rewriteState(t, cfg, func(st *livenessState) {
		for i := range livenessMaxChannels - 1 {
			st.Channels[fmt.Sprintf("C%d", i)] = &livenessChannel{TeamID: "T1", WatermarkTS: tsAt(now, -20*time.Minute), LastSeenAt: now}
		}
		// The room heard from longest ago is still owed a line of its own, one
		// that gc refuses for now.
		st.Channels["CKNOWN"].LastSeenAt = now.Add(-time.Hour)
	})
	slack.say("CKNOWN", owed, "U1", "gc was not up for this one")

	l := newInboundLiveness(cfg, newSlackHistoryClient("xoxb-made-up"))
	rec := &deliveryRecorder{}
	refuse := true
	l.deliver = func(ctx context.Context, env slackEventEnvelope) backfillDelivery {
		if refuse && strings.HasPrefix(env.EventID, "backfill:CKNOWN:") {
			return backfillDelivery{status: http.StatusServiceUnavailable}
		}
		return rec.deliver(ctx, env)
	}
	ctx := context.Background()
	l.probe(ctx, probeModeReconnect, "startup (persisted watermarks)")
	l.readUnmarkedRooms(ctx, <-l.roomGaps)
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first}; !slices.Equal(got, want) {
		t.Fatalf("delivered %v, want %v", got, want)
	}
	if ch := l.channels["CKNOWN"]; ch == nil || len(ch.PendingTS) != 1 {
		t.Fatalf("the room heard from longest ago = %+v, want it watched and still owed its line", ch)
	}
	// A start right now would read from the same last event again: the new room
	// keeps its mark, so its line does not come twice.
	l.saveState()
	if again := newInboundLiveness(cfg, newFakeHistory()); again.channels["DNEW"] == nil {
		t.Error("the state file has no mark of the new room: a second start would deliver its line again")
	}
	refuse = false
	l.lastProbeAt = time.Time{}
	l.tick(ctx)
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first, "backfill:CKNOWN:" + owed}; !slices.Equal(got, want) {
		t.Errorf("after gc is back: delivered %v, want %v", got, want)
	}
	// A live line moves the last event past the new room's: it goes, and all the
	// others stay.
	l.noteInboundEnvelope(liveMessageEnvelope(t, "Ev1", "CKNOWN", tsAt(now, 0), "U1", "hi"), "")
	l.noteInboundEnvelope(liveMessageEnvelope(t, "Ev2", "CELSE", tsAt(now, time.Second), "U1", "hi"), "")
	if n := len(l.channels); n != livenessMaxChannels || l.channels["DNEW"] != nil || l.channels["CKNOWN"] == nil {
		t.Errorf("%d rooms watched, the new one %v; want the first %d again", n, l.channels["DNEW"], livenessMaxChannels)
	}
}

// An extra room stays while a probe may still read it, while it is owed a line
// or a thread, while a later start would read its lines again, and for good once
// it is pinned. Whether it stays or goes, the fifty others do not change.
func TestAnExtraRoomStaysWhileItIsNeeded(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		pins   []string
		owed   bool
		held   []string
		mark   time.Duration
		during bool
		stays  bool
	}{
		"nothing owed":              {mark: -30 * time.Minute},
		"a thread owed":             {mark: -30 * time.Minute, owed: true, stays: true},
		"a line owed":               {mark: -30 * time.Minute, held: []string{tsAt(now, -29*time.Minute)}, stays: true},
		"newer than the last event": {mark: -5 * time.Minute, stays: true},
		"a probe in flight":         {mark: -30 * time.Minute, during: true, stays: true},
		"pinned since":              {mark: -30 * time.Minute, pins: []string{"CEXTRA"}},
	} {
		cfg := roomsConfig(t, now, 20*time.Minute)
		cfg.livenessChannels = c.pins
		rewriteState(t, cfg, func(st *livenessState) {
			for i := range livenessMaxChannels - 1 {
				st.Channels[fmt.Sprintf("C%d", i)] = &livenessChannel{TeamID: "T1", WatermarkTS: tsAt(now, -20*time.Minute), LastSeenAt: now}
			}
			mark := tsAt(now, c.mark)
			st.Channels["CEXTRA"] = &livenessChannel{TeamID: "T1", WatermarkTS: mark, LastSeenAt: now, Extra: true, PendingTS: c.held,
				Remembered: []livenessRememberedThread{{ParentTS: mark, Cursor: mark, ActiveAt: now, Owed: c.owed}}}
		})
		l := newInboundLiveness(cfg, newFakeHistory())
		l.probing = c.during
		l.evictChannelsLocked()
		if c.pins != nil {
			// A pinned room takes a place, as on any start; it is never the one
			// that goes.
			if l.channels["CEXTRA"] == nil || len(l.channels) != livenessMaxChannels {
				t.Errorf("%s: %d rooms watched, the pinned one %v", name, len(l.channels), l.channels["CEXTRA"])
			}
			continue
		}
		others := len(l.channels)
		stays := l.channels["CEXTRA"] != nil
		if stays {
			others--
		}
		if stays != c.stays || others != livenessMaxChannels {
			t.Errorf("%s: the extra room stays = %v, want %v; %d others, want %d", name, stays, c.stays, others, livenessMaxChannels)
		}
	}
}

// The socket reconnects while the reader's own replay is under way. The rooms
// with a mark are read right after it, each from its mark at the reconnect: a
// line that comes in live before that read, and a second reconnect after the
// line, hide nothing that was missed.
func TestAReconnectDuringTheReplayStillReadsTheKnownRooms(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	first, missed, live := tsAt(now, -5*time.Minute), tsAt(now, -2*time.Second), tsAt(now, -time.Second)
	slack.say("DNEW", first, "U1", "hello")
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newSlackHistoryClient("xoxb-made-up"))
	rec := &deliveryRecorder{}
	l.deliver = func(ctx context.Context, env slackEventEnvelope) backfillDelivery {
		if env.EventID == "backfill:DNEW:"+first {
			slack.say("CKNOWN", missed, "U1", "written while the socket was down")
			l.onTransportConnected(ctx, true)
			slack.say("CKNOWN", live, "U1", "written after the reconnect")
			l.noteInboundEnvelope(liveMessageEnvelope(t, "EvLive", "CKNOWN", live, "U1", "written after the reconnect"), "")
			l.onTransportConnected(ctx, true)
		}
		return rec.deliver(ctx, env)
	}
	l.readUnmarkedRooms(context.Background(), <-l.roomGaps)
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first, "backfill:CKNOWN:" + missed}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	if len(l.reconnectMarks) != 0 {
		t.Errorf("the marks %v are still owed after the full probe", l.reconnectMarks)
	}
}

// Only a bot's message is new in the room, with a person's reply under it.
func TestAReplyUnderABotsMessageInANewRoomIsFound(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["public_channel"] = []string{"CNEW"}
	parent, reply := tsAt(now, -6*time.Minute), tsAt(now, -5*time.Minute)
	bot := map[string]any{"type": "message", "subtype": "bot_message", "bot_id": "B1", "ts": parent, "text": "build failed", "reply_count": 1, "latest_reply": reply, "thread_ts": parent}
	slack.msgs["CNEW"] = []map[string]any{bot}
	slack.msgs["CNEW|"+parent] = []map[string]any{bot, {"type": "message", "ts": reply, "thread_ts": parent, "user": "U1", "text": "<@UBOT> why?"}}
	l, rec, stop := startAdapter(t, roomsConfig(t, now, 20*time.Minute))
	waitPass(t, l)
	stop()
	if got, want := roomLines(rec), []string{"backfill:CNEW:" + reply}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
}

// Another probe is in flight when the reader has found something: the reader
// waits for its end. Its own replay does not put off the next full probe.
func TestTheReaderWaitsForAProbeInFlight(t *testing.T) {
	now := time.Now()
	slack := newRoomsSlack(t)
	slack.rooms["im"] = []string{"DNEW"}
	first := tsAt(now, -5*time.Minute)
	slack.say("DNEW", first, "U1", "hello")
	l := newInboundLiveness(roomsConfig(t, now, 20*time.Minute), newSlackHistoryClient("xoxb-made-up"))
	rec := &deliveryRecorder{}
	l.deliver = rec.deliver
	before := now.Add(-time.Hour)
	l.probing, l.lastProbeAt = true, before
	done := make(chan struct{})
	go func() { l.readUnmarkedRooms(context.Background(), <-l.roomGaps); close(done) }()
	waitRooms(t, "the room to be found", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.channels["DNEW"] != nil
	})
	if got := roomLines(rec); len(got) != 0 {
		t.Errorf("delivered %v beside the other probe", got)
	}
	l.mu.Lock()
	l.probing = false
	l.mu.Unlock()
	<-done
	if got, want := roomLines(rec), []string{"backfill:DNEW:" + first}; !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	if !l.lastProbeAt.Equal(before) {
		t.Error("the reader's own probe moved the clock of the watchdog's")
	}
}
