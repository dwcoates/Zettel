package gomeasure

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/redundancy/measure"
)

// pattern is the -test.run value of the named top-level tests, or of the
// named rows of one test: those are all one process can be asked for.
func pattern(names []string) string {
	patterns := gotest.PathsPatterns(names)
	if len(patterns) != 1 {
		panic(fmt.Sprintf("gomeasure: no one process runs %q", names))
	}
	return patterns[0]
}

// TraceRows runs the named rows of the test, or all of it, tracing it. A row
// is a direct subtest.
func (a adapter) TraceRows(ctx context.Context, test string, rows []string) (measure.Traced, []string, error) {
	which := rows
	if len(rows) == 0 {
		which = []string{test}
	}
	t, rd, err := a.trace(ctx, test, pattern(which))
	if err != nil {
		return t, nil, err
	}
	for _, row := range rows {
		if t.Unmeasured == "" && rd.outcomes[row] != passed {
			t.Unmeasured = "a row of it skips or does not run"
		}
	}
	return t, rd.rows(test), nil
}

// rows are the test's direct subtests, by name, whether or not one ran: a
// name that holds a slash reads as a subtest of a row that never did.
func (r reading) rows(test string) []string {
	rows := map[string]bool{}
	for n := range r.outcomes {
		if rest, under := strings.CutPrefix(n, test+"/"); under {
			rows[test+"/"+top(rest)] = true
		}
	}
	return slices.Sorted(maps.Keys(rows))
}

// Rows reads how the test holds its rows off its source.
func (a adapter) Rows(test *measure.Candidate, rows []string) (measure.Rows, error) {
	return rowsIn(filepath.Join(a.p.dir, test.File), test.Name, rows)
}

// rowsIn is how the named test of the file holds its rows. Each must be one
// element of a table that only a loop of t.Run reads, or one t.Run of its own.
//
// A row is found by its name: a string the element holds as its key, as one of
// its fields or as all of it. go test numbers a name that is taken or empty,
// and one made on the way stands nowhere, so neither is found.
func rowsIn(path, test string, rows []string) (measure.Rows, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return measure.Rows{}, fmt.Errorf("parse %s: %w", path, err)
	}
	at := slices.IndexFunc(file.Decls, func(d ast.Decl) bool {
		fd, ok := d.(*ast.FuncDecl)
		return ok && fd.Recv == nil && fd.Name.Name == test
	})
	if at < 0 {
		return measure.Rows{}, fmt.Errorf("%s holds no %s", path, test)
	}
	fd := file.Decls[at].(*ast.FuncDecl)
	h := &holder{fset: fset, body: fd.Body, t: fd.Type.Params.List[0].Names[0].Name, plain: map[string]string{}, named: map[string]string{},
		out: measure.Rows{Lines: map[string]int{}, Stays: map[string]bool{}}}
	for _, im := range file.Imports {
		from, err := strconv.Unquote(im.Path.Value)
		if err != nil {
			return measure.Rows{}, fmt.Errorf("%s imports %s: %w", path, im.Path.Value, err)
		}
		if im.Name == nil && slices.Contains(plainPackages, from) {
			h.plain[from[strings.LastIndex(from, "/")+1:]] = from
		}
	}
	for _, r := range rows {
		h.named[strings.TrimPrefix(r, test+"/")] = r
	}
	h.walk(h.body)
	for _, r := range rows {
		if h.out.Whole == "" && h.out.Lines[r] == 0 {
			h.out.Whole = "no table in its body holds its row " + r
		}
	}
	return h.out, nil
}

// plainPackages are those of the standard library whose functions call nothing
// of what they are given, but for errors and fmt (holder.harmless).
var plainPackages = []string{"bytes", "errors", "fmt", "math", "net/netip", "net/url", "path", "path/filepath", "regexp", "strconv", "strings", "time", "unicode/utf8"}

// holder finds the rows in one test's body.
type holder struct {
	fset *token.FileSet
	body *ast.BlockStmt
	// t is the name of its *testing.T.
	t string
	// plain are the plain packages it imports, by the name it calls them.
	plain map[string]string
	// named are the rows by their own names.
	named map[string]string
	out   measure.Rows
}

func (h *holder) whole(why string) {
	if h.out.Whole == "" {
		h.out.Whole = why
	}
}

// walk finds the loops and the t.Run calls beneath n that run as the test
// itself does, outside every function literal.
func (h *holder) walk(n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if h.runs(n.Body) {
				h.loop(n)
				return false
			}
		case *ast.ForStmt:
			if h.runs(n.Body) {
				h.whole("a loop over no table runs its rows")
				return false
			}
		case *ast.CallExpr:
			if h.isRun(n) {
				h.row(n, n.Args[0], h.lines(n, nil))
				if h.calls(n.Args[1]) {
					h.whole("a row's function is made by a call")
				}
				return false
			}
		}
		return true
	})
}

// isRun says a call is t.Run of a subtest.
func (h *holder) isRun(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Run" || len(c.Args) != 2 {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == h.t
}

// runs says n calls t.Run outside every function literal.
func (h *holder) runs(n ast.Node) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && h.isRun(c) {
			found = true
		}
		_, lit := n.(*ast.FuncLit)
		return !lit && !found
	})
	return found
}

// loop takes the elements of the table a loop of t.Run ranges over.
func (h *holder) loop(r *ast.RangeStmt) {
	table := h.table(r.X)
	if table == nil {
		h.whole("something besides its loop uses its table, or the table is not in its body")
		return
	}
	if h.calls(r.Body) {
		h.whole("its loop runs something for each row outside the row")
		return
	}
	for i, e := range table.Elts {
		var next ast.Expr
		if i+1 < len(table.Elts) {
			next = table.Elts[i+1]
		}
		h.row(e, e, h.lines(e, next))
	}
}

// table is the table x is, or that a variable x alone names, nil for none.
func (h *holder) table(x ast.Expr) *ast.CompositeLit {
	if lit, ok := x.(*ast.CompositeLit); ok {
		return lit
	}
	name, ok := x.(*ast.Ident)
	if !ok {
		return nil
	}
	var table *ast.CompositeLit
	uses := 0
	ast.Inspect(h.body, func(n ast.Node) bool {
		var names, values []ast.Expr
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == name.Name {
				uses++
			}
		case *ast.AssignStmt:
			names, values = n.Lhs, n.Rhs
		case *ast.ValueSpec:
			for _, id := range n.Names {
				names = append(names, id)
			}
			values = n.Values
		}
		if len(names) == 1 && len(values) == 1 {
			if id, ok := names[0].(*ast.Ident); ok && id.Name == name.Name {
				table, _ = values[0].(*ast.CompositeLit)
			}
		}
		return true
	})
	if uses != 2 { // where it is set, and the loop
		return nil
	}
	return table
}

// row takes the row that n, whose name is in e, is.
func (h *holder) row(n ast.Node, e ast.Expr, lines int) {
	name := rowName(e, h.named)
	row := h.named[name]
	if row == "" || h.out.Lines[row] > 0 {
		h.whole("its rows' names are not all in its source, or not each once")
		return
	}
	h.out.Lines[row] = lines
	if h.calls(n) {
		h.out.Stays[row] = true
	}
}

// lines are those n takes. Where the next element begins on n's last line
// ("}, {"), that line stays for it.
func (h *holder) lines(n, next ast.Node) int {
	line := func(p token.Pos) int { return h.fset.Position(p).Line }
	from, to := line(n.Pos()), line(n.End())
	if next != nil && to > from && line(next.Pos()) == to {
		to--
	}
	return to - from + 1
}

// calls says running n may run code a fault can be in: it calls something that
// is not harmless. A function literal runs nothing by standing there, unless a
// call is given it.
func (h *holder) calls(n ast.Node) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if _, lit := n.(*ast.FuncLit); lit || found {
			return false
		}
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if h.isRun(c) {
			found = found || h.calls(c.Args[0]) || h.calls(c.Args[1])
			return false
		}
		if !h.harmless(c) {
			found = true
		}
		for _, a := range c.Args {
			if _, lit := a.(*ast.FuncLit); lit {
				found = true
			}
		}
		return true
	})
	return found
}

// harmless says a call runs no code of the module: a conversion to a built-in
// type, a built-in function, or a plain package's.
func (h *holder) harmless(c *ast.CallExpr) bool {
	switch f := c.Fun.(type) {
	case *ast.ArrayType: // []byte("x")
		return true
	case *ast.Ident:
		return types.Universe.Lookup(f.Name) != nil
	case *ast.SelectorExpr:
		switch x := f.X.(type) {
		case *ast.Ident:
			switch h.plain[x.Name] {
			case "":
				return false
			case "errors": // Is and As ask the error's own methods
				return f.Sel.Name == "New" || f.Sel.Name == "Join"
			case "fmt": // a value may format itself
				return !slices.ContainsFunc(c.Args, func(a ast.Expr) bool { _, lit := a.(*ast.BasicLit); return !lit })
			}
			return true
		case *ast.CallExpr: // time.Unix(0, 0).UTC()
			return h.harmless(x)
		}
	}
	return false
}

// rowName is the first name of those given that a table's element holds.
func rowName(e ast.Expr, named map[string]string) string {
	candidates := []ast.Expr{e}
	if kv, ok := e.(*ast.KeyValueExpr); ok {
		candidates = []ast.Expr{kv.Key, kv.Value}
		e = kv.Value
	}
	if row, ok := e.(*ast.CompositeLit); ok {
		for _, f := range row.Elts {
			if kv, ok := f.(*ast.KeyValueExpr); ok {
				f = kv.Value
			}
			candidates = append(candidates, f)
		}
	}
	for _, c := range candidates {
		lit, ok := c.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		text, err := strconv.Unquote(lit.Value)
		if err != nil {
			panic(fmt.Sprintf("gomeasure: the parser took %s, which is no string: %v", lit.Value, err))
		}
		// As go test names a subtest.
		text = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return '_'
			}
			return r
		}, text)
		if _, ok := named[text]; ok {
			return text
		}
	}
	return ""
}
