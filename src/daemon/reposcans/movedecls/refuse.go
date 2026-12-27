package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// constrained reports whether FILE is built only under some conditions: a
// constraint above its package clause, or a system or processor in its name.
func constrained(file *source) bool {
	for _, group := range file.syntax.Comments {
		for _, comment := range group.List {
			if comment.Pos() < file.syntax.Package && strings.HasPrefix(comment.Text, "//go:build ") {
				return true
			}
		}
	}
	nowhere := build.Context{Compiler: "gc", OpenFile: func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("package p\n")), nil
	}}
	matches, err := nowhere.MatchFile("", filepath.Base(file.path))
	return err == nil && !matches
}

// refuseWhatNoBuildShows refuses the moves that would build and still behave
// differently, and those only another system's build would show.
func (p *planner) refuseWhatNoBuildShows() {
	p.refuseWrittenVariables()
	p.refuseChangedInterfaces()
	p.refuseStructAssertions()
	p.refuseWhatIsNotBuiltHere()
	p.noteFixtures()
	for from, name := range p.renames {
		if owner, _, isMember := strings.Cut(from.name, "."); isMember {
			p.noteRenamedMember(from, owner, name)
		}
	}
	for file, pieces := range p.pieces {
		for _, group := range file.syntax.Comments {
			for _, comment := range group.List {
				if within(pieces, comment.Pos()) != nil && strings.HasPrefix(comment.Text, "//go:embed ") {
					p.problem("%s: what moves embeds a file, which is looked for beside the text that names it", p.at(comment.Pos()))
				}
			}
		}
	}
	for _, pkg := range p.pkgs {
		for id, object := range pkg.info.Defs {
			field, ok := object.(*types.Var)
			if !ok || !field.Embedded() {
				continue
			}
			if name := p.renames[declaration{pkg: pkg.home(), name: field.Name()}]; name != "" {
				p.problem("%s: renaming %s renames this embedded field, which what encodes the struct would show", p.at(id.Pos()), field.Name())
			}
		}
	}
}

// within answers the one of PIECES that POS is in, nil for none.
func within(pieces []piece, pos token.Pos) *piece {
	for i := range pieces {
		if pieces[i].from <= pos && pos < pieces[i].to {
			return &pieces[i]
		}
	}
	return nil
}

// noteFixtures notes what moving tests leave beside the old package: the files
// they name, which are read from the directory of the package a test is in, and
// the TestMain that sets them up.
func (p *planner) noteFixtures() {
	mains := map[string]token.Pos{} // by the package's path
	for _, pkg := range p.pkgs {
		for _, file := range pkg.files {
			for _, decl := range file.syntax.Decls {
				if f, ok := decl.(*ast.FuncDecl); ok && f.Recv == nil && f.Name.Name == "TestMain" && within(p.pieces[file], f.Pos()) == nil {
					mains[pkg.path] = f.Pos()
				}
			}
		}
	}
	for file, pieces := range p.pieces {
		test := strings.HasSuffix(file.path, "_test.go")
		ast.Inspect(file.syntax, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				moving, main := within(pieces, n.Pos()), mains[file.pkg.path]
				if moving != nil && main.IsValid() && test && n.Recv == nil && testName.MatchString(n.Name.Name) {
					p.notes = append(p.notes, p.at(main)+": the tests that move to "+moving.target+" run without this TestMain")
				}
			case *ast.BasicLit:
				moving := within(pieces, n.Pos())
				if n.Kind != token.STRING || moving == nil {
					return true
				}
				name, err := strconv.Unquote(n.Value)
				if err != nil || name == "" || path.Clean(name) == "." || path.Clean(name) == ".." || strings.ContainsAny(name, "\n\x00") {
					return true
				}
				_, err = os.Stat(filepath.Join(filepath.Dir(file.path), name))
				if strings.Contains(name, "testdata") || test && err == nil {
					p.notes = append(p.notes, fmt.Sprintf("%s: what moves to %s names %q, which stays", p.at(n.Pos()), moving.target, name))
				}
			}
			return true
		})
	}
}

var testName = regexp.MustCompile(`^(Test|Benchmark|Fuzz|Example)`)

// spokenMethods are the methods other packages look for by name.
var spokenMethods = []string{"As", "Error", "Format", "GoString", "Is", "MarshalBinary", "MarshalJSON", "MarshalText", "Scan", "String", "UnmarshalBinary", "UnmarshalJSON", "UnmarshalText", "Unwrap", "Value"}

// noteRenamedMember refuses to give a method a name that changes how others
// treat its type, and notes a field that takes a name an encoding would show.
func (p *planner) noteRenamedMember(from declaration, owner, name string) {
	for _, pkg := range p.pkgs {
		if pkg.home() != from.pkg {
			continue
		}
		object := pkg.types.Scope().Lookup(owner)
		if object == nil {
			continue
		}
		_, member, _ := strings.Cut(from.name, ".")
		found, _, _ := types.LookupFieldOrMethod(object.Type(), true, pkg.types, member)
		if found == nil {
			continue // plan says it is not declared
		}
		if _, isMethod := found.(*types.Func); isMethod && slices.Contains(spokenMethods, name) {
			p.problem("%s: %s would become %s, a method other packages look for", p.at(found.Pos()), from, name)
		}
		if had, _, _ := types.LookupFieldOrMethod(object.Type(), true, pkg.types, name); had != nil {
			p.problem("%s: %s would become %s, which the type has already", p.at(found.Pos()), from, name)
		}
		if field, isField := found.(*types.Var); isField {
			p.notes = append(p.notes, p.at(field.Pos())+": the field "+from.String()+" becomes "+name+", which JSON and %+v would show")
		}
	}
}

// variable is what decides whether a use of a variable writes to it.
type variable struct {
	// shared marks one that only points at what it holds, so its copy does too,
	// and only a write to the variable itself parts the two.
	shared bool
	// array marks one that holds an array, which a slice of it writes to.
	array bool
	// inside marks one that holds something whose methods write to it.
	inside bool
}

// refuseWrittenVariables refuses to move a variable whose old package keeps a
// name for it, or to point others past that name, when anything writes to it or
// takes its address: the name is a copy of what the variable held at the start.
func (p *planner) refuseWrittenVariables() {
	names := map[string]map[string]variable{} // import path to the variables of two names
	for from, target := range p.wanted {
		for _, pkg := range p.pkgs {
			if pkg.external || pkg.path != from.pkg {
				continue
			}
			object, ok := pkg.types.Scope().Lookup(from.name).(*types.Var)
			if !ok || !p.repointing && !p.keepsAlias(from, object) {
				continue
			}
			if writesToItself(object.Type()) {
				p.problem("%s: %s has methods that write to it, and its other name would be a copy", p.at(object.Pos()), from)
			}
			v := variable{array: holds(object.Type(), isArray), inside: holds(object.Type(), writesToItself)}
			switch object.Type().Underlying().(type) {
			case *types.Map, *types.Slice, *types.Pointer, *types.Chan, *types.Signature, *types.Interface:
				v.shared = true
			}
			note := func(pkg, name string) {
				full := p.path + "/" + pkg
				if names[full] == nil {
					names[full] = map[string]variable{}
				}
				names[full][name] = v
			}
			note(from.pkg, from.name)
			if p.repointing {
				note(target, p.newName(from))
			}
		}
	}
	if len(names) == 0 {
		return
	}
	for _, name := range slices.Concat(slices.Sorted(maps.Keys(p.sources)), slices.Sorted(maps.Keys(p.ignored))) {
		body, err := p.text(name)
		if err != nil {
			p.problem("%v", err)
			return
		}
		own := maps.Clone(names[p.path+"/"+p.within(name)])
		if own == nil && !slices.ContainsFunc(slices.Collect(maps.Keys(names)), func(full string) bool { return bytes.Contains(body, []byte(strconv.Quote(full))) }) {
			continue
		}
		syntax, err := parser.ParseFile(p.fset, name, body, 0)
		if err != nil {
			p.problem("%v", err)
			return
		}
		imported := map[string]map[string]variable{}
		for _, spec := range syntax.Imports {
			full, _ := strconv.Unquote(spec.Path.Value)
			as := path.Base(full)
			for _, pkg := range p.pkgs {
				if p.path+"/"+pkg.path == full && !pkg.external {
					as = pkg.types.Name()
				}
			}
			if spec.Name != nil {
				as = spec.Name.Name
			}
			if as == "." {
				if own == nil {
					own = map[string]variable{}
				}
				maps.Copy(own, names[full])
				continue
			}
			imported[as] = names[full]
		}
		p.refuseWrites(syntax, own, imported)
	}
}

// holds reports whether a T, or what stands in it without a pointer between, is
// what IS asks for.
func holds(t types.Type, is func(types.Type) bool) bool {
	if is(t) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i := range u.NumFields() {
			if holds(u.Field(i).Type(), is) {
				return true
			}
		}
	case *types.Array:
		return holds(u.Elem(), is)
	}
	return false
}

// writesToItself reports whether a variable of type T has methods that take its
// address.
func writesToItself(t types.Type) bool {
	return !types.IsInterface(t) && types.NewMethodSet(types.NewPointer(t)).Len() > types.NewMethodSet(t).Len()
}

func isArray(t types.Type) bool {
	_, ok := t.Underlying().(*types.Array)
	return ok
}

// within is the path inside the module of the package the file NAME is in.
func (p *planner) within(name string) string {
	dir, err := filepath.Rel(p.root, filepath.Dir(name))
	if err != nil {
		return ""
	}
	return filepath.ToSlash(dir)
}

// refuseWrites refuses each write of FILE to one of OWN, the variables of two
// names it can name by themselves, or of IMPORTED, those of the packages it
// names.
func (p *planner) refuseWrites(file *ast.File, own map[string]variable, imported map[string]map[string]variable) {
	written := func(v variable, whole bool) bool { return whole || !v.shared }
	sliced := func(v variable, whole bool) bool { return v.array && written(v, whole) }
	// A method of the variable itself is judged by its type alone.
	called := func(v variable, whole bool) bool { return v.inside && !whole && written(v, whole) }
	// refuse judges EXPR by whether HOW it is used writes to the variable it is,
	// or is a part of when it is not the WHOLE of one.
	refuse := func(expr ast.Expr, how func(v variable, whole bool) bool) {
		at, whole := expr, true
		judge := func(v variable, name string) {
			if !how(v, whole) {
				return
			}
			p.problem("%s: %s is written to here, and its other name would be a copy", p.at(at.Pos()), name)
		}
		for {
			switch e := expr.(type) {
			case *ast.ParenExpr:
				expr = e.X
				continue
			case *ast.StarExpr:
				expr, whole = e.X, false
				continue
			case *ast.IndexExpr:
				expr, whole = e.X, false
				continue
			case *ast.SelectorExpr:
				if base, ok := e.X.(*ast.Ident); ok && base.Obj == nil {
					if v, ok := imported[base.Name][e.Sel.Name]; ok {
						judge(v, e.Sel.Name)
						return
					}
				}
				expr, whole = e.X, false
				continue
			case *ast.Ident:
				// The parser resolves a name of the same file, and leaves another
				// file's unresolved. A local one is resolved to its own place.
				if v, ok := own[e.Name]; ok && (e.Obj == nil || file.Scope.Lookup(e.Name) == e.Obj) {
					judge(v, e.Name)
				}
			}
			return
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			if s.Tok != token.DEFINE {
				for _, left := range s.Lhs {
					refuse(left, written)
				}
			}
		case *ast.IncDecStmt:
			refuse(s.X, written)
		case *ast.UnaryExpr:
			if s.Op == token.AND {
				refuse(s.X, written)
			}
		case *ast.SliceExpr:
			refuse(s.X, sliced)
		case *ast.CallExpr:
			// Of a method called on what a variable holds, not on itself.
			if method, ok := s.Fun.(*ast.SelectorExpr); ok {
				switch method.X.(type) {
				case *ast.SelectorExpr, *ast.IndexExpr:
					refuse(method.X, called)
				}
			}
		case *ast.RangeStmt:
			if s.Tok == token.ASSIGN {
				refuse(s.Key, written)
				if s.Value != nil {
					refuse(s.Value, written)
				}
			}
		}
		return true
	})
}

// place is where a method can be asked for: an unexported one only by its own
// package, an exported one, whose pkg is "", by any.
type place struct{ pkg, name string }

func placeOf(pkg, name string) place {
	if ast.IsExported(name) {
		pkg = ""
	}
	return place{pkg, name}
}

// asking is a method an interface asks for, or a type's own.
type asking struct {
	pos token.Pos
	// owner is the type a method is on.
	owner string
	// shape is what the method takes and answers.
	shape     []string
	was, will place
}

// refuseChangedInterfaces refuses the moves after which a method is what an
// interface asks for and was not, or was and is not: a type assertion between
// the two would change its answer unseen. What the method takes and answers is
// compared only as far as shapeOf tells, which refuses too much rather than too
// little.
func (p *planner) refuseChangedInterfaces() {
	arriving := map[string]bool{} // the exported names methods come to have
	for from, name := range p.renames {
		if strings.Contains(from.name, ".") && ast.IsExported(name) {
			arriving[name] = true
		}
	}
	var asks, methods []asking
	read := map[string]bool{}
	for _, pkg := range p.pkgs {
		for _, file := range pkg.files {
			read[file.path] = true
			landing := func(pos token.Pos) string {
				if moving := within(p.pieces[file], pos); moving != nil {
					return moving.target
				}
				return pkg.home()
			}
			told := func(owner string, name *ast.Ident, shape *ast.FuncType) asking {
				ends := strings.TrimPrefix(p.newName(declaration{pkg: pkg.home(), name: owner + "." + name.Name}), owner+".")
				return asking{pos: name.Pos(), owner: owner, shape: shapeOf(pkg.info, shape), was: placeOf(pkg.home(), name.Name), will: placeOf(landing(name.Pos()), ends)}
			}
			ast.Inspect(file.syntax, func(n ast.Node) bool {
				if d, ok := n.(*ast.FuncDecl); ok && d.Recv != nil && (!ast.IsExported(d.Name.Name) || arriving[d.Name.Name]) {
					methods = append(methods, told(receiver(d.Recv.List[0].Type), d.Name, d.Type))
				}
				eachAsked(n, func(name *ast.Ident, shape *ast.FuncType) {
					if !ast.IsExported(name.Name) || arriving[name.Name] {
						asks = append(asks, told(p.owner(file, pkg.info.Defs[name]), name, shape))
					}
				})
				return true
			})
		}
	}
	for _, name := range slices.Concat(slices.Sorted(maps.Keys(p.sources)), slices.Sorted(maps.Keys(p.ignored))) {
		if read[name] || len(arriving) == 0 {
			continue
		}
		body, err := p.text(name)
		if err != nil {
			p.problem("%v", err)
			return
		}
		if !bytes.Contains(body, []byte("interface")) || !slices.ContainsFunc(slices.Collect(maps.Keys(arriving)), func(name string) bool { return bytes.Contains(body, []byte(name+"(")) }) {
			continue
		}
		syntax, err := parser.ParseFile(p.fset, name, body, parser.SkipObjectResolution)
		if err != nil {
			p.problem("%v", err)
			return
		}
		ast.Inspect(syntax, func(n ast.Node) bool {
			eachAsked(n, func(name *ast.Ident, shape *ast.FuncType) {
				if arriving[name.Name] {
					there := placeOf("", name.Name)
					asks = append(asks, asking{pos: name.Pos(), shape: shapeOf(&types.Info{}, shape), was: there, will: there})
				}
			})
			return true
		})
	}
	for _, ask := range asks {
		for _, method := range methods {
			switch was, will := ask.was == method.was, ask.will == method.will; {
			case was == will || !mayBe(ask.shape, method.shape):
			case was:
				p.problem("%s: this interface asks for %s, and will be parted from %s's", p.at(ask.pos), ask.was.name, method.owner)
			default:
				p.problem("%s: this interface asks for %s, which %s would come to have", p.at(ask.pos), ask.will.name, method.owner)
			}
		}
	}
}

// eachAsked hands ASK each method the interface N names itself, if N is one.
func eachAsked(n ast.Node, ask func(*ast.Ident, *ast.FuncType)) {
	asked, ok := n.(*ast.InterfaceType)
	if !ok {
		return
	}
	for _, method := range asked.Methods.List {
		if shape, ok := method.Type.(*ast.FuncType); ok {
			for _, name := range method.Names {
				ask(name, shape)
			}
		}
	}
}

// What shapeOf says of a type it does not name: one no predeclared type is, or
// one it cannot tell anything about.
const (
	declaredType = "declared"
	unknownType  = "unknown"
)

// shapeOf names the predeclared types F takes and answers, in order. Of a file
// that is not type-checked INFO is empty, and only a type's name tells.
func shapeOf(info *types.Info, f *ast.FuncType) []string {
	var shape []string
	for _, list := range []*ast.FieldList{f.Params, f.Results} {
		shape = append(shape, strconv.Itoa(list.NumFields()))
		if list == nil {
			continue
		}
		for _, field := range list.List {
			name := unknownType
			if t := info.TypeOf(field.Type); t != nil {
				name = declaredType
				if _, isParameter := types.Unalias(t).(*types.TypeParam); isParameter {
					name = unknownType
				}
				if basic := predeclared(t); basic != "" {
					name = basic
				}
			} else if id, ok := field.Type.(*ast.Ident); ok {
				if object := types.Universe.Lookup(id.Name); object != nil && predeclared(object.Type()) != "" {
					name = predeclared(object.Type())
				}
			}
			shape = append(shape, slices.Repeat([]string{name}, max(1, len(field.Names)))...)
		}
	}
	return shape
}

// predeclared names T when it is a basic type or error.
func predeclared(t types.Type) string {
	switch t := types.Unalias(t).(type) {
	case *types.Basic:
		return types.Typ[t.Kind()].Name() // byte is uint8
	case *types.Named:
		if t.Obj().Pkg() == nil {
			return t.Obj().Name()
		}
	}
	return ""
}

// mayBe reports whether two methods of these shapes can be of one type.
func mayBe(a, b []string) bool {
	return slices.EqualFunc(a, b, func(a, b string) bool { return a == b || a == unknownType || b == unknownType })
}

// refuseStructAssertions refuses to take anything from a package that asserts a
// value to be of a struct type without a name: with an unexported field, one
// spelled the same in another package is another type.
func (p *planner) refuseStructAssertions() {
	judge := func(asserted ast.Expr) {
		if pointer, ok := asserted.(*ast.StarExpr); ok {
			asserted = pointer.X
		}
		structure, ok := asserted.(*ast.StructType)
		if !ok {
			return
		}
		for _, field := range structure.Fields.List {
			for _, name := range field.Names {
				if !ast.IsExported(name.Name) {
					p.problem("%s: a value made in another package is never of this type", p.at(asserted.Pos()))
				}
			}
		}
	}
	leaves := map[*checked]bool{}
	for file := range p.pieces {
		leaves[file.pkg] = true
	}
	for pkg := range leaves {
		for _, file := range pkg.files {
			ast.Inspect(file.syntax, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.TypeAssertExpr:
					judge(n.Type)
				case *ast.TypeSwitchStmt:
					for _, clause := range n.Body.List {
						for _, asserted := range clause.(*ast.CaseClause).List {
							judge(asserted)
						}
					}
				}
				return true
			})
		}
	}
}

// refuseWhatIsNotBuiltHere refuses to take a name away from a file only another
// system or tag builds, which the build of the planned tree leaves out.
func (p *planner) refuseWhatIsNotBuiltHere() {
	for _, name := range slices.Sorted(maps.Keys(p.ignored)) {
		home := p.within(name)
		gone := map[string]bool{} // names the package no longer has
		moved := map[string]bool{}
		for _, pkg := range p.pkgs {
			if pkg.external || pkg.path != home {
				continue
			}
			for from := range p.wanted {
				if object := pkg.types.Scope().Lookup(from.name); from.pkg == home && object != nil {
					moved[from.name] = true
					gone[from.name] = !p.keepsAlias(from, object)
				}
			}
			for from := range p.renames {
				if _, member, isMember := strings.Cut(from.name, "."); isMember && from.pkg == home {
					gone[member] = true
				}
			}
		}
		if len(gone) == 0 {
			continue
		}
		body, err := p.text(name)
		if err != nil {
			p.problem("%v", err)
			return
		}
		syntax, err := parser.ParseFile(p.fset, name, body, parser.SkipObjectResolution)
		if err != nil {
			p.problem("%v", err)
			return
		}
		ast.Inspect(syntax, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv != nil && moved[receiver(n.Recv.List[0].Type)] {
					p.problem("%s: this method would be parted from its type, and is not built here", p.at(n.Pos()))
				}
			case *ast.Ident:
				if gone[n.Name] {
					p.problem("%s: %s may no longer be there, and this file is not built here", p.at(n.Pos()), n.Name)
				}
			}
			return true
		})
	}
}

// refuseLostInit refuses to point users past OLD when the package does
// something as it starts, which they may count on, and notes what it imports
// for its effect.
func (p *planner) refuseLostInit(old string) {
	for _, pkg := range p.pkgs {
		if pkg.path != old || pkg.external {
			continue
		}
		for _, file := range pkg.files {
			if strings.HasSuffix(file.path, "_test.go") {
				continue
			}
			for _, spec := range file.syntax.Imports {
				if spec.Name != nil && spec.Name.Name == "_" && spec.Path.Value != `"embed"` {
					p.notes = append(p.notes, fmt.Sprintf("%s: %s imports %s for its effect, which a program that had it only from there loses", p.at(spec.Pos()), old, spec.Path.Value))
				}
			}
			for _, decl := range file.syntax.Decls {
				starts := false
				switch d := decl.(type) {
				case *ast.FuncDecl:
					starts = d.Recv == nil && d.Name.Name == "init"
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if value, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.VAR && value.Names[0].Name == "_" {
							for _, v := range value.Values {
								starts = starts || calls(pkg.info, v)
							}
						}
					}
				}
				if starts {
					p.problem("%s: %s starts something, which a package that stops importing it may count on", p.at(decl.Pos()), old)
				}
			}
		}
	}
}

// calls reports whether working out EXPR calls a function, which a conversion
// does not.
func calls(info *types.Info, expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && !info.Types[call.Fun].IsType() {
			found = true
		}
		return !found
	})
	return found
}
