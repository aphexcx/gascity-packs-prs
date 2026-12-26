package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The look into an ended conversation is measured against commands that sessions really
// ran. testdata/real_commands.txt holds them as forms (formOf), without a word of their
// own, and what the look says of each. A change of the look that alters an answer alters
// it there too, by REAL_COMMANDS_ANSWERS=1, so that its diff shows every form that it
// reads in another way. REAL_COMMANDS_FROM=<folder of the conversations> makes the list
// again from the last 30 days.
const realCommandsFile = "testdata/real_commands.txt"

// realCommand is a line of the list.
type realCommand struct {
	count  int
	answer string
	marks  string // of its end, as marksOf gives them
	form   string
}

// look gives what the look says of a form now.
func (r realCommand) look() string {
	c := endedWith(strings.Split(r.marks, ","))
	c.command = r.form
	var lines []string
	for _, name := range numbered.FindAllString(r.form, -1) {
		if name[0] == 'T' && !slices.Contains(lines, name) {
			lines = append(lines, name)
		}
	}
	return answerOf(c, lines)
}

// lineBreak stands for the end of a line in a form. No form has another character that
// is not ASCII.
const lineBreak = " ¶ "

func readRealCommands(t *testing.T) (head []string, rows []realCommand) {
	t.Helper()
	list, err := os.ReadFile(realCommandsFile)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(list)) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "#") {
			head = append(head, line)
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("%q has %d fields, want 4", line, len(fields))
		}
		count, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, realCommand{count, fields[1], fields[2], strings.ReplaceAll(fields[3], lineBreak, "\n")})
	}
	return head, rows
}

func writeRealCommands(t *testing.T, head []string, rows []realCommand) {
	t.Helper()
	var list strings.Builder
	for _, line := range head {
		list.WriteString(line + "\n")
	}
	for _, r := range rows {
		fmt.Fprintf(&list, "%d\t%s\t%s\t%s\n", r.count, r.answer, r.marks, strings.ReplaceAll(r.form, "\n", lineBreak))
	}
	if err := os.WriteFile(realCommandsFile, []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The look says of every command that a session really ran what it said before.
func TestRealCommands(t *testing.T) {
	head, rows := readRealCommands(t)
	if len(rows) < 1000 {
		t.Fatalf("%d forms, want the whole list", len(rows))
	}
	forms, commands := 0, 0
	for i, r := range rows {
		if now := r.look(); now != r.answer {
			forms++
			commands += r.count
			if rows[i].answer = now; os.Getenv("REAL_COMMANDS_ANSWERS") == "" && forms <= 50 {
				t.Errorf("%s\n\tended with %q, %d times: %s, want %s", r.form, r.marks, r.count, now, r.answer)
			}
		}
	}
	if forms > 0 && os.Getenv("REAL_COMMANDS_ANSWERS") != "" {
		writeRealCommands(t, head, rows)
	}
	if forms > 0 {
		t.Logf("%d forms of %d commands have another answer; REAL_COMMANDS_ANSWERS=1 puts it into the list", forms, commands)
	}
}

// formWord matches a word of a form: one of the shell's or of gc's, or a placeholder,
// each also with a placeholder in front of it or behind it.
var formWord = func() *regexp.Regexp {
	words := []string{`\d`, `[TE]\d{1,3}`, `c?s?o?O?S?`, "cat", "echo", "in", "esac"}
	for _, kept := range slices.Concat(keptWords, blockWords) {
		for _, word := range strings.Split(kept, "-") {
			words = append(words, regexp.QuoteMeta(word))
		}
	}
	return regexp.MustCompile(`^w?(?:` + strings.Join(words, "|") + `)?w?$`)
}()

// ownWords are the words of a form that are none of these.
func ownWords(form string) []string {
	words := regexp.MustCompile(`[^\n -~]|\w+`).FindAllString(strings.ReplaceAll(form, `\n`, " "), -1)
	return slices.DeleteFunc(words, formWord.MatchString)
}

// The list is public. It holds no path, address, name or key of anybody, and a command
// that has one leaves none of it in its form.
func TestRealCommandsHoldNoWordOfTheirOwn(t *testing.T) {
	head, rows := readRealCommands(t)
	for _, line := range head {
		if !regexp.MustCompile(`^# [\w .,:;()=-]*$`).MatchString(line) {
			t.Errorf("%q: want a plain sentence", line)
		}
	}
	marks := regexp.MustCompile(`^(?:(?:unended|unrecorded|failed|beside|drain|drained|restarts|interrupted|background|elsewhere|empty|word|receipts=\d+)(?:,|$))*$`)
	for _, r := range rows {
		if own := ownWords(r.form); len(own) > 0 {
			t.Errorf("%s: holds %q", r.form, own)
		}
		if !marks.MatchString(r.marks) || !regexp.MustCompile(`^(?:open|closed)(?: T\d+)*$`).MatchString(r.answer) {
			t.Errorf("%s: %q ended with %q", r.form, r.answer, r.marks)
		}
	}
	for _, private := range []string{
		"/home/example/notes", "someone@example.com", "xoxb-1-example", "sk-example0123", "1767348000.000100", "C0EXAMPLE", "été", "example", "10.1.2.3",
	} {
		if len(ownWords(private)) == 0 {
			t.Errorf("%q would not be found in the list", private)
		}
		for _, around := range []string{
			"gc handoff %s", "gc handoff '%s'", "gc handoff \"%s\"", "gc handoff \"it's %s $(cat %s) ${X:-%s}\"", "%s=%s gc handoff --%s=%s -x%s", "cat <<'%s'\ngc handoff %s\n%s\n# %s",
			"bash <<EOF\ngc handoff $%s `%s` \\%s\nEOF", "bash -c 'gc handoff %s'; %s | %s >%s 2>>%s", "gc handoff '%s", "gc handoff \"%s", "gc slack publish --thread-ts %s --body '%s",
			"cat <<%s\n%s gc handoff", "case %s in %s) gc handoff %s;; esac", "gc handoff ${%s#%s} ${%s[%s]}", "gc '%s; gc handoff %s'", "%s/gc handoff; %s() { %s; }",
		} {
			command := strings.ReplaceAll(around, "%s", private)
			if form, _ := formOf(command); len(ownWords(form)) > 0 {
				t.Errorf("%s: its form %s holds %q", command, form, ownWords(form))
			}
		}
	}
}

// A form keeps what the reading depends on.
func TestFormOf(t *testing.T) {
	for command, want := range map[string]string{
		"cd /tmp && FOO=1 exec /usr/local/bin/gc handoff 'context is full' \"$(cat note.md)\" 2>&1 | tail -n 3":                "w=w exec w/gc handoff 2>&1 | cat",
		"date -u; gc slack reply-current --conversation-id C1 --reply-to 1767348000.000100 --body-file answer.md":              "gc slack reply-current T1",
		"gc slack publish --thread-ts=\"1767348000.000200\" --body \"it's $X\" >note; git log":                                 "gc slack publish --w=T1 >w; w",
		"cat > a.md <<'EOF'\nit's time\nto run\nEOF\nbash leave.sh -clean; gc runtime drain-ack":                               "cat >w <<'E1'\nw'w\nE1\nbash w -c; gc runtime drain-ack",
		"timeout -s TERM 60 bash -lc 'if true; then gc hook --claim --drain-ack --json; fi'":                                   "timeout -s w 0 bash -c 'if cat; then gc hook --w --drain-ack; fi'",
		"leave() { bash <<'EOF'; }\ngc runtime drain-ack\nEOF\nleave >/dev/null":                                               "w() { bash <<'E1'; }\ngc runtime drain-ack\nE1\nw",
		"echo \"${1:-it's empty}\"\ngc handoff \"see: the gc runtime drain-ack of $(date +%s) `id`\"":                          "echo \"${w:-w'w w}\"\ngc handoff \"w w gc runtime drain-ack `w`\"",
		"git commit -m 'when it is over; gc handoff the rest'":                                                                 "w 'w; gc handoff'",
		"if ./full\t; then\n\tgc\thandoff 'x\ty'\t# now\nfi; echo \"\x1b[0m\"":                                                 "if w/w; then gc handoff w # w\nfi",
		"gc bd show gp-1 --json | jq -r '.[0].title'; for i in 1 2; do sleep 1; done; if [ -f x ]; then gc handoff \"$S\"; fi": "w; if cat; then gc handoff; fi",
	} {
		if got, _ := formOf(command); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", command, got, want)
		}
	}
}

// TestMakeRealCommands makes the list, where a folder with conversations is named. A
// command whose form gets another answer than the command itself is kept out, and so is
// one of which its form names nothing any more and leaves the line closed.
func TestMakeRealCommands(t *testing.T) {
	projects := os.Getenv("REAL_COMMANDS_FROM")
	if projects == "" {
		t.Skip("REAL_COMMANDS_FROM names no folder")
	}
	const days = 30
	now := time.Now().UTC()
	kept := map[realCommand]int{}
	all, other, nameless := 0, 0, 0
	if err := commandsRan(projects, now.AddDate(0, 0, -days), func(c commandRan) {
		all++
		form, lines := formOf(c.command)
		r := realCommand{marks: strings.Join(marksOf(c), ","), form: form}
		r.answer = r.look()
		var numbers []string
		for number := range lines {
			numbers = append(numbers, number)
		}
		slices.SortFunc(numbers, func(a, b string) int { return strings.Index(form, lines[a]) - strings.Index(form, lines[b]) })
		was := answerOf(c, numbers)
		for number, name := range lines {
			was = strings.ReplaceAll(was, number, name)
		}
		switch {
		case was != r.answer:
			other++
		case r.answer == "closed" && !namedInForm.MatchString(form):
			nameless++
		default:
			kept[r]++
		}
	}); err != nil {
		t.Fatal(err)
	}
	var rows []realCommand
	for r, count := range kept {
		r.count = count
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b realCommand) int {
		return strings.Compare(a.form+"\t"+a.marks, b.form+"\t"+b.marks)
	})
	writeRealCommands(t, []string{
		"# What the look into an ended conversation says of commands that sessions ran, see real_commands_test.go.",
		fmt.Sprintf("# %d commands of the %d days to %s that name a leave, a claim or an answer in Slack.", all, days, now.Format("2006-01-02")),
		fmt.Sprintf("# %d of them are in the forms below. Of %d the form names none of these and is closed, and of %d it has another answer than the command.", all-nameless-other, nameless, other),
		"# How many commands, the answer, the marks of their end, the form. w is a word, 0 a number, T1 a line in Slack, E1 the end of a text.",
	}, rows)
	t.Logf("%d commands, %d without a name, %d with another answer, %d forms", all, nameless, other, len(rows))
}

// namesALeave matches a command that names a leave, a claim or an answer in Slack.
var namesALeave = regexp.MustCompile(`(?s)(?:gc|\$\{?\w*(?i:gc)\w*\}?)["']?\s.*?(?:handoff|session\s+restart|request-restart|drain-ack|claim)|slack\s+(?:reply-current|publish|upload)`)

// commandRan is a command of a session's own shell tool and what Claude Code keeps of
// its end. result is empty when there is none.
type commandRan struct {
	command        string
	result, record json.RawMessage
	failed, beside bool // beside: other results stand in the same entry
}

// commandsRan reads the conversations below projects, where endedConversation finds
// them, and takes from their entries since a time each command that names a leave, a
// claim or an answer. An entry without such a command, or the result of one, is passed by
// unread, so also each line of a person. A conversation that was taken up again repeats
// its entries: each call counts once.
func commandsRan(projects string, since time.Time, take func(commandRan)) error {
	paths, err := filepath.Glob(filepath.Join(projects, "*", "*.jsonl"))
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || info.ModTime().Before(since) {
			continue
		}
		if err := commandsIn(path, since, seen, take); err != nil {
			return err
		}
	}
	return nil
}

func commandsIn(path string, since time.Time, seen map[string]bool, take func(commandRan)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	open := map[string]commandRan{}
	for in := bufio.NewReaderSize(f, 1<<20); ; {
		line, err := in.ReadBytes('\n')
		called := bytes.Contains(line, []byte(`"tool_use"`)) && bytes.Contains(line, []byte(`"command"`)) && namesALeave.Match(bytes.ReplaceAll(line, []byte(`\"`), []byte(`"`)))
		ended := false
		if bytes.Contains(line, []byte(`"tool_result"`)) {
			for id := range open {
				ended = ended || bytes.Contains(line, []byte(id))
			}
		}
		if called || ended {
			takeEntry(line, since, seen, open, take)
		}
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
	}
	for _, c := range open {
		take(c)
	}
	return nil
}

func takeEntry(line []byte, since time.Time, seen map[string]bool, open map[string]commandRan, take func(commandRan)) {
	var e struct {
		IsSidechain bool      `json:"isSidechain"`
		Timestamp   time.Time `json:"timestamp"`
		Message     struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		ToolUseResult json.RawMessage `json:"toolUseResult"`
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
	if json.Unmarshal(line, &e) != nil || e.IsSidechain || e.Timestamp.Before(since) {
		return
	}
	_ = json.Unmarshal(e.Message.Content, &blocks) // another tool's input can have another form
	for _, b := range blocks {
		if c, ok := open[b.ToolUseID]; ok && b.Type == "tool_result" {
			delete(open, b.ToolUseID)
			c.result, c.record, c.failed, c.beside = b.Content, e.ToolUseResult, b.IsError, len(blocks) != 1
			if len(c.result) == 0 {
				c.result = json.RawMessage("null")
			}
			take(c)
		}
		if b.Type == "tool_use" && namesALeave.MatchString(b.Input.Command) && !seen[b.ID] {
			seen[b.ID], open[b.ID] = true, commandRan{command: b.Input.Command}
		}
	}
}

// marksOf gives what the look reads in a command's end, and none of its words.
func marksOf(c commandRan) (marks []string) {
	if c.result == nil {
		return []string{"unended"}
	}
	mark := func(name string, is bool) {
		if is {
			marks = append(marks, name)
		}
	}
	mark("failed", c.failed)
	mark("beside", c.beside)
	mark("drain", saysDrain.Match(c.result))
	mark("drained", saysDrained.Match(c.result))
	mark("restarts", toolResultRequestsRestart(c.result))
	var r struct {
		Stdout      string `json:"stdout"`
		Stderr      string `json:"stderr"`
		Interrupted *bool  `json:"interrupted"`
		Background  string `json:"backgroundTaskId"`
		Elsewhere   string `json:"persistedOutputPath"`
	}
	if json.Unmarshal(c.record, &r) != nil || r.Interrupted == nil {
		mark("unrecorded", true)
	} else {
		mark("interrupted", *r.Interrupted)
		mark("background", r.Background != "")
		mark("elsewhere", r.Elsewhere != "")
		mark("empty", r.Stdout == "")
		mark("word", maySayLeft.MatchString(r.Stdout+r.Stderr))
	}
	if n := len(slackTookIt.FindAll(c.result, -1)); n > 0 {
		mark(fmt.Sprintf("receipts=%d", n), true)
	}
	return marks
}

// endedWith is an end of a command that has these marks and says no more.
func endedWith(marks []string) (c commandRan) {
	has := func(mark string) bool { return slices.Contains(marks, mark) }
	if has("unended") {
		return c
	}
	said, record := "w", map[string]any{"stdout": "w", "stderr": "", "interrupted": has("interrupted")}
	for mark, words := range map[string]string{"drain": `{"action":"drain"}`, "drained": "\nDrain acknowledged.", "restarts": "\nHandoff: requesting restart"} {
		if has(mark) {
			said += words
		}
	}
	for mark, field := range map[string]string{"background": "backgroundTaskId", "elsewhere": "persistedOutputPath"} {
		if has(mark) {
			record[field] = "w"
		}
	}
	if has("empty") {
		record["stdout"] = ""
	}
	if has("word") {
		record["stderr"] = "drain"
	}
	for _, mark := range marks {
		var n int
		if _, err := fmt.Sscanf(mark, "receipts=%d", &n); err == nil {
			said += strings.Repeat("\n\"delivered\": true", n)
		}
	}
	c.result, _ = json.Marshal(said)
	if !has("unrecorded") {
		c.record, _ = json.Marshal(record)
	}
	c.failed, c.beside = has("failed"), has("beside")
	return c
}

// answerOf is what the look says of a command that ran after a line was given: open or
// closed for the line and the closing word behind the command, and which of these lines
// the command answers itself.
func answerOf(c commandRan, lines []string) string {
	raw := func(v any) json.RawMessage {
		text, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return text
	}
	entries := []json.RawMessage{raw(givenEntry), raw(saidEntry("tool_use", map[string]any{"type": "tool_use", "id": "call", "input": map[string]any{"command": c.command}}))}
	if c.result != nil {
		blocks := []map[string]any{{"type": "tool_result", "tool_use_id": "call", "content": c.result, "is_error": c.failed}}
		if c.beside {
			blocks = append(blocks, map[string]any{"type": "text"})
		}
		entry := map[string]any{"type": "user", "message": map[string]any{"content": blocks}}
		if c.record != nil {
			entry["toolUseResult"] = c.record
		}
		entries = append(entries, raw(entry))
	}
	given := func(entry json.RawMessage) bool { return bytes.Contains(entry, []byte(`"the line"`)) }
	answer := "open"
	if answeredAfter(append(slices.Clone(entries), raw(saidEntry("end_turn"))), given, [][]string{{"none"}}) {
		answer = "closed"
	}
	for _, line := range lines {
		if answeredAfter(entries, given, [][]string{{line}}) {
			answer += " " + line
		}
	}
	return answer
}
