package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// declaration names one top-level declaration by its package's path inside the
// module.
type declaration struct{ pkg, name string }

func (d declaration) String() string { return d.pkg + "." + d.name }

// moveSet is where each moved declaration goes.
type moveSet map[declaration]string

// spec is what one run is asked to do.
type spec struct {
	moves moveSet
	// names holds the new name of each declaration that takes one, and of each
	// unexported member, whose declaration is spelled Type.member.
	names map[declaration]string
}

// sorted answers the moved declarations in order.
func (m moveSet) sorted() []declaration {
	out := make([]declaration, 0, len(m))
	for from := range m {
		out = append(out, from)
	}
	slices.SortFunc(out, func(a, b declaration) int { return strings.Compare(a.String(), b.String()) })
	return out
}

// source is one parsed file and the bytes it was parsed from.
type source struct {
	path   string
	syntax *ast.File
	body   []byte
	pkg    *checked
}

// checked is one type-checked package: a package with its own test files, or
// its external test package.
type checked struct {
	// path is the package's path inside the module, without the _test of an
	// external test package.
	path string
	// external marks an external test package, which reads path as any
	// importer does.
	external bool
	files    []*source
	info     *types.Info
	types    *types.Package
}

// home is the package the files belong to, an external test package's being
// its own.
func (c *checked) home() string {
	if c.external {
		return c.path + "_test"
	}
	return c.path
}

// module is what the moves are planned over: every package that holds or uses
// a moved declaration.
type module struct {
	root string
	path string
	fset *token.FileSet
	pkgs []*checked
	// aliases holds each name of a loaded package that only repeats another
	// package's, and the original.
	aliases map[declaration]declaration
	// imports holds what each of the module's packages imports of the module,
	// its tests' imports left out.
	imports map[string][]string
	// sources holds every Go file of the module this system builds, tests
	// included, and ignored those only another system or tag does.
	sources, ignored map[string]bool
	// planned holds the text of the files the tree has in the place of what is
	// on disk.
	planned map[string][]byte
}

// text is what the file at PATH holds in the tree the module was read from.
func (m *module) text(path string) ([]byte, error) {
	if body, ok := m.planned[path]; ok {
		return body, nil
	}
	return os.ReadFile(path)
}

// listed is what `go list` says of one package.
type listed struct {
	ImportPath, Dir, Export, Name, ForTest string
	GoFiles, CgoFiles, IgnoredGoFiles      []string
	Imports                                []string
	ImportMap                              map[string]string
	Module                                 *struct {
		Path string
		Main bool
	}
	Error *struct{ Err string }
}

// listArguments are the go command's arguments that build every package of a
// module with its tests and say where each one's export data is. With PLANNED
// the files OVERLAY names stand in for the ones on disk.
//
// IT COMPILES AS EVERY TEST RUN AND DEPLOY DOES, without debug information and
// without paths, so a package that did not change comes from what they already
// compiled. A flag of its own would put a second copy of the whole daemon in the
// build cache on every run (2026-12-26: part of 43 GiB in 45 minutes, and the
// cache's bound then deleted entries a merge gate was using).
func listArguments(planned bool, overlay string) []string {
	args := []string{"list", "-tags=integration", "-trimpath", "-gcflags=all=-dwarf=false", "-test", "-export", "-deps", "-json=ImportPath,Dir,Export,Name,ForTest,GoFiles,CgoFiles,IgnoredGoFiles,Imports,ImportMap,Module,Error"}
	if planned {
		args = append(args, "-overlay="+overlay)
	}
	return append(args, "./...")
}

// load builds the module at ROOT and type-checks the packages of it that READ
// asks for by their path inside the module, with their tests. With PLANNED it
// reads the tree those changes would leave, which OVERLAY names to the go
// command.
func load(root string, read func(path string) bool, planned *changes, overlay string) (*module, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// The go command names files by the directory's real path.
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd := exec.Command("go", listArguments(planned != nil, overlay)...)
	cmd.Dir, cmd.Stderr = root, &stderr
	out, err := cmd.Output()
	if err != nil {
		if planned == nil {
			return nil, fmt.Errorf("the module must build before anything moves: %w\n%s", err, stderr.Bytes())
		}
		return nil, fmt.Errorf("%w\n%s", err, stderr.Bytes())
	}
	var packages []listed
	exports := map[string]string{}
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read go list's answer: %w", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("list %s: %s", p.ImportPath, p.Error.Err)
		}
		exports[p.ImportPath] = p.Export
		packages = append(packages, p)
	}
	m := &module{root: root, fset: token.NewFileSet(), aliases: map[declaration]declaration{}, imports: map[string][]string{}, sources: map[string]bool{}, ignored: map[string]bool{}}
	if planned != nil {
		m.planned = planned.files
	}
	for _, p := range packages {
		if p.Module != nil && p.Module.Main {
			m.path = p.Module.Path
		}
	}
	withTests := map[string]bool{}
	for _, p := range packages {
		if p.ForTest != "" && bare(p.ImportPath) == p.ForTest {
			withTests[p.ForTest] = true
		}
	}
	for _, p := range packages {
		if p.Module == nil || !p.Module.Main || strings.HasSuffix(p.ImportPath, ".test") {
			continue
		}
		for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
			m.sources[absolute(p.Dir, name)] = true
		}
		for _, name := range p.IgnoredGoFiles {
			m.ignored[absolute(p.Dir, name)] = true
		}
		if p.ForTest == "" {
			within := strings.TrimPrefix(p.ImportPath, m.path+"/")
			for _, imported := range p.Imports {
				if ours, ok := strings.CutPrefix(imported, m.path+"/"); ok {
					m.imports[within] = append(m.imports[within], ours)
				}
			}
		}
		// A package with tests is read once, in the variant that holds them.
		own := bare(p.ImportPath)
		if p.ForTest == "" && withTests[own] {
			continue
		}
		external := strings.HasSuffix(p.Name, "_test") && p.ForTest != ""
		// A package recompiled for ANOTHER package's test is that package again.
		if p.ForTest != "" && !external && own != p.ForTest {
			continue
		}
		if external {
			own = p.ForTest
		}
		if !read(strings.TrimPrefix(own, m.path+"/")) {
			continue
		}
		c, err := m.check(p, own, external, exports)
		if err != nil {
			return nil, err
		}
		m.pkgs = append(m.pkgs, c)
		m.findAliases(c)
	}
	return m, nil
}

// findAliases notes C's aliases: a type spelled `Name = pkg.Name` anywhere,
// and a constant or variable spelled so in the file of what has left.
func (m *module) findAliases(c *checked) {
	if c.external {
		return
	}
	note := func(name *ast.Ident, value ast.Expr) {
		selector, ok := value.(*ast.SelectorExpr)
		if !ok {
			return
		}
		object := c.info.Uses[selector.Sel]
		if object == nil || object.Pkg() == nil || object.Parent() != object.Pkg().Scope() {
			return
		}
		if within, ours := strings.CutPrefix(object.Pkg().Path(), m.path+"/"); ours {
			m.aliases[declaration{pkg: c.path, name: name.Name}] = declaration{pkg: within, name: object.Name()}
		}
	}
	for _, file := range c.files {
		for _, decl := range file.syntax.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range group.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Assign.IsValid() {
						note(s.Name, s.Type)
					}
				case *ast.ValueSpec:
					if filepath.Base(file.path) == aliasFile && len(s.Names) == 1 && len(s.Values) == 1 {
						note(s.Names[0], s.Values[0])
					}
				}
			}
		}
	}
}

// absolute is where a file `go list` names NAME for the package at DIR is.
func absolute(dir, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(dir, name)
}

// bare is an import path without the test variant `go list` puts behind it.
func bare(path string) string {
	name, _, _ := strings.Cut(path, " ")
	return name
}

// check parses and type-checks one listed package.
func (m *module) check(p listed, own string, external bool, exports map[string]string) (*checked, error) {
	c := &checked{
		path: strings.TrimPrefix(own, m.path+"/"), external: external,
		info: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}},
	}
	var files []*ast.File
	for _, name := range append(slices.Clone(p.GoFiles), p.CgoFiles...) {
		path := absolute(p.Dir, name)
		body, err := m.text(path)
		if err != nil {
			return nil, err
		}
		syntax, err := parser.ParseFile(m.fset, path, body, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, syntax)
		c.files = append(c.files, &source{path: path, syntax: syntax, body: body, pkg: c})
	}
	lookup := func(path string) (io.ReadCloser, error) {
		if mapped, ok := p.ImportMap[path]; ok {
			path = mapped
		}
		export := exports[path]
		if export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(export)
	}
	config := types.Config{Importer: importer.ForCompiler(m.fset, "gc", lookup), FakeImportC: true}
	checkedPackage, err := config.Check(bare(p.ImportPath), m.fset, files, c.info)
	if err != nil {
		return nil, fmt.Errorf("type-check %s: %w", p.ImportPath, err)
	}
	c.types = checkedPackage
	return c, nil
}
