// Package latebound carries one collaborator to a component built before it.
//
// The daemon's components depend on each other in cycles: a component built
// early is handed a forwarder whose target is built later. A forwarder embeds
// Ref, which is the target once it exists.
package latebound

import "sync"

// Ref is the one collaborator a forwarder carries to a part of the graph built
// after it: bound once that part exists, and read by every call through the
// forwarder. What a call does while it is still unbound is each forwarder's
// own (drop, answer none, refuse, record, or panic).
type Ref[T any] struct {
	mu     sync.RWMutex
	target T
	set    bool
}

// Bind installs the collaborator. The composition calls it once, as soon as
// the collaborator is built.
func (r *Ref[T]) Bind(target T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.target, r.set = target, true
}

// Load answers the collaborator, and false while it is unbound.
func (r *Ref[T]) Load() (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.target, r.set
}
