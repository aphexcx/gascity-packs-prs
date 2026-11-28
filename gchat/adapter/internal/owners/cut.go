package owners

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ONE READING OF A CODE'S CHARACTERS, for the knock and for the cut. The
// knock reads a whole text as one owner code (CodeShaped, the contract's C4);
// the cut takes the one-time codes it finds out of a text before it leaves
// the adapter for an outside service (Cut). Both read a character by
// codeRune.

// codeRune reads one character as a code's: a letter or digit whose upper
// case, by Unicode as the join's check makes letters upper case, is one of
// the alphabet's, a full-width form read as its ASCII one. ascii says the
// character was ASCII as written: the knock takes only those.
func codeRune(r rune) (c byte, ascii, ok bool) {
	ascii = r <= unicode.MaxASCII
	if 0xFF01 <= r && r <= 0xFF5E {
		r -= 0xFEE0
	}
	if r = unicode.ToUpper(r); r > unicode.MaxASCII || !isCodeChar(byte(r)) {
		return 0, ascii, false
	}
	return byte(r), ascii, true
}

// CodeShaped reads a message's whole text as an owner code: spaces and
// hyphens removed and ASCII letters made upper case, exactly 12 characters of
// the code's alphabet. Any other character, a tab or a newline included,
// leaves the text as it is: not code-shaped.
func CodeShaped(text string) (string, bool) {
	out := make([]byte, 0, 12)
	for _, r := range text {
		if r == ' ' || r == '-' {
			continue
		}
		c, ascii, ok := codeRune(r)
		if !ok || !ascii || len(out) == 12 {
			return "", false
		}
		out = append(out, c)
	}
	if len(out) != 12 {
		return "", false
	}
	return string(out), true
}

// joiner joins the code characters on its two sides, whatever their number:
// a hyphen or another dash, one of Chat's formatting marks, or a mark that
// shows nothing by itself (a zero-width space, a soft hyphen, a combining
// accent).
func joiner(r rune) bool {
	switch r {
	case '-', '*', '_', '~', '`', '\u2212': // the minus sign
		return true
	}
	return unicode.In(r, unicode.Pd, unicode.Cf, unicode.Mn, unicode.Me)
}

// breaker is a letter or a digit that no code holds (an I, an O, a 0, a 1,
// any other script's letter): no code runs across one.
func breaker(r rune) bool {
	if _, _, ok := codeRune(r); ok {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// Cut is what a text keeps when it leaves the adapter for an outside service:
// each place it reads as a one-time code (the owner page's 12 characters, a
// join's or a removal's 10) is taken out, whole and in part, each replaced by
// one space. It reads by codeRune, as the knock does, and reads wider than
// the knock:
//
//   - A text made only of code characters, white space and joiners, with 10
//     or more code characters, is cut whole, to the empty text. The knock
//     reads such a text as a code when it has 12 and its separators are
//     spaces and hyphens.
//   - Otherwise a run of code characters and joiners is cut when it holds 10
//     or more code characters, and so is a chain of runs of four or eight
//     (the page shows a code as three groups of four) that nothing but white
//     space or other separators parts, when the chain holds 10 or more.
//
// A text with no such place is returned as it is. Some codes can go
// unfound, among them: one that its writer split into pieces that are
// neither four nor eight long in a text with more than code characters,
// white space and joiners; one whose last group runs into the next word;
// and one written with letters the cut does not read as a code's, such as
// those that only Unicode normalization maps to the alphabet, or look-alikes
// from another script. Finding every one takes a check against the live
// codes; the owner page's is held only by root's door.
func Cut(text string) string {
	spans, whole := places(text)
	if whole {
		return ""
	}
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	at := 0
	for _, s := range spans {
		b.WriteString(text[at:s[0]])
		b.WriteByte(' ')
		at = s[1]
	}
	b.WriteString(text[at:])
	return b.String()
}

// places answers where Cut takes a text apart: whole when the whole text
// goes, and otherwise the byte spans it replaces, in order.
func places(text string) (spans [][2]int, whole bool) {
	type run struct {
		start, end, n int
		parted        bool // a breaker stands between this run and the one before
	}
	var runs []run
	open, broke, only, total := false, false, true, 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		_, _, code := codeRune(r)
		switch {
		case code && open:
			runs[len(runs)-1].end = i + size
			runs[len(runs)-1].n++
		case code:
			runs = append(runs, run{start: i, end: i + size, n: 1, parted: broke})
			open, broke = true, false
		case open && joiner(r):
			runs[len(runs)-1].end = i + size
		default:
			open = false
			if breaker(r) {
				broke = true
			}
			if !unicode.IsSpace(r) && !joiner(r) {
				only = false
			}
		}
		if code {
			total++
		}
		i += size
	}
	if only && total >= 10 {
		return nil, true
	}
	for k := 0; k < len(runs); {
		m, n := k, runs[k].n
		for m+1 < len(runs) && !runs[m+1].parted && runs[m].n%4 == 0 && runs[m+1].n%4 == 0 {
			m++
			n += runs[m].n
		}
		if n >= 10 {
			spans = append(spans, [2]int{runs[k].start, runs[m].end})
		}
		k = m + 1
	}
	return spans, false
}
