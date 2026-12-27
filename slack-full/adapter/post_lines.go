package main

import (
	"slices"
	"strings"
)

// postLine is one line of a post that holds more than one: where its words lie in
// the post's text, and how many of the post's attachments and trusted file paths are
// its own. The post lists those in the order of its lines, which is not the order in
// the text when another bot's line rides ahead. A post of one line names no lines.
type postLine struct {
	TS           string `json:"ts"`
	Start        int    `json:"start"`
	End          int    `json:"end"`
	Attachments  int    `json:"attachments,omitempty"`
	TrustedPaths int    `json:"trusted_paths,omitempty"`
}

func (l postLine) shifted(by int) postLine {
	l.Start, l.End = l.Start+by, l.End+by
	return l
}

// withFilesOf counts the files that the line brings into the post.
func (l postLine) withFilesOf(msg externalInboundMessage) postLine {
	l.Attachments, l.TrustedPaths = len(msg.Attachments), len(msg.trustedFilePaths)
	return l
}

// linesWithRiders returns the lines of base's post when other bots' lines ride ahead
// of its text. Their files stand behind base's own (attachRecoveredPeers).
func linesWithRiders(base externalInboundMessage, riders []peerContextItem) []postLine {
	if len(riders) == 0 {
		return base.lines
	}
	lines := slices.Clone(base.lines)
	if len(lines) == 0 {
		lines = []postLine{postLine{TS: base.ProviderMessageID, End: len(base.Text)}.withFilesOf(base)}
	}
	own, at := len(lines), 0
	for _, rider := range riders {
		text, line := peerContextLine(rider)
		lines = append(lines, line.withFilesOf(rider.inbound).shifted(at))
		at += len(text) + len("\n\n")
	}
	for i := range lines[:own] {
		lines[i] = lines[i].shifted(at)
	}
	return lines
}

// linesFit reports whether lines read from a file can be those of this post.
func linesFit(lines []postLine, text string, attachments []externalAttachment, paths []string) bool {
	files, trusted := 0, 0
	for _, l := range lines {
		if l.Start < 0 || l.End < l.Start || l.End > len(text) || l.Attachments < 0 || l.TrustedPaths < 0 {
			return false
		}
		files, trusted = files+l.Attachments, trusted+l.TrustedPaths
	}
	return files == len(attachments) && trusted == len(paths)
}

// mapPost changes a post's text by a rule and finds the lines again. The rule must
// give the same for the whole as for the lines and what stands between them one by
// one. Where it does not, the lines are no longer known.
func mapPost(text string, lines []postLine, rule func(string) string) (string, []postLine) {
	whole := rule(text)
	if len(lines) == 0 || whole == text {
		return whole, lines
	}
	var cuts []int
	for _, l := range lines {
		cuts = append(cuts, l.Start, l.End)
	}
	slices.Sort(cuts)
	var out strings.Builder
	from, moved := 0, map[int]int{}
	for _, cut := range append(cuts, len(text)) {
		out.WriteString(rule(text[from:cut]))
		from, moved[cut] = cut, out.Len()
	}
	if out.String() != whole {
		return whole, nil
	}
	lines = slices.Clone(lines)
	for i, l := range lines {
		lines[i].Start, lines[i].End = moved[l.Start], moved[l.End]
	}
	return whole, lines
}

// takeOut puts the notice of its deletion in the place of one line of the stored
// post, and drops that line's attachments and file paths. It reports false when the
// copy does not name such a line: it holds only one, or an older adapter stored it.
func (c *inboundHandoffCarry) takeOut(ts string) bool {
	i := slices.IndexFunc(c.Lines, func(l postLine) bool { return l.TS == ts })
	if i < 0 || !linesFit(c.Lines, c.Inbound.Text, c.Inbound.Attachments, c.TrustedFilePaths) {
		return false
	}
	// Copies of this carry are read outside the lock: change none of their lists.
	lines, gone, files, trusted := slices.Clone(c.Lines), c.Lines[i], 0, 0
	for _, l := range lines[:i] {
		files, trusted = files+l.Attachments, trusted+l.TrustedPaths
	}
	c.Inbound.Text = c.Inbound.Text[:gone.Start] + deletedBySenderNotice + c.Inbound.Text[gone.End:]
	c.Inbound.Attachments = slices.Delete(slices.Clone(c.Inbound.Attachments), files, files+gone.Attachments)
	c.TrustedFilePaths = slices.Delete(slices.Clone(c.TrustedFilePaths), trusted, trusted+gone.TrustedPaths)
	c.Inbound.trustedFilePaths = c.TrustedFilePaths
	for j, l := range lines {
		if l.Start > gone.Start {
			lines[j] = l.shifted(gone.Start + len(deletedBySenderNotice) - gone.End)
		}
	}
	lines[i] = postLine{TS: ts, Start: gone.Start, End: gone.Start + len(deletedBySenderNotice)}
	c.Lines = lines
	return true
}
