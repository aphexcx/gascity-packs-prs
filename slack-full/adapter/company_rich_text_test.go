package main

import (
	"encoding/json"
	"testing"
)

// TestMessageText: what a message says, from its top-level text and its rich_text
// blocks. The text stays as it is, byte for byte, when it has all the words.
func TestMessageText(t *testing.T) {
	section := func(elements string) string {
		return `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` + elements + `]}]}]`
	}
	for _, tc := range []struct{ name, text, blocks, want string }{
		{"no blocks", "hello", ``, "hello"},
		{"blocks that cannot be read", "hello", `{"type":`, "hello"},
		{"nothing at all", "", ``, ""},
		{"the text alone has words", "hello", section(``), "hello"},
		{"the blocks alone have words", "", section(`{"type":"text","text":"check the gate"}`), "check the gate"},
		{"the blocks say more", "New request", section(`{"type":"text","text":"check the gate"}`), "New request\ncheck the gate"},
		{"the text says more", "check the gate now ", section(`{"type":"text","text":"check the gate"}`), "check the gate now \ncheck the gate"},
		{"the same words in another order", "move A to B", section(`{"type":"text","text":"move B to A"}`), "move A to B\nmove B to A"},
		{"another sign", "set 5", section(`{"type":"text","text":"set -5"}`), "set 5\nset -5"},
		{"a sign that is no mark", "2*3", section(`{"type":"text","text":"23"}`), "2*3\n23"},
		{"a word once more", "do it", section(`{"type":"text","text":"do it it"}`), "do it\ndo it it"},
		{"another capital", "ask US", section(`{"type":"text","text":"ask us"}`), "ask US\nask us"},
		{"a date without a fallback", "due", section(`{"type":"text","text":"due "},{"type":"date","timestamp":1700000000,"format":"{date}"}`),
			"due\ndue 2023-11-14 22:13 UTC"},
		{"the same with an address that is escaped already", "see <https://example.com/a?b=1&amp;c=2>",
			section(`{"type":"text","text":"see "},{"type":"link","url":"https://example.com/a?b=1&amp;c=2"}`),
			"see <https://example.com/a?b=1&amp;c=2>"},
		{"the same with one style over several parts", "*see <@U1> now* or _~later~_",
			section(`{"type":"text","text":"see ","style":{"bold":true}},{"type":"user","user_id":"U1","style":{"bold":true}},` +
				`{"type":"text","text":" now","style":{"bold":true}},{"type":"text","text":" or "},` +
				`{"type":"text","text":"later","style":{"italic":true,"strike":true}}`), "*see <@U1> now* or _~later~_"},
		{"the same with a numbered list", "3. one\n4. two :+1::skin-tone-2:",
			`[{"type":"rich_text","elements":[{"type":"rich_text_list","style":"ordered","offset":2,"elements":[` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]},` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"two "},{"type":"emoji","name":"+1","skin_tone":2}]}]}]}]`,
			"3. one\n4. two :+1::skin-tone-2:"},
		{"the same with Slack's marks", "*check* the <https://example.com/a?b=1&amp;c=2|gate> :wave: <@U1|riley> &lt;now&gt;",
			section(`{"type":"text","text":"check","style":{"bold":true}},{"type":"text","text":" the "},` +
				`{"type":"link","url":"https://example.com/a?b=1&c=2","text":"gate"},{"type":"emoji","name":"wave"},` +
				`{"type":"user","user_id":"U1"},{"type":"text","text":" <now>"}`),
			"*check* the <https://example.com/a?b=1&amp;c=2|gate> :wave: <@U1|riley> &lt;now&gt;"},
		{"the same with a mark inside a word", "the `seat`s are *un*bound", section(`{"type":"text","text":"the "},` +
			`{"type":"text","text":"seat","style":{"code":true}},{"type":"text","text":"s are "},` +
			`{"type":"text","text":"un","style":{"bold":true}},{"type":"text","text":"bound"}`), "the `seat`s are *un*bound"},
		{"the same with a code block beside a word", "run:```make test```then report",
			`[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"run:"}]},` +
				`{"type":"rich_text_preformatted","elements":[{"type":"text","text":"make test"}]},` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"then report"}]}]}]`,
			"run:```make test```then report"},
		{"every element", "",
			section(`{"type":"user","user_id":"U1"},{"type":"text","text":" a<b & c "},{"type":"link","url":"https://example.com"},` +
				`{"type":"text","text":" "},{"type":"link","url":"https://example.com/x","text":"x"},{"type":"channel","channel_id":"C1"},` +
				`{"type":"usergroup","usergroup_id":"S1"},{"type":"broadcast","range":"here"},{"type":"emoji","name":"wave"},` +
				`{"type":"date","timestamp":1700000000,"format":"{date}","fallback":"that day"},{"type":"color","value":"#ffffff"}`),
			"<@U1> a&lt;b &amp; c <https://example.com> <https://example.com/x|x><#C1><!subteam^S1><!here>:wave:that day#ffffff"},
		{"lists, quotes and code", "",
			`[{"type":"rich_text","elements":[` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"two things:"}]},` +
				`{"type":"rich_text_list","style":"bullet","indent":0,"elements":[` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]},` +
				`{"type":"rich_text_section","elements":[{"type":"text","text":"two"}]}]},` +
				`{"type":"rich_text_quote","elements":[{"type":"text","text":"a\nb"}]},` +
				`{"type":"rich_text_preformatted","elements":[{"type":"text","text":"x = 1"}]}]}]`,
			"two things:\n• one\n• two\n&gt; a\n&gt; b\n```\nx = 1\n```"},
		{"beside a block of another kind", "",
			`[{"type":"section","text":{"type":"mrkdwn","text":"a card"}},` +
				`{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"check the gate"}]}]}]`,
			"check the gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := messageText(tc.text, json.RawMessage(tc.blocks)); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}
