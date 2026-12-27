package agreements

import (
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"zettel/daemon/internal/userenv"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEditorNamesAreTheOnesTheDoomAdapterNames holds the daemon's list of an
// Emacs's own configuration variables equal to the one Emacs drops from the
// daemon it starts: a name in one list alone would reach some daemons.
func TestEditorNamesAreTheOnesTheDoomAdapterNames(t *testing.T) {
	// Arrange
	text, err := repofiles.ReadFile(filepath.Join(sourcescan.RepoRoot(t), "src", "emacs", "doom", "app", "zettel", "adapter-ui.el"))
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`\(setq zettel-workspace-daemon-editor-env-names\s+'\(([^)]*)\)`).FindSubmatch(text)
	if list == nil {
		t.Fatal("the Doom adapter sets no zettel-workspace-daemon-editor-env-names")
	}

	// Act
	var names []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(list[1], -1) {
		names = append(names, string(m[1]))
	}

	// Assert
	if !slices.Equal(names, userenv.EditorNames) {
		t.Fatalf("the Doom adapter names %v, the daemon %v; want one list", names, userenv.EditorNames)
	}
}
