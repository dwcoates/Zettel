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
	// lines are those of the rows that can go, and reaches the faults (by
	// index) each row reaches, every one for a row not in it.
	lines   map[string]int
	reaches map[string][]int
	faults  int
	// under says how a run under a fault ends: its failing leaves, or more.
	under func(id int, ran []string) ([]string, Ending)
	// quiet says why a run with no fault shows nothing, "" where it does.
	quiet func(ran []string) string
	// traces is how many it makes before it fails to start, -1 for no end.
	traces int
	// unbuilt says why tests do not build without the rows they are to lose,
	// and deleted is what else becomes of the runner once those are gone.
	unbuilt           map[string]string
	deleted           func(*rowed)
	rowsErr, buildErr error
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

func (r *rowed) Rows(*Candidate, []string) (map[string]int, error) { return r.lines, r.rowsErr }

func (r *rowed) Without(_ context.Context, gone map[string][]string) (Tables, map[string]string, error) {
	q := *r
	q.rows = map[string][]string{}
	for t, rows := range r.rows {
		q.rows[t] = slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return slices.Contains(gone[t], row) })
	}
	if q.deleted != nil {
		q.deleted(&q)
	}
	return &q, r.unbuilt, r.buildErr
}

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
			RowResult{Total: 3, Whole: "without the rows it does not need, no kept test reaches a.go:2:0:negate"}},
		{"and where it is what the test does for a row that is gone", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), deleted: func(r *rowed) { r.reaches = map[string][]int{a: {0}} }},
			RowResult{Total: 3, Whole: "without the rows it does not need, no kept test reaches a.go:2:0:negate"}},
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
		}}, RowResult{Total: 3, Whole: "without the rows it does not need, it does not pass"}},
		{"and a test that does not pass again", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), quiet: func(ran []string) string {
			if len(ran) == 3 {
				return "it does not pass"
			}
			return ""
		}}, RowResult{Total: 3, Whole: "it does not pass"}},
		{"a row that cannot go stays", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), lines: map[string]int{a: 1, b: 3}},
			RowResult{Total: 3, Gone: []string{b}, Lines: 3}},
		{"a test none of whose rows can keeps them", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), lines: map[string]int{}},
			RowResult{Total: 3, Whole: "none of its rows stands in its body by name"}},
		{"so does one that does not build without them", rowed{under: failsIn(map[int][]string{1: {a}, 2: {a}}), unbuilt: map[string]string{"TestA": "it does not build"}},
			RowResult{Total: 3, Whole: "it does not build"}},
		{"and one that then has other rows than it should", rowed{under: failsIn(map[int][]string{1: {a}, 2: {b}}), deleted: func(r *rowed) { r.rows = map[string][]string{"TestA": {a, c}} }},
			RowResult{Total: 3, Whole: "deleting the rows it does not need changes what others it has"}},
		{"every row needed, none goes", rowed{under: failsIn(map[int][]string{1: {a}, 2: {b}}), rows: map[string][]string{"TestA": {a, b}}}, RowResult{Total: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := tc.r
			r.traces = -1
			if r.lines == nil {
				r.lines = map[string]int{a: 1, b: 3, c: 3}
			}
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

// lined says each of the rows can go, at a line apiece.
func lined(rows map[string][]string) map[string]int {
	out := map[string]int{}
	for _, rs := range rows {
		for _, r := range rs {
			out[r] = 1
		}
	}
	return out
}

// A LINE TWO TABLES REACH is given up by one of them at most, whether each
// row's own trace says so beforehand or the deletion shows it.
func TestOneOfTwoTablesKeepsReachingALine(t *testing.T) {
	const missed = "without the rows it does not need, no kept test reaches a.go:3:0:negate"
	first := map[string][]int{"TestA/a": {0, 1}, "TestB/a": {0, 1}}
	cases := []struct {
		name    string
		reaches map[string][]int
		deleted func(*rowed)
		whole   string // the second's
	}{
		{name: "by the row that reaches it", reaches: first},
		{name: "by all of them", deleted: func(r *rowed) { r.reaches = first }, whole: missed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: each catches a fault of its own by its first row, and
			// nothing catches the third.
			r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}, "TestB": {"TestB/a", "TestB/b"}},
				reaches: tc.reaches, deleted: tc.deleted, under: failsIn(map[int][]string{1: {"TestA/a"}, 2: {"TestB/a"}})}
			r.lines = lined(r.rows)
			m, p, x := tabled(t, r, 3, "TestA", "TestB")
			x.Faults[1].Killers, x.Faults[2].Killers, x.Faults[2].Status = []int{1}, nil, Survived

			// Act
			chosen(t, nil, x, m, p)

			// Assert
			if a, b := x.Tests[0].Rows, x.Tests[1].Rows; !slices.Equal(a.Gone, []string{"TestA/b"}) || len(b.Gone) != 0 || b.Whole != tc.whole {
				t.Fatalf("rows %+v and %+v", a, b)
			}
		})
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
		{"it proved the fault, and did not catch it again", func(c *choice, f *FaultResult) { c.barred[catch{f.ID, 0}] = true }},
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

// WHAT ONLY SEVERAL TABLES CATCH TOGETHER they still do as they will stand, or
// each keeps every row.
func TestTablesThatCatchAFaultTogetherAreNarrowedTogether(t *testing.T) {
	const lost = "the rows the kept tests need do not together catch a.go:1:0:negate"
	has := func(ran []string, rows ...string) bool {
		return !slices.ContainsFunc(rows, func(r string) bool { return !slices.Contains(ran, r) })
	}
	cases := []struct {
		name string
		// joint says the two catch fault 1, by a row of the second, and alone
		// that the first catches its own.
		joint, alone func(ran []string) bool
		// second is what becomes of the second build.
		second       func(r *rowed)
		goneA, goneB []string
		whole        string // the second's
		builds       int
		fails        string
	}{
		{name: "the row seen to fail stays", joint: func(ran []string) bool { return has(ran, "TestB/c") }, goneA: []string{"TestA/b", "TestA/c"}, goneB: []string{"TestB/b"}, builds: 1},
		{name: "a row nobody saw matter brings them all back", joint: func(ran []string) bool { return has(ran, "TestA/c", "TestB/c") }, whole: lost, builds: 1},
		{name: "one that turned whole is asked as it stands", joint: func(ran []string) bool { return has(ran, "TestA/b", "TestA/c", "TestB/c") }, alone: func(ran []string) bool { return has(ran, "TestA/a", "TestA/b") },
			goneB: []string{"TestB/b"}, builds: 2},
		{name: "one the next build cannot narrow stays whole", joint: func(ran []string) bool { return has(ran, "TestB/c") }, alone: func(ran []string) bool { return has(ran, "TestA/a", "TestA/b") },
			second: func(r *rowed) { r.unbuilt["TestB"] = "it does not build" }, whole: "it does not build", builds: 2},
		{name: "a next build that fails ends it", joint: func(ran []string) bool { return has(ran, "TestB/c") }, alone: func(ran []string) bool { return has(ran, "TestA/a", "TestA/b") },
			second: func(r *rowed) { r.buildErr = errors.New("no compiler") }, builds: 2, fails: "no compiler"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: each also catches a fault of its own by its first row.
			builds := 0
			r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b", "TestA/c"}, "TestB": {"TestB/a", "TestB/b", "TestB/c"}}, unbuilt: map[string]string{}}
			r.lines = lined(r.rows)
			r.under = func(id int, ran []string) ([]string, Ending) {
				switch {
				case id == 1 && tc.joint(ran) && has(ran, "TestA/a"):
					return []string{"TestB/c"}, Ending{}
				case id == 2 && (tc.alone == nil || tc.alone(ran)):
					return []string{"TestA/a"}, Ending{}
				case id == 3:
					return []string{"TestB/a"}, Ending{}
				}
				return nil, Ending{}
			}
			r.deleted = func(*rowed) {
				if builds++; builds == 2 && tc.second != nil {
					tc.second(r)
				}
			}
			m, p, x := tabled(t, r, 4, "TestA", "TestB")
			blind(p, 4)
			x.Faults[3].Killers = nil
			x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}, Leaves: []string{"TestB/c"}}
			x.Faults[1].Proof, x.Faults[2].Proof = &Proof{Leaves: []string{"TestA/a"}}, &Proof{Test: 1, Leaves: []string{"TestB/a"}}

			// Act
			err := newChoice(m, p, x, []bool{true, true}).narrow(context.Background())

			// Assert
			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) {
					t.Fatalf("ended with %v, want %q", err, tc.fails)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if a, b := x.Tests[0].Rows, x.Tests[1].Rows; !slices.Equal(a.Gone, tc.goneA) || !slices.Equal(b.Gone, tc.goneB) || b.Whole != tc.whole || builds != tc.builds {
				t.Fatalf("rows %+v and %+v after %d builds", a, b, builds)
			}
		})
	}
}

// A GROUP SEEN TO FALL WITH NOTHING BROKEN once its rows are gone is asked again
// whole. Where it falls so too, its proof is void, and whom it stood for stays.
func TestNarrowedTablesThatFallAnywayPutTheirProofInDoubt(t *testing.T) {
	for name, whole := range map[string]bool{"only without the rows": false, "with them too": true} {
		t.Run(name, func(t *testing.T) {
			// Arrange: A and B catch fault 1 together, C having been suspected of
			// it, and fall under fault 4, which nothing reaches.
			r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}, "TestB": {"TestB/a", "TestB/b"}}}
			r.lines = lined(r.rows)
			r.under = func(id int, ran []string) ([]string, Ending) {
				switch {
				case id == 2:
					return []string{"TestA/a"}, Ending{}
				case id == 4 && !whole && slices.Contains(ran, "TestA/b"):
					return nil, Ending{}
				}
				return []string{"TestB/a"}, Ending{}
			}
			m, p, x := tabled(t, r, 4, "TestA", "TestB", "TestC")
			blind(p, 4)
			x.Faults[3].Killers = nil
			x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}, Leaves: []string{"TestB/a"}}
			x.Faults[1].Proof, x.Faults[2].Proof = &Proof{Leaves: []string{"TestA/a"}}, &Proof{Test: 1, Leaves: []string{"TestB/a"}}
			c := newChoice(m, p, x, []bool{true, true, false})
			c.mayFail(1, []int{2})

			// Act
			err := c.narrow(context.Background())

			// Assert
			f := x.Faults[0]
			if err != nil || (f.Proof == nil) != whole || f.Unrepeated != whole || c.keep[2] != whole {
				t.Fatalf("fault %+v proved by %+v (%v), keeping %v", f, f.Proof, err, c.keep)
			}
			for _, got := range x.Tests[:2] {
				if got.Rows.Whole == "" || len(got.Rows.Gone) != 0 {
					t.Errorf("%s: rows %+v", got.Name, got.Rows)
				}
			}
		})
	}
}

// A PROOF THAT FALLS WHILE THE ROWS GO is not sought again, so all that may
// catch the fault stay.
func TestAProofFallenWhileNarrowingKeepsWhatMayCatchIt(t *testing.T) {
	for name, tc := range map[string]struct {
		does map[string]behavior
		bar  []int // a group not to be asked again
		cut  int
		kept []bool
		err  string
	}{
		"all fall together":             {map[string]behavior{"TestC": follows}, nil, 0, []bool{true, true, true, true}, ""},
		"two fall, and not beside all":  {map[string]behavior{"TestD": pairs}, nil, 0, []bool{true, true, true, true}, ""},
		"all pass together":             {nil, nil, 0, []bool{true, true, false, false}, ""},
		"all fell together, not always": {nil, []int{0, 1, 2, 3}, 0, []bool{true, true, true, true}, ""},
		"they cannot run":               {nil, nil, 1, []bool{true, true, false, false}, "cut"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: A and B proved it, and turned out not to every time.
			b := &binary{does: map[string]map[string]behavior{"1": tc.does}, cut: tc.cut}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			if tc.cut > 0 {
				b.runs = append(b.runs, "an earlier one")
			}
			// C and D fell once, before.
			p.Journal.note(1, []int{2, 3}, Ending{Exit: 1})
			f := &x.Faults[0]
			f.Killers, f.Proof = []int{0}, &Proof{Test: several, Together: []int{0, 1}}
			c := newChoice(m, p, x, []bool{true, true, false, false})
			c.bar(1, []int{0, 1})
			if tc.bar != nil {
				c.bar(1, tc.bar)
			}

			// Act
			err := c.dropFallen(context.Background(), nil)

			// Assert
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || f.Proof == nil {
					t.Fatalf("ended with %v, proved by %+v", err, f.Proof)
				}
				return
			}
			if err != nil || f.Proof != nil || !f.Unrepeated || !slices.Equal(c.keep, tc.kept) {
				t.Fatalf("fault %+v proved by %+v (%v), keeping %v", f, f.Proof, err, c.keep)
			}
		})
	}
}

// A TABLE THAT TURNS WHOLE FOR ONE FAULT has the others it shares asked again.
func TestTablesSharingTwoFaultsAreAskedAsTheyWillStand(t *testing.T) {
	// Arrange: A and B catch fault 1 by a row of A's that would go, and C and B
	// catch fault 2, narrowed or whole both, not by B whole beside C narrowed.
	// Each table alone catches one of faults 3 to 5 by its first row.
	r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}, "TestB": {"TestB/a", "TestB/b"}, "TestC": {"TestC/a", "TestC/b"}}}
	r.lines = lined(r.rows)
	has := func(ran []string, row string) bool { return slices.Contains(ran, row) }
	r.under = func(id int, ran []string) ([]string, Ending) {
		switch {
		case id == 1 && has(ran, "TestA/b") && has(ran, "TestB/a"), id == 4:
			return []string{"TestB/a"}, Ending{}
		case id == 2 && has(ran, "TestB/a") && has(ran, "TestB/b") == has(ran, "TestC/b"), id == 5:
			return []string{"TestC/a"}, Ending{}
		case id == 3:
			return []string{"TestA/a"}, Ending{}
		}
		return nil, Ending{}
	}
	m, p, x := tabled(t, r, 6, "TestA", "TestB", "TestC")
	blind(p, 6)
	x.Faults[5].Killers = nil
	x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}, Leaves: []string{"TestB/a"}}
	x.Faults[1].Proof = &Proof{Test: several, Together: []int{1, 2}, Leaves: []string{"TestC/a"}}
	for i, leaf := range []string{"TestA/a", "TestB/a", "TestC/a"} {
		x.Faults[2+i].Proof = &Proof{Test: i, Leaves: []string{leaf}}
	}

	// Act
	err := newChoice(m, p, x, []bool{true, true, true}).narrow(context.Background())

	// Assert
	const lost = "the rows the kept tests need do not together catch "
	for i, want := range []string{"a.go:1:0:negate", "a.go:1:0:negate", "a.go:2:0:negate"} {
		if got := x.Tests[i].Rows; err != nil || got.Whole != lost+want || len(got.Gone) != 0 {
			t.Errorf("%s: rows %+v (%v), want them whole for %s", x.Tests[i].Name, got, err, want)
		}
	}
}

// AN UNSTEADY TEST'S COMPANY catches the fault as often narrowed as whole.
func TestAnUnsteadyTablesCompanyRepeatsItsCatch(t *testing.T) {
	// Arrange: the narrowed tests catch the fault as often as steady ones must,
	// and no more.
	runs := 0
	r := &rowed{traces: -1, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}}}
	r.lines = lined(r.rows)
	r.under = func(id int, ran []string) ([]string, Ending) {
		if id == 1 {
			if runs++; runs <= 2 {
				return []string{"TestA/a"}, Ending{}
			}
		}
		return nil, Ending{}
	}
	m, p, x := tabled(t, r, 2, "TestA", "TestB")
	blind(p, 2)
	x.Faults[1].Killers = nil
	x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}, Leaves: []string{"TestA/a"}}
	c := newChoice(m, p, x, []bool{true, true})
	c.slips[1] = maxSlips

	// Act
	err := c.narrow(context.Background())

	// Assert
	if got := x.Tests[0].Rows; err != nil || got.Whole == "" || runs != 3 {
		t.Fatalf("rows %+v (%v) after %d runs", got, err, runs)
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
				caught, err := c.rowsCatch(context.Background(), p, &table{rows: []string{"TestA/a", "TestA/b"}, kept: []string{"TestA/a"}}, &x.Faults[0])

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
		rowsErr error
		without error
		want    string
	}{
		{"the whole test", 0, nil, nil, "cut"},
		{"a row alone", 1, nil, nil, "cut"},
		{"the rows left", 3, nil, nil, "cut"},
		{"their source", -1, errors.New("no such file"), nil, "no such file"},
		{"the build without them", -1, nil, errors.New("no compiler"), "no compiler"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := &rowed{traces: tc.traces, rowsErr: tc.rowsErr, buildErr: tc.without, rows: map[string][]string{"TestA": {"TestA/a", "TestA/b"}}, lines: map[string]int{"TestA/a": 1, "TestA/b": 1}, under: failsIn(map[int][]string{1: {"TestA/a"}})}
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
