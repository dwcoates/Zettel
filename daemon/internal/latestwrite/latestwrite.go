// Package latestwrite writes the latest value of each workspace off its callers'
// goroutines.
//
// A DURABLE WRITE A HOT PATH MAKES ONLY FOR A LATER PROCESS IS NEVER WAITED
// ON. The roster tells its last turn results and status change instants to
// the state database, which has ONE connection (wsm/conn.go), and it told
// them in its combined commit's report, which every roster caller waits for:
// a session watcher handing its view edges over, the rollout's adoptions, the
// roster mirror. On 2026-11-15 a successor's adoption burst queued 37
// operations on that connection, the report's SetStatusChangedAt waited
// behind them, and a session watcher's view delivery held
// `sessionwatcher.views` past the lockwatch threshold
// (`daemon.lockwatch.stall`, held 7s, 1501 goroutines). What the write keeps
// is read only by a daemon that did not see the change (a successor, a
// restart), so nothing this daemon does waits for it.
//
// A Writer therefore takes a value at once and writes it on its own
// goroutine. A key written again before its write ran is written ONCE, with
// its values merged (the caller's merge: the later instant, the newer
// result), so a burst costs one write per key however many changes it holds. A
// store that takes many keys in one transaction is written through NewTogether,
// where a burst over many keys is one write as well.
//
// A HELD VALUE IS ITS WORKSPACE'S WORK IN FLIGHT (inflight), counted from the
// Submit that first holds it until its write returns, so the test barrier
// never answers idle over a value still to be written: a write may publish a
// view (a roster row's title), and a push nobody counted would slip past an
// assertion that none follows.
//
// CLOSE WRITES EVERYTHING HELD before it returns, and once more what failed, so
// an orderly exit closes the Writer before the state database and loses nothing
// the store will take. A value submitted
// after Close is written on its caller's goroutine: the Writer's lifetime has
// ended, and the write is still made, in order after every held one.
package latestwrite

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"zettel/daemon/internal/inflight"
)

// Writer writes the latest value of each key, a workspace's id, on a goroutine
// of its own.
type Writer[K ~string, V any] struct {
	// write writes a value of each key it is given, and answers each one it
	// could not write with why.
	write func(map[K]V) map[K]error
	// alone gives write one key at a time, so none waits for another's.
	alone bool
	merge func(held, next V) V

	mu sync.Mutex
	// pending holds each key's value not yet taken for writing, and order the
	// keys in the order they were first held, so writes follow submission.
	pending map[K]held[V]
	order   []K
	// writing holds the values taken for writing whose write has not returned.
	writing map[K]held[V]
	// failed holds each key's value whose write failed, until a later value
	// takes it up or a Flush writes it again.
	failed map[K]held[V]
	// closing is set by Close; closed once the loop has written everything
	// held, after which Submit writes on its caller.
	closing bool
	closed  bool
	// closedWrites is held through each write made after Close.
	closedWrites sync.Mutex
	// wake carries one word: something is held. stop is closed by Close.
	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

// held is one key's value not yet written, the end of its count as its
// workspace's work in flight, and how its write ends.
type held[V any] struct {
	value   V
	end     func()
	outcome *outcome
}

// outcome is how one write ended: err is set before written is closed.
type outcome struct {
	written chan struct{}
	err     error
}

// New starts a Writer that writes each key's value with WRITE, and merges a
// value submitted for a key already held with MERGE (held, then the new one).
// WRITE owns its failures: it records them through its owner's log, and answers
// them so that Flush can.
func New[K ~string, V any](write func(K, V) error, merge func(held, next V) V) *Writer[K, V] {
	return start(true, func(values map[K]V) map[K]error {
		failed := make(map[K]error)
		for key, v := range values {
			if err := write(key, v); err != nil {
				failed[key] = err
			}
		}
		return failed
	}, merge)
}

// NewTogether is New for a store that takes many keys' values in one
// transaction: WRITE is handed every value held when it is called, and answers
// each key it could not write with why, a key it does not name being written.
// WRITE may not keep the map.
func NewTogether[K ~string, V any](write func(map[K]V) map[K]error, merge func(held, next V) V) *Writer[K, V] {
	return start(false, write, merge)
}

// start starts a Writer of WRITE, which is given one key at a time when ALONE.
func start[K ~string, V any](alone bool, write func(map[K]V) map[K]error, merge func(held, next V) V) *Writer[K, V] {
	w := &Writer[K, V]{
		write:   write,
		alone:   alone,
		merge:   merge,
		pending: make(map[K]held[V]),
		writing: make(map[K]held[V]),
		failed:  make(map[K]held[V]),
		wake:    make(chan struct{}, 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	inflight.Standing(w.run)
	return w
}

// Submit holds V as KEY's value to write, merged with one already held or with
// one whose write failed, and returns at once. After Close it writes V on the
// caller's goroutine.
func (w *Writer[K, V]) Submit(key K, v V) {
	w.SubmitAll(map[K]V{key: v})
}

// SubmitAll is Submit of every value of VALUES at once, in no order among them:
// the writes that follow find all of them held, so a Writer that writes
// together writes them in one.
func (w *Writer[K, V]) SubmitAll(values map[K]V) {
	if len(values) == 0 {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.writeClosed(values)
		return
	}
	for key, v := range values {
		w.hold(key, v)
	}
	w.mu.Unlock()
	w.awaken()
}

// writeClosed writes VALUES on the caller of a submit after Close, one submit
// at a time. A failure stands for a later Flush to answer.
func (w *Writer[K, V]) writeClosed(values map[K]V) {
	w.closedWrites.Lock()
	defer w.closedWrites.Unlock()
	errs := w.write(values)
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, v := range values {
		delete(w.failed, key)
		if err := errs[key]; err != nil {
			made := &outcome{written: make(chan struct{}), err: err}
			close(made.written)
			w.failed[key] = held[V]{value: v, outcome: made}
		}
	}
}

// Forget drops KEY's value whose write failed, so nothing writes it again.
//
// IT IS FOR A CALLER THAT TAKES UP THE RIGHT TO WRITE KEY: a value it failed to
// write when it last held that right is older than what others wrote since.
func (w *Writer[K, V]) Forget(key K) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.failed, key)
}

// hold makes V, merged with what KEY holds or last failed to write, KEY's value
// to write, and answers the write it waits for. The caller holds mu, and wakes
// the loop after.
func (w *Writer[K, V]) hold(key K, v V) *outcome {
	if unwritten, failed := w.failed[key]; failed {
		v = w.merge(unwritten.value, v)
		delete(w.failed, key)
	}
	if standing, ok := w.pending[key]; ok {
		standing.value = w.merge(standing.value, v)
		w.pending[key] = standing
		return standing.outcome
	}
	fresh := held[V]{value: v, end: inflight.ForWorkspace(string(key)).Begin(), outcome: &outcome{written: make(chan struct{})}}
	w.pending[key] = fresh
	w.order = append(w.order, key)
	return fresh.outcome
}

// awaken wakes the loop to write what is held.
func (w *Writer[K, V]) awaken() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Flush returns once every value submitted for KEY before it has been written.
// It answers WRITE's error when the last of them could not be, and CTX's when
// CTX ends first: the value is written all the same then. A value whose write
// had failed before is written again by it. One submitted meanwhile is not
// waited for, unless it merged into one that is.
//
// IT IS FOR A CALLER ABOUT TO GIVE UP THE RIGHT TO WRITE KEY, whose held value
// would otherwise reach the store after the next writer's. It waits for the
// writes held ahead of KEY's as well, and for those made in one write with it.
func (w *Writer[K, V]) Flush(ctx context.Context, key K) error {
	w.mu.Lock()
	last := w.lastWrite(key)
	w.mu.Unlock()
	if last == nil {
		return nil
	}
	w.awaken()
	select {
	case <-last.written:
		if last.err != nil {
			return fmt.Errorf("latestwrite: write the value of %q: %w", string(key), last.err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("latestwrite: await the write of %q: %w", string(key), ctx.Err())
	}
}

// lastWrite is the last write to come of KEY, nil when none is. The caller
// holds mu.
func (w *Writer[K, V]) lastWrite(key K) *outcome {
	if unwritten, failed := w.failed[key]; failed {
		// NOTHING WRITES IT AGAIN ONCE THE WRITER IS CLOSED, so its failure is
		// what stands.
		if w.closed {
			return unwritten.outcome
		}
		delete(w.failed, key)
		return w.hold(key, unwritten.value)
	}
	// A KEY BOTH BEING WRITTEN AND HELD is written again last.
	if standing, ok := w.pending[key]; ok {
		return standing.outcome
	}
	if taken, ok := w.writing[key]; ok {
		return taken.outcome
	}
	return nil
}

// Close writes every value held, those whose write failed among them, ends the Writer's goroutine, and returns
// once both are done. A second Close returns once the first has.
func (w *Writer[K, V]) Close() {
	w.mu.Lock()
	if !w.closing {
		w.closing = true
		close(w.stop)
	}
	w.mu.Unlock()
	<-w.done
}

// run writes what is held each time it is woken, until Close: it then writes
// what is still held and marks the Writer closed in the same hold that found
// nothing left, so no value is written by a caller while a held one is not.
func (w *Writer[K, V]) run() {
	defer close(w.done)
	for {
		select {
		case <-w.wake:
			w.writeHeld(false)
		case <-w.stop:
			w.writeHeld(false)
			w.holdFailed()
			w.writeHeld(true)
			return
		}
	}
}

// writeHeld writes every value held, taking them in batches until none is
// left; when FINAL, the Writer is closed in the hold that found none.
func (w *Writer[K, V]) writeHeld(final bool) {
	for {
		w.mu.Lock()
		if len(w.order) == 0 {
			if final {
				w.closed = true
			}
			w.mu.Unlock()
			return
		}
		order, pending := w.order, w.pending
		w.order, w.pending, w.writing = nil, make(map[K]held[V]), pending
		w.mu.Unlock()
		size := len(order)
		if w.alone {
			size = 1
		}
		for keys := range slices.Chunk(order, size) {
			w.writeTaken(keys, pending)
		}
	}
}

// writeTaken makes the one write of KEYS, whose values TAKEN holds, and tells
// each key's waiters how it ended.
func (w *Writer[K, V]) writeTaken(keys []K, taken map[K]held[V]) {
	values := make(map[K]V, len(keys))
	for _, key := range keys {
		values[key] = taken[key].value
	}
	errs := w.write(values)
	ended := make([]held[V], len(keys))
	w.mu.Lock()
	for i, key := range keys {
		ended[i] = taken[key]
		ended[i].outcome.err = errs[key]
		delete(taken, key)
		if errs[key] != nil {
			w.keepUnwritten(key, ended[i])
		}
	}
	w.mu.Unlock()
	for _, h := range ended {
		close(h.outcome.written)
		h.end()
	}
}

// holdFailed holds every value whose write failed, to be written once more.
func (w *Writer[K, V]) holdFailed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, unwritten := range w.failed {
		delete(w.failed, key)
		w.hold(key, unwritten.value)
	}
}

// keepUnwritten keeps TAKEN, KEY's value whose write failed, for the next write of
// KEY: under one already held, which came after it. The caller holds mu.
func (w *Writer[K, V]) keepUnwritten(key K, taken held[V]) {
	if standing, ok := w.pending[key]; ok {
		standing.value = w.merge(taken.value, standing.value)
		w.pending[key] = standing
		return
	}
	w.failed[key] = taken
}
