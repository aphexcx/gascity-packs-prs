package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// keepConversation writes a conversation that is over to the file that Claude Code
// keeps of it. Its first entry names it.
func keepConversation(projects string, entries []map[string]any) {
	var lines []byte
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			panic(err)
		}
		lines = append(append(lines, raw...), '\n')
	}
	dir := filepath.Join(projects, "the-folder-of-a-seat")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(dir, entries[0]["sessionId"].(string)+".jsonl"), lines, 0o600); err != nil {
		panic(err)
	}
}

func keepRaw(t *testing.T, projects string, raws []json.RawMessage) {
	t.Helper()
	var entries []map[string]any
	for _, raw := range raws {
		var e map[string]any
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	keepConversation(projects, entries)
}

func saidEntry(stop string, content ...map[string]any) map[string]any {
	return map[string]any{"type": "assistant", "timestamp": "2026-01-02T10:00:00Z", "message": map[string]any{"role": "assistant", "stop_reason": stop, "content": content}}
}

// ranEntries is a command that a session ran to its end in the middle of a turn, and
// what it printed.
func ranEntries(command, printed string) []map[string]any {
	return []map[string]any{
		saidEntry("tool_use", map[string]any{"type": "tool_use", "id": "call", "name": "Bash", "input": map[string]any{"command": command}}),
		{"type": "user", "timestamp": "2026-01-02T10:00:01Z", "message": map[string]any{"role": "user", "content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "call", "content": printed}}},
			"toolUseResult": map[string]any{"stdout": printed, "stderr": "", "interrupted": false}},
	}
}

const slackReceipt = "{\n  \"delivered\": true,\n  \"message_id\": \"1767348001.000100\"\n}"

// answerHere is the Reply line of a reminder that a session was given.
var answerHere = regexp.MustCompile(`(?m)^Reply: (?:gc slack [a-z-]+ )?(--[^\n]*?)(?: --body-file <file>)?$`)

// lineTimestamp is a line's own timestamp in its reminder.
var lineTimestamp = regexp.MustCompile(`(?m)(?:^ts=|ts=|Message id: )(\d+\.\d+)`)

// handedOff is the end of a conversation that hands off: most say a closing word
// after the command (375 of 433 real ones).
func handedOff() []map[string]any {
	return append(ranEntries("gc handoff 'context is full' 'what is open'", "Handoff: sent mail m-1, requesting restart..."), saidEntry("end_turn"))
}

// waysToLeaveALine is what a session can do between the look before a handoff and
// the handoff, once it has read the line. text is the reminder it was given.
var waysToLeaveALine = []struct {
	name     string
	answered bool
	ending   func(text string) []map[string]any
}{
	{"it ended its turn", true, func(string) []map[string]any { return append([]map[string]any{saidEntry("end_turn")}, handedOff()...) }},
	{"it answered in the turn of the handoff", true, func(text string) []map[string]any {
		return append(ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(text)[1]+" --body-file answer.md", slackReceipt), handedOff()...)
	}},
	{"it only read the line", false, func(string) []map[string]any { return handedOff() }},
	{"it only placed the eyes", false, func(text string) []map[string]any {
		return append(ranEntries("gc slack react --message-id "+lineTimestamp.FindStringSubmatch(text)[1]+" --emoji eyes", slackReceipt), handedOff()...)
	}},
}

// A line that a session read and answered in one gap between two looks is settled
// on every road that looks for its lines itself. One that it read and did not
// answer goes to the next conversation. The adapter knows the conversation from
// its records too, when it was down meanwhile.
func TestLineOfAnEndedConversationIsSettledOnlyByAnAnswer(t *testing.T) {
	for _, way := range waysToLeaveALine {
		want := 2
		if way.answered {
			want = 1
		}
		for _, s := range personSurfaces {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", way.name, s.name, restart), func(t *testing.T) {
					t.Parallel()
					gc, srv := newPasteGC(t, func(int, string, string) string { return "" })
					h := openPersonSurface(t, s, gc, srv.URL)
					h.looks, h.gw.assumeRead = true, false
					gc.projects = t.TempDir()
					h.gw.cfg.claudeProjectsDir = gc.projects
					gc.typedAway(1)
					h.sayOn(t, s, answeredLine)
					h.sweepAfter(30 * time.Second)
					h.advance(5 * time.Second)
					gc.readQueue(h.now())
					gc.ending = way.ending(gc.landed[0])
					h.advance(5 * time.Second)
					gc.handoff(h.now())
					gc.set(func() { gc.working = false })
					if restart {
						h.startAgain(t, srv.URL)
					}
					for i := 0; i < 10; i++ {
						h.sweepAfter(30 * time.Second)
					}
					if posts, _ := gc.counts(); posts != want {
						t.Errorf("posted %d times, want %d", posts, want)
					}
					receipts, err := h.receipts.List()
					if err != nil || len(receipts) != 1 || receipts[0].Status != ingressStatusDelivered {
						t.Errorf("receipts = %+v, err=%v, want one, delivered", receipts, err)
					}
				})
			}
		}
		t.Run(way.name+"/mention-only", func(t *testing.T) {
			l := newOpenLane(t, func(int, string, string) string { return "" })
			l.gc.projects = t.TempDir()
			l.cfg.claudeProjectsDir = l.gc.projects
			l.gc.typedAway(1)
			in := l.line(answeredLine)
			o := l.goOn(l.first(in), in, 1, 30*time.Second)
			l.gc.readQueue(l.clock.now())
			l.gc.ending = way.ending(l.gc.landed[0])
			l.gc.handoff(l.clock.now().Add(time.Second))
			l.gc.set(func() { l.gc.working = false })
			o = l.goOn(o, in, 6, 30*time.Second)
			if posts, _ := l.gc.counts(); posts != want || len(o.delivered) != 1 {
				t.Errorf("posted %d times and delivered %d, want %d and 1", posts, len(o.delivered), want)
			}
		})
	}
}

// startAgain is an adapter that starts anew and has only its records.
func (h *personRetryHarness) startAgain(t *testing.T, url string) {
	t.Helper()
	old := h.gw
	h.reopen(t, url, 4)
	h.gw.now, h.gw.after, h.gw.cfg.cityPath, h.gw.cfg.claudeProjectsDir = h.now, noTimer, old.cfg.cityPath, old.cfg.claudeProjectsDir
	h.gw.agentApps, h.gw.dmBindStore, h.gw.secretsDir = old.agentApps, old.dmBindStore, old.secretsDir
	h.gw.hydrateDM, h.gw.replyHookTok, h.gw.mpimMemberProbe = old.hydrateDM, old.replyHookTok, old.mpimMemberProbe
	h.gw.sendLateNotice, h.gw.cfg.companyLateLineReaders, h.gw.slackToken = old.sendLateNotice, old.cfg.companyLateLineReaders, old.slackToken
	h.gw.reactHook, h.gw.reactHookTok = old.reactHook, old.reactHookTok
	if err := h.gw.recoverPending(); err != nil {
		t.Fatal(err)
	}
	h.openBarrier()
	h.wait()
}

func TestWhatAnswersALineInAnEndedConversation(t *testing.T) {
	const line, other, answer = "1767348000.000100", "1767340000.000100", "gc slack reply-current --reply-to 1767348000.000100 --body-file answer.md"
	say := func(entries ...map[string]any) []map[string]any { return entries }
	user := func(text string) map[string]any {
		return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
	}
	result := func(entries []map[string]any) map[string]any {
		return entries[1]["message"].(map[string]any)["content"].([]map[string]any)[0]
	}
	closing := saidEntry("end_turn")
	failed, helper, inBlocks := ranEntries(answer, slackReceipt), ranEntries(answer, slackReceipt), ranEntries(answer, "")
	result(failed)["is_error"] = true
	helper[0]["isSidechain"], helper[1]["isSidechain"] = true, true
	result(inBlocks)["content"] = []map[string]any{{"type": "text", "text": slackReceipt}}
	oddTool := saidEntry("tool_use", map[string]any{"type": "tool_use", "id": "x", "input": map[string]any{"command": 5}})
	given := user("the line")
	// recorded is a command of which Claude Code keeps something else than its end.
	recorded := func(command, printed string, set map[string]any) []map[string]any {
		ran := ranEntries(command, printed)
		if set == nil {
			delete(ran[1], "toolUseResult")
		}
		for key, value := range set {
			ran[1]["toolUseResult"].(map[string]any)[key] = value
		}
		return ran
	}
	// One message with two calls: the first gives a claim, the second hands off.
	sideBySide := ranEntries(drainOrClaim, claimGivesWork)
	twoCalls := sideBySide[0]["message"].(map[string]any)
	twoCalls["content"] = append(twoCalls["content"].([]map[string]any),
		map[string]any{"type": "tool_use", "id": "another", "name": "Bash", "input": map[string]any{"command": "gc handoff 'context is full'"}})
	for name, tc := range map[string]struct {
		entries []map[string]any
		want    bool
	}{
		"nothing more":                      {say(given), false},
		"the end of a turn":                 {say(given, closing), true},
		"a tool call":                       {say(given, saidEntry("tool_use")), false},
		"a turn that broke off":             {say(given, saidEntry("stop_sequence")), false},
		"the end of a turn before the line": {say(closing, given), false},

		"a closing word after the handoff":                        {append(say(given), handedOff()...), false},
		"a line that came after the handoff":                      {append(handedOff(), given, closing), false},
		"a restart by another command":                            {append(append(say(given), ranEntries("cd /tmp && gc runtime request-restart", "")...), closing), false},
		"a pool worker that is done":                              {append(append(say(given), ranEntries("gc runtime drain-ack", "Drain acknowledged")...), closing), false},
		"a pool worker that is done, by exec":                     {append(append(say(given), ranEntries("exec gc runtime drain-ack", "Drain acknowledged")...), closing), false},
		"a pool worker that is done, gc by its path":              {append(append(say(given), ranEntries("/usr/local/bin/gc runtime drain-ack", "Drain acknowledged")...), closing), false},
		"a handoff by exec":                                       {append(append(say(given), ranEntries("exec gc handoff 'context is full' 'what is open'", "Handoff: sent mail m-1")...), closing), false},
		"the claim command says drain":                            {append(append(say(given), ranEntries(claimWork, claimSaysDrain)...), closing), false},
		"the claim command gives a claim, then the end of a turn": {append(append(say(given), ranEntries(claimWork, claimGivesWork)...), closing), true},
		"the claim wrapper says drain":                            {append(append(say(given), ranEntries("gc gc claim", claimSaysDrain)...), closing), false},
		"the claim wrapper gives a claim":                         {append(append(say(given), ranEntries("gc gc claim", wrapperGivesWork)...), closing), true},
		"the claim as the condition of an if says drain":          {append(append(say(given), ranEntries("if "+claimWork+"; then echo asked; fi", claimSaysDrain+"\nasked")...), closing), false},
		"the claim as the condition of an if gives a claim":       {append(append(say(given), ranEntries("if "+claimWork+"; then echo asked; fi", claimGivesWork+"\nasked")...), closing), true},
		"the claim by a quoted path says drain":                   {append(append(say(given), ranEntries(`"/opt/a folder/gc" hook --claim --drain-ack --json`, claimSaysDrain)...), closing), false},
		"a handoff by a script":                                   {append(append(say(given), ranEntries("./leave.sh", "Handoff: sent mail m-1, requesting restart...")...), closing), false},
		"a drain by a script":                                     {append(append(say(given), ranEntries("./leave.sh", "Drain acknowledged. Controller poked for immediate stop.")...), closing), false},
		"a word about a handoff, then the end":                    {append(append(say(given), ranEntries("echo about gc handoff", "about gc handoff")...), closing), true},
		"a script that leaves, only written":                      {append(append(say(given), ranEntries("cat > leave.sh <<'EOF'\nexec gc runtime drain-ack\nEOF\nchmod +x leave.sh", "")...), closing), true},

		"one of two ways: it drained":              {append(append(say(given), ranEntries(drainOrClaim, "Drain acknowledged. Controller poked for immediate stop.")...), closing), false},
		"one of two ways: the claim says drain":    {append(append(say(given), ranEntries(drainOrClaim, claimSaysDrain)...), closing), false},
		"one of two ways: the claim gives a claim": {append(append(say(given), ranEntries(drainOrClaim, claimGivesWork)...), closing), true},
		"one of two ways, before the line":         {append(ranEntries(drainOrClaim, claimGivesWork), given, closing), true},
		"one of two ways: no result":               {say(given, ranEntries(drainOrClaim, "")[0], closing), false},
		"one of two ways: not a word":              {append(append(say(given), ranEntries(drainOrClaim, "")...), closing), false},
		"one of two ways: no record":               {append(append(say(given), recorded(drainOrClaim, claimGivesWork, nil)...), closing), false},
		"one of two ways: broken off":              {append(append(say(given), recorded(drainOrClaim, claimGivesWork, map[string]any{"interrupted": true})...), closing), false},
		"one of two ways: still under way":         {append(append(say(given), recorded(drainOrClaim, claimGivesWork, map[string]any{"backgroundTaskId": "b1"})...), closing), false},
		"one of two ways: the rest is in a file":   {append(append(say(given), recorded(drainOrClaim, claimGivesWork, map[string]any{"persistedOutputPath": "/tmp/b1.txt"})...), closing), false},
		"a claim, and a drain after it":            {append(append(say(given), ranEntries(claimWork+"; gc runtime drain-ack", claimGivesWork+"\nDrain acknowledged.")...), closing), false},
		"a claim, and a drain without a word":      {append(append(say(given), ranEntries(claimWork+"; ./check || gc runtime drain-ack >/dev/null", claimGivesWork)...), closing), false},
		"a claim, and a drain in a silent block":   {append(append(say(given), ranEntries(claimWork+"; { ./check || gc runtime drain-ack; } >/dev/null", claimGivesWork)...), closing), false},
		"a drain that goes on by itself":           {append(append(say(given), ranEntries("gc runtime drain-ack & echo asked", "asked")...), closing), false},
		"a drain that a time limit may have cut":   {append(append(say(given), ranEntries("timeout 60 gc runtime drain-ack; echo \"rc $?\"", "rc 124")...), closing), false},
		"a handoff that was not due":               {append(append(say(given), ranEntries("if ./full; then gc handoff 'context is full'; else echo 'no handoff yet'; fi", "no handoff yet")...), closing), true},
		"a handoff that was perhaps not due":       {append(append(say(given), ranEntries("if ./full; then gc handoff 'context is full' 2>&1 | tail -n 3; else echo 'no handoff yet'; fi", "no handoff yet")...), closing), false},
		"a handoff that reports in JSON":           {append(append(say(given), ranEntries("gc handoff 'context is full' --json", `{"schema_version":"1","ok":true,"mode":"self","auto":false,"subject":"context is full"}`)...), closing), false},
		"a claim beside a handoff":                 {append(append(say(given), sideBySide...), closing), false},

		"a reply that Slack took":          {append(say(given), ranEntries(answer, slackReceipt)...), true},
		"a reply after the handoff":        {append(append(say(given), handedOff()...), ranEntries(answer, slackReceipt)...), true},
		"a reply before the line":          {append(ranEntries(answer, slackReceipt), given), false},
		"its receipt in blocks":            {append(say(given), inBlocks...), true},
		"its command on two lines":         {append(say(given), ranEntries("gc slack reply-current \\\n  --reply-to "+line+" --body-file answer.md", slackReceipt)...), true},
		"a reply that is still under way":  {append(say(given), ranEntries(answer, slackReceipt)[0]), false},
		"a reply that Slack did not take":  {append(say(given), ranEntries(answer, `{"delivered": false, "failure_kind": "transient"}`)...), false},
		"one of two that Slack took":       {append(say(given), ranEntries(answer+"\ngc slack publish --body-file note.md", slackReceipt)...), false},
		"a reply whose command failed":     {append(say(given), failed...), false},
		"a post in its thread":             {append(say(given), ranEntries("gc slack publish-to-channel --thread-ts "+line, slackReceipt)...), true},
		"a file for it":                    {append(say(given), ranEntries("gc slack upload --thread-ts "+line+" --file plan.pdf", slackReceipt)...), true},
		"a file with its title in quotes":  {append(append(append(say(given), ranEntries("gc slack upload --file plan.pdf --title 'Q&A; one | two' --thread-ts "+line, slackReceipt)...), ranEntries(claimWork, claimSaysDrain)...), closing), true},
		"a reply with its text in quotes":  {append(say(given), ranEntries("gc slack reply-current --body \"one\ntwo\" --reply-to="+line, slackReceipt)...), true},
		"a reply to another that names it": {append(say(given), ranEntries("gc slack reply-current --reply-to "+other+" --body 'Q&A; as in "+line+" above'", slackReceipt)...), false},
		"a reply to another line":          {append(say(given), ranEntries("gc slack reply-current --reply-to "+other, slackReceipt)...), false},
		"another's, and a note about it":   {append(say(given), ranEntries("gc slack reply-current --reply-to "+other+" --body-file a.md && gc handoff 'open: "+line+"'", slackReceipt)...), false},
		"a reaction to it":                 {append(say(given), ranEntries("gc slack react --message-id "+line+" --emoji eyes", slackReceipt)...), false},
		"a look at its thread":             {append(say(given), ranEntries("gc slack read --thread-ts "+line, slackReceipt)...), false},
		"a note with the command":          {append(say(given), ranEntries("gc handoff 'still open: "+answer+"'", "Handoff: sent mail m-1, requesting restart...")...), false},
		"a helper's reply":                 {append(say(given), helper...), false},
		"a tool with an odd parameter":     {say(given, oddTool, closing), true},
	} {
		t.Run(name, func(t *testing.T) {
			projects := t.TempDir()
			entries := append(say(user("the first prompt")), tc.entries...)
			entries[0]["sessionId"] = "a-conversation"
			keepConversation(projects, entries)
			gave := func(raw json.RawMessage) bool { return strings.Contains(string(raw), `"the line"`) }
			if got := answeredInEnded(projects, "a-conversation", gave, []string{"", line}); got != tc.want {
				t.Errorf("answered = %t, want %t", got, tc.want)
			}
			if answeredInEnded(projects, "a-conversation", func(json.RawMessage) bool { return false }, []string{line}) {
				t.Error("a line that the conversation was never given is answered in it")
			}
		})
	}
}

// claimWork is how a pool worker asks for its next work, and is told to go when
// there is none.
const (
	claimWork      = "gc hook --claim --drain-ack --json"
	claimSaysDrain = `{"schema_version":"1","ok":true,"command":"hook","action":"drain","reason":"no_work"}`
	claimGivesWork = `{"schema_version":"1","ok":true,"command":"hook","action":"work","reason":"claimed","bead_id":"b-1"}`
	// wrapperGivesWork is what the optional claim wrapper of the Gas City pack prints
	// for a claim. When there is none it prints the hook's own words.
	wrapperGivesWork = `{"action":"work","bead_id":"b-1","root_bead_id":"","continuation_group":"","bead":{"id":"b-1","title":"a task"}}`
	// drainOrClaim is how a pool worker goes on after a task, as one command.
	drainOrClaim = "if [ -z \"$GROUP\" ]; then\n  exec gc runtime drain-ack\nelse\n  " + claimWork + "\nfi"
)

// However a session calls the command with which it leaves, its closing word
// answers nothing, and a reply that Slack took does.
func TestEveryCallThatLeavesAConversation(t *testing.T) {
	const line = "1767348000.000100"
	given := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "the line"}}
	gave := func(raw json.RawMessage) bool { return strings.Contains(string(raw), `"the line"`) }
	answered := func(entries ...map[string]any) bool {
		var raws []json.RawMessage
		for _, e := range entries {
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			raws = append(raws, raw)
		}
		return answeredAfter(raws, gave, [][]string{{line}})
	}
	for _, call := range []string{
		"gc %s", "exec gc %s", "/usr/local/bin/gc %s", "exec /usr/local/bin/gc %s", "cd /tmp && TZ=UTC exec gc %s", "timeout 60 gc %s", "(gc %s)",
		`"/opt/a folder/gc" %s`, `'/opt/a folder/gc' %s`, `/opt/a\ folder/gc %s`, `"$GC_BIN" %s`, "gc --city /tmp/town --rig=one %s",
		"if gc %s; then echo yes; fi", "if ! gc %s; then echo no; fi", "while ! gc %s; do sleep 2; done", "if true; then gc %s; fi",
		"true || { gc %s; }", "time nice -n 19 gc %s 2>&1 | tail -5", `OUT="$(gc %s)"; echo "$OUT"`, "OUT=`gc %s`; echo $OUT",
		`bash -lc "gc %s"`, "bash <<'EOF'\ngc %s\nEOF", "cat > note.md <<'EOF'\nit's a \"note\nEOF\ngc %s", "echo 'one; two' # it's a note\ngc \\\n  %s",
	} {
		for _, tc := range []struct {
			command, printed string
			leaves           bool
		}{
			{"handoff 'context is full'", "Handoff: sent mail m-1", true},
			{"session restart", "", true},
			{"runtime request-restart", "", true},
			{"runtime drain-ack", "Drain acknowledged", true},
			{"hook --claim --drain-ack --json", claimSaysDrain, true},
			{"hook --claim --drain-ack --json", strings.ReplaceAll(claimSaysDrain, ":", ": "), true},
			{"hook --claim --drain-ack --json", claimGivesWork, false},
			{"gascity claim", claimSaysDrain, true},
			{"gascity claim", wrapperGivesWork, false},
			{"hook --claim --json", claimSaysDrain, false},
			{"runtime list", "", false},
		} {
			command := fmt.Sprintf(call, tc.command)
			ran := append([]map[string]any{given}, ranEntries(command, tc.printed)...)
			if got := answered(append(ran, saidEntry("end_turn"))...); got == tc.leaves {
				t.Errorf("%s, printed %q, then the end of a turn: answered = %t, want %t", command, tc.printed, got, !tc.leaves)
			}
			if !answered(append(ran, ranEntries("gc slack reply-current --reply-to "+line, slackReceipt)...)...) {
				t.Errorf("%s, printed %q, then a reply that Slack took: not answered", command, tc.printed)
			}
		}
	}
	// A text about such a command is no call of it.
	for _, command := range []string{
		"echo gc handoff", "echo 'done; gc handoff'", `echo "(gc handoff)"`, `echo "a \"b\"; gc handoff"`, `echo it\'s so # ; gc handoff`,
		"cat <<-EOF\n\tgc handoff\n\tEOF", "cat <<A <<\"B C\"\ngc handoff\nA\ngc handoff\nB C\necho done", `grep -n $'it\'s; gc handoff' log`, "echo ${x:-; gc handoff}",
	} {
		if !answered(append(append([]map[string]any{given}, ranEntries(command, "")...), saidEntry("end_turn"))...) {
			t.Errorf("%s, then the end of a turn: not answered", command)
		}
	}
}

func TestEndedConversationIsFoundByItsNameOnly(t *testing.T) {
	projects := t.TempDir()
	keepConversation(projects, []map[string]any{{"sessionId": "a-conversation"}})
	if err := os.WriteFile(filepath.Join(projects, "a-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "another", "a-conversatio*", "../the-folder-of-a-seat/a-conversation", "first:0123"} {
		if got := endedConversation(projects, name); len(got) != 0 {
			t.Errorf("%q finds %d conversations, want none", name, len(got))
		}
	}
	if got := endedConversation(projects, "a-conversation"); len(got) != 1 || len(got[0]) != 1 {
		t.Errorf("found %v, want the one conversation with its one entry", got)
	}
	t.Chdir(projects) // without a folder nothing is read, also not from where the adapter runs
	if got := endedConversation("", "a-conversation"); len(got) != 0 {
		t.Errorf("found %v without a folder", got)
	}
}

func TestLastEntriesOfALongConversation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.jsonl")
	if err := os.WriteFile(path, []byte("{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	all := []string{`{"n":1}`, `{"n":2}`, `{"n":3}`}
	for limit, want := range map[int64][]string{100: all, 24: all, 20: all[1:]} {
		entries, err := lastEntries(path, limit)
		var got []string
		for _, e := range entries {
			got = append(got, string(e))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("the last %d bytes: %v, err=%v, want %v", limit, got, err, want)
		}
	}
}

// The adapter looks where gc looks: below the home of the user that both run as.
func TestEndedConversationsAreReadFromTheHomeFolder(t *testing.T) {
	env := baseSlackEnv()
	env["HOME"] = "/home/example"
	cfg, err := loadConfigFromEnv(stubEnv(env))
	if err != nil {
		t.Fatal(err)
	}
	if want := "/home/example/.claude/projects"; cfg.claudeProjectsDir != want {
		t.Errorf("reads ended conversations from %q, want %q", cfg.claudeProjectsDir, want)
	}
}
