package roster

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/testdir"
)

func TestNamesAreUniqueAndInRosterOrder(t *testing.T) {
	// Act
	names := Names()

	// Assert
	seen := map[string]bool{}
	for i, n := range names {
		if seen[n] {
			t.Fatalf("suite %q is listed twice", n)
		}
		seen[n] = true
		if Suites[i].Name != n {
			t.Fatalf("Names()[%d] = %q, want roster order", i, n)
		}
	}
}

func TestLookup(t *testing.T) {
	tests := []struct {
		name   string
		wantOK bool
	}{
		{"ert", true},
		{"e2e", true},
		{"nope", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			s, ok := Lookup(tt.name)

			// Assert
			if ok != tt.wantOK || (ok && s.Name != tt.name) {
				t.Fatalf("Lookup(%q) = %+v, %v", tt.name, s, ok)
			}
		})
	}
}

// A suite's own declaration of where its scripts come from is what makes a
// script change select it (2026-12-24: thirteen harnesses without the Harness
// mark were run by no change to the scripts they test).
func TestTheSuitesAScriptDirectorySelectsAreTheOnesDeclaringIt(t *testing.T) {
	tests := []struct {
		name   string
		suites []string
		has    []string
		hasNot []string
	}{
		{name: "tools/", suites: Harnesses(),
			has: []string{"home-lib-harness", "shellcheck", "workspace-cli-harness", "workspace-open-cli-harness",
				"install-harness", "metrics-skill-harness", "gns-auth-renew-skill-harness", "doctor-harness", "bounce-harness",
				"log-discovery-harness", "second-install-harness", "precommit-harness", "safe-test-run-harness",
				"merge-queue-hook-harness", "release-tag-hook-harness"},
			hasNot: []string{"daemon", "e2e", "proto"}},
		{name: ".githooks/", suites: ScriptReaders(".githooks/"),
			has:    []string{"precommit-harness", "install-harness", "push-release-harness"},
			hasNot: []string{"home-lib-harness", "shellcheck"}},
		{name: ".claude/", suites: ScriptReaders(".claude/"),
			has:    []string{"safe-test-run-harness", "worktrees-lib-harness"},
			hasNot: []string{"home-lib-harness", "shellcheck"}},
		{name: "a directory no script comes from", suites: ScriptReaders("src/webapp/"), hasNot: []string{"webapp"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, name := range tt.has {
				if !slices.Contains(tt.suites, name) {
					t.Errorf("%s is missing from %v", name, tt.suites)
				}
			}
			for _, name := range tt.hasNot {
				if slices.Contains(tt.suites, name) {
					t.Errorf("%s is among %v", name, tt.suites)
				}
			}
		})
	}
}

func TestEveryHarnessTestsAScriptOfTheModule(t *testing.T) {
	// Arrange / Act
	names := Harnesses()

	// Assert
	if len(names) == 0 {
		t.Fatal("no suite is marked as a script harness")
	}
	for _, n := range names {
		s, _ := Lookup(n)
		isHarnessKind := s.Kind == Script || s.Kind == SplitScript || s.Kind == SourceCheck
		// A harness runs a tools/ test script, or is a lint gate that reads
		// them (shellcheck): either way a change under tools/ is in its blast
		// radius. So is a harness kept elsewhere whose scripts come from
		// tools/.
		testsScripts := strings.HasPrefix(s.Path, "tools/") || slices.Contains(s.Reuse.Scripts, "tools/")
		lintsScripts := s.Sources != nil && slices.Contains(s.Sources.Dirs, "tools/")
		if !isHarnessKind || !(testsScripts || lintsScripts) {
			t.Errorf("%s is marked a script harness but runs %q", n, s.Path)
		}
	}
}

func TestOnlyScriptSuitesHaveAWidth(t *testing.T) {
	// Every other kind is split into one-core units; a width there would be
	// silently ignored by its unit builder.
	for _, s := range Suites {
		if s.Slots != 0 && s.Kind != Script {
			t.Errorf("suite %s has width %d but is not a Script suite", s.Name, s.Slots)
		}
	}
}

func TestTestParallelNamesOnlyGoSuitesAtMoreThanOne(t *testing.T) {
	for _, s := range Suites {
		for pkg, par := range s.TestParallel {
			// Assert
			if s.Kind != GoModule && s.Kind != E2E {
				t.Errorf("%s names package %q in TestParallel, but only Go suites run -test.parallel", s.Name, pkg)
			}
			if par.Tests < 2 {
				t.Errorf("%s TestParallel[%q].Tests = %d; a package overlaps at least two tests or is not named", s.Name, pkg, par.Tests)
			}
			if par.Slots < 1 {
				t.Errorf("%s TestParallel[%q].Slots = %d; a chunk holds at least one core", s.Name, pkg, par.Slots)
			}
		}
	}
}

func TestTheWaitBoundPackagesOverlapTheirTests(t *testing.T) {
	want := map[string]string{"daemon": "integration", "sidecar": "integration", "e2e": "."}
	for _, s := range Suites {
		pkg, named := want[s.Name]
		if !named {
			continue
		}
		// Assert
		if s.TestParallel[pkg].Tests < 2 {
			t.Errorf("%s TestParallel[%q].Tests = %d, want its wait-bound tests overlapped", s.Name, pkg, s.TestParallel[pkg].Tests)
		}
	}
}

// The widths the chunks hold, as measured (Suite.TestParallel's comment):
// the host's core budget counts them, so a chunk narrower than what it uses
// spends cores the budget never gave it.
func TestTheOverlappedPackagesHoldTheirMeasuredWidths(t *testing.T) {
	want := map[string]map[string]int{
		"daemon":  {"integration": 2},
		"sidecar": {"integration": 2},
		"e2e":     {".": 2},
	}
	for _, s := range Suites {
		for pkg, slots := range want[s.Name] {
			// Assert
			if got := s.TestParallel[pkg].Slots; got != slots {
				t.Errorf("%s TestParallel[%q].Slots = %d, want %d", s.Name, pkg, got, slots)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name, path, want string
	}{
		{"a file", "src/daemon/go.mod", "/r/src/daemon/go.mod"},
		{"a hidden directory's file", ".githooks/pre-commit", "/r/.githooks/pre-commit"},
		{"a subtree keeps no trailing slash", "prompts/", "/r/prompts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Resolve("/r", tt.path)

			// Assert
			if got != tt.want {
				t.Fatalf("Resolve(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// TestRosterPathsResolveOnlyThroughResolve fails a runner file that reads the
// leading-"/" convention itself: every reading goes through Resolve.
func TestRosterPathsResolveOnlyThroughResolve(t *testing.T) {
	// Arrange
	var offenders []string

	// Act
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || filepath.Base(p) == "roster.go" {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), `HasPrefix(p, "/")`) || strings.Contains(string(body), `HasPrefix(s.Path, "/")`) {
			offenders = append(offenders, p)
		}
		return nil
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("these files read the roster's path convention themselves; call roster.Resolve: %v", offenders)
	}
}

func TestCoverageSystemsAreGoOrVitestSuites(t *testing.T) {
	for _, name := range CoverageSystems {
		s, ok := Lookup(name)
		if !ok {
			t.Errorf("coverage system %q is no roster suite", name)
			continue
		}
		if s.Kind != GoModule && s.Kind != Vitest {
			t.Errorf("coverage system %q is a %v suite; only Go modules and vitest packages have statement coverage", name, s.Kind)
		}
	}
}

func TestEveryProgramLinkNamesOneTarget(t *testing.T) {
	for _, p := range Programs {
		for _, l := range p.Links {
			t.Run(p.Name+" "+l.Var, func(t *testing.T) {
				// Assert
				if (l.Program == "") == (l.Value == "") {
					t.Errorf("link %+v names both a program and a value, or neither", l)
				}
				if _, ok := LookupProgram(l.Program); l.Program != "" && !ok {
					t.Errorf("link %+v names a program the roster does not hold", l)
				}
			})
		}
	}
}

func TestProgramLinkFlag(t *testing.T) {
	tests := []struct {
		name string
		link ProgramLink
		want string
	}{
		{"a program is its path in the run's programs", ProgramLink{Var: "a/b.c", Program: "git"}, "-X a/b.c=/programs/git"},
		{"a value is taken as it stands", ProgramLink{Var: "a/b.c", Value: "stand-in"}, "-X a/b.c=stand-in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.link.Flag("/programs")

			// Assert
			if got != tt.want {
				t.Fatalf("Flag = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAProgramBuiltFromAnIntegrationDirectoryIsAFake(t *testing.T) {
	// The fakes live beside the integration suites that run them; a system
	// under test never does. Either way round, a mismatch would instrument a
	// fake into a system's coverage or leave a system uninstrumented.
	for _, p := range Programs {
		underIntegration := strings.Contains(p.Package, "/integration/")
		if underIntegration != p.Fake {
			t.Errorf("program %s (package %s): Fake = %t, but it is built from an integration directory: %t", p.Name, p.Package, p.Fake, underIntegration)
		}
	}
}

func TestEverySuiteThatReadsTheScenarioGoldensDeclaresThem(t *testing.T) {
	// A keyed suite runs confined to its declared inputs, and its reuse key is
	// taken over them: a suite reading the goldens undeclared is refused the
	// read, and a golden change would not rerun it.
	for _, name := range []string{"daemon", "sidecar"} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			s, ok := Lookup(name)

			// Assert
			if !ok || s.Reuse == nil {
				t.Fatalf("%s declares no Reuse", name)
			}
			declared := slices.Contains(s.Reuse.Inputs, "tests/testdata/scenario-goldens/")
			for _, paths := range s.Reuse.Units {
				declared = declared || slices.Contains(paths, "tests/testdata/scenario-goldens/")
			}
			if !declared {
				t.Fatalf("%s's inputs = %+v, want tests/testdata/scenario-goldens/ among them, for the suite or one of its units", name, s.Reuse)
			}
		})
	}
}

// TestNoSuiteHashesTheBuiltWebappDistItDoesNotRead pins that a suite whose
// keyed tree covers src/webapp/ but which reads no built dist declares the dist
// generated: a dist rebuilt after keying (2026-10-16, by the run itself) made
// a hashed dist refuse the suite's green record.
func TestNoSuiteHashesTheBuiltWebappDistItDoesNotRead(t *testing.T) {
	for _, s := range Suites {
		if s.Reuse == nil {
			continue
		}
		covers := s.Path == "src/webapp"
		for _, in := range s.Reuse.Inputs {
			covers = covers || in == "src/webapp/"
		}
		if !covers {
			continue
		}
		t.Run(s.Name, func(t *testing.T) {
			// Act
			generated := false
			for _, g := range s.Reuse.Generated {
				generated = generated || g == "src/webapp/dist/"
			}

			// Assert
			if !generated {
				t.Fatalf("%s hashes src/webapp/ but does not declare src/webapp/dist/ generated", s.Name)
			}
		})
	}
}

// TestNoUnitIsWiderThanTheGovernorsFirstUnit keeps every unit startable: for
// a waiter whose width it cannot read from the ledger (a run of an earlier
// testrun), the CPU governor lets the widest unit's seats go
// (cores.FirstUnitSeats), so a wider unit would wait there for good, and
// every unit behind it with it.
func TestNoUnitIsWiderThanTheGovernorsFirstUnit(t *testing.T) {
	for _, s := range Suites {
		t.Run(s.Name, func(t *testing.T) {
			// Assert
			if s.Slots > cores.FirstUnitSeats {
				t.Fatalf("suite %s holds %d slots, more than the governor's first unit (%d)", s.Name, s.Slots, cores.FirstUnitSeats)
			}
			for pkg, p := range s.TestParallel {
				if p.Slots > cores.FirstUnitSeats {
					t.Fatalf("suite %s package %s holds %d slots a chunk, more than the governor's first unit (%d)", s.Name, pkg, p.Slots, cores.FirstUnitSeats)
				}
			}
		})
	}
}

func TestCheck(t *testing.T) {
	elisp := &Sources{Dirs: []string{"src/emacs/lisp/"}, Language: Elisp}
	tests := []struct {
		name  string
		suite Suite
		want  string
	}{
		{"a suite declaring its inputs", Suite{Name: "s", Reuse: &Reuse{}}, ""},
		{"a suite never reused with a reason", Suite{Name: "s", NeverReused: "it measures"}, ""},
		{"a suite declaring nothing", Suite{Name: "s"}, "s declares no Reuse and no NeverReused reason"},
		{"a blank reason", Suite{Name: "s", NeverReused: "  "}, "s declares no Reuse and no NeverReused reason"},
		{"both", Suite{Name: "s", Reuse: &Reuse{}, NeverReused: "x"}, "s declares both Reuse and NeverReused"},
		{"a never-reused unit without a reason", Suite{Name: "s", Reuse: &Reuse{Never: map[string]string{"u": ""}}}, `never reused without a reason`},
		{"a unit both declared and never reused", Suite{Name: "s", Reuse: &Reuse{Units: map[string][]string{"u": {"x/"}}, Never: map[string]string{"u": "why"}}},
			`both declares its unit "u"'s inputs and names it never reused`},
		{"a script suite reading a package's npm deps", Suite{Name: "s", Kind: Script, Reuse: &Reuse{}, NpmDeps: "pkg"}, ""},
		{"npm deps on a suite that is not a script", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{}, NpmDeps: "pkg"},
			"s declares NpmDeps, which only a Script suite may"},
		{"a vitest suite's own batching", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, Batch: &Batching{Max: 24, Min: 6}}, ""},
		{"an ERT suite's own batching", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, Batch: &Batching{Max: 1, Min: 1}}, ""},
		{"a script's kept directory", Suite{Name: "s", Kind: Script, Reuse: &Reuse{}, Keeps: "test-x"}, ""},
		{"a kept directory on a suite that is never told it", Suite{Name: "s", Kind: SplitScript, Reuse: &Reuse{}, Keeps: "test-x"},
			"s declares Keeps, which only a Script suite is told"},
		{"a kept directory outside Zettel's home", Suite{Name: "s", Kind: Script, Reuse: &Reuse{}, Keeps: "../x"},
			`s declares Keeps "../x", which is no directory name`},
		{"a kept directory that is the home's parent", Suite{Name: "s", Kind: Script, Reuse: &Reuse{}, Keeps: ".."},
			`s declares Keeps "..", which is no directory name`},
		{"a split harness's least units", Suite{Name: "s", Kind: SplitScript, Reuse: &Reuse{}, MinUnits: 2}, ""},
		{"least units on a suite whose groups are not placed", Suite{Name: "s", Kind: Script, Reuse: &Reuse{}, MinUnits: 2},
			"s declares MinUnits, but only a SplitScript's groups are placed in units"},
		{"least units that are no floor", Suite{Name: "s", Kind: SplitScript, Reuse: &Reuse{}, MinUnits: 1},
			"s declares MinUnits 1: a floor is at least 2 units"},
		{"negative least units", Suite{Name: "s", Kind: SplitScript, Reuse: &Reuse{}, MinUnits: -1},
			"s declares MinUnits -1: a floor is at least 2 units"},
		{"a batching on a suite that is not batched", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{}, Batch: &Batching{Max: 24, Min: 6}},
			"s declares a Batch, but only a vitest or ERT suite's files are batched together"},
		{"a batching on a source check", Suite{Name: "s", Kind: SourceCheck, Sources: elisp, Reuse: &Reuse{}, Batch: &Batching{Max: 24, Min: 6}},
			"s declares a Batch, but only a vitest or ERT suite's files are batched together"},
		{"a batching whose max is below one", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, Batch: &Batching{Max: 0, Min: 1}},
			"s declares Batch max 0 min 1"},
		{"a batching whose min is below one", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, Batch: &Batching{Max: 4, Min: 0}},
			"s declares Batch max 4 min 0"},
		{"a batching whose min is above its max", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, Batch: &Batching{Max: 4, Min: 5}},
			"min no more than max"},
		{"a Go suite reading sources alone", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{SourcesOnly: true}}, ""},
		{"a whole-suite unit's imports", Suite{Name: "s", Kind: E2E, Reuse: &Reuse{Imports: []string{"web/test/"}}}, ""},
		{"imports on a suite of many units", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{Imports: []string{"web/test/"}}},
			"s declares Imports, which only a suite that is one unit reads"},
		{"Markdown every unit reads as data", Suite{Name: "s", Kind: E2E, Reuse: &Reuse{Markdown: map[string][]string{"": {"prompts/"}}}}, ""},
		{"Markdown one unit reads as data", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{Markdown: map[string][]string{"u": {"prompts/"}}}}, ""},
		{"Markdown that is no directory", Suite{Name: "s", Kind: Script, Reuse: &Reuse{Markdown: map[string][]string{"": {"docs/a.md"}}}},
			`s declares the Markdown of "docs/a.md", which is no directory`},
		{"Markdown of a unit without a directory", Suite{Name: "s", Kind: Script, Reuse: &Reuse{Markdown: map[string][]string{"": {}}}},
			`s declares Markdown of its unit "" without a directory`},
		{"Markdown of a unit a script suite has not", Suite{Name: "s", Kind: Script, Reuse: &Reuse{Markdown: map[string][]string{"u": {"prompts/"}}}},
			`s declares the Markdown of the unit "u", but it is one unit, named ""`},
		{"Markdown of a unit never reused", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{Markdown: map[string][]string{"u": {"prompts/"}}, Never: map[string]string{"u": "why"}}},
			`s declares the Markdown of its unit "u", which is never reused`},
		{"Markdown named twice", Suite{Name: "s", Kind: Script, Reuse: &Reuse{Markdown: map[string][]string{"": {"prompts/", "prompts/"}}}},
			`s declares the Markdown of "prompts/" for its unit "" twice`},
		{"Markdown named for every unit and again for one", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{Markdown: map[string][]string{"": {"prompts/"}, "u": {"prompts/"}}}},
			`s declares the Markdown of "prompts/" for its unit "u" twice`},
		{"a source check of no sources", Suite{Name: "s", Kind: SourceCheck, Reuse: &Reuse{}}, "s is a source check that declares no Sources"},
		{"a source check of no directory", Suite{Name: "s", Kind: SourceCheck, Sources: &Sources{Language: Shell}, Reuse: &Reuse{}}, "s is a source check that declares no Sources"},
		{"a source directory not ended by a slash", Suite{Name: "s", Kind: SourceCheck, Sources: &Sources{Dirs: []string{"bin"}, Language: Shell}, Reuse: &Reuse{}},
			`s declares the source directory "bin", which does not end in "/"`},
		{"sources in no language", Suite{Name: "s", Kind: SourceCheck, Sources: &Sources{Dirs: []string{"bin/"}}, Reuse: &Reuse{}},
			"s declares sources in the unknown language 0"},
		{"sources on a suite that checks none", Suite{Name: "s", Kind: Script, Sources: elisp, Reuse: &Reuse{}}, "s declares Sources, which only a source check has"},
		{"a suite of another kind reading sources alone", Suite{Name: "s", Kind: E2E, Reuse: &Reuse{SourcesOnly: true}},
			"s declares SourcesOnly, but only a Go suite's tests are told what git ignores"},
		{"an ERT suite's own files", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, ERTFiles: "test-rules-*.el"}, ""},
		{"own files on a suite that is not ERT", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, ERTFiles: "test-rules-*.el"},
			"s declares ERTFiles, but only an ERT suite's files are chosen by a glob"},
		{"own files that are no glob", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, ERTFiles: "test-[rules"},
			`s declares ERTFiles "test-[rules", which is no glob`},
		{"a vitest suite's own config", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}, ""},
		{"the package's lint on a suite with its own config", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/", Lint: true}, ""},
		{"the package's lint on an ordinary suite", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, Lint: true},
			"s declares Lint, but only a vitest suite with its own config runs the package's lint"},
		{"an own config on a suite that is not vitest", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"},
			"s declares VitestConfig or VitestDir, but only a vitest suite runs a vitest config"},
		{"an own config without its directory", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "vitest.rules.config.ts"},
			`s declares only one of VitestConfig "vitest.rules.config.ts" and VitestDir ""`},
		{"an own directory without its config", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestDir: "rules/"},
			`s declares only one of VitestConfig "" and VitestDir "rules/"`},
		{"an own directory not ended by a slash", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "c.ts", VitestDir: "rules"},
			`s declares VitestDir "rules", which is no "/"-ended directory inside its Path`},
		{"an own directory outside the package", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "c.ts", VitestDir: "../rules/"},
			`s declares VitestDir "../rules/", which is no "/"-ended directory inside its Path`},
		{"an own directory from the root", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "c.ts", VitestDir: "/rules/"},
			`s declares VitestDir "/rules/", which is no "/"-ended directory inside its Path`},
		{"an own config beside an integration config", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, VitestConfig: "c.ts", VitestDir: "rules/", IntegrationConfig: "i.ts"},
			"s declares both its own VitestConfig and an IntegrationConfig"},
		{"an integration build with the entries it compiles", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationBuild: []string{"npm", "run", "build"}, IntegrationEntries: []string{"build.mjs", "src/main.ts"}}, ""},
		{"an integration build without its entries", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationBuild: []string{"npm", "run", "build"}},
			"s declares an IntegrationBuild without IntegrationEntries: what the build compiles would be left out of every integration file's key"},
		{"integration entries without a build", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationEntries: []string{"src/main.ts"}},
			`s declares IntegrationEntries ["src/main.ts"] without an IntegrationBuild`},
		{"integration entries on a suite that is not vitest", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationBuild: []string{"make"}, IntegrationEntries: []string{"src/main.ts"}},
			"s declares IntegrationBuild or IntegrationEntries, but only a vitest suite's integration files spawn a build"},
		{"integration entries without an integration config", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{},
			IntegrationBuild: []string{"npm", "run", "build"}, IntegrationEntries: []string{"src/main.ts"}},
			"s declares IntegrationBuild or IntegrationEntries without an IntegrationConfig"},
		{"an integration entry outside the package", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationBuild: []string{"npm", "run", "build"}, IntegrationEntries: []string{"../x.ts"}},
			`s declares the IntegrationEntries entry "../x.ts", which is no file inside its Path`},
		{"an integration entry from the root", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{}, IntegrationConfig: "i.ts",
			IntegrationBuild: []string{"npm", "run", "build"}, IntegrationEntries: []string{"/x.ts"}},
			`s declares the IntegrationEntries entry "/x.ts", which is no file inside its Path`},
		{"a script suite's host fact", Suite{Name: "s", Kind: Script, Reuse: &Reuse{HostFacts: map[string][]HostFact{"": {{Name: "f", Command: []string{"c"}}}}}}, ""},
		{"a Go package's host fact", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{HostFacts: map[string][]HostFact{"u": {{Name: "f", Command: []string{"c"}}}}}}, ""},
		{"a batched suite's host fact", Suite{Name: "s", Kind: Vitest, Reuse: &Reuse{HostFacts: map[string][]HostFact{"u": {{Name: "f", Command: []string{"c"}}}}}},
			"s declares HostFacts, but a batched suite's files are keyed one by one, on no host fact"},
		{"a host fact of a unit a script suite has not", Suite{Name: "s", Kind: Script, Reuse: &Reuse{HostFacts: map[string][]HostFact{"u": {{Name: "f", Command: []string{"c"}}}}}},
			`s declares host facts of the unit "u", but it is one unit, named ""`},
		{"a host fact of a never-reused unit", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{Never: map[string]string{"u": "why"}, HostFacts: map[string][]HostFact{"u": {{Name: "f", Command: []string{"c"}}}}}},
			`s declares host facts of its unit "u", which is never reused`},
		{"a host fact without a name", Suite{Name: "s", Kind: Script, Reuse: &Reuse{HostFacts: map[string][]HostFact{"": {{Name: " ", Command: []string{"c"}}}}}},
			`s declares a host fact of its unit "" without a name`},
		{"a host fact without a command", Suite{Name: "s", Kind: Script, Reuse: &Reuse{HostFacts: map[string][]HostFact{"": {{Name: "f"}}}}},
			`s declares the host fact "f" without the command that prints it`},
		{"two host facts of one name", Suite{Name: "s", Kind: Script, Reuse: &Reuse{HostFacts: map[string][]HostFact{"": {{Name: "f", Command: []string{"c"}}, {Name: "f", Command: []string{"d"}}}}}},
			`s declares the host fact "f" of its unit "" twice`},
		{"a script suite reading the bindings' bytes", Suite{Name: "s", Kind: Script, Reuse: &Reuse{BindingBytes: []string{""}}}, ""},
		{"a batched suite reading the bindings' bytes", Suite{Name: "s", Kind: ERT, Reuse: &Reuse{BindingBytes: []string{"u"}}},
			"s declares BindingBytes, but a batched suite's files are keyed one by one, by the symbols each names"},
		{"a script suite naming another unit's bytes", Suite{Name: "s", Kind: Script, Reuse: &Reuse{BindingBytes: []string{"u"}}},
			`s declares that the unit "u" reads the bindings' bytes, but it is one unit, named ""`},
		{"the bindings' bytes of a never-reused unit", Suite{Name: "s", Kind: GoModule, Reuse: &Reuse{Never: map[string]string{"u": "why"}, BindingBytes: []string{"u"}}},
			`s declares that its unit "u", which is never reused, reads the bindings' bytes`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := Check([]Suite{tt.suite})

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSuiteUnitConfig(t *testing.T) {
	tests := []struct {
		name  string
		suite Suite
		want  string
	}{
		{"a suite with its own config", Suite{Kind: Vitest, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}, "vitest.rules.config.ts"},
		{"a suite with none", Suite{Kind: Vitest}, DefaultVitestConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.suite.UnitConfig()

			// Assert
			if got != tt.want {
				t.Fatalf("UnitConfig() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSuiteOwnsVitestFile(t *testing.T) {
	rules := Suite{Kind: Vitest, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}
	tests := []struct {
		name  string
		suite Suite
		rel   string
		want  bool
	}{
		{"a file in its directory", rules, "rules/styles.rules.test.ts", true},
		{"a file deep in its directory", rules, "rules/feed/cards/paint.rules.test.ts", true},
		{"a file outside its directory", rules, "test/styles.test.ts", false},
		{"a file whose directory only starts with its name", rules, "rules-old/a.test.ts", false},
		{"any file, for a suite with no directory of its own", Suite{Kind: Vitest}, "rules/a.test.ts", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.suite.OwnsVitestFile(tt.rel)

			// Assert
			if got != tt.want {
				t.Fatalf("OwnsVitestFile(%q) = %v, want %v", tt.rel, got, tt.want)
			}
		})
	}
}

func TestTheWebappRulesAreARuleSuiteUnderTheirOwnConfig(t *testing.T) {
	// Act
	s, ok := Lookup("webapp-rules")

	// Assert
	if !ok {
		t.Fatal("the roster has no webapp-rules suite")
	}
	got := []any{s.Kind, s.Path, s.VitestConfig, s.VitestDir, s.Rules, s.Lint, s.NeverReused, s.Batching()}
	want := []any{Vitest, "src/webapp", "vitest.rules.config.ts", "rules/", true, true, "", Batching{Max: 400, Min: 400}}
	if !slices.Equal(got, want) {
		t.Fatalf("webapp-rules = %v, want %v", got, want)
	}
}

// A WebKit test names its page, its stylesheets and its pictures as URLs its
// import graph follows, and its page imports the vocabularies it uses, so the
// suite declares scripts alone: a tree of what the pages draw, declared here,
// reruns every file on any change to it.
func TestTheWebkitSuiteDeclaresNothingItsPagesDraw(t *testing.T) {
	// Arrange
	s, ok := Lookup("webapp-webkit")
	if !ok {
		t.Fatal("the roster has no webapp-webkit suite")
	}

	// Act / Assert
	for _, in := range s.Reuse.Inputs {
		if !strings.HasPrefix(in, "tools/") {
			t.Errorf("webapp-webkit declares %s; name what a test reads as new URL(\"./...\", import.meta.url) in the test", in)
		}
	}
	if len(s.Reuse.Units) != 0 {
		t.Errorf("webapp-webkit declares inputs of its own for %v", s.Reuse.Units)
	}
}

// A test imports the vocabulary's file it reads, or names it by a literal URL,
// and its import graph holds that file. The whole directory, declared for every
// file, reran them all for an edit to a file only Emacs reads. The scripts that
// install the packages run before any unit starts.
func TestNoTestFileIsKeyedOnTheWholeVocabularyOrTheInstallScripts(t *testing.T) {
	for _, name := range []string{"webapp", "webapp-webkit", "shim"} {
		t.Run(name, func(t *testing.T) {
			// Act
			s, ok := Lookup(name)

			// Assert
			if !ok {
				t.Fatalf("the roster has no %s suite", name)
			}
			for _, in := range s.Reuse.Inputs {
				at := path.Clean(in)
				if confine.Under(at, "src/proto/vocab") || confine.Under("src/proto/vocab", at) {
					t.Errorf("%s declares %s for every file; import the file in the test that reads it", name, in)
				}
				for _, script := range []string{"tools/build/ensure-deps.sh", "tools/lib/lib-node-store.sh", "tools/lib/lib-home.sh", "tools/lib/lib-bounded.sh", "tools/test/background.sh"} {
					if confine.Under(script, at) {
						t.Errorf("%s declares %s for every file, and no unit of it runs %s", name, in, script)
					}
				}
			}
		})
	}
}

func TestTheWebappWebKitTestsAreASuiteUnderTheirOwnConfig(t *testing.T) {
	// Act
	s, ok := Lookup("webapp-webkit")

	// Assert
	if !ok {
		t.Fatal("the roster has no webapp-webkit suite")
	}
	got := []any{s.Kind, s.Path, s.VitestConfig, s.VitestDir, s.Runs, s.NeverReused, s.Batching()}
	want := []any{Vitest, "src/webapp", "vitest.webkit.config.ts", "test/webkit/", RunsAlways, "", Batching{Max: 200, Min: 200}}
	if !slices.Equal(got, want) {
		t.Fatalf("webapp-webkit = %v, want %v", got, want)
	}
}

// TestTheWebappSuiteBatchesItsFilesLargerThanTheDefault pins the webapp's own
// batching, which its gates' CPU is judged by.
func TestTheWebappSuiteBatchesItsFilesLargerThanTheDefault(t *testing.T) {
	// Act
	webapp, ok := Lookup("webapp")
	if !ok {
		t.Fatal("the roster has no webapp suite")
	}
	got := webapp.Batching()

	// Assert
	if want := (Batching{Max: 72, Min: 24}); got != want {
		t.Fatalf("the webapp suite's batching = %+v, want %+v", got, want)
	}
}

func TestSuiteBatching(t *testing.T) {
	tests := []struct {
		name  string
		suite Suite
		want  Batching
		label string
	}{
		{"a suite declaring none takes the default", Suite{Kind: Vitest}, DefaultBatching, "max48-min12"},
		{"a checked source is a batch of its own", Suite{Kind: SourceCheck}, Batching{Max: 1, Min: 1}, "max1-min1"},
		{"a suite declaring its own takes it", Suite{Kind: ERT, Batch: &Batching{Max: 20, Min: 5}}, Batching{Max: 20, Min: 5}, "max20-min5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.suite.Batching()

			// Assert
			if got != tt.want || got.Label() != tt.label {
				t.Fatalf("Batching() = %+v labeled %q, want %+v labeled %q", got, got.Label(), tt.want, tt.label)
			}
		})
	}
}

// TestEverySuiteDeclaresItsInputs is the roster's own standing check: the
// runner refuses a roster Check refuses, so this fails first.
func TestEverySuiteDeclaresItsInputs(t *testing.T) {
	// Act
	err := Check(Suites)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
}

// TestTheShimsIntegrationEntriesAreItsBundlesEntryAndBuildScript pins the
// shim's IntegrationEntries to what its build script bundles: the integration
// files spawn that bundle, and a src-only change once left every integration
// file's key unchanged, so the merge queue read the files it fixed as races
// (2026-12-01). A renamed entry fails here.
func TestTheShimsIntegrationEntriesAreItsBundlesEntryAndBuildScript(t *testing.T) {
	// Arrange
	s, ok := Lookup("shim")
	if !ok {
		t.Fatal("the roster holds no shim suite")
	}
	pkg := Resolve(testdir.RepoRoot(t), s.Path)
	script, err := os.ReadFile(filepath.Join(pkg, "build.mjs"))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	bundles := strings.Contains(string(script), `"src/main.ts"`)

	// Assert
	if !bundles {
		t.Fatal("the shim's build.mjs no longer names src/main.ts as its entry")
	}
	want := []string{"test/integration-support/build-hosted-shim.mjs", "src/main.ts"}
	if !slices.Equal(s.IntegrationEntries, want) {
		t.Fatalf("shim IntegrationEntries = %v, want %v", s.IntegrationEntries, want)
	}
}

// TestTheWifiHelperIsReadByTheShellcheckGateAndItsOwnHarness pins the Wi-Fi
// helper app's placement: the suites that read its sources declare them, and
// no suite builds or runs the app. Unplaced, they failed every run's placement
// check (2026-11-14).
func TestTheWifiHelperIsReadByTheShellcheckGateAndItsOwnHarness(t *testing.T) {
	// Assert: shellcheck lints its build.sh, signing-lib-harness checks that
	// build.sh takes its identity from lib-signing.sh, and wifi-helper-harness
	// tests its standing.swift; no suite builds or runs the app.
	if slices.Contains(ReadByNoSuite, "src/services/wifi/helper/") {
		t.Fatalf("ReadByNoSuite = %v, but the shellcheck gate reads src/services/wifi/helper/", ReadByNoSuite)
	}
	var readers []string
	for _, s := range Suites {
		if s.Reuse != nil && slices.Contains(s.Reuse.Inputs, "src/services/wifi/helper/") || s.Sources != nil && slices.Contains(s.Sources.Dirs, "src/services/wifi/helper/") {
			readers = append(readers, s.Name)
		}
	}
	if !slices.Equal(readers, []string{"signing-lib-harness", "wifi-helper-harness", "shellcheck"}) {
		t.Fatalf("suites reading src/services/wifi/helper/ = %v, want signing-lib-harness, wifi-helper-harness and shellcheck", readers)
	}
}

// TestTheERTSuitesFakeDaemonModuleIsASuite pins that the fake daemon the ert
// suite builds from src/emacs/lisp/testsupport/fakedaemon has its Go tests run by a
// suite of their own: the ert suite only builds the binary.
func TestTheERTSuitesFakeDaemonModuleIsASuite(t *testing.T) {
	// Arrange
	ert, ok := Lookup("ert")
	if !ok {
		t.Fatal("the roster holds no ert suite")
	}

	// Act
	var found []Suite
	for _, s := range Suites {
		if s.Path == ert.Path+"/testsupport/fakedaemon" {
			found = append(found, s)
		}
	}

	// Assert
	if len(found) != 1 || found[0].Kind != GoModule {
		t.Fatalf("suites at %s/testsupport/fakedaemon = %+v, want one Go module suite", ert.Path, found)
	}
}

// TestMetapromptFilesAreEveryMetapromptOnDisk keeps metapromptFiles the
// module's metaprompt files: one added beside the others and left out would
// be unreadable to the shim's suite and missing from every run's regions.
func TestMetapromptFilesAreEveryMetapromptOnDisk(t *testing.T) {
	// Arrange
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "harness", "metaprompt", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("glob the module's metaprompts: %v (%d found)", err, len(paths))
	}
	var onDisk []string
	for _, p := range paths {
		onDisk = append(onDisk, "harness/metaprompt/"+filepath.Base(p))
	}

	// Act
	listed := slices.Sorted(slices.Values(metapromptFiles))

	// Assert
	slices.Sort(onDisk)
	if !slices.Equal(listed, onDisk) {
		t.Fatalf("metapromptFiles = %v, want the metaprompts on disk %v", listed, onDisk)
	}
}

func TestEveryMetapromptIsAnAlwaysRunRegion(t *testing.T) {
	// Act and Assert
	for _, f := range metapromptFiles {
		if !slices.Contains(AlwaysRunRegions, f) {
			t.Errorf("%s is not an always-run region", f)
		}
	}
}

// What the shim's suite reads beside its import graphs is declared under the
// files that read it: declared for the suite, each path reruns every file on any
// change to it, as the metaprompts, the shared testdata and the helpers' sources
// did until 2026-12-26.
func TestTheShimDeclaresEachPathUnderTheFilesThatReadIt(t *testing.T) {
	// Arrange
	s, ok := Lookup("shim")
	if !ok || s.Reuse == nil {
		t.Fatal("the shim suite declares no Reuse")
	}
	const holder, lock, logging = "src/shim/vendor-holder/", "src/shim/lock/", "src/logging/go/"
	startsAShim := []string{"test/integration/detached.test.ts", "test/integration/gate.test.ts", "test/integration/hosted-shim.test.ts",
		"test/integration/process.test.ts", "test/integration/record.test.ts", "test/integration/scenario-frames.test.ts",
		"test/integration/session.test.ts", "test/integration/task-board.test.ts", "test/integration/transport.test.ts", "test/integration/turn.test.ts"}
	tests := []struct {
		name    string
		paths   []string
		readers []string
	}{
		{name: "the metaprompts", paths: metapromptFiles, readers: append([]string{"test/metaprompt.test.ts"}, startsAShim...)},
		{name: "the lock helper", paths: []string{lock}, readers: []string{"test/integration/process.test.ts"}},
		{name: "the vendor holder", paths: []string{holder}, readers: []string{"test/integration/held-child.test.ts"}},
		{name: "the helpers' logging module", paths: []string{logging}, readers: []string{"test/integration/held-child.test.ts", "test/integration/process.test.ts"}},
	}

	// Act and Assert
	if len(s.Reuse.Inputs) != 0 {
		t.Errorf("the shim declares %v for every file of its suite; declare each under the files that read it (shimUnitInputs)", s.Reuse.Inputs)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, p := range tt.paths {
				// Act
				var readers []string
				for unit, declared := range s.Reuse.Units {
					if slices.Contains(declared, p) {
						readers = append(readers, unit)
					}
				}

				// Assert
				slices.Sort(readers)
				if want := slices.Sorted(slices.Values(tt.readers)); !slices.Equal(readers, want) {
					t.Errorf("%s is declared by %v, want %v", p, readers, want)
				}
			}
		})
	}
}

// Declared for the suite, a path is an input of every test file of it.
func TestTheWebappDeclaresNothingForEveryFile(t *testing.T) {
	// Act
	s, ok := Lookup("webapp")

	// Assert
	if !ok || s.Reuse == nil {
		t.Fatal("the webapp suite declares no Reuse")
	}
	if len(s.Reuse.Inputs) != 0 {
		t.Errorf("the webapp declares %v for every file; name what a test reads as new URL(\"./...\", import.meta.url) in the test, or declare it under the file", s.Reuse.Inputs)
	}
}

// The logging contract is prose: no suite reads it but the scans of every file,
// so an edit to it reruns no other. Two suites declared it until 2026-12-26.
func TestTheLoggingContractIsReadByNoSuite(t *testing.T) {
	// Arrange
	const contract = "docs/developer/logging-contract.md"

	// Act and Assert
	if !slices.Contains(ReadByNoSuite, "docs/") || slices.Contains(AlwaysRunRegions, contract) {
		t.Errorf("%s is not placed as read by no suite", contract)
	}
	for _, s := range Suites {
		if s.Reuse == nil {
			continue
		}
		if slices.Contains(s.Reuse.Inputs, contract) {
			t.Errorf("%s declares %s", s.Name, contract)
		}
		for unit, declared := range s.Reuse.Units {
			if slices.Contains(declared, contract) {
				t.Errorf("%s's %s declares %s", s.Name, unit, contract)
			}
		}
	}
}

func TestCheckRefusesTwoSuitesWritingOneBuildDirectory(t *testing.T) {
	tests := []struct {
		name   string
		suites []Suite
		want   string
	}{
		{"two suites in directories of their own",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"a/.build/"}}, {Name: "b", NeverReused: "x", Builds: []string{"b/.build/"}}}, ""},
		{"one suite declaring a directory twice",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"a/.build/", "a/.build/"}}}, ""},
		{"directories sharing only a name prefix",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"a/.build/"}}, {Name: "b", NeverReused: "x", Builds: []string{"a/.build-swift/"}}}, ""},
		{"two suites in one directory",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"src/launcher/.build/"}}, {Name: "b", NeverReused: "x", Builds: []string{"src/launcher/.build/"}}},
			"a and b both write the build directory src/launcher/.build/"},
		{"a directory inside another suite's",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"src/launcher/.build/"}}, {Name: "b", NeverReused: "x", Builds: []string{"src/launcher/.build/release/"}}},
			"a and b both write the build directory src/launcher/.build/release/ (src/launcher/.build/)"},
		{"a directory holding another suite's",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"src/launcher/.build/release/"}}, {Name: "b", NeverReused: "x", Builds: []string{"src/launcher/"}}},
			"a and b both write the build directory src/launcher/ (src/launcher/.build/release/)"},
		{"a build directory not ending in a slash",
			[]Suite{{Name: "a", NeverReused: "x", Builds: []string{"src/launcher/.build"}}},
			`a declares the build directory "src/launcher/.build", which does not end in "/"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := Check(tt.suites)

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestSwiftProtobufIsBuiltInTheHostsStoreAlone pins the Swift builds apart: a
// build of protoc-gen-swift in src/launcher/.build while the launcher suite built
// there failed on SwiftPM's locked build.db (2026-11-24). The plugin is built
// by tools/build/swift-store.sh, in scratch no other build uses, so the proto suite
// builds nothing with SwiftPM and declares no build directory.
func TestSwiftProtobufIsBuiltInTheHostsStoreAlone(t *testing.T) {
	// Arrange
	module := testdir.RepoRoot(t)
	proto, okProto := Lookup("proto")
	launcher, okLauncher := Lookup("launcher")
	if !okProto || !okLauncher {
		t.Fatal("the roster holds no proto or no launcher suite")
	}
	read := func(rel string) string {
		body, err := os.ReadFile(filepath.Join(module, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	// Act
	makefile, store := read("src/proto/Makefile"), read("tools/build/swift-store.sh")

	// Assert
	if strings.Contains(makefile, "swift build ") {
		t.Error("src/proto/Makefile runs swift build itself; tools/build/swift-store.sh builds the one plugin")
	}
	if !strings.Contains(makefile, "../tools/build/swift-store.sh plugin") {
		t.Error("src/proto/Makefile does not ask tools/build/swift-store.sh for its plugin")
	}
	if !strings.Contains(store, `--scratch-path "$SCRATCH/build" -c release --product protoc-gen-swift`) {
		t.Error("tools/build/swift-store.sh builds outside a scratch directory of its own")
	}
	if len(proto.Builds) != 0 {
		t.Errorf("proto suite Builds = %v, want none", proto.Builds)
	}
	if !slices.Equal(launcher.Builds, []string{"src/launcher/.build/"}) {
		t.Errorf("launcher suite Builds = %v, want SwiftPM's default src/launcher/.build/", launcher.Builds)
	}
}

func TestRuleSuitesAreTheRulesSuitesInRosterOrder(t *testing.T) {
	// Arrange
	var want []string
	for _, s := range Suites {
		if s.Rules {
			want = append(want, s.Name)
		}
	}

	// Act
	got := RuleSuites()

	// Assert
	if !slices.Equal(got, want) {
		t.Fatalf("RuleSuites() = %v, want %v", got, want)
	}
	for _, name := range []string{"repo-scans", "byte-compile", "compiled-modules", "shellcheck"} {
		if !slices.Contains(got, name) {
			t.Fatalf("RuleSuites() = %v, missing %s", got, name)
		}
	}
}

// A rule suite runs first in every merge gate, so it must run in every run
// that selects it: one gated on a mode (coverage, naming) would pass the
// gate's first round by never running.
func TestEveryRuleSuiteRunsInEveryRunThatSelectsIt(t *testing.T) {
	for _, s := range Suites {
		if !s.Rules {
			continue
		}
		t.Run(s.Name, func(t *testing.T) {
			// Assert
			if s.Runs != RunsAlways {
				t.Fatalf("rule suite %s runs only under condition %d", s.Name, s.Runs)
			}
		})
	}
}

func TestTheE2ESuiteDeclaresEveryKindOfInputItsWorldsRead(t *testing.T) {
	// Arrange
	suite, ok := Lookup("e2e")
	if !ok || suite.Reuse == nil {
		t.Fatal("the e2e suite declares no inputs")
	}
	kinds := []string{"tests/e2e/", "src/shim/claude/src/", "src/shim/claude/package-lock.json",
		"src/webapp/src/", "src/webapp/package-lock.json", "harness/prompts/", "skills/", "tools/test/ensure-e2e-deps.sh"}

	// Act, Assert
	for _, want := range kinds {
		if !slices.Contains(suite.Reuse.Inputs, want) {
			t.Errorf("the e2e suite does not declare %s", want)
		}
	}
	// A script or config handed to node is declared by its import graph, so a
	// module it starts importing is an input without a roster edit.
	for _, want := range []string{"src/shim/claude/build.mjs", "src/webapp/vite.config.ts", "src/webapp/vitest.webapp-layer.config.ts",
		"src/webapp/test/webapp-layer/", "src/webapp/test/setup-shared-integration.ts"} {
		if !slices.Contains(suite.Reuse.Imports, want) {
			t.Errorf("the e2e suite does not import %s", want)
		}
	}
}

func TestTheRepoScansReadSourcesAloneAndDeclareTheirTrees(t *testing.T) {
	// Arrange
	suite, ok := Lookup("repo-scans")
	if !ok || suite.Reuse == nil {
		t.Fatal("repo-scans declares no inputs")
	}
	if !suite.Reuse.SourcesOnly {
		t.Error("repo-scans does not read sources alone")
	}
	tests := []struct {
		unit  string
		reads []string
	}{
		{unit: ".", reads: []string{"./"}},
		{unit: "goscans", reads: GoTrees},
		{unit: "selection", reads: append([]string{"src/webapp/src/", "src/webapp/test/", "src/emacs/lisp/", "src/daemon/integration/"}, ShellcheckRoots...)},
		{unit: "agreements", reads: []string{"src/emacs/lisp/core.el", "src/metrics/store.json", "skills/zettel-workspaces/"}},
		{unit: "wiredecoders", reads: []string{"src/emacs/lisp/"}},
		{unit: "daemonrules", reads: []string{"src/daemon/"}},
	}
	for _, tt := range tests {
		t.Run(tt.unit, func(t *testing.T) {
			// Act
			declared := suite.Reuse.Units[tt.unit]

			// Assert
			for _, want := range tt.reads {
				if !slices.Contains(declared, want) {
					t.Errorf("%s declares %v, want %s among them", tt.unit, declared, want)
				}
			}
			// Of these none but the root package reads every file. checkoutscans
			// does too, and is held to it by the test of its own below.
			if tt.unit != "." && slices.Contains(declared, "./") {
				t.Errorf("%s declares the whole repository, so every landing reruns it", tt.unit)
			}
		})
	}
}

// An ERT file that declares the whole suite directory reruns on every edit in
// it, and would hold rule tests the gate is to run first. The rule suite is
// keyed on the directory whole, so files that list it live there.
func TestNoBatchedERTFileMayReadItsWholeSuiteDirectory(t *testing.T) {
	for _, s := range Suites {
		if s.Kind != ERT || s.Reuse == nil {
			continue
		}
		for file, inputs := range s.Reuse.Units {
			// Act / Assert
			if slices.Contains(inputs, s.Path) || slices.Contains(inputs, s.Path+"/") {
				t.Errorf("%s: %s declares the directory %s; move its test that lists the directory to src/emacs/lisp/test-rules-suites.el", s.Name, file, s.Path)
			}
		}
	}
}

// The scans of every file of the checkout read more than its files: who the
// machine's user is, and the generated code as text. A key missing either
// would let a pass made for one user, or before a hand edit, stand for
// another.
func TestTheCheckoutScansAreKeyedOnEverythingTheyRead(t *testing.T) {
	// Arrange
	suite, ok := Lookup("repo-scans")
	if !ok || suite.Reuse == nil {
		t.Fatal("repo-scans declares no inputs")
	}
	const unit = "checkoutscans"

	// Act
	facts := suite.Reuse.HostFacts[unit]

	// Assert
	if !slices.Equal(suite.Reuse.Units[unit], []string{"./"}) || !slices.Contains(suite.Reuse.BindingBytes, unit) {
		t.Fatalf("%s reads %v, bindings' bytes %v; want the whole checkout and them", unit, suite.Reuse.Units[unit], suite.Reuse.BindingBytes)
	}
	if len(facts) != 1 || !slices.Contains(facts[0].Command, "--host-digest") ||
		!slices.Equal(facts[0].Env, []string{"CAPTURE_PERSONAL_NAMES", "CAPTURE_PERSONAL_EMAILS"}) {
		t.Fatalf("%s's host facts = %+v, want the user's personal values and the variables that name more", unit, facts)
	}
}

// Every unit a Go suite's HostFacts or BindingBytes names is a package on
// disk: a renamed one would drop its fact from the key in silence.
func TestEveryUnitKeyedOnMoreThanFilesExists(t *testing.T) {
	module := testdir.RepoRoot(t)
	for _, s := range Suites {
		if s.Reuse == nil || s.Kind != GoModule {
			continue
		}
		units := slices.Clone(s.Reuse.BindingBytes)
		for unit := range s.Reuse.HostFacts {
			units = append(units, unit)
		}
		for _, unit := range units {
			t.Run(s.Name+"/"+unit, func(t *testing.T) {
				// Act
				info, err := os.Stat(filepath.Join(Resolve(module, s.Path), unit))

				// Assert
				if err != nil || !info.IsDir() {
					t.Fatalf("%s names the unit %s, which is no package directory: %v", s.Name, unit, err)
				}
			})
		}
	}
}

// startsSandbox is a test file's start of a process under a profile.
var startsSandbox = regexp.MustCompile(`exec\.Command\((?:confine\.)?SandboxExec|confine\.Command\(`)

// A package whose tests apply profiles cannot pass under one, since the kernel
// refuses a sandbox inside another. The sandbox tests moved to a package of
// their own on 2026-12-24, and the roster still let that package run in one.
func TestNoPackageWhoseTestsStartASandboxRunsInOne(t *testing.T) {
	// Arrange
	suite, ok := Lookup("testrun")
	if !ok {
		t.Fatal("the roster has no suite testrun")
	}
	root := Resolve(testdir.RepoRoot(t), suite.Path)
	found := 0

	// Act
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil || !startsSandbox.Match(src) {
			return err
		}
		found++
		unit, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		if suite.Reuse.Never[filepath.ToSlash(unit)] == "" {
			t.Errorf("%s starts a sandbox, and the roster lets its package %s run in one", p, unit)
		}
		return nil
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no test file starts a sandbox: the pattern no longer finds the ones there are")
	}
}

// Five suites ran in every merge gate, reused by none of 2026-12-23's, because
// each walked the whole module. Their walks are repo-scans' now, so they stay
// reusable (NeverReused is the owner's to grant).
func TestTheSuitesWhoseWalksMovedOutAreReusable(t *testing.T) {
	for _, name := range []string{"requirements-harness", "proto", "personal-values-harness", "background-harness", "home-lib-harness"} {
		t.Run(name, func(t *testing.T) {
			// Act
			s, ok := Lookup(name)

			// Assert
			if !ok || s.NeverReused != "" || s.Reuse == nil {
				t.Fatalf("%s is never reused: %q", name, s.NeverReused)
			}
		})
	}
}

// The density report over every system's sources is one suite and its cases,
// which run on fixtures, another. As one suite the cases ran again on nearly
// every landing (226 of 254 in the week to 2026-12-26).
func TestTheDensityReportsCasesAreKeyedOnNoSystemsSources(t *testing.T) {
	// Act
	cases, casesOK := Lookup("logging-density-harness")
	report, reportOK := Lookup("logging-density")

	// Assert
	if !casesOK || !reportOK {
		t.Fatalf("the roster holds the cases: %v, the report: %v", casesOK, reportOK)
	}
	if len(cases.Args) != 0 || len(cases.Reuse.Inputs) != 0 {
		t.Errorf("the cases run with %v and declare %v; they read fixtures alone", cases.Args, cases.Reuse.Inputs)
	}
	if cases.Path != report.Path || !slices.Equal(report.Args, []string{"repository"}) || !slices.Equal(report.Reuse.Inputs, loggingDensityInputs) {
		t.Errorf("the report runs %s %v and declares %v; want %s repository over %v", report.Path, report.Args, report.Reuse.Inputs, cases.Path, loggingDensityInputs)
	}
}
