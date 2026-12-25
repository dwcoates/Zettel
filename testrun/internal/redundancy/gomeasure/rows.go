package gomeasure

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/redundancy/goprune"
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

// Rows reads how many lines each row takes off the test's source.
func (a adapter) Rows(test *measure.Candidate, rows []string) (map[string]int, error) {
	return goprune.Rows(filepath.Join(a.p.dir, test.File), test.Name, rows)
}

// Without builds the package from the sources `redundancy prune` would leave,
// so what is measured of it is what deleting the rows gives.
func (a adapter) Without(ctx context.Context, gone map[string][]string) (measure.Tables, map[string]string, error) {
	gone, whole := maps.Clone(gone), map[string]string{}
	keep := func(why map[string]string) {
		for t, w := range why {
			whole[t] = w
			delete(gone, t)
		}
	}
	// Each turn but the last leaves one test at least as it is.
	for len(gone) > 0 {
		rows := slices.Sorted(flat(gone))
		pruned, err := goprune.Prune(a.p.dir, rows)
		if err != nil {
			keep(unprunable(a.p.dir, gone))
			continue
		}
		overlay, err := layOver(a.m.overlay, pruned.Files)
		if err != nil {
			return nil, nil, fmt.Errorf("gomeasure: %w", err)
		}
		q := *a.p
		q.bin, q.without = a.p.bin+rowsSuffix, contents(pruned.Files)
		res, err := a.m.buildTests(ctx, &q, overlay, "-gcflags=-e")
		failed := succeeded("the build without the rows the kept tests can do without", res, err)
		if failed == nil {
			return adapter{a.m, &q}, whole, nil
		}
		if err != nil || res.TimedOut {
			return nil, nil, failed
		}
		blamed, err := blame(res.Text(), pruned.Files, gone)
		if err != nil {
			return nil, nil, err
		}
		if len(blamed) == 0 {
			return nil, nil, failed
		}
		keep(blamed)
	}
	return a, whole, nil
}

// unprunable are the tests whose rows cannot be taken out beside those of the
// tests before them, each with why: what the pruner cannot do for one test costs
// that one its saving. Where they cannot all go together, it names one at least.
func unprunable(dir string, gone map[string][]string) map[string]string {
	out := map[string]string{}
	var rows []string
	for _, t := range slices.Sorted(maps.Keys(gone)) {
		with := slices.Concat(rows, gone[t])
		if _, err := goprune.Prune(dir, with); err != nil {
			out[t] = "its rows cannot be taken out: " + strings.ReplaceAll(err.Error(), "\n", "; ")
			continue
		}
		rows = with
	}
	return out
}

// contents names the files by all that is in them.
func contents(files map[string][]byte) string {
	var all []string
	for _, p := range slices.Sorted(maps.Keys(files)) {
		all = append(all, p, string(files[p]))
	}
	return measure.ProcessName(all, "")
}

// rowsSuffix ends the name of the binary built without rows.
const rowsSuffix = "-rows"

// flat are the rows of every test.
func flat(gone map[string][]string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, rows := range gone {
			for _, r := range rows {
				if !yield(r) {
					return
				}
			}
		}
	}
}

// layOver writes an overlay that holds the files as well as what the overlay
// at path does, beside it. A nil file is one deleted.
func layOver(path string, files map[string][]byte) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var o struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &o); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), "rows-")
	if err != nil {
		return "", err
	}
	for p, src := range files {
		if _, held := o.Replace[p]; held {
			return "", fmt.Errorf("%s replaces %s already", path, p)
		}
		to := filepath.Join(dir, filepath.Base(p))
		if src == nil {
			to = ""
		} else if err := os.WriteFile(to, src, 0o644); err != nil {
			return "", err
		}
		o.Replace[p] = to
	}
	if b, err = json.Marshal(o); err != nil {
		return "", err
	}
	out := filepath.Join(dir, "overlay.json")
	return out, os.WriteFile(out, b, 0o644)
}

// compileError is a line of the compiler's: the file, the line and what of it.
var compileError = regexp.MustCompile(`(?m)([^/\s]+_test\.go):(\d+):(?:\d+:)? (.*)$`)

// blame finds the narrowed tests a failed build's errors stand in, each with
// the first. One outside them all, such as an import nothing uses, may be the
// doing of any narrowed test of its file.
func blame(out string, files map[string][]byte, gone map[string][]string) (map[string]string, error) {
	narrowed := map[string]map[string][2]int{} // by file, each test's lines
	for p, src := range files {
		if src == nil {
			continue // it goes whole, so nothing stands in it
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("gomeasure: %w", err)
		}
		tests := map[string][2]int{}
		for _, d := range file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && gone[fd.Name.Name] != nil {
				tests[fd.Name.Name] = [2]int{fset.Position(fd.Pos()).Line, fset.Position(fd.End()).Line}
			}
		}
		narrowed[filepath.Base(p)] = tests
	}
	blamed := map[string]string{}
	for _, e := range compileError.FindAllStringSubmatch(out, -1) {
		tests, why := narrowed[e[1]], e[3]
		line, err := strconv.Atoi(e[2])
		if err != nil {
			return nil, fmt.Errorf("gomeasure: the compiler names line %s: %w", e[2], err)
		}
		in := slices.DeleteFunc(slices.Sorted(maps.Keys(tests)), func(t string) bool { return line < tests[t][0] || line > tests[t][1] })
		if len(in) == 0 {
			in = slices.Sorted(maps.Keys(tests))
		}
		for _, t := range in {
			if blamed[t] == "" {
				blamed[t] = "it does not build without the rows it does not need: " + why
			}
		}
	}
	return blamed, nil
}
