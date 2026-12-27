package daemonrules

import (
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// cmdZettelResourcesDir is the package these rules hold, under the daemon module's root.
const cmdZettelResourcesDir = "../src/services/resources"

// TestTheWorktreeLockIsNamedThroughItsOneHelper fails a site that spells the
// worktree lock's path by hand: two services sweep apart only while both
// name the same file.
func TestTheWorktreeLockIsNamedThroughItsOneHelper(t *testing.T) {
	sourcescan.InPackage(t, cmdZettelResourcesDir)
	// Arrange
	src, err := repofiles.ReadFile("reaper.go")
	if err != nil {
		t.Fatalf("read reaper.go: %v", err)
	}

	// Act
	shared := strings.Count(string(src), "worktreeLockPath(")
	byHand := strings.Count(string(src), "worktreeReapLockName)")

	// Assert: the helper's definition and the reaper.
	if shared != 2 || byHand != 1 {
		t.Fatalf("the worktree lock is named through the helper %d times and by hand %d times, want 2 and 1 (the helper's own body)", shared, byHand)
	}
}
