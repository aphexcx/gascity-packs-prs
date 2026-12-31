package main

import (
	"cmp"
	"encoding/json"
	"strings"
	"unicode"
)

// company_rich_text.go: the words of a message that stand in its rich_text blocks.
//
// Slack shows a message's blocks, and its top-level text is only for the
// notification. A person's message has the same words in both. An app can leave
// the text empty, or write "New request" there and put the request into the
// blocks. The router reads tags from the blocks too (ExtractMentionIDs), so the
// seat must get those words as well.

// richTextNode is a node of a rich_text block, with the fields that carry words.
type richTextNode struct {
	Type        string         `json:"type"`
	Text        string         `json:"text"`
	URL         string         `json:"url"`
	Name        string         `json:"name"`
	UserID      string         `json:"user_id"`
	ChannelID   string         `json:"channel_id"`
	UsergroupID string         `json:"usergroup_id"`
	Range       string         `json:"range"`
	Fallback    string         `json:"fallback"` // of a date
	Value       string         `json:"value"`    // of a color
	Elements    []richTextNode `json:"elements"`
}

// messageText is what a message says: its top-level text, and below it the words
// of its rich_text blocks when the text lacks one of them.
func messageText(text string, blocks json.RawMessage) string {
	inBlocks := richText(blocks)
	has := map[string]bool{}
	for _, w := range messageWords(text) {
		has[w] = true
	}
	for _, w := range messageWords(inBlocks) {
		if !has[w] {
			return strings.TrimSpace(text + "\n" + inBlocks)
		}
	}
	return text
}

// slackMarks removes the signs of bold, italic, struck and code text, which can
// stand inside a word. The sign of a code block parts words.
var slackMarks = strings.NewReplacer("```", " ", "*", "", "_", "", "~", "", "`", "")

func messageWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(slackMarks.Replace(s)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// richText writes the rich_text blocks of a message as Slack writes a message's
// text: tags as <@U…>, links as <url|label>, and &, < and > escaped. A block of
// another kind adds nothing.
func richText(blocks json.RawMessage) string {
	var list []json.RawMessage
	if json.Unmarshal(blocks, &list) != nil {
		return ""
	}
	var parts []string
	for _, raw := range list {
		var block richTextNode
		if json.Unmarshal(raw, &block) == nil && block.Type == "rich_text" {
			parts = append(parts, richTextLines(block.Elements))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// richTextLines writes the parts of a block one below the other.
func richTextLines(parts []richTextNode) string {
	var lines []string
	for _, part := range parts {
		switch part.Type {
		case "rich_text_list":
			for _, item := range part.Elements {
				lines = append(lines, "• "+richTextInline(item.Elements))
			}
		case "rich_text_quote":
			lines = append(lines, "&gt; "+strings.ReplaceAll(richTextInline(part.Elements), "\n", "\n&gt; "))
		case "rich_text_preformatted":
			lines = append(lines, "```\n"+richTextInline(part.Elements)+"\n```")
		default: // rich_text_section
			lines = append(lines, richTextInline(part.Elements))
		}
	}
	return strings.Join(lines, "\n")
}

var slackTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// richTextInline writes the elements of one part.
func richTextInline(elements []richTextNode) string {
	var b strings.Builder
	for _, e := range elements {
		switch e.Type {
		case "user":
			b.WriteString("<@" + e.UserID + ">")
		case "channel":
			b.WriteString("<#" + e.ChannelID + ">")
		case "usergroup":
			b.WriteString("<!subteam^" + e.UsergroupID + ">")
		case "broadcast":
			b.WriteString("<!" + e.Range + ">")
		case "emoji":
			b.WriteString(":" + e.Name + ":")
		case "link":
			b.WriteString("<" + slackTextEscaper.Replace(e.URL))
			if e.Text != "" {
				b.WriteString("|" + slackTextEscaper.Replace(e.Text))
			}
			b.WriteString(">")
		default: // text, date, color
			b.WriteString(slackTextEscaper.Replace(cmp.Or(e.Text, e.Fallback, e.Value)))
		}
	}
	return b.String()
}
