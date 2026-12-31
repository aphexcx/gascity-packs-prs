package main

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// company_rich_text.go: the words of a message that stand in its rich_text blocks.
//
// Slack shows a message's blocks, and its top-level text is only for the
// notification. A person's message says the same in both. An app can leave the
// text empty, or write "New request" there and put the request into the blocks.
// The router reads tags from the blocks too (ExtractMentionIDs), so the seat must
// get what the blocks say as well.

// richTextNode is a node of a rich_text block, with the fields that a reader sees.
type richTextNode struct {
	Type        string          `json:"type"`
	Text        string          `json:"text"`
	URL         string          `json:"url"`
	Name        string          `json:"name"`
	SkinTone    int             `json:"skin_tone"`
	UserID      string          `json:"user_id"`
	ChannelID   string          `json:"channel_id"`
	UsergroupID string          `json:"usergroup_id"`
	Range       string          `json:"range"`
	Timestamp   json.Number     `json:"timestamp"` // of a date
	Fallback    string          `json:"fallback"`  // of a date
	Value       string          `json:"value"`     // of a color
	Style       json.RawMessage `json:"style"`     // of a text its marks, of a list its kind
	Offset      int             `json:"offset"`    // how many items an ordered list goes on from
	Elements    []richTextNode  `json:"elements"`
}

// messageText is what a message says: its top-level text, and below it its
// rich_text blocks, unless the two are the same but for how Slack writes them.
func messageText(text string, blocks json.RawMessage) string {
	shown := richText(blocks)
	if inOneRow(shown) == "" || inOneRow(shown) == inOneRow(text) {
		return text
	}
	return strings.TrimSpace(text + "\n" + shown)
}

// slackLabel is the name that Slack's text can give a person, a channel or a
// group. The blocks have the id alone.
var slackLabel = regexp.MustCompile(`(<[@#!][^|>]*)\|[^>]*>`)

// inOneRow is s without what Slack writes in one way in a message's text and in
// another in its blocks: those names, white space, and the kind of a bullet.
func inOneRow(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case strings.ContainsRune("◦▪", r):
			return '•'
		}
		return r
	}, slackLabel.ReplaceAllString(s, "$1>"))
}

// richText writes the rich_text blocks of a message as Slack writes a message's
// text: tags as <@U…>, links as <url|label>, bold as *bold*, and &, < and >
// escaped. A block of another kind adds nothing.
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
			for i, item := range part.Elements {
				bullet := "• "
				if string(part.Style) == `"ordered"` {
					bullet = strconv.Itoa(part.Offset+i+1) + ". "
				}
				lines = append(lines, bullet+richTextInline(item.Elements))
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
var slackTextUnescaper = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")

// richTextInline writes the elements of one part. A mark stands where a style
// begins and where it ends, so one style over several elements has two.
func richTextInline(elements []richTextNode) string {
	var b strings.Builder
	var open []string
	for _, e := range elements {
		marks := styleMarks(e.Style)
		for len(open) > 0 && !slices.Contains(marks, open[len(open)-1]) {
			b.WriteString(open[len(open)-1])
			open = open[:len(open)-1]
		}
		for _, m := range marks {
			if !slices.Contains(open, m) {
				b.WriteString(m)
				open = append(open, m)
			}
		}
		b.WriteString(e.words())
	}
	for _, m := range slices.Backward(open) {
		b.WriteString(m)
	}
	return b.String()
}

// styleMarks lists the marks of an element's style, the outer ones first.
func styleMarks(style json.RawMessage) (marks []string) {
	var is struct{ Bold, Italic, Strike, Code bool }
	_ = json.Unmarshal(style, &is)
	for _, s := range []struct {
		on   bool
		mark string
	}{{is.Bold, "*"}, {is.Italic, "_"}, {is.Strike, "~"}, {is.Code, "`"}} {
		if s.on {
			marks = append(marks, s.mark)
		}
	}
	return marks
}

// words writes one element without its style.
func (e richTextNode) words() string {
	switch e.Type {
	case "user":
		return "<@" + e.UserID + ">"
	case "channel":
		return "<#" + e.ChannelID + ">"
	case "usergroup":
		return "<!subteam^" + e.UsergroupID + ">"
	case "broadcast":
		return "<!" + e.Range + ">"
	case "emoji":
		if e.SkinTone > 0 {
			return ":" + e.Name + "::skin-tone-" + strconv.Itoa(e.SkinTone) + ":"
		}
		return ":" + e.Name + ":"
	case "link": // Slack sends some addresses escaped already
		link := slackTextEscaper.Replace(slackTextUnescaper.Replace(e.URL))
		if e.Text != "" {
			link += "|" + slackTextEscaper.Replace(e.Text)
		}
		return "<" + link + ">"
	case "date":
		return slackTextEscaper.Replace(cmp.Or(e.Fallback, unixTime(e.Timestamp)))
	default: // text, color
		return slackTextEscaper.Replace(cmp.Or(e.Text, e.Value))
	}
}

// unixTime writes a date that has no fallback text. Slack shows it in the time
// zone of each reader, so it names its own.
func unixTime(seconds json.Number) string {
	n, err := seconds.Int64()
	if err != nil {
		return seconds.String()
	}
	return time.Unix(n, 0).UTC().Format("2006-01-02 15:04 UTC")
}
