package main

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// keptWords stand in a form wherever they are, and blockWords where a command can
// begin. There echo stands for itself and for printf, and cat for all else that takes a
// text for no more than that.
var (
	keptWords = slices.Concat(shells, shellRunners, []string{
		"gc", "handoff", "session", "restart", "runtime", "request-restart", "drain-ack", "--drain-ack", "hook", "claim",
		"slack", "reply-current", "publish", "publish-to-channel", "upload", "infinity",
	})
	blockWords = slices.Concat(shellRuns, []string{"for", "case", "function", "coproc", "eval", "trap", "source", "."})
)

var (
	lineNumber = regexp.MustCompile(`\b\d{10}\.\d{6}\b`)
	aWord      = regexp.MustCompile(`^(?:[\w.,/:@%+~^-]|[^\x00-\x7f])+`)
	aName      = regexp.MustCompile(`^\w+`)
	anOperator = regexp.MustCompile(`^(?:\[[\w@*]+\])?(?::?[-=+?]|##?|%%?|//?|\^\^?|,,?|:|@)?`)
	aDocument  = regexp.MustCompile(`^<<(-?)[ \t]*((?:[\w.]|\\.|'[^'\n]*'|"[^"\n]*")+)`)
	// leaveIn matches what in a text can be read as a leave, a claim or an answer.
	leaveIn   = regexp.MustCompile(`(?:gc|\$\{?\w+\}?)["']?(?:[ \t]+[^\s;&|]+){0,5}?[ \t]+(?:handoff|session[ \t]+restart|request-restart|(?:--)?drain-ack|claim)\b|slack[ \t]+(?:reply-current|publish|upload)`)
	runsShell = regexp.MustCompile(`(?:^|[\s/;|&(])(?:sh|bash|zsh|dash|eval)(?:\s|$)`)
	// plainInside and plainQuoted match a double-quoted text that is one word, and one
	// in which nothing is said that a shell or the reader takes for more than text.
	plainInside = regexp.MustCompile(`^"(?:w|0|w/w|\$w|T\d+)"$`)
	plainQuoted = regexp.MustCompile(`^"(?:w|\d|T\d+|\$[w?#@*!$]|\$\{[!#]?w[:=+?#%/,^.*w0 $-]*\}|[] =:.,?!%+@#()*;|&<>'/[\n-]|\\[^\n])*"$`)
)

// former reduces a command to its form.
type former struct {
	src    string
	at     int
	out    []byte
	docs   []formDocument
	lines  map[string]string // the numbers of lines in Slack, and what stands for each
	ends   *int
	quotes int  // how many double quotes are open
	script bool // a shell is given all of it
}

type formDocument struct {
	end, name    string
	tabs, quoted bool
}

// formOf is a command without any word of its own. What is left is the shell's, gc's,
// or a placeholder: w is a word, 0 a number, T1 the number of a line in Slack and E1
// the end of a here-document. It gives the numbers for which a T stands too.
func formOf(command string) (form string, lines map[string]string) {
	f := former{src: command, lines: map[string]string{}, ends: new(int)}
	f.read(0)
	form = strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return ' ' // a tab parts the columns of the list
		}
		return r
	}, string(f.out))
	return renumbered(tidied(form), f.lines)
}

func (f *former) within(script string) string {
	in := former{src: script, lines: f.lines, ends: f.ends, script: true}
	in.read(0)
	return string(in.out)
}

func (f *former) put(s string) { f.out = append(f.out, s...) }

// take puts the next n characters as they are.
func (f *former) take(n int) {
	f.put(f.src[f.at : f.at+n])
	f.at += n
}

func (f *former) has(prefix string) bool { return strings.HasPrefix(f.src[f.at:], prefix) }

func (f *former) name(as string) {
	if name := aName.FindString(f.src[f.at:]); name != "" {
		f.put(as)
		f.at += len(name)
	}
}

// read goes on to the character that ends what is open, or to the end of the script.
func (f *former) read(end byte) {
	cases := 0
	for f.at < len(f.src) {
		c, before := f.src[f.at], byte('\n')
		if len(f.out) > 0 {
			before = f.out[len(f.out)-1]
		}
		switch {
		case end != 0 && c == end && (c != ')' || cases == 0):
			f.take(1)
			return
		case c == '\\':
			f.take(1)
			if f.at < len(f.src) && (end != '"' || strings.IndexByte("$`\"\\\n", f.src[f.at]) >= 0) {
				if f.src[f.at] != 'n' && isWordRune(rune(f.src[f.at])) {
					f.put("w")
					f.at++
				} else {
					f.take(1)
				}
			}
		case f.has("$("), end != '"' && (f.has("<(") || f.has(">(")):
			f.take(2)
			outer, from := f.quotes, len(f.out)
			f.quotes = 0
			f.read(')')
			f.quotes = outer
			if inner, closed := strings.CutSuffix(string(f.out[from:]), ")"); closed {
				f.out = f.out[:from]
				if inner = tidied(inner); inner == "" && f.out[from-2] == '$' {
					f.out[from-1] = 'w' // what a command prints that names nothing is a value like another
				} else {
					f.put(inner + ")")
				}
			}
		case f.has("${"):
			f.take(2)
			if f.has("!") || f.has("#") {
				f.take(1)
			}
			f.name("w")
			op := anOperator.FindString(f.src[f.at:])
			f.at += len(op)
			f.put(op[strings.IndexByte(op, ']')+1:])
			f.read('}')
		case c == '$':
			f.take(1)
			f.name("w")
		case c == '`':
			f.take(1)
			f.read('`')
		case end == '"':
			n := strings.IndexAny(f.src[f.at:], "\"\\$`")
			if n < 0 {
				n = len(f.src) - f.at
			}
			f.put(f.text(f.src[f.at : f.at+n]))
			f.at += n
		case c == '\'' && f.quotes == 0:
			text, _, closed := strings.Cut(f.src[f.at+1:], "'")
			f.at = min(f.at+len(text)+2, len(f.src))
			switch {
			case !closed:
				f.put("'" + f.text(text))
			case leaveIn.MatchString(text) && f.toShell():
				f.put("'" + strings.ReplaceAll(f.within(text), "'", "") + "'")
			case leaveIn.MatchString(text), text != "" && !strings.ContainsFunc(text, isWordRune):
				f.put("'" + f.text(text) + "'")
			case aWord.FindString(text) == text && text != "":
				f.put(f.word(text))
			default:
				f.put("w")
			}
		case c == '"':
			from := len(f.out)
			f.take(1)
			f.quotes++
			f.read('"')
			f.quotes--
			text := inQuotes(string(f.out[from:]))
			f.out = append(f.out[:from], text...)
		case c == '#' && strings.IndexByte(" \t\n;&|()`", before) >= 0:
			comment, _, _ := strings.Cut(f.src[f.at:], "\n")
			f.put("# " + strings.TrimSpace(f.text(comment[1:])))
			f.at += len(comment)
		case f.has("<<<"):
			f.take(3)
		case c == '<' && aDocument.MatchString(f.src[f.at:]):
			f.announced()
		case c == '\n':
			line := string(f.out[bytes.LastIndexByte(f.out, '\n')+1:])
			f.take(1)
			for _, d := range f.docs {
				f.document(d, f.script || runsShell.MatchString(line))
			}
			f.docs = nil
		default:
			word := aWord.FindString(f.src[f.at:])
			if word == "" {
				f.take(1)
				if c == '(' {
					f.read(')')
				}
				break
			}
			f.at += len(word)
			word = f.word(word)
			f.put(word)
			switch word {
			case "case":
				cases++
			case "esac":
				cases = max(0, cases-1)
			}
		}
	}
}

// inQuotes is what stands for a text in double quotes: a word where it is plain, but
// "w'w" where an apostrophe stands in it.
func inQuotes(text string) string {
	switch {
	case plainInside.MatchString(text):
		return strings.Trim(text, `"`)
	case plainQuoted.MatchString(text) && strings.Contains(text, "'"):
		return `"w'w"`
	case plainQuoted.MatchString(text):
		return "w"
	}
	return text
}

func isWordRune(r rune) bool {
	return r >= 0x80 || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// command is what stands before the next word in its command.
func (f *former) command() []byte { return f.out[bytes.LastIndexAny(f.out, "\n;|&(`")+1:] }

// toShell reports whether a shell is named in the command that is being read.
func (f *former) toShell() bool { return f.script || runsShell.Match(f.command()) }

// begins reports whether the next word is a command, by what stands before it.
func (f *former) begins() bool {
	runs := false
	for _, word := range strings.Fields(string(f.command())) {
		switch {
		case slices.Contains(shellRunners, path.Base(word)):
			runs = true
		case slices.Contains(shellRuns, word), runs && (word == "0" || word[0] == '-'), strings.HasPrefix(word, "w="):
		default:
			return false
		}
	}
	return true
}

// word is what stands for a word behind which the script goes on at f.at.
func (f *former) word(word string) string {
	name, letters := path.Base(word), strings.ContainsFunc(word, isWordRune)
	next := byte(0)
	if f.at < len(f.src) {
		next = f.src[f.at]
	}
	switch {
	case lineNumber.MatchString(word):
		number := lineNumber.FindString(word)
		if f.lines[number] == "" {
			f.lines[number] = fmt.Sprintf("T%d", len(f.lines)+1)
		}
		return f.lines[number]
	case slices.Contains(keptWords, word), word == "in" && regexp.MustCompile(`\b(?:for|case) `).Match(f.command()):
		return word
	case (slices.Contains(blockWords, word) || word == "esac") && f.begins():
		return word
	case (name == "echo" || name == "printf") && f.begins():
		return "echo"
	case slices.Contains(runNothing, name) && name != "gc" && f.begins():
		return "cat"
	case !letters && len(word) <= 2 && word != "/" && word != ".":
		return word
	case !letters:
		return "w/w"
	case len(word) == 1 && unicode.IsDigit(rune(word[0])) && (next == '<' || next == '>' || bytes.HasSuffix(f.out, []byte(">&"))):
		return word // the number of a stream
	case strings.HasPrefix(word, "--"):
		return "--w"
	case word[0] == '-' || word[0] == '+':
		flags := ""
		for _, letter := range "csoOS" { // to a shell they tell what the next words are, and S to env
			if strings.ContainsRune(word, letter) {
				flags += string(letter)
			}
		}
		if flags == "" {
			flags = "w"
		}
		return word[:1] + flags
	case number.MatchString(word):
		return "0"
	case strings.Contains(word, "/") && (name == "gc" || slices.Contains(shells, name) || slices.Contains(shellRunners, name)):
		return "w/" + name
	case strings.Contains(word, "/"):
		return "w/w"
	case next == '=' && aName.FindString(word) != word:
		return "w-w"
	}
	return "w"
}

// text is what stands for a text that is no script by itself: one word, or two where a
// blank stands in it, and each leave that it names, with what stands before the leave.
func (f *former) text(text string) string {
	if aWord.FindString(text) == text && text != "" {
		return f.word(text)
	}
	trimmed := strings.TrimSpace(text)
	words := "w"
	switch {
	case leaveIn.MatchString(text):
		words = f.leaves(text)
	case !strings.ContainsFunc(text, isWordRune):
		words = trimmed[:min(2, len(trimmed))]
	case strings.Contains(trimmed, "'"):
		words = "w'w"
	case strings.ContainsAny(trimmed, " \t\n"):
		words = "w w"
	}
	if text != "" && strings.ContainsAny(text[:1], " \t\n") {
		words = " " + words
	}
	if trimmed != "" && strings.ContainsAny(text[len(text)-1:], " \t\n") {
		words += " "
	}
	return words
}

func (f *former) leaves(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		words, at := "", 0
		for _, m := range leaveIn.FindAllStringIndex(line, -1) {
			for inner := leaveIn.FindStringIndex(line[m[0]+1 : m[1]]); inner != nil; inner = leaveIn.FindStringIndex(line[m[0]+1 : m[1]]) {
				m[0] += 1 + inner[0] // the last gc before the name is the one that can be asked for it
			}
			before := strings.TrimRight(line[at:m[0]], " \t")
			if cut := strings.LastIndexAny(before, ";&|({`'"); cut >= 0 {
				words += "w " + before[cut:cut+1] + " "
				before = before[cut+1:]
			}
			if cut := strings.LastIndex(before, `\n`); cut >= 0 {
				words += `w\n`
				before = before[cut+2:]
			}
			words += strings.Repeat("w ", min(5, len(strings.Fields(before)))) // a leave behind so many is no command in any reading
			leave := former{src: line[m[0]:m[1]], lines: f.lines, ends: f.ends, quotes: 1}
			leave.read(0)
			words += string(leave.out) + " "
			at = m[1]
		}
		if strings.TrimSpace(line[at:]) != "" {
			words += "w"
		}
		if words = strings.TrimSpace(words); words != "" && !slices.Contains(lines, words) {
			lines = append(lines, words)
		}
	}
	return strings.Join(lines, "\n")
}

// announced takes a << and the word behind it.
func (f *former) announced() {
	m := aDocument.FindStringSubmatch(f.src[f.at:])
	*f.ends++
	d := formDocument{end: strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(m[2]), name: fmt.Sprintf("E%d", *f.ends), tabs: m[1] != "", quoted: strings.ContainsAny(m[2], `'"\`)}
	quote := ""
	if d.quoted {
		quote = "'"
	}
	f.at += len(m[0])
	f.put("<<" + m[1] + quote + d.name + quote)
	f.docs = append(f.docs, d)
}

// document reduces a here-document, which a shell can be the one to read.
func (f *former) document(d formDocument, script bool) {
	from, to, found := f.at, f.at, false
	for f.at < len(f.src) && !found {
		to = f.at
		line, _, _ := strings.Cut(f.src[f.at:], "\n")
		f.at = min(f.at+len(line)+1, len(f.src))
		if d.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		found = line == d.end
	}
	if !found {
		to = len(f.src)
	}
	body := f.src[from:to]
	switch {
	case script:
		f.put(f.within(body))
	case !d.quoted && strings.ContainsAny(body, "$`"):
		in := former{src: body, lines: f.lines, ends: f.ends, quotes: 1}
		for in.at < len(body) {
			in.read('"')
		}
		f.put(string(in.out))
	default:
		said := map[string]bool{"": true}
		for line := range strings.Lines(body) {
			if line = strings.TrimSpace(f.text(strings.TrimSpace(line))); !leaveIn.MatchString(line) {
				line = "w"
				if strings.Contains(body, "'") {
					line = "w'w"
				}
			}
			if !said[line] {
				said[line] = true
				f.put(line + "\n")
			}
		}
	}
	if !bytes.HasSuffix(f.out, []byte("\n")) {
		f.put("\n")
	}
	if found {
		f.put(d.name + "\n")
	}
}

// namedInForm matches a leave, a claim or an answer in a form.
var namedInForm = regexp.MustCompile(`handoff|session restart|request-restart|drain-ack|claim|slack (?:reply-current|publish|upload)`)

const (
	// plainWord is an argument that says nothing by itself, and behindPlain what can
	// stand behind the last one, but for a word that is not plain.
	plainWord   = `(?:w'w|w|0|\$w|\$[?#@*!$-]|"w'w"|--w|[-+][csoOS]+|[-+]w|--?|!?==?|[][%,+:~^@.*?/!=-]|\\.)+`
	behindPlain = "( ?[\\n;&|)<>`\"'$(]| [0-9]?[<>]| T|$)"
	atCommand   = "(?m)(^|[;&|({`] ?|\\b(?:then|do|else|if|while|until|elif|timeout 0|w=w) )"
	redirected  = `(?: ?(?:[0-9]?>&[0-9]|[0-9&]?[<>] ?w))`
	harmless    = `(?:timeout 0 )?(?:cat|echo|gc w|w=w)`
	anyProgram  = `(?:timeout 0 |w=w )*(?:cat|echo|gc w|w=w|w/w|w|(?:bash|sh|zsh|\.|source) (?:w/w|w))`
)

// tidyings leave out what the reading of a leave does not depend on, one after the
// other, as long as one of them finds something: the quotes of a text without a name,
// the file behind a redirection, and the arguments of a command that is no leave,
// answer or shell.
var tidyings = []struct {
	what *regexp.Regexp
	to   string
}{
	{regexp.MustCompile(` *\\\n *`), ` `},
	{regexp.MustCompile(`\$\{[!#]?w(?:(?::?[-=+?]|##?|%%?|//?|:|,,?|\^\^?)[w0/.*:$ -]*)?\}`), `$$w`},
	{regexp.MustCompile(`\$\(\([w0 $+*/%()-]*\)\)`), `$$w`},
	{regexp.MustCompile(`\$\(` + harmless + redirected + `*(?: \| ` + harmless + redirected + `*)*\)`), `$$w`},
	{regexp.MustCompile(`([0-9&]?[<>])[>|]? ?(?:\$w|w)(?:/w)*\b`), `${1}w`},
	{regexp.MustCompile(`(?:\bw=(?:w|0|\$w|w/w)? ){2,}|\bw=(?:0|\$w|w/w|""|) `), `w=w `},
	{regexp.MustCompile(`(?m)\bw=(?:0|\$w|w/w|)$`), `w=w`},
	{regexp.MustCompile(`\bw=(?:0|\$w|w/w|)([;)])`), `w=w$1`},
	{regexp.MustCompile(`\bgc (?:slack|session|runtime) (?:w|--w|cat)\b`), `gc w`},
	{regexp.MustCompile(`\bgc hook(?: --?w| w)*` + behindPlain), `gc w$1`},
	{regexp.MustCompile(atCommand + `\[\[?(?: ` + plainWord + `)+` + behindPlain), `${1}cat$2`},
	{regexp.MustCompile(atCommand + `(cat|echo|w|w/w)(?: T\d+| ` + plainWord + `)+` + behindPlain), `$1$2$3`},
	{regexp.MustCompile(atCommand + `gc(?: T\d+| ` + plainWord + `)+` + behindPlain), `${1}gc w$2`},
	{regexp.MustCompile(atCommand + `((?:bash|sh|zsh|\.|source) (?:w/w|w))(?: T\d+| (?:w|0|--w|w/w|\$w|"w'w"))+` + behindPlain), `$1$2$3`},
	{regexp.MustCompile(`((?:handoff|restart|drain-ack|claim|reply-current|publish|publish-to-channel|upload|T\d+))(?: ` + plainWord + `)+` + behindPlain), `$1$2`},
	{regexp.MustCompile(`(?: (?:w|0|w/w|\(0\)|w'w)){6,}`), ` w w w w w`},
	{regexp.MustCompile(`\bfor w in ` + plainWord + `(?: ` + plainWord + `)+`), `for w in w`},
	{regexp.MustCompile(`\b(do|then|else)(;|\n) ?`), `$1 `},
	{regexp.MustCompile(`\b(do|then|else) ` + harmless + redirected + `*(?: \| ` + harmless + redirected + `*)*(?:; |\n| && )((?:[^defw]|gc|w))`), `$1 $2`},
	{regexp.MustCompile(`\b(?:for w in (?:w|\$w)|(?:while|until|if) (?:! )?` + anyProgram + redirected + `*)(?:; |\n)(?:do|then) ` + anyProgram + redirected + `*(?: \| ` + anyProgram + redirected + `*)*(?:(?:; |\n)else ` + anyProgram + redirected + `*)?(?:; |\n)(?:done|fi)\b`), `w`},
	{regexp.MustCompile(`((?: \| cat)` + redirected + `*)(?: \| cat` + redirected + `*)+`), `$1`},
	{regexp.MustCompile(`(?m)^# (?:w w|w)$|[ ;]+$`), ``},
	{regexp.MustCompile(` *; *;* *`), `; `},
	{regexp.MustCompile(`  +`), ` `},
	{regexp.MustCompile(`ww+`), `w`},
}

var (
	between = regexp.MustCompile(`; | && | \|\| |\n`)
	// nameless is a command, or some joined by pipes, of which the reader has to know no
	// more than whether it runs a file or a program that it does not know.
	nameless = regexp.MustCompile(`^` + anyProgram + redirected + `*(?: \| ` + anyProgram + redirected + `*)*$`)
	aFile    = regexp.MustCompile(`(?:^| )w/w|\b(?:bash|sh|zsh|\.|source) `)
	aProgram = regexp.MustCompile(`(?:^|\| |0 |w=w )w(?: |$)`)
	// aNote is a here-document without a name in it.
	aNote    = regexp.MustCompile(`(?m)^(?:cat|echo|w|gc w)` + redirected + `* <<-?('?)E\d+'?` + redirected + `*(?: \| (?:cat|w))*\n(w'w|w)\nE\d+$`)
	numbered = regexp.MustCompile(`\b[TE]\d+\b`)
)

func tidied(form string) string {
	before := ""
	for n := 0; before != form && n < 100; n++ { // a form is done after a few
		before = form
		for _, tidy := range tidyings {
			form = tidy.what.ReplaceAllString(form, tidy.to)
		}
		notes := 0
		form = aNote.ReplaceAllStringFunc(form, func(note string) string {
			if notes++; notes > 1 {
				return ""
			}
			m := aNote.FindStringSubmatch(note)
			return "cat >w <<" + m[1] + "E0" + m[1] + "\n" + m[2] + "\nE0"
		})
		form = withoutNameless(form)
	}
	return form
}

// withoutNameless keeps of the commands that name nothing one that runs a file and one
// that runs a program, and of lines that say the same one.
func withoutNameless(form string) string {
	var kept, joins []string // each command, and what joins the next one to it
	said, last := map[string]bool{}, ""
	for at := 0; at <= len(form); {
		end, next := len(form), len(form)+1
		if m := between.FindStringIndex(form[at:]); m != nil {
			end, next = at+m[0], at+m[1]
		}
		one, join := strings.TrimSpace(form[at:end]), form[end:min(next, len(form))]
		at = next
		if nameless.MatchString(one) && !(strings.HasSuffix(last, "E0") && strings.Contains(last, "<<")) {
			switch {
			case aFile.MatchString(one):
				one = "w/w"
			case aProgram.MatchString(one):
				one = "w"
			default:
				one = ""
			}
			if said[one] {
				one = ""
			}
			said[one] = true
		}
		if one == "" || one == last && !strings.Contains(one, "E") {
			if n := len(joins); n > 0 && (joins[n-1] == " && " || joins[n-1] == " || ") {
				joins[n-1] = join
			}
			continue
		}
		last = one
		kept, joins = append(kept, one), append(joins, join)
	}
	var out strings.Builder
	for i, one := range kept {
		out.WriteString(one + joins[i])
	}
	return strings.TrimRight(out.String(), " ;\n")
}

// renumbered counts the lines and the here-documents of a form from 1 on again.
func renumbered(form string, lines map[string]string) (string, map[string]string) {
	names, count := map[string]string{}, map[byte]int{}
	form = numbered.ReplaceAllStringFunc(form, func(name string) string {
		if names[name] == "" {
			count[name[0]]++
			names[name] = fmt.Sprintf("%c%d", name[0], count[name[0]])
		}
		return names[name]
	})
	kept := map[string]string{}
	for number, name := range lines {
		if names[name] != "" {
			kept[number] = names[name]
		}
	}
	return form, kept
}
