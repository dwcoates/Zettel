package daemonrules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestNoOtherPackageDeclaresItsOwnWaitingClock pins the call sites to the one
// shape: a package that hand-rolls its own Now/After clock fails here, and
// takes clock.Clock (zettel/logging/clock, or an alias of it) instead.
func TestNoOtherPackageDeclaresItsOwnWaitingClock(t *testing.T) {
	// Arrange.
	packages := filepath.Join(sourcescan.DaemonRoot(t), "internal")
	var offenders []string

	// Act.
	err := repofiles.WalkDir(packages, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "After(d time.Duration) <-chan time.Time") {
			offenders = append(offenders, path)
		}
		return nil
	})

	// Assert.
	if err != nil {
		t.Fatalf("walking the daemon's packages: %v", err)
	}
	if len(offenders) != 0 {
		t.Fatalf("hand-rolled clocks in %v; take clock.Clock", offenders)
	}
}

// pauseByHand is clock.Pause written out: a select answering nil for a timer's
// tick and the context's error for its end, in either order.
var pauseByHand = regexp.MustCompile(`case <-\w+\.C:\n\s*return nil\n\s*case <-ctx\.Done\(\):\n\s*return ctx\.Err\(\)|case <-ctx\.Done\(\):\n\s*return ctx\.Err\(\)\n\s*case <-\w+\.C:\n\s*return nil`)

// TestNoSiteHandRollsThePause pins the daemon's commands and packages to the
// one wait bounded by a context.
func TestNoSiteHandRollsThePause(t *testing.T) {
	daemon := sourcescan.DaemonRoot(t)
	for _, root := range []string{filepath.Join(daemon, "internal"), filepath.Join(daemon, "cmd")} {
		// Act.
		err := repofiles.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			body, err := repofiles.ReadFile(path)
			if err != nil {
				return err
			}

			// Assert.
			if pauseByHand.Match(body) && filepath.Base(path) != "clock.go" {
				t.Errorf("%s hand-rolls clock.Pause", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
}
