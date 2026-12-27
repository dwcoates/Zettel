package clock

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"zettel/logging/clock/census"
)

// System is the production Source: the wall clock. Each method IS the standard
// library's function of its name, but for one check of recorder: nothing is
// allocated beyond what that function allocates, and no lock is taken.
type System struct{}

var _ Source = System{}

// counter is where waits are counted: a *census.Recorder.
type counter interface {
	// Add counts a wait of length d, armed at site, that reached its end.
	Add(kind census.Kind, site string, d time.Duration) error
	// Withdraw takes one such count back.
	Withdraw(kind census.Kind, site string, d time.Duration) error
}

// recorder is the timer census this process writes (package census), read once
// as the process starts. It is nil everywhere but under a test run.
var recorder = fromEnv()

func fromEnv() counter {
	if r := census.FromEnv(os.Getenv); r != nil {
		return r
	}
	return nil
}

// Now is the wall clock's instant.
func (System) Now() time.Time { return time.Now() }

// After is time.After.
func (System) After(d time.Duration) <-chan time.Time {
	if recorder != nil {
		newMark(recorder, census.After, d, always)
	}
	return time.After(d)
}

// NewTimer is time.NewTimer.
func (System) NewTimer(d time.Duration) Timer {
	if recorder != nil {
		return newCountedTimer(recorder, d)
	}
	t := time.NewTimer(d)
	return Timer{C: t.C, control: t}
}

// NewTicker is time.NewTicker.
func (System) NewTicker(d time.Duration) Ticker {
	t := time.NewTicker(d)
	if recorder != nil {
		return Ticker{C: t.C, control: &countedTicker{real: t, beat: newBeat(recorder, d)}}
	}
	return Ticker{C: t.C, control: t}
}

// AfterFunc is time.AfterFunc.
func (System) AfterFunc(d time.Duration, f func()) Callback {
	if r := recorder; r != nil {
		site := census.Caller()
		return time.AfterFunc(d, func() {
			must(r.Add(census.AfterFunc, site, d))
			f()
		})
	}
	return time.AfterFunc(d, f)
}

// WithTimeout is context.WithTimeout.
func (System) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if recorder != nil {
		return countedContext(recorder, census.Timeout, parent, time.Now().Add(d), d, nil)
	}
	return context.WithTimeout(parent, d)
}

// WithTimeoutCause is context.WithTimeoutCause.
func (System) WithTimeoutCause(parent context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	if recorder != nil {
		return countedContext(recorder, census.Timeout, parent, time.Now().Add(d), d, cause)
	}
	return context.WithTimeoutCause(parent, d, cause)
}

// WithDeadline is context.WithDeadline.
func (System) WithDeadline(parent context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if recorder != nil {
		return countedContext(recorder, census.Deadline, parent, at, time.Until(at), nil)
	}
	return context.WithDeadline(parent, at)
}

// WithDeadlineCause is context.WithDeadlineCause.
func (System) WithDeadlineCause(parent context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	if recorder != nil {
		return countedContext(recorder, census.Deadline, parent, at, time.Until(at), cause)
	}
	return context.WithDeadlineCause(parent, at, cause)
}

// must ends the process on a census that cannot be written. Only a test run
// asks for one, and a run whose census is missing fires would say a test waits
// for nothing when it does.
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// RECORDING CHANGES NO WAIT. The caller always holds the real timer, ticker or
// context, and a second timer beside it (a mark) only counts. The mark runs a
// moment BEFORE the wait it stands for, so a process that leaves the instant
// its wait ends has been counted already, and one that is stopped in that
// moment has its count withdrawn.

// markLead is how long before its wait a mark counts it. It has to cover the
// scheduling of one ready goroutine, no more, and halves for a wait shorter
// than twice it.
const markLead = time.Millisecond

// mark counts one wait as it reaches its end.
type mark struct {
	recorder counter
	kind     census.Kind
	site     string
	d        time.Duration
	// due says, as the mark runs, whether its wait is still going or ended
	// at its own end.
	due func() bool

	mu sync.Mutex
	// counted is set once the wait is in the census, over once nothing may
	// change that any more.
	counted, over bool
	timer         *time.Timer
}

// always is the due of a wait only its owner can end early.
func always() bool { return true }

// newMark counts a wait of length d, armed by the caller of the clock.
func newMark(r counter, kind census.Kind, d time.Duration, due func() bool) *mark {
	m := &mark{recorder: r, kind: kind, site: census.Caller(), d: d, due: due}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.timer = time.AfterFunc(d-min(markLead, max(d, 0)/2), m.count)
	return m
}

func (m *mark) count() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.over || !m.due() {
		return
	}
	must(m.recorder.Add(m.kind, m.site, m.d))
	m.counted = true
}

// withdraw says the wait was ended before its end.
func (m *mark) withdraw() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.over {
		return
	}
	m.over = true
	m.timer.Stop()
	if m.counted {
		must(m.recorder.Withdraw(m.kind, m.site, m.d))
	}
}

// countedTimer is a real timer and the mark of its wait.
type countedTimer struct {
	recorder counter
	real     *time.Timer

	mu   sync.Mutex
	mark *mark
}

func newCountedTimer(r counter, d time.Duration) Timer {
	m := newMark(r, census.Timer, d, always)
	t := &countedTimer{recorder: r, mark: m, real: time.NewTimer(d)}
	return Timer{C: t.real.C, control: t}
}

// Stop withdraws the wait only when the real timer says it was still going: a
// wait whose value was received, or that was stopped before, stands as it is.
func (t *countedTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ended(t.real.Stop())
}

// Reset ends one wait and starts the next, which its own caller armed.
func (t *countedTimer) Reset(d time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	active := t.ended(t.real.Reset(d))
	t.mark = newMark(t.recorder, census.Timer, d, always)
	return active
}

func (t *countedTimer) ended(active bool) bool {
	if active {
		t.mark.withdraw()
	}
	return active
}

// countedTicker is a real ticker and the beat that counts its ticks.
type countedTicker struct {
	real *time.Ticker
	beat *beat
}

func (t *countedTicker) Stop() {
	t.real.Stop()
	t.beat.stop()
}

func (t *countedTicker) Reset(d time.Duration) {
	t.real.Reset(d)
	t.beat.reset(d)
}

// beat counts a ticker's ticks by falling due with them.
type beat struct {
	recorder counter

	mu    sync.Mutex
	site  string
	every time.Duration
	// next is when the next tick falls due, reckoned from the ticker's start
	// so the beat never drifts from it.
	next  time.Time
	timer *time.Timer
	// round tells a tick of the current schedule from one of a schedule that
	// was stopped or reset as the tick ran.
	round int
}

func newBeat(r counter, every time.Duration) *beat {
	b := &beat{recorder: r}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.start(every)
	return b
}

// start begins a schedule; the caller holds mu.
func (b *beat) start(every time.Duration) {
	b.round++
	round := b.round
	b.site, b.every, b.next = census.Caller(), every, time.Now().Add(every)
	b.timer = time.AfterFunc(every, func() { b.tick(round) })
}

func (b *beat) tick(round int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.round != round {
		return
	}
	must(b.recorder.Add(census.Ticker, b.site, b.every))
	// As the real ticker, a tick that ran late drops the ones it is late for.
	late := time.Since(b.next)
	b.next = b.next.Add(b.every * (1 + max(late, 0)/b.every))
	b.timer.Reset(time.Until(b.next))
}

func (b *beat) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.round++
	b.timer.Stop()
}

func (b *beat) reset(every time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.timer.Stop()
	b.start(every)
}

// countedContext is context.WithDeadlineCause, of which the standard library
// makes each of the four, counted when it ends at its own deadline and not at
// its parent's.
func countedContext(r counter, kind census.Kind, parent context.Context, at time.Time, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadlineCause(parent, at, cause)
	if parents, ok := parent.Deadline(); ok && !parents.After(at) {
		// The parent's deadline comes first, so this one never does.
		return ctx, cancel
	}
	// expired tells this context's own end from its parent's: a parent that
	// ran out ends its children with the same error, but sooner.
	expired := func() bool { return errors.Is(ctx.Err(), context.DeadlineExceeded) && !time.Now().Before(at) }
	m := newMark(r, kind, d, func() bool { return ctx.Err() == nil || expired() })
	return ctx, func() {
		cancel()
		if !expired() {
			m.withdraw()
		}
	}
}
