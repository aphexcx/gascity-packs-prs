package main

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// shellCall is one command of a shell script: its words, without their quotes and
// without what only runs it, as `if`, `exec` or `timeout 60`.
type shellCall struct {
	words []string
	// unseen is a call whose output the script may keep from its own.
	unseen bool
	// reads is a shell that runs what it is given to read, and given one with a
	// here-document of its own.
	reads, given bool
	zsh          bool // it stands in zsh's reading of a script that bash reads in another way
}

// shellCalls splits a script into its commands as a shell does. A character in
// quotes splits nothing. A comment is no command, and a text is none unless a shell
// is given it to run. Only the script is read, not what became of it: a command in a
// branch that was not taken is one of them.
//
// A script is without a leave, or shows what a leave printed, only where the reader
// followed it to its end. Where it runs something that does not stand in it, such as a
// file, a leave in one of its texts is a call too. Where the reader may have lost its
// place, each leave that the script shows is a call, and no output counts as seen. So it
// is where bash and zsh read the script in two ways. Then what leaves or claims in either
// reading is given, and its other calls only when it can claim its answers in Slack.
func shellCalls(script string) []shellCall {
	bash, zsh := shellReader{}, shellReader{zsh: true, differs: true}
	bash.read(script)
	if bash.differs {
		zsh.read(script)
		inBash, inZsh := bash.answers(), zsh.answers()
		if !canClaim(inBash, inZsh) {
			bash.onlyLeaves(0)
		}
		if !canClaim(inZsh, inBash) {
			zsh.onlyLeaves(0)
		}
		for _, c := range zsh.calls {
			c.zsh = true
			bash.calls = append(bash.calls, c)
		}
	}
	return bash.calls
}

func (r *shellReader) answers() []shellCall {
	return slices.DeleteFunc(slices.Clone(r.calls), func(c shellCall) bool { return !answersInSlack(c) })
}

// canClaim reports whether Slack's receipts, as many as one reading of a script holds
// answers, are for these answers, though the other reading holds others. They are when it
// holds more, for read the other way the script sends fewer. When both hold as many, they
// can be for the other reading's. So each answer has to be the other's at that place too:
// each name in it that a line can have stands there, if only in a text.
func canClaim(answers, others []shellCall) bool {
	if len(answers) != len(others) {
		return len(answers) > len(others)
	}
	for i, c := range answers {
		there := strings.Join(others[i].words, " ")
		for _, w := range c.words {
			if name := nameAtEnd.FindStringSubmatch(w); name != nil && !strings.Contains(there, name[1]) {
				return false
			}
		}
	}
	return true
}

// nameAtEnd matches a word, or what stands behind a = at its end, that can be the
// timestamp or the reference of a line.
var nameAtEnd = regexp.MustCompile(`(?:^|=)([\w.-]+)$`)

func (r *shellReader) read(script string) {
	r.script(script, false)
	own, lost := len(r.calls), r.lost || r.differs
	if r.runsTexts || lost {
		for deep, read := 0, 0; deep < deepestText; deep++ {
			texts := r.texts[read:]
			read = len(r.texts)
			for _, text := range texts {
				r.script(strings.ReplaceAll(text, `\n`, "\n"), true) // it need not be a script, nor be read to its end
			}
		}
	}
	r.hideFunctions()
	r.onlyLeaves(own)
	if r.runsTexts || r.runsOthers || lost {
		r.calls = append(r.calls, r.shown...)
	}
	if lost {
		r.calls = append(r.calls, shownIn(script)...)
	}
	for i, c := range r.calls {
		r.calls[i].unseen = c.unseen || lost || (r.goesOn && leavesConversation(c))
	}
}

type shellReader struct {
	scriptPlace
	calls     []shellCall
	depth     int
	braces    int
	functions []shellFunction

	texts []string    // the here-documents that no shell was given, and the words of calls
	shown []shellCall // the leaves that they and the calls show
	// runsTexts is a script that runs a file, or has a shell run something else that it
	// does not show. runsOthers is one that runs a program of which nothing is known.
	runsTexts, runsOthers bool
	goesOn                bool // it goes on without commands that && or || joins
	lost                  bool // the reader may have lost its place
	// zsh is a reader that takes a script as zsh does where bash does not. differs says
	// that the script has such a place.
	zsh, differs bool
	// guessing is a reader of words that can be a command, and need not be one. guessed
	// is how many it read so.
	guessing bool
	guessed  int
}

// scriptPlace is where a reader is in one script.
type scriptPlace struct {
	src         string
	at          int
	first, line int // its first call, and the first one of the present line
	heredocs    []heredoc
	waiting     []shellFunction // those that ended in a line before the texts that it announced
	hidden      bool            // an exec sent all output from here on elsewhere
}

// shellFunction is a function and its body, or a part of it: the calls from from up to
// to, or to the end as long as to is negative.
type shellFunction struct {
	name             string
	from, to, braces int
}

type heredoc struct {
	end     string
	tabs    bool
	expands bool
	text    *string // that of a here-string, which stands in the line
}

// deepestShell is how far one script in another is followed, and deepestText one text
// in another. mostGuessed is how many words are read again as commands that they can be.
const deepestShell, deepestText, mostGuessed = 50, 3, 10_000

var (
	// shellRuns are the words of the shell before a command, and shellRunners the
	// programs that run the command after them, with flags and values of their own.
	shellRuns    = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{", "}", "fi", "done", "esac"}
	shellRunners = []string{"exec", "command", "time", "timeout", "env", "nohup", "nice"}
	shells       = []string{"sh", "bash", "zsh", "dash"}
	// runNothing are commands that take a text for no more than that.
	runNothing = []string{
		"echo", "printf", "cat", "tee", "grep", "rg", "head", "tail", "wc", "sort", "uniq", "cut", "tr", "jq", "ls", "cd", "pwd", "mkdir", "rm", "cp", "mv", "touch",
		"chmod", "date", "sleep", "test", "[", "[[", "true", "false", ":", "for", "case", "export", "local", "set", "unset", "read", "return", "exit", "break", "continue", "gc",
	}
	// toOutput matches what stands behind a > that goes to another stream of the
	// script's own output, as in 2>&1, which hides nothing.
	toOutput = regexp.MustCompile("^&[12](?:[\\s;&|<>()]|$)")
	// number matches what is a value and never a command, so also each limit of timeout.
	number = regexp.MustCompile(`(?i)^(?:\+?\.?\d|inf(?:inity)?$)`)

	inBackticks = regexp.MustCompile("^(?s:[^`\\\\]|\\\\.)*")
	escaped     = regexp.MustCompile("\\\\([$`\\\\])")
)

// gcShown matches a call of gc in a text by its look alone, with no regard to quotes.
const gcShown = `(?m)(?:^|[;&|(])\s*(?:\w+=\S*\s+)*(?:(?:exec|timeout\s+\S+)\s+)*(?:\S*/)?gc\s+`

var (
	leaveShown = regexp.MustCompile(gcShown + `(?:handoff|session\s+restart|runtime\s+(?:request-restart|drain-ack))\b`)
	claimShown = regexp.MustCompile(gcShown + `(?:hook\b(?:\\\n|[^\n;&|])*--drain-ack|\S+\s+claim)\b`)
)

// shownIn gives a call for the leave and one for the claim that a text shows. What
// became of their output is not known.
func shownIn(text string) (calls []shellCall) {
	if !strings.Contains(text, "gc") {
		return nil
	}
	if leaveShown.MatchString(text) {
		calls = append(calls, shellCall{words: []string{"gc", "handoff"}, unseen: true})
	}
	if claimShown.MatchString(text) {
		calls = append(calls, shellCall{words: []string{"gc", "hook", "--drain-ack"}, unseen: true})
	}
	return calls
}

// script takes over the commands of a script that a shell is given. It reports
// whether an exec in it sent the output of what follows elsewhere.
func (r *shellReader) script(src string, unseen bool) bool {
	if r.depth >= deepestShell {
		r.lost = true
		return false
	}
	outer, from := r.scriptPlace, len(r.calls)
	r.scriptPlace = scriptPlace{src: src, first: from, line: from}
	r.depth++
	r.list(false)
	r.skipHeredocs()
	r.depth--
	hidden := r.hidden
	r.scriptPlace = outer
	if unseen {
		r.hide(from)
	}
	return hidden
}

// onlyLeaves keeps of the calls from one on those that leave or claim.
func (r *shellReader) onlyLeaves(from int) {
	r.calls = append(r.calls[:from], slices.DeleteFunc(r.calls[from:], func(c shellCall) bool { return !leavesConversation(c) && !claimsOrLeaves(c) })...)
}

// hide marks the calls from one on as unseen.
func (r *shellReader) hide(from int) {
	for i := range r.calls[from:] {
		r.calls[from+i].unseen = true
	}
}

// list reads commands up to the end of the script, or up to the bracket that ends
// them.
func (r *shellReader) list(nested bool) {
	var (
		call       shellCall
		from, to   = -1, 0 // where its words stand
		word       []byte
		open       bool // a word has begun
		redirect   bool // the next word is a file, not the command's
		hereString bool // or a text
		cases      int  // how many case are open: their patterns end with a bracket
		joined     bool // a && or || stands before the present command
	)
	endWord := func() {
		switch {
		case open && hereString:
			text := string(word)
			r.heredocs = append(r.heredocs, heredoc{text: &text})
		case open && !redirect:
			if commandCanStart(call.words) {
				switch string(word) {
				case "case":
					cases++
				case "esac":
					cases = max(0, cases-1)
				}
			}
			call.words = append(call.words, string(word))
		}
		redirect, hereString = redirect && !open, hereString && !open
		word, open = nil, false
	}
	endCall := func(hidden bool) {
		endWord()
		call.unseen = call.unseen || hidden
		r.add(call, r.src[max(0, from):to])
		call, redirect, hereString, from, to = shellCall{}, false, false, -1, 0
	}
	for r.at < len(r.src) {
		c, begin := r.src[r.at], r.at
		r.at++
		switch {
		case c == '\n':
			endWord()
			joined = joined && len(call.words) == 0
			endCall(false)
			r.skipHeredocs()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '\\' && r.next('\n'):
		case c == '#' && !open:
			comment, _, _ := strings.Cut(r.src[r.at:], "\n")
			r.at += len(comment)
		case c == '&' && r.next('>'):
			endWord()
			r.next('>')
			call.unseen, redirect = true, true
		case c == ';':
			endCall(false)
			joined = false
		case c == ')':
			endCall(false)
			if cases == 0 && nested {
				return
			}
			r.lost = r.lost || cases == 0
		case c == '&':
			and := r.next('&')
			endCall(!and) // behind one &, the script goes on without it, and without what && joins to it
			r.goesOn, joined = r.goesOn || (joined && !and), and
		case c == '|':
			or := r.next('|')
			r.next('&')
			endCall(!or)
			joined = joined || or
		case c == '(':
			inWord := open
			endWord()
			if rest := strings.TrimLeft(r.src[r.at:], " \t"); len(call.words) > 0 && strings.HasPrefix(rest, ")") {
				r.at = len(r.src) - len(rest) + 1
				r.function(call.words[len(call.words)-1])
				call, from, to = shellCall{}, -1, 0
				continue
			}
			subshell, heredocs := !inWord && commandCanStart(call.words), r.heredocs
			endCall(false)
			if subshell {
				r.nested()
			} else {
				r.substitution() // a list of words, or what zsh makes a file of
			}
			if begin > 0 && r.src[begin-1] == '(' {
				r.heredocs = heredocs // in a sum, << begins none
			}
		case (c == '<' || c == '>') && r.next('('):
			r.substitution()
			if from < 0 {
				from = begin
			}
			word, open, to = append(word, "<()"...), true, r.at
		case c == '<' || c == '>':
			stream := ""
			if strings.Trim(string(word), "0123456789") == "" {
				stream, word, open = string(word), nil, false
			}
			endWord()
			switch {
			case c == '<' && r.next('<'):
				call.given = true
				if r.next('<') {
					redirect, hereString = true, true
				} else {
					r.heredocs = append(r.heredocs, r.heredoc())
				}
			case c == '>' && r.toStream():
			default:
				call.unseen, redirect = call.unseen || c == '>' || stream == "1" || stream == "2", true
			}
		default:
			if from < 0 {
				from = begin
			}
			word = r.part(c, word)
			open, to = true, r.at
		}
	}
	endCall(false)
	r.lost = r.lost || nested
}

// commandCanStart reports whether the next word is a command behind these.
func commandCanStart(words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(shellRuns, w) })
}

// next takes the next character when it is c.
func (r *shellReader) next(c byte) bool {
	if r.at < len(r.src) && r.src[r.at] == c {
		r.at++
		return true
	}
	return false
}

// toStream reads on behind a > and reports whether it goes to another stream of the
// script's own output.
func (r *shellReader) toStream() bool {
	if toOutput.MatchString(r.src[r.at:]) {
		r.at += len("&1")
		return true
	}
	_ = r.next('>') || r.next('|') || r.next('&')
	return false
}

// part reads the part of a word that begins with c.
func (r *shellReader) part(c byte, word []byte) []byte {
	switch c {
	case '\\':
		if r.at < len(r.src) {
			word = append(word, r.src[r.at])
			r.at++
		}
	case '\'':
		text, _, closed := strings.Cut(r.src[r.at:], "'")
		r.at = min(r.at+len(text)+1, len(r.src))
		r.lost = r.lost || !closed
		word = append(word, text...)
	case '"':
		word = r.quoted('"', word)
	case '`':
		r.backticks()
		word = append(word, "$()"...)
	case '$':
		switch {
		case r.next('('):
			r.substitution()
			word = append(word, "$()"...)
		case r.next('\''):
			for !r.next('\'') {
				if r.at >= len(r.src) {
					r.lost = true
					break
				}
				r.next('\\')
				word = r.part('\\', word)
			}
		case r.next('{'):
			word = r.expansion(word, false)
		default:
			word = append(word, c)
		}
	default:
		word = append(word, c)
	}
	return word
}

// quoted reads on as in double quotes up to the character that ends it, or to the
// end of the text when that is 0.
func (r *shellReader) quoted(end byte, word []byte) []byte {
	for r.at < len(r.src) {
		c := r.src[r.at]
		r.at++
		switch {
		case c == end && end != 0:
			return word
		case c == '\\' && r.next('\n'):
		case c == '\\' && r.at < len(r.src) && strings.IndexByte("$`\"\\", r.src[r.at]) >= 0:
			word = r.part(c, word)
		case c == '$' && r.next('{'):
			word = r.expansion(word, true)
		case c == '$' && r.at < len(r.src) && r.src[r.at] == '\'':
			word = append(word, c)
		case c == '$' || c == '`':
			word = r.part(c, word)
		default:
			word = append(word, c)
		}
	}
	r.lost = r.lost || end != 0
	return word
}

// expansion reads on behind a ${ up to its end. Shells differ in what a brace is in
// it. When it stands in double quotes, a single quote and a $' begin a text for bash,
// whatever the operator before them, and for zsh they are characters like others.
func (r *shellReader) expansion(word []byte, quoted bool) []byte {
	word = append(word, "${"...)
	if r.depth >= deepestShell || (r.at < len(r.src) && strings.IndexByte(" \t\n|", r.src[r.at]) >= 0) {
		r.lost = true // the second is a list of commands
		return word
	}
	r.depth++
	defer func() { r.depth-- }()
	for r.at < len(r.src) {
		c, from := r.src[r.at], r.at
		r.at++
		switch {
		case c == '}':
			return append(word, c)
		case c == '{' && strings.HasPrefix(r.src[r.at:], "}}"):
			r.at++
			word = append(word, "{}"...) // either of the two can be the end
		case c == '{', (c == '<' || c == '>') && r.next('('):
			r.lost = true
			word = append(word, r.src[from:r.at]...)
		case c == '$' && r.next('{'):
			word = r.expansion(word, quoted)
		case quoted && r.zsh && (c == '\'' || strings.HasPrefix(r.src[from:], "$'")):
			word = append(word, c)
		default:
			word = r.part(c, word)
			if quoted && (c == '\'' || strings.HasPrefix(r.src[from:], "$'")) {
				r.differs = r.differs || strings.ContainsAny(r.src[from+1:r.at], "}\"`$(")
			}
		}
	}
	r.lost = true
	return word
}

// nested reads the commands in a pair of brackets.
func (r *shellReader) nested() {
	if r.depth >= deepestShell {
		r.lost = true
		return
	}
	hidden := r.hidden
	r.depth++
	r.list(true)
	r.depth--
	r.hidden = hidden
}

// substitution reads commands whose output becomes a word or goes to a command.
func (r *shellReader) substitution() {
	from := len(r.calls)
	r.nested()
	r.hide(from)
}

// backticks reads the commands up to the next backtick.
func (r *shellReader) backticks() {
	text := inBackticks.FindString(r.src[r.at:])
	r.at += len(text)
	r.lost = !r.next('`') || r.lost
	r.script(unescaped(text), true)
}

// unescaped is what a shell makes of a text in backticks, or in a here-document that
// it expands, before the commands in it are read.
func unescaped(text string) string { return escaped.ReplaceAllString(text, "$1") }

// heredoc reads what follows a <<.
func (r *shellReader) heredoc() heredoc {
	h, word := heredoc{tabs: r.next('-')}, []byte(nil)
	for r.next(' ') || r.next('\t') {
	}
	from := r.at
	for r.at < len(r.src) && strings.IndexByte(" \t\r\n;&|<>()", r.src[r.at]) < 0 {
		r.at++
		word = r.part(r.src[r.at-1], word)
	}
	h.end, h.expands = string(word), !strings.ContainsAny(r.src[from:r.at], `'"\`)
	return h
}

// skipHeredocs goes on behind the texts that a line announced. A shell in that line
// runs them, and a function that ended in it holds them too.
func (r *shellReader) skipHeredocs() {
	run, unseen, first := false, false, len(r.calls)
	for _, c := range r.calls[r.line:] {
		run, unseen = run || c.reads, unseen || (c.reads && c.unseen)
	}
	for _, h := range r.heredocs {
		text := ""
		if h.text != nil {
			text = *h.text
		} else {
			text = r.upTo(h)
		}
		from := len(r.calls)
		if h.expands {
			outer := r.scriptPlace
			r.scriptPlace = scriptPlace{src: text, first: from, line: from}
			r.quoted(0, nil)
			r.skipHeredocs() // what is announced in it
			r.scriptPlace, text = outer, unescaped(text)
		}
		if run {
			r.onlyLeaves(from) // the shell's reading has the others
			r.script(text, unseen)
			continue
		}
		r.texts, r.shown = append(r.texts, text), append(r.shown, shownIn(text)...)
	}
	for _, f := range r.waiting {
		f.from, f.to = first, len(r.calls)
		r.functions = append(r.functions, f)
	}
	r.heredocs, r.waiting, r.line = nil, nil, len(r.calls)
}

// upTo reads the text of a here-document and its last line.
func (r *shellReader) upTo(h heredoc) string {
	from := r.at
	for r.at < len(r.src) {
		to := r.at
		line, _, _ := strings.Cut(r.src[r.at:], "\n")
		r.at = min(r.at+len(line)+1, len(r.src))
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.end {
			return r.src[from:to]
		}
	}
	r.lost = true
	return r.src[from:]
}

// add takes a command that has ended. text is what stands in the script for it.
func (r *shellReader) add(call shellCall, text string) {
	w := call.words
words:
	for len(w) > 0 {
		switch name := path.Base(w[0]); {
		case slices.Contains(shellRunners, name):
			call.unseen = call.unseen || name == "timeout" // it can end before it says a word
			behind := w[1:]
			command, others, texts := behindRunner(behind)
			r.perhaps(behind, others, texts)
			w = command
		case isShellEnvAssignment(w[0]):
			_, value, _ := strings.Cut(w[0], "=")
			r.texts = append(r.texts, value)
			w = w[1:]
		case w[0] == "function" && len(w) > 1:
			r.function(w[1])
			w = w[2:]
		case w[0] == "coproc":
			r.lost = true
			w = w[1:]
		case slices.Contains(shellRuns, w[0]):
			r.brace(w[0])
			w = w[1:]
		default:
			break words
		}
	}
	if len(w) == 0 {
		r.shown = append(r.shown, shownIn(text)...)
		if slices.Contains(call.words, "exec") {
			r.hidden = r.hidden || call.unseen
		} else if call.unseen {
			r.hide(r.first) // what follows the end of a block holds for all in it, as in `fi >/dev/null`
		}
		return
	}
	call.words, call.unseen = w, call.unseen || r.hidden
	scripts, reads, file, other := givenToShell(w)
	call.reads = reads
	r.calls = append(r.calls, call)
	r.runsTexts = r.runsTexts || file || (reads && !call.given)
	r.runsOthers = r.runsOthers || (other && !slices.ContainsFunc(r.functions, func(f shellFunction) bool { return f.name == w[0] }))
	for _, script := range scripts {
		trap := w[0] == "trap" // it runs at the end, wherever the output goes then
		if r.script(script, call.unseen || trap) && w[0] == "eval" {
			r.hidden = true // it is no shell of its own
		}
	}
	if len(scripts) > 0 || leavesConversation(call) || claimsOrLeaves(call) {
		return
	}
	r.shown = append(r.shown, shownIn(text)...)
	if w[0] == "gc" {
		return // it runs none
	}
	r.texts = append(r.texts, strings.Join(w[1:], " "))
	for _, word := range w {
		if strings.ContainsAny(word, " \t\n") {
			r.texts = append(r.texts, word)
		}
	}
}

// brace counts the braces around blocks, to know where the body of a function ends.
func (r *shellReader) brace(word string) {
	switch word {
	case "{":
		r.braces++
	case "}":
		r.braces--
		for i, f := range r.functions {
			if f.to < 0 && f.braces == r.braces {
				r.functions[i].to = len(r.calls)
				if len(r.heredocs) > 0 {
					r.waiting = append(r.waiting, f)
				}
			}
		}
	}
}

// function notes that a function begins.
func (r *shellReader) function(name string) {
	r.lost = r.lost || slices.Contains(runNothing, name) // the name does not mean what it does elsewhere
	r.functions = append(r.functions, shellFunction{name: name, from: len(r.calls), to: -1, braces: r.braces})
}

// hideFunctions marks the calls in a function as unseen when one that names it is.
func (r *shellReader) hideFunctions() {
	for again := true; again; {
		again = false
		for i, f := range r.functions {
			if f.name == "" || !slices.ContainsFunc(r.calls, func(c shellCall) bool { return c.unseen && slices.Contains(c.words, f.name) }) {
				continue
			}
			if f.to < 0 || f.to > len(r.calls) {
				f.to = len(r.calls)
			}
			for j := f.from; j < f.to; j++ {
				r.calls[j].unseen = true
			}
			r.functions[i].name, again = "", true
		}
	}
}

// behindRunner gives the command in the words behind a program that runs one. Flags
// and values of that program can stand before it. Where a word can be such a value or
// the command, a call with which the session leaves is the command, or else another
// such program, or a shell; others are what else can be it, and texts what can be a
// script by itself.
func behindRunner(words []string) (command []string, others [][]string, texts []string) {
	value := false // the next word can be the value of a flag
	for i, word := range words {
		if c := (shellCall{words: words[i:]}); leavesConversation(c) || claimsOrLeaves(c) {
			return c.words, nil, nil
		}
		text := strings.ContainsAny(word, " \t\n")
		switch {
		case strings.HasPrefix(word, "-"):
			if _, said, given := strings.Cut(word, "="); text && given && strings.HasPrefix(word, "--") {
				texts = append(texts, said)
			} else if text {
				texts = append(texts, strings.TrimLeft(word, "-iv0S")) // env -S'...'
			}
			value = !strings.Contains(word, "=")
			continue
		case number.MatchString(word) || isShellEnvAssignment(word):
			if value && text {
				texts = append(texts, word)
			}
			value = false
			continue
		}
		if slices.Contains(shellRunners, path.Base(word)) {
			return words[i:], others, texts // what stands behind it is read from there on
		}
		others = append(others, words[i:])
		if !value && !strings.HasPrefix(word, "$") {
			break
		}
		value = false
	}
	if len(others) == 0 {
		return nil, nil, texts
	}
	pick := max(0, slices.IndexFunc(others, func(w []string) bool { return slices.Contains(shells, path.Base(w[0])) }))
	return others[pick], slices.Concat(others[:pick], others[pick+1:]), texts
}

// perhaps reads the words behind a program that runs one of them where nothing says
// which: others for what leaves in them as a command, and each text among them, and
// texts, as a script.
func (r *shellReader) perhaps(words []string, others [][]string, texts []string) {
	if r.guessing || len(others)+len(texts) == 0 {
		return // while it guesses, the words are among those that are read already
	}
	for _, other := range others {
		r.guessed += len(other)
	}
	if r.guessed > mostGuessed {
		r.lost = true
		return
	}
	from := len(r.calls)
	r.guessing = true
	for _, other := range others {
		r.add(shellCall{words: other, unseen: true}, "")
	}
	r.guessing = false
	for _, word := range words {
		if len(others) > 0 && strings.ContainsAny(word, " \t\n") {
			texts = append(texts, word)
		}
	}
	for _, text := range texts {
		r.script(text, true)
	}
	r.onlyLeaves(from)
}

// givenToShell tells what a call has a shell run: the words that can be a script, as
// in `bash -lc '...'`, what the shell reads, or a file. other is a program of which
// nothing is known.
func givenToShell(w []string) (scripts []string, reads, file, other bool) {
	name, args := path.Base(w[0]), w[1:]
	switch {
	case w[0] == "eval" || w[0] == "trap":
		if len(args) > 0 && args[0] == "--" {
			args = args[1:]
		}
		return []string{strings.Join(args, " ")}, false, false, false
	case w[0] == "." || w[0] == "source":
		args = args[:min(1, len(args))]
	case strings.HasPrefix(w[0], "$"):
		// a shell, gc or another program, and alone perhaps a whole command
	case !slices.Contains(shells, name):
		other = !slices.Contains(runNothing, name)
		return nil, other && strings.ContainsAny(w[0], " \n"), other && strings.Contains(w[0], "/"), other
	}
	// The shell's own flags end at a -- and at the first word that is neither one nor
	// the value of one. What stands behind them is for the script, whatever it looks like.
	flags, text, value, named := true, false, false, false
	for _, arg := range args {
		switch {
		case flags && (arg == "--" || arg == "-"):
			flags = false
		case flags && strings.HasPrefix(arg, "--"):
			value = arg == "--rcfile" || arg == "--init-file"
			file = file || value
		case flags && (strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "+")):
			text, reads, value = text || strings.Contains(arg, "c"), reads || strings.Contains(arg, "s"), strings.ContainsAny(arg, "oO")
		case text:
			if !strings.HasPrefix(arg, "-") {
				scripts, flags = append(scripts, arg), false
			}
		case value:
			value = false
		default:
			flags, named = false, true
		}
	}
	file = file || named
	if text {
		return scripts, reads, file, false
	}
	if strings.HasPrefix(w[0], "$") && named {
		return nil, false, true, true
	}
	return nil, reads || !named, file, false
}
