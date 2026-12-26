package unitout

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The lines items-reporter.mjs writes on the unit's output: one as a test
// starts, one as it ends, and one once every test of the run has ended.
const (
	VitestBeginMarker = "TESTRUN-VITEST-BEGIN "
	VitestEndMarker   = "TESTRUN-VITEST-END "
	VitestDoneMarker  = "TESTRUN-VITEST-DONE "
)

// vitestTest is what a marker line says of one test.
type vitestTest struct {
	File    string  `json:"file"`
	Name    string  `json:"name"`
	State   string  `json:"state"`
	Seconds float64 `json:"seconds"`
	// Start is the unix seconds the test started at; absent for a test that
	// never ran (skipped, todo).
	Start float64 `json:"start"`
	// Failure is what the test's errors said, for a failed test.
	Failure string `json:"failure"`
}

// vitestOutcomes maps a vitest task state to its outcome.
var vitestOutcomes = map[string]string{"pass": Pass, "fail": Fail, "skip": Skip, "todo": Skip}

// vitestReader reads the reporter's lines off a vitest run.
type vitestReader struct {
	suite, dir string
	err        error
	tests      []Test
	open       []Test
	done       int
	tail       tailLines
	spent      budget
}

// VitestMarkerLine says whether LINE is one of the items reporter's test
// markers.
func VitestMarkerLine(line []byte) bool {
	for _, marker := range []string{VitestBeginMarker, VitestEndMarker, VitestDoneMarker} {
		if strings.HasPrefix(string(line), marker) {
			return true
		}
	}
	return false
}

// NewVitestReader reads a run of SUITE's package in DIR.
func NewVitestReader(suite, dir string) Reader {
	return &vitestReader{suite: suite, dir: dir, done: -1}
}

// ParseVitest reads the reporter's lines of OUT, each test named
// "<file relative to DIR> > <its suites and name>". A run that passed must say
// it ended with as many tests as it reported. A test that started and never
// ended, in a run that did not pass, is failed and cut off.
func ParseVitest(suite, dir string, out []byte, passed bool) ([]Test, error) {
	return read(NewVitestReader(suite, dir), out, passed)
}

func (r *vitestReader) Line(line string) []Test {
	r.tail.add(line)
	if rest, ok := strings.CutPrefix(line, VitestDoneMarker); ok {
		n, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			r.err = fmt.Errorf("unitout: unreadable reporter line %q: %w", line, err)
			return nil
		}
		r.done = n
		return nil
	}
	begun, isBegin := strings.CutPrefix(line, VitestBeginMarker)
	ended, isEnd := strings.CutPrefix(line, VitestEndMarker)
	switch {
	case isBegin:
		if t, ok := r.parse(begun, false); ok {
			r.open = append(r.open, t)
		}
	case isEnd:
		if t, ok := r.parse(ended, true); ok {
			r.open = slices.DeleteFunc(r.open, func(o Test) bool { return o.Name == t.Name })
			r.tests = append(r.tests, t)
			return []Test{t}
		}
	}
	return nil
}

// parse reads one marker line's test; an unreadable one is kept as the run's
// error.
func (r *vitestReader) parse(body string, ended bool) (Test, bool) {
	var raw vitestTest
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		r.err = fmt.Errorf("unitout: unreadable reporter line %q: %w", body, err)
		return Test{}, false
	}
	outcome, ok := vitestOutcomes[raw.State]
	if ended && (!ok || raw.Seconds < 0) {
		r.err = fmt.Errorf("unitout: the reporter holds %q in state %q taking %v seconds", raw.Name, raw.State, raw.Seconds)
		return Test{}, false
	}
	file := strings.TrimPrefix(strings.TrimPrefix(raw.File, r.dir), "/")
	var start time.Time
	if raw.Start > 0 {
		// To the microsecond: vitest's own start is in milliseconds, and a
		// float's nanoseconds of a unix instant are not exact.
		start = time.UnixMicro(int64(math.Round(raw.Start * 1e6)))
	}
	t := Test{Suite: r.suite, Name: file + " > " + raw.Name, Outcome: outcome, File: file, Seconds: raw.Seconds, Start: start}
	if outcome == Fail {
		t.Failure = r.spent.failure(strings.Split(raw.Failure, "\n"), false)
	}
	return t, true
}

func (r *vitestReader) Done(passed bool) ([]Test, error) {
	if r.err != nil {
		return nil, r.err
	}
	if passed && r.done != len(r.tests) {
		return nil, fmt.Errorf("unitout: the run passed, but its reporter says it ended with %d tests (-1: never) and reported %d", r.done, len(r.tests))
	}
	if !passed {
		for _, t := range r.open {
			t.Outcome = Fail
			t.Failure = r.spent.failure([]string{unitEnded(r.tail)}, true)
			r.tests = append(r.tests, t)
		}
		r.open = nil
	}
	return r.tests, nil
}
