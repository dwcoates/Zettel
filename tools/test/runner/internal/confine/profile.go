package confine

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// seen is every operation that tells a process of a path: its contents, its
// listing, its metadata, and whether it is there.
const seen = "file-read* file-test-existence"

// Profile is the seatbelt profile (sandbox-exec(1)) a keyed suite's units run
// under: every read beneath each of denyRoots is refused, except the suite's
// input set.
//
// denyRoots are absolute, symlink-free paths: the checkout the suite tests and
// every other checkout of the same repository on the host, so a test cannot
// reach around its own tree to a sibling's copy of a file it did not declare.
// repo is the checkout the input set is relative to, also symlink-free (the
// kernel matches the resolved path, so /tmp must already be /private/tmp).
//
// What the profile allows, beyond the denied roots, is everything: the
// toolchain, the module and build caches, the run's temp directories and the
// host's slot locks all live outside the checkouts.
//
// Rules are matched last-wins, so the allowances come after the denials.
//
// AN UNDECLARED PATH LOOKS THE SAME WHETHER IT EXISTS OR NOT. access(2), and
// so node's existsSync and Python's os.access, is an operation of its own that
// file-read* does not name: refused reads alone still told a test that an
// undeclared file was there, and its pass outlived the file. The kernel judges
// it by the path, so an absent undeclared path answers "not permitted" too, and
// a test that holds a file to be gone must declare where it would be.
//
// TWO EXCEPTIONS, both within a placement: a path refused there
// (InputSet.Refuse, what git ignores) and a document left unread there
// (IsDocument) show that they are there, and their metadata. The placement's
// listing names each anyway, and a walk looks at each entry before it can pass
// one over.
func Profile(repo string, denyRoots []string, set *InputSet) (string, error) {
	for _, p := range append([]string{repo}, denyRoots...) {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("confine: the profile root %q is not absolute", p)
		}
	}
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	for _, tool := range unsandboxedTools {
		fmt.Fprintf(&b, "(allow process-exec (literal %s) (with no-sandbox))\n", quote(tool))
	}
	roots := append([]string(nil), denyRoots...)
	sort.Strings(roots)
	for _, r := range roots {
		fmt.Fprintf(&b, "(deny %s (subpath %s))\n", seen, quote(r))
		// CLONING A DIRECTORY READS NO FILE OF IT, as the kernel judges it, and
		// hands over a copy of every one, readable where it lies (2026-12-26).
		// A copy made file by file is judged as the reads it is.
		fmt.Fprintf(&b, "(deny file-clone (require-all (subpath %s) (vnode-type DIRECTORY)))\n", quote(r))
	}
	abs := func(p string) string { return filepath.Join(repo, filepath.FromSlash(p)) }
	// A path known to be absent answers so, and that alone: were it to appear
	// while the unit runs, its contents and its metadata are refused. One rule
	// for them all, though each path still costs the sandbox's start about
	// 1.5ms of CPU (2026-12-24).
	if absent := set.Absent(); len(absent) > 0 {
		b.WriteString("(allow file-test-existence")
		for _, p := range absent {
			fmt.Fprintf(&b, " (subpath %s)", quote(abs(p)))
		}
		b.WriteString(")\n")
	}
	for _, p := range append(set.Files(), set.Texts()...) {
		fmt.Fprintf(&b, "(allow %s (literal %s))\n", seen, quote(abs(p)))
		if isBundledConfig(path.Base(p)) {
			bundles, err := configBundlePattern(abs(p))
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(allow %s (regex %s))\n", seen, bundles)
		}
	}
	// A flat directory is ONE pattern for every entry in it, not one literal
	// per file: a profile of a few thousand literals takes the kernel about a
	// second to compile on every unit start, a few hundred patterns ~50ms.
	// The pattern also matches the directory's subdirectories, so a second
	// rule refuses reading those as directories again; a placed subtree
	// beneath one (its testdata) is allowed after, and the last match wins.
	for _, p := range set.FlatDirs() {
		entries, err := entryPattern(abs(p))
		if err != nil {
			return "", err
		}
		// The directory itself may be a subdirectory of a flat directory
		// before it (FlatDirs is sorted, so a parent comes first), whose
		// refusal names file-read-data: this allowance names it too.
		fmt.Fprintf(&b, "(allow %s (literal %s))\n", seen, quote(abs(p)))
		fmt.Fprintf(&b, "(allow file-read-data (literal %s))\n", quote(abs(p)))
		fmt.Fprintf(&b, "(allow %s (regex %s))\n", seen, entries)
		fmt.Fprintf(&b, "(deny file-read-data (require-all (regex %s) (vnode-type DIRECTORY)))\n", entries)
	}
	// A listed directory or a subtree may sit directly in a flat directory (a
	// module root whose subdirectory holds only packages, a package's
	// testdata), where the refusal above names file-read-data. The kernel lets
	// a rule naming an operation outrank one naming file-read* whatever their
	// order, so these allowances name file-read-data too.
	for _, p := range set.Dirs() {
		fmt.Fprintf(&b, "(allow %s (literal %s))\n", seen, quote(abs(p)))
		fmt.Fprintf(&b, "(allow file-read-data (literal %s))\n", quote(abs(p)))
	}
	subtree := func(p string) {
		fmt.Fprintf(&b, "(allow %s (subpath %s))\n", seen, quote(abs(p)))
		fmt.Fprintf(&b, "(allow file-read-data (subpath %s))\n", quote(abs(p)))
	}
	for _, p := range set.Trees() {
		subtree(p)
	}
	// A DOCUMENT is named by the directory that holds it and refused its
	// contents, since no key holds them, but where the set reads the directory's
	// Markdown as data or places the document itself. A generated subtree is
	// placed after, so it stays whole.
	unread, err := documentPattern(repo, "/.*")
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "(deny file-read-data (require-all (regex %s) (vnode-type REGULAR-FILE)))\n", unread)
	trees, flats := set.MarkdownRead()
	for _, read := range []struct {
		dirs    []string
		beneath string
	}{{trees, "/.*"}, {flats, "/[^/]+"}} {
		for _, p := range read.dirs {
			documents, err := documentPattern(abs(p), read.beneath)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "(allow file-read-data (regex %s))\n", documents)
		}
	}
	for _, p := range append(set.Files(), set.Texts()...) {
		if IsDocument(p) {
			fmt.Fprintf(&b, "(allow file-read-data (literal %s))\n", quote(abs(p)))
		}
	}
	for _, p := range set.Generated() {
		subtree(p)
	}
	// A REFUSED PATH comes after every allowance, and names file-read-data, so
	// it wins over them: its contents and its listing are refused, its
	// metadata is not.
	for _, p := range set.Refused() {
		fmt.Fprintf(&b, "(deny file-read-data (subpath %s))\n", quote(abs(p)))
	}
	// Reaching a placed path means looking up every directory above it, which
	// needs their existence and their metadata and nothing more: their listings
	// stay refused.
	for _, d := range set.Above() {
		fmt.Fprintf(&b, "(allow file-read-metadata file-test-existence (literal %s))\n", quote(abs(d)))
	}
	// The ancestors of the checkout itself are outside every denied root
	// unless one checkout sits inside another, so they are allowed too.
	for d := filepath.Dir(repo); ; d = filepath.Dir(d) {
		fmt.Fprintf(&b, "(allow file-read-metadata file-test-existence (literal %s))\n", quote(d))
		if d == filepath.Dir(d) {
			break
		}
	}
	return b.String(), nil
}

// A VITE CONFIG IS READ THROUGH A BUNDLE OF ITSELF. Vite 5 compiles a vite
// or vitest config with esbuild into "<config>.timestamp-<ms>-<hash>.mjs"
// beside it, imports that, and deletes it. The bundle is a function of the
// config (and what the config imports, all placed), so a unit reading a
// placed config may read its bundles, and no listing hashes their names:
// several units bundling one config at once would otherwise move each
// other's keys.
var (
	bundledConfigName = regexp.MustCompile(`^vite(st)?\.([^/]*\.)?config\.[cm]?[jt]s$`)
	configBundleName  = regexp.MustCompile(`\.[cm]?[jt]s\.timestamp-[0-9]+-[0-9a-f]+\.mjs$`)
)

// isBundledConfig reports whether a file name is a config vite bundles.
func isBundledConfig(name string) bool { return bundledConfigName.MatchString(name) }

// IsConfigBundle reports whether a file name is vite's transient bundle of a
// config.
func IsConfigBundle(name string) bool { return configBundleName.MatchString(name) }

// configBundlePattern is the profile regex matching the bundles of the
// config at abs.
func configBundlePattern(abs string) (string, error) {
	if strings.ContainsRune(abs, '"') {
		return "", fmt.Errorf("confine: %q has a double quote, which a profile pattern cannot spell", abs)
	}
	return `#"^` + regexp.QuoteMeta(abs) + `\.timestamp-[0-9]+-[0-9a-f]+\.mjs$"`, nil
}

// unsandboxedTools are the setuid programs a confined test may still run. The
// kernel refuses to exec a setuid binary inside a sandbox, so each runs
// outside it, and each is listed only because it reads no file of a checkout
// on its caller's behalf: ps lists processes (the integration harness reaps
// its runs with it).
var unsandboxedTools = []string{"/bin/ps"}

// entryPattern is the profile regex matching every direct entry of dir. The
// pattern is a raw #"..." literal, which cannot hold a double quote, so a
// directory whose path has one is refused rather than mis-spelled.
func entryPattern(dir string) (string, error) {
	if strings.ContainsRune(dir, '"') {
		return "", fmt.Errorf("confine: %q has a double quote, which a profile pattern cannot spell", dir)
	}
	return `#"^` + regexp.QuoteMeta(dir) + `/[^/]+$"`, nil
}

// documentPattern is the profile regex matching every document that beneath, a
// pattern of the path below dir, reaches.
func documentPattern(dir, beneath string) (string, error) {
	if strings.ContainsRune(dir, '"') {
		return "", fmt.Errorf("confine: %q has a double quote, which a profile pattern cannot spell", dir)
	}
	return `#"^` + regexp.QuoteMeta(dir) + beneath + regexp.QuoteMeta(documentSuffix) + `$"`, nil
}

// quote spells s as a profile string literal.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
