package stack

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"zettel/daemon/integration/harness"
)

// conclusionBudgetSpent is what the shim logs, at ERROR, when its teardown
// waited a tail's whole conclusion budget (`WATCHER_CONCLUSION_BUDGET_MS`, 1s)
// instead of ending it (agent-shim/claude/shim/src/engine/session.ts).
//
// THE STALL IS ASSERTED BY ITS OWN RECORD, NOT BY THE STOP'S WALL TIME. The
// shim's teardown concludes every open `WatchAgent` tail through its book's
// head and waits for the tail to serve it. A tail that can never reach that
// head — the store streams an upsert of an old row at its ORIGINAL pointer, so
// the newest pointer a tail has served walks BACKWARD — spends the whole
// budget, and the daemon's stop waits inside it. The shim states exactly that
// when it happens; a wall-clock bound on the stop stood in for the record and
// failed on a saturated host whose healthy stop simply ran slow (292ms against
// a 250ms bound, load average 54, 2026-10-13).
const conclusionBudgetSpent = "did not end within its conclusion budget"

// conclusionBudgetRecords names every record in LOGSDIR's logs stating that a
// teardown waited out a conclusion budget.
func ConclusionBudgetRecords(t *testing.T, logsDir string) []string {
	t.Helper()
	pattern := filepath.Join(logsDir, "*.log")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	if len(paths) == 0 {
		t.Fatalf("no log matches %s, so this assertion could pass reading nothing", pattern)
	}
	var found []string
	for _, path := range paths {
		for _, r := range harness.ReadLog(t, path) {
			if strings.Contains(r.Message, conclusionBudgetSpent) {
				found = append(found, fmt.Sprintf("%s: %s %s: %s", filepath.Base(path), r.Level, r.Operation, r.Message))
			}
		}
	}
	return found
}
