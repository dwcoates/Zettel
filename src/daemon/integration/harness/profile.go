package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/integration/grantedclock"
	"zettel/logging/profiling"
)

// A PROFILING RUN (testrun.v1.TestRunRequest.profile) PROFILES EVERY DAEMON A
// TEST STARTS. StartDaemon tells the daemon to profile its whole life into the
// test's profiles directory (testenv.ExitProfileEnvFor), and every shim the
// daemon spawns inherits the binding (shimclient.spawnEnv copies the daemon's
// environment forward), so the test's directory holds daemon-<pid>.cpu.pprof
// and one shim-<pid>.cpuprofile per shim.
//
// A SHARED DAEMON SPLITS BY TEST. The daemon labels its per-workspace work
// with the workspace's id (src/daemon/AGENTS.md "Profiler labels"), and each test
// registers its own workspaces, so ProfiledWorkspacesFile maps each label to
// the test that owns it.

// A DAEMON THE HARNESS KILLS KEEPS ITS PROFILE. A kill leaves a process no
// moment to write one, so before Kill and ReapStrays signal anything they ask
// each process about to die for its profile and wait until it is written
// (finishExitProfiles). Only a profiling run does any of it.

// ProfiledWorkspacesFile, in a profiled daemon's profiles directory, holds one
// "<workspace id>\t<test>" line per workspace a test registered with it.
const ProfiledWorkspacesFile = "workspaces.tsv"

// recordProfiledWorkspace appends the line naming workspace ID as TEST's to
// DIR's ProfiledWorkspacesFile. Each line is one append-mode write, so the
// tests sharing a daemon never interleave theirs.
func recordProfiledWorkspace(dir, id, test string) error {
	f, err := os.OpenFile(filepath.Join(dir, ProfiledWorkspacesFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("harness: open the profiled workspaces of %s: %w", dir, err)
	}
	if _, err := fmt.Fprintf(f, "%s\t%s\n", id, test); err != nil {
		_ = f.Close()
		return fmt.Errorf("harness: record workspace %s as %s's: %w", id, test, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("harness: close the profiled workspaces of %s: %w", dir, err)
	}
	return nil
}

// exitProfileBound is how long a signalled process may take to write its
// whole-life profile. Go ends a CPU profile within the 100ms its writer sleeps
// between batches, twice at most, and names the file at once.
const exitProfileBound = 500 * time.Millisecond

// finishExitProfiles has each of PIDS that is taking a whole-life profile into
// DIR write it, and returns once every one stands, or its process has exited.
// SIGNAL sends one of them profiling.Signal. A stopped process answers no
// signal, so its profile is reported lost; one that should have answered and
// did not fails t. A process that ends on its own meanwhile writes its profile
// itself, so one that stands is never reported.
func finishExitProfiles(t testing.TB, dir string, pids []int, signal func(pid int) error) {
	t.Helper()
	standing, err := profiling.UnfinishedExitProfiles(dir)
	if err != nil {
		t.Errorf("harness: %v", err)
		return
	}
	for _, p := range standing {
		if !slices.Contains(pids, p.PID) {
			continue
		}
		err := finishExitProfile(p, signal)
		if err == nil {
			continue
		}
		if _, statErr := os.Stat(p.Path); statErr == nil {
			continue
		}
		if errors.Is(err, errCannotWrite) {
			t.Logf("harness: %v, so its whole-life profile %s is lost", err, p.Path)
			continue
		}
		t.Errorf("harness: %v", err)
	}
}

// errCannotWrite is finishExitProfile's error for a process stopped or ended,
// which can write nothing more.
var errCannotWrite = errors.New("can write nothing more")

// finishExitProfile has P's process write its profile, by SIGNAL, and returns
// once it stands.
func finishExitProfile(p profiling.ExitProfile, signal func(pid int) error) error {
	state, err := readProcessState(p.PID)
	if err != nil {
		return fmt.Errorf("read the state of process %d before taking its profile: %w", p.PID, err)
	}
	if state.frozen {
		return fmt.Errorf("process %d (%s) %w", p.PID, state.name, errCannotWrite)
	}
	if err := signal(p.PID); err != nil {
		return fmt.Errorf("ask process %d for its whole-life profile: %w", p.PID, err)
	}
	return awaitExitProfile(p)
}

// awaitExitProfile waits for P to stand under its own name.
func awaitExitProfile(p profiling.ExitProfile) error {
	wait, cancel := grantedclock.WithBound(context.Background(), exitProfileBound)
	defer cancel()
	alive, release := untilExit(wait, p.PID)
	defer release()
	written := func() bool {
		_, err := os.Stat(p.Path)
		return err == nil
	}
	stands, err := awaitFollowedChange(alive, written, followFiles(p.Path))
	switch {
	case err != nil:
		return fmt.Errorf("await process %d's whole-life profile %s: %w", p.PID, p.Path, err)
	case !stands:
		return fmt.Errorf("process %d did not write its whole-life profile %s: %w", p.PID, p.Path, explainUntilExit(wait, alive))
	}
	return nil
}

// finishOwnExitProfile is finishExitProfiles for the daemon itself, signalled
// as killGroup signals it: never once its reap has begun.
func (d *Daemon) finishOwnExitProfile() {
	d.t.Helper()
	if d.exitProfileDir == "" || d.reaped() {
		return
	}
	finishExitProfiles(d.t, d.exitProfileDir, []int{d.cmd.Process.Pid}, func(int) error {
		d.sigMu.Lock()
		defer d.sigMu.Unlock()
		if d.reapBegun {
			return errors.New("it has exited and is being reaped")
		}
		return d.cmd.Process.Signal(profiling.Signal)
	})
}

// finishStrayExitProfiles is finishExitProfiles for the strays ReapStrays is
// about to kill, such as a successor a handover started.
func (d *Daemon) finishStrayExitProfiles() {
	d.t.Helper()
	if d.exitProfileDir == "" {
		return
	}
	strays, err := d.listStrays()
	if err != nil {
		d.t.Errorf("harness: list the strays whose profiles are still to be written: %v", err)
		return
	}
	pids := make([]int, len(strays))
	for i, s := range strays {
		pids[i] = s.pid
	}
	finishExitProfiles(d.t, d.exitProfileDir, pids, func(pid int) error {
		return syscall.Kill(pid, profiling.Signal.(syscall.Signal))
	})
}
