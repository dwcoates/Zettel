package seats

import (
	"fmt"
	"os"
	"sync"
	"syscall"
)

// watches is what one process watches the held seats of its admitted pools
// for: per pool, the Admits waiting for one to be let go, and the seats a
// goroutine is blocked on the watch of.
//
// ONE GOROUTINE PER SEAT, HOWEVER MANY ADMITS WAIT, as waits keeps one for the
// Takes: a goroutine blocked in flock holds an operating system thread and
// outlives the Admit it was started for, and a run admits its units about a
// thousand times.
//
// NO LETTING GO IS MISSED. A goroutine whose watch was let go tells every
// Admit that waits and is marked gone under the one mutex an Admit joins under:
// the Admit joined first and is told, or the goroutine is gone first and the
// Admit starts another, whose watch a free seat grants at once.
type watches struct {
	mu    sync.Mutex
	pools map[Pool]*poolWatches
}

// poolWatches is what a process watches in one pool.
type poolWatches struct {
	// told is the Admits that wait. Each channel holds one answer, a seat let
	// go or a watch that failed: an Admit answered once asks for its seat
	// again, whatever else happened meanwhile.
	told map[chan error]bool
	// blocked is the seats a goroutine is blocked on the watch of.
	blocked map[int]bool
}

// processWatches is this process's.
var processWatches = &watches{pools: map[Pool]*poolWatches{}}

// join watches the held seats of p for an Admit, and answers the channel that
// is told once any seat the process watches in p is let go, or its watch fails.
func (w *watches) join(p Pool, held []int) chan error {
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	if pw == nil {
		pw = &poolWatches{told: map[chan error]bool{}, blocked: map[int]bool{}}
		w.pools[p] = pw
	}
	told := make(chan error, 1)
	pw.told[told] = true
	for _, i := range held {
		if pw.blocked[i] {
			continue
		}
		f, err := p.openLock(p.watchPath(i))
		if err != nil {
			pw.tell(watchFailed(p, i, err))
			break
		}
		pw.blocked[i] = true
		go w.watch(p, i, f)
	}
	return told
}

// leave takes an Admit off those that wait.
func (w *watches) leave(p Pool, told chan error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if pw := w.pools[p]; pw != nil {
		delete(pw.told, told)
		w.forgetIdle(p, pw)
	}
}

// watch waits, on the kernel's lock, for the holder of seat i of p to let its
// watch, open in f, go, and tells every Admit that waits.
func (w *watches) watch(p Pool, i int, f *os.File) {
	err := p.flock(f, syscall.LOCK_SH)
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		err = watchFailed(p, i, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	pw := w.pools[p]
	delete(pw.blocked, i)
	pw.tell(err)
	w.forgetIdle(p, pw)
}

// tell answers every Admit that waits and has no answer yet.
func (pw *poolWatches) tell(err error) {
	for told := range pw.told {
		select {
		case told <- err:
		default:
		}
	}
}

// forgetIdle drops p's entry once no Admit waits and no goroutine is blocked.
func (w *watches) forgetIdle(p Pool, pw *poolWatches) {
	if len(pw.told) == 0 && len(pw.blocked) == 0 {
		delete(w.pools, p)
	}
}

// watchFailed names the seat whose watch failed.
func watchFailed(p Pool, i int, err error) error {
	return fmt.Errorf("watch the %s seat %d: %w", p.What, i, err)
}
