package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A named seat's copy of a line is owed to one session, by gc's id of it, and the debt
// stands in the line's record until that session's own transcript shows the line or the
// copy is set aside with a reason (gp-e4bit).

const (
	orangesLine = "please ask @ops about the oranges"
	oranges     = "about the oranges"
)

func planner() map[string]citySession {
	return map[string]citySession{"ci-1": {alias: "planner", name: "planner-desk", lasting: "planner"}}
}

func (s *seatLane) heldAs(t *testing.T, ts, session, kind string) func() bool {
	return func() bool {
		v := s.record(t, ts)
		return len(v.Rows) == 1 && v.Rows[0].Session == session && v.Rows[0].Held == kind
	}
}

func (s *seatLane) isDelivered(t *testing.T, ts, session string) func() bool {
	return func() bool {
		v := s.record(t, ts)
		return len(v.Rows) == 0 && len(v.done("delivered")) == 1 && v.done("delivered")[0].Session == session
	}
}

// 1. gc's word that it typed the text in moves no row, nor does the line in somebody
// else's transcript. The look at the row's own session does.
func TestSeatRow_OnlyTheLookAtItsOwnSessionDelivers(t *testing.T) {
	city := planner()
	city["ci-2"] = citySession{alias: "finch", name: "finch-main", lasting: "finch"}
	s := newSeatLane(t, city, map[string]string{"ops": "ci-1"})
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed and on record as held", s.heldAs(t, ts, "ci-1", "typed"))
	s.gc.mu.Lock()
	s.gc.entries["ci-2"] = append(s.gc.entries["ci-2"], pasteEntry{s.clock.now(), s.gc.posts[0]})
	s.gc.mu.Unlock()
	s.pass(4 * time.Minute)
	if v := s.record(t, ts); len(v.Done) != 0 || len(v.Rows) != 1 {
		t.Fatalf("gc called the post a success and another session has the line: %+v, want the row still held", v)
	}
	s.gc.readQueue(s.clock.now())
	s.soon(t, "the row is delivered when its session shows the line", s.isDelivered(t, ts, "ci-1"))
	if got := s.posts(oranges); !slices.Equal(got, []string{"ci-1"}) {
		t.Errorf("posted to %v, want once to the session's id", got)
	}
}

// 2. Each of the four kinds of held goes on by its own rule at the next start: only a copy
// that was not posted, or that gc refused, is posted.
func TestSeatRow_EachKindOfHeldHasItsOwnReplay(t *testing.T) {
	for _, c := range []struct {
		held   string
		before func(s *seatLane) // how the first run gets there
		after  func(s *seatLane) // what changes before or after the next start
		posts  int               // over both runs
	}{
		{"not_posted", func(s *seatLane) { s.roomsUnread = true }, func(s *seatLane) { s.set(func(c *seatCity) { c.roomsUnread = false }) }, 1},
		{"refused", func(s *seatLane) { s.gc.refuse = func(int, string, string) string { return refusedHooksRunning } },
			func(s *seatLane) {
				s.gc.mu.Lock()
				defer s.gc.mu.Unlock()
				s.gc.refuse = func(int, string, string) string { return "" }
			}, -1},
		// These two are looked for, whatever gc says or does not say about the room.
		{"posted", func(s *seatLane) { s.gc.silent = func(int) bool { return true } }, func(s *seatLane) { s.set(func(c *seatCity) { c.roomsUnread = true }) }, 1},
		{"typed", func(s *seatLane) { s.gc.typedAway(1) }, func(s *seatLane) { s.set(func(c *seatCity) { c.roomsUnread = true }) }, 1},
	} {
		t.Run(c.held, func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			c.before(s)
			ts := s.tell(t, orangesLine)
			s.soon(t, "the copy is held as "+c.held, s.heldAs(t, ts, "ci-1", c.held))
			s.stop()
			if v := s.record(t, ts); len(v.Rows) != 1 || v.Rows[0].Held != c.held {
				t.Fatalf("the stopped run left %+v, want the row held as %s", v, c.held)
			}
			first := len(s.posts(oranges))
			c.after(s)
			s.again(t)
			if c.held == "typed" {
				s.pass(6 * time.Minute)
				if got := s.posts(oranges); len(got) != 1 {
					t.Fatalf("a copy that gc typed was posted %d times", len(got))
				}
				s.gc.readQueue(s.clock.now())
			}
			s.soon(t, "the next run ends the row", s.isDelivered(t, ts, "ci-1"))
			got := s.posts(oranges)
			if want := c.posts; (want > 0 && len(got) != want) || (want < 0 && len(got) != first+1) {
				t.Errorf("%d posts, %d of them before the restart", len(got), first)
			}
			if slices.ContainsFunc(got, func(to string) bool { return to != "ci-1" }) {
				t.Errorf("posted to %v, want the session's id alone", got)
			}
			if n := s.given("ci-1", oranges); n != 1 {
				t.Errorf("the session was given the line %d times, want once", n)
			}
		})
	}
}

// 3. A row leaves held in one write: no version of the record lacks it, and none has it
// twice.
func TestSeatRow_EachWayOutIsOneWrite(t *testing.T) {
	for _, c := range []struct {
		name string
		city map[string]citySession
		then func(s *seatLane)
		end  func(v recordView) bool
	}{
		{"delivered", planner(), func(*seatLane) {}, func(v recordView) bool { return len(v.done("delivered")) == 1 }},
		{"handed over", planner(), func(s *seatLane) {
			s.end("ci-1")
			s.set(func(c *seatCity) {
				c.sessions["ci-9"] = citySession{alias: "planner", name: "planner-desk", lasting: "planner"}
			})
		}, func(v recordView) bool { return len(v.done("set_aside")) == 1 && len(v.done("delivered")) == 1 }},
		{"set aside", map[string]citySession{"ci-1": {alias: "rig/worker-b", name: "worker-b-ci-1"}}, func(s *seatLane) { s.end("ci-1") },
			func(v recordView) bool { return len(v.done("set_aside")) == 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatLane(t, c.city, map[string]string{"ops": "ci-1"})
			var ts string
			seen := map[int64]recordView{}
			look := func() {
				if v := s.record(t, ts); ts != "" && v.Generation > 0 {
					seen[v.Generation] = v
				}
			}
			s.roomsUnread = true
			ts = s.tell(t, orangesLine)
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			s.stop()
			s.cfg.draining.Store(false)
			c.then(s)
			s.set(func(c *seatCity) { c.roomsUnread = false })
			s.again(t)
			s.soon(t, "the row ends", func() bool { look(); return c.end(s.record(t, ts)) })
			look()
			for generation, v := range seen {
				rows := map[string]int{}
				for _, r := range slices.Concat(v.Rows, v.Done) {
					rows[r.Session]++
				}
				if rows["ci-1"] != 1 {
					t.Errorf("version %d of the record has the row %d times: %+v", generation, rows["ci-1"], v)
				}
				if over := v.done("set_aside"); c.name == "handed over" && len(over) == 1 && (over[0].To != "ci-9" || rows["ci-9"] != 1) {
					t.Errorf("version %d: the row is handed over and the next session's is not there: %+v", generation, v)
				}
			}
		})
	}
}

// 4. The clean-up takes no record with a copy that is still owed, however old the line is,
// and keeps one that ended for its seven days from then on.
func TestSeatRow_AHeldRowOutlivesTheCleanUp(t *testing.T) {
	const week = 7 * 24 * time.Hour
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.clock.pass(-week - 12*time.Hour)
	s.gc.mu.Lock()
	s.gc.start = s.clock.now()
	s.gc.mu.Unlock()
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
	sweep := func() {
		if _, err := s.cfg.companyGateway.store().Sweep(week); err != nil {
			t.Fatal(err)
		}
		if _, _, _, _, _, err := s.cfg.companyGateway.store().SweepAndPending(week); err != nil {
			t.Fatal(err)
		}
	}
	if sweep(); len(s.record(t, ts).Rows) != 1 {
		t.Fatal("the clean-up took a record with a copy that is owed")
	}
	for range 26 { // a day without an answer ends it, half a day less than a week ago
		s.clock.pass(time.Hour)
		time.Sleep(40 * time.Millisecond)
	}
	s.soon(t, "the copy is set aside after a day", func() bool { return len(s.record(t, ts).done("set_aside")) == 1 })
	if sweep(); len(s.record(t, ts).Done) != 1 {
		t.Error("the clean-up counted the seven days from the line and not from its end")
	}
}

// 5. A name may start a seat, and only an id gets the line. Until gc says the id, the name
// is asked and nothing is owed to anybody.
func TestSeatRow_ANameStartsASeatWithoutTheLine(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-old": {lasting: "planner", closed: true}}, map[string]string{"ops": "planner"})
	s.noStart = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "gc is asked to start the seat", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.wakes) > 1 })
	v := s.record(t, ts)
	if len(v.Rows) != 1 || v.Rows[0].Session != "" || v.Rows[0].Held != "" || len(v.Rows[0].Names) != 1 || v.Rows[0].Names[0].Record != "planner" {
		t.Fatalf("while gc names no session the record has %+v, want the name asked and nothing held", v)
	}
	s.set(func(c *seatCity) { c.noStart = false })
	s.soon(t, "the started session has the line", s.isDelivered(t, ts, "ci-started-1"))
	if got := s.posts(""); !slices.Equal(got, []string{"ci-started-1"}) {
		t.Errorf("posted to %v, want once to the id that gc named", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.wakes {
		if strings.Contains(w, "oranges") || !strings.Contains(w, "/session/planner/wake") {
			t.Errorf("the start says %q, want the name and no word of the line", w)
		}
	}
}

// 6. The debt of a session that has ended goes to the live session with the lasting name in
// gc's own record of the ended one. Nobody else gets it: not who has the alias now, not the
// next worker. A retired session has ended too, though gc leaves its record open.
func TestSeatRow_AnEndedSeatsDebtGoesWhereGCsRecordLeads(t *testing.T) {
	type city = map[string]citySession
	for _, c := range []struct {
		name  string
		first citySession
		then  func(c *seatCity)
		to    string // "" means that nobody gets it
		why   string
	}{
		{"closed, the seat has a new session and the alias went to somebody else", citySession{alias: "desk", name: "planner-desk", lasting: "planner"},
			func(c *seatCity) {
				c.sessions["ci-1"] = citySession{lasting: "planner", closed: true}
				c.sessions["ci-2"] = citySession{alias: "desk", name: "finch-main", lasting: "finch"}
				c.sessions["ci-3"] = citySession{alias: "planner", name: "planner", lasting: "planner"}
			}, "ci-3", "handed_over"},
		{"retired, the seat has a new session", citySession{alias: "planner", name: "planner", lasting: "planner"},
			func(c *seatCity) {
				c.sessions["ci-1"] = citySession{lasting: "planner", archived: true}
				c.sessions["ci-3"] = citySession{alias: "planner", name: "planner", lasting: "planner"}
			}, "ci-3", "handed_over"},
		{"closed, nobody has the seat's name yet", citySession{alias: "planner", name: "planner", lasting: "planner"},
			func(c *seatCity) { c.sessions["ci-1"] = citySession{lasting: "planner", closed: true} }, "ci-started-1", "handed_over"},
		{"a worker, whose alias the next worker has", citySession{alias: "rig/worker-b", name: "worker-b-ci-1"},
			func(c *seatCity) {
				c.sessions["ci-1"] = citySession{alias: "rig/worker-b", name: "worker-b-ci-1", closed: true}
				c.sessions["ci-2"] = citySession{alias: "rig/worker-b", name: "worker-b-ci-2"}
			}, "", "ended"},
		{"gc knows the session no more", citySession{alias: "planner", name: "planner", lasting: "planner"},
			func(c *seatCity) {
				delete(c.sessions, "ci-1")
				c.sessions["ci-2"] = citySession{alias: "planner", name: "planner", lasting: "planner"}
			}, "", "ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatLane(t, city{"ci-1": c.first}, map[string]string{"ops": "ci-1"})
			s.roomsUnread = true
			ts := s.tell(t, orangesLine)
			s.soon(t, "the copy is held for the first session", s.heldAs(t, ts, "ci-1", "not_posted"))
			s.set(func(city *seatCity) { c.then(city); city.roomsUnread = false })
			s.soon(t, "the debt of the ended session ends", func() bool { return len(s.record(t, ts).done("set_aside")) == 1 })
			aside := s.record(t, ts).done("set_aside")[0]
			if aside.Session != "ci-1" || aside.Why != c.why || aside.To != c.to {
				t.Errorf("set aside %+v, want ci-1, %q and the next one %q", aside, c.why, c.to)
			}
			if c.to != "" {
				s.soon(t, "the next session has the line", s.isDelivered(t, ts, c.to))
			}
			s.pass(2 * time.Minute)
			var want []string
			if c.to != "" {
				want = []string{c.to}
			}
			if got := s.posts(oranges); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("posted to %v, want %v", got, want)
			}
			if c.to == "" {
				s.soon(t, "somebody is told that nobody gets the line", func() bool { return s.told() == 1 })
			} else if s.told() != 0 {
				t.Errorf("%d mails about a line that arrived", s.told())
			}
		})
	}
}
