package daemonrules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// THE DAEMON'S COMPONENTS AND THEIR BOUNDARIES (daemon/components.json). The
// map assigns each package to one component; these rules hold the boundaries
// that already stand, so none decays while the rest are being cut
// (docs/optimization/decomposition/PLAN.md).

// foundationComponent is the component every other may import and that imports
// none of them.
const foundationComponent = "foundation"

// daemonImportRoot is the import path every daemon package starts with.
const daemonImportRoot = "zettel/daemon/"

// componentMap is daemon/components.json.
type componentMap struct {
	About      string `json:"about"`
	Components map[string]struct {
		About    string   `json:"about"`
		Packages []string `json:"packages"`
	} `json:"components"`
	// Closed names, for each package whose importers are limited, every
	// package that may import it.
	Closed map[string][]string `json:"closed"`
}

// packageImports is the daemon packages each daemon package imports, its test
// files' imports included: a test's import reruns the package just the same.
type packageImports map[string][]string

// componentViolations answers every way IMPORTS breaks MAP: a package in two
// components or in none that exists, an import out of the foundation, and an
// import of a closed package by one its list does not name.
func componentViolations(m componentMap, imports packageImports) []string {
	var found []string
	home := map[string]string{}
	for _, component := range slices.Sorted(maps.Keys(m.Components)) {
		for _, pkg := range m.Components[component].Packages {
			if other, taken := home[pkg]; taken {
				found = append(found, fmt.Sprintf("%s is in two components, %s and %s", pkg, other, component))
			}
			home[pkg] = component
			if _, exists := imports[pkg]; !exists {
				found = append(found, fmt.Sprintf("%s (component %s) is no package any more: remove it from the map", pkg, component))
			}
		}
	}
	for _, closed := range slices.Sorted(maps.Keys(m.Closed)) {
		if _, exists := imports[closed]; !exists {
			found = append(found, fmt.Sprintf("closed package %s is no package any more: remove it from the map", closed))
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(imports)) {
		for _, imported := range imports[pkg] {
			if home[pkg] == foundationComponent && home[imported] != foundationComponent {
				found = append(found, fmt.Sprintf("%s is in the foundation and imports %s, which is not: move the code that needs it out of the foundation, or add %s to the foundation if it imports no component itself", pkg, imported, imported))
			}
			if allowed, closed := m.Closed[imported]; closed && pkg != imported && !slices.Contains(allowed, pkg) {
				found = append(found, fmt.Sprintf("%s imports %s, which only %s may import: take what it needs from the component's contract package, or through an interface it declares itself", pkg, imported, strings.Join(allowed, " and ")))
			}
		}
	}
	return found
}

// readComponentMap reads the map under ROOT, refusing a field it does not
// know, so a misspelled one fails rather than holds nothing.
func readComponentMap(root string) (componentMap, error) {
	source, err := repofiles.ReadFile(filepath.Join(root, "components.json"))
	if err != nil {
		return componentMap{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.DisallowUnknownFields()
	var m componentMap
	if err := decoder.Decode(&m); err != nil {
		return componentMap{}, fmt.Errorf("read components.json: %w", err)
	}
	return m, nil
}

// readPackageImports reads the imports of every daemon package under ROOT
// but reposcans, which is a module of its own.
func readPackageImports(root string) (packageImports, error) {
	imports := packageImports{}
	fset := token.NewFileSet()
	err := repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == "reposcans" || d.Name() == "testdata" || (rel != "." && strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(filepath.Dir(rel))
		if _, seen := imports[pkg]; !seen {
			imports[pkg] = nil
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			inside, ours := strings.CutPrefix(imported, daemonImportRoot)
			if ours && !slices.Contains(imports[pkg], inside) {
				imports[pkg] = append(imports[pkg], inside)
			}
		}
		return nil
	})
	return imports, err
}

// TestTheDaemonsComponentBoundariesHold is the gate over the real module.
func TestTheDaemonsComponentBoundariesHold(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)
	m, err := readComponentMap(root)
	if err != nil {
		t.Fatal(err)
	}
	imports, err := readPackageImports(root)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	violations := componentViolations(m, imports)

	// Assert
	if len(m.Components[foundationComponent].Packages) == 0 || len(m.Closed) == 0 {
		t.Fatal("the component map names no foundation or no closed package, so the rule holds nothing")
	}
	if len(violations) > 0 {
		t.Fatalf("the daemon's component boundaries (daemon/components.json) are broken:\n%s", strings.Join(violations, "\n"))
	}
}

// TestComponentViolations drives the rule over fixture maps, so each boundary
// is seen failing and passing.
func TestComponentViolations(t *testing.T) {
	type component = struct {
		About    string   `json:"about"`
		Packages []string `json:"packages"`
	}
	base := func() componentMap {
		return componentMap{
			Components: map[string]component{
				foundationComponent: {Packages: []string{"internal/ids"}},
				"merge":             {Packages: []string{"internal/merge"}},
			},
			Closed: map[string][]string{"internal/merge": {"cmd/zettel"}},
		}
	}
	cases := []struct {
		name    string
		change  func(*componentMap)
		imports packageImports
		want    []string
	}{
		{
			name:    "a downward import and a permitted importer pass",
			imports: packageImports{"internal/ids": nil, "internal/merge": {"internal/ids"}, "cmd/zettel": {"internal/merge"}},
		},
		{
			name:    "a package's own external test may import it",
			imports: packageImports{"internal/ids": nil, "internal/merge": {"internal/merge"}},
		},
		{
			name:    "a package the map does not know passes until a boundary meets it",
			imports: packageImports{"internal/ids": nil, "internal/merge": nil, "internal/new": {"internal/ids"}},
		},
		{
			name:    "the foundation importing a component fails",
			imports: packageImports{"internal/ids": {"internal/merge"}, "internal/merge": nil},
			want:    []string{"internal/ids is in the foundation and imports internal/merge", "internal/ids imports internal/merge, which only cmd/zettel may import"},
		},
		{
			name:    "the foundation importing a package of no component fails",
			imports: packageImports{"internal/ids": {"internal/new"}, "internal/merge": nil, "internal/new": nil},
			want:    []string{"internal/ids is in the foundation and imports internal/new"},
		},
		{
			name:    "a closed package imported by another fails",
			imports: packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": {"internal/merge"}},
			want:    []string{"internal/chat imports internal/merge, which only cmd/zettel may import"},
		},
		{
			name:    "a package in two components fails",
			change:  func(m *componentMap) { m.Components["views"] = component{Packages: []string{"internal/merge"}} },
			imports: packageImports{"internal/ids": nil, "internal/merge": nil},
			want:    []string{"internal/merge is in two components, merge and views"},
		},
		{
			name:    "a component's package that is gone fails",
			change:  func(m *componentMap) { m.Closed = nil },
			imports: packageImports{"internal/ids": nil},
			want:    []string{"internal/merge (component merge) is no package any more"},
		},
		{
			name:    "a closed package that is gone fails",
			change:  func(m *componentMap) { m.Closed["internal/gone"] = nil },
			imports: packageImports{"internal/ids": nil, "internal/merge": nil},
			want:    []string{"closed package internal/gone is no package any more"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := base()
			if tc.change != nil {
				tc.change(&m)
			}

			// Act
			got := componentViolations(m, tc.imports)

			// Assert
			if len(got) != len(tc.want) {
				t.Fatalf("got %d violations %q, want %d", len(got), got, len(tc.want))
			}
			for i, want := range tc.want {
				if !strings.HasPrefix(got[i], want) {
					t.Errorf("violation %d is %q, want it to start with %q", i, got[i], want)
				}
			}
		})
	}
}

// TestReadComponentMapRefusesAnUnknownField covers the map's error paths.
func TestReadComponentMapRefusesAnUnknownField(t *testing.T) {
	for name, body := range map[string]string{"an unknown field": `{"close": {}}`, "malformed": `{`} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "components.json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			_, err := readComponentMap(root)

			// Assert
			if err == nil || !strings.Contains(err.Error(), "read components.json") {
				t.Fatalf("got error %v, want the map refused", err)
			}
		})
	}
	t.Run("a missing map", func(t *testing.T) {
		if _, err := readComponentMap(t.TempDir()); !os.IsNotExist(err) {
			t.Fatalf("got error %v, want the missing file", err)
		}
	})
}

// TestReadPackageImportsReadsTestFilesAndNotReposcans covers what the walk
// takes in: a test file's import counts, another module's sources do not, and
// a file that does not parse is an error.
func TestReadPackageImportsReadsTestFilesAndNotReposcans(t *testing.T) {
	// Arrange
	root := t.TempDir()
	write := func(path, body string) {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/a/a.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"os\"\n")
	write("internal/a/a_test.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"zettel/daemon/internal/c\"\n")
	write("internal/b/b.go", "package b\n")
	write("reposcans/x/x.go", "package x\n")
	write("internal/a/testdata/broken.go", "not go")

	// Act
	got, err := readPackageImports(root)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := packageImports{"internal/a": {"internal/b", "internal/c"}, "internal/b": nil}
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("got %v, want %v", got, want)
	}

	write("internal/b/bad.go", "not go")
	if _, err := readPackageImports(root); err == nil {
		t.Fatal("a source that does not parse was passed over")
	}
}
