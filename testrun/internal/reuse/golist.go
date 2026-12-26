package reuse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gowork"
	"zettel/testrun/internal/suites"
)

// GoPackage is the part of one `go list -json` record the input set needs.
type GoPackage struct {
	ImportPath string
	Dir        string
	Standard   bool
	Module     *GoModule
	// CgoFiles are the package's files that import "C". Their C sources
	// include headers by relative path from any subdirectory of the package
	// (tree-sitter's "tree_sitter/parser.h"), which no listing names.
	CgoFiles []string
	// GoFiles and the C, C++, assembly and object files are every other file
	// a build of the package compiles, relative to Dir. A test variant's
	// ("P [P.test]") GoFiles hold its test files too.
	GoFiles, CFiles, CXXFiles, MFiles, HFiles, FFiles, SFiles []string
	SwigFiles, SwigCXXFiles, SysoFiles                        []string
	// Deps are every package a build of this one imports, transitively, by
	// import path: for a test main ("P.test"), every package its binary
	// links, the test variants ("Q [P.test]") included.
	Deps []string
	// EmbedFiles, TestEmbedFiles and XTestEmbedFiles are the files the
	// package's //go:embed patterns match, relative to Dir; a pattern may
	// reach into a subdirectory no flat placement holds.
	EmbedFiles, TestEmbedFiles, XTestEmbedFiles []string
	// DepOnly is a package no pattern matched, listed for what imports it.
	// Only the one listing asks for it, and for what follows
	// (workspaceListFields).
	DepOnly bool
	// Incomplete is a package that, or an import of which, did not load;
	// Error is its own failure and DepsErrors its imports'.
	Incomplete bool
	Error      *GoPackageError
	DepsErrors []*GoPackageError
}

// GoPackageError is why a package did not load, as `go list -e` reports it.
type GoPackageError struct {
	// Pos is the source line at fault, "" when there is none.
	Pos string
	Err string
}

func (e *GoPackageError) String() string {
	if e.Pos == "" {
		return e.Err
	}
	return e.Pos + ": " + e.Err
}

// unloaded says why p, or what it imports, did not load; "" when all did.
func (p GoPackage) unloaded() string {
	switch {
	case p.Error != nil:
		return p.Error.String()
	case len(p.DepsErrors) > 0:
		return p.DepsErrors[0].String()
	case p.Incomplete:
		return "it, or a package it imports, did not load"
	}
	return ""
}

// GoModule is a package's module, as `go list -json` reports it.
type GoModule struct {
	Path  string
	Dir   string
	GoMod string
	// Version is "" for a module of the workspace. Sum and GoModSum are the
	// checksums the go command holds the module's source and go.mod to.
	Version, Sum, GoModSum string
}

// GoLister lists every package a build of patterns in dir needs, with the
// tests' own dependencies when tests is set, under the comma-separated build
// tags.
type GoLister func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error)

// goListFields are the fields of one `go list -json` record a GoPackage holds.
const goListFields = "ImportPath,Dir,Standard,Module,CgoFiles,GoFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,Deps,EmbedFiles,TestEmbedFiles,XTestEmbedFiles"

// ExecGoList is GoLister over the real `go list -deps -json`. A listing the
// tree itself makes impossible fails as a TreeFaultError.
//
// THE MODULE IS LISTED ALONE (GOWORK=off). In the workspace a package its
// go.mod does not require, or a checksum its go.sum lacks, is found through
// another module, and a unit would be keyed on files that do not name what it
// builds. Alone, such a module fails its listing, and with it the run. The one
// listing of a whole run's modules proves the same by a check of its own
// (WorkspaceGoList).
func ExecGoList(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
	args := []string{"list", "-deps", "-json=" + goListFields}
	if tests {
		args = append(args, "-test")
	}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args, patterns...)
	out, err := command.Output(command.Call{
		What: "list the dependencies of " + strings.Join(patterns, " "), Limit: goListLimit,
		Dir: dir, Env: append(confine.CanonicalOver(os.Environ()), suites.GoDebugEnv(), "GOWORK=off"), Name: "go", Args: args,
	})
	if err != nil {
		return nil, fmt.Errorf("reuse: %w", asTreeFault(err))
	}
	return DecodeGoList(out)
}

// DecodeGoList reads the stream of JSON records `go list -json` prints.
func DecodeGoList(out []byte) ([]GoPackage, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []GoPackage
	for {
		var p GoPackage
		err := dec.Decode(&p)
		if errors.Is(err, io.EOF) {
			return pkgs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reuse: read go list output: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// AddGoPackages places what a Go build of pkgs reads from the checkout at
// repo: each package directory inside it (its listing, every file directly in
// it, and its testdata tree, which `go test` gives the package by convention;
// a cgo package's WHOLE tree, since its C includes headers from any
// subdirectory by relative path) and each such module's go.mod and go.sum. Standard-library packages and
// packages outside the checkout (the module cache) are covered by the
// toolchain version and go.sum, not by the file set.
func AddGoPackages(set *confine.InputSet, repo string, pkgs []GoPackage) error {
	return addGoPackages(set, repo, pkgs, func(rel string, p GoPackage) error {
		if len(p.CgoFiles) > 0 {
			return set.AddTree(rel)
		}
		if err := addPackageDir(set, repo, rel); err != nil {
			return err
		}
		return addEmbedded(set, rel, p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles)
	})
}

// AddGoCompiled places what a Go build of pkgs COMPILES from the checkout at
// repo, and nothing else in those package directories: each package's source
// and embedded files (a cgo package's whole tree, as AddGoPackages does) and
// each module's go.mod and go.sum. It is for a unit that only links or starts
// what pkgs build: an edit to a dependency's test file or prose changes no
// byte of either. No directory listing is placed, so a source file added or
// removed moves the key only through the file list go itself reports.
func AddGoCompiled(set *confine.InputSet, repo string, pkgs []GoPackage) error {
	return addGoPackages(set, repo, pkgs, func(rel string, p GoPackage) error {
		if len(p.CgoFiles) > 0 {
			return set.AddTree(rel)
		}
		for _, files := range [][]string{p.GoFiles, p.CFiles, p.CXXFiles, p.MFiles, p.HFiles, p.FFiles, p.SFiles, p.SwigFiles, p.SwigCXXFiles, p.SysoFiles} {
			for _, f := range files {
				// A test main's one source is generated into the build cache
				// and listed by its absolute path there.
				if filepath.IsAbs(f) {
					continue
				}
				if err := set.AddFile(path.Join(rel, filepath.ToSlash(f))); err != nil {
					return err
				}
			}
		}
		// A test variant's EmbedFiles hold its test files' embeds already.
		return addEmbedded(set, rel, p.EmbedFiles)
	})
}

// addGoPackages walks every package of pkgs inside the checkout, placing its
// files through place (given its repository-relative directory) and its
// module's go.mod and go.sum.
func addGoPackages(set *confine.InputSet, repo string, pkgs []GoPackage, place func(rel string, p GoPackage) error) error {
	for _, p := range pkgs {
		if p.Standard || p.Dir == "" {
			continue
		}
		rel, inside, err := relInside(repo, p.Dir)
		if err != nil {
			return err
		}
		if !inside {
			continue
		}
		if err := place(rel, p); err != nil {
			return fmt.Errorf("reuse: package %s: %w", p.ImportPath, err)
		}
		if p.Module == nil || p.Module.GoMod == "" {
			return fmt.Errorf("reuse: package %s in the checkout reports no go.mod", p.ImportPath)
		}
		modRel, modInside, err := relInside(repo, p.Module.GoMod)
		if err != nil {
			return err
		}
		if !modInside {
			return fmt.Errorf("reuse: package %s sits in the checkout but its go.mod %s does not", p.ImportPath, p.Module.GoMod)
		}
		if err := set.AddFile(modRel); err != nil {
			return err
		}
		sum := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(modRel)), "go.sum"))
		if _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(sum))); err == nil {
			if err := set.AddFile(sum); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("reuse: stat %s: %w", sum, err)
		}
	}
	return nil
}

// addEmbedded places every embedded file of lists, by its path under the
// package's directory rel.
func addEmbedded(set *confine.InputSet, rel string, lists ...[]string) error {
	for _, files := range lists {
		for _, f := range files {
			if err := set.AddFile(path.Join(rel, filepath.ToSlash(f))); err != nil {
				return err
			}
		}
	}
	return nil
}

// addPackageDir places one package directory: flat, plus its testdata tree.
func addPackageDir(set *confine.InputSet, repo, rel string) error {
	if err := set.AddFlatDir(rel); err != nil {
		return err
	}
	return addTestdataDir(set, repo, rel)
}

// addTestdataDir places the testdata tree of the package directory rel, when
// it has one.
func addTestdataDir(set *confine.InputSet, repo, rel string) error {
	td := rel + "/testdata"
	info, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(td)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", td, err)
	}
	if info.IsDir() {
		return set.AddTree(td)
	}
	return nil
}

// relInside answers abs relative to repo, slash-separated, and whether it is
// inside repo at all. Both are resolved through symlinks first, so a checkout
// reached through /tmp still places /private/tmp paths.
func relInside(repo, abs string) (string, bool, error) {
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false, fmt.Errorf("reuse: resolve %s: %w", abs, err)
	}
	rel, err := filepath.Rel(repo, real)
	if err != nil {
		return "", false, fmt.Errorf("reuse: place %s under %s: %w", real, repo, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	return filepath.ToSlash(rel), true, nil
}

// AddWorkspace places what a go command reads of the Go workspace at repo.
//
// ONLY A UNIT THAT ITSELF BUILDS THROUGH THE WORKSPACE TAKES IT: refused
// go.work, the go command builds the module alone, into cache entries no other
// build shares. The workspace decides nothing a module compiles
// (gowork.Check), so a unit that only runs what was built does not.
func AddWorkspace(set *confine.InputSet, repo string) error {
	files, err := gowork.Files(repo)
	if err != nil {
		return fmt.Errorf("reuse: %w", err)
	}
	for _, f := range files {
		if err := set.AddFile(f); err != nil {
			return err
		}
	}
	return nil
}

// AddPatternWalk places the listing of every directory a `./...` pattern
// rooted at the module directory dir (repository-relative) walks, the way the
// go command walks it: everything beneath, except testdata, names starting
// with "." or "_", and nested modules (a directory with its own go.mod). The
// listings are what decide which packages the pattern matches, so a new
// package anywhere in the module moves the key.
func AddPatternWalk(set *confine.InputSet, repo, dir string) error {
	root := filepath.Join(repo, filepath.FromSlash(dir))
	return filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("reuse: walk %s: %w", abs, err)
		}
		if !d.IsDir() {
			return nil
		}
		if abs != root {
			name := d.Name()
			if name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(abs, "go.mod")); err == nil {
				// The go command reads a nested module's directory, its go.mod
				// and its files' build constraints, to rule it out of the
				// pattern, and stops there.
				rel, err := filepath.Rel(repo, abs)
				if err != nil {
					return fmt.Errorf("reuse: place %s under %s: %w", abs, repo, err)
				}
				if err := set.AddFlatDir(filepath.ToSlash(rel)); err != nil {
					return err
				}
				return filepath.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("reuse: stat %s: %w", filepath.Join(abs, "go.mod"), err)
			}
		}
		rel, err := filepath.Rel(repo, abs)
		if err != nil {
			return fmt.Errorf("reuse: place %s under %s: %w", abs, repo, err)
		}
		return set.AddDir(filepath.ToSlash(rel))
	})
}

// SeatHolder holds the host's core seats for work that is test load
// (cores.Host).
type SeatHolder interface {
	Hold(id string, width int, cores float64) (release func() error, err error)
}

// PlanningListID is the core ledger's name for a planning listing of DIR.
func PlanningListID(dir string) string { return "planning:go-list:" + dir }

// listingCores is what one planning listing uses: 109% of a core (2026-10-26).
const listingCores = 1.1

// HeldGoList is l run while holding its share of the host's cores.
//
// PLANNING IS TEST LOAD: a run's `go list -deps -test ./...` measured 109% of
// a core outside every unit (2026-10-26), so the CPU governor neither held it
// back nor, until the runner marked its children (cores.NestedEnv), counted
// it. Each listing now waits for its cores as a unit does.
func HeldGoList(seats SeatHolder, l GoLister) GoLister {
	return func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		release, err := seats.Hold(PlanningListID(dir), 1, listingCores)
		if err != nil {
			return nil, fmt.Errorf("reuse: hold a core seat to list %s: %w", dir, err)
		}
		pkgs, err := l(dir, tags, tests, patterns...)
		if relErr := release(); relErr != nil {
			return nil, errors.Join(err, fmt.Errorf("reuse: give back the core seat that listed %s: %w", dir, relErr))
		}
		return pkgs, err
	}
}

// MemoGoList is l answering each distinct listing once per run: every keyed
// suite lists the runner, and a suite's packages (Derive) read the
// same `go list -deps -test ./...` its input set did, so the run's planning
// spends each listing's CPU, outside any unit, once. Callers must not change
// the packages they are answered.
func MemoGoList(l GoLister) GoLister {
	type answer struct {
		once sync.Once
		pkgs []GoPackage
		err  error
	}
	var mu sync.Mutex
	answers := map[string]*answer{}
	return func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		key := fmt.Sprintf("%q %q %v %q", dir, tags, tests, patterns)
		mu.Lock()
		a := answers[key]
		if a == nil {
			a = &answer{}
			answers[key] = a
		}
		mu.Unlock()
		a.once.Do(func() { a.pkgs, a.err = l(dir, tags, tests, patterns...) })
		return a.pkgs, a.err
	}
}
