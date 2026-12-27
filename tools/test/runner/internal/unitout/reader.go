package unitout

import "strings"

// Reader reads one unit's output line by line, as it is written.
type Reader interface {
	// Line reads one line and answers the tests that ended with it.
	Line(line string) []Test
	// Done answers every test of the unit, the ones it was running when it
	// ended included, once every line has been read.
	Done(passed bool) ([]Test, error)
}

// read feeds OUT to R and answers every test of the unit.
func read(r Reader, out []byte, passed bool) ([]Test, error) {
	for line := range strings.SplitSeq(string(out), "\n") {
		r.Line(line)
	}
	return r.Done(passed)
}

// unitEnded is why the unit ended, for a test it cut off: the line of OUT
// saying it panicked, crashed or was killed, else that its process ended.
func unitEnded(lines []string) string {
	for _, line := range lines {
		if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") ||
			strings.Contains(line, "Fatal error: ") || strings.Contains(line, " was KILLED: ") {
			return line
		}
	}
	return "the unit's process ended before this test did"
}

// keepEnds appends LINE to LINES, which past twice a test's bound in lines
// keep only their first and last: a framework states an assertion first and a
// condition last.
func keepEnds(lines []string, line string) []string {
	lines = append(lines, line)
	if len(lines) > 2*TextBytes {
		lines = append(lines[:TextBytes/2], lines[len(lines)-TextBytes/2:]...)
	}
	return lines
}

// keepLast appends LINE to LINES, which past twice N lines keep only their
// last N.
func keepLast(lines []string, line string, n int) []string {
	lines = append(lines, line)
	if len(lines) > 2*n {
		lines = append(lines[:0], lines[len(lines)-n:]...)
	}
	return lines
}

// tailLines keeps the last lines of a unit's output, which hold why it ended.
type tailLines []string

// keptTail is how many lines a tailLines keeps.
const keptTail = 400

func (t *tailLines) add(line string) { *t = keepLast(*t, line, keptTail) }
