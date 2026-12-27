package daemonrules

import (
	"bytes"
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

// bareWorkspaceKeys answers the lines of FILE that stamp a log context under a
// bare "workspace" key: an entry of a dlog.Context literal, or an index
// assignment on a variable the file declares as a dlog.Context. dlog promotes
// only workspace_id into the record's own field (dlog.KeyWorkspaceID), so a
// record stamped bare belongs to no workspace's view.
func bareWorkspaceKeys(fset *token.FileSet, file *ast.File) []int {
	contexts := map[*ast.Object]bool{}
	var lines []int
	flag := func(key ast.Expr) {
		if lit, ok := key.(*ast.BasicLit); ok && lit.Value == strconv.Quote("workspace") {
			lines = append(lines, fset.Position(key.Pos()).Line)
		}
	}
	declare := func(name ast.Expr) {
		if id, ok := name.(*ast.Ident); ok && id.Obj != nil {
			contexts[id.Obj] = true
		}
	}
	inDlog := file.Name.Name == "dlog"
	isType := func(e ast.Expr) bool {
		switch t := e.(type) {
		case *ast.SelectorExpr:
			pkg, ok := t.X.(*ast.Ident)
			return ok && pkg.Name == "dlog" && t.Sel.Name == "Context"
		case *ast.Ident:
			return inDlog && t.Name == "Context"
		}
		return false
	}
	isValue := func(e ast.Expr) bool {
		switch v := e.(type) {
		case *ast.CompositeLit:
			return isType(v.Type)
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			return ok && (sel.Sel.Name == "Merge" || sel.Sel.Name == "WithCause") && isDlog(sel.X)
		}
		return false
	}
	literal := func(lit *ast.CompositeLit) {
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				flag(kv.Key)
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if isType(x.Type) {
				literal(x)
				return true
			}
			// A slice or map of contexts elides each element's type.
			var element ast.Expr
			switch t := x.Type.(type) {
			case *ast.ArrayType:
				element = t.Elt
			case *ast.MapType:
				element = t.Value
			}
			if element == nil || !isType(element) {
				return true
			}
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
				}
				if inner, ok := el.(*ast.CompositeLit); ok && inner.Type == nil {
					literal(inner)
				}
			}
		case *ast.Field:
			if isType(x.Type) {
				for _, name := range x.Names {
					declare(name)
				}
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if (x.Type != nil && isType(x.Type)) || (i < len(x.Values) && isValue(x.Values[i])) {
					declare(name)
				}
			}
		case *ast.AssignStmt:
			for i, left := range x.Lhs {
				if len(x.Rhs) == len(x.Lhs) && isValue(x.Rhs[i]) {
					declare(left)
				}
				if index, ok := left.(*ast.IndexExpr); ok {
					if id, ok := index.X.(*ast.Ident); ok && id.Obj != nil && contexts[id.Obj] {
						flag(index.Index)
					}
				}
			}
		}
		return true
	})
	return lines
}

// isDlog reports whether E names the dlog package.
func isDlog(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "dlog"
}

// Every daemon source stamps a record's workspace under dlog.KeyWorkspaceID.
func TestNoDaemonSourceStampsABareWorkspaceKey(t *testing.T) {
	// Arrange.
	sourcescan.InPackage(t, daemonRootDir)
	var sites []string
	scanned := 0

	// Act.
	err := repofiles.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path == "bin" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		// Only a file that spells the key is parsed: the scan needs the
		// parser's object resolution, which the shared tree leaves out.
		if !bytes.Contains(src, []byte(strconv.Quote("workspace"))) {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		for _, line := range bareWorkspaceKeys(fset, file) {
			sites = append(sites, path+":"+strconv.Itoa(line))
		}
		return nil
	})

	// Assert.
	if err != nil || scanned == 0 {
		t.Fatalf("scan of the daemon: %d files, %v", scanned, err)
	}
	if len(sites) != 0 {
		t.Fatalf("log contexts stamp a bare \"workspace\" key; use dlog.KeyWorkspaceID:\n%s", strings.Join(sites, "\n"))
	}
}

func TestTheBareWorkspaceKeyScanFindsEachShape(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"a literal entry", `log.Info("o", "m", dlog.Context{"a": 1, "workspace": ws})`, true},
		{"an element of a slice of contexts", `_ = []dlog.Context{{"workspace": ws}}`, true},
		{"an assignment on a literal's variable", `f := dlog.Context{}; f["workspace"] = ws`, true},
		{"an assignment on a merged context", `f := dlog.Merge(a, b); f["workspace"], f["k"] = ws, 1`, true},
		{"an assignment on a parameter", `func(f dlog.Context) { f["workspace"] = ws }(nil)`, true},
		{"the id key", `_ = dlog.Context{dlog.KeyWorkspaceID: ws}`, false},
		{"another map's workspace key", `m := map[string]any{"workspace": ws}; m["workspace"] = ws`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "x.go", "package x\nfunc _() {\n"+tt.body+"\n}\n", 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}

			// Act.
			got := bareWorkspaceKeys(fset, file)

			// Assert.
			if !slices.Equal(got, map[bool][]int{true: {3}}[tt.want]) {
				t.Fatalf("lines = %v, want a finding %v", got, tt.want)
			}
		})
	}
}
