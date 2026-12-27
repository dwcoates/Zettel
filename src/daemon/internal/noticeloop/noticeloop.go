// Package noticeloop is the one ORDERED, NON-BLOCKING delivery loop every
// notifier of an agent shares (mergenotice, workspacenotice): a reporter
// appends an item and never waits; one loop delivers items in the order they
// were reported; and when the loop's context ends it still delivers every item
// already reported before it returns, so nothing reported before the daemon's
// exit is lost to it. An item reported after the loop has finished is handed
// to the notifier's untold callback, never silently dropped.
package noticeloop

import (
	"context"
	"slices"
	"sync"
)

// Loop is one notifier's pending items and the loop that delivers them.
type Loop[T any] struct {
	mu      sync.Mutex
	pending []T
	stopped bool
	wake    chan struct{}
	untold  func(T)
}

// New builds a loop. UNTOLD receives each item reported after Run returned.
func New[T any](untold func(T)) *Loop[T] {
	return &Loop[T]{wake: make(chan struct{}, 1), untold: untold}
}

// Report appends ITEM for the loop and never blocks.
func (l *Loop[T]) Report(item T) {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		l.untold(item)
		return
	}
	l.pending = append(l.pending, item)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Waiting reports whether an item MATCH picks is reported and not yet handed to
// a delivery: from inside a delivery, whether another one follows it.
func (l *Loop[T]) Waiting(match func(T) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.pending, match)
}

// Run calls DELIVER on every reported item, in order, until ctx ends, then
// on every item still pending, and returns. Deliveries run under a context
// that ctx's end does not cancel, since ending is the signal to stop taking
// new work, never to drop what was reported.
func (l *Loop[T]) Run(ctx context.Context, deliver func(context.Context, T)) {
	deliveries := context.WithoutCancel(ctx)
	for {
		for item, ok := l.next(false); ok; item, ok = l.next(false) {
			deliver(deliveries, item)
		}
		select {
		case <-ctx.Done():
			for item, ok := l.next(true); ok; item, ok = l.next(true) {
				deliver(deliveries, item)
			}
			return
		case <-l.wake:
		}
	}
}

// next takes the oldest pending item, one at a time, so what is pending during a
// delivery is exactly what follows it (Waiting). LAST marks the loop stopped when
// nothing is pending, under the lock that found nothing, so no item slips between
// the last take and the mark.
func (l *Loop[T]) next(last bool) (T, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var item T
	if len(l.pending) == 0 {
		l.stopped = last
		return item, false
	}
	item, l.pending = l.pending[0], l.pending[1:]
	return item, true
}
