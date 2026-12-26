package proc

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/testrun/internal/outtail"
	"zettel/testrun/internal/scripttest"
)

func TestOSExecCapturesMergedLinesAndTheExitStatus(t *testing.T) {
	// Arrange
	c := Cmd{Path: "/bin/sh", Args: []string{"-c", "echo out; echo err >&2; exit 3"}, Timeout: 5 * time.Second}

	// Act
	res, err := OSExec(context.Background(), c)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if res.Exit != 3 || res.TimedOut {
		t.Fatalf("exit %d, timed out %t; want 3, false", res.Exit, res.TimedOut)
	}
	if got := res.Text(); got != "out\nerr\n" && got != "err\nout\n" {
		t.Fatalf("text = %q, want both lines", got)
	}
}

func TestOSExecPassesTheAddedEnvironment(t *testing.T) {
	// Arrange
	c := Cmd{Path: "/bin/sh", Args: []string{"-c", `echo "$GOMEASURE_PROBE"`}, Env: []string{"GOMEASURE_PROBE=yes"}, Timeout: 5 * time.Second}

	// Act
	res, err := OSExec(context.Background(), c)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "yes\n" {
		t.Fatalf("text = %q", res.Text())
	}
}

func TestOSExecEndsTheWholeGroupAtItsTimeout(t *testing.T) {
	// Arrange: the shell leaves a grandchild that holds the output pipe open
	// for 30s. OSExec reads that pipe to its end, so it can return before
	// then only if the timeout ended the grandchild too. (Its pid cannot be
	// probed instead: a killed orphan answers kill(pid, 0) until init reaps
	// it.) The timeout passes once the grandchild runs.
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	running := scripttest.Reports(t, func() { clk.Advance(5 * time.Second) })
	c := Cmd{Path: "/bin/sh", Args: []string{"-c", "sleep 30 & " + running + "; wait"}, Timeout: 5 * time.Second}

	start := time.Now()

	// Act
	res, err := osExec(context.Background(), clk, c)

	// Assert
	returned := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatal("TimedOut = false")
	}
	if returned >= 30*time.Second {
		t.Fatalf("OSExec returned after %v: the grandchild held the pipe to its end", returned)
	}
}

// A PROCESS THAT LEFT ITS GROUP ENDS AT ITS TIMEOUT all the same.
func TestOSExecEndsAProcessThatLeftItsGroup(t *testing.T) {
	// Arrange: it joins its child's group, says how that went, calls here and
	// hangs. The call ends its time.
	const script = `$| = 1; pipe(R, W); my $c = fork; if (!$c) { close W; <R>; exit } setpgid($c, $c);
		print setpgid(0, $c) ? "left\n" : "held\n"; IO::Socket::INET->new($ARGV[0]) or die $@; sleep 600`
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		if c, err := l.Accept(); err == nil {
			c.Close()
		}
	}()

	// Act
	res, err := OSExec(ctx, Cmd{Path: "/usr/bin/perl", Args: []string{"-MPOSIX", "-MIO::Socket::INET", "-e", script, l.Addr().String()}, Timeout: 30 * time.Second})

	// Assert
	if err != nil || !res.TimedOut || res.Text() != "left\n" {
		t.Fatalf("%+v (%v)", res, err)
	}
}

// WHAT LEFT THE PROCESS'S GROUP MAY HOLD ITS OUTPUT OPEN FOREVER, and the
// read ends all the same, saying so.
func TestOSExecEndsThoughAStrayHoldsItsOutput(t *testing.T) {
	// Arrange: the child is in a session of its own before its parent ends.
	const script = `pipe(R, W); if (fork) { close W; <R>; exit 3 } close R; setsid; $| = 1; print "$$\n"; close W; sleep 60`

	// Act
	res, err := OSExec(context.Background(), Cmd{Path: "/usr/bin/perl", Args: []string{"-MPOSIX", "-e", script}, Timeout: 30 * time.Second})

	// Assert
	pid, perr := strconv.Atoi(strings.TrimSpace(res.Text()))
	if perr != nil {
		t.Fatalf("no stray: %q (%v)", res.Text(), err)
	}
	if kerr := syscall.Kill(pid, syscall.SIGKILL); kerr != nil {
		t.Errorf("the stray did not outlive its parent: %v", kerr)
	}
	if err != nil || res.Exit != 3 || res.TimedOut || !res.Strays {
		t.Fatalf("%+v (%v)", res, err)
	}
}

func TestReadLinesKeepsNoMoreThanItsLimit(t *testing.T) {
	const three, block = "ab\ncd\nef\n", 4096 // a buffered read's worth
	cases := []struct {
		name  string
		in    string
		limit int64
		want  string
	}{
		{"under it, everything", three, 1000, three},
		{"exactly it", three, 9, three},
		{"past it, how much is gone", three, 4, "ab\nc\nproc: 5 more bytes of output are not kept\n"},
		{"empty lines fill it too", strings.Repeat("\n", 3*block), 2 * block, strings.Repeat("\n", block) + "proc: 8192 more bytes of output are not kept\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := readLines(strings.NewReader(tc.in), time.Now(), tc.limit)

			// Assert
			if text := (Result{Lines: got.lines}).Text(); got.err != nil || text != tc.want {
				t.Fatalf("read %q (%v), want %q", text, got.err, tc.want)
			}
		})
	}
	t.Run("a read that fails is said", func(t *testing.T) {
		got := readLines(iotest.ErrReader(io.ErrClosedPipe), time.Now(), 10)
		if got.err != io.ErrClosedPipe {
			t.Fatalf("read ended with %v", got.err)
		}
	})
}

func TestOSExecRefusesAnUnboundedCommand(t *testing.T) {
	// Act
	_, err := OSExec(context.Background(), Cmd{Path: "/bin/true"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "has no timeout") {
		t.Fatalf("err = %v, want the missing bound refused", err)
	}
}

func TestOSExecReportsACommandThatCannotStart(t *testing.T) {
	// Act
	_, err := OSExec(context.Background(), Cmd{Path: filepath.Join(t.TempDir(), "absent"), Timeout: time.Second})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("err = %v, want the start failure", err)
	}
}

func TestCounterCountsEveryProcessAndItsCPU(t *testing.T) {
	// Arrange
	c := &Counter{Name: "x", Procs: 1, Exec: func(context.Context, Cmd) (Result, error) { return Result{CPU: time.Second}, nil }}

	// Act
	for i := 0; i < 3; i++ {
		if _, err := c.Run(context.Background(), Cmd{Path: "/bin/true"}); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if c.Processes != 3 || c.CPU != 3*time.Second {
		t.Fatalf("processes %d, cpu %s", c.Processes, c.CPU)
	}
}

func TestCounterEndsAtAnInterrupt(t *testing.T) {
	tests := []struct {
		name string
		// cancelDuring cancels while the process runs, else before it.
		cancelDuring bool
		want         string
	}{
		{name: "before a process starts", want: "x: interrupted: context canceled"},
		{name: "while a process runs", cancelDuring: true, want: "x: interrupted during tool: context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx, cancel := context.WithCancel(context.Background())
			ran := false
			c := &Counter{Name: "x", Procs: 1, Exec: func(context.Context, Cmd) (Result, error) {
				ran = true
				cancel()
				return Result{TimedOut: true, CPU: time.Second}, nil
			}}
			if !tt.cancelDuring {
				cancel()
			}

			// Act
			res, err := c.Run(ctx, Cmd{Path: "/usr/bin/tool"})

			// Assert: what it did until then is told.
			if res.TimedOut != tt.cancelDuring || res.CPU != c.CPU {
				t.Errorf("it did %+v", res)
			}
			if err == nil || err.Error() != tt.want {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if ran != tt.cancelDuring {
				t.Fatalf("ran = %t", ran)
			}
		})
	}
}

func TestCounterCapsEveryProcessItRuns(t *testing.T) {
	// Arrange: a command carrying a GOMAXPROCS of its own.
	var env []string
	c := &Counter{Name: "x", Procs: 2, Exec: func(_ context.Context, cmd Cmd) (Result, error) {
		env = cmd.Env
		return Result{}, nil
	}}
	cmd := Cmd{Path: "/bin/true", Env: []string{"A=1", "GOMAXPROCS=16"}}

	// Act
	if _, err := c.Run(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}

	// Assert: the cap comes last, so it wins, and the caller's slice is
	// left alone.
	if len(env) != 3 || env[2] != "GOMAXPROCS=2" {
		t.Fatalf("env = %v, want the cap last", env)
	}
	if len(cmd.Env) != 2 {
		t.Fatalf("the caller's env became %v", cmd.Env)
	}
}

func TestCounterRefusesNoCap(t *testing.T) {
	// Arrange
	ran := false
	c := &Counter{Name: "x", Exec: func(context.Context, Cmd) (Result, error) {
		ran = true
		return Result{}, nil
	}}

	// Act
	_, err := c.Run(context.Background(), Cmd{Path: "/bin/true"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "x: the process cap must be at least 1, got 0") || ran {
		t.Fatalf("err = %v, ran %t", err, ran)
	}
}

func TestACounterCountsProcessesRunSideBySide(t *testing.T) {
	// Arrange
	const n = 50
	c := &Counter{Name: "x", Procs: 2, Exec: func(context.Context, Cmd) (Result, error) { return Result{CPU: time.Second}, nil }}
	var wg sync.WaitGroup

	// Act
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Run(context.Background(), Cmd{Path: "p"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	// Assert
	if c.Used() != n*time.Second || c.Processes != n {
		t.Fatalf("%d processes, %s", c.Processes, c.Used())
	}
}

func TestRunWideGivesOneProcessItsOwnWidth(t *testing.T) {
	// Arrange
	var env []string
	c := &Counter{Name: "x", Procs: 2, Exec: func(_ context.Context, cmd Cmd) (Result, error) { env = cmd.Env; return Result{}, nil }}

	// Act
	_, err := c.RunWide(context.Background(), Cmd{Path: "p", Env: []string{"GOMAXPROCS=1"}}, 8)

	// Assert
	if err != nil || env[len(env)-1] != "GOMAXPROCS=8" {
		t.Fatalf("env %q (%v)", env, err)
	}
}

func TestResultTailIsTheEndOfTheOutput(t *testing.T) {
	short := []Line{{Text: "first"}, {Text: "last"}}
	long := append([]Line{{Text: "first"}, {Text: strings.Repeat("x", outtail.Bytes)}}, Line{Text: "last"})
	for _, tc := range []struct {
		name  string
		lines []Line
		want  string
	}{
		{"no output", nil, ""},
		{"a short output is whole", short, "first\nlast\n"},
		{"a long output keeps its last lines", long, "last\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := Result{Lines: tc.lines}.Tail()

			// Assert
			if got != tc.want {
				t.Fatalf("Tail = %q, want %q", got, tc.want)
			}
		})
	}
}
