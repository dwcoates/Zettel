package goscans

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// A PROGRAM CLOSES ITS LOG THROUGH logging.CloseReporting. The close answers a
// failed roll nobody recorded, and the last counts the file refused, so a program
// that drops its error loses them.
//
// The scan needs no guess, because it follows the value itself: what opened the log
// is assigned to a name, and every use of that name's close, resolved by its scope,
// is the call's argument. A close handed to a function of the same package is
// followed into its parameter. Any other use is a finding.

const loggingPath = "zettel/logging"

// logOpener is one function that opens a program's log.
type logOpener struct {
	importPath, name string
	// result is which of its results closes the log, and method says that it is
	// closed by its Close method rather than called.
	result int
	method bool
}

var logOpeners = []logOpener{
	{importPath: "zettel/daemon/internal/dlog", name: "OpenSurfaces", method: true},
	{importPath: "zettel/logging/recordlog", name: "Open", result: 1},
	{importPath: loggingPath, name: "OpenRotatingPair", method: true},
	{importPath: loggingPath, name: "OpenRotating", method: true},
}

// mainPackage is one program's own files, by name.
type mainPackage struct {
	fset  *token.FileSet
	files []*ast.File
}

// parseMain parses SOURCES, the files of one main package, resolving each name to
// what its scope declares.
func parseMain(sources map[string][]byte) (*mainPackage, error) {
	p := &mainPackage{fset: token.NewFileSet()}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		src := sources[name]
		file, err := parser.ParseFile(p.fset, name, src, 0)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, file)
	}
	return p, nil
}

// isCall answers whether expr names the function NAME of the package at
// importPath, as file imports it.
func isCall(file *ast.File, expr ast.Expr, importPath, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	// An imported package's name resolves to nothing in the file.
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return false
	}
	for _, spec := range file.Imports {
		if quoted, err := strconv.Unquote(spec.Path.Value); err != nil || quoted != importPath {
			continue
		}
		if spec.Name != nil {
			return pkg.Name == spec.Name.Name
		}
		return pkg.Name == path.Base(importPath)
	}
	return false
}

// openerOf answers which opener call calls, if any.
func openerOf(file *ast.File, call *ast.CallExpr) (logOpener, bool) {
	for _, o := range logOpeners {
		if isCall(file, call.Fun, o.importPath, o.name) {
			return o, true
		}
	}
	return logOpener{}, false
}

// unreportedCloses answers how many logs p opens, and where one's close is not
// reported.
func (p *mainPackage) unreportedCloses() (opened int, findings []string) {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			kept := map[*ast.CallExpr]*ast.Ident{}
			ast.Inspect(decl, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok || len(assign.Rhs) != 1 {
					return true
				}
				call, ok := assign.Rhs[0].(*ast.CallExpr)
				if !ok {
					return true
				}
				if o, ok := openerOf(file, call); ok && o.result < len(assign.Lhs) {
					if id, ok := assign.Lhs[o.result].(*ast.Ident); ok && id.Name != "_" {
						kept[call] = id
					}
				}
				return true
			})
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				o, ok := openerOf(file, call)
				if !ok {
					return true
				}
				opened++
				id := kept[call]
				if id == nil || id.Obj == nil {
					findings = append(findings, p.at(call)+": the log opened here is given no name of this function's, so its close cannot be reported")
					return true
				}
				reported, wrong := p.closes(file, decl, id.Obj, o.method, map[*ast.Object]bool{})
				findings = append(findings, wrong...)
				if !reported && len(wrong) == 0 {
					findings = append(findings, p.at(call)+": the log opened here is never closed through logging.CloseReporting")
				}
				return true
			})
		}
	}
	return opened, findings
}

// closes answers whether the close OBJ stands for, or has as its method, reaches
// logging.CloseReporting in decl, and every use of that close that does not.
func (p *mainPackage) closes(file *ast.File, decl ast.Node, obj *ast.Object, method bool, seen map[*ast.Object]bool) (reported bool, wrong []string) {
	if seen[obj] {
		return false, nil
	}
	seen[obj] = true
	isClose := func(expr ast.Expr) bool {
		if method {
			sel, ok := expr.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Close" {
				return false
			}
			expr = sel.X
		}
		id, ok := expr.(*ast.Ident)
		return ok && id.Obj == obj
	}
	// fine are the uses that report the close, and the names' own assignments.
	fine := map[ast.Expr]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			for _, name := range n.Names {
				fine[name] = true
			}
		case *ast.AssignStmt:
			for _, to := range n.Lhs {
				fine[to] = true
			}
		case *ast.CallExpr:
			for i, arg := range n.Args {
				if !isClose(arg) {
					continue
				}
				if i == 2 && isCall(file, n.Fun, loggingPath, "CloseReporting") {
					reported, fine[arg] = true, true
					continue
				}
				inFile, fn, param := p.parameter(n.Fun, i)
				if param == nil {
					continue
				}
				fine[arg] = true
				inner, innerWrong := p.closes(inFile, fn, param, false, seen)
				reported = reported || inner
				wrong = append(wrong, innerWrong...)
			}
		}
		return true
	})
	ast.Inspect(decl, func(n ast.Node) bool {
		if expr, ok := n.(ast.Expr); ok && isClose(expr) && !fine[expr] {
			wrong = append(wrong, p.at(n)+": the log's close is used other than as logging.CloseReporting's")
		}
		return true
	})
	return reported, wrong
}

// parameter answers what the i-th argument of a call of fun is named in the
// function of this package it calls, and that function's file. It answers nil for
// any other callee.
func (p *mainPackage) parameter(fun ast.Expr, i int) (*ast.File, *ast.FuncDecl, *ast.Object) {
	callee, ok := fun.(*ast.Ident)
	if !ok || (callee.Obj != nil && callee.Obj.Kind != ast.Fun) {
		return nil, nil, nil
	}
	for _, file := range p.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != callee.Name || fn.Body == nil {
				continue
			}
			at := 0
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					if at == i {
						return file, fn, name.Obj
					}
					at++
				}
			}
		}
	}
	return nil, nil, nil
}

func (p *mainPackage) at(n ast.Node) string {
	pos := p.fset.Position(n.Pos())
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}

func TestUnreportedCloses(t *testing.T) {
	const head = "package main\nimport (\n\"zettel/logging\"\n\"zettel/logging/recordlog\"\n\"zettel/daemon/internal/dlog\"\n)\n"
	const handed = "func main() {\n_, done, _ := recordlog.Open()\nend(1, done)\n}\n"
	tests := []struct {
		name string
		src  string
		// want is a part of each finding, in order.
		want []string
	}{
		{name: "surfaces deferred", src: "func run() { s, _, err := dlog.OpenSurfaces(p); defer logging.CloseReporting(w, `x`, s.Close); s.Global() }"},
		{name: "a record log deferred", src: "func run() { l, done, err := recordlog.Open(); defer logging.CloseReporting(w, `x`, done); l.Info() }"},
		{name: "a pair closed in the function answered", src: "func open() func() { p, err := logging.OpenRotatingPair(); return func() { logging.CloseReporting(w, `x`, p.Close) } }"},
		{name: "another variable of the close's name", src: "func run() { _, done, _ := recordlog.Open(); logging.CloseReporting(w, `x`, done); { done := f(); done() } }"},
		{name: "a field of the close's name", src: "func run() { _, done, _ := recordlog.Open(); logging.CloseReporting(w, `x`, done); v.done() }"},
		{name: "handed to a function that reports it", src: handed + "func end(code int, shut func() error) { logging.CloseReporting(w, `x`, shut) }"},
		{name: "a function that is no opener", src: "func run() { s := dlog.NewTestLogger(); s.Close() }"},

		{name: "dropped in a deferred function", src: "func run() { s, _, _ := dlog.OpenSurfaces(p); defer func() { _ = s.Close() }() }", want: []string{"used other than"}},
		{name: "deferred bare", src: "func run() { s, _, _ := dlog.OpenSurfaces(p); defer s.Close() }", want: []string{"used other than"}},
		{name: "called bare", src: "func run() { _, done, _ := recordlog.Open(); done() }", want: []string{"used other than"}},
		{name: "reported once and dropped once", src: "func run() { _, done, _ := recordlog.Open(); logging.CloseReporting(w, `x`, done); done() }", want: []string{"used other than"}},
		{name: "never closed", src: "func run() { s, _, _ := dlog.OpenSurfaces(p); s.Global() }", want: []string{"never closed"}},
		{name: "a close left out", src: "func run() { l, _, _ := recordlog.Open(); l.Info() }", want: []string{"given no name"}},
		{name: "an open answered as it is", src: "func open() (a, b, c) { return recordlog.Open() }", want: []string{"given no name"}},
		{name: "an open kept by the package", src: "var s, _, _ = dlog.OpenSurfaces(p)", want: []string{"given no name"}},
		{name: "another function of the reporter's name", src: "func run() { s, _, _ := dlog.OpenSurfaces(p); other.CloseReporting(w, `x`, s.Close) }", want: []string{"used other than"}},
		{name: "handed to a function that drops it", src: handed + "func end(code int, shut func() error) { _ = shut() }", want: []string{"used other than"}},
		{name: "handed to a function that forgets it", src: handed + "func end(code int, shut func() error) {}", want: []string{"never closed"}},
		{name: "handed to a function that hands it to itself", src: handed + "func end(code int, shut func() error) { end(code, shut) }", want: []string{"never closed"}},
		{name: "two logs", src: "func run() { a, _, _ := dlog.OpenSurfaces(p); b, _, _ := dlog.OpenSurfaces(q); logging.CloseReporting(w, `x`, a.Close); b.Global() }", want: []string{"never closed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			p, err := parseMain(map[string][]byte{"main.go": []byte(head + tt.src)})
			if err != nil {
				t.Fatal(err)
			}

			// Act
			_, got := p.unreportedCloses()

			// Assert
			if len(got) != len(tt.want) {
				t.Fatalf("findings = %q, want %d", got, len(tt.want))
			}
			for i, part := range tt.want {
				if !strings.HasPrefix(got[i], "main.go:") || !strings.Contains(got[i], part) {
					t.Errorf("finding %q, want its place and %q", got[i], part)
				}
			}
		})
	}
}

func TestUnreportedClosesReadsEveryFileOfAProgram(t *testing.T) {
	// Arrange: the log is opened under another import name in one file, and its close
	// dropped in the next.
	p, err := parseMain(map[string][]byte{
		"a.go": []byte("package main\nimport records \"zettel/logging/recordlog\"\nfunc main() { _, done, _ := records.Open(); end(done) }"),
		"b.go": []byte("package main\nfunc end(shut func() error) {\n_ = shut()\n}"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	opened, got := p.unreportedCloses()

	// Assert
	if opened != 1 || len(got) != 1 || !strings.HasPrefix(got[0], "b.go:3:") {
		t.Fatalf("%d opened with findings %q, want the one dropped in b.go", opened, got)
	}
}

// TestEveryProgramReportsAFailedCloseOfItsLog fails a main package that closes the
// log it opened any other way than through logging.CloseReporting.
func TestEveryProgramReportsAFailedCloseOfItsLog(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	programs := map[string]map[string][]byte{}
	opens := map[string]bool{}
	err := walkTrees(goTrees(t), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(src, []byte("package main\n")) && !bytes.Contains(src, []byte("\npackage main\n")) {
			return nil
		}
		dir := filepath.Dir(path)
		if programs[dir] == nil {
			programs[dir] = map[string][]byte{}
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		programs[dir][rel] = src
		opens[dir] = opens[dir] || slices.ContainsFunc(logOpeners, func(o logOpener) bool { return bytes.Contains(src, []byte("."+o.name+"(")) })
		return nil
	})
	if err != nil {
		t.Fatalf("walk Zettel: %v", err)
	}

	// Act
	opened := 0
	var findings []string
	for _, dir := range slices.Sorted(maps.Keys(programs)) {
		if !opens[dir] {
			continue
		}
		p, err := parseMain(programs[dir])
		if err != nil {
			t.Fatal(err)
		}
		n, found := p.unreportedCloses()
		opened += n
		findings = append(findings, found...)
	}

	// Assert
	if opened == 0 {
		t.Fatal("no program opens a log; the scan read nothing")
	}
	if len(findings) > 0 {
		t.Fatalf("a program that drops its log's failed close loses the failure; close it with logging.CloseReporting:\n%s", strings.Join(findings, "\n"))
	}
}
