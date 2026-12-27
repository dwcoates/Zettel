package reuse

import (
	"bytes"
	"regexp"
	"strings"
)

// A moduleCall is one call that loads what its first argument names: a dynamic
// import, a require, a vi.mock and its kin, an import.meta.glob.
type moduleCall struct {
	// at is where its name begins in the source, and text the whole call, each
	// run of white space in it one space.
	at   int
	text string
	// glob says that it is an import.meta.glob, whose names are patterns.
	glob bool
	// names are the modules its first argument names, and quoted says that the
	// argument is those alone, spelled out. A call that is not quoted loads what
	// no scan can tell.
	names  []string
	quoted bool
}

// A script's own names for the function that loads modules, beside `require`.
var (
	createRequireCall = regexp.MustCompile(`\bcreateRequire\s*\(`)
	requireName       = regexp.MustCompile(`(\w+)(?:\s*:[^=\n]+)?\s*=\s*(?:\w+\.)*createRequire\s*\(`)
)

// moduleCallName finds the name of each function that loads a module.
var moduleCallName = regexp.MustCompile(`\bimport\.meta\.glob(?:Eager)?\b|\b(?:vi|vitest)\.(?:mock|doMock|importActual|importMock)\b|\b(?:import|require)\b`)

// trivia is what a script may hold between two of its words.
var trivia = regexp.MustCompile(`^(?:\s|//[^\n]*(?:\n|$)|/\*(?s:.*?)\*/)+`)

// quotedString is a string literal with nothing escaped in it, and importCall a
// dynamic import in an argument's place, which is a call of its own.
var (
	quotedString = regexp.MustCompile(`^(?:"([^"\\\n]+)"|'([^'\\\n]+)')`)
	importCall   = regexp.MustCompile(`^import\s*\(`)
)

// globBaseOption is the option that has vite read a glob from another directory
// than its file's.
var globBaseOption = regexp.MustCompile(`\bbase["']?\s*:`)

// proseBefore finds, in what a line holds before a call, that the call is prose: a
// line comment, or a line of a block comment. lineStrings are the strings a line
// holds, in which neither is one.
var (
	proseBefore = regexp.MustCompile(`(?:^|\s)//|^\s*/?\*`)
	lineStrings = regexp.MustCompile("\"[^\"\n]*\"|'[^'\n]*'|`[^`\n]*`")
)

// isProse says that a comment holds what stands at AT.
func isProse(src []byte, at int) bool {
	line := src[bytes.LastIndexByte(src[:at], '\n')+1 : at]
	if end := bytes.LastIndex(line, []byte("*/")); end >= 0 {
		line = line[end+len("*/"):]
	}
	return proseBefore.Match(lineStrings.ReplaceAll(line, nil))
}

// moduleCalls is every call in src that loads a module, but for those that a
// comment spells and no scan could follow.
func moduleCalls(src []byte) []moduleCall {
	var out []moduleCall
	add := func(at, paren int, glob bool) {
		c := moduleCall{at: at, glob: glob, text: strings.Join(strings.Fields(string(src[at:closing(src, paren)])), " ")}
		c.names, c.quoted = firstArgument(src[paren+1:], glob)
		if glob && globBaseOption.MatchString(c.text) {
			c.quoted = false
		}
		if !c.quoted && isProse(src, at) {
			return
		}
		out = append(out, c)
	}
	called := func(name *regexp.Regexp) {
		for _, m := range name.FindAllIndex(src, -1) {
			if paren := callParen(src, m[1]); paren >= 0 {
				add(m[0], paren, bytes.HasPrefix(src[m[0]:], []byte("import.meta.glob")))
			}
		}
	}
	called(moduleCallName)
	made := createRequireCall.FindAllIndex(src, -1)
	for _, m := range made {
		// createRequire(from)(path), the function called where it is made.
		if paren := callParen(src, closing(src, m[1]-1)); paren >= 0 {
			add(m[0], paren, false)
		}
	}
	if len(made) > 0 {
		for _, m := range requireName.FindAllSubmatch(src, -1) {
			if name := string(m[1]); name != "require" {
				called(regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`))
			}
		}
	}
	return out
}

// callParen is where the argument list of a call whose name ends at END opens,
// behind any type arguments, or -1 for no call.
func callParen(src []byte, end int) int {
	at := end + len(trivia.Find(src[end:]))
	if at < len(src) && src[at] == '<' {
		depth := 0
		for ; at < len(src); at++ {
			if src[at] == '<' {
				depth++
			} else if src[at] == '>' && src[at-1] != '=' {
				if depth--; depth == 0 {
					at++
					break
				}
			}
		}
		at += len(trivia.Find(src[at:]))
	}
	if at < len(src) && src[at] == '(' {
		return at
	}
	return -1
}

// closing is just past the parenthesis that closes the one at OPEN, or the end
// of its line where none does.
func closing(src []byte, open int) int {
	depth := 0
	for at := open; at < len(src); at++ {
		switch src[at] {
		case '"', '\'', '`':
			for quote := src[at]; at+1 < len(src) && src[at+1] != quote; at++ {
				if src[at+1] == '\\' {
					at++
				}
			}
			at++
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return at + 1
			}
		}
	}
	if end := bytes.IndexByte(src[open:], '\n'); end >= 0 {
		return open + end
	}
	return len(src)
}

// firstArgument reads the first of the arguments ARGS opens with: the modules it
// names, and whether it is those alone. A GLOB takes a list of names too.
func firstArgument(args []byte, glob bool) (names []string, quoted bool) {
	next := func(n int) {
		args = args[n:]
		args = args[len(trivia.Find(args)):]
	}
	name := func() bool {
		m := quotedString.FindSubmatch(args)
		if m == nil {
			return false
		}
		names = append(names, string(m[1])+string(m[2]))
		next(len(m[0]))
		return true
	}
	next(0)
	switch {
	case importCall.Match(args):
		return nil, true
	case glob && bytes.HasPrefix(args, []byte("[")):
		next(1)
		for name() && bytes.HasPrefix(args, []byte(",")) {
			next(1)
		}
		if !bytes.HasPrefix(args, []byte("]")) {
			return names, false
		}
		next(1)
	default:
		if !name() {
			return nil, false
		}
	}
	if len(args) == 0 || args[0] != ',' && args[0] != ')' {
		return nil, false
	}
	return names, true
}
