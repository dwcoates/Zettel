package measure

import (
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
)

// changes says which faults (by id) change something in test t's run.
func changes(p *Pack, t int, ids ...int) {
	c := p.Tests[t]
	c.Changed = redundancy.NewIndexSet(c.Reached.Len())
	for _, id := range ids {
		c.Changed.Add(id - 1)
	}
}

// EVERY DOUBTFUL STAND-IN IS TOLD, of every test it concerns, and of the rest
// what sets a test apart: its own package's faults first, the rarest before.
func TestTheDigest(t *testing.T) {
	// Arrange: A and B stay. Fault 1 is shared by all that go, 2 is C's alone,
	// 3 to 5 have a doubtful stand-in each, and 6 is of a package used.
	_, p, x := bench(t, &binary{}, 7, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE")
	p.Tests[3].File, x.Tests[3].File = "0_test.go", "0_test.go"
	x.Tests[2].Line, x.Tests[4].Line = 9, 5
	x.Faults[5].Pkg = "q"
	changes(p, 2, 1, 2, 3, 4, 5, 6)
	changes(p, 3, 1, 5)
	changes(p, 4, 1, 4, 5, 7)
	x.Faults[0].Proof, x.Faults[1].Proof, x.Faults[5].Proof = &Proof{Test: 0}, &Proof{Test: 1}, &Proof{Test: 0}
	x.Faults[2].Proof, x.Faults[3].Proof, x.Faults[4].Unrepeated = &Proof{Test: several, Together: []int{0, 1}}, &Proof{Test: 0, Weak: true}, true

	// Act
	x.settle(p, []bool{true, true, false, false, false})

	// Assert
	_, got, _ := strings.Cut(digested(x), "\n## ")
	want := "Look at first: 3\n\n" +
		"Faults no kept test was seen to catch alone for sure. Each test names, by number, all those that change something in its run. The first ones change most tests' runs, and say little of any one.\n\n" +
		"1. `a.go:5:0:negate` in `f`, shared by 3: never caught twice\n" +
		"2. `a.go:4:0:negate` in `f`, shared by 2: only where the fence refused, by `TestA`\n" +
		"3. `a.go:3:0:negate` in `f`, shared by 1: only by kept tests together: `TestA`, `TestB`\n" +
		"\n## 0_test.go\n" +
		"\n### `TestD` (0_test.go:0, 10 lines): 1 faults here, 0 elsewhere\n\n" +
		"- Look at first: 1\n" +
		"- 3: `a.go:1:0:negate` in `f` -> `TestA`\n" +
		"\n## a_test.go\n" +
		"\n### `TestE` (a_test.go:5, 10 lines): 1 faults here, 0 elsewhere\n\n" +
		"- Look at first: 1, 2\n" +
		"- 3: `a.go:1:0:negate` in `f` -> `TestA`\n" +
		"\n### `TestC` (a_test.go:9, 10 lines): 2 faults here, 1 elsewhere\n\n" +
		"- Look at first: 1-3\n" +
		"- 1: `a.go:2:0:negate` in `f` -> `TestB`\n" +
		"- 3: `a.go:1:0:negate` in `f` -> `TestA`\n" +
		"- 1: `a.go:6:0:negate` in `f` -> `TestA`\n"
	if got != want {
		t.Errorf("digest:\n%s\nwant:\n%s", got, want)
	}
	// The report's table names them in the same order, the group among them.
	if want := []string{"TestB (1)", "2 kept tests together (1)", "TestA (3)"}; !slices.Equal(x.Tests[2].Instead, want) {
		t.Errorf("caught by %q, want %q", x.Tests[2].Instead, want)
	}
	if x.Tests[2].Faults != 5 {
		t.Errorf("%d caught faults change its run, want 5", x.Tests[2].Faults)
	}
}

// WHAT MANY SHARE IS CUT, not what sets a test apart, so a large package's
// digest stays one that can be read.
func TestTheDigestIsBounded(t *testing.T) {
	// Arrange: ten faults of its own and five of a package used, of which the
	// first is shared by more tests than are worth showing.
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestE"}
	_, p, x := bench(t, &binary{}, 15, time.Millisecond, names...)
	for i := range x.Faults {
		x.Faults[i].Proof = &Proof{Test: 0}
		if i >= 10 {
			x.Faults[i].Pkg = "q"
		}
	}
	for g := range names[1:] {
		changes(p, g+1, 11)
	}
	changes(p, 1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15)

	// Act
	x.settle(p, []bool{true, false, false, false, false})

	// Assert
	_, of, _ := strings.Cut(digested(x), "### `TestB`")
	of, _, _ = strings.Cut(of, "\n### ")
	if n := strings.Count(of, " -> "); n != ownShown+usedShown || strings.Contains(of, "a.go:11:") || !strings.Contains(of, "10 faults here, 5 elsewhere") {
		t.Errorf("it shows %d:\n%s", n, of)
	}
}

func TestTheReportNamesWhatOnlySeveralCatch(t *testing.T) {
	// Arrange
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG"}
	_, _, x := bench(t, &binary{}, 1, time.Millisecond, names...)
	x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1, 2, 3, 4, 5, 6}}
	var b strings.Builder

	// Act
	x.report(&b)

	// Assert
	for _, want := range []string{
		"- Faults no test catches alone, caught twice by the kept tests together in one process: 1\n",
		"## Caught only by kept tests together: 1\n\n- `a.go:1:0:negate`: `TestA`, `TestB`, `TestC`, `TestD`, `TestE`, and 2 more\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, b.String())
		}
	}
}

func TestSpans(t *testing.T) {
	for _, tc := range []struct {
		ns   []int
		want string
	}{
		{nil, ""},
		{[]int{4}, "4"},
		{[]int{1, 2}, "1, 2"},
		{[]int{1, 2, 3, 5, 7, 8, 9, 10}, "1-3, 5, 7-10"},
	} {
		// Act
		got := spans(tc.ns)

		// Assert
		if got != tc.want {
			t.Errorf("%v reads %q, want %q", tc.ns, got, tc.want)
		}
	}
}
