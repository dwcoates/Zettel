package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"zettel/logging/clock"
	"zettel/logging/hostcpu"
	"zettel/logging/hostpower"
	"zettel/logging/testgovernor"
	"zettel/logging/zettelhome"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/life"
	"zettel/testrun/internal/proctable"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/seats"
)

// governorSwitch finds what reads whether the user has turned the CPU governor
// off (testgovernor.Switch.Off).
func governorSwitch() (func() (bool, error), error) {
	zettel, err := zettelhome.Resolve()
	if err != nil {
		return nil, fmt.Errorf("find the CPU governor's switch: %w", err)
	}
	return testgovernor.For(zettel).Off, nil
}

// inForce answers what reads what holds the tests on the host of numCPU cores
// (cores.InForce), off reading whether the user has turned the CPU governor off.
func inForce(numCPU int, off func() (bool, error)) func() (cores.InForce, error) {
	power := &hostpower.Host{}
	// The budget does not follow the energy mode, so none is read.
	setup := func() (cores.HostPower, error) {
		return cores.ReadHostPower(power, func() (string, error) { return "", nil }, power.LidClosedAwake)
	}
	return cores.ReadInForce(numCPU, off, setup)
}

// planHost is the cores a run on PLAN holds, taken at RANK, and what reads
// whether the user has turned the CPU governor off, nil for a run that obeys
// neither it nor the core budget.
func planHost(plan cores.Plan, numCPU, rank int, log cores.Logger) (cores.Host, func() (bool, error), error) {
	if !plan.Shared {
		if err := os.MkdirAll(plan.Dir, 0o755); err != nil {
			return cores.Host{}, nil, fmt.Errorf("create the ungoverned run's own core pool %s: %w", plan.Dir, err)
		}
		return cores.NewHost(plan, numCPU, rank, os.Getpid(), cores.WholeHost(numCPU), log), nil, nil
	}
	off, err := governorSwitch()
	if err != nil {
		return cores.Host{}, nil, err
	}
	return cores.NewHost(plan, numCPU, rank, os.Getpid(), inForce(numCPU, off), log), off, nil
}

// govern offers to govern the CPU of the host's tests, deciding at every one
// of ticks, for as long as background runs (cores.Governor). off reads whether
// the user has turned the governor off (governorSwitch).
func govern(background *life.Background, pool seats.Pool, off func() (bool, error), ticks <-chan time.Time, log *run.Log) error {
	g, err := newGovernor(pool, off, ticks, log)
	if err != nil {
		return err
	}
	background.Go("the CPU governor", g.Run)
	return nil
}

// newGovernor is the governor of this host's tests, over the host's own reads.
func newGovernor(pool seats.Pool, off func() (bool, error), ticks <-chan time.Time, log *run.Log) (*cores.Governor, error) {
	// The tests' own CPU: every process carrying the mark this run, and
	// every other, sets on its units (cores.TestsCPU).
	marked, err := proctable.NewMarked(cores.NestedEnv)
	if err != nil {
		return nil, fmt.Errorf("read the tests' own CPU for the CPU governor: %w", err)
	}
	// Each is read with its unit's tag, by which the governor tells what a unit
	// that ended used and no read saw (cores.TestsCPU.Unseen).
	marked.TagName = cores.UnitEnv
	testsCPU := &cores.TestsCPU{Scan: marked.Scan}
	// Each unit's own CPU, by the tag the runner sets on every unit
	// (cores.UnitEnv), so the governor counts a just-started unit once.
	unitMarked, err := proctable.NewMarked(cores.UnitEnv)
	if err != nil {
		return nil, fmt.Errorf("read each unit's own CPU for the CPU governor: %w", err)
	}
	unitsCPU := &cores.TestsCPU{Scan: unitMarked.Scan}
	// The host's power, which sets the governor's limits (cores.Limits).
	power := &hostpower.Host{}
	readPower := func() (cores.HostPower, error) {
		return cores.ReadHostPower(power, power.EnergyMode, power.LidClosedAwake)
	}
	return &cores.Governor{Pool: pool, NumCPU: runtime.NumCPU(), Read: hostcpu.Read, Tests: testsCPU.Read, Units: unitsCPU.ReadGrowthByMark, Unseen: testsCPU.Unseen, Power: readPower, Off: off, Now: time.Now, Ticks: ticks, Log: log}, nil
}

// waitLinesEvery is how often a measurement says one of its processes waits
// for its core seats: it starts thousands.
const waitLinesEvery = time.Minute

// measurementHost is the cores a redundancy measurement shares with every test
// run on the host, taken at the rank its niceness gives it, and what reads
// whether the user has turned the CPU governor off.
func measurementHost(getenv func(string) string, numCPU int, dir string, log *run.Log) (cores.Host, func() (bool, error), error) {
	if err := cores.Check(getenv); err != nil {
		return cores.Host{}, nil, err
	}
	if getenv(cores.UngovernedEnv) != "" {
		return cores.Host{}, nil, fmt.Errorf("%s is set; a measurement never runs outside the cores the host's test runs share", cores.UngovernedEnv)
	}
	rank, err := cores.Rank(getenv)
	if err != nil {
		return cores.Host{}, nil, err
	}
	plan, err := cores.PlanFor(getenv, numCPU, dir, "")
	if err != nil {
		return cores.Host{}, nil, err
	}
	return planHost(plan, numCPU, rank, &proc.SparseLog{Log: log, Every: waitLinesEvery, Now: time.Now})
}

// measurementSeats is the directory of the pool measured shares. Only the
// tests' own testrun command (TestMain) names another: a test already holds
// one of the host's seats, so a measurement it runs has a pool of its own.
var measurementSeats = cores.DefaultDir

// measured runs a redundancy measurement whose every process holds its core
// seats, offering to govern the host's tests meanwhile as a test run does:
// with no run beside it, nothing else holds back the seats the tests may not
// use.
func measured(ctx context.Context, log *run.Log, measure func(*proc.Seats) int) (code int) {
	if code := redundancy.RefusedAtNormalPriority(log); code != 0 {
		return code
	}
	host, off, err := measurementHost(os.Getenv, runtime.NumCPU(), measurementSeats, log)
	if err != nil {
		log.Errorf("redundancy: %v", err)
		return 1
	}
	ticker := clock.System{}.NewTicker(cores.Tick)
	defer ticker.Stop()
	background := life.NewBackground(ctx, life.JoinBound, clock.System{}, log)
	defer func() {
		if err := background.Stop(); err != nil {
			code = 1
		}
	}()
	if err := govern(background, host.Pool, off, ticker.C, log); err != nil {
		log.Errorf("redundancy: %v", err)
		return 1
	}
	held := &proc.Seats{Hold: host.Hold, Pid: os.Getpid(), Log: log, Now: time.Now}
	defer held.Say()
	return measure(held)
}
