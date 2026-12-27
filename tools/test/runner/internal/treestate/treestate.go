// Package treestate reads which state a checkout's files are in, so a run that
// read them early can tell, later, whether what it read still stands.
//
// A run of two phases plans its second phase while the units of its first run
// (zettel/testrun/gatephases). It takes the state before it reads anything and
// again once those units have ended: equal states mean that no path changed in
// between, so the plan is the one it would have made afterwards.
//
// A STATE HOLDS CHANGE TIMES, which the kernel sets at every write, rename and
// change of mode, and which no program can set back: a file changed and then
// restored to its bytes and its modification time still differs.
//
// DIRECTORIES ARE READ TOO, every one that holds a listed file, up to the
// checkout itself: a path that came and went between two states, or was renamed
// away and back, left no other trace than its directory's change time. An
// ignored file made or removed beside the sources changes its directory as well,
// so a directory alone that differs does not say an input did.
package treestate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// stamp is one path's identity and state. The zero stamp is a listed file, or its
// directory, that is not there: one deleted from the checkout that git's index
// still names.
type stamp struct {
	dev, ino, size    int64
	mode              uint32
	modified, changed int64
}

// Root is the checkout itself among a state's paths.
const Root = "./"

// State is the state of a checkout's files and of the directories that hold
// them, by repository-relative path, a directory's ending in "/".
type State struct{ paths map[string]stamp }

// IsDir reports whether PATH, one of State.Changed's, names a directory.
func IsDir(path string) bool { return strings.HasSuffix(path, "/") }

// Take reads the state of FILES, repository-relative paths under REPO, and of
// every directory that holds one of them.
func Take(repo string, files []string) (State, error) {
	paths := withDirs(files)
	stamps, errs := make([]stamp, len(paths)), make([]error, len(paths))
	workers := min(runtime.GOMAXPROCS(0), len(paths))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(paths); i += workers {
				stamps[i], errs[i] = read(filepath.Join(repo, paths[i]))
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return State{}, fmt.Errorf("treestate: read the state of %s's files: %w", repo, err)
	}
	s := State{paths: make(map[string]stamp, len(paths))}
	for i, p := range paths {
		s.paths[p] = stamps[i]
	}
	return s, nil
}

// withDirs is FILES and every directory above one of them, the checkout's own
// included.
func withDirs(files []string) []string {
	paths, dirs := append(slices.Clone(files), Root), map[string]bool{}
	for _, f := range files {
		for dir := filepath.Dir(f); dir != "." && !dirs[dir]; dir = filepath.Dir(dir) {
			dirs[dir] = true
			paths = append(paths, dir+"/")
		}
	}
	return paths
}

// read is the stamp of the file at PATH itself, never of what a link names.
func read(path string) (stamp, error) {
	info, err := os.Lstat(path)
	// A listed file whose directory became a file is gone too.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return stamp{}, nil
	}
	if err != nil {
		return stamp{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		panic(fmt.Sprintf("treestate: lstat %s answered %T, want the host's stat", path, info.Sys()))
	}
	changed := changeTime(st)
	return stamp{
		dev: int64(st.Dev), ino: int64(st.Ino), size: st.Size, mode: uint32(st.Mode),
		modified: info.ModTime().UnixNano(), changed: changed.Nano(),
	}, nil
}

// Changed is every path that differs between S and LATER, added and removed
// ones included, sorted; none when the two states are equal.
func (s State) Changed(later State) []string {
	var out []string
	for f, was := range s.paths {
		if is, ok := later.paths[f]; !ok || is != was {
			out = append(out, f)
		}
	}
	for f := range later.paths {
		if _, ok := s.paths[f]; !ok {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}
