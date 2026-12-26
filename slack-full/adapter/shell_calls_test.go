package main

import (
	"slices"
	"strings"
	"testing"
)

func TestShellCalls(t *testing.T) {
	for script, want := range map[string][]string{
		"":                               nil,
		"a 'b c' \"d;e\" f\\ g # h; i":   {"a|b c|d;e|f g"},
		"a; b && c || d | e & f\ng":      {"a", "b", "c", "d*", "e*", "f", "g"},
		"a >x 2>&1 <y b <<<z c; d >&2 e": {"a|b|c*", "d|e"},
		"a &>x b; c 2>>x; d 12 >x":       {"a|b*", "c*", "d|12*"},
		"(a; b) | c":                     {"a*", "b*", "c"},
		"a \"$(b \"c d\" `e`)\" ${f:-;}": {"b|c d|$()*", "e*", "a|$()|${f:-;}"},
		"a <(b) c":                       {"b*", "a|<()|c"},
		"X=1 env Y=2 nice -n 5 a; while ! b; do c; done >x": {"a*", "b*", "c*"},
		"case x in y) a;; esac; timeout -k 5 60 b":          {"case|x|in|y", "a", "b*"},
		"a <<-'E 1' b <<E2\n\tc\n\tE 1\nd\nE2\ne":           {"a|b", "e"},
		"cat <<E | bash -s\na; b\nE\nc":                     {"cat*", "bash|-s", "a", "b", "c"},
		"bash x.sh <<E\na\nE":                               {"bash|x.sh"},
		"sh -ec 'a; \"b c\"' >x":                            {"sh|-ec|a; \"b c\"*", "a*", "b c*"},
		"a \\\n b $'c\\'d' \"\\$e \\f \\\"g\"":              {"a|b|c'd|$e \\f \"g"},
	} {
		var got []string
		for _, c := range shellCalls(script) {
			call := strings.Join(c.words, "|")
			if c.unseen {
				call += "*"
			}
			got = append(got, call)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", script, got, want)
		}
	}
}

// A script can stop anywhere, and be nothing that a shell would run.
func TestShellCallsOfABrokenScript(t *testing.T) {
	const script = "if a \"b $(c 'd' `e`) ${f}\" $'g\\'' \\\n >h 2>&1 <(i); then bash -c \"j \\\"k\\\"\" <<-'L' <<M | n\n\tL\no\nM\nfi &>p & (q) # r"
	for i := range script {
		shellCalls(script[:i])
		shellCalls(script[i:])
	}
	for _, open := range []string{"(", "$(", "`", "\"$(", "a <<b\n", "bash <<b\n", "<(", "${", "bash -c '"} {
		shellCalls(strings.Repeat(open, 200_000))
	}
}
