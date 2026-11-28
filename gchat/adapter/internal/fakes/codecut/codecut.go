// Package codecut is the one table of texts that carry a one-time code, for
// tests only: the cut's own test, the reaction provider's road from the
// settings, and a direct chat's road through inbound all read these rows.
// Every code in it is made up.
package codecut

import (
	_ "embed"
	"encoding/json"
	"strings"
	"testing"
	"unicode"
)

//go:embed rows.json
var rows []byte

// Row is one text. Code is the code it carries, as its upper-case
// characters, or empty for a text that carries none. A text with no code
// stays as it is, unless Cut says the cut takes it anyway: ordinary words
// can have a code's shape, and the cut cannot tell them from one. Kept are
// words around the code that the cut must leave.
type Row struct {
	Name, Text, Code string
	Kept             []string
	Cut              bool
}

// Rows reads the table.
func Rows(t testing.TB) []Row {
	t.Helper()
	var out []Row
	if err := json.Unmarshal(rows, &out); err != nil || len(out) == 0 {
		t.Fatalf("the code-cut table: %d rows, %v", len(out), err)
	}
	return out
}

// Carries reports whether four or more characters of code, in a row, can
// still be read in text once every mark, space and other separator is taken
// out, letters are made upper case and full-width forms read as their ASCII
// ones. It reads a text on its own terms, not by the adapter's matcher, so a
// fault in that matcher cannot hide here.
func Carries(text, code string) bool {
	read := readCode(text)
	for i := 0; i+4 <= len(code); i++ {
		if strings.Contains(read, code[i:i+4]) {
			return true
		}
	}
	return false
}

// How says how much of code can be read in text, for a failure's message:
// "the whole code", "four or more characters of the code" or "none of the
// code". It never says which characters.
func How(text, code string) string {
	switch {
	case strings.Contains(readCode(text), code):
		return "the whole code"
	case Carries(text, code):
		return "four or more characters of the code"
	}
	return "none of the code"
}

func readCode(text string) string {
	var b strings.Builder
	for _, r := range text {
		if 0xFF01 <= r && r <= 0xFF5E {
			r -= 0xFEE0
		}
		r = unicode.ToUpper(r)
		if 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
