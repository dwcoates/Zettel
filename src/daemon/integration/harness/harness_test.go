package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepoRootIsTheOneTheSuitePinned(t *testing.T) {
	// Arrange: a suite whose package sits elsewhere than the repository it
	// pinned (zettel/e2e/kit's do), so walking up from it finds another module.
	pinned := t.TempDir()
	previous := checkoutRepo
	checkoutRepo = pinned
	t.Cleanup(func() { checkoutRepo = previous })

	// Act
	got := RepoRoot(t)

	// Assert
	if got != pinned {
		t.Fatalf("RepoRoot = %s, want the pinned %s", got, pinned)
	}
}

func TestRepoRootOutsideASuiteIsAboveTheDaemonModule(t *testing.T) {
	// Arrange: no suite pinned a repository.
	previous := checkoutRepo
	checkoutRepo = ""
	t.Cleanup(func() { checkoutRepo = previous })

	// Act
	got := RepoRoot(t)

	// Assert
	if _, err := os.Stat(filepath.Join(got, "src", "daemon", "go.mod")); err != nil {
		t.Fatalf("RepoRoot = %s, which holds no daemon module: %v", got, err)
	}
}
