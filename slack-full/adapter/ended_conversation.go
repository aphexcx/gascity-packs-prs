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
//
// A line that is taken for answered and was not is lost without a word. One that
// is taken for open and was answered comes a second time and says so. So whatever
// is in doubt is open.

var (
	// answerInSlack matches a command with which a session answers a line, to its
	// end. A reaction is none: the first one a session places says that it has the
	// message, before the work starts.
	answerInSlack = regexp.MustCompile(`\bgc slack (?:reply-current|publish|upload)\b(?:\\\n|[^\n;&|])*`)
	// slackTookIt matches the receipt that such a command prints. A note that only
	// quotes the command prints none.
	slackTookIt = regexp.MustCompile(`(?i)"delivered\\?":\s*true`)
	// leavesConversation matches a command with which a session ends its
	// conversation. In 375 of 433 conversations the model said a closing word after
	// it and ended the turn, which answers nothing.
	leavesConversation = regexp.MustCompile(gcCall + `(?:handoff|session\s+restart|runtime\s+(?:request-restart|drain-ack))\b`)
	// claimsOrLeaves matches the command with which a pool worker asks for its next
	// work, and saysDrain what it prints when there is none: the session is over.
	claimsOrLeaves = regexp.MustCompile(gcCall + `hook\b(?:\\\n|[^\n;&|])*--drain-ack\b`)
	saysDrain      = regexp.MustCompile(`"action\\?":\s*\\?"drain\\?"`)
)

// gcCall matches the start of a call of gc in a shell command, also behind exec or
// a time limit, and by its path. A command that only quotes such a call has none.
const gcCall = `(?m)(?:^|[;&|(])\s*(?:\w+=\S*\s+)*(?:(?:exec|timeout\s+\S+)\s+)*(?:\S*/)?gc\s+`

// answeredInEnded reports whether the conversation of that name was given the
// lines of one text and answered them. given recognizes the entry that gave it the
// text. Each line has the words by which a command says that it answers this one.
func answeredInEnded(projects, conversation string, given func(entry json.RawMessage) bool, lines ...[]string) bool {
	return slices.ContainsFunc(endedConversation(projects, conversation), func(entries []json.RawMessage) bool {
		return answeredAfter(entries, given, lines)
	})
}

// answeredAfter reports whether a conversation that is over had its say after it
// was given the lines: the model ended a turn before the session began to leave, or
// Slack took an answer to every one of them. The end of a turn that broke off, as at
// a usage limit, is a stop_sequence, and the model did not write it.
func answeredAfter(entries []json.RawMessage, given func(entry json.RawMessage) bool, lines [][]string) bool {
	had, leaving, claims, answers, open := false, false, map[string]bool{}, map[string][]string{}, slices.Clone(lines)
	for _, raw := range entries {
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &e) != nil || e.IsSidechain {
			continue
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
			switch b.Type {
			case "tool_use":
				leaving = leaving || leavesConversation.MatchString(b.Input.Command)
				claims[b.ID] = claimsOrLeaves.MatchString(b.Input.Command)
				if had {
					answers[b.ID] = answerInSlack.FindAllString(b.Input.Command, -1)
				}
			case "tool_result":
				leaving = leaving || (!b.IsError && toolResultRequestsRestart(b.Content)) || (claims[b.ToolUseID] && saysDrain.Match(b.Content))
				ran := answers[b.ToolUseID]
				if b.IsError || len(ran) == 0 || len(slackTookIt.FindAll(b.Content, -1)) < len(ran) {
					continue
				}
				open = slices.DeleteFunc(open, func(names []string) bool {
					return slices.ContainsFunc(names, func(name string) bool {
						return name != "" && slices.ContainsFunc(ran, func(command string) bool { return strings.Contains(command, name) })
					})
				})
				if len(open) == 0 {
					return true
				}
			}
		}
		if !had {
			had = given(raw)
		} else if e.Type == "assistant" && e.Message.StopReason == "end_turn" && !leaving {
			return true
		}
	}
	return false
}

// endedConversation reads what Claude Code kept of a conversation, below projects
// in the folder of its working directory. The end of a long one is enough: the
// line was given to it shortly before it ended.
func endedConversation(projects, conversation string) (found [][]json.RawMessage) {
	if projects == "" || conversation == "" || strings.ContainsAny(conversation, `/\`) {
		return nil
	}
	folders, _ := os.ReadDir(projects)
	for _, folder := range folders {
		path := filepath.Join(projects, folder.Name(), conversation+".jsonl")
		if _, err := os.Stat(path); err != nil {
			continue
		}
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
