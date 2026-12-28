package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ---- a seat's app that hears nothing any more ---------------------------------------

// The rooms with both apps show it: the switchboard goes on hearing people there
// and the seat's own copies stop. Nothing is asked of Slack for this.
func TestSeatAppEarsLine(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}})
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.gw.ears.now = func() time.Time { return now }
	line := 0
	next := func(copies ...string) {
		t.Helper()
		line++
		now = now.Add(5 * time.Minute)
		ev := roomLine(testChannelID, fmt.Sprintf("17000000%02d.000100", line), "", "is the report ready?")
		for _, c := range copies {
			if c == "seat" {
				s.ollie(ev)
			} else {
				s.switchboard(ev)
			}
		}
		s.wait()
	}
	ears := func() string {
		var out []string
		for _, l := range strings.Split(s.gw.healthzDetail(), "\n") {
			if strings.HasPrefix(l, "seat_app_ears=") && strings.Contains(l, "agent=ollie ") {
				out = append(out, l)
			}
		}
		return strings.Join(out, "\n")
	}
	want := func(when, line string) {
		t.Helper()
		if got := ears(); got != line {
			t.Errorf("%s: %q, want %q", when, got, line)
		}
	}
	want("before any line", "")
	next("switchboard", "seat")
	next("seat", "switchboard")
	now = now.Add(time.Hour)
	want("hearing, then a quiet hour", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T03:10:00Z missed=0")
	next("switchboard")
	want("a line whose copy may still come", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T03:10:00Z missed=0")
	next("switchboard")
	now = now.Add(10 * time.Minute)
	want("two lines without its copy", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T03:10:00Z missed=2 missed_since=2026-01-02T04:15:00Z")
	next("switchboard")
	next("switchboard")
	now = now.Add(20 * time.Minute)
	deaf := "seat_app_ears=deaf agent=ollie last_room_line=2026-01-02T03:10:00Z missed=4 missed_since=2026-01-02T04:15:00Z rooms=orchestrator-team"
	want("four lines without its copy", deaf)
	// Another channel goes on: Slack subscribes an app to public and to private
	// channels apart, and an app can be taken out of one room.
	s.ollie(roomLine("C0SEATOPEN", "1700000050.000100", "", "elsewhere"))
	s.wait()
	want("hearing another channel", strings.Replace(deaf, "03:10:00Z missed", "05:00:00Z missed", 1))
	// The row is corrected: the seat does not belong in this room.
	s.setRow(func(r *CompanyRoom) { r.Members, r.AmbientWake, r.MentionWake = []string{"riley"}, nil, nil })
	want("out of the row", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T05:00:00Z missed=0")
	s.setRow(func(*CompanyRoom) {})
	next("seat")
	want("it hears again", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T05:05:00Z missed=0")
}

// An app that asks Slack for direct messages alone has never heard a room, which
// is not the same as having gone deaf.
func TestSeatAppEarsNeverHeard(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard}})
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.gw.ears.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		s.switchboard(roomLine(testChannelID, fmt.Sprintf("170000000%d.000100", i), "", "hello"))
	}
	bot := roomLine(testChannelID, "1700000005.000100", "", "a bot's line is no measure")
	bot["bot_id"] = "B0OTHERBOT"
	s.switchboard(bot)
	// Nor is a line that the switchboard itself read only later.
	env := slackEventEnvelope{Type: "event_callback", TeamID: testTeamID, APIAppID: switchAppID, EventID: "backfill:late", replayed: true}
	env.Event, _ = json.Marshal(roomLine(testChannelID, "1700000006.000100", "", "read later"))
	if !s.gw.tryHandleEvent(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/slack/events", nil), env, s.gw.agentAppsSnapshot()) {
		t.Fatal("the room did not take the line read later")
	}
	s.wait()
	now = now.Add(time.Hour)
	// The status sorts by name, and leaves the directory in its own order.
	agents := s.dirStore.Snapshot().Agents()
	agents[0], agents[1] = agents[1], agents[0]
	defer func() {
		if a := s.dirStore.Snapshot().Agents(); a[0].Name != "riley" {
			t.Errorf("the status changed the directory: %v", a)
		}
	}()
	if d := s.gw.healthzDetail(); !strings.Contains(d, "\nseat_app_ears=never_heard agent=ollie last_room_line=none missed=3 missed_since=2026-01-02T03:00:00Z rooms=orchestrator-team\n") {
		t.Errorf("status: %q", d)
	}
}

// A restart forgets what was heard, and the receipts on disk still know it.
func TestSeatAppEarsAfterARestart(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedOllie}})
	s.ollie(roomLine(testChannelID, "1700000000.005100", "", "hello"))
	s.wait()
	r, err := s.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1700000000.005100"})
	if err != nil || r == nil {
		t.Fatalf("receipt: %v, %v", r, err)
	}
	s.restart()
	s.gw.sweepOnce()
	want := "seat_app_ears=ok agent=ollie last_room_line=" + r.ReceivedAt.UTC().Format(time.RFC3339) + " missed=0\n"
	if d := s.gw.healthzDetail(); !strings.Contains(d, want) {
		t.Errorf("status lacks %q: %q", want, d)
	}
}
