package inbound

// A history bound that falls between the acts of a merged turn that gc
// refused (gp-e5w3). The bound takes away only the acts before it. The acts at
// or after it stay one turn under the turn's delivery: the same key, Created,
// attempts, retry state, fragment mark and raise marks. They are posted once,
// without the text of the acts taken away. An act is at or after the bound
// when Chat's time for it is: the time the history judge read when the act was
// recorded, or catch-up's queue's reading since (gchat/README.md, "Catch-up and
// restart recovery"). When the adapter recorded it does not decide. The between
// rows arrange the Fable read's probe P9 on packs pull request 135.
//
// The tests read the new record fields through JSON, so the file compiles
// against main's code for the red run.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
)

// mergedHeader is the first line of a merged turn (mergeActs in coalesce.go).
var mergedHeader = regexp.MustCompile(`^\[\d+ messages`)

type boundAct struct {
	id, text string
	at       time.Time // when the ledger recorded the act
	m        *api.Message
}

// holdActs records the acts of one room inside an 8 s window, a second apart.
// The owner of the turn they make is its last message creation in Chat's
// order. Layouts:
//
//	two_messages: body-002, body-003. The owner is the second act.
//	message_then_edit: body-002, then an edit of an older message (edit-007).
//	  The owner is the first act.
//	message_then_two_edits: body-002, edit-007, then an edit of another older
//	  message (edit-008). The owner is the first act.
//	three_acts: body-002, body-003, edit-007. The owner is the second.
//	three_messages: body-002, body-003, body-004. The owner is the third.
//	late_message: body-002, then body-003, which Chat dates 3 s before it
//	  was recorded (an event that came late). The owner is the first act.
//	edit_then_late_message: edit-007, then body-002, which Chat dates 3 s
//	  before it was recorded. The owner is the second act.
//	ahead_message: body-002, then body-003, which Chat dates 5 s after it was
//	  recorded (Chat's clock ahead). The owner is the second act.
//	ahead_middle_message: body-002, body-003 (Chat dates it 500 ms after it
//	  was recorded), body-004. The owner is the third act.
//	message_then_folded_message: body-002, then body-003 and its edit
//	  rev-003 (folded into it). The owner is the second act; its text is
//	  rev-003. The edit is not an act of the list.
//	folded_message_between: body-002, body-003 with its folded edit rev-003,
//	  body-004. The owner is the third act.
//	timeless_middle_message: body-002, body-003 with no resource time (Chat's
//	  time for it is then its event time, its recording), body-004. The owner
//	  is the third act.
//	late_middle_message: body-002, body-003 (Chat dates it 3 s before it was
//	  recorded), body-004. The owner is the third act.
//	ahead_folded_message: body-002, then body-003, which Chat dates 5 s after
//	  it was recorded, and its edit rev-003 (folded into it, recorded a second
//	  later). The owner is the second act; its text is rev-003.
func holdActs(t *testing.T, f *windowFixture, layout string) []boundAct {
	t.Helper()
	var acts []boundAct
	// held records one act; skew is Chat's time for it minus its recorded time.
	held := func(n int, kind, text string, skew time.Duration) *api.Message {
		t.Helper()
		f.now = f.now.Add(time.Second)
		m := f.send(t, n, kind, func(m *api.Message) {
			if kind == "message.updated" {
				m.Text, m.LastUpdateTime = text, f.now.Format(time.RFC3339Nano)
			}
			if skew != 0 {
				m.CreateTime = f.now.Add(skew).Format(time.RFC3339Nano)
			}
		})
		c := f.l.Changes[m.Name]
		if !isHeld(c) {
			t.Fatalf("%s is not held: %+v", m.Name, c)
		}
		acts = append(acts, boundAct{m.Name, text, c.Created, m})
		return m
	}
	// fold records an edit of first, folded into it; skew as for held.
	fold := func(first *api.Message, n int, text string, skew time.Duration) {
		t.Helper()
		f.now = f.now.Add(time.Second)
		edit := f.send(t, n, "message.updated", func(m *api.Message) {
			m.Text, m.LastUpdateTime = text, f.now.Add(skew).Format(time.RFC3339Nano)
			m.CreateTime = first.CreateTime
		})
		c := f.l.Changes[edit.Name+"#updated#"+edit.LastUpdateTime]
		if c == nil || c.Status != "committed" || c.Reason != "coalesced" || c.MemberOf != first.Name {
			t.Fatalf("the edit was not folded into its creation: %+v", c)
		}
	}
	const created, updated = "message.created", "message.updated"
	switch layout {
	case "two_messages", "three_acts", "three_messages":
		held(2, created, "body-002", 0)
		held(3, created, "body-003", 0)
		if layout == "three_messages" {
			held(4, created, "body-004", 0)
		}
		if layout == "three_acts" {
			held(7, updated, "edit-007", 0)
		}
	case "message_then_edit", "message_then_two_edits":
		held(2, created, "body-002", 0)
		held(7, updated, "edit-007", 0)
		if layout == "message_then_two_edits" {
			held(8, updated, "edit-008", 0)
		}
	case "late_message":
		held(2, created, "body-002", 0)
		held(3, created, "body-003", -3*time.Second)
	case "edit_then_late_message":
		held(7, updated, "edit-007", 0)
		held(2, created, "body-002", -3*time.Second)
	case "ahead_message":
		held(2, created, "body-002", 0)
		held(3, created, "body-003", 5*time.Second)
	case "ahead_middle_message":
		held(2, created, "body-002", 0)
		held(3, created, "body-003", 500*time.Millisecond)
		held(4, created, "body-004", 0)
	case "message_then_folded_message":
		held(2, created, "body-002", 0)
		fold(held(3, created, "rev-003", 0), 3, "rev-003", 0)
	case "folded_message_between":
		held(2, created, "body-002", 0)
		fold(held(3, created, "rev-003", 0), 3, "rev-003", 0)
		held(4, created, "body-004", 0)
	case "timeless_middle_message":
		held(2, created, "body-002", 0)
		f.now = f.now.Add(time.Second)
		m := f.send(t, 3, created, func(m *api.Message) { m.CreateTime = "" })
		acts = append(acts, boundAct{m.Name, "body-003", f.l.Changes[m.Name].Created, m})
		held(4, created, "body-004", 0)
	case "late_middle_message":
		held(2, created, "body-002", 0)
		held(3, created, "body-003", -3*time.Second)
		held(4, created, "body-004", 0)
	case "ahead_folded_message":
		held(2, created, "body-002", 0)
		fold(held(3, created, "rev-003", 5*time.Second), 3, "rev-003", 5*time.Second)
	default:
		t.Fatalf("unknown layout %q", layout)
	}
	return acts
}

// refusedTurn freezes the held acts into one merged turn at the window's end.
// gc answers "failed" to the turn's four POSTs.
func refusedTurn(t *testing.T, layout string, restart bool) (*windowFixture, []boundAct) {
	t.Helper()
	f := windowSetup(t, "8s")
	if restart {
		f.disk()
	}
	acts := holdActs(t, f, layout)
	f.gc.Script = []wire.Delivery{{Status: "failed"}, {Status: "failed"}, {Status: "failed"}, {Status: "failed"}}
	f.now = f.now.Add(9 * time.Second)
	_ = f.p.Poll(context.Background())
	owner := boundOwner(f.l)
	if owner == nil || len(owner.Members) != len(acts) || owner.Status != "intent" || owner.Reason != reasonRetry || owner.Attempts != firstPOSTs {
		t.Fatalf("the acts were not frozen into one refused turn: %+v", owner)
	}
	if restart {
		l, err := ledger.Load(f.opts.LedgerPath, true)
		if err != nil {
			t.Fatal(err)
		}
		f.l, f.opts.Ledger = l, l
		if f.p, err = New(f.opts); err != nil {
			t.Fatal(err)
		}
	}
	return f, acts
}

func boundOwner(l *ledger.Ledger) *ledger.ChangeState {
	for _, c := range l.Changes {
		if len(c.Members) > 0 {
			return c
		}
	}
	return nil
}

// installBound is what catch-up does when it installs a bound: a bound for
// the room and, under the ledger lock in the same save, the queue's verdict
// on any queued acts (as at a start) and RetireSpaceHistory.
func installBound(f *windowFixture, at time.Time, queued ...puller.Change) {
	f.opts.LedgerMu.Lock()
	defer f.opts.LedgerMu.Unlock()
	f.l.HistoryFloor = at
	for _, c := range queued {
		RetireQueuedHistory(f.l, f.opts.Config, c)
		RetainHistorySkip(f.l, f.opts.Config, c, f.now, HistorySpeaker(f.l, f.opts.Config, c), true, f.l.IdentityUserID)
	}
	RetireSpaceHistory(f.l, f.opts.Config, space, nil)
}

// boundRetired finds the record a retirement leaves for an act: under the
// act's own key for a message's creation, under a history key otherwise.
func boundRetired(l *ledger.Ledger, id string) *ledger.ChangeState {
	for key, c := range l.Changes {
		if (key == id || strings.HasPrefix(key, id+"#history#")) && c.Status == "committed" && c.Reason == "local" && c.Cause == "before_history_floor" {
			return c
		}
	}
	return nil
}

// field reads one saved field of a record as the state file has it.
func field(t *testing.T, c *ledger.ChangeState, key string) any {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields[key]
}

// asWrittenByMain drops the keys this change adds from every record, as in a
// state file that main's adapter wrote.
func asWrittenByMain(t *testing.T, l *ledger.Ledger) {
	t.Helper()
	for id, c := range l.Changes {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err = json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "history_at")
		delete(fields, "acts_revision")
		if raw, err = json.Marshal(fields); err != nil {
			t.Fatal(err)
		}
		var old ledger.ChangeState
		if err = json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		*l.Changes[id] = old
	}
}

func TestHistoryBoundAcrossARefusedMergedTurn(t *testing.T) {
	type row struct {
		name    string
		layout  string
		restart bool
		// The bound, from the recorded times of the acts.
		bound func(acts []boundAct) time.Time
		// before runs after the refusal and before the bound.
		before func(t *testing.T, f *windowFixture, acts []boundAct)
		// queued: catch-up's queue's own reading of acts, at the bound.
		queued  func(f *windowFixture, acts []boundAct) []puller.Change
		retired []int // indexes of the acts the bound retires
		// withdrawn: acts their author deleted. Their record is not judged
		// here; their text must never be posted.
		withdrawn []int
		posted    []int // indexes of the acts posted, once each, after the bound
		// texts: other texts, with the times each is posted after the bound.
		texts  map[string]int
		turns  int // turns posted after the bound
		merged int // of them, turns with a merged header
		// carrier is the index of the act whose key the turn's delivery has
		// after the bound, or -1 when no delivery is left.
		carrier int
		after   func(t *testing.T, f *windowFixture, acts []boundAct)
	}
	at := func(i int, d time.Duration) func([]boundAct) time.Time {
		return func(acts []boundAct) time.Time { return acts[i].at.Add(d) }
	}
	deleteBefore := func(i, owner, members int) func(*testing.T, *windowFixture, []boundAct) {
		return func(t *testing.T, f *windowFixture, acts []boundAct) {
			f.now = f.now.Add(time.Second)
			f.handle(t, event("deleted", "message.deleted", acts[i].m))
			o := boundOwner(f.l)
			if o == nil || o.ID != acts[owner].id || len(o.Members) != members || !o.Created.Equal(acts[0].at) {
				t.Fatalf("the refresh did not leave %d acts under %s: %+v", members, acts[owner].id, o)
			}
		}
	}
	rows := []row{
		// The bound is before the first act. Nothing is retired, and the
		// turn is posted whole.
		{name: "before_the_first_act", layout: "two_messages", bound: at(0, -time.Second), posted: []int{0, 1}, turns: 1, merged: 1, carrier: 1},
		// The bound is at the first act's time. That act is not before it.
		{name: "at_the_first_act", layout: "two_messages", bound: at(0, 0), posted: []int{0, 1}, turns: 1, merged: 1, carrier: 1},
		// Between the acts: the first is retired and the second, the owner,
		// is posted alone under the turn's delivery. At main the owner,
		// judged by the turn's time, was retired as well and never posted.
		{name: "between_the_acts", layout: "two_messages", bound: at(0, 500*time.Millisecond), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1},
		// Probe P9: the bound is at the second act's time.
		{name: "at_the_second_act", layout: "two_messages", bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1},
		// The bound is after the last act. Every act is retired.
		{name: "after_the_last_act", layout: "two_messages", bound: at(1, time.Second), retired: []int{0, 1}, carrier: -1},
		// The owner is the first act and is retired. The later act carries
		// the delivery on, with its attempts, Created and marks. At main it
		// went with its owner and was never posted.
		{name: "owner_before_the_bound", layout: "message_then_edit", bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1},
		// The same with two later acts: they stay one merged turn, carried on
		// by the latest of them.
		{name: "owner_before_the_bound_two_kept", layout: "message_then_two_edits", bound: at(1, 0), retired: []int{0}, posted: []int{1, 2}, turns: 1, merged: 1, carrier: 2},
		// The adapter restarts between the refusal and the bound. Chat's
		// times for the acts survive the state file.
		{name: "restart_between_the_refusal_and_the_bound", layout: "two_messages", restart: true, bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1},
		// A state file written by main has no Chat time saved with an act.
		// Every act of the turn is then treated as at main: retired with the
		// turn, whose Created is before the bound.
		{name: "state_file_written_by_main", layout: "two_messages", bound: at(1, 0), retired: []int{0, 1}, carrier: -1,
			before: func(t *testing.T, f *windowFixture, _ []boundAct) { asWrittenByMain(t, f.l) }},
		// Two acts after the bound stay one merged turn.
		{name: "two_acts_after_the_bound", layout: "three_acts", bound: at(1, 0), retired: []int{0}, posted: []int{1, 2}, turns: 1, merged: 1, carrier: 1},
		// The last act was deleted after the refusal, so the refresh moved the
		// turn to the act before it. The deletion is an act after the bound:
		// its notice is the second turn.
		{name: "refreshed_to_a_later_owner", layout: "three_messages", bound: at(1, 0), retired: []int{0}, withdrawn: []int{2}, posted: []int{1}, turns: 2, carrier: 1,
			before: deleteBefore(2, 1, 2)},
		// The owner was recorded at the bound, but Chat dates it before the
		// bound: it is history, as the README's act-time rule says. With no
		// act Chat dates at or after the bound, the turn is retired whole.
		{name: "owner_chat_dates_before_the_bound", layout: "edit_then_late_message", bound: at(1, 0), retired: []int{0, 1}, carrier: -1},
		// The same late act becomes the turn's owner when the refresh takes
		// out the owner that was deleted. It is history too.
		{name: "refreshed_to_an_owner_chat_dates_before_the_bound", layout: "late_message", bound: at(1, 0), withdrawn: []int{0}, retired: []int{1}, turns: 1, carrier: -1,
			before: deleteBefore(0, 1, 1)},
		// The owner was recorded before the bound, though Chat dates it after
		// it (Chat's clock ahead). Chat's time decides: it is kept.
		{name: "owner_chat_dates_after_the_bound", layout: "ahead_message", bound: at(1, time.Second), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1},
		// The same, when that act becomes the owner after the refresh takes
		// out the deleted owner.
		{name: "refreshed_to_an_owner_chat_dates_after_the_bound", layout: "ahead_middle_message", bound: at(1, 250*time.Millisecond), retired: []int{0}, withdrawn: []int{2}, posted: []int{1}, turns: 2, carrier: 1,
			before: deleteBefore(2, 1, 2)},
		// The first act was deleted after the refusal, so the refresh took it
		// out of the turn. Every act left in it is after the bound, and the
		// turn is posted whole. The deletion's notice is the second turn.
		{name: "first_act_deleted_after_the_refusal", layout: "three_messages", bound: at(1, 0), withdrawn: []int{0}, posted: []int{1, 2}, turns: 2, merged: 1, carrier: 2,
			before: deleteBefore(0, 2, 2)},
		// The first act was edited after the refusal, so the refresh rebuilt
		// the turn with the new text. The first act is still Chat's act before
		// the bound and is taken away. The edit is an act after the bound and
		// is posted on its own.
		{name: "edit_of_the_first_act_after_the_refusal", layout: "three_messages", bound: at(1, 0), retired: []int{0}, posted: []int{1, 2}, texts: map[string]int{"rev-002": 1}, turns: 2, merged: 1, carrier: 2,
			before: func(t *testing.T, f *windowFixture, acts []boundAct) {
				f.now = f.now.Add(time.Second)
				m := *acts[0].m
				m.Text, m.LastUpdateTime = "rev-002", f.now.Format(time.RFC3339Nano)
				f.handle(t, event("edited", "message.updated", &m))
				owner := boundOwner(f.l)
				if owner == nil || owner.ID != acts[2].id || len(owner.Members) != 3 || !strings.Contains(owner.Event, "rev-002") {
					t.Fatalf("the refresh did not rebuild the turn under %s: %+v", acts[2].id, owner)
				}
			}},
		// The kept owner carries an edit folded into it. It stays the owner of
		// a turn of one, with hold's kind for such a creation.
		{name: "kept_owner_carries_its_fold", layout: "message_then_folded_message", bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1,
			after: func(t *testing.T, f *windowFixture, acts []boundAct) {
				if c := f.l.Changes[acts[1].id]; c == nil || c.Kind != "coalesced" || c.OriginalKind() != "message.created" || len(c.Members) != 1 {
					t.Errorf("the kept owner lost its fold's kind or its turn: %+v", c)
				}
			}},
		// A kept member carries a folded edit. Its folded text is posted once.
		{name: "kept_member_carries_its_fold", layout: "folded_message_between", bound: at(1, 0), withdrawn: []int{0}, posted: []int{1, 2}, turns: 2, merged: 1, carrier: 2,
			before: deleteBefore(0, 2, 2)},
		// A fragment of the turn is in a terminal ("partial"). The kept act
		// stays under the delivery with the fragment mark and its attempts,
		// so the delivery keeps its bound on POSTs.
		{name: "fragment_in_a_terminal", layout: "two_messages", bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1,
			before: func(t *testing.T, f *windowFixture, _ []boundAct) {
				owner := boundOwner(f.l)
				owner.Fragment, owner.Attempts = true, 1
			}},
		// The turn was frozen but not POSTed yet (as one waiting behind an
		// earlier message of the room). It is looked into as a refused turn
		// is: no POST of it could have landed.
		{name: "frozen_turn_never_posted", layout: "two_messages", bound: at(1, 0), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1,
			before: func(t *testing.T, f *windowFixture, _ []boundAct) {
				owner := boundOwner(f.l)
				owner.Attempts, owner.Reason, owner.Cause = 0, "", ""
				owner.NextAttempt, owner.Posted = time.Time{}, time.Time{}
			}},
		// A POST of the turn may have landed: its answer never came. The
		// turn is not looked into. It is retired as before, into an
		// operator's notice, and none of its text is posted or kept for a
		// replay.
		{name: "post_may_have_landed", layout: "two_messages", bound: at(1, 0), retired: []int{0}, carrier: -1,
			before: func(t *testing.T, f *windowFixture, _ []boundAct) {
				boundOwner(f.l).Reason = ""
			},
			after: func(t *testing.T, f *windowFixture, acts []boundAct) {
				c := f.l.Changes[acts[1].id]
				if c == nil || c.Status != "unresolved" || c.Reason != "interrupted POST; delivery unknown" {
					t.Errorf("the owner whose POST may have landed is not an operator's notice: %+v", c)
					return
				}
				for _, a := range acts {
					if strings.Contains(c.Event, a.text) || strings.Contains(c.OriginalEvent(), a.text) {
						t.Errorf("the notice keeps %q for a replay", a.text)
					}
				}
			}},
		// The middle act was recorded after the bound, but Chat dates it
		// before: it leaves the turn and is retired, though its recording is
		// after the bound. The last act is posted alone.
		{name: "late_member_recorded_after_the_bound", layout: "late_middle_message", bound: at(0, 500*time.Millisecond), retired: []int{0, 1}, posted: []int{2}, turns: 1, carrier: 2},
		// Unchanged, and open (the mayor's ruling): a turn first recorded at
		// or after the bound is not looked into, even when Chat dates one of
		// its acts before the bound. It is posted whole, as at main.
		{name: "whole_turn_after_the_bound_with_a_late_act", layout: "late_message", bound: at(0, -500*time.Millisecond), posted: []int{0, 1}, turns: 1, merged: 1, carrier: 0},
		// The kept owner's folded edit was recorded before the bound, while
		// Chat dates the owner after it. The edit goes with its creation: it
		// is not retired, and its text is posted once with the owner.
		{name: "kept_owner_with_a_fold_recorded_before_the_bound", layout: "ahead_folded_message", bound: at(1, 1500*time.Millisecond), retired: []int{0}, posted: []int{1}, turns: 1, carrier: 1,
			after: func(t *testing.T, f *windowFixture, acts []boundAct) {
				for key, c := range f.l.Changes {
					if strings.HasPrefix(key, acts[1].id+"#updated#") && c.Cause == "before_history_floor" {
						t.Errorf("the kept owner's folded edit was retired: %s", key)
					}
				}
			}},
		// The middle act came live without its resource time, so the live
		// judge saved its event time, after the bound. Catch-up's queue then
		// reads Chat's creation time for it, before the bound, at a start
		// (Codex round 2 finding 2). The queue's reading supersedes the live
		// one: the act is taken away and only the last act is posted.
		{name: "queue_reading_supersedes_the_live_one", layout: "timeless_middle_message", bound: at(0, 500*time.Millisecond), retired: []int{0, 1}, posted: []int{2}, turns: 1, carrier: 2,
			queued: func(f *windowFixture, acts []boundAct) []puller.Change {
				m := *acts[1].m
				m.CreateTime = acts[0].at.Add(250 * time.Millisecond).Format(time.RFC3339Nano)
				return []puller.Change{{Kind: "message.created", Space: space, Message: &m, EventTime: acts[1].at}}
			}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f, acts := refusedTurn(t, r.layout, r.restart)
			if r.before != nil {
				r.before(t, f, acts)
			}
			before := *boundOwner(f.l)
			posted := len(f.gc.Inbound())
			var queued []puller.Change
			if r.queued != nil {
				queued = r.queued(f, acts)
			}
			installBound(f, r.bound(acts), queued...)
			retired, want, withdrawn := map[int]bool{}, map[int]bool{}, map[int]bool{}
			for _, i := range r.retired {
				retired[i] = true
			}
			for _, i := range r.withdrawn {
				withdrawn[i] = true
			}
			for _, i := range r.posted {
				want[i] = true
			}
			for i, a := range acts {
				c := boundRetired(f.l, a.id)
				if withdrawn[i] {
					continue
				}
				if retired[i] && c == nil {
					t.Errorf("%s, recorded %s, before the bound: not retired", a.id, a.at.Format("15:04:05.000"))
				}
				if !retired[i] && c != nil {
					t.Errorf("%s, recorded %s, at or after the bound: retired", a.id, a.at.Format("15:04:05.000"))
				}
				if c != nil && strings.Contains(c.Event, a.text) {
					t.Errorf("%s: the retired record keeps its text", a.id)
				}
			}
			// The delivery: the same Created, attempts, retry state, fragment
			// mark and raise marks. Its revision rises when acts left it.
			if r.carrier >= 0 {
				d := f.l.Changes[acts[r.carrier].id]
				switch {
				case d == nil || d.Status != "intent" || len(d.Members) != len(r.posted):
					t.Errorf("%s does not carry the turn's delivery for %d acts: %+v", acts[r.carrier].id, len(r.posted), d)
				case !d.Created.Equal(before.Created) || d.Attempts != before.Attempts || !d.NextAttempt.Equal(before.NextAttempt) ||
					d.Reason != before.Reason || d.Cause != before.Cause || d.Fragment != before.Fragment || !d.Posted.Equal(before.Posted) ||
					!d.Raised.Equal(before.Raised) || !d.RaisedEnd.Equal(before.RaisedEnd):
					t.Errorf("the delivery changed:\n before %+v\n after  %+v", before, *d)
				default:
					for _, i := range r.posted {
						m := f.l.Changes[acts[i].id]
						if !slices.Contains(d.Members, acts[i].id) || (m != d && (m == nil || m.MemberOf != d.ID)) {
							t.Errorf("%s is not a member of the delivery %s: %+v", acts[i].id, d.ID, m)
						}
					}
					revision := 0.0
					if len(r.retired) > 0 {
						revision = 1
					}
					if got, _ := field(t, d, "acts_revision").(float64); got != revision {
						t.Errorf("acts_revision=%v, want %v", got, revision)
					}
				}
			}
			for pass := 0; pass < 3; pass++ {
				f.now = f.now.Add(time.Minute)
				if err := f.p.Poll(context.Background()); err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
			}
			turns := f.gc.Inbound()[posted:]
			var lines []string
			merged := 0
			for _, w := range turns {
				lines = append(lines, fmt.Sprintf("%s: %q", w.ProviderMessageID, w.Text))
				if mergedHeader.MatchString(w.Text) {
					merged++
				}
			}
			if len(turns) != r.turns || merged != r.merged {
				t.Errorf("turns after the bound=%d (merged %d), want %d (merged %d): %v", len(turns), merged, r.turns, r.merged, lines)
			}
			for i, a := range acts {
				n := 0
				for _, w := range turns {
					n += strings.Count(w.Text, a.text)
					if want[i] && strings.Contains(w.Text, a.text) && r.carrier >= 0 && w.ProviderMessageID != acts[r.carrier].id {
						t.Errorf("%q was posted under %s, not the turn's delivery %s", a.text, w.ProviderMessageID, acts[r.carrier].id)
					}
				}
				switch {
				case want[i] && n != 1:
					t.Errorf("%q was posted %d times, want once: %v", a.text, n, lines)
				case !want[i] && n != 0:
					t.Errorf("%q was posted %d times, want none: %v", a.text, n, lines)
				}
			}
			for text, times := range r.texts {
				n := 0
				for _, w := range turns {
					n += strings.Count(w.Text, text)
				}
				if n != times {
					t.Errorf("%q was posted %d times, want %d: %v", text, n, times, lines)
				}
			}
			if r.after != nil {
				r.after(t, f, acts)
			}
		})
	}
}

// A pass that read the turn before the bound took acts away from it must not
// POST the old text. The bound lands while the pass waits between its POSTs.
func TestHistoryBoundStopsAPassThatReadTheTurnBefore(t *testing.T) {
	f := windowSetup(t, "8s")
	acts := holdActs(t, f, "two_messages")
	f.gc.Script = []wire.Delivery{{Status: "failed"}}
	bounded := false
	f.p.wait = func(context.Context, time.Duration) error {
		if !bounded {
			bounded = true
			installBound(f, acts[1].at)
		}
		return nil
	}
	f.now = f.now.Add(9 * time.Second)
	_ = f.p.Poll(context.Background())
	if !bounded || len(f.gc.Inbound()) < 1 {
		t.Fatalf("the turn was not POSTed and refused before the bound: posts=%d", len(f.gc.Inbound()))
	}
	for pass := 0; pass < 3; pass++ {
		f.now = f.now.Add(time.Minute)
		if err := f.p.Poll(context.Background()); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	turns := f.gc.Inbound()[1:]
	var lines []string
	old, kept := 0, 0
	for _, w := range turns {
		lines = append(lines, fmt.Sprintf("%s: %q", w.ProviderMessageID, w.Text))
		old += strings.Count(w.Text, acts[0].text)
		kept += strings.Count(w.Text, acts[1].text)
	}
	if old != 0 || kept != 1 || len(turns) != 1 {
		t.Errorf("after the bound: %q posted %d times (want 0), %q %d times (want 1): %v", acts[0].text, old, acts[1].text, kept, lines)
	}
}

// A waiting mail for the turn is in flight when its delivery moves to another
// act. The mark the sent mail leaves goes to that act as well: no second
// waiting mail for the one delivery. Rows:
//
//	carrier_still_waiting: the bound takes the owner away.
//	carrier_pending: the same, and a pass POSTs the carrier's turn, which gc
//	  answers "pending", before the mail returns.
//	refresh_moves_the_turn: no bound; the owner's message is deleted and the
//	  refresh moves the turn to the act before it.
func TestHistoryBoundDuringAWaitingMail(t *testing.T) {
	for _, name := range []string{"carrier_still_waiting", "carrier_pending", "refresh_moves_the_turn"} {
		t.Run(name, func(t *testing.T) {
			layout, owner, carrier := "message_then_edit", 0, 1
			if name == "refresh_moves_the_turn" {
				layout, owner, carrier = "three_messages", 2, 1
			}
			f, acts := refusedTurn(t, layout, false)
			f.gc.Script = make([]wire.Delivery, 40)
			for i := range f.gc.Script {
				f.gc.Script[i] = wire.Delivery{Status: "failed"}
			}
			moved := false
			f.opts.Raise = func(ctx context.Context, r Raise) error {
				f.mails = append(f.mails, r)
				if moved || r.ID != acts[owner].id || r.Ended {
					return nil
				}
				moved = true
				switch name {
				case "refresh_moves_the_turn":
					f.now = f.now.Add(time.Second)
					f.handle(t, event("deleted", "message.deleted", acts[owner].m))
				case "carrier_pending":
					installBound(f, acts[carrier].at)
					f.gc.Script, f.gc.NextDelivery = nil, "pending"
					f.now = f.now.Add(time.Second)
					_ = f.p.Pass(ctx)
					if d := f.l.Changes[acts[carrier].id]; d == nil || d.Status != "pending" {
						t.Fatalf("the carrier's turn is not pending inside the mail: %+v", d)
					}
				default:
					installBound(f, acts[carrier].at)
				}
				return nil
			}
			var err error
			if f.p, err = New(f.opts); err != nil {
				t.Fatal(err)
			}
			f.now = f.now.Add(3 * time.Minute)
			_ = f.p.Poll(context.Background())
			f.p.RaiseDue(context.Background())
			if !moved {
				t.Fatalf("no waiting mail for the refused turn before it moved: mails=%d", len(f.mails))
			}
			for pass := 0; pass < 3; pass++ {
				f.now = f.now.Add(3 * time.Minute)
				_ = f.p.Poll(context.Background())
				f.p.RaiseDue(context.Background())
			}
			var waiting []string
			for _, r := range f.mails {
				if !r.Ended {
					waiting = append(waiting, r.ID)
				}
			}
			if d := f.l.Changes[acts[carrier].id]; d == nil || len(d.Members) == 0 || d.Raised.IsZero() {
				t.Errorf("the act that carries the delivery has no waiting mark: %+v", d)
			}
			if len(waiting) != 1 {
				t.Errorf("waiting mails for the one delivery=%d, want 1: %v", len(waiting), waiting)
			}
		})
	}
}

// A waiting mail was sent for the turn before the bound took its owner away.
// The act that carries the delivery on keeps the mark: no second waiting mail.
func TestHistoryBoundKeepsTheTurnsWaitingMail(t *testing.T) {
	f, acts := refusedTurn(t, "message_then_edit", false)
	f.gc.Script = make([]wire.Delivery, 20)
	for i := range f.gc.Script {
		f.gc.Script[i] = wire.Delivery{Status: "failed"}
	}
	waiting := func() int {
		n := 0
		for _, r := range f.mails {
			if !r.Ended {
				n++
			}
		}
		return n
	}
	f.now = f.now.Add(3 * time.Minute)
	_ = f.p.Poll(context.Background())
	f.p.RaiseDue(context.Background())
	if waiting() != 1 || f.l.Changes[acts[0].id].Raised.IsZero() {
		t.Fatalf("no waiting mail for the refused turn before the bound: mails=%d", len(f.mails))
	}
	installBound(f, acts[1].at)
	for pass := 0; pass < 3; pass++ {
		f.now = f.now.Add(3 * time.Minute)
		_ = f.p.Poll(context.Background())
		f.p.RaiseDue(context.Background())
	}
	if d := f.l.Changes[acts[1].id]; d == nil || len(d.Members) == 0 || d.Raised.IsZero() {
		t.Errorf("the act that carries the delivery has no waiting mark: %+v", d)
	}
	if waiting() != 1 {
		t.Errorf("waiting mails=%d, want 1", waiting())
	}
}
