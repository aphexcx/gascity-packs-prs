package main

import (
	"strings"
	"unicode"
)

// ingestionText is the form in which a payload is compared with the text a
// session recorded. A terminal paste does not keep every byte: runes that draw
// nothing can be dropped, a tab can be written as four spaces, a carriage
// return or a line separator as a line break. So both sides are reduced to what
// a paste keeps: letters, numbers, punctuation, symbols, spaces and line breaks.
// This says what stays and not what goes, because a list of undrawn runes is
// never complete. Marks go as a whole, since some of them draw nothing. It is
// used for comparing alone; what is sent to a session does not go through it.
func ingestionText(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S, unicode.Z) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
			return r
		}
		return -1
	}, pasteSpacing.Replace(text))
}

var pasteSpacing = strings.NewReplacer("\t", "    ", "\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n", "\u0085", "\n")
