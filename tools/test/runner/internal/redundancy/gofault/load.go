package gofault

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// runtimeImports are the packages runtimeSource imports, whose export data
// the type checker needs beside the module's own.
var runtimeImports = []string{"cmp", "errors", "fmt", "os", "path/filepath", "reflect", "runtime/metrics", "strconv", "strings", "syscall", "time"}

// ListArgs are the `go list` arguments whose output Load reads: every
// package of patterns, and every package they need, compiled for its export
// data.
func ListArgs(patterns []string) []string {
	args := []string{"list", "-deps", "-export", "-json=ImportPath,Dir,GoFiles,CgoFiles,Export,Standard,Module,DepOnly,Name,Imports"}
	return append(append(args, patterns...), runtimeImports...)
}

// Package is one package `go list` answered.
type Package struct {
	ImportPath, Dir, Export, Name string
	GoFiles, CgoFiles, Imports    []string
	Standard, DepOnly             bool
	Module                        *struct{ Path, Dir string }
}

// Shipped are the packages of module that its programs are built from; the
// rest only serve tests. A module with no program is a library, all of it
// shipped. listed is ParseList's answer for the whole module.
func Shipped(module string, listed []Package) map[string]bool {
	byPath := map[string]Package{}
	var mains []string
	for _, p := range listed {
		if p.Module == nil || p.Module.Path != module {
			continue
		}
		byPath[p.ImportPath] = p
		if p.Name == "main" {
			mains = append(mains, p.ImportPath)
		}
	}
	out := map[string]bool{}
	if len(mains) == 0 {
		for path := range byPath {
			out[path] = true
		}
		return out
	}
	for len(mains) > 0 {
		path := mains[len(mains)-1]
		mains = mains[:len(mains)-1]
		if _, ours := byPath[path]; !ours || out[path] {
			continue
		}
		out[path] = true
		mains = append(mains, byPath[path].Imports...)
	}
	return out
}

// ParseList reads ListArgs's output.
func ParseList(r io.Reader) ([]Package, error) {
	var out []Package
	dec := json.NewDecoder(r)
	for {
		var p Package
		if err := dec.Decode(&p); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("gofault: read go list: %w", err)
		}
		out = append(out, p)
	}
}

// exports resolves imports from compiled export data, so a package is
// checked alone, from its own sources.
type exports struct {
	files map[string]string
	fset  *token.FileSet
	gc    types.Importer
	// runtime is the checked runtime package, by its import path.
	runtimePath string
	runtime     *types.Package
}

func newExports(pkgs []Package, runtimePath string) (*exports, error) {
	e := &exports{files: map[string]string{}, fset: token.NewFileSet(), runtimePath: runtimePath}
	for _, p := range pkgs {
		if p.Export != "" {
			e.files[p.ImportPath] = p.Export
		}
	}
	e.gc = importer.ForCompiler(e.fset, "gc", func(path string) (io.ReadCloser, error) {
		f, ok := e.files[path]
		if !ok {
			return nil, fmt.Errorf("gofault: go list answered no export data for %s", path)
		}
		return os.Open(f)
	})
	af, err := parser.ParseFile(e.fset, RuntimeName+".go", runtimeSource, 0)
	if err != nil {
		return nil, fmt.Errorf("gofault: parse the runtime: %w", err)
	}
	conf := types.Config{Importer: e.gc}
	if e.runtime, err = conf.Check(runtimePath, e.fset, []*ast.File{af}, nil); err != nil {
		return nil, fmt.Errorf("gofault: check the runtime: %w", err)
	}
	return e, nil
}

func (e *exports) Import(path string) (*types.Package, error) {
	if path == e.runtimePath {
		return e.runtime, nil
	}
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	return e.gc.Import(path)
}

// mutable says p's production sources are rewritten: a package of module,
// named by the patterns rather than only needed by them, with no cgo.
func mutable(p Package, module string) bool {
	return !p.Standard && !p.DepOnly && p.Module != nil && p.Module.Path == module && len(p.CgoFiles) == 0 && len(p.GoFiles) > 0
}

// check parses and checks one package's files, given as path to source.
func (e *exports) check(path string, files map[string][]byte) (*token.FileSet, map[string]*ast.File, *types.Info, *types.Package, []types.Error, error) {
	fset := token.NewFileSet()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	parsed := map[string]*ast.File{}
	var list []*ast.File
	for _, n := range names {
		af, err := parser.ParseFile(fset, n, files[n], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("gofault: parse %s: %w", n, err)
		}
		parsed[n] = af
		list = append(list, af)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Implicits: map[ast.Node]types.Object{}}
	var errs []types.Error
	conf := types.Config{Importer: e, Error: func(err error) {
		if te, ok := err.(types.Error); ok {
			errs = append(errs, te)
		}
	}}
	pkg, err := conf.Check(path, fset, list, info)
	if err != nil && len(errs) == 0 {
		return nil, nil, nil, nil, nil, fmt.Errorf("gofault: check %s: %w", path, err)
	}
	return fset, parsed, info, pkg, errs, nil
}

func relTo(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}
