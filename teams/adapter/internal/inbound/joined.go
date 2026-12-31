package inbound

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"
)

// turn is a moment at which the account came into a chat or was taken out.
type turn struct {
	At time.Time
	In bool
}

// stay is what the box knows of the account's time in a chat. A chat's
// history can be shared with somebody who is added, and what was written
// before is not for the agent.
type stay struct {
	Turns []turn    // as the chat's events and its notices tell them, in their order
	Since time.Time // the first notice of a chat that was new to the box: by then the account was in it
	Open  bool      // Microsoft may still list the event of the adding
}

// atOnce is how far Microsoft's times for one adding lie apart at the most. On
// a test box, on 2026-12-31, a group was made with the account in it, and the
// event that says so came half a second after the chat.
const atOnce = time.Minute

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

// met begins the stay in a chat that is new to the box. The notice can be of a
// like on a line that is years old, so the time of change counts.
func (r *Reader) met(chat string, live []message) {
	if oneToOne(chat) {
		return // nobody is added to one
	}
	first := r.now()
	for _, m := range live {
		if at := m.LastModifiedDateTime; !at.IsZero() && at.Before(first) {
			first = at
		}
	}
	r.s.Stay[chat] = stay{Turns: r.s.Stay[chat].Turns, Since: first, Open: true}
}

// next is the place of the first turn after that moment.
func (s stay) next(at time.Time) int {
	i := slices.IndexFunc(s.Turns, func(t turn) bool { return t.At.After(at) })
	if i < 0 {
		return len(s.Turns)
	}
	return i
}

// history says that a line was written while the account was not in the chat,
// or that an event is from such a time.
func (s stay) history(m message) bool {
	at := m.written()
	if i := s.next(at); i > 0 {
		// A line can still be announced to somebody who was just taken out. It
		// is handed on, and it does not say that the account is back.
		last := s.Turns[i-1]
		return !last.In && !(m.change == "created" && at.Sub(last.At) < atOnce)
	}
	came := s.Since
	if len(s.Turns) > 0 && s.Turns[0].In && (came.IsZero() || s.Turns[0].At.Before(came)) {
		came = s.Turns[0].At
	}
	return at.Before(came)
}

// learn takes from these messages, the oldest first, what they say of the
// account's time in the chat.
func (r *Reader) learn(chat string, messages []message) {
	if oneToOne(chat) {
		return
	}
	s := r.s.Stay[chat]
	s.Turns = slices.Clone(s.Turns)
	add := func(t turn) {
		if !slices.ContainsFunc(s.Turns, func(v turn) bool { return v.In == t.In && v.At.Equal(t.At) }) {
			s.Turns = slices.Insert(s.Turns, s.next(t.At), t)
		}
	}
	for _, m := range messages {
		if t, ok := m.turn(r.me); ok {
			add(t)
		}
	}
	// The notice of a new line goes to members alone. So the account was in
	// the chat, although the event is stamped a little later or is not known.
	for _, m := range messages {
		if m.change != "created" || m.event() || !s.history(m) {
			continue
		}
		at := m.written()
		switch i := s.next(at); {
		case i < len(s.Turns) && s.Turns[i].In && s.Turns[i].At.Sub(at) >= atOnce:
			// Told as new long before the account came. The event counts.
		case i == 0:
			s.Since = at
		default:
			add(turn{At: at, In: true})
		}
	}
	if len(s.Turns) > 0 || !s.Since.IsZero() {
		r.s.Stay[chat] = s
	}
}

// open says that lines from before the first notice of a new chat have to wait
// for the event of the adding. Microsoft can list it later than the lines, so
// they wait for the two readings of a new chat. A chat that was made at the
// time of its first notice was made with the account in it. After the last
// reading the first notice counts.
func (r *Reader) open(ctx context.Context, chat string, all []message) (bool, error) {
	s, left := r.s.Stay[chat], len(r.s.Again[chat])
	if !s.Open || len(s.Turns) > 0 || !slices.ContainsFunc(all, func(m message) bool { return !m.event() && s.history(m) }) {
		return false, nil
	}
	if left == len(readAgain) {
		return true, nil
	}
	// New lines and their acks stand behind this look, so it gets ten seconds.
	var made struct{ CreatedDateTime time.Time }
	look, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := readResource(look, func() error {
		return r.graph(look, "GET", "chats/"+url.PathEscape(chat), nil, &made)
	}); err != nil {
		return true, ctx.Err()
	}
	switch {
	case !made.CreatedDateTime.Before(s.Since.Add(-atOnce)):
		s.Since = time.Time{}
	case left > 0:
		return true, nil
	default:
		r.log.Warn("Teams does not say since when the account is in a chat; lines from before its first notice are passed over")
	}
	s.Open = false
	r.s.Stay[chat] = s
	return false, nil
}

// oneToOne says that a chat is between two people.
func oneToOne(chat string) bool { return strings.HasSuffix(chat, "@unq.gbl.spaces") }
