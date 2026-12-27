package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"zettel/testrun/internal/confine"
)

// addScriptGraph places a script suite's SCRIPT and every script of DIRS it
// reaches by name: a script names another by its file name, as `source
// "$here/lib-worktrees.sh"` or `"$BIN/../deploy/land-direct.sh"` do, so each file of
// DIRS a placed script names (namesOf) is placed too, and read in its turn.
// Each directory's listing is placed, so a glob over it still sees every name.
// A shell script among the suite's declared INPUTS is read the same way: the
// suite runs it, and what it sources is in DIRS too.
//
// A SCRIPT REACHED BY A NAME NO TEXT HOLDS (one built at run time, or a walk of
// a whole directory) is not placed, and its profile refuses the read. That is
// loud unless the script swallows it, so a suite that reads scripts so declares
// them in its roster entry's Inputs, and a rule over every script is a
// repository scan (src/daemon/reposcans/selection), never a harness's own walk
// (2026-11-13: fifteen harnesses that each declared the whole of bin/ re-ran on
// a change to one script none of them reads).
func addScriptGraph(d Deps, set *confine.InputSet, script string, inputs, dirs []string) error {
	byName := map[string][]string{}
	for _, dir := range dirs {
		rel, _, err := RepoPath(d, dir)
		if err != nil {
			return err
		}
		if err := set.AddDir(rel); err != nil {
			return err
		}
		root := filepath.Join(d.Repo, filepath.FromSlash(rel))
		err = filepath.WalkDir(root, func(abs string, e fs.DirEntry, err error) error {
			if err != nil {
				return placedErr("walk the script directory", rel, err)
			}
			fileRel, err := filepath.Rel(d.Repo, abs)
			if err != nil {
				return err
			}
			fileRel = filepath.ToSlash(fileRel)
			if d.Ignored.Has(fileRel) {
				if e.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if e.IsDir() {
				if fileRel == rel {
					return nil
				}
				// A MODULE OF ITS OWN IS A PROGRAM'S SOURCES, NOT SCRIPTS
				// (tools/test/runner and service stand beside the test
				// scripts): a script names no file of one.
				module, err := isGoModule(abs)
				if err != nil {
					return placedErr("walk the script directory", fileRel, err)
				}
				if module {
					return filepath.SkipDir
				}
				return set.AddDir(fileRel)
			}
			// A SCRIPT IS A REGULAR FILE, or a link to one: a link to a
			// directory (a skill linked into .claude/skills/) names no script.
			if !e.Type().IsRegular() {
				info, err := os.Stat(abs)
				if err != nil {
					return fmt.Errorf("reuse: stat %s: %w", fileRel, err)
				}
				if !info.Mode().IsRegular() {
					return nil
				}
			}
			// A document is no script: one named in a script's text is read only
			// by a suite that declares it.
			if !confine.IsDocument(fileRel) {
				byName[e.Name()] = append(byName[e.Name()], fileRel)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	start, _, err := RepoPath(d, script)
	if err != nil {
		return err
	}
	declared, err := shellScripts(d, inputs)
	if err != nil {
		return err
	}
	queue := append([]string{start}, declared...)
	placed := map[string]bool{}
	for _, rel := range queue {
		placed[rel] = true
	}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		text, err := os.ReadFile(filepath.Join(d.Repo, filepath.FromSlash(next)))
		if err != nil {
			return placedErr("read the script", next, err)
		}
		for _, name := range namesOf(next, string(text)) {
			for _, rel := range byName[name] {
				if placed[rel] {
					continue
				}
				placed[rel] = true
				if err := set.AddFile(rel); err != nil {
					return err
				}
				queue = append(queue, rel)
			}
		}
	}
	return nil
}

// isGoModule reports whether DIR holds a go.mod.
func isGoModule(dir string) (bool, error) {
	switch _, err := os.Stat(filepath.Join(dir, "go.mod")); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// shellScripts are the shell scripts among the declared inputs PATHS, each a
// file or a subtree ("/" at its end), relative to the checkout. The suite's own
// declaration places them.
func shellScripts(d Deps, paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		rel, _, err := RepoPath(d, p)
		if err != nil {
			return nil, err
		}
		root := filepath.Join(d.Repo, filepath.FromSlash(rel))
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			// The suite's key names the input the checkout lacks
			// (MissingInputError), and fails the suite alone. Refused here, it
			// would stop the run: the placement check derives every suite.
			continue
		}
		err = filepath.WalkDir(root, func(abs string, e fs.DirEntry, err error) error {
			if err != nil {
				return placedErr("list", rel, err)
			}
			fileRel, err := filepath.Rel(d.Repo, abs)
			if err != nil {
				return err
			}
			fileRel = filepath.ToSlash(fileRel)
			switch {
			case d.Ignored.Has(fileRel) && e.IsDir():
				return filepath.SkipDir
			case d.Ignored.Has(fileRel) || !e.Type().IsRegular():
				return nil
			case path.Ext(fileRel) == ".sh":
				out = append(out, fileRel)
				return nil
			case path.Ext(fileRel) != "":
				return nil
			}
			head, err := firstLine(abs)
			if err != nil {
				return placedErr("input", fileRel, err)
			}
			if shellShebang.MatchString(head) {
				out = append(out, fileRel)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// shellShebang is the first line of a shell script with no extension.
var shellShebang = regexp.MustCompile(`^#!.*\b(ba|z)?sh\b`)

// firstLine is the start of the file at abs, up to its first newline.
func firstLine(abs string) (string, error) {
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return line, nil
}

// commentPrefix is what opens a whole-line comment in a file of each extension
// a script directory holds; a file with no extension is a shell or Python
// script. One of any other extension has no comments.
var commentPrefix = map[string]string{
	"": "#", ".sh": "#", ".bash": "#", ".py": "#",
	".go": "//", ".js": "//", ".mjs": "//", ".cjs": "//", ".ts": "//", ".mts": "//", ".swift": "//",
	".el": ";",
}

// stderrMessage is an echo or printf of one double-quoted string, with no
// command substitution in it, to the error stream: what a person reads, and
// nothing any script runs or opens.
var stderrMessage = regexp.MustCompile("(?:echo|printf) \"(?:[^\"\\\\$`]|\\\\.|\\$[^(\"])*\" >&2")

// scriptWord is a run of the characters a script's file name is made of, with
// what precedes it when that is a slash, a quote or a space between the two:
// "$BIN/zettel", "$BIN/"zettel, and Python's BIN / "zettel".
var scriptWord = regexp.MustCompile(`(/\s*["']?)?([\w.-]+)`)

// namesOf is every file name the script at path, whose text is src, may reach
// another script by, sorted: each whole word of it that is one.
//
// WHAT NAMES NOTHING IS LEFT OUT: a whole-line comment, a message to the error
// stream, a part of a longer name (lib-stat.sh in test-lib-stat.sh), and a plain
// word that is not the last of a path: "zettel" is a script, and a word most
// scripts say. A name with a dot, a hyphen or an underscore in it is no plain
// word (a hook's, handed to a function that adds its directory). Until
// 2026-12-24 any mention counted, so the word "zettel" alone placed bin/zettel
// and, through it, most of bin/ in every harness: 48 harnesses held 2,866
// scripts between them, and hold 678 so.
func namesOf(path, src string) []string {
	if prefix, ok := commentPrefix[filepath.Ext(path)]; ok {
		lines := strings.Split(src, "\n")
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), prefix) {
				lines[i] = ""
			}
		}
		src = strings.Join(lines, "\n")
	}
	src = stderrMessage.ReplaceAllString(src, "")
	// An escaped line break or tab ends a word: "a.sh\nb.sh" names two.
	src = strings.NewReplacer(`\n`, " ", `\t`, " ").Replace(src)
	names := map[string]bool{}
	for _, m := range scriptWord.FindAllStringSubmatch(src, -1) {
		if afterSlash, word := m[1] != "", m[2]; afterSlash || strings.ContainsAny(word, ".-_") {
			names[word] = true
		}
	}
	return sortedKeys(names)
}
