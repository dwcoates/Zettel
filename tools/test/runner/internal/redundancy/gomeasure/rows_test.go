package gomeasure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/goprune"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
)

func TestPattern(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		want  string // "" for a panic
	}{
		{"tests", []string{"TestA", "TestB"}, "^(TestA|TestB)$"},
		{"rows of one test", []string{"TestA/a.b", "TestA/c"}, `^(TestA)$/^(a\.b|c)$`},
		{"rows of two tests", []string{"TestA/a", "TestB/b"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			defer func() {
				if r := recover(); (r != nil) != (tc.want == "") {
					t.Errorf("panicked with %v", r)
				}
			}()

			// Act
			got := pattern(tc.names)

			// Assert
			if got != tc.want {
				t.Errorf("pattern %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTheRowsOfATest(t *testing.T) {
	cases := []struct {
		name string
		ran  []string
		want []string
	}{
		{"none", []string{"TestA"}, nil},
		{"its direct subtests, and no other test's", []string{"TestA", "TestA/b", "TestA/a", "TestA/a/deep", "TestAB/c"}, []string{"TestA/a", "TestA/b"}},
		{"one whose name holds a slash", []string{"TestA", "TestA/a", "TestA/b/c"}, []string{"TestA/a", "TestA/b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			rd := reading{outcomes: map[string]outcome{}}
			for _, n := range tc.ran {
				rd.outcomes[n] = passed
			}

			// Act
			got := rd.rows("TestA")

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Errorf("rows %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTraceRows(t *testing.T) {
	cases := []struct {
		name       string
		rows       []string
		says       []string
		exit       int
		ran        string
		unmeasured string
	}{
		{"the whole test", nil, []string{"--- PASS: TestA (0.00s)", "    --- PASS: TestA/a (0.00s)", "    --- PASS: TestA/b (0.00s)"}, 0, "^(TestA)$", ""},
		{"one row", []string{"TestA/a"}, []string{"--- PASS: TestA (0.00s)", "    --- PASS: TestA/a (0.00s)"}, 0, "^(TestA)$/^(a)$", ""},
		{"a row that skips", []string{"TestA/a"}, []string{"--- PASS: TestA (0.00s)", "    --- SKIP: TestA/a (0.00s)"}, 0, "^(TestA)$/^(a)$", "a row of it skips or does not run"},
		{"a row that is not there alone", []string{"TestA/a"}, []string{"--- PASS: TestA (0.00s)"}, 0, "^(TestA)$/^(a)$", "a row of it skips or does not run"},
		{"a row that fails", []string{"TestA/a"}, []string{"--- FAIL: TestA (0.00s)", "    --- FAIL: TestA/a (0.00s)"}, 1, "^(TestA)$/^(a)$", "it does not pass"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m, p := traceable(t, 1)
			m.tests.Exec = func(_ context.Context, c proc.Cmd) (proc.Result, error) {
				if !slices.Contains(c.Args, tc.ran) {
					t.Errorf("ran %q, want %q", c.Args, tc.ran)
				}
				for _, kv := range c.Env {
					if dir, ok := strings.CutPrefix(kv, gofault.EnvTrace+"="); ok {
						if err := os.WriteFile(filepath.Join(dir, "1.trace"), []byte{0, 1, 0, 0}, 0o644); err != nil {
							t.Error(err)
						}
					}
				}
				res := proc.Result{Exit: tc.exit}
				for _, l := range tc.says {
					res.Lines = append(res.Lines, proc.Line{Text: l})
				}
				return res, nil
			}

			// Act
			got, rows, err := adapter{m, p}.TraceRows(context.Background(), "TestA", tc.rows)

			// Assert
			if err != nil || !strings.Contains(got.Unmeasured, tc.unmeasured) || (got.Unmeasured == "") != (tc.unmeasured == "") {
				t.Fatalf("trace (%v): %+v", err, got)
			}
			if want := strings.Count(strings.Join(tc.says, "\n"), "TestA/"); len(rows) != want {
				t.Errorf("rows %q, want %d", rows, want)
			}
			if tc.unmeasured == "" && !got.Reached.Has(0) {
				t.Errorf("it reached nothing")
			}
		})
	}
}

func TestARowTraceThatCannotStartIsAnError(t *testing.T) {
	// Arrange
	m, p := traceable(t, 1)
	m.tests.Exec = func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{}, errors.New("no such program")
	}

	// Act
	_, _, err := adapter{m, p}.TraceRows(context.Background(), "TestA", []string{"TestA/a"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no such program") {
		t.Fatalf("trace: %v", err)
	}
}

// ROWS RUN UNDER A FAULT ANSWER FOR THEMSELVES, each by its own subtests.
func TestARunOfRowsNamesTheRowsThatFailed(t *testing.T) {
	// Arrange
	m, p := traceable(t, 0)
	m.tests.Exec = func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{Exit: 1, Lines: []proc.Line{{Text: "--- FAIL: TestA (0.00s)"}, {Text: "    --- FAIL: TestA/a (0.00s)"},
			{Text: "        --- FAIL: TestA/a/deep (0.00s)"}, {Text: "    --- PASS: TestA/ab (0.00s)"}}}, nil
	}

	// Act
	e, err := adapter{m, p}.Run(context.Background(), []int{1}, []string{"TestA/a", "TestA/ab"}, time.Second)

	// Assert
	if err != nil || len(e.Failed) != 1 || !slices.Equal(e.Failed["TestA/a"], []string{"TestA/a/deep"}) || len(e.Left) != 0 {
		t.Errorf("ended %+v (%v)", e, err)
	}
}

// tabled is traceable, its package holding two tests of two rows each and what
// they use, and exec being the go command.
func tabled(t *testing.T, exec proc.Exec) adapter {
	t.Helper()
	m, p := traceable(t, 0)
	m.counter.Exec = exec
	p.dir, p.bin, p.Tags, p.suite.Package = t.TempDir(), filepath.Join(m.cfg.Scratch, "p.test"), "slow", "./p"
	m.overlay = filepath.Join(m.cfg.Scratch, "overlay.json")
	for path, src := range map[string]string{
		m.overlay:                         `{"Replace":{"/src/a.go":"/scratch/a.go"}}`,
		filepath.Join(p.dir, "a_test.go"): "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tcheck(t, \"a\")\n\tcheck(t, \"b\")\n}\n\nfunc TestB(t *testing.T) {\n\tcheck(t, \"a\")\n\tonly(t, \"b\")\n}\n",
		filepath.Join(p.dir, "b_test.go"): "package p\n\nfunc check() {}\n",
		filepath.Join(p.dir, "c_test.go"): "package p\n\nfunc only() {}\n",
	} {
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return adapter{m, p}
}

// THE BINARY WITHOUT ROWS is built from what the pruner leaves, and a test the
// compiler refuses so keeps its rows.
func TestWithout(t *testing.T) {
	cases := []struct {
		name string
		// says is the compiler's answer to each build but the last.
		says  []string
		whole map[string]string
		built []string // the rows the last build still holds, none for no build
	}{
		{"all of them", nil, map[string]string{}, []string{"TestA a", "TestB a"}},
		{"but one test's", []string{"# p\n../x/a_test.go:9:2: declared and not used: x\n../x/a_test.go:10:2: another"},
			map[string]string{"TestB": "it does not build without the rows it does not need: declared and not used: x"}, []string{"TestA a", "TestB a", "TestB b"}},
		{"none, by turns", []string{"a_test.go:6:2: one", "a_test.go:11:2: two"},
			map[string]string{"TestA": "it does not build without the rows it does not need: one", "TestB": "it does not build without the rows it does not need: two"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var built []string
			var args [][]string
			a := tabled(t, func(_ context.Context, c proc.Cmd) (proc.Result, error) {
				args = append(args, c.Args)
				replaced := readOverlay(t, c.Args[slices.Index(c.Args, "-overlay")+1])
				if replaced["/src/a.go"] != "/scratch/a.go" {
					t.Errorf("the rewritten module is not in %v", replaced)
				}
				if n := len(args); n <= len(tc.says) {
					return proc.Result{Exit: 1, Lines: output(tc.says[n-1])}, nil
				}
				for p, to := range replaced {
					switch filepath.Base(p) {
					case "a_test.go":
						built = rowsLeft(t, to)
					case "c_test.go":
						if to != "" {
							t.Errorf("the file only a row used is %q", to)
						}
					}
				}
				return proc.Result{}, nil
			})
			gone := map[string][]string{"TestA": {"TestA/b"}, "TestB": {"TestB/b"}}

			// Act
			got, whole, err := a.Without(context.Background(), gone)

			// Assert
			if err != nil || !maps.Equal(whole, tc.whole) || !slices.Equal(built, tc.built) {
				t.Fatalf("whole %q, built with %q (%v); want %q and %q", whole, built, err, tc.whole, tc.built)
			}
			if len(gone) != 2 {
				t.Errorf("it changed what it was given to %v", gone)
			}
			for _, args := range args {
				if !slices.Contains(args, a.p.bin+rowsSuffix) || !slices.Contains(args, "slow") || args[len(args)-1] != "./p" {
					t.Errorf("built by %q", args)
				}
			}
			names := []string{a.Process([]int{1}, []string{"TestA"}, time.Second), got.Process([]int{1}, []string{"TestA"}, time.Second)}
			if same := names[0] == names[1]; same != (tc.built == nil) || a.p.bin == got.(adapter).p.bin != same {
				t.Errorf("a process goes by %q whole and narrowed", names)
			}
		})
	}
}

func readOverlay(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var o struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o.Replace
}

// rowsLeft are the rows of tabled's tests that the source at path holds.
func rowsLeft(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	for _, test := range []string{"TestA", "TestB"} {
		lines, err := goprune.Rows(path, test, []string{test + "/a", test + "/b"})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range slices.Sorted(maps.Keys(lines)) {
			out = append(out, strings.Replace(r, "/", " ", 1))
		}
	}
	return out
}

func TestWithoutRefuses(t *testing.T) {
	answer := func(res proc.Result, err error) proc.Exec {
		return func(context.Context, proc.Cmd) (proc.Result, error) { return res, err }
	}
	cases := []struct {
		name string
		exec proc.Exec
		edit func(adapter) error
		want string
	}{
		{"a go command that cannot start", answer(proc.Result{}, errors.New("no such program")), nil, "no such program"},
		{"a build that never ends", answer(proc.Result{TimedOut: true, Lines: output("a_test.go:6:2: x")}, nil), nil, "timed out true"},
		{"an error in no narrowed test's file", answer(proc.Result{Exit: 1, Lines: output("b_test.go:3:2: undefined: x")}, nil), nil, "undefined: x"},
		{"a line that is no number", answer(proc.Result{Exit: 1, Lines: output("a_test.go:99999999999999999999:2: x")}, nil), nil, "99999999999999999999"},
		{"no overlay", nil, func(a adapter) error { return os.Remove(a.m.overlay) }, "overlay.json"},
		{"an overlay that is none", nil, func(a adapter) error { return os.WriteFile(a.m.overlay, []byte("{"), 0o644) }, "read "},
		{"a test file already replaced", nil, func(a adapter) error {
			return os.WriteFile(a.m.overlay, fmt.Appendf(nil, `{"Replace":{%q:"/x"}}`, filepath.Join(a.p.dir, "a_test.go")), 0o644)
		}, "a_test.go already"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			a := tabled(t, tc.exec)
			if tc.edit != nil {
				if err := tc.edit(a); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			_, _, err := a.Without(context.Background(), map[string][]string{"TestA": {"TestA/b"}})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("without: %v, want %q", err, tc.want)
			}
		})
	}
}

// WHAT THE PRUNER CANNOT DO FOR ONE TEST costs that one its saving, and no
// other test, nor the measurement.
func TestWithoutKeepsATestThePrunerCannotNarrow(t *testing.T) {
	// Arrange
	builds := 0
	a := tabled(t, func(context.Context, proc.Cmd) (proc.Result, error) {
		builds++
		return proc.Result{}, nil
	})

	// Act
	got, whole, err := a.Without(context.Background(), map[string][]string{"TestA": {"TestA/c"}, "TestB": {"TestB/b"}})

	// Assert
	if err != nil || builds != 1 || got.(adapter).p.without == "" {
		t.Fatalf("%d builds (%v)", builds, err)
	}
	if len(whole) != 1 || !strings.HasPrefix(whole["TestA"], "its rows cannot be taken out: ") || !strings.HasSuffix(whole["TestA"], "no one place holds its row TestA/c") {
		t.Errorf("whole %q", whole)
	}
}

// A BINARY GOES BY WHAT IS IN ITS SOURCES, so one another pruner leaves is
// another.
func TestContents(t *testing.T) {
	// Act
	one := contents(map[string][]byte{"/a": []byte("x"), "/b": nil})

	// Assert
	for name, files := range map[string]map[string][]byte{
		"another text": {"/a": []byte("y"), "/b": nil},
		"another file": {"/a": []byte("x"), "/c": nil},
		"a file less":  {"/a": []byte("x")},
	} {
		if contents(files) == one {
			t.Errorf("%s goes by the same name", name)
		}
	}
	if again := contents(map[string][]byte{"/b": nil, "/a": []byte("x")}); again != one {
		t.Errorf("the same goes by %s and %s", one, again)
	}
}

// AN ERROR OUTSIDE EVERY NARROWED TEST may be any one's of its file.
func TestBlameOfALineInNoTest(t *testing.T) {
	// Arrange
	files := map[string][]byte{"/p/a_test.go": []byte("package p\n\nimport \"os\"\n\nfunc TestA() {}\n\nfunc TestB() {}\n\nfunc TestC() {}\n"), "/p/b_test.go": []byte("package p\n\nfunc TestD() {}\n")}
	gone := map[string][]string{"TestA": {"TestA/x"}, "TestB": {"TestB/x"}, "TestD": {"TestD/x"}}

	// Act
	got, err := blame("a_test.go:3:8: \"os\" imported and not used\n", files, gone)

	// Assert
	const why = `it does not build without the rows it does not need: "os" imported and not used`
	if want := map[string]string{"TestA": why, "TestB": why}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("blamed %q (%v), want %q", got, err, want)
	}
}

func TestRowsAreThoseOfTheTestsFile(t *testing.T) {
	// Arrange
	a := tabled(t, nil)

	// Act
	lines, err := a.Rows(&measure.Candidate{Name: "TestA", File: "a_test.go"}, []string{"TestA/a", "TestA/made"})

	// Assert
	if want := map[string]int{"TestA/a": 1}; err != nil || !maps.Equal(lines, want) {
		t.Fatalf("lines %v (%v), want %v", lines, err, want)
	}
}
