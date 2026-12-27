package testdir

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"zettel/testrun/internal/rootmarker"
)

func TestHereIsThePackageDirectory(t *testing.T) {
	// Act
	got := Here(t)

	// Assert: this file sits in the directory Here names.
	if _, err := os.Stat(filepath.Join(got, "testdir_test.go")); err != nil {
		t.Fatalf("Here() = %q, which does not hold this test: %v", got, err)
	}
}

func TestRepoRootHoldsTheMarkerAndThisModule(t *testing.T) {
	// Act
	got := RepoRoot(t)

	// Assert
	for _, held := range []string{rootmarker.File, "tools/test/runner/go.mod"} {
		if _, err := os.Stat(filepath.Join(got, filepath.FromSlash(held))); err != nil {
			t.Fatalf("RepoRoot() = %q, which holds no %s: %v", got, held, err)
		}
	}
}

func TestRootFrom(t *testing.T) {
	tests := []struct {
		name string
		// marked are the marked directories and dir the start, all beneath
		// the test's directory; want is "" when no ancestor is marked.
		marked []string
		dir    string
		want   string
	}{
		{"the root itself", []string{"r"}, "r", "r"},
		{"a package below it", []string{"r"}, "r/tools/test/runner/internal/run", "r"},
		{"the nearest of two", []string{"r", "r/x"}, "r/x/y", "r/x"},
		{"a tree with no marker", nil, "elsewhere/testrun", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tmp := t.TempDir()
			for _, dir := range tt.marked {
				file := filepath.Join(tmp, dir, filepath.FromSlash(rootmarker.File))
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(tmp, tt.dir)

			// Act
			got, err := rootFrom(dir)

			// Assert
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), dir) {
					t.Fatalf("rootFrom(%q) = (%q, %v), want an error naming the start", dir, got, err)
				}
				return
			}
			if want := filepath.Join(tmp, tt.want); err != nil || got != want {
				t.Fatalf("rootFrom(%q) = (%q, %v), want %q", dir, got, err, want)
			}
		})
	}
}

// TestNoGoTestFindsItselfByItsCompiledPath holds every Go source of the
// module to this package: runtime.Caller's file is empty of the absolute path
// under -trimpath, so a test locating itself by it breaks every run.
func TestNoGoTestFindsItselfByItsCompiledPath(t *testing.T) {
	// Arrange
	module := RepoRoot(t)
	self := filepath.Join(Here(t), "testdir_test.go")
	var sources []string
	err := filepath.WalkDir(module, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && path != self {
			sources = append(sources, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		t.Fatal("found no sources to scan: the layout this test assumes moved")
	}

	// Act
	var offenders []string
	for _, path := range sources {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1024*1024), 1024*1024)
		for n := 1; sc.Scan(); n++ {
			if strings.Contains(sc.Text(), "runtime.Caller(") {
				rel, _ := filepath.Rel(module, path)
				offenders = append(offenders, rel+":"+strconv.Itoa(n))
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		f.Close()
	}

	// Assert
	if len(offenders) > 0 {
		t.Fatalf("runtime.Caller's file is no absolute path under -trimpath; find files from the working directory (testdir.Here) instead:\n%s", strings.Join(offenders, "\n"))
	}
}
