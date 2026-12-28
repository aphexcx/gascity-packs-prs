package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// /healthz stands on the public listener and asks nobody who they are. A room's
// name can be a customer's, so the page says how many and never who or where.
func TestHealthPageNamesNobody(t *testing.T) {
	const telling, elsewhere, folder = "northwind-takeover", "C0SEATOPEN", "/srv/northwind/ingress"
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}})
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.gw.ears.now = func() time.Time { return now }
	s.setRow(func(r *CompanyRoom) { r.Name = telling })
	prevCompany := companyHealthStatus.Swap(s.gw)
	t.Cleanup(func() { companyHealthStatus.Store(prevCompany) })
	stalled := newInboundLiveness(config{livenessStallAfter: time.Minute, livenessChannels: []string{testChannelID}}, newFakeHistory())
	stalled.stalledSince, stalled.lastInboundAt = now, now
	prevLiveness := livenessHealth.Swap(stalled)
	t.Cleanup(func() { livenessHealth.Store(prevLiveness) })

	socket := newSocketModeRunner(socketTestConfig(t, "http://127.0.0.1:0"), nil, nil, nil)
	socket.setLastErr("connection refused")
	prevSocket := socketModeHealth.Swap(socket)
	t.Cleanup(func() { socketModeHealth.Store(prevSocket) })
	check := newInstallChecker(config{installCheckMode: installCheckEnforce, installCheckDir: t.TempDir()})
	check.armOnce(context.Background())
	prevCheck := installCheckHealth.Swap(check)
	t.Cleanup(func() { installCheckHealth.Store(prevCheck) })

	names := []string{telling, testChannelID, elsewhere, folder}
	for _, a := range s.dirStore.Snapshot().Agents() {
		names = append(names, a.Name, a.AppID, a.BotUserID)
	}
	if len(names) < 10 {
		t.Fatalf("only %d names to look for: the search is empty", len(names))
	}
	page := func(state, want string) {
		t.Helper()
		s.wait()
		s.gw.sweepOnce()
		rec := httptest.NewRecorder()
		handleHealthz(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		text := fmt.Sprint(rec.Header()) + "\n" + rec.Body.String()
		for _, name := range names {
			if strings.Contains(text, name) {
				t.Errorf("%s: the page names %q: %s", state, name, text)
			}
		}
		if !strings.Contains(text, want) {
			t.Errorf("%s: the page lacks %q: %s", state, want, text)
		}
	}
	page("before any line", "company_store_ready=true")
	for i := 0; i < 3; i++ {
		s.switchboard(roomLine(testChannelID, fmt.Sprintf("170000000%d.000100", i), "", "hello"))
	}
	now = now.Add(time.Hour)
	// The room lists riley too, whose app stays silent all along.
	page("never heard", "\nseat_app_ears_ok=0\nseat_app_ears_deaf=0\nseat_app_ears_never_heard=2\n")
	s.ollie(roomLine(elsewhere, "1700000005.000100", "", "hello"))
	page("deaf in one room", "\nseat_app_ears_ok=0\nseat_app_ears_deaf=1\nseat_app_ears_never_heard=1\n")
	s.ollie(roomLine(testChannelID, "1700000002.000100", "", "hello"))
	page("hearing", "\nseat_app_ears_ok=1\nseat_app_ears_deaf=0\nseat_app_ears_never_heard=1\n")
	s.gw.setStoreError(errors.New(`ingress receipts: mkdir "` + folder + `": permission denied`))
	page("no store", `company_store_error="see the adapter's log"`)
}

// The names stand in the adapter's log: a line at each change, none in between.
func TestSeatAppEarsAreLoggedAtAChange(t *testing.T) {
	s := newSeatRoom(t, map[string][]string{testChannelID: {plantedSwitchboard, plantedOllie}})
	// Later than today: a receipt has the real time, and the log takes the later one.
	now := time.Date(2126, 1, 2, 3, 0, 0, 0, time.UTC)
	s.gw.ears.now = func() time.Time { return now }
	logged := func() string {
		t.Helper()
		s.wait()
		var out bytes.Buffer
		before := log.Writer()
		log.SetOutput(&out)
		defer log.SetOutput(before)
		s.gw.sweepOnce()
		s.gw.sweepOnce()
		var ears []string
		for _, l := range strings.Split(out.String(), "\n") {
			if i := strings.Index(l, "seat_app_ears="); i >= 0 && strings.Contains(l, " agent=ollie ") {
				ears = append(ears, l[i:])
			}
		}
		return strings.Join(ears, "\n")
	}
	want := func(when, line string) {
		t.Helper()
		if got := logged(); got != line {
			t.Errorf("%s: logged %q, want %q", when, got, line)
		}
	}
	line := func(n int) map[string]any {
		return roomLine(testChannelID, fmt.Sprintf("170000000%d.000100", n), "", "hello")
	}
	want("before any line", "")
	s.switchboard(line(0))
	now = now.Add(time.Hour)
	want("one line without its copy", "seat_app_ears=ok agent=ollie last_room_line=none missed=1 missed_since=2126-01-02T03:00:00Z")
	// The app gets the channel events now. Its first line has to show in the log.
	s.ollie(line(1))
	s.switchboard(line(1))
	want("the first line", "seat_app_ears=ok agent=ollie last_room_line=2126-01-02T04:00:00Z missed=0")
	for n := 2; n < 5; n++ {
		s.switchboard(line(n))
	}
	want("three lines whose copies may still come", "")
	now = now.Add(time.Hour)
	want("three lines without its copy", "seat_app_ears=deaf agent=ollie last_room_line=2126-01-02T04:00:00Z missed=3 missed_since=2126-01-02T04:00:00Z rooms=orchestrator-team")
	s.switchboard(line(5))
	now = now.Add(time.Hour)
	want("one more", "")
	s.ollie(line(5))
	want("it hears again", "seat_app_ears=ok agent=ollie last_room_line=2126-01-02T06:00:00Z missed=0")
	// Nothing changes for a room without the switchboard, so the age of the last
	// line is all there is to go by: it is told once a day.
	now = now.Add(time.Hour)
	s.ollie(line(6))
	want("another line on that day", "")
	now = now.Add(24 * time.Hour)
	want("the next day", "seat_app_ears=ok agent=ollie last_room_line=2126-01-02T07:00:00Z missed=0")
}
