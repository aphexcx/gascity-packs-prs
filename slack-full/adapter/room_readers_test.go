package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// Who reads a room, by gc's ids of their sessions. gc lists the readers by the names they
// were registered under, and is asked whose each name is at that moment: all of them side
// by side, and anew for every line.
func TestRoomReaders_ByIDAskedAnewAndSideBySide(t *testing.T) {
	city := newSeatCity(t, http.NotFoundHandler(), map[string]citySession{
		"ci-1": {alias: "planner", name: "planner-desk"}, "ci-2": {alias: "finch", name: "finch-main"}, "ci-3": {alias: "wren", name: "wren-main"},
		"ci-old": {alias: "rig/worker-b", name: "worker-b-ci-old", closed: true}, "ci-retired": {lasting: "quill", archived: true},
	})
	cfg := config{gcAPIBase: city.url, cityName: "test-city", provider: "slack", accountID: testTeamID}
	city.rooms["C_BOUND"], city.groups["C_GROUP"] = "planner", "finch,ci-3,ci-old,ci-retired,nobody"
	city.rooms["C_ELSE"] = "wren"
	want := func(when, room string, ids []string, nobody, whole bool) {
		t.Helper()
		got, none, all := roomReaders(cfg, room)
		if slices.Sort(got); !slices.Equal(got, ids) || none != nobody || all != whole {
			t.Errorf("%s: readers %v, nobody %v, whole %v; want %v, %v, %v", when, got, none, all, ids, nobody, whole)
		}
	}
	want("a room bound to an agent", "C_BOUND", []string{"ci-1"}, false, true)
	want("a group, with sessions that have ended and a name of nobody", "C_GROUP", []string{"ci-2", "ci-3"}, false, true)
	want("a room of nobody", "C_NEW", nil, true, true)

	city.set(func(c *seatCity) {
		c.sessions["ci-1"], c.sessions["ci-2"] = citySession{alias: "robin", name: "robin-main"}, citySession{alias: "planner", name: "finch-main"}
	})
	want("the name went to another session since the last line", "C_BOUND", []string{"ci-2"}, false, true)

	city.set(func(c *seatCity) { c.silentOn["finch"] = true })
	want("gc is silent about one of them", "C_GROUP", []string{"ci-3"}, false, false)
	city.set(func(c *seatCity) { c.roomsUnread = true })
	want("gc does not list the readers", "C_BOUND", nil, false, false)

	// Three slow answers take as long as one.
	const each = 300 * time.Millisecond
	city.set(func(c *seatCity) {
		c.roomsUnread, c.silentOn = false, map[string]bool{}
		c.groups["C_THREE"] = "planner,robin,wren"
		c.onAsk = func(name string) {
			if !strings.HasPrefix(name, "ci-") {
				time.Sleep(each / 2) // a name is asked by two questions
			}
		}
	})
	began := time.Now()
	want("three slow answers", "C_THREE", []string{"ci-1", "ci-2", "ci-3"}, false, true)
	if took := time.Since(began); took > 2*each {
		t.Errorf("three questions of %s took %s: they were asked one after the other", each, took)
	}
}
