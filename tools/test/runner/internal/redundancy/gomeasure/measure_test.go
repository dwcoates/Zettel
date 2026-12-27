package gomeasure

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/roster"
)

// shop is a module small enough to measure whole: price is used by cart, and
// price's own test says nothing of Round, which only one of cart's tests
// catches.
var shop = map[string]string{
	"go.mod":  "module shop\n\ngo 1.24\n",
	"main.go": "package main\n\nimport \"shop/cart\"\n\nfunc main() { println(cart.Total(1, 2)) }\n",
	"price/price.go": `package price

import "errors"

// ErrNone is set as every process starts, whatever its test.
var ErrNone = errors.New("no price")

func Of(n int) int {
	if n > 10 {
		return n * 9
	}
	return n * 10
}

func Round(n int) int { return n / 5 * 5 }
`,
	"price/price_test.go": `package price

import "testing"

func TestOf(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n, want int
	}{
		{"dear", 11, 99},
		{"cheap", 10, 100},
		{"dearer", 20, 180},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Of(tc.n); got != tc.want {
				t.Fatal(got)
			}
		})
	}
}

func TestOfSmall(t *testing.T) {
	if Of(10) != 100 {
		t.Fatal("wrong")
	}
}

func TestSkips(t *testing.T) { t.Skip("not here") }
`,
	"cart/cart.go": `package cart

import "shop/price"

func Total(ns ...int) int {
	sum := 0
	for _, n := range ns {
		sum += price.Round(price.Of(n))
	}
	return sum
}
`,
	"cart/cart_test.go": `package cart

import "testing"

func TestTotal(t *testing.T) {
	if Total(1, 2) != 30 || Total() != 0 {
		t.Fatal("wrong")
	}
}

func TestTotalAgain(t *testing.T) {
	if Total(1) != 10 {
		t.Fatal("wrong")
	}
}

func TestTotalRounds(t *testing.T) {
	if Total(11) != 95 {
		t.Fatal("wrong")
	}
}
`,
}

func TestMeasure(t *testing.T) {
	// Arrange: the using package named first.
	module, out := writeModule(t, shop), t.TempDir()
	suites := []Suite{{Package: "./cart"}, {Package: "./price"}}

	// Act
	xs, said, err := measured(t, module, out, proc.OSExec, proc.OSExec, suites...)

	// Assert
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	if got := kept(xs["price"]); got != "TestOf TestSkips" {
		t.Errorf("price keeps %q", got)
	}
	if got := kept(xs["cart"]); got != "TestTotal TestTotalRounds" {
		t.Errorf("cart keeps %q, want what alone catches price.Round's faults kept too", got)
	}
	checks := map[string]int{}
	for _, h := range xs["price"].Checks {
		checks[h.Kind] = h.Caught
	}
	// Every fault price catches is of an operator, which the retired tool had.
	if n, there := checks["everything the retired tool could not break"]; checks["operators"] != 4 || !there || n != 0 {
		t.Errorf("price's choice was checked by %v", checks)
	}
	var skipped measure.TestResult
	for _, r := range xs["price"].Tests {
		if r.Name == "TestSkips" {
			skipped = r
		}
		// The two dear rows break alike: one of them speaks for both.
		if want := (measure.RowResult{Total: 3, Gone: []string{"TestOf/dearer"}, Lines: 1}); r.Name == "TestOf" && (r.Rows == nil || !reflect.DeepEqual(*r.Rows, want)) {
			t.Errorf("TestOf's rows: %+v, want %+v", r.Rows, want)
		}
	}
	if !strings.Contains(skipped.Pinned, "skips here") {
		t.Errorf("the skipped test is pinned for %q", skipped.Pinned)
	}
	for _, f := range xs["cart"].Faults {
		if f.Pkg == "shop/price" && f.Func == "Of" && f.Op == "* -> /" {
			t.Errorf("cart was asked about %s, which price's own kept test catches", f.Key())
		}
	}

	t.Run("a second measurement of the same inputs runs no test", func(t *testing.T) {
		// Arrange
		ran := func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{}, errors.New("a test ran")
		}

		// Act
		again, said, err := measured(t, module, out, proc.OSExec, ran, suites...)

		// Assert
		if err != nil || kept(again["cart"]) != kept(xs["cart"]) || !strings.Contains(said, "measured already") {
			t.Fatalf("again: %v\n%s", err, said)
		}
	})

	t.Run("a changed test file is measured again", func(t *testing.T) {
		// Arrange
		p := filepath.Join(module, "cart", "more_test.go")
		if err := os.WriteFile(p, []byte("package cart\n\nimport \"testing\"\n\nfunc TestNothing(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Act
		again, said, err := measured(t, module, out, proc.OSExec, proc.OSExec, suites...)

		// Assert
		if err != nil || kept(again["cart"]) != "TestNothing TestTotal TestTotalRounds" || len(again["cart"].Tests) != 4 || strings.Count(said, "measured already") != 1 {
			t.Fatalf("again: %v, keeping %q\n%s", err, kept(again["cart"]), said)
		}
	})
}

// WHAT A PACKAGE IS BUILT FROM IS MORE THAN ITS GO FILES: a file embedded in
// one it uses is an input, and so is each module's version.
func TestWhatIsBuiltInIsAnInput(t *testing.T) {
	// Arrange
	t.Setenv("GOWORK", "off")
	module := writeModule(t, map[string]string{
		"go.mod":       "module shop\n\ngo 1.24\n\nrequire help v0.0.0\n\nreplace help => ./help\n",
		"a/a.go":       "package a\n\nimport _ \"embed\"\n\n//go:embed rate.txt\nvar Rate string\n\nfunc One() int { return 1 }\n",
		"a/rate.txt":   "1",
		"a/a_test.go":  "package a\n\nimport _ \"help\"\n",
		"help/go.mod":  "module help\n\ngo 1.24\n",
		"help/help.go": "package help\n",
	})
	base := func() string {
		log, said := quietLog()
		m := newMeasurer(Config{Module: module, Mutate: []string{"./..."}, Scratch: t.TempDir(), Go: "go", MaxLoad: 1e9, QuietWait: time.Minute, Procs: 1, Jobs: 1}, proc.OSExec, proc.OSExec, log)
		if err := m.buildSchema(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, said)
		}
		return m.base
	}
	seen := map[string]string{base(): "the module as it was"}
	if again := base(); seen[again] == "" {
		t.Error("the same module has other inputs")
	}
	for name, src := range map[string]string{"a/rate.txt": "2", "help/help.go": "package help\n\nvar X int\n", "go.sum": "x.org/y v1.0.0 h1:=\n"} {
		// Act
		if err := os.WriteFile(filepath.Join(module, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}

		// Assert
		got := base()
		if was := seen[got]; was != "" {
			t.Errorf("a changed %s leaves the inputs of %s", name, was)
		}
		seen[got] = "a changed " + name
	}
}

func TestDeclaredIsWhatTheRosterSaysAPackageReads(t *testing.T) {
	// Arrange
	suites := []roster.Suite{
		{Kind: roster.GoModule, Path: "shop", Reuse: &roster.Reuse{Inputs: []string{"all/"}, Units: map[string][]string{"cart": {"prompts/"}, "cart[slow]": {"slow.txt"}}}},
		{Kind: roster.GoModule, Path: "other", Reuse: &roster.Reuse{Inputs: []string{"others/"}}},
		{Kind: roster.GoModule, Path: "scans", Reuse: &roster.Reuse{Never: map[string]string{"walk": "it reads the checkout"}}},
		{Kind: roster.GoModule, Path: "bare"},
		{Kind: roster.Script, Path: "shop", Reuse: &roster.Reuse{Inputs: []string{"scripts/"}}},
	}
	cfg := Config{Root: "/r", Module: "/r/shop"}

	// Act
	plain, listed := declared(suites, cfg, Suite{Package: "./cart"})
	tagged, _ := declared(suites, cfg, Suite{Package: "./cart", Tags: "slow"})
	_, walk := declared(suites, Config{Root: "/r", Module: "/r/scans"}, Suite{Package: "./walk"})
	_, other := declared(suites, Config{Root: "/r", Module: "/r/scans"}, Suite{Package: "./other"})
	_, bare := declared(suites, Config{Root: "/r", Module: "/r/bare"}, Suite{Package: "./cart"})

	// Assert
	if !slices.Equal(plain, []string{"/r/all/", "/r/prompts/"}) || !slices.Equal(tagged, []string{"/r/all/", "/r/slow.txt"}) {
		t.Fatalf("declared %q, and tagged %q", plain, tagged)
	}
	if !listed || walk || !other || bare {
		t.Fatalf("what they read is listed: %t; of a package never reused %t, beside it %t, of a suite saying nothing %t", listed, walk, other, bare)
	}
}

// A DATA FILE THE ROSTER DECLARES IS AN INPUT, here the vocabulary the daemon's
// paint package reads.
func TestWhatThePackageIsDeclaredToReadIsAnInput(t *testing.T) {
	// Arrange
	root := writeModule(t, map[string]string{"src/daemon/internal/paint/a.go": "package paint\n", "src/proto/vocab/v.json": "1", "other.json": "1"})
	m, _ := traceable(t, 0)
	m.cfg.Root, m.cfg.Module = root, filepath.Join(root, "src", "daemon")
	p := &pack{Pack: &measure.Pack{}, suite: Suite{Package: "./internal/paint"}, dir: filepath.Join(root, "src", "daemon", "internal", "paint")}
	after := func(name, src string) string {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := m.inputs(p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Act
	first, unrelated, vocabulary := after("other.json", "1"), after("other.json", "2"), after("src/proto/vocab/v.json", "2")

	// Assert
	if first != unrelated || first == vocabulary {
		t.Fatalf("inputs %s, with an unrelated file changed %s, with the vocabulary changed %s", first, unrelated, vocabulary)
	}
}

func TestHashInputReadsWhatThePathNames(t *testing.T) {
	// Arrange
	dir := writeModule(t, map[string]string{"d/a": "1", "d/e/b": "1"})
	if err := os.Symlink("../gone", filepath.Join(dir, "d", "e", "to")); err != nil {
		t.Fatal(err)
	}
	hash := func(path string) string {
		var out bytes.Buffer
		if err := hashInput(&out, filepath.Join(dir, "d")+path); err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(out.String(), dir+"/", "")
	}
	for path, want := range map[string]string{"/": "d/a 1\n1d/e/b 1\n1d/e/to -> ../gone\n", "": "d a\nd e\n", "/a": "d/a 1\n1"} {
		// Act
		got := hash(path)

		// Assert
		if got != want {
			t.Errorf("d%s hashes %q, want %q", path, got, want)
		}
	}
	if err := hashInput(&bytes.Buffer{}, filepath.Join(dir, "gone")); err == nil {
		t.Error("an input that is not there went unsaid")
	}
}

// THE DATA OF THE PACKAGES A TEST IS BUILT FROM IS AN INPUT, of a package its
// tests alone use too, and not that of the others.
func TestTheDataOfThePackagesItUsesIsAnInput(t *testing.T) {
	// Arrange
	t.Setenv("GOWORK", "off")
	module := writeModule(t, map[string]string{
		"go.mod": "module shop\n\ngo 1.24\n", "a/a.go": "package a\n", "a/a_test.go": "package a\n\nimport _ \"shop/b\"\n",
		"b/b.go": "package b\n", "b/rules.txt": "1", "b/testdata/x/y": "1", "b/more/z": "1", "c/c.go": "package c\n", "c/rules.txt": "1",
	})
	inputs := func() string {
		log, said := quietLog()
		m := newMeasurer(Config{Module: module, Mutate: []string{"./..."}, Scratch: t.TempDir(), Go: "go", MaxLoad: 1e9, QuietWait: time.Minute, Procs: 1, Jobs: 1}, proc.OSExec, proc.OSExec, log)
		if err := m.buildSchema(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, said)
		}
		got, err := m.inputs(&pack{Pack: &measure.Pack{Name: "shop/a"}, suite: Suite{Package: "./a"}, dir: filepath.Join(module, "a")})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	was := inputs()
	for _, step := range []struct {
		file    string
		matters bool
	}{{"b/rules.txt", true}, {"b/testdata/x/y", true}, {"b/more/z", false}, {"c/rules.txt", false}} {
		// Act
		if err := os.WriteFile(filepath.Join(module, step.file), []byte("2"), 0o644); err != nil {
			t.Fatal(err)
		}
		now := inputs()

		// Assert
		if (now != was) != step.matters {
			t.Errorf("a changed %s changes the inputs: %t, want %t", step.file, now != was, step.matters)
		}
		was = now
	}
}

func TestMeasureKeepsATestThatFailsWithNoFault(t *testing.T) {
	// Arrange
	module := writeModule(t, map[string]string{
		"go.mod":      "module shop\n\ngo 1.24\n",
		"a/a.go":      "package a\n\nfunc One() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"always\") }\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestAlone(t *testing.T) {}\n",
	})

	// Act
	xs, said, err := measured(t, module, t.TempDir(), proc.OSExec, proc.OSExec, Suite{Package: "./a"}, Suite{Package: "./b"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := kept(xs["a"]); got != "TestBroken TestOne" || !strings.Contains(xs["a"].Tests[0].Pinned, "does not pass") || !strings.Contains(said, "TestBroken is kept unmeasured") {
		t.Fatalf("keeps %q\n%s", got, said)
	}
	if got := xs["b"].Tests[0]; !got.Keep || !strings.Contains(got.Pinned, "none of the rewritten code") {
		t.Fatalf("a test of a package with no code of its own: %+v", got)
	}
}

// traceable is a measurer about to run a package's one test, TestA.
func traceable(t *testing.T, faults int) (*measurer, *pack) {
	t.Helper()
	log, _ := quietLog()
	m := newMeasurer(Config{Jobs: 1, Procs: 1, Runs: 1, Scratch: t.TempDir()}, nil, nil, log)
	m.Faults = make([]gofault.Fault, faults)
	return m, &pack{Pack: &measure.Pack{Name: "p"}}
}

func TestTrace(t *testing.T) {
	cases := []struct {
		name, test, says string
		exit             int
		// writes is the trace the process leaves, nil for none.
		writes     []byte
		unmeasured string
		fails      string
	}{
		{"a test that passes", "TestA", "--- PASS: TestA (0.00s)", 0, []byte{0, 1, 0, 0, 1, 0}, "", ""},
		{"no test at all", "", "PASS", 0, []byte{0, 1, 0, 0, 1, 0}, "", ""},
		{"a test that skips", "TestA", "--- SKIP: TestA (0.00s)", 0, make([]byte, 6), "it skips here", ""},
		{"a test that fails", "TestA", "--- FAIL: TestA (0.00s)", 1, make([]byte, 6), "it does not pass", ""},
		{"a process that fails once its test passed", "TestA", "--- PASS: TestA (0.00s)", 2, make([]byte, 6), "it does not pass", ""},
		{"a binary holding no fault", "TestA", "--- PASS: TestA (0.00s)", 0, nil, "none of the rewritten code", ""},
		{"a process that fails with no test in it", "", "FAIL", 1, make([]byte, 6), "", "the test binary with no test to run failed (exit 1"},
		{"a trace of other faults", "TestA", "--- PASS: TestA (0.00s)", 0, make([]byte, 5), "", "holds 5 bytes, not 6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m, p := traceable(t, 2)
			m.tests.Exec = func(_ context.Context, c proc.Cmd) (proc.Result, error) {
				if (tc.test == "") != slices.Contains(c.Args, noTest) {
					t.Errorf("ran %q", c.Args)
				}
				for _, kv := range c.Env {
					if dir, ok := strings.CutPrefix(kv, gofault.EnvTrace+"="); ok && tc.writes != nil {
						if err := os.WriteFile(filepath.Join(dir, "1.trace"), tc.writes, 0o644); err != nil {
							t.Error(err)
						}
					}
				}
				// The test's cost is when its lines came, not the time Go prints.
				var lines []proc.Line
				if tc.test != "" {
					lines = append(lines, proc.Line{At: 50 * time.Millisecond, Text: "=== RUN   " + tc.test})
				}
				return proc.Result{Exit: tc.exit, Lines: append(lines, proc.Line{At: 300 * time.Millisecond, Text: tc.says})}, nil
			}

			// Act
			got, err := adapter{m, p}.Trace(context.Background(), tc.test)

			// Assert
			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) {
					t.Fatalf("trace: %v, want %q", err, tc.fails)
				}
				return
			}
			if err != nil || !strings.Contains(got.Unmeasured, tc.unmeasured) || (got.Unmeasured == "") != (tc.unmeasured == "") {
				t.Fatalf("trace (%v): %+v", err, got)
			}
			if tc.unmeasured == "" && (!got.Reached.Has(0) || got.Reached.Has(1) || !got.Changed.Has(0) || got.Changed.Has(1)) {
				t.Errorf("it reached %v and changed %v", got.Reached, got.Changed)
			}
			if tc.test == "TestA" && tc.name == "a test that passes" && got.Cost != 250*time.Millisecond {
				t.Errorf("it cost %s", got.Cost)
			}
			if left, err := os.ReadDir(TraceDir(m.cfg.Scratch)); err != nil || len(left) != 0 {
				t.Errorf("it left %v (%v)", left, err)
			}
		})
	}
}

// THE ADAPTER ANSWERS FOR THE PROCESS IT NAMES: the same tests and faults, and
// a bound of its own.
func TestRunner(t *testing.T) {
	// Arrange
	m, p := traceable(t, 0)
	var ran proc.Cmd
	m.tests.Exec = func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		ran = c
		return proc.Result{Exit: 1, Lines: []proc.Line{{Text: "--- FAIL: TestA (0.00s)"}, {Text: "    --- FAIL: TestA/one (0.00s)"}}}, nil
	}
	r := adapter{m, p}

	// Act
	e, err := r.Run(context.Background(), []int{3, 5}, []string{"TestA", "TestB"}, time.Second)

	// Assert
	if err != nil || !slices.Equal(e.Failed["TestA"], []string{"TestA/one"}) || !slices.Equal(e.Left, []string{"TestB"}) || r.Test("TestA/one") != "TestA" {
		t.Errorf("ended %+v (%v)", e, err)
	}
	if !slices.Contains(ran.Env, gofault.EnvMutant+"=3,5") || !slices.Contains(ran.Args, "^(TestA|TestB)$") || !slices.Contains(ran.Args, "1s") {
		t.Errorf("ran %q under %q", ran.Args, ran.Env)
	}
	same := r.Process([]int{3, 5}, []string{"TestA", "TestB"}, time.Second)
	for _, other := range []string{
		r.Process([]int{3}, []string{"TestA", "TestB"}, time.Second),
		r.Process([]int{3, 5}, []string{"TestA"}, time.Second),
		r.Process([]int{3, 5}, []string{"TestA", "TestB"}, time.Minute),
	} {
		if other == same {
			t.Errorf("two processes go by %s", same)
		}
	}
}

func TestARunThatCannotStartIsNoEnding(t *testing.T) {
	// Arrange
	m, p := traceable(t, 0)
	m.tests.Exec = func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{}, errors.New("no such program")
	}

	// Act
	_, err := adapter{m, p}.Run(context.Background(), []int{1}, []string{"TestA"}, time.Second)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no such program") {
		t.Fatalf("run: %v", err)
	}
}

func TestMeasureRefuses(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"no traces", Config{Suites: []Suite{{}}, Jobs: 1}, "runs must be at least 1"},
		{"no package", Config{Runs: 1, Jobs: 1}, "no package"},
		{"no worker", Config{Runs: 1, Suites: []Suite{{}}}, "jobs must be at least 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			log, _ := quietLog()
			_, err := Measure(context.Background(), tc.cfg, proc.OSExec, proc.OSExec, log)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Measure: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMeasureNamesWhatFailed(t *testing.T) {
	// Arrange
	module := writeModule(t, shop)
	boom := func(context.Context, proc.Cmd) (proc.Result, error) { return proc.Result{}, errors.New("no process") }

	t.Run("the go command", func(t *testing.T) {
		_, _, err := measured(t, module, t.TempDir(), boom, boom, Suite{Package: "./cart"})
		if err == nil || !strings.Contains(err.Error(), "go env GOROOT") && !strings.Contains(err.Error(), "no process") {
			t.Fatalf("Measure: %v", err)
		}
	})
	t.Run("a module whose go.mod names no module", func(t *testing.T) {
		unnamed := writeModule(t, map[string]string{"go.mod": "go 1.24\n", "a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"})
		said := func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{Lines: []proc.Line{{Text: "/goroot"}, {Text: "go1.24"}}}, nil
		}
		_, _, err := measured(t, unnamed, t.TempDir(), said, boom, Suite{Package: "./a"})
		if err == nil || !strings.Contains(err.Error(), "has no module directive") {
			t.Fatalf("Measure: %v", err)
		}
	})
	t.Run("a package with no test", func(t *testing.T) {
		_, _, err := measured(t, module, t.TempDir(), proc.OSExec, proc.OSExec, Suite{Package: "."})
		if err == nil || !strings.Contains(err.Error(), "gomeasure: .:") {
			t.Fatalf("Measure: %v", err)
		}
	})
	t.Run("what runs before a package", func(t *testing.T) {
		_, _, err := measureWith(t, module, t.TempDir(), proc.OSExec, boom, func(c *Config) {
			c.Before = func(context.Context) error { return errors.New("no ports") }
		}, Suite{Package: "./cart"})
		if err == nil || !strings.Contains(err.Error(), "gomeasure: ./cart: no ports") {
			t.Fatalf("Measure: %v", err)
		}
	})
	t.Run("a pin no package holds", func(t *testing.T) {
		_, _, err := measureWith(t, module, t.TempDir(), boom, boom, func(c *Config) { c.Pins = []string{"TestOf", "TestGone"} }, Suite{Package: "./price"})
		if err == nil || !strings.HasSuffix(err.Error(), "no measured package holds a pinned test: TestGone") {
			t.Fatalf("Measure: %v", err)
		}
	})
	t.Run("a file the package does not hold", func(t *testing.T) {
		_, _, err := measured(t, module, t.TempDir(), boom, boom, Suite{Package: "./price", Tests: []string{"gone_test.go"}})
		if err == nil || !strings.Contains(err.Error(), "gone_test.go, named with -tests") {
			t.Fatalf("Measure: %v", err)
		}
	})
}

// A BINARY HOLDING NONE OF THE REWRITTEN CODE IS LEFT ALONE, not failed.
func TestMeasureKeepsATestThatWritesNoTrace(t *testing.T) {
	// Arrange
	module := writeModule(t, shop)
	{
		silent := func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{Lines: []proc.Line{{Text: "--- PASS: TestTotal (0.00s)"}, {Text: "--- PASS: TestTotalAgain (0.00s)"}, {Text: "--- PASS: TestTotalRounds (0.00s)"}}}, nil
		}

		// Act
		xs, _, err := measured(t, module, t.TempDir(), proc.OSExec, silent, Suite{Package: "./cart"})

		// Assert
		if err != nil || kept(xs["cart"]) != "TestTotal TestTotalAgain TestTotalRounds" || !strings.Contains(xs["cart"].Tests[0].Pinned, "none of the rewritten code") {
			t.Fatalf("Measure: %+v, %v", xs["cart"], err)
		}
	}
}
