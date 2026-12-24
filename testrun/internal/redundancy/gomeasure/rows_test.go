package gomeasure

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/gofault"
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
		{"two of one name", []string{"TestA", "TestA/a", "TestA/a#01"}, nil},
		{"one of no name", []string{"TestA", "TestA/a", "TestA/#00"}, nil},
		{"one whose name holds a slash", []string{"TestA", "TestA/a", "TestA/b/c"}, nil},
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

func TestRowLines(t *testing.T) {
	const head = "package p\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) { _ = []string{\n\t\"a\",\n} }\n\nfunc TestA(t *testing.T) {\n"
	cases := []struct {
		name, body string
		want       map[string]int
	}{
		{"fields in order", "_ = []row{\n{\"a\", 1},\n{\"b c\",\n2},\n}", map[string]int{"TestA/a": 1, "TestA/b_c": 2}},
		{"fields by name", "_ = []row{\n{\nname: \"a\",\nn: 1,\n},\n}", map[string]int{"TestA/a": 4}},
		{"braces that touch share no line", "_ = []row{{\nname: \"a\",\n}, {\nname: \"b c\",\n}}", map[string]int{"TestA/a": 2, "TestA/b_c": 3}},
		{"the keys of a map", "_ = map[string]int{\n\"a\": 1,\n\"b c\": f(\n1),\n}", map[string]int{"TestA/a": 1, "TestA/b_c": 2}},
		{"plain strings", "_ = []string{\"a\", \"b c\"}", map[string]int{"TestA/a": 1, "TestA/b_c": 1}},
		{"a row's own table is part of it", "_ = []row{\n{name: \"a\", of: []string{\n\"a\", \"b c\",\n}},\n{name: \"b c\"},\n}", map[string]int{"TestA/a": 3, "TestA/b_c": 1}},
		{"a name made on the way has no lines", "_ = []row{{n: 1}}", map[string]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "a_test.go")
			if err := os.WriteFile(path, []byte(head+tc.body+"\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := rowLines(path, &measure.Candidate{Name: "TestA"}, []string{"TestA/a", "TestA/b_c"})

			// Assert
			if err != nil || !maps.Equal(got, tc.want) {
				t.Errorf("lines %v (%v), want %v", got, err, tc.want)
			}
		})
	}
}

func TestRowLinesOfAFileThatCannotBeReadIsAnError(t *testing.T) {
	// Arrange
	m, p := traceable(t, 0)
	p.dir = t.TempDir()

	// Act
	_, err := adapter{m, p}.RowLines(&measure.Candidate{Name: "TestA", File: "gone_test.go"}, nil)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "gone_test.go") {
		t.Fatalf("lines: %v", err)
	}
}
