package measure

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"zettel/testrun/internal/redundancy"
)

// Tables is a Runner whose tests hold rows: parts with names of their own, as
// their leaves have, that can be deleted apart from each other.
type Tables interface {
	Runner
	// TraceRows runs the named rows of the test, or all of it where none is
	// named, with no fault active, and names the rows it then has.
	TraceRows(ctx context.Context, test string, rows []string) (Traced, []string, error)
	// Rows are the lines each of the test's rows takes, of those that can be
	// deleted.
	Rows(test *Candidate, rows []string) (map[string]int, error)
	// Without is the package with the rows gone names, by test, deleted, and
	// why each test that does not build so has all of its rows after all.
	Without(ctx context.Context, gone map[string][]string) (Tables, map[string]string, error)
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
	// lines are those of each row that can go.
	lines map[string]int
	// reached is each row's own.
	reached []redundancy.IndexSet
	// faults (by index into the matrix's) are those it is the proof of.
	faults []int
	// shared are those it is the proof of together with others.
	shared []int
	// kept and gone are the rows it is narrowed to and those it loses.
	kept, gone []string
	whole      string
}

func (t *table) narrowed() bool { return t.whole == "" && len(t.gone) > 0 }

// narrow finds the rows each kept test can do without. What a test must catch
// is what the proof gave to it, and a fault has one proof, so no table's rows
// depend on another's, but for the faults only several catch together: those are
// proved again by all of them, as narrowed (proveShared).
//
// Which rows to try is a guess, from what each does when the others are left
// out of a run: the test may still build something for those, or go by them.
// So the rows are really deleted, all of them at once, and each test must then
// be seen to do all it is kept for: pass, hold the rows it should, reach what
// no other kept test does, and catch each of its faults. One that does not
// keeps every row.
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
		if t.narrowed() {
			r.Gone = t.gone
			for _, row := range t.gone {
				r.Lines += t.lines[row]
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
		if f.Proof != nil && slices.Contains(f.Proof.tests(), i) {
			if f.Proof.Test == several {
				t.shared = append(t.shared, n)
			} else {
				t.faults = append(t.faults, n)
			}
			continue
		}
		// Nothing caught the fault for sure, and it may be what this test does.
		if f.Proof == nil && (slices.Contains(f.catchers(), i) || slices.Contains(f.Unrun, i) || c.barred[catch{f.ID, i}]) {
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
	if t.lines, err = a.Rows(test, rows); err != nil {
		return nil, err
	}
	if len(t.lines) == 0 {
		t.whole = "none of its rows stands in its body by name"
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

// own are the package's own faults (id-1), whose lines must all be reached.
func (c *choice) own() []int {
	var own []int
	for _, f := range c.x.Faults {
		if f.Pkg == c.p.Name {
			own = append(own, f.ID-1)
		}
	}
	return own
}

// reaching counts the kept tests that reach each fault.
func (c *choice) reaching() []int {
	out := make([]int, len(c.m.Faults))
	for t, k := range c.keep {
		if r := c.p.Tests[t].Reached; k && r != nil {
			for f := range out {
				if r.Has(f) {
					out[f]++
				}
			}
		}
	}
	return out
}

// pickRows guesses each table's rows: one that failed under each of its faults,
// one that reaches each fault no other kept test, as narrowed so far, does, and
// each that cannot go.
func (c *choice) pickRows(all []*table) {
	own, reaching := c.own(), c.reaching()
	for _, t := range all {
		if t.whole != "" {
			continue
		}
		// Any row stands for what the test does outside them.
		every := make([]int, len(t.rows))
		weights := make([]redundancy.CoverTest, len(t.rows))
		needs := [][]int{every}
		for i, row := range t.rows {
			every[i], weights[i] = i, redundancy.CoverTest{Weight: float64(max(1, t.lines[row]))}
			if _, ok := t.lines[row]; !ok {
				needs = append(needs, []int{i})
			}
		}
		for _, f := range slices.Concat(t.faults, t.shared) {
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
			if len(rows) > 0 {
				needs = append(needs, rows)
			}
		}
		covers := redundancy.NewIndexSet(len(c.m.Faults))
		for i, k := range redundancy.Cover(weights, needs) {
			if k {
				t.kept = append(t.kept, t.rows[i])
				covers.Union(t.reached[i])
			} else {
				t.gone = append(t.gone, t.rows[i])
			}
		}
		if len(t.gone) == 0 {
			continue
		}
		for _, f := range own {
			if c.p.Tests[t.test].Reached.Has(f) && !covers.Has(f) {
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

// proveRows deletes the rows and keeps a table whole that does not do so all
// it did with them.
func (c *choice) proveRows(ctx context.Context, a Tables, all []*table) error {
	gone := map[string][]string{}
	for _, t := range all {
		if t.narrowed() {
			gone[c.p.Tests[t.test].Name] = t.gone
		}
	}
	if len(gone) == 0 {
		return nil
	}
	without, why, err := a.Without(ctx, gone)
	if err != nil {
		return err
	}
	left := slices.DeleteFunc(slices.Clone(all), func(t *table) bool {
		t.whole = cmp.Or(t.whole, why[c.p.Tests[t.test].Name])
		return !t.narrowed()
	})
	built := map[int]bool{}
	for _, t := range left {
		built[t.test] = true
	}
	reached := make([]redundancy.IndexSet, len(left))
	if err := c.m.Each(ctx, len(left), c.p.Name+": the narrowed tests with nothing broken", func(ctx context.Context, n int) error {
		t := left[n]
		traced, rows, err := without.TraceRows(ctx, c.p.Tests[t.test].Name, nil)
		if err != nil {
			return err
		}
		reached[n] = traced.Reached
		if traced.Unmeasured != "" {
			t.whole = "without the rows it does not need, " + traced.Unmeasured
		} else if !slices.Equal(rows, t.kept) {
			t.whole = "deleting the rows it does not need changes what others it has"
		}
		return nil
	}); err != nil {
		return err
	}
	c.reach(left, reached)
	type trial struct {
		t *table
		f *FaultResult
	}
	var trials []trial
	for _, t := range left {
		if t.whole != "" {
			continue
		}
		for _, f := range t.faults {
			trials = append(trials, trial{t, &c.x.Faults[f]})
		}
	}
	p := *c.p
	p.Runner = without
	var mu sync.Mutex
	if err := c.m.Each(ctx, len(trials), c.p.Name+": proving the narrowed tests catch what they are kept for", func(ctx context.Context, n int) error {
		t, f := trials[n].t, trials[n].f
		mu.Lock()
		over := t.whole != ""
		mu.Unlock()
		if over {
			return nil
		}
		caught, err := c.rowsCatch(ctx, &p, t, f)
		if err != nil || caught {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		t.whole = "the rows it needs do not catch " + f.Key()
		return nil
	}); err != nil {
		return err
	}
	return c.proveShared(ctx, a, without, built, left)
}

// dropFallen voids each proof by several tests that no longer stands, and keeps
// what may catch its fault, every row included: those of the proof, and all the
// tests it changes where they fall together, or else each group that does.
func (c *choice) dropFallen(ctx context.Context, all []*table) error {
	var fallen []*FaultResult
	for i := range c.x.Faults {
		if f := &c.x.Faults[i]; f.Proof != nil && f.Proof.Test == several && !c.stands(f) {
			fallen = append(fallen, f)
		}
	}
	if err := c.m.Each(ctx, len(fallen), c.p.Name+": all the tests together, under the faults whose proof fell", func(ctx context.Context, n int) error {
		f := fallen[n]
		c.mayFail(f.ID, f.Proof.Together)
		kept, gone, _ := c.changed(f)
		tests := slices.Concat(kept, gone)
		if c.isUnsure(f.ID, tests) {
			c.mayFail(f.ID, tests)
			return nil
		}
		e, err := c.m.inOne(ctx, c.second, f.ID, tests, 0)
		if err != nil {
			return err
		}
		if e.fell() {
			c.mayFail(f.ID, tests)
			return nil
		}
		return c.askGroups(ctx, f, false)
	}); err != nil {
		return err
	}
	for _, f := range fallen {
		c.drop(f)
		c.keepSuspects(f)
		for _, t := range all {
			if c.suspects[t.test] || slices.Contains(f.catchers(), t.test) || slices.Contains(f.Unrun, t.test) {
				t.whole = cmp.Or(t.whole, onSuspicion)
			}
		}
	}
	return nil
}

// proveShared proves again each fault only several tests catch together, by
// those tests as narrowed. One they no longer catch keeps every row of each of
// them, and so they are again what caught it.
//
// THEY ARE ASKED AS THEY WILL STAND: a table that turned whole since the build
// has its rows in another, and one that turns whole here has each fault it
// shares asked again. Each round but the last leaves one table more whole.
//
// built are the tests without's binary holds narrowed.
func (c *choice) proveShared(ctx context.Context, a, without Tables, built map[int]bool, all []*table) error {
	proved := map[int]string{} // by fault, the narrowed tests it was proved with
	for {
		if err := c.dropFallen(ctx, all); err != nil {
			return err
		}
		gone, narrowed := map[string][]string{}, map[int]*table{}
		for _, t := range all {
			if t.narrowed() {
				gone[c.p.Tests[t.test].Name], narrowed[t.test] = t.gone, t
			}
		}
		var ask []int
		by := map[int][]int{} // the narrowed tests of each asked
		for i, f := range c.x.Faults {
			if f.Proof == nil || f.Proof.Test != several {
				continue
			}
			by[i] = slices.DeleteFunc(slices.Clone(f.Proof.Together), func(t int) bool { return narrowed[t] == nil })
			if len(by[i]) > 0 && proved[i] != JoinIDs(by[i]) {
				ask = append(ask, i)
			}
		}
		if len(ask) == 0 {
			return nil
		}
		if len(built) != len(narrowed) {
			next, why, err := a.Without(ctx, gone)
			if err != nil {
				return err
			}
			without, built = next, map[int]bool{}
			for t, table := range narrowed {
				if table.whole = why[c.p.Tests[t].Name]; table.whole == "" {
					built[t] = true
				}
			}
			if len(built) != len(narrowed) {
				continue
			}
		}
		p := *c.p
		p.Runner = without
		again, doubt := make([]*Proof, len(ask)), make([]bool, len(ask))
		if err := c.m.Each(ctx, len(ask), c.p.Name+": proving the narrowed tests catch together what none does alone", func(ctx context.Context, n int) (err error) {
			f := &c.x.Faults[ask[n]]
			times := 2
			if c.unsteady(f.Proof) {
				times += repeats
			}
			var falls int
			if again[n], falls, err = c.jointly(ctx, &p, f, f.Proof.Together, times); err != nil || falls < times || again[n] != nil {
				return err
			}
			// They caught it and that is no proof, so something else fells them.
			// The whole tests may know it too.
			whole, _, err := c.jointly(ctx, c.second, f, f.Proof.Together, 2)
			doubt[n] = whole == nil
			return err
		}); err != nil {
			return err
		}
		for n, i := range ask {
			if again[n] != nil {
				proved[i] = JoinIDs(by[i])
				continue
			}
			if doubt[n] {
				c.bar(c.x.Faults[i].ID, c.x.Faults[i].Proof.Together)
			}
			for _, t := range by[i] {
				narrowed[t].whole = cmp.Or(narrowed[t].whole, "the rows the kept tests need do not together catch "+c.x.Faults[i].Key())
			}
		}
	}
}

// reach keeps each table whole that, narrowed to reach what reached says, is
// missed: what it no longer reaches, no other kept test does. They give up
// one after another, so that of two that both reach a line one stays. One that
// turns whole later only reaches more.
func (c *choice) reach(left []*table, reached []redundancy.IndexSet) {
	own, reaching := c.own(), c.reaching()
	for n, t := range left {
		if t.whole != "" {
			continue
		}
		var lost []int
		for _, f := range own {
			if !c.p.Tests[t.test].Reached.Has(f) || reached[n].Has(f) {
				continue
			}
			if reaching[f] == 1 {
				t.whole = "without the rows it does not need, no kept test reaches " + c.m.Faults[f].Key()
				break
			}
			lost = append(lost, f)
		}
		if t.whole != "" {
			continue
		}
		for _, f := range lost {
			reaching[f]--
		}
	}
}

// rowsCatch says t, narrowed in p, catches f as the whole test was proved to.
// One such catch may be load's where no row was seen to fail before, and a
// test that failed to repeat others must repeat it as often as its proof did.
func (c *choice) rowsCatch(ctx context.Context, p *Pack, t *table, f *FaultResult) (bool, error) {
	times := 1
	if len(t.failing(f.Proof.Leaves)) == 0 {
		times++
	}
	if c.slips[t.test] >= maxSlips {
		times += repeats
	}
	for range times {
		one, err := c.m.alone(ctx, p, f.ID, t.test, f.Proof.Hang)
		if err != nil || !one.catches || one.refused && !f.Proof.Weak {
			return false, err
		}
	}
	return true, nil
}
