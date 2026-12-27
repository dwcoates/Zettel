package reuse

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/command/commandtest"
)

func TestTheHostListsAWholeRunByOneCommandAndANarrowedOneAlone(t *testing.T) {
	// Arrange: a go that records what it was asked and answers no package.
	repo := newOneListing(t).repo
	asked := filepath.Join(t.TempDir(), "asked")
	t.Setenv("ASKED", asked)
	commandtest.OnPath(t, "go", "#!/bin/sh\necho \"$GOWORK $*\" >> \"$ASKED\"\n")
	write(t, repo, "src/daemon/go.mod", "module zettel/daemon\n")
	seats := &seatLedger{}
	narrowed, whole := hostGoLists(repo, seats)
	daemon := filepath.Join(repo, "src", "daemon")

	// Act
	_, wholeErr := whole(daemon, "", true, everyPackage)
	_, againErr := whole(filepath.Join(repo, "tools", "test", "runner"), "", false, ".")
	_, narrowedErr := narrowed(daemon, "", true, everyPackage)

	// Assert
	if wholeErr == nil || againErr == nil || narrowedErr != nil {
		t.Fatalf("answered %v, %v, %v; want the two asks of the empty one listing refused", wholeErr, againErr, narrowedErr)
	}
	said, err := os.ReadFile(asked)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(said)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "./src/daemon/...") || !strings.Contains(lines[0], "./tools/test/runner/...") || !strings.HasPrefix(lines[1], "off list ") {
		t.Fatalf("go was asked %q, want one listing of every module, then daemon's alone", lines)
	}
	want := []string{"hold " + PlanningListID(repo) + " 1 1.1", "release " + PlanningListID(repo), "hold " + PlanningListID(daemon) + " 1 1.1", "release " + PlanningListID(daemon)}
	if !slices.Equal(seats.events, want) {
		t.Fatalf("seats = %q, want %q", seats.events, want)
	}
}
