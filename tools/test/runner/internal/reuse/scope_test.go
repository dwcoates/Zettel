package reuse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/roster"
)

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
	write(t, f.d.Repo, "listed/only/data.json", "{}")
	write(t, f.d.Repo, "src/proto/gen/stub.ts", "export {}")
	s.Reuse.Inputs = []string{"listed/only/data.json"}
	write(t, f.d.Repo, "web/test/a.test.ts", `import { a } from "../src/a.js"; import "../../gen/ts/deep/stub"; import "../../src/proto/gen/stub";`)
	const input, absent, refused = "an input", "known to be absent", "refused"
	tests := []struct{ file, want string }{
		{"gen/package.json", input},
		{"gen/ts/deep/tsconfig.json", input},
		{"gen/ts/package.json", absent},
		{"gen/ts/tsconfig.json", absent},
		{"src/proto/tsconfig.json", absent},
		{"package.json", absent},
		{"gen/ts/node_modules/.bin/env", absent},
		{"node_modules", absent},
		{"gen/node_modules/dep/index.js", refused},
		{"aside/package.json", refused},
		{"aside/tsconfig.json", refused},
		{"listed/only/tsconfig.json", refused},
		{"src/proto/node_modules/dep/index.js", refused},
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

// npm looks for the package's .npmrc, which decides what an install holds.
func TestABatchIsKeyedOnThePackagesNpmrc(t *testing.T) {
	tests := []struct {
		name          string
		there         bool
		input, absent bool
	}{
		{"one that is there", true, true, false},
		{"none", false, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s := webFixture(t, f)
			if tt.there {
				write(t, f.d.Repo, "web/.npmrc", "omit=dev")
			}

			// Act
			su, err := derive(f.d, s, webUnits(), true)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			set := unitsByName(su)["test/a.test.ts"].Set
			if set.Contains("web/.npmrc") != tt.input || set.KnownAbsent("web/.npmrc") != tt.absent {
				t.Fatalf("an input %v, known to be absent %v; want %v, %v", set.Contains("web/.npmrc"), set.KnownAbsent("web/.npmrc"), tt.input, tt.absent)
			}
		})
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

// Nothing declares an install at the checkout's root, and git ignores it, so no
// listing shows it.
func TestAnUndeclaredInstallThatAppearsMovesTheKey(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	f.d.Ignored = Ignored{"node_modules/"}
	key := func(name string) string {
		su, err := derive(f.d, s, webUnits(), true)
		if err != nil {
			t.Fatal(err)
		}
		k, err := ComputeKeyCached(f.d.Repo, unitsByName(su)[name].Set, Facts{}, f.d.keyEnv(nil))
		if err != nil {
			t.Fatal(err)
		}
		return k.Digest
	}
	for _, name := range []string{"test/a.test.ts", "typecheck", "knip"} {
		t.Run(name, func(t *testing.T) {
			before := key(name)

			// Act
			write(t, f.d.Repo, "node_modules/dep/index.js", "x")
			after := key(name)

			// Assert
			if err := os.RemoveAll(filepath.Join(f.d.Repo, "node_modules")); err != nil {
				t.Fatal(err)
			}
			if before == after {
				t.Error("an install at the checkout's root left the key as it was")
			}
		})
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
			err := addDeclared(f.d, confine.NewInputSet(), roster.Vitest, &roster.Reuse{Lookups: []string{tt.lookup}})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one naming %q", err, tt.want)
			}
		})
	}
}

func TestKnipAloneIsKeyedOnTheGitignoresAboveWhatItReads(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := webFixture(t, f)
	write(t, f.d.Repo, "gen/ts/stub.ts", "export {}")
	write(t, f.d.Repo, "gen/.gitignore", "dist")
	write(t, f.d.Repo, "web/test/a.test.ts", `import "../../gen/ts/stub";`)

	// Act
	su, err := derive(f.d, s, webUnits(), true)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for name, u := range unitsByName(su) {
		if name == "knip" {
			if !u.Set.Contains("gen/.gitignore") || !u.Set.KnownAbsent(".gitignore") {
				t.Error("knip is not keyed on the .gitignore that is there, or may not see that another is not")
			}
			continue
		}
		if u.Set.Contains("gen/.gitignore") || u.Set.KnownAbsent(".gitignore") {
			t.Errorf("%s, which reads no .gitignore, is keyed on them", name)
		}
	}
}

// A suite of one unit is confined to its envelope, so what its node tools look
// for is placed there.
func TestTheEnvelopeOfASuiteThatRunsNodeHoldsItsScope(t *testing.T) {
	tests := []struct {
		name    string
		npmDeps string
		want    bool
	}{
		{"a script suite with a package's install", "web", true},
		{"a script suite without", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, "bin/test-x.sh", "echo x")
			write(t, f.d.Repo, "gen/ts/stub.ts", "export {}")
			write(t, f.d.Repo, "gen/package.json", "{}")
			s := roster.Suite{Name: "x", Kind: roster.Script, Path: "bin/test-x.sh", NpmDeps: tt.npmDeps, Reuse: &roster.Reuse{Inputs: []string{"gen/ts/stub.ts"}}}

			// Act
			set, err := SuiteInputs(f.d, s)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := set.Contains("gen/package.json"); got != tt.want {
				t.Errorf("gen/package.json placed = %v, want %v", got, tt.want)
			}
			if got := set.KnownAbsent("gen/ts/tsconfig.json"); got != tt.want {
				t.Errorf("gen/ts/tsconfig.json known to be absent = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestASuiteWhoseScopeCannotBeLookedForIsAnError(t *testing.T) {
	// Arrange: a directory that may not be searched.
	f := newFixture(t)
	write(t, f.d.Repo, "bin/test-x.sh", "echo x")
	write(t, f.d.Repo, "shut/a.ts", "export {}")
	s := roster.Suite{Name: "x", Kind: roster.Script, Path: "bin/test-x.sh", NpmDeps: "web", Reuse: &roster.Reuse{Inputs: []string{"shut/a.ts"}}}
	chmod(t, f.d.Repo, "shut", 0)
	t.Cleanup(func() { chmod(t, f.d.Repo, "shut", 0o755) })

	// Act
	_, err := SuiteInputs(f.d, s)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "x's scope") || !strings.Contains(err.Error(), "shut/package.json") {
		t.Fatalf("err = %v, want the suite and the lookup that failed named", err)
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
		absent     bool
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
			err := NewImportGraph(root).addLookup(set, tt.path)

			// Assert
			if err != nil || set.KnownAbsent(tt.path) != tt.absent || set.Contains(tt.path) == tt.absent {
				t.Fatalf("absent %v, an input %v, %v; want absent %v", set.KnownAbsent(tt.path), set.Contains(tt.path), err, tt.absent)
			}
		})
	}
}
