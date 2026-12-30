package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a transcript proves about a line whose post has no known end. The line
// was posted at noon and gc was done with that post at 12:04:30.
func TestFindLineInSession(t *testing.T) {
	const id = "in-T1-C1-100.1-aaaa"
	const line = "<system-reminder>\nSlack company room delivery\nturn_ref: turn-1\nreceipt_id: " + id + "\nteam_id: T1\n\nMessage text:\nhi\n</system-reminder>"
	const folded = "<system-reminder>\nYou have 2 deferred reminders that were queued until a safe boundary:\n\n- [session] other\nturn_ref: turn-0\nreceipt_id: in-T1-C1-99.1-bbbb\n\n" +
		"- [session] Slack company room delivery\nturn_ref: turn-1\nreceipt_id: " + id + "\nteam_id: T1\n\nHandle them after this turn.\n</system-reminder>"
	noon := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	entry := func(minute float64, typ string, rest map[string]any) map[string]any {
		e := map[string]any{"type": typ, "uuid": "u", "timestamp": noon.Add(time.Duration(minute * float64(time.Minute))).Format(time.RFC3339Nano)}
		for k, v := range rest {
			e[k] = v
		}
		return e
	}
	user := func(minute float64, text string) map[string]any {
		return entry(minute, "user", map[string]any{"message": map[string]any{"role": "user", "content": text}})
	}
	toolResult := func(minute float64, text string) map[string]any {
		return entry(minute, "user", map[string]any{"message": map[string]any{"role": "user",
			"content": []map[string]any{{"type": "tool_result", "content": text}}}})
	}
	assistant := func(minute float64, stop string) map[string]any {
		return entry(minute, "assistant", map[string]any{"message": map[string]any{"role": "assistant", "stop_reason": stop}})
	}
	attachment := func(minute float64, a map[string]any) map[string]any {
		return entry(minute, "attachment", map[string]any{"attachment": a})
	}
	// Claude's entry for a prompt it reads during a turn, with its own copy.
	queued := func(minute float64, text string) map[string]any {
		e := attachment(minute, map[string]any{"type": "queued_command", "prompt": text})
		e["rendered"] = []map[string]any{{"content": "<system-reminder>\nThe user sent a new message while you were working:\n" + text + "\n\nAddress it as you continue this turn.\n</system-reminder>"}}
		return e
	}
	// Claude's entry for what a tool hook of gc's gives the session during a turn.
	toolHook := func(minute float64, event, text string) map[string]any {
		return attachment(minute, map[string]any{"type": "hook_additional_context", "hookName": event + ":Bash", "hookEvent": event, "content": []string{text}})
	}
	neighbor := strings.Replace(line, id, "in-T1-C1-101.1-bbbb", 1)
	early := []map[string]any{user(-60, "an earlier turn"), assistant(-59, "end_turn")}
	busy := []map[string]any{user(-60, "a long job"), assistant(-1, "tool_use")}

	const rule = "\x1b[38;5;244m──────────────\x1b[39m\n"
	at := func(minute float64) time.Time { return noon.Add(time.Duration(minute * float64(time.Minute))) }
	panes := map[string]string{
		"another text stands typed in": "text\n" + rule + "❯ half a sentence\n  and more\n" + rule,
		"stands in the input line":     "text\n" + rule + "❯ [Pasted text #3 +20 lines]\n" + rule,
		"stands there in full":         "text\n" + rule + "❯ <system-reminder>\n  LATE COPY\n" + rule,
		"an old paste further up":      "❯ [Pasted text #2 +9 lines]\nanswer\n" + rule + "❯ \n" + rule,
		"no input line in sight":       "a menu\n",
		"input line without its end":   "text\n" + rule + "❯ \n",
		"the session has no pane":      "none",
	}
	files := map[string]string{
		"waits for the next tool call":      "one@0001-a.ready",
		"a tool hook takes it right now":    "one@0001-a.ready.claimed",
		"waits there for another session":   "two@0001-a.ready",
		"left there by a gc that was ended": "one@0001-a",
	}
	looks := map[string]float64{"gc may still deliver it": 4, "the turn went on after it": 9, "a tool ended too early": 9, "a tool ended, no answer yet": 9}
	for name, tc := range map[string]struct {
		messages []map[string]any
		queue    string
		want     lineWhere
	}{
		"gc may still deliver it":       {early, "", lineUnproven},
		"another text stands typed in":  {early, "", lineAbsent},
		"stands in the input line":      {early, "", lineUnproven},
		"stands there in full":          {early, "", lineUnproven},
		"an old paste further up":       {early, "", lineAbsent},
		"no input line in sight":        {early, "", lineUnproven},
		"input line without its end":    {early, "", lineUnproven},
		"the session has no pane":       {early, "", lineUnproven},
		"typed in":                      {append(early[:2:2], user(0.1, line)), "", lineLanded},
		"folded with others":            {append(early[:2:2], user(3, folded)), "", lineLanded},
		"read while a turn runs":        {append(early[:2:2], queued(0.1, pasted(line))), "", lineLanded},
		"behind another in one paste":   {append(early[:2:2], queued(0.1, pasted(strings.Replace(line, id, "in-T1-C1-101.1-bbbb", 1)+"\n"+line)), assistant(1, "end_turn")), "", lineUnproven},
		"behind another hook's text":    {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": "<system-reminder>\nYou have 1 unread message(s).\n</system-reminder>\n" + folded})), "", lineLanded},
		"quoted by another hook":        {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": "<system-reminder>\nYou have 1 unread message(s).\nreceipt_id: " + id + "\n</system-reminder>"}), assistant(3.1, "end_turn")), "", lineAbsent},
		"in a hook's own reminder":      {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": line}), assistant(3.1, "end_turn")), "", lineAbsent}, // only gc's queued block counts there
		"by the hook, cut short":        {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": "<persisted-output>\nOutput too large. Preview:\n" + folded[:strings.Index(folded, "receipt_id")] + "\n...\n</persisted-output>"}), assistant(3.1, "end_turn")), "", lineHidden},
		"from gc's queue by the hook":   {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": folded})), "", lineLanded},
		"not there, session idle":       {early, "", lineAbsent},
		"a copy from before the post":   {append(early[:2:2], user(-30, line), assistant(-29, "end_turn")), "", lineAbsent},
		"quoted by a tool":              {append(early[:2:2], toolResult(1, line), assistant(1.1, "end_turn")), "", lineAbsent},
		"another line of the same room": {append(early[:2:2], user(0.1, "\nreceipt_id: "+id+"-2\n"), assistant(1, "end_turn")), "", lineAbsent},
		"a tool still runs":             {busy, "", lineUnproven},
		"a tool ended too early":        {append(busy[:2:2], toolResult(5, "ok"), assistant(5.1, "tool_use")), "", lineUnproven},
		"a tool ended, no answer yet":   {append(busy[:2:2], toolResult(8.5, "ok")), "", lineUnproven},
		// A tool that answers later does not show that the queue was read (gp-stu6i).
		"the turn went on after it":  {append(busy[:2:2], toolResult(8.5, "ok"), assistant(8.6, "tool_use")), "", lineUnproven},
		"a new conversation":         {[]map[string]any{user(1, "hello"), assistant(2, "end_turn")}, "", lineUnproven},
		"no turn at all":             {nil, "", lineUnproven},
		"waits in gc's queue":        {early, `{"pending":[{"message":` + quoteJSON(line) + `}]}`, lineUnproven},
		"gc hands it over right now": {early, `{"in_flight":[{"message":` + quoteJSON(line) + `}]}`, lineUnproven},
		"gc gave it up":              {early, `{"pending":[],"dead":[{"message":` + quoteJSON(line) + `}]}`, lineAbsent},
		"gc's queue is unreadable":   {early, `{`, lineUnproven},

		"given between two tool calls":      {append(busy[:2:2], toolHook(1, "PostToolUse", gcToolContext(line))), "", lineLanded},
		"given there behind another":        {append(busy[:2:2], toolHook(1, "PostToolUseFailure", gcToolContext(neighbor, line))), "", lineLanded},
		"given at the turn's end":           {append(busy[:2:2], toolHook(1, "Stop", gcToolContext(line))), "", lineLanded},
		"another was given there":           {append(early[:2:2], toolHook(1, "PostToolUse", gcToolContext(neighbor)), assistant(1.1, "end_turn")), "", lineAbsent},
		"in the text of another tool hook":  {append(early[:2:2], toolHook(1, "PostToolUse", line), assistant(1.1, "end_turn")), "", lineAbsent},
		"given there with a wrong count":    {append(early[:2:2], toolHook(1, "PostToolUse", strings.Replace(gcToolContext(line), "a message", "2 messages", 1)), assistant(1.1, "end_turn")), "", lineUnproven},
		"waits for the next tool call":      {early, "", lineUnproven},
		"a tool hook takes it right now":    {early, "", lineUnproven},
		"waits there for another session":   {early, "", lineAbsent},
		"left there by a gc that was ended": {early, "", lineAbsent},
	} {
		t.Run(name, func(t *testing.T) {
			pane := panes[name]
			if pane == "" {
				pane = emptyInputLine
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("peek") != "true" {
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "one", "format": "raw", "messages": tc.messages})
				} else if pane == "none" {
					_, _ = w.Write([]byte(`{"id":"one"}`))
				} else {
					_ = json.NewEncoder(w).Encode(map[string]string{"last_output": pane})
				}
			}))
			defer srv.Close()
			city := t.TempDir()
			if tc.queue != "" {
				dir := filepath.Join(city, ".gc", "nudges")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(tc.queue), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if name := files[name]; name != "" {
				dir := filepath.Join(city, ".gc", "tool-context")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"message":`+quoteJSON(line)+`}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			after := 5.0
			if m := looks[name]; m > 0 {
				after = m
			}
			g := &companyGateway{cfg: config{gcAPIBase: srv.URL, cityName: "test-city", cityPath: city}, now: func() time.Time { return at(after) }}
			got, _, err := g.findLine(&IngressReceipt{ID: id}, TargetDelivery{Session: "one", PostedAt: noon, FirstPostAt: noon})
			if got != tc.want {
				t.Fatalf("got %d (%v), want %d", got, err, tc.want)
			}
			if (got == lineUnproven) != (err != nil) {
				t.Fatalf("result %d with err=%v: only an unproven one says why", got, err)
			}
		})
	}

	// The queue of another city cannot be read, so nothing there is proven
	// absent.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "one", "format": "raw", "messages": early})
	}))
	defer srv.Close()
	g := &companyGateway{cfg: config{cityName: "test-city", cityPath: t.TempDir(), companyCityAPIs: map[string]string{"far": srv.URL}}, now: func() time.Time { return at(5) }}
	if got, _, _ := g.findLine(&IngressReceipt{ID: id}, TargetDelivery{Session: "one", City: "far", PostedAt: noon, FirstPostAt: noon}); got != lineUnproven {
		t.Fatalf("another city: got %d, want unproven", got)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// One wait for a result ends when gc will not name one any more.
func TestResultWait(t *testing.T) {
	posted := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	for after, want := range map[time.Duration]time.Duration{
		0:                                companyAsyncResultTimeout,
		companyAsyncResultTimeout:        companyPostSettled - companyAsyncResultTimeout,
		companyPostSettled + time.Hour:   companyFirstLook,
		companyPostSettled - time.Second: companyFirstLook,
	} {
		if got := resultWait(companyAsyncResultTimeout, posted, posted.Add(after)); got != want {
			t.Errorf("%s after the post: wait %s, want %s", after, got, want)
		}
	}
}
