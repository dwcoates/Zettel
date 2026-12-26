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
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"zettel/testrun/internal/gotest"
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
// (testrun/ert/driver.el); a test's latest one before its result is its Start.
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

// ParseGo reads every test and subtest result line of a `go test -v` run of
// package PKG, each named "<PKG>.<TestName>[/<subtest>...]", and its Start
// from the StartMarker lines `testrun exec-test` wrote.
func ParseGo(suite, pkg string, out []byte) ([]Test, error) {
	var tests []Test
	starts := map[string]time.Time{}
	for line := range strings.SplitSeq(string(out), "\n") {
		name, at, ok, err := startOf(line)
		if err != nil {
			return nil, err
		}
		if ok {
			starts[name] = at
			continue
		}
		m := gotest.ResultLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		secs, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			return nil, fmt.Errorf("unitout: unreadable seconds in %q: %w", line, err)
		}
		tests = append(tests, Test{Suite: suite, Name: pkg + "." + m[2], Outcome: goOutcomes[m[1]], Seconds: secs, Start: starts[m[2]]})
	}
	return tests, nil
}

// ertResultLine is an ERT batch result line: its outcome word, name and
// seconds ("   passed  3/13  zettel-test-x (0.000231 sec)").
var ertResultLine = regexp.MustCompile(`^\s*(passed|FAILED|skipped)\s+\d+/\d+\s+(\S+)\s+\(([0-9.]+) sec\)`)

// ertOutcomes maps an ERT result word to its outcome.
var ertOutcomes = map[string]string{"passed": Pass, "FAILED": Fail, "skipped": Skip}

// ItemMarker opens the line a batch's runner writes as each of its files
// ends: "TESTRUN-ITEM <file> <seconds>" (ParseItemLines).
const ItemMarker = "TESTRUN-ITEM"

// ParseERT reads every test result line of an ERT batch run, its Start from
// the StartMarker lines the driver wrote, and its File from the ItemMarker
// line that follows it: the driver runs the batch's files one at a time and
// ends each with that line (testrun/ert/driver.el). A result no ItemMarker
// line follows is of a file that never ended, and names no file.
func ParseERT(suite string, out []byte) ([]Test, error) {
	var tests []Test
	starts := map[string]time.Time{}
	fileless := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		name, at, ok, err := startOf(line)
		if err != nil {
			return nil, err
		}
		if ok {
			starts[name] = at
			continue
		}
		if rest, ok := strings.CutPrefix(line, ItemMarker+" "); ok {
			file, _, _ := strings.Cut(rest, " ")
			for i := fileless; i < len(tests); i++ {
				tests[i].File = file
			}
			fileless = len(tests)
			continue
		}
		m := ertResultLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		secs, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			return nil, fmt.Errorf("unitout: unreadable seconds in %q: %w", line, err)
		}
		tests = append(tests, Test{Suite: suite, Name: m[2], Outcome: ertOutcomes[m[1]], Seconds: secs, Start: starts[m[2]]})
	}
	return tests, nil
}

// vitestTest is one entry of items-reporter.mjs's tests file.
type vitestTest struct {
	File    string  `json:"file"`
	Name    string  `json:"name"`
	State   string  `json:"state"`
	Seconds float64 `json:"seconds"`
	// Start is the unix seconds the test started at; absent for a test that
	// never ran (skipped, todo).
	Start float64 `json:"start"`
}

// vitestOutcomes maps a vitest task state to its outcome.
var vitestOutcomes = map[string]string{"pass": Pass, "fail": Fail, "skip": Skip, "todo": Skip}

// VitestTestsEnv names the tests file items-reporter.mjs writes.
const VitestTestsEnv = "ZETTEL_TESTRUN_TESTS"

// ParseVitest reads items-reporter.mjs's tests file at PATH, each test named
// "<file relative to DIR> > <its suites and name>".
func ParseVitest(suite, path, dir string) ([]Test, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("unitout: read the chunk's tests file: %w", err)
	}
	var raw []vitestTest
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("unitout: %s is not an items-reporter tests file: %w", path, err)
	}
	tests := make([]Test, 0, len(raw))
	for _, r := range raw {
		outcome, ok := vitestOutcomes[r.State]
		if !ok || r.Seconds < 0 {
			return nil, fmt.Errorf("unitout: %s holds %q in state %q taking %v seconds", path, r.Name, r.State, r.Seconds)
		}
		file := strings.TrimPrefix(strings.TrimPrefix(r.File, dir), "/")
		var start time.Time
		if r.Start > 0 {
			// To the microsecond: vitest's own start is in milliseconds, and a
			// float's nanoseconds of a unix instant are not exact.
			start = time.UnixMicro(int64(math.Round(r.Start * 1e6)))
		}
		tests = append(tests, Test{Suite: suite, Name: file + " > " + r.Name, Outcome: outcome, File: file, Seconds: r.Seconds, Start: start})
	}
	return tests, nil
}

// ofItems turns a unit's item timings into tests in name order, each passed
// unless FAILED names it.
func ofItems(suite string, items map[string]float64, failed map[string]bool) []Test {
	tests := make([]Test, 0, len(items))
	for name, secs := range items {
		outcome := Pass
		if failed[name] {
			outcome = Fail
		}
		tests = append(tests, Test{Suite: suite, Name: name, Outcome: outcome, Seconds: secs})
	}
	sort.Slice(tests, func(i, j int) bool { return tests[i].Name < tests[j].Name })
	return tests
}

// namedAfter is what each line of OUT that opens with MARKER names.
func namedAfter(out []byte, marker string) map[string]bool {
	named := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if name, ok := strings.CutPrefix(line, marker); ok {
			named[name] = true
		}
	}
	return named
}

// groupFailMarker opens the line a split harness (bin/lib-test-split.sh)
// writes for a group that recorded a failing case: "TESTRUN-FAILED <group>".
const groupFailMarker = "TESTRUN-FAILED "

// ParseHarnessGroups reads a split harness chunk's report: each group of WANT
// is one test, failed when its marker line says so. THE CHUNK'S OWN OUTCOME IS
// NEVER ITS GROUPS': given to all of them, one group's failure made races of
// the groups that passed beside it (2026-12-26). So a chunk whose markers
// disagree with whether it PASSED, or name a group it was not given, names no
// test: it is an error.
func ParseHarnessGroups(suite string, out []byte, want []string, passed bool) ([]Test, error) {
	items, err := ParseItemLines(out, want)
	if err != nil {
		return nil, err
	}
	failed := namedAfter(out, groupFailMarker)
	for name := range failed {
		if _, ok := items[name]; !ok {
			return nil, fmt.Errorf("unitout: the harness failed group %q, which the chunk was not given", name)
		}
	}
	switch {
	case passed && len(failed) > 0:
		return nil, fmt.Errorf("unitout: the harness passed, but says %d of its groups failed", len(failed))
	case !passed && len(failed) == 0:
		return nil, fmt.Errorf("unitout: the harness failed, but says none of its groups %v did", want)
	}
	return ofItems(suite, items, failed), nil
}

// sourceFailMarker opens the line a source check (bin/byte-compile.sh,
// bin/shellcheck.sh) writes for a source that fails it: "FAIL: <file>".
const sourceFailMarker = "FAIL: "

// ParseSourceCheck reads a source check chunk's report: each source of WANT is
// one test, its own file, failed when its marker line says so.
func ParseSourceCheck(suite string, out []byte, want []string) ([]Test, error) {
	items, err := ParseItemLines(out, want)
	if err != nil {
		return nil, err
	}
	tests := ofItems(suite, items, namedAfter(out, sourceFailMarker))
	for i := range tests {
		tests[i].File = tests[i].Name
	}
	return tests, nil
}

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
