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

// documentSet places a/ as a tree with a/made/ generated in it, flat/ flat and
// named/x.md by its path.
func documentSet(t *testing.T) *confine.InputSet {
	t.Helper()
	s := confine.NewInputSet()
	for _, err := range []error{s.AddTree("a"), s.AddGenerated("a/made"), s.AddFlatDir("flat"), s.AddFile("named/x.md"), s.AddDir("listed")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestADocumentIsReadOnlyWhereSomethingSaysSo(t *testing.T) {
	nothing := func(*confine.InputSet) error { return nil }
	markdown := func(dir string) func(*confine.InputSet) error {
		return func(s *confine.InputSet) error { return s.AddMarkdown(dir) }
	}
	tests := []struct {
		name  string
		place func(*confine.InputSet) error
		path  string
		// reads is whether the set may read path, holds whether it places it.
		reads, holds bool
	}{
		{"a subtree's document", nothing, "a/x.md", false, true},
		{"a document deeper in a subtree", nothing, "a/deep/x.md", false, true},
		{"a flat directory's document", nothing, "flat/x.md", false, true},
		{"another file of a subtree", nothing, "a/x.sh", true, true},
		{"another file of a flat directory", nothing, "flat/x.go", true, true},
		{"a generated subtree's document", nothing, "a/made/x.md", true, true},
		{"a document placed by its path", nothing, "named/x.md", true, true},
		{"a document beside one placed by its path", nothing, "named/y.md", false, false},
		{"a listed directory's document", nothing, "listed/x.md", false, false},
		{"a subtree's document placed by its path", func(s *confine.InputSet) error { return s.AddFile("a/x.md") }, "a/x.md", true, true},
		{"a flat directory's document placed as text", func(s *confine.InputSet) error { return s.AddText("flat/x.md") }, "flat/x.md", true, true},
		{"a document of a subtree whose Markdown is data", markdown("a"), "a/deep/x.md", true, true},
		{"a document of the part whose Markdown is data", markdown("a/deep"), "a/deep/x.md", true, true},
		{"a document outside the part whose Markdown is data", markdown("a/deep"), "a/x.md", false, true},
		{"a flat directory's document, the Markdown over it being data", markdown("."), "flat/x.md", true, true},
		{"a document no directory holds, the Markdown over it being data", markdown("."), "other/x.md", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			set := documentSet(t)
			if err := tt.place(set); err != nil {
				t.Fatal(err)
			}

			// Act
			reads, holds := set.Contains(tt.path), set.Holds(tt.path)

			// Assert
			if reads != tt.reads || holds != tt.holds {
				t.Fatalf("Contains, Holds(%s) = %v, %v; want %v, %v", tt.path, reads, holds, tt.reads, tt.holds)
			}
		})
	}
}

func TestADocumentPlacedByItsPathIsListedThoughADirectoryHoldsIt(t *testing.T) {
	tests := []struct {
		name, markdown, file string
		want                 []string
	}{
		{"a document its subtree leaves unread", "", "a/x.md", []string{"a/x.md", "named/x.md"}},
		{"a document its flat directory leaves unread", "", "flat/x.md", []string{"flat/x.md", "named/x.md"}},
		{"a document its subtree reads", "a", "a/x.md", []string{"named/x.md"}},
		{"another file of the subtree", "", "a/x.sh", []string{"named/x.md"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			set := documentSet(t)
			if err := set.AddFile(tt.file); err != nil {
				t.Fatal(err)
			}
			if tt.markdown != "" {
				if err := set.AddMarkdown(tt.markdown); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got := set.Files()

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMarkdownTravelsWithTheSetAndReadsNoMoreThanItsDirectoriesHold(t *testing.T) {
	tests := []struct {
		dir          string
		trees, flats []string
		// reads is whether the directory lets anything be read.
		reads bool
	}{
		{dir: ".", trees: []string{"a"}, flats: []string{"flat"}, reads: true},
		{dir: "a", trees: []string{"a"}, reads: true},
		{dir: "a/deep", trees: []string{"a/deep"}, reads: true},
		{dir: "flat", flats: []string{"flat"}, reads: true},
		{dir: "flat/sub"},
		{dir: "listed"},
		{dir: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.dir, func(t *testing.T) {
			// Arrange
			from, set := documentSet(t), confine.NewInputSet()
			if err := from.AddMarkdown(tt.dir); err != nil {
				t.Fatal(err)
			}

			// Act
			set.AddAll(from)
			trees, flats := set.MarkdownRead()

			// Assert
			if !slices.Equal(set.Markdown(), []string{tt.dir}) {
				t.Errorf("Markdown = %q, want %q", set.Markdown(), tt.dir)
			}
			if !slices.Equal(trees, tt.trees) || !slices.Equal(flats, tt.flats) {
				t.Errorf("MarkdownRead = %q, %q; want %q, %q", trees, flats, tt.trees, tt.flats)
			}
			if got := set.ReadsMarkdownOf(tt.dir); got != tt.reads {
				t.Errorf("ReadsMarkdownOf = %v, want %v", got, tt.reads)
			}
		})
	}
}

func TestMarkdownOutsideTheCheckoutIsRefused(t *testing.T) {
	// Act
	err := confine.NewInputSet().AddMarkdown("../x")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "not a path inside the checkout") {
		t.Fatalf("err = %v, want the path refused", err)
	}
}
