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
	Turns []turn    // in their order
	First time.Time // the first notice of a chat that was new to the box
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

// learn adds what these messages say of the account's time in the chat.
func (r *Reader) learn(chat string, messages []message) {
	s := r.s.Stay[chat]
	turns := slices.Clone(s.Turns)
	for _, m := range messages {
		t, ok := m.turn(r.me)
		if ok && !slices.ContainsFunc(turns, func(v turn) bool { return v.In == t.In && v.At.Equal(t.At) }) {
			turns = append(turns, t)
		}
	}
	if len(turns) > len(s.Turns) {
		slices.SortStableFunc(turns, func(a, b turn) int { return a.At.Compare(b.At) })
		s.Turns = turns
		r.s.Stay[chat] = s
	}
}

// history says that a line was written while the account was not in the chat,
// or that an event is from such a time.
func (s stay) history(m message) bool {
	at := m.written()
	next := 0
	for next < len(s.Turns) && !s.Turns[next].At.After(at) {
		next++
	}
	if next > 0 && s.Turns[next-1].In || next == 0 && (len(s.Turns) == 0 || !s.Turns[0].In) {
		return false
	}
	// By the events the account was not in it. But the notice of a new line
	// goes to members alone, and the event can be stamped or listed after it.
	announced := m.change == "created" && (next == len(s.Turns) || s.Turns[next].At.Sub(at) < atOnce)
	return !announced
}

// met keeps the moment of a new chat's first notice. The time of change is the
// one to take: the notice can be of a like on a line that is years old.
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
	r.s.Stay[chat] = stay{Turns: r.s.Stay[chat].Turns, First: first}
}

// waiting names the lines that nothing announced, in a chat that is new to the
// box, while nothing says since when the account is in it. Microsoft can list
// the event later than the lines, so they wait for one of the two readings of
// a new chat. After the last one the first notice counts.
func (r *Reader) waiting(ctx context.Context, chat string, all []message, announced map[string]bool) (map[string]bool, error) {
	s := r.s.Stay[chat]
	if len(s.Turns) > 0 || s.First.IsZero() {
		return nil, nil
	}
	lines := map[string]bool{}
	for _, m := range all {
		if key := m.deliveryKey(); !m.event() && !announced[key] && !r.known(chat, key) {
			lines[key] = true
		}
	}
	if len(lines) == 0 {
		return nil, nil
	}
	var made struct{ CreatedDateTime time.Time }
	if _, err := readResource(ctx, func() error {
		return r.graph(ctx, "GET", "chats/"+url.PathEscape(chat), nil, &made)
	}); err != nil {
		return nil, err
	}
	switch {
	case !made.CreatedDateTime.Before(s.First.Add(-readBack)):
		s.Turns = []turn{{In: true}} // since there is the chat
	case len(r.s.Again[chat]) > 0:
		return lines, nil
	default:
		s.Turns = []turn{{At: s.First, In: true}}
		r.log.Warn("Teams does not say since when the account is in a chat; lines from before its first notice are passed over")
	}
	r.s.Stay[chat] = s
	return nil, nil
}

// oneToOne says that a chat is between two people.
func oneToOne(chat string) bool { return strings.HasSuffix(chat, "@unq.gbl.spaces") }
