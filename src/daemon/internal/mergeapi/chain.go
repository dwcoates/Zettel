package mergeapi

import (
	"fmt"
)

// THE GATE HAS THE PROCESSOR AHEAD OF AD-HOC RUNS. Every test run is demoted
// by tools/test/background.sh to the niceness ZETTEL_TEST_NICENESS names, 19 by
// default; the gate names a better one, so under contention the queue's head
// yields only to the owner's live runtime and every ad-hoc run yields to it. A
// run of the merge queue's lead comes next (LeadNice), then one of a workspace
// whose merge the queue is working on (RepairNice).
// No processor is reserved and no run waits for another: priority only
// orders who runs first when the processors are contended.

// TestNicenessEnv names the niceness tools/test/background.sh demotes a test run to.
const TestNicenessEnv = "ZETTEL_TEST_NICENESS"

// HeadNice is the niceness the gate runs at: ahead of every other test run,
// behind the owner's processes.
const HeadNice = 10

// LeadNice is the niceness of a test run the merge queue's lead asks for: behind
// a gate, ahead of every other ad-hoc run. While the lead repairs a deploy the
// whole queue waits for it, so its runs wait for nobody else's.
const LeadNice = HeadNice + 1

// LeadTestArgv is the command line of a test run the merge queue's lead asks
// for: ARGV under LeadNice.
func LeadTestArgv(argv []string) []string {
	return append([]string{"env", fmt.Sprintf("%s=%d", TestNicenessEnv, LeadNice)}, argv...)
}

// RepairNice is the niceness of a test run of a workspace whose own merge the
// queue is working on (Orchestrator.MergeWorksIn): behind the lead's, ahead of
// every other ad-hoc run. Such a run is the repair the merge waits for, and
// every merge waiting for its repair slot waits for it too (2026-12-24: 21
// ordinary runs in line for a RAM disk held up three merges placed at the
// front).
const RepairNice = LeadNice + 1

// RepairTestArgv is the command line of a test run of a workspace whose own
// merge the queue is working on: ARGV under RepairNice.
func RepairTestArgv(argv []string) []string {
	return append([]string{"env", fmt.Sprintf("%s=%d", TestNicenessEnv, RepairNice)}, argv...)
}

// UngovernedNice is the niceness an ungoverned test run runs at: the best a
// test run may have (tools/test/background.sh admits 1 to 19), ahead of the gate's
// HeadNice, behind only the owner's own processes.
const UngovernedNice = 1

// TestUngovernedEnv tells Zettel's test runner (testrun's
// cores.UngovernedEnv, the same name) to give its run every core of the host
// from a pool of its own, with no CPU governor holding its units back.
const TestUngovernedEnv = "ZETTEL_TEST_UNGOVERNED"

// UngovernedTestArgv is an ungoverned test run's command line, which only the
// user asks for: ARGV under UngovernedNice and TestUngovernedEnv.
func UngovernedTestArgv(argv []string) []string {
	return append([]string{"env", fmt.Sprintf("%s=%d", TestNicenessEnv, UngovernedNice), TestUngovernedEnv + "=1"}, argv...)
}
