package repofiles

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/testenv"
)

func TestReadingsReadTheCheckoutOnce(t *testing.T) {
	tests := []struct {
		name    string
		outside bool
		want    string
	}{
		{name: "a file of the checkout is kept", want: "m/a.go"},
		{name: "a file outside it is read afresh", outside: true, want: "rewritten"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root, list := checkout(t)
			if tt.outside {
				list.Repo = filepath.Join(t.TempDir(), "elsewhere")
			}
			path := filepath.Join(root, "m", "a.go")
			var r readings
			if _, err := r.readFile(list, path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("rewritten"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := r.readFile(list, path)

			// Assert
			if err != nil || string(got) != tt.want {
				t.Fatalf("the second read = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestReadingsListADirectoryOfTheCheckoutOnce(t *testing.T) {
	// Arrange
	root, list := checkout(t)
	var r readings
	first, err := r.listDir(list, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	second, err := r.listDir(list, root)

	// Assert
	if err != nil || len(second) != len(first) {
		t.Fatalf("the second listing holds %d entries, %v; want the first's %d", len(second), err, len(first))
	}
}

func TestReadingsKeyARelativePathByWhereItLies(t *testing.T) {
	// Arrange: one spelling, two working directories.
	root, list := checkout(t)
	if err := os.WriteFile(filepath.Join(root, "m", "src", "a.go"), []byte("inner"), 0o644); err != nil {
		t.Fatal(err)
	}
	var r readings
	t.Chdir(filepath.Join(root, "m"))
	outer, outerErr := r.readFile(list, "a.go")
	t.Chdir(filepath.Join(root, "m", "src"))

	// Act
	inner, err := r.readFile(list, "a.go")

	// Assert
	if outerErr != nil || err != nil || string(outer) != "m/a.go" || string(inner) != "inner" {
		t.Fatalf("a.go read %q (%v) and %q (%v); want each directory's own", outer, outerErr, inner, err)
	}
}

func TestReadingsAnswerAFailedReadsError(t *testing.T) {
	// Arrange
	root, list := checkout(t)
	var r readings

	for range 2 {
		// Act
		_, err := r.readFile(list, filepath.Join(root, "absent.go"))

		// Assert
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want the file's absence each time", err)
		}
	}
}

// TestWalkVisitsWhatFilepathWalkDirDoes holds walk to the walk it stands in
// for, whatever its function answers.
func TestWalkVisitsWhatFilepathWalkDirDoes(t *testing.T) {
	tests := []struct {
		name string
		root string
		// answer is what the walk's function answers at a base name.
		answer map[string]error
	}{
		{name: "every entry", root: "m"},
		{name: "a skipped directory", root: "m", answer: map[string]error{"dist": filepath.SkipDir}},
		{name: "the rest of a directory skipped at a file", root: "m", answer: map[string]error{"built": filepath.SkipDir}},
		{name: "the walk ended early", root: "m", answer: map[string]error{"b.go": filepath.SkipAll}},
		{name: "a failure", root: "m", answer: map[string]error{"b.go": errors.New("stop")}},
		{name: "a root that is a file", root: "m/a.go"},
		{name: "a missing root", root: "gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root, _ := checkout(t)
			visit := func(into *[]string) fs.WalkDirFunc {
				return func(path string, d fs.DirEntry, err error) error {
					*into = append(*into, path)
					if err != nil {
						return err
					}
					return tt.answer[d.Name()]
				}
			}
			var want, got []string
			wantErr := filepath.WalkDir(filepath.Join(root, tt.root), visit(&want))

			// Act
			err := walk(filepath.Join(root, tt.root), os.ReadDir, visit(&got))

			// Assert
			if !slices.Equal(got, want) || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
				t.Fatalf("walk visited %v (%v); filepath.WalkDir visits %v (%v)", got, err, want, wantErr)
			}
		})
	}
}

func TestWalkHandsAFailedListingToItsFunction(t *testing.T) {
	refused := errors.New("refused")
	tests := []struct {
		name   string
		answer error
		want   error
	}{
		{name: "the function's failure ends the walk", answer: refused, want: refused},
		{name: "a skip goes on", answer: filepath.SkipDir},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var handed error

			// Act
			err := walk(t.TempDir(), func(string) ([]os.DirEntry, error) { return nil, refused }, func(_ string, _ fs.DirEntry, err error) error {
				if err == nil {
					return nil
				}
				handed = err
				return tt.answer
			})

			// Assert
			if handed != refused || err != tt.want {
				t.Fatalf("the function was handed %v and the walk answered %v; want %v, %v", handed, err, refused, tt.want)
			}
		})
	}
}

func TestAGlobOfADirectoryItMayNotReadFails(t *testing.T) {
	// Arrange
	root, list := checkout(t)
	dir := filepath.Join(root, "m", "src")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Error(err)
		}
	})

	// Act
	_, err := glob(list, filepath.Join(dir, "*.go"))

	// Assert
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("err = %v, want the refusal, never an empty match", err)
	}
}

func TestAGlobOverSeveralDirectoriesIsRefused(t *testing.T) {
	// Arrange
	root, list := checkout(t)

	// Act
	_, err := glob(list, filepath.Join(root, "*", "a.go"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "wildcard among the directories") {
		t.Fatalf("err = %v, want the wildcard refused", err)
	}
}

func TestInsideCheckout(t *testing.T) {
	list := testenv.IgnoredList{Repo: "/w/repo"}
	tests := []struct {
		name, abs, rel string
		inside         bool
	}{
		{name: "the root", abs: "/w/repo", rel: ".", inside: true},
		{name: "a file in it", abs: "/w/repo/a/b.go", rel: "a/b.go", inside: true},
		{name: "a sibling whose name begins with it", abs: "/w/repo-2/a.go"},
		{name: "its parent", abs: "/w"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			rel, inside := insideCheckout(list, tt.abs)

			// Assert
			if inside != tt.inside || (inside && rel != tt.rel) {
				t.Fatalf("insideCheckout = %q, %v; want %q, %v", rel, inside, tt.rel, tt.inside)
			}
		})
	}
}
