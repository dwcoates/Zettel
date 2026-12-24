// Package clocktest is the clocks a test drives by hand, so no test waits for
// time.
//
// FAKE IS THE ONE TO TAKE: it is a whole clock.Source, and moves only when the
// test advances it. Scripted (a clock.Clock whose every After the test answers
// itself) and Manual (a clock.Scheduler) are the two before it, which stand
// until their tests are moved onto Fake.
package clocktest

import (
	"sync"
	"time"

	"zettel/logging/clock"
)

// Scripted is a clock.Clock the test drives.
type Scripted struct {
	// Asked announces every wait After is asked for, in order, so a test
	// synchronizes on the code under test having reached its wait.
	Asked chan time.Duration
	// Fire answers the wait in flight: every After returns this one channel.
	Fire chan time.Time

	mu  sync.Mutex
	now time.Time
}

var _ clock.Clock = (*Scripted)(nil)

// New is a scripted clock standing at now. Asked is buffered, so code that
// asks for a wait the test never reads does not block on the announcement.
func New(now time.Time) *Scripted {
	return &Scripted{Asked: make(chan time.Duration, 16), Fire: make(chan time.Time), now: now}
}

// Now is the instant the test last set.
func (s *Scripted) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

// Set moves Now to at, firing nothing.
func (s *Scripted) Set(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = at
}

// After announces d on Asked and answers Fire.
func (s *Scripted) After(d time.Duration) <-chan time.Time {
	s.Asked <- d
	return s.Fire
}

// SameInstant reports whether two optional instants are the same: both nil,
// or both set and equal. It is THE ONE comparison of optional instants the
// tests use (TestOptionalInstantComparisonsHaveOneHome).
func SameInstant(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}
