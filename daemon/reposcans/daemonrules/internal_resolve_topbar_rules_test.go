package daemonrules

import (
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalResolveTopbarDir is the package these rules hold, under the daemon module's root.
const internalResolveTopbarDir = "internal/resolve/topbar"

func TestEverySelectionsErrorGoesThroughTheHelper(t *testing.T) {
	sourcescan.InPackage(t, internalResolveTopbarDir)
	// Arrange
	src, err := repofiles.ReadFile("selections.go")
	if err != nil {
		t.Fatalf("read selections.go: %v", err)
	}

	// Act: a record is direct whatever expression answers its logger.
	direct := strings.Count(string(src), ".Error(opSelections") +
		strings.Count(string(src), ".Log(dlog.LevelError, opSelections")

	// Assert: the only direct record is the helper's own.
	if direct != 1 || strings.Count(string(src), "r.selectionsError(ws, ") < 3 {
		t.Fatalf("selections.go has %d direct opSelections records, want only selectionsError's", direct)
	}
}
