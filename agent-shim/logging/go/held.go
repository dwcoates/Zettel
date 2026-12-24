package logging

// held.go -- A WRITER THAT HOLDS SOMETHING BACK FROM ITS FILE, and the two
// moments the file's own lock must decide for it.
//
// A count of repeated records (package repeats) is written some time after the
// records it counts. If the file rolled or closed at that same moment, a
// writer with a lock of its own could take the count, find the file closed,
// and lose it. So the file's lock orders the two: a held record is taken from
// its writer and written under one lock, and what is still held when the file
// is let go of is written to it first.

import (
	"fmt"
	"io"
)

// CloseReporting closes FILE, PROGRAM's own log, whose logger is gone with it:
// a close that fails, the last counts it refused included, is said on TERMINAL,
// the only place left to say it.
func CloseReporting(terminal io.Writer, program string, file io.Closer) {
	if err := file.Close(); err != nil {
		fmt.Fprintf(terminal, "%s: closing the log failed: %v\n", program, err)
	}
}

// HeldSink is a sink whose writer may hold records back from it: a
// RotatingFile, or a RotatingPair.
type HeldSink interface {
	io.Writer
	// BeforeRelease sets what writes the held records, called under the
	// sink's lock before each roll and before Close, with the file about to
	// be let go of. It must not write to the sink itself.
	BeforeRelease(write func(io.Writer) error)
	// WriteHeld writes the record that record answers, taken under the sink's
	// lock; nil writes nothing.
	WriteHeld(record func() []byte) (int, error)
}

// BeforeRelease implements HeldSink. It is set once, by the file's one writer,
// before its first write.
func (r *RotatingFile) BeforeRelease(write func(io.Writer) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.release != nil {
		panic(fmt.Sprintf("rotating log %q: two writers hold records back from it", r.path))
	}
	r.release = write
}

// WriteHeld implements HeldSink.
func (r *RotatingFile) WriteHeld(record func() []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := record()
	if p == nil {
		return 0, nil
	}
	return r.writeLocked(p)
}

// releaseLocked writes what the writer still holds into the current file.
func (r *RotatingFile) releaseLocked() error {
	if r.release == nil {
		return nil
	}
	if err := r.release(writerFunc(r.appendLocked)); err != nil {
		return fmt.Errorf("rotating log %q: write what was held back from it: %w", r.path, err)
	}
	return nil
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// WriteHeld writes the record that record answers to SINK: under SINK's own
// lock when it is a HeldSink, and at once when it is any other writer, which
// nothing rolls or closes. A sink that takes only part of it is an error.
func WriteHeld(sink io.Writer, record func() []byte) error {
	var n, size int
	var err error
	sized := func() []byte {
		p := record()
		size = len(p)
		return p
	}
	if held, ok := sink.(HeldSink); ok {
		n, err = held.WriteHeld(sized)
	} else if p := sized(); p != nil {
		n, err = sink.Write(p)
	}
	if err == nil && n < size {
		return io.ErrShortWrite
	}
	return err
}

// BeforeRelease sets what writes the records held back from SINK, when it is a
// HeldSink; no other writer is ever rolled or closed.
func BeforeRelease(sink io.Writer, write func(io.Writer) error) {
	if held, ok := sink.(HeldSink); ok {
		held.BeforeRelease(write)
	}
}
