package inbound

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const askNew = "GET /v1.0/chats/second"

// all is Microsoft's word for a history that is shared whole.
var all = time.Time{}

// membership is a chat's own event about its members, in the form that a test
// box and Microsoft's list had on 2026-12-31. The ids are the test's own.
func (q *quiet) membership(kind, id string, detail object, who ...string) object {
	members := []object{}
	for _, one := range who {
		members = append(members, object{"id": one, "displayName": nil, "userIdentityType": "aadUser", "tenantId": ours})
	}
	m := q.event(id, "unknownFutureValue")
	m["chatId"] = "second"
	m["eventDetail"] = object{"@odata.type": "#microsoft.graph." + kind + "EventMessageDetail", "members": members,
		"initiator": object{"user": object{"id": "member", "displayName": nil, "userIdentityType": "aadUser"}}}
	maps.Copy(m["eventDetail"].(object), detail)
	return m
}

// added is the account being added now, with the history from then on.
func (q *quiet) added(id string, from time.Time) object {
	return q.membership("membersAdded", id, object{"visibleHistoryStartDateTime": from.Format(time.RFC3339Nano)}, "someone", "self")
}

// happens has something new stand in the chat's list and announces it.
func (q *quiet) happens(m object) {
	q.began = append(q.began, m)
	q.tell(m)
}

// lines are written in the chat by others, a minute apart. The account is not
// in it, so nothing of it is announced or listed for it.
func (q *quiet) writes(n int) (lines []object) {
	for range n {
		lines = append(lines, q.in("second", "old"+strconv.Itoa(len(lines))))
		q.pass(time.Minute)
	}
	return lines
}

func (q *quiet) want(when string, lines ...string) {
	q.t.Helper()
	lines = slices.Clone(lines)
	for i := range lines {
		lines[i] = "teams:second/" + lines[i]
	}
	if got := q.arrived(); !slices.Equal(got, lines) || q.r.Status().Rejected != 0 {
		q.t.Errorf("%s gc had %v, want %v; dropped %v", when, got, lines, q.r.s.Drops)
	}
}

// The account is added to a group that was there before it, with its history
// shared whole, for some days or not at all.
func TestAnOldChatsHistoryIsNotHandedOn(t *testing.T) {
	for name, from := range map[string]func(time.Time) time.Time{
		"all":       func(time.Time) time.Time { return all },
		"some days": func(now time.Time) time.Time { return now.Add(-48 * time.Hour) },
		"none":      func(now time.Time) time.Time { return now.Add(-500 * time.Millisecond) },
	} {
		t.Run(name, func(t *testing.T) {
			inNewChats(t, func(q *quiet) {
				old := q.writes(50)
				if name != "none" {
					q.began = old
				}
				q.happens(q.added("joined", from(q.now)))
				q.pass(time.Minute)
				q.want("after the adding")
				q.happens(q.in("second", "new"))
				q.pass(3 * time.Hour)
				q.want("after the first new line", "new")
				q.stop()
				q.start()
				q.happens(q.in("second", "next"))
				q.pass(25 * time.Hour)
				q.want("a day later", "new", "next")
				if s := q.r.s.Stay["second"]; len(s.Ours) != 1 || len(s.Turns) != 1 {
					t.Errorf("%d lines have a word of their own, want 1: the last ten minutes'; %d turns, want the adding alone", len(s.Ours), len(s.Turns))
				}
			})
		})
	}
}

// A group is made with the account in it. The times are those of a test box:
// the event comes half a second after the chat was made. An opening line that
// lies between them, and has neither a notice nor a place in the list yet, is
// handed on, and Microsoft is not asked for the chat.
func TestAGroupMadeWithTheAccountKeepsItsOpeningLine(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		made := q.now
		q.pass(200 * time.Millisecond)
		line := q.in("second", "opening")
		q.pass(294 * time.Millisecond)
		q.happens(q.added("joined", made))
		q.pass(time.Minute)
		q.began = append(q.began, line)
		q.pass(5 * time.Minute)
		q.want("after both readings", "opening")
		if n := q.count(askNew); n != 0 {
			t.Errorf("Microsoft was asked for the chat %d times", n)
		}
	})
}

// The account is taken out of a chat and added again. What was written
// meanwhile is not handed on. What was written while it was in the chat is,
// also when Microsoft's list has it late.
func TestRemovedAndAddedAgain(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		late := q.in("second", "2")
		q.pass(time.Second)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(time.Minute)
		away := q.writes(3)
		q.began = append(append(q.began, away...), late)
		q.happens(q.added("again", all))
		q.pass(time.Minute)
		q.want("after the second adding", "1", "2")
		q.happens(q.in("second", "3"))
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "2", "3")
	})
}

// While the account is out, Microsoft refuses it the chat. That it was taken
// out is known by the notice alone then. The next adding is told by its notice
// only after a new line was.
func TestTheRemovalIsKnownByItsNotice(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.fail, q.failCode = readNew, 403
		q.tell(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(time.Minute)
		q.began = append(q.began, q.writes(3)...)
		q.fail = ""
		adding := q.added("again", all)
		q.pass(time.Second)
		q.happens(q.in("second", "2"))
		q.pass(time.Minute)
		q.want("after the new line", "1", "2")
		q.happens(adding)
		q.pass(25 * time.Hour)
		q.want("a day later", "1", "2")
	})
}

// Somebody else is added to a chat that the account is in, and taken out again.
// That says nothing about the account: a line from before, that Microsoft
// listed late and did not announce, is handed on, and so is one from after.
func TestSomebodyElseIsAddedAndTakenOut(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		before := q.in("second", "2")
		q.pass(time.Second)
		q.happens(q.membership("membersAdded", "in", object{"visibleHistoryStartDateTime": all.Format(time.RFC3339Nano)}, "someone"))
		q.began = append(q.began, before)
		q.pass(time.Minute)
		q.happens(q.membership("membersDeleted", "out", nil, "someone"))
		q.pass(time.Second)
		q.began = append(q.began, q.in("second", "3"))
		q.pass(time.Second)
		q.happens(q.in("second", "4"))
		q.pass(time.Hour)
		q.want("an hour later", "1", "2", "3", "4")
	})
}

// Microsoft still announces a line to the account just after it was taken out.
// That line is handed on, and it does not say that the account is back: the
// lines of its absence stay history when it is added again.
func TestALineAnnouncedJustAfterTheRemoval(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.happens(q.in("second", "1"))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(300 * time.Millisecond)
		q.happens(q.in("second", "edge"))
		q.pass(time.Second)
		q.began = append(q.began, q.writes(30)...) // nobody announces these
		q.happens(q.added("again", all))
		q.pass(time.Second)
		q.happens(q.in("second", "new"))
		q.pass(25 * time.Hour)
		q.want("in the end", "1", "edge", "new")
	})
}

// Nothing told of the adding. The account is taken out, and only then comes the
// notice of its first line, minutes late. It was in the chat by then.
func TestALateNoticeFromBeforeTheRemoval(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(50)
		q.pass(time.Second)
		first := q.in("second", "first")
		q.pass(2 * time.Minute)
		q.happens(q.in("second", "second"))
		q.pass(2 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(10 * time.Second)
		q.happens(first)
		q.pass(time.Second)
		q.want("a second later", "second", "first")
		q.pass(25 * time.Hour)
		q.want("a day later", append([]string{"second", "first"}, old(50)...)...)
	})
}

// While the chat is refused two new lines are announced in one go, the younger
// one first. Both count as dropped, and none is passed over without a word.
func TestRefusedLinesInTheWrongOrder(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.happens(q.added("joined", q.now))
		q.pass(10 * time.Minute)
		q.happens(q.membership("membersDeleted", "removed", nil, "self"))
		q.pass(10 * time.Minute)
		one := q.in("second", "one")
		q.pass(2 * time.Minute)
		two := q.in("second", "two")
		q.fail, q.failCode = readNew, 403
		q.lines++
		q.notice(q.lines, two, "created")
		q.tell(one)
		q.pass(time.Hour)
		if n := q.r.Status().Rejected; n != 2 || len(q.sent) != 0 {
			t.Errorf("%d dropped, gc got %v", n, q.arrived())
		}
	})
}

// Two people add the account in the same moment, so Microsoft has two events.
// A line between them was written while it was in the chat.
func TestAddedByTwoAtOnce(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(3)
		q.happens(q.added("one", all))
		q.pass(300 * time.Millisecond)
		between := q.in("second", "between")
		q.pass(300 * time.Millisecond)
		q.happens(q.added("two", all))
		q.pass(time.Second)
		q.began = append(q.began, between)
		q.pass(time.Hour)
		q.want("after both", "between")
	})
}

// The first notice is a person's line, and Microsoft's list has the adding
// only minutes later. Until then nothing that is not announced is handed on.
// Then a line that was written after the adding is, once, also when it is older
// than the ten minutes that each reading goes back.
func TestTheAddingIsListedLate(t *testing.T) {
	for _, restart := range []bool{false, true} {
		inNewChats(t, func(q *quiet) {
			q.began = q.writes(50)
			adding := q.added("joined", all)
			q.pass(time.Second)
			silent := q.in("second", "silent")
			q.pass(15 * time.Minute)
			q.began = append(q.began, silent)
			q.happens(q.in("second", "new"))
			q.pass(2 * time.Minute)
			q.want("before the adding is listed", "new")
			if restart {
				q.stop()
				q.start()
			}
			q.began = append(q.began, adding)
			q.pass(5 * time.Minute)
			q.want("when it is listed", "new", "silent")
			q.pass(25 * time.Hour)
			q.want("a day later", "new", "silent")
		})
	}
}

// Microsoft never lists the adding. Nothing shows then that the lines from
// before the first notice are history, and a new one can be among them. So they
// are handed on, but not before the last of the two readings. The log says it.
func TestTheAddingIsNeverListed(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(50)
		q.pass(time.Second)
		q.happens(q.in("second", "new"))
		q.pass(5*time.Minute - 10*time.Second)
		q.want("before the last reading", "new")
		if strings.Contains(q.log.String(), "since when the account is in a chat") {
			t.Error("the log says too early that no event came")
		}
		q.pass(time.Hour)
		want := append([]string{"new"}, old(50)...)
		q.want("an hour later", want...)
		q.began = append(q.began, q.in("second", "silent"))
		q.pass(time.Second)
		q.happens(q.in("second", "next"))
		q.pass(25 * time.Hour)
		q.want("a day later", append(want, "silent", "next")...)
		if !strings.Contains(q.log.String(), "since when the account is in a chat") {
			t.Error("the log does not say that no event came")
		}
	})
}

// The same while the box was off: the first notice counts from when Microsoft
// sent it, and not from when the box came to read it.
func TestTheFirstNoticeWaitedForTheBox(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.stop()
		q.began = q.writes(20)
		q.pass(time.Second)
		q.happens(q.in("second", "new"))
		q.pass(time.Minute)
		q.began = append(q.began, q.in("second", "silent"))
		q.pass(10 * time.Minute)
		q.start()
		q.pass(time.Minute)
		q.want("a minute after the start", "new", "silent")
		q.pass(time.Hour)
		q.want("an hour after the start", append([]string{"new", "silent"}, old(20)...)...)
	})
}

// Microsoft refuses the list when the first line is announced, and never lists
// the adding. That line still counts from its notice on.
func TestTheFirstNoticeCountsAlsoWithoutAList(t *testing.T) {
	for _, closed := range []time.Duration{10 * time.Second, 4 * time.Minute} {
		inNewChats(t, func(q *quiet) {
			q.began = q.writes(50)
			q.pass(time.Second)
			q.fail, q.failCode = readNew, 404
			q.happens(q.in("second", "new"))
			q.pass(closed)
			q.fail = ""
			q.pass(2 * time.Minute) // the next reading, and not one more
			q.want("refused for "+closed.String()+", two minutes later", "new")
			q.pass(time.Hour)
			q.want("an hour later", append([]string{"new"}, old(50)...)...)
		})
	}
}

// The notices of the first two lines come in the wrong order, and Microsoft
// never lists the adding. Both were announced, so both are handed on.
func TestTheFirstNoticesChangePlaces(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(50)
		q.pass(time.Second)
		first := q.in("second", "first")
		q.pass(2 * time.Minute)
		q.happens(q.in("second", "second"))
		q.pass(time.Minute)
		q.happens(first)
		q.pass(time.Second)
		q.want("a second later", "second", "first")
		q.pass(25 * time.Hour)
		q.want("a day later", append([]string{"second", "first"}, old(50)...)...)
	})
}

// A line is written in the half second between the adding and its event, and
// Microsoft refuses the list when it is announced. By the time that the list
// opens, the event has been told too.
func TestALineJustBeforeTheEventOfTheAdding(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(50)
		q.pass(time.Second)
		q.fail, q.failCode = readNew, 403
		q.happens(q.in("second", "new"))
		q.pass(500 * time.Millisecond)
		q.happens(q.added("joined", all))
		q.pass(10 * time.Second)
		q.fail = ""
		q.pass(25 * time.Hour)
		q.want("a day later", "new")
	})
}

// The account was added while Microsoft sent nothing. The next look finds the
// chat, with the adding in its list.
func TestAddedWhileMicrosoftWasQuiet(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(5 * time.Minute)
		q.stop()
		old := q.writes(50)
		q.began = append(old, q.added("joined", all))
		q.pass(time.Minute)
		q.began = append(q.began, q.in("second", "new"))
		q.pass(time.Hour)
		q.start()
		q.pass(time.Hour)
		q.want("an hour after the start", "new")
	})
}

// The history is longer than what the box remembers of all chats together. It
// takes no place in that.
func TestAHistoryTakesNoPlaceInTheResults(t *testing.T) {
	f := setup(t)
	before := len(f.r.s.Results)
	for i := range 300 {
		m := f.message("old" + strconv.Itoa(i))
		m["createdDateTime"] = f.now.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		m["lastModifiedDateTime"], m["chatId"] = m["createdDateTime"], "second"
		f.began = append(f.began, m)
	}
	f.now = f.now.Add(time.Hour)
	q := &quiet{fixture: f}
	event := q.added("joined", all)
	f.began = append(f.began, event)
	f.notice(1, event, "created")
	f.poll()
	if n := len(f.r.s.Results) - before; n != 1 || len(f.sent) != 0 || len(f.r.s.Trail["second"].Seen) > 1 {
		t.Errorf("%d results more, %d lines at gc, %d versions kept for the chat", n, len(f.sent), len(f.r.s.Trail["second"].Seen))
	}
}

// The group is only minutes old when the account is added, and the adding is
// told or listed a little late. That it is young does not make it a chat that
// was made with the account in it, neither at once nor for a later like. When
// the event comes after the last reading, the old lines have been handed on, and
// a like on one of them is too.
func TestAYoungChatHasAHistoryToo(t *testing.T) {
	for _, late := range []time.Duration{0, time.Second, 2 * time.Minute, 20 * time.Minute} {
		inNewChats(t, func(q *quiet) {
			lines := q.writes(5)
			q.began = lines
			adding := q.added("joined", all)
			q.pass(time.Second)
			if late == 0 {
				q.happens(adding)
			}
			q.happens(q.in("second", "new"))
			q.pass(late)
			if late > 0 {
				q.happens(adding)
			}
			q.pass(time.Hour)
			q.likes(lines[2])
			q.pass(time.Hour)
			want := []string{"new"}
			if late > 5*time.Minute {
				want = append(append(want, old(5)...), "old2")
			}
			q.want("the adding told after "+late.String()+",", want...)
		})
	}
}

// After a removal the next adding is told late or never. The first new line
// that is announced says that the account is back: an edit of it is handed on,
// and so is a line without a notice, as soon as the adding is known. When it
// never is, that line comes after the last reading, with those of the absence.
func TestTheSecondAddingIsToldLate(t *testing.T) {
	for _, told := range []bool{true, false} {
		inNewChats(t, func(q *quiet) {
			q.happens(q.added("joined", q.now))
			q.happens(q.in("second", "1"))
			q.pass(10 * time.Minute)
			q.happens(q.membership("membersDeleted", "removed", nil, "self"))
			q.pass(time.Minute)
			q.began = append(q.began, q.writes(30)...)
			adding := q.added("again", all)
			q.pass(time.Second)
			silent := q.in("second", "silent")
			q.pass(time.Second)
			line := q.in("second", "new")
			q.began = append(q.began, silent)
			q.happens(line)
			q.pass(2 * time.Second)
			q.likes(line)
			q.pass(2 * time.Second)
			want := []string{"1", "new", "new"}
			if told {
				q.happens(adding)
			} else {
				want = append(want, old(30)...)
			}
			want = append(want, "silent")
			q.pass(time.Hour)
			q.began = append(q.began, q.in("second", "later"))
			q.pass(time.Second)
			q.happens(q.in("second", "last"))
			q.pass(25 * time.Hour)
			q.want("a day later", append(want, "later", "last")...)
		})
	}
}

// The adding is listed late, and before that the account is taken out again.
// What was written before the first notice stays history, also when it is added
// once more. When that adding is never listed, those lines come in the end.
func TestARemovalDoesNotOpenTheHistory(t *testing.T) {
	for _, listed := range []bool{true, false} {
		for _, refused := range []bool{false, true} {
			inNewChats(t, func(q *quiet) {
				q.began = q.writes(50)
				adding := q.added("joined", all)
				q.pass(time.Second)
				q.happens(q.in("second", "new"))
				q.pass(10 * time.Second)
				if refused {
					q.fail, q.failCode = readNew, 403
				}
				q.happens(q.membership("membersDeleted", "removed", nil, "self"))
				q.pass(time.Minute)
				if listed {
					q.began = append(q.began, adding)
				}
				q.want("after the removal", "new")
				q.pass(time.Hour)
				q.fail = ""
				q.happens(q.added("again", all))
				q.happens(q.in("second", "next"))
				q.pass(25 * time.Hour)
				want := []string{"new", "next"}
				if !listed {
					want = append(want, old(50)...)
				}
				got := q.arrived()
				for i, line := range want {
					want[i] = "teams:second/" + line
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("listed %v, refused %v: a day after the next adding gc had %v, want %v", listed, refused, got, want)
				}
			})
		}
	}
}

// A one-to-one chat's own event names both people, and says nothing about the
// moment at which the chat was made. Its opening line is older than the event.
func TestAnEventOfAOneToOneChatHidesNothing(t *testing.T) {
	const id = "19:one_two@unq.gbl.spaces"
	inNewChats(t, func(q *quiet) {
		line := q.in(id, "opening")
		q.pass(500 * time.Millisecond)
		event := q.membership("membersAdded", "joined", object{"visibleHistoryStartDateTime": all.Format(time.RFC3339Nano)}, "someone", "self")
		event["chatId"] = id
		q.happens(event)
		q.pass(time.Second)
		q.began = append(q.began, line)
		q.pass(10 * time.Minute)
		if got := q.arrived(); !slices.Equal(got, []string{"teams:" + id + "/opening"}) {
			t.Errorf("gc got %v", got)
		}
	})
}

// Microsoft refuses the chat for a while. A like on an old line in that time is
// no lost message, and it does not make the line a new one. It can be the very
// first notice of the chat, and the adding is listed a minute after the list
// opens.
func TestALikeWhileTheChatIsRefused(t *testing.T) {
	for _, first := range []bool{false, true} {
		inNewChats(t, func(q *quiet) {
			q.began = q.writes(50)
			adding := q.added("joined", all)
			if !first {
				q.happens(adding)
				q.pass(time.Hour)
			}
			q.fail, q.failCode = readNew, 403
			q.likes(q.began[1])
			q.pass(10 * time.Second)
			q.fail = ""
			q.pass(time.Minute)
			if first {
				q.began = append(q.began, adding)
			}
			q.pass(time.Hour)
			q.happens(q.in("second", "new"))
			q.pass(25 * time.Hour)
			q.want("a day later", "new")
		})
	}
}

// The very first notice is a like on an old line, and the adding is listed late
// or never. The like tells nothing about when the account was added.
func TestTheFirstNoticeIsALike(t *testing.T) {
	for _, listed := range []bool{true, false} {
		inNewChats(t, func(q *quiet) {
			q.began = q.writes(50)
			adding := q.added("joined", all)
			q.pass(time.Second)
			q.likes(q.began[10])
			q.pass(time.Minute)
			q.want("after the like")
			want := []string{"new"}
			if listed {
				q.began = append(q.began, adding)
			} else {
				want = append(want, slices.Delete(old(50), 10, 11)...)
				want = append(want, "old10")
			}
			q.happens(q.in("second", "new"))
			q.pass(25 * time.Hour)
			q.want("a day later", want...)
		})
	}
}

// Somebody likes or edits a line. That gives it a new time of change. On a line
// from before the account was added it stays history. On a later one it is
// handed on, as before.
func TestALikeOnAnOldLine(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		q.began = q.writes(3)
		q.happens(q.added("joined", all))
		later := q.in("second", "new")
		q.happens(later)
		q.pass(time.Hour)
		for _, line := range []object{q.began[1], later} {
			q.likes(line)
			q.pass(time.Minute)
		}
		q.want("after both likes", "new", "new")
	})
}

// A one-to-one chat has nobody added to it. Its opening line is handed on
// without a word about its members, and Microsoft is not asked for the chat.
func TestAOneToOneChatHasNoHistoryToKeepBack(t *testing.T) {
	const id = "19:one_two@unq.gbl.spaces"
	inNewChats(t, func(q *quiet) {
		line := q.begins(id, -200*time.Millisecond)
		q.began = append(q.began, line)
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, []string{"teams:" + id + "/2"}) || q.count("GET /v1.0/chats/"+id) != 0 {
			t.Errorf("gc got %v, asked %d times", got, q.count("GET /v1.0/chats/"+id))
		}
	})
}

// The state file is from the version before, which kept no word about when the
// account was in a chat. A chat that it knows goes on as before. When the event
// of an adding is the first that is told, its older lines still are the agent's.
func TestAChatOfAnOlderVersionGoesOn(t *testing.T) {
	inNewChats(t, func(q *quiet) {
		line := q.in("second", "1")
		q.happens(line)
		q.pass(10 * time.Minute)
		q.stop()
		data, err := os.ReadFile(q.r.path)
		must(t, err)
		var old map[string]any
		must(t, json.Unmarshal(data, &old))
		if _, ok := old["Stay"]; !ok {
			t.Error("no Stay in the state")
		}
		delete(old, "Stay")
		data, err = json.Marshal(old)
		must(t, err)
		must(t, os.WriteFile(q.r.path, data, 0600))
		silent := q.in("second", "2")
		q.pass(time.Second)
		q.began = append(q.began, silent)
		q.start()
		q.happens(q.in("second", "3"))
		q.pass(time.Hour)
		q.want("after the update", "1", "2", "3")
		q.happens(q.added("again", all))
		q.likes(line)
		q.pass(time.Hour)
		q.want("after the adding", "1", "2", "3", "1")
	})
}
