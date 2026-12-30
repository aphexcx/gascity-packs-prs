package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// A notice comes while the line's own event still loads its files. It waits for the event, which
// knows what other roads the line has, and asks Slack nothing. The event's keeper hears it then.
// When the event gives the line to no keeper, the notice does.
func TestSeatHeld_ANoticeWaitsForItsEvent(t *testing.T) {
	for _, begins := range []bool{true, false} {
		s := newSeatLane(t, planners(finch), map[string]string{"ops": "ci-1", "finch": "ci-2"})
		s.sawLive()
		g, ts := s.cfg.companyGateway, fmt.Sprintf("%d.000001", s.clock.now().Unix())
		s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", orangesLine))
		s.lines = 1
		env := inChannel(plainRoomEnvelope(t, "Ev-1", seatRoom, ts, "", orangesLine), "channel")
		g.admitSeats(s.cfg, env)
		done := g.eventAtWork(s.cfg, "T1", slackMessageEvent{Type: "message", Channel: seatRoom, TS: ts})
		const then = "please ask @finch about the lemons"
		s.clock.pass(10 * time.Second)
		s.edit(ts, then)
		s.notice(t, ts, then, nil)
		g.seatMu.Lock()
		waits, has := g.seatNotices[receiptID(ReceiptOrigin{TeamID: "T1", ChannelID: seatRoom, TS: ts})], len(g.seatLines)
		g.seatMu.Unlock()
		if len(waits) != 1 || has != 0 || waits[0].heard[0].inbound.ProviderMessageID != "" {
			t.Fatalf("the event is at work: %d notices wait, %d keepers", len(waits), has)
		}
		if begins {
			s.bring(env)
		}
		done()
		s.soon(t, "nothing of the line is open", s.through(t, ts))
		s.quiet(t)
		if to := s.posts(""); !slices.Equal(to, []string{"ci-2"}) || len(s.posts("lemons")) != 1 || len(g.seatNotices) != 0 {
			t.Errorf("the event begins %v: posted to %v, %d notices are left", begins, to, len(g.seatNotices))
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
	s.set(func(c *seatCity) { c.noRecords = true }) // the session endpoint says "closed", and nobody can say of which seat
	if !holds("ci-2") {
		t.Error("gc's record of the ended session cannot be read, and the newer line goes")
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
				ts := s.tell(t, fmt.Sprintf("please ask @ops about the oranges, part %d", i))
				lines = append(lines, ts)
				s.soonIn(t, "the line is owed to the session", func() bool { held, _, _ := s.owes(t, ts); return len(held) == 1 }, 100*time.Millisecond)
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
	s.soon(t, "the line has its sign, and the record says so", func() bool { return s.signs(ts) > 0 && strings.Contains(s.onDisk(t), "seat_signed") })
	s.stopped(t)
	mentionOnlyFailures.mu.Lock()
	mentionOnlyFailures.m = map[string]map[string]bool{} // what a restart forgets
	mentionOnlyFailures.mu.Unlock()
	s.set(func(c *seatCity) { c.silent = false })
	s.again(t)
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	added, removed := warnings(reactions, ts)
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
// A copy that is owed to an id is finished all the same. One that bears a name alone stays for
// the next start, with its sign and a mail, also when the line addresses another listener.
func TestSeatHeld_AnUnreadThreadHoldsOnlyWhatRestsOnAName(t *testing.T) {
	for _, c := range []struct {
		name, session, text string
		to                  []string
		stays               bool
	}{
		{"an id", "ci-ear", "look at this", []string{"ci-ear"}, false},
		{"a name", "ear", "look at this", nil, true},
		{"a name, beside another listener", "ear", "@other look at this", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-ear": {alias: "ear", name: "ear-main", lasting: "ear"}, "ci-other": {alias: "other", name: "other-main", lasting: "other"}}, nil, nil, noAmbient)
			mails := &noticeSpy{}
			s.h.gw.sendLateNotice, s.h.gw.cfg.slackAppID = mails.send, "A0MAINAPP"
			const ts = "1700000000.009940"
			s.say(t, ts, c.text)
			s.h.wait()
			for _, b := range []mentionOnlyBinding{{SessionID: c.session, Handle: "lookout"}, {SessionID: "other", Handle: "other"}} {
				if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, b); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.h.gw.commitReceipt(s.receipt(t, ts), func(cur *IngressReceipt) {
				cur.MentionOnlyPending = []MentionOnlyPendingTarget{{SessionID: c.session, Reason: mentionOnlyReasonHandle, NotThere: true}}
				cur.MentionOnlyLane = &MentionOnlyLaneIntent{AppID: "A0PERSONA"} // whose copy cannot see a mention of the main app
			}); err != nil {
				t.Fatal(err)
			}
			s.h.gw.cfg.draining = &atomic.Bool{}
			s.h.gw.replayMentionOnlyPending()
			inTime(func() bool {
				return len(s.posts("look at this")) == len(c.to) && (len(mails.all()) > 0) == c.stays
			})
			s.h.gw.cfg.draining.Store(true) // the other listener's copy is still looked for
			s.h.wait()
			dispatchInflightWG.Wait()
			r := s.receipt(t, ts)
			ours := slices.ContainsFunc(r.MentionOnlyPending, func(pt MentionOnlyPendingTarget) bool { return pt.SessionID == c.session })
			if got := s.posts("look at this"); !slices.Equal(got, c.to) || ours != c.stays || len(r.MentionOnlySetAside) != 0 {
				t.Errorf("posted to %v, want %v; pending %+v, set aside %+v", got, c.to, r.MentionOnlyPending, r.MentionOnlySetAside)
			}
			if told := len(mails.all()) > 0 && signedLines(testChannelID, ts) > 0; told != c.stays {
				t.Errorf("%d mails and %d signs; want them: %v", len(mails.all()), signedLines(testChannelID, ts), c.stays)
			}
		})
	}
}

// warnings counts how often the line got its warning sign in Slack, and how often it went.
func warnings(reactions *reactionRecorder, ts string) (added, removed int) {
	reactions.mu.Lock()
	defer reactions.mu.Unlock()
	for _, r := range reactions.calls {
		if r.timestamp == ts && r.name == "warning" && r.op == "add" {
			added++
		} else if r.timestamp == ts && r.name == "warning" {
			removed++
		}
	}
	return added, removed
}

// The copy waits in the queue of a live session. Somebody is told, and the line has no sign: it
// is on its way. The sweep comes by. When the day is over without a turn that read it, the line
// gets its sign.
func TestSeatHeld_ASignIsNotTakenForSet(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.pass(8 * time.Minute)
	s.soon(t, "somebody is told, and the record says so", func() bool { return s.told() == 1 && strings.Contains(s.onDisk(t), `"told"`) })
	if added, _ := warnings(reactions, ts); added != 0 {
		t.Fatalf("the line waits in a live session, and has its sign %d times; the test needs none", added)
	}
	s.cfg.companyGateway.sweepOnce()
	for range 26 {
		s.clock.pass(time.Hour)
		time.Sleep(10 * time.Millisecond)
	}
	s.soon(t, "the copy is set aside", s.through(t, ts))
	s.quiet(t)
	if added, removed := warnings(reactions, ts); added != 1 || removed != 0 {
		t.Errorf("the line was set aside; its sign was set %d times and taken away %d times", added, removed)
	}
}

// A copy of the last run is only looked for, a day at most. That says nothing about the session
// of today: when it stops taking lines hours later, somebody is told.
func TestSeatHeld_ACopyOfBeforeSilencesNoLaterMail(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.gc.typedAway(1)
	first := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, first, "ci-1", "typed"))
	s.stopped(t)
	s.gc.handoff(s.clock.now())
	s.again(t)
	s.pass(8 * time.Minute)
	s.soon(t, "somebody is told about the old copy", func() bool { return s.told() == 1 })
	second := s.tell(t, "please ask @ops about the lemons")
	s.soon(t, "the session takes other lines", s.isDelivered(t, second, "ci-1"))
	s.refuses(refusedHooksRunning)
	s.tell(t, "please ask @ops about the limes")
	s.pass(8 * time.Minute)
	s.soon(t, "somebody is told that the session takes nothing", func() bool { return s.told() == 2 })
	s.pass(20 * time.Minute)
	if n := s.told(); n != 2 {
		t.Errorf("%d mails, want one about the old copy and one about the session", n)
	}
}

// The one mail about a session that takes nothing stands for a line that comes after the next
// start too, and for one after a moment in which gc did not answer. After the day there is no
// mail for each line either.
func TestSeatHeld_TheOneMailLastsOverARestart(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.sawLive()
	s.refuses(refusedHooksRunning)
	lines := []string{s.tell(t, orangesLine), s.tell(t, "please ask @ops about the lemons")}
	s.pass(12 * time.Minute)
	s.soon(t, "somebody is told, and both records say so", func() bool { return s.told() == 1 && strings.Count(s.onDisk(t), sessionLate) == 2 })
	s.set(func(c *seatCity) { c.silentOn["ci-1"] = true })
	s.soon(t, "both lines meet a gc that does not answer", func() bool { return strings.Count(s.onDisk(t), "gc did not say whether session") == 2 })
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.pass(2 * time.Minute)
	lines = append(lines, s.tell(t, "please ask @ops about the limes"))
	s.pass(15 * time.Minute)
	s.soon(t, "the later line counts as told", func() bool { return strings.Count(s.onDisk(t), sessionLate) == 3 })
	s.stopped(t)
	s.again(t)
	s.pass(5 * time.Minute)
	lines = append(lines, s.tell(t, "please ask @ops about the plums"))
	s.pass(15 * time.Minute)
	s.soon(t, "the line after the start counts as told", func() bool { return strings.Count(s.onDisk(t), sessionLate) == 4 })
	if n := s.told(); n != 1 {
		t.Errorf("%d mails about one session that takes nothing: %+v", n, s.mails.all())
	}
	for range 26 {
		s.clock.pass(time.Hour)
		time.Sleep(10 * time.Millisecond)
	}
	s.soon(t, "all are set aside", func() bool {
		return !slices.ContainsFunc(lines, func(ts string) bool { return !s.through(t, ts)() })
	})
	s.quiet(t)
	for _, ts := range lines {
		if s.signs(ts) == 0 {
			t.Errorf("the line %s has no sign", ts)
		}
	}
	if n := s.told(); n != 1 {
		t.Errorf("%d mails at the end of the day, want the one that said how it ends", n)
	}
}

// Somebody was told about a line because gc was silent. Then the line waits for something else,
// of which nobody was told: the session takes nothing, or Slack cannot be read. The line has no
// second mail of its own, and it does not make that cause count as told either: the next line
// that waits for it has the one mail, which names both.
func TestSeatHeld_AMailCountsForItsOwnCauseAlone(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("the session takes nothing %v", refused), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			s.sawLive()
			s.silent = true
			first := s.tell(t, orangesLine)
			s.pass(8 * time.Minute)
			s.soon(t, "somebody is told about gc", func() bool { return s.told() == 1 && strings.Contains(s.onDisk(t), "seat_warned") })
			second := ""
			if refused {
				s.refuses(refusedHooksRunning)
				s.set(func(c *seatCity) { c.silent = false })
				s.soon(t, "the first copy is refused", s.heldAs(t, first, "ci-1", "refused"))
				s.pass(10 * time.Minute) // many steps
				second = s.tell(t, "please ask @ops about the lemons")
			} else {
				second = s.tell(t, "please ask @ops about the lemons")
				s.soon(t, "the second word is asked", s.asks(t, second, 1))
				s.stopped(t)
				s.set(func(c *seatCity) { c.silent = false })
				s.slackWithout().hideAll()
				s.again(t)
			}
			s.pass(20 * time.Minute)
			s.soon(t, "somebody is told about the other cause", func() bool { return s.told() == 2 })
			s.pass(20 * time.Minute)
			mails := slices.DeleteFunc(s.mails.all(), func(n lateNotice) bool { return !n.Wake })
			if len(mails) != 2 || !strings.Contains(mails[1].Body, first) || !strings.Contains(mails[1].Body, second) {
				t.Errorf("%d mails; the last one does not name both lines: %+v", len(mails), mails)
			}
		})
	}
}

// A copy in the queue of a live session was told about without a sign. The adapter is down when
// its day runs out, and the next start sets it aside: the line gets its sign.
func TestSeatHeld_ATimeWithoutTheAdapterLeavesNoLineUnsigned(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	slackStub, reactions := newReactionRecordingSlackStub(t)
	withSlackAPIStub(t, slackStub)
	s.gc.typedAway(1)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.pass(8 * time.Minute)
	s.soon(t, "somebody is told, and the record says so", func() bool { return s.told() == 1 && strings.Contains(s.onDisk(t), `"told"`) })
	s.stop()
	s.clock.pass(25 * time.Hour)
	s.again(t)
	s.soon(t, "the copy is set aside", s.through(t, ts))
	s.soon(t, "the line has its sign", func() bool { added, _ := warnings(reactions, ts); return added == 1 })
	s.quiet(t)
	if s.told() != 1 {
		t.Errorf("%d mails about one line", s.told())
	}
}

// The sender changes the words, and the line still names the seat. gc has the older copy, and
// says late that it put it nowhere; or it typed it, and the conversation ends without reading
// it. The seat gets the words of today, and the older ones go out no more.
func TestSeatHeld_TheSeatGetsTheWordsOfToday(t *testing.T) {
	const then = "please ask @ops about the lemons"
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the older copy was typed %v", typed), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			s.sawLive()
			var late sync.Mutex
			waits := true // gc does not say yet how the first post ended
			held := "posted"
			if typed {
				held = "typed"
				s.gc.typedAway(1)
			} else {
				s.gc.mu.Lock()
				s.gc.silent = func(n int) bool { late.Lock(); defer late.Unlock(); return n == 1 && waits }
				s.gc.failed["req-1"] = refusedHooksRunning
				s.gc.refuse = func(n int, _, _ string) string {
					if n == 1 {
						return refusedHooksRunning
					}
					return ""
				}
				s.gc.mu.Unlock()
			}
			ts := s.tell(t, orangesLine)
			s.soon(t, "the older copy is out", s.heldAs(t, ts, "ci-1", held))
			s.clock.pass(time.Minute)
			s.edit(ts, then)
			s.notice(t, ts, then, nil)
			s.soon(t, "the new words are gc's to place, and it has", func() bool { return strings.Contains(s.onDisk(t), "seat_edited") && s.asks(t, ts, 0)() })
			s.pass(time.Minute)
			if typed {
				s.gc.handoff(s.clock.now())
			}
			late.Lock()
			waits = false
			late.Unlock()
			s.soon(t, "nothing of the line is open", s.through(t, ts))
			s.quiet(t)
			if _, _, done := s.owes(t, ts); !slices.Equal(done, []string{"ci-1 delivered"}) || len(s.posts(oranges)) != 1 || len(s.posts("lemons")) != 1 {
				t.Errorf("the record says %v; the older words were posted %d times and the newer ones %d times", done, len(s.posts(oranges)), len(s.posts("lemons")))
			}
		})
	}
}
