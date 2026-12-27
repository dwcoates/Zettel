// Package measure is what `testrun redundancy` does alike in every language:
// it runs every injected fault against the tests it could fail (kills.go),
// picks the tests whose removal leaves every caught fault caught and every
// reached one reached (matrix.go), proves the choice (prove.go), and keeps
// what it learned on the way (journal.go).
//
// A language's adapter lays the faults out, traces the tests, and runs them
// under the faults it is asked for: Runner.
package measure

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
)

// StartSlack is added to three times the tests' own measured time: a test
// process starts in tens of milliseconds, and in up to a second beside a busy
// host's other work (an M4 Max, 2026-12-23).
const StartSlack = 3 * time.Second

// Measurer runs the measurements of a module's packages.
type Measurer struct {
	Log   *run.Log
	Quiet *proc.Watch
	// Jobs is how many things run at once, each as wide as Procs.
	Jobs, Procs int
	// Runs is how many times each test is traced; what it reaches is the
	// union, so a path only a race reaches still counts.
	Runs int
	// Out is where each package's measurement is written.
	Out string
	// Used is the CPU the adapter's processes have spent so far.
	Used func() time.Duration
	// Faults are all the faults laid out, each at its ID less one.
	Faults []redundancy.Fault
	// Shipped are the packages whose faults their own kept tests leave
	// uncaught are asked of the packages using them.
	Shipped map[string]bool
	// Caught are the faults a kept test of a package already measured
	// catches, by that package.
	Caught map[int]string
}

// Runner runs one package's tests under faults.
type Runner interface {
	// Process names the process Run would start, by all that is asked of it:
	// two of one name may stand for each other.
	Process(ids []int, tests []string, timeout time.Duration) string
	// Run runs the named tests in a process of their own with the faults
	// active, for no longer than timeout.
	Run(ctx context.Context, ids []int, tests []string, timeout time.Duration) (Ending, error)
	// Test is the test a leaf, named by an Ending, belongs to.
	Test(leaf string) string
}

// Lasting is a Runner whose processes serve one run after another, so that what
// an earlier run left in one could hide a fault from a later. What nothing
// caught is asked of RunFresh too before a test goes on its word, and what that
// finds caught is proved by it.
type Lasting interface {
	Runner
	// RunFresh is Run in a process that ran no test before.
	RunFresh(ctx context.Context, ids []int, tests []string, timeout time.Duration) (Ending, error)
}

// fresh is a Lasting with every run in a fresh process.
type fresh struct{ Lasting }

func (f fresh) Process(ids []int, tests []string, timeout time.Duration) string {
	return "fresh-" + f.Lasting.Process(ids, tests, timeout)
}

func (f fresh) Run(ctx context.Context, ids []int, tests []string, timeout time.Duration) (Ending, error) {
	return f.RunFresh(ctx, ids, tests, timeout)
}

// Candidate is one test that may go.
type Candidate struct {
	Name, File string
	Line       int
	Lines      int
	Cost       time.Duration
	// Pinned says why it is kept whatever it catches, "" for no reason.
	Pinned string
	// Reached and Changed are fault indices (id-1) over all the faults.
	Reached, Changed redundancy.IndexSet
}

// Pack is one test package under measurement.
type Pack struct {
	// Name is the package's, as its faults carry it (redundancy.Fault.Pkg).
	Name string
	// Tags are the build tags its tests compile under ("" none).
	Tags string
	// Programs says its tests spawn programs that hold faults, so it is only
	// traced.
	Programs bool
	// Inputs names everything its measurement depends on but the search of
	// this package (search), "" where it cannot be listed.
	Inputs string
	Tests  []*Candidate
	// Started is what a process running none of the tests reaches and changes:
	// what is set up before any test, the same in every test's own run.
	Started Candidate
	Journal *Journal
	Runner  Runner
	// Checks are hold-outs its report makes beside one of each kind of fault
	// and one of whole functions.
	Checks []Check
}

// Check chooses tests without the faults Held says, to count how many of
// them the choice then misses.
type Check struct {
	Name string
	Held func(redundancy.Fault) bool
}

// Ending is how a process some faults ran in ended, as far as a verdict goes
// by it. A test asked for that is neither Failed, Left nor Skipped passed.
type Ending struct {
	// Failed are the tests that failed, each with its failing leaves.
	Failed map[string][]string
	// Left are those asked for that nothing said the end of.
	Left, Skipped []string
	// TimedOut are the leaves a timeout found running, and Current the last
	// one that began.
	TimedOut []string
	Current  string
	Exit     int
	// Stalled says a timeout ended it, its own or ours, and Refused that the
	// fence refused it something.
	Stalled, Refused bool
	CPU              time.Duration
	// busy says it stalled still at work (process), so may only have been slow.
	// No record holds it.
	busy bool
}

// failed says a test failed, or the process did and no timeout ended it.
func (e Ending) failed() bool { return len(e.Failed) > 0 || e.Exit != 0 && !e.Stalled }

// fell says the process failed, or never ended.
func (e Ending) fell() bool { return e.failed() || e.Stalled }

// leaves are the subtests that failed, or those a timeout found running where
// none did.
func (e Ending) leaves() []string {
	if !e.failed() {
		return e.TimedOut
	}
	return slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(e.Failed))...)))
}

// process runs the tests with the faults active in one process, whose end it
// answers as it came, for patience times what a run of them is given, and no
// shorter than atLeast.
//
// EVERY PROCESS UNDER A FAULT STARTS HERE, so nothing one fault did goes unnoted
// (Journal.note). ALL BUT A STALL AT WORK IS MORE THAN SLOWNESS: a failure, an end
// before the tests', and a stall that stood still, as one waiting for ever does.
// One at work used more CPU than its tests cost with nothing broken, and over a
// quarter of the time it had, or starting the process would pass for work. In
// sidebar, whose 667 tests cost 6.4s, those that stood still used 20 to 250ms and
// those at work 7 to 21s (2026-12-24).
func (m *Measurer) process(ctx context.Context, p *Pack, ids, tests []int, patience, atLeast time.Duration) (Ending, error) {
	names := make([]string, len(tests))
	var cost time.Duration
	for i, t := range tests {
		names[i] = p.Tests[t].Name
		cost += p.Tests[t].Cost
	}
	timeout := max(atLeast, patience*(3*cost+StartSlack))
	e, err := m.runFaulted(ctx, p, ids, names, timeout)
	if err != nil {
		return e, err
	}
	e.busy = e.Stalled && !e.failed() && e.CPU > max(cost, timeout/4)
	if len(ids) == 1 {
		p.Journal.note(ids[0], tests, e)
	}
	return e, nil
}

// runFaulted runs the named tests with the faults active, or answers from the
// journal where it holds that run.
func (m *Measurer) runFaulted(ctx context.Context, p *Pack, ids []int, names []string, timeout time.Duration) (Ending, error) {
	name := p.Runner.Process(ids, names, timeout)
	if e, ran, err := p.Journal.answer(name); ran || err != nil {
		return e, err
	}
	e, err := p.Runner.Run(ctx, ids, names, timeout)
	if err != nil {
		return Ending{}, err
	}
	return e, p.Journal.record(name, e)
}

// Each runs do for 0 to n-1 on the measurement's workers while the host is
// quiet, ending at the first error.
func (m *Measurer) Each(ctx context.Context, n int, what string, do func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next, done atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	var mu sync.Mutex
	var errs []error
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		// Once one worker fails, the others end with its error as their cause.
		if len(errs) == 0 || !errors.Is(err, context.Cause(ctx)) {
			errs = append(errs, err)
		}
		cancel(err)
	}
	for range min(m.Jobs, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := m.Quiet.Await(ctx, what); err != nil {
					fail(err)
					return
				}
				if err := do(ctx, i); err != nil {
					fail(err)
					return
				}
				if d := done.Add(1); d%2000 == 0 {
					m.Log.Infof("redundancy: %s: %d of %d after %s", what, d, n, time.Since(start).Round(time.Second))
				}
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	m.Log.Infof("redundancy: %s: %d done in %s", what, n, time.Since(start).Round(time.Millisecond))
	return nil
}

func sortByCost(p *Pack, tests []int) {
	// By index where they cost the same, so a measurement that goes on asks
	// for the processes the one it goes on from recorded.
	slices.SortFunc(tests, func(a, b int) int { return cmp.Or(cmp.Compare(p.Tests[a].Cost, p.Tests[b].Cost), a-b) })
}
