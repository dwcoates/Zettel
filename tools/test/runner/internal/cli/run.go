// Package cli is `testrun run`: plan every selected suite onto the host's core
// slots, run it, and report it in tools/test/test-all.sh's established shape.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"zettel/logging/clock"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/cover"
	"zettel/testrun/internal/events"
	"zettel/testrun/internal/history"
	"zettel/testrun/internal/plan"
	"zettel/testrun/internal/profile"
	"zettel/testrun/internal/protofile"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/reuse"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/selection"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/testtimes"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
)

// Deps are the run's seams to the outside.
type Deps struct {
	Log *run.Log
	// Events is where the run reports its plan, each unit and its end
	// (--events-fd); nil reports nowhere.
	Events *events.Emitter
	Exec   run.Executor
	// Clock times the run and its units (run.Runner.Clock).
	Clock clock.Clock
	// GoCache keeps the Go build cache's trim out of every unit's time limit
	// (run.Runner.GoCache).
	GoCache run.GoCache
	// Slots is how many slots of units may run at once while they hold core
	// seats: the host's pool of them.
	Slots int
	// Plan is what the run is planned on: what holds the tests as it starts
	// (cores.InForce.Capacity). What changes that during the run changes what
	// starts, never the plan.
	Plan sched.Capacity
	// Cores is the host's cores every run on the host shares.
	Cores run.Cores
	// HistoryPath is the host's timing history.
	HistoryPath string
	// Build turns a suite into units.
	Build func(suites.Layout, roster.Suite) (suites.Units, error)
	// Git answers the checkout's branch and HEAD, for --record.
	Git func(repo string) (branch, commit string, err error)
	// Self is the testrun binary.
	Self string
	// Work is the run's scratch directory, which the caller removes.
	Work string
	// IgnoredList is the file naming what git ignores in the checkout
	// (suites.Layout.IgnoredList).
	IgnoredList string
	// Pid names the run in the CSV.
	Pid int
	// Phases is what a run of two phases (Args.First) needs beside; nil in any
	// other run.
	Phases *Phases
	// Workspace refuses a Go workspace that would build something a module's
	// own go.mod does not state (gowork.Check).
	Workspace func(repo string) error
	// Reuse cuts each selected suite into its units, decides which an
	// earlier run's pass covers, confines the rest, and records their
	// outcomes (zettel/testrun/internal/reuse).
	Reuse Reuser
	// RunLog is the run's own log file; a coverage run writes its merged
	// baseline beside it. "" when testrun was started directly.
	RunLog string
	// Metrics is where the run pushes every test's time when it ends, and
	// what ran it; the zero Target pushes nothing (testtimes.TakeTarget).
	Metrics testtimes.Target
	// Lister lists the cases the tree holds, for a rerun's existence check
	// (selection.Prune).
	Lister selection.Lister
	// Roster finds a suite by name (roster.Lookup): the push labels each
	// suite's series with its own batching.
	Roster func(name string) (roster.Suite, bool)
	// Admission measures how the CPU governor admitted the run's units
	// (cores.Host.Admission), for the push.
	Admission func(completed []cores.Completion, from, to time.Time) (cores.AdmissionReport, error)
	// CoreUses reads how the tests used the host over each of spans
	// (cores.Host.Uses), for the run's log and the push.
	CoreUses func(spans ...cores.Span) ([]cores.Use, error)
	// PushTimes sends the run's report, stamped AT, to TARGET (testtimes.Push).
	PushTimes func(ctx context.Context, target testtimes.Target, report testtimes.Report, at time.Time) error
	// HostFault answers the host shortage the run saw, if it saw one
	// (hostfiles.Watch.Fault): a failed run says it in its end.
	HostFault func() (cause string, ok bool)
	// CPU measures each unit's CPU over time, for each test's share
	// (cputime.Sampler); nil, as in a run that pushes nothing, measures none.
	CPU run.UnitCPU
	// Used answers each running unit's CPU so far (cputime.Meter), which
	// tells a starved unit from a hung one at its time limit.
	Used run.UnitCPUUsed
}

// Reuser is the run's pass-record seam (reuse.Runner).
type Reuser interface {
	// Probe answers whether the host can confine a unit, once per run.
	Probe() error
	// StartDeciding starts the decision phase: every suite is built, and
	// nothing changes the checkout until the last is decided.
	StartDeciding() error
	// Decide cuts suite s, built as u, into its units and decides which
	// this run reuses.
	Decide(s roster.Suite, u suites.Units, mode reuse.Mode, sandboxErr error) (reuse.SuiteVerdict, error)
	Unplaced(verdicts []reuse.SuiteVerdict) ([]string, error)
	Confine(v reuse.SuiteVerdict, u suites.Units) suites.Units
	Record(mode reuse.Mode, verdicts []reuse.SuiteVerdict, results []run.Result) error
}

// RunConditions names what a run's units measure under, for the timing
// history they plan from (history.DefaultPath): the RAM disk at
// ramdisk.UnitIOTier when the run has its unit prefix, else the disk at the
// tier the run inherited.
func RunConditions(unitPrefix []string) string {
	if unitPrefix == nil {
		return "disk-io-inherited"
	}
	return "ramdisk-io-" + ramdisk.UnitIOTier
}

// asked names what a run was asked to run, for its abort: the selection
// file's targets once read, else the suites its arguments select.
func asked(a Args, req *testrunv1.TestRunRequest, selected []roster.Suite) string {
	switch {
	case req != nil:
		return selection.Describe(req)
	case a.Selection != "":
		return "the selection in " + a.Selection
	case len(selected) > 0:
		return "suites " + strings.Join(suiteNames(selected), ", ")
	}
	return "the suites its arguments select"
}

// Abort ends a run that stops before Run reads what it was asked, as stopped
// does.
func Abort(ctx context.Context, log *run.Log, ev *events.Emitter, a Args, format string, args ...any) int {
	return stopped(ctx, log, ev, asked(a, nil, nil), format, args...)
}

// stopped ends a run that stops before its plan is stated, as aborted does. A
// CUT RUN (ctx) STOPS WITH THE CUT AS ITS CAUSE, wherever it had got to: its
// core seats are refused from then on (cores.Host.Cut), so what else fails is
// the cut's doing and is told beside it, and it exits 130 as a run cut later
// does.
func stopped(ctx context.Context, log *run.Log, ev *events.Emitter, selection, format string, args ...any) int {
	if err := ctx.Err(); err != nil {
		aborted(log, ev, selection, "the run was interrupted before it was planned: %v: %s", err, fmt.Sprintf(format, args...))
		return 130
	}
	return aborted(log, ev, selection, format, args...)
}

// aborted ends a run that stops before it plans: the failure is logged and
// stated as the run's last event (testrun.v1.TestRunAborted), so no run leaves
// its caller without its end. An abort whose cause is the tree's own fault says
// so (reuse.OnlyTreeFaults). It answers the run's exit status.
func aborted(log *run.Log, ev *events.Emitter, selection, format string, args ...any) int {
	detail := fmt.Sprintf(format, args...)
	log.Errorf("%s", detail)
	ev.Aborted(selection, detail, slices.ContainsFunc(args, func(arg any) bool {
		err, ok := arg.(error)
		return ok && reuse.OnlyTreeFaults(err)
	}))
	return 1
}

// Run executes `testrun run` and returns the process exit status.
func Run(ctx context.Context, d Deps, a Args) int {
	log := d.Log
	ev := d.Events
	if ev == nil {
		ev = events.New(io.Discard, log)
	}
	planning := d.Clock.Now()
	if d.Phases != nil {
		planning = d.Phases.Began
	}
	var req *testrunv1.TestRunRequest
	var selected []roster.Suite
	abort := func(format string, args ...any) int {
		return stopped(ctx, log, ev, asked(a, req, selected), format, args...)
	}
	// EVERY SUITE DECLARES ITS INPUTS, or why it never can: a roster that
	// does not is refused before anything runs (roster.Check).
	if err := roster.Check(roster.Suites); err != nil {
		return abort("the roster is refused: %v", err)
	}
	moduleRoot, err := filepath.Abs(a.Module)
	if err != nil {
		return abort("resolve the module root %s: %v", a.Module, err)
	}
	// A RECORD NAMES A MODULE'S OWN go.mod AND NEVER THE WORKSPACE, so a run
	// whose workspace would build something else records what is not true.
	if err := d.Workspace(moduleRoot); err != nil {
		return abort("the Go workspace is refused: %v", err)
	}
	// A SELECTION FILE IS READ FIRST: a request of whole suites lowers onto
	// the ordinary suite run (its coverage and record included) before
	// anything is planned from the arguments.
	if a.Selection != "" {
		req = &testrunv1.TestRunRequest{}
		err := protofile.Read(a.Selection, req)
		if err != nil {
			err = fmt.Errorf("read the selection: %w", err)
		}
		if err == nil && req.GetDropMissing() {
			var code int
			if req, code = prune(ctx, d, ev, req, moduleRoot, abort); req == nil {
				return code
			}
		}
		if err == nil {
			a, err = a.WithRequest(req)
		}
		if err != nil {
			log.Errorf("the selection cannot be run: %v", err)
			ev.Refused(err.Error())
			return 1
		}
	}
	layout := suites.Layout{
		Repo:        moduleRoot,
		Work:        d.Work,
		Self:        d.Self,
		Coverage:    a.Coverage,
		DebugInfo:   a.DebugInfo,
		IgnoredList: d.IgnoredList,
	}
	csvPath := filepath.Join(moduleRoot, "tools", "test", "test_time.csv")
	if err := ValidateCSV(csvPath); err != nil {
		return abort("%v", err)
	}
	var startBranch, startCommit string
	if a.Record {
		startBranch, startCommit, err = d.Git(layout.Repo)
		if err != nil {
			return abort("could not resolve the initial git branch and commit: %v", err)
		}
	}
	hist, err := history.Load(d.HistoryPath)
	if err != nil {
		return abort("%v", err)
	}

	var resolved selection.Resolved
	if a.Selection != "" {
		resolved, err = selection.Resolve(req, layout)
		if err != nil {
			log.Errorf("the selection cannot be run: %v", err)
			ev.Refused(err.Error())
			return 1
		}
		selected = resolved.Suites
		for _, s := range selected {
			log.Infof("%s: selected by --selection", s.Name)
		}
	} else {
		selected = a.Suites()
		for _, s := range roster.Suites {
			if !a.Selects(s.Name) {
				log.Infof("%s: %s, skipping", s.Name, a.skipReason(s))
			}
		}
	}
	mode := a.ReuseMode()
	sandboxErr := d.Reuse.Probe()
	if sandboxErr != nil {
		log.Infof("reuse is off for this run, every unit runs and none is recorded: %v", sandboxErr)
	}

	j := job{
		d: d, a: a, ev: ev, req: req, layout: layout, resolved: resolved, mode: mode, sandboxErr: sandboxErr,
		planning: planning, startBranch: startBranch, startCommit: startCommit,
	}
	if len(a.First) > 0 {
		return j.phases(ctx, selected, hist)
	}
	p, err := j.plan(ctx, log, selected, hist, true)
	if err != nil {
		return j.unplannable(ctx, selected, err)
	}
	return j.alone(ctx, selected, p)
}

// job is a run whose arguments are settled: what planning, running and
// settling its suites read.
type job struct {
	d Deps
	a Args
	// ev is d.Events, or an emitter that reports nowhere.
	ev *events.Emitter
	// req is the selection file's request, nil for a run its arguments select.
	req        *testrunv1.TestRunRequest
	layout     suites.Layout
	resolved   selection.Resolved
	mode       reuse.Mode
	sandboxErr error
	// planning is when the run, or the phase of it J is, began to plan.
	planning                 time.Time
	startBranch, startCommit string
}

// planned is what planning a set of suites found and made.
type planned struct {
	// hist is the timing history the plan was made from.
	hist *history.Store
	// verdicts are the reuse decisions of every suite that could be built.
	verdicts []reuse.SuiteVerdict
	// unbuilt are the suites that could not be planned, failed, and unplanned
	// says each failure for a person.
	unbuilt   []run.SuiteResult
	unplanned []string
	// placed says no file is read by no suite, as far as the plan was asked to
	// check it; unplaced names those that are, and placementErr is why that
	// could not be told.
	placed       bool
	unplaced     []string
	placementErr error
	plan         plan.Planned
}

// refusedError is a selection the run cannot run: its caller's to correct,
// where any other failure to plan is the runner's own.
type refusedError struct{ error }

// planningCut is a planning that began no further step, since its context had
// ended; met is what its suites had answered by then, nil for nothing.
type planningCut struct{ met error }

func (planningCut) Error() string { return "its suites are not planned further" }

// sayMet says what the suites of a planning ERR says was cut had answered.
func (j job) sayMet(err error) {
	var cut planningCut
	if errors.As(err, &cut) && cut.met != nil {
		j.d.Log.Infof("what the suites' planning answered when the run was stopped: %v", cut.met)
	}
}

// abort ends a run of SELECTED that stops before it runs a unit (stopped).
func (j job) abort(ctx context.Context, selected []roster.Suite, format string, args ...any) int {
	return stopped(ctx, j.d.Log, j.ev, asked(j.a, j.req, selected), format, args...)
}

// plan builds SELECTED into units, decides which of them an earlier run's pass
// covers, checks that every file is placed when CHECKPLACED (one check covers a
// run of two phases), and lays the rest out on the capacity the run is planned
// on by HIST. It says what it finds through LOG.
//
// A CUT RUN BEGINS NO STEP OF A SUITE'S PLANNING: not every step waits for a
// core seat, which is what else would refuse it. Once CTX has ended, plan
// answers planningCut.
func (j job) plan(ctx context.Context, log *run.Log, selected []roster.Suite, hist *history.Store, checkPlaced bool) (planned, error) {
	d := j.d
	// Building units can mean `go list`, `vitest list` and npm installs, and
	// deciding them hashes their inputs, so the suites build side by side and
	// then decide side by side. NO SUITE IS DECIDED WHILE ANOTHER BUILDS: a
	// build changes the checkout the decisions read (reuse.StartDeciding).
	built := make([]suites.Units, len(selected))
	buildErrs := make([]error, len(selected))
	narrowErrs := make([]error, len(selected))
	decided := make([]reuse.SuiteVerdict, len(selected))
	decideErrs := make([]error, len(selected))
	// Asked before any suite's own error, which the cut may have caused: those
	// are told beside the cut, never as what ended the run.
	cut := func() error {
		if ctx.Err() == nil {
			return nil
		}
		return planningCut{met: errors.Join(slices.Concat(buildErrs, narrowErrs, decideErrs)...)}
	}
	buildStart := d.Clock.Now()
	reuse.SideBySide(len(selected), len(selected), func(i int) {
		if ctx.Err() != nil {
			return
		}
		built[i], buildErrs[i] = d.Build(j.layout, selected[i])
		// NARROWED BEFORE IT IS CONFINED: confinement wraps each chunk's
		// command, and a chunk narrowed after it would escape the wrap.
		if buildErrs[i] == nil && j.a.Selection != "" {
			built[i], narrowErrs[i] = j.resolved.Narrow(selected[i], built[i])
		}
	})
	if err := cut(); err != nil {
		return planned{}, err
	}
	log.Infof("built the units of %d suites in %.1fs", len(selected), d.Clock.Now().Sub(buildStart).Seconds())
	if err := errors.Join(narrowErrs...); err != nil {
		return planned{}, refusedError{err}
	}
	decideStart := d.Clock.Now()
	if err := d.Reuse.StartDeciding(); err != nil {
		return planned{}, fmt.Errorf("starting to decide which units an earlier run's pass covers failed: %w", err)
	}
	reuse.SideBySide(len(selected), len(selected), func(i int) {
		if buildErrs[i] != nil || ctx.Err() != nil {
			return
		}
		// Reuse after the narrowing (a targeted run reuses nothing) and
		// before confinement, which wraps each unit in its own profile.
		decided[i], decideErrs[i] = d.Reuse.Decide(selected[i], built[i], j.mode, j.sandboxErr)
		if reuse.FailsItsSuiteAlone(decideErrs[i]) {
			buildErrs[i], decideErrs[i] = decideErrs[i], nil
			return
		}
		if decideErrs[i] != nil || decided[i].AllReused() {
			return
		}
		built[i] = d.Reuse.Confine(decided[i], reuse.SkipReused(decided[i], built[i]))
	})
	if err := cut(); err != nil {
		return planned{}, err
	}
	log.Infof("decided the units of %d suites in %.1fs", len(selected), d.Clock.Now().Sub(decideStart).Seconds())
	if err := errors.Join(decideErrs...); err != nil {
		return planned{}, fmt.Errorf("deciding which units an earlier run's pass covers failed: %w", err)
	}
	// A suite every unit of which is reused does not run at all; one that
	// could not be built has no verdict, and fails below.
	var verdicts []reuse.SuiteVerdict
	var running []roster.Suite
	var runningBuilt []suites.Units
	var runningErrs []error
	for i, s := range selected {
		if buildErrs[i] == nil {
			reuse.Report(log, decided[i])
			verdicts = append(verdicts, decided[i])
			if decided[i].AllReused() {
				continue
			}
		}
		running = append(running, s)
		runningBuilt = append(runningBuilt, built[i])
		runningErrs = append(runningErrs, buildErrs[i])
	}
	selected, built, buildErrs = running, runningBuilt, runningErrs
	// THE WHOLE CHECKOUT'S PLACEMENT IS THE WHOLE-SUITE RUNS' TO ENFORCE. A
	// targeted run would derive every suite's envelope for an answer that never
	// fails it:
	// on 2026-12-24 a run of one named Go package made 33 listings, most of
	// them for this check, and waited ten minutes for their core seats while
	// it held a RAM disk.
	//
	// A SUITE WHOSE INPUTS CANNOT BE DERIVED leaves the check unmade, which
	// fails the run once its units ended, as an unplaced file does: the suite
	// may be one this run did not select, and the rest are still judged.
	out := planned{hist: hist, verdicts: verdicts}
	if checkPlaced && !j.a.Targeted {
		var err error
		out.unplaced, err = d.Reuse.Unplaced(verdicts)
		if reuse.FailsItsSuiteAlone(err) {
			out.placementErr = err
			log.Errorf("placement: which files no suite reads could not be told: %v", err)
		} else if err != nil {
			return planned{}, fmt.Errorf("the placement check could not run: %w", err)
		}
	}
	out.placed = reuse.ReportPlacement(log, out.unplaced)
	var units []suites.Units
	for i, s := range selected {
		if buildErrs[i] != nil {
			now := d.Clock.Now()
			log.Infof("%s: starting", s.Name)
			failure := fmt.Sprintf("%s could not be planned: %v", s.Name, buildErrs[i])
			log.Errorf("%s", failure)
			out.unplanned = append(out.unplanned, failure)
			log.Errorf("%s failed after 0.000s with exit code 1", s.Name)
			out.unbuilt = append(out.unbuilt, run.SuiteResult{Name: s.Name, Outcome: run.Failed, Exit: 1, Start: now, End: now})
			continue
		}
		units = append(units, built[i])
	}
	programs, err := programUnits(j.layout, selected, built, buildErrs)
	if err != nil {
		return planned{}, fmt.Errorf("planning the run's shared programs failed: %w", err)
	}
	if len(programs.Atomic) > 0 {
		units = append(units, programs)
	}
	if j.a.Coverage {
		baseline, ok, err := baselineUnit(j.layout, d, j.a.Selected, units)
		if err != nil {
			return planned{}, fmt.Errorf("planning the coverage baseline failed: %w", err)
		}
		if ok {
			units = append(units, baseline)
		} else {
			log.Infof("coverage: no run log to keep a baseline beside (testrun started directly); the all-tier baseline is not merged")
		}
	}

	chooseStart := d.Clock.Now()
	p, err := plan.Build(hist, units, d.Plan, j.a.Remeasure)
	if err != nil {
		return planned{}, fmt.Errorf("planning the run failed: %w", err)
	}
	// No unit runs while the plan is chosen, so its line says how long that took.
	choosing := d.Clock.Now().Sub(chooseStart)
	var chunkNote []string
	for group, n := range p.Chunks {
		chunkNote = append(chunkNote, fmt.Sprintf("%s=%d", group, n))
	}
	sort.Strings(chunkNote)
	log.Infof("plan: %d units on %s, predicted %.1fs, chosen in %.1fs from %d simulated; chunks: %s",
		len(p.Specs), d.Plan, p.Makespan, choosing.Seconds(), p.Simulated, strings.Join(chunkNote, " "))
	out.plan = p
	return out, nil
}

// unplannable ends a run whose SELECTED suites could not be planned: refused
// when what it was asked to run is at fault, else aborted.
func (j job) unplannable(ctx context.Context, selected []roster.Suite, err error) int {
	var refused refusedError
	if errors.As(err, &refused) {
		j.d.Log.Errorf("the selection cannot be run: %v", err)
		j.ev.Refused(err.Error())
		return 1
	}
	j.sayMet(err)
	return j.abort(ctx, selected, "%v", err)
}

// alone runs P, the run's one plan, and settles it.
func (j job) alone(ctx context.Context, selected []roster.Suite, p planned) int {
	d, a, ev, log := j.d, j.a, j.ev, j.d.Log
	profileDir, err := j.profile(&p.plan)
	if err != nil {
		return j.abort(ctx, selected, "the run cannot profile: %v", err)
	}
	// The last step a cut can stop before a plan-only run answers its plan.
	if ctx.Err() != nil {
		return j.abort(ctx, selected, "%v", planningCut{})
	}
	ev.Planned(p.plan.Specs, d.RunLog)
	if a.PlanOnly {
		// A PLAN-ONLY RUN ENDS AT ITS PLAN (testrun.v1.TestRunRequest.plan_only):
		// no unit runs, so nothing is reused, recorded or timed, and a suite
		// that could not be planned fails it as it fails a real run.
		log.Infof("plan only: %d units planned, none run", len(p.plan.Specs))
		if len(p.unbuilt) > 0 {
			ev.Ended(nil, p.unplanned, nil, "")
			return 1
		}
		ev.PlannedOnly(len(p.plan.Specs))
		return 0
	}
	ran, runErr := j.runUnits(ctx, p, ev.UnitEnded, ev.TestEnded)
	if runErr != nil {
		return j.interrupted(ran.results, p.unplanned, runErr, profileDir)
	}
	// THE RUN'S END IS STATED ONLY ONCE IT IS DECIDED. Every check after the
	// units (the history, the metrics store, the reuse record, the placement
	// check, the staged timing record) can still fail the run, and a run that
	// exits 1 must never have said it passed: on 2026-11-14 every merge gate
	// failed its placement check while `zettel test run -every-suite`
	// reported ended passed.
	code, runFailure := settleRun(ctx, d, a, ran)
	return j.ended(ran.results, p.unplanned, code, runFailure, profileDir)
}

// ended states the end of a run whose checks answered CODE and FAILURE, the
// run's own ("" for none), and answers CODE.
func (j job) ended(results []run.Result, unplanned []string, code int, failure, profileDir string) int {
	var failures []string
	if failure != "" {
		failures = append(failures, failure)
	}
	// A FAILED RUN ON A HOST THAT COULD NOT OPEN FILES SAYS SO IN ITS END, so
	// no reader takes its failed units for the tree's.
	if j.d.HostFault != nil && code != 0 {
		if cause, ok := j.d.HostFault(); ok {
			failures = append(failures, cause)
		}
	}
	j.ev.Ended(results, unplanned, failures, profileDir)
	return code
}

// interrupted ends a run cut by ERR after RESULTS. The units it never ran are
// failures of the run, so it ended failed.
func (j job) interrupted(results []run.Result, unplanned []string, err error, profileDir string) int {
	detail := fmt.Sprintf("the run was interrupted: %v", err)
	j.d.Log.Errorf("%s", detail)
	j.ev.Ended(results, append(unplanned, detail), nil, profileDir)
	return 130
}

// profile makes every unit of P, a profiling run's, write its profiles into the
// run's profiles directory, which it answers; "" for any other run.
//
// A PROFILING RUN'S UNITS ARE INSTRUMENTED BEFORE IT STATES ITS PLAN, so a run
// that cannot profile aborts as one that never planned. A plan-only run runs
// nothing, so it makes no profiles directory.
func (j job) profile(p *plan.Planned) (string, error) {
	if !j.a.Profile || j.a.PlanOnly {
		return "", nil
	}
	dir, err := profile.Dir(j.d.RunLog)
	if err != nil {
		return "", err
	}
	if p.Specs, err = profile.Apply(p.Specs, dir, os.Getenv); err != nil {
		return "", err
	}
	j.d.Log.Infof("profile: every unit's profiles land in %s, one directory per unit", dir)
	return dir, nil
}

// runUnits runs P's units, telling ENDED each one's end, and answers what
// settling them reads.
func (j job) runUnits(ctx context.Context, p planned, ended func(run.Result, []byte), testEnded func(run.Spec, unitout.Test)) (settleInputs, error) {
	d := j.d
	runner := &run.Runner{Slots: d.Slots, Plan: d.Plan, Cores: d.Cores, Exec: d.Exec, Clock: d.Clock, GoCache: d.GoCache, Log: d.Log, Ended: ended, TestEnded: testEnded, CPU: d.CPU, Used: d.Used, Pid: d.Pid}
	start := d.Clock.Now()
	results, suiteResults, err := runner.Run(ctx, p.plan.Specs)
	end := d.Clock.Now()
	return settleInputs{
		results: results, suiteResults: inRosterOrder(append(p.unbuilt, suiteResults...)),
		verdicts: p.verdicts, mode: j.mode, hist: p.hist,
		times:  runTimes{planning: j.planning, start: start, end: end, predicted: p.plan.Makespan, verdicts: p.verdicts},
		placed: p.placed, unplaced: p.unplaced, placementErr: p.placementErr,
		repo: j.layout.Repo, startBranch: j.startBranch, startCommit: j.startCommit,
	}, err
}

// settleInputs are what a run's checks after its units read.
type settleInputs struct {
	results      []run.Result
	suiteResults []run.SuiteResult
	verdicts     []reuse.SuiteVerdict
	mode         reuse.Mode
	hist         *history.Store
	times        runTimes
	placed       bool
	unplaced     []string
	// placementErr is why the placement check could not be made.
	placementErr error
	repo         string
	startBranch  string
	startCommit  string
	// earlier is a failure of the run's before these units: its first phase's
	// records (phases.go).
	earlier error
}

// settleRun records a run whose units have ended, judges it, and answers its
// exit status with the run's own failure, if any, for a person: a failure
// apart from any unit's, which the ended event carries (run_failures). A
// failed unit is no run failure: the ended event counts it.
func settleRun(ctx context.Context, d Deps, a Args, in settleInputs) (int, string) {
	log := d.Log
	fail := func(format string, args ...any) (int, string) {
		detail := fmt.Sprintf(format, args...)
		log.Errorf("%s", detail)
		return 1, detail
	}
	if err := errors.Join(in.earlier, recordRun(ctx, d, in)); err != nil {
		return fail("%v", err)
	}
	passed, failed := partition(in.suiteResults)
	if len(failed) > 0 {
		return 1, ""
	}
	if in.placementErr != nil {
		return fail("placement: which files no suite reads could not be told: %v", in.placementErr)
	}
	if !in.placed {
		return fail("placement: %d file(s) are read by no suite and listed nowhere (%s); place each in tools/test/runner/roster",
			len(in.unplaced), strings.Join(in.unplaced, ", "))
	}

	if a.Record {
		// `run` only STAGES --record: it never writes test_time.csv itself.
		// The actual CSV write is `testrun finish-record`'s alone, and
		// tools/test/test-all.sh runs it only after .claude/safe-test-run.sh's
		// git-state net has returned clean, so a run that failed or moved a
		// ref records nothing.
		if err := stageRecord(d, in.repo, a.RecordOut, in.startBranch, in.startCommit, passed); err != nil {
			return fail("staging this run's timing record failed: %v", err)
		}
	} else {
		log.Infof("timings were not recorded, pass --record only for a canonical history run")
	}
	printClosing(log, a)
	return 0, ""
}

// recordRun records a run whose units have ended (its timings, its passes, its
// use of the cores and its test times) and prints its summary.
func recordRun(ctx context.Context, d Deps, in settleInputs) error {
	// The metrics go last, so they hold how long the recording took, and go
	// whatever failed before them.
	var failures []error
	if err := in.hist.Record(plan.Measurements(in.results)); err != nil {
		failures = append(failures, fmt.Errorf("recording this run's timings in the host history failed: %w", err))
	}
	if err := d.Reuse.Record(in.mode, in.verdicts, in.results); err != nil {
		failures = append(failures, fmt.Errorf("recording this run's passes failed: %w", err))
	}
	var err error
	if in.times.uses, err = coreUses(d, in.times.planning, in.times.start, in.times.end, d.Clock.Now()); err != nil {
		failures = append(failures, err)
	}
	if err := pushTimes(ctx, d, in.results, in.suiteResults, in.times); err != nil {
		failures = append(failures, fmt.Errorf("recording this run's test times in the metrics store failed: %w", err))
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	reuse.Summarize(d.Log, in.verdicts)

	printUnitSummary(d.Log, in.results, d.Plan, in.times.start, in.times.end, in.times.predicted)
	passed, failed := partition(in.suiteResults)
	printSuiteSummaries(d.Log, passed, failed)
	return nil
}

// inRosterOrder sorts verdicts the way the roster lists their suites, so
// what a run records and reports never depends on which suite finished first.
func inRosterOrder(rs []run.SuiteResult) []run.SuiteResult {
	index := map[string]int{}
	for i, s := range roster.Suites {
		index[s.Name] = i
	}
	out := append([]run.SuiteResult(nil), rs...)
	sort.SliceStable(out, func(i, j int) bool { return index[out[i].Name] < index[out[j].Name] })
	return out
}

// suiteOutcomes is the outcome a suite's time is labeled with.
var suiteOutcomes = map[run.Outcome]string{
	run.Passed:    unitout.Pass,
	run.Failed:    unitout.Fail,
	run.Cancelled: unitout.Fail,
}

// unitOutcomes is the outcome a unit's resource use is labeled with.
var unitOutcomes = suiteOutcomes

// runTimes is what pushTimes reports of the whole run: when its units ran,
// what its plan predicted, and how many of each suite's units it reused.
type runTimes struct {
	// planning is when the run, or its phase, began to plan.
	planning   time.Time
	start, end time.Time
	predicted  float64
	verdicts   []reuse.SuiteVerdict
	// uses is how the tests used the host over each part of the run
	// (coreUses).
	uses []testtimes.CoreUse
}

// The parts of a run its use of the cores is told apart by.
const (
	planningPart  = "planning"
	testsPart     = "tests"
	recordingPart = "recording"
	wholePart     = "whole"
)

// coreUses says how steadily the tests used the cores they might have, over the
// run's planning (since PLANNED), its units and its recording, which ends NOW,
// and over all of it, and answers the same for the metrics store.
func coreUses(d Deps, planned, start, end, now time.Time) ([]testtimes.CoreUse, error) {
	parts := []string{planningPart, testsPart, recordingPart, wholePart}
	uses, err := d.CoreUses(cores.Span{From: planned, To: start}, cores.Span{From: start, To: end}, cores.Span{From: end, To: now}, cores.Span{From: planned, To: now})
	if err != nil {
		return nil, fmt.Errorf("read how the tests used the host's cores: %w", err)
	}
	out := make([]testtimes.CoreUse, len(parts))
	said := make([]string, len(parts))
	for i, u := range uses {
		out[i] = testtimes.CoreUse{Part: parts[i], Seconds: u.To.Sub(u.From).Seconds(), Known: u.Known > 0, Budget: u.Budget, Tests: u.Tests, UnderHalf: u.UnderHalf}
		said[i] = parts[i] + " " + u.Said()
	}
	d.Log.Infof("core use, every run's tests together: %s", strings.Join(said, "; "))
	return out, nil
}

// pushTimes sends every test's and every suite's time, and every unit's
// resource use, to the metrics store when the run was told to
// (Deps.Metrics), stamped with the run's end. A suite's time is its slot time
// (run.SuiteResult.UnitSeconds). A cancelled unit never ran, so it used
// nothing and is left out.
func pushTimes(ctx context.Context, d Deps, results []run.Result, suiteResults []run.SuiteResult, rt runTimes) error {
	if !d.Metrics.Enabled() {
		return nil
	}
	end := rt.end
	report := testtimes.Report{Batching: suites.BatchingLabel(roster.Suites)}
	outcome := unitout.Pass
	for _, s := range suiteResults {
		if s.Outcome != run.Passed {
			outcome = unitout.Fail
		}
	}
	var completed []cores.Completion
	suiteOf := map[string]string{}
	for _, r := range results {
		if r.Outcome != run.Cancelled {
			completed = append(completed, cores.Completion{Unit: r.Spec.ID, End: r.End})
			suiteOf[r.Spec.ID] = r.Spec.Suite
		}
	}
	admission, err := d.Admission(completed, rt.start, rt.end)
	if err != nil {
		return fmt.Errorf("measure how the CPU governor admitted the run's units: %w", err)
	}
	report.Decisions = decisions(admission.Decisions)
	report.Run = &testtimes.Run{Seconds: rt.end.Sub(rt.start).Seconds(), PredictedSeconds: rt.predicted, Outcome: outcome, IdleCapacitySeconds: admission.IdleCapacity.Seconds(), CoreUses: rt.uses,
		Merge: d.Metrics.Merge, Workspace: d.Metrics.Workspace, Gate: d.Metrics.Gate}
	for _, v := range rt.verdicts {
		report.SuiteUnits = append(report.SuiteUnits, testtimes.SuiteUnits{Suite: v.Suite.Name, Run: len(v.Units) - v.Reused(), Reused: v.Reused(), Batching: suiteBatching(d.Roster, v.Suite.Name)})
	}
	for _, r := range results {
		report.Tests = append(report.Tests, r.Tests...)
		if r.Outcome == run.Cancelled {
			continue
		}
		report.Units = append(report.Units, testtimes.Unit{
			Suite: r.Spec.Suite, ID: r.Spec.ID, Outcome: unitOutcomes[r.Outcome],
			Wall: r.Wall(), CPU: r.Usage.CPU, MaxRSSBytes: r.Usage.MaxRSSBytes,
			BlockReads: r.Usage.BlockReads, BlockWrites: r.Usage.BlockWrites,
			Programs: r.Programs, Phases: r.Phases, Timers: r.Timers,
			Admission:     unitAdmission(admission, r.Spec.ID),
			CompletionGap: completionGap(admission, r.Spec.ID, suiteOf),
		})
	}
	for _, s := range suiteResults {
		report.Suites = append(report.Suites, testtimes.Suite{Name: s.Name, Outcome: suiteOutcomes[s.Outcome], Seconds: s.UnitSeconds, Batching: suiteBatching(d.Roster, s.Name)})
	}
	if err := d.PushTimes(ctx, d.Metrics, report, end); err != nil {
		return err
	}
	d.Log.Infof("metrics: pushed %d test, %d suite and %d unit records, the run's %.1fs and %d suites' unit counts (trigger %s, batching %s)",
		len(report.Tests), len(report.Suites), len(report.Units), report.Run.Seconds, len(report.SuiteUnits), d.Metrics.Trigger, report.Batching)
	return nil
}

// unitAdmission is unit ID's admission in REP, in seconds; nil for a unit
// the run's core seats never admitted.
func unitAdmission(rep cores.AdmissionReport, id string) *testtimes.Admission {
	u, ok := rep.Units[id]
	if !ok {
		return nil
	}
	a := &testtimes.Admission{Wait: u.Wait.Seconds(), IdleGap: u.IdleGap.Seconds(), HasIdleGap: u.HasIdleGap, Holds: u.Holds, Held: map[string]float64{}}
	for reason, d := range u.Held {
		a.Held[reason] = d.Seconds()
	}
	return a
}

// decisions is each governor decision, in seconds and cores.
func decisions(entries []cores.JournalEntry) []testtimes.Decision {
	out := make([]testtimes.Decision, 0, len(entries))
	for _, e := range entries {
		out = append(out, testtimes.Decision{
			At: e.At, Cause: e.Cause, Took: e.Took.Seconds(), Since: e.Since.Seconds(), HasSince: e.Since > 0,
			Measured: e.Measured, Host: e.HostCores, Tests: e.TestsCores, Ramp: e.RampCores, Ended: e.EndedCores, Other: e.OtherCores(),
			Limits: e.Limits, Target: e.TargetCores, Ceiling: e.CeilingCores, Budget: e.BudgetCores, Waiting: e.Waiting, Admitted: e.Admitted,
			Held: e.HeldCounts(),
		})
	}
	return out
}

// completionGap is unit ID's completion gap in REP, the admitted unit's
// suite read from SUITEOF; nil when nothing waited as it completed. A reported
// unit admitted next that SUITEOF does not hold is a unit the run admitted and
// never reported, a broken invariant.
func completionGap(rep cores.AdmissionReport, id string, suiteOf map[string]string) *testtimes.CompletionGap {
	g, ok := rep.Gaps[id]
	if !ok {
		return nil
	}
	var suite string
	switch g.By {
	case cores.ByAnotherRun:
		suite = testtimes.AnotherRun
	case cores.ByRestOfRun:
		suite = testtimes.RestOfRun
	case cores.ByReported:
		if suite, ok = suiteOf[g.Admitted]; !ok {
			panic(fmt.Sprintf("cli: unit %s was admitted after unit %s completed, and the run reported no result for it", g.Admitted, id))
		}
	default:
		panic(fmt.Sprintf("cli: unit %s's completion gap ends at an admission of no known kind (%d)", id, g.By))
	}
	return &testtimes.CompletionGap{Seconds: g.Gap.Seconds(), AdmittedSuite: suite}
}

// suiteBatching is the batching label of the roster suite NAME, found by
// lookup: its own batch sizes, or testtimes.Unbatched for a suite whose files
// are not batched. A name the roster does not hold is a run that planned a
// suite it has no entry for, which is a broken invariant.
func suiteBatching(lookup func(string) (roster.Suite, bool), name string) string {
	s, ok := lookup(name)
	if !ok {
		panic(fmt.Sprintf("cli: the run reported suite %q, which the roster does not hold", name))
	}
	if !s.Batched() {
		return testtimes.Unbatched
	}
	return s.Batching().Label()
}

func partition(rs []run.SuiteResult) (passed, failed []run.SuiteResult) {
	for _, r := range rs {
		switch r.Outcome {
		case run.Passed:
			passed = append(passed, r)
		default:
			failed = append(failed, r)
		}
	}
	return
}

// printUnitSummary is the distribution report: how well the run used the
// slots it was planned on, and the units that set its length.
func printUnitSummary(log *run.Log, results []run.Result, plan sched.Capacity, start, end time.Time, predicted float64) {
	wall := end.Sub(start).Seconds()
	busy, cpu := 0.0, 0.0
	for _, r := range results {
		busy += r.Wall()
		cpu += r.Usage.CPU
	}
	average := 0.0
	if wall > 0 {
		average = cpu / wall
	}
	log.Infof("distribution: %.1fs wall (predicted %.1fs), %d units planned on %s, %.1fs unit-seconds, %.1fs cpu = %.1f cores on average",
		wall, predicted, len(results), plan, busy, cpu, average)
	log.Infof("slowest units:")
	for i, r := range run.SortedBy(results, run.Result.Wall) {
		if i == 10 {
			break
		}
		log.Infof("  %8.3fs  %s [%s] (estimated %.1fs, cpu %.1fs)", r.Wall(), r.Spec.ID, r.Spec.Suite, r.Spec.Est, r.Usage.CPU)
	}
	printMiscosted(log, results)
	if !plan.Seats {
		return
	}
	for _, r := range results {
		if line, over := overCores(r); over {
			log.Infof("%s", line)
		}
	}
}

// overCores reports a unit whose reaped processes used more cores, on
// average, than the slots it held, which is what the core seats count: half a
// core past its width, over a run long enough (above one second) for the
// average to mean something. Only CPU the unit's own process tree reaped is
// visible here; work done in a VM or by an unreaped descendant is not, which is
// why such a unit must be capped to its width by its own command line.
func overCores(r run.Result) (string, bool) {
	w := r.Wall()
	width := r.Spec.Width()
	if w <= 1 || r.Usage.CPU <= (float64(width)+0.5)*w {
		return "", false
	}
	return fmt.Sprintf("unit %s used %.1f cores on average (%.1fs cpu in %.1fs) but holds %d core slot(s): it is not pinned to its width",
		r.Spec.ID, r.Usage.CPU/w, r.Usage.CPU, w, width), true
}

// miscostedShown is how many of the units given other cores than they used are
// named, the worst first.
const miscostedShown = 10

// miscostedWall is the wall time, in seconds, that a unit must pass to be
// reported: a wrong cost of a shorter one moves few core-seconds.
const miscostedWall = 1.0

// printMiscosted names the units whose history told the wrong cores: what a
// unit is given (Unit.Cost) is what the run believes it uses, so one given too
// few overfills the host and one given too many leaves cores idle.
func printMiscosted(log *run.Log, results []run.Result) {
	var wrong []run.Result
	for _, r := range results {
		if miscosted(r) {
			wrong = append(wrong, r)
		}
	}
	if len(wrong) == 0 {
		return
	}
	log.Infof("core costs: %d of %d units used other cores than they were given; the furthest off:", len(wrong), len(results))
	off := func(r run.Result) float64 { return math.Abs(r.Usage.CPU - r.Spec.Cost()*r.Wall()) }
	for _, r := range run.SortedBy(wrong, off)[:min(miscostedShown, len(wrong))] {
		from := "its history"
		if !r.Spec.CoresMeasured {
			from = "the default, having no history of its own"
		}
		log.Infof("  unit %s [%s] used %.1f cores on average (%.1fs cpu in %.1fs) and was given %.1f from %s",
			r.Spec.ID, r.Spec.Suite, r.Usage.CPU/r.Wall(), r.Usage.CPU, r.Wall(), r.Spec.Cost(), from)
	}
}

// miscosted is whether a unit used half a core more or less, on average, than it
// was given, and half as much again or a third less, over a run longer
// than miscostedWall. Only CPU the unit's own process tree reaped is visible
// here; work done in a VM or by an unreaped descendant is not.
func miscosted(r run.Result) bool {
	if r.Wall() <= miscostedWall {
		return false
	}
	used, given := r.Usage.CPU/r.Wall(), r.Spec.Cost()
	return math.Abs(used-given) >= 0.5 && (used > given*1.5 || used < given/1.5)
}

func printSuiteSummaries(log *run.Log, passed, failed []run.SuiteResult) {
	if len(passed) > 0 {
		log.Infof("timing summary, most unit time first (%s is what --record keeps; the span depends on the interleaving)", RecordedMeasure)
		sorted := append([]run.SuiteResult(nil), passed...)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].UnitSeconds > sorted[j].UnitSeconds })
		for _, s := range sorted {
			log.Infof("timing: %s %.3fs of units over a %.3fs span", s.Name, s.UnitSeconds, s.Seconds())
		}
	}
	if len(failed) > 0 {
		log.Errorf("failure summary, %d of %d suites failed", len(failed), len(failed)+len(passed))
		for _, s := range failed {
			log.Errorf("failed: %s exit code %d after %.3fs", s.Name, s.Exit, s.Seconds())
		}
	}
}

// stageRecord re-verifies the branch and commit held steady across the
// suite run, then stages this run's timing rows at recordOut for a later
// `testrun finish-record` to commit. It never touches test_time.csv: see
// Run's "testrun run only STAGES --record" above.
func stageRecord(d Deps, repo, recordOut, startBranch, startCommit string, passed []run.SuiteResult) error {
	log := d.Log
	endBranch, endCommit, err := d.Git(repo)
	if err != nil {
		return fmt.Errorf("could not resolve the final git branch and commit: %w", err)
	}
	if endBranch != startBranch {
		return fmt.Errorf("git branch changed during tests: %s -> %s", startBranch, endBranch)
	}
	if endCommit != startCommit {
		return fmt.Errorf("git commit changed during tests: %s -> %s", startCommit, endCommit)
	}
	now := d.Clock.Now()
	runID := RunID(now, startCommit, d.Pid)
	var rows []TimingRow
	for _, s := range passed {
		rows = append(rows, TimingRow{
			RunID: runID, RecordedAt: now.UTC().Format("2006-01-02T15:04:05Z"),
			Commit: startCommit, Branch: startBranch, Suite: s.Name,
			Seconds: s.UnitSeconds, Measure: RecordedMeasure,
		})
	}
	if err := WritePendingRecord(recordOut, PendingRecord{RunID: runID, Branch: startBranch, Commit: startCommit, Rows: rows}); err != nil {
		return err
	}
	log.Infof("staged %d suite timings at %s for `testrun finish-record` to commit", len(rows), recordOut)
	return nil
}

// FinishRecord is the second half of a --record run: it commits a prior
// `testrun run --record`'s staged rows to test_time.csv and prints the
// regression report, from OUTSIDE the git-state net the suite run itself
// ran inside. It re-checks the branch and commit against what was staged,
// so a commit that moved in the (very short) window between the net's
// clean exit and this call still records nothing rather than mis-attributing
// a row.
func FinishRecord(d Deps, moduleRoot, recordOut string) int {
	log := d.Log
	p, err := ReadPendingRecord(recordOut)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	branch, commit, err := d.Git(moduleRoot)
	if err != nil {
		log.Errorf("could not resolve the current git branch and commit: %v", err)
		return 1
	}
	if branch != p.Branch || commit != p.Commit {
		log.Errorf("git branch/commit moved since the staged run finished: %s@%s -> %s@%s; recording nothing", p.Branch, p.Commit, branch, commit)
		return 1
	}
	csvPath := filepath.Join(moduleRoot, "tools", "test", "test_time.csv")
	if err := ValidateCSV(csvPath); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	if err := AppendTimings(csvPath, p.Rows); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	log.Infof("recorded %d suite timings in %s", len(p.Rows), csvPath)
	lines, err := Regressions(csvPath, p.RunID, p.Branch)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	for _, l := range lines {
		log.Infof("%s", l)
	}
	return 0
}

// printClosing names the suites that passed and, for a selected run, the
// ones it did not select.
func printClosing(log *run.Log, a Args) {
	if len(a.Selected) == 0 {
		log.Infof("all Zettel test suites passed")
		return
	}
	log.Infof("selected Zettel suites passed: %s", strings.Join(a.Selected, " "))
	var skipped []string
	for _, s := range roster.Suites {
		if !a.Selects(s.Name) {
			skipped = append(skipped, s.Name)
		}
	}
	if len(skipped) == 0 {
		skipped = []string{"none"}
	}
	log.Infof("not selected, NOT run: %s", strings.Join(skipped, " "))
}

// BaselineUnitID is a coverage run's last unit, which merges every counter
// the run wrote into each coverage system's all-tier statement coverage.
const BaselineUnitID = "coverage:baseline"

// BaselineFile is where a coverage run writes its merged baseline: beside
// its own log, so it outlives the run's scratch directory.
func BaselineFile(runLog string) string {
	return filepath.Join(filepath.Dir(runLog), "coverage-baseline.json")
}

// baselineUnit is the coverage run's baseline merge, after every chunk and
// every coverage report of the run, told the run's selection (empty: every
// suite) so it holds only the selected suites' tiers to being measured.
// false when the run has no log to keep it beside.
func baselineUnit(layout suites.Layout, d Deps, selected []string, planned []suites.Units) (suites.Units, bool, error) {
	if d.RunLog == "" {
		return suites.Units{}, false, nil
	}
	_, commit, err := d.Git(layout.Repo)
	if err != nil {
		return suites.Units{}, false, fmt.Errorf("resolve the commit the coverage run measures: %w", err)
	}
	var deps []string
	for _, u := range planned {
		for _, sp := range u.Splits {
			deps = append(deps, sp.Group)
		}
		for _, at := range u.Atomic {
			if strings.HasSuffix(at.ID, ":coverage") {
				deps = append(deps, at.ID)
			}
		}
	}
	argv := []string{d.Self, "coverage-baseline", "-module", layout.Repo, "-work", layout.Work, "-commit", commit, "-out", BaselineFile(d.RunLog)}
	sp := run.Spec{
		Argv: append(argv, cover.SelectionOf(selected).Args()...),
		Dir:  layout.Repo,
		Env:  suites.PinnedEnv(),
	}
	sp.ID, sp.Suite, sp.Deps = BaselineUnitID, "coverage", deps
	return suites.Units{Atomic: []run.Spec{sp}}, true, nil
}

// programUnits is the run's one build of every shared program a planned suite
// runs (roster.Programs). A program is reported under its own system's suite
// when that suite runs, and otherwise under the first running suite, in
// roster order, that runs it: a suite the run reused or never selected must
// not gain a verdict from a build it did not ask for.
func programUnits(layout suites.Layout, selected []roster.Suite, built []suites.Units, buildErrs []error) (suites.Units, error) {
	running := map[string]bool{}
	for _, s := range selected {
		running[s.Name] = true
	}
	var needed []string
	firstConsumer := map[string]string{}
	for i, s := range selected {
		if buildErrs[i] != nil {
			continue
		}
		for _, name := range built[i].Programs {
			needed = append(needed, name)
			if _, ok := firstConsumer[name]; !ok {
				firstConsumer[name] = s.Name
			}
		}
	}
	specs, err := suites.ProgramUnits(layout, needed, func(p roster.Program) string {
		if running[p.Owner] {
			return p.Owner
		}
		return firstConsumer[p.Name]
	})
	if err != nil {
		return suites.Units{}, err
	}
	return suites.Units{Atomic: specs}, nil
}

// prune drops every case a rerun names that the tree no longer holds
// (selection.Prune), stating the dropped cases before anything is planned.
// It answers the request left to run, or nil and the exit status of a run
// that ends here: refused when a selection names no one case or every case
// was dropped, aborted when a listing failed.
func prune(ctx context.Context, d Deps, ev *events.Emitter, req *testrunv1.TestRunRequest, moduleRoot string, abort func(string, ...any) int) (*testrunv1.TestRunRequest, int) {
	layout := suites.Layout{Repo: moduleRoot, Work: d.Work, Self: d.Self}
	kept, dropped, err := selection.Prune(req, layout, d.Lister)
	switch {
	case err == nil && ctx.Err() != nil:
		return nil, abort("the rerun's cases were listed, and none is planned")
	case errors.Is(err, selection.ErrNotOneCase):
		d.Log.Errorf("the rerun cannot be run: %v", err)
		ev.Refused(err.Error())
		return nil, 1
	case err != nil:
		return nil, abort("the rerun could not list the cases the tree holds: %v", err)
	}
	if len(dropped) > 0 {
		cases := make([]*testrunv1.TestRunDroppedCase, len(dropped))
		for i, c := range dropped {
			d.Log.Infof("the rerun dropped %s: %s", selection.Describe(&testrunv1.TestRunRequest{Selections: []*testrunv1.TestSelection{c.Selection}}), c.Detail)
			cases[i] = &testrunv1.TestRunDroppedCase{Selection: c.Selection, Detail: c.Detail}
		}
		ev.Dropped(cases)
	}
	if len(kept.GetSelections()) == 0 {
		detail := fmt.Sprintf("the tree holds none of the rerun's %d cases any more", len(dropped))
		d.Log.Errorf("the rerun cannot be run: %s", detail)
		ev.RefusedNothingLeft(detail)
		return nil, 1
	}
	return kept, 0
}
