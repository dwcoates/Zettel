package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"zettel/testrun/roster"
)

// SHELL SCRIPTS. Each script is checked by a shellcheck of its own, which reads
// the script and follows what it sources (shellReads).

// shellLibraryDir is where shellcheck looks for a sourced file after the
// checked script's own directory (tools/lint/shellcheck.sh's -P).
const shellLibraryDir = "tools/lib"

var (
	// sourceDirective is the path a comment tells shellcheck to follow in place
	// of the one the next command sources. It may end a line of code (`{`,
	// `then`).
	sourceDirective = regexp.MustCompile(`#\s*shellcheck\s(?:.*\s)?source=(\S+)`)
	// sourceCommand is a source command up to the word it sources.
	sourceCommand = regexp.MustCompile("(?:^|[\\s;&|({!`])(?:source|\\.)[ \\t]+")
)

// shellReads is every file of the checkout shellcheck reads as it checks FILE
// (repository-relative), sorted: itself, and each file it sources, itself or
// through one that does.
//
// WHAT THE SCAN MISSES FAILS THE SCRIPT: each runs in a sandbox of its own
// inputs alone, so shellcheck cannot follow a source its key does not name, and
// tools/lint/shellcheck.sh fails a script with a source that was not followed.
//
// A FILE NOT THERE NEED NOT BE KEYED ON: one that appears where shellcheck looks
// sooner is what the scan then names, which is a new key.
func shellReads(repo, file string) ([]string, error) {
	out, seen := []string{file}, map[string]bool{file: true}
	for i := 0; i < len(out); i++ {
		src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(out[i])))
		if err != nil {
			return nil, fmt.Errorf("reuse: read %s, which %s's check reads: %w", out[i], file, err)
		}
		for _, name := range sourcedNames(string(src)) {
			found, err := findSourced(repo, path.Dir(file), name)
			if err != nil {
				return nil, fmt.Errorf("reuse: %s's check: %w", file, err)
			}
			if found != "" && !seen[found] {
				seen[found] = true
				out = append(out, found)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// findSourced is the file shellcheck follows NAME to as it checks a script of
// DIR, repository-relative: the one in DIR, or else the one in shellLibraryDir.
// It is "" when there is none in the checkout, or it is no script the gate
// checks (*.sh under roster.ShellcheckRoots): only that check tells what the file
// hides from the script's own, so the sandbox refuses it and the script fails.
func findSourced(repo, dir, name string) (string, error) {
	if path.IsAbs(name) {
		return "", nil
	}
	for _, from := range []string{dir, shellLibraryDir} {
		p := path.Join(from, name)
		if p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		switch info, err := os.Stat(filepath.Join(repo, filepath.FromSlash(p))); {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		case err != nil:
			return "", err
		case !info.Mode().IsRegular():
		case path.Ext(p) == ".sh" && slices.ContainsFunc(roster.ShellcheckRoots, func(root string) bool { return strings.HasPrefix(p, root) }):
			return p, nil
		default:
			return "", nil
		}
	}
	return "", nil
}

// sourcedNames is every path the script SRC has shellcheck follow, as spelled:
// what each directive names, and what each source command names that no
// directive just above it overrides.
func sourcedNames(src string) []string {
	var out []string
	directed := false
	for line := range strings.SplitSeq(src, "\n") {
		m := sourceDirective.FindStringSubmatchIndex(line)
		if m != nil {
			out = append(out, strings.Trim(line[m[2]:m[3]], `"'`))
			line = line[:m[0]]
		}
		if text := strings.TrimSpace(line); text == "" || strings.HasPrefix(text, "#") {
			directed = directed || m != nil
			continue
		}
		if !directed {
			for _, at := range sourceCommand.FindAllStringIndex(line, -1) {
				if name := sourcedPath(line[at[1]:]); name != "" {
					out = append(out, name)
				}
			}
		}
		directed = m != nil
	}
	return out
}

// anExpansion stands for each expansion in a path sourcedPath reads.
const anExpansion = "\x00"

// sourcedPath is the path shellcheck follows for the word TEXT begins with, the
// word a source command names: its text, or, where it opens with an expansion,
// what follows that in the directory it is looked for in. It is "" for a word
// that says no path, which shellcheck warns of itself (SC1090).
func sourcedPath(text string) string {
	var word strings.Builder
	quoted := false
read:
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '"':
			quoted = !quoted
			i++
		case c == '$' || c == '`':
			word.WriteString(anExpansion)
			i += expansionLen(text[i:])
		case c == '\'' && !quoted:
			literal, _, _ := strings.Cut(text[i+1:], "'")
			word.WriteString(literal)
			i += len(literal) + 2
		case !quoted && strings.IndexByte(" \t;&|()<>", c) >= 0:
			break read
		default:
			word.WriteByte(c)
			i++
		}
	}
	name := word.String()
	if rest, ok := strings.CutPrefix(name, anExpansion+"/"); ok {
		name = "./" + rest
	}
	if strings.Contains(name, anExpansion) {
		return ""
	}
	return name
}

// plainVariable is an expansion that brackets nothing.
var plainVariable = regexp.MustCompile(`^\$(?:\w+|[@*#?$!-])`)

// expansionLen is how long the expansion TEXT opens with is: $NAME, or
// everything up to where the bracket or backquote it opens is closed.
func expansionLen(text string) int {
	if m := plainVariable.FindString(text); m != "" {
		return len(m)
	}
	var closers []byte
	for i := 0; i < len(text); i++ {
		c, closer := text[i], byte(0)
		if len(closers) > 0 {
			closer = closers[len(closers)-1]
		}
		switch {
		case c == '\\' && closer != '\'':
			i++
		case c == closer:
			closers = closers[:len(closers)-1]
			if len(closers) == 0 {
				return i + 1
			}
		case closer == '\'':
		case strings.HasPrefix(text[i:], "$("):
			closers = append(closers, ')')
			i++
		case strings.HasPrefix(text[i:], "${"):
			closers = append(closers, '}')
			i++
		case c == '"' || c == '`' || c == '\'' && closer != '"':
			closers = append(closers, c)
		case c == '(' && closer != '"':
			closers = append(closers, ')')
		}
	}
	return len(text)
}
