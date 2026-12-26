package agreements

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// The realtests run by hand, so nothing else notices when a log record, a
// function or a key one of them relies on is renamed or removed. Each is
// declared in e2e/realtest/relies.json with the file that declares it and the
// declaration's own text, and the acts read them from there.
func TestEveryThingTheRealtestsRelyOnIsStillDeclared(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	list, err := repofiles.ReadFile(filepath.Join(root, "e2e", "realtest", "relies.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID, Kind, Name, File, Declaration string
	}
	if err := json.Unmarshal(list, &entries); err != nil {
		t.Fatalf("relies.json does not parse: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("relies.json declares nothing, so the check would hold nothing")
	}

	for _, entry := range entries {
		// Act
		source, err := repofiles.ReadFile(filepath.Join(root, filepath.FromSlash(entry.File)))

		// Assert
		switch {
		case err != nil:
			t.Errorf("the realtests' %s %q: read %s: %v", entry.Kind, entry.ID, entry.File, err)
		case !strings.Contains(entry.Declaration, entry.Name):
			t.Errorf("the realtests' %s %q: its declaration %q does not hold its name %q",
				entry.Kind, entry.ID, entry.Declaration, entry.Name)
		case !strings.Contains(string(source), entry.Declaration):
			t.Errorf("the realtests' %s %q (%q) is gone from %s: %q is not there. Change e2e/realtest/relies.json "+
				"to what the code declares now, and check the act that reads it",
				entry.Kind, entry.ID, entry.Name, entry.File, entry.Declaration)
		}
	}
}
