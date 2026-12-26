package measure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
)

// laid is an adapter over a binary: the tests it lays out, and what each run
// of one with no fault active shows, the last again once they are used up.
type laid struct {
	*binary
	tests  []*Candidate
	traces map[string][]Traced
	traced []string
}

func (l *laid) Lay(context.Context) ([]*Candidate, error) {
	if l.tests == nil {
		return nil, errors.New("no build")
	}
	return l.tests, nil
}

func (l *laid) Trace(_ context.Context, test string) (Traced, error) {
	l.traced = append(l.traced, test)
	left := l.traces[test]
	if len(left) == 0 {
		return Traced{}, errors.New("no process")
	}
	if len(left) > 1 {
		l.traces[test] = left[1:]
	}
	return left[0], nil
}

// showed is a trace of one of n faults, each id changing something and so
// reached.
func showed(n int, changed ...int) Traced {
	t := Traced{Reached: redundancy.NewIndexSet(n), Changed: redundancy.NewIndexSet(n), Cost: time.Millisecond}
	for _, id := range changed {
		t.Reached.Add(id - 1)
		t.Changed.Add(id - 1)
	}
	return t
}

// ready is a measurer of package p, whose faults these are.
func ready(t *testing.T, faults ...redundancy.Fault) *Measurer {
	t.Helper()
	log := &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now}
	for i := range faults {
		faults[i].ID, faults[i].File, faults[i].Line = i+1, "a.go", i+1
	}
	return &Measurer{Log: log, Jobs: 1, Procs: 1, Runs: 1, Out: t.TempDir(), Used: func() time.Duration { return 0 }, Faults: faults,
		Quiet: &proc.Watch{Gate: proc.Gate{Run: idle, Log: log, MaxLoad: 1e9, QuietWait: time.Minute}}}
}

func TestMeasureKeepsWhatNothingCanBeSaidOf(t *testing.T) {
	broken := Traced{Unmeasured: "it does not pass"}
	reached := showed(2)
	reached.Reached.Add(0)
	loaded := showed(2, 1)
	loaded.Started = redundancy.NewIndexSet(2)
	loaded.Started.Add(0)
	later := showed(2, 1, 2)
	later.Started = loaded.Started
	unloaded := showed(2)
	unloaded.Started = redundancy.NewIndexSet(2)
	cases := []struct {
		name     string
		start    Traced
		runs     []Traced
		own      string // the package holding the faults
		pinned   string // by the adapter
		want     string
		measured bool
	}{
		{"what any run changed counts", showed(2), []Traced{reached, showed(2, 1)}, "p", "", "", true},
		{"no fault to speak for it keeps it", showed(2), []Traced{reached}, "p", "", "no fault changes anything", true},
		{"what every process changes speaks for no test", showed(2, 1), []Traced{showed(2, 1)}, "p", "", "no fault changes anything", true},
		{"nor does what its own file changes as it loads", showed(2), []Traced{loaded}, "p", "", "no fault changes anything", true},
		{"nor does it where a later run had it loaded already", showed(2), []Traced{loaded, unloaded}, "p", "", "no fault changes anything", true},
		{"what a test changes after that does", showed(2), []Traced{later}, "p", "", "", true},
		{"failing once with no fault, it is asked about none", showed(2), []Traced{showed(2, 1), broken}, "p", "", "it does not pass", false},
		{"a package holding no fault keeps its tests", showed(2), []Traced{showed(2, 1)}, "q", "", "holds no fault", true},
		{"an adapter's pin gives way to a trace that showed nothing", showed(2), []Traced{broken}, "p", "named with -pin", "it does not pass", false},
		{"the adapter's own reason stands", showed(2), []Traced{showed(2, 1)}, "q", "named with -pin", "named with -pin", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := ready(t, redundancy.Fault{Pkg: tc.own}, redundancy.Fault{Pkg: tc.own})
			m.Runs = 2
			a := &laid{binary: &binary{}, tests: []*Candidate{{Name: "TestA", Pinned: tc.pinned}}, traces: map[string][]Traced{"": {tc.start}, "TestA": tc.runs}}
			p := &Pack{Name: "p"}

			// Act
			x, err := m.Measure(context.Background(), p, a)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := x.Tests[0]
			if !strings.Contains(got.Pinned, tc.want) || (got.Pinned == "") != (tc.want == "") || (p.Tests[0].Changed != nil) != tc.measured {
				t.Fatalf("pinned %q, measured %t", got.Pinned, p.Tests[0].Changed != nil)
			}
			if got.Pinned != "" && !got.Keep {
				t.Error("a pinned test goes")
			}
		})
	}
}

// together is an adapter that saw what fault 2 changes only where both run.
type together struct{ *laid }

func (together) Together(tests []*Candidate) {
	for _, c := range tests {
		c.Changed.Add(1)
		c.Reached.Add(1)
	}
}

// WHAT TESTS CHANGE ONLY TOGETHER is each one's to answer for, a later
// measurement of the same inputs included.
func TestMeasureCountsWhatTestsChangeOnlyTogether(t *testing.T) {
	// Arrange
	m := ready(t, redundancy.Fault{Pkg: "p"}, redundancy.Fault{Pkg: "p"})
	a := together{&laid{binary: &binary{}, tests: []*Candidate{{Name: "TestA"}, {Name: "TestB"}},
		traces: map[string][]Traced{"": {showed(2)}, "TestA": {showed(2, 1)}, "TestB": {showed(2, 1)}}}}
	p := &Pack{Name: "p"}

	// Act
	_, err := m.Measure(context.Background(), p, a)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(a.runs, func(r string) bool { return strings.HasPrefix(r, "2 ") || strings.Contains(r, ",2 ") }) {
		t.Errorf("fault 2 was asked of no test: %q", a.runs)
	}
}

// A MEASUREMENT IS WHOLE: its verdict stands on disk, the packages after it
// are told what it catches, and a second one of the same inputs runs nothing.
func TestMeasureWritesAndReads(t *testing.T) {
	// Arrange: TestA catches both faults, TestB one of them.
	m := ready(t, redundancy.Fault{Pkg: "p"}, redundancy.Fault{Pkg: "p"})
	adapter := func() *laid {
		return &laid{binary: &binary{does: map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestA": fails}}},
			tests:  []*Candidate{{Name: "TestA"}, {Name: "TestB"}},
			traces: map[string][]Traced{"": {showed(2)}, "TestA": {showed(2, 1, 2)}, "TestB": {showed(2, 1)}}}
	}
	first, second := adapter(), adapter()

	// Act
	x, err := m.Measure(context.Background(), &Pack{Name: "p", Inputs: "same"}, first)
	told := m.Caught
	m.Caught = nil
	again, errAgain := m.Measure(context.Background(), &Pack{Name: "p", Inputs: "same"}, second)

	// Assert
	if err != nil || errAgain != nil {
		t.Fatal(err, errAgain)
	}
	if x.kept() != "TestA" || again.kept() != "TestA" {
		t.Errorf("kept %q, then %q", x.kept(), again.kept())
	}
	if !slices.Equal(first.traced, []string{"", "TestA", "TestB"}) || len(second.traced)+len(second.runs) != 0 {
		t.Errorf("traced %q, then %q and ran %q", first.traced, second.traced, second.runs)
	}
	for _, caught := range []map[int]string{told, m.Caught} {
		if len(caught) != 2 || caught[1] != "p" || caught[2] != "p" {
			t.Errorf("the packages after it are told %v is caught", caught)
		}
	}
}

func TestMeasureSaysWhatFailed(t *testing.T) {
	one := []*Candidate{{Name: "TestA"}}
	for name, tc := range map[string]struct {
		a    *laid
		want string
	}{
		"a build":                             {&laid{}, "no build"},
		"two tests of one name":               {&laid{tests: []*Candidate{{Name: "TestA"}, {Name: "TestA"}}}, `two tests named "TestA"`},
		"a process running no test":           {&laid{tests: one}, "no process"},
		"a process that fails with no test":   {&laid{tests: one, traces: map[string][]Traced{"": {{Unmeasured: "it fails"}}}}, "a process running no test: it fails"},
		"a test that cannot be traced":        {&laid{tests: one, traces: map[string][]Traced{"": {showed(1)}}}, "no process"},
		"a faulted process that never starts": {&laid{binary: &binary{}, tests: one, traces: map[string][]Traced{"": {showed(1)}, "TestA": {showed(1, 1)}}}, "cut"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			m := ready(t, redundancy.Fault{Pkg: "p"})
			if tc.a.binary != nil {
				tc.a.cut, tc.a.runs = 1, []string{"one before"}
			}

			// Act
			_, err := m.Measure(context.Background(), &Pack{Name: "p"}, tc.a)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Measure: %v, want %q", err, tc.want)
			}
		})
	}
}

// NOTHING LEARNED IS NO VERDICT: with no worker, or no trace, no test would
// have anything to say for it.
func TestMeasureRefusesToLearnNothing(t *testing.T) {
	for name, edit := range map[string]func(*Measurer){
		"no worker": func(m *Measurer) { m.Jobs = 0 },
		"no trace":  func(m *Measurer) { m.Runs = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			m := ready(t, redundancy.Fault{Pkg: "p"})
			edit(m)

			// Act
			_, err := m.Measure(context.Background(), &Pack{Name: "p"}, &laid{binary: &binary{}})

			// Assert
			if err == nil || !strings.Contains(err.Error(), "must be at least 1") {
				t.Fatalf("Measure: %v", err)
			}
		})
	}
}

// THE PACKAGES AFTER ONE ARE TOLD what its kept tests were proved to catch.
func TestNote(t *testing.T) {
	// Arrange
	m := &Measurer{Caught: map[int]string{4: "earlier"}}
	proved := func(id int, p *Proof) FaultResult {
		return FaultResult{Fault: redundancy.Fault{ID: id}, Proof: p}
	}

	// Act
	m.note(&Matrix{Package: "p", Faults: []FaultResult{
		proved(1, nil), proved(2, &Proof{}), proved(3, &Proof{Weak: true}), proved(4, &Proof{}), proved(5, &Proof{Test: several, Together: []int{0, 1}}),
	}})

	// Assert
	if len(m.Caught) != 2 || m.Caught[2] != "p" || m.Caught[4] != "earlier" {
		t.Fatalf("they are told %v is caught", m.Caught)
	}
}

// WHAT ANOTHER SEARCH FOUND IS NOT TAKEN UP: a pack's inputs name the search
// beside what its adapter lists, and nothing where that lists none.
func TestAPacksInputsNameTheSearch(t *testing.T) {
	if got, want := (&Pack{Inputs: "i"}).inputs(), fmt.Sprintf("search %d i", search); got != want {
		t.Errorf("inputs %q, want %q", got, want)
	}
	if got := (&Pack{}).inputs(); got != "" {
		t.Errorf("inputs that cannot be listed are named %q", got)
	}
}
