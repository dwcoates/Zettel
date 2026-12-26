package run

import (
	"fmt"
	"io"
	"sync"

	"zettel/testrun/runline"
)

// Prefix is every line the runner itself prints. The merge gate's parser
// (daemon/internal/merge/testgate.go) reads the suite lines through it.
const Prefix = runline.Prefix

// Log is the runner's ONE logging path: progress to Out, errors to Err, every
// line prefixed. Nothing in this module prints any other way.
//
// A RUN'S LOG HAS ONE WRITER FOR BOTH (life.CutLog), because the place of its
// lines is read: the merge gate reads a unit's block as open until the line
// that closes it, and takes a line outside every block by what follows it
// (daemon/internal/merge). Two streams are copied apart, so neither keeps its
// place among the other's lines.
type Log struct {
	mu  sync.Mutex
	Out io.Writer
	Err io.Writer
}

// Infof prints one progress line.
func (l *Log) Infof(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.Out, infoLine(format, args...))
}

// Errorf prints one error line.
func (l *Log) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.Err, errorLine(format, args...))
}

// Block prints an ended unit's whole output between the line that opens it and
// the line that closes it (its verdict, or that the run was stopped under it),
// all in one write: no other line is ever inside it, and its closing line
// always follows it.
func (l *Log) Block(opening string, data []byte, closing string) {
	block := make([]byte, 0, len(opening)+len(data)+1+len(closing))
	block = append(append(block, opening...), data...)
	if n := len(data); n > 0 && data[n-1] != '\n' {
		block = append(block, '\n')
	}
	block = append(block, closing...)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Out.Write(block)
}

// infoLine and errorLine are the two shapes of a line the runner prints.
func infoLine(format string, args ...any) string {
	return fmt.Sprintf("%s %s\n", Prefix, fmt.Sprintf(format, args...))
}

func errorLine(format string, args ...any) string {
	return infoLine("ERROR: %s", fmt.Sprintf(format, args...))
}
