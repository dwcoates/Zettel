// Package edgegate says when every change already stored has also been told.
//
// A change is stored first and told just after, so whoever reads the store in
// between sees a change whose edge no observer holds yet. A writer holds the gate
// from before its write until its edge is reported, and a reader that waits on the
// gate AFTER its read knows that the edge of every change it read is reported.
package edgegate

import "sync"

// Gate is one source of edges. The zero value is ready.
type Gate struct{ mu sync.RWMutex }

// Telling marks a change as under way. Call it before the write, and call its
// answer once the change is reported, or once the write is known to have made
// none. Telling never nests: a writer holds a gate once.
func (g *Gate) Telling() (told func()) {
	g.mu.RLock()
	return g.mu.RUnlock
}

// Settle returns once every change under way as it is called was told.
func (g *Gate) Settle() {
	g.mu.Lock()
	defer g.mu.Unlock()
}
