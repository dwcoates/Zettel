package daemonrules

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// loggingDir is the module every Go system shares, beside the daemon's: the
// home of the clock these rules hold.
const loggingDir = "../agent-shim/logging/go"

// TestTheMigratedSuitesShareTheScriptedClock pins the suites that drive a
// periodic schedule to this one clock: a hand-rolled After beside them fails
// here rather than drifting from clocktest.Fake. The rule for every file of the
// repository is reposcans' TestNoOtherPackageWritesItsOwnClock.
func TestTheMigratedSuitesShareTheScriptedClock(t *testing.T) {
	sourcescan.InPackage(t, loggingDir)
	for _, dir := range []string{"clock", "../../../src/services/resources/internal/worktreereap", "../../../src/services/news-digest/internal/newsdigest", "../../../daemon/internal/repodivergence"} {
		files, err := repofiles.Glob(filepath.Join(dir, "*_test.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("globbing %s's tests: %v (%d files)", dir, err, len(files))
		}
		for _, file := range files {
			// Arrange.
			source, err := repofiles.ReadFile(file)
			if err != nil {
				t.Fatalf("reading %s: %v", file, err)
			}

			// Act.
			handRolled := strings.Contains(string(source), ") After(d time.Duration) <-chan time.Time")

			// Assert.
			if handRolled {
				t.Errorf("%s declares its own After; use clocktest.Fake", file)
			}
		}
	}
}

// TestOptionalInstantComparisonsHaveOneHome fails when a test file of the
// daemon or of the shared module hand-rolls its own comparison of two optional instants instead of
// calling SameInstant.
func TestOptionalInstantComparisonsHaveOneHome(t *testing.T) {
	// Arrange.
	daemon := sourcescan.DaemonRoot(t)
	shape := regexp.MustCompile(`func \w+\(\w+, \w+ \*time\.Time\) bool`)
	var sites []string

	// Act.
	for _, root := range []string{daemon, filepath.Join(daemon, loggingDir)} {
		err := repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			source, err := repofiles.ReadFile(path)
			if err != nil {
				return err
			}
			for range shape.FindAll(source, -1) {
				sites = append(sites, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Assert.
	if want := []string{filepath.Join(daemon, loggingDir, "clock", "clocktest", "clocktest.go")}; !slices.Equal(sites, want) {
		t.Fatalf("optional instants are compared at %v, want only SameInstant in %v", sites, want)
	}
}
