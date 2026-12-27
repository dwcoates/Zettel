package run

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// stampedAt is a fixed clock, and stamp its reading as a line carries it.
func stampedAt() time.Time {
	return time.Date(2026, 12, 26, 3, 55, 39, 7_000_000, time.FixedZone("EDT", -4*3600))
}

const stamp = "2026-12-26T03:55:39.007-04:00"

// newLog is a Log over two buffers.
func newLog() (*Log, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return &Log{Out: out, Err: errOut, Now: stampedAt}, out, errOut
}

func TestLogPrintsEachLineToItsWriter(t *testing.T) {
	tests := []struct {
		name    string
		print   func(l *Log)
		wantOut string
		wantErr string
	}{
		{name: "progress", print: func(l *Log) { l.Infof("%s: starting", "a") }, wantOut: "[zettel-tests] " + stamp + " a: starting\n"},
		{name: "an error", print: func(l *Log) { l.Errorf("100%% of %d", 3) }, wantErr: "[zettel-tests] " + stamp + " ERROR: 100% of 3\n"},
		{name: "a block ending in a newline", print: func(l *Log) { l.Block(infoRecord("open"), []byte("x\n"), infoRecord("shut")) }, wantOut: "[zettel-tests] " + stamp + " open\nx\n[zettel-tests] " + stamp + " shut\n"},
		{name: "a block whose last line is unended", print: func(l *Log) { l.Block(infoRecord("open"), []byte("x"), infoRecord("shut")) }, wantOut: "[zettel-tests] " + stamp + " open\nx\n[zettel-tests] " + stamp + " shut\n"},
		{name: "an empty block", print: func(l *Log) { l.Block(infoRecord("open"), nil, errorRecord("shut")) }, wantOut: "[zettel-tests] " + stamp + " open\n[zettel-tests] " + stamp + " ERROR: shut\n"},
		{name: "a line for a unit's output", print: func(l *Log) { io.WriteString(l.Out, l.Text("unit %s", "u")) }, wantOut: "[zettel-tests] " + stamp + " unit u\n"},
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
	l := &Log{Out: w, Err: w, Now: stampedAt}

	// Act
	l.Block(infoRecord("open"), []byte("x"), infoRecord("shut"))

	// Assert
	if w.writes != 1 {
		t.Fatalf("Block() wrote %d times, want one write no other line can be inside", w.writes)
	}
}
