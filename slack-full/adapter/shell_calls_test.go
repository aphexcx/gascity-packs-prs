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

		"bash <<E >x\na\nE\nb":                                {"bash*", "a*", "b"},
		"bash <<E 2>&1 | c\na\nE":                             {"bash*", "a*", "c"},
		"timeout 60 bash <<E\na\nE\nb":                        {"bash*", "a*", "b"},
		"cat <<E | bash >x\na\nE":                             {"cat*", "bash*", "a*"},
		"bash <<E &\na\nE":                                    {"bash*", "a*"},
		"bash <<<'a; b' c.sh\nbash <<<'d; e'":                 {"bash|c.sh", "bash", "d", "e"},
		"a; exec >x 2>&1; b":                                  {"a", "b*"},
		"(exec >x; a); exec 2>&1; b":                          {"a*", "b"},
		"f() { a; }; f >x; b":                                 {"a*", "f*", "b"},
		"f() { a; }; g () { f; }\nb=$(g); c":                  {"a*", "f*", "g*", "c"},
		"f() { bash <<<a; }; f >x; b":                         {"bash*", "a*", "f*", "b"},
		"a <<E\n$(bash <<<b) `c`\nE\nd":                       {"a", "bash*", "b*", "c*", "d"},
		"f() { bash <<E; }\na\nE\nf >x; b; bash <<<c":         {"bash*", "a*", "f*", "b", "bash", "c"},
		"function f { a; }; f | b; f":                         {"a*", "f*", "b", "f"},
		"a $(case x in y) b;; (z) c;; esac; d) e; f":          {"case|x|in|y*", "b*", "z*", "c*", "d*", "a|$()|e", "f"},
		"a >&10 b; c 2>&1x; d 2>&1; e >&2 f":                  {"a|b*", "c*", "d", "e|f"},
		"a 1<b; c <d; bash <<E\ne $(f)\nE":                    {"a*", "c", "bash", "e|$()", "f*"},
		"nice echo gc handoff; env --unset=a b gc handoff":    {"echo|gc|handoff", "b|gc|handoff"},
		"timeout Inf a b; timeout -k 5 infinity c; eval -- d": {"a|b*", "c*", "eval|--|d", "d"},
		"timeout \"$T\" gc handoff":                           {"gc|handoff*"},
		"env -u A gc handoff; exec -a b nice bash -c c":       {"gc|handoff", "bash|-c|c", "c"},
		"bash -cl a; sh -c -- b; bash -c -e c":                {"bash|-cl|a", "a", "sh|-c|--|b", "b", "bash|-c|-e|c", "c"},
		"bash -o pipefail <<E\na\nE\nbash -s b <<E\nc\nE":     {"bash|-o|pipefail", "a", "bash|-s|b", "c"},
		"bash x -c y; sh -- x -c z":                           {"bash|x|-c|y", "sh|--|x|-c|z"},
		"bash -s -- -c b <<E\na\nE\nbash -s c -c <<<d":        {"bash|-s|--|-c|b", "a", "bash|-s|c|-c", "d"},
		"bash -s -c a <<E\nb\nE":                              {"bash|-s|-c|a", "a", "b"},
		"bash -c true -s; cat <<E\ngc handoff\nE":             {"bash|-c|true|-s", "true", "cat"},
		"bash --rcfile x <<E\na\nE\nbash --rcfile x -c b":     {"bash|--rcfile|x", "a", "bash|--rcfile|x|-c|b", "b"},

		"a ${b:-$(c)} \"${d:-`e`}\"":               {"c*", "e*", "a|${b:-$()}|${d:-$()}"},
		"a \"${b#\\{}\" \"${c:-\"{\"}\"; d":        {"a|${b#{}|${c:-{}", "d"},
		"a \"${b:-\"}\"}\" ${c:-'}'}; d":           {"a|${b:-}}|${c:-}}", "d"},
		"a \"$(case x in y) b;; *) c;; esac)\"; d": {"case|x|in|y*", "b*", "**", "c*", "a|$()", "d"},
		"a <<E\n$(b) `c` \"${d:-$(e)}\" \\$(f)\nE": {"a", "b*", "c*", "e*"},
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
	for _, open := range []string{"(", "$(", "`", "\"$(", "a <<b\n", "bash <<b\n", "<(", "${", "bash -c '", "env -u ", "env -u $a ", "env $a -S 'b c' ", "timeout $a sh -c ", "env -S 'env -u "} {
		shellCalls(strings.Repeat(open, 200_000))
	}
}

// Where a script stops in the middle of a word or a bracket, or a form is met that
// shells read in more than one way, the reader can have lost its place. Then every
// leave that the text shows is one, and its output may be hidden.
func TestShellCallsWithoutAnEnd(t *testing.T) {
	for _, open := range []string{
		"a 'b", "a \"b", "a $'b", "a ${b", "a \"${b", "a \"${b:-\"c", "a $(b", "a \"$(b", "a `b", "a `b 'c", "(a", "a <(b", "a <<b",
		"a \"$(case b in c) d\")\"", "a )", "a ${b:-{}", "a \"${b#'}'}\"", "a ${ b;", "gc() { :; }", "env" + strings.Repeat(" -u $a", 300),
	} {
		for _, script := range []string{open + "\ngc handoff b\n", "gc handoff b\n" + open} {
			calls := shellCalls(script)
			if !slices.ContainsFunc(calls, leavesConversation) {
				t.Errorf("%q: no leave in %v", script, calls)
			}
			if slices.ContainsFunc(calls, func(c shellCall) bool { return leavesConversation(c) && !c.unseen }) {
				t.Errorf("%q: the output of a leave is certain in %v", script, calls)
			}
		}
	}
}

// Every piece of a script can be all that is there, also in a text that it holds.
func TestShellCallsOfEveryPiece(t *testing.T) {
	const script = "f() { a; }\necho 'g() { b; }; g' g >h; ./h; case i in j) f;; esac <<k | bash\n$(l() { q; }; l l >l) function m { n; }; m &\nk\n}; X='o() (p'; eval \"$X\""
	for from := range script {
		for to := from; to <= len(script); to++ {
			shellCalls(script[from:to])
		}
	}
	shellCalls("bash <<E\n: '$(f() { a; b; c; })'\nE\nd f >x")
}
