package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

// UnregisteredExitSeen is what an exit event that could not be taken says of
// the exit (AwaitExit).
//
// ON DARWIN AN UNTAKEN EVENT DOES NOT MEAN THE FILES ARE RELEASED. A process
// SIGKILLed a moment before the registration refuses it (ESRCH: the kernel
// will not find a process whose exit is under way) while it still holds its
// open files: measured 2026-10-15, 2 of 300 such registrations answered ESRCH
// with the process's FIFO write end still open, and none of the 298 that saw
// the event did. A caller that needs the files released takes the event
// before the kill.
const UnregisteredExitSeen = false

// Exit is one process's exit event on a kqueue EVFILT_PROC/NOTE_EXIT
// registration, held from TakeExit until Close.
type Exit struct {
	kq int
	// data is the exit event's filter data once Await has seen it: the wait
	// status when the registration asked NOTE_EXITSTATUS (TakeEnd).
	data int64
}

// TakeExit registers for pid's exit, answering nil (and no error) for a
// process the kernel refuses the registration for (ESRCH: one that has begun
// exiting, or is gone). It works for any process, not only a child.
func TakeExit(pid int) (*Exit, error) {
	return registerExit(pid, unix.NOTE_EXIT)
}

// TakeEnd is TakeExit for a CHILD of this process, whose event also carries
// its wait status (NOTE_EXITSTATUS, valid only on a child): how it ended can
// be read without reaping it.
func TakeEnd(pid int) (*Exit, error) {
	return registerExit(pid, unix.NOTE_EXIT|unix.NOTE_EXITSTATUS)
}

// EndOf answers how the process of an event awaited from TakeEnd ended.
func (e *Exit) EndOf(int) (ProcessEnd, error) {
	return processEndOf(syscall.WaitStatus(e.data)), nil
}

// registerExit registers pid's exit, with FFLAGS, on a fresh queue.
func registerExit(pid int, fflags uint32) (*Exit, error) {
	kq, err := newQueue()
	if err != nil {
		return nil, err
	}
	change := unix.Kevent_t{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: fflags}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{change}, nil, nil); err != nil {
		unix.Close(kq)
		if errors.Is(err, unix.ESRCH) {
			return nil, nil
		}
		return nil, fmt.Errorf("register the exit event: %w", err)
	}
	return &Exit{kq: kq}, nil
}

// Await waits for the exit, until ctx ends.
//
// THE WAIT ENDS WITH CTX, NOT AT A DEADLINE READ OFF IT. A context with no
// wall deadline to hand the kernel still ends the wait: the queue carries a
// user event that ctx's end triggers (AwakenOnEnd), and either event ends it.
func (e *Exit) Await(ctx context.Context) error {
	ev, err := awaitQueue(ctx, e.kq)
	if err != nil {
		return err
	}
	e.data = ev.Data
	return nil
}

// Close releases the registration.
func (e *Exit) Close() {
	unix.Close(e.kq)
}

// queueEndedIdent names the user event a wait's context end triggers. It
// shares the queue with the process and vnode filters, whose idents are pids
// and descriptors, and a user event's ident is its own namespace.
const queueEndedIdent = 0

// addContextEnd registers on KQ the user event a wait's context end triggers.
func addContextEnd(kq int) error {
	ended := unix.Kevent_t{Ident: queueEndedIdent, Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ended}, nil, nil); err != nil {
		return fmt.Errorf("register the context's end on the queue: %w", err)
	}
	return nil
}

// awaitQueue blocks on KQ until one of its registered events fires or ctx
// ends, answering the event.
func awaitQueue(ctx context.Context, kq int) (unix.Kevent_t, error) {
	if err := addContextEnd(kq); err != nil {
		return unix.Kevent_t{}, err
	}
	events, _, err := awaitEvents(ctx, kq, 1)
	if err != nil {
		return unix.Kevent_t{}, err
	}
	return events[0], nil
}

// awaitEvents blocks on KQ, which carries the context's end (addContextEnd),
// until its registered events fire or ctx ends, and answers at most MOST of
// those that had fired, and whether more may be pending. Events that fired by
// the time ctx ended are answered; the next wait on ctx answers its error,
// since an ended context triggers its user event at every wait.
func awaitEvents(ctx context.Context, kq, most int) (fired []unix.Kevent_t, more bool, err error) {
	release := AwakenOnEnd(ctx, func() {
		trigger := unix.Kevent_t{Ident: queueEndedIdent, Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}
		_, _ = unix.Kevent(kq, []unix.Kevent_t{trigger}, nil, nil)
	})
	defer release()
	for {
		fired, more, err = readQueue(kq, most, nil)
		if err != nil || len(fired) > 0 {
			return fired, more, err
		}
		// Only the user event fired. One an earlier wait's context left on the
		// queue is not this one's end.
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
	}
}

// readQueue takes at most MOST events off KQ, waiting for the first as long
// as TIMEOUT says (nil: until one fires), and answers those that are not the
// context's end, and whether more may be pending.
func readQueue(kq, most int, timeout *unix.Timespec) (fired []unix.Kevent_t, more bool, err error) {
	batch := make([]unix.Kevent_t, most)
	for {
		n, err := unix.Kevent(kq, nil, batch, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("wait on the queue: %w", err)
		}
		fired = slices.DeleteFunc(batch[:n], func(ev unix.Kevent_t) bool { return ev.Filter == unix.EVFILT_USER })
		return fired, n == most, nil
	}
}

// pendingBatch is how many events one read of a queue takes.
const pendingBatch = 16

// awaitPending is awaitEvents answering every event already pending, however
// many, so the next wait waits for a new one. Watch.Wait and Spawns.Wait
// share it.
func awaitPending(ctx context.Context, kq int) ([]unix.Kevent_t, error) {
	pending, more, err := awaitEvents(ctx, kq, pendingBatch)
	if err != nil || !more {
		return pending, err
	}
	rest, err := takePending(kq)
	if err != nil {
		return nil, err
	}
	return append(pending, rest...), nil
}

// takePending answers every event pending on KQ now, blocking for none.
func takePending(kq int) ([]unix.Kevent_t, error) {
	var pending []unix.Kevent_t
	for more := true; more; {
		var fired []unix.Kevent_t
		var err error
		if fired, more, err = readQueue(kq, pendingBatch, &unix.Timespec{}); err != nil {
			return nil, err
		}
		pending = append(pending, fired...)
	}
	return pending, nil
}

// newQueue answers a kqueue descriptor marked close-on-exec.
//
// NO DESCRIPTOR LEAKS INTO A CHILD. kqueue(2) takes no close-on-exec flag, so
// the mark is a second call; both run under syscall.ForkLock's read side, as
// the standard library's own non-atomic close-on-exec paths do, so a
// concurrent fork cannot land between them and inherit the queue.
func newQueue() (int, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	kq, err := unix.Kqueue()
	if err != nil {
		return -1, fmt.Errorf("kqueue: %w", err)
	}
	unix.CloseOnExec(kq)
	return kq, nil
}
