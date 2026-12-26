package inbound

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// A session asks for its own end with a command (gc handoff), and its
// conversation runs on until gc restarts it, often not to the end of the turn.
// gc's tool hook runs on that very command too, and gives the model what waited.
// Such a message counts only when that conversation finished a turn after it. Else
// nobody reads it: the next conversation has a log of its own.

var (
	// asksForItsEnd finds the command among the ones a shell line chains, also
	// behind an assignment or exec and by gc's path.
	asksForItsEnd = regexp.MustCompile(`(?:^|[\n;|]|&&)\s*(?:[A-Za-z_]\w*=\S*\s+)*(?:exec\s+)?(?:\S*/)?gc\s+(?:handoff|session\s+restart)(?:\s|[;|]|&&|$)`)
	shellTools    = []string{"bash", "shell", "exec", "run_command"}
)

// saysRestart is what that command prints, also from inside a script.
const saysRestart = "requesting restart"

// takenUp reports whether what entry i gave the session counts. A turn's own
// input does. Input taken in during a turn does unless its conversation is on
// its way out and finished no turn since.
func (s *sessionLog) takenUp(i int) bool {
	e := s.entries[i]
	return !e.midTurn || !onItsWayOut(s.raw, e.conversation) || slices.ContainsFunc(s.entries[i+1:], func(later logEntry) bool {
		return later.endsTurn && later.conversation == e.conversation
	})
}

// onItsWayOut reports whether a conversation asked for its end and was not
// refused, or its client is gone. The Slack adapter tells it by the same signs
// (analyzeTranscript).
func onItsWayOut(raw []json.RawMessage, conversation string) bool {
	asked, refused := map[string]bool{}, map[string]bool{}
	for _, r := range raw {
		var e struct {
			Type        string `json:"type"`
			SessionID   string `json:"sessionId"`
			SessionID2  string `json:"session_id"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(r, &e) != nil || cmp.Or(e.SessionID, e.SessionID2) != conversation {
			continue
		}
		if e.Type == "cost-state" { // the client writes it when it exits
			return true
		}
		var blocks []struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input struct {
				Command string `json:"command"`
			} `json:"input"`
			Call    string          `json:"tool_use_id"`
			Content json.RawMessage `json:"content"`
			IsError bool            `json:"is_error"`
		}
		if e.IsSidechain || json.Unmarshal(e.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch {
			case e.Type == "assistant" && b.Type == "tool_use":
				if slices.Contains(shellTools, strings.ToLower(strings.TrimSpace(b.Name))) && asksForItsEnd.MatchString(b.Input.Command) {
					asked[b.ID] = true
				}
			case e.Type == "user" && e.Message.Role == "user" && b.Type == "tool_result":
				if b.IsError {
					refused[b.Call] = b.Call != ""
					continue
				}
				printed, _ := textsOf(b.Content)
				if slices.ContainsFunc(printed, func(text string) bool { return strings.Contains(strings.ToLower(text), saysRestart) }) {
					return true
				}
			}
		}
	}
	for call := range asked {
		if !refused[call] {
			return true
		}
	}
	return false
}
