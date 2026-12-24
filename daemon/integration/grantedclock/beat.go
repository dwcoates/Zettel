package grantedclock

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Tick is how often the beat reads its clock: how late past its bound a
// run-out is noticed, and how often a darwin process tree is read. The clock is
// a reading of the kernel's CPU accounting, which raises no event as it grows,
// so a bound kept on it can only be read again.
const Tick = 10 * time.Millisecond

// beat reads one source's clock on every tick, for every bound open on it.
//
// ONE READING SERVES THEM ALL. Every bound of a process is kept on the same
// stall, and a bound per wait, per run and per stream is open at once, so a
// reading each cost the test binary more than anything else it did
// (2026-12-23). The beat runs while any bound is open and reads nothing
// otherwise.
//
// A BOUND KEEPS ITS OWN INTERVAL (boundCtx.accrual), accrued reading by reading
// as a clock of its own would. It starts at the instant it was opened and at
// the stall last read, at most a tick earlier: a stall between the two is
// charged to its first reading, so it can be noticed late by that much, and is
// never ended early.
type beat struct {
	// source answers the stall, asked once per run of the beat.
	source func() (Stall, error)
	now    func() time.Time
	// ticks starts one run's ticks and answers what stops them.
	ticks func() (<-chan time.Time, func())

	mu   sync.Mutex
	open map[*boundCtx]bool
	// stop ends the run under way; nil while no bound is open.
	stop chan struct{}
	// last is the stall last read by the run under way.
	last time.Duration
}

// shared is the beat every bound of this process is kept on.
var shared = newBeat(func() (Stall, error) { return Source() }, time.Now, func() (<-chan time.Time, func()) {
	ticker := time.NewTicker(Tick)
	return ticker.C, ticker.Stop
})

func newBeat(source func() (Stall, error), now func() time.Time, ticks func() (<-chan time.Time, func())) *beat {
	return &beat{source: source, now: now, ticks: ticks, open: map[*boundCtx]bool{}}
}

// withBound is WithBound on this beat.
func (b *beat) withBound(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	c := &boundCtx{parent: parent, bound: bound, done: make(chan struct{})}
	if err := b.add(c); err != nil {
		c.end(context.Canceled, err)
		return c, func() {}
	}
	// The parent's end is an event of its own, never waited for on a tick.
	unparent := context.AfterFunc(parent, func() {
		c.end(parent.Err(), Explain(parent))
		b.remove(c)
	})
	return c, func() {
		c.end(context.Canceled, context.Canceled)
		unparent()
		b.remove(c)
	}
}

// add keeps C on the beat, starting a run with the first bound.
func (b *beat) add(c *boundCtx) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop == nil {
		stall, err := b.source()
		if err == nil {
			b.last, err = stall()
		}
		if err != nil {
			return fmt.Errorf("read the CPU stall to start a granted clock: %w", err)
		}
		b.stop = make(chan struct{})
		go b.run(stall, b.stop)
	}
	c.accrual = accrual{wall: b.now(), stall: b.last}
	b.open[c] = true
	return nil
}

// remove takes C off the beat, ending the run with the last bound.
func (b *beat) remove(c *boundCtx) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open[c] {
		return
	}
	delete(b.open, c)
	if len(b.open) == 0 {
		close(b.stop)
		b.stop = nil
	}
}

// run reads STALL on every tick and advances every open bound, until STOP
// closes. A stall that cannot be read ends every open bound.
func (b *beat) run(stall Stall, stop chan struct{}) {
	ticks, stopTicks := b.ticks()
	defer stopTicks()
	for {
		select {
		case <-stop:
			return
		case <-ticks:
		}
		read, err := stall()
		now, open, ok := b.reading(stop, read, err == nil)
		if !ok {
			return
		}
		for _, c := range open {
			if err != nil {
				c.end(context.Canceled, fmt.Errorf("read the CPU stall: %w", err))
			} else {
				c.advance(now, read)
			}
			select {
			case <-c.done:
				b.remove(c)
			default:
			}
		}
	}
}

// reading takes one reading of the run STOP ends: the wall time it is of, and
// every bound it is for. It answers false once that run has ended, for the
// bounds open then belong to a later one.
//
// THE WALL TIME IS READ UNDER THE LOCK A BOUND IS OPENED UNDER, so a bound is
// never handed a reading from before it was opened.
func (b *beat) reading(stop chan struct{}, stall time.Duration, readable bool) (now time.Time, open []*boundCtx, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop != stop {
		return time.Time{}, nil, false
	}
	if readable {
		b.last = stall
	}
	open = make([]*boundCtx, 0, len(b.open))
	for c := range b.open {
		open = append(open, c)
	}
	return b.now(), open, true
}
