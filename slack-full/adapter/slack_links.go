package main

import (
	"regexp"
	"strings"
)

// slackLabeledLinkRE matches a Slack link token with a label: <url|label>,
// for a web address or a mailto address.
var slackLabeledLinkRE = regexp.MustCompile(`<((?:https?://|mailto:)[^|>\s]+)\|([^>]*)>`)

// rewriteSlackAutoLinkLabels shortens the links Slack labels by itself to
// the address alone. Slack sends a pasted address as <https://x.y/a|x.y/a>
// (and an email as <mailto:a@b.c|a@b.c>): the label is the address again
// without its scheme, so a reminder printed the same address twice. A label
// a person chose (<https://x.y/a|the report>) carries meaning and stays as
// Slack sent it.
func rewriteSlackAutoLinkLabels(text string) string {
	if !strings.Contains(text, "|") {
		return text
	}
	return slackLabeledLinkRE.ReplaceAllStringFunc(text, func(tok string) string {
		m := slackLabeledLinkRE.FindStringSubmatch(tok)
		if m == nil || !slackLinkLabelIsAddress(m[1], m[2]) {
			return tok
		}
		return m[1]
	})
}

// slackLinkLabelIsAddress reports whether label is address as Slack writes
// it for a label it chose itself: without the scheme, and for a web address
// with or without its trailing slash.
func slackLinkLabelIsAddress(address, label string) bool {
	if label == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(address, "mailto:"); ok {
		return label == rest
	}
	rest := address
	for _, scheme := range []string{"https://", "http://"} {
		if r, ok := strings.CutPrefix(rest, scheme); ok {
			rest = r
			break
		}
	}
	return label == rest || label == strings.TrimSuffix(rest, "/") || label == address
}
