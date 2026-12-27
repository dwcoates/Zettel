package mergeapi

import (
	"path/filepath"

	"zettel/testrun/seatwait"
)

// TestRunMarkerEnv marks a test run the daemon started. tools/test/background.sh
// refuses every test run without it (owner ruling, 2026-10-24: no test runs
// by hand), and every process of the run inherits it.
const TestRunMarkerEnv = "ZETTEL_TEST_RUN_BY_DAEMON"

// TestCommandFor resolves a test run's command line for the tree it tests:
// the tree's OWN copy of the deploy config's test script (SCRIPT, relative to
// a checkout's root), because the script tests the checkout it lives in, so
// running any other copy of it would test that copy's tree instead of the
// merge. A test's fixture repository checks its fake script in at that path,
// so the gate runs a test's script exactly as it runs a real one. The script
// is run through bash so a fixture script needs no execute bit. The command
// carries TestRunMarkerEnv, so every test run the daemon starts (the merge
// queue's gates, RunTests, RunRedundancy) is one tools/test/background.sh admits;
// this is the one place it is set. It also names WORKSPACE, the workspace
// the run is for (seatwait.EnvWorkspace), which the runner writes into the
// RAM disk seat it holds, so a run waiting behind it names it. The script is
// the LAST element, which is what the gate's preflight reads.
func TestCommandFor(tree, script, workspace string) []string {
	return []string{"env", TestRunMarkerEnv + "=1", seatwait.EnvWorkspace + "=" + workspace, "bash", filepath.Join(tree, script)}
}
