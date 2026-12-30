package outbound

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"teams-adapter/internal/graph"
)

// The key and body never appear in filenames or in the attempt record.
// An unsettled record has either a pre-send snapshot or a definite 429.
type record struct {
	Fingerprint    string
	Account        string
	ChatHash       string
	Before         *graph.Boundary
	ThrottledUntil time.Time
	Outcome        *Receipt
}

type messageRef struct{ chatHash, id string }

// Rebuild ownership from the receipts themselves, so a crash cannot separate
// an index update from the delivery record. Only the queue head uses this map.
func restore(dir string) (map[messageRef]string, time.Time) {
	index := make(map[messageRef]string)
	var throttledUntil time.Time
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		r, err := load(path)
		if err != nil {
			return nil, time.Time{}
		}
		if r.ThrottledUntil.After(throttledUntil) {
			throttledUntil = r.ThrottledUntil
		}
		if r.Outcome != nil && r.Outcome.Delivered {
			index[messageRef{r.ChatHash, r.Outcome.MessageID}] = path
		}
	}
	return index, throttledUntil
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func load(path string) (record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return record{}, nil
	}
	if err != nil {
		return record{}, err
	}
	var r record
	if json.Unmarshal(data, &r) != nil || r.Fingerprint == "" || (r.Outcome == nil && r.Account == "") {
		return record{}, errors.New("invalid Teams delivery record")
	}
	return r, nil
}

func (r record) save(path string) error { return writeJSON(path, r) }

// writeJSON replaces path in one step, so a crash leaves the old record or
// the new one.
func writeJSON(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".attempt-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(v)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
