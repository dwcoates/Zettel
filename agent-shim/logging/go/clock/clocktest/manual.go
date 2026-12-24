package clocktest

import (
	"sync"
	"time"

	"zettel/logging/clock"
)

// Manual is the one hand-driven clock.Scheduler for tests, and a clock.Clock
// beside it for code that takes both: it never moves on its own, and a
// scheduled callback runs only when the test advances past it, on the test's
// own goroutine. Nothing that uses it sleeps.
type Manual struct {
	mu      sync.Mutex
	now     time.Time
	pending []*manualTimer
}

var (
	_ clock.Clock     = (*Manual)(nil)
	_ clock.Scheduler = (*Manual)(nil)
)

// manualTimer is one scheduled callback.
type manualTimer struct {
	clock *Manual
	at    time.Time
	f     func()
	// stopped is guarded by the clock's lock: the code under test stops a timer
	// on its own goroutine while the test advances the clock on another.
	stopped bool
}

// Stop cancels the callback.
func (t *manualTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	t.stopped = true
	return true
}

// NewManual is a manual clock standing at now.
func NewManual(now time.Time) *Manual { return &Manual{now: now} }

// Now is the instant the clock stands at.
func (c *Manual) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// AfterFunc records the callback rather than running it.
func (c *Manual) AfterFunc(d time.Duration, f func()) clock.Callback {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTimer{clock: c, at: c.now.Add(d), f: f}
	c.pending = append(c.pending, t)
	return t
}

// After answers a channel that yields the clock's instant once the test has
// advanced past d. It is buffered, so a wait the code under test gave up on
// never holds Advance.
func (c *Manual) After(d time.Duration) <-chan time.Time {
	fired := make(chan time.Time, 1)
	c.AfterFunc(d, func() { fired <- c.Now() })
	return fired
}

// Advance moves the clock by d and runs every callback that came due, in the
// order they were scheduled, after releasing the clock's lock.
func (c *Manual) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	due := make([]*manualTimer, 0, len(c.pending))
	keep := c.pending[:0]
	for _, t := range c.pending {
		switch {
		case t.stopped:
		case !t.at.After(c.now):
			due = append(due, t)
		default:
			keep = append(keep, t)
		}
	}
	c.pending = keep
	c.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

// Pending is how many callbacks the clock holds: every one scheduled since
// the last Advance, stopped or not, and every earlier one not yet due.
func (c *Manual) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}
