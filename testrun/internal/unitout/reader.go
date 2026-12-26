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

// tailLines keeps the last lines of a unit's output, which hold why it ended.
type tailLines []string

// keptTail is how many lines a tailLines keeps.
const keptTail = 400

func (t *tailLines) add(line string) {
	*t = append(*t, line)
	if len(*t) > 2*keptTail {
		*t = append((*t)[:0], (*t)[len(*t)-keptTail:]...)
	}
}
