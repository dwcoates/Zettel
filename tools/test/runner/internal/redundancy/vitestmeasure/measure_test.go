package vitestmeasure

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

// shop is a package of two sources and two test files under a fake vitest.
// Faults 1 to 3 stand in src/price.ts: one catches 1 and 2, two only 1, and
// nothing else is touched by any.
func shop(t *testing.T) (*vitest, Config) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"shop/package-lock.json":     "{}",
		"shop/vitest.config.ts":      "export default {};",
		"shop/src/price.ts":          "export const price = 1;",
		"shop/src/price.d.ts":        "",
		"shop/src/fake/price.ts":     "",
		"shop/node_modules/a/src.ts": "",
		"shop/test/a.test.ts":        "import \"../src/price\";\nit(\"one\", () => {\n  x();\n});\nit(\"two\", () => x());\n",
		"shop/test/b.test.ts":        "it(\"idle\", () => {});\n",
	} {
		at := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var faults []string
	for id := 1; id <= 3; id++ {
		faults = append(faults, fmt.Sprintf(`{"id": %d, "file": "src/price.ts", "line": 1, "col": %d, "start": %d, "end": %d, "fn": "", "op": "zero", "kind": "values"}`, id, id, id*2, id*2+1))
	}
	f := &vitest{t: t, n: 3, own: map[string]string{"vitest.config.ts": "node"}, layout: `{"hash": "h", "faults": [` + strings.Join(faults, ",") + `]}`,
		tests:   map[string][]string{"test/a.test.ts": {"one", "two"}, "test/b.test.ts": {"idle"}},
		changes: map[string][]int{"one": {1, 2}, "two": {1}},
		loads:   map[string][]int{},
		does: func(test string, faults []int, _ int) string {
			if test == "one" && (slices.Contains(faults, 1) || slices.Contains(faults, 2)) || test == "two" && slices.Contains(faults, 1) {
				return "fail"
			}
			return "pass"
		}}
	scratch := filepath.Join(root, "scratch")
	if err := os.MkdirAll(WorkersDir(scratch), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, Config{Root: root, Package: filepath.Join(root, "shop"), Configs: []string{"vitest.config.ts"}, Mutate: []string{"src/**/*.ts", "!src/fake/**"}, Runs: 1,
		Out: filepath.Join(root, "out"), Scratch: scratch, Worker: "worker.mjs", MaxLoad: 1e9, QuietWait: time.Minute, Procs: 1, Jobs: 1,
		Suites: []roster.Suite{{Name: "shop", Kind: roster.Vitest, Path: "shop", Reuse: &roster.Reuse{}}},
		Tests:  func(string) ([]string, error) { return []string{"test/a.test.ts", "test/b.test.ts"}, nil }}
}

func quiet() *run.Log { return &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now} }

func unrefreshed(context.Context) error { return nil }

func measured(f *vitest, cfg Config) (*measure.Matrix, string, error) {
	var said bytes.Buffer
	x, err := Measure(context.Background(), cfg, f.Exec, f.Exec, unrefreshed, &run.Log{Out: &said, Err: &said, Now: time.Now})
	return x, said.String(), err
}

// EVERY WORKER SERVES HOLDING ITS CORE SEATS, marked as their holder, and
// gives them all back.
func TestAMeasurementsWorkersHoldTheirSeats(t *testing.T) {
	// Arrange
	f, cfg := shop(t)
	p := &pool{}
	cfg.Seats = p.seats()
	var unmarked, started int
	exec := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		started++
		if !slices.Contains(c.Env, cores.UnitEnvEntry(0, fmt.Sprintf("redundancy:node#%d", started))) {
			unmarked++
		}
		return f.Exec(ctx, c)
	}

	// Act
	_, err := Measure(context.Background(), cfg, f.Exec, exec, unrefreshed, quiet())

	// Assert
	if err != nil || p.most == 0 || started == 0 || unmarked != 0 {
		t.Fatalf("%d times held seats, %d of %d workers without their mark (%v)", p.most, unmarked, started, err)
	}
	for id, n := range p.held {
		if n != 0 {
			t.Errorf("%s still holds its seats", id)
		}
	}
}

func TestMeasure(t *testing.T) {
	// Arrange
	f, cfg := shop(t)
	t.Setenv(redundancy.EnvBackground, "yes")

	// Act
	x, said, err := measured(f, cfg)

	// Assert
	if err != nil {
		t.Fatalf("Measure: %v\n%s", err, said)
	}
	var kept []string
	for _, r := range x.Tests {
		if r.Keep {
			kept = append(kept, r.Name)
		}
	}
	if x.Package != "shop" || !slices.Equal(kept, []string{"test/a.test.ts > one", "test/b.test.ts > idle"}) {
		t.Errorf("of %s it keeps %q", x.Package, kept)
	}
	if idle := x.Tests[2]; !strings.Contains(idle.Pinned, "no fault changes anything") {
		t.Errorf("a test no fault touches is pinned for %q", idle.Pinned)
	}
	if one := x.Tests[0]; one.File != "test/a.test.ts" || one.Cost != 2*time.Millisecond {
		t.Errorf("one is %+v", one)
	}
	if got := x.Faults; len(got) != 3 || got[0].Status != measure.Killed || got[1].Status != measure.Killed || got[2].Status != measure.Unreached || got[1].Kind != "values" || got[1].Start != 4 {
		t.Errorf("faults %+v", got)
	}
	if slices.ContainsFunc(f.visits, func(v string) bool {
		return strings.Contains(v, "b.test.ts idle under [") && !strings.HasSuffix(v, "[]")
	}) {
		t.Errorf("a test no fault touches ran under one: %q", f.visits)
	}
	if n := slices.IndexFunc(f.envs, func(env []string) bool { return !slices.Contains(env, redundancy.EnvBackground+"=yes") }); n >= 0 {
		t.Errorf("worker %d was not told it runs in the background: %q", n+1, f.envs[n])
	}
	if left, err := os.ReadDir(WorkersDir(cfg.Scratch)); err != nil || len(left) != 1 {
		t.Errorf("beside the layout it leaves %v (%v)", left, err)
	}

	t.Run("again, of the same inputs", func(t *testing.T) {
		// Arrange
		ran := len(f.ran())

		// Act
		again, said, err := measured(f, cfg)

		// Assert
		if err != nil || len(again.Tests) != 3 || len(f.ran()) != ran || !strings.Contains(said, "measured already") {
			t.Errorf("Measure (%v) ran %q:\n%s", err, f.ran()[ran:], said)
		}
	})
	t.Run("again, of a changed test", func(t *testing.T) {
		// Arrange
		ran := len(f.ran())
		if err := os.WriteFile(filepath.Join(cfg.Package, "test/b.test.ts"), []byte("// changed"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Act
		_, _, err := measured(f, cfg)

		// Assert
		if err != nil || len(f.ran()) == ran {
			t.Errorf("Measure (%v) ran nothing", err)
		}
	})
}

// THE TESTS OF TWO CONFIGS ARE JUDGED AGAINST EACH OTHER, each run with its own:
// an integration test goes where a unit test catches all it does.
func TestMeasureOfTwoConfigs(t *testing.T) {
	// Arrange: opens, of the integration config, catches the fault two does.
	f, cfg := shop(t)
	between(t, f, &cfg)

	// Act
	x, said, err := measured(f, cfg)

	// Assert
	if err != nil {
		t.Fatalf("Measure: %v\n%s", err, said)
	}
	kept := map[string]bool{}
	for _, r := range x.Tests {
		kept[r.Name] = r.Keep
	}
	if !kept[one] || kept[two] || kept["test/it/c.test.ts > opens"] || len(kept) != 4 {
		t.Errorf("it keeps %v", kept)
	}
	for _, at := range []place{{"vitest.config.ts", ""}, {"vitest.it.config.ts", ""}} {
		if !slices.Contains(f.places, at) {
			t.Errorf("no worker was started for %+v: %+v", at, f.places)
		}
	}
	for _, v := range f.visits {
		var n int
		if _, err := fmt.Sscanf(v, "%d:", &n); err != nil {
			t.Fatal(err)
		}
		if it := strings.Contains(v, "test/it/"); it != (f.places[n-1].config == "vitest.it.config.ts") {
			t.Errorf("a worker of %+v was asked for %s", f.places[n-1], v)
		}
	}
	for _, at := range f.places {
		if own := f.own[at.config]; at.environment != "" && at.environment != own {
			t.Errorf("a worker of %s was started in %s, not %s", at.config, at.environment, own)
		}
	}
	if !strings.Contains(said, "for the 3 test files of vitest.config.ts and vitest.it.config.ts") {
		t.Errorf("it does not say what it measures:\n%s", said)
	}

	// What either config is set up with is part of what the verdicts are of.
	for name, tc := range map[string]struct {
		file, text string
		again      bool
	}{
		"again, beside a file no one reads": {"test/it/unread.ts", "", false},
		"again, of another setup file":      {"test/it/setup.ts", "globalThis.x = 1;", true},
		"again, of another own config":      {"vitest.config.ts", "export default { test: {} };", true},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: measured as it stands.
			if _, _, err := measured(f, cfg); err != nil {
				t.Fatal(err)
			}
			ran := len(f.ran())
			if err := os.WriteFile(filepath.Join(cfg.Package, tc.file), []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			_, _, err := measured(f, cfg)

			// Assert
			if err != nil || len(f.ran()) > ran != tc.again {
				t.Errorf("Measure (%v) ran %q", err, f.ran()[ran:])
			}
		})
	}
}

// between gives the shop a second config, whose one test, opens, catches fault 1.
func between(t *testing.T, f *vitest, cfg *Config) {
	t.Helper()
	for name, text := range map[string]string{"vitest.it.config.ts": `export default { test: { setupFiles: ["./test/it/setup.ts"] } };`, "test/it/setup.ts": "", "test/it/c.test.ts": "it(\"opens\", () => {});\n"} {
		at := filepath.Join(cfg.Package, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.own["vitest.it.config.ts"] = "jsdom"
	unit, listed := f.does, cfg.Tests
	f.tests["test/it/c.test.ts"], f.changes["opens"] = []string{"opens"}, []int{1}
	f.does = func(test string, faults []int, served int) string {
		if test == "opens" && slices.Contains(faults, 1) {
			return "fail"
		}
		return unit(test, faults, served)
	}
	cfg.Suites[0].IntegrationConfig = "vitest.it.config.ts"
	cfg.Configs = append(cfg.Configs, "vitest.it.config.ts")
	cfg.Tests = func(config string) ([]string, error) {
		if config == "vitest.it.config.ts" {
			return []string{"test/it/c.test.ts"}, nil
		}
		return listed(config)
	}
}

func TestMeasureOfSomeTestFiles(t *testing.T) {
	// Arrange
	f, cfg := shop(t)
	cfg.Only = []string{"test/a.*"}

	// Act
	x, said, err := measured(f, cfg)

	// Assert
	if err != nil || len(x.Tests) != 2 || slices.ContainsFunc(f.visits, func(v string) bool { return strings.Contains(v, "b.test.ts") }) {
		t.Errorf("Measure (%v) of %+v visited %q:\n%s", err, x, f.visits, said)
	}
}

func TestTestFiles(t *testing.T) {
	list := func(config string) ([]string, error) {
		return map[string][]string{"a.ts": {"test/a1.ts", "test/a2.ts"}, "b.ts": {"test/b1.ts"}, "both.ts": {"test/b1.ts"}}[config], nil
	}
	for _, tc := range []struct {
		name          string
		configs, only []string
		// files are what is run, or want why nothing is.
		files []string
		want  string
	}{
		{"every file of each", []string{"a.ts", "b.ts"}, nil, []string{"test/a1.ts", "test/a2.ts", "test/b1.ts"}, ""},
		{"those named", []string{"a.ts", "b.ts"}, []string{"test/?1.ts"}, []string{"test/a1.ts", "test/b1.ts"}, ""},
		{"no config", nil, nil, nil, "no vitest config is named"},
		{"a config with none", []string{"a.ts", "c.ts"}, nil, nil, "c.ts runs no test file"},
		{"a config none is named of", []string{"a.ts", "b.ts"}, []string{"test/a*"}, nil, "b.ts runs no test file"},
		{"a file of two", []string{"b.ts", "both.ts"}, nil, nil, "test/b1.ts is run with b.ts and with both.ts"},
		{"a glob that names none", []string{"a.ts"}, []string{"test/a1.ts", "test/a3.ts"}, nil, `the -tests glob "test/a3.ts" names no test file of a.ts`},
		{"globs that include nothing", []string{"a.ts"}, []string{"!test/a1.ts"}, nil, "the -tests globs [!test/a1.ts] include nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			files, configs, err := TestFiles(Config{Configs: tc.configs, Only: tc.only, Tests: list})

			// Assert
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) || !slices.Equal(files, tc.files) {
				t.Fatalf("%q (%v), want %q, %q", files, err, tc.files, tc.want)
			}
			for _, f := range files {
				if configs[f] != f[len("test/"):len("test/")+1]+".ts" {
					t.Errorf("%s is run with %s", f, configs[f])
				}
			}
		})
	}
}

func TestMeasureSaysWhatFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*vitest, *Config)
		want string
	}{
		"no worker":                  {func(_ *vitest, c *Config) { c.Jobs = 0 }, "jobs must be at least 1"},
		"no trace":                   {func(_ *vitest, c *Config) { c.Runs = 0 }, "runs must be at least 1"},
		"no load to go on under":     {func(_ *vitest, c *Config) { c.MaxLoad = 0 }, "positive max load"},
		"globs that name no source":  {func(_ *vitest, c *Config) { c.Mutate = []string{"lib/**"} }, "holds no source"},
		"one glob that names none":   {func(_ *vitest, c *Config) { c.Mutate = append(c.Mutate, "src/*.tsx") }, `the -mutate glob "src/*.tsx" names no source`},
		"a rule suite":               {func(_ *vitest, c *Config) { c.Suites[0].Rules = true }, "hold the sources' text to rules"},
		"a config with no test file": {func(_ *vitest, c *Config) { c.Tests = func(string) ([]string, error) { return nil, nil } }, "runs no test file"},
		"test files that cannot list": {func(_ *vitest, c *Config) {
			c.Tests = func(string) ([]string, error) { return nil, fmt.Errorf("no npm") }
		}, "no npm"},
		"a pin no test holds":         {func(_ *vitest, c *Config) { c.Pins = []string{"test/a.test.ts > gone"} }, `no test is named "test/a.test.ts > gone"`},
		"a layout out of order":       {func(f *vitest, _ *Config) { f.layout = `{"faults": [{"id": 2}]}` }, "fault 1 of the layout is numbered 2"},
		"a worker of no environment":  {func(f *vitest, _ *Config) { f.own = nil }, "a worker of vitest.config.ts names no environment"},
		"a source no fault goes into": {func(_ *vitest, c *Config) { c.Mutate = []string{"package-lock.json"} }, "in .ts and .tsx sources alone"},
		"a test file that is not there": {func(_ *vitest, c *Config) {
			c.Tests = func(string) ([]string, error) { return []string{"test/z.test.ts"}, nil }
		}, "z.test.ts"},
		"tests that run a bundle": {func(_ *vitest, c *Config) {
			c.Suites[0].IntegrationConfig, c.Suites[0].IntegrationEntries, c.Configs = "vitest.it.config.ts", []string{"src/price.ts"}, []string{"vitest.config.ts", "vitest.it.config.ts"}
		}, "run a bundle built from src/price.ts"},
		"tests that run a bundle, spelled otherwise": {func(_ *vitest, c *Config) {
			c.Suites[0].IntegrationConfig, c.Suites[0].IntegrationEntries, c.Configs = "vitest.it.config.ts", []string{"src/price.ts"}, []string{"./vitest.it.config.ts"}
		}, "run a bundle built from src/price.ts"},
		"a config no suite runs": {func(_ *vitest, c *Config) { c.Configs = []string{"vitest.odd.config.ts"} }, "no suite of the roster runs vitest.odd.config.ts"},
		"a file that ends its worker as it loads": {func(f *vitest, _ *Config) {
			f.ends = func(string, int) bool { return true }
		}, "a worker loading test/a.test.ts with no fault active was lost"},
		"a layout that is none":         {func(f *vitest, _ *Config) { f.layout = `no` }, "read the faults"},
		"a test file that holds no one": {func(f *vitest, _ *Config) { f.tests["test/b.test.ts"] = nil }, "test/b.test.ts holds no test"},
		"a test file that ends its worker": {func(f *vitest, _ *Config) {
			f.does = func(string, []int, int) string { return "dies" }
		}, "test/a.test.ts does not run to its end with no fault active"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f, cfg := shop(t)
			tc.edit(f, &cfg)

			// Act
			_, _, err := measured(f, cfg)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Measure: %v, want %q", err, tc.want)
			}
		})
	}
}

// opened is an adapter over the shop, its workers ready to hire.
func opened(t *testing.T, does func(test string, faults []int, served int) string) (adapter, *vitest) {
	t.Helper()
	f, cfg := shop(t)
	f.does = does
	var said bytes.Buffer
	m := &measurer{cfg: cfg, configs: map[string]string{"test/a.test.ts": "vitest.config.ts", "test/b.test.ts": "vitest.config.ts"}, own: map[string]string{"vitest.config.ts": "node"}, whole: map[string]measure.Traced{}, Measurer: &measure.Measurer{Log: &run.Log{Out: &said, Err: &said, Now: time.Now}, Faults: make([]redundancy.Fault, 3)}}
	m.crew = newCrew(1, func(_ context.Context, n int, at place) (*worker, error) {
		return hire(context.Background(), context.Background(), f.Exec, &crewWide{}, nil, "worker.mjs", workerDir(cfg.Scratch, n), plan{Package: cfg.Package, Config: at.config, Environment: at.environment, Layout: m.layoutFile()}, nil)
	}, func() error { return nil })
	t.Cleanup(func() {
		if err := m.crew.dismiss(); err != nil {
			t.Error(err)
		}
	})
	return adapter{m}, f
}

const (
	one  = "test/a.test.ts > one"
	two  = "test/a.test.ts > two"
	idle = "test/b.test.ts > idle"
)

// A FAILURE IS THE FAULT'S ONLY IF THE SAME TESTS PASS WITHOUT IT right after,
// and one test's only if it then fails again, or in a process that ran nothing
// before.
func TestRunTellsAFaultsFailureFromAnEarlierVisits(t *testing.T) {
	// under has the test one end so where a fault is active.
	under := func(state string) func(string, []int, int) string {
		return func(test string, faults []int, _ int) string {
			if test == "one" && len(faults) > 0 {
				return state
			}
			return "pass"
		}
	}
	for _, tc := range []struct {
		name  string
		tests []string
		does  func(test string, faults []int, served int) string
		// holds says one leaves what no visit can clear.
		holds bool
		// failed says one is, and ran the visits after the one that marks the
		// worker, "." for one with no fault active.
		failed bool
		ran    string
	}{
		{"it passes", []string{one, two}, pass, false, false, "F"},
		{"the fault fails it", []string{one, two}, under("fail"), false, true, "F."},
		{"the fault fails it alone", []string{one}, under("fail"), false, true, "F.F"},
		{"an earlier visit fails it", []string{one, two}, func(test string, _ []int, served int) string {
			if test == "one" && served > 0 {
				return "fail"
			}
			return "pass"
		}, false, false, "F.F"},
		{"what an earlier visit left fails the next alone", []string{one}, func(_ string, _ []int, served int) string {
			if served == 1 {
				return "fail"
			}
			return "pass"
		}, false, false, "F.FF"},
		{"both would", []string{one, two}, func(test string, faults []int, served int) string {
			if test == "one" && (served > 0 || len(faults) > 0) {
				return "fail"
			}
			return "pass"
		}, false, true, "F.F"},
		{"it ends the worker", []string{one, two}, under("dies"), false, true, "FF"},
		{"it leaves the worker unable to serve", []string{one, two}, under("fail"), true, true, "FF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a worker that has run a test already.
			a, f := opened(t, tc.does)
			f.holds = map[string]bool{"one": tc.holds}
			if _, err := a.clean(context.Background(), "test/b.test.ts", nil, false); err != nil {
				t.Fatal(err)
			}
			before := len(f.visits)

			// Act
			e, err := a.Run(context.Background(), []int{1}, tc.tests, time.Minute)

			// Assert
			if ran := f.told(before); err != nil || (e.Failed[one] != nil || e.Current == one) != tc.failed || e.Failed[two] != nil || ran != tc.ran {
				t.Errorf("%+v (%v) after %q, want one failed %t after %q\n%q", e, err, ran, tc.failed, tc.ran, f.visits)
			}
		})
	}
}

// told spells the visits from one on that ran a test: "F" under a fault, "."
// under none.
func (f *vitest) told(from int) string {
	ran := ""
	for _, v := range f.visits[from:] {
		switch {
		case strings.Contains(v, ".test.ts  under"): // loading it
		case strings.HasSuffix(v, "under []"):
			ran += "."
		default:
			ran += "F"
		}
	}
	return ran
}

// A FRESH RUN IS ONE VISIT to a worker that ran no test before.
func TestRunFreshRunsWhereNothingRanBefore(t *testing.T) {
	// Arrange
	a, f := opened(t, func(_ string, _ []int, served int) string {
		if served > 0 {
			return "fail"
		}
		return "pass"
	})
	if _, err := a.clean(context.Background(), "test/b.test.ts", nil, false); err != nil {
		t.Fatal(err)
	}
	before := len(f.visits)

	// Act
	e, err := a.RunFresh(context.Background(), []int{1}, []string{one}, time.Minute)

	// Assert
	if err != nil || !unharmed(e) || f.told(before) != "F" || f.started != 2 {
		t.Errorf("%+v (%v) after %q in %d workers", e, err, f.visits, f.started)
	}
}

// EVERY FILE OF A FRESH RUN HAS A WORKER THAT RAN NO TEST: the file before it
// leaves as much as an earlier visit.
func TestAFreshRunGivesEachFileAWorkerOfItsOwn(t *testing.T) {
	// Arrange
	a, f := opened(t, pass)

	// Act
	_, errFresh := a.RunFresh(context.Background(), []int{1}, []string{one, idle}, time.Minute)
	fresh := f.started
	_, err := a.Run(context.Background(), []int{1}, []string{one, idle}, time.Minute)

	// Assert
	if errFresh != nil || err != nil || fresh != 2 || f.started != 2 {
		t.Errorf("two files in %d workers fresh (%v), then in %d more (%v)", fresh, errFresh, f.started-fresh, err)
	}
}

// A WORKER THAT HOLDS SOMETHING SERVES NO OTHER RUN, and the file that did it
// is named once.
func TestAWorkerThatHoldsSomethingIsLeft(t *testing.T) {
	// Arrange
	a, f := opened(t, pass)
	f.holds = map[string]bool{"one": true}
	var said bytes.Buffer
	a.m.Log = &run.Log{Out: &said, Err: &said, Now: time.Now}

	// Act
	var errs []error
	for range 2 {
		_, err := a.Run(context.Background(), []int{1}, []string{one}, time.Minute)
		errs = append(errs, err)
	}

	// Assert
	if errs[0] != nil || errs[1] != nil || f.started != 2 {
		t.Errorf("two runs (%v) in %d workers", errs, f.started)
	}
	if n := strings.Count(said.String(), "a run of test/a.test.ts leaves something no visit can clear"); n != 1 {
		t.Errorf("it says so %d times:\n%s", n, said.String())
	}
}

// A FILE THAT NO LONGER LOADS WHERE TESTS RAN BEFORE is loaded in another
// worker: what an earlier visit left there may be why.
func TestAFileIsLoadedWhereAnEarlierVisitCannotEndIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		ends func(file string, served int) bool
		want string
	}{
		{"an earlier visit's doing", func(_ string, served int) bool { return served > 0 }, ""},
		{"the file's own", func(file string, _ int) bool { return file == "test/a.test.ts" }, "a worker loading test/a.test.ts with no fault active was lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			a, f := opened(t, pass)
			f.ends = tc.ends
			if _, err := a.clean(context.Background(), "test/b.test.ts", nil, false); err != nil {
				t.Fatal(err)
			}

			// Act
			e, err := a.Run(context.Background(), []int{1}, []string{one}, time.Minute)

			// Assert
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Run: %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil || !unharmed(e) || f.started != 2 {
				t.Errorf("%+v (%v) in %d workers", e, err, f.started)
			}
		})
	}
}

// EACH TEST RUNS WITH ITS FILE'S CONFIG IN THE ENVIRONMENT IT NAMES, and where those of one end
// their worker nothing is said of the rest.
func TestRunKeepsEachPlaceItsOwnWorkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		// config is that of b, and environment what it names.
		config, environment string
		does                func(string, []int, int) string
		places              []place
		left                []string
	}{
		{"an environment of its own", "vitest.config.ts", "jsdom", pass, []place{node, page}, nil},
		{"a config of its own", "vitest.it.config.ts", "", pass, []place{node, {"vitest.it.config.ts", "happy-dom"}}, nil},
		{"the first ends its worker", "vitest.config.ts", "jsdom", func(string, []int, int) string { return "dies" }, []place{node}, []string{one, idle}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			a, f := opened(t, tc.does)
			a.m.configs["test/b.test.ts"], a.m.environments = tc.config, map[string]string{"test/b.test.ts": tc.environment}
			a.m.own["vitest.it.config.ts"] = "happy-dom"

			// Act
			e, err := a.RunFresh(context.Background(), []int{1}, []string{one, idle}, time.Minute)

			// Assert
			if err != nil || !slices.Equal(f.places, tc.places) || !slices.Equal(e.Left, tc.left) {
				t.Errorf("%+v (%v) in %+v", e, err, f.places)
			}
		})
	}
}

func TestTogetherCountsWhatOnlyTheWholeFileChanged(t *testing.T) {
	// Arrange: of six faults, loading the file changes the first, each test one
	// of its own, and the whole file the fourth too.
	set := func(ids ...int) redundancy.IndexSet {
		s := redundancy.NewIndexSet(6)
		for _, id := range ids {
			s.Add(id - 1)
		}
		return s
	}
	a := adapter{&measurer{Measurer: &measure.Measurer{Faults: make([]redundancy.Fault, 6)},
		whole: map[string]measure.Traced{"a": {Changed: set(1, 2, 3, 4), Started: set(1)}, "b": {Changed: set(5), Started: set()}}}}
	first, second := &measure.Candidate{File: "a", Changed: set(2), Reached: set(2)}, &measure.Candidate{File: "a", Changed: set(3), Reached: set(3)}
	unmeasured, other := &measure.Candidate{File: "a"}, &measure.Candidate{File: "b", Changed: set(5), Reached: set(5)}

	// Act
	a.Together([]*measure.Candidate{first, second, unmeasured, other})

	// Assert
	if !slices.Equal(first.Changed, set(2, 4)) || !slices.Equal(second.Changed, set(3, 4)) || !slices.Equal(first.Reached, set(2, 4)) {
		t.Errorf("the file's tests change %v and %v", first.Changed, second.Changed)
	}
	if unmeasured.Changed != nil || !slices.Equal(other.Changed, set(5)) {
		t.Errorf("others change %v and %v", unmeasured.Changed, other.Changed)
	}
}

func TestRunVisitsEachTestsFile(t *testing.T) {
	// Arrange
	a, f := opened(t, pass)

	// Act
	e, err := a.Run(context.Background(), []int{1, 3}, []string{"test/a.test.ts > one", "test/b.test.ts > idle", "test/a.test.ts > two"}, time.Minute)

	// Assert
	if err != nil || !unharmed(e) || e.CPU != 4*time.Millisecond {
		t.Errorf("%+v (%v)", e, err)
	}
	if want := []string{"1: test/a.test.ts one+two under [1 3]", "1: test/b.test.ts idle under [1 3]"}; !slices.Equal(f.ran(), want) {
		t.Errorf("ran %q, want %q", f.ran(), want)
	}
}

// WHERE EARLIER FILES TOOK THE WHOLE TIME, nothing is said of the later ones.
func TestRunLeavesWhatItHasNoTimeFor(t *testing.T) {
	// Arrange
	a, f := opened(t, pass)

	// Act
	e, err := a.Run(context.Background(), []int{1}, []string{"test/a.test.ts > one", "test/b.test.ts > idle"}, 0)

	// Assert
	if err != nil || len(f.ran()) != 0 || !slices.Equal(e.Left, []string{"test/a.test.ts > one", "test/b.test.ts > idle"}) || len(e.TimedOut) != 0 {
		t.Errorf("%+v (%v) after %q", e, err, f.ran())
	}
}

func TestProcessNamesWhatIsAsked(t *testing.T) {
	// Arrange
	a := adapter{}
	same := a.Process([]int{1}, []string{"a > b"}, time.Second)

	// Act and assert
	for _, other := range []string{a.Process([]int{2}, []string{"a > b"}, time.Second), a.Process([]int{1}, []string{"a > c"}, time.Second), a.Process([]int{1}, []string{"a > b"}, time.Minute)} {
		if other == same {
			t.Errorf("two processes go by %s", same)
		}
	}
	if a.Test("a > b") != "a > b" {
		t.Error("a test is not its own leaf")
	}
}

func TestTrace(t *testing.T) {
	for _, tc := range []struct {
		name string
		does func(test string, faults []int, served int) string
		says string
	}{
		{"a test that passes", pass, ""},
		{"a test that skips", func(string, []int, int) string { return "skip" }, "it skips here"},
		{"a test that fails", func(string, []int, int) string { return "fail" }, "it does not pass alone"},
		{"a test an earlier visit fails", func(_ string, _ []int, served int) string {
			if served > 0 {
				return "fail"
			}
			return "pass"
		}, ""},
		{"a test that starts a node", nil, "it starts a node of its own"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a worker that has run a test already.
			a, f := opened(t, pass)
			if tc.does != nil {
				f.does = tc.does
			}
			f.nodes = map[string]bool{"one": tc.does == nil}
			all := redundancy.NewIndexSet(3)
			all.Add(0)
			a.m.whole["test/a.test.ts"] = measure.Traced{Changed: all, Started: redundancy.NewIndexSet(3)}
			if _, err := a.clean(context.Background(), "test/b.test.ts", nil, false); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := a.Trace(context.Background(), one)

			// Assert
			if err != nil || !strings.Contains(got.Unmeasured, tc.says) || (got.Unmeasured == "") != (tc.says == "") {
				t.Fatalf("trace (%v): %+v", err, got)
			}
			if tc.says == "" && (got.Changed.Len() != 2 || got.Started == nil || got.Started.Len() != 0) {
				t.Errorf("it changed %v, and %v before it began", got.Changed, got.Started)
			}
		})
	}
	t.Run("a test of a file no fault changes anything in", func(t *testing.T) {
		// Arrange
		a, f := opened(t, pass)
		loads := redundancy.NewIndexSet(3)
		loads.Add(2)
		a.m.whole["test/a.test.ts"] = measure.Traced{Changed: loads, Started: loads, Cost: time.Second}

		// Act
		got, err := a.Trace(context.Background(), one)

		// Assert
		if err != nil || got.Cost != time.Second || len(f.visits) != 0 {
			t.Errorf("trace (%v): %+v after %q", err, got, f.visits)
		}
	})
}

// A TEST MAY WAIT MORE THAN IT WORKS, and a run of it is held to its cost.
func TestACostIsTheLongerOfTheTwo(t *testing.T) {
	a := adapter{&measurer{Measurer: &measure.Measurer{Faults: make([]redundancy.Fault, 3)}}}
	for spelled, want := range map[string]time.Duration{`"cpuMs": 2, "wallMs": 9`: 9 * time.Millisecond, `"cpuMs": 4, "wallMs": 3`: 4 * time.Millisecond} {
		if got, err := a.traced(ended(t, `{"reached": "AA==", "changed": "AA==", "loaded": "AA==", `+spelled+`}`)); err != nil || got.Cost != want {
			t.Errorf("%s costs %s (%v)", spelled, got.Cost, err)
		}
	}
}

func TestEnvironments(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	for name, text := range map[string]string{
		"plain.ts":   "it(\"one\", () => {});",
		"page.ts":    "// @vitest-environment jsdom\n",
		"old.ts":     "/**\n * @jest-environment happy-dom\n */",
		"options.ts": "// @vitest-environment jsdom\n// @vitest-environment-options {\"url\": \"http://x\"}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	got, err := environments(Config{Package: dir}, []string{"plain.ts", "page.ts", "old.ts"})
	_, refused := environments(Config{Package: dir}, []string{"options.ts"})

	// Assert
	if err != nil || len(got) != 2 || got["page.ts"] != "jsdom" || got["old.ts"] != "happy-dom" {
		t.Errorf("environments %q (%v)", got, err)
	}
	if refused == nil || !strings.Contains(refused.Error(), "options.ts gives its environment options of its own") {
		t.Errorf("options of its own: %v", refused)
	}
}

// THE ROSTER SAYS WHAT A CONFIG'S TESTS READ, and one that cannot is measured
// without taking up an earlier measurement.
func TestAMeasurementOfUnlistedInputsIsNeverTakenUp(t *testing.T) {
	// Arrange
	f, cfg := shop(t)
	cfg.Suites[0].Reuse = nil
	if _, _, err := measured(f, cfg); err != nil {
		t.Fatal(err)
	}
	ran := len(f.ran())

	// Act
	_, _, err := measured(f, cfg)

	// Assert
	if err != nil || len(f.ran()) == ran {
		t.Errorf("Measure (%v) ran nothing", err)
	}
}

func TestSuitesOf(t *testing.T) {
	// Arrange
	unit := roster.Suite{Name: "unit", Kind: roster.Vitest, Path: "webapp", IntegrationConfig: "vitest.integration.config.ts"}
	rules := roster.Suite{Name: "rules", Kind: roster.Vitest, Path: "webapp", VitestConfig: "vitest.rules.config.ts"}
	other := roster.Suite{Name: "other", Kind: roster.Vitest, Path: "shop"}
	for config, want := range map[string]string{"vitest.config.ts": "unit", "vitest.integration.config.ts": "unit", "vitest.rules.config.ts": "rules", "vitest.odd.config.ts": ""} {
		// Act
		got := suitesOf(Config{Root: "/r", Package: "/r/webapp", Suites: []roster.Suite{unit, rules, other}}, config)

		// Assert
		var names []string
		for _, s := range got {
			names = append(names, s.Name)
		}
		if strings.Join(names, " ") != want {
			t.Errorf("%s is run by %q, want %q", config, names, want)
		}
	}
}

func TestCandidates(t *testing.T) {
	// Arrange
	src := strings.Join([]string{
		`describe("a", () => {`,
		`  it.each([`,
		`    [1],`,
		`  ])("row %s", (n) => {`,
		`    x(n);`,
		`  });`,
		`  it("short", () => x());`,
		`  it("long", () => {`,
		`    x({`,
		`    });`,
		`  });`,
		`});`,
	}, "\n")
	v := ended(t, `{"tests": [{"name": "a > row 1", "line": 2}, {"name": "a > row 2", "line": 2}, {"name": "a > short", "line": 7}, {"name": "a > long", "line": 8}, {"name": "a > long", "line": 7}, {"name": "a > made", "line": 0}]}`)

	// Act
	got := candidates("x.test.ts", src, v.answer)

	// Assert
	var told []string
	for _, c := range got {
		told = append(told, fmt.Sprintf("%s %s %d %d", c.File, strings.TrimPrefix(c.Name, "x.test.ts > a > "), c.Line, c.Lines))
	}
	if want := []string{"x.test.ts row 1 2 2", "x.test.ts row 2 2 2", "x.test.ts short 7 1", "x.test.ts long 8 5", "x.test.ts made 0 1"}; !slices.Equal(told, want) {
		t.Errorf("candidates %q, want %q", told, want)
	}
}

func TestTag(t *testing.T) {
	for configs, want := range map[string]string{"vitest.config.ts": "", "vitest.integration.config.ts": "integration", "sub/vitest.a.b.config.mts": "a.b", "odd.ts": "", "vitest.config.ts vitest.integration.config.ts": "unit+integration"} {
		if got := tag(strings.Fields(configs)); got != want {
			t.Errorf("tag(%q) = %q, want %q", configs, got, want)
		}
	}
}

func TestSources(t *testing.T) {
	// Arrange
	_, cfg := shop(t)

	// Act
	got, err := sources(cfg)

	// Assert: neither a declaration, nor an excluded or an installed file.
	if err != nil || !slices.Equal(got, []string{"src/price.ts"}) {
		t.Errorf("sources %q (%v)", got, err)
	}
}

// THE LOAD IS READ OUTSIDE THE FENCE, which every worker is inside.
func TestOnlyWorkersAreFenced(t *testing.T) {
	// Arrange
	f, cfg := shop(t)
	only := func(path string) proc.Exec {
		return func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if c.Path != path {
				t.Errorf("%s ran where %s should", c.Path, path)
			}
			return f.Exec(ctx, c)
		}
	}

	// Act
	_, err := Measure(context.Background(), cfg, only("sysctl"), only("node"), unrefreshed, &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
}
