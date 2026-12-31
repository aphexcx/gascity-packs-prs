package inbound

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

// turn is a moment at which the account came into a chat or was taken out.
type turn struct {
	At    time.Time
	In    bool
	Guess bool // no event of the chat says it
}

// stay is what the box knows of the account's time in a chat. A chat's history
// can be shared with somebody who is added, and what was written before is not
// for the agent. Only the chat's own events make a line history.
type stay struct {
	Turns []turn // in their order. Before the first one the account was out
	Waits bool   // lines wait for the event of an adding
	// Ours has the lines that were handed on or announced as new, by message
	// id, with the time at which they were written. A later version of one is
	// handed on too, whatever the events say by then.
	Ours map[string]time.Time
}

// place says where a line lies in the account's time in the chat.
type place int

const (
	mine    place = iota // written while the account was in the chat
	unsure               // the account was out, and no event says when it came
	history              // written before an adding that an event tells
)

// atOnce is how far Microsoft's times for one adding lie apart at the most. On
// a test box, on 2026-12-31, a group was made with the account in it, and the
// event that says so came half a second after the chat.
const atOnce = time.Minute

// always is the turn of an account that is in a chat, nobody knows since when.
var always = turn{In: true, Guess: true}

// written is when a person wrote the line. A like or an edit does not move it.
func (m message) written() time.Time {
	if m.CreatedDateTime.IsZero() {
		return m.LastModifiedDateTime
	}
	return m.CreatedDateTime
}

// turn reads out of a chat's own event that the account was added or taken out.
func (m message) turn(me string) (t turn, ok bool) {
	var detail struct {
		Kind                        string `json:"@odata.type"`
		Members                     []struct{ ID string }
		VisibleHistoryStartDateTime time.Time
	}
	if json.Unmarshal(m.EventDetail, &detail) != nil ||
		!slices.ContainsFunc(detail.Members, func(one struct{ ID string }) bool { return strings.EqualFold(one.ID, me) }) {
		return t, false
	}
	t.At = m.written()
	switch strings.TrimPrefix(detail.Kind, "#microsoft.graph.") {
	case "membersAddedEventMessageDetail", "membersJoinedEventMessageDetail":
		t.In = true
		// In a chat that was made with the account in it, this is the moment
		// at which it was made. An opening line can lie before the event.
		if from := detail.VisibleHistoryStartDateTime; from.Before(t.At) && t.At.Sub(from) < atOnce {
			t.At = from
		}
	case "membersDeletedEventMessageDetail", "membersLeftEventMessageDetail":
	default:
		return t, false
	}
	return t, true
}

// stayed is what the box knew of a chat before this reading. The account is in
// a chat that the box has read before, and nobody is added to a chat of two.
func (r *Reader) stayed(chat string) stay {
	s, ok := r.s.Stay[chat]
	if !ok && (strings.HasSuffix(chat, "@unq.gbl.spaces") || !r.s.Cursor[chat].IsZero()) {
		s.Turns = []turn{always}
	}
	s.Turns = slices.Clone(s.Turns)
	s.Ours = maps.Clone(s.Ours)
	if s.Ours == nil {
		s.Ours = map[string]time.Time{}
	}
	return s
}

// next is the place of the first turn after that moment.
func (s stay) next(at time.Time) int {
	i := slices.IndexFunc(s.Turns, func(t turn) bool { return t.At.After(at) })
	if i < 0 {
		return len(s.Turns)
	}
	return i
}

// in says that the account was in the chat at that moment.
func (s stay) in(at time.Time) bool {
	i := s.next(at)
	return i > 0 && s.Turns[i-1].In
}

func (s stay) place(m message) place {
	at := m.written()
	if _, ok := s.Ours[m.ID]; ok || m.told || s.in(at) {
		return mine
	}
	// A new line can be stamped a little before the event of the adding. Its
	// notice and that event tell of one adding.
	coming := s.Turns[s.next(at):]
	for _, t := range coming {
		if !t.In || t.At.Sub(coming[0].At) >= atOnce {
			break
		}
		if !t.Guess {
			return history
		}
	}
	return unsure
}

// learn takes from these messages, in any order, what they say of the account's
// time in the chat.
func (s *stay) learn(me string, messages []message) {
	add := func(t turn) {
		if !slices.ContainsFunc(s.Turns, func(v turn) bool { return v.In == t.In && v.Guess == t.Guess && v.At.Equal(t.At) }) {
			s.Turns = slices.Insert(s.Turns, s.next(t.At), t)
		}
	}
	for _, m := range messages {
		if t, ok := m.turn(me); ok {
			add(t)
		}
	}
	// The notice of a new line goes to members alone. So the account was in
	// the chat by then, although no event says it yet.
	for _, m := range messages {
		if !m.told || m.event() {
			continue
		}
		at := m.written()
		s.Ours[m.ID] = at
		switch i := s.next(at); {
		case i > 0 && (s.Turns[i-1].In || at.Sub(s.Turns[i-1].At) < atOnce):
			// A line can still be announced to somebody who was just taken out.
			// It does not say that the account is back.
		case i < len(s.Turns) && s.Turns[i].In && !s.Turns[i].Guess && s.Turns[i].At.Sub(at) >= atOnce:
			// Long before an adding that is known, it speaks for itself alone.
		default:
			add(turn{At: at, In: true, Guess: true})
		}
	}
}

// waits says that a line needs an event that is not there.
func (s stay) waits(messages []message) bool {
	return slices.ContainsFunc(messages, func(m message) bool { return !m.event() && s.place(m) == unsure })
}

// giveUp takes the account to have been in the chat wherever a line needs an
// event that is not there. That stands, also when the event comes later.
func (s *stay) giveUp(messages []message) {
	for _, m := range messages {
		if m.event() || s.place(m) != unsure {
			continue
		}
		i, t := s.next(m.written()), always
		if i > 0 {
			t.At = s.Turns[i-1].At
		}
		s.Turns = slices.Insert(s.Turns, i, t)
	}
}
