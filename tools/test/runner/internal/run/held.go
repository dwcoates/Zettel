package run

import (
	"sync"
	"time"
)

// Held is a Log whose lines are kept back until they are wanted: what a run
// says of units that may never run (cli's two-phase runs).
type Held struct {
	// Log takes the lines.
	Log *Log
	mu  sync.Mutex
	// chunks are the writes so far, in order, over both streams.
	chunks []heldChunk
}

type heldChunk struct {
	err  bool
	data []byte
}

// heldStream is one of a held log's two streams.
type heldStream struct {
	h   *Held
	err bool
}

func (s heldStream) Write(p []byte) (int, error) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	s.h.chunks = append(s.h.chunks, heldChunk{err: s.err, data: append([]byte(nil), p...)})
	return len(p), nil
}

// NewHeld is an empty held log stamping its lines from now, so a line kept
// back still says when it was said.
func NewHeld(now func() time.Time) *Held {
	h := &Held{}
	h.Log = &Log{Out: heldStream{h: h}, Err: heldStream{h: h, err: true}, Now: now}
	return h
}

// Release writes the lines kept so far to L, in one piece and in their order,
// each to the stream it was written to. Whoever writes to the held log has
// finished.
func (h *Held) Release(l *Log) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range h.chunks {
		if c.err {
			l.Err.Write(c.data)
		} else {
			l.Out.Write(c.data)
		}
	}
	h.chunks = nil
}
