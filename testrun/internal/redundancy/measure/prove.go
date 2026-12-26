package measure

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"zettel/testrun/internal/redundancy"
)

// choice is a kept set being proved. The search for killers stops at the
// first, so what it knows of a fault may be one test that failed for another
// reason: load, a test before it in the same process, chance. So every caught
// fault must be caught again by one kept test alone, and one that is not
// brings back a test that does catch it.
//
// A test that fails at times whatever is broken could still pass for one that
// catches many faults, and take the place of those that do. So each test a
// proof names is run once under a fault it does not reach, where only a test
// of that kind fails; and one whose catches did not all repeat must repeat
// each it is left with thrice more.
//
// A fault no test catches alone may still be caught by the kept tests in one
// process, as the merge gate runs them (jointly). That is asked once every
// fault one test catches has its proof, so of all the tests those keep. THE
// PROOF NAMES EACH TEST IT RESTS ON, AND A KEPT TEST NEVER GOES, so what is
// kept later takes nothing from it; one of them found to fail for no fault's
// sake does, and the fault is then proved again without that test.
type choice struct {
	m    *Measurer
	p    *Pack
	x    *Matrix
	mu   sync.Mutex // guards what follows, and the tests' PutBack
	keep []bool
	// slips counts each test's catches that did not repeat alone.
	slips map[int]int
	// noisy are the tests that failed under a fault they do not reach, and
	// barred the faults (by id) a test turned out not to catch every time.
	noisy  map[int]bool
	barred map[catch]bool
	// suspects are the tests kept because they may be what a fault failed,
	// though none was seen to catch it alone.
	suspects map[int]bool
}

// catch is a test failing under a fault.
type catch struct{ fault, test int }

const (
	// maxSlips is how many catches a test may fail to repeat before each it
	// proves is repeated again: one is load's, two are its own.
	maxSlips = 2
	// repeats is how many times again.
	repeats = 3
)

func newChoice(m *Measurer, p *Pack, x *Matrix, keep []bool) *choice {
	return &choice{m: m, p: p, x: x, keep: keep, slips: map[int]int{}, noisy: map[int]bool{}, barred: map[catch]bool{}, suspects: map[int]bool{}}
}

// trusted are the tests whose failing under fault id still means anything.
func (c *choice) trusted(id int, tests []int) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(tests), func(t int) bool { return c.noisy[t] || c.barred[catch{id, t}] })
}

// changedBy are the tests in whose traced run fault id changed something.
func changedBy(p *Pack, id int) map[int]bool {
	out := map[int]bool{}
	for t, c := range p.Tests {
		if c.Changed != nil && c.Changed.Has(id-1) {
			out[t] = true
		}
	}
	return out
}

// union is what a or b holds, in order, nil for nothing.
func union(a, b []int) []int {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

func (c *choice) split(tests []int) (kept, gone []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range tests {
		if c.keep[t] {
			kept = append(kept, t)
		} else {
			gone = append(gone, t)
		}
	}
	sortByCost(c.p, kept)
	sortByCost(c.p, gone)
	return kept, gone
}

func (c *choice) putBack(t int, f *FaultResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.keep[t] {
		c.keep[t] = true
		c.x.Tests[t].PutBack = f.Key()
	}
}

// suspect keeps t for f, which it may fail under only beside other tests.
func (c *choice) suspect(t int, f *FaultResult) {
	c.putBack(t, f)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suspects[t] = true
}

func (c *choice) slip(t int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slips[t]++
}

func (c *choice) proveAll(ctx context.Context) error {
	var caught, hidden []int
	for i, f := range c.x.Faults {
		switch {
		case len(f.catchers()) > 0:
			caught = append(caught, i)
		case f.Grouped:
			hidden = append(hidden, i)
		}
	}
	if err := c.proveEach(ctx, caught, "proving the kept tests catch every caught fault"); err != nil {
		return err
	}
	// A fault cleared only in a group may have been hidden by another of it:
	// dealt again, against the tests that would go.
	gone := map[int][]int{}
	hidden = slices.DeleteFunc(hidden, func(i int) bool {
		var tests []int
		for t := range changedBy(c.p, c.x.Faults[i].ID) {
			tests = append(tests, t)
		}
		_, gone[i] = c.split(tests)
		return len(gone[i]) == 0
	})
	var mu sync.Mutex
	var found []int
	err := c.m.grouped(ctx, c.p, c.x, deal(c.x, hidden, manyFaults, 1), c.p.Name+": the faults nothing caught, against the tests that would go",
		func(i int) []int { return gone[i] },
		func(i int, v verdict, alone bool) {
			f := &c.x.Faults[i]
			// What the search learnt nothing of stays so: these are others.
			f.Grouped, f.Unrun = !alone, union(f.Unrun, v.unrun)
			// A test the fault never let run may be the one that catches it.
			// It stays whatever the kept tests catch together: nothing is known
			// of it, where one hidden beside a catch is only not to blame.
			for _, t := range v.unrun {
				c.suspect(t, f)
			}
			switch {
			case len(v.killers) > 0:
				f.Status, f.Killers = Killed, slices.Sorted(maps.Keys(v.killers))
			case len(v.hung) > 0:
				f.Status, f.Hung = Hung, v.hung
			default:
				return
			}
			mu.Lock()
			defer mu.Unlock()
			found = append(found, i)
		})
	if err != nil {
		return err
	}
	slices.Sort(found)
	if err := c.proveEach(ctx, found, "proving what that found"); err != nil {
		return err
	}
	return c.steady(ctx)
}

// proveEach proves each of the faults, by index: by one test where one catches
// it alone, else by the kept tests together. Where neither does, a test that
// was seen to catch it stays, and each that may only beside others.
func (c *choice) proveEach(ctx context.Context, faults []int, what string) error {
	beside := make([]map[int]bool, len(faults))
	if err := c.m.Each(ctx, len(faults), c.p.Name+": "+what, func(ctx context.Context, n int) (err error) {
		beside[n], err = c.prove(ctx, &c.x.Faults[faults[n]])
		return err
	}); err != nil {
		return err
	}
	var open []int
	for n, b := range beside {
		if b != nil {
			open = append(open, n)
		}
	}
	// Nothing is put back while these run, so each asks the same kept set.
	if err := c.m.Each(ctx, len(open), c.p.Name+": the kept tests together, under the faults none catches alone", func(ctx context.Context, n int) (err error) {
		f := &c.x.Faults[faults[open[n]]]
		var tests []int
		for t := range changedBy(c.p, f.ID) {
			tests = append(tests, t)
		}
		kept, _ := c.split(c.trusted(f.ID, tests))
		f.Proof, err = c.jointly(ctx, c.p, f, kept, 2)
		return err
	}); err != nil {
		return err
	}
	for _, n := range open {
		if f := &c.x.Faults[faults[n]]; f.Proof == nil {
			c.keepSuspects(f, beside[n])
		}
	}
	return nil
}

// keepSuspects keeps what may catch f, which nothing was seen to catch again:
// a test that did once, trusted or not, and each that may fail it only together
// with others.
func (c *choice) keepSuspects(f *FaultResult, beside map[int]bool) {
	f.Unrepeated = true
	if kept, gone := c.split(f.catchers()); len(kept) == 0 {
		c.putBack(gone[0], f)
	}
	for t := range beside {
		c.suspect(t, f)
	}
}

// jointly proves f by the tests together, in one process of p as the merge gate
// runs them. That process must fail or stall so many times, never refused
// anything by the fence, and must pass where nothing any of them reaches is
// broken: tests that fail beside each other whatever is broken would catch
// every fault. Where no fault is left to show that, they prove nothing.
func (c *choice) jointly(ctx context.Context, p *Pack, f *FaultResult, tests []int, times int) (*Proof, error) {
	nothing := slices.IndexFunc(c.m.Faults, func(g redundancy.Fault) bool {
		return !slices.ContainsFunc(tests, func(t int) bool { return p.Tests[t].Reached.Has(g.ID - 1) })
	})
	// One test alone was asked already.
	if len(tests) < 2 || nothing < 0 || len(c.trusted(f.ID, []int{several})) == 0 {
		return nil, nil
	}
	proof := &Proof{Test: several, Together: slices.Sorted(slices.Values(tests))}
	for range times {
		e, err := c.m.inOne(ctx, p, f.ID, proof.Together)
		if err != nil || !e.fell() || e.Refused {
			return nil, err
		}
		proof.Leaves = slices.Sorted(slices.Values(slices.Concat(append(slices.Collect(maps.Values(e.Failed)), e.TimedOut)...)))
	}
	e, err := c.m.inOne(ctx, p, c.m.Faults[nothing].ID, proof.Together)
	if err != nil || e.fell() || len(e.Left) > 0 {
		return nil, err
	}
	return proof, nil
}

// inOne runs the tests under the fault in one process, whose end it answers as
// it came. A hang takes the longer bound it must for one test alone.
func (m *Measurer) inOne(ctx context.Context, p *Pack, id int, tests []int) (Ending, error) {
	names := make([]string, len(tests))
	var cost time.Duration
	for i, t := range tests {
		names[i] = p.Tests[t].Name
		cost += p.Tests[t].Cost
	}
	return m.runFaulted(ctx, p, []int{id}, names, hangPatience*(3*cost+StartSlack))
}

// fell says the process failed or never ended, by any of its tests or by none:
// either fails the merge gate.
func (e Ending) fell() bool { return e.Exit != 0 || e.Stalled || len(e.Failed) > 0 }

// steady voids every proof by a test that fails for no fault's sake, and
// proves those faults again by others, until none is left. Each round bars a
// catch or a test, so it ends.
func (c *choice) steady(ctx context.Context) error {
	checked, held := map[int]bool{}, map[catch]bool{}
	for {
		var provers []int
		for _, f := range c.x.Faults {
			if f.Proof == nil {
				continue
			}
			for _, t := range f.Proof.tests() {
				if !checked[t] {
					checked[t] = true
					provers = append(provers, t)
				}
			}
		}
		if err := c.m.Each(ctx, len(provers), c.p.Name+": the proving tests under a fault they do not reach", func(ctx context.Context, n int) error {
			return c.control(ctx, provers[n])
		}); err != nil {
			return err
		}
		var doubtful []int
		for i, f := range c.x.Faults {
			if f.Proof == nil || !c.stands(&f) || !c.unsteady(f.Proof) || held[catch{f.ID, f.Proof.Test}] {
				continue
			}
			held[catch{f.ID, f.Proof.Test}] = true
			doubtful = append(doubtful, i)
		}
		if err := c.m.Each(ctx, len(doubtful), c.p.Name+": repeating what unsteady tests catch", func(ctx context.Context, n int) error {
			return c.repeat(ctx, &c.x.Faults[doubtful[n]])
		}); err != nil {
			return err
		}
		var void []int
		for i := range c.x.Faults {
			f := &c.x.Faults[i]
			if f.Proof != nil && !c.stands(f) {
				// Others may prove it together again, and repeat it themselves.
				delete(held, catch{f.ID, f.Proof.Test})
				f.Proof = nil
				void = append(void, i)
			}
		}
		if len(void) == 0 {
			return nil
		}
		if err := c.proveEach(ctx, void, "proving again what those tests stood for"); err != nil {
			return err
		}
	}
}

// stands says every test f's proof rests on still means something by failing.
func (c *choice) stands(f *FaultResult) bool {
	tests := append(slices.Clone(f.Proof.tests()), f.Proof.Test)
	return len(c.trusted(f.ID, tests)) == len(tests)
}

// unsteady says one of the proof's tests failed to repeat its catches.
func (c *choice) unsteady(p *Proof) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(p.tests(), func(t int) bool { return c.slips[t] >= maxSlips })
}

// control runs test t under a fault it does not reach. One that reaches them
// all has no such run.
func (c *choice) control(ctx context.Context, t int) error {
	i := slices.IndexFunc(c.m.Faults, func(f redundancy.Fault) bool { return !c.p.Tests[t].Reached.Has(f.ID - 1) })
	if i < 0 {
		return nil
	}
	v, err := c.m.try(ctx, c.p, []int{c.m.Faults[i].ID}, []int{t}, hangPatience)
	if err != nil || v.clean() {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noisy[t] = true
	c.x.Tests[t].Pinned = "it fails at times with nothing it reaches broken, so nothing says what it catches"
	return nil
}

// repeat bars f's proof if its test, or its tests together, do not catch f
// every time.
func (c *choice) repeat(ctx context.Context, f *FaultResult) error {
	for range repeats {
		var caught bool
		if f.Proof.Test == several {
			e, err := c.m.inOne(ctx, c.p, f.ID, f.Proof.Together)
			if err != nil {
				return err
			}
			caught = e.fell() && !e.Refused
		} else {
			one, err := c.m.alone(ctx, c.p, f.ID, f.Proof.Test, f.Proof.Hang)
			if err != nil {
				return err
			}
			caught = one.catches
		}
		if !caught {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.barred[catch{f.ID, f.Proof.Test}] = true
			return nil
		}
	}
	return nil
}

// prove finds a kept test that catches f alone, looking first at those known
// to catch it, then at every other whose run f changes, then at the tests
// that would go, one of which then stays. Where none does, it answers the tests
// that may catch f only beside others, and nil where one did.
//
// A hang stands for a catch only where nothing fails, and one the fence
// refused something only where there is no other.
func (c *choice) prove(ctx context.Context, f *FaultResult) (map[int]bool, error) {
	take := func(p *Proof) {
		f.Proof = p
		c.putBack(p.Test, f)
	}
	var weak *Proof
	together := map[int]bool{}
	for _, stalls := range []bool{false, true} {
		if !stalls && len(f.Killers) == 0 {
			continue
		}
		found, err := c.search(ctx, f, stalls, together)
		if err != nil {
			return nil, err
		}
		if found != nil && !found.Weak {
			take(found)
			return nil, nil
		}
		weak = cmp.Or(weak, found)
	}
	// Nothing seen to catch it does so again for sure, so what was blamed may
	// be another test's doing.
	found, err := c.askHidden(ctx, f, together, weak != nil)
	if err != nil {
		return nil, err
	}
	if weak = cmp.Or(weak, found); found != nil && !found.Weak {
		weak = found
	}
	if weak != nil {
		take(weak)
		return nil, nil
	}
	return together, nil
}

// askHidden asks each hidden test alone. Where a weak proof stands already,
// it does so only if they fail together, and then all of them stay unless one
// proves f.
func (c *choice) askHidden(ctx context.Context, f *FaultResult, together map[int]bool, weak bool) (*Proof, error) {
	var hidden []int
	for _, t := range slices.Sorted(maps.Keys(together)) {
		if together[t] {
			hidden = append(hidden, t)
		}
	}
	kept, gone := c.split(c.trusted(f.ID, hidden))
	tests := append(kept, gone...)
	if weak && len(tests) > 0 {
		v, err := c.m.try(ctx, c.p, []int{f.ID}, tests, 1)
		if err != nil || v.clean() {
			return nil, err
		}
	}
	found, err := c.ask(ctx, f, tests, true, func(int) bool { return false })
	if weak && err == nil && (found == nil || found.Weak) {
		for _, t := range tests {
			c.suspect(t, f)
		}
	}
	return found, err
}

// search looks for f's proof among the tests seen to catch it; stalls says a
// hang is one too. The tests of a process some test fails or ends go into
// together, true for each it hid: nothing sure is known of those not blamed.
func (c *choice) search(ctx context.Context, f *FaultResult, stalls bool, together map[int]bool) (*Proof, error) {
	known := c.trusted(f.ID, f.catchers())
	var others []int
	for t := range changedBy(c.p, f.ID) {
		if !slices.Contains(known, t) {
			others = append(others, t)
		}
	}
	kept, gone := c.split(known)
	otherKept, otherGone := c.split(c.trusted(f.ID, others))
	var weak *Proof
	for _, step := range []struct {
		tests []int
		known bool
	}{{kept, true}, {otherKept, false}, {gone, true}, {otherGone, false}} {
		tests := step.tests
		caught := func(int) bool { return true }
		if !step.known && len(tests) > 0 {
			v, err := c.m.try(ctx, c.p, []int{f.ID}, tests, 1)
			if err != nil {
				return nil, err
			}
			caught = func(t int) bool { return v.killers[t] != nil || stalls && slices.Contains(v.hung, t) }
			tests = slices.DeleteFunc(slices.Clone(tests), func(t int) bool {
				if !v.clean() {
					together[t] = together[t] || !caught(t)
				}
				return !caught(t) && !slices.Contains(v.unrun, t)
			})
		}
		found, err := c.ask(ctx, f, tests, stalls, caught)
		if err != nil || found != nil && !found.Weak {
			return found, err
		}
		weak = cmp.Or(weak, found)
	}
	return weak, nil
}

// ask runs each test alone until one proves f, answering a weak proof where
// no other is. One that caught says has caught f before and does not now has
// slipped; one that has not must catch it twice, or load could prove a fault.
func (c *choice) ask(ctx context.Context, f *FaultResult, tests []int, stalls bool, caught func(t int) bool) (*Proof, error) {
	var weak *Proof
	for _, t := range tests {
		one, err := c.m.alone(ctx, c.p, f.ID, t, stalls)
		seen := caught(t)
		if one.catches && !seen && err == nil {
			seen = true
			one, err = c.m.alone(ctx, c.p, f.ID, t, stalls)
		}
		switch {
		case err != nil:
			return nil, err
		case one.catches && !one.refused:
			return &Proof{Test: t, Hang: stalls, Leaves: one.leaves}, nil
		case one.catches:
			weak = cmp.Or(weak, &Proof{Test: t, Hang: stalls, Weak: true, Leaves: one.leaves})
		case seen:
			c.slip(t)
		}
	}
	return weak, nil
}

// solo is what one test did under a fault, the only one of its process.
type solo struct {
	// catches says it caught the fault, and refused that the fence refused it
	// something.
	catches, refused bool
	// leaves are its failing subtests, none for a hang.
	leaves []string
}

// alone runs test t under the fault. A hang counts only for a fault nothing
// fails under, and past a longer bound than any other run's.
func (m *Measurer) alone(ctx context.Context, p *Pack, id, t int, stalls bool) (solo, error) {
	patience := 1
	if stalls {
		patience = hangPatience
	}
	v, err := m.try(ctx, p, []int{id}, []int{t}, time.Duration(patience))
	return solo{catches: len(v.killers) > 0 || stalls && len(v.hung) > 0, refused: v.refused, leaves: v.killers[t]}, err
}
