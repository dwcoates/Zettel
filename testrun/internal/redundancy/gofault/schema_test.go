package gofault

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A SITE THE COMPILER WOULD REFUSE IS DROPPED ALONE: here a shift's constant,
// which no helper of an unnamed foreign type can take, beside sites that
// stand.
func TestASiteThatDoesNotTypeCheckIsDroppedAlone(t *testing.T) {
	// Act: comparable but unordered through a type parameter's core.
	s, out := rewriteOf(t, `package p
type num interface{ ~int | ~complex128 }
func add[T num](a, b T) T { return a + b }
func f(n int) int { return n - 1 }
`)

	// Assert
	if s.Skipped != 1 || strings.Join(ops(s), ";") != "- -> +" {
		t.Fatalf("faults %q, %d dropped\n%s", ops(s), s.Skipped, out)
	}
	if !strings.Contains(out, "return a + b") {
		t.Fatalf("the dropped site is still drawn:\n%s", out)
	}
}

func TestFaultsAreNumberedInOrderFromOne(t *testing.T) {
	b := fixtureProgram(t)
	for i, f := range b.schema.Faults {
		if f.ID != i+1 {
			t.Fatalf("Faults[%d].ID = %d", i, f.ID)
		}
	}
}

func TestEqualSourcesMakeEqualSchemas(t *testing.T) {
	// Arrange
	const src = "package p\nfunc f(a, b int) bool { return a < b }\n"

	// Act
	a, _ := rewriteOf(t, src)
	b, _ := rewriteOf(t, src)
	c, _ := rewriteOf(t, strings.Replace(src, "<", "<=", 1))

	// Assert
	if a.Hash != b.Hash || a.Hash == c.Hash {
		t.Fatalf("hashes %s %s %s", a.Hash, b.Hash, c.Hash)
	}
}

func TestBuildRefuses(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"a package that does not type-check", "package p\nfunc f() int { return \"\" }\n", "does not type-check"},
		{"a file that does not parse", "package p\nfunc {\n", "parse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			pkgs := append([]Package{{ImportPath: "m", Dir: dir, GoFiles: []string{"p.go"}, Module: &struct{ Path, Dir string }{Path: "m"}}}, fixturePackages(t)...)

			// Act
			_, err := Build("m", dir, pkgs)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Build: %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("a module with no package named", func(t *testing.T) {
		if _, err := Build("m", t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "no package of m") {
			t.Fatalf("Build: %v", err)
		}
	})
}

func TestWriteOverlayNamesEveryRewrittenFile(t *testing.T) {
	// Arrange
	b := fixtureProgram(t)

	// Act
	raw, err := os.ReadFile(filepath.Join(b.work, "overlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ov struct{ Replace map[string]string }
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatal(err)
	}

	// Assert
	want := map[string]bool{"main.go": false, RuntimeName + ".go": false, "testing.go": false}
	for from, to := range ov.Replace {
		if _, err := os.Stat(to); err != nil {
			t.Errorf("%s's replacement: %v", from, err)
		}
		if _, ok := want[filepath.Base(from)]; ok {
			want[filepath.Base(from)] = true
		}
	}
	for name, ok := range want {
		if !ok {
			t.Errorf("the overlay replaces no %s: %v", name, ov.Replace)
		}
	}
}

func TestPatchedTestingRefusesAnotherRunner(t *testing.T) {
	// Arrange
	root := t.TempDir()
	dir := filepath.Join(root, "src", "testing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "testing.go"), []byte("package testing\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, _, err := patchedTesting(root)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "needs its own edit") {
		t.Fatalf("patchedTesting: %v", err)
	}
}
