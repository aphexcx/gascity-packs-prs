// Package queue owns the durable catch-up row shared by enumeration and
// inbound's atomic commit. The space cursor stays with the catch-up runner.
package queue

import (
	"encoding/json"
	"time"

	"gchat-adapter/internal/puller"
	api "google.golang.org/api/chat/v1"
)

type Item struct {
	Change  puller.Change `json:"change"`
	At      time.Time     `json:"at"`
	Handled bool          `json:"handled,omitempty"`
	// Malformed history is retained as an unresolved record, just like a
	// quarantined live change, rather than blocking the space forever.
	Malformed string `json:"malformed,omitempty"`
}

// EventTime falls back to the ordering time for older rows.
func (item Item) EventTime() time.Time {
	if item.Change.EventTime.IsZero() {
		return item.At
	}
	return item.Change.EventTime
}

// CommitOwn removes the payload at the same write as its own change. Retain
// the row's position and history key until the runner settles the interval.
// Another revision of this message may still need its full input.
func CommitOwn(backlog []string, c puller.Change) {
	for i, raw := range backlog {
		var item Item
		if json.Unmarshal([]byte(raw), &item) != nil || item.Malformed != "" || item.Handled {
			continue
		}
		m := item.Change.Message
		if m == nil || m.Name != c.Message.Name || item.Change.Kind != c.Kind || !item.EventTime().Equal(c.EventTime) {
			continue
		}
		item.Handled = true
		// A restart may still compare the original act time to a history
		// bound. That time can differ from the enclosing event's time.
		item.Change.Message = &api.Message{Name: m.Name, CreateTime: m.CreateTime, LastUpdateTime: m.LastUpdateTime}
		data, err := json.Marshal(item)
		if err != nil {
			panic(err) // The decoded row now contains only a subset of its fields.
		}
		backlog[i] = string(data)
		return
	}
}
