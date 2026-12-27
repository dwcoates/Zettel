package goscans

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/testrun/roster"
)

// goTrees are the repository's Go trees (roster.GoTrees) as absolute
// directories. A tree holding no Go file fails the test: a scan of nothing
// proves nothing. A tree the unit may not read fails it too.
func goTrees(t *testing.T) []string {
	t.Helper()
	root := sourcescan.RepoRoot(t)
	var out []string
	for _, tree := range roster.GoTrees {
		dir := filepath.Join(root, tree)
		holds, err := holdsGo(dir)
		if err != nil {
			t.Fatalf("read the Go tree %s: %v", tree, err)
		}
		if !holds {
			t.Fatalf("the Go tree %s holds no Go file; drop it from roster.GoTrees", tree)
		}
		out = append(out, dir)
	}
	return out
}

// holdsGo reports whether a Go file lies anywhere under dir.
func holdsGo(dir string) (bool, error) {
	found := false
	err := repofiles.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// walkTrees is repofiles.WalkDir over each of trees in turn.
func walkTrees(trees []string, fn fs.WalkDirFunc) error {
	for _, tree := range trees {
		if err := repofiles.WalkDir(tree, fn); err != nil {
			return err
		}
	}
	return nil
}

// reposcansDir is this module's directory: a scan for a forbidden spelling
// skips it, since the scans spell what they look for.
func reposcansDir(root string) string { return filepath.Join(root, "src", "daemon", "reposcans") }

func TestHoldsGo(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		want    bool
		wantErr bool
	}{
		{name: "a Go file beneath it", file: "a/b/x.go", want: true},
		{name: "only other files", file: "a/x.md"},
		{name: "a missing directory", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := filepath.Join(t.TempDir(), "tree")
			if tt.file != "" {
				path := filepath.Join(dir, tt.file)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := holdsGo(dir)

			// Assert
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("holdsGo = %v, %v; want %v, an error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestWalkTreesStopsAtTheFirstFailure(t *testing.T) {
	// Arrange
	good, missing := t.TempDir(), filepath.Join(t.TempDir(), "gone")
	var visited []string

	// Act
	err := walkTrees([]string{good, missing, good}, func(path string, _ fs.DirEntry, err error) error {
		visited = append(visited, path)
		return err
	})

	// Assert
	if err == nil || len(visited) != 2 {
		t.Fatalf("walkTrees visited %v and answered %v; want the missing tree's failure after one good tree", visited, err)
	}
}
