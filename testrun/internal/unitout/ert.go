package unitout

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ertResultLine is an ERT batch result line: its outcome word, name, seconds
// and, for an unexpected one, where the test is defined
// ("   FAILED  3/13  zettel-test-x (0.000231 sec) at test-x.el:12").
var ertResultLine = regexp.MustCompile(`^\s*(passed|skipped|FAILED|ABORTED|QUIT|PASSED)\s+\d+/\d+\s+(\S+)\s+\(([0-9.]+) sec\)`)

// ertOutcomes maps an ERT result word to its outcome; an upper-case word is a
// result the test did not expect.
var ertOutcomes = map[string]string{"passed": Pass, "skipped": Skip, "FAILED": Fail, "ABORTED": Fail, "QUIT": Fail, "PASSED": Fail}

// ertReader reads an ERT batch run. The driver runs one test at a time, so
// everything from a test's start stamp to its result line is that test's.
type ertReader struct {
	suite  string
	starts map[string]time.Time
	err    error
	tests  []Test
	// open is the running test, "" between tests.
	open     string
	segment  []string
	fileless int
	tail     tailLines
	spent    budget
}

// NewERTReader reads a batch of SUITE.
func NewERTReader(suite string) Reader {
	return &ertReader{suite: suite, starts: map[string]time.Time{}}
}

// ParseERT reads every test result line of an ERT batch run, its Start from
// the StartMarker lines the driver wrote, a failed one's own failure, and its
// File from the ItemMarker line that follows it: the driver runs the batch's
// files one at a time and ends each with that line (testrun/ert/driver.el). A
// result no ItemMarker line follows is of a file that never ended, and names
// no file. A test with no result when a run that did not pass ended is failed
// and cut off.
func ParseERT(suite string, out []byte, passed bool) ([]Test, error) {
	return read(NewERTReader(suite), out, passed)
}

func (r *ertReader) Line(line string) []Test {
	name, at, ok, err := startOf(line)
	if err != nil {
		r.err = err
		return nil
	}
	if ok {
		r.starts[name] = at
		// A test that runs ERT tests of its own stamps theirs too.
		if r.open == "" {
			r.open, r.segment = name, nil
		}
		return nil
	}
	r.tail.add(line)
	if rest, ok := strings.CutPrefix(line, ItemMarker+" "); ok {
		file, _, _ := strings.Cut(rest, " ")
		for i := r.fileless; i < len(r.tests); i++ {
			r.tests[i].File = file
		}
		r.fileless = len(r.tests)
		r.open, r.segment = "", nil
		return nil
	}
	m := ertResultLine.FindStringSubmatch(line)
	if m == nil {
		if r.open != "" {
			r.keep(line)
		}
		return nil
	}
	secs, err := strconv.ParseFloat(m[3], 64)
	if err != nil {
		r.err = fmt.Errorf("unitout: unreadable seconds in %q: %w", line, err)
		return nil
	}
	t := Test{Suite: r.suite, Name: m[2], Outcome: ertOutcomes[m[1]], Seconds: secs, Start: r.starts[m[2]]}
	if t.Outcome == Fail {
		t.Failure = r.spent.failure(append([]string{strings.TrimSpace(line)}, condition(r.segment, m[2])...), false)
	}
	r.tests = append(r.tests, t)
	r.open, r.segment = "", nil
	return []Test{t}
}

// keep adds LINE to the open test's segment, which keeps its ends.
func (r *ertReader) keep(line string) {
	r.segment = append(r.segment, line)
	if len(r.segment) > 2*TextBytes {
		r.segment = append(r.segment[:TextBytes/2], r.segment[len(r.segment)-TextBytes/2:]...)
	}
}

// condition is what SEGMENT says of NAME's failed condition, which follows its
// backtrace; the whole segment when it names no condition.
func condition(segment []string, name string) []string {
	if i := slices.Index(segment, "Test "+name+" condition:"); i >= 0 {
		return segment[i:]
	}
	return segment
}

func (r *ertReader) Done(passed bool) ([]Test, error) {
	if r.err != nil {
		return nil, r.err
	}
	if !passed && r.open != "" {
		f := r.spent.failure(append(slices.Clone(r.segment), unitEnded(r.tail)), true)
		r.tests = append(r.tests, Test{Suite: r.suite, Name: r.open, Outcome: Fail, Start: r.starts[r.open], Failure: f})
		r.open = ""
	}
	return r.tests, nil
}
