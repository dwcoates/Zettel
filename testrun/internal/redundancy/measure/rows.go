package measure

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"zettel/testrun/internal/redundancy"
)

// Tables is a Runner whose tests hold rows that run apart from each other. A
// row goes by the name of its leaf, and Run and Process take rows of one test
// in place of tests.
type Tables interface {
	Runner
	// TraceRows runs the named rows of the test, or all of it where none is
	// named, with no fault active, and names the rows that ran.
	TraceRows(ctx context.Context, test string, rows []string) (Traced, []string, error)
	// Rows says how the test holds those rows.
	Rows(test *Candidate, rows []string) (Rows, error)
}

// Rows is how a test holds its rows. A row left out of a run is still in the
// test's source, so whatever the test does for it outside the row itself runs
// all the same, and only the source can say that it does nothing.
type Rows struct {
	// Whole says why no row may be judged, "" for no reason.
	Whole string
	// Lines are the lines each row takes, and Stays the rows the test runs
	// something for even where they are left out.
	Lines map[string]int
	Stays map[string]bool
}

// RowResult is what became of a kept test's rows.
type RowResult struct {
	Total int
	// Gone are the rows it can do without, and Lines the lines they take.
	Gone  []string `json:",omitempty"`
	Lines int      `json:",omitempty"`
	// Whole says why it keeps every row whatever they catch, "" for no reason.
	Whole string `json:",omitempty"`
}

// table is a kept test being narrowed to the rows it needs.
type table struct {
	test int
	rows []string
	held Rows
	// reached is each row's own.
	reached []redundancy.IndexSet
	// faults (by index into the matrix's) are those it is the proof of.
	faults []int
	// kept are the rows it is narrowed to, and covers what they reach.
	kept   []string
	covers redundancy.IndexSet
	whole  string
}

// narrow finds the rows each kept test can do without. What a test must catch
// is what the proof gave to it, and a fault has one proof, so no table's rows
// depend on another's. A narrowed test must then be seen to do all it is kept
// for with those rows alone: pass, reach what no other kept test does, and
// catch each of its faults. One that does not keeps every row.
func (c *choice) narrow(ctx context.Context) error {
	a, ok := c.p.Runner.(Tables)
	if !ok {
		return nil
	}
	c.x.Narrowed = true
	var tests []int
	for t := range c.keep {
		if c.keep[t] && c.x.Tests[t].Pinned == "" {
			tests = append(tests, t)
		}
	}
	all := make([]*table, len(tests))
	if err := c.m.Each(ctx, len(tests), c.p.Name+": tracing the rows of the kept tests", func(ctx context.Context, n int) (err error) {
		all[n], err = c.table(ctx, a, tests[n])
		return err
	}); err != nil {
		return err
	}
	all = slices.DeleteFunc(all, func(t *table) bool { return len(t.rows) < 2 })
	c.pickRows(all)
	if err := c.proveRows(ctx, a, all); err != nil {
		return err
	}
	for _, t := range all {
		r := &RowResult{Total: len(t.rows), Whole: t.whole}
		if t.whole == "" {
			for _, row := range t.rows {
				if !slices.Contains(t.kept, row) {
					r.Gone = append(r.Gone, row)
					r.Lines += t.held.Lines[row]
				}
			}
		}
		c.x.Tests[t.test].Rows = r
	}
	return nil
}

// table is test i with what each of its rows does alone.
func (c *choice) table(ctx context.Context, a Tables, i int) (*table, error) {
	t, test := &table{test: i}, c.p.Tests[i]
	traced, rows, err := a.TraceRows(ctx, test.Name, nil)
	if err != nil || len(rows) < 2 {
		return t, err
	}
	t.rows = rows
	for n, f := range c.x.Faults {
		if f.Proof != nil && f.Proof.Test == i {
			t.faults = append(t.faults, n)
			continue
		}
		// Nothing caught the fault for sure, and it may be what this test does.
		if f.Proof == nil && (slices.Contains(f.catchers(), i) || slices.Contains(f.Unrun, i)) {
			t.whole = onSuspicion
		}
	}
	if c.suspects[i] {
		t.whole = onSuspicion
	}
	if traced.Unmeasured != "" {
		t.whole = traced.Unmeasured
	}
	if t.whole != "" {
		return t, nil
	}
	if t.held, err = a.Rows(test, rows); err != nil {
		return nil, err
	}
	if t.whole = t.held.Whole; t.whole != "" {
		return t, nil
	}
	for _, row := range rows {
		traced, _, err := a.TraceRows(ctx, test.Name, []string{row})
		if err != nil {
			return nil, err
		}
		if traced.Unmeasured != "" {
			t.whole = fmt.Sprintf("its row %s says nothing alone: %s", row, traced.Unmeasured)
			return t, nil
		}
		t.reached = append(t.reached, traced.Reached)
	}
	return t, nil
}

// onSuspicion is why a test kept for a fault nobody saw it catch alone keeps
// its rows: nothing says which of them it was.
const onSuspicion = "it is kept for a fault it was not seen to catch alone"

// pickRows picks each table's rows: one that failed under each of its faults,
// and one that reaches each fault no other kept test, as narrowed so far, does.
func (c *choice) pickRows(all []*table) {
	n := len(c.m.Faults)
	reaching := make([]int, n)
	var own []int // the package's own faults, whose lines must all be reached
	for _, f := range c.x.Faults {
		if f.Pkg != c.p.Name {
			continue
		}
		own = append(own, f.ID-1)
		for t, k := range c.keep {
			if r := c.p.Tests[t].Reached; k && r != nil && r.Has(f.ID-1) {
				reaching[f.ID-1]++
			}
		}
	}
	for _, t := range all {
		if t.whole != "" {
			continue
		}
		// Any row stands for what the test does outside them.
		every := make([]int, len(t.rows))
		weights := make([]redundancy.CoverTest, len(t.rows))
		for i, row := range t.rows {
			every[i], weights[i] = i, redundancy.CoverTest{Weight: float64(max(1, t.held.Lines[row]))}
		}
		needs := [][]int{every}
		for i, row := range t.rows {
			if t.held.Stays[row] {
				needs = append(needs, []int{i})
			}
		}
		for _, f := range t.faults {
			if rows := t.failing(c.x.Faults[f].Proof.Leaves); len(rows) > 0 {
				needs = append(needs, rows)
			}
		}
		for _, f := range own {
			if reaching[f] != 1 || !c.p.Tests[t.test].Reached.Has(f) {
				continue
			}
			var rows []int
			for i, r := range t.reached {
				if r.Has(f) {
					rows = append(rows, i)
				}
			}
			if len(rows) == 0 {
				t.whole = "no row of it alone reaches all that it does"
				break
			}
			needs = append(needs, rows)
		}
		if t.whole != "" {
			continue
		}
		t.covers = redundancy.NewIndexSet(n)
		for i, k := range redundancy.Cover(weights, needs) {
			if k {
				t.kept = append(t.kept, t.rows[i])
				t.covers.Union(t.reached[i])
			}
		}
		if len(t.kept) == len(t.rows) {
			continue
		}
		for _, f := range own {
			if c.p.Tests[t.test].Reached.Has(f) && !t.covers.Has(f) {
				reaching[f]--
			}
		}
	}
}

// failing are the rows the leaves belong to, by index. A leaf that is the test
// itself belongs to none.
func (t *table) failing(leaves []string) []int {
	var out []int
	for i, row := range t.rows {
		if slices.ContainsFunc(leaves, func(l string) bool { return l == row || strings.HasPrefix(l, row+"/") }) {
			out = append(out, i)
		}
	}
	return out
}

// proveRows runs each narrowed table with no fault, then under each of its
// faults, and keeps it whole where that does not do all the whole test did.
func (c *choice) proveRows(ctx context.Context, a Tables, all []*table) error {
	narrowed := slices.DeleteFunc(slices.Clone(all), func(t *table) bool { return t.whole != "" || len(t.kept) == len(t.rows) })
	if err := c.m.Each(ctx, len(narrowed), c.p.Name+": the narrowed tests with nothing broken", func(ctx context.Context, n int) error {
		t := narrowed[n]
		traced, _, err := a.TraceRows(ctx, c.p.Tests[t.test].Name, t.kept)
		if err != nil {
			return err
		}
		if traced.Unmeasured != "" || !t.covers.Within(traced.Reached) {
			t.whole = "the rows it needs do not do together what each does alone"
		}
		return nil
	}); err != nil {
		return err
	}
	type trial struct {
		t *table
		f *FaultResult
	}
	var trials []trial
	for _, t := range narrowed {
		if t.whole != "" {
			continue
		}
		for _, f := range t.faults {
			trials = append(trials, trial{t, &c.x.Faults[f]})
		}
	}
	var mu sync.Mutex
	return c.m.Each(ctx, len(trials), c.p.Name+": proving the narrowed tests catch what they are kept for", func(ctx context.Context, n int) error {
		t, f := trials[n].t, trials[n].f
		mu.Lock()
		over := t.whole != ""
		mu.Unlock()
		if over {
			return nil
		}
		caught, err := c.rowsCatch(ctx, t, f)
		if err != nil || caught {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		t.whole = "the rows it needs do not catch " + f.Key()
		return nil
	})
}

// rowsCatch says t's kept rows alone catch f as the whole test was proved to.
// One such catch may be load's where no row was seen to fail before, and a
// test that failed to repeat others must repeat it as often as its proof did.
func (c *choice) rowsCatch(ctx context.Context, t *table, f *FaultResult) (bool, error) {
	patience := time.Duration(1)
	if f.Proof.Hang {
		patience = hangPatience
	}
	times := 1
	if len(t.failing(f.Proof.Leaves)) == 0 {
		times++
	}
	if c.slips[t.test] >= maxSlips {
		times += repeats
	}
	for range times {
		e, err := c.m.runFaulted(ctx, c.p, []int{f.ID}, t.kept, patience*(3*c.p.Tests[t.test].Cost+StartSlack))
		if err != nil {
			return false, err
		}
		fails := len(e.Failed) > 0 || e.Exit != 0 && !e.Stalled
		if !(fails || f.Proof.Hang && e.Stalled) || e.Refused && !f.Proof.Weak {
			return false, nil
		}
	}
	return true, nil
}
