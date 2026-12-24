package gomeasure

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/redundancy/proc"
)

// outcome is how one test ended.
type outcome int

const (
	passed outcome = iota + 1
	failed
	skipped
)

// reading is one test binary's -test.v output, read.
type reading struct {
	// outcomes are the names a `--- PASS|FAIL|SKIP` line ended.
	outcomes map[string]outcome
	// elapsed is each top-level test's time, from its `=== RUN` line to its
	// result line: Go's own (0.00s) is too coarse for a unit test.
	elapsed map[string]time.Duration
	// timedOut are the tests a -test.timeout panic says were running.
	timedOut []string
	// current is the last test the output says was running.
	current string
}

var (
	startLine   = regexp.MustCompile(`^=== (?:RUN|CONT|NAME)\s+(\S+)$`)
	runningLine = regexp.MustCompile(`^\s+(\S+) \(`)
)

func readOutput(lines []proc.Line) reading {
	r := reading{outcomes: map[string]outcome{}, elapsed: map[string]time.Duration{}}
	started := map[string]time.Duration{}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if m := startLine.FindStringSubmatch(l.Text); m != nil {
			r.current = m[1]
			if _, ok := started[m[1]]; !ok {
				started[m[1]] = l.At
			}
			continue
		}
		if m := gotest.ResultLine.FindStringSubmatch(l.Text); m != nil {
			r.outcomes[m[2]] = map[string]outcome{"PASS": passed, "FAIL": failed, "SKIP": skipped}[m[1]]
			if m[2] == top(m[2]) {
				r.elapsed[m[2]] = l.At - started[m[2]]
			}
			continue
		}
		if strings.HasPrefix(l.Text, "panic: test timed out after ") {
			for i+1 < len(lines) && strings.TrimSpace(lines[i+1].Text) != "running tests:" {
				i++
			}
			for i++; i+1 < len(lines); i++ {
				m := runningLine.FindStringSubmatch(lines[i+1].Text)
				if m == nil {
					break
				}
				r.timedOut = append(r.timedOut, m[1])
			}
		}
	}
	return r
}

// ending is how a process some faults ran in ended, as far as a verdict goes
// by it. A test asked for that is neither Failed, Left nor Skipped passed.
type ending struct {
	// Failed are the top-level tests that failed, each with its failing leaves.
	Failed map[string][]string
	// Left are those asked for that nothing said the end of.
	Left, Skipped []string
	// TimedOut and Current are reading's.
	TimedOut []string
	Current  string
	Exit     int
	// Stalled says a timeout ended it, its own or ours, and Refused that the
	// fence refused it something.
	Stalled, Refused bool
	CPU              time.Duration
}

func endingOf(asked []string, res proc.Result, rd reading) ending {
	e := ending{TimedOut: rd.timedOut, Current: rd.current, Exit: res.Exit,
		Stalled: res.TimedOut || len(rd.timedOut) > 0, Refused: refused(res), CPU: res.CPU}
	for _, name := range asked {
		switch rd.outcomes[name] {
		case 0:
			e.Left = append(e.Left, name)
		case skipped:
			e.Skipped = append(e.Skipped, name)
		case failed:
			if e.Failed == nil {
				e.Failed = map[string][]string{}
			}
			e.Failed[name] = rd.failedLeaves(name)
		}
	}
	return e
}

// refused says the fence refused the run something. A fault that blanks a
// path fails so whatever its test checks, where outside the fence the write
// would land beside the test and pass.
func refused(res proc.Result) bool {
	return slices.ContainsFunc(res.Lines, func(l proc.Line) bool {
		return strings.Contains(strings.ToLower(l.Text), "operation not permitted")
	})
}

// failedLeaves are the failed tests under one top-level test that no failed
// subtest explains: a failing subtest fails its parents, which are not
// credited beside it.
func (r reading) failedLeaves(name string) []string {
	var out []string
	for n, o := range r.outcomes {
		if o != failed || top(n) != name {
			continue
		}
		leaf := true
		for m, p := range r.outcomes {
			if p == failed && strings.HasPrefix(m, n+"/") {
				leaf = false
				break
			}
		}
		if leaf {
			out = append(out, n)
		}
	}
	return out
}

// top is the top-level test a test belongs to.
func top(name string) string {
	t, _, _ := strings.Cut(name, "/")
	return t
}
