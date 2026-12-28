package inbound

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/fakes/fakegc"
	"gchat-adapter/internal/neversilent"
)

// gc's tool hook runs on every tool call, also on the one that asked for the
// session's own end. A message that it hands over there can stand in a
// conversation that never finishes its turn.

// handedOver is what gc's tool hook puts out for one message.
func handedOver(id string) string {
	return "While you were working, a message arrived. Read it now. If it wants an answer from you, answer before you go on with this turn.\n\n" + reminder(id) + "\n"
}

func hookEntry(event, id string) map[string]any {
	return map[string]any{"type": "attachment", "attachment": map[string]any{"type": "hook_additional_context", "hookEvent": event, "hookName": event + ":Bash", "content": []string{handedOver(id)}}}
}

func stopped(reason string) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "stop_reason": reason, "content": []any{map[string]any{"type": "text", "text": "a word"}}}}
}

// ran is a command that the session ran, and what it printed.
func ran(command, printed string, failed bool) []map[string]any {
	return []map[string]any{
		{"type": "assistant", "message": map[string]any{"role": "assistant", "stop_reason": "tool_use", "content": []any{
			map[string]any{"type": "tool_use", "id": "call-1", "name": "Bash", "input": map[string]any{"command": command}}}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "call-1", "content": printed, "is_error": failed}}}},
	}
}

func handoff() []map[string]any {
	return ran(`gc handoff "context is full" "what is open"`, "Handoff: sent mail mail-1, requesting restart...", false)
}

func TestAMessageHandedOverOnTheWayOutIsNotShown(t *testing.T) {
	start := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
	type rows = []map[string]any
	in := func(conversation string, entries ...map[string]any) rows {
		for _, e := range entries {
			e["sessionId"] = conversation
		}
		return entries
	}
	blocks := handoff()
	blocks[1]["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["content"] = []any{map[string]any{"type": "text", "text": "Handoff: sent mail mail-1, requesting restart..."}}
	aside := handoff()
	aside[0]["isSidechain"], aside[1]["isSidechain"] = true, true
	for _, tc := range []struct {
		name          string
		before, after rows
		shown         bool
	}{
		{"a living conversation", nil, nil, true},
		{"a living conversation at work", ran("gc mail inbox", "nothing", false), rows{stopped("tool_use")}, true},
		{"it asked for its end", handoff(), nil, false},
		{"it goes on with its turn", handoff(), rows{stopped("tool_use")}, false},
		{"its call has no result yet", handoff()[:1], nil, false},
		{"its call prints nothing", ran("cd /tmp && TZ=UTC exec /usr/local/bin/gc handoff 'context is full'", "", false), nil, false},
		{"it asked for a restart", ran("gc session restart", "", false), nil, false},
		{"a script asked for it", ran("./leave.sh", "Handoff: sent mail mail-1, requesting restart...", false), nil, false},
		{"the result in blocks", blocks[1:], nil, false},
		{"its client is gone", nil, rows{{"type": "cost-state"}}, false},
		{"its handoff failed", ran("gc handoff 'context is full'", "error: subject too long", true), nil, true},
		{"it spoke of a handoff", ran("echo gc handoff", "gc handoff", false), nil, true},
		{"a subagent asked", aside, nil, true},
		{"it finished the turn", handoff(), rows{stopped("tool_use"), stopped("end_turn")}, true},
		{"its turn broke off", handoff(), rows{stopped("stop_sequence")}, true},
		{"it finished a turn before it got the message", append(handoff(), stopped("end_turn")), nil, false},
		{"another conversation finished a turn", handoff(), in("conversation-2", stopped("end_turn")), false},
		{"another conversation asked for its end", in("conversation-2", handoff()...), nil, true},
	} {
		for kind, given := range map[string]func() map[string]any{
			"PostToolUse":        func() map[string]any { return hookEntry("PostToolUse", messageName) },
			"PostToolUseFailure": func() map[string]any { return hookEntry("PostToolUseFailure", messageName) },
			"Stop":               func() map[string]any { return hookEntry("Stop", messageName) },
			"queued prompt": func() map[string]any {
				return map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": reminder(messageName)}}
			},
		} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				var raw []json.RawMessage
				at := start
				for _, part := range []rows{{userTurn("a long job")}, tc.before, {given()}, tc.after} {
					for _, e := range part {
						at = at.Add(time.Second)
						row := map[string]any{"sessionId": "conversation-1"}
						for k, v := range e {
							row[k] = v
						}
						if row["type"] != "cost-state" { // the client writes that one without a time
							row["timestamp"] = at.Format(time.RFC3339Nano)
						}
						b, err := json.Marshal(row)
						if err != nil {
							t.Fatal(err)
						}
						raw = append(raw, b)
					}
				}
				// The message came after the call that asks for the end began.
				since := start.Add(time.Duration(1+len(tc.before)) * time.Second)
				if got := readLog(raw, nil).shows(space, messageName, since); got != tc.shown {
					t.Errorf("shown = %t, want %t", got, tc.shown)
				}
			})
		}
	}
}

// The road of such a message, from the handoff to its next copy. gc refuses a
// repeat for an hour, so the next conversation gets it after that, once and marked.
func TestAMessageHandedOverOnTheWayOutIsPostedOnceMore(t *testing.T) {
	rf := queuedSetup(t)
	toOwner := 0
	ns, err := neversilent.New(neversilent.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "state.json"), Now: rf.clock.Now,
		Post: func(context.Context, neversilent.Message, string) error { toOwner++; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	rf.opts.NeverSilent = ns
	rf.rebuild(t)
	if err := ns.Track(neversilent.Message{ID: messageName, Conversation: space, Created: rf.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	rf.word = "waits for the session's next tool call; do not resend"
	for _, e := range handoff()[:1] {
		rf.log(rf.entry(t, e))
	}
	rf.arrive(t, messageName)
	rf.log(rf.entry(t, handoff()[1]), rf.entry(t, hookEntry("PostToolUse", messageName)))
	rf.clock.Add(time.Minute)
	rf.poll(t)
	if c := rf.change(t, messageName); c.Status != "pending" {
		t.Fatalf("on its way out: %s %q, want it held", c.Status, c.Reason)
	}

	rf.gc.Configure(func(s *fakegc.Server) { s.SessionLogs[seatSession] = nil }) // the next conversation
	left := rf.clock.Now()
	for len(rf.gc.Inbound()) < 2 && rf.clock.Now().Sub(left) < 3*time.Hour {
		rf.work(t, time.Minute)
		if err := ns.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	after := rf.clock.Now().Sub(left)
	posts := rf.gc.Inbound()
	if len(posts) != 2 || !strings.Contains(posts[1].Text, "may be a repeat") {
		t.Fatalf("%d posts %s after the handoff, want a second one that says that it may be a repeat", len(posts), after)
	}
	if after < 55*time.Minute || after > 65*time.Minute {
		t.Errorf("the second post came %s after the handoff, want about an hour", after)
	}
	t.Logf("second post %s after the handoff, %d line(s) to the owner, %d mail(s) to the agent", after, toOwner, len(rf.raises.list()))
	rf.work(t, 2*time.Hour)
	if n := len(rf.gc.Inbound()); n != 2 {
		t.Errorf("%d posts, want 2", n)
	}
}
