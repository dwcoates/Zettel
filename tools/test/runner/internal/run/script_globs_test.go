package run

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/testdir"
)

// toolScriptGlobs name the shell scripts of tools/'s groups, the directories
// under a group included. Every script scan of this package reads them, so a
// scan cannot miss a depth another one reads.
var toolScriptGlobs = []string{
	"tools/*/*.sh",
	"tools/*/*/*.sh",
}

// inRoot is each repository-relative glob as a path under root.
func inRoot(root string, globs []string) []string {
	rooted := make([]string, len(globs))
	for i, glob := range globs {
		rooted[i] = filepath.Join(root, filepath.FromSlash(glob))
	}
	return rooted
}

func TestInRootPutsEachGlobUnderTheRoot(t *testing.T) {
	// Act
	rooted := inRoot("/repo", []string{"tools/*/*.sh", "bin/*.sh"})

	// Assert
	want := []string{filepath.Join("/repo", "tools", "*", "*.sh"), filepath.Join("/repo", "bin", "*.sh")}
	if !slices.Equal(rooted, want) {
		t.Fatalf("inRoot = %v, want %v", rooted, want)
	}
}

func TestTheToolScriptGlobsMatchEveryScriptOfTheGroups(t *testing.T) {
	// Arrange
	repo := testdir.RepoRoot(t)
	matched := map[string]bool{}
	for _, glob := range toolScriptGlobs {
		matches, err := filepath.Glob(filepath.Join(repo, glob))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range matches {
			matched[path] = true
		}
	}

	// Act
	var missed []string
	err := filepath.WalkDir(filepath.Join(repo, "tools"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// The runner and the service are Go modules, not groups of scripts.
		if entry.IsDir() && (path == filepath.Join(repo, "tools", "test", "runner") || path == filepath.Join(repo, "tools", "test", "service")) {
			return filepath.SkipDir
		}
		if !entry.IsDir() && strings.HasSuffix(path, ".sh") && !matched[path] {
			missed = append(missed, path)
		}
		return nil
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(matched) == 0 || len(missed) > 0 {
		t.Fatalf("toolScriptGlobs matched %d scripts and missed %v", len(matched), missed)
	}
}
