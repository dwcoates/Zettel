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

// THE DAEMON'S COMPONENTS AND THEIR BOUNDARIES (src/daemon/components.json). The
// map assigns each package to one component; these rules hold the boundaries
// that already stand, so none decays while the rest are being cut
// (docs/optimization/decomposition/PLAN.md).

// foundationComponent is the component every other may import and that imports
// none of them.
const foundationComponent = "foundation"

// daemonImportRoot and sharedImportRoot are the import paths every daemon
// package and every package of the shared module starts with. The map names a
// daemon package by its path in the module ("internal/x") and a shared one
// under sharedPrefix ("shared/x").
const (
	daemonImportRoot = "zettel/daemon/"
	sharedImportRoot = "zettel/shared/"
	sharedPrefix     = "shared/"
)

// mapName is the name the map gives the package at IMPORTED, and false for a
// package of neither module.
func mapName(imported string) (string, bool) {
	if inside, ours := strings.CutPrefix(imported, daemonImportRoot); ours {
		return inside, true
	}
	if inside, ours := strings.CutPrefix(imported, sharedImportRoot); ours {
		return sharedPrefix + inside, true
	}
	return "", false
}

// componentMap is src/daemon/components.json.
type componentMap struct {
	About      string `json:"about"`
	Components map[string]struct {
		About    string   `json:"about"`
		Packages []string `json:"packages"`
	} `json:"components"`
	// Closed names, for each package whose importers are limited, every
	// package that may import it.
	Closed map[string][]string `json:"closed"`
	// ClosedButForTests names, for a closed package, the packages whose tests
	// alone may import it too: each a tie that costs less than what would
	// replace it, which its production files may still not make.
	ClosedButForTests map[string][]string `json:"closedButForTests"`
	// Apart names packages that may not reach others, however far down.
	Apart []apartRule `json:"apart"`
	// Contracts are the packages components meet through: the types,
	// constants and interfaces one offers the others. A contract imports only
	// the foundation and other contracts, and does no I/O.
	Contracts []string `json:"contracts"`
}

// apartRule keeps packages from linking others, themselves or through anything
// they import, since a change to whatever a test links reruns the test.
type apartRule struct {
	// Packages are the ones held.
	Packages []string `json:"packages"`
	// From is what none of them may reach: a package, or every package below a
	// path that ends in a slash.
	From []string `json:"from"`
	// Except are packages of From they may reach all the same. What such a
	// package imports is still held.
	Except []string `json:"except"`
}

// covers reports whether the rule keeps its packages from PKG, its exceptions
// left aside.
func (r apartRule) covers(pkg string) bool {
	return slices.ContainsFunc(r.From, func(from string) bool { return coveredBy(from, pkg) })
}

// coveredBy reports whether PKG is FROM, or lies below it when FROM ends in a
// slash.
func coveredBy(from, pkg string) bool {
	return pkg == from || strings.HasSuffix(from, "/") && strings.HasPrefix(pkg, from)
}

// ioPackages are the standard packages that reach outside the process. A
// contract importing one would carry behavior into everything that names it,
// and a store's statements would slip past the scans of the store's package.
var ioPackages = []string{"database/sql", "io/fs", "net", "net/http", "os", "os/exec", "syscall"}

// packageImports is the daemon packages each daemon package imports.
type packageImports map[string][]string

// moduleImports is what the daemon's packages import.
type moduleImports struct {
	// all counts test files' imports too: a test's import reruns the package
	// just the same.
	all packageImports
	// production leaves them out, since a package's tests are linked by nothing
	// that imports it.
	production packageImports
	// io is what reaches outside the process.
	io packageIO
}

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
const contractLogger = "shared/dlog"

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

// importersOf names who may import the closed package IMPORTED.
func importersOf(m componentMap, imported string) []string {
	importers := slices.Clone(m.Closed[imported])
	for _, pkg := range m.ClosedButForTests[imported] {
		importers = append(importers, "the tests of "+pkg)
	}
	return importers
}

// componentViolations answers every way IMPORTS breaks MAP: a package in two
// components or in none that exists, an import out of the foundation, and an
// import of a closed package by one its lists do not name, or name for its tests
// alone. A test's tie that no test needs is answered too, so the list only
// shrinks.
func componentViolations(m componentMap, module moduleImports) []string {
	imports := module.all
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
	for _, closed := range slices.Sorted(maps.Keys(m.ClosedButForTests)) {
		if _, isClosed := m.Closed[closed]; !isClosed {
			found = append(found, fmt.Sprintf("%s has tests that may import it and is not closed: close it, or remove it from closedButForTests", closed))
		}
		for _, pkg := range slices.Sorted(slices.Values(m.ClosedButForTests[closed])) {
			if slices.Contains(m.Closed[closed], pkg) {
				found = append(found, fmt.Sprintf("%s may import %s whole and in its tests alone: remove it from one of closed and closedButForTests", pkg, closed))
			}
			if !slices.Contains(imports[pkg], closed) {
				found = append(found, fmt.Sprintf("the tests of %s no longer import %s: remove it from closedButForTests", pkg, closed))
			}
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(imports)) {
		for _, imported := range imports[pkg] {
			if home[pkg] == foundationComponent && home[imported] != foundationComponent {
				found = append(found, fmt.Sprintf("%s is in the foundation and imports %s, which is not: move the code that needs it out of the foundation, or add %s to the foundation if it imports no component itself", pkg, imported, imported))
			}
			if allowed, closed := m.Closed[imported]; closed && pkg != imported && !slices.Contains(allowed, pkg) {
				if slices.Contains(m.ClosedButForTests[imported], pkg) {
					if slices.Contains(module.production[pkg], imported) {
						found = append(found, fmt.Sprintf("%s imports %s, which only its tests may: take what it needs from a contract package, or through an interface it declares itself", pkg, imported))
					}
					continue
				}
				found = append(found, fmt.Sprintf("%s imports %s, which only %s may import: take what it needs from the component's contract package, or through an interface it declares itself", pkg, imported, strings.Join(importersOf(m, imported), " and ")))
			}
		}
	}
	return found
}

// apartViolations answers every way IMPORTS breaks MAP's apart rules: a held
// package that reaches one it is kept from, with the imports that lead there,
// and a rule that names a package, a path or an exception nothing answers to.
func apartViolations(m componentMap, imports moduleImports) []string {
	var found []string
	for _, rule := range m.Apart {
		if len(rule.Packages) == 0 || len(rule.From) == 0 {
			found = append(found, fmt.Sprintf("an apart rule holds nothing, since it names no package or none to keep it from: packages %q, from %q", rule.Packages, rule.From))
		}
		for _, from := range rule.From {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(imports.all)), func(pkg string) bool { return coveredBy(from, pkg) }) {
				found = append(found, fmt.Sprintf("%s, which %s may not reach, is no package any more: remove it from the map", from, strings.Join(rule.Packages, " and ")))
			}
		}
		excepted := map[string]bool{}
		for _, held := range rule.Packages {
			if _, exists := imports.all[held]; !exists {
				found = append(found, fmt.Sprintf("%s, which the map keeps apart, is no package any more: remove it from the map", held))
				continue
			}
			chains := importChains(held, imports)
			for _, reached := range slices.Sorted(maps.Keys(chains)) {
				switch {
				case reached == held || !rule.covers(reached):
				case slices.Contains(rule.Except, reached):
					excepted[reached] = true
				default:
					found = append(found, fmt.Sprintf("%s reaches %s (%s): take the values it needs from the component's contract package, and what it calls through an interface it declares itself", held, reached, strings.Join(chains[reached], " imports ")))
				}
			}
		}
		for _, except := range rule.Except {
			if !excepted[except] {
				found = append(found, fmt.Sprintf("%s is an exception %s no longer needs: remove it from the map", except, strings.Join(rule.Packages, " or ")))
			}
		}
	}
	return found
}

// importChains is every daemon package HELD's test binary links, each with the
// shortest way there: HELD's own imports, its tests' included, then what those
// import in production.
func importChains(held string, imports moduleImports) map[string][]string {
	chains := map[string][]string{held: {held}}
	follow := func(from string, imported []string) []string {
		var fresh []string
		for _, pkg := range imported {
			if _, seen := chains[pkg]; !seen {
				chains[pkg] = append(slices.Clone(chains[from]), pkg)
				fresh = append(fresh, pkg)
			}
		}
		return fresh
	}
	waiting := follow(held, imports.all[held])
	for len(waiting) > 0 {
		next := waiting[0]
		waiting = append(waiting[1:], follow(next, imports.production[next])...)
	}
	return chains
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
// but reposcans, which is a module of its own, and of every package of the
// shared module beside it (src/shared), which the daemon's components are
// partly made of.
func readPackageImports(root string) (moduleImports, error) {
	imports := moduleImports{all: packageImports{}, production: packageImports{}, io: packageIO{}}
	for _, module := range []struct{ dir, prefix string }{
		{root, ""},
		{filepath.Join(filepath.Dir(root), "src", "shared"), sharedPrefix},
	} {
		if err := imports.read(module.dir, module.prefix); err != nil {
			return imports, err
		}
	}
	return imports, nil
}

// read adds the imports of the module at ROOT, its packages named under PREFIX.
func (imports moduleImports) read(root, prefix string) error {
	fset := token.NewFileSet()
	return repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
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
		pkg := prefix + filepath.ToSlash(filepath.Dir(rel))
		isTest := strings.HasSuffix(path, "_test.go")
		if _, seen := imports.all[pkg]; !seen {
			imports.all[pkg] = nil
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			inside, ours := mapName(imported)
			if ours {
				addImport(imports.all, pkg, inside)
			}
			if ours && !isTest {
				addImport(imports.production, pkg, inside)
			}
			if !isTest && reachesOutside(imported) {
				addImport(imports.io, pkg, imported)
			}
		}
		return nil
	})
}

// addImport records in TO that PKG imports IMPORTED, once.
func addImport[M ~map[string][]string](to M, pkg, imported string) {
	if !slices.Contains(to[pkg], imported) {
		to[pkg] = append(to[pkg], imported)
	}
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
	violations := slices.Concat(componentViolations(m, imports), contractViolations(m, imports.all, imports.io), apartViolations(m, imports))

	// Assert
	if len(m.Components[foundationComponent].Packages) == 0 || len(m.Closed) == 0 || len(m.Contracts) == 0 || len(m.Apart) == 0 {
		t.Fatal("the component map names no foundation, no closed package, no contract or no package kept apart, so the rule holds nothing")
	}
	if len(violations) > 0 {
		t.Fatalf("the daemon's component boundaries (src/daemon/components.json) are broken:\n%s", strings.Join(violations, "\n"))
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
	testsMay := func(pkg string) func(*componentMap) {
		return func(m *componentMap) { m.ClosedButForTests = map[string][]string{"internal/merge": {pkg}} }
	}
	cases := []struct {
		name    string
		change  func(*componentMap)
		imports packageImports
		// production is IMPORTS less what tests alone import; nil is the same.
		production packageImports
		want       []string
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
		{
			name:       "a test the map lets open a closed package passes",
			change:     testsMay("internal/chat"),
			imports:    packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": {"internal/merge"}},
			production: packageImports{},
		},
		{
			name:    "a production import where the map lets tests alone fails",
			change:  testsMay("internal/chat"),
			imports: packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": {"internal/merge"}},
			want:    []string{"internal/chat imports internal/merge, which only its tests may"},
		},
		{
			name:       "another package's test fails",
			change:     testsMay("internal/chat"),
			imports:    packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": {"internal/merge"}, "internal/feed": {"internal/merge"}},
			production: packageImports{},
			want:       []string{"internal/feed imports internal/merge, which only cmd/zettel and the tests of internal/chat may import"},
		},
		{
			name:    "a test that no longer opens it fails",
			change:  testsMay("internal/chat"),
			imports: packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": nil},
			want:    []string{"the tests of internal/chat no longer import internal/merge"},
		},
		{
			name:    "a package named both to import a closed one and to in its tests fails",
			change:  testsMay("cmd/zettel"),
			imports: packageImports{"internal/ids": nil, "internal/merge": nil, "cmd/zettel": {"internal/merge"}},
			want:    []string{"cmd/zettel may import internal/merge whole and in its tests alone"},
		},
		{
			name: "a package no production file may import says whose tests may",
			change: func(m *componentMap) {
				m.Closed["internal/merge"] = nil
				m.ClosedButForTests = map[string][]string{"internal/merge": {"internal/chat"}}
			},
			imports:    packageImports{"internal/ids": nil, "internal/merge": nil, "internal/chat": {"internal/merge"}, "internal/feed": {"internal/merge"}},
			production: packageImports{},
			want:       []string{"internal/feed imports internal/merge, which only the tests of internal/chat may import"},
		},
		{
			name:    "a package tests may import that is not closed fails",
			change:  func(m *componentMap) { m.ClosedButForTests = map[string][]string{"internal/ids": nil} },
			imports: packageImports{"internal/ids": nil, "internal/merge": nil},
			want:    []string{"internal/ids has tests that may import it and is not closed"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := base()
			if tc.change != nil {
				tc.change(&m)
			}

			production := tc.production
			if production == nil {
				production = tc.imports
			}

			// Act
			got := componentViolations(m, moduleImports{all: tc.imports, production: production})

			// Assert
			assertViolations(t, got, tc.want)
		})
	}
}

// TestContractViolations drives the contract rule over fixture maps.
func TestContractViolations(t *testing.T) {
	var m componentMap
	if err := json.Unmarshal([]byte(`{
		"components": {"foundation": {"packages": ["internal/ids", "shared/dlog"]}, "state": {"packages": ["internal/state/a"]}},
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
			imports: packageImports{"internal/state/a": {"shared/dlog"}, "internal/state/b": nil},
			io:      packageIO{"shared/dlog": {"os"}},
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
			assertViolations(t, got, tc.want)
		})
	}
}

// TestApartViolations drives the apart rule over fixture maps.
func TestApartViolations(t *testing.T) {
	t.Run("a rule that names no package, or none to keep it from, fails", func(t *testing.T) {
		// Arrange
		m := componentMap{Apart: []apartRule{{From: []string{"queue"}}, {Packages: []string{"merge"}}}}
		imports := moduleImports{all: packageImports{"queue": nil, "merge": nil}}

		// Act
		got := apartViolations(m, imports)

		// Assert
		assertViolations(t, got, []string{"an apart rule holds nothing", "an apart rule holds nothing"})
	})
	var m componentMap
	if err := json.Unmarshal([]byte(`{"apart": [
		{"packages": ["merge"], "from": ["views/", "queue"]},
		{"packages": ["rollout"], "from": ["views/"], "except": ["views/ladder"]}
	]}`), &m); err != nil {
		t.Fatal(err)
	}
	// base passes: the merge reaches no view, and the rollout only the one
	// view it may.
	base := func() moduleImports {
		production := packageImports{"rollout": {"views/ladder"}, "views/ladder": {"ids"}, "views/feed": {"ids"}, "queue": {"views/feed"}, "merge": {"ids"}, "ids": nil}
		return moduleImports{all: maps.Clone(production), production: production}
	}
	cases := []struct {
		name   string
		change func(moduleImports)
		want   []string
	}{
		{name: "a package that reaches none of them passes", change: func(moduleImports) {}},
		{
			name: "a view importing the held package passes",
			change: func(i moduleImports) {
				i.all["views/feed"] = []string{"merge"}
				i.production["views/feed"] = []string{"merge"}
			},
		},
		{
			name:   "a dependency's test import passes: nobody's binary links it",
			change: func(i moduleImports) { i.all["ids"] = []string{"queue"} },
		},
		{
			name:   "a path that only starts like a held one passes",
			change: func(i moduleImports) { i.all["merge"] = []string{"queueapi"}; i.all["queueapi"] = nil },
		},
		{
			name: "an import of its own fails",
			change: func(i moduleImports) {
				i.all["merge"] = []string{"views/feed"}
				i.production["merge"] = []string{"views/feed"}
			},
			want: []string{"merge reaches views/feed (merge imports views/feed)"},
		},
		{
			name:   "its tests' import fails",
			change: func(i moduleImports) { i.all["merge"] = []string{"ids", "views/feed"} },
			want:   []string{"merge reaches views/feed (merge imports views/feed)"},
		},
		{
			name: "an import further down fails, and says the way there",
			change: func(i moduleImports) {
				i.all["merge"] = []string{"drain"}
				i.all["drain"] = []string{"queue"}
				i.production["drain"] = []string{"queue"}
			},
			want: []string{"merge reaches queue (merge imports drain imports queue)", "merge reaches views/feed (merge imports drain imports queue imports views/feed)"},
		},
		{
			name:   "what an exception imports is still held",
			change: func(i moduleImports) { i.production["views/ladder"] = []string{"views/feed"} },
			want:   []string{"rollout reaches views/feed (rollout imports views/ladder imports views/feed)"},
		},
		{
			name:   "an exception nothing needs fails",
			change: func(i moduleImports) { i.all["rollout"] = nil },
			want:   []string{"views/ladder is an exception rollout no longer needs"},
		},
		{
			name:   "a held package that is gone fails",
			change: func(i moduleImports) { delete(i.all, "merge") },
			want:   []string{"merge, which the map keeps apart, is no package any more"},
		},
		{
			name:   "a package to be kept from that is gone fails",
			change: func(i moduleImports) { delete(i.all, "queue") },
			want:   []string{"queue, which merge may not reach, is no package any more"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			imports := base()
			tc.change(imports)

			// Act
			got := apartViolations(m, imports)

			// Assert
			assertViolations(t, got, tc.want)
		})
	}
}

// assertViolations fails unless GOT is one violation for each of WANT, in
// order, each starting with it.
func assertViolations(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d violations %q, want %d", len(got), got, len(want))
	}
	for i, start := range want {
		if !strings.HasPrefix(got[i], start) {
			t.Errorf("violation %d is %q, want it to start with %q", i, got[i], start)
		}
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
	checkout := t.TempDir()
	root := filepath.Join(checkout, "daemon")
	writeIn := func(dir, path, body string) {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) { writeIn(root, path, body) }
	writeIn(filepath.Join(checkout, "src", "shared"), "d/d.go", "package d\nimport _ \"zettel/shared/e\"\n")
	writeIn(filepath.Join(checkout, "src", "shared"), "e/e.go", "package e\n")
	write("internal/f/f.go", "package f\nimport _ \"zettel/shared/d\"\n")
	write("internal/a/a.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"os\"\nimport _ \"zettel/proto/zettel/v1/zettelv1connect\"\nimport _ \"zettel/proto/zettel/v1\"\n")
	write("internal/a/a_test.go", "package a\nimport _ \"zettel/daemon/internal/b\"\nimport _ \"zettel/daemon/internal/c\"\nimport _ \"net\"\n")
	write("internal/b/b.go", "package b\n")
	write("reposcans/x/x.go", "package x\n")
	write("internal/a/testdata/broken.go", "not go")

	// Act
	got, err := readPackageImports(root)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := packageImports{"internal/a": {"internal/b", "internal/c"}, "internal/b": nil, "internal/f": {"shared/d"}, "shared/d": {"shared/e"}, "shared/e": nil}
	if !maps.EqualFunc(got.all, want, slices.Equal[[]string]) {
		t.Fatalf("got %v, want %v", got.all, want)
	}
	if want := (packageImports{"internal/a": {"internal/b"}, "internal/f": {"shared/d"}, "shared/d": {"shared/e"}}); !maps.EqualFunc(got.production, want, slices.Equal[[]string]) {
		t.Fatalf("got production imports %v, want %v: a test file's import is not the package's", got.production, want)
	}
	if want := (packageIO{"internal/a": {"os", "zettel/proto/zettel/v1/zettelv1connect"}}); !maps.EqualFunc(got.io, want, slices.Equal[[]string]) {
		t.Fatalf("got I/O %v, want %v: a test file's import is not the package's", got.io, want)
	}

	write("internal/b/bad.go", "not go")
	if _, err := readPackageImports(root); err == nil {
		t.Fatal("a source that does not parse was passed over")
	}
}
