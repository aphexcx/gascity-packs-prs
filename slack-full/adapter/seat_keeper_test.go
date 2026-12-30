package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The edges of a named seat's copy (seat_keeper.go, gp-e4bit).

// gc's stored record cannot be read for a moment, and its session endpoint answers: the
// seat's session is closed. That endpoint does not say the lasting name, so the answer is no
// word that nobody has the seat now.
func TestSeatRow_AnEndWithoutTheStoredRecordEndsNothing(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-1": {lasting: "planner", closed: true}, "ci-3": {alias: "planner", name: "planner", lasting: "planner"}}, map[string]string{"ops": "ci-1"})
	s.noRecords = true
	ts := s.tell(t, orangesLine)
	s.pass(time.Minute)
	if v := s.record(t, ts); len(v.Rows) != 1 || v.Rows[0].Session != "" {
		t.Fatalf("the record has %+v, want the name still asked", v)
	}
	s.set(func(c *seatCity) { c.noRecords = false })
	s.soon(t, "the seat's session has the line", s.isDelivered(t, ts, "ci-3"))
}

// gc answers a post with "pending": it is on it, and says no more. The copy is held, not
// called delivered, and never posted again, also after a restart. The look ends it.
func TestSeatRow_GCsPendingIsHeldAndNeverPostedAgain(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.cfg.deliveryReceiptGate, s.pending = true, true
	s.start(t)
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held as posted", s.heldAs(t, ts, "ci-1", "posted"))
	s.pass(20 * time.Minute)
	s.stop()
	s.again(t)
	s.pass(20 * time.Minute)
	if v, to := s.record(t, ts), s.posts(oranges); len(v.Rows) != 1 || v.Rows[0].Held != "posted" || len(v.Done) != 0 || len(to) != 1 {
		t.Fatalf("posted to %v, and the record has %+v; want one post and the row still held", to, v)
	}
	looks := atomic.Int32{}
	s.gc.mu.Lock()
	s.gc.onLook = func() { looks.Add(1) }
	s.gc.mu.Unlock()
	s.gc.handoff(s.clock.now()) // the text is gc's to hand on, to the next conversation too
	s.pass(6 * time.Minute)
	seen := looks.Load()
	s.soon(t, "the adapter looks into the next conversation", func() bool { return looks.Load() >= seen+3 })
	if to := s.posts(oranges); len(to) != 1 {
		t.Fatalf("in the next conversation it was posted again: %v", to)
	}
	s.gc.mu.Lock()
	s.gc.entries["ci-1"] = append(s.gc.entries["ci-1"], pasteEntry{s.clock.now(), s.posted[0][1]})
	s.gc.mu.Unlock()
	s.soon(t, "the look ends the row", s.isDelivered(t, ts, "ci-1"))
}

// The next start reads the line again from Slack. Its sender deleted it meanwhile: a person
// took it back, and nobody is told that it did not arrive.
func TestSeatRow_ALineDeletedInSlackIsSetAside(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.hist.mu.Lock()
	s.hist.byChan[seatRoom] = nil
	s.hist.mu.Unlock()
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.again(t)
	s.soon(t, "the row is set aside", func() bool { return len(s.record(t, ts).done("set_aside")) == 1 })
	if row := s.record(t, ts).Done[0]; row.Why != "by_a_person" || len(s.posts(oranges)) != 0 || s.told() != 0 {
		t.Errorf("set aside %+v, posts %v, %d mails", row, s.posts(oranges), s.told())
	}
}

// The adapter has no worker free and drops the event after Slack has its answer. The names
// were on record before that, and the sweep takes them up.
func TestSeatRow_AnEventThatWasShedIsTakenUp(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	ts := fmt.Sprintf("%d.000077", s.clock.now().Unix())
	s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", orangesLine))
	s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: "channel"}
	s.cfg.companyGateway.admitSeats(s.cfg, inChannel(plainRoomEnvelope(t, "Ev-shed", seatRoom, ts, "", orangesLine), "channel"))
	if v := s.record(t, ts); len(v.Rows) != 1 {
		t.Fatalf("the record has %+v, want the name asked", v)
	}
	s.pass(2 * time.Minute)
	s.cfg.companyGateway.sweepOnce()
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
}

// answerSpy looks at the records at the moment of the adapter's answer.
type answerSpy struct {
	*httptest.ResponseRecorder
	onAnswer func()
}

func (a answerSpy) WriteHeader(code int) {
	a.onAnswer()
	a.ResponseRecorder.WriteHeader(code)
}

// The names of a line are on record before Slack has its answer, and the record has none of
// the line's words.
func TestSeatRow_OnRecordBeforeSlackHasItsAnswer(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.cfg.dispatchSem = make(chan struct{}, 2)
	s.start(t)
	ts := fmt.Sprintf("%d.000078", s.clock.now().Unix())
	body, err := json.Marshal(inChannel(plainRoomEnvelope(t, "Ev-answer", seatRoom, ts, "", orangesLine), "channel"))
	if err != nil {
		t.Fatal(err)
	}
	var atAnswer *recordView
	spy := answerSpy{ResponseRecorder: httptest.NewRecorder(), onAnswer: func() { v := s.record(t, ts); atAnswer = &v }}
	handleSlackEvents(s.cfg, s.cfg.handleAliases, nil, nil, nil, nil)(spy, httptest.NewRequest(http.MethodPost, "/slack/events", strings.NewReader(string(body))).WithContext(withTrustedTransport(context.Background(), transportSocketMode)))
	if atAnswer == nil || len(atAnswer.Rows) != 1 || atAnswer.Rows[0].Session != "" || len(atAnswer.Asked) != 1 || atAnswer.Asked[0].At != 2 {
		t.Fatalf("when Slack had its answer the record said %+v", atAnswer)
	}
	if raw := s.onDisk(t); strings.Contains(raw, "oranges") {
		t.Errorf("the records hold the line's words:\n%s", raw)
	}
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	if raw := s.onDisk(t); strings.Contains(raw, "oranges") {
		t.Errorf("the finished records hold the line's words:\n%s", raw)
	}
}

// A person ends a copy by a command. It is not posted any more, and the record says who
// ended it.
func TestSeatRow_ACommandSetsACopyAside(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1", "front": "ci-9"})
	s.roomsUnread, s.silentOn["ci-9"] = true, true
	ts := s.tell(t, "please ask @ops and @front about the oranges")
	s.soon(t, "one copy is held and one name asked", func() bool {
		v := s.record(t, ts)
		return len(v.Rows) == 2 && v.Rows[0].Session+v.Rows[1].Session == "ci-1"
	})
	end := func(body string) (int, string) {
		w := httptest.NewRecorder()
		s.cfg.companyGateway.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	id := s.record(t, ts).ID
	for _, bad := range []string{`{}`, `{"receipt":"in-nobody-1-2-3"}`, fmt.Sprintf(`{"receipt":%q,"question":"4:ci-9"}`, id), fmt.Sprintf(`{"receipt":%q,"question":"w9"}`, id), fmt.Sprintf(`{"receipt":%q}`, id), fmt.Sprintf(`{"receipt":%q,"session":"ci-7"}`, id)} {
		if code, _ := end(bad); code < 400 {
			t.Errorf("%s: HTTP %d, want a refusal", bad, code)
		}
	}
	for _, good := range []string{fmt.Sprintf(`{"receipt":%q,"session":"ci-1"}`, id), fmt.Sprintf(`{"receipt":%q,"question":"w4"}`, id)} {
		if code, body := end(good); code != http.StatusOK {
			t.Errorf("%s: HTTP %d %s", good, code, body)
		}
	}
	s.set(func(c *seatCity) { c.roomsUnread, c.silentOn = false, map[string]bool{} })
	s.quiet(t)
	if rows := s.record(t, ts).ends(t); !slices.Equal(rows, []string{"ci-1 by_a_person", "word by_a_person"}) || len(s.posts(oranges)) != 0 || s.told() != 0 {
		t.Errorf("the record says %q, posts %v, %d mails", rows, s.posts(oranges), s.told())
	}
}

// The seat has the line by its own copy, and afterwards the directory room's road is to post
// to the same session: its row in the directory was changed. It looks at the line's rows
// first.
func TestSeatRow_TheRoomsRoadLooksAtTheRowsFirst(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
	const ts = "1700000000.009700"
	s.say(t, ts, "please ask Quill")
	s.h.wait()
	wantPosts(t, "the seat's own copy", s.counts(), "ci-planner")
	r := s.receipt(t, ts)
	if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
		cur.Status, cur.Reason = ingressStatusReceived, ""
		cur.Targets = map[string]TargetDelivery{}
		for _, session := range []string{"planner", "riley-main"} {
			key, idem := companyTargetIdentity(cur.ID, "", session)
			cur.Targets[key] = TargetDelivery{Session: session, Agent: "riley", Kind: wakeKindTargeted, Status: companyTargetPending, IdempotencyKey: idem}
		}
	}); err != nil {
		t.Fatal(err)
	}
	s.h.gw.triggerDelivery(r.Origin)
	s.h.wait()
	wantPosts(t, "and the room's road after it", s.counts(), "ci-planner", "riley-main")
	for _, td := range s.receipt(t, ts).Targets {
		if td.Status != companyTargetDelivered {
			t.Errorf("target %s is %s", td.Session, td.Status)
		}
	}
}

// Two targets of a line have sessions of one name in two cities. A command that names one of
// them says which, and what somebody was told about one is not taken for the other.
func TestCompanyTargets_ACommandSaysWhichOfTwoCities(t *testing.T) {
	s := newSeatRoomRun(t, nil, nil, nil, nil)
	const ts = "1700000000.009710"
	s.say(t, ts, "look at this")
	s.h.wait()
	fail := func() *IngressReceipt {
		r := s.receipt(t, ts)
		if err := s.h.gw.commitReceipt(r, func(cur *IngressReceipt) {
			cur.Status, cur.Targets = ingressStatusFailed, map[string]TargetDelivery{}
			for _, city := range []string{"", "second-city"} {
				key, idem := companyTargetIdentity(cur.ID, city, "desk")
				cur.Targets[key] = TargetDelivery{Session: "desk", City: city, Kind: wakeKindAmbient, Status: companyTargetFailed, IdempotencyKey: idem}
			}
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for target, want := range map[string][]string{"desk": nil, "second-city/desk": {"second-city"}, "test-city/desk": {""}} {
		r := fail()
		out, err := s.h.gw.applyRedrive(r, companyRedriveRequest{Receipt: r.ID, Targets: []string{target}})
		var reset []string
		for _, td := range r.Targets {
			if td.Status == companyTargetPending {
				reset = append(reset, td.City)
			}
		}
		if !slices.Equal(reset, want) || (len(want) == 0) != (len(out.ambiguous) > 0) || err != nil {
			t.Errorf("--target %s reset the targets of %q (%+v, %v), want %q", target, reset, out, err, want)
		}
	}
	r := fail()
	names := map[string]bool{}
	for _, td := range r.Targets {
		names[r.targetName(td)] = true
	}
	if !names["desk"] || !names["second-city/desk"] {
		t.Errorf("what is told goes by %v, want a name for each city", names)
	}
}

// The room's choice among its listeners stays open, as it does in a room where the main app
// brings no copy. That holds back only a seat that is one of them, for ten minutes at most.
func TestSeatRow_ListenersThatNobodyChoseHoldOnlyThemselves(t *testing.T) {
	for _, listens := range []bool{false, true} {
		t.Run(fmt.Sprintf("the seat listens %v", listens), func(t *testing.T) {
			s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}, "ci-ear": {alias: "ear", name: "ear-main"}},
				map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
			var ahead atomic.Int64
			mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
			t.Cleanup(func() { mentionOnlyNow = time.Now })
			who := map[bool]string{false: "ear", true: "planner"}[listens]
			if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: who}); err != nil {
				t.Fatal(err)
			}
			// An event of a seat's own app cannot say whether the main app is mentioned.
			s.h.gw.cfg.slackAppID = "A0MAINAPP"
			const ts = "1700000000.009720"
			s.say(t, ts, "please ask Quill")
			if r := s.receipt(t, ts); r.MentionOnlyLane == nil {
				t.Fatal("the room's choice is not open")
			}
			for wait := time.Now().Add(10 * time.Second); !listens && s.counts()["ci-planner"] == 0 && time.Now().Before(wait); {
				time.Sleep(10 * time.Millisecond)
			}
			if time.Sleep(200 * time.Millisecond); (s.counts()["ci-planner"] == 0) != listens {
				t.Errorf("%d copies at once", s.counts()["ci-planner"])
			}
			ahead.Store(int64(companyLateLineAge + time.Minute))
			s.h.wait()
			wantPosts(t, "please ask Quill", s.counts(), "ci-planner")
		})
	}
}

// A listener's copy that gc refuses is late, and that road mails about it. The seat of the
// same session adds no second mail and no second copy, though the registration spells the
// session by its alias.
func TestSeatRow_AListenersLateCopyIsOneMail(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
		t.Fatal(err)
	}
	s.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
	ts := s.tell(t, "<@"+testBotUserID+"> "+orangesLine)
	s.pass(12 * time.Minute)
	if n := s.told(); n != 1 {
		t.Errorf("%d mails about one line for one session", n)
	}
	s.gc.mu.Lock()
	s.gc.refuse = func(int, string, string) string { return "" }
	s.gc.mu.Unlock()
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	if n := s.given("ci-1", oranges); n != 1 {
		t.Errorf("the session was given the line %d times", n)
	}
}

// A display name means a member of a directory room. The room's own road wakes it, and gc
// says that it typed the text. The seat's row waits until the session's transcript shows the
// line in the form that this road gives it, and nothing is posted a second time.
func TestSeatRow_TheLookKnowsTheRoomsOwnForm(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-riley": {alias: "riley", name: "riley-main", lasting: "riley"}}, map[string]string{"ci-riley": "Quill"}, nil, noAmbient)
	clock, mails := newHandClock(t, time.Now()), &noticeSpy{}
	gc := &pasteGC{failed: map[string]string{}, entries: map[string][]pasteEntry{}, now: clock.now, start: clock.now(), refuse: func(int, string, string) string { return "" }}
	s.base, s.paste = http.HandlerFunc(gc.serve), gc
	s.h.looks, s.h.gw.assumeRead, s.h.gw.now, s.h.gw.sendLateNotice = true, false, clock.now, mails.send
	s.h.gw.cfg.cityPath, s.h.gw.cfg.draining = t.TempDir(), &atomic.Bool{}
	t.Cleanup(func() { s.h.gw.cfg.draining.Store(true) })
	gc.typedAway(1)
	ts := slackTSFromTime(clock.now())
	s.say(t, ts, "please ask Quill about the oranges")
	pass := func(d time.Duration) {
		for ; d > 0; d -= 15 * time.Second {
			clock.pass(15 * time.Second)
			s.h.gw.sweepOnce()
			time.Sleep(10 * time.Millisecond)
		}
	}
	pass(3 * time.Minute)
	if r, to := s.receipt(t, ts), s.posts(oranges); len(r.SeatRows) != 1 || r.SeatRows[0].Session != "ci-riley" || len(r.SeatRowsDone) != 0 || !slices.Equal(to, []string{"riley-main"}) {
		t.Fatalf("gc typed the room's copy and nobody read it: rows %+v, ended %+v, posts %v; want the row held and one post by the room's road", r.SeatRows, r.SeatRowsDone, to)
	}
	gc.readQueue(clock.now())
	for deadline := time.Now().Add(20 * time.Second); s.receipt(t, ts).owesSeats() && time.Now().Before(deadline); {
		pass(15 * time.Second)
	}
	wakes, rows := s.ends(t, ts)
	if !slices.Equal(wakes, []string{"riley targeted"}) || !slices.Equal(rows, []string{"ci-riley delivered"}) || len(s.posts(oranges)) != 1 {
		t.Errorf("the room woke %v, the record says %q, posts %v", wakes, rows, s.posts(oranges))
	}
	if n := len(mails.all()); n != 0 {
		t.Errorf("%d mails about a line that arrived", n)
	}
}

// The record of a line outside the company rooms holds the seats' copies and nothing for the
// company road, which could never finish it. company-redrive refuses it and says where to look.
func TestSeatRow_TheCompanyRoadsRedriveRefusesTheRecord(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	ts := s.tell(t, orangesLine)
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	w := httptest.NewRecorder()
	s.cfg.companyGateway.handleCompanyRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/company/redrive", strings.NewReader(fmt.Sprintf(`{"receipt":%q}`, s.record(t, ts).ID))))
	s.quiet(t)
	r, err := s.cfg.companyGateway.store().GetByID(s.record(t, ts).ID)
	if err != nil || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "seat-copies") || r.Status != ingressStatusNoDelivery {
		t.Errorf("HTTP %d %s, and the record is %q (%v)", w.Code, w.Body, r.Status, err)
	}
}

// The seat reads the room, gc takes the room's own copy, and it lands nowhere. gc's word about
// that copy ends no debt: the row is held as a line that gc typed, somebody is told, and the
// seat's own copy goes out when the conversation it was typed into is over without it.
func TestSeatRow_ARoomsCopyThatNeverLandedEndsNothing(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.rooms[seatRoom], s.deaf = "planner", true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the row is held as typed", s.heldAs(t, ts, "ci-1", "typed"))
	s.pass(15 * time.Minute)
	if v := s.record(t, ts); len(v.Rows) != 1 || len(v.Done) != 0 || len(s.posts(oranges)) != 0 || s.told() != 1 {
		t.Fatalf("after 15 minutes the record has %+v, posts %v, %d mails; want the row held, no second copy and one mail", v, s.posts(oranges), s.told())
	}
	s.gc.handoff(s.clock.now())
	s.soon(t, "the next conversation has the line", s.isDelivered(t, ts, "ci-1"))
	if n, to := s.given("ci-1", oranges), s.posts(oranges); n != 1 || !slices.Equal(to, []string{"ci-1"}) {
		t.Errorf("the session was given the line %d times, posts to %v; want its own copy, once", n, to)
	}
}

// gc opens a seat's closed session again under the id that it had. The debt stays with it. So
// it does when another session had the seat in between.
func TestSeatRow_ASessionThatGCOpensAgainHasItsDebt(t *testing.T) {
	for _, between := range []bool{false, true} {
		t.Run(fmt.Sprintf("another one in between %v", between), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			s.roomsUnread, s.reopens = true, "ci-1"
			ts := s.tell(t, orangesLine)
			s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
			if between {
				s.set(func(c *seatCity) {
					c.sessions["ci-1"] = citySession{lasting: "planner", closed: true}
					c.sessions["ci-2"] = planner()["ci-1"]
				})
				s.soon(t, "the other session has the debt", s.heldAs(t, ts, "ci-2", "not_posted"))
				s.end("ci-2")
			} else {
				s.end("ci-1")
			}
			s.soon(t, "gc opens the first session again", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.sessions["ci-1"].closed })
			s.set(func(c *seatCity) { c.roomsUnread = false })
			s.soon(t, "it has the line", func() bool { return s.given("ci-1", oranges) == 1 && len(s.record(t, ts).Rows) == 0 })
			if got := s.posts(oranges); !slices.Equal(got, []string{"ci-1"}) {
				t.Errorf("posted to %v, want ci-1 once", got)
			}
			if over := s.record(t, ts).done("set_aside"); (len(over) != 0) != between {
				t.Errorf("handed over: %+v", over)
			}
		})
	}
}

// The same after a try that gc refused: the first session's place in the lane is free again.
func TestSeatRow_ASessionThatGCOpensAgainAfterATryHasItsDebt(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.reopens, s.gc.refuse = "ci-1", func(int, string, string) string { return refusedHooksRunning }
	ts := s.tell(t, orangesLine)
	s.soon(t, "gc refused the copy", s.heldAs(t, ts, "ci-1", "refused"))
	s.set(func(c *seatCity) {
		c.sessions["ci-1"], c.sessions["ci-2"] = citySession{lasting: "planner", closed: true}, planner()["ci-1"]
	})
	s.soon(t, "the other session's copy is refused too", s.heldAs(t, ts, "ci-2", "refused"))
	s.end("ci-2")
	s.soon(t, "the first one has the debt again", func() bool { v := s.record(t, ts); return len(v.Rows) == 1 && v.Rows[0].Session == "ci-1" })
	s.gc.mu.Lock()
	s.gc.refuse = func(int, string, string) string { return "" }
	s.gc.mu.Unlock()
	s.soon(t, "it has the line", func() bool { return s.given("ci-1", oranges) == 1 && len(s.record(t, ts).Rows) == 0 })
}

// A line has the seat's name twice. The first is settled and the seat has the line while gc is
// still silent about the second. When that is settled too, the line holds no newer one back.
func TestSeatRow_ANameTwiceLeavesNoPlaceBehind(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	first, held := make(chan struct{}), atomic.Int32{}
	s.onAsk = func(name string) {
		if held.Add(1) == 2 {
			<-first
			s.set(func(c *seatCity) { c.silentOn[name] = true })
		}
	}
	ts := s.tell(t, "please ask @ops about the oranges, thanks @ops")
	s.soon(t, "the seat has the line", func() bool { return s.given("ci-1", oranges) == 1 && len(s.record(t, ts).done("delivered")) == 1 })
	close(first)
	s.soon(t, "gc was silent about the second name", func() bool { return len(s.record(t, ts).Rows) == 1 && s.record(t, ts).Rows[0].Detail != "" })
	s.soon(t, "the line has its sign", func() bool { return s.signs(ts) == 1 })
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.quiet(t)
	if v := s.record(t, ts); len(v.Rows) != 0 || len(s.posts(oranges)) != 1 {
		t.Fatalf("the record has %+v, posts %v", v, s.posts(oranges))
	}
	later := ReceiptOrigin{TeamID: "T1", ChannelID: "C_LATER", TS: "9999999999.000001"}
	if g := s.cfg.companyGateway; g.olderSeatLine(s.cfg, later, "ci-1") || len(g.olderOwing(later)) != 0 {
		t.Error("the finished line still stands before every newer one")
	}
	if n := s.signs(ts); n != 0 {
		t.Errorf("%d signs stay on a line that arrived", n)
	}
}

// Another road posted the line and nobody knows how that ended: the handle's copy with an
// answer that says nothing, and a listener's that was given up so. The seat's own copy is not
// posted before a look.
func TestSeatRow_ARoadWithoutAKnownEndIsLookedAtFirst(t *testing.T) {
	t.Run("the handle's copy", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		s.gc.gateway = func(n int) bool { return n == 1 } // it lands, and gc's answer is lost
		ts := s.tell(t, "@ops: what is new about the oranges")
		s.soon(t, "the row ends", s.isDelivered(t, ts, "ci-1"))
		if n := s.given("ci-1", oranges); n != 1 {
			t.Errorf("the session was given the line %d times", n)
		}
	})
	t.Run("a listener's copy", func(t *testing.T) {
		s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
		if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
			t.Fatal(err)
		}
		s.gc.mu.Lock()
		s.gc.silent, s.gc.transcript = func(int) bool { return true }, "unreadable"
		s.gc.mu.Unlock()
		ts := s.tell(t, "<@"+testBotUserID+"> "+orangesLine)
		s.pass(25 * time.Minute)
		if to := s.posts(oranges); len(to) != 1 {
			t.Errorf("nobody could look, and the line was posted to %v", to)
		}
		if s.told() != 1 {
			t.Errorf("%d mails about one line for one session", s.told())
		}
		s.gc.mu.Lock()
		s.gc.transcript = ""
		s.gc.mu.Unlock()
		s.soon(t, "the look finds the line", s.isDelivered(t, ts, "ci-1"))
		if n := s.given("ci-1", oranges); n != 1 {
			t.Errorf("the session was given the line %d times", n)
		}
	})
}

// An event was shed before the room's own copy went out, and the seat reads the room. Nobody
// posted anything, and the row does not say that gc typed it.
func TestSeatRow_AShedEventBroughtNoRoomsCopy(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.rooms[seatRoom] = "planner"
	ts := fmt.Sprintf("%d.000079", s.clock.now().Unix())
	s.hist.byChan[seatRoom] = append(s.hist.byChan[seatRoom], histMsg(ts, "U_PERSON", orangesLine))
	s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: "channel"}
	s.cfg.companyGateway.admitSeats(s.cfg, inChannel(plainRoomEnvelope(t, "Ev-shed-2", seatRoom, ts, "", orangesLine), "channel"))
	s.pass(2 * time.Minute)
	s.cfg.companyGateway.sweepOnce()
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	if got := s.posts(oranges); !slices.Equal(got, []string{"ci-1"}) {
		t.Errorf("posted to %v, want ci-1 once", got)
	}
}

// The gateway takes a copy of the adapter's settings when it is made. Whatever a keeper of the
// next start needs has to be there by then: a field that is set later is empty in the copy.
func TestMain_TheGatewaysCopyHasWhatAKeeperNeeds(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	_, main, _ := strings.Cut(string(raw), "\nfunc main() {")
	before, after, found := strings.Cut(main, "companyGW := newCompanyGateway(cfg,")
	if !found {
		t.Fatal("main makes its gateway in another way")
	}
	// The rooms' buffer comes later, and before the start takes up what the last run left.
	made, told, read := strings.Index(main, "\tcfg.coalescer = "), strings.Index(main, "\tcompanyGW.roomBuffer = cfg.coalescer\n"), strings.Index(main, "\tcompanyGW.startRecovery(")
	if made < 0 || told < made || read < told {
		t.Errorf("the gateway is not told of the rooms' buffer before the start: %d, %d, %d", made, told, read)
	}
	for _, field := range []string{"channelClaims", "deliveredIDs", "draining", "handleAliases", "identities", "inboundLiveness", "mentionOnly", "mentionOnlyDeliveries", "mentionOnlyOrder", "sessionIdentities", "userNames"} {
		if set := "\tcfg." + field + " = "; !strings.Contains(before, set) || strings.Contains(after, set) {
			t.Errorf("cfg.%s is not set before the gateway takes its copy", field)
		}
	}
}

// The event of a line is still at work when the sweep comes by: a file of it takes long to
// load, or gc is slow. The event has its own keeper later, and the sweep takes nothing up.
func TestSeatRow_TheSweepLeavesALineWhoseEventIsAtWork(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.cfg.inboundLiveness.channels[seatRoom] = &livenessChannel{Kind: "channel"}
	reached, goOn, once := make(chan struct{}), make(chan struct{}), sync.Once{}
	s.onRooms = func() { once.Do(func() { close(reached); <-goOn }) }
	done := make(chan string)
	go func() { done <- s.tell(t, "@ops: what is new about the oranges") }()
	<-reached
	s.pass(3 * time.Minute)
	s.cfg.companyGateway.sweepOnce()
	s.pass(20 * time.Minute)
	if to := s.posts(oranges); len(to) != 0 {
		t.Errorf("the sweep posted to %v while the event was at work", to)
	}
	close(goOn)
	ts := <-done
	s.soon(t, "the row ends", s.isDelivered(t, ts, "ci-1"))
	if n := s.given("ci-1", oranges); n != 1 {
		t.Errorf("the session was given the line %d times", n)
	}
}

// Somebody is told that gc is silent about a name. When the copy is late after that too, it is
// the same line, and there is no second mail.
func TestSeatRow_ALateNameAndItsLateCopyAreOneMail(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.silentOn["ci-1"] = true
	s.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
	ts := s.tell(t, orangesLine)
	s.soon(t, "somebody is told", func() bool { return s.told() == 1 })
	s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
	s.soon(t, "the copy is refused", s.heldAs(t, ts, "ci-1", "refused"))
	s.pass(12 * time.Minute)
	if n := s.told(); n != 1 {
		t.Errorf("%d mails about one line for one session", n)
	}
}

// Two records have the name, and gc is silent for six minutes: the line has its sign. The
// record that is not meant takes its sign along.
func TestSeatRow_TheSignGoesWithTheRecordThatIsNotMeant(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-0": {alias: "rig/worker-b", name: "worker-b-ci-0"}, "ci-1": planner()["ci-1"]}, nil)
	ids, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ci-0", "ci-1"} {
		if err := ids.Set(id, identityRecord{Username: "Quill"}); err != nil {
			t.Fatal(err)
		}
	}
	s.cfg.identities, s.silent = ids, true
	s.start(t)
	ts := s.tell(t, "please ask Quill about the oranges")
	s.soon(t, "the line has its sign", func() bool { return s.signs(ts) == 1 })
	s.set(func(c *seatCity) { c.silent = false })
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
	s.quiet(t)
	if n := s.signs(ts); n != 0 {
		t.Errorf("%d signs stay on a line that arrived", n)
	}
}

// gc starts no session for a seat that it has on record. Every line that names the seat says
// so, not the first one alone: the city can configure the seat again.
func TestSeatRow_EveryLineForASeatWithoutASessionIsTold(t *testing.T) {
	s := newSeatLane(t, map[string]citySession{"ci-old": {lasting: "planner", closed: true}}, nil)
	ids, err := newIdentityRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.Set("ci-old", identityRecord{Username: "Quill"}); err != nil {
		t.Fatal(err)
	}
	s.cfg.identities, s.refusesStarts = ids, true
	s.start(t)
	for n := 1; n <= 2; n++ {
		if _, rows := s.copies(t, "please ask Quill about the oranges"); !slices.Equal(rows, []string{"word ended"}) || s.told() != n {
			t.Errorf("line %d: the record says %q, %d mails", n, rows, s.told())
		}
	}
}

// A person ends the copy while its keeper is asking gc about the session. It is not posted
// after that, and nobody is told.
func TestSeatRow_ACommandStopsACopyThatIsAboutToGoOut(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	id, once := s.record(t, ts).ID, sync.Once{}
	s.set(func(c *seatCity) {
		c.roomsUnread = false
		c.onAsk = func(string) {
			once.Do(func() {
				w := httptest.NewRecorder()
				s.cfg.companyGateway.handleSeatCopyEnd(w, httptest.NewRequest(http.MethodPost, "/internal/company/seat-copy", strings.NewReader(fmt.Sprintf(`{"receipt":%q,"session":"ci-1"}`, id))))
			})
		}
	})
	s.quiet(t)
	if rows := s.record(t, ts).ends(t); !slices.Equal(rows, []string{"ci-1 by_a_person"}) || len(s.posts(oranges)) != 0 || s.told() != 0 {
		t.Errorf("the record says %q, posts %v, %d mails", rows, s.posts(oranges), s.told())
	}
}

// gc is slow to say whose the name of a line is, and the next line for the same seat comes.
// The first one has its place since it came in, and goes first.
func TestSeatRow_ANewerLineDoesNotOvertakeTheQuestion(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	goOn, once := make(chan struct{}), sync.Once{}
	s.onAsk = func(string) {
		slow := false
		once.Do(func() { slow = true })
		if slow {
			<-goOn
		}
	}
	first := s.tell(t, "please ask @ops about the oranges first")
	s.clock.pass(2 * time.Second)
	second := s.tell(t, "please ask @ops about the lemons second")
	s.soon(t, "the second line waits", s.heldAs(t, second, "ci-1", "not_posted"))
	s.pass(30 * time.Second)
	if to := s.posts(""); len(to) != 0 {
		t.Errorf("%d copies went out before the first line", len(to))
	}
	close(goOn)
	s.quiet(t)
	s.record(t, first).ends(t)
	if len(s.posted) != 2 || !strings.Contains(s.posted[0][1], "first") || !strings.Contains(s.posted[1][1], "second") {
		t.Errorf("the seat read:\n%q", s.posted)
	}
}

// The adapter was down for more than a day. The line is out of date: it is set aside at the
// start with its reason, goes to nobody, and nobody is told.
func TestSeatRow_ALineOlderThanADayAtAStartIsSetAside(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.clock.pass(25 * time.Hour)
	s.set(func(c *seatCity) { c.roomsUnread = false })
	s.again(t)
	s.soon(t, "the row is set aside", func() bool { return len(s.record(t, ts).done("set_aside")) == 1 })
	s.soon(t, "somebody is told", func() bool { return s.told() > 0 })
	s.quiet(t)
	if rows := s.record(t, ts).ends(t); !slices.Equal(rows, []string{"ci-1 a_day"}) || len(s.posts(oranges)) != 0 || s.told() != 1 || s.signs(ts) == 0 {
		t.Errorf("the record says %q, posts %v, %d mails", rows, s.posts(oranges), s.told())
	}
}

// The directory room cannot choose whom it wakes, and so the seat's copy does not know whether
// the room brings the line. After ten minutes somebody is told.
func TestSeatRow_ARoomThatDoesNotChooseIsTold(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
	mails, busy := &noticeSpy{}, s.h.gw.cfg.dispatchSem
	var ahead atomic.Int64
	mentionOnlyNow = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	t.Cleanup(func() { mentionOnlyNow = time.Now })
	s.h.gw.sendLateNotice = mails.send
	for range cap(busy) {
		busy <- struct{}{}
	}
	const ts = "1700000000.009730"
	s.say(t, ts, "please ask Quill")
	ahead.Store(int64(companyUnreadAge + time.Minute))
	time.Sleep(200 * time.Millisecond)
	if n := len(mails.all()); n != 0 {
		t.Errorf("%d mails after six minutes", n)
	}
	ahead.Store(int64(companyLateLineAge + time.Minute))
	for deadline := time.Now().Add(5 * time.Second); len(mails.all()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(mails.all()); n == 0 {
		t.Error("nobody was told")
	}
	for range cap(busy) {
		<-busy
	}
	s.h.gw.sweepOnce()
	s.h.wait()
	wantPosts(t, "please ask Quill", s.counts(), "ci-planner")
}

// The seat's copy shows people's names, and Slack is asked for those that nobody knows yet.
// Slack has the answer to its event before that.
func TestSeatRow_SlacksAnswerDoesNotWaitForAName(t *testing.T) {
	s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
	goOn := make(chan struct{})
	withSlackStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/users.info") {
			<-goOn
		}
		_, _ = w.Write([]byte(`{"ok":false,"error":"user_not_found"}`))
	})
	s.h.gw.cfg.userNames, s.h.gw.cfg.slackBotToken = newUserNameCache(), "xoxb-example"
	answered := make(chan struct{})
	go func() { defer close(answered); s.say(t, "1700000000.009740", "please ask Quill about <@U0STRANGER>") }()
	select {
	case <-answered:
	case <-time.After(3 * time.Second):
		t.Error("the answer waits for users.info")
	}
	close(goOn)
	<-answered
	s.h.wait()
	wantPosts(t, "please ask Quill", s.counts(), "ci-planner")
}

// Slack brings a line twice, as a message and as an app_mention, and only the second chooses
// the room's listener, which is the seat. It comes when the seat's own copy is out already, or
// while the keeper still finds out who else brings the line. The seat has the line once.
func TestSeatRow_AListenerThatIsChosenLaterAddsNoCopy(t *testing.T) {
	again := func(env slackEventEnvelope) slackEventEnvelope {
		env.EventID += "-again"
		env.Event = []byte(strings.Replace(string(env.Event), `"type":"message"`, `"type":"app_mention"`, 1))
		return env
	}
	for _, out := range []bool{true, false} {
		t.Run(fmt.Sprintf("the seat's copy is out %v", out), func(t *testing.T) {
			s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
			if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
				t.Fatal(err)
			}
			reached, goOn, once := make(chan struct{}), make(chan struct{}), sync.Once{}
			if !out {
				s.onRooms = func() { once.Do(func() { close(reached); <-goOn }) }
			}
			ts := fmt.Sprintf("%d.000081", s.clock.now().Unix())
			env := inChannel(plainRoomEnvelope(t, "Ev-both", seatRoom, ts, "", orangesLine), "channel")
			s.bring(env)
			if out {
				s.soon(t, "the seat has its copy", s.isDelivered(t, ts, "ci-1"))
				s.set(func(c *seatCity) { c.silentOn["planner"] = true }) // no answer is no "no"
				s.bring(again(env))
				s.pass(time.Minute)
				if to := s.posts(oranges); len(to) != 1 {
					t.Errorf("while gc does not say whose the listener's name is, the line was posted to %v", to)
				}
				s.set(func(c *seatCity) { c.silentOn = map[string]bool{} })
			} else {
				<-reached
				s.bring(again(env))
				s.soon(t, "the listener's copy is out", func() bool { return len(s.posts(oranges)) == 1 })
				close(goOn)
			}
			s.quiet(t)
			if n, rows := s.given("ci-1", oranges), s.record(t, ts).ends(t); n != 1 || !slices.Equal(rows, []string{"ci-1 delivered"}) {
				t.Errorf("the session was given the line %d times by %v, the record says %q", n, s.posts(oranges), rows)
			}
		})
	}
	t.Run("a directory room", func(t *testing.T) {
		s := newSeatRoomRun(t, map[string]citySession{"ci-planner": {alias: "planner", name: "planner-desk", lasting: "planner"}}, map[string]string{"ci-planner": "Quill"}, nil, noAmbient)
		if err := s.h.gw.cfg.mentionOnly.Set(testChannelID, mentionOnlyBinding{SessionID: "planner"}); err != nil {
			t.Fatal(err)
		}
		const ts = "1700000000.009750"
		s.say(t, ts, "please ask Quill")
		s.h.wait()
		wantPosts(t, "the message", s.counts(), "ci-planner")
		admitCompanyRoomAppMention(t, s.h, humanMessage(ts, "please ask Quill"))
		s.h.wait()
		wantPosts(t, "and the app_mention", s.counts(), "ci-planner")
	})
}

// gc says that the listener's copy went nowhere. The seat's own goes out at once, and waits for
// no look.
func TestSeatRow_AListenersKnownFailureIsNotLookedAt(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
		t.Fatal(err)
	}
	s.gc.refuse = func(n int, _, _ string) string {
		if n == 1 {
			return "session is closed: planner"
		}
		return ""
	}
	ts := s.tell(t, "<@"+testBotUserID+"> "+orangesLine)
	s.soonIn(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"), 500*time.Millisecond)
	if age := s.clock.now().Sub(s.since(t, ts)); age > 2*time.Minute || s.given("ci-1", oranges) != 1 {
		t.Errorf("the seat has the line %d times, after %s", s.given("ci-1", oranges), age)
	}
}

// An event of the line is at work already when the start reads the records. The start leaves
// the line to it, like the sweep, and the sweep looks again later.
func TestSeatRow_TheStartLeavesALineWhoseEventIsAtWork(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.roomsUnread = true
	ts := s.tell(t, orangesLine)
	s.soon(t, "the copy is held", s.heldAs(t, ts, "ci-1", "not_posted"))
	s.stop()
	s.set(func(c *seatCity) { c.roomsUnread = false })
	var done func()
	s.onStart = func() {
		done = s.cfg.companyGateway.eventAtWork(s.cfg, "T1", slackMessageEvent{Channel: seatRoom, TS: ts})
	}
	s.again(t)
	s.pass(20 * time.Minute)
	if to := s.posts(oranges); len(to) != 0 {
		t.Errorf("the start posted to %v while the event was at work", to)
	}
	done()
	s.cfg.companyGateway.sweepOnce()
	s.soon(t, "the seat has the line", s.isDelivered(t, ts, "ci-1"))
}

// gc calls the listener's copy "pending", and nobody can look. That road has told nobody, so
// the row's own mail goes out.
func TestSeatRow_APendingListenersCopyIsToldAbout(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.cfg.deliveryReceiptGate, s.pending = true, true
	s.start(t)
	if err := s.cfg.mentionOnly.Set(seatRoom, mentionOnlyBinding{SessionID: "planner"}); err != nil {
		t.Fatal(err)
	}
	s.gc.mu.Lock()
	s.gc.transcript = "unreadable"
	s.gc.mu.Unlock()
	s.tell(t, "<@"+testBotUserID+"> "+orangesLine)
	s.soon(t, "somebody is told", func() bool { return s.told() == 1 })
	s.pass(25 * time.Minute)
	if n, to := s.told(), s.posts(oranges); n != 1 || len(to) != 1 {
		t.Errorf("%d mails, posted to %v", n, to)
	}
}

// The adapter stops while a copy is held. The line keeps its place, so that no newer one of
// the seat goes out before it in the last moment.
func TestSeatRow_AHeldLineKeepsItsPlaceAtTheStop(t *testing.T) {
	s := newSeatLane(t, planner(), map[string]string{"ops": "ci-1"})
	s.gc.refuse = func(int, string, string) string { return refusedHooksRunning }
	ts := s.tell(t, orangesLine)
	s.soon(t, "gc refused the copy", s.heldAs(t, ts, "ci-1", "refused"))
	s.stop()
	if !s.cfg.companyGateway.olderSeatLine(s.cfg, ReceiptOrigin{TeamID: "T1", ChannelID: "C_LATER", TS: "9999999999.000001"}, "ci-1") {
		t.Error("the held line gave up its place")
	}
}
