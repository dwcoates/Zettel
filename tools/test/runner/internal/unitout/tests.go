// Package unitout reads what a finished unit reported: its tests, and what
// each of the items it was given cost. A report that cannot be read, or that
// says anything but exactly what the unit was given, is an error, which fails
// a unit that passed (verdict.Verdict.Reported).
//
// ITS CODE IS PART OF EVERY UNIT'S REUSE KEY (reuse.runnerCode), as the
// verdict's is, so a stricter reader reads every unit again. A rule about what
// a unit must report belongs here, and what is only done with the report
// afterwards (its CPU, the metrics) does not.
package unitout

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The outcomes a test is labeled with.
const (
	Pass = "pass"
	Fail = "fail"
	Skip = "skip"
)

// Test is one test's time in a run.
type Test struct {
	Suite   string
	Name    string
	Outcome string
	// File is the batch member the test is defined in, where its runner
	// says (a vitest or ERT batch), "" elsewhere.
	File    string
	Seconds float64
	// Start is when the test's own clock started, where its runner says
	// (zero where it does not); it ran from Start for Seconds.
	Start time.Time
	// CPU is the CPU seconds AttributeCPU gave the test, when HasCPU.
	CPU    float64
	HasCPU bool
	// Processes is the test's share of the processes its unit's tree started
	// (AttributeCPU), when HasCPU.
	Processes float64
	// Programs is the test's CPU by program label (Program), when HasCPU.
	Programs map[string]float64
	// Failure is what a failed test's own failure said, nil for any other.
	Failure *Failure
	// Untimed is a test its runner times not at all (a harness's case), which
	// is no record of the metrics store.
	Untimed bool
	// LogRecords is the log records the test's harness counted its
	// production processes writing (testenv.CountLogRecords), when
	// HasLogRecords.
	LogRecords    int
	HasLogRecords bool
}

// WithLogRecords gives each of a Go package PKG's tests the log records its
// harness counted (testenv.ReadLogRecords, by test name as `go test` names
// it). A count naming no test the unit reported is an error: the harness and
// the runner disagree about what ran.
func WithLogRecords(tests []Test, pkg string, counts map[string]int) error {
	byName := make(map[string]int, len(tests))
	for i, t := range tests {
		byName[t.Name] = i
	}
	var unknown []string
	for name, n := range counts {
		i, ok := byName[pkg+"."+name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		tests[i].LogRecords, tests[i].HasLogRecords = n, true
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("unitout: log records were counted for tests the unit did not report: %s", strings.Join(unknown, ", "))
	}
	return nil
}

// goOutcomes maps a go result word to its outcome.
var goOutcomes = map[string]string{"PASS": Pass, "FAIL": Fail, "SKIP": Skip}

// StartMarker opens the line a unit's runner writes as each test's clock
// starts: "TESTRUN-TEST-START <unix seconds> <test name>". `testrun
// exec-test` writes one at each `=== RUN` and `=== CONT` of a Go test binary
// (gobuild.ExecTest), and the ERT driver one as each test starts
// (tools/test/runner/ert/driver.el); a test's latest one before its result is its Start.
const StartMarker = "TESTRUN-TEST-START"

// startLine is a StartMarker line: its unix seconds and test name.
var startLine = regexp.MustCompile(`^` + StartMarker + ` ([0-9]+(?:\.[0-9]+)?) (\S+)$`)

// StartLine is the StartMarker line saying NAME's clock started AT.
func StartLine(at time.Time, name string) string {
	return fmt.Sprintf("%s %d.%09d %s", StartMarker, at.Unix(), at.Nanosecond(), name)
}

// startOf reads LINE as a StartMarker line: its test's name and start.
func startOf(line string) (string, time.Time, bool, error) {
	m := startLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
	if m == nil {
		return "", time.Time{}, false, nil
	}
	whole, frac, _ := strings.Cut(m[1], ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("unitout: unreadable start in %q: %w", line, err)
	}
	nanos := int64(0)
	if frac != "" {
		frac = (frac + "000000000")[:9]
		if nanos, err = strconv.ParseInt(frac, 10, 64); err != nil {
			return "", time.Time{}, false, fmt.Errorf("unitout: unreadable start in %q: %w", line, err)
		}
	}
	return m[2], time.Unix(sec, nanos), true, nil
}

// ItemMarker opens the line a batch's runner writes as each of its files
// ends: "TESTRUN-ITEM <file> <seconds>" (ParseItemLines).
const ItemMarker = "TESTRUN-ITEM"

// Timed reports whether TESTS say when they started. A test that never ran (a
// skipped vitest test) says no start and took no time, and counts as neither;
// tests of which some that ran say and others do not broke their runner's
// contract, which is an error.
func Timed(tests []Test) (bool, error) {
	timed, untimed := 0, 0
	for _, t := range tests {
		switch {
		case !t.Start.IsZero():
			timed++
		case t.Seconds > 0:
			untimed++
		}
	}
	if timed != 0 && untimed != 0 {
		return false, fmt.Errorf("unitout: %d of the unit's tests say when they started and %d that took time do not; a unit's runner says for every test or for none", timed, untimed)
	}
	return timed != 0, nil
}
