package reuse

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
	"zettel/testrun/testenv"
)

type logLines struct{ info, errs []string }

func (l *logLines) Infof(f string, a ...any)  { l.info = append(l.info, fmt.Sprintf(f, a...)) }
func (l *logLines) Errorf(f string, a ...any) { l.errs = append(l.errs, fmt.Sprintf(f, a...)) }

// fixture is a checkout holding a script suite, "harness" (one whole-suite
// unit, its script bin/test-x.sh), and a Go suite, "lock" (the module lock/,
// one tested package and a vet).
type fixture struct {
	d   Deps
	log *logLines
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := confinetest.WriteTree(t, map[string]string{
		"go.work":                   "go 1.24.0\nuse ./lock\n",
		"lock/go.mod":               "module lock",
		"lock/lock.go":              "package lock",
		"tools/test/runner/go.mod":  "module testrun",
		"tools/test/runner/main.go": "package main",
		"tools/test/runner/internal/confine/confine.go":   "package confine",
		"tools/test/runner/internal/gobuild/gobuild.go":   "package gobuild",
		"tools/test/runner/internal/unitcmd/unitcmd.go":   "package unitcmd",
		"tools/test/runner/internal/unitout/unitout.go":   "package unitout",
		"tools/test/runner/internal/unitproc/unitproc.go": "package unitproc",
		"tools/test/runner/internal/verdict/verdict.go":   "package verdict",
		"prompts/p.md":     "brief",
		"bin/test-x.sh":    "#!/bin/sh",
		"bin/lib-x.sh":     "x() { :; }",
		"vocab/words.json": "{}",
	})
	log := &logLines{}
	d := Deps{
		Repo: root, DenyRoots: []string{root},
		Store:        Store{Dir: t.TempDir()},
		GoList:       fakeGoList,
		Toolchain:    func(roster.Kind) (map[string]string, error) { return map[string]string{"go": "go1.24"}, nil },
		Environ:      []string{"PATH=/bin", "TMPDIR=/t"},
		Self:         "/bin/testrun",
		ProfileDir:   t.TempDir(),
		Probe:        func() error { return nil },
		Head:         func() (string, string, bool, error) { return "feature", "c0ffee", false, nil },
		Now:          func() time.Time { return time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC) },
		Log:          log,
		ListIgnored:  func() (Ignored, error) { return nil, nil },
		IgnoredAmong: func([]string) ([]string, error) { return nil, nil },
		ReadBindings: func() (*Bindings, error) { return nil, nil },
	}
	return fixture{d: d, log: log}
}

// fakeGoList answers a listing of dir as one package named for dir's base,
// and, for a test listing, its test binary linking it. The runner's build is
// its main package and the packages whose code runs in its units.
func fakeGoList(dir, _ string, tests bool, _ ...string) ([]GoPackage, error) {
	name := filepath.Base(dir)
	mod := &GoModule{GoMod: filepath.Join(dir, "go.mod")}
	pkgs := []GoPackage{{ImportPath: name, Dir: dir, Module: mod}}
	if tests {
		return append(pkgs, GoPackage{ImportPath: name + ".test", Dir: dir, Module: mod, Deps: []string{name}}), nil
	}
	if name == "runner" {
		for _, p := range []string{"confine", "gobuild", "unitcmd", "unitout", "unitproc", "verdict"} {
			pkgs = append(pkgs, GoPackage{ImportPath: "zettel/testrun/internal/" + p, Dir: filepath.Join(dir, "internal", p), Module: mod, GoFiles: []string{p + ".go"}})
		}
	}
	return pkgs, nil
}

// derive is Derive over a suite's hand-built units, with how each runs as
// suites.Build spells it.
func derive(d Deps, s roster.Suite, u suites.Units, check bool) (SuiteUnits, error) {
	planned, err := planned(d, s, u)
	if err != nil {
		return SuiteUnits{}, err
	}
	return Derive(d, s, planned, check)
}

func planned(d Deps, s roster.Suite, u suites.Units) (suites.Units, error) {
	return suites.Planned(suites.Layout{Repo: d.Repo, Work: "/work", Self: d.Self}, s, u)
}

var harnessSuite = roster.Suite{Name: "harness", Kind: roster.Script, Path: "bin/test-x.sh", Reuse: &roster.Reuse{Inputs: []string{"bin/lib-x.sh"}}}
var lockSuite = roster.Suite{Name: "lock", Kind: roster.GoModule, Path: "lock", Reuse: &roster.Reuse{Units: map[string][]string{".": {"prompts/"}}, Markdown: map[string][]string{".": {"prompts/"}}}}

// harnessUnits is a script suite's built units: its one script.
func harnessUnits() suites.Units {
	return suites.Units{Atomic: []run.Spec{spec("harness")}}
}

// lockUnits is the lock module's built units: its root package's split, its
// vet and its module build.
func lockUnits() suites.Units {
	return suites.Units{
		Atomic: []run.Spec{spec("lock:vet"), spec("lock:build")},
		Splits: []suites.Split{{Group: "lock:.", Suite: "lock", Package: ".", Chunk: specChunk}},
	}
}

// specChunk is a split's chunk that is spec, whatever its items.
func specChunk(id string, _ []string) run.Spec { return spec(id) }

func spec(id string) run.Spec {
	sp := run.Spec{Argv: []string{"go", "test"}, Env: []string{"GOMAXPROCS=2"}}
	sp.ID = id
	return sp
}

// decide is one run's decision of suite s, a phase with a cache of its own.
func (f fixture) decide(t *testing.T, mode Mode, s roster.Suite, u suites.Units) SuiteVerdict {
	t.Helper()
	f.d.Hashes = NewHashCache()
	su, err := derive(f.d, s, u, mode != Targeted)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Decide(f.d, su, mode, f.d.Probe())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// outcome runs every spec of verdicts' units with outcome o.
func outcome(verdicts []SuiteVerdict, o run.Outcome) []run.Result {
	var out []run.Result
	for _, v := range verdicts {
		for _, u := range v.Units {
			for _, id := range u.Specs {
				r := run.Result{Outcome: o}
				r.Spec.ID = id + "#00"
				out = append(out, r)
			}
		}
	}
	return out
}

func (f fixture) record(t *testing.T, mode Mode, o run.Outcome, verdicts ...SuiteVerdict) {
	t.Helper()
	if err := RecordOutcomes(f.d, mode, verdicts, outcome(verdicts, o)); err != nil {
		t.Fatal(err)
	}
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name string
		// before is the outcome an earlier run recorded, nil for none.
		before *run.Outcome
		edit   bool
		mode   Mode
		suite  roster.Suite
		probe  error
		keyed  bool
		reused bool
		want   WhyKind
		// changed is the input the reason names, if any.
		changed string
	}{
		{name: "a unit with no record runs", mode: Reusing, suite: harnessSuite, keyed: true, want: WhyNeverRecorded},
		{name: "a passed unit is reused on the same inputs", before: ptr(run.Passed), mode: Reusing, suite: harnessSuite, keyed: true, reused: true},
		{name: "a changed input runs it and says which", before: ptr(run.Passed), edit: true, mode: Reusing, suite: harnessSuite, keyed: true,
			want: WhyInputsChanged, changed: "bin/lib-x.sh"},
		{name: "a failed unit runs again", before: ptr(run.Failed), mode: Reusing, suite: harnessSuite, keyed: true, want: WhyFailedBefore},
		{name: "a failed unit that was edited says what changed", before: ptr(run.Failed), edit: true, mode: Reusing, suite: harnessSuite, keyed: true,
			want: WhyFailedBefore, changed: "bin/lib-x.sh"},
		{name: "--no-reuse runs a recorded unit", before: ptr(run.Passed), mode: NoReuse, suite: harnessSuite, keyed: true, want: WhyNoReuse},
		{name: "a targeted run runs a recorded unit, keyed for its digest", before: ptr(run.Passed), mode: Targeted, suite: harnessSuite, keyed: true, want: WhyTargeted},
		{name: "a never-reused suite runs unkeyed", mode: Reusing, suite: roster.Suite{Name: "harness", Kind: roster.Script, Path: "bin/test-x.sh", NeverReused: "it measures"},
			want: WhyNever},
		{name: "no sandbox means no reuse", before: ptr(run.Passed), mode: Reusing, suite: harnessSuite, probe: errors.New("nested"), want: WhyNoSandbox},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			if tt.before != nil {
				f.record(t, Reusing, *tt.before, f.decide(t, Reusing, harnessSuite, harnessUnits()))
			}
			if tt.edit {
				write(t, f.d.Repo, "bin/lib-x.sh", "x() { true; }")
			}
			f.d.Probe = func() error { return tt.probe }

			// Act
			v := f.decide(t, tt.mode, tt.suite, harnessUnits())

			// Assert
			u := v.Units[0]
			if u.Keyed != tt.keyed || (u.Reused != nil) != tt.reused {
				t.Fatalf("verdict = %+v, want keyed=%v reused=%v", u, tt.keyed, tt.reused)
			}
			if !tt.reused && u.Why.Kind != tt.want {
				t.Fatalf("why = %+v, want kind %d", u.Why, tt.want)
			}
			if tt.changed != "" && !slices.Contains(u.Why.Changed, tt.changed) {
				t.Fatalf("changed = %v, want %s among them", u.Why.Changed, tt.changed)
			}
			if tt.want == WhyFailedBefore && tt.changed == "" && len(u.Why.Changed) != 0 {
				t.Fatalf("changed = %v, want none for an unedited failure", u.Why.Changed)
			}
		})
	}
}

func TestAUnitTheRosterNamesNeverReusedRunsUnkeyed(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := lockSuite
	s.Reuse = &roster.Reuse{Never: map[string]string{".": "it walks the module"}}

	// Act
	v := f.decide(t, Reusing, s, lockUnits())

	// Assert
	for _, u := range v.Units {
		if u.Name == "." && (u.Keyed || u.Why.Kind != WhyNever || u.Why.Detail != "it walks the module") {
			t.Fatalf("unit . = %+v, want it never reused with its reason", u)
		}
	}
}

func TestDecideFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture) roster.Suite
		want    string
	}{
		{"an underivable input set fails the decision", func(f *fixture) roster.Suite {
			f.d.GoList = func(string, string, bool, ...string) ([]GoPackage, error) { return nil, errors.New("go list broke") }
			return lockSuite
		}, "go list broke"},
		{"a missing declared input fails the decision", func(f *fixture) roster.Suite {
			s := harnessSuite
			s.Reuse = &roster.Reuse{Inputs: []string{"gone/"}}
			return s
		}, "gone"},
		{"an unreadable toolchain fails the decision", func(f *fixture) roster.Suite {
			f.d.Toolchain = func(roster.Kind) (map[string]string, error) { return nil, errors.New("no go") }
			return harnessSuite
		}, "no go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s := tt.arrange(&f)
			u := harnessUnits()
			if s.Kind == roster.GoModule {
				u = lockUnits()
			}

			// Act
			su, err := derive(f.d, s, u, true)
			if err == nil {
				_, err = Decide(f.d, su, Reusing, nil)
			}

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestWhyNamesOneChangedInput(t *testing.T) {
	tests := []struct {
		why  Why
		want string
	}{
		{Why{Kind: WhyNeverRecorded}, "never recorded"},
		{Why{Kind: WhyFailedBefore}, "failed before, inputs unchanged"},
		{Why{Kind: WhyFailedBefore, Changed: []string{"a.go"}}, "failed before, inputs changed since: a.go"},
		{Why{Kind: WhyInputsChanged, Changed: []string{"a.go"}}, "inputs changed since its newest green record: a.go"},
		{Why{Kind: WhyInputsChanged, Changed: []string{"a.go", "b.go", "c.go"}}, "inputs changed since its newest green record: a.go and 2 more"},
		{Why{Kind: WhyNoReuse}, "this run reuses nothing (--no-reuse, --record or --coverage)"},
		{Why{Kind: WhyTargeted}, "a targeted run neither reuses nor records"},
		{Why{Kind: WhyNever, Detail: "it measures"}, "never reused: it measures"},
		{Why{Kind: WhyNoSandbox}, "reuse unavailable: no sandbox"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			// Act
			got := tt.why.String()

			// Assert
			if got != tt.want {
				t.Fatalf("String = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAChangedReasonThatNamesNoInputIsABug(t *testing.T) {
	// Arrange
	defer func() {
		if recover() == nil {
			t.Fatal("a changed-inputs reason with no input did not panic")
		}
	}()

	// Act
	_ = Why{Kind: WhyInputsChanged}.String()
}

func TestUnitRecordName(t *testing.T) {
	tests := []struct{ suite, unit, want string }{
		{"e2e", "", "e2e"},
		{"daemon", "internal/merge", "daemon@internal%merge"},
		{"daemon", "integration[integration]", "daemon@integration[integration]"},
		{"webapp", "test/feed/x.test.ts", "webapp@test%feed%x.test.ts"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			// Act
			got := UnitRecordName(tt.suite, tt.unit)

			// Assert
			if got != tt.want {
				t.Fatalf("UnitRecordName = %q, want %q", got, tt.want)
			}
			if !suiteName.MatchString(got) {
				t.Fatalf("%q is not a name the store takes", got)
			}
		})
	}
}

func TestSpecGroup(t *testing.T) {
	tests := []struct{ id, want string }{
		{"daemon:internal/merge#03", "daemon:internal/merge"},
		{"src/webapp/test/a.test.ts#00", "src/webapp/test/a.test.ts"},
		{"lock:vet", "lock:vet"},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			// Act
			got := SpecGroup(tt.id)

			// Assert
			if got != tt.want {
				t.Fatalf("SpecGroup = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTheCombinedKeyIsTheUnitsKeysInAnyOrder(t *testing.T) {
	// Arrange
	a := UnitVerdict{Unit: Unit{Suite: "s", Name: "a"}, Key: Key{Digest: "1"}}
	b := UnitVerdict{Unit: Unit{Suite: "s", Name: "b"}, Key: Key{Digest: "2"}}

	// Act
	ab := SuiteVerdict{Units: []UnitVerdict{a, b}}.CombinedKey()
	ba := SuiteVerdict{Units: []UnitVerdict{b, a}}.CombinedKey()
	other := SuiteVerdict{Units: []UnitVerdict{a}}.CombinedKey()

	// Assert
	if ab.Digest != ba.Digest || ab.Digest == other.Digest {
		t.Fatalf("keys = %s %s %s, want order-free and unit-sensitive", ab.Digest, ba.Digest, other.Digest)
	}
}

// TestTheReusedLineIsTheOneTheMergeGateReads pins the line literally: the
// daemon's merge gate parses it (src/daemon/internal/merge testgate.go, whose
// test pins the same literal).
func TestTheReusedLineIsTheOneTheMergeGateReads(t *testing.T) {
	// Arrange
	log := &logLines{}
	older := &Record{PassedAt: time.Date(2026, 10, 13, 9, 0, 0, 0, time.Local), Branch: "old", Commit: "fedcba9876543210"}
	newer := &Record{PassedAt: time.Date(2026, 10, 14, 23, 37, 0, 0, time.Local), Branch: "master", Commit: "0123456789abcdef", Dirty: true}
	v := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: roster.Suite{Name: "daemon"}}, Units: []UnitVerdict{
		{Unit: Unit{Suite: "daemon", Name: "a"}, Keyed: true, Key: Key{Digest: strings.Repeat("1", 64)}, Reused: older},
		{Unit: Unit{Suite: "daemon", Name: "b"}, Keyed: true, Key: Key{Digest: strings.Repeat("2", 64)}, Reused: newer},
	}}

	// Act
	Report(log, v)

	// Assert
	want := []string{
		"daemon: reused a green run (inputs " + v.CombinedKey().Short() + ", passed 2026-10-14 23:37 on master 0123456789 with uncommitted changes)",
		"daemon: reuse: all 2 units reused",
	}
	if !slices.Equal(log.info, want) {
		t.Fatalf("info = %q, want %q", log.info, want)
	}
}

func TestReportTalliesAPartlyReusedSuiteAndSaysWhyEachUnitRuns(t *testing.T) {
	// Arrange
	log := &logLines{}
	v := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: roster.Suite{Name: "webapp"}}, Units: []UnitVerdict{
		{Unit: Unit{Suite: "webapp", Name: "test/a.test.ts"}, Keyed: true, Reused: &Record{}},
		{Unit: Unit{Suite: "webapp", Name: "test/b.test.ts"}, Keyed: true, Key: Key{Digest: "abcdef0123456789"}, Why: Why{Kind: WhyFailedBefore}},
		{Unit: Unit{Suite: "webapp", Name: "test/c.test.ts"}, Keyed: true, Key: Key{Digest: "0123456789abcdef"}, Why: Why{Kind: WhyInputsChanged, Changed: []string{"src/c.ts"}}},
		{Unit: Unit{Suite: "webapp", Name: "coverage"}, Why: Why{Kind: WhyNever, Detail: "rebuilt"}},
	}}

	// Act
	Report(log, v)

	// Assert
	want := []string{
		"webapp: reuse: 4 units, 1 reused, 3 run (1 failed before, 1 inputs changed, 1 never reused)",
		"webapp: unit test/b.test.ts runs (inputs abcdef012345): failed before, inputs unchanged",
		"webapp: unit test/c.test.ts runs (inputs 0123456789ab): inputs changed since its newest green record: src/c.ts",
		"webapp: unit coverage runs: never reused: rebuilt",
	}
	if !slices.Equal(log.info, want) {
		t.Fatalf("info = %q, want %q", log.info, want)
	}
}

func TestSummarizeTalliesTheWholeRun(t *testing.T) {
	// Arrange
	log := &logLines{}
	whole := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: roster.Suite{Name: "lock"}}, Units: []UnitVerdict{{Reused: &Record{}}, {Reused: &Record{}}}}
	part := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: roster.Suite{Name: "ert"}}, Units: []UnitVerdict{{Reused: &Record{}}, {Why: Why{Kind: WhyNeverRecorded}}}}

	// Act
	Summarize(log, []SuiteVerdict{part, whole})

	// Assert
	want := []string{
		"reuse: 4 units, 3 reused, 1 run (1 never recorded)",
		"reused an earlier green run of every unit, NOT run: lock (--no-reuse runs them)",
	}
	if !slices.Equal(log.info, want) {
		t.Fatalf("info = %q, want %q", log.info, want)
	}
}

func TestSummarizeOfARunThatReusedNothingSaysNoneWholly(t *testing.T) {
	// Arrange
	log := &logLines{}
	v := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: roster.Suite{Name: "e2e"}}, Units: []UnitVerdict{{Why: Why{Kind: WhyNoReuse}}}}

	// Act
	Summarize(log, []SuiteVerdict{v})

	// Assert
	if !slices.Equal(log.info, []string{"reuse: 1 units, 0 reused, 1 run (1 not reusing)"}) {
		t.Fatalf("info = %q", log.info)
	}
}

// infraUnits is a suite of two file units and the build both depend on.
func infraUnits() (SuiteUnits, suites.Units) {
	split := func(g string) suites.Split {
		return suites.Split{Group: g, Deps: []string{"s:build"}, Chunk: specChunk}
	}
	su := SuiteUnits{Suite: roster.Suite{Name: "s"}, Infra: []string{"s:build"}, Units: []Unit{
		{Suite: "s", Name: "a", Specs: []string{"s/a"}},
		{Suite: "s", Name: "b", Specs: []string{"s/b"}},
	}}
	return su, suites.Units{Atomic: []run.Spec{spec("s:build")}, Splits: []suites.Split{split("s/a"), split("s/b")}}
}

func TestSkipReused(t *testing.T) {
	tests := []struct {
		name       string
		reused     []bool
		wantSplits []string
		wantAtomic []string
	}{
		{"nothing reused keeps every unit and the build", []bool{false, false}, []string{"s/a", "s/b"}, []string{"s:build"}},
		{"a reused unit is dropped, the build stays for the other", []bool{true, false}, []string{"s/b"}, []string{"s:build"}},
		{"the build goes with the last unit that needs it", []bool{true, true}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			su, u := infraUnits()
			v := SuiteVerdict{SuiteUnits: su}
			for i, unit := range su.Units {
				uv := UnitVerdict{Unit: unit}
				if tt.reused[i] {
					uv.Reused = &Record{}
				}
				v.Units = append(v.Units, uv)
			}

			// Act
			got := SkipReused(v, u)

			// Assert
			var splits, atomic []string
			for _, sp := range got.Splits {
				splits = append(splits, sp.Group)
			}
			for _, a := range got.Atomic {
				atomic = append(atomic, a.ID)
			}
			if !slices.Equal(splits, tt.wantSplits) || !slices.Equal(atomic, tt.wantAtomic) {
				t.Fatalf("splits=%v atomic=%v, want %v %v", splits, atomic, tt.wantSplits, tt.wantAtomic)
			}
		})
	}
}

func TestASpecNoUnitOwnsIsADerivationBug(t *testing.T) {
	tests := []struct {
		name string
		su   SuiteUnits
	}{
		{"owned by no unit", SuiteUnits{Suite: roster.Suite{Name: "s"}, Units: []Unit{{Name: "a", Specs: []string{"s/a"}}}}},
		{"owned twice", SuiteUnits{Suite: roster.Suite{Name: "s"}, Units: []Unit{{Name: "a", Specs: []string{"s/a", "s/b"}}, {Name: "b", Specs: []string{"s/b"}}}, Infra: []string{"s:build"}}},
		{"both infra and a unit's", SuiteUnits{Suite: roster.Suite{Name: "s"}, Units: []Unit{{Name: "a", Specs: []string{"s/a", "s:build"}}, {Name: "b", Specs: []string{"s/b"}}}, Infra: []string{"s:build"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			_, u := infraUnits()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()

			// Act
			SkipReused(SuiteVerdict{SuiteUnits: tt.su, Units: make([]UnitVerdict, len(tt.su.Units))}, u)
		})
	}
}

func TestConfineWrapsEachSpecInItsUnitsProfile(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	v := SuiteVerdict{SuiteUnits: su, Confined: true, EnvelopeProfile: "/p/s.sb", Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Profile: "/p/a.sb"},
		{Unit: su.Units[1]},
	}}

	// Act
	got := Confine("/bin/testrun", "/repo", v, u)

	// Assert
	want := func(profile string) []string {
		return []string{"/bin/testrun", "confine", "--profile", profile, "--keep", "GOMAXPROCS", "--", "go", "test"}
	}
	if argv := got.Atomic[0].Argv; !slices.Equal(argv, want("/p/s.sb")) {
		t.Errorf("the build's argv = %v, want the envelope", argv)
	}
	if argv := got.Splits[0].Chunk("s/a#00", nil).Argv; !slices.Equal(argv, want("/p/a.sb")) {
		t.Errorf("a keyed unit's argv = %v, want its own profile", argv)
	}
	if argv := got.Splits[1].Chunk("s/b#00", nil).Argv; !slices.Equal(argv, []string{"go", "test"}) {
		t.Errorf("a never-reused unit's argv = %v, want it unconfined", argv)
	}
}

func TestConfineRunsASharedStartUnderAProfileOfItsOwn(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	start := u.Splits[0].Chunk("s:image", nil)
	for i := range u.Splits {
		u.Splits[i].Prepared = &suites.Prepared{Unit: start, Chunk: u.Splits[i].Chunk}
	}
	v := SuiteVerdict{SuiteUnits: su, Confined: true, EnvelopeProfile: "/p/s.sb", StartProfile: "/p/start.sb", Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Profile: "/p/a.sb", Key: Key{Digest: "aaaa"}},
		{Unit: su.Units[1]},
	}}

	// Act
	got := Confine("/bin/testrun", "/repo", v, u)

	// Assert
	p := got.Splits[0].Prepared
	want := func(profile string) []string {
		return []string{"/bin/testrun", "confine", "--profile", profile, "--keep", "GOMAXPROCS", "--", "go", "test"}
	}
	if !slices.Equal(p.Unit.Argv, want("/p/start.sb")) || p.Unit.InputsDigest != "" {
		t.Errorf("the shared start runs %v with digest %q, want its own profile and none", p.Unit.Argv, p.Unit.InputsDigest)
	}
	if c := p.Chunk("s/a#00", nil); !slices.Equal(c.Argv, want("/p/a.sb")) || c.InputsDigest != "aaaa" {
		t.Errorf("a chunk from it runs %v with digest %q, want its split's own", c.Argv, c.InputsDigest)
	}
	if got.Splits[1].Prepared != nil {
		t.Error("a never-reused split, which runs unconfined, kept the confined start")
	}
}

func TestConfineRefusesASharedStartWithNoProfile(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	u.Splits[0].Prepared = &suites.Prepared{Unit: u.Splits[0].Chunk("s:image", nil), Chunk: u.Splits[0].Chunk}
	v := SuiteVerdict{SuiteUnits: su, Confined: true, EnvelopeProfile: "/p/s.sb", Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Profile: "/p/a.sb"},
		{Unit: su.Units[1]},
	}}

	// Act
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "s:image has no profile") {
			t.Fatalf("panic = %s, want one naming the start", got)
		}
	}()
	Confine("/bin/testrun", "/repo", v, u)
}

func TestConfineStampsOnlyAConfinedKeyedUnitsSpecsWithItsDigest(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	v := SuiteVerdict{SuiteUnits: su, Confined: true, EnvelopeProfile: "/p/s.sb", Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Profile: "/p/a.sb", Key: Key{Digest: "aaaa"}},
		{Unit: su.Units[1], Key: Key{Digest: "bbbb"}},
	}}

	// Act
	got := Confine("/bin/testrun", "/repo", v, u)

	// Assert
	cases := []struct {
		name string
		spec run.Spec
		want string
	}{
		{name: "a keyed unit's chunk carries its key", spec: got.Splits[0].Chunk("s/a#00", nil), want: "aaaa"},
		{name: "an unconfined unit's chunk carries none", spec: got.Splits[1].Chunk("s/b#00", nil), want: ""},
		{name: "infra under the envelope carries none", spec: got.Atomic[0], want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.spec.InputsDigest != tc.want {
				t.Fatalf("InputsDigest = %q, want %q", tc.spec.InputsDigest, tc.want)
			}
		})
	}
}

func TestConfineStampsAKeyedBatchsSpecsWithEachMembersOwnDigest(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	batch := []MemberVerdict{{File: "a.test.ts", Key: Key{Digest: "ma"}}, {File: "b.test.ts", Key: Key{Digest: "mb"}, Reused: &Record{}}}
	v := SuiteVerdict{SuiteUnits: su, Confined: true, EnvelopeProfile: "/p/s.sb", Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Profile: "/p/a.sb", Key: Key{Digest: "aaaa"}, Members: batch},
		{Unit: su.Units[1], Profile: "/p/b.sb", Key: Key{Digest: "bbbb"}, Members: batch},
	}}

	// Act
	got := Confine("/bin/testrun", "/repo", v, u)

	// Assert
	cases := []struct {
		name string
		spec run.Spec
		want map[string]string
	}{
		{name: "a keyed batch's chunk carries every member's digest", spec: got.Splits[0].Chunk("s/a#00", nil), want: map[string]string{"a.test.ts": "ma", "b.test.ts": "mb"}},
		{name: "an unkeyed batch's chunk carries none", spec: got.Splits[1].Chunk("s/b#00", nil), want: nil},
		{name: "infra under the envelope carries none", spec: got.Atomic[0], want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !maps.Equal(tc.spec.MemberDigests, tc.want) || (tc.want == nil) != (tc.spec.MemberDigests == nil) {
				t.Fatalf("MemberDigests = %v, want %v", tc.spec.MemberDigests, tc.want)
			}
		})
	}
}

func TestMemberDigests(t *testing.T) {
	cases := []struct {
		name string
		v    UnitVerdict
		want map[string]string
	}{
		{name: "a unit that is no batch has none", v: UnitVerdict{Key: Key{Digest: "u"}}, want: nil},
		{name: "a batch's members each keep their own digest, reused or not", v: UnitVerdict{Key: Key{Digest: "u"}, Members: []MemberVerdict{
			{File: "x.el", Key: Key{Digest: "dx"}}, {File: "y.el", Key: Key{Digest: "dy"}, Reused: &Record{}}}}, want: map[string]string{"x.el": "dx", "y.el": "dy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := MemberDigests(tc.v)

			// Assert
			if !maps.Equal(got, tc.want) || (tc.want == nil) != (got == nil) {
				t.Fatalf("MemberDigests = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestATargetedGoRunConfinesItsTestsAndNotTheBuildsItHasNoEnvelopeFor(t *testing.T) {
	// Arrange
	f := newFixture(t)
	v := f.decide(t, Targeted, lockSuite, lockUnits())

	// Act
	got := Confine("/bin/testrun", "/repo", v, lockUnits())

	// Assert
	test, plain := got.Splits[0].Chunk("lock:.#00", nil), spec("lock:.#00")
	i := slices.IndexFunc(v.Units, func(u UnitVerdict) bool { return u.Name == "." })
	if want := confine.ConfineCommand("/bin/testrun", v.Units[i].Profile, plain.Env, plain.Argv); !slices.Equal(test.Argv, want) || test.InputsDigest != v.Units[i].Key.Digest || test.InputsDigest == "" {
		t.Errorf("the test runs %v under digest %q, want %v under its unit's %q", test.Argv, test.InputsDigest, want, v.Units[i].Key.Digest)
	}
	for _, sp := range got.Atomic {
		if sp.ID == "lock:build" && (!slices.Equal(sp.Argv, plain.Argv) || sp.InputsDigest != "") {
			t.Errorf("the build runs %v under digest %q, want it unwrapped and with none", sp.Argv, sp.InputsDigest)
		}
	}
}

func TestOnlyATargetedRunMayLackAnEnvelope(t *testing.T) {
	for _, mode := range []Mode{Reusing, NoReuse} {
		// Arrange
		f := newFixture(t)
		f.d.Hashes = NewHashCache()
		su, err := derive(f.d, lockSuite, lockUnits(), true)
		if err != nil {
			t.Fatal(err)
		}
		su.Envelope = nil

		// Act
		_, err = Decide(f.d, su, mode, nil)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "lock has no envelope") {
			t.Errorf("mode %v: err = %v, want the missing envelope named", mode, err)
		}
	}
}

func TestAnUnconfinedVerdictsUnitsCarryNoDigest(t *testing.T) {
	// Arrange
	su, u := infraUnits()
	v := SuiteVerdict{SuiteUnits: su, Units: []UnitVerdict{
		{Unit: su.Units[0], Keyed: true, Key: Key{Digest: "aaaa"}, Profile: "a.sb"},
		{Unit: su.Units[1], Keyed: true, Key: Key{Digest: "bbbb"}, Profile: "b.sb"}}}

	// Act
	got := Confine("/bin/testrun", "/repo", v, u)

	// Assert
	sp := got.Splits[0].Chunk("s/a#00", nil)
	if sp.InputsDigest != "" || sp.MemberDigests != nil {
		t.Fatalf("digests = %q and %v, want none: nothing held the unit to its inputs, so its pass proves no race", sp.InputsDigest, sp.MemberDigests)
	}
	if !slices.Equal(sp.Argv, []string{"go", "test"}) {
		t.Fatalf("argv = %v, want it unwrapped: the verdict confines nothing", sp.Argv)
	}
}

func TestATargetedRunIsConfinedAsTheUntargetedRunWhoseDigestItNames(t *testing.T) {
	// Arrange
	f := newFixture(t)
	untargeted := f.decide(t, Reusing, harnessSuite, harnessUnits())

	wantProfile, err := os.ReadFile(untargeted.Units[0].Profile)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	targeted := f.decide(t, Targeted, harnessSuite, harnessUnits())
	got := Confine("/bin/testrun", "/repo", targeted, harnessUnits()).Atomic[0]

	// Assert
	want := untargeted.Units[0].Key.Digest
	if want == "" || got.InputsDigest != want {
		t.Fatalf("spec InputsDigest = %q, want the untargeted %q", got.InputsDigest, want)
	}
	plain := harnessUnits().Atomic[0]
	if argv := confine.ConfineCommand("/bin/testrun", targeted.Units[0].Profile, plain.Env, plain.Argv); !slices.Equal(got.Argv, argv) {
		t.Fatalf("argv = %v, want it under its unit's profile: %v", got.Argv, argv)
	}
	profile, err := os.ReadFile(targeted.Units[0].Profile)
	if err != nil {
		t.Fatal(err)
	}
	if string(profile) != string(wantProfile) {
		t.Fatalf("profile = %s, want the untargeted run's %s", profile, wantProfile)
	}
}

func TestAnUnconfinedSuiteIsLeftAsItIs(t *testing.T) {
	// Arrange
	su, u := infraUnits()

	// Act
	got := Confine("/bin/testrun", "/repo", SuiteVerdict{SuiteUnits: su}, u)

	// Assert
	if argv := got.Atomic[0].Argv; !slices.Equal(argv, []string{"go", "test"}) {
		t.Fatalf("argv = %v, want it untouched", argv)
	}
}

func TestRecordOutcomes(t *testing.T) {
	tests := []struct {
		name     string
		mode     Mode
		outcome  run.Outcome
		edit     bool
		wantPass bool
		// wantLast is the last outcome's Failed, nil for none.
		wantLast *bool
		wantErr  string
	}{
		{name: "a passed unit records a pass and its last outcome", mode: Reusing, outcome: run.Passed, wantPass: true, wantLast: ptr(false)},
		{name: "a --no-reuse run records", mode: NoReuse, outcome: run.Passed, wantPass: true, wantLast: ptr(false)},
		{name: "a failed unit records only that it failed", mode: Reusing, outcome: run.Failed, wantLast: ptr(true)},
		{name: "a targeted run records nothing", mode: Targeted, outcome: run.Passed},
		{name: "inputs that moved during the run record nothing", mode: Reusing, outcome: run.Passed, edit: true, wantErr: "its inputs changed while it ran"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			v := f.decide(t, tt.mode, harnessSuite, harnessUnits())
			if tt.edit {
				write(t, f.d.Repo, "bin/lib-x.sh", "edited mid-run")
			}

			// Act
			err := RecordOutcomes(f.d, tt.mode, []SuiteVerdict{v}, outcome([]SuiteVerdict{v}, tt.outcome))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			_, ok, err := f.d.Store.Newest("harness")
			if err != nil || ok != tt.wantPass {
				t.Fatalf("pass recorded = %v (%v), want %v", ok, err, tt.wantPass)
			}
			last, hasLast, err := f.d.Store.Last("harness")
			if err != nil || hasLast != (tt.wantLast != nil) || (hasLast && last.Failed != *tt.wantLast) {
				t.Fatalf("last = %+v %v (%v), want %v", last, hasLast, err, tt.wantLast)
			}
			if tt.wantErr != "" && (len(f.log.errs) != 1 || !strings.Contains(f.log.errs[0], tt.wantErr)) {
				t.Fatalf("errors = %v, want %q", f.log.errs, tt.wantErr)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// TestWhatChangesWhileAUnitRunsMovesItsRekey pins that the recording reads
// the checkout afresh: whatever kind of read the decision's cache kept, the
// re-key after the run sees it changed, and records nothing.
func TestWhatChangesWhileAUnitRunsMovesItsRekey(t *testing.T) {
	tests := []struct {
		name string
		edit func(t *testing.T, root string)
		// moved is the input the refusal names, "" for a unit that records.
		moved string
	}{
		{name: "nothing changed"},
		{name: "an edited file", moved: "prompts/p.md", edit: func(t *testing.T, root string) { write(t, root, "prompts/p.md", "BRIEF") }},
		{name: "an added file", moved: "prompts/q.md", edit: func(t *testing.T, root string) { write(t, root, "prompts/q.md", "new") }},
		{name: "an added directory", moved: "prompts/more/", edit: func(t *testing.T, root string) { write(t, root, "prompts/more/q.md", "new") }},
		{name: "a changed mode", moved: "prompts/p.md", edit: func(t *testing.T, root string) { chmod(t, root, "prompts/p.md", 0o755) }},
		{name: "a removed file", moved: "prompts/p.md", edit: func(t *testing.T, root string) { removeAll(t, root, "prompts/p.md") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the unit that reads prompts/ alone ran, keyed through the
			// decision's cache.
			f := newFixture(t)
			f.d.Hashes = NewHashCache()
			su, err := derive(f.d, lockSuite, lockUnits(), true)
			if err != nil {
				t.Fatal(err)
			}
			v, err := Decide(f.d, su, Reusing, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.d.Hashes.parts.cells) == 0 {
				t.Fatal("the decision kept nothing in its cache, so this proves nothing about the re-key")
			}
			var results []run.Result
			for _, u := range v.Units {
				if u.Name == "." {
					r := run.Result{Outcome: run.Passed}
					r.Spec.ID = u.Specs[0]
					results = append(results, r)
				}
			}
			if tt.edit != nil {
				tt.edit(t, f.d.Repo)
			}

			// Act
			err = RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, results)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			_, passed, err := f.d.Store.Newest("lock@.")
			_, last, err2 := f.d.Store.Last("lock@.")
			if err := errors.Join(err, err2); err != nil {
				t.Fatal(err)
			}
			if want := tt.moved == ""; passed != want || last != want {
				t.Fatalf("recorded a pass %v and a last outcome %v, want both %v", passed, last, want)
			}
			if tt.moved == "" {
				if len(f.log.errs) != 0 {
					t.Fatalf("errors = %q, want none", f.log.errs)
				}
				return
			}
			if len(f.log.errs) != 1 || !strings.Contains(f.log.errs[0], "its inputs changed while it ran") || !strings.Contains(f.log.errs[0], tt.moved) {
				t.Fatalf("errors = %q, want one naming %s", f.log.errs, tt.moved)
			}
		})
	}
}

// TestEachSuitesTallyCountsItsOwnOutcomes records two suites together, one
// passed and one failed.
func TestEachSuitesTallyCountsItsOwnOutcomes(t *testing.T) {
	// Arrange
	f := newFixture(t)
	harness, lock := f.decide(t, Reusing, harnessSuite, harnessUnits()), f.decide(t, Reusing, lockSuite, lockUnits())
	results := append(outcome([]SuiteVerdict{harness}, run.Failed), outcome([]SuiteVerdict{lock}, run.Passed)...)

	// Act
	err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{harness, lock}, results)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"harness: reuse: recorded 0 passed and 1 failed units", fmt.Sprintf("lock: reuse: recorded %d passed and 0 failed units", len(lock.Units))} {
		if !slices.Contains(f.log.info, want) {
			t.Errorf("info = %q, want %q", f.log.info, want)
		}
	}
}

func TestAPassedUnitIsRecordedThoughItsSuiteFailed(t *testing.T) {
	// Arrange
	f := newFixture(t)
	v := f.decide(t, Reusing, lockSuite, lockUnits())
	var results []run.Result
	for _, u := range v.Units {
		r := run.Result{Outcome: run.Passed}
		if u.Name == "vet" {
			r.Outcome = run.Failed
		}
		r.Spec.ID = u.Specs[0]
		results = append(results, r)
	}

	// Act
	err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, results)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range v.Units {
		_, ok, err := f.d.Store.Lookup(u.RecordName(), u.Key.Digest)
		if err != nil || ok != (u.Name == ".") {
			t.Errorf("%s recorded = %v (%v), want only the passed package", u.Name, ok, err)
		}
	}
	if !slices.Contains(f.log.info, "lock: reuse: recorded 1 passed and 1 failed units") {
		t.Errorf("info = %v, want the tally", f.log.info)
	}
}

func TestAUnitNoneOfWhoseSpecsRanRecordsNothing(t *testing.T) {
	// Arrange
	f := newFixture(t)
	v := f.decide(t, Reusing, harnessSuite, harnessUnits())

	// Act
	err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, nil)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.d.Store.Last("harness"); ok {
		t.Fatal("a unit that never ran has a last outcome")
	}
}

func TestARecordFromADirtyCheckoutSaysSo(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.d.Head = func() (string, string, bool, error) { return "wip", "c0ffee", true, nil }
	v := f.decide(t, Reusing, harnessSuite, harnessUnits())

	// Act
	f.record(t, Reusing, run.Passed, v)

	// Assert
	rec, _, err := f.d.Store.Lookup("harness", v.Units[0].Key.Digest)
	if err != nil || !rec.Dirty || rec.Commit != "c0ffee" {
		t.Fatalf("record = %+v, %v; want the dirty marker", rec, err)
	}
}

func TestAnUnreadableHeadFailsTheRecording(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.d.Head = func() (string, string, bool, error) { return "", "", false, errors.New("no git") }
	v := f.decide(t, Reusing, harnessSuite, harnessUnits())

	// Act
	err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, outcome([]SuiteVerdict{v}, run.Passed))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no git") {
		t.Fatalf("err = %v, want the HEAD failure", err)
	}
	if _, ok, _ := f.d.Store.Lookup("harness", v.Units[0].Key.Digest); ok {
		t.Fatal("a record was written without its source")
	}
}

func TestAFailedConfinedSuiteIsToldItRanConfined(t *testing.T) {
	// Arrange
	f := newFixture(t)
	v := f.decide(t, Reusing, harnessSuite, harnessUnits())

	// Act
	f.record(t, Reusing, run.Failed, v)

	// Assert
	if !slices.ContainsFunc(f.log.info, func(l string) bool { return strings.HasPrefix(l, "harness ran confined to each unit's own inputs") }) {
		t.Fatalf("info = %v", f.log.info)
	}
}

func TestSourceNeverClaimsACommitHoldsDirtyBytes(t *testing.T) {
	tests := []struct {
		name string
		rec  Record
		want string
	}{
		{"a clean checkout", Record{Branch: "master", Commit: "0123456789abcdef"}, "master 0123456789"},
		{"a dirty checkout", Record{Branch: "wip", Commit: "0123456789abcdef", Dirty: true}, "wip 0123456789 with uncommitted changes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Source(tt.rec)

			// Assert
			if got != tt.want {
				t.Fatalf("Source = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAScriptSuitesEnvelopeIsItsScriptAndItsDeclaredInputs(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	set, err := SuiteInputs(f.d, harnessSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/bin/test-x.sh", "/bin/lib-x.sh"} {
		if !set.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("the envelope does not place %s", p)
		}
	}
	if set.Contains("prompts/p.md") {
		t.Error("the envelope places what the suite never declared")
	}
}

func TestAScriptSuitesEnvelopeHoldsTheNpmDepsItDeclares(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "web/package-lock.json", "{}")
	write(t, f.d.Repo, "web/src/a.ts", "export {}")
	s := harnessSuite
	s.NpmDeps = "web"

	// Act
	set, err := SuiteInputs(f.d, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !set.Contains("web/package-lock.json") {
		t.Error("the envelope does not place the package's lockfile")
	}
	if got, want := set.Generated(), []string{"web/node_modules"}; !reflect.DeepEqual(got, want) {
		t.Errorf("generated = %v, want %v", got, want)
	}
	if set.Contains("web/src/a.ts") {
		t.Error("the envelope places the package's sources, which the suite never declared")
	}
}

func TestAnEnvelopeHoldsEveryUnitsDeclaredInputs(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	set, err := SuiteInputs(f.d, lockSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !set.Contains("prompts/p.md") {
		t.Fatal("the envelope does not place a unit's declared input")
	}
}

func TestAnEnvelopeWhoseUnitsRunGoHoldsTheWorkspace(t *testing.T) {
	ert := roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp", Reuse: &roster.Reuse{}}
	for _, s := range []roster.Suite{lockSuite, e2eSuite, ert} {
		t.Run(s.Name, func(t *testing.T) {
			// Arrange
			f := e2eFixture(t)
			write(t, f.d.Repo, "src/emacs/lisp/testsupport/fakedaemon/go.mod", "module fakedaemon")
			write(t, f.d.Repo, "tools/test/runner/ert/driver.el", ";;; driver")

			// Act
			set, err := SuiteInputs(f.d, s)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{"go.work", "lock/go.mod"} {
				if !set.Contains(p) {
					t.Errorf("%s's units run go, yet are refused %s", s.Name, p)
				}
			}
		})
	}
}

func TestAnEnvelopeWithoutAWorkspaceIsAnError(t *testing.T) {
	// Arrange
	f := newFixture(t)
	if err := os.Remove(filepath.Join(f.d.Repo, "go.work")); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := SuiteInputs(f.d, lockSuite)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "go.work") {
		t.Fatalf("SuiteInputs = %v, want an error naming go.work", err)
	}
}

func TestAnEnvelopeListsEachSharedProgramsGraphOnce(t *testing.T) {
	// Arrange: two packages running the one program.
	f := newFixture(t)
	write(t, f.d.Repo, "src/services/learn/go.mod", "module learn")
	write(t, f.d.Repo, "src/services/learn/main.go", "package main")
	listed := 0
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		if filepath.Base(dir) == "learn" {
			listed++
		}
		return fakeGoList(dir, tags, tests, patterns...)
	}
	s := lockSuite
	s.Programs = map[string][]string{".": {"learn"}, "other": {"learn"}}

	// Act
	set, err := SuiteInputs(f.d, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if listed != 1 || !set.Contains("src/services/learn/main.go") {
		t.Fatalf("listed the program %d times, placed=%v, want once and placed", listed, set.Contains("src/services/learn/main.go"))
	}
}

func TestAVitestSuitesEnvelopeIsItsTreeAndTheRunnersReporter(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "web/src/a.ts", "export {}")
	write(t, f.d.Repo, "web/node_modules/dep/index.js", "x")
	write(t, f.d.Repo, "tools/test/runner/vitest/items-reporter.mjs", "r")
	s := roster.Suite{Name: "web", Kind: roster.Vitest, Path: "web", Reuse: &roster.Reuse{Generated: []string{"web/node_modules/"}}}

	// Act
	set, err := SuiteInputs(f.d, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/web/src/a.ts", "/tools/test/runner/vitest/items-reporter.mjs", "/web/node_modules/dep/index.js"} {
		if !set.Contains(strings.TrimPrefix(p, "/")) {
			t.Errorf("the set does not place %s", p)
		}
	}
	k, err := ComputeKey(f.d.Repo, set, Facts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, hashed := k.Manifest["web/node_modules/dep/index.js"]; hashed {
		t.Error("a generated node_modules file was hashed")
	}
}

func TestAnUnknownSuiteKindHasNoEnvelope(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := roster.Suite{Name: "x", Kind: roster.Kind(99), Path: "bin/x.sh", Reuse: &roster.Reuse{}}

	// Act
	_, err := SuiteInputs(f.d, s)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "cannot derive") {
		t.Fatalf("err = %v, want the kind refused", err)
	}
}

func TestADeclaredFilesDirectoryListingIsPlacedToo(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	set, err := SuiteInputs(f.d, harnessSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(set.Dirs(), "bin") {
		t.Fatalf("Dirs = %v, want the declared file's directory listed", set.Dirs())
	}
}

// TestReuseHoldsAcrossCheckouts pins that a unit's key names its inputs'
// bytes and nothing of where they sit: a pass one workspace recorded is
// reused by another checkout on the host whose inputs for that unit are
// byte-identical, and not reused when one of them differs.
func TestReuseHoldsAcrossCheckouts(t *testing.T) {
	tests := []struct {
		name   string
		edit   bool
		reused bool
	}{
		{"identical inputs in another checkout reuse the pass", false, true},
		{"one differing input in another checkout runs the unit", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			a, b := newFixture(t), newFixture(t)
			b.d.Store = a.d.Store
			b.d.Head = func() (string, string, bool, error) { return "other-branch", "beef", false, nil }
			a.record(t, Reusing, run.Passed, a.decide(t, Reusing, harnessSuite, harnessUnits()))
			if tt.edit {
				write(t, b.d.Repo, "bin/lib-x.sh", "x() { false; }")
			}

			// Act
			v := b.decide(t, Reusing, harnessSuite, harnessUnits())

			// Assert
			if a.d.Repo == b.d.Repo {
				t.Fatal("the two fixtures share a checkout")
			}
			u := v.Units[0]
			if (u.Reused != nil) != tt.reused {
				t.Fatalf("reused = %v, want %v (why %s)", u.Reused != nil, tt.reused, u.Why)
			}
			if tt.reused && u.Reused.Checkout != a.d.Repo {
				t.Fatalf("the reused record names %s, want the checkout that passed it", u.Reused.Checkout)
			}
			if !tt.reused && u.Why.Kind != WhyInputsChanged {
				t.Fatalf("why = %s, want the changed input named", u.Why)
			}
		})
	}
}

func TestACancelledUnitRecordsNoOutcome(t *testing.T) {
	tests := []struct {
		name     string
		outcomes []run.Outcome
		wantLast bool
	}{
		{"every spec cancelled", []run.Outcome{run.Cancelled}, false},
		{"one spec passed, one cancelled", []run.Outcome{run.Passed, run.Cancelled}, false},
		{"one spec failed, one cancelled", []run.Outcome{run.Failed, run.Cancelled}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			v := f.decide(t, Reusing, harnessSuite, harnessUnits())
			var results []run.Result
			for i, o := range tt.outcomes {
				r := run.Result{Outcome: o}
				r.Spec.ID = fmt.Sprintf("harness#%02d", i)
				results = append(results, r)
			}

			// Act
			err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, results)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			last, ok, err := f.d.Store.Last("harness")
			if err != nil || ok != tt.wantLast || (ok && !last.Failed) {
				t.Fatalf("last = %+v %v (%v), want an outcome %v", last, ok, err, tt.wantLast)
			}
			if _, passed, _ := f.d.Store.Lookup("harness", v.Units[0].Key.Digest); passed {
				t.Fatal("a unit with a cancelled spec was recorded a pass")
			}
		})
	}
}

func TestTheEnvelopesProfileIsNotAWholeSuiteUnitsProfile(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	v := f.decide(t, Reusing, harnessSuite, harnessUnits())

	// Assert
	if v.EnvelopeProfile == v.Units[0].Profile || filepath.Base(v.EnvelopeProfile) != "harness.envelope.sb" {
		t.Fatalf("envelope %s, unit %s, want two files", v.EnvelopeProfile, v.Units[0].Profile)
	}
}

func TestADeclaredDirectoryWithoutItsSlashIsItsListingAlone(t *testing.T) {
	// Arrange
	f := newFixture(t)
	s := harnessSuite
	s.Reuse = &roster.Reuse{Inputs: []string{"prompts", "vocab/"}}

	// Act
	set, err := SuiteInputs(f.d, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(set.Dirs(), "prompts") || set.Contains("prompts/p.md") {
		t.Fatalf("Dirs %v, want prompts listed and none of its files readable", set.Dirs())
	}
	if !set.Contains("vocab/words.json") {
		t.Fatal("a declared subtree is not placed whole")
	}
}

// e2eSuite is a whole-suite e2e unit: the module tests/e2e/, a tagged vet, a
// program, and declared inputs of each kind.
var e2eSuite = roster.Suite{Name: "e2e", Kind: roster.E2E, Path: "tests/e2e", VetTags: []string{"perf"},
	Programs: map[string][]string{".": {"learn"}},
	Reuse:    &roster.Reuse{Inputs: []string{"tests/e2e/", "web/src/", "web/package-lock.json", "prompts/"}, Markdown: map[string][]string{"": {"prompts/"}}, Generated: []string{"web/node_modules/"}}}

func e2eFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	for p, body := range map[string]string{
		"tests/e2e/go.mod": "module e2e", "tests/e2e/a_test.go": "package e2e", "tests/e2e/AGENTS.md": "prose", "src/services/learn/go.mod": "module learn", "src/services/learn/main.go": "package main",
		"web/src/a.ts": "a", "web/package-lock.json": "{}", "web/node_modules/dep/i.js": "x", "web/node_modules/.package-lock.json": "{}", "web/dist/app.js": "built",
	} {
		write(t, f.d.Repo, p, body)
	}
	f.d.Ignored = Ignored{"web/dist/", "tests/e2e/out.log"}
	return f
}

func TestAnE2ESuiteRerunsOnlyForAChangeToWhatItDeclares(t *testing.T) {
	tests := []struct {
		name   string
		edit   string
		reused bool
	}{
		{name: "nothing changed", reused: true},
		{name: "an unrelated file", edit: "bin/lib-x.sh", reused: true},
		{name: "ignored build output", edit: "web/dist/app.js", reused: true},
		{name: "an ignored file among its sources", edit: "tests/e2e/out.log", reused: true},
		{name: "an installed dependency", edit: "web/node_modules/dep/i.js", reused: true},
		{name: "prose beside its sources", edit: "tests/e2e/AGENTS.md", reused: true},
		{name: "an e2e source", edit: "tests/e2e/a_test.go"},
		{name: "a webapp source", edit: "web/src/a.ts"},
		{name: "a lockfile", edit: "web/package-lock.json"},
		{name: "a brief", edit: "prompts/p.md"},
		{name: "a program's source", edit: "src/services/learn/main.go"},
		{name: "how the runner plans", edit: "tools/test/runner/main.go", reused: true},
		{name: "how the runner confines", edit: "tools/test/runner/internal/confine/confine.go"},
		{name: "how the runner starts a unit", edit: "tools/test/runner/internal/unitproc/unitproc.go"},
		{name: "how the runner reads a unit's report", edit: "tools/test/runner/internal/unitout/unitout.go"},
		{name: "how the runner judges", edit: "tools/test/runner/internal/verdict/verdict.go"},
	}
	units := harnessUnits
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := e2eFixture(t)
			f.record(t, Reusing, run.Passed, f.decide(t, Reusing, e2eSuite, units()))
			if tt.edit != "" {
				write(t, f.d.Repo, tt.edit, "edited")
			}

			// Act
			v := f.decide(t, Reusing, e2eSuite, units())

			// Assert
			if got := v.Units[0].Reused != nil; got != tt.reused {
				t.Fatalf("reused = %v, want %v (%s)", got, tt.reused, v.Units[0].Why)
			}
		})
	}
}

func TestAnE2EEnvelopeListsItsTaggedFilesPackagesAndLeavesOutTheRunner(t *testing.T) {
	// Arrange
	f := e2eFixture(t)
	write(t, f.d.Repo, "tagged/dep.go", "package dep")
	f.d.GoList = func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		pkgs, err := fakeGoList(dir, tags, tests, patterns...)
		mod := &GoModule{GoMod: filepath.Join(f.d.Repo, "tools", "test", "runner", "go.mod")}
		if tags == "perf" {
			pkgs = append(pkgs, GoPackage{ImportPath: "tagged", Dir: filepath.Join(f.d.Repo, "tagged"), Module: mod})
		}
		return pkgs, err
	}

	// Act
	set, err := SuiteInputs(f.d, e2eSuite)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !set.Contains("tagged/dep.go") {
		t.Error("the envelope does not place a tagged file's package")
	}
	for _, p := range []string{"tools/test/runner/main.go", "tools/test/runner/internal/verdict/verdict.go"} {
		if set.Contains(p) {
			t.Errorf("the envelope places the runner's %s, which each unit's own key holds", p)
		}
	}
}

func TestAnEnvelopeHoldsWhatItsDeclaredImportsImport(t *testing.T) {
	tests := []struct {
		name    string
		imports []string
		holds   []string
		fails   string
		// alone is a failure of the suite, and not of the run.
		alone bool
	}{
		{name: "a directory's files and what they import", imports: []string{"web/layer/"},
			holds: []string{"web/layer/a.ts", "web/other/helper.ts", "web/other/deeper.ts"}},
		{name: "one file and what it imports", imports: []string{"web/other/helper.ts"},
			holds: []string{"web/other/helper.ts", "web/other/deeper.ts"}},
		{name: "a directory holding no script", imports: []string{"web/data/"}, alone: true, fails: "holds no script file"},
		{name: "a file that is not there", imports: []string{"web/layer/gone.ts"}, alone: true, fails: "input web/layer/gone.ts is declared, but the checkout does not hold it"},
		{name: "a directory that is not there", imports: []string{"web/gone/"}, alone: true, fails: "input web/gone is declared, but the checkout does not hold it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := e2eFixture(t)
			for p, body := range map[string]string{
				"web/layer/a.ts": `import "../other/helper.js";`, "web/layer/out/ignored.ts": `import "./gone.js";`,
				"web/other/helper.ts": `export * from "./deeper.js";`, "web/other/deeper.ts": "export {};",
				"web/data/a.json": "{}",
			} {
				write(t, f.d.Repo, p, body)
			}
			f.d.Ignored = append(f.d.Ignored, "web/layer/out/")
			suite := e2eSuite
			suite.Reuse = &roster.Reuse{Imports: tt.imports}

			// Act
			set, err := SuiteInputs(f.d, suite)

			// Assert
			if tt.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tt.fails) || FailsItsSuiteAlone(err) != tt.alone {
					t.Fatalf("err = %v, want it to say %q", err, tt.fails)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range tt.holds {
				if !set.Contains("" + p) {
					t.Errorf("the envelope does not hold %s", p)
				}
			}
			if set.Contains("web/layer/out/ignored.ts") {
				t.Error("the envelope holds a file git ignores")
			}
		})
	}
}

// startFixture is a runner over a fixture whose git ignores ignored now.
func startFixture(t *testing.T, ignored Ignored) *Runner {
	t.Helper()
	f := newFixture(t)
	f.d.ListIgnored = func() (Ignored, error) { return ignored, nil }
	return &Runner{Deps: f.d, IgnoredList: filepath.Join(t.TempDir(), "ignored.json")}
}

func TestStartDecidingReadsWhatTheBuildsLeftIgnored(t *testing.T) {
	// Arrange: a list read before the builds, and a cache already used.
	want := Ignored{".git/", "prompts/node_modules/"}
	r := startFixture(t, want)
	before := NewHashCache()
	r.Deps.Ignored, r.Deps.Hashes = Ignored{".git/"}, before

	// Act
	err := r.StartDeciding()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Deps.Ignored, want) {
		t.Errorf("Ignored = %q, want %q", r.Deps.Ignored, want)
	}
	if r.Deps.Hashes == nil || r.Deps.Hashes == before {
		t.Errorf("the phase did not start with a cache of its own")
	}
	handed, err := testenv.ReadIgnored(func(string) string { return r.IgnoredList })
	if err != nil || handed.Repo != r.Deps.Repo || !slices.Equal(handed.Ignored, want) {
		t.Errorf("the units are handed %+v (%v), want the same list", handed, err)
	}
}

func TestAFailedStartOfDecidingStartsNothing(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(r *Runner)
		want  string
	}{
		{"no lister", func(r *Runner) { r.Deps.ListIgnored = nil }, "no ListIgnored"},
		{"no reader of the generated code", func(r *Runner) { r.Deps.ReadBindings = nil }, "no ReadBindings"},
		{"generated code that does not read", func(r *Runner) {
			r.Deps.ReadBindings = func() (*Bindings, error) { return nil, errors.New("no raw descriptor") }
		}, "no raw descriptor"},
		{"a failed listing", func(r *Runner) {
			r.Deps.ListIgnored = func() (Ignored, error) { return nil, errors.New("ls-files failed") }
		}, "ls-files failed"},
		{"an unwritable list", func(r *Runner) { r.IgnoredList = filepath.Join(r.Deps.Repo, "gone", "ignored.json") }, "write the ignored list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := startFixture(t, Ignored{"built/"})
			tt.spoil(r)

			// Act
			err := r.StartDeciding()

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if r.Deps.Ignored != nil || r.Deps.Hashes != nil {
				t.Fatalf("a failed start left Ignored %q and a cache %v", r.Deps.Ignored, r.Deps.Hashes != nil)
			}
		})
	}
}

func TestDecidingBeforeThePhaseStartsIsABug(t *testing.T) {
	// Arrange
	r := startFixture(t, nil)
	defer func() {
		if got := recover(); got == nil || !strings.Contains(got.(string), "decided before StartDeciding") {
			t.Fatalf("recovered %v, want the early decision refused", got)
		}
	}()

	// Act
	_, _ = r.Decide(harnessSuite, harnessUnits(), Reusing, nil)
}
