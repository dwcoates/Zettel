package unitout

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseGoReadsEveryTestAndSubtest(t *testing.T) {
	// Arrange
	out := []byte(strings.Join([]string{
		"=== RUN   TestA",
		"=== RUN   TestA/one",
		"    --- PASS: TestA/one (0.25s)",
		"    --- SKIP: TestA/two (0.00s)",
		"--- FAIL: TestA (0.30s)",
		"--- PASS: TestB (1.5s)",
		"ok  	x	1.2s",
	}, "\n"))

	// Act
	got, err := ParseGo("daemon", "zettel/daemon/internal/x", out, false)

	// Assert
	want := []Test{
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA/one", Outcome: Pass, Seconds: 0.25},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA/two", Outcome: Skip, Seconds: 0},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA", Outcome: Fail, Seconds: 0.3, Failure: &Failure{Why: NothingSaid}},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestB", Outcome: Pass, Seconds: 1.5},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseGo = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseGoGivesEachTestItsLatestStart(t *testing.T) {
	// Arrange: TestA/one ran, paused, and its clock restarted at its CONT.
	run, cont, b := at(1), at(2.5), at(3)
	out := []byte(strings.Join([]string{
		StartLine(at(0), "TestA"),
		"=== RUN   TestA",
		StartLine(run, "TestA/one"),
		"=== RUN   TestA/one",
		"=== PAUSE TestA/one",
		StartLine(cont, "TestA/one"),
		"=== CONT  TestA/one",
		"    --- PASS: TestA/one (0.25s)",
		"--- PASS: TestA (0.30s)",
		StartLine(b, "TestB"),
		"=== RUN   TestB",
		"--- PASS: TestB (1.5s)",
	}, "\n"))

	// Act
	got, err := ParseGo("daemon", "x", out, true)

	// Assert
	want := map[string]time.Time{"x.TestA/one": cont, "x.TestA": at(0), "x.TestB": b}
	if err != nil || len(got) != len(want) {
		t.Fatalf("ParseGo = %+v, %v", got, err)
	}
	for _, tt := range got {
		if !tt.Start.Equal(want[tt.Name]) {
			t.Fatalf("%s started %v; want %v", tt.Name, tt.Start, want[tt.Name])
		}
	}
}

func TestParseGoRefusesAnUnreadableStart(t *testing.T) {
	// Arrange
	out := []byte(StartMarker + " 99999999999999999999.5 TestA\n--- PASS: TestA (0.01s)\n")

	// Act
	_, err := ParseGo("daemon", "x", out, true)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "unreadable start") {
		t.Fatalf("ParseGo = %v; want the unreadable start named", err)
	}
}

// failed is a failed result with its own text.
func goFailed(name, text string) Test {
	return Test{Suite: "d", Name: "x." + name, Outcome: Fail, Failure: &Failure{Text: text}}
}

// The fixtures are `go test -v` output as go 1.24 writes it.
func TestParseGoGivesEachFailedTestItsOwnText(t *testing.T) {
	saysNothing := func(name string, why Unattributed) Test {
		return Test{Suite: "d", Name: "x." + name, Outcome: Fail, Failure: &Failure{Why: why}}
	}
	panicked := []string{
		"panic: boom [recovered]",
		"\tpanic: boom",
		"",
		"goroutine 44 [running]:",
		"testing.tRunner.func1.2({0x100f983a0, 0x100fc7130})",
		"x.TestPanic.func1(0x14000123a40?)",
		"\tx/x_test.go:22 +0x58",
	}
	tests := []struct {
		name   string
		out    []string
		passed bool
		want   []Test
	}{
		{name: "a passing test carries no failure", passed: true, out: []string{
			"=== RUN   TestPass", "    x_test.go:8: fine", "--- PASS: TestPass (0.00s)", "PASS",
		}, want: []Test{{Suite: "d", Name: "x.TestPass", Outcome: Pass}}},
		{name: "a skipped test carries no failure", passed: true, out: []string{
			"=== RUN   TestSkip", "    x_test.go:9: no", "--- SKIP: TestSkip (0.00s)", "PASS",
		}, want: []Test{{Suite: "d", Name: "x.TestSkip", Outcome: Skip}}},
		{name: "a failing test's record, continuation lines included, without what it printed", out: []string{
			"=== RUN   TestFail", "raw print", "    x_test.go:10: got 1", "        want 2", "another print", "--- FAIL: TestFail (0.00s)", "FAIL",
		}, want: []Test{goFailed("TestFail", "    x_test.go:10: got 1\n        want 2")}},
		{name: "two failures in one unit are kept apart", out: []string{
			"=== RUN   TestPar", "=== RUN   TestPar/c", "=== PAUSE TestPar/c", "=== RUN   TestPar/d", "=== PAUSE TestPar/d",
			"=== CONT  TestPar/c", "=== CONT  TestPar/d",
			"=== NAME  TestPar/c", "    x_test.go:17: c broke",
			"=== NAME  TestPar/d", "    x_test.go:17: d broke",
			"--- FAIL: TestPar (0.00s)", "    --- FAIL: TestPar/c (0.00s)", "    --- FAIL: TestPar/d (0.00s)", "FAIL",
		}, want: []Test{
			saysNothing("TestPar", OnSubtests),
			goFailed("TestPar/c", "    x_test.go:17: c broke"),
			goFailed("TestPar/d", "    x_test.go:17: d broke"),
		}},
		{name: "a panic goes to the test whose stack it runs through", out: append([]string{
			"=== RUN   TestFail", "    x_test.go:10: got 1", "--- FAIL: TestFail (0.00s)",
			"=== RUN   TestPanic", "=== RUN   TestPanic/in", "    x_test.go:22: before",
			"--- FAIL: TestPanic (0.00s)", "    --- FAIL: TestPanic/in (0.00s)",
		}, panicked...), want: []Test{
			goFailed("TestFail", "    x_test.go:10: got 1"),
			saysNothing("TestPanic", OnSubtests),
			goFailed("TestPanic/in", "    x_test.go:22: before\n"+strings.Join(panicked, "\n")),
		}},
		{name: "a test running when the binary timed out is cut off", out: []string{
			"=== RUN   TestSlow", "    x_test.go:3: waiting",
			"panic: test timed out after 1s", "\trunning tests:", "\t\tTestSlow (1s)", "", "goroutine 36 [running]:",
		}, want: []Test{{Suite: "d", Name: "x.TestSlow", Outcome: Fail, Failure: &Failure{CutOff: true,
			Text: "    x_test.go:3: waiting\npanic: test timed out after 1s\nrunning tests: TestSlow (1s)"}}}},
		{name: "a test running when the unit was killed is cut off", out: []string{
			"=== RUN   TestHung", "unit u was KILLED: it ran past its bound",
		}, want: []Test{{Suite: "d", Name: "x.TestHung", Outcome: Fail, Failure: &Failure{CutOff: true, Text: "unit u was KILLED: it ran past its bound"}}}},
		{name: "a test running when the process ended is cut off", out: []string{
			"=== RUN   TestGone",
		}, want: []Test{{Suite: "d", Name: "x.TestGone", Outcome: Fail, Failure: &Failure{CutOff: true, Text: "the unit's process ended before this test did"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseGo("d", "x", []byte(strings.Join(tt.out, "\n")), tt.passed)

			// Assert
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseGo = %s, %v; want %s", show(got), err, show(tt.want))
			}
		})
	}
}

func TestParseGoCutsAHeavyFailureToTheBound(t *testing.T) {
	// Arrange
	out := []string{"=== RUN   TestLoud", "    x_test.go:1: first"}
	for range 500 {
		out = append(out, "    x_test.go:2: "+strings.Repeat("y", 60))
	}
	out = append(out, "    x_test.go:3: last", "--- FAIL: TestLoud (0.00s)", "FAIL")

	// Act
	got, err := ParseGo("d", "x", []byte(strings.Join(out, "\n")), false)

	// Assert
	if err != nil || len(got) != 1 {
		t.Fatalf("ParseGo = %s, %v", show(got), err)
	}
	f := got[0].Failure
	if len(f.Text) > TextBytes || f.Omitted == 0 || !strings.HasPrefix(f.Text, "    x_test.go:1: first") || !strings.HasSuffix(f.Text, "x_test.go:3: last") {
		t.Fatalf("failure = %d bytes, %d omitted:\n%s", len(f.Text), f.Omitted, f.Text)
	}
}

func TestGoReaderGivesAFailedTestAtTheNextProgressLine(t *testing.T) {
	// Arrange
	r := NewGoReader("d", "x")
	for _, line := range []string{"=== RUN   TestA", "    x_test.go:1: broke"} {
		r.Line(line)
	}

	// Act
	held, told := r.Line("--- FAIL: TestA (0.00s)"), r.Line("=== RUN   TestB")

	// Assert
	want := []Test{goFailed("TestA", "    x_test.go:1: broke")}
	if len(held) != 0 || !reflect.DeepEqual(told, want) {
		t.Fatalf("held %s, told %s; want none then %s", show(held), show(told), show(want))
	}
}
