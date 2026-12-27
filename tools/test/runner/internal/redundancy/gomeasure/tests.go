package gomeasure

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/suites"
)

// checkNames refuses a -tests file or a pin no measured package holds: a
// misspelled one would quietly keep nothing.
func checkNames(cfg Config) error {
	missing := map[string]bool{}
	for _, p := range cfg.Pins {
		missing[p] = true
	}
	for _, s := range cfg.Suites {
		dir := filepath.Join(cfg.Module, s.Package)
		names, err := suites.GoTopLevelTestsTagged(dir, s.Tags)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Package, err)
		}
		tests, err := candidates(dir, names)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Package, err)
		}
		for _, f := range s.Tests {
			if !slices.ContainsFunc(tests, func(c *measure.Candidate) bool { return c.File == f }) {
				return fmt.Errorf("%s: %s, named with -tests, holds no test of it", s.Package, f)
			}
		}
		for _, c := range tests {
			delete(missing, c.Name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no measured package holds a pinned test: %s", strings.Join(slices.Sorted(maps.Keys(missing)), ", "))
	}
	return nil
}

// candidates are the named top-level tests of the package in dir, with where
// each stands and how many lines it takes, its doc comment included.
func candidates(dir string, names []string) ([]*measure.Candidate, error) {
	at := map[string]*measure.Candidate{}
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	for _, path := range files {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil {
				continue
			}
			from := fd.Pos()
			if fd.Doc != nil {
				from = fd.Doc.Pos()
			}
			first, last := fset.Position(from).Line, fset.Position(fd.End()).Line
			at[fd.Name.Name] = &measure.Candidate{Name: fd.Name.Name, File: filepath.Base(path), Line: first, Lines: last - first + 1}
		}
	}
	var out []*measure.Candidate
	for _, n := range names {
		c := at[n]
		if c == nil || !strings.HasPrefix(n, "Test") {
			continue // an example or a fuzz target: neither is a candidate
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no test", dir)
	}
	return out, nil
}
