package suites

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"zettel/testrun/roster"
)

// Ready makes the dependencies of every npm package planning SELECTED reads in
// the checkout at REPO, as its lockfile names them, which planning would
// otherwise write there. A run that plans some suites beside the units of others
// calls it and MakeCaches before either, so no unit reads a package half
// installed and no directory of the checkout changes for a cache's sake.
//
// A package whose dependencies cannot be made ready is an error here and again
// when its suite is planned, where it fails that suite alone; so a caller that
// goes on to plan says it and goes on. Once CTX is done, the installs still
// running are killed.
func Ready(ctx context.Context, repo string, selected []roster.Suite) error {
	packages := npmPackages(repo, selected)
	errs := make([]error, len(packages))
	var wg sync.WaitGroup
	for i, dir := range packages {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = ensureNpmDepsUntil(ctx, repo, dir)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// MakeCaches makes the cache directories SELECTED declares as generated, which a
// fresh worktree of REPO lacks. Planning never makes one, so nothing meets a
// failure here again: the caller answers for it.
func MakeCaches(repo string, selected []roster.Suite) error {
	var errs []error
	for _, dir := range cacheDirs(selected) {
		errs = append(errs, makeCacheDir(filepath.Join(repo, dir)))
	}
	return errors.Join(errs...)
}

// npmPackages is the directory of every npm package planning SELECTED makes
// ready, each once.
func npmPackages(repo string, selected []roster.Suite) []string {
	var dirs []string
	add := func(dir string) {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, s := range selected {
		if s.Kind == roster.Vitest {
			add(roster.Resolve(repo, s.Path))
		}
		if s.NpmDeps != "" {
			add(filepath.Join(repo, s.NpmDeps))
		}
		if s.Kind == roster.E2E {
			for _, pkg := range e2eNpmPackages(s) {
				add(filepath.Join(repo, pkg))
			}
		}
	}
	return dirs
}

// cacheDirSuffix ends the name of a generated directory that is a tool's cache:
// one that may stand empty, where an empty build output or node_modules would
// read as a finished one.
const cacheDirSuffix = "-cache/"

// cacheDirs is every cache directory SELECTED declares as generated, relative to
// the repository, each once.
func cacheDirs(selected []roster.Suite) []string {
	var dirs []string
	for _, s := range selected {
		if s.Reuse == nil {
			continue
		}
		for _, dir := range s.Reuse.Generated {
			if strings.HasSuffix(dir, cacheDirSuffix) && !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

// makeCacheDir makes DIR in its package, unless it stands or the checkout has no
// such package.
func makeCacheDir(dir string) error {
	if _, err := os.Stat(filepath.Dir(dir)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("suites: make the cache directory %s: %w", dir, err)
	}
	return nil
}
