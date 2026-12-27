package reposcans

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
	"zettel/testrun/roster"
)

// goFilesOutside answers every .go file under root that lies in none of
// trees, relative to root and sorted, and how many .go files it saw in all.
// Fetched packages (node_modules) are not the repository's own.
func goFilesOutside(root string, trees []string) (outside []string, seen int, err error) {
	err = repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		seen++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !slices.ContainsFunc(trees, func(tree string) bool { return strings.HasPrefix(rel, tree) }) {
			outside = append(outside, rel)
		}
		return nil
	})
	slices.Sort(outside)
	return outside, seen, err
}

// TestEveryGoFileLiesInADeclaredGoTree holds roster.GoTrees to the
// repository: goscans reads those trees alone and reruns only when one of them
// changes, so a Go file outside them would be gofmt's and every other scan's
// blind spot. This scan reads the whole repository, so it sees any new one.
func TestEveryGoFileLiesInADeclaredGoTree(t *testing.T) {
	// Act
	outside, seen, err := goFilesOutside(sourcescan.RepoRoot(t), roster.GoTrees)

	// Assert
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	if seen == 0 {
		t.Fatal("the repository holds no Go file; the walk read nothing")
	}
	if len(outside) > 0 {
		t.Fatalf("no tree of roster.GoTrees holds these Go files, so src/daemon/reposcans/goscans never reads them; add their tree:\n%s", strings.Join(outside, "\n"))
	}
}

func TestGoFilesOutside(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  []string
		seen  int
	}{
		{name: "every file in a tree", files: []string{"a/x.go", "a/b/y.go"}, seen: 2},
		{name: "a file in no tree", files: []string{"a/x.go", "b/y.go"}, want: []string{"b/y.go"}, seen: 2},
		{name: "a file at the root", files: []string{"x.go"}, want: []string{"x.go"}, seen: 1},
		{name: "a directory whose name begins with a tree's", files: []string{"ab/x.go"}, want: []string{"ab/x.go"}, seen: 1},
		{name: "a file that is not Go", files: []string{"b/x.md"}},
		{name: "a fetched package", files: []string{"b/node_modules/x.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			for _, rel := range tt.files {
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, seen, err := goFilesOutside(root, []string{"a/"})

			// Assert
			if err != nil || seen != tt.seen || !slices.Equal(got, tt.want) {
				t.Fatalf("goFilesOutside = %v, %d, %v; want %v, %d", got, seen, err, tt.want, tt.seen)
			}
		})
	}
}
