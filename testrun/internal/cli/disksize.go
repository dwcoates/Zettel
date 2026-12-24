package cli

import (
	"fmt"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/protofile"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/roster"
)

// The most a request may name for its run to take a small RAM disk: targets in
// all, and Go packages among them, whose test binaries are most of what a run
// writes (ramdisk.SmallSizeMiB has the measurements).
const (
	smallTargets    = 19
	smallGoPackages = 8
)

// DiskSizeMiB is the size of the RAM disk the run of a needs, chosen before it
// takes its memory seat and so before anything is planned: ramdisk.SmallSizeMiB
// for a request of a few packages, files or harnesses and for the rule suites
// alone, and ramdisk.DefaultSizeMiB for every other run. A request that does
// not read answers the full size with its error.
func DiskSizeMiB(a Args) (int, error) {
	if a.Selection != "" {
		req := &testrunv1.TestRunRequest{}
		if err := protofile.Read(a.Selection, req); err != nil {
			return ramdisk.DefaultSizeMiB, fmt.Errorf("size the RAM disk for the selection in %s: %w", a.Selection, err)
		}
		if narrow(req) {
			return ramdisk.SmallSizeMiB, nil
		}
		return ramdisk.DefaultSizeMiB, nil
	}
	if !a.Coverage && rulesAlone(a.Selected) {
		return ramdisk.SmallSizeMiB, nil
	}
	return ramdisk.DefaultSizeMiB, nil
}

// narrow reports whether req names a few targets, none of them a whole suite
// but a rule suite, and links its binaries without their debug information,
// which would make each larger than was measured.
func narrow(req *testrunv1.TestRunRequest) bool {
	sels := req.GetSelections()
	if len(sels) == 0 || len(sels) > smallTargets || req.GetCoverage() || req.GetDebugInfo() {
		return false
	}
	packages := map[string]bool{}
	for _, sel := range sels {
		switch t := sel.GetTarget().(type) {
		case *testrunv1.TestSelection_GoPackage:
			packages[t.GoPackage.GetPackageDir()] = true
		case *testrunv1.TestSelection_VitestFile, *testrunv1.TestSelection_ErtFile, *testrunv1.TestSelection_Harness:
		case *testrunv1.TestSelection_Suite:
			if !rulesAlone([]string{t.Suite.GetName()}) {
				return false
			}
		default:
			return false
		}
	}
	return len(packages) <= smallGoPackages
}

// rulesAlone reports whether names are suites of the roster and every one a
// rule suite.
func rulesAlone(names []string) bool {
	for _, name := range names {
		if s, known := roster.Lookup(name); !known || !s.Rules {
			return false
		}
	}
	return len(names) > 0
}
