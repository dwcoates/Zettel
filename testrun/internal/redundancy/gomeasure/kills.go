package gomeasure

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/proc"
)

// How much of the tests' own time a fault gets before it waits for the group
// runs: a fault needs one test that catches it, not every one, and most are
// caught among the cheapest.
const (
	firstBudget  = 400 * time.Millisecond
	secondBudget = 2 * time.Second
	// maxAttempts bounds the processes one trial costs when a fault ends
	// them (a crash outside the test's own goroutine, a hang).
	maxAttempts = 3
	// groupSize is how many faults a group run activates at once.
	groupSize = 32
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

func joinIDs(ids []int) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ",")
}

// try runs tests with the faults active, again without each test that ended
// the process. patience stretches the bound past which a test counts as hung.
func (m *measurer) try(ctx context.Context, p *pack, ids, tests []int, patience time.Duration) (verdict, error) {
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
			names[i] = p.tests[t].name
			cost += p.tests[t].cost
		}
		res, rd, err := m.runTests(ctx, p, names, patience*(3*cost+startSlack), gofault.EnvMutant+"="+joinIDs(ids))
		if err != nil {
			return v, err
		}
		v.refused = v.refused || refused(res)
		asked := left
		left = nil
		var passes []int // those of this process that passed
		fell := false    // one of this process failed
		for _, t := range asked {
			switch rd.outcomes[p.tests[t].name] {
			case 0:
				left = append(left, t)
			case passed:
				passes = append(passes, t)
			case failed:
				fell = true
				v.killers[t] = rd.failedLeaves(p.tests[t].name)
			}
		}
		stalled := res.TimedOut || len(rd.timedOut) > 0
		if len(left) == 0 {
			if res.Exit == 0 && !stalled || fell {
				break
			}
			// Every test passed and the process failed or never ended: a
			// check after the last test, or a panic or a wait outside them.
			if len(asked) == 1 {
				if stalled {
					v.hung = append(v.hung, asked[0])
				} else {
					v.killers[asked[0]] = []string{names[0]}
				}
				break
			}
			err := apart(asked[:len(asked)/2], asked[len(asked)/2:])
			return v, err
		}
		if res.Exit == 0 && !stalled {
			// Tests that never ran, and go test calls it a pass. Where none
			// began, one fault alone survives them all; anywhere else it hid
			// what they do.
			if i := slices.IndexFunc(left, func(t int) bool { return p.tests[t].name == top(rd.current) }); i >= 0 {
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
			i := slices.IndexFunc(left, func(t int) bool { return p.tests[t].name == top(name) })
			switch {
			case i < 0:
				return
			case stalled:
				v.hung = append(v.hung, left[i])
			default:
				v.killers[left[i]] = []string{name}
			}
			left = slices.Delete(left, i, i+1)
			blamed = true
		}
		switch {
		case len(rd.timedOut) > 0:
			for _, n := range rd.timedOut {
				blame(n)
			}
		case rd.current != "":
			blame(rd.current)
		default:
			// The process ended before any test: each of them ends so.
			for _, t := range left {
				if stalled {
					v.hung = append(v.hung, t)
				} else {
					v.killers[t] = []string{p.tests[t].name}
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

// refused says the fence refused the run something. A fault that blanks a
// path fails so whatever its test checks, where outside the fence the write
// would land beside the test and pass.
func refused(res proc.Result) bool {
	return slices.ContainsFunc(res.Lines, func(l proc.Line) bool {
		return strings.Contains(strings.ToLower(l.Text), "operation not permitted")
	})
}

// take splits off the tests whose measured time fits budget, and least of
// them whatever they cost.
func take(p *pack, tests []int, budget time.Duration, least int) (now, later []int) {
	var sum time.Duration
	for i, t := range tests {
		if sum += p.tests[t].cost; sum > budget && i >= least {
			return tests[:i], tests[i:]
		}
	}
	return tests, nil
}

// kills finds, for every fault of the package some test's run was changed
// by, tests that catch it: the cheapest first, and past secondBudget in
// groups of faults, whose one clean run clears them all.
func (m *measurer) kills(ctx context.Context, p *pack, x *Matrix) error {
	var trial []int
	changed := make([][]int, len(x.Faults))
	for i := range x.Faults {
		f := &x.Faults[i]
		reached := 0
		for t, c := range p.tests {
			if c.reached == nil || !c.reached.Has(f.ID-1) {
				continue
			}
			reached++
			if c.changed.Has(f.ID - 1) {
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
	m.log.Infof("redundancy: %s: %d faults, %d reached with a change", p.Package, len(x.Faults), len(trial))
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
			f.Status = Killed
		case len(f.Hung) > 0:
			f.Status = Hung
		default:
			f.Status = Survived
		}
	}
	err := m.each(ctx, len(trial), p.Package+": faults", func(ctx context.Context, k int) error {
		i := trial[k]
		f := &x.Faults[i]
		left := changed[i]
		for n, budget := range []time.Duration{firstBudget, secondBudget} {
			now, later := take(p, left, budget, 1-n)
			if len(now) == 0 {
				break
			}
			v, err := m.try(ctx, p, []int{f.ID}, now, 1)
			if err != nil {
				return err
			}
			left = append(slices.Clone(v.unrun), later...)
			if settle(f, v) || len(left) == 0 {
				conclude(f)
				return nil
			}
		}
		mu.Lock()
		defer mu.Unlock()
		rest[i] = left
		deferred = append(deferred, i)
		return nil
	})
	if err != nil {
		return err
	}
	return m.grouped(ctx, p, x, deal(x, deferred, 0), p.Package+": groups of the faults left",
		func(i int) []int { return rest[i] },
		func(i int, v verdict, alone bool) {
			f := &x.Faults[i]
			settle(f, v)
			f.Unrun, f.Grouped = v.unrun, !alone
			conclude(f)
		})
}

// deal splits faults into groups no two of which share a site: a site
// applies one fault at a time, so a second would go untried. more adds
// groups, so that another dealing parts what this one put together.
func deal(x *Matrix, faults []int, more int) [][]int {
	if len(faults) == 0 {
		return nil
	}
	type site struct {
		file      string
		line, col int
	}
	faults = slices.SortedFunc(slices.Values(faults), func(a, b int) int {
		f, g := x.Faults[a], x.Faults[b]
		return cmp.Or(cmp.Compare(f.File, g.File), cmp.Compare(f.Line, g.Line), cmp.Compare(f.Col, g.Col), cmp.Compare(a, b))
	})
	at := map[site]int{}
	n := (len(faults) + groupSize - 1) / groupSize
	for _, i := range faults {
		f := x.Faults[i]
		s := site{f.File, f.Line, f.Col}
		at[s]++
		n = max(n, at[s])
	}
	out := make([][]int, min(n+more, len(faults)))
	// A site's faults follow each other, so they land in different groups.
	for k, i := range faults {
		out[k%len(out)] = append(out[k%len(out)], i)
	}
	return out
}

// grouped runs each group of faults at once against every test any of them
// asks for. A clean run clears them all; one that is not is halved until the
// faults to blame stand alone.
func (m *measurer) grouped(ctx context.Context, p *pack, x *Matrix, groups [][]int, what string, tests func(i int) []int, done func(i int, v verdict, alone bool)) error {
	return m.each(ctx, len(groups), what, func(ctx context.Context, n int) error {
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
