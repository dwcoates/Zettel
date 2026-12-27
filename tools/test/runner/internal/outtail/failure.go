package outtail

import (
	"bytes"
	"regexp"
	"strings"
)

// A failed unit's output is quoted as its failures first, then its end. A long
// verbose run prints the test that failed far from its end, so the end alone
// is other tests passing and never says why the unit failed (2026-12-23).
const (
	// endBytes is the share of Bytes kept for the output's end, which holds
	// the framework's own summary, or a crash.
	endBytes = 1000
	// linesBefore and linesAfter are the lines quoted around a failure's own:
	// a verbose Go test prints its message before its `--- FAIL` line, a quiet
	// one, vitest, ERT and a shell harness after it.
	linesBefore, linesAfter = 6, 12
	// gap stands for output left out.
	gap = "[...]"
)

// failureLine is the line each framework the runner starts reports a failed
// test on: Go's `--- FAIL: TestX`, a shell harness's `  FAIL: a case`, ERT's
// `   FAILED  12/40  a-test`, and vitest's ` FAIL  file > test`.
var failureLine = regexp.MustCompile(`^\s*(--- FAIL: |FAIL: |FAILED +\d+/\d+ |FAIL  )`)

// OfFailure is what a failed unit's output says of its failure, at most Bytes:
// the whole output within the bound, else the lines around each failed test's
// report, in order for as long as they fit, then the output's end.
func OfFailure(output []byte) string {
	if len(output) <= Bytes {
		return string(output)
	}
	end := lastBytes(output, endBytes)
	budget := Bytes - len(end) - 2*(len(gap)+1)
	lines := strings.Split(string(bytes.TrimSuffix(output[:len(output)-len(end)], []byte("\n"))), "\n")
	var quoted []string
	used, next := 0, 0
	take := func(line string) bool {
		if used+len(line)+1 > budget {
			return false
		}
		quoted = append(quoted, line)
		used += len(line) + 1
		return true
	}
quote:
	for i, line := range lines {
		if !failureLine.MatchString(line) {
			continue
		}
		from := max(next, i-linesBefore)
		if from > next && len(quoted) > 0 && !take(gap) {
			break
		}
		for ; from < min(len(lines), i+linesAfter+1); from++ {
			if !take(lines[from]) {
				break quote
			}
			next = from + 1
		}
	}
	if len(quoted) == 0 {
		return Of(output)
	}
	return strings.Join(quoted, "\n") + "\n" + gap + "\n" + end
}
