package provenance

import "testing"

// TestChatOwnerFrameReclass: asking a frame's class again changes its class
// word and no other byte; a line that is not a frame is left as it is; the
// asker sees the address and bot mark as Frame wrote them.
func TestChatOwnerFrameReclass(t *testing.T) {
	speakers := []Speaker{
		{Name: "Alice Example", Address: "alice@example.com", Class: Owner, Item: "gchat:spaces/A/messages/B"},
		{Address: "users/123", Class: Owner},
		{Name: "Only Name", Class: Organization},
		{Class: External},
		{Name: "Helper", Address: "users/9", Class: External, Bot: true, Item: "gchat:spaces/A/messages/C"},
	}
	for _, s := range speakers {
		line := Frame(s)
		same := Reclass(line, func(_ string, class Class, _ bool) Class { return class })
		if same != line {
			t.Errorf("asked the same class, the line changed: %q -> %q", line, same)
		}
		var gotAddress string
		var gotBot bool
		changed := Reclass(line, func(address string, _ Class, bot bool) Class {
			gotAddress, gotBot = address, bot
			return External
		})
		want := s
		want.Class = External
		if changed != Frame(want) {
			t.Errorf("reclassed %q = %q, want %q", line, changed, Frame(want))
		}
		if wantAddress := addressUnsafe.ReplaceAllString(s.Address, ""); gotAddress != wantAddress || gotBot != s.Bot {
			t.Errorf("the asker saw %q bot=%v for %q", gotAddress, gotBot, line)
		}
	}
	for _, line := range []string{"hello", "> [from: Alice <a@example.com> | owner]", "[gchat: a fixed line]", "[from: no parts]", "[from: x | owner"} {
		if got := Reclass(line, func(string, Class, bool) Class { return External }); got != line {
			t.Errorf("not a frame, changed: %q -> %q", line, got)
		}
	}
}
