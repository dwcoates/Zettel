package reposcans

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// notOurModules are the directories whose go.mod files are a test's input or
// another project's, never modules the repository builds.
var notOurModules = []string{"node_modules", "testdata", "fixture", "fixtures"}

// goModules answers the directory of every go.mod under root, relative to
// root and sorted, but for those in notOurModules.
func goModules(root string) ([]string, error) {
	var out []string
	err := repofiles.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains(notOurModules, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(out)
	return out, err
}

var usedModule = regexp.MustCompile(`(?m)^(?:use)?\s*(\./\S+)`)

// usedModules answers the directories a go.work's text uses, sorted.
func usedModules(work string) []string {
	var out []string
	for _, m := range usedModule.FindAllStringSubmatch(work, -1) {
		out = append(out, path.Clean(m[1]))
	}
	slices.Sort(out)
	return out
}

// TestEveryGoModuleIsInTheWorkspace holds go.work to every module of the
// repository: the runner compares only the modules go.work names
// (tools/test/runner/internal/gowork), so one it leaves out could require another
// version of a shared dependency unseen.
func TestEveryGoModuleIsInTheWorkspace(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)
	work, err := repofiles.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	modules, err := goModules(root)

	// Assert.
	if err != nil {
		t.Fatalf("scan the repository's Go modules: %v", err)
	}
	if used := usedModules(string(work)); !slices.Equal(modules, used) {
		t.Errorf("go.work must use every Go module of the repository:\n  modules: %s\n  go.work: %s", strings.Join(modules, " "), strings.Join(used, " "))
	}
}

func TestGoModules(t *testing.T) {
	// Arrange.
	root := t.TempDir()
	for _, p := range []string{"b/go.mod", "a/sub/go.mod", "a/go.sum", "a/testdata/m/go.mod", "x/node_modules/m/go.mod", "fixture/go.mod", "x/fixtures/go.mod"} {
		file := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act.
	got, err := goModules(root)

	// Assert.
	if want := []string{"a/sub", "b"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("goModules = %v, %v; want %v", got, err, want)
	}
}

func TestUsedModules(t *testing.T) {
	// Act.
	got := usedModules("// ./not/this\ngo 1.24.0\n\nuse ./z\nuse (\n\t./b/c // why\n\t./a\n)\n")

	// Assert.
	if want := []string{"a", "b/c", "z"}; !slices.Equal(got, want) {
		t.Fatalf("usedModules = %v, want %v", got, want)
	}
}
