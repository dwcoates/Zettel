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
)

// ERT LOADS. Every ERT file loads the test helpers first, and the helpers
// load the module's loader.el, which loads every lisp module it names; a
// file may load a sibling beside them. The scan reads those names.
//
// THE SCAN MUST MISS NOTHING, since a miss need not fail: a file runs confined
// to what it and its batch-mates read together, so a read the scan missed is
// refused only when no batch-mate has it. What the roster declares for a file is
// never a batch-mate's, since such a file runs alone (suites.ertRunsAlone). What
// a batch-mate can still hide is only what this scan finds for it: a lisp file or
// a generated Go file it names, or, where it names ertDaemonHelpers, the
// directories the fake daemon is built from, generated ones among them. The rules
// in src/emacs/lisp/test-rules-suites.el hold the helpers and the generated .pb.go files to
// the spellings read here; no rule finds another lisp file named without its
// ".el" or put together from parts.

// ertHelpers is the file every ERT unit loads before its own
// (tools/test/runner/ert/driver.el).
const ertHelpers = "test-helpers.el"

// ertDaemonHelpers is the file through which an ERT file starts the fake
// daemon.
const ertDaemonHelpers = "test-integration-helpers.el"

// loadModulePattern finds loader.el's `(zettel-workspace--load-module "NAME")`.
var loadModulePattern = regexp.MustCompile(`\(zettel-workspace--load-module\s+"([^"]+)"\)`)

// elFileLiteral finds a quoted lisp file name, whatever directory it is spelled
// under ("src/emacs/lisp/x.el", "../lisp/x.el"). One of another directory whose name a file
// of the suite's shares is taken too: an input too many, never one too few.
var elFileLiteral = regexp.MustCompile(`"(?:[^"\s]*/)?([A-Za-z0-9_.-]+\.el)"`)

// goBindingLiteral finds a quoted generated Go file, spelled under
// ertGoBindings as the reader in test-helpers.el takes it
// (zettel-workspace-test--generated-go-text).
var goBindingLiteral = regexp.MustCompile(`"([a-z0-9_]+(?:/[a-z0-9_]+)+(?:\.[a-z0-9]+)*\.go)"`)

// ertGoBindings is the tree the generated Go files an ERT file names are in.
const ertGoBindings = "src/proto/gen/go"

// ERTModuleSources is what every ERT file of the suite in lispRel
// (repository-relative) loads before its own: the helpers, the module's
// loader.el in lispRel, and every module it loads, sorted.
func ERTModuleSources(repo, lispRel string) ([]string, error) {
	loader := path.Join(lispRel, "loader.el")
	src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(loader)))
	if err != nil {
		return nil, fmt.Errorf("reuse: read %s: %w", loader, err)
	}
	out := []string{loader}
	for _, m := range loadModulePattern.FindAllSubmatch(src, -1) {
		f := path.Join(lispRel, string(m[1])+".el")
		if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(f))); err != nil {
			return nil, fmt.Errorf("reuse: %s loads the module %s: %w", loader, m[1], err)
		}
		out = append(out, f)
	}
	helpers, err := ERTFileLoads(repo, lispRel, ertHelpers, out)
	if err != nil {
		return nil, err
	}
	out = append(out, helpers...)
	sort.Strings(out)
	return dedupe(out), nil
}

// ERTFileLoads is file (a name in lispRel) and every lisp file of lispRel it
// names, itself or through a file it names, sorted. The files of loaded
// (repository-relative), which the caller has already, are not read for names
// of their own.
func ERTFileLoads(repo, lispRel, file string, loaded []string) ([]string, error) {
	first := path.Join(lispRel, file)
	out, seen := []string{first}, map[string]bool{first: true}
	for i := 0; i < len(out); i++ {
		if i > 0 && slices.Contains(loaded, out[i]) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(out[i])))
		if err != nil {
			return nil, fmt.Errorf("reuse: read %s: %w", out[i], err)
		}
		for _, m := range elFileLiteral.FindAllSubmatch(src, -1) {
			f := path.Join(lispRel, string(m[1]))
			if seen[f] {
				continue
			}
			if info, err := os.Stat(filepath.Join(repo, filepath.FromSlash(f))); err == nil && info.Mode().IsRegular() {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// ERTGoTexts is every generated Go file that the files (repository-relative)
// name and so read as text, sorted. A name the checkout does not hold is left
// out: a test may name one to see it refused.
func ERTGoTexts(repo string, files []string) ([]string, error) {
	var out []string
	for _, p := range files {
		src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(p)))
		if err != nil {
			return nil, fmt.Errorf("reuse: read %s: %w", p, err)
		}
		for _, m := range goBindingLiteral.FindAllSubmatch(src, -1) {
			f := path.Join(ertGoBindings, string(m[1]))
			switch _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(f))); {
			case err == nil:
				out = append(out, f)
			case !errors.Is(err, fs.ErrNotExist):
				return nil, fmt.Errorf("reuse: %s names %s: %w", p, f, err)
			}
		}
	}
	sort.Strings(out)
	return dedupe(out), nil
}

// dedupe drops repeats from a sorted list.
func dedupe(sorted []string) []string {
	var out []string
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}
