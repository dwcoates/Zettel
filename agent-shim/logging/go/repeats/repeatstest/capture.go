package repeatstest

import (
	"fmt"
	"io"
	"slices"
	"sync"

	"zettel/logging"
)

// Capture is a log file a test reads: it keeps every line written to it. The
// writer it is given to as its file holds the count of a repeated record back
// for a minute, so reading asks for what is held first, as a roll does: a
// repeat is then always a line of its own, and a test that a thing is said
// once sees it said twice.
//
// Repeats held back together are one line, whatever their number. A test that
// counts them reads, or calls Release, between them.
type Capture struct {
	mu      sync.Mutex
	lines   []string
	release func(io.Writer) error
}

var _ logging.HeldSink = (*Capture)(nil)

// Write implements io.Writer.
func (c *Capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.appendLocked(p)
}

// BeforeRelease implements logging.HeldSink, for the capture's one writer.
func (c *Capture) BeforeRelease(write func(io.Writer) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.release != nil {
		panic("repeatstest: two writers hold records back from one capture")
	}
	c.release = write
}

// WriteHeld implements logging.HeldSink.
func (c *Capture) WriteHeld(record func() []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := record()
	if p == nil {
		return 0, nil
	}
	return c.appendLocked(p)
}

// Release has the writer write what it holds back. The writer goes on folding:
// the next record like one it held is written in full, and repeats of that one
// are held again.
func (c *Capture) Release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked()
}

// Lines answers every line written since the start, or since Reset, with what
// the writer held back among them.
func (c *Capture) Lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked()
	return slices.Clone(c.lines)
}

// Reset forgets every line so far, what the writer held back included.
func (c *Capture) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked()
	c.lines = nil
}

func (c *Capture) releaseLocked() {
	if c.release == nil {
		return
	}
	if err := c.release(appender{c}); err != nil {
		panic(fmt.Sprintf("repeatstest: a writer could not write what it held back: %v", err))
	}
}

func (c *Capture) appendLocked(p []byte) (int, error) {
	c.lines = append(c.lines, string(p))
	return len(p), nil
}

// appender is what a release writes to: the capture's lock is held already.
type appender struct{ c *Capture }

func (a appender) Write(p []byte) (int, error) { return a.c.appendLocked(p) }
