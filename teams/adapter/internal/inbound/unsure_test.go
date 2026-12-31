package inbound

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests hold what happens while no event of Microsoft says when the
// account came into a chat. A new line that is lost is worse than an old one
// that is handed on, so what no event shows to be history comes, late at most.

// changes gives the line a new version now, puts it in the place of the old
// one in Microsoft's list and announces it.
func (q *quiet) changes(line, how object) object {
	line = maps.Clone(line)
	maps.Copy(line, how)
	line["lastModifiedDateTime"] = q.now.Format(time.RFC3339Nano)
	if i := slices.IndexFunc(q.began, func(m object) bool { return m["id"] == line["id"] }); i >= 0 {
		q.began[i] = line
	}
	change := "updated"
	if line["deletedDateTime"] != nil {
		change = "deleted"
	}
	q.lines++
	q.notice(q.lines, line, change)
	q.wake()
	return line
}

func (q *quiet) edits(line object) object {
	return q.changes(line, object{"lastEditedDateTime": q.now.Format(time.RFC3339Nano)})
}

func (q *quiet) likes(line object) object {
	return q.changes(line, object{"reactions": []object{{"reactionType": "like"}}})
}

func (q *quiet) deletes(line object) object {
	return q.changes(line, object{"deletedDateTime": q.now.Format(time.RFC3339Nano)})
}

// renamed is the chat getting a new name now. The event does not say who is in
// the chat.
func (q *quiet) renamed() object {
	m := q.event("renamed", "unknownFutureValue")
	m["chatId"] = "second"
	return m
}

// versions are those of one line that gc had, in order.
func (q *quiet) versions(line string) (got []string) {
	for _, m := range q.sent {
		if id := m["provider_message_id"].(string); len(id) > len("teams:second/"+line+"#") && id[:len("teams:second/"+line+"#")] == "teams:second/"+line+"#" {
			got = append(got, id[len("teams:second/"+line+"#"):])
		}
	}
	return got
}

func version(m object) string {
	at, _ := time.Parse(time.RFC3339Nano, m["lastModifiedDateTime"].(string))
	return at.UTC().Format(time.RFC3339Nano)
}

// old are the first n lines that writes gives.
func old(n int) (ids []string) {
	for i := range n {
		ids = append(ids, "old"+strconv.Itoa(i))
	}
	return ids
}

// The opening line is edited twice before the first of the two readings, and
// Microsoft's list has the newest version alone. Both notices bring theirs.
func TestAnOpeningLineIsEditedTwice(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.begins("second", -200*time.Millisecond)
		q.began = append(q.began, line)
		line = q.edits(line)
		first := version(line)
		q.pass(5 * time.Second)
		line = q.edits(line)
		q.pass(25 * time.Hour)
		if got := q.versions("2"); !slices.Equal(got, []string{first, version(line)}) {
			t.Errorf("gc got the versions %v, want %v", got, []string{first, version(line)})
		}
	})
}

// A line waits for the event of the adding. Meanwhile somebody edits it, likes
// it and edits it again. Then its newest version comes, once, whether the event
// is listed or not.
func TestTheNewestVersionOfALineThatWaits(t *testing.T) {
	for _, listed := range []bool{true, false} {
		inNewChats(t, func(q *quiet) {
			q.began = q.writes(3)
			adding := q.added("joined", all)
			q.pass(time.Second)
			silent := q.in("second", "silent")
			q.began = append(q.began, silent)
			q.pass(time.Second)
			q.happens(q.in("second", "new"))
			for _, change := range []func(object) object{q.edits, q.likes, q.edits} {
				q.pass(20 * time.Second)
				silent = change(silent)
			}
			q.pass(time.Second)
			want := []string{"new"}
			q.want("while it waits", want...)
			if listed {
				q.began = append(q.began, adding)
			} else {
				want = append(want, old(3)...)
			}
			q.pass(25 * time.Hour)
			q.want("a day later", append(want, "silent")...)
			if got := q.versions("silent"); !slices.Equal(got, []string{version(silent)}) {
				t.Errorf("listed %v: gc got the versions %v, want the newest alone, %s", listed, got, version(silent))
			}
		})
	}
}

// The account is added again and no event says so. The notices of two new lines
// come in the wrong order, in two cycles. Both are handed on, and so is a like
// on the older one. The lines of the absence come when the event is not there
// at the last reading either.
func TestTwoNewLinesInTheWrongOrderAfterARejoin(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.writes(3)...)
		a := q.in("second", "a")
		q.pass(2 * time.Minute)
		q.happens(q.in("second", "b"))
		q.pass(time.Minute)
		q.want("after the younger one", "1", "b")
		q.happens(a)
		q.pass(time.Second)
		q.want("after the older one", "1", "b", "a")
		q.likes(a)
		q.pass(time.Second)
		q.want("after the like", "1", "b", "a", "a")
		q.pass(25 * time.Hour)
		q.want("a day later", append([]string{"1", "b", "a", "a"}, old(3)...)...)
	})
}

// The account is taken out and added again half a minute later. A new line is
// announced that Microsoft stamped half a second before the event of the
// adding. It was handed on, so every later version of it is too, also when the
// removal is told after the line. What nobody announced from between the two
// events stays history.
func TestALineThatWasHandedOnKeepsItsRight(t *testing.T) {
	for _, late := range []bool{false, true} {
		inNewChats(t, func(q *quiet) {
			q.happens(q.added("joined", q.now))
			q.happens(q.in("second", "1"))
			q.pass(10 * time.Minute)
			removal := q.membership("membersDeleted", "removed", nil, "self")
			if !late {
				q.happens(removal)
			}
			q.pass(15 * time.Second)
			q.began = append(q.began, q.in("second", "away"))
			if late {
				q.began = q.began[:len(q.began)-1] // it is not listed yet either
			}
			q.pass(14500 * time.Millisecond)
			line := q.in("second", "line")
			q.happens(line)
			q.pass(500 * time.Millisecond)
			if late {
				q.happens(removal)
			}
			q.happens(q.added("again", all))
			q.pass(2 * time.Minute)
			line = q.likes(line)
			q.pass(2 * time.Minute)
			q.stop()
			q.start()
			line = q.edits(line)
			q.pass(time.Hour)
			q.happens(q.in("second", "later"))
			q.pass(25 * time.Hour)
			q.deletes(line)
			q.pass(25 * time.Hour)
			q.want("in the end", "1", "line", "line", "line", "later", "line")
		})
	}
}

// The box hears of the removal only after a line that was written later and that
// nobody announced. That line was handed on, so a like on it is too.
func TestTheRemovalIsToldAfterALaterLine(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		removal := q.membership("membersDeleted", "removed", nil, "self")
		q.pass(2 * time.Minute)
		silent := q.in("second", "silent")
		q.began = append(q.began, silent)
		q.pass(time.Second)
		q.happens(q.in("second", "2"))
		q.pass(time.Second)
		q.happens(removal)
		q.happens(q.added("again", all))
		q.pass(time.Second)
		q.want("after the removal", "1", "silent", "2")
		q.likes(silent)
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "silent", "2", "silent")
	})
}

// The account is added again and no event says so. A second adding minutes later
// does not explain the first: a line from before the first notice is no history
// by it, and comes.
func TestAnotherAddingDoesNotExplainTheFirst(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.in("second", "silent"))
		q.pass(time.Second)
		q.happens(q.in("second", "2"))
		q.pass(3 * time.Minute)
		q.happens(q.added("again", all))
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "2", "silent")
	})
}

// The account is taken out and added again while the box still has a reading of
// the new chat to make. The second adding gets two readings of its own for its
// event to be listed, and the lines of the absence stay history.
func TestTheSecondAddingHasItsOwnReadings(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(time.Second)
		q.began = append(q.began, q.writes(3)...)
		adding := q.added("again", all)
		q.pass(40 * time.Second)
		q.happens(q.in("second", "2"))
		q.pass(2 * time.Minute) // the last reading of the new chat is made
		q.want("before the event", "1", "2")
		q.began = append(q.began, adding)
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "2")
	})
}

// A line of a known chat is dropped, because Microsoft refuses the list. Minutes
// later the account is taken out and added again, and a line waits for the event
// of it. The readings for that one take the dropped line off the count, so they
// have to hand it on.
func TestADroppedLineIsNotForgivenAndLost(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(time.Hour)
		q.fail, q.failCode = readNew, 403
		q.happens(q.in("second", "2"))
		q.pass(time.Minute)
		q.fail = ""
		q.happens(q.in("second", "3"))
		q.pass(time.Minute)
		if got := q.r.Status().Rejected; got != 1 || len(q.sent) != 2 {
			t.Fatalf("%d dropped, gc got %v; the second line should be dropped", got, q.arrived())
		}
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.in("second", "silent"))
		q.pass(time.Second)
		q.happens(q.in("second", "4"))
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "3", "2", "4", "silent")
	})
}

// The first that the box hears of an old chat is its new name, and Microsoft's
// list has no line yet. That says nothing about when the account came. The event
// of the adding comes seconds later and makes the old lines history, also for a
// like. The new lines from before that event is told come, once.
func TestAnEventAloneDoesNotOpenAChat(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		lines := q.writes(3)
		adding := q.added("joined", all)
		q.pass(50 * time.Millisecond)
		q.happens(q.renamed())
		q.pass(time.Second)
		silent := q.in("second", "silent")
		q.pass(time.Second)
		q.happens(q.in("second", "new"))
		q.pass(time.Second)
		q.want("before the adding is told", "new")
		q.began = append(append(q.began, lines...), silent)
		q.happens(adding)
		q.pass(time.Second)
		q.want("after it", "new", "silent")
		q.likes(lines[1])
		q.pass(25 * time.Hour)
		q.want("a day later", "new", "silent")
	})
}

// A chat's own event does not name the account, and no other one comes. The
// opening line has no notice. It waits like any line that no event explains, and
// comes.
func TestAnOpeningLineThatNoEventExplains(t *testing.T) {
	for _, late := range []time.Duration{0, 4 * time.Minute} {
		inNewChats(t, func(q *quiet) {
			line := q.in("second", "opening")
			q.pass(200 * time.Millisecond)
			q.happens(q.renamed())
			q.pass(late + time.Second)
			q.began = append(q.began, line)
			q.pass(11 * time.Minute)
			q.want("after the last reading", "opening")
			q.pass(25 * time.Hour)
			q.want("a day later", "opening")
		})
	}
}

// Somebody else is added while the account is out, and Microsoft lists that
// event, unannounced. It is no line, so nothing waits for its sake, and it does
// not say that the account is back.
func TestAnEventAfterTheRemovalOpensNothing(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.membership("membersAdded", "other", nil, "someone"))
		q.pass(25 * time.Hour)
		if q.r.s.Stay["second"].Waits || strings.Contains(q.log.String(), "since when the account is in a chat") {
			t.Error("something waits for the event of an adding")
		}
		q.began = append(q.began, q.writes(3)...)
		q.happens(q.added("again", all))
		q.pass(25 * time.Hour)
		q.want("two days later", "1")
	})
}

// The notice of a new line names a certificate that the box has retired, so the
// line itself comes from Graph. The notice still says that it is a new one.
func TestALineForARetiredCertificateIsAnnouncedToo(t *testing.T) {
	f := setup(t)
	q := &quiet{fixture: f}
	add := func(m object) object {
		m["chatId"] = chat
		f.messages = append(f.messages, m)
		f.now = f.now.Add(5 * time.Minute)
		return m
	}
	f.notice(1, add(q.membership("membersDeleted", "removed", nil, "self")), "created")
	f.single = add(f.message("42"))
	f.notice(2, add(q.added("again", all)), "created")
	f.poll()
	if len(f.sent) != 0 {
		t.Fatalf("gc got %v of the absence", f.texts())
	}
	f.notice(3, f.single, "created")["encryptedContent"].(object)["encryptionCertificateId"] = "retired"
	f.poll()
	if len(f.sent) != 1 {
		t.Errorf("gc got %d lines, want the one that was announced; dropped %v", len(f.sent), f.r.s.Drops)
	}
}

// Microsoft announces a line from the middle of an absence whose end is known.
// It is handed on, and so is a like on it. It says nothing about its neighbours.
func TestALineAnnouncedFromAnAbsence(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.writes(5)...)
		q.happens(q.added("again", all))
		q.pass(time.Second)
		line := q.began[len(q.began)-4]
		q.tell(line)
		q.pass(time.Hour)
		q.want("an hour later", "1", "old2")
		q.likes(line)
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "old2", "old2")
	})
}

// After a removal there are lines that no notice and no event explains. The
// daily look finds them, and they come after the last of its two readings.
func TestLinesAfterARemovalThatNothingExplains(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(2 * time.Minute)
		q.began = append(q.began, q.writes(3)...)
		q.pass(time.Hour)
		q.want("before the daily look", "1")
		q.pass(25 * time.Hour)
		q.want("after it", append([]string{"1"}, old(3)...)...)
	})
}

// The box's clock runs behind. The event of the adding has Microsoft's time, and
// so have the lines from before it.
func TestAClockThatRunsBehindOpensNoHistory(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.stop()
		q.begin(func() time.Time { return time.Now().Add(-20 * time.Second) })
		q.pass(time.Minute)
		q.began = append(q.began, q.in("second", "before"))
		q.pass(10 * time.Second)
		q.happens(q.added("joined", all))
		q.pass(time.Minute)
		q.want("after the adding")
		q.happens(q.in("second", "new"))
		q.pass(25 * time.Hour)
		q.want("a day later", "new")
	})
}

// The account is added again, and the event of it is listed only a quarter of an
// hour later. The first new line had no notice and is older by then than what a
// reading goes back.
func TestTheSecondAddingIsListedVeryLate(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(time.Minute)
		q.began = append(q.began, q.writes(3)...)
		adding := q.added("again", all)
		q.pass(time.Second)
		q.began = append(q.began, q.in("second", "silent"))
		q.pass(15 * time.Minute)
		q.happens(q.in("second", "new"))
		q.pass(time.Minute)
		q.want("before the adding is listed", "1", "new")
		q.happens(adding)
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "new", "silent")
	})
}

// No event names the account, and Microsoft refuses every question about the
// chat itself while the opening line waits. That is no sign that the chat is an
// old one: the line comes.
func TestARefusedChatIsNoSignOfAnOldOne(t *testing.T) {
	for _, code := range []int{403, 404} {
		inNewChats(t, func(q *quiet) {
			line := q.in("second", "2")
			q.pass(200 * time.Millisecond)
			q.happens(q.renamed())
			q.pass(4 * time.Minute)
			q.began = append(q.began, line)
			q.fail, q.failCode = askNew, code
			q.pass(2 * time.Minute)
			q.fail = ""
			q.happens(q.in("second", "3"))
			q.pass(25 * time.Hour)
			got := q.arrived()
			slices.Sort(got)
			if !slices.Equal(got, []string{"teams:second/2", "teams:second/3"}) {
				t.Errorf("HTTP %d: gc got %v", code, got)
			}
		})
	}
}
