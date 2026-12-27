// Package sourcescan reads a daemon package's production Go sources, for the
// rule tests that hold a package to a structural rule ("only endTx may roll
// back", "only connected() announces a link").
//
// Those tests each used to glob "*.go", skip "_test.go" and read what was
// left by hand, and a hand-rolled copy that forgot the skip would count a
// test's own mention of the pattern and pass or fail for the wrong reason.
//
// EVERY RULE TEST LIVES IN REPOSCANS (daemonrules), never beside the package
// it holds: the merge gate runs the rule suites first, in a tests round of
// their own, and a rule test anywhere else would run only after the whole run.
// So each call names the package it reads, by its path under the daemon
// module's root (DaemonRoot), and the package is internal to reposcans.
package sourcescan

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
)

// File is one production source file: its name in the package directory and
// its contents, which every scan shares, so none writes to them.
type File struct {
	Name   string
	Source []byte
	// path is where the file is, for Parse.
	path string
}

// Production returns every non-test .go file in the package directory DIR,
// sorted by name: DIR is a path under the daemon module's root
// ("internal/drain"), or an absolute directory. A package with no production
// source fails the test: a structural rule over nothing proves nothing.
func Production(t testing.TB, dir string) []File {
	t.Helper()
	dir = packageDir(t, dir)
	names, err := repofiles.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("sourcescan: glob: %v", err)
	}
	sort.Strings(names)
	var files []File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := repofiles.ReadFile(name)
		if err != nil {
			t.Fatalf("sourcescan: read %s: %v", name, err)
		}
		files = append(files, File{Name: filepath.Base(name), Source: source, path: name})
	}
	if len(files) == 0 {
		t.Fatalf("sourcescan: no production .go files in %s", dir)
	}
	return files
}

// InPackage runs the rest of the test in the package directory DIR (a path
// under the daemon module's root): the directory `go test` ran the rule test
// in while it stood beside that package, so every path it reads relative to
// its working directory ("resolver.go", "../vocab") keeps its meaning in
// reposcans. It changes the process's working directory, so a test calling
// it never runs in parallel; the testing package restores the directory when
// the test ends.
func InPackage(t testing.TB, dir string) {
	t.Helper()
	t.Chdir(packageDir(t, dir))
}

// packageDir resolves DIR, a path under the daemon module's root or an
// absolute directory.
func packageDir(t testing.TB, dir string) string {
	t.Helper()
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(DaemonRoot(t), filepath.FromSlash(dir))
}

// Count is how many times substr occurs across the production sources of the
// package in DIR.
func Count(t testing.TB, dir, substr string) int {
	t.Helper()
	n := 0
	for _, f := range Production(t, dir) {
		n += strings.Count(string(f.Source), substr)
	}
	return n
}

// Sites names the production file of each occurrence of substr, once per
// occurrence and in file order: the one-home tests' list, which reads
// ["keeper.go"] when the rule holds and names every stray site when it does
// not.
func Sites(t testing.TB, dir, substr string) []string {
	t.Helper()
	return sitesBy(t, dir, func(source []byte) int { return strings.Count(string(source), substr) })
}

// SitesMatching is Sites for a pattern: the production file of each match of
// re, once per match and in file order. It is for a one-home rule whose
// shape is not one literal string (an instant a lifetime is ADDED to, say,
// rather than every read of the lifetime).
func SitesMatching(t testing.TB, dir string, re *regexp.Regexp) []string {
	t.Helper()
	return sitesBy(t, dir, func(source []byte) int { return len(re.FindAllIndex(source, -1)) })
}

// sitesBy is the one sites list Sites and SitesMatching share: each production
// file named once per occurrence COUNT finds in it, in file order.
func sitesBy(t testing.TB, dir string, count func(source []byte) int) []string {
	t.Helper()
	var sites []string
	for _, f := range Production(t, dir) {
		for range count(f.Source) {
			sites = append(sites, f.Name)
		}
	}
	return sites
}

// daemonModule is the daemon module's go.mod line, which names its root.
const daemonModule = "module zettel/daemon\n"

// DaemonRoot answers the daemon module's root: the nearest directory at or
// above the package under test whose go.mod declares the zettel/daemon module
// (reposcans' own go.mod, between them, declares another).
func DaemonRoot(t testing.TB) string {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("sourcescan: resolve the package directory: %v", err)
	}
	root, err := daemonRootAbove(dir, repofiles.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// daemonRootAbove is DaemonRoot from dir, reading each go.mod with read. A
// directory without a go.mod, or whose go.mod the unit may not read, is not
// the root; any other failed read is the answer.
func daemonRootAbove(dir string, read func(string) ([]byte, error)) (string, error) {
	for at := dir; ; at = filepath.Dir(at) {
		// The directory itself, or the daemon module inside it: the shared
		// module and the services stand beside the daemon, not inside it.
		for _, root := range []string{at, filepath.Join(at, "daemon")} {
			body, err := read(filepath.Join(root, "go.mod"))
			switch {
			case err == nil && strings.HasPrefix(string(body), daemonModule):
				return root, nil
			case err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission):
				return "", fmt.Errorf("sourcescan: look for the daemon module above %s: %w", dir, err)
			}
		}
		if at == filepath.Dir(at) {
			return "", fmt.Errorf("sourcescan: no zettel go.mod above %s", dir)
		}
	}
}

// EachDaemonSource parses every production .go file under ROOT and hands each
// to VISIT with its file set: the daemon-wide counterpart of Production, for a
// rule that holds across packages ("every child is built in childproc").
//
// The daemon's own root is walked together with the shared module and the
// auxiliary services beside it (DaemonTrees), whose files a rule names by
// their path from the daemon's root: "../src/shared/dlog/sink.go". Any other
// ROOT, a rule's fixture, is walked alone.
//
// It skips tests, hidden directories, the integration and e2e harnesses
// (they start the daemon under test, so nothing in them runs inside a serving
// daemon), reposcans (the rule tests and their helpers), and every
// ROOT-relative directory in SKIP: typically the package
// that owns the rule, the one place it is allowed to break it.
func EachDaemonSource(t testing.TB, root string, skip []string, visit func(fset *token.FileSet, file *ast.File)) {
	t.Helper()
	trees, err := daemonTrees(root, repofiles.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tree := range trees {
		eachSourceUnder(t, root, tree, skip, visit)
	}
}

// DaemonTrees are the directories that hold the code of the daemon and of what
// it is built beside: its own module at ROOT, the shared module and the
// auxiliary services. A rule with a walk of its own walks each.
func DaemonTrees(root string) []string {
	beside := filepath.Join(filepath.Dir(root), "src")
	return []string{root, filepath.Join(beside, "shared"), filepath.Join(beside, "services")}
}

// daemonTrees is the trees a scan of ROOT walks: all of DaemonTrees for the
// daemon's module, ROOT alone for any other directory.
func daemonTrees(root string, read func(string) ([]byte, error)) ([]string, error) {
	body, err := read(filepath.Join(root, "go.mod"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []string{root}, nil
	case err != nil:
		return nil, fmt.Errorf("sourcescan: read the go.mod of %s: %w", root, err)
	case strings.HasPrefix(string(body), daemonModule):
		return DaemonTrees(root), nil
	}
	return []string{root}, nil
}

// learnDir is the knowledge graph service, from the daemon's root: a program of
// its own that no daemon rule holds.
var learnDir = filepath.Join("..", "src", "services", "learn")

// WalkTrees is repofiles.WalkDir over every tree a scan of ROOT walks: the
// daemon's module with the shared module and the auxiliary services beside it
// (DaemonTrees), or ROOT alone for any other directory. FN is handed each path
// as filepath.WalkDir would, under its own tree.
func WalkTrees(root string, fn fs.WalkDirFunc) error {
	trees, err := daemonTrees(root, repofiles.ReadFile)
	if err != nil {
		return err
	}
	learn := filepath.Join(root, learnDir)
	for _, tree := range trees {
		err := repofiles.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && path == learn {
				return filepath.SkipDir
			}
			return fn(path, d, err)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// eachSourceUnder is EachDaemonSource over the one tree TREE, naming paths from
// ROOT.
func eachSourceUnder(t testing.TB, root, tree string, skip []string, visit func(fset *token.FileSet, file *ast.File)) {
	t.Helper()
	err := repofiles.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == "integration" || rel == filepath.Join("tests", "e2e") || rel == "reposcans" || rel == learnDir || slices.Contains(skip, rel) || (path != tree && strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := ParseFile(path)
		if err != nil {
			return err
		}
		visit(Files(), file)
		return nil
	})
	if err != nil {
		t.Fatalf("sourcescan: walk the daemon sources: %v", err)
	}
}

// EachSourceIn parses every .go file in the one directory DIR and hands each
// to VISIT with its file set, sorted by name: production sources only, or with
// WITHTESTS the test files too (a rule over how tests build their fixtures).
// A directory with no such source fails the test: a rule over nothing proves
// nothing.
func EachSourceIn(t testing.TB, dir string, withTests bool, visit func(fset *token.FileSet, file *ast.File)) {
	t.Helper()
	names, err := repofiles.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("sourcescan: glob %s: %v", dir, err)
	}
	sort.Strings(names)
	visited := 0
	for _, name := range names {
		if !withTests && strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := ParseFile(name)
		if err != nil {
			t.Fatalf("sourcescan: parse %s: %v", name, err)
		}
		visit(Files(), file)
		visited++
	}
	if visited == 0 {
		t.Fatalf("sourcescan: no .go files in %s", dir)
	}
}

// IsSelector reports whether N is the qualified reference PKG.NAME.
func IsSelector(n ast.Node, pkg, name string) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg && sel.Sel.Name == name
}

// StringDecl is one package-level const or var whose value is a string
// literal, or a composite literal ([]string{...}) of string literals.
type StringDecl struct {
	Name string
	// Type is the declared type's name ("Edge"), empty when none is written.
	Type string
	// Const reports a const; false is a var.
	Const bool
	// Values are the literal's strings: one for a string literal, each
	// element for a composite.
	Values []string
}

// StringDecls answers every such declaration of the production sources in
// DIR, in file order: THE ONE READER of a package's spelled strings, for a
// rule that needs a package's constants or lists without importing it (a
// vocabulary's kinds, a harness's operation names).
func StringDecls(t testing.TB, dir string) []StringDecl {
	t.Helper()
	var out []StringDecl
	for _, f := range Production(t, dir) {
		file, err := f.Parse()
		if err != nil {
			t.Fatalf("sourcescan: parse %s: %v", f.Name, err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
				continue
			}
			for _, raw := range gen.Specs {
				spec := raw.(*ast.ValueSpec)
				typ := ""
				if id, ok := spec.Type.(*ast.Ident); ok {
					typ = id.Name
				}
				for i, name := range spec.Names {
					if i >= len(spec.Values) {
						continue
					}
					if values, ok := stringValues(spec.Values[i]); ok {
						out = append(out, StringDecl{Name: name.Name, Type: typ, Const: gen.Tok == token.CONST, Values: values})
					}
				}
			}
		}
	}
	return out
}

// stringValues answers the strings EXPR spells: a string literal's, or each
// element of a composite literal of string literals. OK is false for any
// other expression.
func stringValues(expr ast.Expr) ([]string, bool) {
	var lits []ast.Expr
	switch v := expr.(type) {
	case *ast.BasicLit:
		lits = []ast.Expr{v}
	case *ast.CompositeLit:
		lits = v.Elts
	default:
		return nil, false
	}
	values := make([]string, 0, len(lits))
	for _, lit := range lits {
		basic, ok := lit.(*ast.BasicLit)
		if !ok || basic.Kind != token.STRING {
			return nil, false
		}
		value, err := strconv.Unquote(basic.Value)
		if err != nil {
			return nil, false
		}
		values = append(values, value)
	}
	return values, len(values) > 0
}

// RepoRoot answers the repository's root, which holds the daemon module.
func RepoRoot(t testing.TB) string {
	t.Helper()
	return filepath.Dir(DaemonRoot(t))
}
