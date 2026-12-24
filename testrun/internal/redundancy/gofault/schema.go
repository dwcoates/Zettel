// Package gofault is the Go fault injector of `testrun redundancy`. It
// rewrites the packages of a module into a SCHEMA: every fault is compiled
// into the one build, each behind a switch read from ZETTEL_MUTANT, so
// hundreds of thousands of faults cost one compile and a build with none
// active behaves exactly as the original. The rewrite reaches the compiler
// through `go -overlay`; no source file on disk is ever written.
//
// "Exactly" but for these, and a test that minds one fails with no fault
// active, so it is kept: a wrapped variable is read as an argument is, which
// may be before a call beside it that writes it and not after, since Go
// leaves that order open; the operand a call is swapped for is read after the
// call; and a call in the right operand of && and || has one more caller
// above it, for runtime.Caller to count.
//
// The rewrite reads the packages' types, so it can break what an expression
// is used as, not only its operators: a stored, passed or returned value, a
// struct literal's field, a condition of any shape, an assignment, and the
// clauses of a query.
package gofault

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Fault is one injected fault, at its position in the ORIGINAL source.
type Fault struct {
	ID int
	// Pkg is its package's import path; File is relative to the module's
	// directory.
	Pkg, File string
	Line, Col int
	// Func is the function holding it, "" at package level.
	Func string
	// Op says what changes, e.g. "< -> <=".
	Op string
}

// Key is the fault's identity independent of its numbering.
func (f Fault) Key() string {
	return fmt.Sprintf("%s:%d:%d:%s", f.File, f.Line, f.Col, f.Op)
}

type pkg struct {
	path   string
	types  *types.Package
	files  []*file
	faults []Fault
	base   int // the id of faults[0]
}

// Schema is a module's rewritten form.
type Schema struct {
	// Faults are every live fault, by id from 1: Faults[i].ID == i+1.
	Faults []Fault
	// Skipped counts the faults laid out that do not type-check.
	Skipped int
	// Hash names the schema: equal hashes number equal faults.
	Hash     string
	overlay  map[string][]byte
	dir      string
	modulePt string
}

// Build lays out every fault of the packages of module (at dir) that listed
// names, type-checks the rewrite, and drops each site the checker refuses.
func Build(module, dir string, listed []Package) (*Schema, error) {
	runtimePath := module + "/" + RuntimeName
	var work []Package
	for _, p := range listed {
		if mutable(p, module) {
			work = append(work, p)
		}
	}
	if len(work) == 0 {
		return nil, fmt.Errorf("gofault: no package of %s to rewrite", module)
	}
	sort.Slice(work, func(i, j int) bool { return work[i].ImportPath < work[j].ImportPath })
	// EACH WORKER HAS ITS OWN IMPORTER: neither the importer nor a checked
	// package's lazily completed types are safe to share.
	pkgs := make([]*pkg, len(work))
	skipped := make([]int, len(work))
	errs := make([]error, len(work))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(work)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := newExports(listed, runtimePath)
			for i := range next {
				if err != nil {
					errs[i] = err
					continue
				}
				pkgs[i], skipped[i], errs[i] = layOut(e, work[i], runtimePath, dir)
			}
		}()
	}
	for i := range work {
		next <- i
	}
	close(next)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	s := &Schema{overlay: map[string][]byte{}, dir: dir, modulePt: module}
	for i, p := range pkgs {
		s.Skipped += skipped[i]
		p.base = len(s.Faults) + 1
		s.Faults = append(s.Faults, p.faults...)
		for _, f := range p.files {
			if len(f.sites) > 0 {
				s.overlay[f.path] = f.rewrite(p.base, runtimePath)
			}
		}
	}
	h := sha256.New()
	h.Write([]byte(runtimeSource))
	for i := range s.Faults {
		f := &s.Faults[i]
		f.ID = i + 1
		f.File = relTo(dir, f.File)
		fmt.Fprintf(h, "%s\n", f.Key())
	}
	var paths []string
	for p := range s.overlay {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		h.Write(s.overlay[p])
	}
	s.Hash = hex.EncodeToString(h.Sum(nil))[:16]
	s.overlay[filepath.Join(dir, RuntimeName, RuntimeName+".go")] = []byte(strings.Replace(runtimeSource, countMark, strconv.Itoa(len(s.Faults)), 1))
	return s, nil
}

// maxCheckRounds bounds layOut's drop loop; a round that drops nothing
// already fails, so this only stops a rewrite that never settles.
const maxCheckRounds = 50

func layOut(e *exports, p Package, runtimePath, dir string) (*pkg, int, error) {
	src := map[string][]byte{}
	for _, name := range p.GoFiles {
		path := filepath.Join(p.Dir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, 0, fmt.Errorf("gofault: read %s: %w", path, err)
		}
		src[path] = b
	}
	fset, parsed, info, tp, terrs, err := e.check(p.ImportPath, src)
	if err != nil {
		return nil, 0, err
	}
	if len(terrs) > 0 {
		return nil, 0, fmt.Errorf("gofault: %s does not type-check: %v", p.ImportPath, terrs[0])
	}
	out := &pkg{path: p.ImportPath, types: tp, base: 1}
	var paths []string
	for path := range parsed {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		af := parsed[path]
		f := &file{path: path, src: src[path], name: fset.Position(af.Name.End()).Offset}
		if !ast.IsGenerated(af) {
			(&walker{p: out, f: f, fset: fset, info: info, imports: importNames(af, info)}).file(af)
		}
		out.files = append(out.files, f)
	}
	for i := range out.faults {
		out.faults[i].Pkg = p.ImportPath
	}
	for round := 0; ; round++ {
		rewritten := map[string][]byte{}
		for _, f := range out.files {
			rewritten[f.path] = f.rewrite(out.base, runtimePath)
		}
		fset, parsed, _, _, terrs, err := e.check(p.ImportPath, rewritten)
		if err != nil {
			return nil, 0, err
		}
		if len(terrs) == 0 {
			return out, out.compact(), nil
		}
		dropped := 0
		for _, te := range terrs {
			pos := fset.Position(te.Pos)
			if out.drop(pos.Filename, parsed[pos.Filename], te.Pos) {
				dropped++
			}
		}
		if dropped == 0 || round == maxCheckRounds {
			return nil, 0, fmt.Errorf("gofault: the rewrite of %s does not type-check: %v", p.ImportPath, terrs[0])
		}
	}
}

func importNames(af *ast.File, info *types.Info) map[string]string {
	out := map[string]string{}
	for _, im := range af.Imports {
		path, err := strconv.Unquote(im.Path.Value)
		if err != nil {
			continue
		}
		if im.Name != nil {
			if im.Name.Name != "_" && im.Name.Name != "." {
				out[path] = im.Name.Name
			}
			continue
		}
		// An import with no name of its own goes by the package's.
		if pn, ok := info.Implicits[im].(*types.PkgName); ok {
			out[path] = pn.Name()
		}
	}
	return out
}

// drop removes the innermost live site of a file around pos, saying whether
// there was one.
func (p *pkg) drop(path string, af *ast.File, pos token.Pos) bool {
	var f *file
	for _, c := range p.files {
		if c.path == path {
			f = c
		}
	}
	if f == nil || af == nil {
		return false
	}
	byFirst := map[int]*site{}
	for _, s := range f.sites {
		if !s.dropped {
			byFirst[p.base+s.first] = s
		}
	}
	var best *site
	var width token.Pos
	ast.Inspect(af, func(n ast.Node) bool {
		if n == nil || pos < n.Pos() || pos >= n.End() {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if st, guarded := n.(*ast.IfStmt); guarded {
			call, ok = st.Cond.(*ast.CallExpr)
		}
		if !ok || len(call.Args) == 0 {
			return true
		}
		fn := call.Fun
		if ix, generic := fn.(*ast.IndexExpr); generic {
			fn = ix.X
		}
		sel, ok := fn.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != RuntimeName {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			return true
		}
		id, err := strconv.Atoi(lit.Value)
		if err != nil {
			return true
		}
		if s := byFirst[id]; s != nil && (best == nil || n.End()-n.Pos() <= width) {
			best, width = s, n.End()-n.Pos()
		}
		return true
	})
	if best == nil {
		return false
	}
	best.dropped = true
	return true
}

// compact removes the dropped sites and renumbers the rest, answering how
// many faults went.
func (p *pkg) compact() int {
	var live []Fault
	gone := 0
	for _, f := range p.files {
		var sites []*site
		// Sites are in source order; their faults were laid out in walk
		// order, so each is copied by its own first index.
		for _, s := range f.sites {
			if s.dropped {
				gone += s.n
				continue
			}
			from := s.first
			s.first = len(live)
			live = append(live, p.faults[from:from+s.n]...)
			sites = append(sites, s)
		}
		f.sites = sites
	}
	p.faults = live
	return gone
}

func (f *file) rewrite(base int, runtimePath string) []byte {
	live := false
	for _, s := range f.sites {
		live = live || !s.dropped
	}
	if !live {
		return f.src
	}
	var b strings.Builder
	b.Write(f.src[:f.name])
	fmt.Fprintf(&b, "; import %s %q", RuntimeName, runtimePath)
	b.WriteString(f.render(f.name, len(f.src), 0, base))
	return []byte(b.String())
}

// render is the original text of [start, end) with every outermost live site
// from index from on drawn in place. Sites are sorted outermost first, so
// what a site holds always follows it, and a site drawing its own whole range
// (a guard around its statement) never meets itself.
func (f *file) render(start, end, from, base int) string {
	var b strings.Builder
	at := start
	i := from + sort.Search(len(f.sites)-from, func(k int) bool { return f.sites[from+k].start >= start })
	for ; i < len(f.sites) && f.sites[i].start < end; i++ {
		s := f.sites[i]
		if s.dropped || s.start < at || s.end > end {
			continue
		}
		b.Write(f.src[at:s.start])
		b.WriteString(s.render(func(x, y int) string { return f.render(x, y, i+1, base) }, base+s.first))
		at = s.end
	}
	b.Write(f.src[at:end])
	return b.String()
}

// WriteOverlay writes the rewritten files under scratch and answers the path
// of the `go -overlay` file naming them.
func (s *Schema) WriteOverlay(goroot, scratch string) (string, error) {
	replace := map[string]string{}
	testing, patched, err := patchedTesting(goroot)
	if err != nil {
		return "", err
	}
	files := map[string][]byte{testing: patched}
	for p, b := range s.overlay {
		files[p] = b
	}
	n := 0
	for path, b := range files {
		out := filepath.Join(scratch, strconv.Itoa(n), filepath.Base(path))
		n++
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return "", fmt.Errorf("gofault: %w", err)
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return "", fmt.Errorf("gofault: %w", err)
		}
		replace[path] = out
	}
	j, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", fmt.Errorf("gofault: encode the overlay: %w", err)
	}
	ov := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(ov, j, 0o644); err != nil {
		return "", fmt.Errorf("gofault: %w", err)
	}
	return ov, nil
}

// The two edits that make a panicking test fail alone. Go's runner lets a
// test's panic end the process, so one fault would hide every later test's
// verdict and cost a process apiece to recover them.
var testingEdits = [][2]string{
	{"if err != nil && t.tstate.isFuzzing {", "if err != nil {"},
}

func patchedTesting(goroot string) (string, []byte, error) {
	path := filepath.Join(goroot, "src", "testing", "testing.go")
	src, err := os.ReadFile(path)
	if err != nil {
		return "", nil, fmt.Errorf("gofault: read Go's test runner: %w", err)
	}
	for _, e := range testingEdits {
		if bytes.Count(src, []byte(e[0])) != 1 {
			return "", nil, fmt.Errorf("gofault: %s no longer holds one %q; this Go's test runner needs its own edit", path, e[0])
		}
		src = bytes.Replace(src, []byte(e[0]), []byte(e[1]), 1)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), path, src, 0); err != nil {
		return "", nil, fmt.Errorf("gofault: the edited test runner does not parse: %w", err)
	}
	return path, src, nil
}
