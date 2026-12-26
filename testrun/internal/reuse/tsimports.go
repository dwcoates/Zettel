package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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
// when no batch-mate reads the file either (batchreads.go), and a module being
// loaded is not seen at all. So a vitest file's graph may hold no call that loads
// a module the scan cannot name (refuseComputedImports).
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
	// import.meta.url)`, and the ones its import.meta.glob calls walk
	// (ReadTrees).
	trees []namedTree
	// computed are its calls that load what the scan cannot name, as written.
	computed []string
}

// namedTree is a directory of the checkout a file walks, and the code that names
// it, as written.
type namedTree struct{ dir, as string }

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

// specifierPatterns find the module specifiers a file names outside a call that
// loads them (moduleCalls).
var specifierPatterns = []*regexp.Regexp{staticImportPattern, urlSpecifierPattern}

// staticImportPattern finds the specifier of an import or re-export statement.
var staticImportPattern = regexp.MustCompile(`\b(?:from|import)\s*["']([^"'\n]+)["']`)

// urlSpecifierPattern finds the specifier of a `new URL(..., import.meta.url)`:
// a file the module reads itself, or a directory it walks (ReadTrees).
var urlSpecifierPattern = regexp.MustCompile(`\bnew\s+URL\s*\(\s*["']([^"'\n]+)["']\s*,\s*import\.meta\.url`)

// urlScheme is the start of a URL that says where it leads by itself.
var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// urlPath is the specifier SPEC of a `new URL(..., import.meta.url)` spelled as
// an import spells it: a URL leads from the module's own directory whether or
// not it begins with "./", where an import that does not is a package's name.
func urlPath(spec string) string {
	if isRelative(spec) || strings.HasPrefix(spec, "/") || urlScheme.MatchString(spec) {
		return spec
	}
	return "./" + spec
}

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
			spec := string(src[m[2]:m[3]])
			if re == urlSpecifierPattern {
				spec = urlPath(spec)
			}
			hits = append(hits, hit{m[2], spec})
		}
	}
	for _, c := range moduleCalls(src) {
		if c.quoted && !c.glob {
			for _, name := range c.names {
				hits = append(hits, hit{c.at, name})
			}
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
// A DIRECTORY import.meta.glob WALKS IS ONE TOO: vite lists it to find the
// matches, so a file added there may be a new import.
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
		for _, tree := range scan.trees {
			seen[tree.dir] = true
		}
	}
	return sortedKeys(seen), nil
}

// refuseTrees refuses a directory any of files walks (ReadTrees). FILES are what
// every test file of a vitest suite reads, through its config above all, so one
// directory there is an input of every test file. From 2026-12-14 to 2026-12-26 each
// config imported a module that named its own directory only to join a path onto
// it, and every file of the webapp's and the shim's suites was keyed on its whole
// package.
func (g *ImportGraph) refuseTrees(files []string) error {
	for _, f := range files {
		if !scannedExts[path.Ext(f)] {
			continue
		}
		scan, err := g.scan(f)
		if err != nil {
			return err
		}
		if len(scan.trees) > 0 {
			tree := scan.trees[0]
			return fmt.Errorf("%s names the directory %s (%s), and every test file of the suite reads this file, through its vitest config, a setup file or the integration build, so any change below %s would rerun them all: resolve the paths it joins onto the directory from import.meta.url itself, or name the directory in the test that walks it", f, tree.dir, tree.as, tree.dir)
		}
	}
	return nil
}

// urlTrees is every directory src (the file f) names through `new URL(...,
// import.meta.url)`.
func (g *ImportGraph) urlTrees(f string, src []byte) ([]namedTree, error) {
	var out []namedTree
	for _, m := range urlSpecifierPattern.FindAllSubmatch(src, -1) {
		spec := urlPath(string(m[1]))
		if !isRelative(spec) {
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
			out = append(out, namedTree{dir: dir, as: string(m[0]) + ")"})
		}
	}
	return out, nil
}

// refuseComputedImports refuses a call in any of files that loads what the scan
// cannot name, a computed path above all, but for those ALLOWED: by file and by
// the call as written, each with why (roster.ComputedImports). The graph does not
// follow one, and the profile a batch's files share refuses what it loads only
// when no batch-mate loads it: the file would pass, and be reused after what it
// loaded had changed. Of generated code it would go unkeyed by name too.
func (g *ImportGraph) refuseComputedImports(files []string, allowed map[string]map[string]string) error {
	for _, f := range files {
		if !scannedExts[path.Ext(f)] {
			continue
		}
		scan, err := g.scan(f)
		if err != nil {
			return err
		}
		for _, call := range scan.computed {
			if allowed[f][call] == "" {
				return fmt.Errorf("%s imports by a computed path (%s), which no reuse key can follow: import a quoted path, or name the call in roster.ComputedImports with why it can load no file of the checkout its graph does not hold", f, call)
			}
		}
	}
	return nil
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
		globbed, walked, err := g.globs(f, src)
		if err != nil {
			return fileScan{}, err
		}
		trees, err := g.urlTrees(f, src)
		if err != nil {
			return fileScan{}, err
		}
		return fileScan{imports: append(imports, globbed...), trees: append(trees, walked...), computed: computedImports(src)}, nil
	})
}

// computedImports is every import in src of what the scan cannot name: a module by
// a computed path or by one from a root (isRooted), and a glob that is not
// relative, which vite resolves from its own root and aliases.
func computedImports(src []byte) []string {
	var out []string
	for _, c := range moduleCalls(src) {
		if !c.quoted || slices.ContainsFunc(c.names, func(name string) bool {
			if c.glob {
				return !strings.HasPrefix(name, "!") && !isRelative(name)
			}
			return isRooted(name)
		}) {
			out = append(out, c.text)
		}
	}
	for _, m := range staticImportPattern.FindAllSubmatchIndex(src, -1) {
		if isRooted(string(src[m[2]:m[3]])) && !isProse(src, m[0]) {
			out = append(out, string(src[m[0]:m[1]]))
		}
	}
	return out
}

// isRooted says that a specifier names a path from a root: the disk's, or the one
// vite serves from.
func isRooted(name string) bool {
	return strings.HasPrefix(name, "/") || strings.HasPrefix(name, "file:")
}

// isRelative says that a specifier or a glob names a path from its own file.
func isRelative(name string) bool {
	return name == "." || name == ".." || strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")
}

// importsOf is every file src (the file f) names by a local specifier.
func (g *ImportGraph) importsOf(f string, src []byte) ([]string, error) {
	var out []string
	for _, spec := range Specifiers(src) {
		named, err := g.resolve(path.Dir(f), spec)
		if err != nil {
			return nil, fmt.Errorf("reuse: %s imports %q: %w", f, spec, err)
		}
		out = append(out, named...)
	}
	return out, nil
}

// globs is every file the import.meta.glob calls in src (the file f) match, and
// every directory they walk: vite expands each into an import of every match. A
// negated pattern ("!") is skipped, which only places more, and so is one that is
// not relative (computedImports).
func (g *ImportGraph) globs(f string, src []byte) (matched []string, walked []namedTree, err error) {
	for _, call := range moduleCalls(src) {
		for _, pattern := range call.names {
			if !call.glob || !isRelative(pattern) {
				continue
			}
			glob := path.Join(path.Dir(f), pattern)
			matches, err := g.expandGlob(glob)
			if err != nil {
				return nil, nil, fmt.Errorf("reuse: %s globs %q: %w", f, pattern, err)
			}
			matched = append(matched, matches...)
			base := globBase(glob)
			there, err := g.isDir(base)
			if err != nil {
				return nil, nil, err
			}
			if there {
				walked = append(walked, namedTree{dir: base, as: call.text})
			}
		}
	}
	return matched, walked, nil
}

// globBase is the directory a walk for the repository-relative glob starts in:
// the one its names before the first wildcard reach, less a last name that is
// a file's.
func globBase(glob string) string {
	segments := strings.Split(glob, "/")
	fixed := 0
	for fixed < len(segments)-1 && !strings.ContainsAny(segments[fixed], "*?[{") {
		fixed++
	}
	return path.Join(segments[:fixed]...)
}

// expandGlob is every file of the checkout the repository-relative glob
// matches: "**/" any directories, "*" and "?" within one name.
func (g *ImportGraph) expandGlob(glob string) ([]string, error) {
	if glob == ".." || strings.HasPrefix(glob, "../") {
		return nil, fmt.Errorf("it reaches outside the checkout")
	}
	if !strings.ContainsAny(glob, "*?[{") {
		ok, err := g.isFile(glob)
		if err != nil || !ok {
			return nil, err
		}
		return []string{glob}, nil
	}
	re, err := globRegexp(glob)
	if err != nil {
		return nil, err
	}
	var out []string
	root := g.abs(globBase(glob))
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

// resolverExts are the extensions vite tries for a specifier that names none.
var resolverExts = []string{".mjs", ".js", ".mts", ".ts", ".jsx", ".tsx", ".json"}

// resolve answers every file a relative specifier from directory dir could
// name. A bare specifier names a package, never a file of the checkout.
//
// EVERY FILE THERE, NOT THE ONE TAKEN. Which of two a specifier names is the
// tool's own order, and vite, esbuild and the compiler differ. A unit holds no
// listing of the directory, so a file that comes to stand before the one taken
// moves the key by being here.
func (g *ImportGraph) resolve(dir, spec string) ([]string, error) {
	if !isRelative(spec) {
		return nil, nil
	}
	if i := strings.IndexAny(spec, "?#"); i >= 0 {
		spec = spec[:i]
	}
	base := path.Join(dir, spec)
	if base == ".." || strings.HasPrefix(base, "../") {
		return nil, fmt.Errorf("it resolves outside the checkout")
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
		for _, e := range resolverExts {
			candidates = append(candidates, base+e, base+"/index"+e)
		}
	}
	var named []string
	for _, c := range candidates {
		ok, err := g.isFile(c)
		if err != nil {
			return nil, err
		}
		if ok {
			named = append(named, c)
		}
	}
	return named, nil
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
