package measure

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// How much of the tests' own time a fault gets alone, then among a few others,
// before it waits for the largest groups: a fault needs one test that catches
// it, not every one, and most are caught among the cheapest. Of 14,259 faults of
// a package, 12% of those left by firstBudget were caught within secondBudget
// (2026-12-24), so eight together are mostly cleared by one run.
const (
	firstBudget  = 400 * time.Millisecond
	secondBudget = 2 * time.Second
	// maxAttempts bounds the processes one trial costs when a fault ends
	// them (a crash outside the test's own goroutine, a hang).
	maxAttempts = 3
	// fewFaults and manyFaults are how many a group run activates at once.
	fewFaults, manyFaults = 8, 32
	// hangPatience stretches a test's bound where its hang must stand for a
	// kill: load slows a test past its first bound, and seldom past this.
	hangPatience = 4
)

// verdict is what one trial of some faults against some tests found.
type verdict struct {
	// killers maps each test that failed to its failing leaves.
	killers map[int][]string
	// hung are the tests a timeout found running. Load can cause one, so it
	// stands for a kill only where no test failed outright.
	hung []int
	// unrun are the tests nothing is known of: no attempt reached them, or
	// they passed and the process failed all the same, but not for any alone.
	unrun []int
	// refused says the fence refused one of the runs something.
	refused bool
}

func (v *verdict) merge(o verdict) {
	for t, leaves := range o.killers {
		v.killers[t] = leaves
	}
	v.hung = append(v.hung, o.hung...)
	v.unrun = append(v.unrun, o.unrun...)
	v.refused = v.refused || o.refused
}

func (v verdict) clean() bool { return len(v.killers) == 0 && len(v.hung) == 0 && len(v.unrun) == 0 }

// JoinIDs spells fault ids as one argument.
func JoinIDs(ids []int) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ",")
}

// try runs tests with the faults active, again without each test that ended
// the process. patience stretches the bound past which a test counts as hung.
func (m *Measurer) try(ctx context.Context, p *Pack, ids, tests []int, patience time.Duration) (verdict, error) {
	v := verdict{killers: map[int][]string{}}
	left := slices.Clone(tests)
	// apart tries groups, whose tests all passed in a process that failed,
	// each in a process of its own. Where none fails, some fail it together.
	apart := func(groups ...[]int) error {
		found := false
		for _, g := range groups {
			one, err := m.try(ctx, p, ids, g, patience)
			if err != nil {
				return err
			}
			found = found || !one.clean()
			v.merge(one)
		}
		if !found {
			v.unrun = append(v.unrun, slices.Concat(groups...)...)
		}
		return nil
	}
	for range maxAttempts {
		if len(left) == 0 {
			break
		}
		names := make([]string, len(left))
		var cost time.Duration
		for i, t := range left {
			names[i] = p.Tests[t].Name
			cost += p.Tests[t].Cost
		}
		e, err := m.runFaulted(ctx, p, ids, names, patience*(3*cost+StartSlack))
		if err != nil {
			return v, err
		}
		v.refused = v.refused || e.Refused
		asked := left
		left = nil
		var passes []int // those of this process that passed
		fell := false    // one of this process failed
		for _, t := range asked {
			name := p.Tests[t].Name
			switch {
			case e.Failed[name] != nil:
				fell = true
				v.killers[t] = e.Failed[name]
			case slices.Contains(e.Left, name):
				left = append(left, t)
			case !slices.Contains(e.Skipped, name):
				passes = append(passes, t)
			}
		}
		if len(left) == 0 {
			if e.Exit == 0 && !e.Stalled || fell {
				break
			}
			// Every test passed and the process failed or never ended: a
			// check after the last test, or a panic or a wait outside them.
			if len(asked) == 1 {
				if e.Stalled {
					v.hung = append(v.hung, asked[0])
				} else {
					v.killers[asked[0]] = []string{names[0]}
				}
				break
			}
			err := apart(asked[:len(asked)/2], asked[len(asked)/2:])
			return v, err
		}
		if e.Exit == 0 && !e.Stalled {
			// Tests that never ran, and go test calls it a pass. Where none
			// began, one fault alone survives them all; anywhere else it hid
			// what they do.
			if i := slices.IndexFunc(left, func(t int) bool { return p.Tests[t].Name == p.Runner.Test(e.Current) }); i >= 0 {
				v.unrun = append(v.unrun, left[i])
				left = slices.Delete(left, i, i+1)
				continue
			}
			if len(ids) == 1 && len(left) == len(asked) {
				left = nil
			}
			break
		}
		blamed := false
		blame := func(name string) {
			i := slices.IndexFunc(left, func(t int) bool { return p.Tests[t].Name == p.Runner.Test(name) })
			switch {
			case i < 0:
				return
			case e.Stalled:
				v.hung = append(v.hung, left[i])
			default:
				v.killers[left[i]] = []string{name}
			}
			left = slices.Delete(left, i, i+1)
			blamed = true
		}
		switch {
		case len(e.TimedOut) > 0:
			for _, n := range e.TimedOut {
				blame(n)
			}
		case e.Current != "":
			blame(e.Current)
		default:
			// The process ended before any test: each of them ends so.
			for _, t := range left {
				if e.Stalled {
					v.hung = append(v.hung, t)
				} else {
					v.killers[t] = []string{p.Tests[t].Name}
				}
			}
			left, blamed = nil, true
		}
		if !blamed && !fell && len(passes) > 0 {
			// It ended the process after its own end, and the rest run again.
			if err := apart(passes); err != nil {
				return v, err
			}
		}
	}
	v.unrun = append(v.unrun, left...)
	return v, nil
}

// take splits off the tests whose measured time fits budget, and least of
// them whatever they cost.
func take(p *Pack, tests []int, budget time.Duration, least int) (now, later []int) {
	var sum time.Duration
	for i, t := range tests {
		if sum += p.Tests[t].Cost; sum > budget && i >= least {
			return tests[:i], tests[i:]
		}
	}
	return tests, nil
}

// Kills finds, for every fault of the package some test's run was changed
// by, tests that catch it: the cheapest first, and past firstBudget in
// groups of faults, whose one clean run clears them all.
func (m *Measurer) Kills(ctx context.Context, p *Pack, x *Matrix) error {
	var trial []int
	changed := make([][]int, len(x.Faults))
	for i := range x.Faults {
		f := &x.Faults[i]
		reached := 0
		for t, c := range p.Tests {
			if c.Reached == nil || !c.Reached.Has(f.ID-1) {
				continue
			}
			reached++
			if c.Changed.Has(f.ID - 1) {
				changed[i] = append(changed[i], t)
			}
		}
		switch {
		case reached == 0:
			f.Status = Unreached
		case len(changed[i]) == 0:
			f.Status = Unchanged
		default:
			sortByCost(p, changed[i])
			trial = append(trial, i)
		}
	}
	m.Log.Infof("redundancy: %s: %d faults, %d reached with a change", p.Name, len(x.Faults), len(trial))
	var mu sync.Mutex
	var deferred []int
	rest := make([][]int, len(x.Faults))
	settle := func(f *FaultResult, v verdict) bool {
		for t, leaves := range v.killers {
			f.Killers = append(f.Killers, t)
			f.Leaves = append(f.Leaves, leaves...)
		}
		f.Hung = append(f.Hung, v.hung...)
		slices.Sort(f.Killers)
		slices.Sort(f.Leaves)
		return len(f.Killers) > 0
	}
	conclude := func(f *FaultResult) {
		switch {
		case len(f.Killers) > 0:
			f.Status, f.Grouped = Killed, false
		case len(f.Hung) > 0:
			f.Status, f.Grouped = Hung, false
		default:
			f.Status = Survived
		}
	}
	// judge takes what a run of some of fault i's tests found, later being
	// those it is still to face.
	judge := func(i int, v verdict, later []int) {
		f := &x.Faults[i]
		left := append(slices.Clone(v.unrun), later...)
		if settle(f, v) || len(left) == 0 {
			conclude(f)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		rest[i] = left
		deferred = append(deferred, i)
	}
	if err := m.Each(ctx, len(trial), p.Name+": faults", func(ctx context.Context, k int) error {
		i := trial[k]
		now, later := take(p, changed[i], firstBudget, 1)
		v, err := m.try(ctx, p, []int{x.Faults[i].ID}, now, 1)
		if err == nil {
			judge(i, v, later)
		}
		return err
	}); err != nil {
		return err
	}
	var few []int
	now := make([][]int, len(x.Faults))
	deferred = slices.DeleteFunc(deferred, func(i int) bool {
		if now[i], rest[i] = take(p, rest[i], secondBudget, 0); len(now[i]) == 0 {
			return false
		}
		few = append(few, i)
		return true
	})
	if err := m.grouped(ctx, p, x, deal(x, few, fewFaults, 0), p.Name+": small groups of the faults left",
		func(i int) []int { return now[i] },
		func(i int, v verdict, alone bool) {
			x.Faults[i].Grouped = !alone
			judge(i, v, rest[i])
		}); err != nil {
		return err
	}
	return m.grouped(ctx, p, x, deal(x, deferred, manyFaults, 0), p.Name+": groups of the faults left",
		func(i int) []int { return rest[i] },
		func(i int, v verdict, alone bool) {
			f := &x.Faults[i]
			settle(f, v)
			f.Unrun, f.Grouped = v.unrun, f.Grouped || !alone
			conclude(f)
		})
}

// deal splits faults into groups of about size that hold no two known to overlap: of two
// that do, one would go untried, and the clean run clear it all the same. more
// adds groups, so that another dealing parts what this one put together.
func deal(x *Matrix, faults []int, size, more int) [][]int {
	if len(faults) == 0 {
		return nil
	}
	faults = slices.SortedFunc(slices.Values(faults), func(a, b int) int {
		f, g := x.Faults[a], x.Faults[b]
		return cmp.Or(cmp.Compare(f.File, g.File), cmp.Compare(f.Start, g.Start), cmp.Compare(f.Line, g.Line), cmp.Compare(f.Col, g.Col), cmp.Compare(a, b))
	})
	// With a group for each fault every one finds a place, so this ends.
	atLeast := func(n int) [][]int {
		for {
			if groups := dealt(x, faults, n); groups != nil {
				return groups
			}
			n++
		}
	}
	first := atLeast((len(faults) + size - 1) / size)
	if more == 0 {
		return first
	}
	return atLeast(min(len(first)+more, len(faults)))
}

// dealt deals faults, in the order they stand in the source, to n groups in
// turn, each to the next one that holds nothing it overlaps. It is nil where n
// is too few.
func dealt(x *Matrix, faults []int, n int) [][]int {
	out := make([][]int, n)
	for k, i := range faults {
		g := 0
		for ; g < n; g++ {
			if !slices.ContainsFunc(out[(k+g)%n], func(j int) bool { return x.Faults[i].Overlaps(x.Faults[j].Fault) }) {
				break
			}
		}
		if g == n {
			return nil
		}
		out[(k+g)%n] = append(out[(k+g)%n], i)
	}
	return out
}

// grouped runs each group of faults at once against every test any of them
// asks for. A clean run clears them all; one that is not is halved until the
// faults to blame stand alone.
func (m *Measurer) grouped(ctx context.Context, p *Pack, x *Matrix, groups [][]int, what string, tests func(i int) []int, done func(i int, v verdict, alone bool)) error {
	return m.Each(ctx, len(groups), what, func(ctx context.Context, n int) error {
		var split func(g []int) error
		split = func(g []int) error {
			ids := make([]int, len(g))
			seen := map[int]bool{}
			var ts []int
			for k, i := range g {
				ids[k] = x.Faults[i].ID
				for _, t := range tests(i) {
					if !seen[t] {
						seen[t] = true
						ts = append(ts, t)
					}
				}
			}
			sortByCost(p, ts)
			v, err := m.try(ctx, p, ids, ts, 1)
			if err != nil {
				return err
			}
			if v.clean() || len(g) == 1 {
				for _, i := range g {
					done(i, v, len(g) == 1)
				}
				return nil
			}
			return errors.Join(split(g[:len(g)/2]), split(g[len(g)/2:]))
		}
		return split(groups[n])
	})
}
