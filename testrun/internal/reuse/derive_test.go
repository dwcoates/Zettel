package reuse

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/rootmarker"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// unitsByName indexes su's units.
func unitsByName(su SuiteUnits) map[string]Unit {
	out := map[string]Unit{}
	for _, u := range su.Units {
		out[u.Name] = u
	}
	return out
}

func TestDeriveAScriptSuiteIsOneWholeUnit(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	su, err := derive(f.d, harnessSuite, harnessUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(su.Units) != 1 || su.Units[0].Name != "" || !slices.Equal(su.Units[0].Specs, []string{"harness"}) {
		t.Fatalf("units = %+v, want the one whole-suite unit", su.Units)
	}
	if !su.Units[0].Set.Contains("bin/test-x.sh") || !su.Envelope.Contains("bin/lib-x.sh") {
		t.Fatalf("set = %+v, want the script and its declared input", su.Units[0].Set)
	}
}

func TestDeriveANeverReusedSuiteIsOneUnkeyedUnit(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := roster.Suite{Name: "whole-module-scan", Kind: roster.Script, Path: "bin/test-x.sh", NeverReused: "a scan"}

	// Act
	su, err := derive(f.d, s, suites.Units{Atomic: []run.Spec{spec("whole-module-scan")}}, true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(su.Units) != 1 || su.Units[0].Never != "a scan" || su.Units[0].Set != nil || su.Envelope != nil {
		t.Fatalf("units = %+v, want one never-reused unit with no inputs", su)
	}
}

func TestDeriveGoGivesEachPackageItsOwnVetCheck(t *testing.T) {
	// Arrange: the root package is tested; x has no test files, so its vet
	// check is its whole unit.
	f := newFixture(t)
	write(t, f.d.Repo, "lock/x/x.go", "package x")
	lockDir := filepath.Join(f.d.Repo, "lock")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		pkgs, err := fakeGoList(dir, tags, tests, patterns...)
		if dir == lockDir {
			pkgs = append(pkgs, GoPackage{ImportPath: "lock/x", Dir: filepath.Join(lockDir, "x"), Module: &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}})
		}
		return pkgs, err
	}
	u := suites.Units{
		Atomic: []run.Spec{spec("lock:build"), spec("lock:.:vet"), spec("lock:x:vet"), spec("lock:vet")},
		Splits: []suites.Split{{Group: "lock:.", Suite: "lock", Package: ".", Chunk: specChunk}},
		GoVets: []suites.GoVet{{ID: "lock:vet", Suite: "lock"}},
	}

	// Act
	su, err := derive(f.d, lockSuite, u, false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	if !slices.Equal(byName["."].Specs, []string{"lock:.", "lock:.:vet"}) {
		t.Errorf("the tested package's specs = %v, want its split and its vet check", byName["."].Specs)
	}
	if !slices.Equal(byName["x"].Specs, []string{"lock:x:vet"}) || !byName["x"].Set.Contains("lock/x/x.go") {
		t.Errorf("the untested package's unit = %+v, want its vet check over its own files", byName["x"])
	}
	if _, ok := byName["vet"]; ok {
		t.Error("the module pass's vet is a unit; want it infra")
	}
	if !slices.Equal(su.Infra, []string{"lock:build", "lock:vet"}) {
		t.Errorf("infra = %v, want the module build and vet", su.Infra)
	}
}

func TestDeriveGoCutsAModuleIntoPackagesVetsAndInfra(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "lock/x/x.go", "package x")
	lockDir := filepath.Join(f.d.Repo, "lock")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		pkgs, err := fakeGoList(dir, tags, tests, patterns...)
		if dir == lockDir && tests {
			mod := &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}
			x := filepath.Join(lockDir, "x")
			pkgs = append(pkgs, GoPackage{ImportPath: "lock/x", Dir: x, Module: mod}, GoPackage{ImportPath: "lock/x.test", Dir: x, Module: mod, Deps: []string{"lock/x"}})
		}
		return pkgs, err
	}
	u := lockUnits()
	u.Atomic = append(u.Atomic, spec("lock:vet[perf]"), spec("lock:build[integration]"), spec("lock:x:compiled"), spec("lock:coverage"))

	// Act
	su, err := derive(f.d, lockSuite, u, false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	if !slices.Equal(byName["."].Specs, []string{"lock:."}) {
		t.Errorf("the root package's specs = %v", byName["."].Specs)
	}
	if !slices.Equal(byName["x"].Specs, []string{"lock:x:compiled"}) {
		t.Errorf("a compiled-only package's specs = %v", byName["x"].Specs)
	}
	for _, vet := range []string{"vet", "vet[perf]"} {
		if byName[vet].Set == nil {
			t.Errorf("%s has no input set", vet)
		}
		if !byName[vet].Set.Contains("go.work") {
			t.Errorf("%s runs go itself, yet is refused the workspace it builds in", vet)
		}
	}
	if byName["."].Set.Contains("go.work") {
		t.Error("a package's tests are keyed on the workspace, which decides nothing they compile")
	}
	if byName["coverage"].Never == "" {
		t.Error("the coverage report is keyed")
	}
	if !slices.Equal(su.Infra, []string{"lock:build", "lock:build[integration]"}) {
		t.Errorf("infra = %v, want the module builds", su.Infra)
	}
	if !byName["."].Set.Contains("prompts/p.md") {
		t.Error("the root package's declared input is not in its set")
	}
	if byName["vet"].Set.Contains("prompts/p.md") {
		t.Error("a unit's declared input leaked into another unit's set")
	}
}

func TestDeriveGoPlacesThePackagesATestBinaryLinksAndTheProgramsItStarts(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "lock/dep/dep.go", "package dep")
	write(t, f.d.Repo, "learn/go.mod", "module learn")
	write(t, f.d.Repo, "learn/main.go", "package main")
	lockDir := filepath.Join(f.d.Repo, "lock")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		if dir != lockDir || !tests {
			return fakeGoList(dir, tags, tests, patterns...)
		}
		mod := &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}
		return []GoPackage{
			{ImportPath: "lock", Dir: lockDir, Module: mod},
			{ImportPath: "lock/dep", Dir: filepath.Join(lockDir, "dep"), Module: mod},
			{ImportPath: "lock.test", Dir: lockDir, Module: mod, Deps: []string{"lock", "lock/dep"}},
		}, nil
	}
	s := lockSuite
	s.Programs = map[string][]string{".": {"learn"}}

	// Act
	su, err := derive(f.d, s, lockUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	set := unitsByName(su)["."].Set
	for _, p := range []string{"lock/dep/dep.go", "learn/main.go", "testrun/internal/confine/confine.go"} {
		if !set.Contains(p) {
			t.Errorf("the package's set does not place %s", p)
		}
	}
}

func TestDeriveGoPlacesTheRootsMarkerForABinaryThatFindsTheRoot(t *testing.T) {
	tests := []struct {
		name string
		deps []string
		want bool
	}{
		{name: "a binary that links the finder reads the marker", deps: []string{"lock", rootmarker.FinderPackage}, want: true},
		{name: "a binary that does not is not keyed by it", deps: []string{"lock"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, rootmarker.File, "{}")
			write(t, f.d.Repo, "testrun/internal/testdir/testdir.go", "package testdir")
			lockDir := filepath.Join(f.d.Repo, "lock")
			f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
				if dir != lockDir || !tests {
					return fakeGoList(dir, tags, tests, patterns...)
				}
				mod := &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}
				return []GoPackage{
					{ImportPath: "lock", Dir: lockDir, Module: mod},
					{ImportPath: rootmarker.FinderPackage, Dir: filepath.Join(f.d.Repo, "testrun", "internal", "testdir"), Module: mod},
					{ImportPath: "lock.test", Dir: lockDir, Module: mod, Deps: tt.deps},
				}, nil
			}

			// Act
			su, err := derive(f.d, lockSuite, lockUnits(), true)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := unitsByName(su)["."].Set.Contains(rootmarker.File); got != tt.want {
				t.Fatalf("the unit's set holds the marker: %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDeriveGoKeysASubtestSelectionOnItsPackagesTestBinary(t *testing.T) {
	// Arrange: a selection narrowed to one subtest groups it under its path.
	f := newFixture(t)
	write(t, f.d.Repo, "lock/dep/dep.go", "package dep")
	lockDir := filepath.Join(f.d.Repo, "lock")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		if dir != lockDir || !tests {
			return fakeGoList(dir, tags, tests, patterns...)
		}
		mod := &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}
		return []GoPackage{
			{ImportPath: "lock", Dir: lockDir, Module: mod},
			{ImportPath: "lock/dep", Dir: filepath.Join(lockDir, "dep"), Module: mod},
			{ImportPath: "lock.test", Dir: lockDir, Module: mod, Deps: []string{"lock", "lock/dep"}},
		}, nil
	}
	u, err := planned(f.d, lockSuite, lockUnits())
	if err != nil {
		t.Fatal(err)
	}
	u.Splits[0].Group = "lock:./TestLock/a_case"

	// Act
	su, err := Derive(f.d, lockSuite, u, false)

	// Assert
	if err != nil {
		t.Fatalf("Derive = %v, want the subtest keyed on its package's test binary", err)
	}
	if set := unitsByName(su)["./TestLock/a_case"].Set; set == nil || !set.Contains("lock/dep/dep.go") {
		t.Fatalf("the subtest's set does not place the package's test binary's links")
	}
}

// integrationFixture gives f's lock module an integration pass: the tagged
// package integration/ linking dep/, a program (learn) it starts, and prose
// and test files beside each that no build of the pass compiles.
func integrationFixture(t *testing.T, f *fixture) (roster.Suite, suites.Units) {
	t.Helper()
	for p, body := range map[string]string{
		"/lock/integration/a_test.go":       "package integration",
		"/lock/integration/testdata/c.json": "{}",
		"/lock/integration/AGENTS.md":       "prose",
		"/lock/dep/dep.go":                  "package dep",
		"/lock/dep/dep_test.go":             "package dep",
		"/lock/dep/AGENTS.md":               "prose",
		"/learn/go.mod":                     "module learn",
		"/learn/main.go":                    "package main",
		"/learn/main_test.go":               "package main",
		"/testrun/main_test.go":             "package main",
	} {
		write(t, f.d.Repo, strings.TrimPrefix(p, "/"), body)
	}
	lockDir := filepath.Join(f.d.Repo, "lock")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		mod := &GoModule{GoMod: filepath.Join(dir, "go.mod")}
		switch filepath.Base(dir) {
		case "testrun":
			return fakeGoList(dir, tags, tests, patterns...)
		case "learn":
			return []GoPackage{{ImportPath: "learn", Dir: dir, Module: mod, GoFiles: []string{"main.go"}}}, nil
		}
		it := filepath.Join(lockDir, "integration")
		return []GoPackage{
			{ImportPath: "lock/dep", Dir: filepath.Join(lockDir, "dep"), Module: mod, GoFiles: []string{"dep.go"}},
			{ImportPath: "lock/integration [lock/integration.test]", Dir: it, Module: mod, GoFiles: []string{"a_test.go"}},
			{ImportPath: "lock/integration.test", Dir: it, Module: mod, Deps: []string{"lock/dep", "lock/integration [lock/integration.test]"}},
		}, nil
	}
	s := roster.Suite{Name: "lock", Kind: roster.GoModule, Path: "lock", IntegrationTags: "integration", IntegrationPackages: "./integration",
		Programs: map[string][]string{"integration": {"learn"}},
		Reuse:    &roster.Reuse{Units: map[string][]string{"integration[integration]": {"prompts/"}}}}
	u := suites.Units{Splits: []suites.Split{{Group: "lock:integration[integration]", Suite: "lock", Package: "integration", Tags: "integration",
		Chunk: specChunk}}}
	return s, u
}

func TestAnIntegrationPassIsKeyedOnWhatItsBuildsCompileAndWhatItReads(t *testing.T) {
	tests := []struct {
		name string
		// edit is the file written after the recorded pass, module-relative.
		edit    string
		ignored Ignored
		reused  bool
	}{
		{name: "nothing changed", reused: true},
		{name: "a dependency's test file", edit: "/lock/dep/dep_test.go", reused: true},
		{name: "a dependency's prose", edit: "/lock/dep/AGENTS.md", reused: true},
		{name: "a file added beside a dependency that no build compiles", edit: "/lock/dep/notes.txt", reused: true},
		{name: "the integration package's own prose", edit: "/lock/integration/AGENTS.md", reused: true},
		{name: "a program's test file", edit: "/learn/main_test.go", reused: true},
		{name: "the runner's test file", edit: "/testrun/internal/confine/confine_test.go", reused: true},
		{name: "a linked package's source", edit: "/lock/dep/dep.go"},
		{name: "the integration package's test source", edit: "/lock/integration/a_test.go"},
		{name: "the integration package's testdata", edit: "/lock/integration/testdata/c.json"},
		{name: "a program's source", edit: "/learn/main.go"},
		{name: "how the runner plans", edit: "/testrun/main.go", reused: true},
		{name: "how the runner confines", edit: "/testrun/internal/confine/confine.go"},
		{name: "a module's go.mod", edit: "/lock/go.mod"},
		{name: "a declared data file", edit: "/prompts/p.md"},
		{name: "ignored build output among the declared data", edit: "/prompts/out.bin",
			ignored: Ignored{"prompts/out.bin"}, reused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := integrationFixture(t, &f)
			f.d.Ignored = tt.ignored
			f.d.ListIgnored = func() (Ignored, error) { return tt.ignored, nil }
			f.record(t, Reusing, run.Passed, f.decide(t, Reusing, s, u))
			if tt.edit != "" {
				// A go.mod is still read for its module path.
				body := "changed"
				if strings.HasSuffix(tt.edit, "go.mod") {
					body = "module lock\n\ngo 1.24"
				}
				write(t, f.d.Repo, strings.TrimPrefix(tt.edit, "/"), body)
			}

			// Act
			v := f.decide(t, Reusing, s, u)

			// Assert
			if got := v.Units[0]; (got.Reused != nil) != tt.reused {
				t.Fatalf("reused = %v, want %v (why %s)", got.Reused != nil, tt.reused, got.Why)
			}
		})
	}
}

func TestAnIntegrationPassCannotReadAFileNoBuildCompiles(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s, u := integrationFixture(t, &f)

	// Act
	su, err := derive(f.d, s, u, true)

	// Assert: what the unit's profile is written from places none of them, so
	// a test that reads one fails.
	if err != nil {
		t.Fatal(err)
	}
	set := unitsByName(su)["integration[integration]"].Set
	if !slices.Contains(set.Dirs(), "lock/integration") {
		t.Errorf("Dirs = %v, want the tested package's directory, its binary's working directory", set.Dirs())
	}
	for _, p := range []string{"/lock/dep/dep_test.go", "/lock/dep/AGENTS.md", "/learn/main_test.go"} {
		if set.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("the integration pass may read %s", p)
		}
	}
}

func TestDeriveGoFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture, s *roster.Suite, u *suites.Units)
		want    string
	}{
		{"a spec of no known kind", func(_ *fixture, _ *roster.Suite, u *suites.Units) {
			u.Atomic = append(u.Atomic, spec("lock:mystery"))
		}, "is no package's, vet's or build's"},
		{"a group of another suite", func(_ *fixture, _ *roster.Suite, u *suites.Units) {
			u.Splits[0].Group = "other:."
		}, "no package group of lock"},
		{"a listing without the test binary", func(f *fixture, _ *roster.Suite, _ *suites.Units) {
			f.d.GoList = func(dir, tags string, _ bool, patterns ...string) ([]GoPackage, error) {
				return fakeGoList(dir, tags, false, patterns...)
			}
		}, "holds no test binary lock.test"},
		{"a program the roster does not declare", func(_ *fixture, s *roster.Suite, _ *suites.Units) {
			s.Programs = map[string][]string{".": {"nope"}}
		}, `runs the program "nope"`},
		{"a declared unit the suite does not have", func(_ *fixture, s *roster.Suite, _ *suites.Units) {
			s.Reuse = &roster.Reuse{Units: map[string][]string{"gone": {"prompts/"}}}
		}, "names gone, which is no unit of the suite"},
		{"a listing that fails", func(f *fixture, _ *roster.Suite, _ *suites.Units) {
			f.d.GoList = func(string, string, bool, ...string) ([]GoPackage, error) { return nil, errors.New("go list broke") }
		}, "go list broke"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := lockSuite, lockUnits()
			tt.arrange(&f, &s, &u)

			// Act
			_, err := derive(f.d, s, u, true)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestATargetedDerivationDoesNotCheckTheDeclaredUnits(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lockSuite
	s.Reuse = &roster.Reuse{Units: map[string][]string{"elsewhere": {"prompts/"}}}

	// Act
	_, err := derive(f.d, s, lockUnits(), false)

	// Assert
	if err != nil {
		t.Fatalf("err = %v, want a narrowed suite's missing units allowed", err)
	}
}

func TestGoGroupUnit(t *testing.T) {
	tests := []struct {
		group, name, rel, tags string
		wantErr                bool
	}{
		{group: "daemon:internal/merge", name: "internal/merge", rel: "internal/merge"},
		{group: "daemon:integration[integration]", name: "integration[integration]", rel: "integration", tags: "integration"},
		{group: "daemon:.", name: ".", rel: "."},
		{group: "sidecar:x", wantErr: true},
		{group: "daemon:", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.group, func(t *testing.T) {
			// Act
			name, rel, tags, err := goGroupUnit("daemon", tt.group)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if !tt.wantErr && (name != tt.name || rel != tt.rel || tags != tt.tags) {
				t.Fatalf("goGroupUnit = %q %q %q, want %q %q %q", name, rel, tags, tt.name, tt.rel, tt.tags)
			}
		})
	}
}

// webFixture adds a vitest package web/ to f's checkout: two test files
// importing their own sources, a config naming a setup file, an integration
// build whose script and bundle entry import what they compile, and the
// runner's reporter.
func webFixture(t *testing.T, f fixture) roster.Suite {
	t.Helper()
	for p, body := range map[string]string{
		"/web/package.json":                     "{}",
		"/web/vitest.config.ts":                 `import { a } from "./alias.ts"; export default { test: { setupFiles: ["./test/setup.ts"], globalSetup: "./test/global.ts" } }`,
		"/web/test/global.ts":                   "export default () => {}",
		"/web/vitest.integration.config.ts":     `import base from "./vitest.config"; export default base`,
		"/web/alias.ts":                         "export const a = 1",
		"/web/test/setup.ts":                    `import "../src/dom";`,
		"/web/src/dom.ts":                       "export {}",
		"/web/src/a.ts":                         "export const a = 1",
		"/web/src/b.ts":                         "export const b = 1",
		"/web/test/a.test.ts":                   `import { a } from "../src/a.js";`,
		"/web/test/b.test.ts":                   `import { b } from "../src/b";`,
		"/web/test/integration/i.test.ts":       `import { a } from "../../src/a";`,
		"/testrun/vitest/items-reporter.mjs":    "r",
		"/web/node_modules/dep/index.js":        "x",
		"/web/test/integration/fixture.json":    "{}",
		"/web/test/integration/unimported.json": "{}",
		"/web/build.mjs":                        `import { opts } from "./build-options.mjs";`,
		"/web/build-options.mjs":                "export const opts = {}",
		"/web/src/main.ts":                      `import "./engine.ts";`,
		"/web/src/engine.ts":                    "export {}",
	} {
		write(t, f.d.Repo, strings.TrimPrefix(p, "/"), body)
	}
	return roster.Suite{Name: "web", Kind: roster.Vitest, Path: "web", IntegrationConfig: "vitest.integration.config.ts",
		IntegrationBuild: []string{"npm", "run", "build"}, IntegrationEntries: []string{"build.mjs", "src/main.ts"},
		Reuse: &roster.Reuse{Generated: []string{"web/node_modules/"}, Units: map[string][]string{"test/integration/i.test.ts": {"web/test/integration/fixture.json"}}}}
}

func webUnits() suites.Units {
	// Each file is a batch of its own, named by the file (suites.BatchFiles
	// for files the roster never reuses), so each unit is one file's.
	split := func(g, file string) suites.Split {
		return suites.Split{Group: g, Items: []string{file}, Chunk: specChunk}
	}
	integration := split("web[integration]/test/integration/i.test.ts", "test/integration/i.test.ts")
	integration.Chunk = func(id string, _ []string) run.Spec {
		sp := spec(id)
		sp.Argv = append(sp.Argv, "--config", "vitest.integration.config.ts")
		return sp
	}
	return suites.Units{
		Atomic: []run.Spec{spec("web:typecheck"), spec("web:knip"), spec("web:lint"), spec("web:integration-build")},
		Splits: []suites.Split{split("web/test/a.test.ts", "test/a.test.ts"), split("web/test/b.test.ts", "test/b.test.ts"), integration},
	}
}

// webBatchUnits is webUnits with test/a.test.ts and test/b.test.ts in one
// batch, "both".
func webBatchUnits() suites.Units {
	u := webUnits()
	u.Splits = append([]suites.Split{{Group: "web/both", Items: []string{"test/a.test.ts", "test/b.test.ts"}, Chunk: u.Splits[0].Chunk}}, u.Splits[2:]...)
	return u
}

func TestDeriveVitestKeysABatchOnEveryMembersGraph(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)

	// Act
	su, err := derive(f.d, s, webBatchUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	both, ok := unitsByName(su)["both"]
	if !ok || !slices.Equal(both.Members, []string{"test/a.test.ts", "test/b.test.ts"}) {
		t.Fatalf("units = %+v, want the batch both holding both files", su.Units)
	}
	for _, p := range []string{"test/a.test.ts", "src/a.ts", "test/b.test.ts", "src/b.ts", "vitest.config.ts"} {
		if !both.Set.Contains("web/" + p) {
			t.Errorf("the batch's set does not place %s", p)
		}
	}
}

func TestDeriveVitestKeysEachBatchMemberOnItsOwnGraphAlone(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)

	// Act
	su, err := derive(f.d, s, webBatchUnits(), true)

	// Assert: each member reads its own graph and what the batch shares, and
	// no batch-mate's; its facts name neither its batch nor its mates.
	if err != nil {
		t.Fatal(err)
	}
	both := unitsByName(su)["both"]
	a, b := both.MemberSets["test/a.test.ts"], both.MemberSets["test/b.test.ts"]
	if a == nil || b == nil {
		t.Fatalf("member sets = %v, want one per member", both.MemberSets)
	}
	for _, tc := range []struct {
		set  *confine.InputSet
		has  []string
		lack []string
	}{
		{a, []string{"test/a.test.ts", "src/a.ts", "vitest.config.ts", "src/dom.ts"}, []string{"test/b.test.ts", "src/b.ts"}},
		{b, []string{"test/b.test.ts", "src/b.ts", "vitest.config.ts", "src/dom.ts"}, []string{"test/a.test.ts", "src/a.ts"}},
	} {
		for _, p := range tc.has {
			if !tc.set.Contains("web/" + p) {
				t.Errorf("a member's set does not place %s", p)
			}
		}
		for _, p := range tc.lack {
			if tc.set.Contains("web/" + p) {
				t.Errorf("a member's set places its batch-mate's %s", p)
			}
		}
	}
	for m, desc := range both.MemberDescs {
		if strings.Contains(desc, "both") || strings.Contains(desc, "members=") {
			t.Errorf("%s's facts %q name its batch", m, desc)
		}
	}
}

func TestDeriveVitestKeysABatchMemberOnItsOwnSnapshots(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	write(t, f.d.Repo, "web/test/__snapshots__/a.test.ts.snap", "exports[`a`] = `1`;")

	// Act
	su, err := derive(f.d, s, webBatchUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for m, want := range map[string]bool{"test/a.test.ts": true, "test/b.test.ts": false} {
		if got := unitsByName(su)["both"].MemberSets[m].Contains("web/test/__snapshots__/a.test.ts.snap"); got != want {
			t.Errorf("%s holds a.test.ts's snapshots = %v, want %v", m, got, want)
		}
	}
}

func TestDeriveVitestKeysEachFileOnItsOwnImportGraph(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)

	// Act
	su, err := derive(f.d, s, webUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	a := byName["test/a.test.ts"].Set
	for _, p := range []string{"test/a.test.ts", "src/a.ts", "vitest.config.ts", "alias.ts", "test/setup.ts", "test/global.ts", "src/dom.ts", "package.json"} {
		if !a.Contains("web/" + p) {
			t.Errorf("a.test.ts's set does not place %s", p)
		}
	}
	if !a.Contains("testrun/vitest/items-reporter.mjs") {
		t.Error("a.test.ts's set does not place the runner's reporter")
	}
	if a.Contains("web/src/b.ts") || a.Contains("web/test/b.test.ts") {
		t.Error("a.test.ts's set places another file's graph")
	}
	for _, d := range []string{"web", "web/src", "web/test", "web/test/integration"} {
		if !slices.Contains(a.Dirs(), d) {
			t.Errorf("a.test.ts's set does not list %s, which vitest's discovery walks", d)
		}
	}
	if slices.Contains(a.Dirs(), "web/node_modules") {
		t.Error("a.test.ts's set lists the generated node_modules")
	}
	i := byName["test/integration/i.test.ts"].Set
	for _, p := range []string{"vitest.integration.config.ts", "vitest.config.ts", "test/setup.ts", "test/integration/fixture.json"} {
		if !i.Contains("web/" + p) {
			t.Errorf("the integration file's set does not place %s", p)
		}
	}
	if i.Contains("web/test/integration/unimported.json") {
		t.Error("the integration file's set places what nothing names")
	}
	for _, check := range []string{"typecheck", "knip", "lint"} {
		set := byName[check].Set
		if set == nil || !set.Contains("web/src/b.ts") || !set.Contains("web/test/integration/unimported.json") {
			t.Errorf("the %s does not read the package's whole tree", check)
		}
	}
	if !slices.Equal(su.Infra, []string{"web:integration-build"}) {
		t.Errorf("infra = %v", su.Infra)
	}
	const file, integration = "test/a.test.ts", "test/integration/i.test.ts"
	for name, want := range map[string]bool{file: false, integration: true} {
		if desc := byName[name].MemberDescs[name]; desc == "" || strings.Contains(desc, "vitest.integration.config.ts") != want {
			t.Errorf("%s's facts are %q, want the integration config named = %v", name, desc, want)
		}
	}
}

func TestAVitestUnitIsKeyedOnTheScopeFilesAboveWhatItReads(t *testing.T) {
	// Arrange: a package outside the suite's, whose package.json says how the
	// module a test imports from it resolves, beside an install of its own.
	f := newFixture(t)
	s := webFixture(t, f)
	write(t, f.d.Repo, "gen/package.json", "{}")
	write(t, f.d.Repo, "gen/node_modules/dep/index.js", "x")
	write(t, f.d.Repo, "gen/ts/deep/stub.ts", "export {}")
	write(t, f.d.Repo, "gen/ts/deep/tsconfig.json", "{}")
	write(t, f.d.Repo, ".gitignore", "dist")
	write(t, f.d.Repo, "aside/package.json", "{}")
	write(t, f.d.Repo, "web/test/a.test.ts", `import { a } from "../src/a.js"; import "../../gen/ts/deep/stub";`)
	const input, absent, refused = "an input", "known to be absent", "refused"
	tests := []struct{ file, want string }{
		{"gen/package.json", input},
		{"gen/ts/deep/tsconfig.json", input},
		{".gitignore", input},
		{"gen/ts/package.json", absent},
		{"gen/ts/tsconfig.json", absent},
		{"package.json", absent},
		{"gen/ts/node_modules/.bin/env", absent},
		{"node_modules", absent},
		{"gen/node_modules/dep/index.js", refused},
		{"aside/package.json", refused},
		{"aside/tsconfig.json", refused},
	}

	// Act
	su, err := derive(f.d, s, webUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	for what, set := range map[string]*confine.InputSet{
		"the typecheck": byName["typecheck"].Set, "knip": byName["knip"].Set,
		"a batch": byName["test/a.test.ts"].Set, "a batch's file": byName["test/a.test.ts"].MemberSets["test/a.test.ts"],
	} {
		for _, tc := range tests {
			t.Run(what+" "+tc.file, func(t *testing.T) {
				got := refused
				switch {
				case set.Contains(tc.file):
					got = input
				case set.KnownAbsent(tc.file):
					got = absent
				}
				if got != tc.want {
					t.Errorf("%s is %s, want %s", tc.file, got, tc.want)
				}
			})
		}
	}
}

func TestOnlyASuiteThatRunsNodeLooksForScopeFiles(t *testing.T) {
	tests := []struct {
		name  string
		suite roster.Suite
		want  bool
	}{
		{"a vitest package", roster.Suite{Kind: roster.Vitest, Reuse: &roster.Reuse{}}, true},
		{"the end-to-end suite", roster.Suite{Kind: roster.E2E, Reuse: &roster.Reuse{}}, true},
		{"a script suite with a package's install", roster.Suite{Kind: roster.Script, NpmDeps: "web", Reuse: &roster.Reuse{}}, true},
		{"a script suite that runs a module by its imports", roster.Suite{Kind: roster.Script, Reuse: &roster.Reuse{Imports: []string{"bin/x.mjs"}}}, true},
		{"a script suite", roster.Suite{Kind: roster.Script, Reuse: &roster.Reuse{}}, false},
		{"a Go module", roster.Suite{Kind: roster.GoModule, Reuse: &roster.Reuse{}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := runsNode(tt.suite)

			// Assert
			if got != tt.want {
				t.Fatalf("runsNode = %v, want %v", got, tt.want)
			}
		})
	}
}

// The compiler takes the nearest tsconfig.json above a source, so one added
// beside a file changes how that file compiles.
func TestAScopeFileAddedAboveAFileMovesTheKeysOfWhatReadsIt(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	const reads, other = "test/a.test.ts", "test/b.test.ts"
	write(t, f.d.Repo, "gen/ts/stub.ts", "export {}")
	write(t, f.d.Repo, "web/test/a.test.ts", `import "../../gen/ts/stub";`)
	keys := func() map[string]string {
		su, err := derive(f.d, s, webUnits(), true)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, name := range []string{reads, other} {
			out[name] = mustKey(t, f.d.Repo, unitsByName(su)[name].Set, Facts{}).Digest
		}
		return out
	}
	before := keys()

	// Act
	write(t, f.d.Repo, "gen/ts/tsconfig.json", "{}")
	after := keys()

	// Assert
	if after[reads] == before[reads] {
		t.Error("a tsconfig.json added beside what a test imports left its key as it was")
	}
	if after[other] != before[other] {
		t.Error("a tsconfig.json beside nothing a test reads moved its key")
	}
}

func TestAFileASuiteDeclaresItLooksForIsAnInputOnceItIsThere(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	s.Reuse.Lookups = []string{"main.js", "main.ts"}
	write(t, f.d.Repo, "main.ts", "export {}")

	// Act
	su, err := derive(f.d, s, webUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for name, u := range unitsByName(su) {
		if !u.Set.Contains("main.ts") || u.Set.KnownAbsent("main.ts") {
			t.Errorf("%s: main.ts is there and is not an input", name)
		}
		if u.Set.Contains("main.js") || !u.Set.KnownAbsent("main.js") {
			t.Errorf("%s: main.js is missing and is not known to be absent", name)
		}
	}
}

func TestADeclaredLookupThatCannotBePlacedIsAnError(t *testing.T) {
	tests := []struct{ name, lookup, want string }{
		{"a subtree", "web/src/", "is a subtree"},
		{"a path outside the checkout", "../main.js", "../main.js"},
		{"a path in a directory that may not be searched", "shut/main.js", "shut/main.js"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, "shut/a.ts", "export {}")
			chmod(t, f.d.Repo, "shut", 0)
			t.Cleanup(func() { chmod(t, f.d.Repo, "shut", 0o755) })

			// Act
			err := addDeclared(f.d, confine.NewInputSet(), &roster.Reuse{Lookups: []string{tt.lookup}})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one naming %q", err, tt.want)
			}
		})
	}
}

func TestOnlyWhereNothingIsAtAllIsAPathKnownToBeAbsent(t *testing.T) {
	// Arrange
	root := t.TempDir()
	write(t, root, "a/file", "x")
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "a/dangling")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path string
		want       bool
	}{
		{"nothing there", "a/none", true},
		{"nothing there, nor above it", "b/none", true},
		{"a path through a file", "a/file/none", true},
		{"a file", "a/file", false},
		{"a directory", "a", false},
		{"a link to nothing", "a/dangling", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := confine.NewInputSet()

			// Act
			err := NewImportGraph(root).addIfAbsent(set, tt.path)

			// Assert
			if err != nil || set.KnownAbsent(tt.path) != tt.want {
				t.Fatalf("known to be absent = %v, %v; want %v", set.KnownAbsent(tt.path), err, tt.want)
			}
		})
	}
}

func TestAPathThatCannotBeLookedForIsNotTakenAsAbsent(t *testing.T) {
	// Arrange: a directory that may not be searched.
	root := t.TempDir()
	write(t, root, "shut/a.ts", "export {}")
	chmod(t, root, "shut", 0)
	t.Cleanup(func() { chmod(t, root, "shut", 0o755) })
	set := confine.NewInputSet()

	// Act
	err := NewImportGraph(root).addIfAbsent(set, "shut/node_modules")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "shut/node_modules") || set.KnownAbsent("shut/node_modules") {
		t.Fatalf("err = %v, want the lookup that failed named and nothing placed", err)
	}
}

func TestAScopeFileThatCannotBeLookedForIsAnError(t *testing.T) {
	// Arrange: a directory that may not be searched.
	root := t.TempDir()
	write(t, root, "shut/a.ts", "export {}")
	set := confine.NewInputSet()
	if err := set.AddFile("shut/a.ts"); err != nil {
		t.Fatal(err)
	}
	chmod(t, root, "shut", 0)
	t.Cleanup(func() { chmod(t, root, "shut", 0o755) })

	// Act
	err := addScope(NewImportGraph(root), set)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "shut/package.json") {
		t.Fatalf("err = %v, want the lookup that failed named", err)
	}
}

func TestDeriveVitestKeysEachIntegrationMemberOnWhatItsBuildCompiles(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	compiled := []string{"build.mjs", "build-options.mjs", "src/main.ts", "src/engine.ts"}

	// Act
	su, err := derive(f.d, s, webBatchUnits(), true)

	// Assert: the integration file reads the bundle's entry and the build
	// script by their graphs, which its own imports never reach; the unit
	// files read neither.
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	integration := byName["test/integration/i.test.ts"]
	for _, tc := range []struct {
		name string
		set  *confine.InputSet
		has  bool
	}{
		{"the integration member", integration.MemberSets["test/integration/i.test.ts"], true},
		{"the integration batch", integration.Set, true},
		{"the unit member a.test.ts", byName["both"].MemberSets["test/a.test.ts"], false},
		{"the unit member b.test.ts", byName["both"].MemberSets["test/b.test.ts"], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set == nil {
				t.Fatal("no set")
			}
			for _, p := range compiled {
				if got := tc.set.Contains("web/" + p); got != tc.has {
					t.Errorf("the set places %s = %v, want %v", p, got, tc.has)
				}
			}
		})
	}
}

func TestDeriveVitestFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f fixture, u *suites.Units)
		want    string
		// alone is a failure of the suite, and not of the run.
		alone bool
	}{
		{"a spec of no known kind", func(_ fixture, u *suites.Units) { u.Atomic = append(u.Atomic, spec("web:mystery")) }, "is no file's, typecheck's, knip's, lint's or build's", false},
		{"a group of no batch", func(_ fixture, u *suites.Units) { u.Splits[0].Group = "web" }, "is no batch group of web", false},
		{"one file in two batches", func(_ fixture, u *suites.Units) {
			u.Splits = append(u.Splits, suites.Split{Group: "web[integration]/again", Items: []string{"test/a.test.ts"}, Chunk: specChunk})
		}, "runs test/a.test.ts in two batches", false},
		{"two splits cut into one batch", func(_ fixture, u *suites.Units) {
			u.Splits = append(u.Splits, suites.Split{Group: "web[integration]/test/a.test.ts", Items: []string{"test/c.test.ts"}, Chunk: specChunk})
		}, "cuts two splits into the batch test/a.test.ts", false},
		{"a setup file that is not there", func(f fixture, _ *suites.Units) {
			write(t, f.d.Repo, "web/vitest.config.ts", `export default { test: { setupFiles: ["./test/gone.ts"] } }`)
		}, "names the setup file", true},
		{"an integration entry that is not a file", func(f fixture, _ *suites.Units) {
			if err := os.Remove(filepath.Join(f.d.Repo, "web", "src", "main.ts")); err != nil {
				t.Fatal(err)
			}
		}, "web declares the integration entry src/main.ts, which is not a file", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s := webFixture(t, f)
			u := webUnits()
			tt.arrange(f, &u)

			// Act
			_, err := derive(f.d, s, u, true)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) || FailsItsSuiteAlone(err) != tt.alone {
				t.Fatalf("err = %v, want %q, failing its suite alone = %v", err, tt.want, tt.alone)
			}
		})
	}
}

// lispFixture adds an ERT suite lisp/ to f's checkout: loader.el loading one
// module, the helpers, two test files of which one loads a sibling and the
// fake daemon's helpers and the other reads a generated Go file, the runner's
// driver and the fake daemon.
func lispFixture(t *testing.T, f fixture) roster.Suite {
	t.Helper()
	for p, body := range map[string]string{
		"/lisp/loader.el":                     `(zettel-workspace--load-module "core")`,
		"/lisp/core.el":                       "(provide 'core)",
		"/lisp/test-helpers.el":               `(load (expand-file-name "loader.el"))`,
		"/lisp/test-a.el":                     `(load (expand-file-name "test-helpers.el" dir)) (load "a-fixtures.el") (load "test-integration-helpers.el")`,
		"/lisp/a-fixtures.el":                 "(defvar a 1)",
		"/lisp/test-integration-helpers.el":   "(defvar fake 1)",
		"/lisp/test-b.el":                     `(ert-deftest b () (read "x/v1/x.pb.go"))`,
		"/proto/gen/go/x/v1/x.pb.go":          "package xv1",
		"/lisp/testsupport/fakedaemon/go.mod": "module fakedaemon",
		"/testrun/ert/driver.el":              "d",
	} {
		write(t, f.d.Repo, strings.TrimPrefix(p, "/"), body)
	}
	return roster.Suite{Name: "ert", Kind: roster.ERT, Path: "lisp", Reuse: &roster.Reuse{}}
}

func lispUnits() suites.Units {
	// Each file is a batch of its own, named by the file.
	split := func(g, file string) suites.Split {
		return suites.Split{Group: g, Items: []string{file}, Deps: []string{"ert:fakedaemon"}, Chunk: specChunk}
	}
	return suites.Units{Atomic: []run.Spec{spec("ert:fakedaemon")}, Splits: []suites.Split{split("ert/test-a.el", "test-a.el"), split("ert/test-b.el", "test-b.el")}}
}

func TestDeriveERTKeysABatchOnWhatEveryMemberLoads(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lispFixture(t, f)
	u := lispUnits()
	u.Splits = []suites.Split{{Group: "ert/pooled", Items: []string{"test-a.el", "test-b.el"}, Deps: []string{"ert:fakedaemon"}, Chunk: u.Splits[0].Chunk}}

	// Act
	su, err := derive(f.d, s, u, true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	pooled, ok := unitsByName(su)["pooled"]
	if !ok || !slices.Equal(pooled.Members, []string{"test-a.el", "test-b.el"}) {
		t.Fatalf("units = %+v, want the batch pooled holding both files", su.Units)
	}
	for _, p := range []string{"/lisp/test-a.el", "/lisp/a-fixtures.el", "/lisp/test-b.el"} {
		if !pooled.Set.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("the batch's set does not place %s", p)
		}
	}
}

func TestDeriveERTKeysEachBatchMemberOnWhatItAloneLoads(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lispFixture(t, f)
	u := lispUnits()
	u.Splits = []suites.Split{{Group: "ert/pooled", Items: []string{"test-a.el", "test-b.el"}, Deps: []string{"ert:fakedaemon"}, Chunk: u.Splits[0].Chunk}}

	// Act
	su, err := derive(f.d, s, u, true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	pooled := unitsByName(su)["pooled"]
	a, b := pooled.MemberSets["test-a.el"], pooled.MemberSets["test-b.el"]
	if a == nil || b == nil {
		t.Fatalf("member sets = %v, want one per member", pooled.MemberSets)
	}
	if !a.Contains("lisp/a-fixtures.el") || b.Contains("lisp/a-fixtures.el") {
		t.Fatal("test-a.el's own load belongs to its set alone")
	}
	if !b.Contains("lisp/test-b.el") || a.Contains("lisp/test-b.el") {
		t.Fatal("test-b.el belongs to its own set alone")
	}
	if strings.Contains(pooled.MemberDescs["test-a.el"], "pooled") {
		t.Fatalf("test-a.el's facts %q name its batch", pooled.MemberDescs["test-a.el"])
	}
}

func TestAFileIsKeyedAlikeWhicheverBatchRunsIt(t *testing.T) {
	// Arrange: each file in a batch of its own, and two of them in one.
	f := newFixture(t)
	s := webFixture(t, f)

	// Act
	apart, together := digests(f.decide(t, Reusing, s, webUnits())), digests(f.decide(t, Reusing, s, webBatchUnits()))

	// Assert
	if len(apart) == 0 || !maps.Equal(apart, together) {
		t.Fatalf("apart = %v\ntogether = %v\nwant every file's key the same", apart, together)
	}
}

func TestAnERTFileIsKeyedAlikeWhicheverBatchRunsIt(t *testing.T) {
	// Arrange: test-a.el alone waits for the fake daemon's build, in a batch
	// of its own and beside test-b.el.
	f := newFixture(t)
	s := lispFixture(t, f)
	build, takes := []string{"ert:fakedaemon"}, map[string][]string{"test-a.el": {"ert:fakedaemon"}}
	apart := lispUnits()
	apart.Splits[0].ItemDeps, apart.Splits[1].Deps = takes, nil
	together := lispUnits()
	together.Splits = []suites.Split{{Group: "ert/pooled", Items: []string{"test-a.el", "test-b.el"}, Deps: build, ItemDeps: takes, Chunk: specChunk}}
	anew := lispUnits()
	anew.Atomic[0].Argv = append(slices.Clone(anew.Atomic[0].Argv), "-anew")
	anew.Splits = together.Splits

	// Act
	a, b, c := digests(f.decide(t, Reusing, s, apart)), digests(f.decide(t, Reusing, s, together)), digests(f.decide(t, Reusing, s, anew))

	// Assert
	if len(a) != 2 || !maps.Equal(a, b) {
		t.Errorf("apart = %v\ntogether = %v\nwant each file's key the same", a, b)
	}
	if c["test-a.el"] == b["test-a.el"] || c["test-b.el"] != b["test-b.el"] {
		t.Errorf("the daemon built another way: keys %v, from %v; want test-a.el's moved, which starts it, and test-b.el's as it was", c, b)
	}
}

func TestDeriveERTKeysEachFileOnWhatItLoads(t *testing.T) {
	// Arrange: test-a.el and every file each declare one file they read.
	f := newFixture(t)
	s := lispFixture(t, f)
	write(t, f.d.Repo, "lisp/pins.json", "{}")
	write(t, f.d.Repo, "notes.md", "")
	s.Reuse = &roster.Reuse{Inputs: []string{"notes.md"}, Units: map[string][]string{"test-a.el": {"lisp/pins.json"}}}

	// Act
	su, err := derive(f.d, s, lispUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	byName := unitsByName(su)
	a, b := byName["test-a.el"].Set, byName["test-b.el"].Set
	for _, p := range []string{"/lisp/loader.el", "/lisp/core.el", "/lisp/test-helpers.el", "/lisp/test-a.el", "/lisp/a-fixtures.el", "/lisp/pins.json", "/notes.md", "/testrun/ert/driver.el", "/lisp/testsupport/fakedaemon/go.mod"} {
		if !a.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("test-a.el's set does not place %s", p)
		}
	}
	for _, dir := range []string{"lisp", "."} {
		if slices.Contains(a.Dirs(), dir) || slices.Contains(a.FlatDirs(), dir) || slices.Contains(a.Trees(), dir) {
			t.Errorf("test-a.el's set lists %s, where it only reads files it names, so any file added there would run it again", dir)
		}
	}
	if b.Contains("lisp/test-a.el") || b.Contains("lisp/a-fixtures.el") {
		t.Error("test-b.el's set places what only test-a.el loads")
	}
	if b.Contains("lisp/testsupport/fakedaemon/go.mod") {
		t.Error("test-b.el's set places the fake daemon, which it never starts")
	}
	if got := b.Texts(); !slices.Equal(got, []string{"proto/gen/go/x/v1/x.pb.go"}) || len(a.Texts()) != 0 {
		t.Errorf("texts = %v for test-b.el and %v for test-a.el, want the generated file test-b.el alone names", got, a.Texts())
	}
	if !slices.Equal(su.Infra, []string{"ert:fakedaemon"}) {
		t.Errorf("infra = %v", su.Infra)
	}
}

func TestDeriveERTKeysEveryFileOnWhatTheSharedHelpersRead(t *testing.T) {
	// Arrange: the helpers every file loads start the fake daemon and read a
	// generated file.
	f := newFixture(t)
	s := lispFixture(t, f)
	write(t, f.d.Repo, "lisp/test-helpers.el", `(load "loader.el") (load "test-integration-helpers.el") (read "x/v1/x.pb.go")`)

	// Act
	su, err := derive(f.d, s, lispUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"test-a.el", "test-b.el"} {
		set := unitsByName(su)[name].Set
		if !set.Contains("lisp/testsupport/fakedaemon/go.mod") || !slices.Equal(set.Texts(), []string{"proto/gen/go/x/v1/x.pb.go"}) {
			t.Errorf("%s: fake daemon placed = %v, texts = %v, want both from the helpers", name, set.Contains("lisp/testsupport/fakedaemon/go.mod"), set.Texts())
		}
	}
}

func TestDeriveERTsSharedStartReadsOnlyWhatEveryFileReads(t *testing.T) {
	// Arrange: one file whose own entry declares an input, and an ignored one.
	f := newFixture(t)
	s := lispFixture(t, f)
	write(t, f.d.Repo, "lisp/pins.json", "{}")
	s.Reuse.Units = map[string][]string{"test-a.el": {"lisp/pins.json"}}
	s.Reuse.SourcesOnly = true
	f.d.Ignored = Ignored{"lisp/scratch/"}

	// Act
	su, err := derive(f.d, s, lispUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"lisp/loader.el", "lisp/core.el", "lisp/test-helpers.el", "testrun/ert/driver.el"} {
		if !su.Start.Contains(p) {
			t.Errorf("the start's set does not place %s", p)
		}
	}
	for _, p := range []string{"lisp/pins.json", "lisp/test-a.el", "lisp/a-fixtures.el", "lisp/test-b.el"} {
		if su.Start.Contains(p) {
			t.Errorf("the start's set places %s, which not every file reads", p)
		}
	}
	if !unitsByName(su)["test-a.el"].Set.Contains("lisp/pins.json") {
		t.Fatal("test-a.el does not read its declared input, so this test proves nothing")
	}
	if got := su.Start.Refused(); !slices.Equal(got, []string{"lisp/scratch"}) {
		t.Errorf("the start refuses %v, want what git ignores", got)
	}
}

func TestDecideWritesTheSharedStartsProfile(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lispFixture(t, f)

	// Act
	v := f.decide(t, Reusing, s, lispUnits())

	// Assert
	if filepath.Base(v.StartProfile) != "ert.start.sb" {
		t.Fatalf("the start's profile is %q, want ert.start.sb", v.StartProfile)
	}
	text, err := os.ReadFile(v.StartProfile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "lisp/core.el") || strings.Contains(string(text), "a-fixtures.el") {
		t.Fatalf("the start's profile does not read exactly what every file does:\n%s", text)
	}
}

func TestDeriveERTFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f fixture, u *suites.Units)
		want    string
	}{
		{"a spec of no known kind", func(_ fixture, u *suites.Units) { u.Atomic = append(u.Atomic, spec("ert:mystery")) }, "is no file's or the fake daemon's build"},
		{"a group of no batch", func(_ fixture, u *suites.Units) { u.Splits[0].Group = "ert" }, "is no batch group of ert"},
		{"one file in two batches", func(_ fixture, u *suites.Units) { u.Splits[1].Items = u.Splits[0].Items }, "runs test-a.el in two batches"},
		{"a module loader.el loads that is not there", func(f fixture, _ *suites.Units) {
			write(t, f.d.Repo, "lisp/loader.el", `(zettel-workspace--load-module "gone")`)
		}, "loads the module gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s := lispFixture(t, f)
			u := lispUnits()
			tt.arrange(f, &u)

			// Act
			_, err := derive(f.d, s, u, true)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestTheEnvelopeHoldsEveryUnitsInputs(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lispFixture(t, f)

	// Act
	su, err := derive(f.d, s, lispUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !su.Envelope.Contains("lisp/loader.el") {
		t.Fatal("the envelope does not hold a unit's input")
	}
}

func TestANarrowedEmacsRunListsNoPackageItsFilesDoNotStart(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lispFixture(t, f)
	fake := filepath.Join(f.d.Repo, "lisp", "testsupport", "fakedaemon")
	// test-b.el starts no daemon.
	u := lispUnits()
	u.Splits = u.Splits[1:]
	listed := 0
	list := f.d.GoList
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		if dir == fake {
			listed++
		}
		return list(dir, tags, tests, patterns...)
	}

	// Act
	su, err := derive(f.d, s, u, false)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if su.Envelope != nil || listed != 0 {
		t.Fatalf("envelope derived = %v, fake daemon listed %d times, want neither", su.Envelope != nil, listed)
	}
}

func TestCheckDeclaredUnitsTakesAFileInsideABatchForAUnitOfTheSuite(t *testing.T) {
	tests := []struct {
		name     string
		declared string
		wantErr  bool
	}{
		{name: "a member of a batch", declared: "test/a.test.ts"},
		{name: "the batch itself", declared: "both"},
		{name: "a file no batch holds", declared: "test/gone.test.ts", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := roster.Suite{Name: "web", Reuse: &roster.Reuse{Units: map[string][]string{tt.declared: {"x"}}}}
			units := []Unit{{Suite: "web", Name: "both", Members: []string{"test/a.test.ts", "test/b.test.ts"}}}

			// Act
			err := checkDeclaredUnits(s, units)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("checkDeclaredUnits = %v, want an error %v", err, tt.wantErr)
			}
		})
	}
}

func TestAddVitestGraphPlacesTheTreesAFileWalksThroughImportMetaURL(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"p/test/scan.test.ts": `import { walk } from "./walk"; const SRC = new URL("../src/", import.meta.url);`,
		"p/test/walk.ts":      "",
		"p/src/a.ts":          "",
		"p/src/deep/b.ts":     "",
	})
	graph := NewImportGraph(root)

	// Act
	set, err := addVitestGraph(graph, confine.NewInputSet(), []string{"p/test/scan.test.ts"}, "web", "b1", []string{"test/scan.test.ts"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(set.Trees(), []string{"p/src"}) {
		t.Errorf("Trees = %q, want the walked src/ alone", set.Trees())
	}
	for _, f := range []string{"p/src/a.ts", "p/src/deep/b.ts", "p/test/walk.ts", "p/test/scan.test.ts"} {
		if !set.Contains(f) {
			t.Errorf("the set does not place %s", f)
		}
	}
}

func TestAFileNamingTheCheckoutsRootIsKeyedOnWhatItReadsAlone(t *testing.T) {
	tests := []struct {
		name  string
		edit  string
		moves bool
	}{
		{name: "a file elsewhere in the checkout moves no key", edit: "other/unread.txt"},
		{name: "a module it imports moves the key", edit: "p/src/rules.ts", moves: true},
		{name: "a file it declares moves the key", edit: "rules.md", moves: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{
				"p/test/rules.test.ts": `import { read } from "../src/rules";`,
				"p/src/rules.ts":       `const ROOT = new URL("../..", import.meta.url);`,
				"rules.md":             "be terse",
				"other/unread.txt":     "x",
			})
			set, err := addVitestGraph(NewImportGraph(root), confine.NewInputSet(), []string{"p/test/rules.test.ts"}, "p", "b1", []string{"test/rules.test.ts"})
			if err != nil {
				t.Fatal(err)
			}
			if err := set.AddFile("rules.md"); err != nil {
				t.Fatal(err)
			}
			before := mustKey(t, root, set, Facts{Suite: "p"})
			write(t, root, tt.edit, "// edited")

			// Act
			after := mustKey(t, root, set, Facts{Suite: "p"})

			// Assert
			if moved := before.Digest != after.Digest; moved != tt.moves {
				t.Fatalf("editing %s moved the key = %v, want %v", tt.edit, moved, tt.moves)
			}
		})
	}
}

func TestDeriveGoRefusesWhatGitIgnoresOnlyForASuiteReadingSources(t *testing.T) {
	tests := []struct {
		name        string
		sourcesOnly bool
		want        []string
	}{
		{name: "a suite reading sources alone", sourcesOnly: true, want: []string{"lock/built"}},
		{name: "any other suite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.d.Ignored = Ignored{"lock/built"}
			s := lockSuite
			r := *s.Reuse
			r.SourcesOnly = tt.sourcesOnly
			s.Reuse = &r

			// Act
			su, err := derive(f.d, s, lockUnits(), true)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := unitsByName(su)["."].Set.Refused(); !slices.Equal(got, tt.want) {
				t.Errorf("the unit refuses %v, want %v", got, tt.want)
			}
			if got := su.Envelope.Refused(); !slices.Equal(got, tt.want) {
				t.Errorf("the envelope refuses %v, want %v", got, tt.want)
			}
		})
	}
}

// digests are the keys v decided, a batch's by its files.
func digests(v SuiteVerdict) map[string]string {
	out := map[string]string{}
	for _, u := range v.Units {
		if len(u.Members) == 0 {
			out[u.Name] = u.Key.Digest
		}
		for _, m := range u.Members {
			out[m.File] = m.Key.Digest
		}
	}
	return out
}

func TestARosterEditMovesOnlyTheUnitsItIsAbout(t *testing.T) {
	const declaring = "test/integration/i.test.ts"
	tests := []struct {
		name  string
		edit  func(*roster.Suite)
		moved []string
	}{
		// The typecheck, knip and the lint read what any of the package's files reads.
		{name: "one file's declared input", edit: func(s *roster.Suite) { s.Reuse.Units = map[string][]string{declaring: {"prompts/"}} },
			moved: []string{declaring, "knip", "lint", "typecheck"}},
		{name: "the suite's batch size", edit: func(s *roster.Suite) { s.Batch = &roster.Batching{Max: 7, Min: 3} }},
		{name: "the least number of units it is placed in", edit: func(s *roster.Suite) { s.MinUnits = 4 }},
		{name: "a subtree every unit reads unhashed", edit: func(s *roster.Suite) { s.Reuse.Generated = []string{"web/node_modules/", "web/dist/"} },
			moved: []string{"knip", "lint", declaring, "test/a.test.ts", "test/b.test.ts", "typecheck"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			before := webFixture(t, f)
			after := before
			reuse := *before.Reuse
			after.Reuse = &reuse
			tt.edit(&after)

			// Act
			was, now := digests(f.decide(t, Reusing, before, webUnits())), digests(f.decide(t, Reusing, after, webUnits()))

			// Assert
			var moved []string
			for name := range was {
				if was[name] != now[name] {
					moved = append(moved, name)
				}
			}
			slices.Sort(moved)
			want := slices.Clone(tt.moved)
			slices.Sort(want)
			if !slices.Equal(moved, want) {
				t.Fatalf("moved %v, want %v", moved, want)
			}
		})
	}
}

func TestAUnitStartedAnotherWayIsAnotherKey(t *testing.T) {
	// Arrange: the root package's tests are given another environment, and
	// the module's vet is not.
	f := newFixture(t)
	wider := lockUnits()
	wider.Splits[0].Chunk = func(id string, _ []string) run.Spec {
		sp := spec(id)
		sp.Env = []string{"GOMAXPROCS=4"}
		return sp
	}

	// Act
	was, now := digests(f.decide(t, Reusing, lockSuite, lockUnits())), digests(f.decide(t, Reusing, lockSuite, wider))

	// Assert
	if was["."] == now["."] {
		t.Error("a package run with another environment keeps its key")
	}
	if was["vet"] != now["vet"] {
		t.Error("a unit started as before has another key")
	}
}

func TestAPackageNarrowedToATestIsKeyedAsTheWholePackage(t *testing.T) {
	// Arrange: the gate runs the package's tests and its vet check; the
	// narrowed run holds one test path of it, under the whole plan's
	// invocations.
	f := newFixture(t)
	whole := lockUnits()
	whole.Atomic = append(whole.Atomic, spec("lock:.:vet"))
	plan, err := planned(f.d, lockSuite, whole)
	if err != nil {
		t.Fatal(err)
	}
	narrowed := suites.Units{Atomic: []run.Spec{spec("lock:build")}, Splits: slices.Clone(plan.Splits), Invocations: plan.Invocations}
	narrowed.Splits[0].Group = "lock:./TestA/case"

	// Act
	gate, err := Derive(f.d, lockSuite, plan, true)
	if err != nil {
		t.Fatal(err)
	}
	named, err := Derive(f.d, lockSuite, narrowed, false)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Decide(f.d, gate, Reusing, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decide(f.d, named, Targeted, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if g, w := digests(got)["./TestA/case"], digests(want)["."]; g == "" || g != w {
		t.Fatalf("the narrowed package's key = %q, want the gate's %q", g, w)
	}
}

func TestANarrowedRunListsOnlyThePackagesItRuns(t *testing.T) {
	split := func(rel string) suites.Split {
		return suites.Split{Group: "lock:" + rel, Suite: "lock", Package: rel, Chunk: specChunk}
	}
	tests := []struct {
		name  string
		whole bool
		units suites.Units
		want  []string
	}{
		{name: "one named package", units: suites.Units{Splits: []suites.Split{split("x")}}, want: []string{"./x"}},
		{name: "the module's root package", units: suites.Units{Splits: []suites.Split{split(".")}}, want: []string{"./."}},
		{name: "two named packages are one listing", units: suites.Units{Splits: []suites.Split{split("x"), split(".")}}, want: []string{"./. ./x"}},
		{name: "a module's vet reads every package", units: suites.Units{Splits: []suites.Split{split("x")}, Atomic: []run.Spec{spec("lock:vet")}}, want: []string{"./..."}},
		{name: "a whole run", whole: true, units: suites.Units{Splits: []suites.Split{split("x"), split(".")}}, want: []string{"./..."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, "lock/x/x.go", "package x")
			lockDir := filepath.Join(f.d.Repo, "lock")
			asked := map[string]bool{}
			f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
				pkgs, err := fakeGoList(dir, tags, tests, patterns...)
				if dir == lockDir {
					asked[strings.Join(patterns, " ")] = true
					mod := &GoModule{GoMod: filepath.Join(lockDir, "go.mod")}
					x := filepath.Join(lockDir, "x")
					pkgs = append(pkgs, GoPackage{ImportPath: "lock/x", Dir: x, Module: mod}, GoPackage{ImportPath: "lock/x.test", Dir: x, Module: mod, Deps: []string{"lock/x"}})
				}
				return pkgs, err
			}

			// Act
			su, err := derive(f.d, lockSuite, tt.units, tt.whole)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := sortedKeys(asked); !slices.Equal(got, tt.want) {
				t.Errorf("listed %q, want %q", got, tt.want)
			}
			if (su.Envelope != nil) != tt.whole {
				t.Errorf("envelope derived = %v, want %v", su.Envelope != nil, tt.whole)
			}
		})
	}
}

func TestAUnitThePlanDoesNotSayHowToRunIsAnError(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	_, err := Derive(f.d, lockSuite, lockUnits(), true)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("err = %v, want a unit with no invocation refused", err)
	}
}
