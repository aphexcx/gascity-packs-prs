package server

import (
	"encoding/json"
	"testing"
	"time"

	"gchat-adapter/internal/ledger"
	api "google.golang.org/api/chat/v1"
)

// TestChatHistoryLeavesOutTheThreadLine (gp-5qjn): gc gchat read gives a
// message as Chat has it, without the line the adapter added to say that a
// room set to mentions delivered it only as a person's reply in a thread
// where the identity posted earlier. A line the sender wrote stays. The
// change is built from its stored form, so the row reads the ledger's own
// field name.
func TestChatHistoryLeavesOutTheThreadLine(t *testing.T) {
	const line = "[reply in your thread]"
	for _, tc := range []struct {
		name     string
		recorded bool
		catchUp  bool
		want     string
	}{
		{"the adapter's line", true, false, "hello"},
		{"the adapter's line under catch-up", true, true, "hello"},
		{"a line the sender wrote", false, false, "hello\n" + line},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := ledger.New()
			m := &api.Message{Name: "spaces/AAAA/messages/m1", CreateTime: "2026-10-22T10:00:00Z", Text: "hello"}
			at, _ := time.Parse(time.RFC3339, m.CreateTime)
			l.Messages[m.Name] = &ledger.MessageState{Revision: at}
			text := "[from: Example <users/1001> | external | item gchat:" + m.Name + "]\nhello\n" + line
			if tc.catchUp {
				text = "[catch-up]\n" + text
			}
			event, err := json.Marshal(map[string]any{"provider_message_id": m.Name, "text": text})
			if err != nil {
				t.Fatal(err)
			}
			stored, err := json.Marshal(map[string]any{"id": m.Name, "message": m.Name, "kind": "message.created", "status": "committed",
				"event": string(event), "provenance_framed": true, "catch_up": tc.catchUp, "thread_line": tc.recorded})
			if err != nil {
				t.Fatal(err)
			}
			var change ledger.ChangeState
			if err := json.Unmarshal(stored, &change); err != nil {
				t.Fatal(err)
			}
			l.Changes[m.Name] = &change
			got, ok := historyContent(l, m)
			if !ok || got.Text != tc.want {
				t.Fatalf("history = %v %q, want %q", ok, got.Text, tc.want)
			}
		})
	}
}
