// Package repeatstest is what a test of a writer that folds repeated records
// (package repeats) stands on: the Clock its windows end by, and the Capture
// its records are read from.
package repeatstest

import (
	"sync"
	"time"
)

// Clock is a clock that stands still until Advance, so every window that ends
// ends on the test's own goroutine.
type Clock struct {
	mu      sync.Mutex
	now     time.Time
	pending []*timer
}

type timer struct {
	at time.Time
	f  func()
}

// NewClock answers a clock standing at NOW.
func NewClock(now time.Time) *Clock { return &Clock{now: now} }

// Now is the instant the clock stands at.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// AfterFunc is the repeats.AfterFunc of this clock.
func (c *Clock) AfterFunc(d time.Duration, f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{at: c.now.Add(d), f: f}
	c.pending = append(c.pending, t)
	return func() bool { return c.remove(t) }
}

func (c *Clock) remove(t *timer) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, p := range c.pending {
		if p == t {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return true
		}
	}
	return false
}

// Pending is how many functions wait for their instant.
func (c *Clock) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// Advance moves the clock by D, running each function that falls due at its
// own instant, earliest first.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	end := c.now.Add(d)
	c.mu.Unlock()
	for {
		t := c.next(end)
		if t == nil {
			return
		}
		t.f()
	}
}

// Jump moves what the clock reads by D, forward or back, and runs nothing:
// each function still waits as long as before. It is a host that slept, or a
// clock that was set.
func (c *Clock) Jump(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, p := range c.pending {
		p.at = p.at.Add(d)
	}
}

// next takes the earliest function due by END and moves the clock to it, or
// moves the clock to END when none is.
func (c *Clock) next(end time.Time) *timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := -1
	for i, p := range c.pending {
		if !p.at.After(end) && (first < 0 || p.at.Before(c.pending[first].at)) {
			first = i
		}
	}
	if first < 0 {
		c.now = end
		return nil
	}
	t := c.pending[first]
	c.pending = append(c.pending[:first], c.pending[first+1:]...)
	c.now = t.at
	return t
}
