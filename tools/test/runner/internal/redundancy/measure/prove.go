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
// process, as go test runs a package (jointly). That is asked once every
// fault one test catches has its proof, so of all the tests those keep. THE
// PROOF NAMES EACH TEST IT RESTS ON, AND A KEPT TEST NEVER GOES, so what is
// kept later takes nothing from it; one of them found to fail for no fault's
// sake does, and the fault is then proved again without that test. Where they
// do not catch it, and would beside tests that go, the few of those it takes
// stay (widen), or all.
type choice struct {
	m    *Measurer
	p    *Pack
	x    *Matrix
	mu   sync.Mutex // guards what follows, and the tests' PutBack
	keep []bool
	// second runs p's tests each time in a fresh process, where p's own last,
	// and unhidden are the faults only that is asked to prove: a lasting one hid
	// them before, or gave no proof but a weak one. SEVERAL TESTS TOGETHER ARE ASKED
	// OF second ALONE: a group that passes is suspected no longer, which must not
	// rest on what an earlier run left.
	second   *Pack
	unhidden map[int]bool
	// slips counts each test's catches that did not repeat alone.
	slips map[int]int
	// noisy are the tests that failed under a fault they do not reach, and
	// barred the faults (by id) a test turned out not to catch alone every time.
	noisy  map[int]bool
	barred map[catch]bool
	// suspects are the tests kept because they may be what a fault failed,
	// though none was seen to catch it alone.
	suspects map[int]bool
	// beside are, by fault id, the tests that may fail it only together with
	// others. WHAT ONE LOOK FOUND STANDS THROUGH EVERY LATER ONE: a proof made
	// in between may fall, and the next look be at other groups.
	beside map[int]map[int]bool
	// unsure are, by fault id, the groups (joined) seen to catch it, and then
	// not every time.
	unsure map[int]map[string]bool
	// falling are groups of tests that failed or stalled a process with nothing
	// any of them reaches broken, so by failing one show nothing.
	falling [][]int
}

// catch is a test failing under a fault.
type catch struct{ fault, test int }

const (
	// maxSlips is how many catches a test may fail to repeat before each it
	// proves is repeated again: one is load's, two are its own.
	maxSlips = 2
	// repeats is how many times again.
	repeats = 3
	// mostWidened is how many tests come back to catch one fault beside the
	// kept ones, before all that may do.
	mostWidened = 4
	// TogetherBound is how long several tests have under a fault before never
	// ending counts as catching it: go test's own default timeout. IT IS A CHOICE
	// OF WHAT IS A CATCH, NOT WHAT THE MERGE GATE GIVES: the gate may end a
	// package sooner, for the CPU it uses past what it always did (run.await).
	// A fault that shows only so slows a process, and nothing it breaks was
	// seen, so it is no test's catch; the report names it all the same.
	TogetherBound = 10 * time.Minute
)

func newChoice(m *Measurer, p *Pack, x *Matrix, keep []bool) *choice {
	c := &choice{m: m, p: p, x: x, keep: keep, second: p, unhidden: map[int]bool{}, slips: map[int]int{}, noisy: map[int]bool{}, barred: map[catch]bool{}, suspects: map[int]bool{}, beside: map[int]map[int]bool{}, unsure: map[int]map[string]bool{}}
	if last, ok := p.Runner.(Lasting); ok {
		again := *p
		again.Runner = fresh{last}
		c.second = &again
	}
	return c
}

// where is the pack whose runs prove f.
func (c *choice) where(f *FaultResult) *Pack {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unhidden[f.ID] {
		return c.second
	}
	return c.p
}

// unhide has f proved in fresh processes from now on, and says whether it was in
// lasting ones until now.
func (c *choice) unhide(f *FaultResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	was := c.second != c.p && !c.unhidden[f.ID]
	c.unhidden[f.ID] = true
	return was
}

// trusted are the tests whose failing under fault id still means anything.
func (c *choice) trusted(id int, tests []int) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(tests), func(t int) bool { return c.noisy[t] || c.barred[catch{id, t}] })
}

// quiet are the tests that never failed for no fault's sake. ONE BARRED FOR A
// FAULT IS AMONG THEM: not catching it alone every time says nothing of what it
// does beside others.
func (c *choice) quiet(tests []int) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(tests), func(t int) bool { return c.noisy[t] })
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

// mayFail notes tests that may fail fault id only together with others.
func (c *choice) mayFail(id int, tests []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.beside[id] == nil {
		c.beside[id] = map[int]bool{}
	}
	for _, t := range tests {
		c.beside[id][t] = true
	}
}

// hidden says some test may fail fault id only together with others.
func (c *choice) hidden(id int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.beside[id]) > 0
}

// allSuspected says each of the tests may fail fault id only beside others.
func (c *choice) allSuspected(id int, tests []int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !slices.ContainsFunc(tests, func(t int) bool { return !c.beside[id][t] })
}

// drop voids f's proof, whose tests are still what may fail it.
func (c *choice) drop(f *FaultResult) {
	if f.Proof.Test == several {
		c.mayFail(f.ID, f.Proof.Together)
	}
	f.Proof = nil
}

// bar says the group does not catch fault id every time.
func (c *choice) bar(id int, group []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unsure[id] == nil {
		c.unsure[id] = map[string]bool{}
	}
	c.unsure[id][JoinIDs(group)] = true
}

// everCaught says some group was seen to catch fault id, and then not to.
func (c *choice) everCaught(id int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.unsure[id]) > 0
}

func (c *choice) isUnsure(id int, group []int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unsure[id][JoinIDs(group)]
}

// fallsAnyway says the tests hold a group that falls with nothing broken.
func (c *choice) fallsAnyway(tests []int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.falling, func(group []int) bool {
		return !slices.ContainsFunc(group, func(t int) bool { return !slices.Contains(tests, t) })
	})
}

func (c *choice) slip(t int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slips[t]++
}

func (c *choice) proveAll(ctx context.Context) error {
	// What an earlier run left in a lasting process may have hidden any fault
	// nothing caught, so each is looked at again, in a fresh one.
	lasting := c.second != c.p
	var caught, hidden []int
	for i, f := range c.x.Faults {
		switch {
		case len(f.catchers()) > 0:
			caught = append(caught, i)
		case f.Grouped || lasting && f.Status == Survived:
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
	err := c.m.grouped(ctx, c.second, c.x, deal(c.x, hidden, manyFaults, 1), c.p.Name+": the faults nothing caught, against the tests that would go",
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
			c.unhide(f)
		})
	if err != nil {
		return err
	}
	slices.Sort(found)
	if err := c.proveEach(ctx, found, "proving what that found"); err != nil {
		return err
	}
	if err := c.askUnblamed(ctx); err != nil {
		return err
	}
	return c.steady(ctx)
}

// askUnblamed asks again the groups that did not end well under a fault no test
// was blamed for: each passed, the process fell all the same, and a later run
// beside others cleared them.
func (c *choice) askUnblamed(ctx context.Context) error {
	var open []*FaultResult
	for i := range c.x.Faults {
		f := &c.x.Faults[i]
		if groups, _ := c.p.Journal.noted(f.ID); len(groups) > 0 && len(f.catchers()) == 0 {
			open = append(open, f)
		}
	}
	if err := c.m.Each(ctx, len(open), c.p.Name+": the groups that fell with no test to blame", func(ctx context.Context, n int) error {
		return c.askGroups(ctx, open[n], false)
	}); err != nil {
		return err
	}
	for _, f := range open {
		if c.hidden(f.ID) {
			c.keepSuspects(f)
		}
	}
	return nil
}

// proveEach proves each of the faults, by index: by one test where one catches
// it alone, else by the kept tests together, else by them and a few that would
// go. Where nothing does, all that may catch it stay (keepSuspects).
func (c *choice) proveEach(ctx context.Context, faults []int, what string) error {
	proved := make([]bool, len(faults))
	if err := c.m.Each(ctx, len(faults), c.p.Name+": "+what, func(ctx context.Context, n int) (err error) {
		proved[n], err = c.prove(ctx, &c.x.Faults[faults[n]])
		return err
	}); err != nil {
		return err
	}
	var open []*FaultResult
	for n, i := range faults {
		if !proved[n] {
			open = append(open, &c.x.Faults[i])
		}
	}
	// Nothing is put back while these run, so each asks the same kept set.
	wider := make([]bool, len(open))
	if err := c.m.Each(ctx, len(open), c.p.Name+": the tests together, under the faults none catches alone", func(ctx context.Context, n int) (err error) {
		wider[n], err = c.together(ctx, open[n])
		return err
	}); err != nil {
		return err
	}
	return c.m.Each(ctx, 1, c.p.Name+": keeping what may catch the faults left", func(ctx context.Context, _ int) error {
		for n, f := range open {
			if wider[n] {
				if err := c.widen(ctx, f); err != nil {
					return err
				}
			}
			if f.Proof == nil {
				c.keepSuspects(f)
			}
		}
		return nil
	})
}

// changed are the tests in whose run f changes something, but for noisy ones,
// and all says there was none of those.
func (c *choice) changed(f *FaultResult) (kept, gone []int, all bool) {
	tests := slices.Collect(maps.Keys(changedBy(c.p, f.ID)))
	quiet := c.quiet(tests)
	kept, gone = c.split(quiet)
	return kept, gone, len(quiet) == len(tests)
}

// together looks for f's proof by the kept tests, and says whether they and
// those that would go fall by it where the kept ones prove nothing. Where they do
// not either, some fewer may (askGroups).
func (c *choice) together(ctx context.Context, f *FaultResult) (wider bool, err error) {
	wider, slow, err := c.asOne(ctx, f)
	if err != nil || wider || f.Proof != nil {
		return wider, err
	}
	return false, c.askGroups(ctx, f, slow)
}

// asOne asks the kept tests, and then all that f changes. Where all of them pass,
// again and again, each stall that hid a test may have been only the fault's
// slowness, which slow says.
func (c *choice) asOne(ctx context.Context, f *FaultResult) (wider, slow bool, err error) {
	kept, gone, every := c.changed(f)
	proof, falls, err := c.jointly(ctx, c.second, f, kept, 2)
	if err != nil || proof != nil {
		f.Proof = proof
		return false, false, err
	}
	fell := falls > 0
	if fell {
		c.mayFail(f.ID, kept)
	}
	if len(gone) == 0 {
		return false, false, nil
	}
	all := slices.Concat(kept, gone)
	if _, falls, err = c.jointly(ctx, c.second, f, all, 2); err != nil || falls == 2 {
		return falls == 2, false, err
	}
	slow = every && !fell && falls == 0 && len(f.Killers) == 0 && c.hidden(f.ID) && !c.everCaught(f.ID)
	if falls == 0 && !slow {
		return false, false, nil
	}
	for range repeats {
		e, err := c.m.inOne(ctx, c.second, f.ID, all, TogetherBound)
		if err != nil || e.fell() {
			return e.fell(), false, err
		}
		slow = slow && len(e.Left) == 0
	}
	return false, slow, nil
}

// askGroups runs again each group that did not end well under f, and suspects
// all of one that does not now. THAT ALL THE TESTS TOGETHER PASS SAYS NOTHING OF
// FEWER: one of the others may undo what these never get over. A group that fell
// is asked as often as any catch before it was chance, one only left at work once.
//
// Where slow says all of them passed again and again, f never did more than slow
// a process, and each group it did ends well, given time, nobody is suspected
// any longer. A group in no test of which f changes anything fell for another
// reason.
func (c *choice) askGroups(ctx context.Context, f *FaultResult, slow bool) error {
	groups, slows := c.p.Journal.noted(f.ID)
	passed := slow // all of them did, as often as any group is asked
	slow = slow && slows
	kept, gone, _ := c.changed(f)
	all := slices.Sorted(slices.Values(slices.Concat(kept, gone)))
	changed := changedBy(c.p, f.ID)
	groups = slices.DeleteFunc(groups, func(g group) bool {
		return !slices.ContainsFunc(g.tests, func(t int) bool { return changed[t] })
	})
	for _, g := range groups {
		if passed && slices.Equal(g.tests, all) || !slow && c.allSuspected(f.ID, g.tests) {
			continue
		}
		times := 1
		if g.fell {
			times += repeats
		}
		for range times {
			e, err := c.m.inOne(ctx, c.second, f.ID, g.tests, TogetherBound)
			if err != nil {
				return err
			}
			if e.fell() || len(e.Left) > 0 {
				c.mayFail(f.ID, g.tests)
				slow = false
				break
			}
		}
	}
	if slow {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.beside, f.ID)
	}
	return nil
}

// widen puts back as few of the tests that would go as catch f beside the kept
// ones, all of them together having been seen to. Where that cannot be shown,
// every one of them may be what it takes.
func (c *choice) widen(ctx context.Context, f *FaultResult) error {
	kept, gone, _ := c.changed(f)
	c.mayFail(f.ID, slices.Concat(kept, gone))
	var back []int
	for {
		proof, falls, err := c.jointly(ctx, c.second, f, slices.Concat(kept, back), 2)
		if err != nil {
			return err
		}
		if proof != nil {
			f.Proof = proof
			for _, t := range back {
				c.putBack(t, f)
			}
			return nil
		}
		if falls == 2 || len(gone) == 0 || len(back) == mostWidened {
			return nil
		}
		// The first so many of those left do it, one fewer do not.
		n, enough := 1, len(gone)
		for n < enough {
			half := (n + enough) / 2
			e, err := c.m.inOne(ctx, c.second, f.ID, slices.Concat(kept, back, gone[:half]), 0)
			if err != nil {
				return err
			}
			if e.fell() {
				enough = half
			} else {
				n = half + 1
			}
		}
		back, gone = append(back, gone[n-1]), gone[:n-1]
	}
}

// keepSuspects keeps what may catch f, which nothing was seen to catch again: a
// test that did once, trusted or not, if any was blamed, and each that may fail
// it only together with others.
func (c *choice) keepSuspects(f *FaultResult) {
	f.Unrepeated = true
	if kept, gone := c.split(f.catchers()); len(kept) == 0 && len(gone) > 0 {
		c.putBack(gone[0], f)
	}
	for t := range c.beside[f.ID] {
		c.suspect(t, f)
	}
}

// jointly proves f by the tests together, in one process of p. It must fail or
// never end so many times, never refused anything by the fence, and after each
// must pass with nothing any of the tests reaches broken: tests that fail beside
// each other whatever is broken would catch every fault. Where no fault is left
// to show that, they prove nothing. It answers how often the process fell too,
// all that is known where they prove nothing.
//
// Every time but the first the process has TogetherBound, so a stall at work the
// first time that is over by then was none. ONE THAT STOOD STILL WAS, and is a
// fall though the next run passes.
func (c *choice) jointly(ctx context.Context, p *Pack, f *FaultResult, tests []int, times int) (proof *Proof, falls int, err error) {
	tests = slices.Sorted(slices.Values(tests))
	// One test alone was asked already.
	if len(tests) < 2 || c.isUnsure(f.ID, tests) {
		return nil, 0, nil
	}
	nothing := slices.IndexFunc(c.m.Faults, func(g redundancy.Fault) bool {
		return !slices.ContainsFunc(tests, func(t int) bool { return p.Tests[t].Reached.Has(g.ID - 1) })
	})
	sure, busy := nothing >= 0, false
	var bound time.Duration
	for n := range times {
		e, err := c.m.inOne(ctx, p, f.ID, tests, bound)
		if err != nil {
			return nil, falls, err
		}
		if !e.fell() {
			if n == 1 && busy {
				falls = 0
			}
			return nil, falls, nil
		}
		falls++
		if n == 0 {
			busy, bound = e.busy, TogetherBound
			proof = &Proof{Test: several, Together: tests, Hang: !e.failed(), Leaves: e.leaves()}
		}
		if sure = sure && !e.Refused && !c.fallsAnyway(tests); !sure {
			continue
		}
		if e, err = c.m.inOne(ctx, p, c.m.Faults[nothing].ID, tests, 0); err != nil {
			return nil, falls, err
		}
		if e.fell() || len(e.Left) > 0 {
			sure = false
			// Of a package without some rows it says nothing of the whole one.
			if p == c.p || p == c.second {
				c.mu.Lock()
				c.falling = append(c.falling, tests)
				c.mu.Unlock()
			}
		}
	}
	if !sure {
		return nil, falls, nil
	}
	return proof, falls, nil
}

// inOne runs the tests under the fault in one process, for as long as one test
// alone would have before a hang of it counts, and no shorter than atLeast.
func (m *Measurer) inOne(ctx context.Context, p *Pack, id int, tests []int, atLeast time.Duration) (Ending, error) {
	return m.process(ctx, p, []int{id}, tests, hangPatience, atLeast)
}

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
				// Another group may prove it, and is then to repeat it itself.
				delete(held, catch{f.ID, f.Proof.Test})
				c.drop(f)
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
	tests := f.Proof.tests()
	if f.Proof.Test != several {
		return len(c.trusted(f.ID, tests)) == len(tests)
	}
	return len(c.quiet(tests)) == len(tests) && !c.fallsAnyway(tests) && !c.isUnsure(f.ID, tests)
}

// unsteady says one of the proof's tests failed to repeat its catches.
func (c *choice) unsteady(p *Proof) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(p.tests(), func(t int) bool { return c.slips[t] >= maxSlips })
}

// control runs test t under a fault it does not reach, in each kind of process
// a proof is made in: one that passes only on what an earlier run left fails in
// every fresh one. A test that reaches them all has no such run.
func (c *choice) control(ctx context.Context, t int) error {
	i := slices.IndexFunc(c.m.Faults, func(f redundancy.Fault) bool { return !c.p.Tests[t].Reached.Has(f.ID - 1) })
	if i < 0 {
		return nil
	}
	packs := []*Pack{c.p}
	if c.second != c.p {
		packs = append(packs, c.second)
	}
	clean := true
	for _, p := range packs {
		v, err := c.m.try(ctx, p, []int{c.m.Faults[i].ID}, []int{t}, hangPatience)
		if err != nil {
			return err
		}
		if clean = v.clean(); !clean {
			break
		}
	}
	if clean {
		return nil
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
			e, err := c.m.inOne(ctx, c.second, f.ID, f.Proof.Together, TogetherBound)
			if err != nil {
				return err
			}
			caught = e.fell() && !e.Refused
		} else {
			one, err := c.m.alone(ctx, c.where(f), f.ID, f.Proof.Test, f.Proof.Hang)
			if err != nil {
				return err
			}
			caught = one.catches
		}
		if !caught && f.Proof.Test == several {
			c.bar(f.ID, f.Proof.Together)
			return nil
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
// that would go, one of which then stays. It says whether one does.
//
// A hang stands for a catch only where nothing fails, and one the fence
// refused something only where there is no other.
func (c *choice) prove(ctx context.Context, f *FaultResult) (bool, error) {
	take := func(p *Proof) {
		f.Proof = p
		c.putBack(p.Test, f)
	}
	var weak *Proof
	together := map[int]bool{}
	defer func() { c.mayFail(f.ID, slices.Collect(maps.Keys(together))) }()
	for _, stalls := range []bool{false, true} {
		if !stalls && len(f.Killers) == 0 {
			continue
		}
		found, err := c.search(ctx, f, stalls, together)
		if err != nil {
			return false, err
		}
		if found != nil && !found.Weak {
			take(found)
			return true, nil
		}
		weak = cmp.Or(weak, found)
	}
	// A lasting process may have hidden what would catch it, as it may hide a
	// fault nothing caught, so that rests on no word of one.
	if c.unhide(f) {
		return c.prove(ctx, f)
	}
	// Nothing seen to catch it does so again for sure, so what was blamed may
	// be another test's doing.
	found, err := c.askHidden(ctx, f, together, weak != nil)
	if err != nil {
		return false, err
	}
	if weak = cmp.Or(weak, found); found != nil && !found.Weak {
		weak = found
	}
	if weak != nil {
		take(weak)
		return true, nil
	}
	return false, nil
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
		v, err := c.m.try(ctx, c.where(f), []int{f.ID}, tests, 1)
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
			v, err := c.m.try(ctx, c.where(f), []int{f.ID}, tests, 1)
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
		one, err := c.m.alone(ctx, c.where(f), f.ID, t, stalls)
		seen := caught(t)
		if one.catches && !seen && err == nil {
			seen = true
			one, err = c.m.alone(ctx, c.where(f), f.ID, t, stalls)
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
