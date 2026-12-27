package run

import (
	"fmt"
	"io"
	"sync"
	"time"

	"zettel/testrun/runline"
)

// Log is the runner's ONE logging path: progress to Out, errors to Err, every
// line prefixed and stamped with the wall time it was written
// (tools/test/runner/runline). Nothing in this module prints any other way.
//
// A RUN'S LOG HAS ONE WRITER FOR BOTH (life.CutLog), because the place of its
// lines is read: the merge gate reads a unit's block as open until the line
// that closes it, and takes a line outside every block by what follows it
// (src/daemon/internal/merge). Two streams are copied apart, so neither keeps its
// place among the other's lines.
type Log struct {
	mu  sync.Mutex
	Out io.Writer
	Err io.Writer
	// Now is the clock every line is stamped from.
	Now func() time.Time
}

// Infof prints one progress line.
func (l *Log) Infof(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.Out, l.line(infoRecord(format, args...)))
}

// Errorf prints one error line.
func (l *Log) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.Err, l.line(errorRecord(format, args...)))
}

// Text is a line of the runner's own, stamped now, for the caller to put into
// a unit's output, which the unit's block prints.
func (l *Log) Text(format string, args ...any) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.line(infoRecord(format, args...))
}

// Block prints an ended unit's whole output between the record that opens it
// and the record that closes it (its verdict, or that the run was stopped
// under it), all in one write: no other line is ever inside it, and its
// closing line always follows it.
func (l *Log) Block(opening Record, data []byte, closing Record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	block := append([]byte(l.line(opening)), data...)
	if n := len(data); n > 0 && data[n-1] != '\n' {
		block = append(block, '\n')
	}
	block = append(block, l.line(closing)...)
	l.Out.Write(block)
}

// Record is one line the runner has to say, not yet written: the Log stamps it
// as it writes it.
type Record struct{ message string }

// infoRecord and errorRecord are the two shapes of a line the runner prints.
func infoRecord(format string, args ...any) Record {
	return Record{message: fmt.Sprintf(format, args...)}
}

func errorRecord(format string, args ...any) Record {
	return infoRecord("ERROR: %s", fmt.Sprintf(format, args...))
}

// line is the one place a record becomes a line, stamped. The caller holds
// l.mu, so the stamps of the lines it writes never run backwards among
// themselves.
func (l *Log) line(r Record) string { return runline.Format(l.Now(), r.message) }
