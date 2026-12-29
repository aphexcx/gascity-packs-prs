package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// room_handles.go: the handles that "gc slack bind-room" gives to sessions (gp-gjlfz).
//
// gc keeps such a handle as a participant of the room's conversation group and uses it
// in that room alone. For the lines of every other room (named_seats.go) the adapter
// has a list of them. Nobody asks gc while a line waits: Slack wants its answer first.
// A loop follows gc, and the list is kept on disk, so that a line which a restart cut
// off still finds its seat before gc has answered.

// roomHandle is a handle that a session has in one room.
type roomHandle struct {
	Room        string `json:"room"`
	Handle      string `json:"handle"`
	SessionID   string `json:"session_id"` // gc's id, or for a moment the name bind-room got
	SessionName string `json:"session_name,omitempty"`
}

type roomHandles struct {
	mu   sync.RWMutex
	list []roomHandle // replaced as a whole, sorted by room and handle
	path string       // "" keeps the list in memory alone
	kept int          // how many handles the last look kept from the list before it
}

func newRoomHandles(path string) *roomHandles {
	h := &roomHandles{path: path}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &h.list)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("room handles: %s cannot be read, gc's next answer replaces it: %v", path, err)
	}
	return h
}

func (h *roomHandles) all() []roomHandle {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.list
}

// in lists the handles of one room.
func (h *roomHandles) in(room string) (handles []string) {
	for _, r := range h.all() {
		if r.Room == room {
			handles = append(handles, r.Handle)
		}
	}
	return handles
}

const (
	// roomHandlesEvery is how long a change in gc can take to reach the adapter.
	roomHandlesEvery = time.Minute
	// roomHandlesRetry is the wait after a miss as long as gc never answered.
	roomHandlesRetry = 5 * time.Second
	// roomHandlesTimeout is for one page. No line waits for it.
	roomHandlesTimeout = 30 * time.Second
)

// followRoomHandles looks at once, and then again and again until ctx ends.
func followRoomHandles(ctx context.Context, look func() error) {
	answered, missed := false, false
	for {
		err := look()
		if err != nil && !missed {
			log.Printf("room handles: gc did not list the handles of its rooms, the last list stays: %v", err)
		}
		missed, answered = err != nil, answered || err == nil
		wait := roomHandlesEvery
		if !answered {
			wait = roomHandlesRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// refresh takes gc's list. Without an answer the last one stays, and one that gc calls
// incomplete takes nothing away.
func (h *roomHandles) refresh(cfg config) error {
	groups, incomplete, err := listGCBeads(cfg, "gc:extmsg-group")
	if err != nil {
		return err
	}
	rooms := make(map[string]string)
	for _, g := range groups {
		m := g.Metadata
		if strings.EqualFold(m["provider"], cfg.provider) && m["account_id"] == cfg.accountID && m["scope_id"] == cfg.cityName {
			rooms[g.ID] = m["conversation_id"]
		}
	}
	var list []roomHandle
	if len(rooms) > 0 {
		participants, cut, err := listGCBeads(cfg, gcParticipantLabel)
		if err != nil {
			return err
		}
		incomplete = incomplete || cut
		for _, p := range participants {
			m := p.Metadata
			if room := rooms[m["group_id"]]; room != "" && p.Status != "closed" && m["handle"] != "" && m["session_id"] != "" {
				list = append(list, roomHandle{Room: room, Handle: m["handle"], SessionID: m["session_id"], SessionName: m["session_name"]})
			}
		}
	}
	last, got := h.all(), len(list)
	if incomplete {
		for _, old := range last {
			if !slices.ContainsFunc(list[:got], func(r roomHandle) bool { return r.Room == old.Room && r.Handle == old.Handle }) {
				list = append(list, old)
			}
		}
	}
	kept := len(list) - got
	if kept > 0 && kept != h.kept {
		log.Printf("room handles: %d handle(s) that gc's list leaves out go on counting, because gc calls it incomplete", kept)
	}
	h.kept = kept
	slices.SortFunc(list, func(a, b roomHandle) int {
		return cmp.Or(cmp.Compare(a.Room, b.Room), cmp.Compare(a.Handle, b.Handle), cmp.Compare(a.SessionID, b.SessionID))
	})
	if list = slices.Compact(list); slices.Equal(list, last) {
		return nil
	}
	h.mu.Lock()
	h.list = list
	h.mu.Unlock()
	log.Printf("room handles: gc has %d in its rooms", len(list))
	if err := h.save(list); err != nil {
		log.Printf("room handles: the list stays in memory only: %v", err)
	}
	return nil
}

func (h *roomHandles) save(list []roomHandle) error {
	if h.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	return writeFile0600(h.path, data)
}

const gcParticipantLabel = "gc:extmsg-participant"

type gcBead struct {
	ID       string            `json:"id"`
	Status   string            `json:"status"`
	Metadata map[string]string `json:"metadata"`
}

// listGCBeads reads gc's records that have label, page by page. incomplete says that
// there may be more: gc could not read one of its stores, or the pages do not end.
func listGCBeads(cfg config, label string) (rows []gcBead, incomplete bool, err error) {
	query := url.Values{"label": {label}, "limit": {"200"}}
	for range 32 {
		var page struct {
			Items      []gcBead `json:"items"`
			NextCursor string   `json:"next_cursor"`
			Partial    bool     `json:"partial"`
		}
		if err := getGCRoom(cfg, "/beads?"+query.Encode(), roomHandlesTimeout, &page); err != nil {
			return nil, true, fmt.Errorf("the list of %s: %w", label, err)
		}
		rows, incomplete = append(rows, page.Items...), incomplete || page.Partial
		if page.NextCursor == "" {
			return rows, incomplete, nil
		}
		query.Set("cursor", page.NextCursor)
	}
	return rows, true, nil
}
