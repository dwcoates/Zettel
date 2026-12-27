package daemonrules

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// movedFile is where the store keeps a name for each constant, variable and
// function that left it, so a branch cut before the move still builds
// (reposcans/movedecls). A type's may stand in any file.
const movedFile = "moved.go"

// movedOriginal is what one of the store's names only repeats.
type movedOriginal struct{ pkg, name string }

// aliasesIn adds to ALIASES each name FILE, a source of the store named
// FILENAME, only repeats from another package of the daemon.
func aliasesIn(filename string, file *ast.File, aliases map[string]movedOriginal) {
	from := map[string]string{}
	for _, spec := range file.Imports {
		if name, pkg, ours := daemonImport(spec); ours {
			from[name] = pkg
		}
	}
	note := func(name *ast.Ident, value ast.Expr) {
		selector, ok := value.(*ast.SelectorExpr)
		if !ok {
			return
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && from[pkg.Name] != "" {
			aliases[name.Name] = movedOriginal{pkg: from[pkg.Name], name: selector.Sel.Name}
		}
	}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range group.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				if s.Assign.IsValid() {
					note(s.Name, s.Type)
				}
			case *ast.ValueSpec:
				if filename == movedFile && len(s.Names) == 1 && len(s.Values) == 1 {
					note(s.Names[0], s.Values[0])
				}
			}
		}
	}
}

// daemonImport answers the name SPEC's package goes by in its file and the
// name the component map gives it (mapName), or false for a package of neither
// the daemon's module nor the shared one.
func daemonImport(spec *ast.ImportSpec) (name, pkg string, ours bool) {
	imported, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return "", "", false
	}
	pkg, ours = mapName(imported)
	name = path.Base(imported)
	if spec.Name != nil {
		name = spec.Name.Name
	}
	return name, pkg, ours
}

// movedNameUses answers every place FILE takes one of ALIASES from the store,
// each with the package to name instead.
func movedNameUses(fset *token.FileSet, file *ast.File, aliases map[string]movedOriginal) []string {
	store := ""
	for _, spec := range file.Imports {
		if name, pkg, ours := daemonImport(spec); ours && pkg == internalWsmDir {
			store = name
		}
	}
	if store == "" {
		return nil
	}
	var uses []string
	ast.Inspect(file, func(n ast.Node) bool {
		selector, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if original, moved := aliases[selector.Sel.Name]; moved && sourcescan.IsSelector(n, store, selector.Sel.Name) {
			uses = append(uses, fmt.Sprintf("%s: %s.%s is %s.%s", fset.Position(n.Pos()), store, selector.Sel.Name, original.pkg, original.name))
		}
		return true
	})
	return uses
}

// TestNoPackageTakesAMovedNameFromTheStore keeps what the split of the state's
// rows bought: a package that names a row by its own package is not rebuilt and
// retested when the store changes. The store's old names stay for branches cut
// before the split, and no code outside the store uses one.
func TestNoPackageTakesAMovedNameFromTheStore(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)
	aliases := map[string]movedOriginal{}
	for _, file := range sourcescan.Production(t, internalWsmDir) {
		tree, err := file.Parse()
		if err != nil {
			t.Fatalf("parse %s: %v", file.Name, err)
		}
		aliasesIn(file.Name, tree, aliases)
	}
	if aliases["Workspace"].pkg == "" || aliases["WorkspaceID"].pkg == "" || aliases["ErrNotFound"].pkg == "" {
		t.Fatalf("read %d of the store's old names, and not every kind of them", len(aliases))
	}
	importsStore := []byte(`"` + daemonImportRoot + internalWsmDir + `"`)
	var uses []string
	read := 0

	// Act
	err := repofiles.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == filepath.Join(root, "reposcans") || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || filepath.Dir(name) == filepath.Join(root, filepath.FromSlash(internalWsmDir)) {
			return nil
		}
		source, err := repofiles.ReadFile(name)
		if err != nil || !bytes.Contains(source, importsStore) {
			return err
		}
		read++
		file, err := sourcescan.ParseFile(name)
		if err != nil {
			return err
		}
		uses = append(uses, movedNameUses(sourcescan.Files(), file, aliases)...)
		return nil
	})

	// Assert
	if err != nil || read == 0 {
		t.Fatalf("read %d files that import the store: %v", read, err)
	}
	if len(uses) != 0 {
		t.Errorf("name each by the package it is of, never through internal/wsm (src/daemon/AGENTS.md, \"The daemon's components and their boundaries\"):\n%s", strings.Join(uses, "\n"))
	}
}

func TestMovedNameUses(t *testing.T) {
	const store = `package wsm
import (
	"time"
	"zettel/shared/ids"
	rows "zettel/daemon/internal/state/workspacestate"
)
type Workspace = rows.Workspace
type Own struct{}
type Instant = time.Time
const Bound = rows.Limit
var FamilyRoots = rows.FamilyRoots
var WorkspaceID = ids.WorkspaceID
`
	cases := []struct {
		name, storeFile, source string
		want                    []string
	}{
		{"a type", movedFile, `import "zettel/daemon/internal/wsm"
var x wsm.Workspace`, []string{"a.go:3:7: wsm.Workspace is internal/state/workspacestate.Workspace"}},
		{"a type an ordinary file of the store repeats", "types.go", `import "zettel/daemon/internal/wsm"
var x wsm.Workspace`, []string{"a.go:3:7: wsm.Workspace is internal/state/workspacestate.Workspace"}},
		{"a constant under the original's other name", movedFile, `import "zettel/daemon/internal/wsm"
var x = wsm.Bound`, []string{"a.go:3:9: wsm.Bound is internal/state/workspacestate.Limit"}},
		{"a function, by the store under another name", movedFile, `import state "zettel/daemon/internal/wsm"
var x = state.FamilyRoots(nil)`, []string{"a.go:3:9: state.FamilyRoots is internal/state/workspacestate.FamilyRoots"}},
		{"a variable an ordinary file of the store takes its value from", "types.go", `import "zettel/daemon/internal/wsm"
var x = wsm.Bound`, nil},
		{"the store's own type", movedFile, `import "zettel/daemon/internal/wsm"
var x wsm.Own`, nil},
		{"a type of the standard library", movedFile, `import "zettel/daemon/internal/wsm"
var x wsm.Instant`, nil},
		{"the row's own package", movedFile, `import "zettel/daemon/internal/state/workspacestate"
var x workspacestate.Workspace`, nil},
		{"a field of that name", movedFile, `import "zettel/daemon/internal/wsm"
var x = deps.wsm.Workspace
var _ wsm.Own`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			fset := token.NewFileSet()
			parse := func(name, source string) *ast.File {
				file, err := parser.ParseFile(fset, name, source, 0)
				if err != nil {
					t.Fatalf("parse %s: %v", name, err)
				}
				return file
			}
			aliases := map[string]movedOriginal{}
			aliasesIn(tc.storeFile, parse(tc.storeFile, store), aliases)

			// Act
			got := movedNameUses(fset, parse("a.go", "package a\n"+tc.source), aliases)

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("uses = %q, want %q", got, tc.want)
			}
		})
	}
}
