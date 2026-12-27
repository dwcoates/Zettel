// Package seats rations a host resource between every run on the host: a
// Pool is N seats, each a lock file, and a run holds a seat for as long as it
// holds the file's lock.
//
// THE KERNEL IS THE ARBITER. A run that finds every seat held waits on the
// kernel's own lock rather than a poll, and a seat whose holder died is free at
// once, because the kernel drops the lock with its holder. No seat is ever
// leaked by a crashed run, and no two runs ever hold the same seat.
package seats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

// Pool is N seats under Dir, seat i being the lock file <Dir>/<Prefix>-<i>.lock.
// What decides whether two runs share a pool is the directory and prefix alone.
type Pool struct {
	Dir    string
	Prefix string
	N      int
	// What names the seats in errors ("RAM disk", "core").
	What string
}

// Path is seat i's lock file.
func (p Pool) Path(i int) string {
	return filepath.Join(p.Dir, fmt.Sprintf("%s-%d.lock", p.Prefix, i))
}

// Open opens seat i's lock file, creating it as needed, without locking it.
func (p Pool) Open(i int) (*os.File, error) {
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("make the %s seats directory: %w", p.What, err)
	}
	f, err := os.OpenFile(p.Path(i), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the %s seat %s: %w", p.What, p.Path(i), err)
	}
	return f, nil
}

// Take holds one of the pool's seats and answers its open lock file, which the
// caller closes to give the seat back, and the seat's index. It takes a free
// seat at once; when every seat is held it says so through waiting, then
// waits for the first seat its holder lets go, or until cut closes.
//
// THE WAIT IS THE KERNEL'S. One goroutine per seat blocks in flock on it, for
// every Take of the process that waits (waits); the seat it gets goes to the
// Take that has waited longest, or back at once when none waits, so a waiter
// never holds more than the one seat it won.
//
// A CUT RUN STOPS WAITING. When cut closes first, Take answers ErrCut and leaves
// the wait, so a run whose caller is gone neither waits on nor takes a seat
// (2026-11-09: five runs whose callers had died kept waiting for the host's
// one RAM disk seat, behind a merge gate that held it for 40 minutes). A nil
// cut never closes.
func (p Pool) Take(cut <-chan struct{}, waiting func(held int)) (*os.File, int, error) {
	if p.N < 1 {
		return nil, 0, fmt.Errorf("the %s seat pool %s has %d seats; it needs at least one", p.What, p.Dir, p.N)
	}
	select {
	case <-cut:
		// Asked before the free seats are: a cut run takes none of them.
		return nil, 0, p.cutShort()
	default:
	}
	for i := range p.N {
		f, err := p.TryTake(i)
		if err != nil {
			return nil, 0, err
		}
		if f != nil {
			return f, i, nil
		}
	}
	waiting(p.N)
	taker := processWaits.join(p)
	select {
	case w := <-taker:
		if w.Err != nil {
			return nil, 0, w.Err
		}
		return w.File, w.Seat, nil
	case <-cut:
		processWaits.leave(p, taker)
		// Whatever was won or failed just before the cut is already in taker.
		_, err := p.afterCut(taker)
		return nil, 0, err
	}
}

// ErrCut is a seat wait that ended because its run was cut.
var ErrCut = errors.New("the run was cut while it waited")

// Locked is what one wait for a lock answered: the locked file, and which seat
// it is when it is a seat's, or the failure.
type Locked struct {
	File *os.File
	Seat int
	Err  error
}

// letGo lets go of what was locked, if anything was. Closing the file drops the
// lock whatever it answers.
func (l Locked) letGo() {
	if l.File != nil {
		_ = l.File.Close()
	}
}

// DropOnArrival lets the lock of a wait its waiter gave up go the moment it
// comes. One that fails instead is nobody's any more.
func DropOnArrival(got <-chan Locked) {
	go func() { (<-got).letGo() }()
}

// afterCut ends a wait the cut ended: it answers ErrCut, joined with the wait's
// own failure if that is already in got, gives back the lock that is, and says
// whether either was.
func (p Pool) afterCut(got <-chan Locked) (bool, error) {
	select {
	case w := <-got:
		w.letGo()
		return true, errors.Join(p.cutShort(), w.Err)
	default:
		return false, p.cutShort()
	}
}

// cutShort is ErrCut naming the pool the wait was for.
func (p Pool) cutShort() error {
	return fmt.Errorf("stop waiting for a %s seat in %s: %w", p.What, p.Dir, ErrCut)
}

// OnlyCut reports whether err says that the run was cut and nothing else: a
// failure joined to the cut is still a failure.
func OnlyCut(err error) bool { return only(err, ErrCut) }

// only reports whether err says what and nothing else.
func only(err, what error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		return !slices.ContainsFunc(e.Unwrap(), func(err error) bool { return !only(err, what) })
	case interface{ Unwrap() error }:
		return only(e.Unwrap(), what)
	}
	return err == what
}

// BesideCut is what err says besides that the run was cut, nil when it says
// nothing else (OnlyCut): a caller to whom the cut is no failure surfaces this.
func BesideCut(err error) error { return Beside(err, ErrCut) }

// Beside is what err says besides what, nil when it says nothing else.
func Beside(err, what error) error {
	if err == nil || only(err, what) {
		return nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}
	var beside []error
	for _, e := range joined.Unwrap() {
		beside = append(beside, Beside(e, what))
	}
	return errors.Join(beside...)
}

// Held is the seats one TakeN holds; Release gives every one of them back.
type Held []*os.File

// Release closes every held seat's lock file, which drops its lock. Every
// file is closed whatever the others answer, so a failed close never keeps a
// later seat held.
func (h Held) Release() error {
	var errs []error
	for _, f := range h {
		if err := f.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close the seat %s: %w", f.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// turnstilePath is the lock every TakeN of the pool holds while it gathers
// its seats.
func (p Pool) turnstilePath() string {
	return filepath.Join(p.Dir, p.Prefix+".turnstile")
}

// lanePath is the lock every TakeN of rank holds, shared, while it waits.
func (p Pool) lanePath(rank int) string {
	return filepath.Join(p.Dir, fmt.Sprintf("%s.lane-%d", p.Prefix, rank))
}

// openLock opens path, creating it as needed, without locking it.
func (p Pool) openLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the %s seats' lock %s: %w", p.What, path, err)
	}
	return f, nil
}

// flock locks f with how, and closes it if it cannot: its close is what drops
// the lock. With LOCK_NB, a lock held elsewhere answers syscall.EWOULDBLOCK.
func (p Pool) flock(f *os.File, how int) error {
	err := syscall.Flock(int(f.Fd()), how)
	if err == nil {
		return nil
	}
	closeErr := f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) && closeErr == nil {
		return err
	}
	return errors.Join(fmt.Errorf("lock the %s seats' lock %s: %w", p.What, f.Name(), err), closeErr)
}

// lock opens path and flocks it with how, answering the open file, whose
// close drops the lock.
func (p Pool) lock(path string, how int) (*os.File, error) {
	f, err := p.openLock(path)
	if err != nil {
		return nil, err
	}
	if err := p.flock(f, how); err != nil {
		return nil, err
	}
	return f, nil
}

// await opens path now, and hands over its lock, or the failure, on the channel
// it answers, once the kernel grants it.
//
// WHAT A WAIT LEAVES BEHIND ONLY CLOSES A FILE. A flock that waits cannot be
// interrupted, so a waiter that stops waiting leaves the goroutine blocked in it
// behind. Every wait of the pool therefore opens its file before it starts one:
// opened there, the file, and its directory, could be made after the waiter was
// done with both (2026-12-24: a governor stopped before its wait had begun made
// its lock file in a directory a test was removing).
func (p Pool) await(path string, how int) <-chan Locked {
	f, err := p.openLock(path)
	if err != nil {
		got := make(chan Locked, 1)
		got <- Locked{Err: err}
		return got
	}
	return p.awaitFile(f, how)
}

// awaitFile is await of a lock file already open, which it closes when the lock
// cannot be had.
func (p Pool) awaitFile(f *os.File, how int) <-chan Locked {
	got := make(chan Locked, 1)
	go func() {
		if err := p.flock(f, how); err != nil {
			got <- Locked{Err: err}
			return
		}
		got <- Locked{File: f}
	}()
	return got
}

// awaitMade is await of path's exclusive lock, making the pool's directory
// first.
func (p Pool) awaitMade(path string) <-chan Locked {
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		got := make(chan Locked, 1)
		got <- Locked{Err: fmt.Errorf("make the %s seats directory: %w", p.What, err)}
		return got
	}
	return p.await(path, syscall.LOCK_EX)
}

// lockUntilCut locks path exclusively, waiting on the kernel's lock until it
// has it or cut closes, which answers ErrCut, joined with the wait's own
// failure if it has failed by then.
func (p Pool) lockUntilCut(cut <-chan struct{}, path string) (*os.File, error) {
	return p.untilCut(cut, p.await(path, syscall.LOCK_EX))
}

// untilCut answers what the wait got answers, or ErrCut once cut closes; a lock
// that comes later is let go at once.
func (p Pool) untilCut(cut <-chan struct{}, got <-chan Locked) (*os.File, error) {
	select {
	case l := <-got:
		return l.File, l.Err
	case <-cut:
	}
	answered, err := p.afterCut(got)
	if !answered {
		DropOnArrival(got)
	}
	return nil, err
}

// waiterAbove answers the first rank below rank (a higher priority) that has
// a taker waiting, or -1 when none has.
func (p Pool) waiterAbove(rank int) (int, error) {
	for q := range rank {
		f, err := p.lock(p.lanePath(q), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return q, nil
		}
		if err != nil {
			return 0, err
		}
		if err := f.Close(); err != nil {
			return 0, fmt.Errorf("close the %s seats' lane %s: %w", p.What, p.lanePath(q), err)
		}
	}
	return -1, nil
}

// TakeN holds n of the pool's seats at once for a taker of rank (zero is the
// highest priority), calling waiting the first time (and only the first time)
// it has to wait for them.
//
// ONE GATHERER AT A TIME, SO NO TWO TAKERS CAN DEADLOCK. A taker gathers its
// seats one by one while holding the pool's turnstile, so at most one taker
// ever holds part of what it needs; every other held seat belongs to a taker
// that has all of its seats, which gives them back when its work ends. Two
// takers each holding half of a pool and each waiting for the other's half is
// therefore unrepresentable, however many runs overlap.
//
// A HIGHER RANK NEVER GATHERS WHILE A LOWER ONE WAITS. Every taker holds its
// rank's lane, shared, from the moment it asks until it has its seats. A
// taker that wins the turnstile first tries every lane above its own; finding
// one held, it lets the turnstile go and waits, on the kernel's lock, until
// that lane is empty. So the merge queue's head never queues behind another
// run's units for a seat; at most it waits for the one gather already under
// way when it asked. Lanes are only ever probed upward in priority, so no two
// takers ever wait on each other's lanes.
//
// A CUT RUN TAKES NOTHING. Once cut closes, TakeN answers ErrCut, whichever
// of its waits it is in and though seats are free, and its rank's lane is let
// go, so it holds no lower rank back either. A nil cut never closes.
func (p Pool) TakeN(cut <-chan struct{}, n, rank int, waiting func()) (Held, error) {
	if n < 1 || n > p.N {
		return nil, fmt.Errorf("take %d of the %s pool %s's %d seats: a taker needs from one to all of them", n, p.What, p.Dir, p.N)
	}
	if rank < 0 {
		return nil, fmt.Errorf("take %s seats at rank %d: a rank is zero or more", p.What, rank)
	}
	var once sync.Once
	wait := func() { once.Do(waiting) }
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("make the %s seats directory: %w", p.What, err)
	}
	lane, err := p.lock(p.lanePath(rank), syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	// Closing the lane's file drops the taker's share of it: the deferred
	// close is the one release, on every path.
	defer lane.Close()
	for {
		turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			wait()
			turnstile, err = p.lockUntilCut(cut, p.turnstilePath())
		}
		if err != nil {
			return nil, err
		}
		above, err := p.waiterAbove(rank)
		if err != nil {
			return nil, errors.Join(err, turnstile.Close())
		}
		if above < 0 {
			held, err := p.gather(cut, n, wait)
			return held, errors.Join(err, turnstile.Close())
		}
		if err := turnstile.Close(); err != nil {
			return nil, fmt.Errorf("let the %s seats' turnstile go: %w", p.What, err)
		}
		wait()
		if err := p.awaitLaneEmpty(cut, above); err != nil {
			return nil, err
		}
	}
}

// Waiting reports whether a taker of rank waits for seats right now: whether
// its rank's lane is held. It probes with a lock it lets go at once.
func (p Pool) Waiting(rank int) (bool, error) {
	f, err := p.lock(p.lanePath(rank), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close the %s seats' lane %s: %w", p.What, p.lanePath(rank), err)
	}
	return false, nil
}

// awaitLaneEmpty waits, on the kernel's lock, until no taker waits at rank:
// every taker that waits holds its rank's lane shared, so an exclusive hold
// of it is granted only once the last has its seats or gave up. A cut ends the
// wait with ErrCut.
func (p Pool) awaitLaneEmpty(cut <-chan struct{}, rank int) error {
	empty, err := p.lockUntilCut(cut, p.lanePath(rank))
	if err != nil {
		return err
	}
	if err := empty.Close(); err != nil {
		return fmt.Errorf("close the %s seats' lane %s: %w", p.What, p.lanePath(rank), err)
	}
	return nil
}

// gather takes n seats one at a time; on any failure it gives back what it
// already took, a cut included.
func (p Pool) gather(cut <-chan struct{}, n int, wait func()) (Held, error) {
	held := make(Held, 0, n)
	for range n {
		f, _, err := p.Take(cut, func(int) { wait() })
		if err != nil {
			return nil, errors.Join(err, held.Release())
		}
		held = append(held, f)
	}
	return held, nil
}

// TryTake holds seat i if it is free right now, answering its open lock file
// (which the caller closes to give it back), or nil when another holder has
// it. It never waits.
func (p Pool) TryTake(i int) (*os.File, error) {
	f, err := p.Open(i)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return f, nil
	}
	closeErr := f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		if closeErr != nil {
			return nil, fmt.Errorf("close the held %s seat %s: %w", p.What, p.Path(i), closeErr)
		}
		return nil, nil
	}
	return nil, errors.Join(fmt.Errorf("lock the %s seat %s: %w", p.What, p.Path(i), err), closeErr)
}

// TryTurnstile holds the pool's turnstile if nobody holds it right now,
// answering its open lock file, or nil when a taker is gathering. While it is
// held no taker of the pool can begin to gather: every TakeN waits for it.
func (p Pool) TryTurnstile() (*os.File, error) {
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("make the %s seats directory: %w", p.What, err)
	}
	f, err := p.lock(p.turnstilePath(), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return f, err
}

// AwaitTurnstile waits for the pool's turnstile, for a gather under way to end.
func (p Pool) AwaitTurnstile() <-chan Locked {
	return p.awaitMade(p.turnstilePath())
}

// AwaitExclusive waits for the lock <Dir>/<Prefix>.<name>: a role one process on
// the host plays at a time, handed to the next waiter when its holder exits.
func (p Pool) AwaitExclusive(name string) <-chan Locked {
	return p.awaitMade(filepath.Join(p.Dir, p.Prefix+"."+name))
}

// Held reports whether seat i is held right now, by any taker on the host. It
// probes with a lock it lets go at once, so it never holds the seat itself.
func (p Pool) Held(i int) (bool, error) {
	f, err := p.TryTake(i)
	if err != nil || f == nil {
		return f == nil && err == nil, err
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("let the probed %s seat %s go: %w", p.What, p.Path(i), err)
	}
	return false, nil
}
