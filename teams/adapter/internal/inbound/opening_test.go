package inbound

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

const (
	readNew   = "GET /v1.0/chats/second/messages"
	readThird = "GET /v1.0/chats/third/messages"
)

// inNewChats runs a test on a box that is at rest and hears a wake.
func inNewChats(t *testing.T, test func(*quiet)) {
	t.Helper()
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.wakes = true
		q.pass(6 * time.Minute)
		test(q)
	})
}

// tell sends the notice of m and wakes the box.
func (q *quiet) tell(m object) {
	q.lines++
	q.notice(q.lines, m, "created")
	q.wake()
}

// in is a line of a chat, written now.
func (q *quiet) in(id, line string) object {
	m := q.message(line)
	m["chatId"] = id
	return m
}

// begins has a new chat begin with the account in it: with the event that names
// its members, half a second after the chat was made, as a test box had it. The
// event is announced and listed at once. The opening line is written so long
// after the event, or before it. It is not announced, and Microsoft's list does
// not have it yet.
func (q *quiet) begins(id string, after time.Duration) (line object) {
	q.t.Helper()
	event := q.added("1", q.now.Add(-500*time.Millisecond))
	event["chatId"] = id
	line = q.in(id, "2")
	line["createdDateTime"] = q.now.Add(after).Format(time.RFC3339Nano)
	line["lastModifiedDateTime"] = line["createdDateTime"]
	q.pass(time.Second)
	q.began = append(q.began, event)
	q.tell(event)
	q.pass(5 * time.Second)
	if q.r.s.Drops["system event"] == 0 || len(q.sent) != 0 {
		q.t.Fatalf("after the event alone gc had %v, drops %v", q.arrived(), q.r.s.Drops)
	}
	return line
}

// The opening line comes with one of the two readings after the first notice,
// however late Microsoft's list has it within them, and nothing else is
// needed for it.
func TestTheOpeningLineArrivesWithoutANotice(t *testing.T) {
	for name, after := range map[string]time.Duration{"a moment before the event": -200 * time.Millisecond, "a moment after it": 200 * time.Millisecond} {
		for late, wait := range map[time.Duration]time.Duration{0: time.Minute, 4 * time.Minute: 2 * time.Minute} {
			t.Run(name+", listed after "+late.String(), func(t *testing.T) {
				inNewChats(t, func(q *quiet) {
					line := q.begins("second", after)
					q.pass(late)
					q.began = append(q.began, line)
					q.pass(wait)
					if got := q.arrived(); !slices.Equal(got, []string{"teams:second/2"}) {
						t.Errorf("%v after Microsoft's list had the line gc got %v", wait, got)
					}
					next := q.in("second", "3")
					q.began = append(q.began, next)
					q.tell(next)
					q.pass(3 * time.Hour)
					if got := q.arrived(); !slices.Equal(got, []string{"teams:second/2", "teams:second/3"}) {
						t.Errorf("three hours after the next line gc had %v", got)
					}
				})
			})
		}
	}
}

// The chat is lively: by the second reading its newest line is minutes
// younger than the opening line.
func TestALivelyChatDoesNotHideItsOpeningLine(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.begins("second", -200*time.Millisecond)
		var want []string
		for i := range 9 {
			next := q.in("second", strconv.Itoa(10+i))
			q.began = append(q.began, next)
			q.tell(next)
			q.pass(30 * time.Second)
			want = append(want, "teams:second/"+strconv.Itoa(10+i))
		}
		if got := q.arrived(); !slices.Equal(got, want) {
			t.Fatalf("gc got %v", got)
		}
		q.began = append(q.began, line)
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, append(want, "teams:second/2")) {
			t.Errorf("after the second reading gc had %v", got)
		}
	})
}

// The notice of the opening line comes after all, when a reading has brought
// the line already.
func TestALateNoticeOfTheOpeningLineIsNoSecondAnswer(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.begins("second", -200*time.Millisecond)
		q.began = append(q.began, line)
		q.pass(10 * time.Minute)
		if len(q.sent) != 1 {
			t.Errorf("before the late notice gc had %v", q.arrived())
		}
		q.tell(line)
		q.pass(time.Hour)
		if len(q.sent) != 1 || len(q.rows) != 0 {
			t.Errorf("after it gc had %v, %d rows wait", q.arrived(), len(q.rows))
		}
	})
}

func TestTwoChatsBeginAtOnce(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		first := q.begins("second", -200*time.Millisecond)
		other := q.begins("third", -200*time.Millisecond)
		q.pass(time.Minute)
		q.began = append(q.began, first)
		q.pass(2 * time.Minute)
		q.began = append(q.began, other)
		q.pass(5 * time.Minute)
		got := q.arrived()
		slices.Sort(got)
		if !slices.Equal(got, []string{"teams:second/2", "teams:third/2"}) {
			t.Errorf("gc got %v", got)
		}
		q.pass(3 * time.Hour)
		if a, b := q.count(readNew), q.count(readThird); a != 3 || b != 3 || len(q.sent) != 2 {
			t.Errorf("the chats were read %d and %d times, want 3 each: one notice and two readings; gc got %v", a, b, q.arrived())
		}
	})
}

// The service stops between the two readings. It starts again before the
// second one is due, or long after.
func TestAStartBetweenTheTwoReadings(t *testing.T) {
	for _, off := range []time.Duration{time.Second, 30 * time.Minute} {
		t.Run(off.String(), func(t *testing.T) {
			inNewChats(t, func(q *quiet) {
				line := q.begins("second", -200*time.Millisecond)
				q.pass(time.Minute)
				if n := q.count(readNew); n != 2 {
					t.Errorf("read %d times in the first minute, want 2", n)
				}
				q.stop()
				q.pass(off)
				q.began = append(q.began, line)
				q.start()
				q.pass(5 * time.Minute)
				if got := q.arrived(); !slices.Equal(got, []string{"teams:second/2"}) {
					t.Errorf("gc got %v", got)
				}
				q.pass(3 * time.Hour)
				if n := q.count(readNew); n != 3 || len(q.sent) != 1 {
					t.Errorf("read %d times, want 3; gc got %v", n, q.arrived())
				}
			})
		})
	}
}

// Two readings more for a new chat, and none for one that the box knows.
func TestAChatIsReadAgainTwiceAndOnlyWhenItIsNew(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.events = nil
		q.line()
		q.wake()
		q.pass(3 * time.Hour)
		if n := q.count(read); n != 1 || len(q.sent) != 1 {
			t.Errorf("the known chat was read %d times", n)
		}
		q.sent = nil
		line := q.begins("second", 200*time.Millisecond)
		q.began = append(q.began, line)
		q.events = slices.DeleteFunc(q.events, func(e string) bool { return e != readNew && e != askNew })
		q.tell(line)
		q.pass(4 * time.Minute)
		// For the notice and for the first reading. The second one is not due.
		if n := q.count("GET /v1/status"); n != 2 {
			t.Errorf("the box looked %d times in four minutes, want 2", n)
		}
		q.pass(3 * time.Hour)
		if n := q.count(askNew); n != 0 {
			t.Errorf("nothing waits, and Microsoft was asked for the chat %d times", n)
		}
		if n := q.count(readNew); n != 4 || len(q.sent) != 1 {
			t.Errorf("after two notices the new chat was read %d times, want 4; gc got %v", n, q.arrived())
		}
		next := q.in("second", "3")
		q.began = append(q.began, next)
		q.tell(next)
		q.pass(3 * time.Hour)
		if n := q.count(readNew); n != 5 || len(q.sent) != 2 {
			t.Errorf("after one more line it was read %d times, want 5; gc got %v", n, q.arrived())
		}
	})
}

// Graph fails while the readings are due. They are made when it is back.
func TestAReadingThatFailsIsNotSpent(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.begins("second", -200*time.Millisecond)
		q.began = append(q.began, line)
		q.fail, q.failCode = readNew, 503
		q.pass(10 * time.Minute)
		if len(q.sent) != 0 {
			t.Fatal("read while Graph failed")
		}
		q.fail, q.events = "", nil
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, []string{"teams:second/2"}) || q.count(readNew) != 1 {
			t.Errorf("gc got %v after %d readings", got, q.count(readNew))
		}
	})
}

// The opening line has its notice, and Microsoft does not know the chat's list
// yet. The line comes with the first or the second reading after that and does
// not count as lost.
func TestAListThatOpensLate(t *testing.T) {
	for _, code := range []int{403, 404} {
		for _, closed := range []time.Duration{10 * time.Second, 4 * time.Minute} {
			inNewChats(t, func(q *quiet) {
				line := q.in("second", "1")
				q.began = append(q.began, line)
				q.fail, q.failCode = readNew, code
				q.tell(line)
				q.pass(closed)
				if st := q.r.Status(); len(q.sent) != 0 || st.Rejected != 1 {
					t.Fatalf("HTTP %d for %v: gc got %v, %d dropped", code, closed, q.arrived(), st.Rejected)
				}
				q.fail = ""
				q.pass(2 * time.Minute)
				if st := q.r.Status(); !slices.Equal(q.arrived(), []string{"teams:second/1"}) || st.Rejected != 0 {
					t.Errorf("HTTP %d for %v: gc got %v, %d dropped", code, closed, q.arrived(), st.Rejected)
				}
				q.pass(3 * time.Hour)
				if len(q.sent) != 1 {
					t.Errorf("HTTP %d for %v: three hours later gc had %v", code, closed, q.arrived())
				}
			})
		}
	}
}

// The list opens at the first reading and does not have the line yet, and
// Graph fails when the second one is due. That one is still owed when Graph is
// back.
func TestAListThatOpensInPart(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.in("second", "2")
		q.fail, q.failCode = readNew, 403
		q.tell(line)
		q.pass(10 * time.Second)
		event := q.event("1", "unknownFutureValue")
		event["chatId"] = "second"
		q.began, q.fail = append(q.began, event), ""
		q.pass(time.Minute)
		if q.r.s.Cursor["second"].IsZero() || q.r.Status().Rejected != 1 {
			t.Fatalf("the list was not read: drops %v", q.r.s.Drops)
		}
		q.began = append(q.began, line)
		q.fail, q.failCode = readNew, 503
		q.pass(6 * time.Minute)
		q.fail = ""
		q.pass(time.Minute)
		if st := q.r.Status(); !slices.Equal(q.arrived(), []string{"teams:second/2"}) || st.Rejected != 0 {
			t.Errorf("gc got %v, %d dropped", q.arrived(), st.Rejected)
		}
	})
}

// A chat that the box knows is refused for a while. What was dropped then
// stays dropped, as before, also when the chat was a new one hours ago.
func TestARefusedLineOfAKnownChatStaysDropped(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		first := q.in("second", "1")
		q.began = append(q.began, first)
		q.tell(first)
		q.pass(time.Hour)
		for i := range 2 {
			line := q.in("second", strconv.Itoa(i+2))
			q.began = append(q.began, line)
			q.fail, q.failCode = "", 403
			if i == 0 {
				q.fail = readNew
			}
			q.tell(line)
			q.pass(time.Minute)
		}
		if got := q.arrived(); !slices.Equal(got, []string{"teams:second/1", "teams:second/3"}) || q.r.Status().Rejected != 1 {
			t.Errorf("gc got %v, %d dropped", got, q.r.Status().Rejected)
		}
	})
}

// A notice comes a second time, when the history of results has forgotten its
// line. While the chat is refused it does not count as lost, and while the chat
// waits behind a draft its row does not wait with it.
func TestARepeatedNoticeOfAForgottenLine(t *testing.T) {
	for _, refused := range []bool{true, false} {
		f := setup(t)
		f.now = f.now.Add(time.Second)
		line := f.message("1")
		f.messages = append(f.messages, line)
		f.notice(1, line, "created")
		f.poll()
		f.full()
		f.now = f.now.Add(time.Second)
		rows := 0
		if refused {
			f.fail, f.failCode = read, 403
		} else {
			next := f.message("2")
			f.messages = append(f.messages, next)
			f.notice(2, next, "created")
			f.delivery, rows = held, 1
		}
		f.notice(3, line, "created")
		f.poll()
		if f.r.Status().Rejected != 0 || len(f.rows) != rows {
			t.Errorf("refused %v: %d dropped, %d rows wait, want %d", refused, f.r.Status().Rejected, len(f.rows), rows)
		}
	}
}

// A message without a time is held after a while. The chat is not read from
// before the box began for it.
func TestAHeldMessageWithoutATime(t *testing.T) {
	f := setup(t)
	old := f.message("old")
	old["lastModifiedDateTime"] = f.now.Add(-time.Hour).Format(time.RFC3339Nano)
	f.messages = append(f.messages, old)
	f.now = f.now.Add(time.Second)
	m := f.message("1")
	delete(m, "lastModifiedDateTime")
	m["etag"] = "1"
	f.delivery, f.receipt = taken, running
	f.notice(1, m, "created")
	f.expect("gc at work", 1, 1, 0, 0, 0)
	f.delivery, f.receipt = nil, concluded(held)
	f.expect("held, and sent again", 0, 0, 0, 0, 0)
	if got := f.texts(); !slices.Equal(got, []string{"1", "1"}) {
		t.Errorf("gc got %v", got)
	}
}

// Microsoft refuses a new chat for good. It is not asked for without an end,
// and no later notice makes the chat a new one again.
func TestARefusedNewChatIsReadAgainTwice(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.fail, q.failCode = readNew, 403
		for i := range 2 {
			q.tell(q.in("second", strconv.Itoa(i)))
			q.pass(3 * time.Hour)
		}
		// Three tries each for two notices and two readings.
		if n := q.count(readNew); n != 12 {
			t.Errorf("a refused chat was asked for %d times, want 12", n)
		}
	})
}

// A line that had no notice and was listed late comes with the next line of
// its chat, also in a chat that the box has known for long.
func TestEachReadingGoesSomeMinutesBack(t *testing.T) {
	for _, before := range []time.Duration{200 * time.Millisecond, 5 * time.Minute} {
		inNewChats(t, func(q *quiet) {
			missing := q.message("77")
			q.pass(before)
			q.line()
			q.wake()
			q.pass(time.Minute)
			q.messages = append(q.messages, missing)
			q.line()
			q.wake()
			q.pass(time.Minute)
			if got := q.arrived(); !slices.Equal(got, []string{"1", "77", "2"}) {
				t.Errorf("a line %v before the first one: gc got %v", before, got)
			}
			q.line()
			q.wake()
			q.pass(3 * time.Hour)
			if got := q.arrived(); !slices.Equal(got, []string{"1", "77", "2", "3"}) {
				t.Errorf("then gc had %v", got)
			}
		})
	}
}

// Nothing is answered that was written before the box began: neither in a chat
// that the first list names, nor in one that the box hears of by its first
// notice because that list failed.
func TestAnOldChatWithALongHistory(t *testing.T) {
	for _, listed := range []bool{true, false} {
		f := enrolled(t, ours)
		want := 1
		for i := range 200 { // one line a minute, the last one a moment before
			m := f.message("old" + strconv.Itoa(i))
			m["lastModifiedDateTime"] = f.now.Add(-time.Duration(i)*time.Minute - 2*time.Millisecond).Format(time.RFC3339Nano)
			f.messages = append(f.messages, m)
		}
		if !listed {
			f.fail, want = list, 3
		}
		f.poll()
		f.fail, f.events = "", nil
		f.now = f.now.Add(time.Second)
		m := f.message("new")
		f.messages = append(f.messages, m)
		f.notice(1, m, "created")
		for range 30 {
			f.poll()
			f.now = f.now.Add(20 * time.Second)
		}
		if got := f.texts(); !slices.Equal(got, []string{"new"}) || f.count(read) != want {
			t.Errorf("listed %v: gc got %v after %d readings, want %d", listed, got, f.count(read), want)
		}
	}
}

// full has the box take in as many other versions as it remembers results.
func (f *fixture) full() {
	s := &f.r.s
	for i := range maxVersions {
		id := f.now.String() + strconv.Itoa(i)
		s.Order = append(s.Order, id)
		s.Results[id] = "delivered"
	}
	for len(s.Order) > maxVersions {
		delete(s.Results, s.Order[0])
		s.Order = s.Order[1:]
	}
	must(f.t, f.r.save())
}

// The last lines of a quiet chat are read again every day. By then the bounded
// history of results has forgotten them.
func TestTheLinesOfAQuietChatAreAnsweredOnce(t *testing.T) {
	f := setup(t)
	for i := range 5 {
		f.now = f.now.Add(time.Minute)
		m := f.message(strconv.Itoa(i + 1))
		f.messages = append(f.messages, m)
		f.notice(i+1, m, "created")
		f.poll()
	}
	for range 3 {
		f.full()
		f.restart()
		f.now = f.now.Add(25 * time.Hour)
		f.events = nil
		f.poll()
		if f.count(read) != 1 {
			t.Fatal("the chat was not read")
		}
	}
	if got := f.texts(); !slices.Equal(got, numbers(5)) {
		t.Errorf("gc got %v", got)
	}
}

// gc says half an hour later that it could not put a message down. By then the
// chat's newest line is far younger, and no notice holds the message.
func TestHeldLongAfterTheChatWentOn(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(time.Second)
	f.messages = append(f.messages, f.message("1"))
	f.r.s.Gap = true
	f.delivery, f.receipt = taken, running
	f.expect("gc at work", 0, 1, 0, 0, 0)
	f.now = f.now.Add(30 * time.Minute)
	f.delivery = nil
	next := f.message("2")
	f.messages = append(f.messages, next)
	f.notice(1, next, "created")
	f.expect("the chat goes on", 0, 1, 0, 0, 0)
	f.receipt = concluded(held)
	f.expect("held, and sent again", 0, 0, 0, 0, 0)
	f.expect("one more cycle", 0, 0, 0, 0, 0)
	if got := f.texts(); !slices.Equal(got, []string{"1", "1", "2"}) {
		t.Errorf("gc got %v", got)
	}
}

// A line comes by its notice, and Microsoft's list has it only after the next
// line was read. It is known all the same, however many others came since.
func TestALineThatIsListedLateIsAnsweredOnce(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(time.Second)
	first := f.message("1")
	f.notice(1, first, "created")
	f.poll()
	f.now = f.now.Add(time.Second)
	next := f.message("2")
	f.messages = append(f.messages, next)
	f.notice(2, next, "created")
	f.poll()
	f.messages = append(f.messages, first)
	f.full()
	f.restart()
	f.now = f.now.Add(25 * time.Hour)
	f.poll()
	if got := f.texts(); !slices.Equal(got, numbers(2)) {
		t.Errorf("gc got %v", got)
	}
	last := f.message("3")
	f.messages = append(f.messages, last)
	f.notice(3, last, "created")
	f.poll()
	if seen := f.r.s.Trail[chat].Seen; len(seen) != 1 {
		t.Errorf("a day later the chat still keeps %d versions, want the last one alone", len(seen))
	}
}

// A state file from the version before does not say which of the last lines
// were seen. What that version forgot is not answered again.
func TestTheFirstReadingAfterAnOlderVersionGoesNotBack(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(time.Minute)
	first := f.message("1")
	f.now = f.now.Add(time.Minute)
	last := f.message("2")
	f.messages = append(f.messages, first, last)
	f.notice(1, last, "created")
	f.poll()
	f.full()
	// Of the two it has forgotten the first one.
	must(t, f.r.remember(digest([]byte("teams:"+chat+"/2\x00"+last["lastModifiedDateTime"].(string))), "delivered"))
	data, err := os.ReadFile(f.r.path)
	must(t, err)
	var old map[string]any
	must(t, json.Unmarshal(data, &old))
	for _, field := range []string{"Trail", "Again"} {
		if _, ok := old[field]; !ok {
			t.Errorf("no %s in the state", field)
		}
		delete(old, field)
	}
	data, err = json.Marshal(old)
	must(t, err)
	must(t, os.WriteFile(f.r.path, data, 0600))
	f.restart()
	for i := range 3 {
		f.now = f.now.Add(time.Minute)
		m := f.message(strconv.Itoa(i + 3))
		f.messages = append(f.messages, m)
		f.notice(i+2, m, "created")
		f.poll()
	}
	if got := f.texts(); !slices.Equal(got, numbers(5)) {
		t.Errorf("gc got %v", got)
	}
}
