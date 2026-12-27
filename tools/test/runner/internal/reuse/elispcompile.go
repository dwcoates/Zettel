package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
)

// ELISP COMPILE. Each source is compiled in its own Emacs, and reads what its
// compile loads: sources of src/emacs/lisp/ (elispCompileReads). Until
// 2026-12-24 the suite was one unit over src/emacs/lisp/ and emacs/ whole, so a change to
// any test file compiled all 96 sources, 0.2 CPU-seconds each, nearly all of it
// Emacs starting.

// elispLibraryDir is the source directory the compile searches for what a source
// requires, after Emacs's own libraries (tools/lint/byte-compile.sh).
const elispLibraryDir = "src/emacs/lisp"

// dirLocals are the files whose settings Emacs applies to every file at or
// below their directory.
var dirLocals = []string{".dir-locals.el", ".dir-locals-2.el"}

// requirePattern finds a `(require 'NAME`, at any depth: one inside a function
// is not loaded by a compile, and naming it too only keys more.
var requirePattern = regexp.MustCompile(`\(require\s+'([^\s()'"` + "`" + `;]+)`)

// unreadableRequire finds a top-level require of anything but a quoted name,
// which a compile loads and no scan can name.
var unreadableRequire = regexp.MustCompile(`(?m)^\(require\s+[^'\s].*$`)

// loadPattern finds the load of a sibling by its file name, loader.el's way.
var loadPattern = regexp.MustCompile(`\(load\s+\(expand-file-name\s+"([^"/]+\.el)"`)

// loadListPattern finds a quoted list of siblings' file names, and
// siblingPattern each name in one: the files loader.el loads in a loop, whose
// load names no file.
var (
	loadListPattern = regexp.MustCompile(`'\((?:\s*"[^"/]+\.el")+\s*\)`)
	siblingPattern  = regexp.MustCompile(`"([^"/]+\.el)"`)
)

// elispCompileReads is every file of the checkout the compile of file
// (repository-relative) reads, sorted: itself, each source of src/emacs/lisp/ it
// requires or loads, itself or through one that does, and the directory
// settings that apply to it.
//
// WHAT THE SCAN MISSES THE COMPILE CANNOT READ: each source runs in a sandbox
// of its own inputs alone (roster.Suite.Batching), so its verdict never rests on
// a file its key does not name. A load of one fails, or, where the source allows
// the load to fail, finds nothing, whatever else the run compiles.
//
// WHAT IS NOT THERE IS NOT KEYED ON, AND NEED NOT BE: a require of a library of
// Emacs's own finds none in src/emacs/lisp/, and once src/emacs/lisp/ holds a file of that name
// the scan names it, which is a new key. The compile searches src/emacs/lisp/ last, so
// such a file never takes a library's place in a compile that this scan did not
// see.
func elispCompileReads(repo, file string) ([]string, error) {
	out, seen := []string{file}, map[string]bool{file: true}
	add := func(p string) error {
		if seen[p] {
			return nil
		}
		switch info, err := os.Stat(filepath.Join(repo, filepath.FromSlash(p))); {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("reuse: %s's compile: %w", file, err)
		case !info.Mode().IsRegular():
			return nil
		}
		seen[p] = true
		out = append(out, p)
		return nil
	}
	for i := 0; i < len(out); i++ {
		src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(out[i])))
		if err != nil {
			return nil, fmt.Errorf("reuse: read %s, which %s's compile reads: %w", out[i], file, err)
		}
		if m := unreadableRequire.Find(src); m != nil {
			return nil, fmt.Errorf("reuse: %s requires what no scan can name (%s): spell it (require 'NAME)", out[i], m)
		}
		for _, m := range requirePattern.FindAllSubmatch(src, -1) {
			if err := add(path.Join(elispLibraryDir, string(m[1])+".el")); err != nil {
				return nil, err
			}
		}
		siblings := loadPattern.FindAllSubmatch(src, -1)
		for _, list := range loadListPattern.FindAll(src, -1) {
			siblings = append(siblings, siblingPattern.FindAllSubmatch(list, -1)...)
		}
		for _, m := range siblings {
			if err := add(path.Join(path.Dir(out[i]), string(m[1]))); err != nil {
				return nil, err
			}
		}
	}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		for _, name := range dirLocals {
			if err := add(path.Join(dir, name)); err != nil {
				return nil, err
			}
		}
		if dir == "." {
			break
		}
	}
	sort.Strings(out)
	return out, nil
}
