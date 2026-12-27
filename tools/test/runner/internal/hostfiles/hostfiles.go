// Package hostfiles watches the host's file table while a test run runs. A
// full table fails whatever any process opens next, so units fail for no
// reason of the tree's: the run that saw it says so and exits as a host
// fault, never as failed tests (2026-12-23 21:35: a throwaway test outside
// the run filled the table for 32s, 34 of a merge gate's suites failed, and
// the queue spent a fixing attempt on a branch that had changed none of it).
package hostfiles

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"zettel/testrun/internal/proctable"
)

// ExitHostFault is the exit status of a run the host failed: tools/test/test-all.sh
// RUNNER_UNAVAILABLE, which the merge gate reads as a fault of the host
// (src/daemon/internal/merge/gate.go gateRunnerUnavailable).
const ExitHostFault = 75

// Every is how often the table is probed: one open and close of the null
// device, against a shortage that lasted 32s.
const Every = 100 * time.Millisecond

// namedHolders is how many of the processes holding the most files a shortage
// names.
const namedHolders = 3

// Logger is where a shortage is said.
type Logger interface {
	Errorf(format string, args ...any)
}

// Watch probes the file table and remembers whether it was ever full.
type Watch struct {
	// Open opens and closes one file, answering the kernel's refusal.
	Open func() error
	// Holders answers the processes holding files open, most first.
	Holders func() ([]proctable.Holder, error)
	Now     func() time.Time
	Log     Logger

	mu     sync.Mutex
	cause  string
	broken bool
}

// New is the host's own watch.
func New(log Logger) *Watch {
	return &Watch{Open: openNull, Holders: proctable.OpenFiles, Now: time.Now, Log: log}
}

func openNull() error {
	f, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	return f.Close()
}

// Start probes at every tick until the returned stop, which waits for the
// probing to end.
func (w *Watch) Start(ticks <-chan time.Time) (stop func()) {
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-ticks:
				w.Probe()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-ended }
}

// Probe opens one file. The first time the whole table refuses it, the
// shortage is said at once, with the processes holding the most.
func (w *Watch) Probe() {
	err := w.Open()
	if err == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !errors.Is(err, syscall.ENFILE) {
		// Not a shortage of the host's: said once, and no verdict rests on it.
		if !w.broken {
			w.broken = true
			w.Log.Errorf("the host's file table cannot be probed, so a shortage would read as failed tests: %v", err)
		}
		return
	}
	if w.cause != "" {
		return
	}
	w.cause = fmt.Sprintf("HOST FAULT: the host's file table was full at %s (too many open files in system), so this run's failures are the host's, not the tree's; %s",
		w.Now().Format(time.TimeOnly), w.mostHeld())
	w.Log.Errorf("%s", w.cause)
}

// mostHeld names the processes holding the most files, or why it cannot.
func (w *Watch) mostHeld() string {
	holders, err := w.Holders()
	if err != nil {
		return fmt.Sprintf("the processes holding it could not be read: %v", err)
	}
	var named []string
	for _, h := range holders[:min(len(holders), namedHolders)] {
		named = append(named, fmt.Sprintf("%s (pid %d) %d", h.Comm, h.Pid, h.Files))
	}
	return "most files open: " + strings.Join(named, ", ")
}

// Fault answers the shortage the run saw, if it saw one.
func (w *Watch) Fault() (cause string, ok bool) {
	w.Probe()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cause, w.cause != ""
}

// Verdict is the exit status of a run that would exit code: a failed run that
// saw the table full is the host's fault. A run that passed stands.
func (w *Watch) Verdict(code int) int {
	cause, ok := w.Fault()
	if code == 0 || !ok {
		return code
	}
	// Said again last, where the merge queue reads a faulted run's cause.
	w.Log.Errorf("%s", cause)
	return ExitHostFault
}
