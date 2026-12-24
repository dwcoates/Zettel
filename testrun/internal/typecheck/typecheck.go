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

// BuildInfoPath is package pkgDir's own incremental state.
func BuildInfoPath(pkgDir string) string {
	return filepath.Join(pkgDir, CacheDir, BuildInfoFile)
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
// as the compiler at version wrote it.
func SeedPath(seedDir, name, version string) (string, error) {
	if !seedName.MatchString(name) {
		return "", fmt.Errorf("typecheck: %q is no suite name a seed can be kept under", name)
	}
	return filepath.Join(seedDir, name+"-"+version+".tsbuildinfo"), nil
}

// Seed copies seed to the package's own state when the package has none and
// the seed exists, and answers whether it did.
func Seed(pkgDir, seed string) (bool, error) {
	local := BuildInfoPath(pkgDir)
	if _, err := os.Stat(local); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("typecheck: read %s: %w", local, err)
	}
	if _, err := os.Stat(seed); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("typecheck: read the seed %s: %w", seed, err)
	}
	if err := copyAtomic(seed, local); err != nil {
		return false, err
	}
	return true, nil
}

// Publish makes the package's own state, after a typecheck that passed, the
// host's seed. Two worktrees publishing at once each replace the seed whole.
func Publish(pkgDir, seed string) error {
	return copyAtomic(BuildInfoPath(pkgDir), seed)
}

// copyAtomic copies src over dst through atomicfile.Replace, so a reader sees
// the old dst or the new one, never part of one.
func copyAtomic(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("typecheck: read %s: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("typecheck: create %s: %w", filepath.Dir(dst), err)
	}
	if err := atomicfile.Replace(dst, filepath.Base(dst)+".*", data); err != nil {
		return fmt.Errorf("typecheck: %w", err)
	}
	return nil
}

// Logger is the run's canonical log (run.Log).
type Logger = interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Run seeds the package in pkgDir, runs its typecheck (run, which answers
// the command's error), and publishes its state when the typecheck passed.
// A failed typecheck publishes nothing, so the seed is always a passing
// typecheck's.
func Run(pkgDir, name string, seedDir string, run func() error, log Logger) error {
	version, err := CompilerVersion(pkgDir)
	if err != nil {
		return err
	}
	seed, err := SeedPath(seedDir, name, version)
	if err != nil {
		return err
	}
	seeded, err := Seed(pkgDir, seed)
	if err != nil {
		return err
	}
	if seeded {
		log.Infof("typecheck %s: seeded its incremental state from %s", name, seed)
	}
	if err := run(); err != nil {
		return fmt.Errorf("typecheck %s: %w", name, err)
	}
	if err := Publish(pkgDir, seed); err != nil {
		return err
	}
	log.Infof("typecheck %s: published its incremental state to %s", name, seed)
	return nil
}
