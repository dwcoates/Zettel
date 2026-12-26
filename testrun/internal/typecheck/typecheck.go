// Package typecheck runs a TypeScript package's typecheck incrementally,
// seeding each worktree's incremental state from the host's newest passing
// typecheck of the same package (`testrun typecheck`).
//
// THE COMPILER IS TYPESCRIPT 7, THE NATIVE ONE, for the typecheck alone.
// Each package installs it as CompilerPackage beside its "typescript" 5,
// which eslint, knip, stryker and our own source scans load as a library: 7
// answers no such API. Measured 2026-12-23, both compilers over the same
// tree at GOMAXPROCS=2, CPU-seconds with no state and then with nothing
// changed: the webapp 23.6 and 4.0 under 5, 3.8 and 0.9 under 7; the shim
// 13.0 and 3.1 under 5, 2.7 and 0.7 under 7. Neither package gained or lost
// an error.
//
// INCREMENTAL, WITH DECLARATIONS. Each package's `npm run typecheck` is
// `tsc --incremental` emitting declarations only, its state under CacheDir.
// Declaration emit makes a file's signature its declarations: under --noEmit
// TypeScript 5 keyed it on the file's text, so a body edit to a file sixteen
// files import cost more than the full check (26.1 CPU-seconds against 19-20,
// 2026-11-20).
//
// SEEDED HOST-WIDE. A gate typechecks in its workspace's worktree, which may
// never have typechecked before. tsc records every path relative to its
// build-info file, so the same file at the same place in another worktree is
// a valid start: before the typecheck, a worktree with no state of its own
// takes the host's seed (Seed), and after a typecheck that passed, its state
// becomes the seed (Publish). tsc compares every source file by the hash of
// its text, so a seed from another checkout makes the typecheck cheaper,
// never different.
//
// ONE SEED PER COMPILER VERSION. tsc discards a state another version wrote
// and checks everything, so branches on two versions sharing one seed would
// each spoil it for the other. A seed's name therefore carries the compiler
// version the package's lockfile names, never the installed one's: the
// typecheck's own command may be what installs the lockfile's compiler (a
// build's `prebuild` hook, after the lockfile changed), so what stands in
// node_modules before it says nothing of what will write the state.
//
// THE LINT IS SEEDED THE SAME WAY (Lint): the webapp's lint skips the files no
// change since its last pass can reach (webapp/bin/lint.mjs), and its state
// carries over between worktrees because it names every file relative to the
// package and tells it by the hash of its text. Its seed's name carries no
// version: the state itself records the node version and the lockfile it was
// written under, and a state under others skips nothing.
package typecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"zettel/logging/zettelhome"
	"zettel/testrun/internal/atomicfile"
)

// CacheDir is where a package's incremental typecheck keeps its state, under
// the package's directory; git ignores it, and its suite declares it
// generated (roster.Reuse.Generated).
const CacheDir = ".typecheck-cache"

// BuildInfoFile is tsc's incremental state under CacheDir
// (--tsBuildInfoFile).
const BuildInfoFile = "tsbuildinfo"

// CompilerPackage is the npm name each package installs its typecheck's
// compiler under.
const CompilerPackage = "typescript-native"

// SeedsEnv overrides DefaultSeedDir, for tests.
const SeedsEnv = "ZETTEL_TYPECHECK_SEEDS"

// LintCacheDir and LintStateFile are where a package's lint keeps its state
// (webapp/bin/lint.mjs, STATE_FILE), under the package's directory; git
// ignores it.
const (
	LintCacheDir  = ".lint-cache"
	LintStateFile = "state.json"
)

// Check is one incremental check of a TypeScript package: the state it keeps
// under the package, and how the host's seed of it is named. Every check is
// seeded and published by the same rule: a missing state is taken from the
// host's newest passing one, and only a pass becomes the seed.
type Check struct {
	// Name is the check's own, which its records and errors open with.
	Name string
	// State is its incremental state, relative to the package.
	State string
	// SeedSuffix ends its seeds' file names, so no two checks share one.
	SeedSuffix string
	// Version answers, from the package, the tool version its seed's name
	// carries. Nil for a check whose state records its own versions.
	Version func(pkgDir string) (string, error)
}

// Types is the typecheck (`npm run typecheck`), Lint the lint (`npm run lint`).
var (
	Types = Check{Name: "typecheck", State: CacheDir + "/" + BuildInfoFile, SeedSuffix: ".tsbuildinfo", Version: CompilerVersion}
	Lint  = Check{Name: "lint", State: LintCacheDir + "/" + LintStateFile, SeedSuffix: ".lint.json"}
)

// StatePath is package pkgDir's own incremental state of the check.
func (c Check) StatePath(pkgDir string) string {
	return filepath.Join(pkgDir, filepath.FromSlash(c.State))
}

// DefaultSeedDir is where the host keeps every package's seed.
func DefaultSeedDir() (string, error) {
	if p := os.Getenv(SeedsEnv); p != "" {
		return p, nil
	}
	home, err := zettelhome.Resolve()
	if err != nil {
		return "", fmt.Errorf("typecheck: %w", err)
	}
	return home.Path("typecheck"), nil
}

var seedName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CompilerVersion is the version of the compiler package pkgDir's lockfile
// names.
func CompilerVersion(pkgDir string) (string, error) {
	path := filepath.Join(pkgDir, "package-lock.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("typecheck: read the compiler's version: %w", err)
	}
	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return "", fmt.Errorf("typecheck: read the compiler's version from %s: %w", path, err)
	}
	compiler, ok := lock.Packages["node_modules/"+CompilerPackage]
	if !ok {
		return "", fmt.Errorf("typecheck: %s names no %s", path, CompilerPackage)
	}
	if !versionName.MatchString(compiler.Version) {
		return "", fmt.Errorf("typecheck: %s names %s version %q, which no seed can be kept under", path, CompilerPackage, compiler.Version)
	}
	return compiler.Version, nil
}

var versionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+-]*$`)

// SeedPath is the seed, under seedDir, of the package its suite names name,
// as the tool at version wrote it. version is what the check's Version
// answers, and empty for a check that names none.
func (c Check) SeedPath(seedDir, name, version string) (string, error) {
	if !seedName.MatchString(name) {
		return "", fmt.Errorf("%s: %q is no suite name a seed can be kept under", c.Name, name)
	}
	if version != "" {
		name += "-" + version
	}
	return filepath.Join(seedDir, name+c.SeedSuffix), nil
}

// Seed copies seed to the package's own state when the package has none and
// the seed exists, and answers whether it did.
func (c Check) Seed(pkgDir, seed string) (bool, error) {
	local := c.StatePath(pkgDir)
	if _, err := os.Stat(local); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("%s: read %s: %w", c.Name, local, err)
	}
	if _, err := os.Stat(seed); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("%s: read the seed %s: %w", c.Name, seed, err)
	}
	if err := c.copyAtomic(seed, local); err != nil {
		return false, err
	}
	return true, nil
}

// Publish makes the package's own state, after a check that passed, the
// host's seed. Two worktrees publishing at once each replace the seed whole.
func (c Check) Publish(pkgDir, seed string) error {
	return c.copyAtomic(c.StatePath(pkgDir), seed)
}

// copyAtomic copies src over dst through atomicfile.Replace, so a reader sees
// the old dst or the new one, never part of one.
func (c Check) copyAtomic(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("%s: read %s: %w", c.Name, src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("%s: create %s: %w", c.Name, filepath.Dir(dst), err)
	}
	if err := atomicfile.Replace(dst, filepath.Base(dst)+".*", data); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}
	return nil
}

// Logger is the run's canonical log (run.Log).
type Logger = interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Run seeds the package in pkgDir, runs its check (run, which answers the
// command's error), and publishes its state when the check passed. A failed
// check publishes nothing, so the seed is always a passing check's.
func (c Check) Run(pkgDir, name string, seedDir string, run func() error, log Logger) error {
	var version string
	if c.Version != nil {
		var err error
		if version, err = c.Version(pkgDir); err != nil {
			return err
		}
	}
	seed, err := c.SeedPath(seedDir, name, version)
	if err != nil {
		return err
	}
	seeded, err := c.Seed(pkgDir, seed)
	if err != nil {
		return err
	}
	if seeded {
		log.Infof("%s %s: seeded its incremental state from %s", c.Name, name, seed)
	}
	if err := run(); err != nil {
		return fmt.Errorf("%s %s: %w", c.Name, name, err)
	}
	if err := c.Publish(pkgDir, seed); err != nil {
		return err
	}
	log.Infof("%s %s: published its incremental state to %s", c.Name, name, seed)
	return nil
}
