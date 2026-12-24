package seats

import (
	"slices"
	"sync"
)

// waits is what one process waits for: per pool, the Takes waiting for a seat
// and the goroutines blocked on the seats' locks for them.
//
// ONE GOROUTINE PER SEAT, HOWEVER MANY TAKES WAIT. A goroutine blocked in flock
// holds an operating system thread and cannot be called back, so it outlives
// the Take it was started for until the kernel gives it its seat. A process
// therefore keeps at most one blocked on each seat, and a later Take waits on
// those still there instead of starting its own (2026-12-24: a fault
// measurement's 2,726 waits had left 9,990 blocked goroutines behind, and the
// Go runtime ended the process at 10,000 threads).
//
// WHILE A TAKE WAITS, EVERY SEAT IS WATCHED. A goroutine that got its seat and
// a Take that asks for one meet under the one mutex: the Take is there first
// and gets the seat, or the goroutine is marked gone first and the Take starts
// another.
type waits struct {
	mu    sync.Mutex
	pools map[Pool]*poolWaits
}

// poolWaits is what a process waits for in one pool.
type poolWaits struct {
	// takers is the Takes that wait, longest first. Each is answered at most once,
	// and leaves the list as it is.
	takers []chan won
	// blocked is the seats a goroutine is blocked on.
	blocked map[int]bool
}

// processWaits is this process's.
var processWaits = &waits{pools: map[Pool]*poolWaits{}}

// join adds a Take to those waiting for a seat of p, and answers the channel its
// seat, or the failure of its wait, comes on.
func (w *waits) join(p Pool) chan won {
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	if pw == nil {
		pw = &poolWaits{blocked: map[int]bool{}}
		w.pools[p] = pw
	}
	taker := make(chan won, 1)
	pw.takers = append(pw.takers, taker)
	for i := range p.N {
		if !pw.blocked[i] {
			pw.blocked[i] = true
			go w.watch(p, i)
		}
	}
	return taker
}

// leave takes a Take off the list. One that was answered already has left it,
// and holds its answer in its channel.
func (w *waits) leave(p Pool, taker chan won) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if pw := w.pools[p]; pw != nil {
		pw.takers = slices.DeleteFunc(pw.takers, func(t chan won) bool { return t == taker })
	}
}

// watch waits, on the kernel's lock, for seat i of p and answers what it got,
// for as long as a Take waits.
func (w *waits) watch(p Pool, i int) {
	for {
		f, err := p.awaitSeat(i)
		if !w.answer(p, won{f: f, i: i, err: err}) {
			return
		}
	}
}

// answer hands the seat got to the Take that has waited longest, or lets it go
// when none waits. A failure ends every wait: any of them could have been the
// one to meet it, and when none waits the next Take meets it itself. It reports
// whether a Take still waits, so that the seat is to be waited for again; if
// not, the seat counts as watched no more.
func (w *waits) answer(p Pool, got won) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	switch {
	case got.err != nil:
		for _, taker := range pw.takers {
			taker <- got
		}
		pw.takers = nil
	case len(pw.takers) > 0:
		pw.takers[0] <- got
		pw.takers = pw.takers[1:]
	default:
		got.giveBack()
	}
	if len(pw.takers) > 0 {
		return true
	}
	delete(pw.blocked, got.i)
	if len(pw.blocked) == 0 {
		delete(w.pools, p)
	}
	return false
}
