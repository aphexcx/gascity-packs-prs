package inbound

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// sessionLog is one look at a session's own log: what it gave the model, and
// when anything was written to it.
type sessionLog struct {
	entries []logEntry
	err     error
}

// logEntry is the text an entry put in front of the model, by who wrote it.
type logEntry struct {
	at time.Time
	// given is input of the session: a turn, a message taken in mid-turn, or a
	// prompt hook's output, by which gc hands over its queue.
	given []string
	// cut is the whole output of a prompt hook of which the model was given
	// only a preview and the name of a file.
	cut []string
	// results are what the agent's tools answered: any text at all.
	results []string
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

// readEntry keeps an entry's time, and its text when that is input of the
// session. The agent's own words, queue rows, tool hooks and a subagent's log
// are not.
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
		entry.given, entry.results = textsOf(e.Message.Content)
	case e.Type == "response_item" && e.Payload.Type == "message" && e.Payload.Role == "user":
		entry.given, _ = textsOf(e.Payload.Content)
	case e.Type == "attachment" && e.Attachment.Type == "queued_command":
		entry.given, _ = textsOf(e.Attachment.Prompt)
	case e.Type == "attachment" && promptHook && (e.Attachment.Type == "hook_success" || e.Attachment.Type == "hook_additional_context"):
		entry.given, _ = textsOf(e.Attachment.Content)
		if whole, _ := textsOf(e.Attachment.Stdout); len(entry.given) == 0 {
			entry.given = whole
		} else {
			entry.cut = whole
		}
	}
	return entry, true
}

// textsOf reads a string, a list of strings, or content blocks. A tool result
// is a block whose content is again one of these.
func textsOf(raw json.RawMessage) (texts, results []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "" {
			return nil, nil
		}
		return []string{text}, nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil, nil
	}
	for _, b := range blocks {
		var block struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		switch {
		case json.Unmarshal(b, &block) != nil:
			more, _ := textsOf(b)
			texts = append(texts, more...)
		case block.Type == "tool_result":
			more, _ := textsOf(block.Content)
			results = append(results, more...)
		case block.Text != "":
			texts = append(texts, block.Text)
		}
	}
	return texts, results
}

// shows reports whether the log gave the model the message since the given
// time. An operator's replay starts a new life of a change: a copy from before
// it is not the one the operator asked for.
//
// A tool's answer proves nothing alone, because a file or a page can say
// anything. It completes a hook's output that gc wrote and the client cut: the
// agent opened the rest.
func (s *sessionLog) shows(space, id string, since time.Time) bool {
	cut := false
	for _, e := range s.entries {
		if e.at.Before(since) {
			continue
		}
		for _, text := range e.given {
			if holdsReminder(text, space, id) {
				return true
			}
		}
		for _, text := range e.results {
			if cut && slices.Contains(idLines(text), id) {
				return true
			}
		}
		for _, text := range e.cut {
			cut = cut || holdsReminder(text, space, id)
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
	openTag        = "<system-reminder>\n"
	closeTag       = "</system-reminder>"
	reminderHeader = "New message in shared conversation gchat/"
	reminderID     = "Message id: "
)

var (
	// queueHead opens the output of gc's queue in a prompt hook.
	queueHead = regexp.MustCompile(`^You have (?:a deferred reminder that was|([0-9]+) deferred reminders that were) queued until a safe boundary:\n`)
	// queueItem opens one item of it: "- [session] ", "- [mail] ".
	queueItem = regexp.MustCompile(`(?m)^- \[[A-Za-z0-9_.:/-]+\] `)
)

// holdsReminder finds gc's reminder of one message in a text that is input of
// a session. A sender writes the body of a reminder and must not be able to
// prove by it that another message arrived, so this trusts only what gc writes
// and a sender cannot: gc strips its own tags from every body, and it counts
// the items of its queue.
//
//   - A block that opens with a reminder's header is that one reminder up to
//     the closing tag, and the last id line in it is gc's own.
//   - A block that opens as gc's queue holds the reminders without their tags,
//     one for each item. An item that a sender wrote makes one more than gc
//     counted, and then the block proves nothing. A list in a sender's text can
//     look like an item, too. That costs a marked copy, never a message.
func holdsReminder(text, space, id string) bool {
	if !strings.Contains(text, reminderID+id) {
		return false
	}
	for _, block := range strings.Split(text, openTag)[1:] {
		block, _, closed := strings.Cut(block, closeTag)
		if !closed {
			continue
		}
		head := queueHead.FindStringSubmatch(block)
		if head == nil {
			if isReminder(block, space, id) {
				return true
			}
			continue
		}
		items := queueItem.FindAllStringIndex(block, -1)
		if len(items) == 0 {
			continue
		}
		if head[1] == "" {
			items = items[:1] // gc says there is one, so all of the rest is in it
		} else if n, err := strconv.Atoi(head[1]); err != nil || n != len(items) {
			continue
		}
		for i, at := range items {
			end := len(block)
			if i+1 < len(items) {
				end = items[i+1][0]
			}
			if isReminder(strings.TrimPrefix(block[at[1]:end], "\n"), space, id) {
				return true
			}
		}
	}
	return false
}

// isReminder reads one whole reminder without its tags.
func isReminder(text, space, id string) bool {
	if !strings.HasPrefix(text, reminderHeader+space+":\n") {
		return false
	}
	ids := idLines(text)
	return len(ids) > 0 && ids[len(ids)-1] == id
}

// idLines lists the message ids that lines of a text name, in order. A tool
// that opens a file can number its lines.
func idLines(text string) []string {
	var ids []string
	for line := range strings.Lines(text) {
		line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), "0123456789 \t→|")
		if named, ok := strings.CutPrefix(line, reminderID); ok {
			id, _, _ := strings.Cut(named, " (in thread ")
			ids = append(ids, id)
		}
	}
	return ids
}
