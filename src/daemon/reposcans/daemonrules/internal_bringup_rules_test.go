package daemonrules

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalBringupDir is the package these rules hold, under the daemon module's root.
const internalBringupDir = "internal/bringup"

// TestTheStandDownClassificationHasOneHome pins that a start's error is told
// from a stand-down by sessionapi.IsStandDown alone: the three stand-down
// errors are tested together only there, and the bring-up tests none by hand.
func TestTheStandDownClassificationHasOneHome(t *testing.T) {
	// Act.
	home := sourcescan.Sites(t, "internal/sessionapi", "errors.Is(err, ErrNotServed)")
	byHand := sourcescan.Sites(t, internalBringupDir, "ErrNotServed)")
	used := sourcescan.Count(t, internalBringupDir, "IsStandDown(err)")

	// Assert.
	if !slices.Equal(home, []string{"bringup.go"}) || len(byHand) != 0 {
		t.Fatalf("ErrNotServed classified at %v in sessionapi and %v in bringup, want only IsStandDown in sessionapi/bringup.go", home, byHand)
	}
	if used < 1 {
		t.Fatalf("IsStandDown(err) called %d times in bringup, want the bring-up's own start to use it", used)
	}
}

// TestEveryBringUpMarkerRaiseGoesThroughRaiseMarkers pins that no boot or
// takeover raises the bring-up marker by hand: each raise goes through
// RaiseMarkers, so a start that runs no shim is never marked.
func TestEveryBringUpMarkerRaiseGoesThroughRaiseMarkers(t *testing.T) {
	sourcescan.InPackage(t, internalBringupDir)
	// Arrange
	handRaise := regexp.MustCompile(`BringingUp\([^)]*,\s*true\)`)
	var offenders []string
	for _, dir := range []string{"../boot", "../rollout"} {
		files, err := repofiles.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("Glob(%s): %v", dir, err)
		}
		if len(files) == 0 {
			t.Fatalf("no Go files under %s: the scan read nothing", dir)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := repofiles.ReadFile(file)
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", file, err)
			}
			// Act
			if handRaise.Match(src) {
				offenders = append(offenders, file)
			}
		}
	}

	// Assert
	if len(offenders) != 0 {
		t.Fatalf("files raising the bring-up marker by hand = %v, want every raise through bringup.RaiseMarkers", offenders)
	}
}
