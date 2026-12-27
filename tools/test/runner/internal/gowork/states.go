package gowork

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Built is a module the go command built a package from, as `go list` answers
// it. A module of the workspace has no version and no checksum.
type Built struct {
	Path, Version string
	// Dir is where its source stands.
	Dir string
	// Sum and GoModSum are the checksums the go command holds its source and
	// its go.mod to.
	Sum, GoModSum string
}

// Stated is what a module's own go.mod and go.sum say it builds from.
type Stated struct {
	// Path is the module's own path, and Dir its directory.
	Path, Dir string
	requires  map[string]string
	replaces  map[string]replacement
	// sums holds go.sum's "<module> <version>[/go.mod] <checksum>" lines.
	sums map[string]bool
}

// replacement is a replacement by a directory; version is the one version it
// stands for, "" for every one.
type replacement struct{ version, dir string }

// ReadStated reads what the module in the directory dir states. A module
// without a go.sum states no checksum.
func ReadStated(dir string) (Stated, error) {
	mod, err := read(filepath.Join(dir, "go.mod"))
	if err != nil {
		return Stated{}, err
	}
	s := Stated{Dir: filepath.Clean(dir), requires: map[string]string{}, replaces: map[string]replacement{}, sums: map[string]bool{}}
	for _, d := range mod {
		switch {
		case d[0] == "module" && len(d) == 2:
			s.Path = strings.Trim(d[1], `"`)
		case d[0] == "require" && len(d) == 3:
			s.requires[d[1]] = d[2]
		case d[0] == "replace" && len(d) >= 4 && d[len(d)-2] == "=>":
			r := replacement{dir: filepath.Join(dir, d[len(d)-1])}
			if len(d) == 5 {
				r.version = d[2]
			}
			s.replaces[d[1]] = r
		}
	}
	if s.Path == "" {
		return Stated{}, fmt.Errorf("gowork: %s names no module", filepath.Join(dir, "go.mod"))
	}
	sums, err := os.ReadFile(filepath.Join(dir, "go.sum"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Stated{}, fmt.Errorf("gowork: %w", err)
	}
	for line := range strings.Lines(string(sums)) {
		s.sums[strings.Join(strings.Fields(line), " ")] = true
	}
	return s, nil
}

// UnstatedError is a module built from what its own go.mod or go.sum does not
// state.
type UnstatedError struct{ why string }

func (e *UnstatedError) Error() string { return e.why }

func unstated(format string, args ...any) error {
	return &UnstatedError{why: fmt.Sprintf(format, args...)}
}

// Check refuses the module b as one a package of s is built from, unless s
// states it: b is s itself, or a module its go.mod requires and replaces by b's
// directory, or one its go.mod requires at the version built and whose two
// checksums its go.sum holds. What s does not state is an UnstatedError.
//
// IT STANDS FOR LISTING THE MODULE ALONE (GOWORK=off), where the go command
// refuses the same. In the workspace the go command takes a package from any
// module of go.work and asks no module for a checksum it lacks.
//
// WHAT ONLY A LONE LISTING REFUSES, and this does not, because no source a
// package is built from hangs on it:
//
//   - a checksum missing for a module that is required, or whose path begins an
//     import's, and that nothing is built from;
//   - a package that both a module of the workspace and another required module
//     hold: the workspace builds its own module's, which is the one listed.
func (s Stated) Check(b Built) error {
	if b.Dir == s.Dir {
		return nil
	}
	version, required := s.requires[b.Path]
	if !required {
		return unstated("its go.mod does not require %s", b.Path)
	}
	if r, ok := s.replaces[b.Path]; ok && (r.version == "" || r.version == version) {
		if r.dir != b.Dir {
			return unstated("its go.mod replaces %s by %s, and the workspace builds it from %s", b.Path, r.dir, b.Dir)
		}
		return nil
	}
	if b.Version == "" {
		return unstated("its go.mod does not replace %s by %s", b.Path, b.Dir)
	}
	if b.Version != version {
		return unstated("its go.mod requires %s %s, and the workspace builds %s", b.Path, version, b.Version)
	}
	for _, sum := range []struct{ of, sum string }{{b.Version, b.Sum}, {b.Version + "/go.mod", b.GoModSum}} {
		if sum.sum == "" {
			return fmt.Errorf("the go command names no one checksum of %s %s", b.Path, sum.of)
		}
		if !s.sums[b.Path+" "+sum.of+" "+sum.sum] {
			return unstated("its go.sum lacks %s %s %s", b.Path, sum.of, sum.sum)
		}
	}
	return nil
}
