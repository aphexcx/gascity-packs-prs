package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path"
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
	// slackTookIt matches the receipt that a command prints with which a session
	// answers a line.
	slackTookIt = regexp.MustCompile(`(?i)"delivered\\?":\s*true`)
	// saysDrain matches what a claim prints when there is no work, and the session is
	// over.
	saysDrain = regexp.MustCompile(`"action\\?":\s*\\?"drain\\?"`)
	// saysDrained matches what a drain prints, also one in a script.
	saysDrained = regexp.MustCompile(`(?:"|\\n)Drain acknowledged\.`)
	// maySayLeft matches what gc prints for each command that leaves, whatever became
	// of it, also as JSON. A script's own "no handoff yet" is not that.
	maySayLeft = regexp.MustCompile(`(?i)drain|restart|handoff:|"mode":`)
)

// isGC reports whether a command is gc. It can be called by a path, also one in a
// variable.
func isGC(word string) bool {
	return path.Base(word) == "gc" || strings.HasPrefix(word, "$")
}

// asksGC reports whether a call asks gc for this, also with flags before each of the
// names. Where a flag can have a value or none, either counts. An empty name is any.
func asksGC(c shellCall, names ...string) bool {
	if len(c.words) == 0 || !isGC(c.words[0]) {
		return false
	}
	reached, value := uint(1), false // bit n: n names can have been said; the next word can be a flag's value
	for _, word := range c.words[1:] {
		if strings.HasPrefix(word, "-") {
			value = !strings.Contains(word, "=")
			continue
		}
		next := uint(0)
		for said, name := range names {
			if reached&(1<<said) != 0 && (name == "" || name == word) {
				next |= 1 << (said + 1)
			}
		}
		if value {
			next |= reached
		}
		if all := next&(1<<len(names)) != 0; all || next == 0 {
			return all
		}
		reached, value = next, false
	}
	return false
}

// gcWords gives the words of a call behind gc and its own flags.
func gcWords(words []string) []string {
	if len(words) == 0 || !isGC(words[0]) {
		return nil
	}
	for words = words[1:]; len(words) > 0 && strings.HasPrefix(words[0], "--"); {
		if !strings.Contains(words[0], "=") && len(words) > 1 {
			words = words[1:] // the flag's value
		}
		words = words[1:]
	}
	return words
}

// leavesConversation reports whether a session ends its conversation with a call.
// In 375 of 433 conversations the model said a closing word after it and ended the
// turn, which answers nothing.
func leavesConversation(c shellCall) bool {
	return asksGC(c, "handoff") || asksGC(c, "session", "restart") || asksGC(c, "runtime", "request-restart") || asksGC(c, "runtime", "drain-ack")
}

// claimsOrLeaves reports whether a pool worker asks for its next work with a call,
// by the hook or by the wrapper that the Gas City pack has for it under any name
// (`gc <name> claim`). Its result says whether the session is over.
func claimsOrLeaves(c shellCall) bool {
	return asksGC(c, "", "claim") ||
		(asksGC(c, "hook") && slices.ContainsFunc(c.words, func(w string) bool { return strings.HasPrefix(w, "--drain-ack") }))
}

// didNotLeave reports whether a command that names a leave went by it, as by the
// branch of an if that was not taken. record is what Claude Code keeps of the
// command. It proves that only when the command came to its end, its output is here,
// that of the leave would be in it, and it has no word of one.
func didNotLeave(calls []shellCall, record json.RawMessage) bool {
	var r struct {
		Stdout      string `json:"stdout"`
		Stderr      string `json:"stderr"`
		Interrupted *bool  `json:"interrupted"`
		Background  string `json:"backgroundTaskId"`
		Elsewhere   string `json:"persistedOutputPath"`
	}
	return json.Unmarshal(record, &r) == nil && r.Interrupted != nil && !*r.Interrupted && r.Background == "" && r.Elsewhere == "" &&
		r.Stdout != "" && !maySayLeft.MatchString(r.Stdout+r.Stderr) &&
		!slices.ContainsFunc(calls, func(c shellCall) bool { return c.unseen && leavesConversation(c) })
}

// answersInSlack reports whether a session answers a line with a call. A reaction is
// no answer: the first one a session places says that it has the message, before the
// work starts.
func answersInSlack(c shellCall) bool {
	for i := range c.words {
		if words := gcWords(c.words[i:]); len(words) > 1 && words[0] == "slack" &&
			slices.Contains([]string{"reply-current", "publish", "publish-to-channel", "upload"}, words[1]) {
			return true
		}
	}
	return false
}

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
	had, open := false, slices.Clone(lines)
	leaving := map[string]bool{} // the tool calls with which the session began to leave
	ran := map[string][]shellCall{}
	for _, raw := range entries {
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
			ToolUseResult json.RawMessage `json:"toolUseResult"`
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
		// Only these two say when a command ran. Claude Code keeps a second copy of its
		// requests in entries of another type, and one can stand far behind the command.
		if e.Type == "assistant" || e.Type == "user" {
			_ = json.Unmarshal(e.Message.Content, &blocks) // a text, or another tool's input
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				ran[b.ID] = shellCalls(b.Input.Command)
				if slices.ContainsFunc(ran[b.ID], leavesConversation) {
					leaving[b.ID] = true
				}
				if !had {
					ran[b.ID] = slices.DeleteFunc(ran[b.ID], answersInSlack)
				}
			case "tool_result":
				calls := ran[b.ToolUseID]
				if (slices.ContainsFunc(calls, claimsOrLeaves) && saysDrain.Match(b.Content)) ||
					(!b.IsError && (toolResultRequestsRestart(b.Content) || saysDrained.Match(b.Content))) {
					leaving[b.ToolUseID] = true
				} else if len(blocks) == 1 && didNotLeave(calls, e.ToolUseResult) {
					delete(leaving, b.ToolUseID)
				}
				for _, zsh := range []bool{false, true} { // each reading of the command by itself
					answers := slices.DeleteFunc(slices.Clone(calls), func(c shellCall) bool { return c.zsh != zsh || !answersInSlack(c) })
					if b.IsError || len(answers) == 0 || len(slackTookIt.FindAll(b.Content, -1)) < len(answers) {
						continue
					}
					open = slices.DeleteFunc(open, func(names []string) bool {
						return slices.ContainsFunc(names, func(name string) bool {
							return name != "" && slices.ContainsFunc(answers, func(c shellCall) bool {
								return slices.ContainsFunc(c.words, func(word string) bool { return word == name || strings.HasSuffix(word, "="+name) })
							})
						})
					})
					if len(open) == 0 {
						return true
					}
				}
			}
		}
		if !had {
			had = given(raw)
		} else if e.Type == "assistant" && e.Message.StopReason == "end_turn" && len(leaving) == 0 {
			return true
		}
	}
	return false
}

// endedConversation reads what Claude Code kept of a conversation, below projects
// in the folder of its working directory. The end of a long one is enough: the
// line was given to it shortly before it ended.
func endedConversation(projects, conversation string) (found [][]json.RawMessage) {
	for _, kept := range keptConversations(projects, conversation) {
		found = append(found, kept.entries)
	}
	return found
}

// keptConversation is a conversation's own file. whole is false when only its end was read.
type keptConversation struct {
	entries []json.RawMessage
	whole   bool
}

func keptConversations(projects, conversation string) (found []keptConversation) {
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
		info, err := os.Stat(path) // it only grows
		found = append(found, keptConversation{entries, err == nil && info.Size() <= ingestionReadLimit})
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
