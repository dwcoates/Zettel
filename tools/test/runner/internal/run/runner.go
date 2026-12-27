// Package run executes a planned set of units on the cores the host gives them
// and reports them in the shape tools/test/test-all.sh always has: one "starting"
// line per suite, followed by its "N units planned" line, one verdict line per
// suite, then the summaries.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/unitout"

	"zettel/logging/clock"
	"zettel/logging/clock/census"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/testtimes"
	"zettel/testrun/internal/verdict"
	"zettel/testrun/testenv"
)

// Spec is one unit and the process that runs it.
type Spec struct {
	sched.Unit
	Argv []string
	Dir  string
	// Env is added to the runner's own environment.
	Env []string
	// KillSignal is the signal the unit's process group is sent when it is
	// killed, at its bound or at the run's interrupt; SIGKILL follows after
	// the grace (OSExec.Grace). Zero is SIGTERM. A Go test unit's is SIGQUIT
	// (suites' Go chunks), so a unit killed where it hung prints every
	// goroutine's stack.
	KillSignal syscall.Signal
	// Stream, when set, answers a reader of the unit's output as it is
	// written: fed each line, it answers the tests that ended with it
	// (Runner.TestEnded). Tests stays the unit's whole account.
	Stream func() unitout.Reader
	// Output, when set, is given each piece of the unit's output as it is
	// written, all of it before the process's Wait returns, from one goroutine.
	// The Runner sets it from Stream.
	Output func([]byte)
	// Bound is the unit's time limit: a unit still running at it is killed
	// and fails. REQUIRED, positive: every unit is bounded (plan.Build sizes
	// it from the unit's expected time), and a run refuses a unit without
	// one.
	Bound time.Duration
	// Expected is the expected time Bound was sized from, which a unit that
	// ran past its bound is reported against.
	Expected time.Duration
	// ExpectedCPU is the CPU seconds the unit is expected to use, its
	// expected time at its expected cores (plan.Build). A unit running past
	// Bound is killed only once it has used CPU past BoundFactor times it,
	// or has stopped using any, or has run to its hard wall limit
	// (HardWallFactor times Bound). Zero means the CPU is not known, and the
	// unit is killed at Bound.
	ExpectedCPU float64
	// CoresMeasured is whether Cores (sched.Unit, REQUIRED, positive) is the unit's own history and not the
	// default, or a measurement the run was asked to take again: a unit never
	// measured may wait by design, and is given longer (idleWindow).
	CoresMeasured bool
	// OneThread is a unit whose work is one single-threaded process, which uses
	// one core until its history says otherwise (plan.expectedCores).
	OneThread bool
	// Items parses the unit's output into seconds per item, for the history.
	// Nil for a unit that is not a chunk.
	Items func(output []byte) (map[string]float64, error)
	// Tests parses the unit's output into every individual test's time, for
	// the metrics store (testtimes), given whether the unit passed. Nil for a
	// unit that runs no tests of its own.
	Tests func(output []byte, passed bool) ([]unitout.Test, error)
	// Display, when set, is what of the unit's output the run log shows,
	// given whether the unit passed. Nil shows it whole.
	Display func(output []byte, passed bool) []byte
	// NamesTests marks a chunk a selection narrowed to named tests: one that
	// runs none of them fails, never passes on nothing (2026-11-15: a
	// multi-file ERT selection handed the names to the wrong file and passed
	// on zero tests).
	NamesTests bool
	// Profiler is how a profiling run profiles the unit's own process
	// (internal/profile). NoProfiler profiles only the production processes
	// its tests start, which every unit of a profiling run is told the
	// directory of.
	Profiler Profiler
	// InputsDigest is the reuse key the unit is confined to (reuse.Confine):
	// the digest of every input its tests may read. Empty for a unit run
	// unconfined, whose inputs nothing pins. Its verdict event carries it
	// (testrun.v1.TestRunUnitEnded.inputs_digest), so a test that fails and
	// then passes under one digest is known to have failed for no change of
	// what it ran.
	InputsDigest string
	// MemberDigests are a batch's files' own reuse keys (reuse.Confine), each
	// file's digest of the inputs it reads, whichever batch runs it. A test of
	// a batch is under its file's digest (unitout.Test.File), every other
	// confined unit's test under InputsDigest. Nil for a unit that is no
	// batch, or runs unconfined.
	MemberDigests map[string]string
	// Reads is the file the unit's harness records its test files' reads of
	// the checkout in (tools/test/runner/vitest/file-reads.mjs), "" for a unit whose
	// harness records none. CheckReads judges the record of a confined unit
	// that passed (reuse.Confine): an error fails it. Nil for a unit whose
	// reads its profile alone judges.
	Reads      string
	CheckReads func() error
	// Packages is how many Go packages a module's build or vet unit covers,
	// which decides, with how many it works on at a time (sched.Unit.Abreast),
	// how long it takes and how many cores it uses: its history is kept by both
	// (plan.HistoryKey, plan.SizedCoresKey). Zero for every other unit.
	Packages int
	// Keeps marks a unit that keeps what it makes from run to run
	// (roster.Suite.Keeps), so one that finds nothing kept takes many times as
	// long as its history says (plan.coldFloor).
	Keeps bool
	// GroupItems is how many items a chunk's whole group runs in this run,
	// however many chunks they are cut into: the group's cores are kept by it
	// (plan.SizedCoresKey). plan.Build sets it on every chunk. Zero for a unit
	// that is not a chunk.
	GroupItems int
	// Phases is the file the unit's harness appends the CPU of its phases to
	// (testenv.PhasesOut), which the runner reads into Result.Phases when the
	// unit ends. "" for a unit whose harness records none.
	Phases string
	// Timers is the file every Go process of the unit writes the timers that
	// ran out into (census.Env), which the runner reads into Result.Timers when
	// the unit ends. "" for a unit that runs no Go tests.
	Timers string
	// UnitTier marks a chunk of unit tests: a Go package's whose tests run no
	// program of ours, so every wait in them is one a test can end or move. One
	// that passed though a wait of census.Limit or more ran out in it fails
	// (census.Refuse).
	UnitTier bool
	// Widths are the wider ways the unit's go command may run on the core budget,
	// the smallest budget first, each with the limits it is then held to. Env
	// pins it for every other run. The suite says what each takes (sched.Wider's
	// Budget and Abreast, and Env), and plan.Build the rest.
	Widths []Width
}

// Width is one wider way a unit runs, as the fields of Spec it changes.
type Width struct {
	sched.Wider
	// Env is added after the spec's own, whose bindings it replaces.
	Env []string
	// Bound, Expected, ExpectedCPU and CoresMeasured are the spec's at this
	// width.
	Bound, Expected time.Duration
	ExpectedCPU     float64
	CoresMeasured   bool
}

// At is the spec as it runs at width w.
func (s Spec) At(w Width) Spec {
	s.Abreast, s.Est, s.Cores = w.Abreast, w.Est, w.Cores
	s.Env = slices.Concat(s.Env, w.Env)
	s.Bound, s.Expected, s.ExpectedCPU, s.CoresMeasured = w.Bound, w.Expected, w.ExpectedCPU, w.CoresMeasured
	s.Wider, s.Widths = nil, nil
	return s
}

// As is the spec as it runs once granted as u (cores.Grant): at the width the
// cores it got are for. It panics on a width the spec has no pins for, which only
// Widths can have offered.
func (s Spec) As(u sched.Unit) Spec {
	if u.Abreast == s.Abreast {
		return s
	}
	for _, w := range s.Widths {
		if w.Abreast == u.Abreast {
			return s.At(w)
		}
	}
	panic(fmt.Sprintf("run: unit %s was given the cores to work on %d packages at a time, a width it has no pins for", s.ID, u.Abreast))
}

// Profiler is how a unit's own process writes a CPU profile.
type Profiler int

const (
	// NoProfiler is a unit whose own process is not profiled.
	NoProfiler Profiler = iota
	// GoTestProfiler is a Go test binary: `-test.cpuprofile`.
	GoTestProfiler
	// NodeProfiler is node and every node process it starts (vitest's
	// workers): `--cpu-prof` through NODE_OPTIONS.
	NodeProfiler
)

// Usage is what a unit's process and its reaped descendants used, as the
// kernel's wait accounting reports it.
type Usage struct {
	// CPU is user plus system seconds.
	CPU float64
	// MaxRSSBytes is the largest resident set of the process or any one
	// descendant it reaped.
	MaxRSSBytes int64
	// BlockReads and BlockWrites are the block input and output operations
	// that went to storage (the kernel's ru_inblock and ru_oublock).
	BlockReads, BlockWrites int64
}

// Process is one started unit.
type Process interface {
	// Wait blocks until the process exits and returns its exit status and
	// what it and its reaped descendants used.
	Wait() (exit int, usage Usage, err error)
	// Kill stops the process and everything it started.
	Kill()
}

// Executor starts a unit's process with its output going to out.
type Executor interface {
	Start(spec Spec, out *bytes.Buffer) (Process, error)
}

// Outcome is how a unit ended.
type Outcome int

const (
	Passed Outcome = iota
	Failed
	Cancelled
)

// Result is one unit's record.
type Result struct {
	Spec       Spec
	Outcome    Outcome
	Exit       int
	Start, End time.Time
	// Usage is what the unit's process used.
	Usage Usage
	// Items are the per-item seconds the unit's output reported.
	Items map[string]float64
	// Tests are the individual tests' times the unit's output reported.
	Tests []unitout.Test
	// Programs is the unit's CPU by program label (testtimes.UnitPrograms),
	// when the runner measured the unit's tree (Runner.CPU).
	Programs map[string]float64
	// Phases is the CPU the unit's harness told apart in each phase
	// (testenv.ReadPhases of Spec.Phases).
	Phases map[string]float64
	// Timers is what fired in the unit's processes, by kind and by the function
	// that armed it (census.Read of Spec.Timers).
	Timers []census.Count
	// CancelledBy names the failed dependency of a cancelled unit.
	CancelledBy string
	// TimedOut is a unit killed because it ran past its Bound.
	TimedOut bool
}

// Wall is the unit's wall time in seconds.
func (r Result) Wall() float64 { return r.End.Sub(r.Start).Seconds() }

// SuiteResult is one suite's verdict.
type SuiteResult struct {
	Name       string
	Outcome    Outcome
	Exit       int
	Start, End time.Time
	// UnitSeconds is the sum of the suite's own units' wall times: the slot
	// time the suite occupied. Unlike the span, it does not grow while the
	// suite's next unit waits for a slot another suite holds.
	UnitSeconds float64
}

// Seconds is the suite's wall span, first unit start to last unit end. It
// depends on how the scheduler interleaved every suite in the run.
func (s SuiteResult) Seconds() float64 { return s.End.Sub(s.Start).Seconds() }

// Cores hands out the host's cores, shared by every run on the host
// (cores.Host). Next blocks until the run's next unit has its cores and
// answers which it is, or cores.ErrNoUnit when none of them may be asked for
// until a unit of the run ends. It ends once the run is cut (cores.Host.Cut,
// seats.ErrCut): a stopped run waits for the answer of the ask in flight.
type Cores interface {
	Next(cores.Ask) (cores.Grant, error)
	// Leave gives up the place the run keeps between its asks. The run calls it
	// once no unit is left to ask for, while no ask is in flight.
	Leave() error
}

// Runner runs units.
type Runner struct {
	// Slots is how many slots of units may run at once while they hold core
	// seats: the host's pool of them.
	Slots int
	// Plan is what the run was planned on, which its units are ordered for as
	// the planner's simulation ordered them (sched.Queue).
	Plan sched.Capacity
	// Cores is where a unit's cores come from: it starts only once it holds
	// them, and gives them back when it exits.
	Cores Cores
	Exec  Executor
	// Clock times each unit and holds it to its time limit.
	Clock clock.Clock
	// GoCache fixes each unit's deadline once the host's Go build cache
	// cannot fall due for its trim before it (gocache.Guard).
	GoCache GoCache
	Log     *Log
	// Ended, when set, is told each unit's result as its verdict is
	// reported, with the unit's output as the run log shows it (Spec.Display;
	// nil for a unit that never started): a caller streaming the run's
	// progress (events.Emitter).
	Ended func(res Result, output []byte)
	// TestEnded, when set, is told each test of a unit as the unit's output
	// says it ended (Spec.Stream), and, before the unit's Ended, every test
	// the output had not said by then: each once. Units run together call it
	// from their own goroutines at once.
	TestEnded func(spec Spec, t unitout.Test)
	// CPU, when set, answers the CPU each unit's tree used over time, which
	// each of the unit's tests is given its share of
	// (testtimes.AttributeCPU). Nil measures no test's CPU.
	CPU UnitCPU
	// Used answers the CPU each running unit's tree has used so far, which
	// tells a unit starved of CPU from one that hangs when its Bound passes
	// (cputime.Meter). Nil kills every unit at its Bound.
	Used UnitCPUUsed
	// Pid is this run's process, whose units' trees the runner tags
	// (cores.UnitEnvEntry): EVERY UNIT IS TAGGED, measured or not, since the
	// CPU governor tells a just-started unit's use apart by its tag.
	Pid int
}

// UnitCPU answers what each unit's tagged processes used over time
// (cputime.Sampler).
type UnitCPU interface {
	// Take answers unit ID's CPU intervals and forgets them.
	Take(id string) []testtimes.CPUSlice
}

// UnitCPUUsed answers the CPU a running unit has used (cputime.Meter).
type UnitCPUUsed interface {
	// Used is what unit ID's tagged processes have used since it started, an
	// error when it is not known.
	Used(id string) (UnitUse, error)
}

// UnitUse is what one unit's tree has used, as of one read.
type UnitUse struct {
	// CPU is the CPU seconds it has used.
	CPU float64
	// Moved is every change of CPU added up, a fall as much as a rise: a child
	// that has exited and is not yet reaped takes its CPU out of the unit's
	// until its parent reaps it, and the unit was at work all the same.
	Moved float64
	// Seen is how long its processes have been watched: the time between every
	// two good reads in a row that both found one alive, a failed read between
	// them included, since the later one counts its CPU. The time since the
	// last good read, or on either side of one that found none, is not in it.
	Seen time.Duration
	// Reads is how many good reads of the host had been taken, whether or not
	// they found the unit. It is told beside ErrUnitUnseen too.
	Reads int
}

// ErrStopped is a GoCache.Deadline that ended because the run did.
var ErrStopped = errors.New("the run was stopped")

// ErrUnitUnseen is a unit no read of the CPU has found a process of, which is
// all that can be said of one that started since the last read.
var ErrUnitUnseen = errors.New("no process of the unit was found by any read")

// GoCache keeps cmd/go's trim of the build cache every unit's go commands
// share out of their time limits (gocache.Guard).
type GoCache interface {
	// Deadline answers when a unit bounded by bound is killed, once the
	// cache's trim cannot fall due before then, trimming it first when it
	// would.
	// It ends once ctx, the run's own, does, and then answers ErrStopped.
	Deadline(ctx context.Context, unit string, bound time.Duration) (time.Time, error)
}

// grant is a unit's answer from the host's core pool and its Go cache.
type grant struct {
	id string
	// spec is the unit as its cores let it run (Spec.As), set when it may start.
	spec    Spec
	release func() error
	// deadline is when the unit is killed (GoCache.Deadline).
	deadline time.Time
	err      error
}

type completion struct {
	id     string
	exit   int
	usage  Usage
	err    error
	output *bytes.Buffer
	// timedOut is a unit killed at its time limit.
	timedOut bool
}

// Run executes every spec and returns per-unit results in completion order
// and per-suite verdicts in the order suites first started. A unit that
// cannot be started at all is a failed unit, reported like any other.
//
// Cancelling ctx kills every running unit and returns ctx's error once they
// have all exited.
func (r *Runner) Run(ctx context.Context, specs []Spec) ([]Result, []SuiteResult, error) {
	if r.Slots < 1 {
		return nil, nil, fmt.Errorf("run: need at least one slot, got %d", r.Slots)
	}
	if r.Cores == nil {
		return nil, nil, fmt.Errorf("run: no host core pool to hold the units' cores")
	}
	if r.Clock == nil {
		return nil, nil, fmt.Errorf("run: no timer to hold the units to their time limits")
	}
	if r.GoCache == nil {
		return nil, nil, fmt.Errorf("run: no Go cache guard to keep its trim out of the units' time limits")
	}
	for _, s := range specs {
		if s.Bound <= 0 {
			return nil, nil, fmt.Errorf("run: unit %s (%s) has no time limit (bound %v); every unit is bounded", s.ID, s.Suite, s.Bound)
		}
		if s.Cores <= 0 {
			return nil, nil, fmt.Errorf("run: unit %s (%s) has no expected cores (%v); every unit is given its cores by them", s.ID, s.Suite, s.Cores)
		}
		if err := s.checkWidths(); err != nil {
			return nil, nil, err
		}
		for _, kv := range s.Env {
			if strings.HasPrefix(kv, "GOCACHE=") {
				return nil, nil, fmt.Errorf("run: unit %s (%s) sets its own %s, whose trim the run's Go cache guard does not keep out of its time limit", s.ID, s.Suite, kv)
			}
		}
	}
	units := make([]sched.Unit, len(specs))
	byID := map[string]Spec{}
	suiteUnits := map[string]int{}
	for i, s := range specs {
		units[i] = s.Unit
		byID[s.ID] = s
		suiteUnits[s.Suite]++
	}
	if err := sched.CheckWidths(units, r.Slots); err != nil {
		return nil, nil, fmt.Errorf("run: %w", err)
	}
	q, err := sched.NewQueue(units, r.Plan)
	if err != nil {
		return nil, nil, err
	}

	var (
		results   []Result
		suites    = map[string]*SuiteResult{}
		order     []string
		remaining = maps.Clone(suiteUnits)
		running   = map[string]Process{}
		starts    = map[string]time.Time{}
		releases  = map[string]func() error{}
		done      = make(chan completion)
		// granted is buffered so the one ask in flight can always deliver
		// its answer, even after a cancelled run stopped reading.
		granted = make(chan grant, 1)
	)

	suiteOf := func(name string, at time.Time) *SuiteResult {
		sr, ok := suites[name]
		if !ok {
			sr = &SuiteResult{Name: name, Outcome: Passed, Start: at}
			suites[name] = sr
			order = append(order, name)
			r.Log.Infof("%s: starting", name)
			// How many units the suite runs, so a reader of the run (the
			// merge gate's tests tab) can count its unit verdicts against it.
			r.Log.Infof("%s: %d units planned", name, suiteUnits[name])
		}
		return sr
	}
	finishUnit := func(res Result) {
		results = append(results, res)
		sr := suiteOf(res.Spec.Suite, res.Start)
		if res.End.After(sr.End) {
			sr.End = res.End
		}
		sr.UnitSeconds += res.Wall()
		switch {
		case res.Outcome == Failed && sr.Outcome != Failed:
			sr.Outcome, sr.Exit = Failed, res.Exit
		case res.Outcome == Cancelled && sr.Outcome != Failed:
			sr.Outcome, sr.Exit = Failed, 1
		}
		remaining[res.Spec.Suite]--
		if remaining[res.Spec.Suite] == 0 {
			r.reportSuite(*sr)
		}
	}

	// unstarted ends a unit that never ran, as a failed unit reported like
	// any other.
	unstarted := func(s Spec, err error, out *bytes.Buffer) {
		r.Log.Errorf("unit %s (%s) could not start: %v", s.ID, s.Suite, err)
		go func() { done <- completion{id: s.ID, exit: -1, err: err, output: out} }()
	}
	begin := func(s Spec) {
		now := r.Clock.Now()
		suiteOf(s.Suite, now)
		starts[s.ID] = now
	}
	streams := map[string]*streamed{}
	start := func(s Spec, deadline time.Time) {
		begin(s)
		if s.Abreast > 0 {
			r.Log.Infof("unit %s (%s) works on %d packages at a time, for %.1f cores", s.ID, s.Suite, s.Abreast, s.Cost())
		}
		s.Env = append(append([]string(nil), s.Env...), cores.UnitEnvEntry(r.Pid, s.ID))
		out := &bytes.Buffer{}
		if r.TestEnded != nil {
			st := newStreamed(s, r.TestEnded)
			streams[s.ID] = st
			if st.reader != nil {
				s.Output = st.feed
			}
		}
		p, err := r.Exec.Start(s, out)
		if err != nil {
			unstarted(s, err, out)
			return
		}
		running[s.ID] = p
		go r.await(s, deadline, p, out, done)
	}

	inFlight, used := 0, 0
	// asking is the ask in flight, nil for none; barred is whether no unit may
	// be asked for until one ends; ended counts the units that have.
	var asking *ask
	barred, ended := false, 0
	// changed tells the ask in flight that units became ready.
	changed := make(chan struct{}, 1)
	// stopped ends a run whose context ended: it kills what runs, drops the
	// ask in flight, whose answer is GOT when it has come, and answers for Run.
	stopped := func(got *grant) ([]Result, []SuiteResult, error) {
		// WHAT A STOPPED RUN WAS WAITING FOR is said before anything is
		// killed, and in the error it returns: a unit's output is shown
		// only once it ends, so nothing else names one that never did.
		left := r.leftRunning(byID, starts, running)
		if asking != nil {
			left += fmt.Sprintf("; unit %s waited for its cores", asking.head())
		}
		r.Log.Errorf("the run is stopped with %d units still running: %s", len(running), left)
		for _, p := range running {
			p.Kill()
		}
		if asking != nil {
			// THE ASK IN FLIGHT IS ANSWERED FOR, not left to the process's
			// exit: it ends with the run (Cores, GoCache), and whatever cores
			// it took go back here.
			if got == nil {
				g := <-granted
				got = &g
			}
			r.dropGrant(*got)
		}
		r.leave()
		for inFlight > 0 {
			c := <-done
			inFlight--
			r.reportStopped(byID[c.id], c)
		}
		for id, release := range releases {
			r.releaseCores(id, release)
		}
		return results, r.suiteList(suites, order), fmt.Errorf("%w with %d units still running: %s", ctx.Err(), len(running), left)
	}

	// ONE ASK AT A TIME, IN THE QUEUE'S ORDER. The run asks for the cores of
	// its next unit while it keeps reaping the units already going. Of the core
	// budget, which unit that is is decided as its cores are granted
	// (sched.Queue.Pick); of the core seats, as the ask begins, and nothing
	// behind it is asked for until it has them.
	for {
		if _, ready := q.Head(); ready && ctx.Err() == nil && asking == nil && !barred {
			asking = &ask{queue: q, free: r.Slots - used, ended: ended}
			go func(a *ask) {
				got, err := r.Cores.Next(cores.Ask{Budget: a.budget, Seats: a.seats, Head: a.head, Changed: changed})
				g := grant{id: got.Unit.ID, release: got.Release, err: err}
				if err != nil {
					granted <- g
					return
				}
				// THE DEADLINE IS FIXED HERE, after the unit holds its cores
				// and before it starts, so the Go cache's trim cannot fall
				// due while the unit may still be running. The run keeps its
				// place meanwhile: a trim, once a day and bounded, holds up
				// the runs behind this one as it holds up this one.
				g.spec = byID[g.id].As(got.Unit)
				if g.deadline, err = r.GoCache.Deadline(ctx, g.id, g.spec.Bound); err != nil {
					r.releaseCores(g.id, g.release)
					g = grant{id: g.id, err: err}
				}
				granted <- g
			}(asking)
		}
		if asking == nil {
			// NOTHING TO ASK FOR: the run gives up its place among the runs
			// until a unit is ready again.
			r.leave()
		}
		if inFlight == 0 && asking == nil {
			break
		}
		var c completion
		select {
		case g := <-granted:
			if ctx.Err() != nil {
				// The answer came with the cut: nothing starts on it.
				return stopped(&g)
			}
			if errors.Is(g.err, cores.ErrNoUnit) {
				// A unit that ended since the ask began may have made room, and
				// the next one to end lifts the bar.
				barred = ended == asking.ended
				asking = nil
				continue
			}
			asking = nil
			if g.id == "" {
				// It failed before a unit was picked, so it is the next unit's
				// failure.
				u, ok := q.Next(math.MaxInt)
				if !ok {
					panic("run: an ask for cores failed with no unit ready, and one asks only while one is")
				}
				g.id = u.ID
			}
			inFlight++
			used += byID[g.id].Width()
			if g.err != nil {
				begin(byID[g.id])
				unstarted(byID[g.id], g.err, &bytes.Buffer{})
				continue
			}
			releases[g.id] = g.release
			// What ends is the unit as it ran, whose width its history is kept by.
			byID[g.id] = g.spec
			start(g.spec, g.deadline)
			continue
		case c = <-done:
		case <-ctx.Done():
			return stopped(nil)
		}
		inFlight--
		barred, ended = false, ended+1
		delete(running, c.id)
		if release, ok := releases[c.id]; ok {
			delete(releases, c.id)
			r.releaseCores(c.id, release)
		}
		spec := byID[c.id]
		used -= spec.Width()
		res := Result{Spec: spec, Start: starts[c.id], End: r.Clock.Now(), Usage: c.usage, TimedOut: c.timedOut}
		// EVERY PASS OR FAILURE IS THE VERDICT PACKAGE'S, whose code every
		// unit's reuse key holds. This loop only reads what it judges.
		judged := verdict.Exited(c.exit, c.timedOut, c.err)
		if !c.timedOut && c.err != nil {
			r.Log.Errorf("unit %s (%s) could not be waited on: %v", c.id, spec.Suite, c.err)
		}
		if judged.Passed && spec.Items != nil {
			items, err := spec.Items(c.output.Bytes())
			if err != nil {
				r.Log.Errorf("unit %s (%s) passed but its item timings are unreadable: %v", c.id, spec.Suite, err)
			}
			judged = judged.Reported(err)
			res.Items = items
		}
		if spec.Tests != nil {
			tests, err := spec.Tests(c.output.Bytes(), judged.Passed)
			switch {
			case err != nil && judged.Passed:
				r.Log.Errorf("unit %s (%s) passed but its test timings are unreadable: %v", c.id, spec.Suite, err)
			case err != nil:
				// A unit that failed may have stopped before it reported its
				// tests; its failure is the error, recorded with its verdict.
				r.Log.Infof("unit %s (%s) failed, and its test timings are unreadable: %v", c.id, spec.Suite, err)
			}
			judged = judged.Reported(err)
			res.Tests = tests
			if st := streams[c.id]; st != nil {
				st.rest(tests)
			}
		}
		if r.CPU != nil {
			intervals := r.CPU.Take(c.id)
			res.Programs = testtimes.UnitPrograms(intervals, res.Usage.CPU, res.Start, res.End)
			err := testtimes.AttributeCPU(res.Tests, intervals, res.Usage.CPU, res.Start, res.End)
			if err != nil {
				r.Log.Errorf("unit %s (%s) reported tests whose CPU cannot be told apart (%d tests, %d CPU intervals, %.3fs CPU): %v", c.id, spec.Suite, len(res.Tests), len(intervals), res.Usage.CPU, err)
			}
			judged = judged.Reported(err)
		}
		if judged.Passed && spec.CheckReads != nil {
			err := spec.CheckReads()
			if err != nil {
				r.refusePass(c.id, spec.Suite, "its files' reads", err, c.output)
			}
			judged = judged.Reported(err)
		}
		if spec.Phases != "" {
			phases, err := testenv.ReadPhases(spec.Phases)
			if err != nil {
				r.Log.Errorf("unit %s (%s) wrote phase CPU the runner cannot read: %v", c.id, spec.Suite, err)
			}
			judged = judged.Reported(err)
			res.Phases = phases
		}
		if spec.Timers != "" {
			timers, err := census.Read(spec.Timers)
			if err != nil {
				r.Log.Errorf("unit %s (%s) wrote a timer census the runner cannot read: %v", c.id, spec.Suite, err)
			}
			judged = judged.Reported(err)
			res.Timers = timers
			for _, wait := range waitsRunOut(timers) {
				r.Log.Infof("unit %s [%s] sat through %s", c.id, spec.Suite, wait)
			}
			if judged.Passed && spec.UnitTier {
				err := census.Refuse(timers)
				if err != nil {
					r.refusePass(c.id, spec.Suite, "its waits", err, c.output)
				}
				judged = judged.Reported(err)
			}
		}
		// A TEST THE RUNNER SKIPPED NEVER RAN: a vitest name that matched
		// nothing reports every test of its file skipped (2026-11-21: a
		// named run of test/metaprompt.test.ts skipped all 49 and passed).
		if spec.NamesTests {
			ran := 0
			for _, t := range res.Tests {
				if t.Outcome != unitout.Skip {
					ran++
				}
			}
			named := judged.RanNamed(ran)
			if judged.Passed && !named.Passed {
				r.Log.Errorf("unit %s (%s) was narrowed to named tests and ran none of them; a selection that runs nothing fails", c.id, spec.Suite)
				fmt.Fprint(c.output, "\n"+r.Log.Text("unit %s ran NONE of the tests it was narrowed to: a selection that runs nothing fails.", c.id))
			}
			judged = named
		}
		res.Outcome, res.Exit = Failed, judged.Exit
		if judged.Passed {
			res.Outcome = Passed
		}
		// The block is bracketed by a line naming its unit and suite and by
		// the unit's verdict line, so a reader of the interleaved run (the
		// merge gate's tests tab) attributes every line to its suite.
		shown := c.output.Bytes()
		if spec.Display != nil {
			shown = spec.Display(shown, res.Outcome == Passed)
		}
		r.reportUnit(res, shown)
		r.tellEnded(res, shown)
		cancelled := q.Done(c.id, res.Outcome == Passed)
		select {
		case changed <- struct{}{}:
		default:
		}
		finishUnit(res)
		for _, u := range cancelled {
			now := r.Clock.Now()
			cres := Result{Spec: byID[u.ID], Outcome: Cancelled, Exit: 1, Start: now, End: now, CancelledBy: c.id}
			r.reportUnit(cres, nil)
			r.tellEnded(cres, nil)
			finishUnit(cres)
		}
	}
	if err := ctx.Err(); err != nil {
		// Cancelled while nothing was running: what never started never will.
		return results, r.suiteList(suites, order), err
	}
	if p := q.Pending(); p != 0 {
		panic(fmt.Sprintf("run: %d units never became ready, which NewQueue's validation rules out", p))
	}
	return results, r.suiteList(suites, order), nil
}

// checkWidths refuses a spec whose unit's wider ways (sched.Unit.Wider), which
// its cores are given by, are not its Widths, or one without a time limit.
func (s Spec) checkWidths() error {
	if len(s.Wider) != len(s.Widths) {
		return fmt.Errorf("run: unit %s (%s) may be given cores for %d wider ways to run and has pins for %d", s.ID, s.Suite, len(s.Wider), len(s.Widths))
	}
	for i, w := range s.Widths {
		if w.Wider != s.Wider[i] {
			return fmt.Errorf("run: unit %s (%s) may be given cores for %+v and has pins for %+v", s.ID, s.Suite, s.Wider[i], w.Wider)
		}
		if w.Bound <= 0 {
			return fmt.Errorf("run: unit %s (%s) has no time limit working on %d packages at a time (bound %v); every unit is bounded", s.ID, s.Suite, w.Abreast, w.Bound)
		}
	}
	return nil
}

// ask is a run's ask for the cores of its next unit (cores.Ask).
type ask struct {
	queue *sched.Queue
	// free is how many of the run's core slots were free as it began, and ended
	// how many of its units had ended.
	free, ended int
	// taken is the unit it is for, nil until it is known.
	taken atomic.Pointer[string]
}

// budget takes the unit that starts next of the core budget.
func (a *ask) budget(room sched.Room, now float64) (sched.Unit, bool, bool) {
	u, ahead, ok := a.queue.Pick(room, now)
	u, ok = a.take(u, ok)
	return u, ahead, ok
}

// seats takes the unit that waits for its core seats next.
func (a *ask) seats() (sched.Unit, bool) { return a.take(a.queue.Next(a.free)) }

func (a *ask) take(u sched.Unit, ok bool) (sched.Unit, bool) {
	if ok {
		a.taken.Store(&u.ID)
	}
	return u, ok
}

// head names the unit the ask is for: the one it took, else the first in line.
func (a *ask) head() string {
	if id := a.taken.Load(); id != nil {
		return *id
	}
	u, ok := a.queue.Head()
	if !ok {
		return "(none)"
	}
	return u.ID
}

// leave gives up the run's place among those that wait for cores. A place it
// cannot give up holds up others until this process ends, and fails no unit.
func (r *Runner) leave() {
	if err := r.Cores.Leave(); err != nil {
		r.Log.Errorf("the run could not leave the line for the host's cores, so others may wait until it ends: %v", err)
	}
}

// dropGrant ends the wait for cores G answers, of a unit the run was stopped
// before it could start: it neither ran nor failed, so no verdict says so.
func (r *Runner) dropGrant(g grant) {
	switch {
	case errors.Is(g.err, cores.ErrNoUnit):
	case g.err != nil && g.id == "":
		if !seats.OnlyCut(g.err) {
			r.Log.Errorf("the run's wait for cores failed as it was stopped: %v", g.err)
		}
	case g.err == nil:
		r.Log.Infof("unit %s got its cores as the run was stopped, so they go back and it never started", g.id)
		r.releaseCores(g.id, g.release)
	case seats.OnlyCut(g.err), errors.Is(g.err, ErrStopped):
		r.Log.Infof("unit %s waited to start when the run was stopped, and never did: %v", g.id, g.err)
	default:
		r.Log.Errorf("unit %s waited to start when the run was stopped, and its wait failed: %v", g.id, g.err)
	}
}

// reportStopped shows what unit S, ended as C with the run that was stopped,
// had printed, in the lines every unit's output is bracketed by.
func (r *Runner) reportStopped(s Spec, c completion) {
	if c.err != nil {
		r.Log.Errorf("unit %s (%s) could not be waited on as the run was stopped: %v", s.ID, s.Suite, c.err)
	}
	shown := c.output.Bytes()
	if s.Display != nil {
		shown = s.Display(shown, false)
	}
	r.Log.Block(outputRecord(s), shown, infoRecord("unit %s (%s) was stopped with the run, so it has no verdict", s.ID, s.Suite))
}

// leftRunning names every unit still RUNNING, the longest first, with how
// long it has run, its expected time and its CPU, "none" for no unit.
func (r *Runner) leftRunning(byID map[string]Spec, starts map[string]time.Time, running map[string]Process) string {
	if len(running) == 0 {
		return "none"
	}
	ids := slices.Collect(maps.Keys(running))
	slices.SortFunc(ids, func(a, b string) int {
		if c := starts[a].Compare(starts[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	now := r.Clock.Now()
	said := make([]string, len(ids))
	for i, id := range ids {
		cpu := ""
		if r.Used != nil {
			if use, err := r.Used.Used(id); err != nil {
				cpu = fmt.Sprintf(", its CPU unreadable: %v", err)
			} else {
				cpu = fmt.Sprintf(", %.1fs of CPU used", use.CPU)
			}
		}
		said[i] = fmt.Sprintf("%s for %s (expected %s%s)", id, now.Sub(starts[id]).Round(time.Millisecond), byID[id].Expected, cpu)
	}
	return strings.Join(said, "; ")
}

// await waits for a started unit to exit and reports it on done. A unit still
// running at its limit is killed, and reported as timed out.
//
// THE TIME LIMIT IS THE UNIT'S OWN. Its deadline is fixed once the unit holds
// its cores (GoCache.Deadline), so a wait for CPU or seats, or for the Go
// cache's trim, never counts against it.
//
// A UNIT IS KILLED FOR TOO MUCH CPU OR FOR A HANG, NEVER FOR A SLOW HOST
// (2026-12-20: byte-compile was killed at its 50.8s wall bound after 14.0s of
// CPU, on a host in Low Power Mode with 2.8 to 3.7 cores of other load; it
// takes 10.6s of wall on AC power). When the wall bound passes, the unit's
// CPU decides (overrun): past BoundFactor times its expected CPU it runs away
// and is killed; one that used none in the last Expected of wall hangs and is
// killed; every other unit was only starved of CPU, and gets another Expected
// of wall, until HardWallFactor times its Bound ends even that.
//
// A HUNG UNIT DOES NOT HOLD THE RUN TO ITS LIMIT (idleWatch): its CPU is read
// every IdlePoll from its start, and one that uses none for IdleWindow is
// killed there (2026-12-24: a harness stood 29 minutes on 0.1s of CPU, with
// every other unit of the merge gate ended after 13, because its CPU was first
// read at five times its expected time).
func (r *Runner) await(s Spec, deadline time.Time, p Process, out *bytes.Buffer, done chan<- completion) {
	waited := make(chan completion, 1)
	go func() {
		exit, usage, err := p.Wait()
		waited <- completion{id: s.ID, exit: exit, usage: usage, err: err, output: out}
	}()
	kill := func(reason string) { done <- r.killUnit(s, p, waited, reason) }
	window, watched := r.idleWindow(s)
	watch := idleWatch{r: r, s: s, window: window}
	var poll <-chan time.Time
	next := deadline.Add(-s.Bound)
	repoll := func() {
		if watched {
			next = next.Add(IdlePoll)
			poll = r.Clock.After(r.until(next))
		}
	}
	repoll()
	limit := r.Clock.After(r.until(deadline))
	hard := deadline.Add(time.Duration(HardWallFactor-1) * s.Bound)
	lim := limitWatch{r: r, s: s}
	for {
		select {
		case c := <-waited:
			done <- c
			return
		case <-poll:
			if reason, hung := watch.check(); hung {
				kill(reason)
				return
			}
			repoll()
			continue
		case <-limit:
		}
		reason, extend := lim.overrun(deadline, hard)
		if !extend {
			kill(reason)
			return
		}
		deadline = deadline.Add(s.Expected)
		if deadline.After(hard) {
			deadline = hard
		}
		limit = r.Clock.After(r.until(deadline))
	}
}

// until is how long it is until AT on the run's clock.
func (r *Runner) until(at time.Time) time.Duration { return at.Sub(r.Clock.Now()) }

// killUnit ends unit S for REASON and answers it as timed out, unless WAITED
// says it has just ended by itself, whose own end stands.
func (r *Runner) killUnit(s Spec, p Process, waited <-chan completion, reason string) completion {
	select {
	case c := <-waited:
		return c
	default:
	}
	r.Log.Errorf("unit %s (%s) %s and is killed", s.ID, s.Suite, reason)
	p.Kill()
	c := <-waited
	c.timedOut = true
	fmt.Fprint(c.output, "\n"+r.Log.Text("unit %s was KILLED: it %s. A unit that legitimately got slower is re-measured with -remeasure.", s.ID, reason))
	return c
}

// idleWindow is how long unit S may use no CPU before it is hung, and whether
// it is watched for that: one whose CPU is read and is expected to use some. A
// unit that averages under HungCPUPerSecond waits by design, so an idle stretch
// says nothing of it, and one whose limit comes within the window is decided
// there (limitWatch).
func (r *Runner) idleWindow(s Spec) (time.Duration, bool) {
	window := IdleWindow
	if !s.CoresMeasured {
		window = UnmeasuredIdleWindow
	}
	return window, r.Used != nil && s.Bound > window && s.ExpectedCPU > 0 && s.ExpectedCPU >= HungCPUPerSecond*s.Expected.Seconds()
}

// idleWatch follows one running unit's CPU to tell when it hangs.
type idleWatch struct {
	r      *Runner
	s      Spec
	window time.Duration
	// from is the read the unit's current idle stretch is counted from; known
	// is whether there is one.
	from  UnitUse
	known bool
	// unread is whether the last check could not read the unit's CPU.
	unread bool
}

// check reads the unit's CPU once and answers why it hangs, if it does: since
// from it used less than IdleCPUPerSecond would over its window, and it was
// watched that long. THE TIME IT WAS SEEN COUNTS, NOT THE CHECKS' (UnitUse.Seen):
// a reader that has fallen behind answers the same read twice, which says
// nothing of the unit. A CPU that cannot be read is not idle either; the
// stretch starts over at the next read, and the unit's limit still holds.
func (w *idleWatch) check() (reason string, hung bool) {
	use, err := w.r.Used.Used(w.s.ID)
	if err != nil {
		if !w.unread {
			w.r.Log.Errorf("unit %s (%s) cannot be told from a hung one until its CPU is read, and is held to its time limit of %s alone: %v", w.s.ID, w.s.Suite, w.s.Bound, err)
		}
		w.unread, w.known = true, false
		return "", false
	}
	w.unread = false
	used := use.Moved - w.from.Moved
	if !w.known || used >= IdleCPUPerSecond*w.window.Seconds() {
		w.from, w.known = use, true
		return "", false
	}
	idle := use.Seen - w.from.Seen
	if idle < w.window {
		return "", false
	}
	return fmt.Sprintf("hung: it used %.2fs of CPU in the last %s, %.1fs in all (expected to take %s, time limit %s)", used, idle.Round(time.Second), use.CPU, w.s.Expected, w.s.Bound), true
}

// limitWatch decides what becomes of one running unit at each passed deadline.
type limitWatch struct {
	r *Runner
	s Spec
	// from is the read the unit's CPU since is counted from; known is whether
	// there is one.
	from  UnitUse
	known bool
	// unseenAt is how many reads there had been when the unit first passed a
	// deadline with none having found it; unseen is whether it has.
	unseenAt int
	unseen   bool
}

// overrun decides at a passed deadline whether the unit is extended another
// Expected of wall (true) or killed (false), and says why it is killed.
//
// WHAT THE READS DO NOT SHOW IS NEVER HELD AGAINST THE UNIT. The CPU is read
// about once a second, so a short unit can pass its limit before a read has
// found it, and two of its deadlines can fall within one read: it runs on until
// there is something to judge. A unit that UnseenReads more reads have not found
// either is one that cannot be read.
func (w *limitWatch) overrun(deadline, hard time.Time) (string, bool) {
	r, s := w.r, w.s
	past := fmt.Sprintf("ran past its time limit of %s (%d times its expected %s)", s.Bound, BoundFactor, s.Expected)
	if r.Used == nil || s.ExpectedCPU <= 0 {
		return past, false
	}
	use, err := r.Used.Used(s.ID)
	unseen := errors.Is(err, ErrUnitUnseen)
	if unseen && !w.unseen {
		w.unseen, w.unseenAt = true, use.Reads
	}
	if err != nil && (!unseen || use.Reads-w.unseenAt >= UnseenReads) {
		r.Log.Errorf("unit %s (%s) passed its time limit of %s and its CPU cannot be read, so it is killed: %v", s.ID, s.Suite, s.Bound, err)
		return past, false
	}
	if !deadline.Before(hard) {
		spent := fmt.Sprintf("having used %.1fs of CPU against an expected %.1fs", use.CPU, s.ExpectedCPU)
		if unseen {
			spent = fmt.Sprintf("its CPU never read: %v", err)
		}
		return fmt.Sprintf("ran past its hard wall limit of %s (%d times its time limit of %s, expected %s), %s", HardWallFactor*s.Bound, HardWallFactor, s.Bound, s.Expected, spent), false
	}
	if unseen {
		r.Log.Infof("unit %s (%s) passed its time limit of %s (expected %s) before its CPU was read, so it runs on: %v", s.ID, s.Suite, s.Bound, s.Expected, err)
		return "", true
	}
	cpuBound := BoundFactor * s.ExpectedCPU
	if use.CPU > cpuBound {
		return fmt.Sprintf("used %.1fs of CPU, past its CPU limit of %.1fs (%d times its expected %.1fs, time limit %s passed)", use.CPU, cpuBound, BoundFactor, s.ExpectedCPU, s.Bound), false
	}
	moved, over := use.Moved-w.from.Moved, use.Seen-w.from.Seen
	if w.known && over < s.Expected/2 {
		// Two deadlines are an Expected apart and the reads fall where they do,
		// so half of it is a whole look at the unit, not a sliver of one.
		r.Log.Infof("unit %s (%s) passed its time limit of %s (expected %s) and was watched for only %s since the last check, too short to tell whether it hangs, so it runs on", s.ID, s.Suite, s.Bound, s.Expected, over)
		return "", true
	}
	if w.known && moved < HungCPUPerSecond*over.Seconds() {
		return fmt.Sprintf("hung: past its time limit of %s (expected %s) it used %.2fs of CPU in the last %s, %.1fs in all", s.Bound, s.Expected, moved, over, use.CPU), false
	}
	w.from, w.known = use, true
	r.Log.Infof("unit %s (%s) passed its time limit of %s (expected %s) having used %.1fs of CPU against an expected %.1fs, so the host starved it and it runs on", s.ID, s.Suite, s.Bound, s.Expected, use.CPU, s.ExpectedCPU)
	return "", true
}

// HardWallFactor is how many times its Bound a unit may run, whatever its
// CPU: the hard wall limit for a unit that keeps trickling CPU and never
// finishes. 3 times the Bound is 15 times the expected time, which is
// ruled by the CPU governor's lowest tier (Low Power Mode caps the tests at
// 35% of the host, measured 2026-12-20 at 14.0s of CPU in 50.8s of wall).
const HardWallFactor = 3

// HungCPUPerSecond is the cores a unit past its time limit must average over
// an Expected of wall not to be hung: a hung unit uses none, and a starved
// one measured 0.28 cores (14.0s of CPU in 50.8s, 2026-12-20).
const HungCPUPerSecond = 0.02

// IdleWindow is how long a unit may use no CPU before it is hung. It is three
// times the longest wait a test states a bound for (60s, the e2e webapp
// layer's handover, 2026-12-24), so no one wait a test makes by design reaches
// it. Several in a row could, in a unit that does nothing between them.
const IdleWindow = 3 * time.Minute

// UnmeasuredIdleWindow is IdleWindow for a unit whose cores were never
// measured: twice it, since nothing says yet whether the unit waits by design.
// Of 440 measured units none waited that long: two averaged under
// HungCPUPerSecond, both in units of seconds (2026-12-24).
const UnmeasuredIdleWindow = 2 * IdleWindow

// UnseenReads is how many good reads after a unit first passed its limit may
// still find no process of it, before it is taken for one that cannot be read.
// The first can have begun before the unit did, and the second finds any unit
// that is running; the third is headroom.
const UnseenReads = 3

// IdlePoll is how often a unit's CPU is checked for it, so a hang ends within
// IdleWindow and two more polls of the unit's last work: one until a check
// first finds it idle, and one when the reads fall just short of the window.
const IdlePoll = 30 * time.Second

// IdleCPUPerSecond is the cores a unit must average over IdleWindow not to be
// hung: 0.36s of CPU in it. It is ten times below HungCPUPerSecond, since a
// unit inside its limit is owed more doubt. Measured 2026-12-24: the harness
// that hung averaged 0.00006 over 29 minutes; of the units of 181 merge gates
// that took a minute or more, the idlest averaged 0.089 over its whole run.
// The idlest three minutes INSIDE a healthy unit are not measured.
const IdleCPUPerSecond = 0.002

// BoundFactor is how many times its expected time a unit may run before it
// is killed. The expected time is the unit's peak passing time (plan.Build).
// It was 3 (owner ruling, 2026-11-09: every timeout is 2-3 times the expected
// time of what it bounds; over 4,659 recorded runs of 260 units, 3 times a
// decaying peak was passed only twice). The owner raised it to 5 (2026-11-13)
// while tests ran at macOS utility QoS, whose first governed run killed eight
// short healthy units at 3 times peaks recorded at full priority, and kept it
// at 5 once that clamp was dropped the same day.
const BoundFactor = 5

// refusePass says that a unit whose process passed failed all the same, because
// WHAT it left behind is refused for ERR: in the run's log, and at the end of
// the unit's own OUTPUT, where whoever reads the failed unit finds it.
func (r *Runner) refusePass(id, suite, what string, err error, output io.Writer) {
	r.Log.Errorf("unit %s (%s) passed but %s are refused: %v", id, suite, what, err)
	fmt.Fprint(output, "\n"+r.Log.Text("unit %s: %v", id, err))
}

// tellEnded tells the run's observer, if it has one, that a unit ended.
func (r *Runner) tellEnded(res Result, output []byte) {
	if r.Ended != nil {
		r.Ended(res, output)
	}
}

// releaseCores gives unit id's host core seats back. Closing a seat's file
// drops its lock whatever close answers, so a failure is logged and the seat
// is free regardless.
func (r *Runner) releaseCores(id string, release func() error) {
	if err := release(); err != nil {
		r.Log.Errorf("unit %s gave back its host cores, but closing a seat failed: %v", id, err)
	}
}

func (r *Runner) suiteList(suites map[string]*SuiteResult, order []string) []SuiteResult {
	out := make([]SuiteResult, 0, len(order))
	for _, name := range order {
		out = append(out, *suites[name])
	}
	return out
}

// reportUnit prints what one unit SHOWED and its verdict line, or the verdict
// alone for a unit that never ran. The verdict is deliberately NOT the suite
// verdict's "<name>: passed in" shape, which the merge gate parses as a suite.
func (r *Runner) reportUnit(res Result, shown []byte) {
	id, suite := res.Spec.ID, res.Spec.Suite
	switch res.Outcome {
	case Passed:
		r.Log.Block(outputRecord(res.Spec), shown, infoRecord("unit %s [%s] ok, %.3fs wall, %.3fs cpu", id, suite, res.Wall(), res.Usage.CPU))
	case Failed:
		r.Log.Block(outputRecord(res.Spec), shown, errorRecord("unit %s [%s] FAILED with exit code %d after %.3fs", id, suite, res.Exit, res.Wall()))
	case Cancelled:
		r.Log.Errorf("unit %s [%s] NOT RUN: its dependency %s did not pass", id, suite, res.CancelledBy)
	}
}

// outputLine is the line that opens unit S's output block.
func outputRecord(s Spec) Record { return infoRecord("unit %s [%s] output:", s.ID, s.Suite) }

// reportSuite prints the suite verdict line the merge gate parses.
func (r *Runner) reportSuite(sr SuiteResult) {
	switch sr.Outcome {
	case Passed:
		r.Log.Infof("%s: passed in %.3fs", sr.Name, sr.Seconds())
	default:
		r.Log.Errorf("%s failed after %.3fs with exit code %d", sr.Name, sr.Seconds(), sr.Exit)
	}
}

// SortedBy returns results ordered by a key, largest first.
func SortedBy(results []Result, key func(Result) float64) []Result {
	out := append([]Result(nil), results...)
	sort.SliceStable(out, func(i, j int) bool { return key(out[i]) > key(out[j]) })
	return out
}
