package unitout

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"zettel/testrun/internal/gotest"
)

var (
	// goProgress is `go test -v`'s line naming the test whose output follows.
	goProgress = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME)\s+(\S*)$`)
	// goLogLine opens one record of testing's own log (t.Log, t.Error), which
	// it indents and locates, and whose test it names when it changes.
	goLogLine = regexp.MustCompile(`^(\s+)[^\s:]+\.go:\d+: `)
	// goPanicTest names the test functions a panic's stack runs through.
	goPanicTest = regexp.MustCompile(`\.((?:Test|Fuzz|Example)[^.(\s]*)(?:\.func\d+(?:\.\d+)*)?\(`)
	// goRunningTest is one test a timed out binary says it was running.
	goRunningTest = regexp.MustCompile(`^\t\t(\S+) \([^)]*\)$`)
)

// goReader reads a `go test -v` run of one package.
//
// ONLY WHAT TESTING GIVES A TEST IS ITS FAILURE TEXT: its own log records,
// which testing places under the test by name even among parallel ones, and
// the panic whose stack runs through it. A line a test printed itself names
// no test, so it is nobody's.
type goReader struct {
	suite, pkg string
	starts     map[string]time.Time
	err        error
	tests      []Test
	// current is the test the lines that follow belong to.
	current string
	// indent is the open log record's, -1 when none is open.
	indent  int
	logs    map[string][]string
	running []string
	// pending are failed tests not yet given their text: a parent's verdict
	// comes before its subtests'.
	pending []int
	// panicked holds everything from a panic on; its text is given at Done.
	panicked []string
	killed   string
	spent    budget
}

// NewGoReader reads package PKG of SUITE.
func NewGoReader(suite, pkg string) Reader {
	return &goReader{suite: suite, pkg: pkg, starts: map[string]time.Time{}, logs: map[string][]string{}, indent: -1}
}

// ParseGo reads every test and subtest result line of a `go test -v` run of
// package PKG, each named "<PKG>.<TestName>[/<subtest>...]", its Start from
// the StartMarker lines `testrun exec-test` wrote, and a failed one's own
// failure. A test with no result when a run that did not pass ended is failed
// and cut off.
func ParseGo(suite, pkg string, out []byte, passed bool) ([]Test, error) {
	return read(NewGoReader(suite, pkg), out, passed)
}

func (r *goReader) Line(line string) []Test {
	name, at, ok, err := startOf(line)
	if err != nil {
		r.err = err
		return nil
	}
	if ok {
		r.starts[name] = at
		return nil
	}
	if strings.Contains(line, " was KILLED: ") {
		r.killed = line
	}
	if m := goProgress.FindStringSubmatch(line); m != nil {
		r.current, r.indent = m[2], -1
		switch m[1] {
		case "RUN", "CONT":
			if !slices.Contains(r.running, m[2]) {
				r.running = append(r.running, m[2])
			}
		case "PAUSE":
			r.current = ""
			r.stop(m[2])
		}
		return r.flush()
	}
	if m := gotest.ResultLine.FindStringSubmatch(line); m != nil {
		var ended []Test
		// An unindented verdict opens a new result tree.
		if strings.HasPrefix(line, "---") {
			ended = r.flush()
		}
		r.current, r.indent = "", -1
		r.stop(m[2])
		secs, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			r.err = fmt.Errorf("unitout: unreadable seconds in %q: %w", line, err)
			return ended
		}
		t := Test{Suite: r.suite, Name: r.pkg + "." + m[2], Outcome: goOutcomes[m[1]], Seconds: secs, Start: r.starts[m[2]]}
		r.tests = append(r.tests, t)
		if t.Outcome == Fail {
			r.pending = append(r.pending, len(r.tests)-1)
			return ended
		}
		return append(ended, t)
	}
	if line == "PASS" || line == "FAIL" {
		r.current, r.indent = "", -1
		return r.flush()
	}
	if len(r.panicked) > 0 || strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") || strings.HasPrefix(line, "SIGQUIT: ") {
		r.panicked = append(r.panicked, line)
		return nil
	}
	r.log(line)
	return nil
}

// log adds LINE to the current test's log when it is part of a record.
func (r *goReader) log(line string) {
	if r.current == "" {
		return
	}
	if m := goLogLine.FindStringSubmatch(line); m != nil {
		r.indent = len(m[1])
	} else if r.indent < 0 || len(line)-len(strings.TrimLeft(line, " ")) <= r.indent {
		r.indent = -1
		return
	}
	// A record past twice a test's bound keeps its newest half.
	lines := append(r.logs[r.current], line)
	if len(lines) > 2*TextBytes {
		lines = append(lines[:TextBytes/2], lines[len(lines)-TextBytes/2:]...)
	}
	r.logs[r.current] = lines
}

func (r *goReader) stop(name string) {
	r.running = slices.DeleteFunc(r.running, func(n string) bool { return n == name })
}

// under reports whether NAME is a subtest of PARENT.
func under(name, parent string) bool { return strings.HasPrefix(name, parent+"/") }

// flush gives every pending failed test its text.
func (r *goReader) flush() []Test {
	if len(r.panicked) > 0 || len(r.pending) == 0 {
		return nil
	}
	ended := make([]Test, 0, len(r.pending))
	for _, i := range r.pending {
		r.tests[i].Failure = r.failureOf(r.tests[i].Name, nil)
		ended = append(ended, r.tests[i])
	}
	r.pending = nil
	return ended
}

// failureOf is the failure of the failed test FULL, its log followed by MORE.
func (r *goReader) failureOf(full string, more []string) *Failure {
	name := strings.TrimPrefix(full, r.pkg+".")
	lines := append(slices.Clone(r.logs[name]), more...)
	if len(lines) == 0 && slices.ContainsFunc(r.tests, func(t Test) bool { return t.Outcome == Fail && under(t.Name, full) }) {
		return &Failure{Why: OnSubtests}
	}
	return r.spent.failure(lines, false)
}

// panicReport is the panic's line and its first goroutine's stack.
func panicReport(lines []string) []string {
	blanks := 0
	for i, line := range lines {
		if line == "" {
			if blanks++; blanks == 2 {
				return lines[:i]
			}
		}
	}
	return lines
}

func (r *goReader) Done(passed bool) ([]Test, error) {
	if r.err != nil {
		return nil, r.err
	}
	report := panicReport(r.panicked)
	timedOut := len(report) > 0 && strings.HasPrefix(report[0], "panic: test timed out")
	listed := map[string]string{}
	if timedOut {
		for _, line := range r.panicked {
			if m := goRunningTest.FindStringSubmatch(line); m != nil {
				listed[m[1]] = strings.TrimSpace(line)
				if !slices.Contains(r.running, m[1]) && !slices.ContainsFunc(r.tests, func(t Test) bool { return t.Name == r.pkg+"."+m[1] }) {
					r.running = append(r.running, m[1])
				}
			}
		}
	}
	// THE PANICKING TEST is the last failed one the stack runs through.
	culprit := -1
	if len(report) > 0 && !timedOut {
		for _, line := range report {
			m := goPanicTest.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			top := r.pkg + "." + m[1]
			for _, i := range r.pending {
				if r.tests[i].Name == top || under(r.tests[i].Name, top) {
					culprit = i
				}
			}
			break
		}
	}
	for _, i := range r.pending {
		var more []string
		if i == culprit {
			more = report
		}
		r.tests[i].Failure = r.failureOf(r.tests[i].Name, more)
	}
	r.pending = nil
	if passed {
		return r.tests, nil
	}
	why := r.killed
	if why == "" {
		why = unitEnded(r.panicked)
	}
	for _, name := range r.running {
		more := []string{why}
		if line, ok := listed[name]; ok {
			more = append(more, "running tests: "+line)
		}
		f := r.spent.failure(append(slices.Clone(r.logs[name]), more...), true)
		r.tests = append(r.tests, Test{Suite: r.suite, Name: r.pkg + "." + name, Outcome: Fail, Start: r.starts[name], Failure: f})
	}
	r.running = nil
	return r.tests, nil
}
