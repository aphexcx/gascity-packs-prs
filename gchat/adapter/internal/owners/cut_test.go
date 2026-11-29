package owners

import (
	"strings"
	"testing"

	"gchat-adapter/internal/fakes/codecut"
)

// TestChatOwnerCodeCut: the cut takes the one-time code of each of the
// table's rows out of its text, whole and in part, alone, inside a sentence
// and split by formatting marks, and leaves the words around it. A row with
// no code stays as it was, unless the row says the cut takes it anyway
// (ordinary words with a code's shape). Each failure names its row, never
// the code.
func TestChatOwnerCodeCut(t *testing.T) {
	rows := codecut.Rows(t)
	for _, row := range rows {
		got := Cut(row.Text)
		if row.Code == "" {
			if changed := got != row.Text; changed != row.Cut {
				t.Errorf("%s: changed=%v, want %v", row.Name, changed, row.Cut)
			}
			continue
		}
		if codecut.Carries(got, row.Code) {
			t.Errorf("%s: the cut leaves %s", row.Name, codecut.How(got, row.Code))
		}
		for _, kept := range row.Kept {
			if !strings.Contains(got, kept) {
				t.Errorf("%s: the words around the code were cut (kept row %q)", row.Name, kept)
			}
		}
	}
}

// TestChatOwnerCodeCutTakesWhatTheKnockReads: every text the knock reads as
// a code is cut whole, so the cut is never narrower than the knock.
func TestChatOwnerCodeCutTakesWhatTheKnockReads(t *testing.T) {
	for i, text := range []string{"ABCD-EFGH-JKLM", "abcd efgh jklm", "A B C D E F G H J K L M", "--abcdefghjklm--", "yes that helps", " ABCDEFGHJKLM "} {
		if _, ok := CodeShaped(text); !ok {
			t.Fatalf("row %d: the knock does not read it, the row proves nothing", i)
		}
		if Cut(text) != "" {
			t.Errorf("row %d: the knock reads a code and the cut leaves text", i)
		}
	}
}
