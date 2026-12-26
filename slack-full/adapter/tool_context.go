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

// toolContextEntry is the kind of that entry, Claude Code's attachment type.
const toolContextEntry = "hook_additional_context"

// toolContextHead is the line with which gc opens such a hand-over. It counts
// the reminders behind it. gc drops the reminder tags from everything that it
// quotes, so with the right count each of them is a message of its own.
var toolContextHead = regexp.MustCompile(`^While you were working, (?:a message|([0-9]+) messages) arrived\. [^\n]*\n\n`)

// isToolContextHook reports a hook by which gc hands messages over during a
// turn or at its end.
func isToolContextHook(event, name string) bool {
	if event == "" {
		event, _, _ = strings.Cut(name, ":")
	}
	return event == "PostToolUse" || event == "PostToolUseFailure" || event == "Stop"
}

// toolContextTexts reads the content of a tool hook's entry and keeps gc's own
// hand-overs. Other tool hooks can quote a line without delivering it.
func toolContextTexts(content json.RawMessage) (texts []string) {
	var all []string
	if json.Unmarshal(content, &all) != nil {
		all = []string{ingestionJSONString(content)}
	}
	for _, text := range all {
		preview, _ := strings.CutPrefix(text, shortenedHook)
		if toolContextHead.MatchString(text) || preview != text && strings.Contains(preview, "\nWhile you were working, ") {
			texts = append(texts, text)
		}
	}
	return texts
}

// toolContextReminders splits a hand-over into its reminders, each from behind
// its opening tag up to its closing one. ok is false for one that was cut
// short, or that does not hold as many as gc counted.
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

// inToolContext is inEntry for one hand-over. A text that was cut short is
// always gc's message that was too long for any hook, and the session was given
// only its beginning.
func (m lineMatch) inToolContext(text string) (stands, may, cut bool) {
	if strings.HasPrefix(text, shortenedHook) {
		return false, false, true
	}
	reminders, ok := toolContextReminders(text)
	if !ok {
		return false, m.anywhere(text), false
	}
	for _, reminder := range reminders {
		is, maybe := m.own(withoutLateMark(reminder), true)
		stands, may = stands || is, may || maybe
	}
	return stands, may, false
}

// ingestionMatchesToolContext finds r's line among the messages of a hand-over.
func ingestionMatchesToolContext(text string, r inboundJournalRecord) bool {
	_, ok := toolContextReminders(text)
	return ok && ingestionMatches(text, r)
}

// lineWaitsForToolCall reports whether gc keeps the line for a session's next
// tool hook, or a hook is handing it over.
func lineWaitsForToolCall(cityPath string, match lineMatch) (bool, error) {
	dir := filepath.Join(cityPath, ".gc", "tool-context")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gc's messages for the next tool call: %w", err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			// It moved on while this looked: to a hook, whose output the
			// transcript shows only later, or to gc's queue.
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("gc's messages for the next tool call: %w", err)
		}
		if stands, may := match.in(string(data)); stands || may {
			return true, nil
		}
	}
	return false, nil
}
