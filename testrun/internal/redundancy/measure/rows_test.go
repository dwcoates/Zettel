package measure

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
)

// rowed runs tests that are tables. What runs is told as the rows, a test that
// is none as itself.
type rowed struct {
	rows map[string][]string
	// held is how the tests hold them, and reaches the faults (by index) each row
	// reaches, every one for a row not in it.
	held    Rows
	reaches map[string][]int
	faults  int
	// under says how a run under a fault ends: its failing leaves, or more.
	under func(id int, ran []string) ([]string, Ending)
	// quiet says why a run with no fault shows nothing, "" where it does.
	quiet func(ran []string) string
	// traces is how many it makes before it fails to start, -1 for no end.
	traces  int
	heldErr error
}

func (r *rowed) Test(leaf string) string {
	t, _, _ := strings.Cut(leaf, "/")
	return t
}

func (r *rowed) Process(ids []int, names []string, timeout time.Duration) string {
	return ProcessName(append(slices.Clone(names), timeout.String()), JoinIDs(ids))
}

func (r *rowed) ran(names []string) []string {
	var out []string
	for _, n := range names {
		if rows := r.rows[n]; rows != nil {
			out = append(out, rows...)
		} else {
			out = append(out, n)
		}
	}
	return out
}

func (r *rowed) Run(_ context.Context, ids []int, names []string, _ time.Duration) (Ending, error) {
	leaves, e := r.under(ids[0], r.ran(names))
	for _, n := range names {
		for _, l := range leaves {
			if l == n || strings.HasPrefix(l, n+"/") {
				if e.Failed == nil {
					e.Failed = map[string][]string{}
				}
				e.Failed[n], e.Exit = append(e.Failed[n], l), 1
			}
		}
	}
	return e, nil
}

func (r *rowed) TraceRows(_ context.Context, test string, rows []string) (Traced, []string, error) {
	if r.traces == 0 {
		return Traced{}, nil, errors.New("cut")
	}
	r.traces--
	ran := rows
	if len(ran) == 0 {
		ran = r.rows[test]
	}
	t := Traced{Reached: redundancy.NewIndexSet(r.faults)}
	if r.quiet != nil {
		t.Unmeasured = r.quiet(ran)
	}
	for _, row := range ran {
		reached, limited := r.reaches[row]
		for f := range r.faults {
			if !limited || slices.Contains(reached, f) {
				t.Reached.Add(f)
			}
		}
	}
	return t, r.rows[test], nil
}

func (r *rowed) Rows(*Candidate, []string) (Rows, error) { return r.held, r.heldErr }

// failsIn answers for faults caught by rows, whatever runs beside them.
func failsIn(by map[int][]string) func(int, []string) ([]string, Ending) {
	return func(id int, ran []string) ([]string, Ending) {
		return slices.DeleteFunc(slices.Clone(by[id]), func(row string) bool { return !slices.Contains(ran, row) }), Ending{}
	}
}

// tabled is a bench over tables, the search having found that the first test
// catches every fault.
func tabled(t *testing.T, r *rowed, faults int, names ...string) (*Measurer, *Pack, *Matrix) {
	t.Helper()
	m, p, x := bench(t, &binary{}, faults, time.Millisecond, names...)
	p.Runner, r.faults = r, faults
	for i := range x.Faults {
		x.Faults[i].Status, x.Faults[i].Killers = Killed, []int{0}
	}
	return m, p, x
}

func TestChooseNarrowsATable(t *testing.T) {
	a, b, c := "TestA/a", "TestA/b", "TestA/c"
	both := func(ran []string) bool { return slices.Contains(ran, a) && slices.Contains(ran, b) }
	cases := []struct {
		name string
		r    rowed
		want RowResult
	}{
		{"a row stays for what it alone catches", rowed{under: failsIn(map[int][]string{1: {b}, 2: {a, b}})},
			RowResult{Total: 3, Gone: []string{a, c}, Lines: 4}},
		{"of rows catching the same, the shorter stays", rowed{under: failsIn(map[int][]string{1: {a, b}, 2: {a, b}})},
			RowResult{Total: 3, Gone: []string{b, c}, Lines: 6}},
		{"a row's own subtests are the row's", rowed{under: func(id int, ran []string) ([]string, Ending) {
			if slices.Contains(ran, b) {
				return []string{b + "/deep"}, Ending{}
			}
			return nil, Ending{}
		}}, RowResult{Total: 3, Gone: []string{a, c}, Lines: 4}},
		{"what the test does outside its rows needs only one", rowed{under: func(int, []string) ([]string, Ending) {
			return []string{"TestA"}, Ending{Exit: 1}
		}}, RowResult{Total: 3, Gone: []string{b, c}, Lines: 6}},
		{"a hang needs the narrowed test to hang", rowed{under: func(int, []string) ([]string, Ending) {
			return nil, Ending{Stalled: true, Exit: 2, TimedOut: []string{"TestA"}}
		}}, RowResult{Total: 3, Gone: []string{b, c}, Lines: 6}},
		{"a hang only another row makes keeps them all", rowed{under: func(_ int, ran []string) ([]string, Ending) {
			if !slices.Contains(ran, c) {
				return nil, Ending{}
			}
			return nil, Ending{Stalled: true, Exit: 2, TimedOut: []string{"TestA"}}
		}}, RowResult{Total: 3, Whole: "the rows it needs do not catch a.go:1:0:negate"}},
		{"a row that alone reaches a fault stays", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), reaches: map[string][]int{a: {0}, b: {0}}},
			RowResult{Total: 3, Gone: []string{b}, Lines: 3}},
		{"where no row alone reaches a fault, they all stay", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), reaches: map[string][]int{a: {0}, b: {0}, c: {0}}},
			RowResult{Total: 3, Whole: "no row of it alone reaches all that it does"}},
		{"rows that need each other all stay", rowed{under: func(_ int, ran []string) ([]string, Ending) {
			if both(ran) {
				return []string{b}, Ending{}
			}
			return nil, Ending{}
		}}, RowResult{Total: 3, Whole: "the rows it needs do not catch a.go:1:0:negate"}},
		{"a catch that is only the fence's refusal is none", rowed{under: func(_ int, ran []string) ([]string, Ending) {
			return []string{b}, Ending{Refused: !both(ran)}
		}}, RowResult{Total: 3, Whole: "the rows it needs do not catch a.go:1:0:negate"}},
		{"unless the whole test's was no more", rowed{under: func(_ int, ran []string) ([]string, Ending) {
			if slices.Contains(ran, b) {
				return []string{b}, Ending{Refused: true}
			}
			return nil, Ending{}
		}}, RowResult{Total: 3, Gone: []string{a, c}, Lines: 4}},
		{"a row that fails without the others keeps them", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), quiet: func(ran []string) string {
			if slices.Equal(ran, []string{b}) {
				return "it does not pass"
			}
			return ""
		}}, RowResult{Total: 3, Whole: "its row " + b + " says nothing alone: it does not pass"}},
		{"so do rows that pass each alone and not together", rowed{under: failsIn(map[int][]string{1: {a}, 2: {b}}), quiet: func(ran []string) string {
			if slices.Equal(ran, []string{a, b}) {
				return "it does not pass"
			}
			return ""
		}}, RowResult{Total: 3, Whole: "the rows it needs do not do together what each does alone"}},
		{"and a test that does not pass again", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), quiet: func(ran []string) string {
			if len(ran) == 3 {
				return "it does not pass"
			}
			return ""
		}}, RowResult{Total: 3, Whole: "it does not pass"}},
		{"a row the test runs something for outside it stays", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), held: Rows{Stays: map[string]bool{c: true}}},
			RowResult{Total: 3, Gone: []string{b}, Lines: 3}},
		{"a test whose source does not part them keeps them", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), held: Rows{Whole: "its loop runs something"}},
			RowResult{Total: 3, Whole: "its loop runs something"}},
		{"every row needed, none goes", rowed{under: failsIn(map[int][]string{1: {a}, 2: {b}}), rows: map[string][]string{"TestA": {a, b}}}, RowResult{Total: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := tc.r
			r.traces, r.held.Lines = -1, map[string]int{a: 1, b: 3, c: 3}
			if r.rows == nil {
				r.rows = map[string][]string{"TestA": {a, b, c}}
			}
			m, p, x := tabled(t, &r, 2, "TestA")

			// Act
			chosen(t, nil, x, m, p)

			// Assert
			if got := x.Tests[0].Rows; got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("rows %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A LINE TWO TABLES REACH is given up by one of them at most.
func TestOneOfTwoTablesKeepsTheRowBothReachALineBy(t *testing.T) {
	// Arrange: each catches a fault of its own by its first row, and reaches
	// the third, which nothing catches, by its second.
	r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}, "TestB": {"TestB/a", "TestB/b"}},
		reaches: map[string][]int{"TestA/a": {0, 1}, "TestB/a": {0, 1}},
		under:   failsIn(map[int][]string{1: {"TestA/a"}, 2: {"TestB/a"}})}
	m, p, x := tabled(t, r, 3, "TestA", "TestB")
	x.Faults[1].Killers, x.Faults[2].Killers, x.Faults[2].Status = []int{1}, nil, Survived

	// Act
	chosen(t, nil, x, m, p)

	// Assert
	if a, b := x.Tests[0].Rows, x.Tests[1].Rows; !slices.Equal(a.Gone, []string{"TestA/b"}) || len(b.Gone) != 0 || b.Whole != "" {
		t.Fatalf("rows %+v and %+v", a, b)
	}
}

// A TABLE KEPT FOR A FAULT NOBODY SAW IT CATCH ALONE keeps every row: nothing
// says which of them it was.
func TestATableKeptOnSuspicionStaysWhole(t *testing.T) {
	// Arrange
	r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}}, under: failsIn(nil)}
	m, p, x := tabled(t, r, 1, "TestA")

	// Act
	chosen(t, nil, x, m, p)

	// Assert
	if got := x.Tests[0].Rows; !x.Faults[0].Unrepeated || got.Whole != "it is kept for a fault it was not seen to catch alone" || len(got.Gone) != 0 {
		t.Fatalf("rows %+v of a test kept for %+v", got, x.Faults[0])
	}
}

// SO DOES ONE THAT MAY FAIL A FAULT ONLY BESIDE ANOTHER TEST, whatever else it
// is the proof of.
func TestATableThatMayHaveFailedBesideAnotherStaysWhole(t *testing.T) {
	cases := []struct {
		name    string
		suspect func(c *choice, f *FaultResult)
	}{
		{"it was hidden by the one blamed", func(c *choice, f *FaultResult) { c.suspect(0, f) }},
		{"nothing says how it ended", func(_ *choice, f *FaultResult) { f.Unrun = []int{0} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the test is kept already, and proves fault 1.
			r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}}, under: failsIn(map[int][]string{1: {"TestA/a"}})}
			m, p, x := tabled(t, r, 2, "TestA")
			x.Faults[0].Proof, x.Faults[1].Killers = &Proof{Leaves: []string{"TestA/a"}}, nil
			c := newChoice(m, p, x, []bool{true})
			tc.suspect(c, &x.Faults[1])

			// Act
			err := c.narrow(context.Background())

			// Assert
			if got := x.Tests[0].Rows; err != nil || got == nil || got.Whole != onSuspicion {
				t.Fatalf("rows %+v (%v)", got, err)
			}
		})
	}
}

// ONE FAILURE MAY BE LOAD'S, so rows nothing saw fail must do it again, and an
// unsteady test's as often as its proofs did.
func TestTheRowsRepeatADoubtfulCatch(t *testing.T) {
	cases := []struct {
		name  string
		leaf  string
		slips int
		runs  int
	}{
		{"a row was seen to fail", "TestA/a", 0, 1},
		{"no row was", "TestA", 0, 2},
		{"the test is unsteady", "TestA/a", maxSlips, 1 + repeats},
	}
	for _, tc := range cases {
		for _, last := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the last run failing: %t", tc.name, last), func(t *testing.T) {
				// Arrange
				runs := 0
				r := &rowed{under: func(int, []string) ([]string, Ending) {
					if runs++; runs == tc.runs && !last {
						return nil, Ending{}
					}
					return []string{"TestA/a"}, Ending{}
				}}
				m, p, x := tabled(t, r, 1, "TestA")
				x.Faults[0].Proof = &Proof{Leaves: []string{tc.leaf}}
				c := newChoice(m, p, x, []bool{true})
				c.slips[0] = tc.slips

				// Act
				caught, err := c.rowsCatch(context.Background(), &table{rows: []string{"TestA/a", "TestA/b"}, kept: []string{"TestA/a"}}, &x.Faults[0])

				// Assert
				if err != nil || caught != last || runs != tc.runs {
					t.Fatalf("caught %t (%v) in %d runs, want %t in %d", caught, err, runs, last, tc.runs)
				}
			})
		}
	}
}

func TestWhatIsNoTableHasNoRows(t *testing.T) {
	// Arrange: one test has no row, the next a single one, the last is pinned.
	r := &rowed{traces: -1, rows: map[string][]string{"TestB": {"TestB/a"}, "TestC": {"TestC/a", "TestC/b"}}, under: failsIn(map[int][]string{1: {"TestA"}, 2: {"TestB/a"}})}
	m, p, x := tabled(t, r, 2, "TestA", "TestB", "TestC")
	x.Faults[1].Killers, x.Tests[2].Pinned = []int{1}, "named with -pin"

	// Act
	chosen(t, nil, x, m, p)

	// Assert
	for _, got := range x.Tests {
		if !got.Keep || got.Rows != nil {
			t.Errorf("%s: kept %t with rows %+v", got.Name, got.Keep, got.Rows)
		}
	}
}

func TestARowThatCannotRunEndsTheMeasurement(t *testing.T) {
	cases := []struct {
		name    string
		traces  int
		heldErr error
		want    string
	}{
		{"the whole test", 0, nil, "cut"},
		{"a row alone", 1, nil, "cut"},
		{"the rows left", 3, nil, "cut"},
		{"their source", -1, errors.New("no such file"), "no such file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := &rowed{traces: tc.traces, heldErr: tc.heldErr, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}}, under: failsIn(map[int][]string{1: {"TestA/a"}})}
			m, p, x := tabled(t, r, 1, "TestA")

			// Act
			err := m.Choose(context.Background(), p, x)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("choose: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheReportNamesTheRows(t *testing.T) {
	// Arrange
	_, _, x := bench(t, &binary{}, 1, time.Millisecond, "TestA", "TestB")
	var none strings.Builder
	x.report(&none)
	before := x.Summary()
	x.Narrowed = true
	x.Tests[0].Rows = &RowResult{Total: 3, Gone: []string{"TestA/one", "TestA/two"}, Lines: 7}
	x.Tests[1].Rows = &RowResult{Total: 2, Whole: "its rows build on each other"}
	var b strings.Builder

	// Act
	x.report(&b)

	// Assert
	for _, want := range []string{"kept tests: 2, of 7 lines", "| `TestA` | a_test.go:0 | 2 of 3 | 7 | `one`, `two` |", "- `TestB`: its rows build on each other"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, b.String())
		}
	}
	if s := x.Summary(); !strings.Contains(s, "2 rows of kept tests, 7 lines") {
		t.Errorf("it says %q", s)
	}
	if strings.Contains(none.String()+before, "rows of kept tests") {
		t.Errorf("where no row was measured it says %q and\n%s", before, none.String())
	}
}
