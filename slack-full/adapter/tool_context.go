package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// gc gives a session at work its messages between two tool calls: a message
// waits as a file, and the client's next tool hook hands it to the model. The
// transcript then holds it in an entry of its own kind.
//
// A waiting message belongs to the session's record, which outlives its
// conversations. A tool hook of the next one gives it as well, and gc moves it to
// its queue when the session is idle or over. So it is never posted a second time
// while it waits, however long the tool call takes.

// toolContextEntry is the kind of that entry, Claude Code's attachment type.
const toolContextEntry = "hook_additional_context"

// toolContextHead is the line with which gc opens such a hand-over. It counts
// the reminders behind it. gc drops the reminder tags from everything that it
// quotes, so with the right count each of them is a message of its own.
var toolContextHead = regexp.MustCompile(`^While you were working, (?:a message|([0-9]+) messages) arrived\. [^\n]*\n\n`)

var errAtToolCall = errors.New("the line waits for the session's next tool call")

// isToolContextHook reports a hook by which gc hands messages over during a
// turn or at its end.
func isToolContextHook(event, name string) bool {
	if event == "" {
		event, _, _ = strings.Cut(name, ":")
	}
	return event == "PostToolUse" || event == "PostToolUseFailure" || event == "Stop"
}

// toolContextTexts reads the content of a tool hook's entry and keeps gc's own
// hand-overs. Other tool hooks can quote a line without delivering it. gc gives
// a hook no more than the client shows whole, so none of them is cut short.
func toolContextTexts(content json.RawMessage) (texts []string) {
	var all []string
	if json.Unmarshal(content, &all) != nil {
		all = []string{ingestionJSONString(content)}
	}
	for _, text := range all {
		if toolContextHead.MatchString(text) {
			texts = append(texts, text)
		}
	}
	return texts
}

// toolContextReminders splits a hand-over into its reminders, each from behind
// its opening tag up to its closing one. ok is false for one that does not hold
// as many as gc counted.
func toolContextReminders(text string) (reminders []string, ok bool) {
	head := toolContextHead.FindStringSubmatch(text)
	if head == nil {
		return nil, false
	}
	want := 1
	if head[1] != "" {
		want, _ = strconv.Atoi(head[1])
	}
	parts := strings.Split(text[len(head[0]):], reminderOpen)
	if parts[0] != "" {
		return nil, false
	}
	for _, part := range parts[1:] {
		body, rest, closed := strings.Cut(part, reminderClose)
		if !closed || strings.TrimSpace(rest) != "" {
			return nil, false
		}
		reminders = append(reminders, body+reminderClose)
	}
	return reminders, len(reminders) == want
}

// inToolContext is inEntry for one hand-over.
func (m lineMatch) inToolContext(text string) (stands, may bool) {
	reminders, ok := toolContextReminders(text)
	if !ok {
		return false, m.anywhere(text)
	}
	for _, reminder := range reminders {
		is, maybe := m.own(withoutLateMark(reminder), true)
		stands, may = stands || is, may || maybe
	}
	return stands, may
}

// ingestionMatchesToolContext finds r's line among the messages of a hand-over.
func ingestionMatchesToolContext(text string, r inboundJournalRecord) bool {
	_, ok := toolContextReminders(text)
	return ok && ingestionMatches(text, r)
}

// sessionsBeforeToolCall names the sessions for which gc keeps a copy of the line
// until their next tool call. A line for a room has one for each of them.
func sessionsBeforeToolCall(cityPath string, match lineMatch) (sessions []string, err error) {
	if cityPath == "" {
		return nil, errors.New("no city path to read gc's waiting messages from")
	}
	dir := filepath.Join(cityPath, ".gc", "tool-context")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		session, _, ok := strings.Cut(name, "@")
		if !ok || !strings.HasSuffix(name, ".ready") && !strings.HasSuffix(name, ".claimed") {
			continue // gc still writes it, or it is no message
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			// It moved on while this looked: a hook took it, or gave it back.
			// Whose line it held cannot be told any more.
			sessions = append(sessions, session)
			continue
		}
		if err != nil {
			return nil, err
		}
		var waiting struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &waiting); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if stands, may := match.in(waiting.Message); stands || may {
			sessions = append(sessions, session)
		}
	}
	return sessions, nil
}
