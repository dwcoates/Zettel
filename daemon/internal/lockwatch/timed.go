package lockwatch

import (
	"sync"
	"time"

	"zettel/daemon/internal/callstack"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/ratewindow"
	"zettel/logging/logsite"
)

// HoldBudget is how long one hold of a TimedMutex may last before its release
// is recorded. The locks it is for are ones every workspace queues behind, and
// a healthy hold of one renders a view in a few milliseconds; it is the feed's
// budget (feed lockHoldBudget) and the state database's (wsm connHoldBudget),
// so a long hold of any of them is found at one threshold.
const HoldBudget = 250 * time.Millisecond

// holdEvery bounds the hold records to one per interval: a mutex held long
// once is usually held long by many in a row, and one record with the count it
// absorbed stands for them.
const holdEvery = time.Second

// TimedMutex is a Mutex whose holds past HoldBudget are recorded, each with the
// function that released it. It is for a lock every workspace waits behind,
// where a hold far below the watchdog's threshold is already felt: the
// watchdog reports only a hold past DefaultThreshold, on its next tick.
//
// THE HOLDER IS NAMED AS IT RELEASES, NEVER AS IT LOCKS, so a hold inside its
// budget costs two clock reads and walks no stack.
//
// NO RECORD NEED BE WRITTEN UNDER IT: a record written through the Surfaces
// HoldBack answers waits for the release.
//
// Watch must be called before the first Lock: a TimedMutex that reports to
// nobody is a defect, and its first Lock fails on it.
type TimedMutex struct {
	Mutex
	// taken is the current hold's start, written only by the goroutine
	// holding the mutex.
	taken time.Time
	// report is told of every hold past HoldBudget, after the release.
	report *holdReport
	// back keeps the records written under the hold (HoldBack); nil for an owner
	// that never asked.
	back *dlog.Holdback
}

// Holds is how a TimedMutex records its long holds.
type Holds struct {
	// Log takes the records: the run log, for a lock every workspace shares.
	Log dlog.Logger
	// Operation is the records' operation, daemon.<component>.lock_held.
	Operation string
	// Message is the records' message, written by the lock's owner so it says
	// what waited.
	Message logsite.Message
	// Now reads the clock the holds are timed by; nil is time.Now. A test
	// moves it by hand.
	Now func() time.Time
}

// Watch has m record its long holds as HOLDS says, and REGISTRY watch it for a
// stall as the daemon-wide lock LOCK (package.owner); a nil REGISTRY watches
// nothing. It is called once, as the lock's owner is built, for a lock that
// lives as long as the daemon.
func (m *TimedMutex) Watch(registry Registry, lock string, holds Holds) {
	if holds.Now == nil {
		holds.Now = time.Now
	}
	m.report = &holdReport{Holds: holds, window: ratewindow.Window{Every: holdEvery}}
	if registry != nil {
		registry.Watch(&m.Mutex, lock, "", holds.Log)
	}
}

// HoldBack answers SURFACES for the lock's owner to log through: a record
// written while m is held is kept until m is released (dlog.Holdback). It is
// called once, as the owner is built.
func (m *TimedMutex) HoldBack(surfaces dlog.Surfaces) dlog.Surfaces {
	m.back = dlog.NewHoldback(m.Held)
	return m.back.Surfaces(surfaces)
}

// Lock locks m and notes when.
func (m *TimedMutex) Lock() {
	m.Mutex.Lock()
	m.taken = m.report.Now()
}

// TryLock tries to lock m, noting when, and reports whether it succeeded.
func (m *TimedMutex) TryLock() bool {
	if !m.Mutex.TryLock() {
		return false
	}
	m.taken = m.report.Now()
	return true
}

// Unlock unlocks m, and then writes the records kept back under the hold and
// records the hold itself when it ran past HoldBudget: after the release, so
// nothing waits behind a record.
func (m *TimedMutex) Unlock() {
	left := m.release()
	m.write(left)
}

// UnlockNested is Unlock for a caller that may hold another view's lock: the
// kept records, and the hold's own, are written by a goroutine of their own, so
// none is written under that lock either.
func (m *TimedMutex) UnlockNested() {
	left := m.release()
	if left.long || len(left.kept) > 0 || (m.back != nil && m.back.Pending()) {
		inflight.Go(func() { m.write(left) })
	}
}

// ended is what one hold leaves to be written after its release.
type ended struct {
	kept dlog.Kept
	// long says the hold ran past HoldBudget, for held, and callers are who
	// released it and who called that, outward.
	long    bool
	held    time.Duration
	callers []string
}

// release unlocks m and answers what the hold leaves to be written.
func (m *TimedMutex) release() ended {
	left := ended{held: m.report.Now().Sub(m.taken)}
	if m.back != nil {
		left.kept = m.back.Take()
	}
	m.Mutex.Unlock()
	if left.long = left.held >= HoldBudget; left.long {
		left.callers = callstack.Outward(2)
	}
	return left
}

// write writes LEFT, and any record that was kept back after its hold's were
// taken.
func (m *TimedMutex) write(left ended) {
	left.kept.Write()
	if m.back != nil {
		m.back.TakeLeft().Write()
	}
	if left.long {
		m.report.held(left.held, left.callers)
	}
}

// holdReport records one mutex's long holds, at most one record per holdEvery.
type holdReport struct {
	Holds

	mu sync.Mutex
	// window admits one record per holdEvery; longest is the longest of the
	// long holds it turned away since the last.
	window  ratewindow.Window
	longest time.Duration
}

// held accounts one hold of HELD that the first of CALLERS released, the rest
// being who called it, outward.
func (h *holdReport) held(held time.Duration, callers []string) {
	at := h.Now()
	h.mu.Lock()
	admitted, absorbed := h.window.Admit(at)
	if !admitted {
		h.longest = max(h.longest, held)
		h.mu.Unlock()
		return
	}
	longest := h.longest
	h.longest = 0
	h.mu.Unlock()
	h.Log.Log(dlog.LevelInfo, h.Operation, h.Message, dlog.Context{
		"held_ms": held.Milliseconds(), "budget_ms": HoldBudget.Milliseconds(),
		"by": callers[0], "callers": callers[1:],
		"long_holds_since_last": absorbed, "longest_since_last_ms": longest.Milliseconds(),
	})
}
