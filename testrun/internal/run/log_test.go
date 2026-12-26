package run

import (
	"bytes"
	"testing"
)

// newLog is a Log over two buffers.
func newLog() (*Log, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return &Log{Out: out, Err: errOut}, out, errOut
}

func TestLogPrintsEachLineToItsWriter(t *testing.T) {
	tests := []struct {
		name    string
		print   func(l *Log)
		wantOut string
		wantErr string
	}{
		{name: "progress", print: func(l *Log) { l.Infof("%s: starting", "a") }, wantOut: "[zettel-tests] a: starting\n"},
		{name: "an error", print: func(l *Log) { l.Errorf("100%% of %d", 3) }, wantErr: "[zettel-tests] ERROR: 100% of 3\n"},
		{name: "a block ending in a newline", print: func(l *Log) { l.Block("open\n", []byte("x\n"), "shut\n") }, wantOut: "open\nx\nshut\n"},
		{name: "a block whose last line is unended", print: func(l *Log) { l.Block("open\n", []byte("x"), "shut\n") }, wantOut: "open\nx\nshut\n"},
		{name: "an empty block", print: func(l *Log) { l.Block("open\n", nil, "shut\n") }, wantOut: "open\nshut\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l, out, errOut := newLog()

			// Act
			tt.print(l)

			// Assert
			if out.String() != tt.wantOut || errOut.String() != tt.wantErr {
				t.Fatalf("stdout %q, stderr %q; want %q and %q", out, errOut, tt.wantOut, tt.wantErr)
			}
		})
	}
}

// countingWriter counts the writes it takes.
type countingWriter struct{ writes int }

func (w *countingWriter) Write(p []byte) (int, error) { w.writes++; return len(p), nil }

func TestLogBlockIsOneWrite(t *testing.T) {
	// Arrange
	w := &countingWriter{}
	l := &Log{Out: w, Err: w}

	// Act
	l.Block("open\n", []byte("x"), "shut\n")

	// Assert
	if w.writes != 1 {
		t.Fatalf("Block() wrote %d times, want one write no other line can be inside", w.writes)
	}
}
