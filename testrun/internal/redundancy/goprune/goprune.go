// Package goprune takes tests, and rows of tests, out of a Go package, with
// everything in its test files that only they used.
//
// It reads syntax alone and keeps what it cannot tell apart: a method stays
// when any remaining code uses its name, whatever has it there. What nothing
// used before the tests went stays too, with all it uses, since that is not
// theirs.
package goprune

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Result is what one Prune takes out.
type Result struct {
	Tests, Rows int
	// Helpers are the other declarations gone, each as FILE: NAME.
	Helpers []string
	// Lines is how many fewer the test files hold.
	Lines int
	// Files are the changed files' new contents by path, nil for one that
	// nothing is left in.
	Files map[string][]byte
}

// Write puts the result on disk.
func (r *Result) Write() error {
	for _, p := range slices.Sorted(maps.Keys(r.Files)) {
		var err error
		if src := r.Files[p]; src == nil {
			err = os.Remove(p)
		} else {
			err = os.WriteFile(p, src, 0o644)
		}
		if err != nil {
			return fmt.Errorf("goprune: %w", err)
		}
	}
	return nil
}

// source is one file of the package.
type source struct {
	path string
	src  []byte
	ast  *ast.File
	// other is foo for a file of package foo_test, else empty. What such a file selects may be a helper of foo's own
	// test files.
	other string
	// used are the names it selects from, and spans what goes from inside the
	// tests that stay.
	used  map[string]bool
	spans []span
}

// node is what goes or stays as one: a function, a method, a type, a var
// spec, or a whole const group, since dropping one of its lines renumbers the
// rest.
type node struct {
	file *source
	// names are what it declares in its package, none for a method and blank.
	names []string
	// method is a method's name, of the type recv names.
	method, recv string
	// root says it stays whatever uses it.
	root bool
	code ast.Node
	// from and to bound its text, doc comment included.
	from, to token.Pos
}

func (n *node) label() string {
	name := strings.Join(n.names, ", ")
	if n.method != "" {
		name = n.recv + "." + n.method
	}
	return filepath.Base(n.file.path) + ": " + name
}

var testPrefixes = []string{"Test", "Benchmark", "Fuzz", "Example"}

// isTest says go test runs a function of this name itself.
func isTest(name string) bool {
	for _, p := range testPrefixes {
		if rest, ok := strings.CutPrefix(name, p); ok {
			r, _ := utf8.DecodeRuneInString(rest)
			return rest == "" || !unicode.IsLower(r)
		}
	}
	return false
}

// Prune answers what dir's test files are without the named tests, and
// without the rows named TEST/ROW. It changes nothing on disk.
func Prune(dir string, tests []string) (*Result, error) {
	fset := token.NewFileSet()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, fmt.Errorf("goprune: %w", err)
	}
	gone, rows := map[string]bool{}, map[string][]string{}
	for _, t := range tests {
		if test, _, row := strings.Cut(t, "/"); !row {
			gone[t] = true
		} else if !slices.Contains(rows[test], t) {
			rows[test] = append(rows[test], t)
		}
	}
	for t := range rows {
		if gone[t] {
			return nil, fmt.Errorf("goprune: %s is to go whole, and a row of it too", t)
		}
	}
	var nodes []*node
	var testFiles []*source
	// shipped are the names the package's own code uses: an unexported
	// method of a test type may be there to satisfy an interface of it.
	shipped := map[string]bool{}
	found := map[string]*node{}
	for _, p := range paths {
		s, err := read(fset, p)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(p, "_test.go") {
			ast.Inspect(s.ast, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					shipped[id.Name] = true
				}
				return true
			})
			continue
		}
		if half, ok := strings.CutSuffix(s.ast.Name.Name, "_test"); ok {
			s.other = half
		}
		s.used = map[string]bool{}
		selected(s.ast, s.used)
		testFiles = append(testFiles, s)
		for _, n := range declared(s) {
			if len(n.names) == 1 && isTest(n.names[0]) {
				found[n.names[0]] = n
			}
			nodes = append(nodes, n)
		}
	}
	var missing []string
	for _, t := range append(slices.Collect(maps.Keys(gone)), slices.Collect(maps.Keys(rows))...) {
		if found[t] == nil {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("goprune: %s holds no such test: %s", dir, strings.Join(missing, ", "))
	}
	idle := map[*node]bool{}
	spare := func(method bool) {
		used := live(nodes, shipped, nil, idle)
		for _, n := range nodes {
			if (n.method != "") == method && !used[n] {
				idle[n] = true
			}
		}
	}
	// The methods first: what only they use lives and goes with their type.
	spare(true)
	spare(false)
	r := &Result{Files: map[string][]byte{}}
	for _, t := range slices.Sorted(maps.Keys(rows)) {
		if err := takeRows(fset, found[t], t, rows[t]); err != nil {
			return nil, err
		}
		r.Rows += len(rows[t])
	}
	after := live(nodes, shipped, gone, idle)
	if err := named(nodes, after, gone); err != nil {
		return nil, fmt.Errorf("goprune: %w", err)
	}
	cut := map[*source][]*node{}
	for _, n := range nodes {
		if after[n] {
			continue
		}
		cut[n.file] = append(cut[n.file], n)
		if n.root {
			r.Tests++
		} else {
			r.Helpers = append(r.Helpers, n.label())
		}
	}
	for _, s := range testFiles {
		if len(cut[s]) == 0 && len(s.spans) == 0 {
			continue
		}
		out, err := without(fset, s, cut[s])
		if err != nil {
			return nil, err
		}
		r.Files[s.path] = out
		r.Lines += bytes.Count(s.src, []byte("\n")) - bytes.Count(out, []byte("\n"))
	}
	return r, nil
}

// named refuses a gone test that a string of the remaining code names: it may
// be a process some other test starts by that name, and a test binary asked
// for a test it does not hold passes.
func named(nodes []*node, stays map[*node]bool, gone map[string]bool) error {
	var errs []error
	for _, n := range nodes {
		if !stays[n] {
			continue
		}
		ast.Inspect(n.code, func(x ast.Node) bool {
			if lit, ok := x.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				for _, w := range word.FindAllString(lit.Value, -1) {
					if gone[w] {
						errs = append(errs, fmt.Errorf("%s names %s in a string, so it cannot go alone", n.label(), w))
					}
				}
			}
			return true
		})
	}
	return errors.Join(errs...)
}

var word = regexp.MustCompile(`\w+`)

// declared are the nodes of one test file.
func declared(s *source) []*node {
	var out []*node
	add := func(n *node, doc *ast.CommentGroup) {
		n.file, n.from, n.to = s, n.code.Pos(), n.code.End()
		if doc != nil {
			n.from = doc.Pos()
		}
		out = append(out, n)
	}
	for _, d := range s.ast.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil {
				add(&node{method: name, recv: receiver(d.Recv.List[0].Type), code: d}, d.Doc)
				continue
			}
			add(&node{names: []string{name}, root: isTest(name) || name == "init" || name == "_", code: d}, d.Doc)
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			if d.Tok == token.CONST || !d.Lparen.IsValid() {
				n := &node{code: d}
				for _, spec := range d.Specs {
					n.names = append(n.names, specNames(spec)...)
				}
				n.root = !slices.ContainsFunc(n.names, func(s string) bool { return s != "_" })
				add(n, d.Doc)
				continue
			}
			for _, spec := range d.Specs {
				n := &node{names: specNames(spec), code: spec}
				n.root = !slices.ContainsFunc(n.names, func(s string) bool { return s != "_" })
				var doc *ast.CommentGroup
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					doc = spec.Doc
				case *ast.TypeSpec:
					doc = spec.Doc
				}
				add(n, doc)
			}
		}
	}
	return out
}

func specNames(s ast.Spec) []string {
	switch s := s.(type) {
	case *ast.TypeSpec:
		return []string{s.Name.Name}
	case *ast.ValueSpec:
		var out []string
		for _, id := range s.Names {
			out = append(out, id.Name)
		}
		return out
	}
	return nil
}

// receiver is the type name a method's receiver names.
func receiver(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return receiver(e.X)
	case *ast.ParenExpr:
		return receiver(e.X)
	case *ast.IndexExpr:
		return receiver(e.X)
	case *ast.IndexListExpr:
		return receiver(e.X)
	case *ast.Ident:
		return e.Name
	}
	panic(fmt.Sprintf("goprune: a method's receiver is a %T", e))
}

// live are the nodes some root uses, directly or not, but for the roots gone
// names. An idle node is a root as well, or lives as long as its type when it
// is a method.
func live(nodes []*node, shipped, gone map[string]bool, idle map[*node]bool) map[*node]bool {
	type key struct{ pkg, name string }
	byName := map[key][]*node{}
	for _, n := range nodes {
		for _, name := range n.names {
			byName[key{n.file.ast.Name.Name, name}] = append(byName[key{n.file.ast.Name.Name, name}], n)
		}
	}
	out := map[*node]bool{}
	used := maps.Clone(shipped) // every name some live node selects
	var todo []*node
	reach := func(n *node) {
		if !out[n] {
			out[n] = true
			todo = append(todo, n)
		}
	}
	for _, n := range nodes {
		if n.root && !(len(n.names) == 1 && gone[n.names[0]]) || idle[n] && n.method == "" {
			reach(n)
		}
	}
	for {
		for len(todo) > 0 {
			n := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			uses(n, func(name string, selected bool) {
				pkg := n.file.ast.Name.Name
				if selected {
					used[name] = true
					pkg = n.file.other
				}
				for _, m := range byName[key{pkg, name}] {
					reach(m)
				}
			})
		}
		// A method lives with its type, once something may call it. An
		// exported one may satisfy an interface of any package.
		for _, n := range nodes {
			if n.method == "" || !ast.IsExported(n.method) && !used[n.method] && !idle[n] {
				continue
			}
			types := byName[key{n.file.ast.Name.Name, n.recv}]
			// With no type here it is the package's own, which always lives:
			// a method export_test.go adds.
			if len(types) == 0 || slices.ContainsFunc(types, func(t *node) bool { return out[t] }) {
				reach(n)
			}
		}
		if len(todo) == 0 {
			return out
		}
	}
}

// uses reports the names n's code uses of its package, and those it selects
// from something else.
func uses(n *node, report func(name string, selected bool)) {
	var walk func(x ast.Node) bool
	walk = func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncDecl:
			// Its own name is no use of a function a method shares it with.
			if x.Recv != nil {
				ast.Inspect(x.Recv, walk)
			}
			ast.Inspect(x.Type, walk)
			if x.Body != nil {
				ast.Inspect(x.Body, walk)
			}
			return false
		case *ast.SelectorExpr:
			report(x.Sel.Name, true)
			ast.Inspect(x.X, walk)
			return false
		case *ast.InterfaceType:
			// A method it asks for is one something may call through it.
			for _, f := range x.Methods.List {
				for _, id := range f.Names {
					report(id.Name, true)
				}
			}
		case *ast.Ident:
			if x.Obj == nil || n.file.ast.Scope.Lookup(x.Name) == x.Obj {
				report(x.Name, false)
			}
		}
		return true
	}
	ast.Inspect(n.code, walk)
}

// without is s's text less its spans, the cut nodes and the imports only they used, nil
// when nothing it holds does anything any more.
func without(fset *token.FileSet, s *source, cut []*node) ([]byte, error) {
	spans := s.spans
	drop := func(from, to token.Pos) {
		a, b := fset.Position(from).Offset, fset.Position(to).Offset
		a = bytes.LastIndexByte(s.src[:a], '\n') + 1
		if n := bytes.IndexByte(s.src[b:], '\n'); n >= 0 {
			b += n + 1
		} else {
			b = len(s.src)
		}
		spans = append(spans, span{a, b})
	}
	dropped := map[ast.Node]bool{}
	for _, n := range cut {
		dropped[n.code] = true
	}
	left := false
	kept := map[string]bool{}
	for _, d := range s.ast.Decls {
		g, _ := d.(*ast.GenDecl)
		if g != nil && g.Tok == token.IMPORT {
			continue
		}
		if dropped[d] {
			continue
		}
		if g == nil || !g.Lparen.IsValid() || len(g.Specs) == 0 {
			left = true
			selected(d, kept)
			continue
		}
		specs := 0
		for _, spec := range g.Specs {
			if !dropped[spec] {
				specs++
				selected(spec, kept)
			}
		}
		if specs > 0 {
			left = true
			continue
		}
		from := g.Pos()
		if g.Doc != nil {
			from = g.Doc.Pos()
		}
		drop(from, g.End())
	}
	// An import for its effect alone acts on every file's tests.
	if !left && !slices.ContainsFunc(s.ast.Imports, func(im *ast.ImportSpec) bool {
		return im.Name != nil && im.Name.Name == "_" && im.Path.Value != `"embed"`
	}) {
		return nil, nil
	}
	for _, n := range cut {
		drop(n.from, n.to)
	}
	for _, d := range s.ast.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		specs := 0
		for _, spec := range g.Specs {
			spec := spec.(*ast.ImportSpec)
			name, err := importName(spec, s.used)
			if err != nil {
				return nil, fmt.Errorf("goprune: %s: %w", s.path, err)
			}
			if name == "" || kept[name] {
				specs++
				continue
			}
			from := spec.Pos()
			if spec.Doc != nil {
				from = spec.Doc.Pos()
			}
			drop(from, spec.End())
		}
		if specs == 0 {
			drop(g.Pos(), g.End())
		}
	}
	slices.SortFunc(spans, func(a, b span) int { return a.from - b.from })
	var out bytes.Buffer
	at := 0
	for _, sp := range spans {
		if sp.from > at {
			out.Write(s.src[at:sp.from])
		}
		at = max(at, sp.to)
	}
	out.Write(s.src[at:])
	text, err := format.Source(out.Bytes())
	if err != nil {
		return nil, fmt.Errorf("goprune: %s, with its tests taken out: %w", s.path, err)
	}
	return text, nil
}

// selected adds the names n selects from that n does not declare itself, as
// strings in strings.Cut.
func selected(n ast.Node, into map[string]bool) {
	ast.Inspect(n, func(x ast.Node) bool {
		if sel, ok := x.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				into[id.Name] = true
			}
		}
		return true
	})
}

var version = regexp.MustCompile(`^v[0-9]+$`)

// importName is the name a file knows an import by, "" for a blank or dot
// import. used is what the file selects from: an import that names itself
// must be one of those, or the file would not compile.
func importName(s *ast.ImportSpec, used map[string]bool) (string, error) {
	if s.Name != nil {
		if s.Name.Name == "_" || s.Name.Name == "." {
			return "", nil
		}
		return s.Name.Name, nil
	}
	p := strings.Trim(s.Path.Value, `"`)
	base := path.Base(p)
	if version.MatchString(base) && used[path.Base(path.Dir(p))] {
		return path.Base(path.Dir(p)), nil
	}
	if used[base] {
		return base, nil
	}
	return "", fmt.Errorf("the import of %s has a name its path does not show; name it in the source", p)
}
