package unitout

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

var (
	xctestStart = regexp.MustCompile(`^Test Case '-\[(.+)\]' started\.$`)
	xctestEnd   = regexp.MustCompile(`^Test Case '-\[(.+)\]' (passed|failed|skipped) \(([0-9.]+) seconds\)\.$`)
)

var xctestOutcomes = map[string]string{"passed": Pass, "failed": Fail, "skipped": Skip}

// xctestReader reads an XCTest run, which runs one case at a time, so
// everything between a case's start and end lines is its own.
type xctestReader struct {
	suite   string
	err     error
	tests   []Test
	open    string
	segment []string
	tail    tailLines
	spent   budget
}

// NewXCTestReader reads SUITE's XCTest run.
func NewXCTestReader(suite string) Reader { return &xctestReader{suite: suite} }

// ParseXCTest reads XCTest's report, each case named "Target.Class test". A
// case with no end line when a run that did not pass ended is failed and cut
// off.
func ParseXCTest(suite string, out []byte, passed bool) ([]Test, error) {
	return read(NewXCTestReader(suite), out, passed)
}

func (r *xctestReader) Line(line string) []Test {
	r.tail.add(line)
	if m := xctestStart.FindStringSubmatch(line); m != nil {
		r.open, r.segment = m[1], nil
		return nil
	}
	m := xctestEnd.FindStringSubmatch(line)
	if m == nil {
		if r.open != "" {
			r.segment = append(r.segment, line)
			if len(r.segment) > 2*TextBytes {
				r.segment = append(r.segment[:TextBytes/2], r.segment[len(r.segment)-TextBytes/2:]...)
			}
		}
		return nil
	}
	secs, err := strconv.ParseFloat(m[3], 64)
	if err != nil {
		r.err = fmt.Errorf("unitout: unreadable seconds in %q: %w", line, err)
		return nil
	}
	t := Test{Suite: r.suite, Name: m[1], Outcome: xctestOutcomes[m[2]], Seconds: secs}
	if t.Outcome == Fail {
		t.Failure = r.spent.failure(r.segment, false)
	}
	r.tests = append(r.tests, t)
	r.open, r.segment = "", nil
	return []Test{t}
}

func (r *xctestReader) Done(passed bool) ([]Test, error) {
	if r.err != nil {
		return nil, r.err
	}
	if !passed && r.open != "" {
		f := r.spent.failure(append(slices.Clone(r.segment), unitEnded(r.tail)), true)
		r.tests = append(r.tests, Test{Suite: r.suite, Name: r.open, Outcome: Fail, Failure: f})
		r.open = ""
	}
	return r.tests, nil
}
