package suites

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
)

// plannedSuite's units are a Go module's: its items are tests, never files.
var plannedSuite = roster.Suite{Name: "m", Kind: roster.GoModule, Path: "m", Reuse: &roster.Reuse{}}

var plannedLayout = Layout{Repo: "/repo", Work: "/work", Self: "/work/testrun"}

func plannedSpec(id string, argv []string, deps ...string) run.Spec {
	return run.Spec{Unit: sched.Unit{ID: id, Deps: deps}, Argv: argv, Dir: "/repo/m"}
}

func TestPlannedSpellsAUnitAndEverythingItWaitsFor(t *testing.T) {
	// Arrange: a split waiting for a check, which waits for a build.
	u := Units{
		Atomic: []run.Spec{
			plannedSpec("m:build", []string{"/work/testrun", "build-tests", "/repo/m"}),
			plannedSpec("m:check", []string{"/bin/sh", "-c", `"/work/testrun" check-test`}, "m:build"),
			plannedSpec("m:other", []string{"true"}),
		},
		Splits: []Split{{Group: "m:a", Items: []string{"TestB", "TestA"}, Deps: []string{"m:check"}, Chunk: func(id string, items []string) run.Spec {
			sp := plannedSpec(id, append([]string{"/work/bin/a.test"}, items...))
			sp.Env = []string{"OUT=/work/" + id}
			sp.Items = func([]byte) (map[string]float64, error) { return nil, nil }
			sp.Tests = func([]byte, bool) ([]unitout.Test, error) { return nil, nil }
			return sp
		}}},
	}

	// Act
	got, err := Planned(plannedLayout, plannedSuite, u)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := Invocation{
		Commands: []string{"build-tests", "check-test"},
		Specs: []string{
			`argv=["/bin/sh" "-c" "\"<testrun>\" check-test"] dir="<repo>/m" env=[] reads=[]`,
			`argv=["<testrun>" "build-tests" "<repo>/m"] dir="<repo>/m" env=[] reads=[]`,
			`argv=["<work>/bin/a.test" "<item>"] dir="<repo>/m" env=["OUT=<work>/<unit>"] reads=["items" "tests"] items=["TestA" "TestB"]`,
		},
	}
	if !reflect.DeepEqual(got.Invocations["m:a"], want) {
		t.Fatalf("invocation = %+v\nwant %+v", got.Invocations["m:a"], want)
	}
	if all := got.Invocations.All(); !slices.Equal(all, []string{"m:a", "m:build", "m:check", "m:other"}) {
		t.Errorf("All = %v", all)
	}
}

func TestPlannedSpellsASharedStartBesideThePlainOne(t *testing.T) {
	// Arrange: a split whose chunks may start from an image, made one way or
	// another.
	planned := func(dump string) Units {
		return Units{Splits: []Split{{
			Group: "m:a", Items: []string{"a"},
			Chunk: func(id string, _ []string) run.Spec { return plannedSpec(id, []string{"plain"}) },
			Prepared: &Prepared{
				Unit:  plannedSpec("m:image", []string{dump}),
				Chunk: func(id string, _ []string) run.Spec { return plannedSpec(id, []string{"from-image"}) },
			},
		}}}
	}
	files := roster.Suite{Name: "m", Kind: roster.ERT}
	specs := func(u Units) []string {
		t.Helper()
		got, err := Planned(plannedLayout, files, u)
		if err != nil {
			t.Fatal(err)
		}
		if all := got.Invocations.All(); !slices.Equal(all, []string{FileInvocation("a")}) {
			t.Fatalf("All = %v, want the plan's one file alone", all)
		}
		return got.Invocations[FileInvocation("a")].Specs
	}

	// Act
	one, other := specs(planned("dump")), specs(planned("dump-anew"))

	// Assert
	want := []string{
		`argv=["dump"] dir="<repo>/m" env=[] reads=[]`,
		`argv=["from-image"] dir="<repo>/m" env=[] reads=[]`,
		`argv=["plain"] dir="<repo>/m" env=[] reads=[]`,
	}
	if !slices.Equal(one, want) {
		t.Errorf("specs = %q\nwant %q", one, want)
	}
	if slices.Equal(one, other) {
		t.Error("an image made another way leaves its split's invocation as it was")
	}
}

func TestPlannedHoldsWhatThePlanFoundToRunInEachUnit(t *testing.T) {
	split := func(items ...string) Units {
		return Units{Splits: []Split{{Group: "m:a", Items: items, Chunk: func(id string, items []string) run.Spec {
			return plannedSpec(id, append([]string{"run"}, items...))
		}}}}
	}
	placedInFour := split("TestA", "TestB")
	placedInFour.Splits[0].MinChunks = 4
	files := roster.Suite{Name: "m", Kind: roster.Vitest}
	tests := []struct {
		name       string
		suite      roster.Suite
		unit       string
		a, b       Units
		wantTheOne bool
	}{
		{name: "a test found that was missed before is another unit", suite: plannedSuite, unit: "m:a", a: split("TestA"), b: split("TestA", "TestB")},
		{name: "the order they were found in is not", suite: plannedSuite, unit: "m:a", a: split("TestA", "TestB"), b: split("TestB", "TestA"), wantTheOne: true},
		{name: "the least number of units it is placed in is not", suite: plannedSuite, unit: "m:a", a: split("TestA", "TestB"), b: placedInFour, wantTheOne: true},
		{name: "a batch's other files are not a file's", suite: files, unit: FileInvocation("a.test.ts"), a: split("a.test.ts"), b: split("a.test.ts", "b.test.ts"), wantTheOne: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			a, errA := Planned(plannedLayout, tt.suite, tt.a)
			b, errB := Planned(plannedLayout, tt.suite, tt.b)

			// Assert
			if errA != nil || errB != nil {
				t.Fatal(errA, errB)
			}
			if got := reflect.DeepEqual(a.Invocations[tt.unit], b.Invocations[tt.unit]); got != tt.wantTheOne || len(a.Invocations[tt.unit].Specs) == 0 {
				t.Fatalf("the same = %v, want %v: %+v and %+v", got, tt.wantTheOne, a.Invocations, b.Invocations)
			}
		})
	}
}

func TestPlannedSpellsWhatABatchedSuitesUnitsWaitFor(t *testing.T) {
	// Arrange: two files of one batch wait for a shared build, one of them for
	// a daemon's too, and a report waits for the batch.
	files := roster.Suite{Name: "m", Kind: roster.Vitest}
	u := Units{
		Atomic: []run.Spec{
			plannedSpec("m:build", []string{"build"}),
			plannedSpec("m:daemon", []string{"daemon"}),
			plannedSpec("m:coverage", []string{"report"}, "m/pooled"),
		},
		Splits: []Split{{
			Group: "m/pooled", Items: []string{"a", "b"},
			Deps: []string{"m:build", "m:daemon"}, ItemDeps: map[string][]string{"b": {"m:daemon"}},
			Chunk: func(id string, items []string) run.Spec {
				return plannedSpec(id, append([]string{"run"}, items...))
			},
		}},
	}

	// Act
	got, err := Planned(plannedLayout, files, u)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	line := func(argv string) string { return "argv=[" + argv + `] dir="<repo>/m" env=[] reads=[]` }
	for id, want := range map[string][]string{
		FileInvocation("a"): {line(`"build"`), line(`"run" "a"`)},
		FileInvocation("b"): {line(`"build"`), line(`"daemon"`), line(`"run" "b"`)},
		"m:coverage":        {line(`"build"`), line(`"daemon"`), line(`"report"`), line(`"run" "a"`), line(`"run" "b"`)},
	} {
		if specs := got.Invocations[id].Specs; !slices.Equal(specs, want) {
			t.Errorf("%s is spelled %q\nwant %q", id, specs, want)
		}
	}
	if _, held := got.Invocations["m/pooled"]; held {
		t.Error("the batch itself is spelled, though its files are the units")
	}
}

func TestPlannedRefusesWhatItCannotSpell(t *testing.T) {
	told := plannedSpec("m:x", []string{"true"})
	told.Env = []string{"RUNNER=/work/testrun"}
	tests := []struct {
		name string
		spec run.Spec
		want string
	}{
		{"a dependency the plan does not hold", plannedSpec("m:x", []string{"true"}, "m:gone"), "m:gone"},
		{"the runner's binary with no subcommand", plannedSpec("m:x", []string{"/work/testrun", "--flag"}), "no subcommand"},
		{"the runner's binary told through the environment", told, "RUNNER=<testrun>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := Planned(plannedLayout, plannedSuite, Units{Atomic: []run.Spec{tt.spec}})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q in it", err, tt.want)
			}
		})
	}
}

func TestMerge(t *testing.T) {
	inv := Invocations{
		"a": {Specs: []string{"build", "run a"}, Commands: []string{"build-tests"}},
		"b": {Specs: []string{"build", "run b"}, Commands: []string{"build-tests", "vet-check"}},
	}
	tests := []struct {
		name    string
		ids     []string
		want    Invocation
		wantErr string
	}{
		{name: "what two units share counts once", ids: []string{"b", "a"},
			want: Invocation{Specs: []string{"build", "run a", "run b"}, Commands: []string{"build-tests", "vet-check"}}},
		{name: "a unit the plan does not hold", ids: []string{"a", "gone"}, wantErr: "gone"},
		{name: "no unit at all", wantErr: "no unit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := inv.Merge(tt.ids)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Merge = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestOfPackageNamesOnlyThatPackagesUnits(t *testing.T) {
	inv := Invocations{"m:a": {}, "m:a:vet": {}, "m:ab": {}, "m:a/b": {}, "m:a[integration]": {}, "m:a[integration]:prebuild": {}, "m:build": {}}
	tests := []struct {
		name, rel, tags string
		want            []string
	}{
		{"its tests and its vet", "a", "", []string{"m:a", "m:a:vet"}},
		{"under a tagged pass", "a", "integration", []string{"m:a[integration]", "m:a[integration]:prebuild"}},
		{"a package the plan does not hold", "z", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := inv.OfPackage("m", tt.rel, tt.tags)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("OfPackage = %v, want %v", got, tt.want)
			}
		})
	}
}

// goModuleCheckout writes a module m with two tested packages.
func goModuleCheckout(t *testing.T) (string, roster.Suite) {
	t.Helper()
	repo := t.TempDir()
	for p, body := range map[string]string{
		"m/go.mod": "module m\n\ngo 1.23\n",
		"m/a/a.go": "package a\n", "m/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"m/b/b.go": "package b\n", "m/b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
	} {
		abs := filepath.Join(repo, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo, roster.Suite{Name: "m", Kind: roster.GoModule, Path: "m", Reuse: &roster.Reuse{}}
}

func TestAPackagesInvocationIsTheSameInEveryRunAndCheckout(t *testing.T) {
	// Arrange
	invocations := make([]Invocations, 2)
	for i := range invocations {
		repo, s := goModuleCheckout(t)
		work := t.TempDir()

		// Act
		u, err := goModuleUnitsForPackages(Layout{Repo: repo, Work: work, Self: filepath.Join(work, "testrun")}, s, filepath.Join(repo, "m"), []string{"a", "b"})
		if err != nil {
			t.Fatal(err)
		}
		if u, err = Planned(Layout{Repo: repo, Work: work, Self: filepath.Join(work, "testrun")}, s, u); err != nil {
			t.Fatal(err)
		}
		invocations[i] = u.Invocations
	}

	// Assert
	if !reflect.DeepEqual(invocations[0], invocations[1]) {
		t.Fatalf("one plan's invocations = %+v\nanother's %+v", invocations[0], invocations[1])
	}
	a, err := invocations[0].Merge(invocations[0].OfPackage("m", "a", ""))
	if err != nil {
		t.Fatal(err)
	}
	if spelled := strings.Join(a.Specs, "\n"); strings.Contains(spelled, "./b") {
		t.Errorf("package a's invocation names its module's other package:\n%s", spelled)
	}
	for _, c := range []string{"build-tests", "exec-test"} {
		if !slices.Contains(a.Commands, c) {
			t.Errorf("package a's commands = %v, want %s among them", a.Commands, c)
		}
	}
}
