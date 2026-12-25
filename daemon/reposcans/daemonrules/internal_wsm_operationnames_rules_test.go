package daemonrules

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryStateOperationNameIsWrittenInTheSource pins the state database's
// `operation` label to a closed set (runtimemetrics' zettel_state_operation
// series): every name that reaches withConn, or the accounting behind it, is a constant the package's sources
// spell, never one built at run time, so no workspace, path or id can become a
// label value.
func TestEveryStateOperationNameIsWrittenInTheSource(t *testing.T) {
	// Arrange
	sourcescan.InPackage(t, internalWsmDir)
	var fset *token.FileSet
	var files []*ast.File
	sourcescan.EachSourceIn(t, ".", false, func(fs *token.FileSet, file *ast.File) {
		fset, files = fs, append(files, file)
	})

	// Act
	names, problems := operationNames(fset, files, "op", "withConn", "takeConn", "note", "abandon")

	// Assert
	if len(problems) != 0 {
		t.Fatalf("a state operation's name must be a constant, at every call it is handed on through:\n%s", strings.Join(problems, "\n"))
	}
	if !slices.Contains(names, "daemon.wsm.workspace") || len(names) < 100 {
		t.Fatalf("operation names found = %v, want the package's hundreds", names)
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "daemon.wsm.") {
			t.Errorf("operation %q is not named daemon.wsm.<verb>", name)
		}
	}
}

// TestOperationNamesFollowsANameToItsSpelling pins the scan itself: what it
// accepts as spelled, and that every way of building a name is refused.
func TestOperationNamesFollowsANameToItsSpelling(t *testing.T) {
	const store = `package sample
import ("fmt"; "net/http")
var _, _ = fmt.Sscan, http.Get
type store struct{}
func (s *store) withConn(ctx int, op string) {}
`
	tests := []struct {
		name    string
		source  string
		names   []string
		problem string
	}{
		{name: "a literal", source: `func a(s *store) { s.withConn(1, "a") }`, names: []string{"a"}},
		{name: "a local constant", source: `func a(s *store) { const op = "a"; s.withConn(1, op) }`, names: []string{"a"}},
		{name: "a package constant", source: `const name = "a"
func a(s *store) { s.withConn(1, name) }`, names: []string{"a"}},
		{name: "constants joined by the compiler", source: `const prefix = "x."
func a(s *store) { const op = prefix + "a"; s.withConn(1, (op)); s.withConn(1, prefix + "b") }`, names: []string{"x.a", "x.b"}},
		{name: "a parameter, followed to every caller", source: `func (s *store) read(op string) { s.withConn(1, op) }
func a(s *store) { s.read("a") }
func b(s *store) { s.read("b") }`, names: []string{"a", "b"}},
		{name: "a parameter kept by a closure", source: `func (s *store) read(op string) { func() { s.withConn(1, op) }() }
func a(s *store) { s.read("a") }`, names: []string{"a"}},
		{name: "a generic caller", source: `func read[T any](s *store, op string) { s.withConn(1, op) }
func a(s *store) { read[int](s, "a") }`, names: []string{"a"}},
		{name: "a table's field", source: `type table struct { readOp string }
var tables = []table{{readOp: "a"}, {"b"}}
func a(s *store, t table) { op := t.readOp; s.withConn(1, op) }`, names: []string{"a", "b"}},
		{name: "a variable given constants", source: `func a(s *store, c bool) { var op = "a"; if c { op = "b" }; s.withConn(1, op) }`, names: []string{"a", "b"}},
		{name: "a local, a field and another type's method that share a carrier's name", source: `func (s *store) read(op string) { s.withConn(1, op) }
type other struct { read func(int) }
type reader struct{}
func (reader) read(id string) {}
func a(s *store, id string, o other) { read := id; reader{}.read(read); o.read(2); s.read("a") }`, names: []string{"a"}},

		{name: "a name joined at run time", source: `func a(s *store, id string) { s.withConn(1, "a"+id) }`, problem: "built at run time"},
		{name: "a caller that joins one", source: `func (s *store) read(op string) { s.withConn(1, op) }
func a(s *store, id string) { s.read("a"+id) }`, problem: "built at run time"},
		{name: "a variable declared with a built name", source: `func a(s *store, id string, c bool) { var op = "a"+id; if c { op = "b" }; s.withConn(1, op) }`, problem: "built at run time"},
		{name: "a parameter overwritten", source: `func (s *store) read(op string) { op = op + "x"; s.withConn(1, op) }
func a(s *store) { s.read("a") }`, problem: "built at run time"},
		{name: "a name grown in place", source: `func a(s *store, id string) { op := "a"; op += id; s.withConn(1, op) }`, problem: "cannot be followed"},
		{name: "a name out of a call of several values", source: `func pair() (string, error) { return "", nil }
func a(s *store) { op, _ := pair(); s.withConn(1, op) }`, problem: "cannot be followed"},
		{name: "a name written through its address", source: `func a(s *store, id string) { op := "a"; fmt.Sscan(id, &op); s.withConn(1, op) }`, problem: "address"},
		{name: "a range variable", source: `func a(s *store, ops []string) { for _, op := range ops { s.withConn(1, op) } }`, problem: "ranges"},
		{name: "a range over a variable assigned outside", source: `func a(s *store, ops []string) { op := "a"; for _, op = range ops { s.withConn(1, op) } }`, problem: "ranges"},
		{name: "a closure's parameter shadowing the outer one", source: `func (s *store) read(op string) { func(op string) { s.withConn(1, op) }("b") }
func a(s *store) { s.read("a") }`, problem: "function literal"},
		{name: "a named result", source: `func a(s *store) (op string) { s.withConn(1, op); return "a" }`, problem: "result"},
		{name: "a field built at run time", source: `type table struct { readOp string }
func a(s *store, id string) { t := table{readOp: "a"+id}; s.withConn(1, t.readOp) }`, problem: "built at run time"},
		{name: "a field built by position", source: `type table struct { readOp string }
func a(s *store, id string) { t := table{"a"+id}; s.withConn(1, t.readOp) }`, problem: "built at run time"},
		{name: "an anonymous struct's field built by position", source: `func a(s *store, id string) { for _, t := range []struct{ op string }{{"a"+id}} { s.withConn(1, t.op) } }`, problem: "built at run time"},
		{name: "a generic struct's field built by position", source: `type table[T any] struct { readOp string }
func a(s *store, id string) { t := table[int]{"a"+id}; s.withConn(1, t.readOp) }`, problem: "built at run time"},
		{name: "a field assigned a built name", source: `type table struct { readOp string }
func a(s *store, id string) { t := table{readOp: "a"}; t.readOp = id+"b"; s.withConn(1, t.readOp) }`, problem: "built at run time"},
		{name: "a field written through its address", source: `type table struct { readOp string }
func a(s *store, id string) { t := table{readOp: "a"}; fmt.Sscan(id, &t.readOp); s.withConn(1, t.readOp) }`, problem: "address"},
		{name: "a field nothing sets", source: `type table struct { readOp string }
func a(s *store, t table) { s.withConn(1, t.readOp) }`, problem: "nothing in the package"},
		{name: "an exported field", source: `type Query struct { Op string }
func a(s *store, q Query) { s.withConn(1, q.Op) }`, problem: "exported"},
		{name: "another package's field", source: `func a(s *store, r *http.Request) { s.withConn(1, r.URL.Path) }`, problem: "cannot be resolved"},
		{name: "an exported variable", source: `var Op = "a"
func a(s *store) { s.withConn(1, Op) }`, problem: "exported"},
		{name: "an exported function handed the name", source: `func Read(s *store, op string) { s.withConn(1, op) }`, problem: "exported"},
		{name: "a carrier taken as a value", source: `func a(s *store) { f := s.withConn; f(1, "a") }`, problem: "as a value"},
		{name: "a carrier behind an interface", source: `type conn interface { withConn(ctx int, op string) }
func a(c conn, id string) { c.withConn(1, id) }`, problem: "interface"},
		{name: "arguments out of one call", source: `func pair(id string) (int, string) { return 1, id }
func a(s *store, id string) { s.withConn(pair(id)) }`, problem: "one call"},
		{name: "a type switch's variable", source: `func a(s *store, x any) { switch v := x.(type) { case string: s.withConn(1, v) } }`, problem: "nothing in the package"},
		{name: "a variable never given a value", source: `func a(s *store) { var op string; s.withConn(1, op) }`, problem: "nothing in the package"},
		{name: "a field set inside a map keyed by another package's type", source: `type table struct { op string }
var tables = map[http.ConnState]table{http.StateNew: {op: fmt.Sprint(1)}}
var other = table{"c"}
func a(s *store, k http.ConnState) { s.withConn(1, tables[k].op) }`, problem: "does not resolve"},
		{name: "a field set by position inside another package's container", source: `type table struct { op string }
var tables = http.List[table]{{"a"+fmt.Sprint(1)}}
var other = table{"c"}
func a(s *store, t table) { s.withConn(1, t.op) }`, problem: "does not resolve"},
		{name: "a struct built through a type parameter", source: `type table struct { op string }
func build[T ~struct{ op string }](id string) T { return T{id} }
var other = table{"c"}
func a(s *store, t table) { s.withConn(1, t.op) }`, problem: "does not resolve"},
		{name: "a method expression", source: `func (s *store) read(op string) { s.withConn(1, op) }
func a(s *store, id string) { (*store).read(s, "a"+id) }`, problem: "as a value"},
		{name: "a converted name", source: `func a(s *store, id []byte) { s.withConn(1, string(id)) }`, problem: "built at run time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "sample.go", store+tt.source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}

			// Act
			names, problems := operationNames(fset, []*ast.File{file}, "op", "withConn")

			// Assert
			if tt.problem == "" {
				if len(problems) != 0 || !slices.Equal(names, tt.names) {
					t.Fatalf("names = %v, problems = %v, want %v and none", names, problems, tt.names)
				}
				return
			}
			if !strings.Contains(strings.Join(problems, "\n"), tt.problem) {
				t.Fatalf("problems = %v, want one saying %q", problems, tt.problem)
			}
		})
	}
}

func TestOperationNamesRefusesASinkItCannotFind(t *testing.T) {
	// Arrange
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "sample.go", "package sample\nfunc withConn(name string) {}", parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	// Act
	_, problems := operationNames(fset, []*ast.File{file}, "op", "withConn")

	// Assert
	if len(problems) != 1 || !strings.Contains(problems[0], "no function withConn takes op") {
		t.Fatalf("problems = %v, want the missing sink named", problems)
	}
}

// operationNames follows the parameter PARAM of each function of SINKS back to
// every constant it can hold in FILES, one package's sources: through each
// parameter it is handed on from, each variable it is kept in, and each struct
// field it is read from. It answers the names, sorted, and every place where
// what the name holds is not a constant.
//
// THE PACKAGE IS TYPE-CHECKED WITHOUT ITS IMPORTS, which would each have to be
// compiled: what the package itself declares still resolves to its one object,
// so a name is followed by what it is, never by how it is spelled. What does not
// resolve is refused.
//
// ONE FORM IS NOT SEEN: a struct converted from another struct type of the same
// shape carries fields that are other objects, and their values are not read.
func operationNames(fset *token.FileSet, files []*ast.File, param string, sinks ...string) (names, problems []string) {
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
	}
	config := types.Config{Importer: noImports{}, Error: func(error) {}}
	// Its error is the missing imports', each already passed to Error.
	_, _ = config.Check("sample", fset, files, info)
	s := newNameScan(fset, files, info)
	for _, sink := range sinks {
		found := false
		for _, n := range s.nodes {
			fn, ok := n.(*ast.FuncDecl)
			if !ok || fn.Name.Name != sink {
				continue
			}
			for _, field := range fn.Type.Params.List {
				for _, id := range field.Names {
					if v, ok := info.Defs[id].(*types.Var); ok && id.Name == param {
						found = true
						s.follow(id, v)
					}
				}
			}
		}
		if !found {
			s.problems[fmt.Sprintf("no function %s takes %s", sink, param)] = true
		}
	}
	return sortedKeys(s.names), sortedKeys(s.problems)
}

// noImports refuses every import: the scan reads one package alone.
type noImports struct{}

func (noImports) Import(string) (*types.Package, error) {
	return nil, errors.New("the scan type-checks one package alone")
}

func sortedKeys(set map[string]bool) []string {
	var keys []string
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// nameScan is one scan of a package: its nodes, indexed in one pass, and what
// was found.
type nameScan struct {
	fset *token.FileSet
	info *types.Info
	// nodes are the statements, literals and functions that can give a
	// variable or a field its value.
	nodes []ast.Node
	// calls are the calls by the called function's name, and idents every
	// identifier by its spelling.
	calls  map[string][]*ast.CallExpr
	idents map[string][]*ast.Ident
	// selected are the identifiers that select from a value.
	selected map[*ast.Ident]bool

	names    map[string]bool
	problems map[string]bool
	followed map[types.Object]bool
}

func newNameScan(fset *token.FileSet, files []*ast.File, info *types.Info) *nameScan {
	s := &nameScan{
		fset: fset, info: info, calls: map[string][]*ast.CallExpr{}, idents: map[string][]*ast.Ident{}, selected: map[*ast.Ident]bool{},
		names: map[string]bool{}, problems: map[string]bool{}, followed: map[types.Object]bool{},
	}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt, *ast.ValueSpec, *ast.RangeStmt, *ast.UnaryExpr, *ast.CompositeLit, *ast.FuncLit, *ast.FuncDecl:
				s.nodes = append(s.nodes, n)
			case *ast.CallExpr:
				if id := calledName(n); id != nil {
					s.calls[id.Name] = append(s.calls[id.Name], n)
				}
			case *ast.SelectorExpr:
				s.selected[n.Sel] = true
			case *ast.Ident:
				s.idents[n.Name] = append(s.idents[n.Name], n)
			}
			return true
		})
	}
	return s
}

// calledName answers the identifier CALL calls its function by, behind any
// receiver and type arguments; nil when it calls no named function.
func calledName(call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}

func (s *nameScan) refuse(at ast.Node, why string) {
	s.problems[fmt.Sprintf("%s: %s", s.fset.Position(at.Pos()), why)] = true
}

// object answers what EXPR names: a variable, a field or a function, itself
// rather than a generic's instance; nil for any other expression.
func (s *nameScan) object(expr ast.Expr) types.Object {
	var id *ast.Ident
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		id = e
	case *ast.SelectorExpr:
		id = e.Sel
	default:
		return nil
	}
	obj := s.info.Defs[id]
	if obj == nil {
		obj = s.info.Uses[id]
	}
	return origin(obj)
}

func origin(obj types.Object) types.Object {
	switch o := obj.(type) {
	case *types.Var:
		return o.Origin()
	case *types.Func:
		return o.Origin()
	}
	return obj
}

// resolve takes the constant EXPR is, or follows the variable or field it
// names.
func (s *nameScan) resolve(expr ast.Expr) {
	if value := s.info.Types[expr].Value; value != nil && value.Kind() == constant.String {
		s.names[constant.StringVal(value)] = true
		return
	}
	switch ast.Unparen(expr).(type) {
	case *ast.Ident, *ast.SelectorExpr:
		if v, ok := s.object(expr).(*types.Var); ok {
			s.follow(expr, v)
			return
		}
		s.refuse(expr, "the name cannot be resolved in this package")
	default:
		s.refuse(expr, "the name is built at run time")
	}
}

// follow resolves everything V, named at AT, is ever given.
func (s *nameScan) follow(at ast.Node, v *types.Var) {
	if s.followed[v] {
		return
	}
	s.followed[v] = true
	if v.Exported() && (v.IsField() || v.Parent() == v.Pkg().Scope()) {
		s.refuse(at, v.Name()+" is exported, so another package can set it")
		return
	}
	given := s.followAssignments(v)
	if v.IsField() {
		given = s.followLiterals(v) || given
	} else {
		given = s.followSignature(at, v) || given
	}
	if !given {
		s.refuse(at, "nothing in the package gives "+v.Name()+" a value the scan follows")
	}
}

// followAssignments resolves every value assigned to V or declared with it, and
// refuses what cannot be read: a range, an address taken, several values out of
// one call.
func (s *nameScan) followAssignments(v *types.Var) (given bool) {
	is := func(expr ast.Expr) bool { return expr != nil && s.object(expr) == types.Object(v) }
	for _, n := range s.nodes {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, left := range n.Lhs {
				if !is(left) {
					continue
				}
				given = true
				if len(n.Lhs) != len(n.Rhs) || n.Tok != token.DEFINE && n.Tok != token.ASSIGN {
					s.refuse(n, v.Name()+" is given a value that cannot be followed")
					continue
				}
				s.resolve(n.Rhs[i])
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if !is(name) || len(n.Values) == 0 {
					continue
				}
				given = true
				if len(n.Names) != len(n.Values) {
					s.refuse(n, v.Name()+" is given a value that cannot be followed")
					continue
				}
				s.resolve(n.Values[i])
			}
		case *ast.RangeStmt:
			if is(n.Key) || is(n.Value) {
				given = true
				s.refuse(n, v.Name()+" ranges over names the scan does not follow")
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND && is(n.X) {
				s.refuse(n, v.Name()+"'s address is taken, so it can be written anywhere")
			}
		}
	}
	return given
}

// followLiterals resolves the field V in every struct literal that sets it, by
// name or by position. A literal whose type does not resolve here, inside a
// container of another package's type or made through a type parameter, is
// refused when it may be one.
func (s *nameScan) followLiterals(v *types.Var) (given bool) {
	for _, n := range s.nodes {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			continue
		}
		structure, resolved := s.structOf(lit)
		for i, elt := range lit.Elts {
			kv, keyed := elt.(*ast.KeyValueExpr)
			switch {
			case !resolved && keyed:
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == v.Name() {
					given = true
					s.refuse(lit, "the type of this literal does not resolve, and it sets "+v.Name())
				}
			case !resolved:
				if value := s.info.Types[elt]; value.Value == nil && (value.Type == nil || types.Identical(value.Type.Underlying(), types.Typ[types.String])) && !isLiteral(elt) {
					given = true
					s.refuse(lit, "the type of this literal does not resolve, and it may set "+v.Name()+" by position")
				}
			case structure == nil:
			case keyed:
				if s.object(kv.Key) == types.Object(v) {
					given = true
					s.resolve(kv.Value)
				}
			case i < structure.NumFields() && structure.Field(i).Origin() == v:
				given = true
				s.resolve(elt)
			}
		}
	}
	return given
}

// isLiteral reports whether EXPR is itself a composite literal, which holds no
// name but in its own elements.
func isLiteral(expr ast.Expr) bool {
	_, ok := ast.Unparen(expr).(*ast.CompositeLit)
	return ok
}

// structOf answers the struct type of LIT, nil for a literal of another kind,
// and whether its type resolves in this package at all.
func (s *nameScan) structOf(lit *ast.CompositeLit) (structure *types.Struct, resolved bool) {
	typ := s.info.Types[lit].Type
	if typ == nil {
		return nil, false
	}
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	if _, generic := typ.(*types.TypeParam); generic || typ.Underlying() == types.Typ[types.Invalid] {
		return nil, false
	}
	structure, _ = typ.Underlying().(*types.Struct)
	return structure, true
}

// followSignature follows V to the callers of the function it is a parameter
// of, and reports whether it is any function's own.
func (s *nameScan) followSignature(at ast.Node, v *types.Var) (own bool) {
	in := func(list *ast.FieldList) int {
		index := 0
		if list != nil {
			for _, field := range list.List {
				for _, id := range field.Names {
					if s.info.Defs[id] == types.Object(v) {
						return index
					}
					index++
				}
			}
		}
		return -1
	}
	for _, n := range s.nodes {
		switch fn := n.(type) {
		case *ast.FuncLit:
			if in(fn.Type.Params) >= 0 || in(fn.Type.Results) >= 0 {
				own = true
				s.refuse(at, v.Name()+" is a function literal's own, whose calls are not followed")
			}
		case *ast.FuncDecl:
			if in(fn.Type.Results) >= 0 {
				own = true
				s.refuse(at, v.Name()+" is a named result, whose returns are not followed")
			}
			if index := in(fn.Type.Params); index >= 0 {
				own = true
				s.followCalls(fn, index)
			}
		}
	}
	return own
}

// followCalls resolves argument INDEX of every call of FN.
func (s *nameScan) followCalls(fn *ast.FuncDecl, index int) {
	name := fn.Name.Name
	if fn.Name.IsExported() {
		s.refuse(fn, name+" is exported and handed an operation's name, so another package chooses it")
		return
	}
	callee := s.info.Defs[fn.Name]
	called := map[*ast.Ident]bool{}
	for _, call := range s.calls[name] {
		id := calledName(call)
		if origin(s.info.Uses[id]) != callee {
			continue
		}
		// A METHOD EXPRESSION ((*store).read(s, op)) takes the receiver as its
		// first argument; it is refused below, as the value it is.
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && s.info.Types[sel.X].IsType() {
			continue
		}
		called[id] = true
		if index >= len(call.Args) {
			s.refuse(call, name+" is given its arguments out of one call, which is not followed")
			continue
		}
		s.resolve(call.Args[index])
	}
	for _, id := range s.idents[name] {
		// A receiver whose type comes from another package does not resolve
		// here. No method of another package has this package's unexported
		// name, so this one may be FN's.
		if s.selected[id] && s.info.Uses[id] == nil {
			s.refuse(id, name+" cannot be resolved, so it may be a call the scan does not see")
		}
		if origin(s.info.Uses[id]) == callee && !called[id] {
			s.refuse(id, name+" is taken as a value, so its calls cannot be followed")
		}
		if method, ok := s.info.Defs[id].(*types.Func); ok && fn.Recv != nil {
			if recv := method.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
				s.refuse(id, name+" is an interface's method too, whose calls cannot be followed")
			}
		}
	}
}
