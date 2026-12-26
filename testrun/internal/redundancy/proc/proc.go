// Package proc runs the processes every `testrun redundancy` adapter runs:
// each bounded, its whole group ended at its bound, its merged output kept
// line by line with when each line arrived, and its CPU counted.
package proc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"zettel/logging/clock"
	"zettel/testrun/internal/outtail"
)

// Cmd is one process the measurement runs.
type Cmd struct {
	Dir  string
	Path string
	Args []string
	// Env is added to the measurement's own environment.
	Env []string
	// Timeout bounds the process; zero is refused, every wait is bounded.
	Timeout time.Duration
}

// Line is one line of a process's merged stdout and stderr, stamped with
// when it arrived relative to the process's start.
type Line struct {
	At   time.Duration
	Text string
}

// Result is how a process ended.
type Result struct {
	Lines    []Line
	Exit     int
	TimedOut bool
	// Strays says something it started outlived it, out of its group and
	// holding its output open. One that holds nothing open goes unseen.
	Strays bool
	Wall   time.Duration
	CPU    time.Duration
}

// Text is the process's whole output.
func (r Result) Text() string {
	var b strings.Builder
	for _, l := range r.Lines {
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// Tail is the end of the process's output, for quoting in an error or a report.
func (r Result) Tail() string { return outtail.Of([]byte(r.Text())) }

// Exec runs one Cmd. An error is a process that could not be run at all; a
// process that ran and failed is a Result with its exit status.
type Exec func(ctx context.Context, c Cmd) (Result, error)

const (
	// drainBound is how long the output is read on once the process and its
	// group are gone. Reading what a pipe still holds, 64 KiB, takes under a
	// millisecond; the rest is for a loaded host (2026-12-23).
	drainBound = 2 * time.Second
	// maxOutput is how much memory a process's output may fill. The largest a
	// healthy one writes is a module's go list, some 10 MB; a fault can write
	// without end.
	maxOutput = 128 << 20
	// lineCost is what a line fills beside its bytes: the Line, and what the
	// allocator rounds up. An empty one costs no less.
	lineCost = 40
)

// OSExec is the real Exec. The process leads its own group, so a timeout
// ends it and everything it started but what left the group.
func OSExec(ctx context.Context, c Cmd) (Result, error) { return osExec(ctx, clock.System{}, c) }

// osExec is OSExec, the timeout counted on clk.
func osExec(ctx context.Context, clk clock.Source, c Cmd) (Result, error) {
	if c.Timeout <= 0 {
		return Result{}, fmt.Errorf("proc: %s has no timeout", c.Path)
	}
	ctx, cancel := clk.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("proc: pipe for %s: %w", c.Path, err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	start := time.Now()
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return Result{}, fmt.Errorf("proc: start %s %s: %w", c.Path, strings.Join(c.Args, " "), err)
	}
	pw.Close()
	lines := make(chan output, 1)
	go func() { lines <- readLines(pr, start, maxOutput) }()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var res Result
	select {
	case err = <-waited:
	case <-ctx.Done():
		res.TimedOut = true
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// It may have joined another group itself.
		_ = cmd.Process.Kill()
		err = <-waited
	}
	res.Wall = time.Since(start)
	// Whatever the process left behind in its group holds the pipe open; end
	// it. What left the group too still may, so the read has an end of its own.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err := pr.SetReadDeadline(time.Now().Add(drainBound)); err != nil {
		return res, fmt.Errorf("proc: bound the read of %s's output: %w", c.Path, err)
	}
	read := <-lines
	pr.Close()
	res.Lines, res.Strays = read.lines, errors.Is(read.err, os.ErrDeadlineExceeded)
	if read.err != nil && !res.Strays {
		return res, fmt.Errorf("proc: read the output of %s: %w", c.Path, read.err)
	}
	if ps := cmd.ProcessState; ps != nil {
		res.CPU = ps.UserTime() + ps.SystemTime()
		res.Exit = ps.ExitCode()
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return res, fmt.Errorf("proc: wait for %s: %w", c.Path, err)
	}
	return res, nil
}

// output is what a process wrote, and why the read of it ended (nil at its
// end).
type output struct {
	lines []Line
	err   error
}

// readLines reads r to its end, keeping what fits in limit bytes of memory.
func readLines(r io.Reader, start time.Time, limit int64) output {
	var out output
	kept := &io.LimitedReader{R: r, N: limit}
	br := bufio.NewReader(kept)
	for {
		s, err := br.ReadString('\n')
		if s != "" {
			out.lines = append(out.lines, Line{At: time.Since(start), Text: strings.TrimRight(s, "\n")})
			kept.N -= lineCost
		}
		if err == nil {
			continue
		}
		if err == io.EOF && kept.N <= 0 {
			// Read on, so the process never blocks on a full pipe.
			var cut int64
			if cut, err = io.Copy(io.Discard, r); cut > 0 {
				out.lines = append(out.lines, Line{At: time.Since(start), Text: fmt.Sprintf("proc: %d more bytes of output are not kept", cut)})
			}
		}
		if err != io.EOF {
			out.err = err
		}
		return out
	}
}

// DefaultProcs is a measurement's process cap: one test process at a time
// on two cores keeps the host's load near the two-digit range its other
// work needs (parent ruling, 2026-10-16: under about 24).
const DefaultProcs = 2

// Counter runs processes through Exec, counting each and its CPU, and ends
// a cancelled measurement: a process an interrupt cut short would
// otherwise read as a hang, and a hang as a kill.
type Counter struct {
	Exec Exec
	// Name prefixes its errors (the adapter's package).
	Name string
	// Procs caps every process it runs, and every process those spawn, at
	// GOMAXPROCS=Procs: go build's -p and compile workers, a test binary,
	// the systems an integration test starts. One measurement then holds a
	// few cores, not the host.
	Procs int
	// Seats hands each process its core seats; nil holds none.
	Seats     *Seats
	Processes int
	CPU       time.Duration
	// mu guards Processes and CPU: a measurement may run several at once.
	mu sync.Mutex
}

// Used is the CPU of every process ended so far.
func (c *Counter) Used() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.CPU
}

// Run runs one process.
func (c *Counter) Run(ctx context.Context, cmd Cmd) (Result, error) {
	return c.RunWide(ctx, cmd, c.Procs)
}

// RunWide is Run for a process that alone may use the measurement's whole
// width, as a build does.
func (c *Counter) RunWide(ctx context.Context, cmd Cmd, procs int) (Result, error) {
	if procs < 1 {
		return Result{}, fmt.Errorf("%s: the process cap must be at least 1, got %d", c.Name, procs)
	}
	// Last, so it wins over any GOMAXPROCS the command or the measurement's
	// own environment carries.
	cmd.Env = append(slices.Clone(cmd.Env), "GOMAXPROCS="+strconv.Itoa(procs))
	return c.count(ctx, cmd, func() (Result, error) { return c.Seats.seated(ctx, c.Exec, cmd, procs) })
}

// Ask runs a process that only reads how the host is. It holds no core seat:
// it uses next to no CPU, and what it answers may be what a wait is for.
func (c *Counter) Ask(ctx context.Context, cmd Cmd) (Result, error) {
	return c.count(ctx, cmd, func() (Result, error) { return c.Exec(ctx, cmd) })
}

// count runs cmd by run, counting it and its CPU. One an interrupt cut short is an
// error, beside what it did until then.
func (c *Counter) count(ctx context.Context, cmd Cmd, run func() (Result, error)) (Result, error) {
	if ctx.Err() != nil {
		return Result{}, fmt.Errorf("%s: interrupted: %w", c.Name, context.Cause(ctx))
	}
	res, err := run()
	c.mu.Lock()
	c.Processes++
	c.CPU += res.CPU
	c.mu.Unlock()
	if err == nil && ctx.Err() != nil {
		return res, fmt.Errorf("%s: interrupted during %s: %w", c.Name, filepath.Base(cmd.Path), context.Cause(ctx))
	}
	return res, err
}
