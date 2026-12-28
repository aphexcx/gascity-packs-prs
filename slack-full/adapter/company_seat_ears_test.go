package main

import (
	"fmt"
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
	next("switchboard")
	next("switchboard")
	now = now.Add(20 * time.Minute)
	want("four lines without its copy", "seat_app_ears=deaf agent=ollie last_room_line=2026-01-02T03:10:00Z missed=4 missed_since=2026-01-02T04:15:00Z")
	next("seat")
	want("it hears again", "seat_app_ears=ok agent=ollie last_room_line=2026-01-02T04:55:00Z missed=0")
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
	s.wait()
	now = now.Add(time.Hour)
	if d := s.gw.healthzDetail(); !strings.Contains(d, "\nseat_app_ears=never_heard agent=ollie last_room_line=none missed=3 missed_since=2026-01-02T03:00:00Z\n") {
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
