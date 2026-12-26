package harness

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"zettel/logging/profiling"
)

func TestRecordProfiledWorkspaceAppendsOneLinePerWorkspace(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	errA := recordProfiledWorkspace(dir, "ws-a", "TestA")
	errB := recordProfiledWorkspace(dir, "ws-b", "TestB/case")

	// Assert
	if errA != nil || errB != nil {
		t.Fatalf("errors = %v, %v", errA, errB)
	}
	got, err := os.ReadFile(filepath.Join(dir, ProfiledWorkspacesFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "ws-a\tTestA\nws-b\tTestB/case\n"; string(got) != want {
		t.Fatalf("%s = %q, want %q", ProfiledWorkspacesFile, got, want)
	}
}

func TestRecordProfiledWorkspaceFailsWhereItCannotWrite(t *testing.T) {
	// Arrange
	missing := filepath.Join(t.TempDir(), "gone")

	// Act
	err := recordProfiledWorkspace(missing, "ws-a", "TestA")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "open the profiled workspaces of "+missing) {
		t.Fatalf("err = %v, want the directory named", err)
	}
}

// startProfiled starts a shell standing for a process taking its whole-life
// profile into DIR, which runs ONSIGNAL ($1 its finished profile's path) at
// profiling.Signal, and returns once its trap is set and its unfinished profile
// stands.
func startProfiled(t *testing.T, dir, onSignal string) *exec.Cmd {
	t.Helper()
	script := fmt.Sprintf(`p="$1/daemon-$$.cpu.pprof"; trap '%s' WINCH; : > "$p.unfinished"; echo ready; while read x; do :; done`, onSignal)
	cmd := exec.Command("/bin/bash", "-c", script, "bash", dir)
	// It leads a process group, as the daemon does, which is what Kill kills.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("the stand-in said %q, %v, want it ready", line, err)
	}
	return cmd
}

func TestFinishExitProfilesHasEachProcessWriteItsOwn(t *testing.T) {
	const writes = `mv "$p.unfinished" "$p"`
	cases := []struct {
		name     string
		onSignal string
		// before runs once the process is taking its profile.
		before func(t *testing.T, cmd *exec.Cmd)
		signal func(dir string, pid int) error
		others bool
		// wantSignalled is whether the process is asked for its profile,
		// wantFinished whether the profile then stands, and wantFailure what
		// the test is failed with.
		wantSignalled bool
		wantFinished  bool
		wantFailure   string
	}{
		{name: "a process that writes it", onSignal: writes, wantSignalled: true, wantFinished: true},
		{name: "a process not about to be killed", onSignal: writes, others: true},
		{name: "a stopped process, whose profile is lost", onSignal: writes, before: func(t *testing.T, cmd *exec.Cmd) {
			if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			var status syscall.WaitStatus
			if _, err := syscall.Wait4(cmd.Process.Pid, &status, syscall.WUNTRACED, nil); err != nil || status.Exited() || status.Signaled() {
				t.Fatalf("wait for the stop = %v, %v", status, err)
			}
		}},
		{name: "a process that exits without writing it", onSignal: "exit 1", wantSignalled: true, wantFailure: "the process awaited has exited"},
		{name: "a process that cannot be signalled", onSignal: writes, signal: func(string, int) error { return errors.New("EPERM") }, wantFailure: "whole-life profile: EPERM"},
		{name: "a process that wrote it and ended first", onSignal: writes, signal: func(dir string, pid int) error {
			profile := filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", pid))
			return errors.Join(os.Rename(profile+".unfinished", profile), syscall.ESRCH)
		}, wantFinished: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			cmd := startProfiled(t, dir, tc.onSignal)
			if tc.before != nil {
				tc.before(t, cmd)
			}
			pids := []int{cmd.Process.Pid}
			if tc.others {
				pids = nil
			}
			signalled := false
			signal := func(pid int) error {
				signalled = true
				return syscall.Kill(pid, profiling.Signal.(syscall.Signal))
			}
			if tc.signal != nil {
				signal = func(pid int) error { return tc.signal(dir, pid) }
			}
			tb := NewRecordingTB(t, "TestKills")

			// Act
			finishExitProfiles(tb, dir, pids, signal)

			// Assert
			if signalled != tc.wantSignalled {
				t.Fatalf("the process was asked for its profile: %v, want %v", signalled, tc.wantSignalled)
			}
			if got := tb.Failures(); tc.wantFailure == "" && got != "" || !strings.Contains(got, tc.wantFailure) {
				t.Fatalf("failures = %q, want %q", got, tc.wantFailure)
			}
			finished := filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", cmd.Process.Pid))
			if _, err := os.Stat(finished); (err == nil) != tc.wantFinished {
				t.Fatalf("the finished profile stands: %v", err == nil)
			}
		})
	}
}

// A KILLED DAEMON KEEPS ITS PROFILE: Go writes nothing of a CPU profile before
// its stop, so a kill used to leave an empty file.
func TestKillKeepsTheProfileOfTheDaemonItKills(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	d := &Daemon{t: t, daemonProc: newDaemonProc(startProfiled(t, dir, `mv "$p.unfinished" "$p"`))}
	d.exitProfileDir = dir

	// Act
	d.Kill()

	// Assert
	if !d.reaped() {
		t.Fatal("the daemon still stands, want it killed")
	}
	if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", d.PID()))); err != nil {
		t.Fatalf("the killed daemon's finished profile: %v", err)
	}
}

func TestReapStraysKeepsTheProfileOfAStrayItKills(t *testing.T) {
	// Arrange: a stray, as a handover's successor is, naming the state root.
	stateDir := t.TempDir()
	stray := startProfiled(t, stateDir, `mv "$p.unfinished" "$p"`)
	d := &Daemon{t: t, StateDir: stateDir, daemonProc: newDaemonProc(nil)}
	d.exitProfileDir = stateDir

	// Act
	d.ReapStrays()

	// Assert
	if state, err := readProcessState(stray.Process.Pid); err != nil || !state.exited {
		t.Fatalf("the stray is %s, %v, want it killed", state.name, err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, fmt.Sprintf("daemon-%d.cpu.pprof", stray.Process.Pid))); err != nil {
		t.Fatalf("the stray's finished profile: %v", err)
	}
}

// A pid whose reap has begun may name another process, so it is never
// signalled, and a profile it left unfinished is reported.
func TestFinishOwnExitProfileNeverSignalsADaemonBeingReaped(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	tb := NewRecordingTB(t, "TestKills")
	d := &Daemon{t: tb, daemonProc: newDaemonProc(startProfiled(t, dir, `mv "$p.unfinished" "$p"`))}
	d.exitProfileDir = dir
	d.reapBegun = true

	// Act
	d.finishOwnExitProfile()

	// Assert
	if got := tb.Failures(); !strings.Contains(got, "it has exited and is being reaped") {
		t.Fatalf("failures = %q, want the unfinished profile reported", got)
	}
}

func TestFinishExitProfilesFailsOnAProfileNamingNoProcess(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "daemon.cpu.pprof.unfinished"), "")
	tb := NewRecordingTB(t, "TestKills")

	// Act
	finishExitProfiles(tb, dir, []int{1}, nil)

	// Assert
	if got := tb.Failures(); !strings.Contains(got, "names no process") {
		t.Fatalf("failures = %q, want the profile named", got)
	}
}
