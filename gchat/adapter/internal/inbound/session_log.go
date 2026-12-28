package inbound

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// sessionLog is one look at a session's own log: what it gave the model, and
// when anything was written to it.
type sessionLog struct {
	raw     []json.RawMessage
	entries []logEntry
	err     error
}

// logEntry is the text an entry put in front of the model, by who wrote it.
type logEntry struct {
	at time.Time
	// conversation is the one it belongs to. midTurn: given was taken in during a
	// turn. endsTurn: the agent finished one with it.
	conversation      string
	midTurn, endsTurn bool
	// given is input of the session: a turn, a message taken in mid-turn, or a
	// prompt hook's output, by which gc hands over its queue.
	given []string
	// cut is the whole output of a prompt hook of which the model was given
	// only a preview, and saved the file that holds the rest.
	cut   []string
	saved string
	// calls are the agent's tool calls, answers what they gave back: any text
	// at all, whoever wrote it.
	calls, answers []toolText
}

type toolText struct{ call, text string }

func readLog(raw []json.RawMessage, err error) *sessionLog {
	log := &sessionLog{raw: raw, err: err}
	for _, r := range raw {
		if e, ok := readEntry(r); ok {
			log.entries = append(log.entries, e)
		}
	}
	return log
}

// readEntry keeps an entry's time, and its text when that is input of the
// session. The agent's own words, queue rows, a subagent's log and tool hooks
// are not, but for the one by which gc hands over the messages of a turn.
func readEntry(raw json.RawMessage) (logEntry, bool) {
	var e struct {
		Type        string    `json:"type"`
		Timestamp   time.Time `json:"timestamp"`
		SessionID   string    `json:"sessionId"`
		SessionID2  string    `json:"session_id"`
		IsSidechain bool      `json:"isSidechain"`
		Message     struct {
			Role       string          `json:"role"`
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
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
	entry := logEntry{at: e.Timestamp, conversation: cmp.Or(e.SessionID, e.SessionID2)}
	promptHook := e.Attachment.HookEvent == "UserPromptSubmit" || e.Attachment.HookEvent == "SessionStart"
	toolHook := e.Attachment.HookEvent == "PostToolUse" || e.Attachment.HookEvent == "PostToolUseFailure" || e.Attachment.HookEvent == "Stop"
	switch {
	case e.Type == "user" && e.Message.Role == "user":
		entry.given, entry.answers = textsOf(e.Message.Content)
	case e.Type == "assistant":
		entry.calls = callsOf(e.Message.Content)
		entry.endsTurn = e.Message.StopReason == "end_turn" || e.Message.StopReason == "stop_sequence"
	case e.Type == "response_item" && e.Payload.Type == "message" && e.Payload.Role == "user":
		entry.given, _ = textsOf(e.Payload.Content)
	case e.Type == "attachment" && e.Attachment.Type == "queued_command":
		entry.given, _ = textsOf(e.Attachment.Prompt)
		entry.midTurn = true
	case e.Type == "attachment" && promptHook && (e.Attachment.Type == "hook_success" || e.Attachment.Type == "hook_additional_context"):
		entry.given, _ = textsOf(e.Attachment.Content)
		whole, _ := textsOf(e.Attachment.Stdout)
		if len(entry.given) == 0 {
			entry.given = whole
		} else if saved := savedOutput.FindStringSubmatch(entry.given[0]); saved != nil {
			entry.cut, entry.saved = whole, saved[1]
		}
	case e.Type == "attachment" && toolHook && e.Attachment.Type == "hook_additional_context":
		entry.midTurn = true
		// Other tool hooks can quote a message without handing it over.
		texts, _ := textsOf(e.Attachment.Content)
		for _, text := range texts {
			if toolHookHead.MatchString(text) {
				entry.given = append(entry.given, text)
			}
		}
	}
	return entry, true
}

// textsOf reads a string, a list of strings, or content blocks. A tool's
// answer is a block whose content is again one of these.
func textsOf(raw json.RawMessage) (texts []string, answers []toolText) {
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
			Call    string          `json:"tool_use_id"`
			Content json.RawMessage `json:"content"`
		}
		switch {
		case json.Unmarshal(b, &block) != nil:
			more, _ := textsOf(b)
			texts = append(texts, more...)
		case block.Type == "tool_result":
			more, _ := textsOf(block.Content)
			answers = append(answers, toolText{block.Call, strings.Join(more, "\n")})
		case block.Text != "":
			texts = append(texts, block.Text)
		}
	}
	return texts, answers
}

func callsOf(raw json.RawMessage) []toolText {
	var blocks []struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var calls []toolText
	for _, b := range blocks {
		if b.Type == "tool_use" {
			calls = append(calls, toolText{b.ID, string(b.Input)})
		}
	}
	return calls
}

// shows reports whether the log gave the model the message since the given
// time. An operator's replay starts a new life of a change: a copy from before
// it is not the one the operator asked for. Nor does one count that a
// conversation on its way out was given and finished no turn with (takenUp).
//
// A tool's answer proves nothing alone, because a file or a page can say
// anything. It counts when the call named the file of a hook's output that the
// client had cut, and the answer holds the item gc wrote there.
func (s *sessionLog) shows(space, id string, since time.Time) bool {
	rest := map[string]string{}   // a saved file: gc's item in it
	opened := map[string]string{} // a call that named such a file: that item
	for i, e := range s.entries {
		if e.at.Before(since) {
			continue
		}
		for _, text := range e.given {
			if reminderIn(text, space, id) != "" && s.takenUp(i) {
				return true
			}
		}
		for _, c := range e.calls {
			for file, item := range rest {
				if strings.Contains(c.text, file) {
					opened[c.call] = item
				}
			}
		}
		for _, a := range e.answers {
			item := opened[a.call]
			if item != "" && (strings.Contains(a.text, item) || strings.Contains(lineNumber.ReplaceAllString(a.text, ""), item)) {
				return true
			}
		}
		for _, text := range e.cut {
			if item := reminderIn(text, space, id); item != "" {
				rest[e.saved] = item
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
	openTag        = "<system-reminder>\n"
	closeTag       = "</system-reminder>"
	reminderHeader = "New message in shared conversation gchat/"
	reminderID     = "Message id: "
)

var (
	// queueHead opens the output of gc's queue in a prompt hook.
	queueHead = regexp.MustCompile(`^You have (?:a deferred reminder that was|([0-9]+) deferred reminders that were) queued until a safe boundary:\n`)
	// queueItem opens one item of it: "- [session] ", "- [mail] ". gc names its
	// items in small letters, so most lists in a text are not taken for one.
	queueItem = regexp.MustCompile(`(?m)^- \[[a-z][a-z-]{2,}\] `)
	// toolHookHead opens the messages that gc's tool hook hands a session during
	// its turn, each in a reminder of its own.
	toolHookHead = regexp.MustCompile(`^While you were working, (?:a message|[0-9]+ messages) arrived\. `)
	// savedOutput is the client's word, ahead of the preview, on where it keeps
	// a long output.
	savedOutput = regexp.MustCompile(`^<persisted-output>\n.*saved to: (.+)\n`)
	// lineNumber is what a tool that opens a file can put before a line.
	lineNumber = regexp.MustCompile(`(?m)^ *[0-9]+(?:\t|→)`)
)

// reminderIn finds gc's reminder of one message in a text that is input of a
// session, and returns it without its tags, or "". A sender writes the body of
// a reminder and must not be able to prove by it that another message arrived,
// so this trusts only what gc writes and a sender cannot: gc strips its own
// tags from every body, and it counts the items of its queue.
//
//   - A block that opens with a reminder's header is that one reminder up to
//     the closing tag, and the last id line in it is gc's own.
//   - A block that opens as gc's queue holds the reminders without their tags,
//     one for each item. An item that a sender wrote makes one more than gc
//     counted, and then the block proves nothing, for any message in it. A
//     list in a text can look like an item, too. That costs marked copies,
//     never a message.
func reminderIn(text, space, id string) string {
	if !strings.Contains(text, reminderID+id) {
		return ""
	}
	for _, block := range strings.Split(text, openTag)[1:] {
		block, _, closed := strings.Cut(block, closeTag)
		if !closed {
			continue
		}
		head := queueHead.FindStringSubmatch(block)
		if head == nil {
			if isReminder(block, space, id) {
				return strings.TrimSpace(block)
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
			if item := strings.TrimPrefix(block[at[1]:end], "\n"); isReminder(item, space, id) {
				return strings.TrimSpace(item)
			}
		}
	}
	return ""
}

// isReminder reads one whole reminder without its tags. gc writes the message
// id below the body, so the last id line is gc's.
func isReminder(text, space, id string) bool {
	if !strings.HasPrefix(text, reminderHeader+space+":\n") {
		return false
	}
	last := ""
	for line := range strings.Lines(text) {
		if named, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), reminderID); ok {
			last, _, _ = strings.Cut(named, " (in thread ")
		}
	}
	return last == id
}
