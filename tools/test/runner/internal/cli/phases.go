package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/testrun/gatephases"
	"zettel/testrun/internal/history"
	"zettel/testrun/internal/naming"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/treestate"
	"zettel/testrun/roster"
)

// This file is a run of two phases (--first): the suites it names run first,
// and the others only once every one of those has passed
// (docs/investigations/2026-12-24-one-runner-for-both-gate-phases.md).
//
// THE SECOND PHASE IS PLANNED BESIDE THE FIRST ONE'S UNITS, and the first is
// recorded beside the second's, so nothing stands idle between them.
//
// THE ORDER IS STRUCTURAL: the second phase's units are handed to a run.Runner
// of their own, which only the code holding the first phase's pass calls.
//
// A PLAN MADE EARLY CAN ONLY SAVE TIME. It stands when it planned every suite
// and no path of the checkout changed since before it read anything; otherwise
// the second phase is planned again, once the first has passed, and that plan is
// the one that counts.

// THE TWO PHASES NEVER HOLD EACH OTHER UP FOR GOOD. Both wait for the host's
// cores in one line, the first phase's units in the run's own place
// (cores.Host.Next) and each listing of the second's planning in a place of its
// own (cores.Host.Hold). Whoever stands at the head waits only for cores that
// running units and listings hold, and neither of those waits for anything to
// end. The second phase's units ask only once the first's runner has returned,
// having left its place.

// Phases is what a two-phase run needs beside a plain run's Deps.
type Phases struct {
	// Began is when the run began to make its checkout ready for planning, which
	// the first phase's planning is counted from.
	Began time.Time
	// Before is the state of the checkout before the run read any of it.
	Before treestate.State
	// Now takes the checkout's state again.
	Now func() (treestate.State, error)
	// Planning ends with the run, and as soon as the second phase will not run
	// (Stop): the waits for cores of every Layer end with it.
	Planning context.Context
	Stop     context.CancelFunc
	// Layer answers a phase's own reuse layer over what the run knows of its
	// host, keeping its files in WORK. EACH PHASE HAS ITS OWN: what one starts
	// deciding by (reuse.Runner.StartDeciding) the other still reads.
	Layer func(work string) Layer
	// Afresh is Layer over a host asked again, remembering nothing that was read
	// before the call.
	Afresh func(work string) (Layer, error)
	// Capacity reads what holds the tests now (Deps.Plan), which the second
	// phase is planned on as a run of its own would be.
	Capacity func() (sched.Capacity, error)
}

// Layer is a reuse layer and the file it lists what git ignores in
// (Deps.IgnoredList).
type Layer struct {
	Reuse       Reuser
	IgnoredList string
}

// RunnerModules are the module directories the runner is built from. A run that
// plans again keeps the runner it is, so it goes on only while their files are
// those it was built from.
var RunnerModules = []string{"tools/test/runner/", "src/logging/go/", "src/proto/gen/go/", "src/proto/helpers/go/"}

// maxNamedPaths bounds how many changed paths a line names.
const maxNamedPaths = 10

func namePaths(paths []string) string {
	return naming.First(maxNamedPaths, paths)
}

// runnerSources is those of CHANGED that are files of the runner's own modules.
func runnerSources(changed []string) []string {
	var out []string
	for _, p := range changed {
		if !treestate.IsDir(p) && slices.ContainsFunc(RunnerModules, func(m string) bool { return strings.HasPrefix(p, m) }) {
			out = append(out, p)
		}
	}
	return out
}

// split is SELECTED in the run's two phases, each in SELECTED's order.
func (a Args) split(selected []roster.Suite) (first, rest []roster.Suite) {
	for _, s := range selected {
		if slices.Contains(a.First, s.Name) {
			first = append(first, s)
		} else {
			rest = append(rest, s)
		}
	}
	return first, rest
}

// phase is J for one phase's suites, which keep their files in a directory of
// their own, NAME, under the run's, and are planned through the reuse layer
// LAYER makes there.
func (j job) phase(name string, layer func(work string) (Layer, error)) (job, error) {
	j.layout.Work = filepath.Join(j.d.Work, name)
	if err := os.MkdirAll(j.layout.Work, 0o755); err != nil {
		return job{}, fmt.Errorf("create the %s phase's scratch directory: %w", name, err)
	}
	l, err := layer(j.layout.Work)
	if err != nil {
		return job{}, err
	}
	j.d.Reuse, j.layout.IgnoredList = l.Reuse, l.IgnoredList
	return j, nil
}

// known is Phases.Layer for phase.
func (p *Phases) known(work string) (Layer, error) { return p.Layer(work), nil }

// onCapacity is J planned on what holds the tests now.
func (j job) onCapacity() (job, error) {
	capacity, err := j.d.Phases.Capacity()
	if err != nil {
		return job{}, fmt.Errorf("plan the other suites on the cores the tests may hold: %w", err)
	}
	j.d.Plan = capacity
	return j, nil
}

// sound reports that every suite of P was planned and every file is placed, so
// its units decide whether its phase passed.
func (p planned) sound() bool { return len(p.unbuilt) == 0 && p.placed && p.placementErr == nil }

// passed reports that every suite whose units ran passed.
func (in settleInputs) passed() bool {
	_, failed := partition(in.suiteResults)
	return len(failed) == 0
}

// ahead is the second phase's planning, made beside the first phase's units.
type ahead struct {
	done chan struct{}
	// lines are what the planning said.
	lines *run.Held
	// by is the job that made the plan.
	by   job
	plan planned
	err  error
}

// planAhead starts planning SUITES. The placement check is the first phase's.
func (j job) planAhead(suites []roster.Suite) *ahead {
	a := &ahead{done: make(chan struct{}), lines: run.NewHeld(j.d.Log.Now)}
	go func() {
		defer close(a.done)
		hist, err := history.Load(j.d.HistoryPath)
		if err != nil {
			a.err = err
			return
		}
		if a.by, a.err = j.onCapacity(); a.err != nil {
			return
		}
		a.plan, a.err = a.by.plan(j.d.Phases.Planning, a.lines.Log, suites, hist, false)
	}()
	return a
}

// problem is why A's plan cannot stand, "" when nothing it met says so. Read
// once the planning is done.
func (a *ahead) problem() string {
	if a.err != nil {
		return a.err.Error()
	}
	return strings.Join(a.plan.unplanned, "; ")
}

// drop ends A, whose suites will not run, once nothing of it is still writing.
// What it met is said once: a run of the first phase alone would not have met it.
func (a *ahead) drop(log *run.Log) {
	<-a.done
	why := a.problem()
	var cut planningCut
	if errors.As(a.err, &cut) {
		why = ""
		// A wait for cores that ended with the planning is no failure.
		if met := seats.BesideCut(cut.met); met != nil {
			why = met.Error()
		}
	}
	if why != "" {
		log.Infof("the suites that did not run would not all have been planned either: %s", why)
	}
}

// phases runs SELECTED in its two phases.
func (j job) phases(ctx context.Context, selected []roster.Suite, hist *history.Store) int {
	log, ev, host := j.d.Log, j.ev, j.d.Phases
	firstSuites, restSuites := j.a.split(selected)
	first, err := j.phase("first", host.known)
	if err != nil {
		return j.abort(ctx, selected, "%v", err)
	}
	first.d.Metrics = first.d.Metrics.OfFirstPhase()
	rest, err := j.phase("rest", host.known)
	if err != nil {
		return j.abort(ctx, selected, "%v", err)
	}
	p, err := first.plan(ctx, log, firstSuites, hist, true)
	if err != nil {
		return j.unplannable(ctx, selected, err)
	}
	profileDir, err := first.profile(&p.plan)
	if err != nil {
		return j.abort(ctx, selected, "the run cannot profile: %v", err)
	}
	// The last step a cut can stop before the run states a plan.
	if ctx.Err() != nil {
		return j.abort(ctx, selected, "%v", planningCut{})
	}
	ev.Planned(p.plan.Specs, j.d.RunLog)

	// A first phase that cannot pass is followed by nothing, so nothing is
	// planned beside it.
	var next *ahead
	if p.sound() {
		rest.planning = j.d.Clock.Now()
		next = rest.planAhead(restSuites)
	}
	ran, runErr := first.runUnits(ctx, p, func(res run.Result, output []byte) {
		ev.UnitEnded(res, output)
		if res.Outcome == run.Failed {
			host.Stop()
		}
	}, ev.TestEnded)
	if runErr != nil || !p.sound() || !ran.passed() {
		host.Stop()
		if runErr != nil {
			if next != nil {
				next.drop(log)
			}
			return j.interrupted(ran.results, p.unplanned, runErr, profileDir)
		}
		code, failure := settleRun(ctx, first.d, j.a, ran)
		if next != nil {
			next.drop(log)
		}
		return j.ended(ran.results, p.unplanned, code, failure, profileDir)
	}

	log.Infof("%s", gatephases.PassedLine(suiteNames(firstSuites), len(restSuites)))
	recorded := make(chan error, 1)
	go func() { recorded <- recordRun(ctx, first.d, ran) }()
	rest, q, err := rest.settlePlan(ctx, next, restSuites)
	if err == nil {
		err = disjoint(p.plan.Specs, q.plan.Specs)
	}
	if err == nil {
		if _, profileErr := rest.profile(&q.plan); profileErr != nil {
			err = fmt.Errorf("the run cannot profile: %w", profileErr)
		}
	}
	if err != nil {
		j.sayMet(err)
		err = errors.Join(err, <-recorded)
		if ctx.Err() != nil {
			return j.interrupted(ran.results, nil, err, profileDir)
		}
		log.Errorf("%v", err)
		return j.ended(ran.results, nil, 1, err.Error(), profileDir)
	}
	ev.Planned(q.plan.Specs, j.d.RunLog)
	ranRest, runErr := rest.runUnits(ctx, q, ev.UnitEnded, ev.TestEnded)
	ranRest.earlier = <-recorded
	results := slices.Concat(ran.results, ranRest.results)
	if runErr != nil {
		return j.interrupted(results, q.unplanned, errors.Join(runErr, ranRest.earlier), profileDir)
	}
	code, failure := settleRun(ctx, rest.d, j.a, ranRest)
	return j.ended(results, q.unplanned, code, failure, profileDir)
}

// settlePlan answers the plan SUITES run by, and the job that made it: NEXT's
// where it stands, and otherwise one made now.
func (j job) settlePlan(ctx context.Context, next *ahead, suites []roster.Suite) (job, planned, error) {
	<-next.done
	if err := ctx.Err(); err != nil {
		next.drop(j.d.Log)
		return job{}, planned{}, err
	}
	log, problem := j.d.Log, next.problem()
	// WHAT THE PLANNING MET IS SAID WHATEVER ELSE ENDS IT: a plan thrown away for
	// another reason, or a run that ends here, would otherwise leave no trace
	// of it.
	cannot := func(err error) (job, planned, error) {
		if problem != "" {
			err = fmt.Errorf("%w; planning the other suites beside the first ones had failed too: %s", err, problem)
		}
		return job{}, planned{}, err
	}
	now, err := j.d.Phases.Now()
	if err != nil {
		return cannot(fmt.Errorf("read the checkout's state once the first suites passed: %w", err))
	}
	changed := j.d.Phases.Before.Changed(now)
	if own := runnerSources(changed); len(own) > 0 {
		return cannot(fmt.Errorf("the runner's own sources changed while the first suites ran (%s), so it cannot plan the others", namePaths(own)))
	}
	switch {
	case len(changed) > 0:
		log.Infof("the other suites are planned again: %d path(s) of the checkout changed while the first ones ran: %s", len(changed), namePaths(changed))
		if problem != "" {
			log.Infof("planning the other suites beside the first ones had failed too: %s", problem)
		}
	case problem != "":
		log.Infof("the other suites are planned again: planning them beside the first ones failed: %s", problem)
	default:
		next.lines.Release(log)
		return next.by, next.plan, nil
	}
	again, err := j.phase("again", func(work string) (Layer, error) {
		l, err := j.d.Phases.Afresh(work)
		if err != nil {
			return Layer{}, fmt.Errorf("read the checkout afresh to plan the other suites again: %w", err)
		}
		return l, nil
	})
	if err != nil {
		return job{}, planned{}, err
	}
	if again, err = again.onCapacity(); err != nil {
		return job{}, planned{}, err
	}
	hist, err := history.Load(j.d.HistoryPath)
	if err != nil {
		return job{}, planned{}, err
	}
	p, err := again.plan(ctx, log, suites, hist, true)
	return again, p, err
}

// disjoint fails when a unit of FIRST is also one of REST: the run would report
// it, and record it, twice.
func disjoint(first, rest []run.Spec) error {
	seen := map[string]bool{}
	for _, s := range first {
		seen[s.ID] = true
	}
	var both []string
	for _, s := range rest {
		if seen[s.ID] {
			both = append(both, s.ID)
		}
	}
	if len(both) > 0 {
		return fmt.Errorf("both phases of the run planned the unit(s) %s", namePaths(both))
	}
	return nil
}

func suiteNames(suites []roster.Suite) []string {
	names := make([]string, len(suites))
	for i, s := range suites {
		names[i] = s.Name
	}
	return names
}
