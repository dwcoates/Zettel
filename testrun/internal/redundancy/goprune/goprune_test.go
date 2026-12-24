package goprune

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// pkg writes a package's files and answers its directory.
func pkg(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPrune(t *testing.T) {
	const head = "package shop\n\nimport \"testing\"\n\n"
	const kept = "func TestKept(t *testing.T) {}\n"
	cases := []struct {
		name  string
		files map[string]string
		// want are the files changed, "" for one removed.
		want    map[string]string
		helpers []string
	}{
		{
			name:  "the test and its comment",
			files: map[string]string{"a_test.go": head + "// TestGone says why.\nfunc TestGone(t *testing.T) {\n\tt.Log()\n} // done\n\n" + kept},
			want:  map[string]string{"a_test.go": head + kept},
		},
		{
			name: "helpers only it used, through each other and across files",
			files: map[string]string{
				"a_test.go": head + "func TestGone(t *testing.T) { one() }\n\n" + kept,
				"b_test.go": "package shop\n\nfunc one() { two(limit) }\n\nfunc stays() {}\n\nfunc two(int) {}\n\nvar limit = 3\n",
			},
			want: map[string]string{
				"a_test.go": head + kept,
				"b_test.go": "package shop\n\nfunc stays() {}\n",
			},
			helpers: []string{"b_test.go: one", "b_test.go: two", "b_test.go: limit"},
		},
		{
			name: "what nothing used stays, with what it uses",
			files: map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { one(); held{}.used() }\n\n" + kept +
				"\nfunc idle() { one(); _ = held{} }\n\nfunc one() {}\n\ntype held struct{}\n\nfunc (held) used() {}\n\nfunc (held) idle() { two() }\n\nfunc two() {}\n"},
			want: map[string]string{"a_test.go": head + kept +
				"\nfunc idle() { one(); _ = held{} }\n\nfunc one() {}\n\ntype held struct{}\n\nfunc (held) idle() { two() }\n\nfunc two() {}\n"},
			helpers: []string{"a_test.go: held.used"},
		},
		{
			name: "a method nothing used goes with its type",
			files: map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { _ = only{} }\n\n" + kept +
				"\ntype only struct{}\n\nfunc (only) idle() { two() }\n\nfunc two() {}\n"},
			want:    map[string]string{"a_test.go": head + kept},
			helpers: []string{"a_test.go: only", "a_test.go: only.idle", "a_test.go: two"},
		},
		{
			name: "an exported method given to the package's own type stays",
			files: map[string]string{
				"a.go":      "package shop\n\ntype cart struct{}\n",
				"a_test.go": head + "func TestGone(t *testing.T) { cart{}.String(); cart{}.seen() }\n\n" + kept + "\nfunc (cart) String() string { return \"\" }\n\nfunc (cart) seen() {}\n",
			},
			want:    map[string]string{"a_test.go": head + kept + "\nfunc (cart) String() string { return \"\" }\n"},
			helpers: []string{"a_test.go: cart.seen"},
		},
		{
			name: "an import for its effect outlives its file's tests",
			files: map[string]string{
				"a_test.go": "package shop\n\nimport (\n\t\"testing\"\n\n\t_ \"x.org/driver\"\n)\n\nfunc TestGone(t *testing.T) {}\n",
				"b_test.go": head + kept,
			},
			want: map[string]string{"a_test.go": "package shop\n\nimport (\n\t_ \"x.org/driver\"\n)\n"},
		},
		{
			name:  "a helper another test uses stays",
			files: map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { one() }\n\nfunc TestKept(t *testing.T) { one() }\n\nfunc one() {}\n"},
			want:  map[string]string{"a_test.go": head + "func TestKept(t *testing.T) { one() }\n\nfunc one() {}\n"},
		},
		{
			name:    "a local variable of a helper's name is no use of it",
			files:   map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { one() }\n\nfunc TestKept(t *testing.T) { one := 1; _ = one }\n\nfunc one() {}\n"},
			want:    map[string]string{"a_test.go": head + "func TestKept(t *testing.T) { one := 1; _ = one }\n"},
			helpers: []string{"a_test.go: one"},
		},
		{
			name:    "a file nothing is left in",
			files:   map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { one() }\n\nfunc one() {}\n", "b_test.go": head + kept},
			want:    map[string]string{"a_test.go": ""},
			helpers: []string{"a_test.go: one"},
		},
		{
			name: "imports only it used, by path, version and alias",
			files: map[string]string{"a_test.go": "package shop\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n\n\tn \"net\"\n\t\"os\"\n\t\"x.org/yaml/v3\"\n)\n\n" +
				"func TestGone(t *testing.T) { os.Exit(n.X(yaml.Y)) }\n\n" + kept},
			want: map[string]string{"a_test.go": "package shop\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n)\n\n" + kept},
		},
		{
			name:  "an import whose name is a kept test's variable",
			files: map[string]string{"a_test.go": "package shop\n\nimport (\n\t\"path\"\n\t\"testing\"\n)\n\nfunc TestGone(t *testing.T) { path.Base(\"\") }\n\nfunc TestKept(t *testing.T) { path := t; path.Log() }\n"},
			want:  map[string]string{"a_test.go": "package shop\n\nimport (\n\t\"testing\"\n)\n\nfunc TestKept(t *testing.T) { path := t; path.Log() }\n"},
		},
		{
			name: "a type goes with its methods, and one that stays loses what nothing calls",
			files: map[string]string{
				"a_test.go": head + "func TestGone(t *testing.T) { only{}.run(); both{}.gone() }\n\nfunc TestKept(t *testing.T) { both{}.kept() }\n\n" +
					"type only struct{}\n\nfunc (only) run() {}\n\ntype both struct{}\n\nfunc (both) gone() {}\n\nfunc (both) kept() {}\n\nfunc (*both) Close() {}\n\nfunc (both) seal() {}\n",
				"a.go": "package shop\n\ntype sealed interface{ seal() }\n",
			},
			want: map[string]string{"a_test.go": head + "func TestKept(t *testing.T) { both{}.kept() }\n\n" +
				"type both struct{}\n\nfunc (both) kept() {}\n\nfunc (*both) Close() {}\n\nfunc (both) seal() {}\n"},
			helpers: []string{"a_test.go: only", "a_test.go: only.run", "a_test.go: both.gone"},
		},
		{
			name: "one line of a var group, and never of a const group",
			files: map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { t.Log(a, x) }\n\nfunc TestKept(t *testing.T) { t.Log(b, y) }\n\n" +
				"var (\n\ta = 1 // one\n\tb = 2\n)\n\nconst (\n\tx = iota\n\ty\n)\n"},
			want:    map[string]string{"a_test.go": head + "func TestKept(t *testing.T) { t.Log(b, y) }\n\nvar (\n\tb = 2\n)\n\nconst (\n\tx = iota\n\ty\n)\n"},
			helpers: []string{"a_test.go: a"},
		},
		{
			name: "a var group with nothing left",
			files: map[string]string{"a_test.go": head + "func TestGone(t *testing.T) { t.Log(a, b) }\n\n" + kept +
				"\n// Both.\nvar (\n\ta = 1\n\tb = 2\n)\n"},
			want:    map[string]string{"a_test.go": head + kept},
			helpers: []string{"a_test.go: a", "a_test.go: b"},
		},
		{
			name: "a helper the external tests use stays",
			files: map[string]string{
				"a_test.go": head + "func TestGone(t *testing.T) { Shared() }\n\nfunc Shared() {}\n",
				"b_test.go": "package shop_test\n\nimport (\n\t\"testing\"\n\n\t\"x.org/shop\"\n)\n\nfunc TestKept(t *testing.T) { shop.Shared() }\n",
			},
			want: map[string]string{"a_test.go": "package shop\n\nfunc Shared() {}\n"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := pkg(t, tc.files)

			// Act
			r, err := Prune(dir, []string{"TestGone"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			lines := 0
			for p, src := range r.Files {
				name := filepath.Base(p)
				got[name] = string(src)
				lines += strings.Count(tc.files[name], "\n") - strings.Count(string(src), "\n")
			}
			if !reflect.DeepEqual(got, tc.want) {
				for name := range maps.Keys(got) {
					t.Errorf("%s is\n%s\nwant\n%s", name, got[name], tc.want[name])
				}
				t.Fatalf("%d files changed, want %d", len(got), len(tc.want))
			}
			if !reflect.DeepEqual(r.Helpers, tc.helpers) || r.Tests != 1 || r.Lines != lines {
				t.Errorf("%d tests, helpers %q and %d lines gone, want 1, %q and %d", r.Tests, r.Helpers, r.Lines, tc.helpers, lines)
			}
		})
	}
}

func TestPruneRefuses(t *testing.T) {
	const head = "package shop\n\nimport \"testing\"\n\n"
	cases := []struct{ name, src, want string }{
		{"a test another starts by its name", head + "func TestGone(t *testing.T) {}\n\nfunc TestCaller(t *testing.T) { start(\"-test.run=^TestGone$\") }\n\nfunc start(string) {}\n", "a_test.go: TestCaller names TestGone in a string"},
		{"a test the package does not hold", head + "func TestOther(t *testing.T) {}\n", "holds no such test: TestGone"},
		{"a source that does not parse", "package", "a_test.go"},
		{"an import whose name its path does not show", "package shop\n\nimport (\n\t\"testing\"\n\n\t\"x.org/go-yaml\"\n)\n\nfunc TestGone(t *testing.T) { yaml.X() }\n\nvar x = 1\n", "x.org/go-yaml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := pkg(t, map[string]string{"a_test.go": tc.src})

			// Act
			_, err := Prune(dir, []string{"TestGone"})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestWriteSaysWhatItCouldNotDo(t *testing.T) {
	// Arrange
	r := Result{Files: map[string][]byte{filepath.Join(t.TempDir(), "none_test.go"): nil}}

	// Act
	err := r.Write()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "none_test.go") {
		t.Fatalf("err = %v, want one naming the file", err)
	}
}
