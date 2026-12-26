package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"zettel/testrun/internal/confine"
)

// ImportGraph resolves the local import graph of TypeScript and JavaScript
// files in a checkout, by reading their import specifiers, the way a vitest
// unit's input set is derived.
//
// THE SCAN IS STATIC AND THE PROFILE IS ITS CHECK. It reads every relative
// specifier in a static import or re-export, a side-effect import, a dynamic
// import or require of a literal, a vi.mock of a literal and a `new URL(...,
// import.meta.url)`, and resolves it the way the bundler does (the file, its
// TypeScript twin of a .js specifier, the extensions, an index file). A
// specifier it cannot resolve (a string in a comment, a computed path) adds
// nothing; a file it misses that a test does read is refused by the unit's
// profile, so the miss fails loudly instead of letting a stale pass through. In
// a batch the profile holds every member's files, so there it is refused only
// when no batch-mate reads the file either (batchreads.go).
// Bare specifiers are packages in node_modules, which the suite declares
// Generated.
type ImportGraph struct {
	repo string
	// scans holds what each scanned file names, and stats what each path a
	// specifier could name is: the files of a suite share most of their
	// closures, and reading each again for every test file cost a run half a
	// minute of CPU (2026-12-23). A graph lives for one derivation, so
	// neither outlives the checkout it read.
	scans *memo[string, fileScan]
	stats *memo[string, pathStat]
	// there holds whether anything is at each path a tool looks for (exists).
	there *memo[string, bool]
}

// fileScan is what one file's text names.
type fileScan struct {
	// imports are its resolved local specifiers.
	imports []string
	// trees are the directories it names through `new URL(...,
	// import.meta.url)` (ReadTrees).
	trees []string
}

// pathStat is what a path of the checkout is: whether it exists, and its mode
// when it does.
type pathStat struct {
	exists bool
	mode   fs.FileMode
}

// NewImportGraph is a graph over the checkout at repo.
func NewImportGraph(repo string) *ImportGraph {
	return &ImportGraph{repo: repo, scans: newMemo[string, fileScan](), stats: newMemo[string, pathStat](), there: newMemo[string, bool]()}
}

// specifierPatterns find the module specifiers a file names.
var specifierPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bfrom\s*["']([^"'\n]+)["']`),
	regexp.MustCompile(`\bimport\s*["']([^"'\n]+)["']`),
	regexp.MustCompile(`\bimport\s*\(\s*["']([^"'\n]+)["']\s*\)`),
	regexp.MustCompile(`\brequire\s*\(\s*["']([^"'\n]+)["']\s*\)`),
	regexp.MustCompile(`\bvi\.(?:mock|doMock|importActual)\s*\(\s*["']([^"'\n]+)["']`),
	urlSpecifierPattern,
}

// urlSpecifierPattern finds the specifier of a `new URL(..., import.meta.url)`:
// a file the module reads itself, or a directory it walks (ReadTrees).
var urlSpecifierPattern = regexp.MustCompile(`\bnew\s+URL\s*\(\s*["']([^"'\n]+)["']\s*,\s*import\.meta\.url`)

// scannedExts are the files whose own specifiers the graph follows.
var scannedExts = map[string]bool{".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true}

// Specifiers is every module specifier src names, in order, each once.
func Specifiers(src []byte) []string {
	seen := map[string]bool{}
	type hit struct {
		at   int
		spec string
	}
	var hits []hit
	for _, re := range specifierPatterns {
		for _, m := range re.FindAllSubmatchIndex(src, -1) {
			hits = append(hits, hit{m[2], string(src[m[2]:m[3]])})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	var out []string
	for _, h := range hits {
		if !seen[h.spec] {
			seen[h.spec] = true
			out = append(out, h.spec)
		}
	}
	return out
}

// Closure is every file reachable from entries (repository-relative) through
// local specifiers, entries included, sorted. An entry that is not a file is
// an error: the caller named it from the tree.
func (g *ImportGraph) Closure(entries []string) ([]string, error) {
	seen := map[string]bool{}
	queue := append([]string(nil), entries...)
	for _, e := range entries {
		if ok, err := g.isFile(e); err != nil {
			return nil, err
		} else if !ok {
			return nil, fmt.Errorf("reuse: %s is not a file", e)
		}
	}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		next, err := g.imports(f)
		if err != nil {
			return nil, err
		}
		decl, err := g.declarations(f)
		if err != nil {
			return nil, err
		}
		queue = append(append(queue, next...), decl...)
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// ReadTrees is every directory of the checkout a file of files names through
// `new URL(..., import.meta.url)`, sorted, each once. A test that walks a
// directory itself (a source scan over `../src/`) names it so, and the
// directory is a tree the test reads, not a module to resolve: on
// 2026-12-15 a scan over the shim's sources (test/log-site-scan.test.ts)
// was keyed without them, because only a hand-kept roster list placed the
// tree and that list missed the file, so the same digest covered a failure
// and the pass of its fix and the queue reported the fixed test as a race.
// A URL whose specifier names a file is a module Closure placed already,
// and one that names nothing adds nothing, as a specifier that cannot be
// resolved does.
//
// THE CHECKOUT'S ROOT IS NEVER A TREE. A file naming it (the shim's
// src/metaprompt.ts, `new URL("../../../..", import.meta.url)`) joins paths
// onto it and walks nothing: taken as a tree, it made all 16,168 files of the
// checkout an input of 19 shim units, the integration files, the typecheck
// and knip among them, so 284 of 286 landings reran them (measured
// 2026-12-23). What such a file reads under the root is declared in the
// roster or, for the package's typecheck and knip, derived (scope).
func (g *ImportGraph) ReadTrees(files []string) ([]string, error) {
	seen := map[string]bool{}
	for _, f := range files {
		if !scannedExts[path.Ext(f)] {
			continue
		}
		scan, err := g.scan(f)
		if err != nil {
			return nil, err
		}
		for _, d := range scan.trees {
			seen[d] = true
		}
	}
	return sortedKeys(seen), nil
}

// urlTrees is every directory src (the file f) names through `new URL(...,
// import.meta.url)`.
func (g *ImportGraph) urlTrees(f string, src []byte) ([]string, error) {
	var out []string
	for _, m := range urlSpecifierPattern.FindAllSubmatch(src, -1) {
		spec := string(m[1])
		if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
			continue
		}
		if i := strings.IndexAny(spec, "?#"); i >= 0 {
			spec = spec[:i]
		}
		dir := path.Join(path.Dir(f), spec)
		if dir == ".." || strings.HasPrefix(dir, "../") {
			return nil, fmt.Errorf("reuse: %s names %q, which resolves outside the checkout", f, spec)
		}
		if dir == "." {
			continue
		}
		ok, err := g.isDir(dir)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, dir)
		}
	}
	return out, nil
}

// imports is f's resolved local specifiers (none for a file that is not
// code: a stylesheet, a JSON document, a picture).
func (g *ImportGraph) imports(f string) ([]string, error) {
	if !scannedExts[path.Ext(f)] {
		return nil, nil
	}
	scan, err := g.scan(f)
	if err != nil {
		return nil, err
	}
	return scan.imports, nil
}

// scan reads the script file f once, for all it names.
func (g *ImportGraph) scan(f string) (fileScan, error) {
	return g.scans.get(f, func() (fileScan, error) {
		src, err := os.ReadFile(g.abs(f))
		if err != nil {
			return fileScan{}, fmt.Errorf("reuse: read %s: %w", f, err)
		}
		imports, err := g.importsOf(f, src)
		if err != nil {
			return fileScan{}, err
		}
		trees, err := g.urlTrees(f, src)
		if err != nil {
			return fileScan{}, err
		}
		return fileScan{imports: imports, trees: trees}, nil
	})
}

// importsOf is every file src (the file f) names by a local specifier or an
// import.meta.glob.
func (g *ImportGraph) importsOf(f string, src []byte) ([]string, error) {
	var out []string
	for _, spec := range Specifiers(src) {
		r, ok, err := g.resolve(path.Dir(f), spec)
		if err != nil {
			return nil, fmt.Errorf("reuse: %s imports %q: %w", f, spec, err)
		}
		if ok {
			out = append(out, r)
		}
	}
	globbed, err := g.globs(f, src)
	if err != nil {
		return nil, err
	}
	return append(out, globbed...), nil
}

// globCallPattern finds an import.meta.glob call's pattern argument: one
// string, or a list of them.
var globCallPattern = regexp.MustCompile(`\bimport\.meta\.glob(?:Eager)?\s*\(\s*(\[[^\]]*\]|["'][^"'\n]+["'])`)

// globs is every file the import.meta.glob calls in src (the file f) match:
// vite expands each into an import of every match. A negated pattern ("!")
// is skipped, which only places more; a pattern that is not relative names
// no file of the package.
func (g *ImportGraph) globs(f string, src []byte) ([]string, error) {
	var out []string
	for _, call := range globCallPattern.FindAllSubmatch(src, -1) {
		for _, lit := range stringLiteral.FindAllSubmatch(call[1], -1) {
			pattern := string(lit[1])
			if !strings.HasPrefix(pattern, "./") && !strings.HasPrefix(pattern, "../") {
				continue
			}
			matches, err := g.expandGlob(path.Join(path.Dir(f), pattern))
			if err != nil {
				return nil, fmt.Errorf("reuse: %s globs %q: %w", f, pattern, err)
			}
			out = append(out, matches...)
		}
	}
	return out, nil
}

// expandGlob is every file of the checkout the repository-relative glob
// matches: "**/" any directories, "*" and "?" within one name.
func (g *ImportGraph) expandGlob(glob string) ([]string, error) {
	if glob == ".." || strings.HasPrefix(glob, "../") {
		return nil, fmt.Errorf("it reaches outside the checkout")
	}
	segments := strings.Split(glob, "/")
	fixed := 0
	for fixed < len(segments) && !strings.ContainsAny(segments[fixed], "*?[{") {
		fixed++
	}
	if fixed == len(segments) {
		ok, err := g.isFile(glob)
		if err != nil || !ok {
			return nil, err
		}
		return []string{glob}, nil
	}
	base := path.Join(segments[:fixed]...)
	re, err := globRegexp(glob)
	if err != nil {
		return nil, err
	}
	var out []string
	root := g.abs(base)
	err = filepath.WalkDir(root, func(abs string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && abs == root {
			return filepath.SkipAll
		}
		if err != nil {
			return fmt.Errorf("walk %s: %w", abs, err)
		}
		if e.IsDir() {
			if e.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(g.repo, abs)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); re.MatchString(rel) {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// globRegexp spells a glob as an anchored regular expression.
func globRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:[^/]+/)*")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{' || c == '[':
			return nil, fmt.Errorf("the glob %q uses a brace or class this scan does not read", glob)
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// resolve answers the file a relative specifier from directory dir names,
// and whether it names one. A bare specifier names a package, never a file
// of the checkout.
func (g *ImportGraph) resolve(dir, spec string) (string, bool, error) {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return "", false, nil
	}
	if i := strings.IndexAny(spec, "?#"); i >= 0 {
		spec = spec[:i]
	}
	base := path.Join(dir, spec)
	if base == ".." || strings.HasPrefix(base, "../") {
		return "", false, fmt.Errorf("it resolves outside the checkout")
	}
	var candidates []string
	ext := path.Ext(base)
	switch ext {
	case ".js", ".jsx", ".mjs", ".cjs":
		stem := strings.TrimSuffix(base, ext)
		twin := map[string][]string{".js": {".ts", ".tsx"}, ".jsx": {".tsx"}, ".mjs": {".mts"}, ".cjs": {".cts"}}[ext]
		candidates = append(candidates, base)
		for _, t := range twin {
			candidates = append(candidates, stem+t)
		}
	default:
		candidates = append(candidates, base)
		for _, e := range []string{".ts", ".tsx", ".mts", ".js", ".mjs", ".json"} {
			candidates = append(candidates, base+e)
		}
		for _, e := range []string{".ts", ".tsx", ".js"} {
			candidates = append(candidates, base+"/index"+e)
		}
	}
	for _, c := range candidates {
		ok, err := g.isFile(c)
		if err != nil {
			return "", false, err
		}
		if ok {
			return c, true, nil
		}
	}
	return "", false, nil
}

// declarationTwins are the type declarations the TypeScript compiler reads
// beside a JavaScript module it is pointed at.
var declarationTwins = map[string][]string{".js": {".d.ts"}, ".mjs": {".d.mts"}, ".cjs": {".d.cts"}}

// declarations is every declaration file beside the JavaScript module f.
func (g *ImportGraph) declarations(f string) ([]string, error) {
	ext := path.Ext(f)
	var out []string
	for _, twin := range declarationTwins[ext] {
		d := strings.TrimSuffix(f, ext) + twin
		ok, err := g.isFile(d)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// isFile reports whether p is a regular file (or a link to one) of the
// checkout.
func (g *ImportGraph) isFile(p string) (bool, error) {
	return g.statIs(p, fs.FileMode.IsRegular)
}

// isDir reports whether p is a directory of the checkout.
func (g *ImportGraph) isDir(p string) (bool, error) {
	return g.statIs(p, fs.FileMode.IsDir)
}

// statIs reports whether p exists in the checkout with a mode is accepts. A
// path that is absent, or that runs through a file, is simply not there;
// any other stat failure is an error.
func (g *ImportGraph) statIs(p string, is func(fs.FileMode) bool) (bool, error) {
	st, err := g.stats.get(p, func() (pathStat, error) {
		info, err := os.Stat(g.abs(p))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return pathStat{}, nil
		}
		if err != nil {
			return pathStat{}, fmt.Errorf("reuse: stat %s: %w", p, err)
		}
		return pathStat{exists: true, mode: info.Mode()}, nil
	})
	if err != nil {
		return false, err
	}
	return st.exists && is(st.mode), nil
}

func (g *ImportGraph) abs(p string) string { return filepath.Join(g.repo, filepath.FromSlash(p)) }

// addLookup places a path a tool looks for and passes over when it is missing:
// an input when anything is there, else known to be absent. A file added there
// later joins the set, and so moves the key. What is there and is no file
// fails the key loudly (hasher.entry).
func (g *ImportGraph) addLookup(set *confine.InputSet, p string) error {
	there, err := g.exists(p)
	if err != nil {
		return err
	}
	if there {
		return set.AddFile(p)
	}
	return set.AddAbsent(p)
}

// exists reports whether anything is at p: a file, a directory, or a link,
// whatever it points to.
func (g *ImportGraph) exists(p string) (bool, error) {
	return g.there.get(p, func() (bool, error) { return lookFor(g.repo, p) })
}

// lookFor reports whether anything is at p in the checkout at repo.
func lookFor(repo, p string) (bool, error) {
	_, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(p)))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reuse: look for %s: %w", p, err)
	}
	return true, nil
}

// setupFilesPattern finds a vitest config's setupFiles and globalSetup
// entries: a list, or one string.
var setupFilesPattern = regexp.MustCompile(`\b(?:setupFiles|globalSetup)\s*:\s*(\[[^\]]*\]|["'][^"'\n]+["'])`)

// stringLiteral finds a quoted string.
var stringLiteral = regexp.MustCompile(`["']([^"'\n]+)["']`)

// SetupFiles is every setup and global setup file the vitest config at
// config (repository relative) and the configs it imports name, resolved against the config's
// package directory. A setup file named but missing is an error: vitest
// would refuse it too.
func (g *ImportGraph) SetupFiles(config string) ([]string, error) {
	configs, err := g.Closure([]string{config})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range configs {
		if !strings.HasPrefix(path.Base(c), "vitest.") {
			continue
		}
		src, err := os.ReadFile(g.abs(c))
		if err != nil {
			return nil, fmt.Errorf("reuse: read %s: %w", c, err)
		}
		for _, list := range setupFilesPattern.FindAllSubmatch(src, -1) {
			for _, lit := range stringLiteral.FindAllSubmatch(list[1], -1) {
				f := path.Join(path.Dir(c), string(lit[1]))
				ok, err := g.isFile(f)
				if err != nil {
					return nil, err
				}
				if !ok {
					return nil, fmt.Errorf("reuse: %s names the setup file %s, which is not a file: %w", c, f, &MissingInputError{Path: f, Err: fs.ErrNotExist})
				}
				out = append(out, f)
			}
		}
	}
	return out, nil
}
