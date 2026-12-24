package daemonrules

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalTurnpathDir is the package these rules hold, under the daemon module's root.
const internalTurnpathDir = "internal/turnpath"

// TestTheTurnPathIsComposedOnlyByTheDaemonAndItsOwnTests holds the turn path
// to one composition. A second production importer would wire a second one, and
// a test that built its own would pass against a wiring the daemon does not
// run: a test elsewhere drives the turn path through turnpathtest, and nothing
// the daemon links holds that driver.
func TestTheTurnPathIsComposedOnlyByTheDaemonAndItsOwnTests(t *testing.T) {
	// Arrange
	const (
		module = "zettel/daemon/internal/turnpath"
		driver = module + "/turnpathtest"
	)
	root := sourcescan.DaemonRoot(t)
	var offenders, compositions []string

	// Act
	err := repofiles.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		own := strings.HasPrefix(rel, internalTurnpathDir+"/")
		// The composition root's own tests may name the module's types, which
		// its forwarders answer. New is called once outside the module.
		root := strings.HasPrefix(rel, cmdZetteldDir+"/")
		for _, spec := range file.Imports {
			switch imported, _ := strconv.Unquote(spec.Path.Value); {
			case imported == module && !own && !root, imported == driver && !isTest:
				offenders = append(offenders, rel+" imports "+imported)
			}
		}
		if own || !slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool { return spec.Path.Value == strconv.Quote(module) }) {
			return nil
		}
		ast.Inspect(parseDaemonFile(t, rel), func(n ast.Node) bool {
			if sourcescan.IsSelector(n, "turnpath", "New") {
				compositions = append(compositions, rel)
			}
			return true
		})
		return nil
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{cmdZetteldDir + "/graph.go"}; !slices.Equal(compositions, want) {
		t.Fatalf("turnpath.New is called outside the module at %v, want once, at %v: a second composition is a wiring the daemon does not run", compositions, want)
	}
	if len(offenders) > 0 {
		t.Fatalf("only the daemon's composition root and the turn path's own tests may compose it, and only tests may drive it:\n%s", strings.Join(offenders, "\n"))
	}
}

// TestEveryPartOfTheTurnPathIsBuiltByTheTurnPath holds the rule above from the
// other side: production builds each part in turnpath.New alone, so no other
// place can compose the parts itself without importing the module.
func TestEveryPartOfTheTurnPathIsBuiltByTheTurnPath(t *testing.T) {
	for _, pkg := range []string{"footer", "topbar", "sidebar", "feed", "children", "promptqueue"} {
		t.Run(pkg, func(t *testing.T) {
			// Arrange
			var sites []string

			// Act
			sourcescan.EachDaemonSource(t, sourcescan.DaemonRoot(t), nil, func(fset *token.FileSet, file *ast.File) {
				ast.Inspect(file, func(n ast.Node) bool {
					if sourcescan.IsSelector(n, pkg, "New") {
						sites = append(sites, filepath.ToSlash(fset.Position(n.Pos()).Filename))
					}
					return true
				})
			})

			// Assert
			if len(sites) != 1 || !strings.HasSuffix(sites[0], "/"+internalTurnpathDir+"/turnpath.go") {
				t.Fatalf("%s.New is called at %v, want once, in %s/turnpath.go", pkg, sites, internalTurnpathDir)
			}
		})
	}
}

// TestEveryDependencyOfEveryPartIsWired holds turnpath.New to every dependency
// its parts declare: each exported field of a part's dependencies is set, and
// each option of a view is given, unless it is named here with why it is left
// to the part. So a field dropped in a refactor, or a new one nobody wires,
// fails here even when its part would only do less without it.
func TestEveryDependencyOfEveryPartIsWired(t *testing.T) {
	const turnpathFile = internalTurnpathDir + "/turnpath.go"
	structs := []struct {
		dir, pkg, name string
		// left are the fields the part fills itself.
		left []string
	}{
		{"internal/resolve/feed", "feed", "Deps", []string{
			// The feed's own encodings, and its own default bounds and goroutines.
			"Encode", "Decode", "EncodeFeed", "AnswerStall", "Go", "TailRetention",
		}},
		{"internal/promptqueue", "promptqueue", "Deps", []string{"Stat"}}, // os.Stat
		{"internal/sessionwatcher", "sessionwatcher", "Sinks", nil},
		{"internal/children", "children", "Deps", nil},
	}
	for _, tt := range structs {
		t.Run(tt.pkg+"."+tt.name, func(t *testing.T) {
			// Arrange
			declared := exportedFields(t, tt.dir, tt.name)

			// Act
			set := keyedFields(t, turnpathFile, tt.pkg, tt.name)

			// Assert
			compareWired(t, declared, set, tt.left)
		})
	}
	options := []struct {
		dir, pkg string
		left     []string
	}{
		{"internal/resolve/footer", "footer", []string{
			// The thresholds and waits the footer's own defaults are production's.
			"WithRateLimitNewsworthyThreshold", "WithTokenAlarmThreshold", "WithVendorSilence", "WithVendorWaitGrace", "WithMomentaryDwell",
		}},
		{"internal/resolve/topbar", "topbar", nil},
		{"internal/resolve/sidebar", "sidebar", []string{"WithPageRecentFloor"}}, // the page's own default
	}
	for _, tt := range options {
		t.Run(tt.pkg+"'s options", func(t *testing.T) {
			// Arrange
			var declared []string
			sourcescan.EachSourceIn(t, filepath.Join(sourcescan.DaemonRoot(t), tt.dir), false, func(_ *token.FileSet, file *ast.File) {
				for _, decl := range file.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "With") {
						declared = append(declared, fn.Name.Name)
					}
				}
			})

			// Act
			var given []string
			for _, name := range declared {
				ast.Inspect(parseDaemonFile(t, turnpathFile), func(n ast.Node) bool {
					if sourcescan.IsSelector(n, tt.pkg, name) {
						given = append(given, name)
					}
					return true
				})
			}

			// Assert
			compareWired(t, declared, given, tt.left)
		})
	}
}

// compareWired fails the test for every name DECLARED that is neither SET nor
// LEFT to the part, and for one both set and named as left.
func compareWired(t *testing.T, declared, set, left []string) {
	t.Helper()
	if len(declared) == 0 {
		t.Fatal("the part declares nothing, so this rule checks nothing")
	}
	for _, name := range declared {
		if slices.Contains(set, name) == slices.Contains(left, name) {
			t.Errorf("%s: wired %v, named here as left to the part %v; want exactly one", name, slices.Contains(set, name), slices.Contains(left, name))
		}
	}
	for _, name := range left {
		if !slices.Contains(declared, name) {
			t.Errorf("%s is named here as left to the part, which declares no such dependency", name)
		}
	}
}

// exportedFields are the exported fields of the struct NAME declared in DIR.
func exportedFields(t *testing.T, dir, name string) []string {
	t.Helper()
	var out []string
	sourcescan.EachSourceIn(t, filepath.Join(sourcescan.DaemonRoot(t), dir), false, func(_ *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok || spec.Name.Name != name {
				return true
			}
			if fields, ok := spec.Type.(*ast.StructType); ok {
				for _, field := range fields.Fields.List {
					for _, id := range field.Names {
						if id.IsExported() {
							out = append(out, id.Name)
						}
					}
				}
			}
			return false
		})
	})
	return out
}

// keyedFields are the keys of every PKG.NAME literal in FILE, a path under the
// daemon module's root.
func keyedFields(t *testing.T, file, pkg, name string) []string {
	t.Helper()
	var out []string
	ast.Inspect(parseDaemonFile(t, file), func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !sourcescan.IsSelector(lit.Type, pkg, name) {
			return true
		}
		for _, element := range lit.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := pair.Key.(*ast.Ident); ok {
					out = append(out, key.Name)
				}
			}
		}
		return true
	})
	return out
}

// parseDaemonFile parses the file REL under the daemon module's root.
func parseDaemonFile(t *testing.T, rel string) *ast.File {
	t.Helper()
	file, err := sourcescan.ParseFile(filepath.Join(sourcescan.DaemonRoot(t), rel))
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// TestEveryLifecycleEdgeCloseGoesThroughCloseOnEdge keeps the sink's
// stand-alone recovery edges on one helper: each is named once in
// lifecycle.go, in its closeOnEdge call, so a hand-rolled close of either
// fails here.
func TestEveryLifecycleEdgeCloseGoesThroughCloseOnEdge(t *testing.T) {
	sourcescan.InPackage(t, internalTurnpathDir)
	src, err := repofiles.ReadFile("lifecycle.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range []string{"health.EdgeWatchOpened", "health.EdgeLinkRestored"} {
		if all, viaHelper := strings.Count(string(src), edge), strings.Count(string(src), "s.closeOnEdge(ws, "+edge); all != 1 || viaHelper != 1 {
			t.Fatalf("lifecycle.go names %s %d times, %d through closeOnEdge; want once, through it", edge, all, viaHelper)
		}
	}
}
