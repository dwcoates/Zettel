// Command testrun runs the Zettel test suites spread across the host's
// cores. tools/test/test-all.sh is its entry point; see that script and AGENTS.md.
//
//	testrun run --module DIR [--suites a,b [--first a]] [--no-reuse] [--record --record-out PATH]
//	testrun plan --module DIR [--suites a,b] [--no-reuse] [--json]
//	testrun confine --profile P --keep A,B -- argv... (a keyed unit's launcher; see internal/reuse)
//	testrun warden --runner PID --since UNIX (started by the runner; see internal/life)
//	testrun finish-record --module DIR --record-out PATH
//	testrun cover-report -name N -module DIR -covdirs ROOT
//	testrun roster
//	testrun coverage-baseline -module DIR -work DIR -commit SHA -out FILE -every-suite|-suite NAME... (a --coverage run's last unit)
//	testrun redundancy go -module DIR -pkg PKG -tests FILES -out DIR [...]
//	testrun redundancy vitest -package DIR -mutate GLOBS -out DIR [...]
//	testrun redundancy report -in measurement.json [-universe U] [-overhead D]
//	testrun redundancy prune -dir DIR -delete FILE
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"zettel/logging/clock"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/logging/fdcap"
	"zettel/logging/zettelhome"

	"zettel/testrun/gatesuites"
	"zettel/testrun/internal/cli"
	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/cover"
	"zettel/testrun/internal/cputime"
	"zettel/testrun/internal/events"
	"zettel/testrun/internal/gitinfo"
	"zettel/testrun/internal/gocache"
	"zettel/testrun/internal/gowork"
	"zettel/testrun/internal/history"
	"zettel/testrun/internal/hostfiles"
	"zettel/testrun/internal/life"
	"zettel/testrun/internal/proctable"
	"zettel/testrun/internal/protofile"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/gomeasure"
	"zettel/testrun/internal/redundancy/goprune"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/redundancy/request"
	"zettel/testrun/internal/redundancy/vitestmeasure"
	"zettel/testrun/internal/redundancy/vitestmeasure/validate"
	"zettel/testrun/internal/reuse"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/testtimes"
	"zettel/testrun/internal/unitcmd"
	"zettel/testrun/internal/unitproc"
	"zettel/testrun/reap"
	"zettel/testrun/roster"
	"zettel/testrun/seatwait"
)

func main() {
	log := &run.Log{Out: os.Stdout, Err: os.Stderr, Now: time.Now}
	if len(os.Args) < 2 {
		log.Errorf("usage: testrun run|select|finish-record|cover-report|roster ...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		// `testrun run` is the SENTINEL; the runner it starts in a session of
		// its own runs `testrun run` again under life.EnvRole (internal/life).
		if os.Getenv(life.EnvRole) == life.RoleRunner {
			os.Exit(runnerCmd(os.Args[2:]))
		}
		os.Exit(sentinelCmd(log, os.Args[2:]))
	case "warden":
		os.Exit(wardenCmd(os.Args[2:]))
	case "finish-record":
		os.Exit(finishRecordCmd(log, os.Args[2:]))
	case "cover-report":
		os.Exit(coverCmd(log, os.Args[2:]))
	case "roster":
		fmt.Println(strings.Join(roster.Names(), "\n"))
	case "select":
		os.Exit(selectCmd(log, os.Args[2:]))
	case "plan":
		os.Exit(planCmd(log, os.Args[2:]))
	case "redundancy":
		// A MEASUREMENT IS CUT AS A RUN IS: this process is the sentinel, and
		// the runner it starts runs `testrun redundancy` again.
		if os.Getenv(life.EnvRole) == life.RoleRunner {
			os.Exit(redundancyRunnerCmd(os.Args[2:]))
		}
		os.Exit(redundancySentinelCmd(log, os.Args[2:]))
	case "coverage-baseline":
		os.Exit(coverageBaselineCmd(log, os.Args[2:]))
	default:
		if unit, ok := unitcmd.Commands[os.Args[1]]; ok {
			os.Exit(unit(log, os.Args[2:]))
		}
		log.Errorf("unknown subcommand %q", os.Args[1])
		os.Exit(2)
	}
}

// selectCmd answers which suites this tree's merge gate runs
// (tools/test/runner/gatesuites). It plans and runs nothing.
func selectCmd(log *run.Log, argv []string) int {
	if err := gatesuites.Command(argv); err != nil {
		log.Errorf("%v", err)
		return 2
	}
	return 0
}

// sentinelCmd starts the runner and stands in for it to the invoker.
func sentinelCmd(log *run.Log, argv []string) int {
	self, err := os.Executable()
	if err != nil {
		log.Errorf("resolve the testrun binary: %v", err)
		return 1
	}
	argv, extra, err := forwardEvents(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 2
	}
	return life.Sentinel(self, append([]string{"run"}, argv...), extra, os.Stdout, os.Stderr, log)
}

// runnerEventsFD is where the runner holds the events stream: its first fd
// after the lifeline (life.Sentinel).
const runnerEventsFD = 4

// ignoredFile is the file of a layer's scratch directory that names what git
// ignores in the checkout (suites.Layout.IgnoredList). A plan spells it as a
// run does, and each phase of a run of two as a run of one, so all give a unit
// that is told it one key.
const ignoredFile = "ignored.json"

// reuseRunner is the reuse layer over DEPS that keeps its files, a suite's
// profile and the list of what git ignores, in WORK.
func reuseRunner(deps reuse.Deps, work string) *reuse.Runner {
	deps.ProfileDir = work
	return &reuse.Runner{Deps: deps, IgnoredList: filepath.Join(work, ignoredFile), Files: func() ([]string, error) { return reuse.ExecRepoFiles(deps.Repo) }}
}

// reuseLayer is reuseRunner for cli.
func reuseLayer(deps reuse.Deps, work string) cli.Layer {
	r := reuseRunner(deps, work)
	return cli.Layer{Reuse: r, IgnoredList: r.IgnoredList}
}

// forwardEvents hands the invoker's --events-fd stream to the runner: the file
// rides as the runner's first extra file, and the argument names the fd the
// runner holds it at.
func forwardEvents(argv []string) ([]string, []*os.File, error) {
	out := append([]string(nil), argv...)
	for i, arg := range out {
		if arg != "--events-fd" || i+1 >= len(out) {
			continue
		}
		fd, err := strconv.Atoi(out[i+1])
		if err != nil || fd < 3 {
			return nil, nil, fmt.Errorf("--events-fd %q is not a file descriptor past stderr", out[i+1])
		}
		f := os.NewFile(uintptr(fd), "testrun-events")
		if f == nil {
			return nil, nil, fmt.Errorf("--events-fd %d is not an open file", fd)
		}
		out[i+1] = strconv.Itoa(runnerEventsFD)
		return out, []*os.File{f}, nil
	}
	return out, nil, nil
}

// eventsStream answers the runner's events stream at FD, made close-on-exec
// first, as the lifeline is (life.Lifeline).
//
// NO UNIT HOLDS THE STREAM. The runner leads a session of its own, outside the
// invoker's process group, and every unit it starts inherited the stream's
// write end, so the invoker's read of the stream ended only once the last of
// them had gone. A daemon whose exit cut a run killed the script's group and
// then waited out its whole exit deadline on a stream the cut runner's units
// still held (2026-11-15, `daemon.server.await_streams_ended`
// "RunTests=1").
func eventsStream(fd int) (*os.File, error) {
	stream := os.NewFile(uintptr(fd), "testrun-events")
	if stream == nil {
		return nil, fmt.Errorf("--events-fd %d is not an open file", fd)
	}
	syscall.CloseOnExec(fd)
	return stream, nil
}

// runnerCmd runs the suites, leading the run's session.
func runnerCmd(argv []string) int {
	log := life.CutLog(os.Getenv(ramdisk.EnvRunLog), time.Now)
	// THE HOST'S FILE TABLE IS WATCHED FOR THE WHOLE RUN, from before its RAM
	// disk to past its release: a run that failed while it was full exits as
	// a host fault, never as failed tests (hostfiles).
	ticks := clock.System{}.NewTicker(hostfiles.Every)
	defer ticks.Stop()
	files := hostfiles.New(log)
	stop := files.Start(ticks.C)
	defer stop()
	return files.Verdict(runWatched(log, files, argv))
}

// runWatched is the runner under the file table's watch.
func runWatched(log *run.Log, files *hostfiles.Watch, argv []string) int {
	// The role is this process's alone: a unit that runs testrun itself
	// starts a sentinel of its own.
	if err := os.Unsetenv(life.EnvRole); err != nil {
		log.Errorf("unset %s: %v", life.EnvRole, err)
		return 1
	}
	args, err := cli.ParseArgs(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	// THE EVENTS OPEN FIRST, so whatever stops the run before it plans is stated
	// on them, and so is a wait for a RAM disk: the run plans nothing until then.
	emitter := events.New(io.Discard, log)
	if args.EventsFD > 0 {
		stream, err := eventsStream(args.EventsFD)
		if err != nil {
			log.Errorf("%v", err)
			return 1
		}
		defer stream.Close()
		emitter = events.New(stream, log)
	}
	ctx, cancel, stop := cutContext()
	defer stop()
	aborted := func(format string, a ...any) int { return cli.Abort(ctx, log, emitter, args, format, a...) }
	// Every unit inherits it: no test can fill the host's file table from one
	// process (fdcap).
	if err := fdcap.Apply(); err != nil {
		return aborted("%v", err)
	}
	// Before anything is started: the run's PATH and GOFLAGS are the runner's own.
	if err := reuse.UseCanonicalEnv(args.Module); err != nil {
		return aborted("%v", err)
	}
	self, err := os.Executable()
	if err != nil {
		return aborted("resolve the testrun binary: %v", err)
	}
	runner, gone, err := startRunner(log, self, cancel)
	if err != nil {
		return aborted("%v", err)
	}
	module, err := filepath.Abs(args.Module)
	if err != nil {
		return runner.Finish(aborted("resolve the module root %s: %v", args.Module, err), gone, func() error { return nil })
	}
	// THE RUN'S RANK orders both of the host's shares it waits for: its RAM
	// disk's memory seat and its units' core seats (cores.Rank).
	rank, err := cores.Rank(os.Getenv)
	if err != nil {
		return runner.Finish(aborted("rank the run for the host's memory and cores: %v", err), gone, func() error { return nil })
	}
	size, err := cli.DiskSizeMiB(args)
	if err != nil {
		// The run refuses the request itself once it reads it (cli.Run).
		log.Infof("the run's RAM disk takes its full size, because the size its selection needs could not be told: %v", err)
	}
	// THE RUN'S ROOT LIVES ON A RAM DISK on macOS (ramdisk), so the SQLite
	// files and everything else the suites write never reach the SSD the
	// owner's live store shares; a RAM disk that cannot be made falls back to
	// the disk, saying so.
	parent, prefix, release := runParent(ctx, cancel, log, module, runner, &cli.DiskWait{Events: emitter, Now: time.Now}, rank, size)
	if code, cut := cutBeforePlanning(ctx, log, emitter, args); cut {
		return runner.Finish(code, gone, release)
	}
	histPath, err := history.DefaultPath(cli.RunConditions(prefix))
	if err != nil {
		return runner.Finish(aborted("%v", err), gone, release)
	}
	code := runRooted(ctx, log, args, self, histPath, parent, prefix, runner, emitter, files, rank)
	return runner.Finish(code, gone, release)
}

// startRunner takes up the runner's role: its warden (SELF) started, and its
// sentinel's death (the channel it answers) cutting the run through cancel.
func startRunner(log *run.Log, self string, cancel func()) (*life.Runner, <-chan struct{}, error) {
	runner, err := life.StartRunner(reap.OSTable{}, reap.OSReap(log), life.WardenCommand{Name: self, Args: []string{"warden"}}, log)
	if err != nil {
		return nil, nil, err
	}
	gone, err := life.Lifeline()
	if err != nil {
		return nil, nil, err
	}
	runner.CancelOnLifeline(gone, cancel)
	return runner, gone, nil
}

// cutContext is the run's context, ended by cancel, and by SIGINT and SIGTERM
// until stop is called, which ends it too.
//
// A SIGNAL CUTS THE RUN from its start, its wait for a RAM disk included, and
// until its disk is released: the runner ends what it started and gives up its
// disk itself (runRooted, life.Finish), where the signal's own action would
// leave both to the warden.
func cutContext() (ctx context.Context, cancel, stop context.CancelFunc) {
	ctx, cancel = context.WithCancel(context.Background())
	ctx, unlisten := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	return ctx, cancel, func() { unlisten(); cancel() }
}

// cutBeforePlanning answers the exit status of a run that was CUT BEFORE IT
// RAN, and whether it was: nothing is planned or run for a caller that is gone,
// and the run states so (cli.Abort). The runner then reaps, releases and says
// why it was cut (life.Finish).
func cutBeforePlanning(ctx context.Context, log *run.Log, emitter *events.Emitter, args cli.Args) (int, bool) {
	if ctx.Err() == nil {
		return 0, false
	}
	return cli.Abort(ctx, log, emitter, args, "nothing of it is planned"), true
}

// wardenCmd watches the runner's lifeline and, if the runner dies without
// releasing its run, reaps and releases it (internal/life).
func wardenCmd(argv []string) int {
	log := life.CutLog(os.Getenv(ramdisk.EnvRunLog), time.Now)
	a, err := cli.ParseWardenArgs(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 2
	}
	m := ramdisk.Default(log)
	return life.Warden{
		Runner:   a.Runner,
		Since:    a.Since,
		Sentinel: a.Sentinel,
		Reap:     reap.OSReap(log),
		Release:  m.ReclaimRun,
		Log:      log,
	}.WatchLifeline()
}

// runRooted runs in a fresh temp root under parent and removes it after,
// once every process of the run is reaped.
func runRooted(ctx context.Context, log *run.Log, args cli.Args, self, histPath, parent string, prefix []string, runner *life.Runner, emitter *events.Emitter, files *hostfiles.Watch, rank int) int {
	aborted := func(format string, a ...any) int { return cli.Abort(ctx, log, emitter, args, format, a...) }
	// THE RUN LIVES IN ITS OWN TEMP ROOT, and so does each unit under it
	// (run.OSExec). TMPDIR moves to the root, so even planning's
	// `go list`/`vitest list` write nothing in the user's temp directory.
	root, err := os.MkdirTemp(parent, "tr-")
	if err != nil {
		return aborted("create the run's temp root: %v", err)
	}
	if err := runner.Root(root); err != nil {
		return aborted("%v", err)
	}
	code := runIn(ctx, log, args, self, histPath, root, prefix, emitter, files, rank)
	// NOTHING OF THE RUN OUTLIVES IT: a unit's leftover (a test daemon, its
	// shim) dies here, and a root is never removed from under one.
	if err := runner.ReapSession(); err != nil {
		return 1
	}
	if err := os.RemoveAll(root); err != nil {
		log.Errorf("remove the run's temp root %s: %v", root, err)
		return 1
	}
	return code
}

// runParent checks the disk manager, reclaims every dead run's RAM disk, then
// makes this run's, and answers the directory the run's root goes in with the
// release to call after it. On a RAM disk it also exports
// ramdisk.EnvShortBase, the base the harnesses that need short, socket-safe
// roots make them in instead of /tmp. A leaked RAM disk or a disk manager that
// does not answer puts the run on the disk and opens the one workspace that
// investigates it. A RAM disk that dies under the run cuts it (cancel). The
// disk is of chosenMiB unless the environment sets its size. The wait for its
// seat is told to wait, and so is what it ended in.
func runParent(ctx context.Context, cancel func(), log *run.Log, module string, runner *life.Runner, wait *cli.DiskWait, rank, chosenMiB int) (string, []string, func() error) {
	disk := func() error { return nil }
	if runtime.GOOS != "darwin" {
		return unitproc.DefaultTmpParent, nil, disk
	}
	m := ramdisk.Default(log)
	m.Own = runner.Members()
	m.Cut = ctx.Done()
	m.Waiting = wait.Waiting
	m.Rank, m.Workspace = rank, os.Getenv(seatwait.EnvWorkspace)
	m.Run = ramdisk.Timed(m.Run, func(call string, took time.Duration, err error) {
		if err != nil {
			log.Infof("ramdisk: %s failed after %s", call, took.Round(time.Millisecond))
			return
		}
		log.Infof("ramdisk: %s answered in %s", call, took.Round(time.Millisecond))
	})
	// NO REAP OF THE SESSION KILLS A DISK COMMAND MID-FLIGHT: the cut's reap
	// runs while the acquire or the release still asks the disk manager.
	m = m.Shielded(runner.Unreaped)
	size, err := ramdisk.SizeFromEnv(os.Getenv, chosenMiB)
	if err != nil {
		log.Errorf("RAM DISK UNAVAILABLE, this run's root falls back to the disk at %s: %v", unitproc.DefaultTmpParent, err)
		return unitproc.DefaultTmpParent, nil, disk
	}
	v, trouble, err := m.Setup(size)
	if errors.Is(err, seats.ErrCut) {
		// Not a RAM disk failure: the run is ending, and its caller asks
		// ctx.Err() before it plans anything.
		log.Infof("the run was cut during its RAM disk setup; it runs nothing")
		return unitproc.DefaultTmpParent, nil, disk
	}
	if trouble != nil {
		log.Errorf("RAM DISK REFUSED, this run's root falls back to the disk at %s: %s", unitproc.DefaultTmpParent, trouble)
		wait.Ended(errors.New(trouble.String()))
		investigate(log, m, module, trouble)
		return unitproc.DefaultTmpParent, nil, disk
	}
	if err != nil {
		wait.Ended(err)
		log.Errorf("RAM DISK UNAVAILABLE, this run's root falls back to the disk at %s: %v", unitproc.DefaultTmpParent, err)
		return unitproc.DefaultTmpParent, nil, disk
	}
	// A DISK THAT DIES UNDER THE RUN CUTS IT AT ONCE (ramdisk.WatchLoss):
	// every unit still running out of it can only fault from then on.
	if err := v.WatchLoss(func() { runner.Cut(fmt.Sprintf("its RAM disk %s, mounted at %s, is gone", v.Device, v.Mount), cancel) }); err != nil {
		if relErr := v.Release(); relErr != nil {
			err = errors.Join(err, fmt.Errorf("release the RAM disk: %w", relErr))
		}
		wait.Ended(err)
		log.Errorf("RAM DISK UNAVAILABLE, this run's root falls back to the disk at %s: %v", unitproc.DefaultTmpParent, err)
		return unitproc.DefaultTmpParent, nil, disk
	}
	wait.Ended(nil)
	if err := os.Setenv(ramdisk.EnvShortBase, v.Mount); err != nil {
		log.Errorf("export %s: %v", ramdisk.EnvShortBase, err)
	}
	log.Infof("the run's root is on a %d MiB RAM disk at %s (%s); units run at the %s I/O tier", size, v.Mount, v.Device, ramdisk.UnitIOTier)
	v.WatchUse(ramdisk.UseEvery)
	return v.Mount, ramdisk.UnitPrefix(), func() error {
		if err := v.Release(); err != nil {
			return fmt.Errorf("release the run's RAM disk: %w", err)
		}
		return nil
	}
}

// investigate opens the workspace that investigates the trouble, unless one
// is open already, saying which at INFO and any failure at ERROR.
func investigate(log *run.Log, m ramdisk.Manager, module string, trouble *ramdisk.Trouble) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Errorf("the RAM disk investigation workspace was not created: resolve the home directory: %v", err)
		return
	}
	zettel, err := zettelhome.Resolve()
	if err != nil {
		log.Errorf("the RAM disk investigation workspace was not created: %v", err)
		return
	}
	dispatch := os.Getenv(ramdisk.EnvDispatch)
	if dispatch == "" {
		// The INSTALLED front door, which runs the main checkout's build.
		dispatch = filepath.Join(home, ".claude", "skills", "zettel-workspaces", "zettel")
	}
	inv := ramdisk.Investigation{
		Module:   module,
		Git:      ramdisk.RunBounded,
		Dispatch: ramdisk.ScriptDispatch(dispatch, ramdisk.DispatchBound),
		StateDir: zettel.State(),
		RunLog:   os.Getenv(ramdisk.EnvRunLog),
	}
	out, err := m.EnsureInvestigation(inv, trouble)
	switch {
	case err != nil:
		log.Errorf("the RAM disk investigation workspace was not created: %v", err)
	case out.Existing != "":
		log.Infof("a RAM disk investigation workspace is already there (%s); no other is created", out.Existing)
	default:
		log.Infof("dispatched the RAM disk investigation workspace %q through %s", ramdisk.InvestigationName, dispatch)
	}
}

// runHost is planHost for a run, whose cores are refused once ctx, the run's
// own, ends.
func runHost(ctx context.Context, plan cores.Plan, rank int, log cores.Logger) (cores.Host, func() (bool, error), error) {
	host, off, err := planHost(plan, runtime.NumCPU(), rank, log)
	host.Cut = ctx.Done()
	return host, off, err
}

func runIn(ctx context.Context, log *run.Log, args cli.Args, self, histPath, root string, prefix []string, emitter *events.Emitter, files *hostfiles.Watch, rank int) (code int) {
	// aborted ends the run before it plans, saying why on its events.
	aborted := func(format string, a ...any) int { return cli.Abort(ctx, log, emitter, args, format, a...) }
	// THE PUSH'S TARGET LEAVES THE ENVIRONMENT before any unit starts, so a
	// test that runs testrun again never pushes into the owner's store.
	metricsTarget, err := testtimes.TakeTarget()
	if err != nil {
		return aborted("%v", err)
	}
	if err := os.Setenv("TMPDIR", root); err != nil {
		return aborted("point TMPDIR at the run's temp root %s: %v", root, err)
	}
	for name, dir := range cli.RunArtifactsEnv(os.Getenv(ramdisk.EnvRunLog), os.Getenv) {
		if err := os.Setenv(name, dir); err != nil {
			return aborted("point %s at the run's artifacts %s: %v", name, dir, err)
		}
		log.Infof("a failing test's whole logs are kept under %s (%s)", dir, name)
	}
	work, err := os.MkdirTemp(root, "work-")
	if err != nil {
		return aborted("create the run's scratch directory: %v", err)
	}
	// THE HOST'S CORE BUDGET (package cores): this run and every other on
	// the host share the cores of their units, and the run plans on what is in
	// force as it starts (cores.InForce). A run nested inside another's unit is
	// refused before it could wait on its own ancestor's seats, and every
	// unit this run starts is marked so a run inside it is refused in turn.
	if err := cores.Check(os.Getenv); err != nil {
		return aborted("%v", err)
	}
	plan, err := cores.PlanFor(os.Getenv, runtime.NumCPU(), cores.DefaultDir, filepath.Join(work, "cores"))
	if err != nil {
		return aborted("size the run: %v", err)
	}
	if err := os.Setenv(cores.NestedEnv, strconv.Itoa(os.Getpid())); err != nil {
		return aborted("mark the run's units as holding core seats (%s): %v", cores.NestedEnv, err)
	}
	// BEFORE THE CORES IN FORCE ARE READ: an npm install can take over a minute,
	// and the first phase is planned on what is in force as its planning starts.
	var phases *cli.Phases
	if len(args.First) > 0 {
		if phases, err = readyPhases(ctx, args, time.Now, log); err != nil {
			return aborted("%v", err)
		}
	}
	// THE HOST'S CORES, held before planning: the planning's `go list` holds
	// its own as a unit does (reuse.HeldGoList), so a cut run, whose cores are
	// refused (cores.Host.Cut), stops planning at its next listing.
	host, governorOff, err := runHost(ctx, plan, rank, log)
	if err != nil {
		return aborted("%v", err)
	}
	force, err := host.InForce()
	if err != nil {
		return aborted("plan the run on the cores the tests may hold: %v", err)
	}
	log.Infof("core budget: %s, of the host's %d cores, through %s; this run ranks %d", force.Said(), runtime.NumCPU(), plan.Dir, rank)
	// THE GO BUILD CACHE every unit's go commands share, resolved in the
	// environment the units inherit, so its trim is kept out of their time
	// limits (gocache.Guard).
	goCacheDir, err := gocache.Dir(os.Environ())
	if err != nil {
		return aborted("%v", err)
	}
	host.WaitingForCPU = func(id string, state cores.CPUState) {
		emitter.WaitingForCPU(id, state.BusyPercent, state.CapPercent)
	}
	host.CPUWaitEnded = emitter.CPUWaitEnded
	// PLANNING WAITS FOR CORES ONLY WHILE WHAT IT PLANS WILL RUN: to the end of
	// the run, or, of a run of two phases, until its first cannot pass
	// (cli.Phases.Stop).
	planning, stopPlanning := context.WithCancel(ctx)
	defer stopPlanning()
	planningHost := host
	planningHost.Cut = planning.Done()
	capacity := func() (sched.Capacity, error) {
		f, err := host.InForce()
		return f.Capacity(plan.Seats), err
	}
	// The run's one set of host answers.
	reuseDeps, err := reuse.HostDeps(args.Module, self, work, planningHost, log)
	if err != nil {
		return aborted("%v", err)
	}
	if phases != nil {
		phases.Planning, phases.Stop, phases.Capacity = planning, stopPlanning, capacity
		phases.Layer = func(work string) cli.Layer { return reuseLayer(reuseDeps, work) }
		phases.Afresh = func(work string) (cli.Layer, error) {
			suites.ForgetNpmDeps()
			deps, err := reuse.HostDeps(args.Module, self, work, planningHost, log)
			return reuseLayer(deps, work), err
		}
	}
	layer := reuseLayer(reuseDeps, work)
	// THE CPU GOVERNOR (cores.Governor): every run offers to govern the
	// host's tests, and the first to hold the role does until it exits.
	ticker := clock.System{}.NewTicker(cores.Tick)
	defer ticker.Stop()
	// The run's loops are joined, not only cancelled, before the run's reap
	// (life.Background): a loop left running starts commands the reap finds.
	background := life.NewBackground(ctx, life.JoinBound, clock.System{}, log)
	defer func() {
		if err := background.Stop(); err != nil {
			code = 1
		}
	}()
	if plan.Shared {
		if err := govern(background, host.Pool, governorOff, ticker.C, log); err != nil {
			return aborted("%v", err)
		}
	}
	// EACH TEST'S CPU (cputime): measured only for a run that pushes its
	// times, since every read scans the user's processes.
	var unitCPU run.UnitCPU
	// EACH UNIT'S CPU SO FAR (cputime.Meter): read in every run, since every
	// unit's time limit is decided by it.
	meterMarked, err := proctable.NewMarked(cores.UnitEnv)
	if err != nil {
		return aborted("read the units' CPU for their time limits: %v", err)
	}
	meterTicks := clock.System{}.NewTicker(cores.Tick)
	defer meterTicks.Stop()
	meter := &cputime.Meter{Read: (&cores.TestsCPU{Scan: meterMarked.Scan}).ReadGrowthByMark, Now: time.Now, Ticks: meterTicks.C, Log: log, Pid: os.Getpid()}
	background.Go("the units' CPU meter", meter.Run)
	if metricsTarget.Enabled() {
		tagged, err := proctable.NewMarked(cores.UnitEnv)
		if err != nil {
			return aborted("read the units' CPU for each test's share: %v", err)
		}
		cpuTicks := clock.System{}.NewTicker(cputime.Every)
		defer cpuTicks.Stop()
		sampler := &cputime.Sampler{Read: (&cores.TestsCPU{Scan: tagged.Scan}).ReadGrowthByMark, Now: time.Now, Ticks: cpuTicks.C, Log: log, Pid: os.Getpid()}
		background.Go("the units' CPU sampler", sampler.Run)
		unitCPU = sampler
	}
	return cli.Run(ctx, cli.Deps{
		CPU:         unitCPU,
		Used:        meter,
		Events:      emitter,
		Reuse:       layer.Reuse,
		Phases:      phases,
		Log:         log,
		Exec:        run.OSExec{Log: log, Grace: run.KillGrace, TmpParent: root, Prefix: prefix, Ended: host.Ended},
		Clock:       clock.System{},
		GoCache:     &gocache.Guard{Dir: goCacheDir, Clock: clock.System{}, Trim: gocache.GoTrim, Bound: gocache.TrimBound, Log: log},
		Slots:       plan.Seats,
		Plan:        force.Capacity(plan.Seats),
		Cores:       host,
		HistoryPath: histPath,
		Build:       suites.Build,
		Workspace:   func(repo string) error { return gowork.Check(repo, gowork.ExecSelect) },
		Lister:      suites.Lister{},
		Git:         gitinfo.Head,
		Self:        self,
		Work:        work,
		IgnoredList: layer.IgnoredList,
		Pid:         os.Getpid(),
		RunLog:      os.Getenv(ramdisk.EnvRunLog),
		Metrics:     metricsTarget,
		Roster:      roster.Lookup,
		Admission:   host.Admission,
		CoreUses:    host.Uses,
		HostFault:   files.Fault,
		PushTimes: func(ctx context.Context, target testtimes.Target, report testtimes.Report, at time.Time) error {
			return testtimes.Push(ctx, http.DefaultClient, target, report, at)
		},
	}, args)
}

func finishRecordCmd(log *run.Log, argv []string) int {
	a, err := cli.ParseFinishRecordArgs(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	moduleRoot, err := filepath.Abs(a.Module)
	if err != nil {
		log.Errorf("resolve the module root %s: %v", a.Module, err)
		return 1
	}
	return cli.FinishRecord(cli.Deps{Log: log, Git: gitinfo.Head}, moduleRoot, a.RecordOut)
}

func coverCmd(log *run.Log, argv []string) int {
	a, err := cli.ParseCoverArgs(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 2
	}
	if err := cover.Report(cover.GoTool, os.Stdout, a.Name, a.Module, a.CovDirs); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	return 0
}

// coverageBaselineCmd merges a finished --coverage run into each coverage
// system's statement coverage: every tier in a whole-roster run, the selected
// suites' tiers, labeled partial, in a run of a selection (internal/cover,
// baseline.go).
func coverageBaselineCmd(log *run.Log, argv []string) int {
	a, err := cover.ParseBaselineArgs(argv)
	if err != nil {
		log.Errorf("%v", err)
		return 2
	}
	goSystems, err := suites.SystemModules(suites.Layout{Repo: a.Module})
	if err != nil {
		log.Errorf("coverage-baseline: %v", err)
		return 1
	}
	var vitest []string
	for _, name := range roster.CoverageSystems {
		if s, ok := roster.Lookup(name); ok && s.Kind == roster.Vitest {
			vitest = append(vitest, name)
		}
	}
	f, err := cover.RunBaseline(cover.GoTool, a, goSystems, vitest, time.Now())
	if err != nil {
		log.Errorf("coverage-baseline of %s at %s: %v", a.Work, a.Commit, err)
		return 1
	}
	for _, line := range cover.SystemLines(f) {
		log.Infof("coverage-baseline: %s", line)
	}
	log.Infof("coverage-baseline: wrote %s; it becomes tools/test/runner/coverage-baseline.json only by the owner's decision", a.Out)
	// THE SHIM'S E2E REACH is reported beside the baseline, never merged
	// into it (internal/cover/shime2e.go).
	root, err := cover.CoverRoot(a)
	if err != nil {
		log.Errorf("coverage-baseline: the shim's e2e reach: %v", err)
		return 1
	}
	reach, err := cover.ShimE2EReach(cover.Command, filepath.Join(a.Module, "src", "shim", "claude", "node_modules", ".bin", "c8"),
		root, filepath.Join(filepath.Dir(a.Out), "shim-e2e-coverage"))
	if err != nil {
		log.Errorf("coverage-baseline: the shim's e2e reach: %v", err)
		return 1
	}
	if len(reach) == 0 {
		log.Infof("coverage-baseline: no shim e2e reach in this run (the e2e suite did not run under coverage)")
	}
	for _, line := range reach {
		log.Infof("coverage-baseline: shim e2e reach, reported and not merged: %s", line)
	}
	return 0
}

// redundancySentinelCmd starts a measurement's runner and stands in for it to
// the invoker.
func redundancySentinelCmd(log *run.Log, argv []string) int {
	self, err := os.Executable()
	if err != nil {
		log.Errorf("resolve the testrun binary: %v", err)
		return 1
	}
	return life.Sentinel(self, append([]string{"redundancy"}, argv...), nil, os.Stdout, os.Stderr, log)
}

// redundancyRunnerCmd runs a measurement, leading its session.
//
// NOTHING A MEASUREMENT STARTED OUTLIVES ITS CUT. Each process it runs leads a
// group of its own, and the bound that ends a hung one is the measurement's,
// so a cut that killed only the script's group left the process under way
// running with nothing to end it. The runner reads the cut on its lifeline,
// reaps its session and removes its scratch.
func redundancyRunnerCmd(argv []string) int {
	log := life.CutLog(os.Getenv(ramdisk.EnvRunLog), time.Now)
	// The role is this process's alone, as runnerCmd's is.
	if err := os.Unsetenv(life.EnvRole); err != nil {
		log.Errorf("unset %s: %v", life.EnvRole, err)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		log.Errorf("resolve the testrun binary: %v", err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner, gone, err := startRunner(log, self, cancel)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	// Its scratch is removed by the measurement itself as it returns.
	return runner.Finish(redundancyCmd(ctx, log, argv), gone, func() error { return nil })
}

// redundancyCmd is `testrun redundancy go|vitest|validate|report|prune`, ended with parent.
func redundancyCmd(parent context.Context, log *run.Log, argv []string) int {
	if len(argv) == 0 {
		log.Errorf("usage: testrun redundancy go|vitest|validate|report|prune ... | --request FILE --repo DIR")
		return 2
	}
	if argv[0] == "--request" {
		// THE DAEMON'S FORM (zettel.v1.RunRedundancy): a request file,
		// lowered onto the very flags a command line would carry.
		dir, err := os.MkdirTemp("", "testrun-redundancy-request-")
		if err != nil {
			log.Errorf("redundancy: make the request's scratch directory: %v", err)
			return 1
		}
		defer os.RemoveAll(dir) //nolint:errcheck // a scratch directory the run is done with
		lowered, err := redundancyRequestArgv(argv, dir)
		if err != nil {
			log.Errorf("redundancy: %v", err)
			return 2
		}
		log.Infof("redundancy: the request runs as testrun redundancy %s", strings.Join(lowered, " "))
		return redundancyCmd(parent, log, lowered)
	}
	switch argv[0] {
	case "go":
		ctx, stop := proc.Interrupted(parent)
		defer stop()
		return measured(ctx, log, func(seats *proc.Seats) int { return gomeasure.Command(ctx, log, argv[1:], proc.OSExec, seats) })
	case "vitest":
		ctx, stop := proc.Interrupted(parent)
		defer stop()
		return measured(ctx, log, func(seats *proc.Seats) int { return vitestmeasure.Command(ctx, log, argv[1:], proc.OSExec, seats) })
	case "validate":
		ctx, stop := proc.Interrupted(parent)
		defer stop()
		return measured(ctx, log, func(seats *proc.Seats) int { return validate.Command(ctx, log, argv[1:], proc.OSExec, seats) })
	case "report":
		return redundancy.ReportCommand(log, argv[1:], os.Stdout)
	case "prune":
		return goprune.Command(log, argv[1:], os.Stdout)
	}
	log.Errorf("unknown redundancy subcommand %q", argv[0])
	return 2
}

// redundancyRequestArgv reads `--request FILE --repo DIR` and answers the
// command line the request asks for, writing the files its flags name under
// dir.
func redundancyRequestArgv(argv []string, dir string) ([]string, error) {
	var path, repo string
	for i := 0; i < len(argv); i++ {
		if i+1 >= len(argv) {
			return nil, fmt.Errorf("%s needs a value", argv[i])
		}
		switch argv[i] {
		case "--request":
			path = argv[i+1]
		case "--repo":
			repo = argv[i+1]
		default:
			return nil, fmt.Errorf("unknown argument %q, expected --request FILE --repo DIR", argv[i])
		}
		i++
	}
	if path == "" || repo == "" {
		return nil, errors.New("--request FILE and --repo DIR are both required")
	}
	req := &testrunv1.RedundancyRequest{}
	if err := protofile.Read(path, req); err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	return request.Argv(req, repo, dir)
}

// planCmd prints what `run` with the same arguments would run and reuse,
// running nothing.
func planCmd(log *run.Log, argv []string) int {
	asJSON := false
	var rest []string
	for _, a := range argv {
		if a == "--json" {
			asJSON = true
			continue
		}
		rest = append(rest, a)
	}
	args, err := cli.ParseArgs(rest)
	if err != nil {
		log.Errorf("%v", err)
		return 2
	}
	if len(args.First) > 0 {
		log.Errorf("testrun plan prints one plan, and a run with --first makes one for each of its phases: name each phase's suites with --suites alone")
		return 2
	}
	// A plan resolves tools, and keys units, as the run it describes does.
	if err := reuse.UseCanonicalEnv(args.Module); err != nil {
		log.Errorf("%v", err)
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		log.Errorf("resolve the testrun binary: %v", err)
		return 1
	}
	work, err := os.MkdirTemp("", "testrun-plan-")
	if err != nil {
		log.Errorf("create the plan's scratch directory: %v", err)
		return 1
	}
	defer os.RemoveAll(work)
	// The plan's own notes go to stderr, so --json leaves stdout one document.
	quiet := &run.Log{Out: os.Stderr, Err: os.Stderr, Now: time.Now}
	// A PLAN'S LISTINGS ARE TEST LOAD as a run's are: they hold the host's
	// cores (reuse.HeldGoList).
	rank, err := cores.Rank(os.Getenv)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	seatPlan, err := cores.PlanFor(os.Getenv, runtime.NumCPU(), cores.DefaultDir, filepath.Join(work, "cores"))
	if err != nil {
		log.Errorf("size the plan's core seats: %v", err)
		return 1
	}
	host, _, err := planHost(seatPlan, runtime.NumCPU(), rank, quiet)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	d, err := reuse.HostDeps(args.Module, self, work, &host, quiet)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	selected := args.Suites()
	r := reuseRunner(d, work)
	layout := suites.Layout{Repo: d.Repo, Work: work, Self: self, IgnoredList: r.IgnoredList}
	sandboxErr := r.Probe()
	// Built, then decided, in a run's own order (cli.Run).
	built := make([]suites.Units, len(selected))
	for i, s := range selected {
		if built[i], err = suites.Build(layout, s); err != nil {
			log.Errorf("%s could not be planned: %v", s.Name, err)
			return 1
		}
	}
	if err := r.StartDeciding(); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	verdicts, errs := make([]reuse.SuiteVerdict, len(selected)), make([]error, len(selected))
	reuse.SideBySide(len(selected), len(selected), func(i int) {
		verdicts[i], errs[i] = r.Decide(selected[i], built[i], args.ReuseMode(), sandboxErr)
	})
	if err := errors.Join(errs...); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	unplaced, err := r.Unplaced(verdicts)
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	doc := reuse.BuildPlan(verdicts, unplaced, sandboxErr == nil)
	if asJSON {
		err = reuse.WritePlanJSON(os.Stdout, doc)
	} else {
		err = reuse.WritePlanText(os.Stdout, doc)
	}
	if err != nil {
		log.Errorf("%v", err)
		return 1
	}
	return 0
}
