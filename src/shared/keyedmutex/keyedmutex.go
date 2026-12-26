// Package keyedmutex holds one mutex per key, minted on first ask, for work
// that must run one at a time per workspace, per repository, or per any other
// key, while different keys run side by side.
//
// Every per-key lock in the daemon is a Set, so each one mints, keeps and
// answers its locks the same way: a lock is never removed, because dropping
// one while a waiter is behind it would hand the next caller a lock nobody
// else is waiting on, and the two would run at once.
package keyedmutex

import (
	"context"
	"maps"
	"slices"
	"sync"

	"zettel/daemon/internal/inflight"
)

// Set is one mutex per key. Its zero value is ready to use, and it must not
// be copied after first use.
type Set[K comparable] struct {
	mu    sync.Mutex
	locks map[K]*sync.Mutex
}

// For answers KEY's mutex, minting it on first ask, so every caller naming
// the same key serializes on the same mutex.
func (s *Set[K]) For(key K) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = map[K]*sync.Mutex{}
	}
	lock, ok := s.locks[key]
	if !ok {
		lock = &sync.Mutex{}
		s.locks[key] = lock
	}
	return lock
}

// Keys answers every key a caller has named so far, in no order. A caller that
// keeps new work from starting and then takes each one's mutex has waited for all
// the work that had it.
func (s *Set[K]) Keys() []K {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.locks))
}

// Lock takes KEY's mutex and answers its release.
func (s *Set[K]) Lock(key K) func() {
	lock := s.For(key)
	lock.Lock()
	return lock.Unlock
}

// TryLock is Lock for a caller that must not wait: it answers false, holding
// nothing, when the mutex is held.
func (s *Set[K]) TryLock(key K) (release func(), held bool) {
	lock := s.For(key)
	if !lock.TryLock() {
		return nil, false
	}
	return lock.Unlock, true
}

// LockContext is Lock for a caller that may leave: it answers false, holding
// nothing, once CTX ends before the mutex is free. A mutex cannot be waited for
// with a context, so a wait CTX ends leaves its place in line, and what it is
// handed then is given back at once.
func (s *Set[K]) LockContext(ctx context.Context, key K) (release func(), held bool) {
	lock := s.For(key)
	if lock.TryLock() {
		return lock.Unlock, true
	}
	taken := make(chan struct{})
	inflight.Go(func() {
		lock.Lock()
		close(taken)
	})
	select {
	case <-taken:
		return lock.Unlock, true
	case <-ctx.Done():
		inflight.Go(func() {
			<-taken
			lock.Unlock()
		})
		return nil, false
	}
}
