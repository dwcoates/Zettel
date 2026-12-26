package suites

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"zettel/logging/zettelhome"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
)

// ertAggregator is the file whose load list IS the ERT roster.
const ertAggregator = "test-zettel.el"

var ertLoadLine = regexp.MustCompile(`\(load \(expand-file-name "(test-[^"]+\.el)" dir\)`)

// ertHelpers is the shared helpers file every ERT chunk loads first.
const ertHelpers = "test-helpers.el"

// ERTFiles answers ERT suite s's files in lispDir (its resolved Path), in the
// order its chunks load them. A suite with its own glob (roster.Suite.ERTFiles) runs exactly the
// files it matches, in name order, beside the helpers it loads but does not
// run. Any other runs every file the aggregator loads, the helpers included,
// and refuses an aggregator that loads a file another ERT suite of the same
// directory runs: that file would run in both.
func ERTFiles(lispDir string, s roster.Suite) (items []string, err error) {
	if s.ERTFiles != "" {
		matches, err := filepath.Glob(filepath.Join(lispDir, s.ERTFiles))
		if err != nil {
			return nil, fmt.Errorf("suites: %s's files %q: %w", s.Name, s.ERTFiles, err)
		}
		for _, m := range matches {
			items = append(items, filepath.Base(m))
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("suites: %s's files %q match nothing in %s", s.Name, s.ERTFiles, lispDir)
		}
		sort.Strings(items)
		return items, nil
	}
	files, err := ERTRoster(lispDir)
	if err != nil {
		return nil, err
	}
	for _, other := range roster.Suites {
		if other.Kind != roster.ERT || other.ERTFiles == "" || other.Path != s.Path {
			continue
		}
		for _, f := range files {
			ok, err := filepath.Match(other.ERTFiles, f)
			if err != nil {
				return nil, fmt.Errorf("suites: %s's files %q: %w", other.Name, other.ERTFiles, err)
			}
			if ok {
				return nil, fmt.Errorf("suites: %s loads %s, which the %s suite runs: a file runs in one ERT suite alone", filepath.Join(lispDir, ertAggregator), f, other.Name)
			}
		}
	}
	return files, nil
}

// ERTRoster is every test file the aggregator loads, in its order.
func ERTRoster(lispDir string) ([]string, error) {
	path := filepath.Join(lispDir, ertAggregator)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("suites: read the ERT aggregator: %w", err)
	}
	var files []string
	seen := map[string]bool{}
	for _, m := range ertLoadLine.FindAllSubmatch(data, -1) {
		f := string(m[1])
		if seen[f] {
			return nil, fmt.Errorf("suites: %s loads %s twice", path, f)
		}
		seen[f] = true
		files = append(files, f)
	}
	if len(files) == 0 || files[0] != ertHelpers {
		return nil, fmt.Errorf("suites: %s must load test-helpers.el first and then every test file; found %v", path, files)
	}
	return files, nil
}

// ELNCacheEnv names the directory every ERT Emacs that runs or lists tests keeps
// its native code in, to the driver (testrun/ert/driver.el, "NATIVE CODE IS KEPT ACROSS
// PROCESSES"). Set in the runner's own environment, it is what
// ELNCache answers, for tests.
const ELNCacheEnv = "ZETTEL_TEST_ELN_CACHE"

// ELNCache is the host's one directory of the ERT suites' native code, shared
// by every run and checkout: what is in it depends on the Emacs build alone,
// which Emacs itself names a subdirectory for.
func ELNCache() (string, error) {
	if p := os.Getenv(ELNCacheEnv); p != "" {
		return p, nil
	}
	home, err := zettelhome.Resolve()
	if err != nil {
		return "", fmt.Errorf("suites: find the ERT suites' native code cache: %w", err)
	}
	return home.Path("test-eln-cache"), nil
}

func ertUnits(l Layout, s roster.Suite) (Units, error) {
	lispDir := l.resolve(s.Path)
	items, err := ERTFiles(lispDir, s)
	if err != nil {
		return Units{}, err
	}
	eln, err := ELNCache()
	if err != nil {
		return Units{}, err
	}
	fakeDir := filepath.Join(lispDir, "testsupport", "fakedaemon")
	fake := filepath.Join(l.Work, "ert", "fakedaemon")
	build := goToolSpec(s.Name+":fakedaemon", s.Name, fakeDir,
		// -buildvcs=false: a test build never asks git to stamp the binary
		// (no test runs real git, owner rule).
		[]string{"go", "build", "-buildvcs=false", "-o", fake, "."}, "GOPROXY=off")
	takes, err := takesFakeDaemon(lispDir, items)
	if err != nil {
		return Units{}, err
	}
	takesFake := func(f string) bool { return takes[f] }
	driver := filepath.Join(l.Repo, "testrun", "ert", "driver.el")
	image := filepath.Join(l.Work, "ert", s.Name+".pdmp")
	dump := spec(s.Name+":image", s.Name, lispDir,
		[]string{"emacs", "-batch", "-Q", "-l", driver, "-l", filepath.Join(l.Repo, "testrun", "ert", "image.el"),
			"--eval", fmt.Sprintf("(zettel-workspace-testrun-ert-dump %s %s)", strconv.Quote(lispDir+"/"), strconv.Quote(image))})
	// START is the Emacs a chunk runs in: one that loads the driver, or the
	// run's image, which holds it.
	started := func(start []string, id string, chunk []string, byItem map[string][]string) run.Spec {
		// Its files load in the suite's order, whatever order they were
		// planned in.
		items := slices.SortedFunc(slices.Values(chunk), func(a, b string) int { return cmp.Compare(slices.Index(items, a), slices.Index(items, b)) })
		form := "(zettel-workspace-testrun-ert " + strconv.Quote(lispDir+"/") + " " + lispList(items)
		if names := lispNamesByFile(items, byItem); names != "" {
			form += " " + names
		}
		form += ")"
		daemon := noFakeDaemon
		if slices.ContainsFunc(items, takesFake) {
			daemon = fake
		}
		sp := spec(id, s.Name, lispDir,
			append(slices.Clone(start), "--eval", form),
			fakeDaemonEnv+"="+daemon, ELNCacheEnv+"="+eln)
		sp.Items = func(out []byte) (map[string]float64, error) { return unitout.ParseItemLines(out, items) }
		sp.Tests = func(out []byte, _ bool) ([]unitout.Test, error) { return unitout.ParseERT(s.Name, out) }
		return sp
	}
	named := func(id string, items []string, byItem map[string][]string) run.Spec {
		return started([]string{"emacs", "-batch", "-Q", "-l", driver}, id, items, byItem)
	}
	chunk := func(id string, items []string) run.Spec { return named(id, items, nil) }
	prepared := &Prepared{Unit: dump, Chunk: func(id string, items []string) run.Spec {
		return started([]string{"emacs", "--dump-file", image, "-batch", "-Q"}, id, items, nil)
	}}
	splits := batchSplits(s.Name, s.Name, BatchFiles(items, ERTArea, ertRunsAlone(s), PooledArea, s.Batching()), chunk, named)
	var atomic []run.Spec
	for i := range splits {
		splits[i].Prepared = prepared
		if slices.ContainsFunc(splits[i].Items, takesFake) {
			splits[i].Deps = []string{build.ID}
			splits[i].ItemDeps = map[string][]string{}
			for _, f := range splits[i].Items {
				if takesFake(f) {
					splits[i].ItemDeps[f] = []string{build.ID}
				}
			}
			atomic = []run.Spec{build}
		}
		// THE DRIVER SCOPES EACH FILE'S NAMES TO THAT FILE, so two named
		// files of one batch share a chunk (2026-11-13: two -ert FILE=NAMES
		// flags checked every name against each file).
		splits[i].ScopesNamesPerItem = true
	}
	return Units{Atomic: atomic, Splits: splits}, nil
}

// ertRunsAlone answers whether an ERT file runs in a batch of its own: one the
// roster never reuses, or one it declares inputs for (Reuse.Units). A batch's
// sandbox allows what any file of it declares, and nothing records what each
// ERT file reads, so a batch-mate that read that data undeclared would pass, and
// its pass be reused after the data changed. Alone, the file costs one more
// Emacs start, about 0.3s (2026-12-26), when it reruns. Vitest records each
// file's reads (reuse.batchreads.go), so its declared files stay batched.
func ertRunsAlone(s roster.Suite) func(string) bool {
	never := neverReused(s)
	return func(f string) bool {
		if never(f) {
			return true
		}
		if s.Reuse == nil {
			return false
		}
		_, declares := s.Reuse.Units[f]
		return declares
	}
}

// fakeDaemonHarness is how a test file takes the harness that talks to the
// fake daemon.
var fakeDaemonHarness = regexp.MustCompile(`(?m)^\(require 'test-integration-helpers[\s)]`)

// fakeDaemonEnv names the built fake daemon to a chunk, which then never
// builds one (lisp/test-integration-helpers.el).
const fakeDaemonEnv = "ZETTEL_ITEST_FAKEDAEMON"

// noFakeDaemon stands in for the fake daemon's path where no file of a chunk
// takes that harness. It names nothing, so a file that took the harness in a
// form fakeDaemonHarness misses fails every time, never only when it runs
// before another batch's build ends.
const noFakeDaemon = "/nonexistent/no-file-of-this-chunk-takes-the-fake-daemon-harness"

// takesFakeDaemon is which of FILES in lispDir take that harness. A batch of
// none waits for no build of the fake daemon, and a suite of none builds
// none: the ert-rules suite spent a sixth of its CPU on one no rule test
// starts (2026-12-23).
func takesFakeDaemon(lispDir string, files []string) (map[string]bool, error) {
	takes := map[string]bool{}
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join(lispDir, f))
		if err != nil {
			return nil, fmt.Errorf("suites: read whether %s talks to the fake daemon: %w", f, err)
		}
		takes[f] = fakeDaemonHarness.Match(src)
	}
	return takes, nil
}

// lispNamesByFile is the driver's NAMES argument: an alist of each named
// item of ITEMS to its test symbols, in ITEMS' order, or "" when no item is
// named. An item with no entry runs whole.
func lispNamesByFile(items []string, byItem map[string][]string) string {
	var entries []string
	for _, item := range items {
		if names := byItem[item]; len(names) > 0 {
			entries = append(entries, "(cons "+strconv.Quote(item)+" "+lispSymbols(names)+")")
		}
	}
	if len(entries) == 0 {
		return ""
	}
	return "(list " + strings.Join(entries, " ") + ")"
}

// lispSymbols is a quoted list of symbols, each name interned exactly.
func lispSymbols(names []string) string {
	q := make([]string, len(names))
	for i, name := range names {
		q[i] = "(intern " + strconv.Quote(name) + ")"
	}
	return "(list " + strings.Join(q, " ") + ")"
}

func lispList(items []string) string {
	q := make([]string, len(items))
	for i, it := range items {
		q[i] = strconv.Quote(it)
	}
	return "'(" + strings.Join(q, " ") + ")"
}
