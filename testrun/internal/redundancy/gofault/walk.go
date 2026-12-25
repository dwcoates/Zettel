package gofault

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
)

// site is one rewritten source range; it carries one or more faults, whose
// ids are consecutive from its first.
type site struct {
	start, end int
	// first indexes the package's faults; n is how many the site has.
	first, n int
	// render draws the site: sub draws a range inside it with the sites it
	// holds applied, and id is the first fault's id.
	render  func(sub func(start, end int) string, id int) string
	dropped bool
}

type file struct {
	path  string
	src   []byte
	name  int // the offset just past the package clause's name
	sites []*site
}

// position is what an expression is used as, which decides its faults.
type position int

const (
	// operand: a surrounding site already breaks what it answers.
	operand position = iota
	// value: it is stored, passed or returned.
	value
	// condition: it decides a branch.
	condition
)

type walker struct {
	p    *pkg
	f    *file
	fset *token.FileSet
	info *types.Info
	// imports maps a package path to the name this file knows it by.
	imports map[string]string
	fn      string
	// results is the enclosing function's result list.
	results *types.Tuple
}

func (w *walker) off(p token.Pos) int { return w.fset.Position(p).Offset }

func (w *walker) add(n ast.Node, ops []string, render func(sub func(int, int) string, id int) string) {
	w.addRange(n.Pos(), n.End(), ops, render)
}

func (w *walker) addRange(start, end token.Pos, ops []string, render func(sub func(int, int) string, id int) string) {
	pos := w.fset.Position(start)
	first := len(w.p.faults)
	for _, op := range ops {
		w.p.faults = append(w.p.faults, Fault{File: w.f.path, Line: pos.Line, Col: pos.Column, Start: pos.Offset, End: w.off(end), Func: w.fn, Op: op, Kind: kindOf(op)})
	}
	w.f.sites = append(w.f.sites, &site{start: w.off(start), end: w.off(end), first: first, n: len(ops), render: render})
}

// wrap replaces e with CALL(id, e).
func (w *walker) wrap(e ast.Expr, op, call string) {
	s, t := w.off(e.Pos()), w.off(e.End())
	w.add(e, []string{op}, func(sub func(int, int) string, id int) string {
		return fmt.Sprintf("%s.%s(%d, %s)", RuntimeName, call, id, sub(s, t))
	})
}

// guard makes a statement removable.
func (w *walker) guard(st ast.Stmt, op string) {
	s, t := w.off(st.Pos()), w.off(st.End())
	w.add(st, []string{op}, func(sub func(int, int) string, id int) string {
		return fmt.Sprintf("if %s.Off(%d) { %s }", RuntimeName, id, sub(s, t))
	})
}

// replaces makes a compound assignment forget what it adds to.
func (w *walker) replaces(s *ast.AssignStmt) {
	if !types.Identical(w.info.TypeOf(s.Lhs[0]), w.info.TypeOf(s.Rhs[0])) {
		return // a shift by another type
	}
	from, to := w.off(s.Pos()), w.off(s.End())
	ls, le, rs, re := w.off(s.Lhs[0].Pos()), w.off(s.Lhs[0].End()), w.off(s.Rhs[0].Pos()), w.off(s.Rhs[0].End())
	w.add(s, []string{s.Tok.String() + " -> ="}, func(sub func(int, int) string, id int) string {
		return fmt.Sprintf("if %s.Off(%d) { %s } else { %s = %s }", RuntimeName, id, sub(from, to), sub(ls, le), sub(rs, re))
	})
}

// skips makes a call answer the argument, or the receiver, it was given of
// the type it answers: what a trim, a round, a clamp or a wrap does shows only
// to a test handing it something it changes.
func (w *walker) skips(c *ast.CallExpr, t types.Type) {
	if t == nil || isContext(t) || isFunc(t) || w.info.Types[c.Fun].IsType() {
		return
	}
	is := func(e ast.Expr) bool {
		tv := w.info.Types[e]
		return tv.IsValue() && tv.Value == nil && !tv.IsNil() && types.Identical(tv.Type, t)
	}
	cs, ce := w.off(c.Pos()), w.off(c.End())
	given := c.Args
	fn, method := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if method {
		given = append([]ast.Expr{fn.X}, given...)
	}
	for _, a := range given {
		if plain(a) && is(a) {
			again := string(w.f.src[w.off(a.Pos()):w.off(a.End())])
			w.add(c, []string{"call -> its argument"}, func(sub func(int, int) string, id int) string {
				return fmt.Sprintf("%s.Instead(%d, %s, %s)", RuntimeName, id, sub(cs, ce), again)
			})
			return
		}
	}
	// An argument that is no plain name is evaluated once only, by a helper
	// that makes the call itself.
	sig, ok := w.info.TypeOf(c.Fun).(*types.Signature)
	if !ok || w.info.Types[c.Fun].IsBuiltin() || sig.Variadic() || len(c.Args) != 1 || !is(c.Args[0]) || !types.Identical(sig.Params().At(0).Type(), t) {
		return
	}
	fs, fe, as, ae := w.off(c.Fun.Pos()), w.off(c.Fun.End()), w.off(c.Args[0].Pos()), w.off(c.Args[0].End())
	w.add(c, []string{"call -> its argument"}, func(sub func(int, int) string, id int) string {
		return fmt.Sprintf("%s.Through(%d, %s, %s)", RuntimeName, id, sub(fs, fe), sub(as, ae))
	})
}

// plain says e is a variable or a field of one, which reads the same twice.
func plain(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			e = x.X
		case *ast.Ident:
			return true
		default:
			return false
		}
	}
}

// once makes a loop on a condition alone, as over a query's rows, end after
// its first turn. What only a second element shows, one element's test
// cannot.
func (w *walker) once(s *ast.ForStmt) {
	tv := w.info.Types[s.Cond]
	if s.Init != nil || s.Post != nil || tv.Value != nil || !types.Identical(types.Default(tv.Type), types.Typ[types.Bool]) {
		return
	}
	cs, ce := w.off(s.Cond.Pos()), w.off(s.Cond.End())
	w.addRange(s.For, s.Cond.End(), []string{"loop: only once"}, func(sub func(int, int) string, id int) string {
		return fmt.Sprintf("for zettelturns := 0; (%s) && %s.Once(%d, &zettelturns);", sub(cs, ce), RuntimeName, id)
	})
}

func (w *walker) file(af *ast.File) {
	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			w.fn = funcName(d)
			w.function(w.info.Defs[d.Name].Type().(*types.Signature), d.Body)
			w.fn = ""
		case *ast.GenDecl:
			w.varDecl(d)
		}
	}
	sort.SliceStable(w.f.sites, func(i, j int) bool {
		a, b := w.f.sites[i], w.f.sites[j]
		if a.start != b.start {
			return a.start < b.start
		}
		return a.end > b.end
	})
}

func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	return strings.TrimPrefix(types.ExprString(d.Recv.List[0].Type), "*") + "." + d.Name.Name
}

func (w *walker) function(sig *types.Signature, body *ast.BlockStmt) {
	outer := w.results
	w.results = sig.Results()
	w.list(body.List)
	w.results = outer
}

func (w *walker) varDecl(d *ast.GenDecl) {
	if d.Tok != token.VAR {
		return
	}
	for _, sp := range d.Specs {
		if vs, ok := sp.(*ast.ValueSpec); ok {
			w.values(vs.Values)
		}
	}
}

func (w *walker) values(es []ast.Expr) {
	for _, e := range es {
		w.expr(e, value)
	}
}

// list walks a statement list, the only place a statement may be guarded.
func (w *walker) list(ss []ast.Stmt) {
	for _, s := range ss {
		w.stmt(s, true)
	}
}

func (w *walker) stmt(s ast.Stmt, listed bool) {
	switch s := s.(type) {
	case nil:
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok && listed && !w.unremovable(call) {
			w.guard(s, "remove call")
		}
		w.effect(s.X)
	case *ast.AssignStmt:
		w.assign(s, listed)
	case *ast.IncDecStmt:
		if listed {
			w.guard(s, "remove "+s.Tok.String())
		}
	case *ast.GoStmt:
		if listed {
			w.guard(s, "remove go")
		}
		w.effect(s.Call)
	case *ast.DeferStmt:
		if listed && !w.unremovable(s.Call) {
			w.guard(s, "remove defer")
		}
		w.effect(s.Call)
	case *ast.SendStmt:
		if listed {
			w.guard(s, "remove send")
		}
		w.expr(s.Chan, operand)
		w.expr(s.Value, value)
	case *ast.ReturnStmt:
		w.ret(s, listed)
	case *ast.BranchStmt:
		if listed && (s.Tok == token.BREAK || s.Tok == token.CONTINUE) {
			w.guard(s, "remove "+s.Tok.String())
		}
	case *ast.DeclStmt:
		if d, ok := s.Decl.(*ast.GenDecl); ok {
			w.varDecl(d)
		}
	case *ast.BlockStmt:
		w.list(s.List)
	case *ast.LabeledStmt:
		w.stmt(s.Stmt, false)
	case *ast.IfStmt:
		w.stmt(s.Init, false)
		w.expr(s.Cond, condition)
		w.list(s.Body.List)
		w.stmt(s.Else, false)
	case *ast.ForStmt:
		w.stmt(s.Init, false)
		if s.Cond != nil {
			w.once(s)
			w.expr(s.Cond, condition)
		}
		w.stmt(s.Post, false)
		w.list(s.Body.List)
	case *ast.RangeStmt:
		pos := operand
		if t := w.info.TypeOf(s.X); t != nil {
			switch t.Underlying().(type) {
			case *types.Slice:
				pos = value
				w.wrap(s.X, "range: only the first", "First")
			case *types.Map:
				pos = value
				w.wrap(s.X, "range: only the first", "FirstKey")
			}
		}
		w.expr(s.X, pos)
		w.list(s.Body.List)
	case *ast.SwitchStmt:
		w.stmt(s.Init, false)
		pos := condition
		if s.Tag != nil {
			w.expr(s.Tag, operand)
			pos = value
		}
		for _, c := range s.Body.List {
			cc := c.(*ast.CaseClause)
			for _, e := range cc.List {
				w.expr(e, pos)
			}
			w.list(cc.Body)
		}
	case *ast.TypeSwitchStmt:
		w.stmt(s.Init, false)
		w.stmt(s.Assign, false)
		for _, c := range s.Body.List {
			w.list(c.(*ast.CaseClause).Body)
		}
	case *ast.SelectStmt:
		for _, c := range s.Body.List {
			cc := c.(*ast.CommClause)
			w.comm(cc.Comm)
			w.list(cc.Body)
		}
	}
}

// effect walks an expression run for what it does: a call there answers
// nothing anyone reads, and after go or defer must stay the call it is.
func (w *walker) effect(e ast.Expr) {
	if c, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		w.call(c)
		return
	}
	w.expr(e, operand)
}

// comm walks a select case, whose own shape (a send, or a receive with or
// without an assignment) must stand: only what it sends to, sends or receives
// from is broken.
func (w *walker) comm(s ast.Stmt) {
	var from ast.Expr
	switch s := s.(type) {
	case nil:
		return
	case *ast.SendStmt:
		w.stmt(s, false)
		return
	case *ast.ExprStmt:
		from = s.X
	case *ast.AssignStmt:
		from = s.Rhs[0]
	}
	if u, ok := ast.Unparen(from).(*ast.UnaryExpr); ok {
		w.expr(u.X, operand)
	}
}

// unremovable calls are a panic (Go counts it a terminating statement) and a
// lock's own calls: without one the next use deadlocks or dies, a fault every
// test reaching it catches and none is needed for.
func (w *walker) unremovable(call *ast.CallExpr) bool {
	switch fn := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		b, ok := w.info.Uses[fn].(*types.Builtin)
		return ok && b.Name() == "panic"
	case *ast.SelectorExpr:
		switch fn.Sel.Name {
		case "Lock", "Unlock", "RLock", "RUnlock":
			return true
		}
	}
	return false
}

func blank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "_"
}

func (w *walker) assign(s *ast.AssignStmt, listed bool) {
	all := true
	for _, l := range s.Lhs {
		all = all && blank(l)
	}
	switch {
	case s.Tok == token.DEFINE && len(s.Lhs) == len(s.Rhs), !listed && s.Tok == token.ASSIGN && !all:
		if len(s.Lhs) == len(s.Rhs) {
			w.values(s.Rhs)
			return
		}
	case s.Tok == token.DEFINE:
		if listed {
			w.zeroVars(s)
		}
	case listed && !all:
		w.guard(s, "remove "+s.Tok.String())
		if s.Tok != token.ASSIGN {
			w.replaces(s)
		}
	}
	for _, r := range s.Rhs {
		w.expr(r, operand)
	}
}

// zeroVars breaks what a call answering several values set: each variable
// but an error (its checks are broken where they stand) and a bool (likewise).
func (w *walker) zeroVars(s *ast.AssignStmt) {
	var names, ops []string
	for _, l := range s.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		t := w.info.TypeOf(id)
		if t == nil || isError(t) || isBool(t) || isContext(t) || isFunc(t) {
			continue
		}
		names = append(names, id.Name)
		ops = append(ops, "zero a result")
	}
	if len(names) == 0 {
		return
	}
	from, to := w.off(s.Pos()), w.off(s.End())
	w.add(s, ops, func(sub func(int, int) string, id int) string {
		var b strings.Builder
		b.WriteString(sub(from, to))
		for i, n := range names {
			fmt.Fprintf(&b, "; %s.ZeroVar(%d, &%s)", RuntimeName, id+i, n)
		}
		return b.String()
	})
}

func (w *walker) ret(s *ast.ReturnStmt, listed bool) {
	if len(s.Results) == 0 {
		if listed && w.results.Len() == 0 {
			w.add(s, []string{"remove return"}, func(_ func(int, int) string, id int) string {
				return fmt.Sprintf("if %s.On(%d) { return }", RuntimeName, id)
			})
		}
		return
	}
	for i, e := range s.Results {
		if i == len(s.Results)-1 && len(s.Results) == w.results.Len() && isError(w.results.At(i).Type()) && w.info.Types[e].IsNil() {
			w.add(e, []string{"nil -> error"}, func(_ func(int, int) string, id int) string {
				return fmt.Sprintf("%s.Err(%d)", RuntimeName, id)
			})
			continue
		}
		w.expr(e, value)
	}
}

func isError(t types.Type) bool {
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() == nil && n.Obj().Name() == "error"
}

func isContext(t types.Type) bool {
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

func isFunc(t types.Type) bool {
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func basic(t types.Type) types.BasicInfo {
	if b, ok := t.Underlying().(*types.Basic); ok {
		return b.Info()
	}
	return 0
}

func isBool(t types.Type) bool { return basic(t)&types.IsBoolean != 0 }

// typeArg is the explicit type argument a constant needs: passed to a generic
// helper, an untyped constant would take its default type, not the one its
// context gives it. ok is false when this file cannot name the type.
func (w *walker) typeArg(t types.Type) (string, bool) {
	switch t {
	case types.Typ[types.String], types.Typ[types.Int], types.Typ[types.Bool]:
		return "", true
	}
	ok := true
	s := types.TypeString(t, func(p *types.Package) string {
		if p == w.p.types {
			return ""
		}
		n, known := w.imports[p.Path()]
		if !known {
			ok = false
		}
		return n
	})
	return "[" + s + "]", ok
}

// constant breaks a constant expression, which holds no site of its own.
func (w *walker) constant(e ast.Expr, tv types.TypeAndValue, pos position) {
	from, to := w.off(e.Pos()), w.off(e.End())
	if b, ok := tv.Type.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		return // an operand of a constant context
	}
	arg, named := w.typeArg(tv.Type)
	if !named {
		// The constant's own declaration may still give the type.
		arg = ""
	}
	call := func(helper, op string) {
		w.add(e, []string{op}, func(sub func(int, int) string, id int) string {
			return fmt.Sprintf("%s.%s%s(%d, %s)", RuntimeName, helper, arg, id, sub(from, to))
		})
	}
	switch tv.Value.Kind() {
	case constant.String:
		s := constant.StringVal(tv.Value)
		variants := sqlVariants(s)
		if len(variants) == 0 && pos == value && s == "" {
			variants = []variant{{op: `"" -> "mutant"`, text: "mutant"}}
		}
		switch {
		case len(variants) > 0:
			ops := make([]string, len(variants))
			var texts strings.Builder
			for i, v := range variants {
				ops[i] = v.op
				texts.WriteString(", " + strconv.Quote(v.text))
			}
			w.add(e, ops, func(sub func(int, int) string, id int) string {
				return fmt.Sprintf("%s.Pick%s(%d, %s%s)", RuntimeName, arg, id, sub(from, to), texts.String())
			})
		case pos == value:
			call("Zero", "string -> \"\"")
		}
	case constant.Bool:
		if pos != operand {
			call("Flip", "flip constant")
		}
	case constant.Int, constant.Float:
		if pos != value {
			return
		}
		_, literal := ast.Unparen(e).(*ast.BasicLit)
		switch {
		case constant.Sign(tv.Value) == 0:
			call("Inc", "0 -> 1")
		case literal && basic(tv.Type)&types.IsNumeric != 0:
			w.add(e, []string{"literal -> 0", "literal + 1"}, func(sub func(int, int) string, id int) string {
				return fmt.Sprintf("%s.Lit%s(%d, %s)", RuntimeName, arg, id, sub(from, to))
			})
		default:
			call("Zero", "constant -> 0")
		}
	}
}

func (w *walker) expr(e ast.Expr, pos position) {
	if e == nil {
		return
	}
	tv := w.info.Types[e]
	switch {
	case tv.IsType(), tv.IsNil(), tv.IsBuiltin():
		return
	case tv.Value != nil:
		w.constant(e, tv, pos)
		return
	}
	// leaf breaks an expression no operator site breaks.
	leaf := func() {
		if tv.Type == nil || !tv.IsValue() || pos == operand {
			return
		}
		if _, multi := tv.Type.(*types.Tuple); multi || isContext(tv.Type) || isFunc(tv.Type) {
			return
		}
		if isBool(tv.Type) {
			w.wrap(e, "negate", "Flip")
			return
		}
		if pos == value {
			w.wrap(e, "value -> zero", "Zero")
		}
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		w.expr(e.X, pos)
	case *ast.BinaryExpr:
		w.binary(e, tv)
	case *ast.UnaryExpr:
		switch e.Op {
		case token.NOT:
			if !w.madeBool(tv) {
				w.wrap(e, "drop !", "Flip")
			}
			w.expr(e.X, operand)
		case token.AND:
			w.expr(e.X, operand)
		default:
			leaf()
			w.expr(e.X, operand)
		}
	case *ast.CallExpr:
		leaf()
		w.skips(e, tv.Type)
		w.call(e)
	case *ast.Ident:
		leaf()
	case *ast.SelectorExpr:
		leaf()
		w.expr(e.X, operand)
	case *ast.IndexExpr:
		leaf()
		w.expr(e.X, operand)
		w.expr(e.Index, operand)
	case *ast.IndexListExpr:
	case *ast.StarExpr:
		leaf()
		w.expr(e.X, operand)
	case *ast.TypeAssertExpr:
		leaf()
		w.expr(e.X, operand)
	case *ast.SliceExpr:
		leaf()
		w.expr(e.X, operand)
		w.expr(e.Low, operand)
		w.expr(e.High, operand)
	case *ast.CompositeLit:
		_, isMap := under(tv.Type).(*types.Map)
		for _, el := range e.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if isMap {
					w.expr(kv.Key, value)
				}
				el = kv.Value
			}
			w.expr(el, value)
		}
	case *ast.FuncLit:
		if sig, ok := tv.Type.(*types.Signature); ok {
			w.function(sig, e.Body)
		}
	}
}

func under(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	return t.Underlying()
}

func (w *walker) call(c *ast.CallExpr) {
	if w.info.Types[c.Fun].IsType() { // a conversion
		w.expr(c.Args[0], operand)
		return
	}
	pos := value
	switch fn := ast.Unparen(c.Fun).(type) {
	case *ast.Ident:
		if b, ok := w.info.Uses[fn].(*types.Builtin); ok {
			switch b.Name() {
			case "append", "make":
			case "new":
				return
			default:
				pos = operand
			}
		}
	case *ast.SelectorExpr:
		if !w.logLevel(fn) {
			w.expr(fn.X, operand)
		}
	case *ast.FuncLit:
		w.expr(fn, operand)
	case *ast.CallExpr:
		w.expr(fn, operand)
	}
	for _, a := range c.Args {
		w.expr(a, pos)
	}
}

// otherLevel is the level a record is written at instead: a record at the
// wrong level is a defect the tests of an error path exist to catch.
var otherLevel = map[string]string{"Error": "Warn", "Warn": "Info", "Info": "Debug", "Debug": "Info"}

// logLevel breaks the level of a logger's call, saying whether fn is one: a
// method named for a level, whose receiver has the other level's method of
// the same shape and is plain enough to evaluate twice.
func (w *walker) logLevel(fn *ast.SelectorExpr) bool {
	other, ok := otherLevel[fn.Sel.Name]
	if !ok {
		return false
	}
	if !plain(fn.X) {
		return false
	}
	recv := w.info.TypeOf(fn.X)
	if recv == nil {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(recv, true, w.p.types, other)
	m, ok := obj.(*types.Func)
	if !ok || !types.Identical(m.Type(), w.info.TypeOf(fn)) {
		return false
	}
	xs, xe := w.off(fn.X.Pos()), w.off(fn.X.End())
	w.add(fn, []string{"level " + fn.Sel.Name + " -> " + other}, func(sub func(int, int) string, id int) string {
		x := sub(xs, xe)
		return fmt.Sprintf("%s.Choose(%d, %s.%s, %s.%s)", RuntimeName, id, x, fn.Sel.Name, x, other)
	})
	return true
}

var (
	cmpOps  = map[token.Token]byte{token.LSS: 'l', token.LEQ: 'L', token.GTR: 'g', token.GEQ: 'G'}
	cmpNext = map[token.Token]string{token.LSS: "< -> <=", token.LEQ: "<= -> <", token.GTR: "> -> >=", token.GEQ: ">= -> >"}
)

// madeBool says an operator's untyped answer was made a named bool, as an
// argument of a type parameter is. A helper answers a plain bool, and the
// code would no longer be of the type it was, which the compiler may take.
func (w *walker) madeBool(tv types.TypeAndValue) bool {
	_, plain := types.Unalias(tv.Type).(*types.Basic)
	return !plain
}

// recovers says an operand calls recover, which answers only the deferred
// function that calls it itself, and no function a rewrite puts it in.
func (w *walker) recovers(c *ast.BinaryExpr) bool {
	found := false
	ast.Inspect(c, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
				b, builtin := w.info.Uses[id].(*types.Builtin)
				found = found || builtin && b.Name() == "recover"
			}
		}
		return !found
	})
	return found
}

func (w *walker) binary(c *ast.BinaryExpr, tv types.TypeAndValue) {
	xs, xe, ys, ye := w.off(c.X.Pos()), w.off(c.X.End()), w.off(c.Y.Pos()), w.off(c.Y.End())
	two := func(op string, format string, args ...any) {
		head := fmt.Sprintf(format, args...)
		w.add(c, strings.Split(op, "\n"), func(sub func(int, int) string, id int) string {
			return fmt.Sprintf("%s.%s, %s, %s)", RuntimeName, strings.ReplaceAll(head, "ID", strconv.Itoa(id)), sub(xs, xe), sub(ys, ye))
		})
	}
	pos := operand
	switch c.Op {
	case token.LSS, token.LEQ, token.GTR, token.GEQ, token.EQL, token.NEQ, token.LAND, token.LOR:
		joins := c.Op == token.LAND || c.Op == token.LOR
		if joins {
			pos = condition
		}
		if w.madeBool(tv) || joins && w.recovers(c) {
			w.expr(c.X, pos)
			w.expr(c.Y, pos)
			return
		}
	}
	switch c.Op {
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		two(cmpNext[c.Op]+"\nnegate "+c.Op.String(), "Cmp(ID, %q", cmpOps[c.Op])
	case token.EQL, token.NEQ:
		w.wrap(c, "negate "+c.Op.String(), "Flip")
	case token.LAND, token.LOR:
		helper, op := "And", "&& -> ||"
		if c.Op == token.LOR {
			helper, op = "Or", "|| -> &&"
		}
		// Whether the right operand runs matters where it can do something.
		acts := false
		ast.Inspect(c.Y, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				acts = acts || !w.info.Types[n.Fun].IsType() && !w.info.Types[n.Fun].IsBuiltin()
			case *ast.UnaryExpr:
				acts = acts || n.Op == token.ARROW
			}
			return true
		})
		w.add(c, []string{op}, func(sub func(int, int) string, id int) string {
			return fmt.Sprintf("%s.%s(%d, %t, %s, func() bool { return %s })", RuntimeName, helper, id, acts, sub(xs, xe), sub(ys, ye))
		})
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM, token.OR, token.AND:
		switch {
		case basic(tv.Type)&types.IsString != 0:
			two("drop the right operand", "Concat(ID")
		case c.Op == token.REM:
			two("% -> *", "Rem(ID")
		case c.Op == token.OR, c.Op == token.AND:
			two("| <-> &", "Bits(ID, %q", c.Op.String()[0])
		default:
			swap := map[token.Token]string{token.ADD: "+ -> -", token.SUB: "- -> +", token.MUL: "* -> /", token.QUO: "/ -> *"}
			two(swap[c.Op], "Arith(ID, %q", c.Op.String()[0])
		}
	}
	w.expr(c.X, pos)
	w.expr(c.Y, pos)
}
