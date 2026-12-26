// Package scriptrunner runs one shell-invoked script and reports its combined
// output and exit code.
//
// It is the ONE process-spawning script runner in the daemon: the rollout
// controller's deploy chain and the merge orchestrator's test gate both
// consume it through their own copy of the same narrow interface (see
// internal/rollout's Deployer and internal/merge/api.go's ScriptRunner). A
// script that RAN AND FAILED is a non-zero exit code and a NIL error; an
// error is returned only when the run could not be CLASSIFIED at all — an
// empty argv, a script that could not be spawned, or a context that ended
// first. A caller that wants "did it succeed" reads the exit code, not the
// error.
package scriptrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"zettel/logging/childgroup"

	"zettel/daemon/internal/childproc"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/procgroup"
	"zettel/logging/clock"
)

// Runner runs a script in a directory. It holds no state of a run, so
// one instance serves every caller in the daemon.
type Runner struct {
	log dlog.Logger
	// clock is what Options.Timeout is counted on; a test drives it.
	clock clock.Source
}

// New builds the runner. log is required; every run is recorded through it,
// because a script the daemon spawns on the deploy chain or the merge test
// gate is exactly the kind of external, hard-to-reproduce step whose outcome
// must survive in the durable log.
func New(log dlog.Logger) (*Runner, error) {
	if log == nil {
		return nil, fmt.Errorf("scriptrunner: a logger is required")
	}
	return &Runner{log: log, clock: clock.System{}}, nil
}

// Run executes argv in dir and returns the combined stdout and stderr with
// the process's exit code. It is RunLines with nobody listening.
func (r *Runner) Run(ctx context.Context, dir string, argv []string) (string, int, error) {
	return r.RunLines(ctx, dir, argv, nil)
}

// RunLines executes argv in dir and returns the combined stdout and stderr with
// the process's exit code, handing each line of that output to onLine AS IT IS
// WRITTEN (without its newline), so a caller can follow a long script live. A
// last line with no newline is handed over when the script exits. onLine runs
// on one goroutine at a time; nil hands nothing over.
//
// An empty argv or an empty dir is refused before anything is spawned: every
// caller names both a script and a directory to run it in, so either being
// blank is a caller bug rather than a runtime condition to classify. A
// refusal and a failed spawn are both reported as errors alongside a failed
// run's own non-zero code, per the package doc's RAN-AND-FAILED-versus
// COULD-NOT-BE-CLASSIFIED distinction.
func (r *Runner) RunLines(ctx context.Context, dir string, argv []string, onLine func(string)) (string, int, error) {
	run, err := r.RunLinesMeasured(ctx, dir, argv, onLine)
	return run.Output, run.ExitCode, err
}

// Run is one script run's answer, measured: its combined output, its exit
// code, and what it cost.
type Run struct {
	Output   string
	ExitCode int
	// CPU is the processor time the script and every descendant it waited for
	// spent, user and system together, as the kernel's wait accounting reports
	// it; zero when nothing was spawned.
	CPU time.Duration
	// Wall is how long the run took, spawn to exit.
	Wall time.Duration
	// TimedOut reports that the run outlived Options.Timeout and its process
	// group was killed: a classified answer, like a non-zero exit, with
	// ExitCode -1 and a nil error.
	TimedOut bool
}

// Options are what a caller may set beyond the script and its directory.
type Options struct {
	// Env is added to the daemon's own environment (scrubbed of every
	// repository-selecting git variable), each entry "KEY=value"; a key here
	// overrides the inherited one.
	Env []string
	// Timeout bounds the run. Zero is no bound of the runner's own. A run that
	// outlives it is killed and answered as TimedOut, never as an error: the
	// caller set the bound, so reaching it is an outcome the caller judges.
	Timeout time.Duration
	// Grace is how long a run cut short (its timeout, its caller's
	// cancellation) has to clean up: its group is sent SIGTERM, and SIGKILL
	// only if it still stands once Grace has passed. Zero kills at once.
	Grace time.Duration
	// ExtraFiles are open files the script inherits after its standard
	// streams, extra[i] as fd 3+i (a test run's events pipe). The caller keeps
	// its own copies and closes them when the run answers.
	ExtraFiles []*os.File
}

// Cores is the run's average processor use, in cores: its CPU time over its
// wall time. Zero for a run that took no time.
func (r Run) Cores() float64 {
	if r.Wall <= 0 {
		return 0
	}
	return r.CPU.Seconds() / r.Wall.Seconds()
}

// RunLinesMeasured is RunLines answering the run's cost along with its output
// and exit code: what a caller that schedules runs by the processor they take
// learns that cost from.
func (r *Runner) RunLinesMeasured(ctx context.Context, dir string, argv []string, onLine func(string)) (Run, error) {
	return r.RunLinesWith(ctx, dir, argv, Options{}, onLine)
}

// RunLinesWith is RunLinesMeasured with Options: an environment added to the
// script's, and a timeout the runner owns.
func (r *Runner) RunLinesWith(ctx context.Context, dir string, argv []string, opts Options, onLine func(string)) (Run, error) {
	if err := r.refuseUnnamed(dir, argv); err != nil {
		return Run{}, err
	}

	caller := ctx
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = r.clock.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	cmd := childproc.CommandContext(ctx, dir, argv[0], argv[1:]...)
	// A CANCELLED RUN TAKES ITS CHILDREN WITH IT. The script runs in its own
	// process group and the context's end kills the whole group: killing the
	// script alone left a child it started holding the output pipe open, and
	// Wait waited for that child as long as it lived, so the caller's
	// cancellation was not honored. (exec's WaitDelay is NOT the bound here:
	// it also runs after an ordinary exit, and under load it cut the output of
	// scripts that had finished and answered.)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	graced := false
	cmd.Cancel = func() error {
		if opts.Grace > 0 {
			graced = true
			return r.terminateGroup(cmd.Process.Pid, opts.Grace, argv[0], dir)
		}
		return childgroup.KillGroup(cmd.Process.Pid)
	}
	cmd.Env = childEnv(opts.Env)
	cmd.ExtraFiles = opts.ExtraFiles
	// stdout and stderr are combined, in order, into one buffer: a caller
	// painting a test gate's output or a deploy step's log wants what a
	// terminal would have shown, not two streams it must interleave itself.
	out := &lineWriter{onLine: onLine}
	cmd.Stdout = out
	cmd.Stderr = out

	// WHEN THE CONTEXT ENDED is noted, so the cancelled run's record says how
	// long ending the script took: the figure a caller's stop bound is sized
	// from.
	sinceEnd, unwatch := childproc.NoteEnd(ctx)
	defer unwatch()
	began := time.Now()
	err := cmd.Run()
	measured := Run{Wall: time.Since(began)}
	if cmd.ProcessState != nil {
		measured.CPU = cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	}
	out.flush()
	output := out.buf.String()
	measured.Output = output

	// A SCRIPT THE CONTEXT KILLED DID NOT ANSWER. exec reports the kill as an
	// *ExitError (signal: killed, exit code -1), which read below as a script
	// that ran and failed with code -1; it is the context ending, and is
	// classified as that.
	var exitErr *exec.ExitError
	// THE RUNNER'S OWN BOUND WAS REACHED: the caller's context still stands,
	// so it was the timeout the caller set, an outcome rather than an error.
	if opts.Timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) && caller.Err() == nil {
		r.log.Debug("daemon.scriptrunner.run", "script ran past its timeout and was killed; its caller judges the timeout", dlog.Context{
			"script": argv[0], "dir": dir, "timeout_ms": opts.Timeout.Milliseconds(),
		})
		measured.ExitCode = -1
		measured.TimedOut = true
		return measured, nil
	}
	// A script given a grace may answer its SIGTERM with an exit code of its
	// own, which is the context ending all the same.
	if errors.As(err, &exitErr) && (exitErr.ExitCode() == -1 || graced) && ctx.Err() != nil {
		err = fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	if err == nil {
		r.log.Debug("daemon.scriptrunner.run", "script ran to completion", dlog.Context{
			"script": argv[0], "dir": dir, "exit_code": 0,
		})
		return measured, nil
	}
	if errors.As(err, &exitErr) {
		// The process ran and answered with a non-zero code: that is a
		// classified, non-error outcome, per the package's RAN-AND-FAILED
		// ruling.
		//
		// THE CALLER OWNS THE LEVEL, so this record is DEBUG. Whether a
		// non-zero exit is a failure depends on what was asked: `launchctl
		// print` of a service that has left its domain exits 113 as the
		// ordinary "stopped" answer, while a build step's non-zero exit is an
		// ERROR. Every caller logs its own judgement of the code (the deploy's
		// builder and services, the merge gate), so a WARN here was a second,
		// context-free verdict that was wrong whenever the exit was expected
		// (2026-09-24, a deploy's sidecar stop).
		code := exitErr.ExitCode()
		r.log.Debug("daemon.scriptrunner.run", "script exited non-zero; its caller judges the exit", dlog.Context{
			"script": argv[0], "dir": dir, "exit_code": code,
		})
		measured.ExitCode = code
		return measured, nil
	}

	// THE CALLER CANCELLED IT. A context the caller cancelled (a daemon
	// standing down, a client that hung up) ended the run on purpose; that is
	// the caller's decision, not a failure of the script, so it is INFO here
	// and the caller sees the cancellation in the returned error. A DEADLINE
	// is different: the script ran out of the time it was given, which stays
	// the error below.
	if errors.Is(err, context.Canceled) {
		r.log.Info("daemon.scriptrunner.run", "the caller cancelled the script before it finished", dlog.Context{
			"script": argv[0], "dir": dir, "cause": err.Error(), "stop_ms": sinceEnd().Milliseconds(),
		})
		return measured, fmt.Errorf("scriptrunner: run %s: %w", argv[0], err)
	}

	// The process never produced an exit code at all: it could not be
	// spawned, or its deadline passed first. Either is a failure to CLASSIFY,
	// not an answer, so it is surfaced as an error rather than folded into a
	// fabricated exit code.
	r.log.Error("daemon.scriptrunner.run", "script could not be run", dlog.Context{
		"script": argv[0], "dir": dir, "cause": err.Error(),
	})
	return measured, fmt.Errorf("scriptrunner: run %s: %w", argv[0], err)
}

// refuseUnnamed refuses a run that names no script or no directory, before
// anything is spawned.
func (r *Runner) refuseUnnamed(dir string, argv []string) error {
	if len(argv) == 0 {
		err := fmt.Errorf("scriptrunner: argv is empty")
		r.log.Error("daemon.scriptrunner.run", "refused an empty argv", dlog.Context{"dir": dir})
		return err
	}
	if strings.TrimSpace(dir) == "" {
		err := fmt.Errorf("scriptrunner: dir is empty")
		r.log.Error("daemon.scriptrunner.run", "refused an empty dir", dlog.Context{"script": argv[0]})
		return err
	}
	return nil
}

// childEnv is a script's environment: the daemon's own, scrubbed of every
// repository-selecting git variable, with EXTRA over it.
func childEnv(extra []string) []string {
	return append(childgroup.ScrubRepositorySelectors(os.Environ()), extra...)
}

// Unattended is what a script nobody will ever end is started with.
type Unattended struct {
	// Env is Options.Env.
	Env []string
	// Output takes the script's standard output and error, as the script's own
	// descriptor: a pipe would leave a script that outlives this process
	// writing to nobody. REQUIRED.
	Output *os.File
	// ExtraFiles is Options.ExtraFiles, but the caller may close its own copies
	// as soon as the script has started.
	ExtraFiles []*os.File
}

// Exit is how an unattended script ended.
type Exit struct {
	// Code is its exit code, -1 when a signal ended it.
	Code int
	// Wall is how long it ran.
	Wall time.Duration
	// Err is why its end could not be read; nil when it was.
	Err error
}

// StartUnattended starts argv in dir and answers what its exit is delivered
// on, once. NOTHING HERE EVER SIGNALS IT: it takes no context and no timeout,
// it leads a process group of its own, and it goes on when this process ends.
// It is for a script that must not be cut midway. A script that could not be
// started is the error.
func (r *Runner) StartUnattended(dir string, argv []string, opts Unattended) (<-chan Exit, error) {
	if err := r.refuseUnnamed(dir, argv); err != nil {
		return nil, err
	}
	fields := dlog.Context{"script": argv[0], "dir": dir}
	if opts.Output == nil {
		err := fmt.Errorf("scriptrunner: %s is to run unattended with nowhere to write", argv[0])
		r.log.Error("daemon.scriptrunner.run", "refused an unattended script with no output file", dlog.WithCause(fields, err))
		return nil, err
	}
	cmd := childproc.Command(dir, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = childEnv(opts.Env)
	cmd.Stdout, cmd.Stderr = opts.Output, opts.Output
	cmd.ExtraFiles = opts.ExtraFiles
	began := time.Now()
	if err := cmd.Start(); err != nil {
		r.log.Error("daemon.scriptrunner.run", "unattended script could not be started", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("scriptrunner: start %s: %w", argv[0], err)
	}
	ended := make(chan Exit, 1)
	// UNCOUNTED: the daemon's exit waits for no script it may leave running.
	inflight.Standing(func() {
		err := cmd.Wait()
		ended <- r.unattendedExit(argv[0], cmd.ProcessState, err, time.Since(began), fields)
	})
	return ended, nil
}

// unattendedExit is the end of the unattended SCRIPT that ran for WALL: STATE's,
// unless waiting for it failed with ERR for anything but how it exited.
func (r *Runner) unattendedExit(script string, state *os.ProcessState, err error, wall time.Duration, fields dlog.Context) Exit {
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		r.log.Error("daemon.scriptrunner.run", "an unattended script's end could not be read", dlog.WithCause(fields, err))
		return Exit{Code: -1, Wall: wall, Err: fmt.Errorf("scriptrunner: read the end of %s: %w", script, err)}
	}
	r.log.Debug("daemon.scriptrunner.run", "unattended script ended; its caller judges the exit", dlog.Merge(fields, dlog.Context{
		"exit_code": state.ExitCode(), "wall_ms": wall.Milliseconds()}))
	return Exit{Code: state.ExitCode(), Wall: wall}
}

// termPass is how long terminateGroup waits for a group to end before it sends
// SIGTERM again. It bounds no operation: a pass that finds the group standing
// only signals it once more, until the grace ends.
const termPass = 10 * time.Millisecond

// terminateGroup ends process group PGID with SIGTERM, waiting up to GRACE for
// it to be gone, and SIGKILLs what still stands. A group killed past its grace
// is a WARN: whatever it held (a git lock file) may be left behind.
//
// ONE SIGTERM IS NOT ENOUGH, as one SIGKILL is not (childgroup.KillGroup): a
// child the shell has forked but that has not yet run its program takes the
// signal in the shell's own handler, which its program then never hears of. So
// SIGTERM goes to the group again each pass, until no member lives.
func (r *Runner) terminateGroup(pgid int, grace time.Duration, script, dir string) error {
	until, done := clock.System{}.WithTimeout(context.Background(), grace)
	defer done()
	for {
		if err := procgroup.Signal(pgid, syscall.SIGTERM); err != nil {
			return errors.Join(err, childgroup.KillGroup(pgid))
		}
		pass, passed := clock.System{}.WithTimeout(until, termPass)
		err := procgroup.AwaitGone(pass, pgid)
		passed()
		if err == nil {
			return nil
		}
		if until.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			continue
		}
		r.log.Warn("daemon.scriptrunner.run", "a script cut short did not end within its grace and was killed; what it held may be left behind", dlog.Context{
			"script": script, "dir": dir, "grace_ms": grace.Milliseconds(), "cause": err.Error(),
		})
		return childgroup.KillGroup(pgid)
	}
}

// lineWriter keeps everything written to it and hands each complete line to
// onLine the moment its newline arrives. exec calls Write from one goroutine
// at a time when stdout and stderr share one writer, so it needs no lock.
type lineWriter struct {
	buf     bytes.Buffer
	pending []byte
	onLine  func(string)
}

// Write keeps p and hands over every line p completes.
func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	if w.onLine == nil {
		return len(p), nil
	}
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.onLine(string(w.pending[:i]))
		w.pending = w.pending[i+1:]
	}
}

// flush hands over a last line that ended without a newline.
func (w *lineWriter) flush() {
	if w.onLine != nil && len(w.pending) > 0 {
		w.onLine(string(w.pending))
		w.pending = nil
	}
}
