package server

import (
	"strings"
	"testing"

	"gchat-adapter/internal/fakes/fakegoogle"
	"gchat-adapter/internal/wire"
)

// The adapter sends as the city's Workspace user. Chat shows the <url|label>
// form as plain text in a message sent as a person, and Chat's own linking
// then takes "url|label" up to the first space as the address, so a reader
// clicked a wrong address. Each road a message takes into Chat (a gc reply,
// gc gchat publish and gc gchat reply-current) runs StripHandle, ToChat and
// Split, and this test reads what the fake Google received.
//
// The list rows: the adapter hands Google "1." and "2." at the start of their
// lines. The space after the marker is a no-break space, so no reader of the
// message as Markdown makes a list of it and drops the numbers from its text.
func TestSendRoadLinkAndListForm(t *testing.T) {
	const text = "Steps:\n1. first\n2. second\n\nSign in at [the page](https://example.com/a?state=s1)."
	roads := []struct {
		name string
		send func(t *testing.T, f *fixture) string
	}{
		{"reply", func(t *testing.T, f *fixture) string {
			f.gc.Bind(conversation("spaces/room"), "session")
			return f.send(t, wire.PublishRequest{Conversation: conversation("spaces/room"), Text: text, IdempotencyKey: "reply"}).MessageID
		}},
		{"publish command", func(t *testing.T, f *fixture) string {
			cmd := command("publish")
			cmd["text"] = text
			code, raw, _ := f.call(t, "/commands/publish", cmd)
			if got := decode[CommandResult](t, raw); code == 200 && got.Delivered {
				return got.MessageID
			}
			t.Fatalf("publish command: %d %s", code, raw)
			return ""
		}},
		{"reply-current command", func(t *testing.T, f *fixture) string {
			code, raw, _ := f.call(t, "/commands/publish", map[string]any{"session_id": "session", "to": questionInA, "text": text})
			if got := decode[CommandResult](t, raw); code == 200 && got.Delivered {
				return got.MessageID
			}
			t.Fatalf("reply-current command: %d %s", code, raw)
			return ""
		}},
	}
	for _, road := range roads {
		t.Run(road.name, func(t *testing.T) {
			f := wrongGroupFixture(t)
			id := road.send(t, f)
			var sent string
			f.g.Configure(func(g *fakegoogle.Server) {
				if m := g.Messages[id]; m != nil {
					sent = m.Text
				}
			})
			lines := strings.Split(sent, "\n")
			if len(lines) != 5 {
				t.Fatalf("Google received %q; want five lines", sent)
			}
			t.Run("list numbers stay at the start of their lines", func(t *testing.T) {
				if !strings.HasPrefix(lines[1], "1.") || !strings.HasPrefix(lines[2], "2.") {
					t.Errorf("list lines = %q, %q; want them to start with 1. and 2.", lines[1], lines[2])
				}
			})
			t.Run("the space after a list number is a no-break space", func(t *testing.T) {
				if lines[1] != "1. first" || lines[2] != "2. second" {
					t.Errorf("list lines = %q, %q; want %q, %q", lines[1], lines[2], "1. first", "2. second")
				}
			})
			t.Run("a link reads label: address", func(t *testing.T) {
				const want = "Sign in at the page: https://example.com/a?state=s1 ."
				if lines[4] != want {
					t.Errorf("link line = %q, want %q", lines[4], want)
				}
				if strings.Contains(sent, "<https://") || strings.Contains(sent, "|the page") {
					t.Errorf("Google received the <url|label> form: %q", sent)
				}
			})
		})
	}
}
