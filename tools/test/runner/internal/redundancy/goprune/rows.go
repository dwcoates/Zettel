package goprune

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A row is a direct subtest, named TEST/ROW as go test names it. It stands in
// its test's body as one element of a list or as one call, told by its name:
// a name made on the way stands nowhere, and one two places hold is not told
// apart, so such a row cannot be taken out.
//
// This goes by names alone, so it can take out what is no row. Whoever asks
// for it must see that the rows left are the ones that then run.

// place is where a row stands.
type place struct {
	node ast.Node
	// out takes it out of the syntax tree.
	out func()
}

// body is the places a test's body holds, by the subtest's name each gives.
type body map[string][]*place

func placesIn(fd *ast.FuncDecl) body {
	b := body{}
	b.walk(fd, false)
	return b
}

// walk finds the places beneath n outside every function literal, whose rows
// would be another test's. An element of a row's own list is no row.
func (b body) walk(n ast.Node, within bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if list := statements(n); list != nil {
			for _, s := range *list {
				b.call(list, s)
			}
		}
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !isList(lit.Type) {
			return true
		}
		for _, e := range lit.Elts {
			if name, ok := elementName(e); ok && !within {
				b.add(name, &place{node: e, out: func() {
					lit.Elts = slices.DeleteFunc(lit.Elts, func(o ast.Expr) bool { return o == e })
				}})
			}
			b.walk(e, true)
		}
		return false
	})
}

// statements are those n holds, nil where it is no block.
func statements(n ast.Node) *[]ast.Stmt {
	switch n := n.(type) {
	case *ast.BlockStmt:
		return &n.List
	case *ast.CaseClause:
		return &n.Body
	case *ast.CommClause:
		return &n.Body
	}
	return nil
}

func isList(t ast.Expr) bool {
	switch t.(type) {
	case *ast.ArrayType, *ast.MapType:
		return true
	}
	return false
}

// call adds a statement that is one call, by the first string it is given.
func (b body) call(list *[]ast.Stmt, s ast.Stmt) {
	e, ok := s.(*ast.ExprStmt)
	if !ok {
		return
	}
	c, ok := e.X.(*ast.CallExpr)
	if !ok {
		return
	}
	for _, a := range c.Args {
		if name, ok := text(a); ok {
			b.add(name, &place{node: s, out: func() { remove(list, s) }})
			return
		}
	}
}

func remove(list *[]ast.Stmt, s ast.Stmt) {
	*list = slices.DeleteFunc(*list, func(o ast.Stmt) bool { return o == s })
}

func (b body) add(name string, p *place) {
	name = subtestName(name)
	b[name] = append(b[name], p)
}

// elementName is the string that names an element: its key, itself, its field
// called name, or the first string of its fields.
func elementName(e ast.Expr) (string, bool) {
	if kv, ok := e.(*ast.KeyValueExpr); ok {
		if name, ok := text(kv.Key); ok {
			return name, true
		}
		e = kv.Value
	}
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return text(e)
	}
	first, found := "", false
	for _, f := range lit.Elts {
		kv, keyed := f.(*ast.KeyValueExpr)
		if keyed {
			f = kv.Value
		}
		s, ok := text(f)
		if !ok {
			continue
		}
		if keyed {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "name" {
				return s, true
			}
		}
		if !found {
			first, found = s, true
		}
	}
	return first, found
}

// text is the string a literal is.
func text(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		panic(fmt.Sprintf("goprune: the parser took %s, which is no string: %v", lit.Value, err))
	}
	return s, true
}

// subtestName spells a name as go test does for a subtest of it.
func subtestName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('_')
		case !strconv.IsPrint(r):
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// find is the one place of a row, nil where there is none or no telling.
func (b body) find(test, row string) *place {
	if ps := b[strings.TrimPrefix(row, test+"/")]; len(ps) == 1 {
		return ps[0]
	}
	return nil
}

// Rows are the lines each of a test's rows takes, of those Prune can take out.
func Rows(path, test string, rows []string) (map[string]int, error) {
	fset := token.NewFileSet()
	s, err := read(fset, path)
	if err != nil {
		return nil, err
	}
	for _, d := range s.ast.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != test {
			continue
		}
		b, out := placesIn(fd), map[string]int{}
		for _, r := range rows {
			if p := b.find(test, r); p != nil {
				at := s.around(fset, p.node)
				out[r] = bytes.Count(s.src[at.from:at.to], []byte("\n"))
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("goprune: %s holds no such test: %s", path, test)
}

func read(fset *token.FileSet, path string) (*source, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("goprune: %w", err)
	}
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("goprune: %w", err)
	}
	return &source{path: path, src: src, ast: file}, nil
}

// takeRows takes the named rows of the test n declares out of its body, with
// the locals only they used.
func takeRows(fset *token.FileSet, n *node, test string, rows []string) error {
	fd := n.code.(*ast.FuncDecl)
	b, before := placesIn(fd), counted(fd)
	var errs []error
	var gone []*place
	for _, r := range rows {
		if p := b.find(test, r); p != nil {
			gone = append(gone, p)
		} else {
			errs = append(errs, fmt.Errorf("goprune: %s: no one place holds its row %s", filepath.Base(n.file.path), r))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	for _, p := range gone {
		n.file.spans = append(n.file.spans, n.file.around(fset, p.node))
		p.out()
	}
	for {
		after, dropped := counted(fd), false
		ast.Inspect(fd, func(x ast.Node) bool {
			list := statements(x)
			if list == nil {
				return true
			}
			for _, s := range slices.Clone(*list) {
				if o := local(s); o != nil && before[o] > 1 && after[o] == 1 {
					n.file.spans = append(n.file.spans, n.file.around(fset, s))
					remove(list, s)
					dropped = true
				}
			}
			return true
		})
		if !dropped {
			return nil
		}
	}
}

// counted counts the identifiers of each thing fd names, its declaration one. A
// key in a literal that is not plainly a list is a field's name.
func counted(fd *ast.FuncDecl) map[*ast.Object]int {
	out := map[*ast.Object]int{}
	fields := map[ast.Expr]bool{}
	ast.Inspect(fd, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && !isList(lit.Type) {
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					fields[kv.Key] = true
				}
			}
		}
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil && !fields[id] {
			out[id.Obj]++
		}
		return true
	})
	return out
}

// local is what a statement that only declares one name declares.
func local(s ast.Stmt) *ast.Object {
	switch s := s.(type) {
	case *ast.AssignStmt:
		if id, ok := s.Lhs[0].(*ast.Ident); ok && s.Tok == token.DEFINE && len(s.Lhs) == 1 {
			return id.Obj
		}
	case *ast.DeclStmt:
		if g := s.Decl.(*ast.GenDecl); len(g.Specs) == 1 {
			if v, ok := g.Specs[0].(*ast.ValueSpec); ok && len(v.Names) == 1 {
				return v.Names[0].Obj
			}
		}
	}
	return nil
}

// span is a stretch of a file, by offset.
type span struct{ from, to int }

// around is what goes with an element or a statement: its comma, and where
// nothing else stands on its lines, all of them and the comment right above.
func (s *source) around(fset *token.FileSet, n ast.Node) span {
	at := span{fset.Position(n.Pos()).Offset, fset.Position(n.End()).Offset}
	blank := func(b []byte) int { return len(b) - len(bytes.TrimLeft(b, " \t")) }
	comma := at.to + blank(s.src[at.to:])
	for _, c := range s.ast.Comments {
		for _, c := range c.List { // between it and its comma
			if fset.Position(c.Pos()).Offset == comma {
				comma = fset.Position(c.End()).Offset
				comma += blank(s.src[comma:])
			}
		}
	}
	if comma < len(s.src) && s.src[comma] == ',' {
		at.to = comma + 1
	}
	at.to += blank(s.src[at.to:])
	start := bytes.LastIndexByte(s.src[:at.from], '\n') + 1
	end := len(s.src)
	if i := bytes.IndexByte(s.src[at.to:], '\n'); i >= 0 {
		end = at.to + i + 1
	}
	rest := bytes.TrimSpace(s.src[at.to:end])
	if start+blank(s.src[start:]) != at.from || len(rest) > 0 && !bytes.HasPrefix(rest, []byte("//")) {
		return at
	}
	at = span{start, end}
	line := fset.Position(n.Pos()).Line
	i, above := slices.BinarySearchFunc(s.ast.Comments, line-1, func(c *ast.CommentGroup, l int) int {
		return cmp.Compare(fset.Position(c.End()).Line, l)
	})
	if above {
		from := fset.Position(s.ast.Comments[i].Pos()).Offset
		if start := bytes.LastIndexByte(s.src[:from], '\n') + 1; start+blank(s.src[start:]) == from {
			at.from = start
		}
	}
	return at
}
