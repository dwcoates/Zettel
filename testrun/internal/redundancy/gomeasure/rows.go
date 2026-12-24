package gomeasure

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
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

// numbered ends the name go test gives a subtest whose own name is taken or
// empty. Which row it is depends on the ones before it.
var numbered = regexp.MustCompile(`#\d+$`)

// rows are the test's direct subtests, by name, or none where one of them
// cannot be asked for by name: it shares its name, or its name holds a slash
// and so reads as a subtest of a row that never ran.
func (r reading) rows(test string) []string {
	rows := map[string]bool{}
	for n := range r.outcomes {
		rest, under := strings.CutPrefix(n, test+"/")
		if !under {
			continue
		}
		row := test + "/" + top(rest)
		if r.outcomes[row] == 0 || numbered.MatchString(row) {
			return nil
		}
		rows[row] = true
	}
	return slices.Sorted(maps.Keys(rows))
}

// RowLines reads the lines of the test's rows off its source.
func (a adapter) RowLines(test *measure.Candidate, rows []string) (map[string]int, error) {
	return rowLines(filepath.Join(a.p.dir, test.File), test, rows)
}

// rowLines are the lines each row takes in the file: those of the element of
// a table in the test's body that holds the row's name, as its key, as one of
// its fields or as all of it. A row named otherwise has none.
func rowLines(path string, test *measure.Candidate, rows []string) (map[string]int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	named := map[string]string{}
	for _, r := range rows {
		named[strings.TrimPrefix(r, test.Name+"/")] = r
	}
	out := map[string]int{}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != test.Name {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			table, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			for i, e := range table.Elts {
				row, ok := named[rowName(e, named)]
				if !ok || out[row] > 0 {
					continue
				}
				from, to := line(e.Pos()), line(e.End())
				// "}, {": the last line stays for the next row.
				if i+1 < len(table.Elts) && to > from && line(table.Elts[i+1].Pos()) == to {
					to--
				}
				out[row] = to - from + 1
			}
			return true
		})
	}
	return out, nil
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
