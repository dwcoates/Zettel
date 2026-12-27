package goscans

import (
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// The daemon no longer reads ZETTEL_TEST_ALL_SCRIPT: a merge gate runs the
// script checked in to the tree it tests (Repo.TestAllScript), so a test still
// setting it would set nothing.
func TestNoTestSetsTheRetiredTestAllVariable(t *testing.T) {
	root := sourcescan.RepoRoot(t)
	for _, dir := range []string{"src/daemon/integration", "tests/e2e", "tests/e2e/kit"} {
		t.Run(dir, func(t *testing.T) {
			// Arrange
			files, err := repofiles.Glob(filepath.Join(root, filepath.FromSlash(dir), "*.go"))
			if err != nil {
				t.Fatal(err)
			}
			if len(files) == 0 {
				t.Fatalf("%s holds no Go file: the rule reads nothing there", dir)
			}

			for _, file := range files {
				// Act
				body, err := repofiles.ReadFile(file)

				// Assert
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), "ZETTEL_TEST_ALL_SCRIPT") {
					t.Errorf("%s names the retired test-all variable; check the script in with Repo.TestAllScript", file)
				}
			}
		})
	}
}
