package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// handoffReplayInventedTexts is the one list the handoff replay tests take
// their words from: the text of every Slack line they send and every prompt
// they put into a fake conversation. Each phrase was written for these tests.
// None is copied from a real conversation, journal or dead-letter file: this
// repository is public, so a test that replays a real incident keeps the
// incident's order and timing and never its words. To add a text, write a new
// phrase here first. TestHandoffReplayTextsAreInvented fails on any replay
// text that is not on this list.
var handoffReplayInventedTexts = []string{
	// Lines people send.
	"is the map status check live yet?",
	"copper kites and plum lanterns arrive by tuesday",
	"first dm during handoff restart",
	"please confirm the deploy before handing off",
	"check release status after restart",
	"arrived after being dead-lettered",
	"regular update in a living session",
	"message after failed handoff",
	"real deferred body",
	"different body",
	"seven paper boats sail past the mill",
	"the walnut cart needs a new wheel",
	"a different note about the orchard gate",
	"ring the brass bell twice at noon",
	"pebbles counted under the cedar bridge",

	// Prompts a fake conversation starts with.
	"mayor boot prompt",
	"new mayor startup prompt",
	"boot",
	"startup",
	"boot prompt",
	"new startup prompt",
	"new conversation first prompt",
	"living boot prompt",
	"later startup prompt",
}

// handoffReplayTextArgs names each fake-conversation helper that takes a
// line's text and the position of that argument.
var handoffReplayTextArgs = map[string]int{
	"fakeExtmsgReminder":      2,
	"fakeDeferredHookSuccess": 5,
	"ingestionTestRecord":     2,
	"fakeUserEntry":           3,
}

// TestHandoffReplayTextsAreInvented reads the source of every handoff replay
// test file and checks that each text it sends or puts into a conversation is
// on handoffReplayInventedTexts: the Text of every externalInboundMessage, the
// text argument of the fake-conversation helpers, and the words after
// "(human): " in any hand-built reminder. It also checks that every phrase on
// the list is used, so the scan cannot pass by finding nothing.
func TestHandoffReplayTextsAreInvented(t *testing.T) {
	invented := map[string]bool{}
	for _, s := range handoffReplayInventedTexts {
		if invented[s] {
			t.Errorf("phrase %q is on the list twice", s)
		}
		invented[s] = true
	}

	files, err := filepath.Glob("handoff_delivery*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no handoff replay test files found (err=%v)", err)
	}
	used := map[string]bool{}
	sites := 0
	check := func(fset *token.FileSet, pos token.Pos, where, text string) {
		sites++
		used[text] = true
		if !invented[text] {
			t.Errorf("%s: %s text %q is not on handoffReplayInventedTexts; write an invented phrase and add it there", fset.Position(pos), where, text)
		}
	}

	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		var fileDecls []ast.Node
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok {
				fileDecls = append(fileDecls, gd)
			}
		}
		fileConsts := replayStringConsts(t, fset, nil, fileDecls...)
		for _, decl := range f.Decls {
			consts := fileConsts
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				consts = replayStringConsts(t, fset, fileConsts, fn.Body)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CompositeLit:
					if id, ok := n.Type.(*ast.Ident); !ok || id.Name != "externalInboundMessage" {
						return true
					}
					for _, elt := range n.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "Text" {
							continue
						}
						text, ok := replayResolveString(kv.Value, consts)
						if !ok {
							t.Errorf("%s: externalInboundMessage.Text is not a string literal or constant; use one from handoffReplayInventedTexts", fset.Position(kv.Value.Pos()))
							continue
						}
						check(fset, kv.Value.Pos(), "externalInboundMessage.Text", text)
					}
				case *ast.CallExpr:
					fun, ok := n.Fun.(*ast.Ident)
					if !ok {
						return true
					}
					idx, ok := handoffReplayTextArgs[fun.Name]
					if !ok || idx >= len(n.Args) {
						return true
					}
					text, ok := replayResolveString(n.Args[idx], consts)
					if !ok {
						// fakeUserEntry also carries reminders built by the
						// helpers above, whose own text argument is checked.
						if fun.Name != "fakeUserEntry" {
							t.Errorf("%s: %s text argument is not a string literal or constant; use one from handoffReplayInventedTexts", fset.Position(n.Args[idx].Pos()), fun.Name)
						}
						return true
					}
					check(fset, n.Args[idx].Pos(), fun.Name, text)
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(n.Value)
					if err != nil {
						return true
					}
					const marker = "(human): "
					for rest := s; ; {
						i := strings.Index(rest, marker)
						if i < 0 {
							break
						}
						rest = rest[i+len(marker):]
						text := rest
						if j := strings.Index(text, "\n"); j >= 0 {
							text = text[:j]
						}
						if text != "" {
							check(fset, n.Pos(), "hand-built reminder", text)
						}
					}
				}
				return true
			})
		}
	}

	if sites == 0 {
		t.Fatal("the scan found no replay texts")
	}
	for _, s := range handoffReplayInventedTexts {
		if !used[s] {
			t.Errorf("phrase %q is on handoffReplayInventedTexts but no replay test uses it (the scan may have missed a site)", s)
		}
	}
}

// replayStringConsts maps the name of every string constant declared in
// nodes to its value, on top of outer. A name given two different values in
// nodes fails the test, since the scan could not tell which one a use means.
func replayStringConsts(t *testing.T, fset *token.FileSet, outer map[string]string, nodes ...ast.Node) map[string]string {
	t.Helper()
	out := map[string]string{}
	for k, v := range outer {
		out[k] = v
	}
	local := map[string]string{}
	visit := func(n ast.Node) bool {
		gd, ok := n.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			return true
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				if prev, ok := local[name.Name]; ok && prev != v {
					t.Errorf("%s: constant %s has two values in one function; the text scan cannot resolve it", fset.Position(name.Pos()), name.Name)
				}
				local[name.Name] = v
				out[name.Name] = v
			}
		}
		return true
	}
	for _, n := range nodes {
		ast.Inspect(n, visit)
	}
	return out
}

// replayResolveString returns the string value of a string literal or of a
// constant named in consts.
func replayResolveString(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := consts[e.Name]
		return s, ok
	}
	return "", false
}
