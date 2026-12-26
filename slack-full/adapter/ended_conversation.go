package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// gc serves the transcript of a session's present conversation, and of no
// earlier one. A line that a session read, answered and left behind with a
// handoff between two looks stands in none that gc serves, and looks unread
// (gp-4tgec). Claude Code keeps each conversation in a file of that name, and gc
// reads the present one from there. So before a line goes to the next
// conversation, or is reported lost, the file of the one it was given to is asked
// whether it answered (gp-xmnxe). Codex names no conversation in its entries, so
// for its sessions nothing is asked and the line goes on as before.

// answersInSlack matches the commands with which a session answers a line, and
// slackTookIt the receipt that such a command prints. A note that only quotes the
// command prints none.
var (
	answersInSlack = regexp.MustCompile(`\bgc slack (?:reply-current|react|publish|upload)\b`)
	slackTookIt    = regexp.MustCompile(`(?i)"delivered\\?":\s*true`)
)

// answeredInEnded reports whether the conversation of that name was given a line
// and answered it. given recognizes the entry that gave it the line. names are the
// words by which a command says which line it answers.
func answeredInEnded(projects, conversation string, given func(entry json.RawMessage) bool, names ...string) bool {
	return slices.ContainsFunc(endedConversation(projects, conversation), func(entries []json.RawMessage) bool {
		return answeredAfter(entries, given, names)
	})
}

// answeredAfter reports whether a conversation that is over had its say after it
// was given a line: the model ended a turn, or Slack took an answer that names the
// line. A session that hands off in the turn in which it answers ends no turn. One
// that read the line and did neither leaves it to the next conversation. A turn
// that broke off, as at a usage limit, has an end too, but the model did not write
// it.
func answeredAfter(entries []json.RawMessage, given func(entry json.RawMessage) bool, names []string) bool {
	had, answers := false, map[string]bool{}
	for _, raw := range entries {
		if !had {
			had = given(raw)
			continue
		}
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Model      string          `json:"model"`
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &e) != nil || e.IsSidechain {
			continue
		}
		if e.Type == "assistant" && e.Message.StopReason == "end_turn" && e.Message.Model != "<synthetic>" {
			return true
		}
		var blocks []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
			Input     struct {
				Command string `json:"command"`
			} `json:"input"`
			Content json.RawMessage `json:"content"`
			IsError bool            `json:"is_error"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks) // a text, or another tool's input
		for _, b := range blocks {
			switch {
			case b.Type == "tool_use" && answersInSlack.MatchString(b.Input.Command):
				answers[b.ID] = slices.ContainsFunc(names, func(name string) bool { return name != "" && strings.Contains(b.Input.Command, name) })
			case b.Type == "tool_result" && answers[b.ToolUseID] && !b.IsError && slackTookIt.Match(b.Content):
				return true
			}
		}
	}
	return false
}

// endedConversation reads what Claude Code kept of a conversation, below projects
// in the folder of its working directory. The end of a long one is enough: the
// line was given to it shortly before it ended.
func endedConversation(projects, conversation string) (found [][]json.RawMessage) {
	if projects == "" || conversation == "" || strings.ContainsAny(conversation, `/\*?[`) {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(projects, "*", conversation+".jsonl"))
	for _, path := range paths {
		entries, err := lastEntries(path, ingestionReadLimit)
		if err != nil {
			log.Printf("a conversation that is over cannot be read, its lines go to the next one: %v", err)
			continue
		}
		found = append(found, entries)
	}
	return found
}

// lastEntries reads the entries in the last limit bytes of a transcript file.
func lastEntries(path string, limit int64) (entries []json.RawMessage, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	from := max(0, info.Size()-limit)
	data, err := io.ReadAll(io.NewSectionReader(f, from, info.Size()-from))
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(data, []byte("\n"))
	if from > 0 {
		lines = lines[1:] // the rest of an entry that begins before
	}
	for _, line := range lines {
		if len(line) > 0 {
			entries = append(entries, line)
		}
	}
	return entries, nil
}
