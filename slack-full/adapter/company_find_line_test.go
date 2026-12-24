package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	early := []map[string]any{user(-60, "an earlier turn"), assistant(-59, "end_turn")}
	busy := []map[string]any{user(-60, "a long job"), assistant(-1, "tool_use")}

	for name, tc := range map[string]struct {
		messages []map[string]any
		queue    string
		want     lineWhere
	}{
		"typed in":                      {append(early[:2:2], user(0.1, line)), "", lineLanded},
		"folded with others":            {append(early[:2:2], user(3, folded)), "", lineLanded},
		"read while a turn runs":        {append(early[:2:2], attachment(0.1, map[string]any{"type": "queued_command", "prompt": line})), "", lineLanded},
		"from gc's queue by the hook":   {append(early[:2:2], attachment(3, map[string]any{"type": "hook_success", "hookEvent": "UserPromptSubmit", "content": folded})), "", lineLanded},
		"not there, session idle":       {early, "", lineAbsent},
		"a copy from before the post":   {append(early[:2:2], user(-30, line), assistant(-29, "end_turn")), "", lineAbsent},
		"quoted by a tool":              {append(early[:2:2], toolResult(1, line), assistant(1.1, "end_turn")), "", lineAbsent},
		"another line of the same room": {append(early[:2:2], user(0.1, "\nreceipt_id: "+id+"-2\n"), assistant(1, "end_turn")), "", lineAbsent},
		"a tool still runs":             {busy, "", lineUnproven},
		"a tool ended too early":        {append(busy[:2:2], toolResult(2, "ok"), assistant(2.1, "tool_use")), "", lineUnproven},
		"a tool ended, no answer yet":   {append(busy[:2:2], toolResult(5, "ok")), "", lineUnproven},
		"the turn went on after it":     {append(busy[:2:2], toolResult(5, "ok"), assistant(5.1, "tool_use")), "", lineAbsent},
		"a new conversation":            {[]map[string]any{user(1, "hello"), assistant(2, "end_turn")}, "", lineUnproven},
		"no turn at all":                {nil, "", lineUnproven},
		"waits in gc's queue":           {early, `{"pending":[{"message":` + quoteJSON(line) + `}]}`, lineUnproven},
		"gc hands it over right now":    {early, `{"in_flight":[{"message":` + quoteJSON(line) + `}]}`, lineUnproven},
		"gc gave it up":                 {early, `{"pending":[],"dead":[{"message":` + quoteJSON(line) + `}]}`, lineAbsent},
		"gc's queue is unreadable":      {early, `{`, lineUnproven},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "one", "format": "raw", "messages": tc.messages})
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
			g := &companyGateway{cfg: config{gcAPIBase: srv.URL, cityName: "test-city", cityPath: city}}
			got, err := g.findLine(&IngressReceipt{ID: id}, TargetDelivery{Session: "one", PostedAt: noon, FirstPostAt: noon})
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
	g := &companyGateway{cfg: config{cityName: "test-city", cityPath: t.TempDir(), companyCityAPIs: map[string]string{"far": srv.URL}}}
	if got, _ := g.findLine(&IngressReceipt{ID: id}, TargetDelivery{Session: "one", City: "far", PostedAt: noon, FirstPostAt: noon}); got != lineUnproven {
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
