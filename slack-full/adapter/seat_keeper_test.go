package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
	if atAnswer == nil || len(atAnswer.Rows) != 1 || atAnswer.Rows[0].Names[0].Record != "ci-1" {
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
	for _, bad := range []string{`{}`, `{"receipt":"in-nobody-1-2-3"}`, fmt.Sprintf(`{"receipt":%q}`, id), fmt.Sprintf(`{"receipt":%q,"session":"ci-7"}`, id)} {
		if code, _ := end(bad); code < 400 {
			t.Errorf("%s: HTTP %d, want a refusal", bad, code)
		}
	}
	for _, good := range []string{fmt.Sprintf(`{"receipt":%q,"session":"ci-1"}`, id), fmt.Sprintf(`{"receipt":%q,"name":"front"}`, id)} {
		if code, body := end(good); code != http.StatusOK {
			t.Errorf("%s: HTTP %d %s", good, code, body)
		}
	}
	s.set(func(c *seatCity) { c.roomsUnread, c.silentOn = false, map[string]bool{} })
	s.quiet(t)
	if rows := s.record(t, ts).ends(t); !slices.Equal(rows, []string{"ci-1 by_a_person", "name ci-9 by_a_person"}) || len(s.posts(oranges)) != 0 || s.told() != 0 {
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
			time.Sleep(200 * time.Millisecond)
			if n := s.counts()["ci-planner"]; (n == 0) != listens {
				t.Errorf("%d copies at once", n)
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
