package inbound

import (
	"encoding/json"
	"strings"
	"time"
)

// sessionLog is one look at a session's own log: what it showed the model, and
// when anything was written to it.
type sessionLog struct {
	entries []logEntry
	err     error
}

type logEntry struct {
	at    time.Time
	texts []string
}

func readLog(raw []json.RawMessage, err error) *sessionLog {
	log := &sessionLog{err: err}
	for _, r := range raw {
		if e, ok := readEntry(r); ok {
			log.entries = append(log.entries, e)
		}
	}
	return log
}

// readEntry keeps an entry's time, and its text when the entry put that text
// in front of the model as input: a turn, a tool's result, a message taken in
// mid-turn, or a prompt hook's output. gc hands a session its queue through
// that hook. The provider cuts a long output to a preview and names a file
// with the rest: stdout then holds what the model did not see, so it counts
// only when there is no other text. The agent's own words, queue rows, tool
// hooks and a subagent's log are no input of the session.
func readEntry(raw json.RawMessage) (logEntry, bool) {
	var e struct {
		Type        string    `json:"type"`
		Timestamp   time.Time `json:"timestamp"`
		IsSidechain bool      `json:"isSidechain"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type      string          `json:"type"`
			HookEvent string          `json:"hookEvent"`
			Prompt    json.RawMessage `json:"prompt"`
			Content   json.RawMessage `json:"content"`
			Stdout    json.RawMessage `json:"stdout"`
		} `json:"attachment"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Timestamp.IsZero() || e.IsSidechain {
		return logEntry{}, false
	}
	entry := logEntry{at: e.Timestamp}
	promptHook := e.Attachment.HookEvent == "UserPromptSubmit" || e.Attachment.HookEvent == "SessionStart"
	switch {
	case e.Type == "user" && e.Message.Role == "user":
		entry.texts = textsOf(e.Message.Content)
	case e.Type == "response_item" && e.Payload.Type == "message" && e.Payload.Role == "user":
		entry.texts = textsOf(e.Payload.Content)
	case e.Type == "attachment" && e.Attachment.Type == "queued_command":
		entry.texts = textsOf(e.Attachment.Prompt)
	case e.Type == "attachment" && promptHook && (e.Attachment.Type == "hook_success" || e.Attachment.Type == "hook_additional_context"):
		if entry.texts = textsOf(e.Attachment.Content); len(entry.texts) == 0 {
			entry.texts = textsOf(e.Attachment.Stdout)
		}
	}
	return entry, true
}

// textsOf reads a string, a list of strings, or content blocks. A tool result
// is a block whose content is again one of these.
func textsOf(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "" {
			return nil
		}
		return []string{text}
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		var block struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		switch {
		case json.Unmarshal(b, &block) != nil:
			out = append(out, textsOf(b)...)
		case block.Type == "tool_result":
			out = append(out, textsOf(block.Content)...)
		case block.Text != "":
			out = append(out, block.Text)
		}
	}
	return out
}

// shows reports whether the log put the message in front of the model since
// the given time. An operator's replay starts a new life of a change: a copy
// from before it is not the one the operator asked for.
func (s *sessionLog) shows(space, id string, since time.Time) bool {
	for _, e := range s.entries {
		if e.at.Before(since) {
			continue
		}
		for _, text := range e.texts {
			if holdsReminder(text, space, id) {
				return true
			}
		}
	}
	return false
}

// workedPast reports whether the log was written to for at least d after the
// first entry past since. It is measured in the log, not from since: a seat
// that was down has its whole wait before that entry.
func (s *sessionLog) workedPast(since time.Time, d time.Duration) bool {
	var first, last time.Time
	for _, e := range s.entries {
		if !e.at.After(since) {
			continue
		}
		if first.IsZero() || e.at.Before(first) {
			first = e.at
		}
		if e.at.After(last) {
			last = e.at
		}
	}
	return !first.IsZero() && last.Sub(first) >= d
}

const (
	reminderHeader = "New message in shared conversation "
	reminderID     = "Message id: "
)

// holdsReminder finds gc's reminder of one message in a text. gc writes the
// conversation above the body and the message id below it, so the last id
// line before the next reminder is gc's own: a sender's text, which stands
// between the two, can quote a whole other reminder and still not prove it.
func holdsReminder(text, space, id string) bool {
	if !strings.Contains(text, reminderID+id) {
		return false
	}
	inRoom, last := false, ""
	for line := range strings.Lines(text) {
		// A tool that opens the saved hook output can number its lines.
		line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), "0123456789 \t→|")
		if room, ok := strings.CutPrefix(line, reminderHeader); ok {
			if inRoom && last == id {
				return true
			}
			inRoom, last = room == "gchat/"+space+":", ""
		} else if named, ok := strings.CutPrefix(line, reminderID); ok {
			last, _, _ = strings.Cut(named, " (in thread ")
		}
	}
	return inRoom && last == id
}
