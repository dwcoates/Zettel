package scriptrunner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock/clocktest"
)

// writeScript writes an executable shell script named name into dir and
// returns its path.
func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return path
}

func newRunner(t *testing.T) *Runner {
	t.Helper()
	r, err := New(dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func TestRunSuccessCapturesOutputAndZeroExit(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "ok.sh", "echo hello\n")
	r := newRunner(t)

	// Act.
	output, code, err := r.Run(context.Background(), dir, []string{script})

	// Assert.
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if !strings.Contains(output, "hello") {
		t.Fatalf("output = %q, want it to contain %q", output, "hello")
	}
}

func TestRunNonZeroExitIsNotAnError(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "fail.sh", "exit 7\n")
	r := newRunner(t)

	// Act.
	_, code, err := r.Run(context.Background(), dir, []string{script})

	// Assert: a script that ran and failed is a non-zero code and a nil
	// error, never an error.
	if err != nil {
		t.Fatalf("Run: %v, want nil error for a script that ran and failed", err)
	}
	if code != 7 {
		t.Fatalf("code = %d, want 7", code)
	}
}

// TestRunNonZeroExitLeavesTheLevelToItsCaller: the runner cannot know whether
// an exit was expected (`launchctl print` of a stopped service exits 113), so a
// non-zero exit is recorded at DEBUG and never at WARN or ERROR; the caller
// that asked logs its own judgement of the code.
func TestRunNonZeroExitLeavesTheLevelToItsCaller(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "fail.sh", "exit 113\n")
	log := dlog.NewTestLogger()
	r, err := New(log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Act.
	_, code, err := r.Run(context.Background(), dir, []string{script})

	// Assert.
	if err != nil || code != 113 {
		t.Fatalf("Run = %d, %v; want 113 and nil", code, err)
	}
	var levels []string
	for _, rec := range log.Records() {
		levels = append(levels, rec.Level)
	}
	if strings.Join(levels, ",") != "debug" {
		t.Fatalf("record levels = %v, want exactly one debug record", levels)
	}
}

func TestRunCombinesStderrIntoOutput(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "both.sh", "echo out-line\necho err-line 1>&2\n")
	r := newRunner(t)

	// Act.
	output, _, err := r.Run(context.Background(), dir, []string{script})

	// Assert.
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(output, "out-line") || !strings.Contains(output, "err-line") {
		t.Fatalf("output = %q, want both stdout and stderr lines", output)
	}
}

func TestRunRefusesEmptyArgv(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	r := newRunner(t)

	// Act.
	_, _, err := r.Run(context.Background(), dir, nil)

	// Assert.
	if err == nil {
		t.Fatalf("Run: nil error, want a refusal for an empty argv")
	}
}

func TestRunRefusesEmptyDir(t *testing.T) {
	// Arrange.
	r := newRunner(t)

	// Act.
	_, _, err := r.Run(context.Background(), "", []string{"/bin/echo", "hi"})

	// Assert.
	if err == nil {
		t.Fatalf("Run: nil error, want a refusal for an empty dir")
	}
}

func TestRunMissingScriptIsAnErrorNotAnExitCode(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist.sh")
	r := newRunner(t)

	// Act.
	_, code, err := r.Run(context.Background(), dir, []string{missing})

	// Assert: a script that could not be spawned could not be classified, so
	// it must surface as an error rather than a fabricated exit code.
	if err == nil {
		t.Fatalf("Run: nil error, want an error for a script that cannot be spawned")
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0 alongside the error", code)
	}
}

func TestRunScrubsGitEnvironmentVariables(t *testing.T) {
	// Arrange.
	t.Setenv("GIT_DIR", "/leaked/git/dir")
	dir := t.TempDir()
	script := writeScript(t, dir, "echo-git-dir.sh", "echo \"${GIT_DIR:-unset}\"\n")
	r := newRunner(t)

	// Act.
	output, _, err := r.Run(context.Background(), dir, []string{script})

	// Assert.
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.TrimSpace(output) != "unset" {
		t.Fatalf("output = %q, want GIT_DIR scrubbed to unset", output)
	}
}

func TestNewRequiresALogger(t *testing.T) {
	// Arrange, Act.
	r, err := New(nil)

	// Assert.
	if err == nil {
		t.Fatalf("New: nil error, want a refusal for a nil logger")
	}
	if r != nil {
		t.Fatalf("New: %+v, want nil runner alongside the error", r)
	}
}

func TestRunLinesHandsOverEveryLineInOrder(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "lines.sh", "echo one\necho two >&2\necho three\n")
	r := newRunner(t)
	var got []string

	// Act.
	_, _, err := r.RunLines(context.Background(), dir, []string{script}, func(line string) { got = append(got, line) })

	// Assert.
	if err != nil {
		t.Fatalf("RunLines: %v", err)
	}
	if want := []string{"one", "two", "three"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestRunLinesHandsOverALastLineWithNoNewline(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "tail.sh", "printf 'first\\nlast'\n")
	r := newRunner(t)
	var got []string

	// Act.
	_, _, err := r.RunLines(context.Background(), dir, []string{script}, func(line string) { got = append(got, line) })

	// Assert.
	if err != nil {
		t.Fatalf("RunLines: %v", err)
	}
	if want := []string{"first", "last"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestRunLinesStillAnswersTheWholeOutput(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "whole.sh", "echo one\necho two\n")
	r := newRunner(t)

	// Act.
	output, _, err := r.RunLines(context.Background(), dir, []string{script}, func(string) {})

	// Assert.
	if err != nil {
		t.Fatalf("RunLines: %v", err)
	}
	if output != "one\ntwo\n" {
		t.Fatalf("output = %q, want the whole run", output)
	}
}

func TestLineWriterHandsOverALineSplitAcrossWrites(t *testing.T) {
	// Arrange.
	var got []string
	w := &lineWriter{onLine: func(line string) { got = append(got, line) }}

	// Act.
	w.Write([]byte("hal"))
	w.Write([]byte("f\nwhole\n"))

	// Assert.
	if want := []string{"half", "whole"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestRunCancelledByItsCallerIsAnError(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "ok.sh", "exit 0\n")
	r := newRunner(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	_, _, err := r.Run(ctx, dir, []string{script})

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want one wrapping context.Canceled", err)
	}
}

func TestRunCancelledByItsCallerIsRecordedAtInfo(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "ok.sh", "exit 0\n")
	log := dlog.NewTestLogger()
	r, err := New(log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	_, _, _ = r.Run(ctx, dir, []string{script})

	// Assert.
	var levels []string
	for _, rec := range log.Records() {
		levels = append(levels, rec.Level)
	}
	if strings.Join(levels, ",") != "info" {
		t.Fatalf("record levels = %v, want exactly one info record", levels)
	}
}

func TestRunPastItsDeadlineIsRecordedAtError(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "ok.sh", "exit 0\n")
	log := dlog.NewTestLogger()
	r, err := New(log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	// Act.
	_, _, _ = r.Run(ctx, dir, []string{script})

	// Assert.
	var levels []string
	for _, rec := range log.Records() {
		levels = append(levels, rec.Level)
	}
	if strings.Join(levels, ",") != "error" {
		t.Fatalf("record levels = %v, want exactly one error record", levels)
	}
}

// runCancelledMidway runs body, cancels the run once the script prints
// "started", and answers what Run answered.
func runCancelledMidway(t *testing.T, r *Runner, body string) (int, error) {
	t.Helper()
	dir := t.TempDir()
	script := writeScript(t, dir, "blocks.sh", body)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, code, err := r.RunLines(ctx, dir, []string{script}, func(line string) {
		if line == "started" {
			cancel()
		}
	})
	return code, err
}

func TestRunKilledByItsCancelledContextIsACancellationNotAnExitCode(t *testing.T) {
	// Arrange: a script that blocks until it is killed.
	r := newRunner(t)

	// Act.
	_, err := runCancelledMidway(t, r, "echo started\nexec sleep 600\n")

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want one wrapping context.Canceled", err)
	}
}

func TestRunKilledByItsCancelledContextIsRecordedAtInfo(t *testing.T) {
	// Arrange.
	log := dlog.NewTestLogger()
	r, err := New(log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Act.
	_, _ = runCancelledMidway(t, r, "echo started\nexec sleep 600\n")

	// Assert.
	var levels []string
	for _, rec := range log.Records() {
		levels = append(levels, rec.Level)
	}
	if strings.Join(levels, ",") != "info" {
		t.Fatalf("record levels = %v, want exactly one info record", levels)
	}
	if _, ok := log.Records()[0].Context["stop_ms"]; !ok {
		t.Fatalf("record context = %v, want it to say how long ending the script took (stop_ms)", log.Records()[0].Context)
	}
}

func TestRunCancelledTakesTheChildHoldingItsOutputWithIt(t *testing.T) {
	// Arrange: the script starts a child that inherits its output and blocks
	// reading a fifo; the fifo is written at cleanup so the child then exits.
	dir := t.TempDir()
	fifo := filepath.Join(dir, "hold")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	t.Cleanup(func() {
		// A child still reading is released; one the cancellation killed
		// leaves no reader, which a non-blocking open answers with ENXIO.
		f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if errors.Is(err, syscall.ENXIO) {
			return
		}
		if err != nil {
			t.Errorf("release the child: %v", err)
			return
		}
		_ = f.Close()
	})
	r := newRunner(t)

	// Act: Run returning at all is the assertion's subject.
	_, err := runCancelledMidway(t, r, "cat '"+fifo+"' &\necho started\nwait\n")

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want one wrapping context.Canceled", err)
	}
}

func TestRunWaitsForTheWholeOutputOfAScriptWhoseChildOutlivesIt(t *testing.T) {
	// Arrange: the script exits at once; a child it started writes after it.
	dir := t.TempDir()
	script := writeScript(t, dir, "late.sh", "(read _ < /dev/null; echo late) &\nexit 0\n")
	r := newRunner(t)

	// Act.
	out, code, err := r.Run(context.Background(), dir, []string{script})

	// Assert: an ordinary exit is never cut short of its output.
	if err != nil || code != 0 || strings.TrimSpace(out) != "late" {
		t.Fatalf("Run = (%q, %d, %v), want the child's late line, 0, nil", out, code, err)
	}
}

func TestRunLinesMeasuredCountsTheProcessorTimeOfTheScriptsChildren(t *testing.T) {
	// Arrange: the script itself only waits; its child does the work.
	dir := t.TempDir()
	script := writeScript(t, dir, "child.sh", "sh -c 'i=0; while [ $i -lt 100000 ]; do i=$((i+1)); done'\n")
	r := newRunner(t)

	// Act.
	run, err := r.RunLinesMeasured(context.Background(), dir, []string{script}, nil)

	// Assert.
	if err != nil {
		t.Fatalf("RunLinesMeasured: %v", err)
	}
	if run.CPU <= 0 || run.Wall <= 0 {
		t.Fatalf("measured cpu %v over wall %v, want both counted, the child's work included", run.CPU, run.Wall)
	}
}

func TestRunLinesMeasuredAnswersTheExitCodeAndOutput(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "fail.sh", "echo said\nexit 3\n")
	r := newRunner(t)

	// Act.
	run, err := r.RunLinesMeasured(context.Background(), dir, []string{script}, nil)

	// Assert.
	if err != nil || run.ExitCode != 3 || !strings.Contains(run.Output, "said") {
		t.Fatalf("run = %+v, %v; want exit 3 with its output", run, err)
	}
}

func TestRunCores(t *testing.T) {
	tests := []struct {
		name string
		run  Run
		want float64
	}{
		{name: "two cores", run: Run{CPU: 4 * time.Second, Wall: 2 * time.Second}, want: 2},
		{name: "a fraction of one", run: Run{CPU: time.Second, Wall: 4 * time.Second}, want: 0.25},
		{name: "no time taken", run: Run{CPU: time.Second}, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := tt.run.Cores()

			// Assert.
			if got != tt.want {
				t.Fatalf("Cores = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRunLinesWithAddsItsEnvironment(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "env.sh", "echo \"$ZETTEL_HOOK_PROBE\"\n")
	r := newRunner(t)

	// Act.
	run, err := r.RunLinesWith(context.Background(), dir, []string{script}, Options{Env: []string{"ZETTEL_HOOK_PROBE=set-by-caller"}}, nil)

	// Assert.
	if err != nil || run.ExitCode != 0 {
		t.Fatalf("RunLinesWith = %+v, %v", run, err)
	}
	if !strings.Contains(run.Output, "set-by-caller") {
		t.Fatalf("output = %q, want the added variable", run.Output)
	}
}

func TestRunLinesWithStillScrubsGitVariablesBesideItsOwn(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	t.Setenv("GIT_DIR", "/leaked")
	script := writeScript(t, dir, "env.sh", "echo \"git=${GIT_DIR:-unset}\"\n")
	r := newRunner(t)

	// Act.
	run, err := r.RunLinesWith(context.Background(), dir, []string{script}, Options{Env: []string{"X=1"}}, nil)

	// Assert.
	if err != nil {
		t.Fatalf("RunLinesWith: %v", err)
	}
	if !strings.Contains(run.Output, "git=unset") {
		t.Fatalf("output = %q, want GIT_DIR scrubbed", run.Output)
	}
}

func TestRunLinesWithPastItsTimeoutIsATimedOutAnswer(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "slow.sh", "echo started\nexec sleep 30\n")
	logger := dlog.NewTestLogger()
	r, err := New(logger)
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.NewFake(t, time.Unix(0, 0))
	r.clock = fake

	// Act: the timeout passes once the script runs, so a live process is killed.
	run, err := r.RunLinesWith(context.Background(), dir, []string{script}, Options{Timeout: time.Hour}, func(line string) {
		if line == "started" {
			fake.Advance(time.Hour)
		}
	})

	// Assert.
	if err != nil {
		t.Fatalf("RunLinesWith = %v, want the timeout answered, not an error", err)
	}
	if !run.TimedOut || run.ExitCode != -1 {
		t.Fatalf("run = %+v, want TimedOut with exit -1", run)
	}
	if !strings.Contains(run.Output, "started") {
		t.Fatalf("output = %q, want what the script wrote before it was killed", run.Output)
	}
	for _, rec := range logger.Records() {
		if rec.Level == dlog.LevelError || rec.Level == dlog.LevelWarn {
			t.Fatalf("record %+v: a timeout the caller set is its to judge, never the runner's WARN or ERROR", rec)
		}
	}
}

func TestRunLinesWithCancelledByItsCallerIsStillAnError(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	script := writeScript(t, dir, "slow.sh", "exec sleep 30\n")
	r := newRunner(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	run, err := r.RunLinesWith(ctx, dir, []string{script}, Options{Timeout: time.Minute}, nil)

	// Assert.
	if !errors.Is(err, context.Canceled) || run.TimedOut {
		t.Fatalf("RunLinesWith = %+v, %v; want the caller's cancellation, not a timeout", run, err)
	}
}

// runCutMidway runs a script of BODY with GRACE and cancels it once it prints
// "started". The script's $1 is the marker path answered.
func runCutMidway(t *testing.T, log dlog.Logger, body string, grace time.Duration) (marker string, err error) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(dir, "cleaned")
	script := writeScript(t, dir, "cut.sh", body)
	r, err := New(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = r.RunLinesWith(ctx, dir, []string{script, marker}, Options{Grace: grace}, func(line string) {
		if line == "started" {
			cancel()
		}
	})
	return marker, err
}

func TestACutScriptCleansUpOnlyWithinAGrace(t *testing.T) {
	const cleansUp = "trap 'echo x > \"$1\"; exit 3' TERM\nsleep 600 &\necho started\nwait\n"
	tests := []struct {
		name    string
		body    string
		grace   time.Duration
		cleaned bool
		levels  string
	}{
		// The grace is only what a hung test waits: a script that ends on
		// SIGTERM ends the wait itself.
		{name: "a script given a grace cleans up", body: cleansUp, grace: 10 * time.Second, cleaned: true, levels: "info"},
		{name: "a script given none is killed at once", body: cleansUp, grace: 0, cleaned: false, levels: "info"},
		{name: "a script that ignores SIGTERM is killed past its grace, recorded at WARN",
			body: "trap '' TERM\necho started\nexec sleep 600\n", grace: time.Millisecond, cleaned: false, levels: "warn,info"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()

			// Act.
			marker, err := runCutMidway(t, log, tt.body, tt.grace)

			// Assert.
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RunLinesWith error = %v, want the caller's cancellation", err)
			}
			if _, statErr := os.Stat(marker); (statErr == nil) != tt.cleaned {
				t.Fatalf("marker stat = %v, want cleaned up %v", statErr, tt.cleaned)
			}
			var levels []string
			for _, rec := range log.Records() {
				levels = append(levels, rec.Level)
			}
			if got := strings.Join(levels, ","); got != tt.levels {
				t.Fatalf("record levels = %q, want %q: %+v", got, tt.levels, log.Records())
			}
		})
	}
}

// startUnattended starts a script of BODY unattended and answers its end and
// what it wrote.
func startUnattended(t *testing.T, body string, opts Unattended) (Exit, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	opts.Output = out
	ended, err := newRunner(t).StartUnattended(dir, []string{writeScript(t, dir, "s.sh", body)}, opts)
	// THE CALLER'S OWN COPIES CLOSE as soon as the script has started.
	for _, f := range append([]*os.File{out}, opts.ExtraFiles...) {
		if closeErr := f.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	if err != nil {
		t.Fatalf("StartUnattended: %v", err)
	}
	exit := <-ended
	written, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return exit, string(written)
}

func TestStartUnattended(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		env      []string
		setenv   [2]string
		wantCode int
		wantOut  string
	}{
		{name: "both of its streams go to the file", body: "echo out\necho err >&2\n", wantOut: "out\nerr\n"},
		{name: "its exit code is answered", body: "exit 5\n", wantCode: 5},
		{name: "a signal of its own answers -1", body: "kill -KILL $$\n", wantCode: -1},
		{name: "it has the environment added", body: "echo $ADDED\n", env: []string{"ADDED=yes"}, wantOut: "yes\n"},
		{name: "it is not aimed at another repository", body: "echo git=${GIT_DIR:-unset}\n", setenv: [2]string{"GIT_DIR", "/elsewhere/.git"}, wantOut: "git=unset\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			if tt.setenv[0] != "" {
				t.Setenv(tt.setenv[0], tt.setenv[1])
			}

			// Act.
			exit, out := startUnattended(t, tt.body, Unattended{Env: tt.env})

			// Assert.
			if exit.Err != nil || exit.Code != tt.wantCode || out != tt.wantOut {
				t.Fatalf("exit %+v having written %q, want code %d and %q", exit, out, tt.wantCode, tt.wantOut)
			}
		})
	}
}

func TestStartUnattendedHandsTheScriptItsOpenFiles(t *testing.T) {
	// Arrange.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Act: the script writes to the first file it was handed.
	exit, _ := startUnattended(t, "echo held >&3\n", Unattended{ExtraFiles: []*os.File{w}})

	// Assert.
	got, err := io.ReadAll(r)
	if exit.Code != 0 || err != nil || string(got) != "held\n" {
		t.Fatalf("exit %+v, read %q (%v); want the script to hold the file", exit, got, err)
	}
}

func TestStartUnattendedRefusesWhatItCannotStart(t *testing.T) {
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	tests := []struct {
		name    string
		dir     string
		argv    []string
		output  *os.File
		message string
	}{
		{name: "no script", dir: dir, output: out},
		{name: "no directory", argv: []string{"s.sh"}, output: out},
		{name: "nowhere to write", dir: dir, argv: []string{"s.sh"}, message: "refused an unattended script with no output file"},
		{name: "a script that is absent", dir: dir, argv: []string{filepath.Join(dir, "absent.sh")}, output: out, message: "unattended script could not be started"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()
			r, err := New(log)
			if err != nil {
				t.Fatal(err)
			}

			// Act.
			ended, err := r.StartUnattended(tt.dir, tt.argv, Unattended{Output: tt.output})

			// Assert.
			if err == nil || ended != nil {
				t.Fatalf("StartUnattended = (%v, %v), want it refused", ended, err)
			}
			record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.scriptrunner.run"})
			if !ok || (tt.message != "" && record.Message != tt.message) {
				t.Fatalf("record %+v (found %v), want the refusal %q at ERROR", record, ok, tt.message)
			}
		})
	}
}

func TestAnUnattendedScriptWhoseEndCannotBeReadIsAnError(t *testing.T) {
	// Arrange.
	log := dlog.NewTestLogger()
	r, err := New(log)
	if err != nil {
		t.Fatal(err)
	}
	unread := errors.New("wait: no child processes")

	// Act.
	exit := r.unattendedExit("s.sh", nil, unread, time.Second, dlog.Context{"script": "s.sh"})

	// Assert.
	if !errors.Is(exit.Err, unread) || exit.Code != -1 || exit.Wall != time.Second {
		t.Fatalf("exit = %+v, want the failed wait and no exit code", exit)
	}
	record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.scriptrunner.run", Message: "an unattended script's end could not be read"})
	if !ok || record.Context["script"] != "s.sh" {
		t.Fatalf("record %+v (found %v), want the script named at ERROR", record, ok)
	}
}
