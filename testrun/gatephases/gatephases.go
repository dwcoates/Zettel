// Package gatephases is what the test runner and the merge gate
// (daemon/internal/merge) agree on for a run of two phases: a gate's rule
// suites first and the rest of its suites once those have passed, in one start
// of the test script.
//
// THE FLAG, THE FILE THAT DECLARES IT AND THE LINE BETWEEN THE PHASES LIVE
// TOGETHER, in a package both sides import, so the two cannot drift.
package gatephases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// Flag names, to the test script, the suites that run first: the others run
// only once every one of them has passed.
const Flag = "--first"

// AcceptsSuffix ends the name of the file beside a test script that lists the
// optional flags the script takes, one per line; a blank line and one that
// begins with "#" say nothing.
//
// THE TREE UNDER TEST DECLARES WHAT ITS SCRIPT TAKES, because a script cannot
// be asked by trying: one from before a flag refuses it with exit status 1,
// which reads as a failed test run. A merge into a parent's branch may gate a
// tree older than the daemon.
const AcceptsSuffix = ".accepts"

// Accepts answers whether the test script at SCRIPT takes FLAG. A script with
// no file beside it takes no optional flag.
func Accepts(script, flag string) (bool, error) {
	flags, err := Flags(script + AcceptsSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(flags, flag), nil
}

// Flags reads the flags the file at PATH lists.
func Flags(path string) ([]string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gatephases: read the flags a test script takes: %w", err)
	}
	var flags []string
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		flags = append(flags, line)
	}
	return flags, nil
}

const (
	// runnerPrefix opens every line of the runner's own (run.Prefix).
	runnerPrefix = "[zettel-tests] "
	// passedMarker opens the line between the phases, after the prefix.
	passedMarker = "first phase passed: "
)

// PassedLine is the line a run writes once every suite of FIRST has passed and
// before any unit of the REST others starts.
func PassedLine(first []string, rest int) string {
	return fmt.Sprintf("%s%s; the other %d suites run now", passedMarker, strings.Join(first, ","), rest)
}

// Passed reports whether LINE, a whole line of the run's output, reads as the
// runner's own PassedLine. A unit's output quoting one inside a line does not;
// one that writes a whole runner line does, so a reader never takes this line
// alone for the first phase's pass: the run's exit status decides.
func Passed(line string) bool { return strings.HasPrefix(line, runnerPrefix+passedMarker) }
