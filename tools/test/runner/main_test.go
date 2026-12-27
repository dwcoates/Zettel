package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	testrunv1 "zettel/proto/testrun/v1"

	"google.golang.org/protobuf/proto"

	"zettel/testrun/internal/cli"
	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/events"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/seats"
	"zettel/testrun/reap"
)

// envAsTestrun makes this test binary the testrun command itself, so a test
// starts the real sentinel, runner and warden by re-executing it.
const envAsTestrun = "TESTRUN_TEST_AS_TESTRUN"

// envTestSeats is the directory of the seat pool that command's measurements
// share instead of the host's.
const envTestSeats = "TESTRUN_TEST_SEATS"

// envIdles makes this test binary a process that says it runs, then waits for its
// input to end.
const envIdles = "TESTRUN_TEST_IDLES"

func TestMain(m *testing.M) {
	if os.Getenv(envIdles) != "" {
		fmt.Println("runs")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(1)
		}
		return
	}
	if os.Getenv(envAsTestrun) != "" {
		if dir := os.Getenv(envTestSeats); dir != "" {
			measurementSeats = dir
		}
		main()
		return
	}
	os.Exit(m.Run())
}

// ownedDup answers a descriptor of its own onto F, for code under test that
// makes an *os.File of the number it is handed and so owns it. NEVER HAND SUCH
// CODE F's OWN NUMBER: the second *os.File's finalizer closes the number at
// some later collection, when it may be anybody's, and it once closed the
// runtime's signal pipe, which crashed this package's whole test binary
// ("signal_recv: inconsistent state").
func ownedDup(t *testing.T, f *os.File) int {
	t.Helper()
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

func TestForwardEvents(t *testing.T) {
	// Arrange: an open file standing in for the invoker's events stream.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd := ownedDup(t, w)

	// Act
	argv, extra, err := forwardEvents([]string{"--module", "/m", "--events-fd", strconv.Itoa(fd)})
	for _, f := range extra {
		defer f.Close()
	}

	// Assert
	if err != nil || !reflect.DeepEqual(argv, []string{"--module", "/m", "--events-fd", "4"}) || len(extra) != 1 || extra[0].Fd() != uintptr(fd) {
		t.Fatalf("forwardEvents = %v, %v, %v; want the runner told fd 4 and the stream forwarded", argv, extra, err)
	}
}

func TestForwardEventsWithoutAStream(t *testing.T) {
	// Act
	argv, extra, err := forwardEvents([]string{"--module", "/m"})

	// Assert
	if err != nil || !reflect.DeepEqual(argv, []string{"--module", "/m"}) || extra != nil {
		t.Fatalf("forwardEvents = %v, %v, %v; want argv unchanged and nothing forwarded", argv, extra, err)
	}
}

func TestForwardEventsRefusesAStandardStream(t *testing.T) {
	// Act
	_, _, err := forwardEvents([]string{"--events-fd", "1"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "not a file descriptor past stderr") {
		t.Fatalf("forwardEvents = %v, want the standard stream refused", err)
	}
}

func writeRequest(t *testing.T, req proto.Message) string {
	t.Helper()
	data, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "req.pb")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRedundancyRequestArgvLowersTheRequest(t *testing.T) {
	// Arrange
	path := writeRequest(t, &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Report{Report: &testrunv1.RedundancyReport{MeasurementFile: "/m.json"}}})

	// Act
	got, err := redundancyRequestArgv([]string{"--request", path, "--repo", "/r"}, t.TempDir())

	// Assert
	if err != nil || strings.Join(got, " ") != "report -in /m.json" {
		t.Fatalf("redundancyRequestArgv = %q, %v; want the report's flags", got, err)
	}
}

func TestRedundancyRequestArgvRefuses(t *testing.T) {
	report := &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Report{Report: &testrunv1.RedundancyReport{MeasurementFile: "/m.json"}}}
	cases := []struct {
		name string
		argv func(t *testing.T) []string
		want string
	}{
		{name: "no repository", argv: func(t *testing.T) []string { return []string{"--request", writeRequest(t, report)} }, want: "both required"},
		{name: "a flag with no value", argv: func(t *testing.T) []string { return []string{"--request"} }, want: "--request needs a value"},
		{name: "an unknown argument", argv: func(t *testing.T) []string { return []string{"--bogus", "x"} }, want: `unknown argument "--bogus"`},
		{name: "an unreadable request", argv: func(t *testing.T) []string {
			return []string{"--request", filepath.Join(t.TempDir(), "none.pb"), "--repo", "/r"}
		}, want: "read the request"},
		{name: "a request naming no command", argv: func(t *testing.T) []string {
			return []string{"--request", writeRequest(t, &testrunv1.RedundancyRequest{}), "--repo", "/r"}
		}, want: "names no command"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := redundancyRequestArgv(tc.argv(t), t.TempDir())

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("redundancyRequestArgv = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// logBuffers is a run.Log whose lines a test reads back.
func logBuffers() (*run.Log, *bytes.Buffer, *bytes.Buffer) {
	var out, errs bytes.Buffer
	return &run.Log{Out: &out, Err: &errs, Now: time.Now}, &out, &errs
}

func TestEventsStreamIsCloseOnExec(t *testing.T) {
	// Arrange: a write end standing in for the invoker's events stream,
	// inherited without close-on-exec as a started runner holds it.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd := ownedDup(t, w)
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, 0); errno != 0 {
		t.Fatalf("clear close-on-exec: %v", errno)
	}

	// Act
	stream, err := eventsStream(fd)

	// Assert
	if err != nil || stream.Fd() != uintptr(fd) {
		t.Fatalf("eventsStream = %v, %v; want the stream at fd %d", stream, err, fd)
	}
	defer stream.Close()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
	if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
		t.Fatalf("fd flags = %#x (%v), want FD_CLOEXEC so no unit inherits the stream", flags, errno)
	}
}

func TestEventsStreamRefusesAClosedDescriptor(t *testing.T) {
	// Act
	_, err := eventsStream(-1)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "is not an open file") {
		t.Fatalf("eventsStream = %v, want a descriptor that is no file refused", err)
	}
}

func TestARunThatCannotBeSetUpStatesItsAbort(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	cases := []struct {
		name       string
		start      func(*run.Log, *events.Emitter) int
		wantDetail string
	}{
		{name: "no temp root can be made", start: func(log *run.Log, ev *events.Emitter) int {
			return runRooted(context.Background(), log, cli.Args{}, "", "", missing, nil, nil, ev, nil, 0)
		}, wantDetail: "create the run's temp root: "},
		{name: "no scratch directory can be made", start: func(log *run.Log, ev *events.Emitter) int {
			return runIn(context.Background(), log, cli.Args{}, "", "", missing, nil, ev, nil, 0)
		}, wantDetail: "create the run's scratch directory: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: runIn moves TMPDIR to the run's root.
			t.Setenv("TMPDIR", os.TempDir())
			log, _, errs := logBuffers()
			var stream bytes.Buffer

			// Act
			code := tc.start(log, events.New(&stream, log))

			// Assert
			ev, err := events.Read(bufio.NewReader(&stream))
			if code != 1 || err != nil || !strings.HasPrefix(ev.GetAborted().GetDetail(), tc.wantDetail) {
				t.Fatalf("exit = %d, event = %v, %v; want 1 and an aborted saying %q", code, ev, err, tc.wantDetail)
			}
			if !strings.Contains(errs.String(), tc.wantDetail) {
				t.Fatalf("errors = %q, want the cause logged", errs.String())
			}
		})
	}
}

func TestARunThatFailsBeforeItsRunnerStartsStatesItsAbort(t *testing.T) {
	// Arrange: a module with no requirements manifest, and the events on a pipe
	// whose write end the runner takes over and closes.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	fd, err := syscall.Dup(int(w.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	code := runnerCmd([]string{"--module", t.TempDir(), "--events-fd", strconv.Itoa(fd)})

	// Assert
	ev, err := events.Read(bufio.NewReader(r))
	if code != 1 || err != nil || ev.GetAborted().GetDetail() == "" {
		t.Fatalf("exit = %d, event = %v, %v; want 1 and an aborted with its cause", code, ev, err)
	}
}

// TestRunningAndPlanningSetTheRunnersPathFirst pins that both commands put the
// process on the runner's own PATH before they start anything: a module with
// no requirements manifest, which names that PATH's Emacs, is refused.
func TestRunningAndPlanningSetTheRunnersPathFirst(t *testing.T) {
	tests := []struct {
		name     string
		cmd      func(*run.Log, []string) int
		wantCode int
	}{
		{"plan", planCmd, 2},
		{"run", func(_ *run.Log, argv []string) int { return runnerCmd(argv) }, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := os.Getenv("PATH")
			t.Setenv("PATH", path)
			log, _, errs := logBuffers()
			module := t.TempDir()

			// Act
			code := tt.cmd(log, []string{"--module", module})

			// Assert
			if code != tt.wantCode || os.Getenv("PATH") != path {
				t.Fatalf("exit %d with PATH %q, want exit %d and PATH untouched", code, os.Getenv("PATH"), tt.wantCode)
			}
			if tt.name == "plan" && !strings.Contains(errs.String(), "read the requirements manifest") {
				t.Fatalf("logged %q", errs.String())
			}
		})
	}
}

func TestSelectCmdExitsOnItsAnswer(t *testing.T) {
	request, err := proto.Marshal(&testrunv1.SuiteSelectionRequest{Scope: &testrunv1.SuiteSelectionRequest_EverySuite{
		EverySuite: &testrunv1.SuiteSelectionEverySuite{Reason: "a test asks"}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	requestPath := filepath.Join(dir, "request.pb")
	if err := os.WriteFile(requestPath, request, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		request  string
		want     int
		wantsLog bool
	}{
		{name: "a request is answered", request: requestPath, want: 0},
		{name: "a missing request is refused", request: filepath.Join(dir, "absent.pb"), want: 2, wantsLog: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log, _, errs := logBuffers()
			answer := filepath.Join(t.TempDir(), "answer.pb")

			// Act
			got := selectCmd(log, []string{"--request", tt.request, "--answer", answer})

			// Assert
			_, statErr := os.Stat(answer)
			if got != tt.want || (statErr == nil) != (tt.want == 0) || (errs.Len() > 0) != tt.wantsLog {
				t.Fatalf("selectCmd = %d, answer stat %v, errors %q; want exit %d", got, statErr, errs.String(), tt.want)
			}
		})
	}
}

// TestACutMeasurementLeavesNothingRunning kills a measurement's process group,
// as the daemon's exit does, while a process the measurement started in a
// group of its own is under way.
func TestACutMeasurementLeavesNothingRunning(t *testing.T) {
	// Arrange: a package of the roster in a tree of its own, and a load probe, the first
	// process a measurement runs, that says its pid and its runner's on a
	// pipe, then hangs. It is not one of the processes the fence runs, so no
	// sandbox starts inside this test's own.
	root := t.TempDir()
	for _, dir := range []string{"tools/test/runner/roster", "src/webapp/src", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"tools/test/runner/roster/roster.go", "src/webapp/src/a.ts"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(root, "started")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	probe := "#!/bin/sh\necho $$ $PPID >\"$STARTED\"\nexec /bin/sleep 300\n"
	if err := os.WriteFile(filepath.Join(root, "bin/sysctl"), []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	runLog := filepath.Join(root, "run.log")
	cmd := exec.Command(os.Args[0], "redundancy", "vitest", "-package", filepath.Join(root, "src", "webapp"), "-mutate", "src/a.ts",
		"-out", filepath.Join(root, "out"), "-max-load", "100000")
	// This test's unit holds one of the host's seats, so a measurement would
	// refuse to wait for another: this one shares a pool of its own.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, cores.NestedEnv+"=") })
	cmd.Env = append(env, envAsTestrun+"=1", envTestSeats+"="+filepath.Join(root, "seats"), cores.EnvBackground+"=nice-19",
		"ZETTEL_HOME="+filepath.Join(root, "zettel"), "ZETTEL_TEST_RUN_LOG="+runLog, "STARTED="+fifo, "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Opened for writing too, so the open waits for nobody; a measurement
	// that ends before it runs the probe closes ended instead.
	pipe, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	started := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(pipe).ReadString('\n')
		started <- line
	}()
	var unit, runner int
	select {
	case line := <-started:
		if _, err := fmt.Sscan(line, &unit, &runner); err != nil {
			t.Fatalf("the probe said %q: %v", line, err)
		}
	case err := <-ended:
		t.Fatalf("the measurement ended (%v) before it ran the probe:\n%s", err, out.String())
	}

	// Act
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-ended

	// Assert
	left, err := reap.OSTable{}.AwaitExit([]int{unit, runner}, reap.KillExitBound)
	if err != nil || len(left) > 0 {
		t.Fatalf("pids %v outlived the cut (%v)", left, err)
	}
	logged, err := os.ReadFile(runLog)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the run's log:\n%s", logged)
	if !strings.Contains(string(logged), "the sentinel is gone (the run was cut)") {
		t.Fatalf("the run's log = %s, want the cut recorded", logged)
	}
}

func TestTheRunsCoresAreRefusedOnceItsContextEnds(t *testing.T) {
	// Arrange
	log, _, _ := logBuffers()
	ctx, cancel := context.WithCancel(context.Background())
	host, _, err := runHost(ctx, cores.Plan{Seats: 1, Dir: t.TempDir()}, 19, log)
	if err != nil {
		t.Fatal(err)
	}
	cancel()

	// Act
	release, err := host.Hold("u", 1, 1)

	// Assert
	if !errors.Is(err, seats.ErrCut) || release != nil {
		t.Fatalf("Hold = %v; want ErrCut and no cores", err)
	}
}

func TestASignalCutsTheRunBeforeItIsPlanned(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			// Arrange
			log, _, errs := logBuffers()
			ctx, _, stop := cutContext()
			defer stop()
			var stream bytes.Buffer
			ev := events.New(&stream, log)
			if _, cut := cutBeforePlanning(ctx, log, ev, cli.Args{}); cut {
				t.Fatal("a run nothing interrupted was cut")
			}

			// Act
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			<-ctx.Done()
			code, cut := cutBeforePlanning(ctx, log, ev, cli.Args{})

			// Assert
			want := "the run was interrupted before it was planned: "
			if code != 130 || !cut || !strings.Contains(errs.String(), "ERROR: "+want) {
				t.Fatalf("answered %d, %v, logged %q; want 130, cut, %q", code, cut, errs, want)
			}
			if got, err := events.Read(bufio.NewReader(&stream)); err != nil || !strings.HasPrefix(got.GetAborted().GetDetail(), want) {
				t.Fatalf("stated %v, %v; want an aborted saying %q", got, err, want)
			}
		})
	}
}
