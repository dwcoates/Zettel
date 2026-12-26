package seats

import (
	"os"
	"slices"
	"sync"
	"syscall"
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
	takers []chan Locked
	// blocked is the seats a goroutine is blocked on.
	blocked map[int]bool
}

// processWaits is this process's.
var processWaits = &waits{pools: map[Pool]*poolWaits{}}

// join adds a Take to those waiting for a seat of p, and answers the channel its
// seat, or the failure of its wait, comes on.
func (w *waits) join(p Pool) chan Locked {
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	if pw == nil {
		pw = &poolWaits{blocked: map[int]bool{}}
		w.pools[p] = pw
	}
	taker := make(chan Locked, 1)
	pw.takers = append(pw.takers, taker)
	for i := range p.N {
		if pw.blocked[i] {
			continue
		}
		f, err := p.Open(i)
		if err != nil {
			pw.fail(err)
			break
		}
		pw.blocked[i] = true
		go w.watch(p, i, f)
	}
	w.forgetIdle(p, pw)
	return taker
}

// fail ends every wait with err: any of them could have been the one to meet
// it, and when none waits the next Take meets it itself.
func (pw *poolWaits) fail(err error) {
	for _, taker := range pw.takers {
		taker <- Locked{Err: err}
	}
	pw.takers = nil
}

// forgetIdle drops p's entry once no Take waits and no goroutine is blocked.
func (w *waits) forgetIdle(p Pool, pw *poolWaits) {
	if len(pw.takers) == 0 && len(pw.blocked) == 0 {
		delete(w.pools, p)
	}
}

// leave takes a Take off the list. One that was answered already has left it,
// and holds its answer in its channel.
func (w *waits) leave(p Pool, taker chan Locked) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if pw := w.pools[p]; pw != nil {
		pw.takers = slices.DeleteFunc(pw.takers, func(t chan Locked) bool { return t == taker })
	}
}

// watch waits, on the kernel's lock, for seat i of p, open in f, and answers what
// it got, for as long as a Take waits.
func (w *waits) watch(p Pool, i int, f *os.File) {
	for f != nil {
		got := Locked{File: f, Seat: i}
		if err := p.flock(f, syscall.LOCK_EX); err != nil {
			got = Locked{Seat: i, Err: err}
		}
		f = w.answer(p, got)
	}
}

// answer hands the seat got to the Take that has waited longest, or lets it go
// when none waits, and a failure to them all. While a Take still waits it
// answers the seat's file, opened again to be waited for; if none does, nil, and
// the seat counts as watched no more. The file is opened here, under the mutex,
// so none is once the last Take has gone (Pool.await).
func (w *waits) answer(p Pool, got Locked) *os.File {
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	switch {
	case got.Err != nil:
		pw.fail(got.Err)
	case len(pw.takers) > 0:
		pw.takers[0] <- got
		pw.takers = pw.takers[1:]
	default:
		got.letGo()
	}
	if len(pw.takers) > 0 {
		f, err := p.Open(got.Seat)
		if err == nil {
			return f
		}
		pw.fail(err)
	}
	delete(pw.blocked, got.Seat)
	w.forgetIdle(p, pw)
	return nil
}
