package confine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
)

func TestAddAllPlacesEveryPlacementOfTheOtherSet(t *testing.T) {
	// Arrange
	a, b := confine.NewInputSet(), confine.NewInputSet()
	for _, err := range []error{a.AddFile("x/a.go"), b.AddFile("y/b.go"), b.AddDir("y"), b.AddFlatDir("z"), b.AddTree("t"), b.AddGenerated("g"), b.AddText("gen/x.pb.go")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	a.AddAll(b)

	// Assert
	if !slices.Equal(a.Files(), []string{"x/a.go", "y/b.go"}) || !slices.Equal(a.Dirs(), []string{"y"}) ||
		!slices.Equal(a.FlatDirs(), []string{"z"}) || !slices.Equal(a.Trees(), []string{"t"}) || !slices.Equal(a.Generated(), []string{"g"}) ||
		!slices.Equal(a.Texts(), []string{"gen/x.pb.go"}) {
		t.Fatalf("set = files %v dirs %v flats %v trees %v generated %v texts %v", a.Files(), a.Dirs(), a.FlatDirs(), a.Trees(), a.Generated(), a.Texts())
	}
	if len(b.Files()) != 1 {
		t.Fatal("AddAll changed the other set")
	}
}

func TestRefusedPathsTravelWithTheSet(t *testing.T) {
	// Arrange
	a, b := confine.NewInputSet(), confine.NewInputSet()
	if err := b.Refuse([]string{"web/dist/", "bin/built"}); err != nil {
		t.Fatal(err)
	}

	// Act
	a.AddAll(b)

	// Assert
	if want := []string{"bin/built", "web/dist"}; !slices.Equal(a.Refused(), want) {
		t.Fatalf("Refused = %v, want %v", a.Refused(), want)
	}
}

func TestPathsKnownToBeAbsentTravelWithTheSet(t *testing.T) {
	// Arrange
	a, b := confine.NewInputSet(), confine.NewInputSet()
	for _, err := range []error{a.AddAbsent("web/tsconfig.json"), b.AddAbsent("web/node_modules")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		path string
		want bool
	}{
		{"web/tsconfig.json", true},
		{"web/node_modules", true},
		{"web/node_modules/.bin/env", true},
		{"web/node_modules.md", false},
		{"web", false},
		{".", false},
	}

	// Act
	a.AddAll(b)

	// Assert
	if want := []string{"web/node_modules", "web/tsconfig.json"}; !slices.Equal(a.Absent(), want) {
		t.Fatalf("Absent = %v, want %v", a.Absent(), want)
	}
	if a.Size() != 0 || a.Contains("web/tsconfig.json") {
		t.Error("a path known to be absent counts as an input")
	}
	for _, tt := range tests {
		if got := a.KnownAbsent(tt.path); got != tt.want {
			t.Errorf("KnownAbsent(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestAboveIsEveryDirectoryOverAPlacement(t *testing.T) {
	// Arrange
	s := confine.NewInputSet()
	for _, err := range []error{s.AddFile("a/b/f"), s.AddText("t/x"), s.AddDir("l/m"), s.AddFlatDir("p/q"), s.AddTree("r/s"),
		s.AddGenerated("g/out"), s.AddAbsent("n/one"), s.Refuse([]string{"i/gone"})} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	got := s.Above()

	// Assert
	if want := []string{".", "a", "a/b", "g", "l", "p", "r", "t"}; !slices.Equal(got, want) {
		t.Fatalf("Above = %v, want %v", got, want)
	}
}

func TestRefuseFailsOnAPathOutsideTheCheckout(t *testing.T) {
	// Act
	err := confine.NewInputSet().Refuse([]string{"../elsewhere"})

	// Assert
	if err == nil {
		t.Fatal("a path outside the checkout was accepted")
	}
}

func TestATextIsReadableAndListedBesideTheTreeThatHoldsIt(t *testing.T) {
	// Arrange
	s := confine.NewInputSet()
	for _, err := range []error{s.AddText("alone/a.txt"), s.AddText("gen/x.pb.go"), s.AddTree("gen")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	texts, readable, size := s.Texts(), s.Contains("alone/a.txt"), s.Size()

	// Assert
	if want := []string{"alone/a.txt", "gen/x.pb.go"}; !slices.Equal(texts, want) || !readable || size != 3 {
		t.Fatalf("Texts = %v, readable = %v, Size = %d, want %v, true and 3", texts, readable, size, want)
	}
}

func TestATextTheRunProducesIsAnOverlap(t *testing.T) {
	// Arrange
	s := confine.NewInputSet()
	for _, err := range []error{s.AddText("out/x.txt"), s.AddGenerated("out")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	err := s.Overlap()

	// Assert
	if err == nil {
		t.Fatal("a file both produced by the run and read as a hashed text was accepted")
	}
}

func TestContains(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"pkg/a.go", true},
		{"pkg/sub/deep.go", false},
		{"prompts/p.md", true},
		{"pkg/gen/out.js", true},
		{"go.mod", true},
		{"other/x.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			// Act
			got := confinetest.BaseSet(t).Contains(tt.path)

			// Assert
			if got != tt.want {
				t.Fatalf("Contains(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func write(t *testing.T, root, p, body string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, root, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(root, filepath.FromSlash(p)), mode); err != nil {
		t.Fatal(err)
	}
}

// removeAll deletes the repository-relative path rel under root.
func removeAll(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadSuffixesTravelWithTheSetAndLeaveItsSubtrees(t *testing.T) {
	// Arrange
	from, set := confine.NewInputSet(), confine.NewInputSet()
	for _, err := range []error{from.AddTree("a"), from.AddGenerated("a/made"), from.AddFile("b.md"), from.AddUnread(".md")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Act
	set.AddAll(from)

	// Assert
	if got := set.Unread(); !slices.Equal(got, []string{".md"}) {
		t.Fatalf("unread = %q, want .md", got)
	}
	for p, want := range map[string]bool{"a/x.sh": true, "a/x.md": false, "a/deep/x.md": false, "a/made/x.md": true, "b.md": true} {
		if got := set.Contains(p); got != want {
			t.Errorf("Contains(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestAnUnreadSuffixIsAFileNameSuffix(t *testing.T) {
	for _, suffix := range []string{"", ".", "md", ".m/d", `.m"d`} {
		t.Run(suffix, func(t *testing.T) {
			// Act
			err := confine.NewInputSet().AddUnread(suffix)

			// Assert
			if err == nil || !strings.Contains(err.Error(), "no file name suffix") {
				t.Fatalf("err = %v, want %q refused", err, suffix)
			}
		})
	}
}
