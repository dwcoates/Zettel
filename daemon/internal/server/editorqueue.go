package server

import (
	"sync"

	zettelv1 "zettel/proto/zettel/v1"
)

// addressedPush is one push addressed to a single WatchDaemon stream, and the
// end of its count: the stream calls sent once it has sent it.
type addressedPush struct {
	push *zettelv1.WatchDaemonResponse
	sent func()
}

// editorQueue holds the pushes addressed to one Emacs stream until its loop
// writes them, in the order they were put. IT HAS NO BOUND, so no push is ever
// dropped: a mutation's last progress lost here would leave its operation
// unended in Emacs for good. The stream's end empties it.
type editorQueue struct {
	// ready holds a value whenever pushes wait. A reader that takes it takes
	// one push (take), which gives it back while more wait.
	ready chan struct{}

	mu      sync.Mutex
	waiting []addressedPush
}

func newEditorQueue() *editorQueue { return &editorQueue{ready: make(chan struct{}, 1)} }

// put appends PUSH.
func (q *editorQueue) put(push addressedPush) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiting = append(q.waiting, push)
	q.signalLocked()
}

// take answers the oldest push, false when none waits.
func (q *editorQueue) take() (addressedPush, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		return addressedPush{}, false
	}
	oldest := q.waiting[0]
	q.waiting = q.waiting[1:]
	if len(q.waiting) > 0 {
		q.signalLocked()
	}
	return oldest, true
}

// signalLocked marks that a push waits. The caller holds mu.
func (q *editorQueue) signalLocked() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}
