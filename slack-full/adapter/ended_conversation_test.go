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

func saidEntry(stop string, content ...map[string]any) map[string]any {
	return map[string]any{"type": "assistant", "timestamp": "2026-01-02T10:00:00Z", "message": map[string]any{"role": "assistant", "stop_reason": stop, "content": content}}
}

// ranEntries is a command that a session ran in the middle of a turn, and what it
// printed.
func ranEntries(command, printed string) []map[string]any {
	return []map[string]any{
		saidEntry("tool_use", map[string]any{"type": "tool_use", "id": "call", "name": "Bash", "input": map[string]any{"command": command}}),
		{"type": "user", "timestamp": "2026-01-02T10:00:01Z", "message": map[string]any{"role": "user", "content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "call", "content": printed}}}},
	}
}

const slackReceipt = "{\n  \"delivered\": true,\n  \"message_id\": \"1767348001.000100\"\n}"

// answerHere is the Reply line of a reminder that a session was given.
var answerHere = regexp.MustCompile(`(?m)^Reply: (?:gc slack [a-z-]+ )?(--[^\n]*?)(?: --body-file <file>)?$`)

// waysToLeaveALine is what a session can do between the look before a handoff and
// the handoff, once it has read the line. text is the reminder it was given.
var waysToLeaveALine = []struct {
	name     string
	answered bool
	ending   func(text string) []map[string]any
}{
	{"it ended its turn", true, func(string) []map[string]any { return []map[string]any{saidEntry("end_turn")} }},
	{"it answered in the turn of the handoff", true, func(text string) []map[string]any {
		return ranEntries("gc slack reply-current "+answerHere.FindStringSubmatch(text)[1]+" --body-file answer.md", slackReceipt)
	}},
	{"it only read the line", false, func(string) []map[string]any { return nil }},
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
	const line, answer = "1767348000.000100", "gc slack reply-current --reply-to 1767348000.000100 --body-file answer.md"
	user := func(text string) map[string]any {
		return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
	}
	result := func(entries []map[string]any) map[string]any {
		return entries[1]["message"].(map[string]any)["content"].([]map[string]any)[0]
	}
	failed, helper, inBlocks := ranEntries(answer, slackReceipt), ranEntries(answer, slackReceipt), ranEntries(answer, "")
	result(failed)["is_error"] = true
	helper[0]["isSidechain"], helper[1]["isSidechain"] = true, true
	result(inBlocks)["content"] = []map[string]any{{"type": "text", "text": slackReceipt}}
	oddTool := saidEntry("tool_use", map[string]any{"type": "tool_use", "id": "x", "input": map[string]any{"command": 5}})
	for name, tc := range map[string]struct {
		after []map[string]any
		want  bool
	}{
		"nothing more":                      {nil, false},
		"the end of a turn":                 {[]map[string]any{saidEntry("end_turn")}, true},
		"a tool call":                       {[]map[string]any{saidEntry("tool_use")}, false},
		"a turn that broke off":             {[]map[string]any{saidEntry("stop_sequence")}, false},
		"a reply that Slack took":           {ranEntries(answer, slackReceipt), true},
		"its receipt in blocks":             {inBlocks, true},
		"a reply that is still under way":   {ranEntries(answer, slackReceipt)[:1], false},
		"a reply that Slack did not take":   {ranEntries(answer, `{"delivered": false, "failure_kind": "transient"}`), false},
		"a reply whose command failed":      {failed, false},
		"a reaction to it":                  {ranEntries("cd /tmp && gc slack react --message-id "+line+" --emoji eyes", slackReceipt), true},
		"a post in its thread":              {ranEntries("gc slack publish-to-channel --thread-ts "+line, slackReceipt), true},
		"a reply to another line":           {ranEntries("gc slack reply-current --reply-to 1767340000.000100", slackReceipt), false},
		"a look at its thread":              {ranEntries("gc slack read --thread-ts "+line, slackReceipt), false},
		"a note with the command for later": {ranEntries("gc handoff 'still open: "+answer+"'", "Handoff: requesting restart"), false},
		"a helper's reply":                  {helper, false},
		"a tool with an odd parameter":      {[]map[string]any{oddTool, saidEntry("end_turn")}, true},
	} {
		t.Run(name, func(t *testing.T) {
			projects := t.TempDir()
			before := []map[string]any{user("the first prompt"), saidEntry("end_turn"), user("the line")}
			before[0]["sessionId"] = "a-conversation"
			keepConversation(projects, append(before, tc.after...))
			given := func(raw json.RawMessage) bool { return strings.Contains(string(raw), `"the line"`) }
			if got := answeredInEnded(projects, "a-conversation", given, "", line); got != tc.want {
				t.Errorf("answered = %t, want %t", got, tc.want)
			}
			if answeredInEnded(projects, "a-conversation", func(json.RawMessage) bool { return false }, line) {
				t.Error("a line that the conversation was never given is answered in it")
			}
		})
	}
}

func TestEndedConversationIsFoundByItsNameOnly(t *testing.T) {
	projects := t.TempDir()
	keepConversation(projects, []map[string]any{{"sessionId": "a-conversation"}})
	for _, name := range []string{"", "another", "a-conversatio*", "a-conversatio?", "[a]-conversation", "../the-folder-of-a-seat/a-conversation", "first:0123"} {
		if got := endedConversation(projects, name); len(got) != 0 {
			t.Errorf("%q finds %d conversations, want none", name, len(got))
		}
	}
	if got := endedConversation(projects, "a-conversation"); len(got) != 1 || len(got[0]) != 1 {
		t.Errorf("found %v, want the one conversation with its one entry", got)
	}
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
