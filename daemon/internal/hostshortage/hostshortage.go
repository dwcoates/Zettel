// Package hostshortage is the daemon's one reading of a host briefly out of
// open files or socket memory, and the one paced retry of what it refused.
//
// A SHORTAGE IS THE HOST'S MOMENT, NEVER THE CALLER'S FAULT. The kernel
// refuses whatever descriptor is asked for next, and grants the same request a
// moment later, so a loop that ends on that refusal has lost its work for the
// daemon's life to a condition that lasted seconds (2026-12-23 21:36:00: the
// selection follower ended on one ENFILE). Every standing loop that opens
// descriptors as it goes retries a shortage through Retry, which records each
// refusal at ERROR, and ends only on any other error.
package hostshortage

import (
	"context"
	"errors"
	"syscall"
	"time"

	"zettel/daemon/internal/backoff"
	"zettel/daemon/internal/clock"
	"zettel/daemon/internal/dlog"
)

// BackoffFloor and BackoffCeiling bound the wait between tries. The ceiling is
// reached on the ninth refusal in a row, so a momentary shortage costs
// milliseconds and a standing one costs one record a second.
const (
	BackoffFloor   = 5 * time.Millisecond
	BackoffCeiling = time.Second
)

// Backoff is the wait after the FAILURES-th refusal in a row.
func Backoff(failures int) time.Duration {
	return backoff.Doubling(BackoffFloor, BackoffCeiling, failures)
}

// Is reports whether ERR is the kernel out of something it will have again:
//
//   - EMFILE, ENFILE: this process, or the host, is out of descriptors.
//   - ENOBUFS, ENOMEM: the kernel could not allocate for the request.
//
// The errnos are named one by one rather than read off net.Error.Temporary,
// which is deprecated and true of conditions that do not pass.
func Is(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// Retry paces one loop's tries at one thing a shortage refuses. It belongs to
// the goroutine that runs the loop.
type Retry struct {
	clock     clock.Clock
	log       dlog.Logger
	operation string
	// what names the refused thing in the records, as a noun phrase.
	what string
	// failures is how many refusals have come in a row.
	failures int
}

// NewRetry answers a Retry whose records are OPERATION's and name WHAT, a noun
// phrase, as the thing refused.
func NewRetry(clk clock.Clock, log dlog.Logger, operation, what string) *Retry {
	return &Retry{clock: clk, log: log, operation: operation, what: what}
}

// Wait records the refusal ERR at ERROR, then waits before the next try. It
// answers ctx's error when ctx ends first, and nil when it is time to try
// again.
func (r *Retry) Wait(ctx context.Context, err error) error {
	r.failures++
	wait := Backoff(r.failures)
	r.log.Error(r.operation, "the host is short of open files or socket memory, which refused {what}; it is tried again", dlog.Context{
		"what": r.what, "cause": err.Error(), "failures": r.failures, "backoff_ms": wait.Milliseconds(),
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.clock.After(wait):
		return nil
	}
}

// Recovered says a try succeeded. After a refusal it records the recovery and
// starts the next shortage's waits over; otherwise it does nothing.
func (r *Retry) Recovered() {
	if r.failures == 0 {
		return
	}
	r.log.Info(r.operation, "the host's shortage no longer refuses {what}", dlog.Context{"what": r.what, "failures": r.failures})
	r.failures = 0
}
