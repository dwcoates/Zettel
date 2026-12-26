// Package runline is the ONE spelling of a line the test runner prints on a
// run's log: the prefix, the wall time the line was written, and the message.
// Every reader that needs the message alone, the daemon's included, reads it
// back through this package.
//
// THE READERS LAND BEFORE THE WRITER: a gate's runner is the merged branch's,
// while the daemon reading it is the deployed one, so the runner stamps its
// lines only once a daemon that reads a stamp is deployed.
package runline

import (
	"strings"
	"time"
)

// Prefix opens every line of the runner's own.
const Prefix = "[zettel-tests]"

// StampLayout is a line's wall time: to the millisecond, with its zone.
const StampLayout = "2006-01-02T15:04:05.000Z07:00"

// Format is the line saying message, written at at, newline included.
func Format(at time.Time, message string) string {
	return Prefix + " " + at.Format(StampLayout) + " " + message + "\n"
}

// Message answers what LINE, a whole line of a run's output, says after its
// prefix and stamp, and whether it opens with the prefix.
//
// A LINE MAY CARRY NO STAMP: bin/test-all.sh prints its own prefixed lines
// into the same log, and a tree whose runner does not stamp its lines runs
// that runner, which the daemon still reads.
func Message(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, Prefix+" ")
	if !ok {
		return "", false
	}
	if stamp, message, found := strings.Cut(rest, " "); found {
		if _, err := time.Parse(StampLayout, stamp); err == nil {
			return message, true
		}
	}
	return rest, true
}

// Unstamped is TEXT with every line's stamp removed, for comparing what a
// run said whenever it said it.
func Unstamped(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if message, ok := Message(line); ok {
			lines[i] = Prefix + " " + message
		}
	}
	return strings.Join(lines, "\n")
}
