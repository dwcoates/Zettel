// Package clock is every Go system's one view of time for code that WAITS. No
// production code outside it calls time.Sleep, After, NewTimer, NewTicker,
// AfterFunc or Tick, or context.WithTimeout or WithDeadline (the rule is
// src/daemon/reposcans' TestOnlyTheClockWaitsOnTime), so a test can be given
// control of every wait, and a test run can write down every wait that ran out
// (package census). What neither reaches is a bound the standard library keeps
// for itself: an http.Client's or a net.Dialer's Timeout, a connection's
// deadline, an exec.Cmd's WaitDelay.
//
// SOURCE is the whole view; CLOCK and SCHEDULER are its two narrow parts. Code
// takes the narrowest one it needs. System is the one production
// implementation, and clocktest.Fake the one a test drives: no other package
// writes a clock of its own (src/daemon/reposcans'
// TestNoOtherPackageWritesItsOwnClock).
package clock

import (
	"context"
	"time"
)

// Clock is a view of time for code that waits on a channel.
type Clock interface {
	// Now is the current instant.
	Now() time.Time
	// After yields one value after d has passed. Nothing can stop it, so a
	// wait that may end some other way takes NewTimer and stops it.
	After(d time.Duration) <-chan time.Time
}

// Scheduler is a view of time for code that SCHEDULES a callback rather than
// waiting on a channel: the footer's dwells, its vendor-silence clock and its
// vendor-wait hold.
type Scheduler interface {
	// Now is the current instant.
	Now() time.Time
	// AfterFunc runs f once, after d has passed, unless the callback is
	// stopped first.
	AfterFunc(d time.Duration, f func()) Callback
}

// Source is the whole view of time. Each method is what the standard library's
// function of the same name is.
type Source interface {
	Clock
	Scheduler
	// NewTimer sends one value on the timer's channel after d has passed.
	NewTimer(d time.Duration) Timer
	// NewTicker sends a value on the ticker's channel every d.
	NewTicker(d time.Duration) Ticker
	// WithTimeout ends the context after d has passed.
	WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc)
	// WithTimeoutCause is WithTimeout with the cause of a timeout.
	WithTimeoutCause(parent context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc)
	// WithDeadline ends the context at the instant at.
	WithDeadline(parent context.Context, at time.Time) (context.Context, context.CancelFunc)
	// WithDeadlineCause is WithDeadline with the cause of a passed deadline.
	WithDeadlineCause(parent context.Context, at time.Time, cause error) (context.Context, context.CancelFunc)
}

// Callback is one scheduled function (AfterFunc).
type Callback interface {
	// Stop cancels the function, reporting whether it had not yet run.
	Stop() bool
}

// Timer is one wait on a channel (NewTimer). It reads as a *time.Timer does:
// receive from C, and Stop it when something else ended the wait. It is a
// value, so taking one from System costs what time.NewTimer costs and nothing
// more; a copy is the same timer.
type Timer struct {
	// C receives the instant the timer fired.
	C       <-chan time.Time
	control TimerControl
}

// TimerControl is what stops and restarts a timer. *time.Timer is one.
type TimerControl interface {
	Stop() bool
	Reset(d time.Duration) bool
}

// TimerOf is the timer that sends on c and is stopped and restarted by
// control: how an implementation of Source makes one.
func TimerOf(c <-chan time.Time, control TimerControl) Timer { return Timer{C: c, control: control} }

// Stop ends the wait, reporting whether it had not yet fired. No value is
// received from C after Stop returns.
func (t Timer) Stop() bool { return t.control.Stop() }

// Reset starts the wait again, for d from now, reporting whether it had not
// yet fired. No value of the earlier wait is received from C after Reset
// returns.
func (t Timer) Reset(d time.Duration) bool { return t.control.Reset(d) }

// Ticker is a repeating wait on a channel (NewTicker), and reads as a
// *time.Ticker does. A tick nobody has received when the next falls due is
// dropped.
type Ticker struct {
	// C receives the instant of each tick.
	C       <-chan time.Time
	control TickerControl
}

// TickerControl is what stops and restarts a ticker. *time.Ticker is one.
type TickerControl interface {
	Stop()
	Reset(d time.Duration)
}

// TickerOf is the ticker that sends on c and is stopped and restarted by
// control: how an implementation of Source makes one.
func TickerOf(c <-chan time.Time, control TickerControl) Ticker {
	return Ticker{C: c, control: control}
}

// Stop ends the ticks.
func (t Ticker) Stop() { t.control.Stop() }

// Reset starts the ticks again, every d from now.
func (t Ticker) Reset(d time.Duration) { t.control.Reset(d) }

// Repeat is the periodic schedule of a job counted from the process's start (one
// that keeps its day across restarts is the daemon's sweepguard.Timetable): it
// runs fn once after first, then once every `every` after the previous run
// RETURNS, until ctx ends, and answers ctx.Err(). Runs happen on the caller's
// goroutine one after the other, so the schedule never overlaps itself, and a
// run's own failures are the run's to record: nothing fn does ends the schedule
// but ctx.
func Repeat(ctx context.Context, c Clock, first, every time.Duration, fn func(context.Context)) error {
	wait := first
	for {
		if err := Await(ctx, c, wait); err != nil {
			return err
		}
		fn(ctx)
		wait = every
	}
}

// Pause waits d on the wall clock, or until ctx ends, whose error it answers.
// It is the one such wait: a command that pauses between two asks takes it.
func Pause(ctx context.Context, d time.Duration) error {
	return Await(ctx, System{}, d)
}

// Await waits d on c, or until ctx ends, whose error it then answers. On a
// clock with timers the wait that ctx ended is stopped, so it never fires
// after its schedule is over.
func Await(ctx context.Context, c Clock, d time.Duration) error {
	var due <-chan time.Time
	if timers, ok := c.(interface{ NewTimer(time.Duration) Timer }); ok {
		timer := timers.NewTimer(d)
		defer timer.Stop()
		due = timer.C
	} else {
		due = c.After(d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-due:
		return nil
	}
}
