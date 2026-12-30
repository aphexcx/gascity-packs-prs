package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// What can still become of a copy that went out, or that gc refuses, or that somebody was told
// about (gp-h9smd).

// gate holds gc's work on every post that has word in its text until it is opened. gc refuses
// the post then.
type gate struct {
	reached, open chan struct{}
	once, opened  sync.Once
}

func (s *seatLane) refusesSlowly(word string) *gate {
	g := &gate{reached: make(chan struct{}), open: make(chan struct{})}
	s.gc.mu.Lock()
	defer s.gc.mu.Unlock()
	s.gc.refuse = func(_ int, _, text string) string {
		if !strings.Contains(text, word) {
			return ""
		}
		s.gc.mu.Unlock() // gc takes other posts meanwhile
		g.once.Do(func() { close(g.reached) })
		<-g.open
		s.gc.mu.Lock()
		return refusedHooksRunning
	}
	return g
}

func (g *gate) release() { g.opened.Do(func() { close(g.open) }) }

func (s *seatLane) refuses(why string) {
	s.gc.mu.Lock()
	defer s.gc.mu.Unlock()
	s.gc.refuse = func(int, string, string) string { return why }
}

func (s *seatLane) unwritten(ts string) {
	s.hist.mu.Lock()
	defer s.hist.mu.Unlock()
	s.hist.byChan[seatRoom] = slices.DeleteFunc(s.hist.byChan[seatRoom], func(m slackHistoryMessage) bool { return m.TS == ts })
}

func (s *seatLane) deletes(t *testing.T, ts string) {
	t.Helper()
	s.unwritten(ts)
	s.notice(t, ts, "", func(n, _ map[string]any) {
		n["subtype"], n["deleted_ts"] = "message_deleted", ts
		delete(n, "message")
	})
}

// gc works on the older copy for a while before it refuses it. The record says "posted" then,
// and nobody knows yet whether it was: the newer line does not slip by in that moment.
func TestSeatHeld_APostThatGoesOnHoldsTheNewerLine(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	works := s.refusesSlowly(oranges)
	t.Cleanup(works.release)
	first := s.tell(t, orangesLine)
	<-works.reached
	s.soon(t, "the record says posted", s.heldAs(t, first, "ci-1", "posted"))
	s.clock.pass(2 * time.Second)
	s.tell(t, "please ask @ops about the lemons")
	s.pass(3 * time.Minute)
	if s.goesOut("lemons") {
		t.Errorf("the newer line went to %v while gc worked on the older one", s.posts("lemons"))
	}
	s.refuses("")
	works.release()
	s.soon(t, "both are through", func() bool { return s.given("ci-1", oranges) == 1 && s.given("ci-1", "lemons") == 1 })
	s.gc.mu.Lock()
	defer s.gc.mu.Unlock()
	if last := s.gc.landed[len(s.gc.landed)-1]; !strings.Contains(last, "lemons") {
		t.Errorf("the seat read last: %q", last)
	}
}

// The sender edits or deletes the line while gc works on its copy, and gc refuses the copy
// then. The older text goes out no more. The copy is set aside without a word to anybody, and
// holds no newer line.
func TestSeatHeld_AnEditWhileTheCopyIsOut(t *testing.T) {
	const then = "please ask @finch about the lemons"
	for _, deleted := range []bool{false, true} {
		for _, shed := range []bool{false, true} { // the notice is shed once Slack has its answer
			t.Run(fmt.Sprintf("deleted %v, shed %v", deleted, shed), func(t *testing.T) {
				s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
				s.sawLive()
				works := s.refusesSlowly(oranges)
				t.Cleanup(works.release)
				ts := s.tell(t, orangesLine)
				<-works.reached
				s.soon(t, "the record says posted", s.heldAs(t, ts, "ci-1", "posted"))
				s.clock.pass(10 * time.Second)
				s.shedding = shed
				if deleted {
					s.deletes(t, ts)
				} else {
					s.edit(ts, then)
					s.notice(t, ts, then, nil)
				}
				s.shedding = false
				s.pass(time.Minute)
				works.release()
				s.soon(t, "nothing of the line is open", s.through(t, ts))
				s.quiet(t)
				want, to := []string{"ci-1 by_a_person"}, []string(nil)
				if !deleted {
					want, to = append(want, "ci-2 delivered"), []string{"ci-2"}
				}
				if _, _, done := s.owes(t, ts); !slices.Equal(done, want) || len(s.posts(oranges)) != 1 || !slices.Equal(s.posts("lemons"), to) {
					t.Errorf("the record says %v; the older text was posted %d times, the newer one went to %v", done, len(s.posts(oranges)), s.posts("lemons"))
				}
				if s.told() != 0 || s.signs(ts) != 0 {
					t.Errorf("%d mails and %d signs about a line that its sender changed", s.told(), s.signs(ts))
				}
				began := s.clock.now()
				next := s.tell(t, "please ask @ops about the limes")
				s.soonIn(t, "the next line is through", s.isDelivered(t, next, "ci-1"), 100*time.Millisecond)
				if took := s.clock.now().Sub(began); took > 3*time.Minute {
					t.Errorf("the next line waited %s", took)
				}
			})
		}
	}
}

// gc typed the copy into a turn that goes on, and the sender deletes the line. The conversation
// ends without having read it. The next one is not given a text that is no more.
func TestSeatHeld_ADeletedLineIsNotTypedAgain(t *testing.T) {
	for _, deleted := range []bool{true, false} {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.gc.typedAway(1)
		ts := s.tell(t, orangesLine)
		s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
		s.clock.pass(time.Minute)
		if deleted {
			s.deletes(t, ts)
		}
		s.clock.pass(time.Minute)
		s.gc.handoff(s.clock.now())
		s.pass(8 * time.Minute)
		if !deleted { // the control: that conversation is given the line
			s.soon(t, "the next conversation has the line", s.isDelivered(t, ts, "ci-1"))
			continue
		}
		if n := len(s.posts(oranges)); n != 1 {
			t.Errorf("a deleted line was posted %d times", n)
		}
		s.stop()
	}
}

// Slack sends a notice for a link's preview too, with the same text and no time of an edit.
// Nobody has to ask Slack which text stands.
func TestSeatHeld_APreviewIsNoEdit(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	slack := s.slackWithout()
	slack.hide(ts)
	s.notice(t, ts, orangesLine, func(_, m map[string]any) { delete(m, "edited") })
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	if slack.reads != 0 {
		t.Errorf("Slack was asked %d times", slack.reads)
	}
}

// A notice comes while the line's own event still loads its files. It is this run's line: what
// the notice starts does not look for a copy of an earlier run first.
func TestSeatHeld_ANoticeBesideItsEventIsOfThisRun(t *testing.T) {
	for _, atWork := range []bool{true, false} {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.silent = true
		g, ts := s.cfg.companyGateway, fmt.Sprintf("%d.000001", s.clock.now().Unix())
		env := inChannel(plainRoomEnvelope(t, "Ev-1", seatRoom, ts, "", orangesLine), "channel")
		g.admitSeats(s.cfg, env)
		ev := slackMessageEvent{Type: "message", Channel: seatRoom, TS: ts}
		if atWork {
			t.Cleanup(g.eventAtWork(s.cfg, "T1", ev))
		}
		s.notice(t, ts, "please ask @ops about the lemons", nil)
		g.seatMu.Lock()
		l := g.seatLines[receiptID(ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})]
		g.seatMu.Unlock()
		if l == nil || l.resumed == atWork {
			t.Errorf("the event is at work %v, and the notice's keeper is %+v", atWork, l)
		}
		s.stop()
	}
}

// A text that comes in stops every copy at once, before anybody has settled which one stands.
// The same text does not.
func TestSeatHeld_AnotherTextStopsEveryCopyAtOnce(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	g, origin := s.cfg.companyGateway, ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts}
	g.seatMu.Lock()
	kept := g.seatLines[receiptID(origin)]
	g.seatMu.Unlock()
	kept.mu.Lock()
	text := kept.text
	kept.mu.Unlock()
	l := &seatLine{g: g, cfg: s.cfg, origin: origin, posting: map[string]bool{}, news: make(chan struct{}, 1), text: text} // that keeper's twin, so that nobody settles anything here
	r, err := g.store().Get(origin)
	if err != nil {
		t.Fatal(err)
	}
	stands := func() bool { got, _, _ := l.standing(r); return got == text }
	l.hear(&seatLine{heard: []*seatText{l.textOf(slackMessageEvent{Type: "message", Channel: seatRoom, TS: ts, User: "U_PERSON", Text: orangesLine}, text.inbound)}})
	if !stands() {
		t.Error("the same text came in, and the copy waits")
	}
	l.hear(&seatLine{heard: []*seatText{l.textOf(slackMessageEvent{Type: "message", Channel: seatRoom, TS: ts, User: "U_PERSON", Text: "another text"}, text.inbound)}})
	if stands() || l.mayPost("ci-1", mentionOnlyTarget{open: &mentionOnlyOpen{}}, text) {
		t.Error("another text came in, and the older one still goes out")
	}
}

// Two lines are typed into a conversation that ends without reading them. The next one gets
// the older line first, whichever of the two looks first.
func TestSeatHeld_TheNextConversationReadsTheOlderLineFirst(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.gc.mu.Lock()
	s.gc.working, s.gc.unread = true, func(n int) bool { return n <= 2 }
	s.gc.mu.Unlock()
	first := s.tell(t, "please ask @ops about the oranges")
	s.soon(t, "the older copy is typed", s.heldAs(t, first, "ci-1", "typed"))
	s.clock.pass(11 * time.Minute) // its keeper looks once a minute by now
	second := s.tell(t, "please ask @ops about the lemons")
	s.soonIn(t, "the newer copy is typed", s.heldAs(t, second, "ci-1", "typed"), 100*time.Millisecond)
	s.clock.pass(time.Minute)
	s.gc.handoff(s.clock.now())
	if !s.cfg.companyGateway.olderSeatLine(s.cfg, ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: second}, "ci-1") {
		t.Error("the conversation that had both is over, and the older line does not go first")
	}
	s.soon(t, "both are through", func() bool { return s.through(t, first)() && s.through(t, second)() })
	s.gc.mu.Lock()
	defer s.gc.mu.Unlock()
	var read []string
	for _, text := range s.gc.landed {
		for _, word := range []string{"oranges", "lemons"} {
			if strings.Contains(text, "about the "+word) {
				read = append(read, word)
			}
		}
	}
	if !slices.Equal(read, []string{"oranges", "lemons"}) {
		t.Errorf("the next conversation read %v", read)
	}
}

// An older copy is still owed to the seat's last session, which has ended. It goes on to the
// next one, so a newer line for that one waits. Another seat's debt holds nothing, and while
// gc does not say whether a session has ended nobody can tell.
func TestSeatHeld_TheDebtOfAnEndedSessionGoesFirst(t *testing.T) {
	s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	first := s.tell(t, orangesLine)
	s.soon(t, "the older copy is held", s.heldAs(t, first, "ci-1", "not_posted"))
	s.stopped(t) // so that its keeper hands nothing over meanwhile
	newer := ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: fmt.Sprintf("%d.000900", s.clock.now().Unix())}
	holds := func(session string) bool { return s.cfg.companyGateway.olderSeatLine(s.cfg, newer, session) }
	if holds("ci-2") {
		t.Error("another seat's copy holds the line back")
	}
	s.set(func(c *seatCity) { c.silentOn["ci-1"] = true })
	if !holds("ci-2") {
		t.Error("gc does not say whether that session has ended, and the newer line goes")
	}
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{}; c.sessions["ci-3"] = planner()["ci-1"] })
	s.end("ci-1")
	if !holds("ci-3") {
		t.Error("the debt goes on to the seat's next session, and the newer line goes ahead of it")
	}
	if holds("ci-2") {
		t.Error("the debt of an ended session of another seat holds the line back")
	}
}

// gc puts no line into the session for a while. Every late line has its sign. There is one
// mail, which names the lines that are open then, and none for a line that comes later. When
// the session takes lines again and stops once more, that is told anew.
func TestSeatHeld_OneMailForASessionThatTakesNothing(t *testing.T) {
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("gc types them and nobody reads them %v", typed), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			blocks := func(on bool) {
				s.gc.mu.Lock()
				defer s.gc.mu.Unlock()
				s.gc.refuse, s.gc.unread, s.gc.working = func(int, string, string) string { return "" }, nil, false
				switch {
				case on && typed:
					s.gc.unread, s.gc.working = func(int) bool { return true }, true
				case on:
					s.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
				}
			}
			blocks(true)
			var lines []string
			for i := range 4 {
				lines = append(lines, s.tell(t, fmt.Sprintf("please ask @ops about the oranges, part %d", i)))
				s.clock.pass(20 * time.Second)
			}
			s.pass(20 * time.Minute)
			s.soon(t, "somebody is told", func() bool { return s.told() > 0 })
			s.pass(20 * time.Minute)
			if !typed {
				s.soon(t, "every line has its sign", func() bool {
					return !slices.ContainsFunc(lines, func(ts string) bool { return s.signs(ts) == 0 })
				})
			}
			if n := s.told(); n != 1 {
				t.Fatalf("%d mails for one session that takes nothing", n)
			}
			mail := s.mails.all()[0]
			for _, ts := range lines {
				if !strings.Contains(mail.Body, ts) {
					t.Errorf("the mail does not name the line %s:\n%s", ts, mail.Body)
				}
			}
			if !strings.Contains(mail.Body, "After a day") {
				t.Errorf("the mail does not say how it ends:\n%s", mail.Body)
			}
			if strings.Contains(mail.Body+mail.Subject, "oranges") {
				t.Errorf("the mail has the line's words:\n%s", mail.Body)
			}
			blocks(false)
			s.gc.readQueue(s.clock.now())
			s.soon(t, "all are through", func() bool {
				return !slices.ContainsFunc(lines, func(ts string) bool { return !s.through(t, ts)() })
			})
			s.quiet(t)
			blocks(true)
			s.tell(t, "please ask @ops about the oranges, later")
			s.pass(12 * time.Minute)
			s.soon(t, "the next time is told anew", func() bool { return s.told() == 2 })
		})
	}
}

// Two lines are older than a day when the adapter starts, and nobody was told about them. Both
// have their sign, and one mail names them. A line that somebody was told about has no second
// mail.
func TestSeatHeld_WhatIsOlderThanADayAtAStartIsTold(t *testing.T) {
	for _, before := range []bool{false, true} {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.silent = true
		lines := []string{s.tell(t, orangesLine), s.tell(t, "please ask @ops about the lemons")}
		s.soon(t, "both words are asked", func() bool { return s.asks(t, lines[0], 1)() && s.asks(t, lines[1], 1)() })
		if before {
			s.pass(6 * time.Minute)
			s.soon(t, "somebody is told", func() bool {
				return s.told() == 1 && strings.Count(s.onDisk(t), "seat_warned") == 2
			})
		}
		s.stop()
		s.clock.pass(25 * time.Hour)
		s.set(func(c *seatCity) { c.silent = false })
		s.again(t)
		s.soon(t, "both are set aside", func() bool { return s.through(t, lines[0])() && s.through(t, lines[1])() })
		s.soon(t, "both have their sign, and somebody is told", func() bool { return s.told() > 0 && s.signs(lines[0]) > 0 && s.signs(lines[1]) > 0 })
		s.quiet(t)
		all := s.mails.all()
		if s.told() != 1 || len(s.posts("")) != 0 || s.signs(lines[0]) == 0 || s.signs(lines[1]) == 0 {
			t.Errorf("told before %v: %d mails, posts %v, signs %d and %d", before, s.told(), s.posts(""), s.signs(lines[0]), s.signs(lines[1]))
		}
		if body := all[len(all)-1].Body; !strings.Contains(body, lines[0]) || !strings.Contains(body, lines[1]) {
			t.Errorf("told before %v: the mail does not name both lines:\n%s", before, body)
		}
		s.stop()
	}
}

// The line has its sign from the last run. The seat gets it in this one, and the sign goes.
func TestSeatHeld_ASignOfTheLastRunGoesWithTheLine(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	s.sawLive()
	s.silent = true
	ts := s.tell(t, orangesLine)
	s.pass(6 * time.Minute)
	s.soon(t, "the line has its sign, and the record says so", func() bool { return s.signs(ts) > 0 && strings.Contains(s.onDisk(t), "seat_warned") })
	s.stopped(t)
	mentionOnlyFailures.mu.Lock()
	mentionOnlyFailures.m = map[string]map[string]bool{} // what a restart forgets
	mentionOnlyFailures.mu.Unlock()
	s.set(func(c *seatCity) { c.silent = false })
	s.again(t)
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	added, removed := 0, 0
	reactions.mu.Lock()
	defer reactions.mu.Unlock()
	for _, r := range reactions.calls {
		if r.timestamp == ts && r.name == "warning" {
			added, removed = added+map[bool]int{true: 1}[r.op == "add"], removed+map[bool]int{true: 1}[r.op == "remove"]
		}
	}
	if added != 1 || removed != 1 {
		t.Errorf("the sign was set %d times and taken away %d times", added, removed)
	}
}

// A listener's road asks whether the session has a copy of its own, and the line's record
// cannot be read for a moment. That is no "no".
func TestSeatHeld_AnUnreadRecordDoesNotSayThatThereIsNoCopy(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	ts := s.tell(t, orangesLine)
	s.soon(t, "the seat has its copy", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	files, _ := filepath.Glob(filepath.Join(s.dir, "receipts", "in-*.json"))
	if len(files) != 1 {
		t.Fatalf("the records are %v", files)
	}
	if err := os.Chmod(files[0], 0); err != nil {
		t.Fatal(err)
	}
	said := make(chan [2]bool, 1)
	go func() {
		own, known := s.cfg.companyGateway.ownCopyOf(s.cfg, ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})("planner")
		said <- [2]bool{own, known}
	}()
	select {
	case got := <-said:
		t.Errorf("the record cannot be read, and the road is told own %v, known %v", got[0], got[1])
	case <-time.After(100 * time.Millisecond):
	}
	if err := os.Chmod(files[0], 0o600); err != nil {
		t.Fatal(err)
	}
	s.soon(t, "the road is told of the seat's own copy", func() bool {
		select {
		case got := <-said:
			return got == [2]bool{true, true}
		default:
			return false
		}
	})
}

// A thread cannot be read at a start, so nobody can say whom the line of the last run is for.
// A copy that is owed to an id is finished all the same, and one that bears a name alone stays
// for the next start.
func TestSeatHeld_AnUnreadThreadHoldsOnlyWhatRestsOnAName(t *testing.T) {
	for session, to := range map[string][]string{"ci-ear": {"ci-ear"}, "ear": nil} {
		t.Run(session, func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-ear": {alias: "ear", name: "ear-main", lasting: "ear"}}, nil, nil, noAmbient)
			mails := &noticeSpy{}
			s.h.gw.sendLateNotice, s.h.gw.cfg.slackAppID = mails.send, "A0MAINAPP"
			const ts = "1700000000.009940"
			s.say(t, ts, "look at this")
			s.h.wait()
			if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: session, Handle: "lookout"}); err != nil {
				t.Fatal(err)
			}
			if err := s.h.gw.commitReceipt(s.receipt(t, ts), func(cur *IngressReceipt) {
				cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: session, Reason: mentionOnlyReasonHandle, NotThere: true}}
				cur.MentionOnlyLane = &MentionOnlyLaneIntent{AppID: "A0PERSONA"} // whose copy cannot see a mention of the main app
			}); err != nil {
				t.Fatal(err)
			}
			s.h.gw.replayMentionOnlyPending()
			s.h.wait()
			dispatchInflightWG.Wait()
			r := s.receipt(t, ts)
			if got := s.posts("look at this"); !slices.Equal(got, to) || len(r.MentionOnlyPending) != 1-len(to) || len(r.MentionOnlySetAside) != 0 || len(mails.all()) != 0 {
				t.Errorf("posted to %v, want %v; pending %+v, set aside %+v, %d mails", got, to, r.MentionOnlyPending, r.MentionOnlySetAside, len(mails.all()))
			}
		})
	}
}
