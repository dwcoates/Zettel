package reuse

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/command/commandtest"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/roster"
)

// oneListing is a workspace of two modules and its one listing: app, with a
// tested package, a program and a package only its tests' data holds, imports
// lib and a third party's module.
type oneListing struct {
	repo  string
	files map[string]string
	pkgs  []GoPackage
}

func newOneListing(t *testing.T) *oneListing {
	t.Helper()
	files := map[string]string{
		"go.work":    "go 1.24.0\nuse ./app\nuse ./lib\n",
		"app/go.mod": "module x/app\n\nrequire x/lib v0.0.0\nrequire example.com/a v1.0.0\n\nreplace x/lib => ../lib\n",
		"app/go.sum": "example.com/a v1.0.0 h1:src=\nexample.com/a v1.0.0/go.mod h1:mod=\n",
		"lib/go.mod": "module x/lib\n",
	}
	repo := confinetest.WriteTree(t, files)
	app := &GoModule{Path: "x/app", Dir: filepath.Join(repo, "app")}
	lib := &GoModule{Path: "x/lib", Dir: filepath.Join(repo, "lib")}
	third := &GoModule{Path: "example.com/a", Dir: "/cache/a", Version: "v1.0.0", Sum: "h1:src=", GoModSum: "h1:mod="}
	return &oneListing{repo: repo, files: files, pkgs: []GoPackage{
		{ImportPath: "fmt", Standard: true, DepOnly: true},
		{ImportPath: "example.com/a", Module: third, DepOnly: true},
		{ImportPath: "x/lib", Module: lib, Deps: []string{"fmt"}, TestEmbedFiles: []string{"lib.txt"}, XTestEmbedFiles: []string{"libx.txt"}},
		{ImportPath: "x/lib.test", Module: lib, Deps: []string{"fmt", "x/lib"}},
		{ImportPath: "x/app/cmd", Module: app, Deps: []string{"fmt", "x/lib"}, TestEmbedFiles: []string{"cmd.txt"}},
		{ImportPath: "x/app/p", Module: app, Deps: []string{"example.com/a", "fmt"}, XTestEmbedFiles: []string{"p.txt"}},
		{ImportPath: "x/app/testdata/d", Module: app, DepOnly: true},
		{ImportPath: "x/app/p [x/app/p.test]", Module: app, Deps: []string{"example.com/a", "fmt"}},
		{ImportPath: "x/app/p.test", Module: app, Deps: []string{"example.com/a", "fmt", "x/app/p [x/app/p.test]"}},
	}}
}

// pkg is the listing's record of path, to break.
func (o *oneListing) pkg(path string) *GoPackage {
	i := slices.IndexFunc(o.pkgs, func(p GoPackage) bool { return p.ImportPath == path })
	return &o.pkgs[i]
}

// lister is the one listing's GoLister, recording what the go command is
// asked, all and lone.
func (o *oneListing) lister(asked *[]string, modules map[string][]string, allErr error) GoLister {
	return WorkspaceGoList(o.repo, modules,
		func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
			*asked = append(*asked, fmt.Sprintf("all %s %q %v %q", relTo(o.repo, dir), tags, tests, patterns))
			return o.pkgs, allErr
		},
		func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
			*asked = append(*asked, fmt.Sprintf("lone %s %q %v %q", relTo(o.repo, dir), tags, tests, patterns))
			return []GoPackage{{ImportPath: "lone"}}, nil
		})
}

func relTo(repo, dir string) string {
	rel, err := filepath.Rel(repo, dir)
	if err != nil {
		panic(err)
	}
	return rel
}

var bothModules = map[string][]string{"": {"app", "lib"}, "integration": {"app"}}

func importPaths(pkgs []GoPackage) []string {
	var out []string
	for _, p := range pkgs {
		out = append(out, p.ImportPath)
	}
	return out
}

func TestOneListingAnswersWhatEachModuleAloneWould(t *testing.T) {
	tests := []struct {
		name, dir string
		tests     bool
		pattern   string
		want      []string
	}{
		{name: "every package of a module, its tests and what they import", dir: "app", tests: true, pattern: "./...",
			want: []string{"fmt", "example.com/a", "x/lib", "x/app/cmd", "x/app/p", "x/app/p [x/app/p.test]", "x/app/p.test"}},
		{name: "every package of the module it imports", dir: "lib", tests: true, pattern: "./...", want: []string{"fmt", "x/lib", "x/lib.test"}},
		{name: "a program and what it imports", dir: "app", pattern: "./cmd", want: []string{"fmt", "x/lib", "x/app/cmd"}},
		{name: "a module's root package", dir: "lib", pattern: ".", want: []string{"fmt", "x/lib"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := newOneListing(t)
			var asked []string

			// Act
			pkgs, err := o.lister(&asked, bothModules, nil)(filepath.Join(o.repo, tt.dir), "", tt.tests, tt.pattern)

			// Assert
			if err != nil || !slices.Equal(importPaths(pkgs), tt.want) {
				t.Fatalf("answered %q, %v; want %q", importPaths(pkgs), err, tt.want)
			}
			if want := []string{`all . "" true ["./app/..." "./lib/..."]`}; !slices.Equal(asked, want) {
				t.Fatalf("asked %q, want %q", asked, want)
			}
		})
	}
}

func TestOneListingNamesTestEmbedsOnlyWhereALoneOneWould(t *testing.T) {
	tests := []struct {
		name    string
		tests   bool
		pattern string
		want    map[string][]string
	}{
		{name: "the module's own with its tests", tests: true, pattern: "./...", want: map[string][]string{"x/app/cmd": {"cmd.txt"}, "x/app/p": {"p.txt"}}},
		{name: "none with a program", pattern: "./cmd", want: map[string][]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := newOneListing(t)
			var asked []string

			// Act
			pkgs, err := o.lister(&asked, bothModules, nil)(filepath.Join(o.repo, "app"), "", tt.tests, tt.pattern)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, p := range pkgs {
				if embeds := slices.Concat(p.TestEmbedFiles, p.XTestEmbedFiles); len(embeds) > 0 {
					got[p.ImportPath] = embeds
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("test embeds = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOneListingIsMadeOnceForEveryAsk(t *testing.T) {
	// Arrange
	o := newOneListing(t)
	var asked []string
	l := o.lister(&asked, bothModules, nil)

	// Act
	_, err1 := l(filepath.Join(o.repo, "app"), "", true, "./...")
	_, err2 := l(filepath.Join(o.repo, "lib"), "", true, "./...")
	_, err3 := l(filepath.Join(o.repo, "app"), "", false, "./cmd")

	// Assert
	if err := errors.Join(err1, err2, err3); err != nil || len(asked) != 1 {
		t.Fatalf("asked %q, %v; want one listing", asked, err)
	}
}

func TestWhatOneListingDoesNotCoverIsListedAlone(t *testing.T) {
	tests := []struct {
		name, dir, tags string
		tests           bool
		patterns        []string
	}{
		{name: "a module no suite lists", dir: "other", tests: true, patterns: []string{"./..."}},
		{name: "tags only one module is listed under", dir: "app", tags: "integration", tests: true, patterns: []string{"./..."}},
		{name: "tags no module is listed under", dir: "app", tags: "perf", tests: true, patterns: []string{"./..."}},
		{name: "named packages with their tests", dir: "app", tests: true, patterns: []string{"./p"}},
		{name: "several packages", dir: "app", patterns: []string{"./p", "./cmd"}},
		{name: "every package without its tests", dir: "app", patterns: []string{"./..."}},
		{name: "a pattern of some packages", dir: "app", patterns: []string{"./cmd/..."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := newOneListing(t)
			var asked []string

			// Act
			pkgs, err := o.lister(&asked, bothModules, nil)(filepath.Join(o.repo, tt.dir), tt.tags, tt.tests, tt.patterns...)

			// Assert
			want := []string{fmt.Sprintf("lone %s %q %v %q", tt.dir, tt.tags, tt.tests, tt.patterns)}
			if err != nil || !slices.Equal(asked, want) || !slices.Equal(importPaths(pkgs), []string{"lone"}) {
				t.Fatalf("answered %q, %v after asking %q; want the lone listing's after %q", importPaths(pkgs), err, asked, want)
			}
		})
	}
}

func TestAModuleThatCannotBeListedFailsItsOwnAsksAlone(t *testing.T) {
	broken := &GoPackageError{Pos: "app/p/a.go:3:1", Err: "syntax error"}
	tests := []struct {
		name    string
		tests   bool
		pattern string
		arrange func(t *testing.T, o *oneListing)
		want    string
		not     string
		// tree is whether the failure is the tree's own (TreeFaultError).
		tree bool
	}{
		{name: "a package that does not load", tests: true, pattern: "./...", want: "x/app/p: app/p/a.go:3:1: syntax error", not: "x/app/p.test",
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkg("x/app/p").Error = broken
				o.pkg("x/app/p.test").DepsErrors = []*GoPackageError{broken}
			}},
		{name: "an import no module provides", tests: true, pattern: "./...", want: "x/app/p: no required module provides package example.com/no", tree: true,
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkg("x/app/p").Error = &GoPackageError{Err: "no required module provides package example.com/no; to add it:"}
			}},
		{name: "a package another module of the workspace lacks", tests: true, pattern: "./...", want: "but does not contain package x/lib/gone", tree: true,
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkg("x/app/p").Error = &GoPackageError{Err: "module x/lib@latest found (v0.0.0-00010101000000-000000000000, replaced by ../lib), but does not contain package x/lib/gone"}
			}},
		{name: "a module that could not be downloaded beside what the tree does not state", tests: true, pattern: "./...", want: "no such host",
			arrange: func(t *testing.T, o *oneListing) {
				write(t, o.repo, "app/go.mod", "module x/app\n")
				o.pkg("example.com/a").Error = &GoPackageError{Err: "dial tcp: no such host"}
			}},
		{name: "an import that did not load and is not named", tests: true, pattern: "./...", want: "x/app/p.test: gone",
			arrange: func(_ *testing.T, o *oneListing) { o.pkg("x/app/p.test").DepsErrors = []*GoPackageError{{Err: "gone"}} }},
		{name: "a package go only calls incomplete", tests: true, pattern: "./...", want: "x/app/cmd: it, or a package it imports, did not load",
			arrange: func(_ *testing.T, o *oneListing) { o.pkg("x/app/cmd").Incomplete = true }},
		{name: "a module its go.mod does not require", tests: true, pattern: "./...", want: "it builds x/lib: its go.mod does not require x/lib", tree: true,
			arrange: func(t *testing.T, o *oneListing) {
				write(t, o.repo, "app/go.mod", strings.Replace(o.files["app/go.mod"], "require x/lib v0.0.0\n", "", 1))
			}},
		{name: "a checksum its go.sum lacks", tests: true, pattern: "./...", want: "it builds example.com/a: its go.sum lacks example.com/a v1.0.0 h1:src=", tree: true,
			arrange: func(t *testing.T, o *oneListing) { write(t, o.repo, "app/go.sum", "") }},
		{name: "a program of a module its go.mod does not require", pattern: "./cmd", want: "does not require x/lib", tree: true,
			arrange: func(t *testing.T, o *oneListing) { write(t, o.repo, "app/go.mod", "module x/app\n") }},
		{name: "a module the go command names no checksum of", tests: true, pattern: "./...", want: "names no one checksum of example.com/a",
			arrange: func(_ *testing.T, o *oneListing) { o.pkg("example.com/a").Module.Sum = "" }},
		{name: "a package of no module", tests: true, pattern: "./...", want: "example.com/a is of no module",
			arrange: func(_ *testing.T, o *oneListing) { o.pkg("example.com/a").Module = nil }},
		{name: "an import the listing does not hold", tests: true, pattern: "./...", want: "it builds example.com/gone, which the listing does not hold",
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkg("x/app/cmd").Deps = append(o.pkg("x/app/cmd").Deps, "example.com/gone")
			}},
		{name: "a program the listing does not hold", pattern: "./gone", want: "it holds no package x/app/gone", arrange: func(*testing.T, *oneListing) {}},
		{name: "a pattern that matches nothing", tests: true, pattern: "./...", want: "permission denied",
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkgs = append(o.pkgs, GoPackage{ImportPath: "./app/...", Error: &GoPackageError{Err: "permission denied"}})
			}},
		{name: "a pattern that matches nothing, by the tree's own fault", tests: true, pattern: "./...", want: "errors parsing app/go.mod", tree: true,
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkgs = append(o.pkgs, GoPackage{ImportPath: "./app/...", Error: &GoPackageError{Err: "errors parsing app/go.mod: syntax error"}})
			}},
		{name: "a module go.work does not list", tests: true, pattern: "./...", want: "does not contain modules listed in go.work", tree: true,
			arrange: func(_ *testing.T, o *oneListing) {
				o.pkgs = append(o.pkgs, GoPackage{ImportPath: "./app/...", Error: &GoPackageError{Err: "pattern ./app/...: directory prefix app does not contain modules listed in go.work or their selected dependencies"}})
			}},
		{name: "a module the listing holds no package of", tests: true, pattern: "./...", want: "the listing holds no package of the module x/app",
			arrange: func(_ *testing.T, o *oneListing) { o.pkgs = o.pkgs[:4] }},
		{name: "a go.mod that names no module", tests: true, pattern: "./...", want: "names no module",
			arrange: func(t *testing.T, o *oneListing) { write(t, o.repo, "app/go.mod", "") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := newOneListing(t)
			tt.arrange(t, o)
			var asked []string
			l := o.lister(&asked, bothModules, nil)

			// Act
			pkgs, err := l(filepath.Join(o.repo, "app"), "", tt.tests, tt.pattern)
			_, libErr := l(filepath.Join(o.repo, "lib"), "", true, "./...")

			// Assert
			if err == nil || pkgs != nil || OnlyTreeFaults(err) != tt.tree || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), filepath.Join(o.repo, "app")) {
				t.Fatalf("answered %v, %v; want app's own failure saying %q, the tree's: %v", importPaths(pkgs), err, tt.want, tt.tree)
			}
			if tt.not != "" && strings.Contains(err.Error(), tt.not) {
				t.Fatalf("err = %v, want only the broken package named, not %s", err, tt.not)
			}
			if libErr != nil {
				t.Fatalf("lib = %v, want it spared", libErr)
			}
		})
	}
}

func TestAFailedOneListingFailsEveryAskOfIt(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(o *oneListing) error
		want    string
	}{
		{name: "the go command's failure", arrange: func(*oneListing) error { return errors.New("go.work is broken") }, want: "go.work is broken"},
		{name: "a matched package of no module", want: `of no module: pattern matched nothing`, arrange: func(o *oneListing) error {
			o.pkgs = append(o.pkgs, GoPackage{ImportPath: "./gone/...", Error: &GoPackageError{Err: "pattern matched nothing"}})
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			o := newOneListing(t)
			allErr := tt.arrange(o)
			var asked []string
			l := o.lister(&asked, bothModules, allErr)

			// Act
			_, appErr := l(filepath.Join(o.repo, "app"), "", true, "./...")
			_, libErr := l(filepath.Join(o.repo, "lib"), "", true, "./...")

			// Assert
			for _, err := range []error{appErr, libErr} {
				if err == nil || OnlyTreeFaults(err) || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("err = %v, want the run's own failure saying %q", err, tt.want)
				}
			}
			if len(asked) != 1 {
				t.Fatalf("asked %q, want one listing", asked)
			}
		})
	}
}

func TestListedModulesAreTheGoSuitesByTheirTags(t *testing.T) {
	// Arrange
	all := []roster.Suite{
		{Name: "d", Kind: roster.GoModule, Path: "daemon", IntegrationTags: "integration", Reuse: &roster.Reuse{}},
		{Name: "again", Kind: roster.GoModule, Path: "daemon", Reuse: &roster.Reuse{}},
		{Name: "e", Kind: roster.E2E, Path: "e2e", VetTags: []string{"perf", "soak"}, Reuse: &roster.Reuse{}},
		{Name: "never", Kind: roster.GoModule, Path: "never", NeverReused: "why"},
		{Name: "s", Kind: roster.Script, Path: "bin/s.sh", Reuse: &roster.Reuse{}},
	}

	// Act
	got := listedModules(all)

	// Assert
	want := map[string][]string{"": {"daemon", "e2e"}, "integration": {"daemon"}, "perf": {"e2e"}, "soak": {"e2e"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listedModules = %v, want %v", got, want)
	}
}

func TestEveryProgramsModuleIsInTheRostersOneListing(t *testing.T) {
	// Act
	modules := listedModules(roster.Suites)[""]

	// Assert
	want := []string{"tools/test/runner", "src/emacs/lisp/testsupport/fakedaemon"}
	for _, p := range roster.Programs {
		want = append(want, p.Module)
	}
	for _, m := range want {
		if !slices.Contains(modules, m) {
			t.Errorf("no suite lists %s, so a whole run lists it by a command of its own", m)
		}
	}
}

func TestOnlyAWholeRunAsksTheOneListing(t *testing.T) {
	tests := []struct {
		name string
		mode Mode
		want string
	}{
		{name: "a reusing run", mode: Reusing, want: "whole"},
		{name: "a run that reuses nothing", mode: NoReuse, want: "whole"},
		{name: "a narrowed run", mode: Targeted, want: "asked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			used := map[string]bool{}
			as := func(name string) GoLister {
				return func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
					used[name] = true
					return fakeGoList(dir, tags, tests, patterns...)
				}
			}
			f.d.GoList, f.d.WholeGoList, f.d.Hashes = as("asked"), as("whole"), NewHashCache()
			units, err := planned(f.d, lockSuite, lockUnits())
			if err != nil {
				t.Fatal(err)
			}

			// Act
			_, err = Runner{Deps: f.d}.Decide(lockSuite, units, tt.mode, nil)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]bool{tt.want: true}; !reflect.DeepEqual(used, want) {
				t.Fatalf("listed through %v, want %v", used, want)
			}
		})
	}
}

func TestExecWorkspaceListListsTheWorkspaceAndEveryFailure(t *testing.T) {
	tests := []struct {
		name, tags string
		want       string
	}{
		{name: "no tags", want: "-test"},
		{name: "tags", tags: "perf", want: "-tags perf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a go that answers what it was asked, in one record.
			commandtest.OnPath(t, "go", "#!/bin/sh\nprintf '{\"ImportPath\": \"%s\", \"Dir\": \"%s\", \"Module\": {\"GoMod\": \"%s\"}}' \"$*\" \"$PWD\" \"$GOWORK\"\n")
			repo := newOneListing(t).repo
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(repo, link); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PWD", link)

			// Act
			pkgs, err := ExecWorkspaceList(repo, tt.tags, true, "./a/...", "./b/...")

			// Assert
			if err != nil || len(pkgs) != 1 {
				t.Fatalf("ExecWorkspaceList = %v, %v; want one record", pkgs, err)
			}
			for _, want := range []string{"list -e -deps -test", "DepOnly,Incomplete,Error,DepsErrors", tt.want, " ./a/... ./b/..."} {
				if !strings.Contains(pkgs[0].ImportPath, want) {
					t.Errorf("asked %q, want it to hold %q", pkgs[0].ImportPath, want)
				}
			}
			if file := pkgs[0].Module.GoMod; filepath.Base(file) != "go.work" || filepath.Dir(file) == repo {
				t.Errorf("GOWORK = %q, want a copy of the checkout's go.work", file)
			}
			if pkgs[0].Dir != repo {
				t.Errorf("PWD = %q, want %q", pkgs[0].Dir, repo)
			}
		})
	}
}

func TestExecWorkspaceListTellsTheTreesFaultFromTheHosts(t *testing.T) {
	tests := []struct {
		name, report string
		tree         bool
	}{
		{name: "a go.mod that does not parse", report: "go: errors parsing app/go.mod:", tree: true},
		{name: "a report of no known fault of the tree", report: "dial tcp: no such host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			commandtest.OnPath(t, "go", "#!/bin/sh\necho '"+tt.report+"' >&2\nexit 1\n")

			// Act
			pkgs, err := ExecWorkspaceList(newOneListing(t).repo, "", true, "./...")

			// Assert
			if err == nil || pkgs != nil || OnlyTreeFaults(err) != tt.tree || !strings.Contains(err.Error(), tt.report) {
				t.Fatalf("ExecWorkspaceList = %v, %v; want a failure saying %q, the tree's: %v", pkgs, err, tt.report, tt.tree)
			}
		})
	}
}

func TestExecWorkspaceListOfARepositoryWithoutAWorkspaceIsTheRunsOwnFailure(t *testing.T) {
	// Act
	pkgs, err := ExecWorkspaceList(t.TempDir(), "", true, "./...")

	// Assert
	if err == nil || pkgs != nil || OnlyTreeFaults(err) {
		t.Fatalf("ExecWorkspaceList = %v, %v; want the run's own failure", pkgs, err)
	}
}

func TestThePlacementCheckAsksTheOneListingAndNamesTheSuiteItFails(t *testing.T) {
	// Arrange: every suite but the lock's was decided.
	f := newFixture(t)
	write(t, f.d.Repo, "src/shim/lock/go.mod", "module zettel/shimlock\n")
	f.d.GoList = func(string, string, bool, ...string) ([]GoPackage, error) { panic("listed alone") }
	f.d.WholeGoList = func(dir, _ string, _ bool, _ ...string) ([]GoPackage, error) {
		return nil, &TreeFaultError{Err: errors.New(dir + "'s go.sum lacks a line")}
	}
	var verdicts []SuiteVerdict
	for _, s := range roster.Suites {
		if s.Reuse != nil && s.Name != "lock" {
			verdicts = append(verdicts, SuiteVerdict{SuiteUnits: SuiteUnits{Suite: s, Envelope: confine.NewInputSet()}})
		}
	}

	// Act
	_, err := Runner{Deps: f.d}.Unplaced(verdicts)

	// Assert
	if !OnlyTreeFaults(err) || !strings.Contains(err.Error(), "derive lock's inputs") || !strings.Contains(err.Error(), "go.sum lacks a line") {
		t.Fatalf("Unplaced = %v, want the lock suite's listing as the failure", err)
	}
}
