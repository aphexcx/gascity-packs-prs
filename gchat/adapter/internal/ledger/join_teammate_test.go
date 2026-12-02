package ledger

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestJoinTeammateBasisStateFile: a state file written before the join's
// record had a basis loads and saves with no basis key; a record with a
// basis keeps it through a save, a load and a copy.
func TestJoinTeammateBasisStateFile(t *testing.T) {
	saved := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		l, err := Load(path, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = l.Save(path); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	released, err := os.ReadFile("testdata/ledger-0.5.0.json")
	if err != nil {
		t.Fatal(err)
	}
	// The released file has no join attempt, so the row adds one of the
	// released shape: that attempt is what could gain a basis key.
	t.Run("released_file", func(t *testing.T) {
		if b := saved(t, released); bytes.Contains(bytes.ToLower(b), []byte(`"basis"`)) {
			t.Fatal("a released state file saved again has a basis key")
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(released, &doc); err != nil {
			t.Fatal(err)
		}
		const attempt = `{"at":"2026-01-01T00:00:00Z","space":"spaces/room","owner_message":"spaces/dm/messages/approval","result":"joined"}`
		doc["join_attempts"] = json.RawMessage(`[` + attempt + `]`)
		raw, _ := json.Marshal(doc)
		var out map[string]json.RawMessage
		if err := json.Unmarshal(saved(t, raw), &out); err != nil {
			t.Fatal(err)
		}
		var got, want []map[string]any
		_ = json.Unmarshal(out["join_attempts"], &got)
		_ = json.Unmarshal([]byte(`[`+attempt+`]`), &want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("a released join attempt saved again is %v, want %v", got, want)
		}
	})
	t.Run("basis_round_trips", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		l := New()
		l.JoinAttempts = []JoinAttempt{
			{At: at, Space: "spaces/AAA", Result: "joined", Basis: "teammate_direct"},
			{At: at, Space: "spaces/room", OwnerMessage: "spaces/dm/messages/approval", Result: "joined", Basis: "owner_yes"},
			{At: at, Space: "spaces/room", Result: "no_owner_yes"},
		}
		path := filepath.Join(t.TempDir(), "state.json")
		if err := l.Save(path); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			JoinAttempts []map[string]any `json:"join_attempts"`
		}
		if err = json.Unmarshal(b, &doc); err != nil || len(doc.JoinAttempts) != 3 {
			t.Fatalf("join attempts in the file: %v %v", doc.JoinAttempts, err)
		}
		for i, want := range []any{"teammate_direct", "owner_yes", nil} {
			if got, ok := doc.JoinAttempts[i]["basis"]; got != want || (want == nil && ok) {
				t.Errorf("attempt %d: basis %v, want %v", i, got, want)
			}
		}
		loaded, err := Load(path, true)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded.JoinAttempts, l.JoinAttempts) {
			t.Fatalf("loaded %+v, want %+v", loaded.JoinAttempts, l.JoinAttempts)
		}
		clone := loaded.Clone()
		clone.JoinAttempts[0].Basis = "owner_yes"
		if loaded.JoinAttempts[0].Basis != "teammate_direct" {
			t.Fatal("a copy's change reached the original")
		}
	})
}
