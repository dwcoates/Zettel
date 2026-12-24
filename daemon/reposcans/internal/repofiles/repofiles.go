// Package repofiles is how every scan of this module enumerates the
// checkout: the tracked and unignored files alone. What git ignores (session
// state, build output) is no part of the suite's reuse key, so a scan that
// read it could pass on bytes its key never held; the unit's profile refuses
// those reads, and these walks leave them out. The runner names what git
// ignores (testenv.IgnoredFile), since a test never runs git.
//
// THE CHECKOUT IS READ ONCE A PROCESS. The scans of one package walk the same
// trees and read the same files over and over (daemonrules alone holds about a
// hundred scans of the whole daemon), so a listing and a file's bytes are kept
// the first time a scan asks for them (once.go). That is sound because the
// runner keys each unit again after it ran and records no pass of one whose
// inputs changed meanwhile, and no scan writes to the checkout. A tree outside the
// checkout (a test's own temp directory) is read afresh every time.
package repofiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"zettel/testrun/testenv"
)

var runList = sync.OnceValues(func() (testenv.IgnoredList, error) { return testenv.ReadIgnored(os.Getenv) })

// WalkDir is filepath.WalkDir without what git ignores: fn is never called
// for an ignored entry beneath root, and an ignored directory is never read.
func WalkDir(root string, fn fs.WalkDirFunc) error {
	list, err := runList()
	if err != nil {
		return err
	}
	return walkDir(list, root, fn)
}

// Glob is filepath.Glob without what git ignores, over one directory. Unlike
// filepath.Glob, a directory it may not read is an error, never a pattern
// matching nothing: a unit's profile refuses every directory its suite does
// not declare. A wildcard among the directories is refused, since
// filepath.Glob would drop the ones it may not read without a word.
func Glob(pattern string) ([]string, error) {
	list, err := runList()
	if err != nil {
		return nil, err
	}
	return glob(list, pattern)
}

// ReadDir is os.ReadDir without what git ignores.
func ReadDir(dir string) ([]os.DirEntry, error) {
	list, err := runList()
	if err != nil {
		return nil, err
	}
	return readDir(list, dir)
}

// ReadFile is os.ReadFile, reading a file of the checkout once a process. The
// bytes are shared by every scan that asks for them, so none writes to them.
func ReadFile(path string) ([]byte, error) {
	list, err := runList()
	if err != nil {
		return nil, err
	}
	return kept.readFile(list, path)
}

// InCheckout reports whether the absolute path abs lies in the checkout, which
// does not change while a unit runs, so what is made from its bytes may be
// kept.
func InCheckout(abs string) (bool, error) {
	list, err := runList()
	if err != nil {
		return false, err
	}
	_, inside := insideCheckout(list, abs)
	return inside, nil
}

func walkDir(list testenv.IgnoredList, root string, fn fs.WalkDirFunc) error {
	realRoot, err := resolve(root)
	if err != nil {
		return err
	}
	return walk(root, func(dir string) ([]os.DirEntry, error) { return kept.listDir(list, dir) }, func(path string, d fs.DirEntry, err error) error {
		if path != root && d != nil {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return fmt.Errorf("repofiles: place %s under %s: %w", path, root, relErr)
			}
			if ignored(list, filepath.Join(realRoot, rel)) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		return fn(path, d, err)
	})
}

func glob(list testenv.IgnoredList, pattern string) ([]string, error) {
	dir := filepath.Dir(pattern)
	if strings.ContainsAny(dir, `*?[\\`) {
		return nil, fmt.Errorf("repofiles: glob %s: a wildcard among the directories; walk them with WalkDir", pattern)
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("repofiles: glob %s: %w", pattern, err)
	}
	if _, err := kept.listDir(list, dir); errors.Is(err, fs.ErrPermission) {
		return nil, fmt.Errorf("repofiles: glob %s: %w", pattern, err)
	}
	var out []string
	resolved := map[string]string{}
	for _, m := range matches {
		dir, ok := resolved[filepath.Dir(m)]
		if !ok {
			if dir, err = resolve(filepath.Dir(m)); err != nil {
				return nil, err
			}
			resolved[filepath.Dir(m)] = dir
		}
		if !ignored(list, filepath.Join(dir, filepath.Base(m))) {
			out = append(out, m)
		}
	}
	return out, nil
}

func readDir(list testenv.IgnoredList, dir string) ([]os.DirEntry, error) {
	entries, err := kept.listDir(list, dir)
	if err != nil {
		return nil, fmt.Errorf("repofiles: list %s: %w", dir, err)
	}
	realDir, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	var out []os.DirEntry
	for _, e := range entries {
		if !ignored(list, filepath.Join(realDir, e.Name())) {
			out = append(out, e)
		}
	}
	return out, nil
}

// resolve is dir as an absolute path through its symlinks, which is how the
// list spells the checkout. A directory that is not there is left as spelled:
// the read of it says so.
func resolve(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("repofiles: resolve %s: %w", dir, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if os.IsNotExist(err) {
		return abs, nil
	}
	if err != nil {
		return "", fmt.Errorf("repofiles: resolve %s: %w", dir, err)
	}
	return real, nil
}

// ignored reports whether git ignores the absolute path abs; a path outside
// the checkout (a test's own temp tree) is never ignored.
func ignored(list testenv.IgnoredList, abs string) bool {
	rel, inside := insideCheckout(list, abs)
	return inside && list.Ignored.Has(rel)
}

// insideCheckout answers the absolute path abs relative to the checkout,
// slash-separated, and whether it lies in the checkout at all.
func insideCheckout(list testenv.IgnoredList, abs string) (string, bool) {
	if abs == list.Repo {
		return ".", true
	}
	rel, inside := strings.CutPrefix(abs, list.Repo+string(filepath.Separator))
	return filepath.ToSlash(rel), inside
}
