package grantedclock

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// WithBound answers a context that ends once the granted clock on this
// binary's Source has granted more than BOUND -- with Err
// context.DeadlineExceeded, exactly as a wall timeout ends -- or once PARENT
// ends or the cancel is called.
//
// IT HAS NO WALL DEADLINE of its own: Deadline answers PARENT's. A consumer
// that needs to know when to stop waits on Done, never on a deadline read off
// the context.
//
// Every open bound is kept on one beat (beat.go), so a bound more costs no
// reading more.
//
// A clock that cannot be read ends the context with context.Canceled, at once
// when it cannot be started; Explain names the read that failed.
func WithBound(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return shared.withBound(parent, bound)
}

// boundCtx is WithBound's context.
type boundCtx struct {
	parent context.Context
	bound  time.Duration
	done   chan struct{}
	// accrual is the bound's own interval; its beat alone reads it.
	accrual accrual

	once sync.Once
	mu   sync.Mutex
	err  error
	// why is Explain's answer once the context has ended.
	why error
}

// advance accrues the interval up to a reading, and ends the context when its
// bound has run out or the reading cannot be trusted.
func (c *boundCtx) advance(now time.Time, stall time.Duration) {
	span, err := c.accrual.read(now, stall)
	switch {
	case err != nil:
		c.end(context.Canceled, err)
	case span.Granted > c.bound:
		c.end(context.DeadlineExceeded, &RunOutError{Bound: c.bound, Span: span})
	}
}

// end ends the context once, with ERR as its Err and WHY as its explanation.
func (c *boundCtx) end(err, why error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err, c.why = err, why
		c.mu.Unlock()
		close(c.done)
	})
}

func (c *boundCtx) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c *boundCtx) Done() <-chan struct{}       { return c.done }
func (c *boundCtx) Value(key any) any           { return c.parent.Value(key) }

func (c *boundCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *boundCtx) String() string {
	return fmt.Sprintf("grantedclock.WithBound(%v, %s)", c.parent, c.bound)
}

// Explain answers why CTX ended: for a WithBound context, the bound that ran
// out with its span, the clock read that failed, or its parent's
// explanation; for any other, its cause (context.Cause), which is its Err
// unless it was cancelled with one. It answers nil for a context that has not
// ended.
func Explain(ctx context.Context) error {
	c, ok := ctx.(*boundCtx)
	if !ok {
		return context.Cause(ctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.why
}

// RunOutError is the explanation of a WithBound context whose bound ran out.
// It is a context.DeadlineExceeded.
type RunOutError struct {
	Bound time.Duration
	Span  Span
}

func (e *RunOutError) Error() string {
	return fmt.Sprintf("%v: the %s granted bound ran out (%s)", context.DeadlineExceeded, e.Bound, e.Span)
}

func (e *RunOutError) Is(target error) bool { return target == context.DeadlineExceeded }
