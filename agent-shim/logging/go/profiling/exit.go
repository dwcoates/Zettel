package profiling

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// ExitProfileEnvironment names a directory a runtime profiles its CPU into
// for its WHOLE LIFE: set at its start, it starts a CPU profile at once and
// writes it as <runtime>-<pid>.cpu.pprof when the runtime stops, or at Signal
// (Arm, WholeLife). A profiling test run (testrun.v1.TestRunRequest.profile)
// sets it on every production process its harnesses start, so a test's profile
// includes the daemon, store, sidecar, services and shims it ran. Unset,
// nothing happens.
//
// A runtime profiling for its whole life is not armed for a session: Go
// holds one CPU profile per process, and the whole-life one already covers
// any window a session would.
const ExitProfileEnvironment = "ZETTEL_EXIT_PROFILE_DIR"

// unfinishedSuffix ends the name of a whole-life profile still being taken.
// The file under the profile's own name is always a whole one: it is renamed
// there once it is written.
const unfinishedSuffix = ".unfinished"

// exitProfileSuffix ends the name of every whole-life profile.
const exitProfileSuffix = ".cpu.pprof"

// WholeLife profiles RUNTIME's whole life when GETENV names a directory for it
// (ExitProfileEnvironment), and does nothing otherwise. It is for a process that
// answers no profiling session, as an auxiliary service does not; one that does
// takes Arm. CPU nil is the runtime's own profile. The returned stop writes the
// profile, and a profile that cannot start is recorded and answered as an error.
func WholeLife(runtime string, cpu CPUProfile, events func(Event), getenv func(string) string) (func(), error) {
	dir := getenv(ExitProfileEnvironment)
	if dir == "" {
		return func() {}, nil
	}
	if cpu == nil {
		cpu = runtimeCPU{}
	}
	stop, err := startExitProfile(runtime, dir, cpu, events)
	if err != nil {
		return nil, fmt.Errorf("start the whole-life profile: %w", err)
	}
	return stop, nil
}

// startExitProfile starts RUNTIME's whole-life CPU profile, CPU, into DIR, which it
// creates, recording ExitStarted through EVENTS. The returned stop ends the
// profile and writes it, recording ExitStopped, or Failed when the file could
// not be finished; it is idempotent. A profile that cannot start is recorded
// as Failed and answered as an error.
//
// SIGNAL ENDS IT EARLY, recording ExitTaken, for a process about to be killed:
// a kill leaves it no moment to stop in, and Go writes nothing of a CPU profile
// before its stop, so its file would be empty. The signal is subscribed before
// the unfinished file exists, so whoever finds that file (UnfinishedExitProfiles)
// may signal its process and wait for the finished one.
func startExitProfile(runtime, dir string, cpu CPUProfile, events func(Event)) (func(), error) {
	path := filepath.Join(dir, fmt.Sprintf("%s-%d%s", runtime, os.Getpid(), exitProfileSuffix))
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, Signal)
	f, err := createExitProfile(dir, path+unfinishedSuffix)
	if err == nil {
		if startErr := cpu.Start(f); startErr != nil {
			err = errors.Join(fmt.Errorf("profiling: start the whole-life cpu profile: %w", startErr), f.Close(), os.Remove(f.Name()))
		}
	}
	if err != nil {
		signal.Stop(asked)
		events(Event{Kind: Failed, Reason: "exit_profile", Files: []string{path}, Err: err})
		return nil, err
	}
	events(Event{Kind: ExitStarted, Files: []string{path}})
	exiting, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		defer signal.Stop(asked)
		ended := Event{Kind: ExitStopped, Reason: "exit", Files: []string{path}}
		select {
		case <-asked:
			ended.Kind, ended.Reason = ExitTaken, "signal"
		case <-exiting:
		}
		if err := finishExitProfile(cpu, f, path); err != nil {
			ended = Event{Kind: Failed, Reason: "exit_profile", Files: []string{path}, Err: err}
		}
		events(ended)
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(exiting) })
		<-finished
	}, nil
}

// createExitProfile makes DIR and opens PATH in it.
func createExitProfile(dir, path string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("profiling: create the whole-life profile's directory: %w", err)
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("profiling: create the whole-life cpu profile: %w", err)
	}
	return f, nil
}

// finishExitProfile stops the profile being written to F and gives it its own
// name, PATH.
func finishExitProfile(cpu CPUProfile, f *os.File, path string) error {
	cpu.Stop()
	if err := f.Close(); err != nil {
		return fmt.Errorf("profiling: close the whole-life cpu profile: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("profiling: name the whole-life cpu profile: %w", err)
	}
	return nil
}

// ExitProfile is one process's whole-life profile.
type ExitProfile struct {
	PID int
	// Path is where the finished profile stands, and Unfinished where it is
	// until then.
	Path, Unfinished string
}

// UnfinishedExitProfiles answers the whole-life profiles still being taken into
// DIR, none when DIR does not exist. Sending one's process Signal finishes it.
func UnfinishedExitProfiles(dir string) ([]ExitProfile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("profiling: list the whole-life profiles: %w", err)
	}
	var out []ExitProfile
	for _, e := range entries {
		name, unfinished := strings.CutSuffix(e.Name(), unfinishedSuffix)
		if !unfinished {
			continue
		}
		process := strings.TrimSuffix(name, exitProfileSuffix)
		pid, err := strconv.Atoi(process[strings.LastIndex(process, "-")+1:])
		if err != nil {
			return nil, fmt.Errorf("profiling: the unfinished profile %s names no process: %w", filepath.Join(dir, e.Name()), err)
		}
		out = append(out, ExitProfile{PID: pid, Path: filepath.Join(dir, name), Unfinished: filepath.Join(dir, e.Name())})
	}
	return out, nil
}
