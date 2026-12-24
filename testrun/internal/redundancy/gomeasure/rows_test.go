package gomeasure

import (
	"context"
	"errors"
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

func TestRowsIn(t *testing.T) {
	const head = "package p\n\nimport (\n\"errors\"\n\"fmt\"\n\"testing\"\n\"time\"\nmine \"strings\"\n)\n\nfunc TestOther(t *testing.T) { t.Run(\"a\", nil) }\n\nfunc TestA(t *testing.T) {\n"
	const loop = "\nfor _, tc := range cases {\ntc := tc\nt.Run(tc.name, func(t *testing.T) { check(tc) })\n}"
	table := func(rows string) string { return "cases := []row{\n" + rows + "\n}" + loop }
	const names, both = "its rows' names", "something besides its loop"
	cases := []struct {
		name, body string
		lines      map[string]int // of a and of b_c
		stays      []string
		whole      string
	}{
		{name: "fields in order", body: table("{\"a\", 1},\n{\"b c\",\n2},"), lines: map[string]int{"a": 1, "b_c": 2}},
		{name: "fields by name", body: table("{\nname: \"a\",\nn: 1,\n},\n{name: \"b c\"},"), lines: map[string]int{"a": 4, "b_c": 1}},
		{name: "braces that touch share no line", body: "cases := []row{{\nname: \"a\",\n}, {\nname: \"b c\",\n}}" + loop, lines: map[string]int{"a": 2, "b_c": 3}},
		{name: "the keys of a map", body: "for name, n := range map[string]int{\n\"a\": 1,\n\"b c\": 2,\n} {\nt.Run(name, func(t *testing.T) { check(n) })\n}", lines: map[string]int{"a": 1, "b_c": 1}},
		{name: "plain strings", body: "for _, s := range []string{\"a\", \"b c\"} {\nt.Run(s, func(t *testing.T) { check(s) })\n}", lines: map[string]int{"a": 1, "b_c": 1}},
		{name: "a declared table", body: "var cases = []row{{name: \"a\"}, {name: \"b c\"}}" + loop, lines: map[string]int{"a": 1, "b_c": 1}},
		{name: "a row's own table is part of it", body: table("{name: \"a\", of: []string{\n\"a\", \"b c\",\n}},\n{name: \"b c\"},"), lines: map[string]int{"a": 3, "b_c": 1}},
		{name: "subtests written out", body: "check(0)\nt.Run(\"a\", func(t *testing.T) {\ncheck(1)\n})\nt.Run(\"b c\", func(t *testing.T) { check(2) })", lines: map[string]int{"a": 3, "b_c": 1}},
		{name: "a table and one written out", body: "for _, s := range []string{\"a\"} {\nt.Run(s, func(t *testing.T) { check(s) })\n}\nt.Run(\"b c\", check)", lines: map[string]int{"a": 1, "b_c": 1}},

		{name: "a row made by a call stays", body: table("{\"a\", of(1)},\n{\"b c\", 2},"), lines: map[string]int{"a": 1, "b_c": 1}, stays: []string{"a"}},
		{name: "one a renamed import makes does too", body: table("{\"a\", mine.Repeat(\"x\", 2)},\n{\"b c\", 2},"), lines: map[string]int{"a": 1, "b_c": 1}, stays: []string{"a"}},
		{name: "and one whose value formats itself", body: table("{\"a\", fmt.Sprint(v)},\n{\"b c\", fmt.Sprint(2)},"), lines: map[string]int{"a": 1, "b_c": 1}, stays: []string{"a"}},
		{name: "and one that asks an error", body: table("{\"a\", errors.Is(e, f)},\n{\"b c\", errors.New(\"x\")},"), lines: map[string]int{"a": 1, "b_c": 1}, stays: []string{"a"}},
		{name: "and one that calls a function it holds", body: table("{\"a\", func() int { return of(1) }()},\n{\"b c\", 2},"), lines: map[string]int{"a": 1, "b_c": 1}, stays: []string{"a"}},
		{name: "what runs none of the module's code is no call", body: table("{\"a\", time.Unix(1, 0).UTC(), []byte(\"x\")},\n{\"b c\", len(\"x\"), func() { of(1) }},"), lines: map[string]int{"a": 1, "b_c": 1}},

		{name: "a loop that runs something for every row", body: "cases := []row{{name: \"a\"}, {name: \"b c\"}}\nfor _, tc := range cases {\ngot := of(tc.n)\nt.Run(tc.name, func(t *testing.T) { check(got) })\n}", whole: "its loop runs something"},
		{name: "a loop that names its rows by a call", body: "cases := []row{{name: \"a\"}, {name: \"b c\"}}\nfor _, tc := range cases {\nt.Run(tc.String(), func(t *testing.T) { check(tc) })\n}", whole: "its loop runs something"},
		{name: "another's Run in the loop", body: "cases := []row{{name: \"a\"}, {name: \"b c\"}}\nfor _, tc := range cases {\nx.Run(tc.name, tc.n)\nt.Run(tc.name, func(t *testing.T) { check(tc) })\n}", whole: "its loop runs something"},
		{name: "a table used before its loop", body: "cases := []row{{name: \"a\"}, {name: \"b c\"}}\nseed(cases)" + loop, whole: both},
		{name: "a table of the package's", body: "for _, tc := range shared {\nt.Run(tc.name, func(t *testing.T) { check(tc) })\n}", whole: both},
		{name: "a table a call makes", body: "for _, tc := range make2() {\nt.Run(tc.name, func(t *testing.T) { check(tc) })\n}", whole: both},
		{name: "a counting loop", body: "for i := 0; i < 2; i++ {\nt.Run(name(i), func(t *testing.T) { check(i) })\n}", whole: "a loop over no table"},
		{name: "a function a call makes", body: "t.Run(\"a\", checks(1))\nt.Run(\"b c\", checks(2))", whole: "made by a call"},
		{name: "a name twice", body: table("{\"a\", 1},\n{\"b c\", 2},\n{\"a\", 3},"), whole: names},
		{name: "a name made on the way", body: table("{n: 1},\n{n: 2},"), whole: names},
		{name: "a row that did not run", body: table("{\"a\", 1},\n{\"b c\", 2},\n{\"d\", 3},"), whole: names},
		{name: "a row run elsewhere", body: "for _, s := range []string{\"a\"} {\nt.Run(s, func(t *testing.T) { check(s) })\n}\nmore(t)", whole: "no table in its body holds its row TestA/b_c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "a_test.go")
			if err := os.WriteFile(path, []byte(head+tc.body+"\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := rowsIn(path, "TestA", []string{"TestA/a", "TestA/b_c"})

			// Assert
			if err != nil || !strings.HasPrefix(got.Whole, tc.whole) && !strings.HasSuffix(got.Whole, tc.whole) || (got.Whole == "") != (tc.whole == "") {
				t.Fatalf("rows %+v (%v), want them whole for %q", got, err, tc.whole)
			}
			if tc.whole != "" {
				return
			}
			for name, want := range tc.lines {
				if row := "TestA/" + name; got.Lines[row] != want || got.Stays[row] != slices.Contains(tc.stays, name) {
					t.Errorf("%s takes %d lines, staying %t; want %d and %t", row, got.Lines[row], got.Stays[row], want, slices.Contains(tc.stays, name))
				}
			}
		})
	}
}

func TestRowsOfASourceThatDoesNotHoldTheTestAreAnError(t *testing.T) {
	// Arrange
	m, p := traceable(t, 0)
	p.dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(p.dir, "a_test.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for file, want := range map[string]string{"gone_test.go": "gone_test.go", "a_test.go": "holds no TestA"} {
		// Act
		_, err := adapter{m, p}.Rows(&measure.Candidate{Name: "TestA", File: file}, nil)

		// Assert
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("rows of %s: %v, want %q", file, err, want)
		}
	}
}
