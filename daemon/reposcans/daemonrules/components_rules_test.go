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
	// Contracts are the packages components meet through: the types,
	// constants and interfaces one offers the others. A contract imports only
	// the foundation and other contracts, and does no I/O.
	Contracts []string `json:"contracts"`
}

// ioPackages are the standard packages that reach outside the process. A
// contract importing one would carry behavior into everything that names it,
// and a store's statements would slip past the scans of the store's package.
var ioPackages = []string{"database/sql", "io/fs", "net", "net/http", "os", "os/exec", "syscall"}

// packageImports is the daemon packages each daemon package imports, its test
// files' imports included: a test's import reruns the package just the same.
type packageImports map[string][]string

// reachesOutside reports whether an import of PATH reaches outside the process:
// one of ioPackages, or the generated Connect code of any service, which also
// adds 70 to 160 MB of archive to every binary that links it.
func reachesOutside(path string) bool {
	return slices.Contains(ioPackages, path) || strings.HasPrefix(path, "zettel/proto/") && strings.HasSuffix(path, "connect")
}

// packageIO is the imports that reach outside the process (reachesOutside) of
// each daemon package's production files.
type packageIO map[string][]string

// contractLogger is the one foundation package that does I/O which a contract
// may import: a value's fields in a log record are named with its types.
const contractLogger = "internal/dlog"

// contractViolations answers every way IMPORTS and IO break MAP's contracts: a
// contract that is no package, one that imports a package neither in the
// foundation nor a contract, and one that does I/O, itself or through a
// foundation package it imports.
func contractViolations(m componentMap, imports packageImports, io packageIO) []string {
	var found []string
	for _, contract := range slices.Sorted(slices.Values(m.Contracts)) {
		if _, exists := imports[contract]; !exists {
			found = append(found, fmt.Sprintf("contract %s is no package any more: remove it from the map", contract))
			continue
		}
		for _, imported := range imports[contract] {
			if imported != contract && !slices.Contains(m.Contracts, imported) && !slices.Contains(m.Components[foundationComponent].Packages, imported) {
				found = append(found, fmt.Sprintf("contract %s imports %s, which is neither in the foundation nor a contract: leave the code that needs it with the component", contract, imported))
			}
			if imported != contractLogger && !slices.Contains(m.Contracts, imported) && len(io[imported]) > 0 {
				found = append(found, fmt.Sprintf("contract %s imports %s, which imports %s: a contract does no I/O, so leave the code that needs it with the component", contract, imported, strings.Join(io[imported], ", ")))
			}
		}
		for _, outside := range io[contract] {
			found = append(found, fmt.Sprintf("contract %s imports %s: a contract does no I/O, so leave the code that needs it with the component", contract, outside))
		}
	}
	return found
}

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
func readPackageImports(root string) (packageImports, packageIO, error) {
	imports, io := packageImports{}, packageIO{}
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
			if !strings.HasSuffix(path, "_test.go") && reachesOutside(imported) && !slices.Contains(io[pkg], imported) {
				io[pkg] = append(io[pkg], imported)
			}
		}
		return nil
	})
	return imports, io, err
}

// TestTheDaemonsComponentBoundariesHold is the gate over the real module.
func TestTheDaemonsComponentBoundariesHold(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)
	m, err := readComponentMap(root)
	if err != nil {
		t.Fatal(err)
	}
	imports, io, err := readPackageImports(root)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	violations := append(componentViolations(m, imports), contractViolations(m, imports, io)...)

	// Assert
	if len(m.Components[foundationComponent].Packages) == 0 || len(m.Closed) == 0 || len(m.Contracts) == 0 {
		t.Fatal("the component map names no foundation, no closed package or no contract, so the rule holds nothing")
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

// TestContractViolations drives the contract rule over fixture maps.
func TestContractViolations(t *testing.T) {
	var m componentMap
	if err := json.Unmarshal([]byte(`{
		"components": {"foundation": {"packages": ["internal/ids", "internal/dlog"]}, "state": {"packages": ["internal/state/a"]}},
		"contracts": ["internal/state/a", "internal/state/b"]
	}`), &m); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		imports packageImports
		io      packageIO
		want    []string
	}{
		{
			name:    "the foundation, another contract and its own external test pass",
			imports: packageImports{"internal/state/a": {"internal/ids", "internal/state/b", "internal/state/a"}, "internal/state/b": nil},
		},
		{
			name:    "a package that is no contract may import a component and do I/O",
			imports: packageImports{"internal/state/a": nil, "internal/state/b": nil, "internal/wsm": {"internal/merge"}},
			io:      packageIO{"internal/wsm": {"database/sql"}},
		},
		{
			name:    "a contract importing a component fails",
			imports: packageImports{"internal/state/a": {"internal/wsm"}, "internal/state/b": nil},
			want:    []string{"contract internal/state/a imports internal/wsm, which is neither"},
		},
		{
			name:    "a contract doing I/O fails",
			imports: packageImports{"internal/state/a": nil, "internal/state/b": nil},
			io:      packageIO{"internal/state/b": {"database/sql", "os"}},
			want:    []string{"contract internal/state/b imports database/sql", "contract internal/state/b imports os"},
		},
		{
			name:    "a contract doing I/O through a foundation package fails",
			imports: packageImports{"internal/state/a": {"internal/ids"}, "internal/state/b": nil},
			io:      packageIO{"internal/ids": {"os", "os/exec"}},
			want:    []string{"contract internal/state/a imports internal/ids, which imports os, os/exec"},
		},
		{
			name:    "the logger, which does I/O, passes",
			imports: packageImports{"internal/state/a": {"internal/dlog"}, "internal/state/b": nil},
			io:      packageIO{"internal/dlog": {"os"}},
		},
		{
			name:    "a contract that is gone fails",
			imports: packageImports{"internal/state/a": nil},
			want:    []string{"contract internal/state/b is no package any more"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the case.

			// Act
			got := contractViolations(m, tc.imports, tc.io)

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
	write("internal/a/a.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"os\"\nimport _ \"zettel/proto/zettel/v1/zettelv1connect\"\nimport _ \"zettel/proto/zettel/v1\"\n")
	write("internal/a/a_test.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"zettel/daemon/internal/c\"\nimport _ \"net\"\n")
	write("internal/b/b.go", "package b\n")
	write("reposcans/x/x.go", "package x\n")
	write("internal/a/testdata/broken.go", "not go")

	// Act
	got, io, err := readPackageImports(root)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := packageImports{"internal/a": {"internal/b", "internal/c"}, "internal/b": nil}
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if want := (packageIO{"internal/a": {"os", "zettel/proto/zettel/v1/zettelv1connect"}}); !maps.EqualFunc(io, want, slices.Equal[[]string]) {
		t.Fatalf("got I/O %v, want %v: a test file's import is not the package's", io, want)
	}

	write("internal/b/bad.go", "not go")
	if _, _, err := readPackageImports(root); err == nil {
		t.Fatal("a source that does not parse was passed over")
	}
}
