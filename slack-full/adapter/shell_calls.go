package main

import (
	"path"
	"slices"
	"strings"
)

// shellCall is one command of a shell script: its words, without their quotes and
// without what only runs it, as `if`, `exec` or `timeout 60`.
type shellCall struct {
	words []string
	// unseen is a call whose output the script may keep from its own.
	unseen bool
}

// shellCalls splits a script into its commands as a shell does. A character in
// quotes splits nothing. A comment is no command, and the text of a heredoc is none
// unless a shell is given it to run. Only the script is read, not what became of it:
// a command in a branch that was not taken is one of them.
func shellCalls(script string) []shellCall { return readShell(script, 0) }

func readShell(script string, depth int) []shellCall {
	r := shellReader{src: script, depth: depth}
	r.list(0)
	return r.calls
}

type shellReader struct {
	src   string
	at    int
	calls []shellCall
	depth int
}

// deepestShell is how far one script in another is followed.
const deepestShell = 50

var (
	// shellRuns are the words of the shell before a command, and shellRunners the
	// programs that run the command after them, with flags and numbers of their own.
	shellRuns    = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{", "}", "fi", "done", "esac"}
	shellRunners = []string{"exec", "command", "time", "timeout", "env", "nohup", "nice"}
	shells       = []string{"sh", "bash", "zsh", "dash"}
)

type heredoc struct {
	end  string
	tabs bool
}

// list reads commands up to the bracket or backtick that ends them.
func (r *shellReader) list(end byte) {
	var (
		call     shellCall
		word     []byte
		open     bool // a word has begun
		redirect bool // the next word is a file, not the command's
		texts    []heredoc
		line     = len(r.calls)
	)
	endWord := func() {
		if open && !redirect {
			call.words = append(call.words, string(word))
		}
		redirect = redirect && !open
		word, open = nil, false
	}
	endCall := func(piped bool) {
		endWord()
		call.unseen = call.unseen || piped
		r.add(call)
		call, redirect = shellCall{}, false
	}
	for r.at < len(r.src) {
		c := r.src[r.at]
		r.at++
		switch {
		case end != 0 && c == end:
			endCall(false)
			return
		case c == '\n':
			endCall(false)
			r.skipHeredocs(texts, slices.ContainsFunc(r.calls[line:], shellCall.readsScript))
			texts, line = nil, len(r.calls)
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
		case c == ';' || c == ')':
			endCall(false)
		case c == '&':
			endCall(!r.next('&')) // behind one &, the script goes on without it
		case c == '|':
			or := r.next('|')
			r.next('&')
			endCall(!or)
		case c == '(':
			endCall(false)
			r.nested(')')
		case (c == '<' || c == '>') && r.next('('):
			r.substitution(')')
			word, open = append(word, "<()"...), true
		case c == '<' || c == '>':
			if strings.Trim(string(word), "0123456789") == "" {
				word, open = nil, false // the number of a stream
			}
			endWord()
			switch {
			case c == '<' && r.next('<') && !r.next('<'):
				texts = append(texts, r.heredoc())
			case c == '>' && r.toStream():
			default:
				call.unseen, redirect = call.unseen || c == '>', true
			}
		default:
			word, open = r.part(c, word), true
		}
	}
	endCall(false)
}

// next takes the next character when it is c.
func (r *shellReader) next(c byte) bool {
	if r.at < len(r.src) && r.src[r.at] == c {
		r.at++
		return true
	}
	return false
}

// toStream reads on behind a > and reports whether it goes to another stream, as
// in 2>&1, which hides nothing.
func (r *shellReader) toStream() bool {
	if r.next('>') || r.next('|') || !r.next('&') {
		return false
	}
	return r.next('1') || r.next('2')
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
		text, _, _ := strings.Cut(r.src[r.at:], "'")
		r.at = min(r.at+len(text)+1, len(r.src))
		word = append(word, text...)
	case '"':
		for r.at < len(r.src) && !r.next('"') {
			c = r.src[r.at]
			r.at++
			switch {
			case c == '\\' && r.next('\n'):
			case c == '\\' && r.at < len(r.src) && strings.IndexByte("$`\"\\", r.src[r.at]) >= 0:
				word = r.part(c, word)
			case c == '$' && r.at < len(r.src) && r.src[r.at] == '\'':
				word = append(word, c)
			case c == '$' || c == '`':
				word = r.part(c, word)
			default:
				word = append(word, c)
			}
		}
	case '`':
		r.substitution('`')
		word = append(word, "$()"...)
	case '$':
		switch {
		case r.next('('):
			r.substitution(')')
			word = append(word, "$()"...)
		case r.next('\''):
			for r.at < len(r.src) && !r.next('\'') {
				r.next('\\')
				word = r.part('\\', word)
			}
		case r.next('{'):
			word = append(word, "${"...)
			for open := 1; open > 0 && r.at < len(r.src); r.at++ {
				switch c = r.src[r.at]; c {
				case '{':
					open++
				case '}':
					open--
				}
				word = append(word, c)
			}
		default:
			word = append(word, c)
		}
	default:
		word = append(word, c)
	}
	return word
}

// nested reads the commands in a pair of brackets or backticks.
func (r *shellReader) nested(end byte) {
	if r.depth < deepestShell {
		r.depth++
		r.list(end)
		r.depth--
	}
}

// substitution reads commands whose output becomes a word or goes to a command.
func (r *shellReader) substitution(end byte) {
	from := len(r.calls)
	r.nested(end)
	for i := range r.calls[from:] {
		r.calls[from+i].unseen = true
	}
}

// heredoc reads what follows a <<.
func (r *shellReader) heredoc() heredoc {
	h, word := heredoc{tabs: r.next('-')}, []byte(nil)
	for r.next(' ') || r.next('\t') {
	}
	for r.at < len(r.src) && strings.IndexByte(" \t\r\n;&|<>()", r.src[r.at]) < 0 {
		r.at++
		word = r.part(r.src[r.at-1], word)
	}
	h.end = string(word)
	return h
}

// skipHeredocs goes on behind the texts that a line announced. run is a line that
// gives them to a shell.
func (r *shellReader) skipHeredocs(texts []heredoc, run bool) {
	for _, h := range texts {
		from, to := r.at, r.at
		for ended := false; !ended && r.at < len(r.src); {
			line, _, _ := strings.Cut(r.src[r.at:], "\n")
			r.at = min(r.at+len(line)+1, len(r.src))
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if ended = line == h.end; !ended {
				to = r.at
			}
		}
		if run {
			r.script(r.src[from:to], false)
		}
	}
}

// script takes over the commands of a script that a shell is given.
func (r *shellReader) script(src string, unseen bool) {
	if r.depth >= deepestShell {
		return
	}
	for _, call := range readShell(src, r.depth+1) {
		call.unseen = call.unseen || unseen
		r.calls = append(r.calls, call)
	}
}

// add takes a command that has ended.
func (r *shellReader) add(call shellCall) {
	w := call.words
	for len(w) > 0 {
		if slices.Contains(shellRunners, path.Base(w[0])) {
			call.unseen = call.unseen || path.Base(w[0]) == "timeout" // it can end before it says a word
			for w = w[1:]; len(w) > 0 && w[0] != "" && strings.IndexByte("-0123456789", w[0][0]) >= 0; {
				w = w[1:]
			}
		} else if isShellEnvAssignment(w[0]) || slices.Contains(shellRuns, w[0]) {
			w = w[1:]
		} else {
			break
		}
	}
	if len(w) == 0 {
		// What follows the end of a block holds for all in it, as in `fi >/dev/null`.
		for i := range r.calls {
			r.calls[i].unseen = r.calls[i].unseen || call.unseen
		}
		return
	}
	call.words = w
	r.calls = append(r.calls, call)
	// The script in a shell's call, as in `bash -lc '...'`.
	flag := slices.IndexFunc(w, func(word string) bool {
		return strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") && strings.HasSuffix(word, "c")
	})
	if flag > 0 && flag+1 < len(w) && slices.Contains(shells, path.Base(w[0])) {
		r.script(w[flag+1], call.unseen)
	}
}

// readsScript reports whether a call is a shell that runs what it is given to read.
func (c shellCall) readsScript() bool {
	return slices.Contains(shells, path.Base(c.words[0])) &&
		!slices.ContainsFunc(c.words[1:], func(w string) bool { return !strings.HasPrefix(w, "-") })
}
