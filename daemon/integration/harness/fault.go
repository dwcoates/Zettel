package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// A WAIT LEARNS OF ITS DAEMON'S FAILURE THE MOMENT IT HAPPENS, NOT WHEN ITS
// BOUND RUNS OUT (the zettel-tests skill, "Synchronization: events, never
// time"). Every wait this harness makes is a child of the daemon's run budget
// (Daemon.ctx), and the run budget is a child of two FAULT LATCHES:
//
//   - the PROCESS latch (processFault), shared by the owner and every view,
//     closes when the daemon exits without the harness asking it to and not
//     cleanly (a crash, a panic, a refused boot): no wait on that process can
//     be satisfied any more;
//   - each sweeper's RECORD latch (watchRecords, recordlatch.go) closes when
//     the daemon, or the Watcher a test started beside it, writes a WARN or
//     ERROR record that sweeper answers for and its test did not declare
//     (ExpectWarnings): the test would fail at its cleanup sweep anyway, and
//     the record is the failure's cause.
//
// A closed latch cancels the context with its cause, so every wait ends at
// once and grantedclock.Explain names the daemon's own record or exit rather
// than "never satisfied within 5s". The bounds stay as the fallback for a
// daemon that hangs without writing anything.

// processFault is the process latch.
type processFault struct {
	ctx    context.Context
	cancel context.CancelCauseFunc

	mu sync.Mutex
	// asked reports that the harness signalled the process (Stop, Kill, a
	// goroutine dump): whatever exit follows is the one asked for.
	asked bool
	// failureExpected reports that the test means the process to fail
	// (Opts.ExpectEarlyExit, ExpectFailedExit).
	failureExpected bool
}

func newProcessFault() *processFault {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &processFault{ctx: ctx, cancel: cancel}
}

// ask records that the harness is about to signal the process.
func (f *processFault) ask() {
	f.mu.Lock()
	f.asked = true
	f.mu.Unlock()
}

// excuses reports whether END is no fault: the harness asked for the exit,
// the test expected a failure, or the process left cleanly of its own accord
// (a drain, a handover, a DaemonStop).
func (f *processFault) excuses(end ProcessEnd) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked || f.failureExpected || end.Clean()
}

// processEndFault answers the latch's cause for a watched end, or nil when
// the end is excused. err is the watch's own failure, end the process's end.
func (f *processFault) processEndFault(pid int, end ProcessEnd, err error, stderr string) error {
	switch {
	case errors.Is(err, errEndUnwatchable):
		f.mu.Lock()
		excused := f.asked || f.failureExpected
		f.mu.Unlock()
		if excused {
			return nil
		}
		return fmt.Errorf("the daemon (pid %d) had exited before its exit could be watched, unasked%s", pid, stderrTail(stderr))
	case err != nil:
		return fmt.Errorf("harness: watch the daemon (pid %d)'s exit: %w", pid, err)
	case f.excuses(end):
		return nil
	}
	return fmt.Errorf("the daemon (pid %d) exited unasked, %v%s", pid, end, stderrTail(stderr))
}

// stderrTailLines is how much of a faulted daemon's stderr its cause carries:
// a panic's first goroutine fits in it.
const stderrTailLines = 40

func stderrTail(stderr string) string {
	lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return "; its stderr is empty"
	}
	if len(lines) > stderrTailLines {
		lines = lines[len(lines)-stderrTailLines:]
	}
	return "; its stderr ends:\n" + strings.Join(lines, "\n")
}

// watchProcessEnd closes d's process latch when the process ends unexcused.
// It runs until the process ends or t does, and answers a channel closed
// once it has stopped.
func (d *Daemon) watchProcessEnd(t testing.TB) <-chan struct{} {
	f, pid, stderrPath := d.fault, d.cmd.Process.Pid, d.stderrPath
	stop, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		end, err := AwaitProcessEnd(stop, pid)
		if stop.Err() != nil {
			return
		}
		stderr, _ := os.ReadFile(stderrPath)
		if cause := f.processEndFault(pid, end, err, string(stderr)); cause != nil {
			t.Logf("harness: fault latch closed: %v", cause)
			f.cancel(cause)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return done
}

// FailOnUnaskedExit closes this daemon's process latch when another process
// the test's world depends on (the store, the sidecar) exits and ASKED says
// nobody asked it to: no wait on the daemon can be satisfied without it, so
// every wait ends with the exit, which STATUS names, as its cause. It watches
// until EXITED closes or the test ends.
func (d *Daemon) FailOnUnaskedExit(what string, exited <-chan struct{}, asked func() bool, status func() string) {
	t, f := d.t, d.fault
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-stop:
			return
		case <-exited:
		}
		if asked() {
			return
		}
		cause := fmt.Errorf("%s exited unasked, %s", what, status())
		t.Logf("harness: fault latch closed: %v", cause)
		f.cancel(cause)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

// ExpectFailedExit declares that the test means this daemon to exit failing
// (a refused boot, a fatal record) on its own, so that exit fails no wait.
func (d *Daemon) ExpectFailedExit() {
	d.fault.mu.Lock()
	d.fault.failureExpected = true
	d.fault.mu.Unlock()
}

// failsSweep reports whether r is a record d's sweep answers for and its
// declarations do not license: exactly what assertNoUnexpectedWarnings
// would fail on.
func (d *Daemon) failsSweep(r LogRecord) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := recordKey(r)
	_, claimed := d.claimed[key]
	if d.view && !d.claims[key] || !d.view && claimed {
		return false
	}
	return !d.expects(r)
}
