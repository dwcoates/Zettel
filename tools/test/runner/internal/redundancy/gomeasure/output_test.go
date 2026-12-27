package gomeasure

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
)

func output(text string) []proc.Line {
	var out []proc.Line
	for i, l := range strings.Split(strings.TrimPrefix(text, "\n"), "\n") {
		out = append(out, proc.Line{At: time.Duration(i) * time.Millisecond, Text: l})
	}
	return out
}

func TestReadOutput(t *testing.T) {
	// Act
	r := readOutput(output(`
=== RUN   TestA
=== RUN   TestA/one
=== RUN   TestA/two
--- FAIL: TestA (0.00s)
    --- PASS: TestA/one (0.00s)
    --- FAIL: TestA/two (0.00s)
=== RUN   TestB
--- SKIP: TestB (0.00s)
=== RUN   TestC`))

	// Assert
	want := map[string]outcome{"TestA": failed, "TestA/one": passed, "TestA/two": failed, "TestB": skipped}
	if !reflect.DeepEqual(r.outcomes, want) || r.current != "TestC" || r.elapsed["TestA"] != 3*time.Millisecond || len(r.elapsed) != 2 {
		t.Fatalf("read %+v", r)
	}
	if got := r.failedLeaves("TestA"); !slices.Equal(got, []string{"TestA/two"}) {
		t.Fatalf("the failing leaves are %q", got)
	}
}

func TestReadOutputOfATimeout(t *testing.T) {
	// Act
	r := readOutput(output(`
=== RUN   TestA
panic: test timed out after 1s
	running tests:
		TestA (1s)
		TestA/slow (1s)

goroutine 1 [running]:
	x (y)`))

	// Assert
	if !slices.Equal(r.timedOut, []string{"TestA", "TestA/slow"}) {
		t.Fatalf("timed out: %q", r.timedOut)
	}
}

func TestEndingOf(t *testing.T) {
	// Arrange
	res := proc.Result{Exit: 1, CPU: time.Second, Lines: output(`
=== RUN   TestA
=== RUN   TestA/one
--- FAIL: TestA (0.00s)
    --- FAIL: TestA/one (0.00s)
--- PASS: TestB (0.00s)
--- SKIP: TestC (0.00s)
open /x: Operation not permitted
=== RUN   TestD`)}
	asked := []string{"TestA", "TestB", "TestC", "TestD", "TestE"}

	// Act
	got := endingOf(asked, res, readOutput(res.Lines))
	killed := endingOf(nil, proc.Result{TimedOut: true}, reading{})
	panicked := endingOf(nil, proc.Result{}, reading{timedOut: []string{"TestA"}})

	// Assert
	want := measure.Ending{Failed: map[string][]string{"TestA": {"TestA/one"}}, Left: []string{"TestD", "TestE"}, Skipped: []string{"TestC"},
		Current: "TestD", Exit: 1, Refused: true, CPU: time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ending %+v, want %+v", got, want)
	}
	if !killed.Stalled || !panicked.Stalled || got.Stalled {
		t.Errorf("stalled: ended by our timeout %t, by its own %t, by neither %t", killed.Stalled, panicked.Stalled, got.Stalled)
	}
}
