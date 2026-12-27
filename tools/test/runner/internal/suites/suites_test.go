package suites

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/clock/census"
	"zettel/logging/zettelhome"
	"zettel/testrun/internal/cover"
	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
	"zettel/testrun/testenv"
)

// assertMentions fails unless err is an error naming every one of want.
func assertMentions(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want one mentioning %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err = %v, want it to mention %q", err, w)
		}
	}
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func TestPinnedEnvBoundsEveryUnitsParallelism(t *testing.T) {
	tests := []struct {
		name             string
		goflags, godebug string
		want             []string
	}{
		{"nothing inherited", "", "", []string{"GOFLAGS=-gcflags=all=-dwarf=false -p=1 -trimpath", "GODEBUG=goindex=0", "GOMAXPROCS=2"}},
		{"the caller's flags stay ahead of the pins", "-race", "", []string{"GOFLAGS=-gcflags=all=-dwarf=false -race -p=1 -trimpath", "GODEBUG=goindex=0", "GOMAXPROCS=2"}},
		{"the caller's own compile flags stand over the runner's", "-gcflags=all=-N", "", []string{"GOFLAGS=-gcflags=all=-dwarf=false -gcflags=all=-N -p=1 -trimpath", "GODEBUG=goindex=0", "GOMAXPROCS=2"}},
		{"stray spaces collapse", "  -race  -v ", "", []string{"GOFLAGS=-gcflags=all=-dwarf=false -race -v -p=1 -trimpath", "GODEBUG=goindex=0", "GOMAXPROCS=2"}},
		{"the caller's debug settings stay, the module index off whatever they say", "", "gctrace=1,goindex=1", []string{"GOFLAGS=-gcflags=all=-dwarf=false -p=1 -trimpath", "GODEBUG=gctrace=1,goindex=1,goindex=0", "GOMAXPROCS=2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv("GOFLAGS", tt.goflags)
			t.Setenv("GODEBUG", tt.godebug)

			// Act
			got := PinnedEnv()

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PinnedEnv = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCallersGoFlags(t *testing.T) {
	tests := []struct{ name, inherited, want string }{
		{"nothing inherited", "", ""},
		{"only the runner's own flags", "-trimpath -gcflags=all=-dwarf=false", ""},
		{"the caller's flags among the runner's", "-trimpath -race -gcflags=all=-dwarf=false -v", "-race -v"},
		{"the caller's compile flags after the runner's still stand", "-gcflags=all=-dwarf=false -gcflags=all=-N", "-gcflags=all=-N"},
		{"the runner's compile flags after the caller's still undo them", "-gcflags=all=-N -gcflags=all=-dwarf=false", "-gcflags=all=-N -gcflags=all=-dwarf=false"},
		{"two dashes are one flag", "--gcflags=all=-N -gcflags=all=-dwarf=false", "--gcflags=all=-N -gcflags=all=-dwarf=false"},
		{"a flag that only begins alike", "-trimpath=false", "-trimpath=false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := CallersGoFlags(tt.inherited)

			// Assert
			if got != tt.want {
				t.Fatalf("CallersGoFlags(%q) = %q, want %q", tt.inherited, got, tt.want)
			}
		})
	}
}

func TestEveryBuiltSpecCarriesThePins(t *testing.T) {
	// Arrange: a script suite and a hand-built spec share one constructor.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "bin", "t.sh"), "#!/bin/sh\n", 0o755)
	l := Layout{Repo: dir}

	// Act
	u, err := Build(l, roster.Suite{Name: "s", Kind: roster.Script, Path: "bin/t.sh"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, pin := range PinnedEnv() {
		found := false
		for _, e := range u.Atomic[0].Env {
			found = found || e == pin
		}
		if !found {
			t.Fatalf("spec env %v lacks the pin %q", u.Atomic[0].Env, pin)
		}
	}
}

func TestScriptUnits(t *testing.T) {
	tests := []struct {
		name     string
		suite    roster.Suite
		arrange  func(t *testing.T, repo string)
		wantArgv func(repo string) []string
		wantErr  string
	}{
		{
			name:  "a script runs with its arguments",
			suite: roster.Suite{Name: "proto", Kind: roster.Script, Path: "bin/r.sh", Args: []string{"proto"}},
			arrange: func(t *testing.T, repo string) {
				write(t, filepath.Join(repo, "bin", "r.sh"), "#!/bin/sh\n", 0o755)
			},
			wantArgv: func(repo string) []string { return []string{filepath.Join(repo, "bin", "r.sh"), "proto"} },
		},
		{
			name:    "a missing script is refused",
			suite:   roster.Suite{Name: "x", Kind: roster.Script, Path: "bin/none.sh"},
			arrange: func(*testing.T, string) {},
			wantErr: "x's runner",
		},
		{
			name:  "a script that is not executable is refused",
			suite: roster.Suite{Name: "x", Kind: roster.Script, Path: "bin/r.sh"},
			arrange: func(t *testing.T, repo string) {
				write(t, filepath.Join(repo, "bin", "r.sh"), "#!/bin/sh\n", 0o644)
			},
			wantErr: "is not executable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			repo := t.TempDir()
			tt.arrange(t, repo)
			l := Layout{Repo: repo}

			// Act
			u, err := scriptUnits(l, tt.suite)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Atomic[0].Argv; !reflect.DeepEqual(got, tt.wantArgv(repo)) {
				t.Fatalf("argv = %v, want %v", got, tt.wantArgv(repo))
			}
		})
	}
}

func TestScriptUnitsInstallTheNpmDepsTheirScriptReads(t *testing.T) {
	tests := []struct {
		name    string
		deps    string
		ensure  string
		wantRan string
		wantErr string
	}{
		{name: "the declared package is installed first", deps: "pkg", ensure: "#!/bin/sh\necho \"$1\" > \"$(dirname \"$0\")/ran\"\n", wantRan: "pkg"},
		{name: "a suite declaring none installs nothing", ensure: "#!/bin/sh\necho \"$1\" > \"$(dirname \"$0\")/ran\"\n"},
		{name: "a failed install fails the suite", deps: "pkg", ensure: "#!/bin/sh\necho no network >&2\nexit 1\n", wantErr: "no network"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			write(t, filepath.Join(dir, "bin", "r.sh"), "#!/bin/sh\n", 0o755)
			write(t, filepath.Join(dir, "tools", "build", "ensure-deps.sh"), tt.ensure, 0o755)

			// Act
			_, err := scriptUnits(Layout{Repo: dir}, roster.Suite{Name: "x", Kind: roster.Script, Path: "bin/r.sh", NpmDeps: tt.deps})

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ran, err := os.ReadFile(filepath.Join(dir, "tools", "build", "ran"))
			if tt.wantRan == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("installed %q (%v), want nothing installed", ran, err)
				}
				return
			}
			if want := filepath.Join(dir, tt.wantRan) + "\n"; string(ran) != want {
				t.Fatalf("installed %q (%v), want %q", ran, err, want)
			}
		})
	}
}

func TestScriptUnitsAreToldWhereTheyKeepWhatTheyMake(t *testing.T) {
	tests := []struct {
		name, keeps, home, want string
		wantErr                 bool
	}{
		{name: "a suite that keeps nothing is told of nowhere", home: "/z"},
		{name: "a suite's directory lies in Zettel's home", keeps: "test-x", home: "/z", want: UnitKeptEnv + "=/z/test-x"},
		{name: "a home that cannot be resolved fails", keeps: "test-x", home: "relative", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv(zettelhome.Env, tt.home)
			repo := t.TempDir()
			write(t, filepath.Join(repo, "bin", "e.sh"), "#!/bin/sh\n", 0o755)

			// Act
			u, err := scriptUnits(Layout{Repo: repo}, roster.Suite{Name: "e", Path: "bin/e.sh", Keeps: tt.keeps})

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want an error %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			sp := u.Atomic[0]
			i := slices.IndexFunc(sp.Env, func(kv string) bool { return strings.HasPrefix(kv, UnitKeptEnv+"=") })
			if sp.Keeps != (tt.want != "") || (i >= 0) != (tt.want != "") || (i >= 0 && sp.Env[i] != tt.want) {
				t.Fatalf("spec keeps %v with env %v, want %q", sp.Keeps, sp.Env, tt.want)
			}
		})
	}
}

func TestScriptUnitsCarryTheirWidth(t *testing.T) {
	tests := []struct {
		name      string
		slots     int
		wantSlots int
		wantEnv   string
		wantErr   string
	}{
		{name: "an ordinary script is one slot and is told so", slots: 0, wantSlots: 0, wantEnv: "ZETTEL_UNIT_SLOTS=1"},
		{name: "a wide script holds its width and is told it", slots: 4, wantSlots: 4, wantEnv: "ZETTEL_UNIT_SLOTS=4"},
		{name: "a negative width is refused", slots: -1, wantErr: "suites: e has a negative width -1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			repo := t.TempDir()
			write(t, filepath.Join(repo, "bin", "e.sh"), "#!/bin/sh\n", 0o755)

			// Act
			u, err := scriptUnits(Layout{Repo: repo}, roster.Suite{Name: "e", Path: "bin/e.sh", Slots: tt.slots})

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			sp := u.Atomic[0]
			if sp.Slots != tt.wantSlots || !slices.Contains(sp.Env, tt.wantEnv) {
				t.Fatalf("spec slots %d env %v, want slots %d and %q", sp.Slots, sp.Env, tt.wantSlots, tt.wantEnv)
			}
		})
	}
}

func TestParseScriptList(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    []string
		wantErr string
	}{
		{name: "ordered names", out: "core\nstamps\n", want: []string{"core", "stamps"}},
		{name: "no names", wantErr: "no items listed"},
		{name: "empty line", out: "core\n\nstamps\n", wantErr: "invalid item name"},
		{name: "space", out: "not one\n", wantErr: "invalid item name"},
		{name: "comma", out: "not,one\n", wantErr: "invalid item name"},
		{name: "duplicate", out: "core\ncore\n", wantErr: "listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := parseScriptList([]byte(tt.out))

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseScriptList = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestSplitScriptUnitsChunkSelectedItems(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "bin", "harness.sh")
	suite := roster.Suite{Name: "harness", Kind: roster.SplitScript, MinUnits: 2}
	units := splitScriptUnitsForItems(path, suite, []string{"core", "stamps"})

	// Act
	spec := units.Splits[0].Chunk("harness-1", []string{"stamps", "core"})
	got, err := spec.Items([]byte("noise\nTESTRUN-ITEM stamps 2.5\nTESTRUN-ITEM core 1.25\n"))

	// Assert
	if got := units.Splits[0].MinChunks; got != 2 {
		t.Fatalf("least chunks = %d, want the suite's MinUnits, 2", got)
	}
	if want := []string{path, "--only", "stamps,core"}; !reflect.DeepEqual(spec.Argv, want) {
		t.Fatalf("argv = %v, want %v", spec.Argv, want)
	}
	if spec.Dir != filepath.Dir(path) {
		t.Fatalf("dir = %q, want %q", spec.Dir, filepath.Dir(path))
	}
	if err != nil || got["stamps"] != 2.5 || got["core"] != 1.25 {
		t.Fatalf("Items = %v, %v", got, err)
	}
}

func TestEverySourceTheScriptListsIsCheckedInAUnitOfItsOwn(t *testing.T) {
	// Arrange
	module := t.TempDir()
	script := filepath.Join(module, "bin", "bc.sh")
	write(t, script, "#!/bin/sh\n[ \"$1\" = --list ] && printf '%s\\n' src/emacs/lisp/a.el src/emacs/lisp/b.el src/emacs/init/init.el\n", 0o755)
	s := roster.Suite{Name: "bc", Kind: roster.SourceCheck, Path: "bin/bc.sh", Reuse: &roster.Reuse{}}

	// Act
	u, err := Build(Layout{Repo: module, Work: "/work", Self: "/work/testrun"}, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	batches := map[string][]string{}
	for _, sp := range u.Splits {
		batches[sp.Group] = sp.Items
	}
	if want := map[string][]string{"bc/src/emacs/lisp/a.el": {"src/emacs/lisp/a.el"}, "bc/src/emacs/lisp/b.el": {"src/emacs/lisp/b.el"}, "bc/src/emacs/init/init.el": {"src/emacs/init/init.el"}}; !reflect.DeepEqual(batches, want) || len(u.Atomic) != 0 {
		t.Fatalf("batches = %v beside %v, want %v alone", batches, u.Atomic, want)
	}
	one := u.Splits[2].Chunk("bc/src/emacs/lisp/b.el#00", u.Splits[2].Items)
	if want := []string{script, "--only", "src/emacs/lisp/b.el"}; !slices.Equal(one.Argv, want) {
		t.Errorf("argv = %v, want %v", one.Argv, want)
	}
	if !u.Splits[2].OneThread {
		t.Error("the check is not costed as the one thread it is")
	}
	tests, err := one.Tests([]byte("FAIL: src/emacs/lisp/b.el\nTESTRUN-ITEM src/emacs/lisp/b.el 1\n"), false)
	if err != nil || len(tests) != 1 || tests[0].File != "src/emacs/lisp/b.el" || tests[0].Outcome != unitout.Fail {
		t.Errorf("tests = %+v, %v; want b.el failed", tests, err)
	}
	if got := u.Invocations[FileInvocation("src/emacs/init/init.el")].Specs; len(got) != 1 || !strings.Contains(got[0], `"--only" "src/emacs/init/init.el"`) {
		t.Errorf("init.el is spelled %q, want its own check", got)
	}
}

func TestERTRoster(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    []string
		wantErr string
	}{
		{
			name: "the aggregator's load list in its order",
			body: `(load (expand-file-name "test-helpers.el" dir) nil t)
  (load (expand-file-name "test-b.el" dir) nil t)
  (load (expand-file-name "test-a.el" dir) nil t)`,
			want: []string{"test-helpers.el", "test-b.el", "test-a.el"},
		},
		{
			name:    "the helpers must come first",
			body:    `(load (expand-file-name "test-a.el" dir) nil t)`,
			wantErr: "must load test-helpers.el first",
		},
		{
			name: "a file loaded twice is refused",
			body: `(load (expand-file-name "test-helpers.el" dir) nil t)
(load (expand-file-name "test-a.el" dir) nil t)
(load (expand-file-name "test-a.el" dir) nil t)`,
			wantErr: "loads test-a.el twice",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			write(t, filepath.Join(dir, ertAggregator), tt.body, 0o644)

			// Act
			got, err := ERTRoster(dir)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ERTRoster = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestERTFiles(t *testing.T) {
	aggregator := `(load (expand-file-name "test-helpers.el" dir) nil t)
(load (expand-file-name "test-b.el" dir) nil t)
(load (expand-file-name "test-a.el" dir) nil t)`
	tests := []struct {
		name       string
		suite      roster.Suite
		aggregator string
		files      []string
		wantItems  []string
		wantErr    string
	}{
		{
			name:       "an aggregated suite runs its whole roster, the helpers included",
			suite:      roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"},
			aggregator: aggregator,
			files:      []string{"test-rules-x.el"},
			wantItems:  []string{"test-helpers.el", "test-b.el", "test-a.el"},
		},
		{
			name:       "a globbed suite runs its matches in name order",
			suite:      roster.Suite{Name: "ert-rules", Kind: roster.ERT, Path: "src/emacs/lisp", ERTFiles: "test-rules-*.el"},
			aggregator: aggregator,
			files:      []string{"test-rules-z.el", "test-rules-a.el", "test-a.el"},
			wantItems:  []string{"test-rules-a.el", "test-rules-z.el"},
		},
		{
			name:    "a glob matching nothing is refused",
			suite:   roster.Suite{Name: "ert-rules", Kind: roster.ERT, Path: "src/emacs/lisp", ERTFiles: "test-rules-*.el"},
			files:   []string{"test-a.el"},
			wantErr: "match nothing",
		},
		{
			name:  "an aggregator loading a file another suite's glob runs is refused",
			suite: roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"},
			aggregator: `(load (expand-file-name "test-helpers.el" dir) nil t)
(load (expand-file-name "test-rules-x.el" dir) nil t)`,
			wantErr: "which the ert-rules suite runs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			if tt.aggregator != "" {
				write(t, filepath.Join(dir, ertAggregator), tt.aggregator, 0o644)
			}
			for _, f := range tt.files {
				write(t, filepath.Join(dir, f), "", 0o644)
			}

			// Act
			got, err := ERTFiles(dir, tt.suite)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.wantItems) {
				t.Fatalf("ERTFiles = %v, %v; want %v", got, err, tt.wantItems)
			}
		})
	}
}

func TestERTRosterOfAMissingAggregatorFails(t *testing.T) {
	// Act
	_, err := ERTRoster(t.TempDir())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "read the ERT aggregator") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheRealERTRosterMatchesEveryTestFile(t *testing.T) {
	// Arrange: some ERT suite must run every src/emacs/lisp/test-*.el that defines
	// tests (the aggregator's load list, or a suite's own glob): a file none
	// runs fails nothing.
	lisp := filepath.Join("..", "..", "..", "..", "..", "src", "emacs", "lisp")
	files, err := filepath.Glob(filepath.Join(lisp, "test-*.el"))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	onRoster := map[string]bool{}
	for _, s := range roster.Suites {
		if s.Kind != roster.ERT {
			continue
		}
		items, err := ERTFiles(lisp, s)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range items {
			onRoster[f] = true
		}
	}

	// Assert
	deftest := regexp.MustCompile(`(?m)^\(ert-deftest `)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if deftest.Match(data) && !onRoster[filepath.Base(f)] {
			t.Errorf("%s defines tests but src/emacs/lisp/test-zettel.el does not load it and no ERT suite's glob matches it", filepath.Base(f))
		}
	}
}

func TestLispList(t *testing.T) {
	// Act
	got := lispList([]string{"a.el", `q"uote.el`})

	// Assert
	if want := `'("a.el" "q\"uote.el")`; got != want {
		t.Fatalf("lispList = %s, want %s", got, want)
	}
}

func TestGoTopLevelTests(t *testing.T) {
	// Arrange: a package with a tagged-out file, helpers, a benchmark, TestMain,
	// a lowercase "Testing" lookalike, a fuzz target, and two examples of which
	// only the one with an output comment is run by go test.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.24\n", 0o644)
	write(t, filepath.Join(dir, "x.go"), "package x\n\nfunc F() {}\n", 0o644)
	write(t, filepath.Join(dir, "a_test.go"), `package x
import "testing"
func TestMain(m *testing.M) {}
func TestB(t *testing.T) {}
func TestA(t *testing.T) {}
func Testing(t *testing.T) {}
func TestHelper(x int) {}
func BenchmarkX(b *testing.B) {}
func FuzzParse(f *testing.F) {}
type s struct{}
func (s) TestMethod(t *testing.T) {}
func ExampleF() {
	F()
	// Output:
}
func ExampleF_quiet() {
	F()
}
`, 0o644)
	write(t, filepath.Join(dir, "tagged_test.go"), "//go:build perf\n\npackage x\nimport \"testing\"\nfunc TestPerf(t *testing.T) {}\n", 0o644)
	write(t, filepath.Join(dir, "ext_test.go"), "package x_test\nimport \"testing\"\nfunc TestExternal(t *testing.T) {}\n", 0o644)

	// Act
	got, err := GoTopLevelTestsTagged(dir, "")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ExampleF", "FuzzParse", "TestA", "TestB", "TestExternal"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GoTopLevelTestsTagged = %v, want %v", got, want)
	}
}

func TestGoTopLevelTestsOfADirectoryWithoutGoIsEmpty(t *testing.T) {
	// Act
	got, err := GoTopLevelTestsTagged(t.TempDir(), "")

	// Assert
	if err != nil || len(got) != 0 {
		t.Fatalf("GoTopLevelTestsTagged = %v, %v; want nothing", got, err)
	}
}

func goPackageFixture(t *testing.T, tests string) string {
	t.Helper()
	module := t.TempDir()
	write(t, filepath.Join(module, "go.mod"), "module x\n\ngo 1.24\n", 0o644)
	write(t, filepath.Join(module, "p", "p.go"), "package p\n", 0o644)
	write(t, filepath.Join(module, "p", "p_test.go"), "package p\nimport \"testing\"\n"+tests, 0o644)
	return module
}

func TestGoPkgUnits(t *testing.T) {
	tests := []struct {
		name      string
		covDir    bool
		parallel  roster.Parallel
		wantChunk []string
		wantSlots int
	}{
		{
			name:      "a covered package's chunk writes counters",
			covDir:    true,
			wantChunk: []string{"/testrun", "exec-test", "BIN", "-test.count=1", "-test.v", "-test.parallel=1", "-test.timeout=10m", "-test.run=^(TestA)$", "-test.gocoverdir=COV"},
		},
		{
			name:      "an uncovered package's chunk runs its binary plain",
			wantChunk: []string{"/testrun", "exec-test", "BIN", "-test.count=1", "-test.v", "-test.parallel=1", "-test.timeout=10m", "-test.run=^(TestA)$"},
		},
		{
			name:      "a wait-bound package overlaps its tests in a chunk at its width",
			parallel:  roster.Parallel{Tests: 4, Slots: 2},
			wantSlots: 2,
			wantChunk: []string{"/testrun", "exec-test", "BIN", "-test.count=1", "-test.v", "-test.parallel=4", "-test.timeout=10m", "-test.run=^(TestA)$"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			module := goPackageFixture(t, "func TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n")
			bin := filepath.Join(t.TempDir(), "p.test")
			cov := ""
			if tt.covDir {
				cov = filepath.Join(t.TempDir(), "cov")
			}
			p := goPkg{Suite: "m", Module: module, Rel: "p", Bin: bin, Self: "/testrun", After: "m:build", CovDir: cov, Parallel: tt.parallel}

			// Act
			check, split, err := p.units()

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			subst := func(argv []string) []string {
				out := []string{}
				for _, a := range argv {
					a = strings.ReplaceAll(a, bin, "BIN")
					if cov != "" {
						a = strings.ReplaceAll(a, cov, "COV")
					}
					out = append(out, a)
				}
				return out
			}
			if check != nil {
				t.Fatalf("a package with tests got a compiled-check unit %s", check.ID)
			}
			if split == nil || split.Group != "m:p" || split.Package != "p" || !reflect.DeepEqual(split.Items, []string{"TestA", "TestB"}) || !reflect.DeepEqual(split.Deps, []string{"m:build"}) {
				t.Fatalf("split = %+v", split)
			}
			chunk := split.Chunk("m:p#00", []string{"TestA"})
			if !reflect.DeepEqual(subst(chunk.Argv), tt.wantChunk) || chunk.Dir != filepath.Join(module, "p") {
				t.Fatalf("chunk = %v in %s, want %v in the package dir", subst(chunk.Argv), chunk.Dir, tt.wantChunk)
			}
			if split.Overlap != tt.parallel.Tests {
				t.Fatalf("the split says its chunks overlap %d tests, want the %d their -test.parallel runs", split.Overlap, tt.parallel.Tests)
			}
			if split.Slots != tt.wantSlots {
				t.Fatalf("the split's chunks hold %d slots, want %d", split.Slots, tt.wantSlots)
			}
			if tt.covDir {
				if info, err := os.Stat(cov); err != nil || !info.IsDir() {
					t.Fatalf("the coverage directory was not created: %v", err)
				}
			}
		})
	}
}

func TestGoPkgUnitsOfAPackageWithoutTestsIsItsCompiledCheck(t *testing.T) {
	// Arrange: test files with helpers only.
	module := goPackageFixture(t, "func helper(t *testing.T) {}\n")

	// Act
	check, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build"}.units()

	// Assert
	if err != nil || split != nil || check == nil {
		t.Fatalf("units = %+v, %+v, %v; want the compiled check alone", check, split, err)
	}
	if check.ID != "m:p:compiled" || !reflect.DeepEqual(check.Argv, []string{"/testrun", "check-test", "/b"}) || !reflect.DeepEqual(check.Deps, []string{"m:build"}) {
		t.Fatalf("check = %s %v after %v", check.ID, check.Argv, check.Deps)
	}
}

func TestGoPkgChunkCarriesItsTimeoutAndEnv(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	p := goPkg{Suite: "e2e", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "e2e:build", ChunkEnv: []string{"K=V"}, Timeout: "45m"}

	// Act
	_, split, err := p.units()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	chunk := split.Chunk("e2e:p#00", []string{"TestA"})
	if !strings.Contains(strings.Join(chunk.Argv, " "), "-test.timeout=45m") || chunk.Env[len(chunk.Env)-1] != "K=V" {
		t.Fatalf("chunk argv %v env %v", chunk.Argv, chunk.Env)
	}
}

func TestGoPkgPrebuildRunsTestMainOnceAfterTheBuild(t *testing.T) {
	// Arrange
	p := goPkg{Suite: "e2e", Module: "/module with space", Rel: ".", Bin: "/work/pkg.test", Self: "/testrun", After: "e2e:build"}

	// Act
	pre := p.prebuild("/work/shared")

	// Assert
	wantScript := "set -euo pipefail\n" +
		"ZETTEL_TEST_PREBUILD=\"/work/shared\" \"/testrun\" exec-test \"/work/pkg.test\" -test.run '^$'"
	if pre.ID != "e2e:.:prebuild" || !reflect.DeepEqual(pre.Argv, []string{"bash", "-c", wantScript}) || !reflect.DeepEqual(pre.Deps, []string{"e2e:build"}) {
		t.Fatalf("prebuild = %s %q after %v, want %q after e2e:build", pre.ID, pre.Argv, pre.Deps, wantScript)
	}
	if p.After != "e2e:.:prebuild" || !reflect.DeepEqual(p.ChunkEnv, []string{"ZETTEL_TEST_PREBUILT=/work/shared"}) {
		t.Fatalf("after the prebuild the package's chunks wait on %s with env %v", p.After, p.ChunkEnv)
	}
}

func TestGoModuleCoverageModes(t *testing.T) {
	for _, coverage := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary run", true: "coverage run"}[coverage], func(t *testing.T) {
			// Arrange
			module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
			l := Layout{Repo: module, Work: t.TempDir(), Self: "/testrun", Coverage: coverage}
			s := roster.Suite{Name: "m"}

			// Act
			u, err := goModuleUnitsForPackages(l, s, module, []string{"p"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			var build, report bool
			for _, unit := range u.Atomic {
				build = build || unit.ID == "m:build" && slices.Contains(unit.Argv, "-cover")
				report = report || unit.ID == "m:coverage"
			}
			if build != coverage || report != coverage {
				t.Fatalf("coverage=%v: instrumented build=%v report=%v", coverage, build, report)
			}
		})
	}
}

func TestVitestCoverageModes(t *testing.T) {
	for _, coverage := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary run", true: "coverage run"}[coverage], func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			l := Layout{Repo: dir, Work: t.TempDir(), Coverage: coverage}
			s := roster.Suite{Name: "webapp"}

			// Act
			u, err := vitestUnitsForBatches(l, s, dir, soloBatches([]string{"src/a.test.ts"}))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			chunk := u.Splits[0].Chunk("webapp#00", []string{"src/a.test.ts"})
			chunkCoverage := false
			for _, arg := range chunk.Argv {
				chunkCoverage = chunkCoverage || arg == "--coverage"
			}
			report := false
			for _, unit := range u.Atomic {
				report = report || unit.ID == "webapp:coverage"
			}
			if chunkCoverage != coverage || report != coverage {
				t.Fatalf("coverage=%v: chunk coverage=%v report=%v argv=%v", coverage, chunkCoverage, report, chunk.Argv)
			}
			loadedOnly := false
			for _, e := range chunk.Env {
				loadedOnly = loadedOnly || e == CoverageLoadedOnlyEnv+"=1"
			}
			if loadedOnly != coverage {
				t.Fatalf("coverage=%v: chunk env %v, want %s=1 exactly in a coverage run", coverage, chunk.Env, CoverageLoadedOnlyEnv)
			}
			if isolated := slices.Contains(chunk.Argv, "--isolate"); isolated != coverage {
				t.Fatalf("coverage=%v: chunk argv %v, want --isolate exactly in a coverage run", coverage, chunk.Argv)
			}
		})
	}
}

func TestVitestChecksRunInThePackageOnTheCoresTheyUse(t *testing.T) {
	tests := []struct {
		id    string
		argv  string
		width int
	}{
		{id: "webapp:typecheck", argv: "/testrun typecheck -name webapp -- npm run --ignore-scripts typecheck", width: TypecheckSlots},
		{id: "webapp:knip", argv: "npm run knip", width: KnipSlots},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			l := Layout{Repo: dir, Work: t.TempDir(), Self: "/testrun"}

			// Act
			u, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, dir, soloBatches([]string{"src/a.test.ts"}))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			for _, unit := range u.Atomic {
				if unit.ID != tt.id {
					continue
				}
				if unit.Width() != tt.width || strings.Join(unit.Argv, " ") != tt.argv || unit.Dir != dir {
					t.Fatalf("%s = width %d argv %q dir %s, want width %d argv %q dir %s", tt.id, unit.Width(), unit.Argv, unit.Dir, tt.width, tt.argv, dir)
				}
				return
			}
			t.Fatalf("no %s unit in %v", tt.id, u.Atomic)
		})
	}
}

func TestQuietGoTestOutput(t *testing.T) {
	// Arrange: exec-test stamped each start.
	stamp := unitout.StartLine(time.Unix(1_800_000_000, 0), "TestA") + "\n"
	bare := "=== RUN   TestA\n=== PAUSE TestA\n=== CONT  TestA\n    a_test.go:3: a log line\n--- PASS: TestA (0.10s)\n    --- PASS: TestA/sub (0.00s)\nPASS\ncoverage: 50.0% of statements\n"
	out := []byte(stamp + "=== RUN   TestA\n=== PAUSE TestA\n" + stamp + bare[len("=== RUN   TestA\n=== PAUSE TestA\n"):])

	// Act
	quiet := QuietGoTestOutput(out, true)
	loud := QuietGoTestOutput(out, false)

	// Assert
	if want := "    a_test.go:3: a log line\ncoverage: 50.0% of statements\n"; string(quiet) != want {
		t.Fatalf("a passing chunk shows %q, want %q", quiet, want)
	}
	if string(loud) != bare {
		t.Fatalf("a failing chunk shows %q, want all of it but the start stamps: %q", loud, bare)
	}
}

func TestRunPatternMatchesExactlyTheNamedTests(t *testing.T) {
	// Arrange
	re := regexp.MustCompile(gotest.TopPattern([]string{"TestA", "TestB"}))

	// Act / Assert
	for name, want := range map[string]bool{"TestA": true, "TestB": true, "TestAB": false, "XTestA": false} {
		if got := re.MatchString(name); got != want {
			t.Errorf("match(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestEveryRosterSuiteHasAKnownKind(t *testing.T) {
	// Arrange / Act / Assert: Build panics on an unknown kind, so every roster
	// kind must be one of the seven it switches on.
	for _, s := range roster.Suites {
		switch s.Kind {
		case roster.Script, roster.SplitScript, roster.ERT, roster.GoModule, roster.Vitest, roster.E2E, roster.SourceCheck:
		default:
			t.Errorf("suite %s has unknown kind %d", s.Name, s.Kind)
		}
	}
}

func TestEveryItemChunkReadsTheSharedItemLine(t *testing.T) {
	// Arrange: an ERT chunk and a split-harness chunk, built by their suites.
	module := ertModule(t, map[string]string{"x": ""})
	ert, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})
	if err != nil {
		t.Fatal(err)
	}
	harness := splitScriptUnitsForItems(filepath.Join(module, "bin", "h.sh"), roster.Suite{Name: "h", Kind: roster.SplitScript}, []string{"x"})
	chunks := map[string]func([]byte) (map[string]float64, error){
		"ert":     ert.Splits[0].Chunk("ert#00", []string{"x"}).Items,
		"harness": harness.Splits[0].Chunk("h#00", []string{"x"}).Items,
	}
	tests := []struct {
		name    string
		out     string
		wantErr string
	}{
		{name: "a well-formed line is read", out: "TESTRUN-ITEM x 2.5\n"},
		{name: "a malformed timing is refused", out: "TESTRUN-ITEM x slow\n", wantErr: "unreadable item timing"},
		{name: "a line with extra fields is refused", out: "TESTRUN-ITEM x 1 2\n", wantErr: "unreadable item timing"},
	}
	for _, tt := range tests {
		for kind, items := range chunks {
			t.Run(tt.name+"/"+kind, func(t *testing.T) {
				// Act
				got, err := items([]byte(tt.out))

				// Assert
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
					}
					return
				}
				if err != nil || got["x"] != 2.5 {
					t.Fatalf("Items = %v, %v", got, err)
				}
			})
		}
	}
}

func TestQuietGoTestOutputKeepsALineLongerThanAnyScanBuffer(t *testing.T) {
	// Arrange: one test log line past the 64 MiB a scanner would have held.
	long := strings.Repeat("x", 65*1024*1024)
	out := []byte("=== RUN   TestA\n" + long + "\n--- PASS: TestA (0.10s)\nPASS\n")

	// Act
	quiet := QuietGoTestOutput(out, true)

	// Assert
	if want := long + "\n"; string(quiet) != want {
		t.Fatalf("a passing chunk shows %d bytes, want exactly the %d-byte log line", len(quiet), len(want))
	}
}

func TestQuietGoTestOutputTerminatesAnUnterminatedLastLine(t *testing.T) {
	// Arrange
	out := []byte("--- PASS: TestA (0.10s)\nok tail")

	// Act
	quiet := QuietGoTestOutput(out, true)

	// Assert
	if string(quiet) != "ok tail\n" {
		t.Fatalf("quiet = %q", quiet)
	}
}

func TestTheE2EModuleIsVettedWhole(t *testing.T) {
	// Arrange: the e2e suite must carry exactly goVet's unit, since a
	// compiled test binary vets nothing. A GoModule suite vets each package
	// by its own check instead (TestAModulePassVetsEachPackageByItsOwnCheck).
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	build := map[string]func(Layout, roster.Suite, string, []string) (Units, error){
		"e2e": e2eUnitsForPackages,
	}
	for kind, units := range build {
		t.Run(kind, func(t *testing.T) {
			l := Layout{Repo: module, Work: t.TempDir()}

			// Act
			u, err := units(l, roster.Suite{Name: "m"}, module, []string{"p"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			want := goVet("m", module)
			var vets []run.Spec
			for _, a := range u.Atomic {
				if a.ID == want.ID {
					vets = append(vets, a)
				}
			}
			if len(vets) != 1 || !reflect.DeepEqual(vets[0].Argv, want.Argv) || vets[0].Dir != module {
				t.Fatalf("vet units = %+v, want exactly one with argv %v in %s", vets, want.Argv, module)
			}
		})
	}
}

func TestGoVetTaggedRunsTheSameAnalyzersUnderItsTag(t *testing.T) {
	// Act
	v := goVetTagged("m", "/mod", "perf", "./...")

	// Assert
	want := []string{"go", "vet", "-tags", "perf", "-atomic", "-bool", "-buildtags", "-directive", "-errorsas",
		"-ifaceassert", "-nilfunc", "-printf", "-stringintconv", "-tests", "./..."}
	if v.ID != "m:vet[perf]" || v.Suite != "m" || v.Dir != "/mod" || !reflect.DeepEqual(v.Argv, want) {
		t.Fatalf("goVetTagged = %+v", v)
	}
}

func TestEveryVetTagGetsItsOwnVetUnit(t *testing.T) {
	build := map[string]func(Layout, roster.Suite, string, []string) (Units, error){
		"go module": func(l Layout, s roster.Suite, dir string, pkgs []string) (Units, error) {
			return goModuleUnitsForPackages(l, s, dir, pkgs)
		},
		"e2e": e2eUnitsForPackages,
	}
	for kind, units := range build {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
			l := Layout{Repo: module, Work: t.TempDir()}

			// Act
			u, err := units(l, roster.Suite{Name: "m", VetTags: []string{"perf", "soak"}}, module, []string{"p"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, a := range u.Atomic {
				if strings.HasPrefix(a.ID, "m:vet") {
					got = append(got, a.ID)
				}
			}
			sort.Strings(got)
			if want := []string{"m:vet", "m:vet[perf]", "m:vet[soak]"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("vet units = %v, want %v", got, want)
			}
		})
	}
}

func TestTheIntegrationPassVetsEachPackageUnderItsTag(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	l := Layout{Repo: module, Work: t.TempDir(), Self: "/testrun"}
	s := roster.Suite{Name: "m", IntegrationTags: "integration", IntegrationPackages: "./p"}

	// Act
	u, err := goIntegrationUnitsForPackages(l, s, module, []string{"p"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	v := moduleVet(l, "m", module, "integration")
	byID := map[string]run.Spec{}
	for _, a := range u.Atomic {
		byID[a.ID] = a
	}
	if vet, ok := byID["m:vet[integration]"]; !ok || !reflect.DeepEqual(vet.Argv, v.Spec([]string{"p"}).Argv) {
		t.Fatalf("integration vet = %+v, want %v", vet, v.Spec([]string{"p"}).Argv)
	}
	if check, ok := byID["m:p[integration]:vet"]; !ok || !reflect.DeepEqual(check.Deps, []string{"m:vet[integration]"}) {
		t.Fatalf("p's integration vet check = %+v, want one waiting for the pass's vet", check)
	}
}

func TestGoVetRunsTheAnalyzersGoTestRuns(t *testing.T) {
	// Act
	v := goVet("m", "/mod")

	// Assert
	want := []string{"go", "vet", "-atomic", "-bool", "-buildtags", "-directive", "-errorsas",
		"-ifaceassert", "-nilfunc", "-printf", "-stringintconv", "-tests", "./..."}
	if v.ID != "m:vet" || v.Suite != "m" || v.Dir != "/mod" || !reflect.DeepEqual(v.Argv, want) {
		t.Fatalf("goVet = %+v", v)
	}
}

func TestParseGoList(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    goPackages
		wantErr string
	}{
		{name: "packages relative and sorted", out: "/m/z\ttested\n/m\ttested\n\n/m/a/b\ttested\n", want: goPackages{Tested: []string{".", "a/b", "z"}}},
		{name: "untested packages apart", out: "/m/q\n/m/a\ttested\n/m/b\n", want: goPackages{Tested: []string{"a"}, Untested: []string{"b", "q"}}},
		{name: "nothing listed", out: "\n", want: goPackages{}},
		{name: "a package outside the module fails", out: "/m/a\ttested\n/elsewhere\n", wantErr: "/elsewhere is not under /m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := parseGoList("/m", []byte(tt.out))

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseGoList = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestParseVitestList(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    []string
		wantErr string
	}{
		{name: "files relative and sorted", out: `[{"file":"/p/test/b.test.ts"},{"file":"/p/src/a.test.ts"}]`, want: []string{"src/a.test.ts", "test/b.test.ts"}},
		{name: "not json fails", out: `vitest crashed`, wantErr: "printed no file list"},
		{name: "a file outside the package fails", out: `[{"file":"/other/a.test.ts"}]`, wantErr: "/other/a.test.ts is not under /p"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := parseVitestList("/p", []byte(tt.out))

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseVitestList = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestGoTopLevelTestsUnderTagsIncludesTheTaggedTests(t *testing.T) {
	// Arrange: one ordinary test and one compiled only under the integration tag.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.24\n", 0o644)
	write(t, filepath.Join(dir, "x.go"), "package x\n", 0o644)
	write(t, filepath.Join(dir, "a_test.go"), "package x\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", 0o644)
	write(t, filepath.Join(dir, "i_test.go"), "//go:build integration\n\npackage x\nimport \"testing\"\nfunc TestI(t *testing.T) {}\n", 0o644)

	// Act
	got, err := GoTopLevelTestsTagged(dir, "integration")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"TestA", "TestI"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GoTopLevelTestsTagged = %v, want %v", got, want)
	}
}

func TestGoIntegrationUnitsBuildAndVetUnderTheTags(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	l := Layout{Repo: module, Work: t.TempDir()}
	s := roster.Suite{Name: "daemon", IntegrationTags: "integration", IntegrationPackages: "./p"}

	// Act
	u, err := goIntegrationUnitsForPackages(l, s, module, []string{"p"})

	// Assert: the vet and the build both carry the tags, and the group names
	// them so it cannot collide with the untagged pass over the same package.
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]string{}
	for _, a := range u.Atomic {
		byID[a.ID] = strings.Join(a.Argv, " ")
	}
	vet, build := byID[ModuleVetID("daemon", "integration")], byID[ModuleBuildID("daemon", "integration")]
	if !strings.Contains(vet, "-tags integration") || !strings.HasSuffix(vet, "-- p") {
		t.Fatalf("vet = %q, want it under the tags over the integration packages", vet)
	}
	if !strings.Contains(build, "-tags integration") {
		t.Fatalf("build = %q, want it under the tags", build)
	}
	if got := u.Splits[0].Group; got != "daemon:p[integration]" {
		t.Fatalf("group = %q, want daemon:p[integration]", got)
	}
}

func TestVitestIntegrationSplitRunsUnderItsConfig(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir()}
	s := roster.Suite{Name: "webapp", IntegrationConfig: "vitest.integration.config.ts"}

	// Act
	splits, err := vitestIntegrationSplits(l, s, dir, soloBatches([]string{"test/integration/a.integration.test.ts"}))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	split := splits[0]
	chunk := split.Chunk(split.Group+"#00", []string{"test/integration/a.integration.test.ts"})
	argv := strings.Join(chunk.Argv, " ")
	if len(splits) != 1 || split.Group != "webapp[integration]/test/integration/a.integration.test.ts" ||
		!strings.Contains(argv, "--config vitest.integration.config.ts") || !strings.Contains(argv, "--maxWorkers=1") {
		t.Fatalf("group %q argv %q, want the integration group under its config, one worker", split.Group, argv)
	}
}

func TestVitestIntegrationSplitCoversEachChunkInACoverageRun(t *testing.T) {
	tests := []struct {
		name     string
		coverage bool
		want     []string
	}{
		{name: "a coverage run", coverage: true, want: []string{
			"--isolate --coverage.enabled --coverage.provider=istanbul --coverage.reporter=json",
			"--coverage.reportsDirectory=WORK/vitest/webapp-integration/coverage/webapp[integration]%test%integration%a.integration.test.ts#00",
		}},
		{name: "an ordinary run", coverage: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, work := t.TempDir(), t.TempDir()
			l := Layout{Repo: dir, Work: work, Coverage: tt.coverage}
			s := roster.Suite{Name: "webapp", IntegrationConfig: "vitest.integration.config.ts"}
			splits, err := vitestIntegrationSplits(l, s, dir, soloBatches([]string{"test/integration/a.integration.test.ts"}))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			chunk := splits[0].Chunk(splits[0].Group+"#00", []string{"test/integration/a.integration.test.ts"})

			// Assert
			argv := strings.ReplaceAll(strings.Join(chunk.Argv, " "), work, "WORK")
			for _, w := range tt.want {
				if !strings.Contains(argv, w) {
					t.Errorf("argv %q lacks %q", argv, w)
				}
			}
			if !tt.coverage && (strings.Contains(argv, "--coverage") || strings.Contains(argv, "--isolate")) {
				t.Errorf("an ordinary run's argv %q collects coverage", argv)
			}
		})
	}
}

func TestTheRosterRunsEveryIntegrationSuite(t *testing.T) {
	// The integration suites used to live outside the roster (`make
	// integration`, `npm run test:integration`), so a full run never ran them.
	tests := []struct {
		suite string
		check func(roster.Suite) bool
	}{
		{"daemon", func(s roster.Suite) bool {
			return s.IntegrationTags == "integration" && s.IntegrationPackages == "./integration"
		}},
		{"webapp", func(s roster.Suite) bool { return s.IntegrationConfig == "vitest.integration.config.ts" }},
		{"shim", func(s roster.Suite) bool { return s.IntegrationConfig == "vitest.integration.config.ts" }},
	}
	for _, tc := range tests {
		t.Run(tc.suite, func(t *testing.T) {
			// Act
			s, ok := roster.Lookup(tc.suite)

			// Assert
			if !ok || !tc.check(s) {
				t.Fatalf("roster entry %+v does not carry its integration suite", s)
			}
		})
	}
}

func TestVitestIntegrationBuildRunsInThePackage(t *testing.T) {
	// Arrange
	s := roster.Suite{Name: "shim", IntegrationBuild: []string{"npm", "run", "build:integration"}}

	// Act
	build, ok := vitestIntegrationBuild(s, "/pkg")

	// Assert
	if !ok || build.ID != "shim:integration-build" || strings.Join(build.Argv, " ") != "npm run build:integration" || build.Dir != "/pkg" {
		t.Fatalf("build = %+v, %v; want the package's integration build", build, ok)
	}
}

func TestVitestIntegrationBuildIsAbsentWhenTheRosterNamesNone(t *testing.T) {
	// Act
	_, ok := vitestIntegrationBuild(roster.Suite{Name: "webapp"}, "/pkg")

	// Assert
	if ok {
		t.Fatal("an integration build unit was made for a suite that names none")
	}
}

func TestTheRosterRunsTheRepositoryHarnesses(t *testing.T) {
	// These three ran only by hand until 2026-10-06, so no full run covered
	// the install script or the repository's workspace CLIs.
	for _, tc := range []struct{ name, path string }{
		{"install-harness", "tools/install/test-zettel-install.sh"},
		{"workspace-cli-harness", "tools/diagnose/test-zettel_workspace.sh"},
		{"workspace-open-cli-harness", "tools/diagnose/test-zettel_workspace_open.sh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			s, ok := roster.Lookup(tc.name)

			// Assert
			if !ok || s.Kind != roster.Script || s.Path != tc.path {
				t.Fatalf("roster entry %+v, want a Script suite at %s", s, tc.path)
			}
		})
	}
}

// The coverage run's merge unit writes the unit report where the baseline
// reads it (cover.VitestCoverage).
func TestTheVitestMergeUnitWritesWhereTheBaselineReads(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir(), Coverage: true}
	s := roster.Suite{Name: "webapp"}

	// Act
	u, err := vitestUnitsForBatches(l, s, dir, soloBatches([]string{"test/a.test.ts"}))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := "--coverage.reportsDirectory=" + filepath.Dir(cover.VitestCoverage(l.Work, "webapp"))
	for _, a := range u.Atomic {
		if a.ID == "webapp:coverage" {
			if !slices.Contains(a.Argv, want) {
				t.Fatalf("merge argv %v lacks %s", a.Argv, want)
			}
			return
		}
	}
	t.Fatal("no webapp:coverage unit")
}

// TestEveryChunkKindReadsItsTestTimes pins the one test-time reader every
// chunk kind carries: a chunk built without one would leave its suite's tests
// out of the metrics store unnoticed.
func TestEveryChunkKindReadsItsTestTimes(t *testing.T) {
	// Arrange: one chunk of each kind, built by its suite, and what each
	// prints for one test.
	module := ertModule(t, map[string]string{"x": ""})
	ert, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})
	if err != nil {
		t.Fatal(err)
	}
	harness := splitScriptUnitsForItems(filepath.Join(module, "bin", "h.sh"), roster.Suite{Name: "h", Kind: roster.SplitScript}, []string{"x"})
	goModule := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	_, goSplit, err := goPkg{Suite: "m", Module: goModule, Rel: "p", Bin: "/b"}.units()
	if err != nil {
		t.Fatal(err)
	}
	vitestDir := t.TempDir()
	vitest, err := vitestUnitsForBatches(Layout{Repo: vitestDir, Work: t.TempDir()}, roster.Suite{Name: "webapp"}, vitestDir, soloBatches([]string{"a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	vitestChunk := vitest.Splits[0].Chunk("webapp#00", []string{"a.test.ts"})
	tests := []struct {
		kind  string
		chunk run.Spec
		out   string
		want  unitout.Test
	}{
		{kind: "ert", chunk: ert.Splits[0].Chunk("ert#00", []string{"x"}), out: "   passed  1/1  x (2.500000 sec)\n",
			want: unitout.Test{Suite: "ert", Name: "x", Outcome: unitout.Pass, Seconds: 2.5}},
		{kind: "harness", chunk: harness.Splits[0].Chunk("h#00", []string{"x"}), out: "TESTRUN-ITEM x 2.5\n",
			want: unitout.Test{Suite: "h", Name: "x", Outcome: unitout.Pass, Seconds: 2.5}},
		{kind: "go", chunk: goSplit.Chunk("m:p#00", []string{"TestA"}), out: "--- PASS: TestA (2.5s)\n",
			want: unitout.Test{Suite: "m", Name: "p.TestA", Outcome: unitout.Pass, Seconds: 2.5}},
		{kind: "vitest", chunk: vitestChunk, out: unitout.VitestEndMarker + `{"file":"` + vitestDir + `/a.test.ts","name":"x","state":"pass","seconds":2.5}` + "\n" + unitout.VitestDoneMarker + "1\n",
			want: unitout.Test{Suite: "webapp", Name: "a.test.ts > x", Outcome: unitout.Pass, File: "a.test.ts", Seconds: 2.5}},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			// Act
			if tt.chunk.Tests == nil {
				t.Fatalf("the %s chunk reads no test times", tt.kind)
			}
			got, err := tt.chunk.Tests([]byte(tt.out), true)

			// Assert
			if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], tt.want) {
				t.Fatalf("Tests = %+v, %v; want [%+v]", got, err, tt.want)
			}
		})
	}
}

func TestVitestNamePattern(t *testing.T) {
	// Act
	got := VitestNamePattern([]string{"a suite", "b (x)"})

	// Assert
	if got != `^(a( | > )suite|b( | > )\(x\))( > |$)` {
		t.Fatalf("VitestNamePattern = %q", got)
	}
}

// THE PATTERN MATCHES VITEST'S OWN FULL NAMES, its levels joined by " > ",
// for a name written with spaces or with " > " between its levels.
func TestVitestNamePatternMatchesVitestsFullNames(t *testing.T) {
	tests := []struct {
		name     string
		want     string
		fullName string
		match    bool
	}{
		{name: "a test by its levels joined with spaces", want: "feed draws a row", fullName: "feed > draws a row", match: true},
		{name: "a test by its levels joined as vitest joins them", want: "feed > draws a row", fullName: "feed > draws a row", match: true},
		{name: "a describe block runs its tests", want: "feed", fullName: "feed > draws a row", match: true},
		{name: "a nested describe block runs its tests", want: "feed rows", fullName: "feed > rows > draws", match: true},
		{name: "a test of one level", want: "boots", fullName: "boots", match: true},
		{name: "a name ending inside a word", want: "feed draw", fullName: "feed > draws a row"},
		{name: "a name ending inside a level", want: "feed draws", fullName: "feed > draws a row"},
		{name: "a name of another test", want: "feed scrolls", fullName: "feed > draws a row"},
		{name: "punctuation is matched literally", want: "suite, and (x)", fullName: "suite, and (x)", match: true},
		{name: "a title of several lines by its whole name", want: "cells leaves .a,\n.b alone", fullName: "cells > leaves .a,\n.b alone", match: true},
		{name: "a title cut at its first line", want: "cells leaves .a,", fullName: "cells > leaves .a,\n.b alone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			re := regexp.MustCompile(VitestNamePattern([]string{tt.want}))

			// Act
			got := re.MatchString(tt.fullName)

			// Assert
			if got != tt.match {
				t.Fatalf("%s matches %q: %v, want %v", re, tt.fullName, got, tt.match)
			}
		})
	}
}

func TestGoPkgNamedChunkRunsOneTestPath(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n")
	_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/bin/p.test"}.units()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	argv := split.Named("m:p#00", []string{"TestA"}, map[string][]string{"TestA": {"TestA/a_case/inner"}}).Argv

	// Assert
	if !slices.Contains(argv, "-test.run=^TestA$/^a_case$/^inner$") {
		t.Fatalf("argv = %v, want the one path's exact pattern", argv)
	}
}

func TestGoPkgNamedChunkRefusesTwoPaths(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/bin/p.test"}.units()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a Go chunk was built for two test paths, which one -test.run cannot express")
		}
	}()

	// Act
	split.Named("m:p#00", []string{"TestA"}, map[string][]string{"TestA": {"TestA/x", "TestA/y/z"}})
}

func TestVitestNamedChunkPassesItsNames(t *testing.T) {
	// Arrange
	l := Layout{Repo: t.TempDir(), Work: t.TempDir()}
	u, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, t.TempDir(), soloBatches([]string{"src/a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	argv := u.Splits[0].Named("webapp#00", []string{"src/a.test.ts"}, map[string][]string{"src/a.test.ts": {"a suite"}}).Argv

	// Assert
	i := slices.Index(argv, "-t")
	if i < 0 || argv[i+1] != VitestNamePattern([]string{"a suite"}) || argv[len(argv)-1] != "src/a.test.ts" {
		t.Fatalf("argv = %v, want -t with the names' pattern and the file", argv)
	}
}

func TestEachVitestBatchIsOneSplitHoldingItsFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir(), Coverage: true}
	batches := []FileBatch{
		{Name: "sidebar", Files: []string{"test/sidebar/a.test.ts", "test/sidebar/b.test.ts"}},
		{Name: "topbar", Files: []string{"test/topbar/a.test.ts"}},
	}

	// Act
	u, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, dir, batches)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	var groups []string
	for i, sp := range u.Splits {
		groups = append(groups, sp.Group)
		if !slices.Equal(sp.Items, batches[i].Files) {
			t.Errorf("%s holds %v, want its batch's files %v", sp.Group, sp.Items, batches[i].Files)
		}
	}
	if want := []string{"webapp/sidebar", "webapp/topbar"}; !slices.Equal(groups, want) {
		t.Fatalf("groups = %v, want %v", groups, want)
	}
	for _, a := range u.Atomic {
		if a.ID == "webapp:coverage" && !slices.Equal(a.Deps, groups) {
			t.Fatalf("the coverage merge waits on %v, want every batch", a.Deps)
		}
	}
}

func TestVitestUnitsForNoBatchIsRefused(t *testing.T) {
	// Act
	_, err := vitestUnitsForBatches(Layout{Repo: t.TempDir(), Work: t.TempDir()}, roster.Suite{Name: "webapp"}, t.TempDir(), nil)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no batch of test files") {
		t.Fatalf("err = %v, want the empty batch list refused", err)
	}
}

// ertModule is a checkout whose ERT suite is test-helpers.el and FILES, each
// named with its source.
func ertModule(t *testing.T, files map[string]string) string {
	t.Helper()
	module := t.TempDir()
	lisp := filepath.Join(module, "src", "emacs", "lisp")
	aggregator := "(load (expand-file-name \"test-helpers.el\" dir) nil t)\n"
	write(t, filepath.Join(lisp, "test-helpers.el"), "", 0o644)
	for _, f := range slices.Sorted(maps.Keys(files)) {
		aggregator += "(load (expand-file-name \"" + f + "\" dir) nil t)\n"
		write(t, filepath.Join(lisp, f), files[f], 0o644)
	}
	write(t, filepath.Join(lisp, "test-zettel.el"), aggregator, 0o644)
	return module
}

// takesHarness is a test file's top level when it talks to the fake daemon.
const takesHarness = "(let ((dir \"\")) nil)\n(require 'test-integration-helpers (expand-file-name \"test-integration-helpers.el\"))\n"

func TestERTFilesRunInBatches(t *testing.T) {
	// Arrange
	module := ertModule(t, map[string]string{"test-a.el": takesHarness})
	t.Setenv(ELNCacheEnv, "/kept/eln")

	// Act
	u, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(u.Atomic, func(a run.Spec) bool { return a.ID == "ert:fakedaemon" })
	if i < 0 || !slices.Contains(u.Atomic[i].Env, goToolGC) || !slices.Contains(u.Atomic[i].Env, "GOPROXY=off") {
		t.Errorf("the fake daemon's build is unit %d of %+v, want it offline and with %s", i, u.Atomic, goToolGC)
	}
	var groups []string
	for _, sp := range u.Splits {
		groups = append(groups, sp.Group)
	}
	// Two one-file families are too small for batches of their own, so they pool.
	if want := []string{"ert/pooled"}; !slices.Equal(groups, want) {
		t.Fatalf("groups = %v, want %v", groups, want)
	}
	if want := []string{"test-a.el", "test-helpers.el"}; !slices.Equal(u.Splits[0].Items, want) {
		t.Fatalf("the pooled batch holds %v, want %v", u.Splits[0].Items, want)
	}
	if env := u.Splits[0].Chunk("ert/pooled#00", u.Splits[0].Items).Env; !slices.Contains(env, ELNCacheEnv+"=/kept/eln") {
		t.Fatalf("the chunk's environment %v does not name the native code cache", env)
	}
}

// batchesOf is each split's files by its group.
func batchesOf(splits []Split) map[string][]string {
	out := map[string][]string{}
	for _, sp := range splits {
		out[sp.Group] = sp.Items
	}
	return out
}

func TestAnERTFileThatDeclaresInputsRunsInABatchOfItsOwn(t *testing.T) {
	declares := func(files ...string) *roster.Reuse {
		r := &roster.Reuse{Units: map[string][]string{}}
		for _, f := range files {
			r.Units[f] = []string{"data/"}
		}
		return r
	}
	tests := []struct {
		name  string
		reuse *roster.Reuse
		want  map[string][]string
	}{
		{name: "a file with declared inputs, the rest staying together", reuse: declares("test-b.el"),
			want: map[string][]string{"ert/test-b.el": {"test-b.el"}, "ert/pooled": {"test-a.el", "test-c.el", "test-helpers.el"}}},
		{name: "two files that declare the same inputs, each alone", reuse: declares("test-a.el", "test-b.el"),
			want: map[string][]string{"ert/test-a.el": {"test-a.el"}, "ert/test-b.el": {"test-b.el"}, "ert/pooled": {"test-c.el", "test-helpers.el"}}},
		{name: "a file never reused beside one with declared inputs",
			reuse: &roster.Reuse{Units: map[string][]string{"test-b.el": {"data/"}}, Never: map[string]string{"test-c.el": "reads the clock"}},
			want:  map[string][]string{"ert/test-b.el": {"test-b.el"}, "ert/test-c.el": {"test-c.el"}, "ert/pooled": {"test-a.el", "test-helpers.el"}}},
		{name: "a suite whose files declare nothing", reuse: &roster.Reuse{Inputs: []string{"data/"}},
			want: map[string][]string{"ert/pooled": {"test-a.el", "test-b.el", "test-c.el", "test-helpers.el"}}},
		{name: "a suite with no reuse declared",
			want: map[string][]string{"ert/pooled": {"test-a.el", "test-b.el", "test-c.el", "test-helpers.el"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			module := ertModule(t, map[string]string{"test-a.el": "", "test-b.el": "", "test-c.el": ""})
			s := roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp", Reuse: tt.reuse}

			// Act
			u, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, s)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := batchesOf(u.Splits); len(u.Splits) != len(tt.want) || !maps.EqualFunc(got, tt.want, slices.Equal) {
				t.Fatalf("batches = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEveryFileTheERTRosterDeclaresInputsForRunsAlone(t *testing.T) {
	// Arrange
	s, ok := roster.Lookup("ert")
	if !ok || len(s.Reuse.Units) == 0 {
		t.Fatalf("the roster's ert suite is %+v, want one whose files declare inputs", s)
	}
	module, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	files, err := ERTFiles(filepath.Join(module, "src", "emacs", "lisp"), s)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	u, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, s)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]int{}
	batches := batchesOf(u.Splits)
	for _, sp := range u.Splits {
		for _, f := range sp.Items {
			planned[f]++
		}
	}
	for f := range s.Reuse.Units {
		if got := batches["ert/"+f]; !slices.Equal(got, []string{f}) {
			t.Errorf("%s declares inputs and its own batch holds %v, want it alone", f, got)
		}
	}
	for _, f := range files {
		if planned[f] != 1 {
			t.Errorf("%s is in %d batches, want one", f, planned[f])
		}
	}
}

func TestAnERTChunkIsToldItsOwnFilesAloneInTheSuitesOrder(t *testing.T) {
	// Arrange: a suite of three files, whose aggregator loads the helpers first.
	module := ertModule(t, map[string]string{"test-a.el": "", "test-b.el": ""})
	u, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	argv := u.Splits[0].Chunk("ert/pooled#00", []string{"test-b.el", "test-helpers.el"}).Argv

	// Assert: a name of a file it does not run would key it on that file's
	// being there.
	form := argv[len(argv)-1]
	if !strings.Contains(form, lispList([]string{"test-helpers.el", "test-b.el"})) || strings.Contains(form, "test-a.el") {
		t.Fatalf("the chunk runs %s, want its two files, the helpers first, and no other's name", form)
	}
}

func TestOnlyABatchThatTalksToTheFakeDaemonWaitsForItsBuild(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		wants bool
	}{
		{name: "a batch of no file that takes its harness", files: map[string]string{"test-a.el": "(require 'test-helpers)\n"}},
		{name: "a batch with one file that takes its harness", files: map[string]string{"test-a.el": "", "test-b.el": takesHarness}, wants: true},
		{name: "a file that only names the harness in a comment", files: map[string]string{"test-a.el": ";; (require 'test-integration-helpers)\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			module := ertModule(t, tt.files)
			var wantDeps, wantBuilt []string
			if tt.wants {
				wantDeps, wantBuilt = []string{"ert:fakedaemon"}, []string{"ert:fakedaemon"}
			}

			// Act
			u, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(u.Splits) != 1 || !slices.Equal(u.Splits[0].Deps, wantDeps) {
				t.Errorf("splits = %+v, want one that waits on %v", u.Splits, wantDeps)
			}
			var built []string
			for _, a := range u.Atomic {
				built = append(built, a.ID)
			}
			if !slices.Equal(built, wantBuilt) {
				t.Errorf("built = %v, want %v", built, wantBuilt)
			}
			want := noFakeDaemon
			if tt.wants {
				argv := u.Atomic[0].Argv
				want = argv[slices.Index(argv, "-o")+1]
			}
			if env := u.Splits[0].Chunk("ert/pooled#00", u.Splits[0].Items).Env; !slices.Contains(env, fakeDaemonEnv+"="+want) {
				t.Errorf("the whole batch's environment %v does not name the fake daemon %s", env, want)
			}
			// A chunk is told of the build for its own files, not its batch's.
			if env := u.Splits[0].Chunk("ert/pooled#01", []string{"test-a.el"}).Env; !slices.Contains(env, fakeDaemonEnv+"="+noFakeDaemon) {
				t.Errorf("the environment %v of a chunk that takes no harness names a fake daemon", env)
			}
		})
	}
}

func TestEachERTFileIsSpelledAsItRunsItself(t *testing.T) {
	// Arrange: one batch, one file of which talks to the fake daemon.
	module := ertModule(t, map[string]string{"test-a.el": "", "test-b.el": takesHarness})
	t.Setenv(ELNCacheEnv, "/kept/eln")

	// Act
	u, err := Build(Layout{Repo: module, Work: "/work", Self: "/work/testrun"}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Splits) != 1 {
		t.Fatalf("splits = %+v, want one batch", u.Splits)
	}
	spelled := func(f string) string { return strings.Join(u.Invocations[FileInvocation(f)].Specs, "\n") }
	const daemon, build = fakeDaemonEnv + "=<work>/ert/fakedaemon", `argv=["go" "build"`
	for _, want := range []string{daemon, build, "image.el", `"--dump-file" "<work>/ert/ert.pdmp"`} {
		if !strings.Contains(spelled("test-b.el"), want) {
			t.Errorf("test-b.el, which starts the daemon, is spelled without %s:\n%s", want, spelled("test-b.el"))
		}
	}
	// Both of its starts are told of the daemon.
	if n := strings.Count(spelled("test-b.el"), daemon); n != 2 {
		t.Errorf("%d of test-b.el's starts name the daemon, want the plain one and the image's", n)
	}
	if got := spelled("test-a.el"); !strings.Contains(got, "image.el") || strings.Contains(got, daemon) || strings.Contains(got, build) {
		t.Errorf("test-a.el, which starts no daemon, is not spelled so:\n%s", got)
	}
}

func TestAnERTBatchMayStartFromTheRunsImage(t *testing.T) {
	// Arrange
	module, work := ertModule(t, map[string]string{"test-a.el": ""}), t.TempDir()
	t.Setenv(ELNCacheEnv, "/kept/eln")

	// Act
	u, err := ertUnits(Layout{Repo: module, Work: work}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	p := u.Splits[0].Prepared
	if p == nil {
		t.Fatal("the batch has no shared start")
	}
	image := filepath.Join(work, "ert", "ert.pdmp")
	if argv := p.Unit.Argv; p.Unit.ID != "ert:image" || !strings.Contains(argv[len(argv)-1], strconv.Quote(image)) {
		t.Errorf("the image's unit %s runs %v, want ert:image writing %s", p.Unit.ID, argv, image)
	}
	if slices.ContainsFunc(p.Unit.Env, func(e string) bool { return strings.HasPrefix(e, ELNCacheEnv+"=") }) {
		t.Errorf("the image's environment %v names the native code cache, and an image holding code from there does not start", p.Unit.Env)
	}
	if env := u.Splits[0].Chunk("ert/pooled#00", u.Splits[0].Items).Env; !slices.Contains(env, ELNCacheEnv+"=/kept/eln") {
		t.Errorf("a chunk's environment %v does not name the native code cache", env)
	}
	whole, fromImage := u.Splits[0].Chunk("ert/pooled#00", u.Splits[0].Items), p.Chunk("ert/pooled#00", u.Splits[0].Items)
	if want := []string{"emacs", "--dump-file", image, "-batch", "-Q", "--eval", whole.Argv[len(whole.Argv)-1]}; !slices.Equal(fromImage.Argv, want) {
		t.Errorf("a chunk from the image runs %v, want %v", fromImage.Argv, want)
	}
	if !slices.Equal(fromImage.Env, whole.Env) || fromImage.Items == nil || fromImage.Tests == nil {
		t.Errorf("a chunk from the image differs in more than its start: env %v, want %v", fromImage.Env, whole.Env)
	}
	if len(u.Atomic) != 0 {
		t.Errorf("the image is among the suite's own units %v, so a run that does not use it would make it", u.Atomic)
	}
}

func TestUsePrepared(t *testing.T) {
	prepared := &Prepared{Unit: spec("s:image", "s", "", []string{"dump"}), Chunk: func(id string, _ []string) run.Spec { return spec(id, "s", "", []string{"prepared"}) }}
	split := func(group string, p *Prepared, names map[string][]string) Split {
		return Split{Group: group, Prepared: p, ItemNames: names, Deps: []string{"s:build"},
			Chunk: func(id string, _ []string) run.Spec { return spec(id, "s", "", []string{"whole"}) }}
	}
	named := map[string][]string{"a": {"t"}}
	tests := []struct {
		name   string
		splits []Split
		want   []string // each split's chunk
		image  bool
	}{
		{name: "three whole splits share one start", want: []string{"prepared", "prepared", "prepared"}, image: true,
			splits: []Split{split("a", prepared, nil), split("b", prepared, nil), split("c", prepared, nil)}},
		{name: "two are too few to pay for it", want: []string{"whole", "whole"},
			splits: []Split{split("a", prepared, nil), split("b", prepared, nil)}},
		{name: "a split narrowed to names does not count", want: []string{"whole", "whole", "whole"},
			splits: []Split{split("a", prepared, nil), split("b", prepared, nil), split("c", prepared, named)}},
		{name: "nor does it take the start the others share", want: []string{"prepared", "prepared", "prepared", "whole"}, image: true,
			splits: []Split{split("a", prepared, nil), split("b", prepared, nil), split("c", prepared, nil), split("d", prepared, named)}},
		{name: "a suite with no shared start is left alone", want: []string{"whole", "whole", "whole"},
			splits: []Split{split("a", nil, nil), split("b", nil, nil), split("c", nil, nil)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			in := Units{Atomic: []run.Spec{spec("s:build", "s", "", nil)}, Splits: tt.splits}

			// Act
			got := UsePrepared(in)

			// Assert
			wantAtomic := []string{"s:build"}
			if tt.image {
				wantAtomic = append(wantAtomic, "s:image")
			}
			var atomic []string
			for _, a := range got.Atomic {
				atomic = append(atomic, a.ID)
			}
			if !slices.Equal(atomic, wantAtomic) {
				t.Errorf("units = %v, want %v", atomic, wantAtomic)
			}
			for i, sp := range got.Splits {
				if argv := sp.Chunk("x", nil).Argv; argv[0] != tt.want[i] {
					t.Errorf("%s's chunk runs %v, want %s", sp.Group, argv, tt.want[i])
				}
				if waits := slices.Contains(sp.Deps, "s:image"); waits != (tt.want[i] == "prepared") || sp.Deps[0] != "s:build" {
					t.Errorf("%s waits on %v", sp.Group, sp.Deps)
				}
				if len(in.Splits[i].Deps) != 1 {
					t.Errorf("the units handed in were changed: %v", in.Splits[i].Deps)
				}
			}
		})
	}
}

func TestAnERTFileThatCannotBeReadIsRefused(t *testing.T) {
	// Arrange: the aggregator loads a file the checkout does not hold.
	module := ertModule(t, map[string]string{"test-a.el": ""})
	if err := os.Remove(filepath.Join(module, "src", "emacs", "lisp", "test-a.el")); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "test-a.el") {
		t.Fatalf("err = %v, want it to name test-a.el", err)
	}
}

func TestVitestBatchOfGroup(t *testing.T) {
	s := roster.Suite{Name: "webapp", IntegrationConfig: "vitest.integration.config.ts"}
	tests := []struct {
		group, batch, config string
		wantErr              bool
	}{
		{group: "webapp/sidebar", batch: "sidebar", config: VitestConfig},
		{group: "webapp/test/a.test.ts", batch: "test/a.test.ts", config: VitestConfig},
		{group: "webapp[integration]/integration-feed", batch: "integration-feed", config: "vitest.integration.config.ts"},
		{group: "webapp", wantErr: true},
		{group: "shim/sidebar", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.group, func(t *testing.T) {
			// Act
			batch, config, err := VitestBatchOfGroup(s, tt.group)

			// Assert
			if (err != nil) != tt.wantErr || batch != tt.batch || config != tt.config {
				t.Fatalf("VitestBatchOfGroup = %q %q %v, want %q %q error %v", batch, config, err, tt.batch, tt.config, tt.wantErr)
			}
		})
	}
}

func TestVitestBatchOfGroupOfASuiteWithItsOwnConfig(t *testing.T) {
	// Arrange
	s := roster.Suite{Name: "webapp-rules", Kind: roster.Vitest, VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}

	// Act
	batch, config, err := VitestBatchOfGroup(s, "webapp-rules/pooled")

	// Assert
	if err != nil || batch != "pooled" || config != "vitest.rules.config.ts" {
		t.Fatalf("VitestBatchOfGroup = %q %q %v, want %q %q", batch, config, err, "pooled", "vitest.rules.config.ts")
	}
}

func TestVitestSuiteWithItsOwnConfig(t *testing.T) {
	own := roster.Suite{Name: "webapp-rules", Kind: roster.Vitest, Path: "src/webapp", VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}
	tests := []struct {
		name     string
		coverage bool
	}{
		{"an ordinary run", false},
		{"a coverage run", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			l := Layout{Repo: dir, Work: t.TempDir(), Self: "/testrun", Coverage: tt.coverage}

			// Act
			u, err := vitestUnitsForBatches(l, own, dir, soloBatches([]string{"rules/a.rules.test.ts"}))

			// Assert: its files run under its config, uninstrumented, with
			// none of the package's checks, which are the ordinary suite's.
			if err != nil {
				t.Fatal(err)
			}
			chunk := u.Splits[0].Chunk("webapp-rules#00", []string{"rules/a.rules.test.ts"})
			argv := strings.Join(chunk.Argv, " ")
			if !strings.HasPrefix(argv, "node "+filepath.Join(l.Repo, "tools/test/runner/vitest/named-files.mjs")+" run --config vitest.rules.config.ts --maxWorkers=1 ") || strings.Contains(argv, "--coverage") {
				t.Fatalf("the chunk runs %q, want its own config, one worker, and no coverage", argv)
			}
			for _, e := range chunk.Env {
				if e == CoverageLoadedOnlyEnv+"=1" {
					t.Fatalf("the chunk's env %v asks for coverage", chunk.Env)
				}
			}
			if len(u.Atomic) != 0 {
				ids := make([]string, len(u.Atomic))
				for i, a := range u.Atomic {
					ids[i] = a.ID
				}
				t.Fatalf("the suite runs %v, want no typecheck, knip or coverage report of its own", ids)
			}
		})
	}
}

func TestTheSuiteThatOwnsThePackagesLintRunsItSeeded(t *testing.T) {
	// Arrange
	own := roster.Suite{Name: "webapp-rules", Kind: roster.Vitest, Path: "src/webapp", VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/", Lint: true}

	// Act
	checks := vitestChecks(Layout{Self: "/testrun"}, own, "/webapp")

	// Assert: the lint alone, never the ordinary suite's typecheck or knip.
	if len(checks) != 1 {
		t.Fatalf("the suite runs %d checks, want its lint alone", len(checks))
	}
	got := []any{checks[0].ID, strings.Join(checks[0].Argv, " "), checks[0].Dir, checks[0].Slots}
	want := []any{"webapp-rules:lint", "/testrun lint -name webapp-rules -- npm run lint", "/webapp", LintSlots}
	if !slices.Equal(got, want) {
		t.Fatalf("the lint unit = %v, want %v", got, want)
	}
}

func TestVitestOrdinarySuiteRunsUnderNoConfigFlag(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir()}

	// Act
	u, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp", Kind: roster.Vitest}, dir, soloBatches([]string{"test/a.test.ts"}))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	chunk := u.Splits[0].Chunk("webapp#00", []string{"test/a.test.ts"})
	if slices.Contains(chunk.Argv, "--config") {
		t.Fatalf("the ordinary suite's chunk runs %v, want its package's default config", chunk.Argv)
	}
}

// EVERY VITEST UNIT STARTS VITEST ITSELF: through npx each start boots npm
// first, a fifth of a CPU-second a process (vitestArgv). One that runs test
// files hands vitest their list, which it would else make by listing the package
// (vitestRunArgv); the coverage merge runs none.
func TestEveryVitestUnitStartsVitestItself(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir(), Coverage: true}
	s := roster.Suite{Name: "webapp", Kind: roster.Vitest, IntegrationConfig: "vitest.integration.config.ts"}
	batches := soloBatches([]string{"test/a.test.ts"})

	// Act
	unit, err := vitestUnitsForBatches(l, s, dir, batches)
	if err != nil {
		t.Fatal(err)
	}
	integration, err := vitestIntegrationSplits(l, s, dir, batches)
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	units := []run.Spec{
		unit.Splits[0].Chunk("webapp#00", []string{"test/a.test.ts"}),
		integration[0].Chunk("webapp:integration#00", []string{"test/a.test.ts"}),
	}
	for _, a := range unit.Atomic {
		if a.ID == "webapp:coverage" {
			units = append(units, a)
		}
	}
	if len(units) != 3 {
		t.Fatalf("planned %d vitest units, want the unit chunk, the integration chunk and the coverage merge", len(units))
	}
	named, own := filepath.Join(dir, "tools/test/runner/vitest/named-files.mjs"), "node_modules/vitest/vitest.mjs"
	for i, entry := range []string{named, named, own} {
		u := units[i]
		if want := []string{"node", entry, "run"}; !slices.Equal(u.Argv[:3], want) {
			t.Errorf("%s starts with %q, want %q", u.ID, u.Argv[:3], want)
		}
	}
}

func TestCheckVitestOwnership(t *testing.T) {
	own := roster.Suite{Name: "webapp-rules", Kind: roster.Vitest, Path: "src/webapp", VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/"}
	ordinary := roster.Suite{Name: "webapp", Kind: roster.Vitest, Path: "src/webapp"}
	elsewhere := roster.Suite{Name: "shim", Kind: roster.Vitest, Path: "src/shim/claude"}
	tests := []struct {
		name  string
		suite roster.Suite
		files []string
		want  string
	}{
		{"an own-config suite's files inside its directory", own, []string{"rules/a.rules.test.ts", "rules/feed/b.rules.test.ts"}, ""},
		{"an own-config suite's file outside its directory", own, []string{"rules/a.rules.test.ts", "test/b.test.ts"},
			"webapp-rules's vitest.rules.config.ts runs files outside its directory rules/: test/b.test.ts"},
		{"the ordinary suite's files outside every own directory", ordinary, []string{"test/a.test.ts"}, ""},
		{"the ordinary suite's file in the rule suite's directory", ordinary, []string{"test/a.test.ts", "rules/b.rules.test.ts"},
			"webapp's vitest.config.ts runs files another suite owns: rules/b.rules.test.ts (webapp-rules's)"},
		{"another package's file in a directory of the same name", elsewhere, []string{"rules/a.test.ts"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := checkVitestOwnership(tt.suite, tt.files)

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

// soloBatches is FILES as one batch each, named by the file: the shape a
// suite whose every file the roster never reuses is cut into.
func soloBatches(files []string) []FileBatch {
	out := make([]FileBatch, 0, len(files))
	for _, f := range files {
		out = append(out, FileBatch{Name: f, Files: []string{f}})
	}
	return out
}

func TestUnitTagSpellsSlashesSoTwoDirectoriesNeverShareOne(t *testing.T) {
	// Act
	a, b := unitTag("src/webapp/test/x/a.test.ts#00"), unitTag("src/webapp/test/y/a.test.ts#00")

	// Assert
	if a == b || strings.Contains(a, "/") {
		t.Fatalf("tags = %q %q, want distinct names with no slash", a, b)
	}
}

func TestFlatNamesJoinsEachItemsNamesInItemOrder(t *testing.T) {
	// Act
	got := FlatNames([]string{"b", "a", "c"}, map[string][]string{"a": {"a1"}, "b": {"b1", "b2"}, "z": {"z1"}})

	// Assert
	if !reflect.DeepEqual(got, []string{"b1", "b2", "a1"}) {
		t.Fatalf("FlatNames = %v, want b's then a's names, and no name of an item outside the chunk", got)
	}
}

func TestLispNamesByFilePairsEachNamedFileWithItsNames(t *testing.T) {
	tests := []struct {
		name  string
		names map[string][]string
		want  string
	}{
		{name: "no file named", want: ""},
		{name: "one named file of two", names: map[string][]string{"test-b.el": {"b-1"}},
			want: `(list (cons "test-b.el" (list (intern "b-1"))))`},
		{name: "two named files in item order", names: map[string][]string{"test-b.el": {"b-1"}, "test-a.el": {"a-1", "a-2"}},
			want: `(list (cons "test-a.el" (list (intern "a-1") (intern "a-2"))) (cons "test-b.el" (list (intern "b-1"))))`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := lispNamesByFile([]string{"test-a.el", "test-b.el"}, tt.names)

			// Assert
			if got != tt.want {
				t.Fatalf("lispNamesByFile = %q, want %q", got, tt.want)
			}
		})
	}
}

// A GO CHUNK IS TOLD WHERE ITS HARNESSES COUNT LOG RECORDS
// (testenv.LogRecordsOut), and its tests are given what they counted.
func TestAGoChunksTestsAreGivenTheLogRecordsTheirHarnessCounted(t *testing.T) {
	// Arrange
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n")
	counts := t.TempDir()
	_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build", Counts: counts}.units()
	if err != nil {
		t.Fatal(err)
	}
	chunk := split.Chunk("m:p#00", []string{"TestA", "TestB"})
	out := ""
	for _, kv := range chunk.Env {
		if v, ok := strings.CutPrefix(kv, testenv.LogRecordsOut+"="); ok {
			out = v
		}
	}
	if out == "" || filepath.Dir(out) != counts {
		t.Fatalf("chunk env = %q, want %s naming a file in %s", chunk.Env, testenv.LogRecordsOut, counts)
	}
	if err := testenv.CountLogRecords(func(string) string { return out }, "TestA", 5); err != nil {
		t.Fatal(err)
	}

	// Act
	tests, err := chunk.Tests([]byte("--- PASS: TestA (0.10s)\n--- PASS: TestB (0.20s)\nPASS\n"), true)

	// Assert
	if err != nil || len(tests) != 2 {
		t.Fatalf("Tests = %+v, %v; want two", tests, err)
	}
	if !tests[0].HasLogRecords || tests[0].LogRecords != 5 || tests[1].HasLogRecords {
		t.Fatalf("tests = %+v, want TestA with its 5 records and TestB uncounted", tests)
	}
}

// A GO CHUNK IS TOLD WHERE ITS HARNESSES RECORD PHASE CPU
// (testenv.PhasesOut), and its spec names that same file for the runner to
// read; a package with no phases directory records none.
func TestAGoChunkIsToldWhereItsHarnessRecordsPhaseCPU(t *testing.T) {
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	cases := []struct {
		name   string
		phases string
	}{
		{"a phases directory gives each chunk its file", t.TempDir()},
		{"no phases directory records none", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build", Phases: tc.phases}.units()
			if err != nil {
				t.Fatal(err)
			}

			// Act
			chunk := split.Chunk("m:p#00", []string{"TestA"})

			// Assert
			env := ""
			for _, kv := range chunk.Env {
				if v, ok := strings.CutPrefix(kv, testenv.PhasesOut+"="); ok {
					env = v
				}
			}
			if tc.phases == "" {
				if env != "" || chunk.Phases != "" {
					t.Fatalf("chunk env %q, Phases %q; want no phase file", chunk.Env, chunk.Phases)
				}
				return
			}
			if env == "" || filepath.Dir(env) != tc.phases || chunk.Phases != env {
				t.Fatalf("chunk env = %q, Phases %q; want %s and Phases naming one file in %s", chunk.Env, chunk.Phases, testenv.PhasesOut, tc.phases)
			}
		})
	}
}

// A GO CHUNK IS TOLD WHERE ITS PROCESSES COUNT THEIR TIMERS (census.Env), and
// its spec names that same file for the runner to read; a package with no
// timers directory counts none.
func TestAGoChunkIsToldWhereItsProcessesCountTheirTimers(t *testing.T) {
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	for _, tc := range []struct{ name, timers string }{
		{"a timers directory gives each chunk its file", filepath.Join(t.TempDir(), "timers")},
		{"no timers directory counts none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build", Timers: tc.timers}.units()
			if err != nil {
				t.Fatal(err)
			}
			want, wantEnv := "", false
			if tc.timers != "" {
				want, wantEnv = filepath.Join(tc.timers, unitTag("m:p#00")+".jsonl"), true
			}

			// Act.
			chunk := split.Chunk("m:p#00", []string{"TestA"})

			// Assert.
			if chunk.Timers != want || slices.Contains(chunk.Env, census.Env+"="+want) != wantEnv {
				t.Fatalf("Timers %q, chunk env %q; want %s naming %q (%v)", chunk.Timers, chunk.Env, census.Env, want, wantEnv)
			}
			if tc.timers != "" {
				if info, err := os.Stat(tc.timers); err != nil || !info.IsDir() {
					t.Fatalf("the timers directory was not made: %v", err)
				}
			}
		})
	}
}

// ONLY UNIT TESTS ARE HELD TO SITTING THROUGH NO LONG WAIT (run.Spec.UnitTier):
// a package whose tests run our programs waits on processes no fake clock moves.
func TestAGoChunkIsOfTheUnitTierUnlessItsTestsRunPrograms(t *testing.T) {
	module := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	for _, tc := range []struct {
		name     string
		programs []string
		want     bool
	}{
		{"a package that runs no program", nil, true},
		{"a package that runs the daemon", []string{"zettel"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			_, split, err := goPkg{Suite: "m", Module: module, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build", Programs: tc.programs}.units()
			if err != nil {
				t.Fatal(err)
			}

			// Act.
			chunk := split.Chunk("m:p#00", []string{"TestA"})

			// Assert.
			if chunk.UnitTier != tc.want {
				t.Fatalf("UnitTier = %v, want %v", chunk.UnitTier, tc.want)
			}
		})
	}
}

// EVERY GO SUITE COUNTS ITS TIMERS: the package a roster suite's build plans
// names a timers directory of the run's own, never of the checkout.
func TestEveryPlannedGoPackageCountsItsTimersInTheRunsWorkDirectory(t *testing.T) {
	// Act.
	p := GoBuild{}.pkgOf(Layout{Work: "/work"}, roster.Suite{Name: "daemon"}, "internal/x")

	// Assert.
	if want := filepath.Join("/work", "timers", "daemon"); p.Timers != want {
		t.Fatalf("Timers = %q, want %q", p.Timers, want)
	}
}

// TestEveryVitestConfigReportsOnlyLoadedFilesInACoverageChunk pins the
// contract CoverageLoadedOnlyEnv names: each vitest suite's unit config reads
// it and leaves coverage.include unset when it is set.
func TestEveryVitestConfigReportsOnlyLoadedFilesInACoverageChunk(t *testing.T) {
	for _, config := range []string{"src/webapp/vitest.config.ts", "src/shim/claude/vitest.config.ts"} {
		// Arrange
		path := filepath.Join("..", "..", "..", "..", "..", config)

		// Act
		b, err := os.ReadFile(path)

		// Assert
		if err != nil {
			t.Fatal(err)
		}
		if want := "process.env." + CoverageLoadedOnlyEnv + ` === "1" ? undefined : `; !strings.Contains(string(b), want) {
			t.Errorf("%s does not leave coverage.include unset under %s", config, CoverageLoadedOnlyEnv)
		}
		if !strings.Contains(string(b), "excludeAfterRemap: true") {
			t.Errorf("%s does not filter the merged coverage by include (excludeAfterRemap)", config)
		}
	}
}

// EVERY TEST PROCESS SAYS HOW A PROFILING RUN PROFILES IT (internal/profile):
// a Go chunk is its test binary, a vitest batch is node, a check is neither.
func TestEveryChunkNamesItsProfiler(t *testing.T) {
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir()}
	goModule := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	_, goSplit, err := goPkg{Suite: "m", Module: goModule, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build"}.units()
	if err != nil {
		t.Fatal(err)
	}
	units, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, dir, soloBatches([]string{"src/a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	integration, err := vitestIntegrationSplits(l, roster.Suite{Name: "webapp", IntegrationConfig: "c.ts"}, dir, soloBatches([]string{"test/a.integration.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	typecheck := slices.IndexFunc(units.Atomic, func(s run.Spec) bool { return s.ID == "webapp:typecheck" })
	tests := []struct {
		name string
		spec run.Spec
		want run.Profiler
	}{
		{name: "a Go chunk is its test binary", spec: goSplit.Chunk("m:p#00", []string{"TestA"}), want: run.GoTestProfiler},
		{name: "a named Go chunk too", spec: goSplit.Named("m:p#01", []string{"TestA"}, nil), want: run.GoTestProfiler},
		{name: "a vitest batch is node", spec: units.Splits[0].Chunk("webapp#00", []string{"src/a.test.ts"}), want: run.NodeProfiler},
		{name: "a vitest integration batch is node", spec: integration[0].Chunk(integration[0].Group+"#00", []string{"test/a.integration.test.ts"}), want: run.NodeProfiler},
		{name: "a check is not profiled itself", spec: units.Atomic[typecheck], want: run.NoProfiler},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.spec.Profiler

			// Assert
			if got != tt.want {
				t.Fatalf("%s's Profiler = %d, want %d", tt.spec.ID, got, tt.want)
			}
		})
	}
}

// A GO CHUNK IS KILLED WITH SIGQUIT, so one killed where it hung prints every
// goroutine's stack; every other unit keeps SIGTERM (zero).
func TestEveryChunkNamesItsKillSignal(t *testing.T) {
	dir := t.TempDir()
	l := Layout{Repo: dir, Work: t.TempDir()}
	goModule := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	_, goSplit, err := goPkg{Suite: "m", Module: goModule, Rel: "p", Bin: "/b", Self: "/testrun", After: "m:build"}.units()
	if err != nil {
		t.Fatal(err)
	}
	units, err := vitestUnitsForBatches(l, roster.Suite{Name: "webapp"}, dir, soloBatches([]string{"src/a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		spec run.Spec
		want syscall.Signal
	}{
		{name: "a Go chunk is SIGQUIT", spec: goSplit.Chunk("m:p#00", []string{"TestA"}), want: syscall.SIGQUIT},
		{name: "a named Go chunk too", spec: goSplit.Named("m:p#01", []string{"TestA"}, nil), want: syscall.SIGQUIT},
		{name: "a vitest batch keeps the default", spec: units.Splits[0].Chunk("webapp#00", []string{"src/a.test.ts"}), want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.spec.KillSignal

			// Assert
			if got != tt.want {
				t.Fatalf("%s's KillSignal = %v, want %v", tt.spec.ID, got, tt.want)
			}
		})
	}
}

func TestJoinKeepsEveryFieldOfBothUnits(t *testing.T) {
	// Arrange: one entry in every field of each side, so a field added to
	// Units and not joined fails here.
	filled := func(side string) Units {
		var u Units
		v := reflect.ValueOf(&u).Elem()
		for i := range v.NumField() {
			switch f := v.Field(i); f.Kind() {
			case reflect.Slice:
				f.Set(reflect.MakeSlice(f.Type(), 1, 1))
			case reflect.Map:
				f.Set(reflect.MakeMap(f.Type()))
				f.SetMapIndex(reflect.ValueOf(side), reflect.Zero(f.Type().Elem()))
			default:
				t.Fatalf("Units.%s is a %s, which this test cannot fill: say here how an entry of it is made", v.Type().Field(i).Name, f.Kind())
			}
		}
		return u
	}

	// Act
	got := reflect.ValueOf(filled("one").join(filled("other")))

	// Assert
	for i := range got.NumField() {
		if n := got.Field(i).Len(); n != 2 {
			t.Errorf("join holds %d of the 2 entries of Units.%s", n, got.Type().Field(i).Name)
		}
	}
}

func TestJoinRefusesAUnitBothPassesRun(t *testing.T) {
	// Arrange
	u := Units{Invocations: Invocations{"m:a": {}}}
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "both run unit m:a") {
			t.Fatalf("join panicked with %q, want the unit both passes run", got)
		}
	}()

	// Act
	u.join(u)
}

func TestEveryChunkKindStreamsItsTests(t *testing.T) {
	// Arrange
	module := ertModule(t, map[string]string{"x": ""})
	ert, err := ertUnits(Layout{Repo: module, Work: t.TempDir()}, roster.Suite{Name: "ert", Kind: roster.ERT, Path: "src/emacs/lisp"})
	if err != nil {
		t.Fatal(err)
	}
	harness := splitScriptUnitsForItems(filepath.Join(module, "bin", "h.sh"), roster.Suite{Name: "h", Kind: roster.SplitScript}, []string{"x"})
	goModule := goPackageFixture(t, "func TestA(t *testing.T) {}\n")
	_, goSplit, err := goPkg{Suite: "m", Module: goModule, Rel: "p", Bin: "/b"}.units()
	if err != nil {
		t.Fatal(err)
	}
	vitestDir := t.TempDir()
	vitest, err := vitestUnitsForBatches(Layout{Repo: vitestDir, Work: t.TempDir()}, roster.Suite{Name: "webapp"}, vitestDir, soloBatches([]string{"a.test.ts"}))
	if err != nil {
		t.Fatal(err)
	}
	sources, script := run.Spec{}, run.Spec{}
	scriptTests(&script, roster.Suite{Name: "s"})
	sources.Stream = func() unitout.Reader { return unitout.NewSourcesReader("bc", []string{"a.el"}) }
	tests := []struct {
		kind  string
		chunk run.Spec
		line  string
	}{
		{kind: "ert", chunk: ert.Splits[0].Chunk("ert#00", []string{"x"}), line: "   passed  1/1  x (2.500000 sec)"},
		{kind: "harness groups", chunk: harness.Splits[0].Chunk("h#00", []string{"x"}), line: "TESTRUN-ITEM x 2.5"},
		{kind: "harness cases", chunk: script, line: "  PASS: x"},
		{kind: "source check", chunk: sources, line: "TESTRUN-ITEM a.el 2.5"},
		{kind: "go", chunk: goSplit.Chunk("m:p#00", []string{"TestA"}), line: "--- PASS: TestA (2.5s)"},
		{kind: "vitest", chunk: vitest.Splits[0].Chunk("webapp#00", []string{"a.test.ts"}), line: unitout.VitestEndMarker + `{"file":"/a.test.ts","name":"x","state":"pass"}`},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			// Act
			if tt.chunk.Stream == nil {
				t.Fatalf("the %s chunk streams no test", tt.kind)
			}
			got := tt.chunk.Stream().Line(tt.line)

			// Assert
			if len(got) != 1 {
				t.Fatalf("Line = %+v, want one test", got)
			}
		})
	}
}

func TestScriptTestsReadsTheSuitesOwnReport(t *testing.T) {
	cases := []struct {
		name  string
		suite roster.Suite
		out   string
		want  string
	}{
		{name: "a harness's cases", suite: roster.Suite{Name: "h"}, out: "  PASS: a case\n", want: "a case"},
		{name: "an XCTest suite's cases", suite: roster.Suite{Name: "l", XCTest: true},
			out: "Test Case '-[T.C p]' passed (0.500 seconds).\n", want: "T.C p"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var u run.Spec
			scriptTests(&u, tt.suite)

			// Act
			got, err := u.Tests([]byte(tt.out), true)

			// Assert
			if err != nil || len(got) != 1 || got[0].Name != tt.want {
				t.Fatalf("Tests = %+v, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestQuietVitestOutput(t *testing.T) {
	// Arrange: the reporter starts each marker on a line of its own.
	out := "one\n\n" + unitout.VitestBeginMarker + "{}\ntwo\n\n" + unitout.VitestDoneMarker + "1\n"

	// Act
	got := string(QuietVitestOutput([]byte(out), true))

	// Assert
	if got != "one\ntwo\n" {
		t.Fatalf("QuietVitestOutput = %q", got)
	}
}
