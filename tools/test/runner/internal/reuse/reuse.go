// Package reuse lets a run skip a suite whose every input is byte-identical to
// one an earlier run passed whole.
//
// A system's unit and integration suites run every OTHER system as a mock
// (AGENTS.md, "A system's integration tests run that system alone"), so what
// they can observe is exactly what they read: their own sources, the code they
// import, the files they open, the environment they are given and the
// toolchain that builds and runs them. The suite's KEY is a hash of all of it.
// A pass record stored under that key says "these bytes passed", which stays
// true on any branch, in any worktree, after any rebase and in any queue
// order, so reusing it needs no walk of history.
//
// THE INPUT SET IS ENFORCED, NOT TRUSTED. Every unit of a keyed suite runs
// under a seatbelt profile (confine.Profile) that denies every file read under the
// checkout except the suite's input set, in the unit's whole process tree, and
// under an environment holding only the variables the key covers (Confine). A
// test that reads anything else fails, so an input left off the set is a loud
// failure, never a stale pass.
package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/naming"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
	"zettel/testrun/testenv"
)

// Mode is how a run treats pass records.
type Mode int

const (
	// Reusing skips every keyed suite whose key has a record, and records
	// every keyed suite that passes whole.
	Reusing Mode = iota
	// NoReuse (--no-reuse) runs every selected suite, and still records the
	// keyed ones that pass whole: a full execution is a pass like any other.
	NoReuse
	// Targeted is a run narrowed below whole suites (a test-name filter): it
	// neither reuses nor records, because a pass of some of a suite's tests
	// says nothing about the rest.
	Targeted
)

// Logger is the run's canonical log (run.Log).
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Deps are a reuse decision's seams to the outside.
type Deps struct {
	// Repo is the checkout's root, resolved through symlinks.
	Repo string
	// DenyRoots are every checkout of the repository on the host (this one
	// included), resolved: the profile refuses reads under all of them.
	DenyRoots []string
	Store     Store
	// GoList lists what is asked and nothing beside, for a narrowed run.
	GoList GoLister
	// WholeGoList lists for a run of whole suites (WorkspaceGoList), and for
	// the placement check, which both ask about every Go module. nil lists each
	// through GoList.
	WholeGoList GoLister
	// Toolchain answers the versions a keyed suite of kind k is built and run
	// with.
	Toolchain func(k roster.Kind) (map[string]string, error)
	// HostFact answers one host fact a unit declares: the digest of what its
	// command prints (execHostFact).
	HostFact func(roster.HostFact) (string, error)
	// Environ is the environment the run's units inherit.
	Environ []string
	// Self is the testrun binary, which every confined unit re-executes.
	Self string
	// ProfileDir is where the run writes its suites' profiles.
	ProfileDir string
	// Probe answers whether a seatbelt sandbox can be applied (ProbeSandbox).
	Probe func() error
	// Ignored is what git ignores in the checkout (ExecIgnored): session
	// state and build output, which no input tree's key reads.
	Ignored Ignored
	// ListIgnored lists what git ignores in the checkout NOW (ExecIgnored).
	// A run's subjects are re-keyed with it, beside Ignored, when they are
	// recorded: a path git ignores that a unit made while the run ran (an
	// npm install's node_modules) is never an input, though Ignored, read
	// before the run, could not name it. REQUIRED to record.
	ListIgnored func() (Ignored, error)
	// IgnoredAmong answers which of the repository-relative paths git ignores,
	// whether or not they still exist (gitinfo.Ignores). REQUIRED to record.
	IgnoredAmong func(paths []string) ([]string, error)
	// Bindings is the generated protobuf code's symbols, which every key reads
	// that code by, as the decision phase started (StartDeciding).
	Bindings *Bindings
	// ReadBindings reads those symbols NOW (ReadBindings). A run's subjects
	// are re-keyed with what it answers after they ran, so generated code
	// written meanwhile moves their keys. REQUIRED to decide and to record.
	ReadBindings func() (*Bindings, error)
	// Head answers the checkout's branch, commit and whether its files
	// differ from that commit.
	Head func() (branch, commit string, dirty bool, err error)
	Now  func() time.Time
	Log  Logger
	// Hashes is the decision phase's cache, which every suite's units are
	// keyed through (HashCache); nil reads every input for each. The recording
	// keys nothing through it, and reads in it only which paths were there.
	Hashes *HashCache
}

// listingWhole is d listing for a run of whole suites.
func (d Deps) listingWhole() Deps {
	if d.WholeGoList != nil {
		d.GoList = d.WholeGoList
	}
	return d
}

// maxWhyEntries bounds how many changed inputs a reason names.
const maxWhyEntries = 4

func nameEntries(names []string) string { return naming.First(maxWhyEntries, names) }

// SuiteInputs is a keyed suite's ENVELOPE: everything any of its units, and
// the infra units serving them, read -- its build graph, the programs its
// tests run, and every input its Reuse declares, each unit's included. The
// infra units run under its profile, a whole-suite unit (a script or e2e
// suite) is keyed on it, and the placement check places it. The runner's own
// code is each unit's alone (runnerCode).
func SuiteInputs(d Deps, s roster.Suite) (*confine.InputSet, error) {
	if s.Reuse == nil {
		return nil, fmt.Errorf("reuse: %s declares no reuse", s.Name)
	}
	set := confine.NewInputSet()
	switch s.Kind {
	case roster.SourceCheck:
		if err := placeRosterPath(d, set, s.Path, false); err != nil {
			return nil, err
		}
		for _, dir := range s.Sources.Dirs {
			if err := addSuiteTree(d, set, dir); err != nil {
				return nil, err
			}
		}
	case roster.Script, roster.SplitScript:
		// A script suite reads its script, the scripts it names
		// (addScriptGraph) and what its Reuse declares.
		if err := placeRosterPath(d, set, s.Path, false); err != nil {
			return nil, err
		}
		if len(s.Reuse.Scripts) > 0 {
			if err := addScriptGraph(d, set, s.Path, s.Reuse.Inputs, s.Reuse.Scripts); err != nil {
				return nil, fmt.Errorf("reuse: %s's scripts: %w", s.Name, err)
			}
		}
		if s.NpmDeps != "" {
			deps := &roster.Reuse{
				Inputs:    []string{s.NpmDeps + "/package-lock.json"},
				Generated: []string{s.NpmDeps + "/node_modules/"},
			}
			if err := addDeclared(d, set, s.Kind, deps); err != nil {
				return nil, fmt.Errorf("reuse: %s's npm deps: %w", s.Name, err)
			}
		}
	case roster.GoModule, roster.E2E:
		dir := roster.Resolve(d.Repo, s.Path)
		rel, inside, err := relInside(d.Repo, dir)
		if err != nil {
			return nil, err
		}
		if !inside {
			return nil, fmt.Errorf("reuse: %s's module %s is outside the checkout", s.Name, dir)
		}
		if err := AddPatternWalk(set, d.Repo, rel); err != nil {
			return nil, err
		}
		// The unit builds and vets the module itself, inside its confinement.
		if err := AddWorkspace(set, d.Repo); err != nil {
			return nil, err
		}
		for _, tags := range listingTags(s) {
			pkgs, err := d.GoList(dir, tags, true, everyPackage)
			if err != nil {
				return nil, err
			}
			if err := AddGoPackages(set, d.Repo, pkgs); err != nil {
				return nil, err
			}
		}
	case roster.Vitest:
		// A TypeScript package reads its whole tree (sources, tests, configs,
		// package-lock.json), the runner's vitest reporter, and what its
		// Reuse declares beyond it (the generated bindings, the shared
		// logging module); its node_modules is declared Generated.
		if err := addSuiteTree(d, set, s.Path); err != nil {
			return nil, err
		}
		if err := addRunnerDir(d, set, "tools/test/runner/vitest"); err != nil {
			return nil, err
		}
	case roster.ERT:
		// The Emacs suite reads its whole tree, the runner's ERT driver, and
		// builds the fake daemon its tests talk to (a Go program in its tree,
		// whose build graph reaches the generated Go bindings).
		if err := addSuiteTree(d, set, s.Path); err != nil {
			return nil, err
		}
		if err := addRunnerDir(d, set, "tools/test/runner/ert"); err != nil {
			return nil, err
		}
		if err := AddWorkspace(set, d.Repo); err != nil {
			return nil, err
		}
		pkgs, err := d.GoList(filepath.Join(roster.Resolve(d.Repo, s.Path), "testsupport", "fakedaemon"), "", false, ".")
		if err != nil {
			return nil, err
		}
		if err := AddGoPackages(set, d.Repo, pkgs); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("reuse: %s is a kind of suite whose inputs this runner cannot derive", s.Name)
	}
	if err := addPrograms(d, set, s); err != nil {
		return nil, err
	}
	if err := addDeclared(d, set, s.Kind, s.Reuse); err != nil {
		return nil, fmt.Errorf("reuse: %s: %w", s.Name, err)
	}
	if err := addDeclaredImports(d, set, s.Reuse.Imports); err != nil {
		return nil, fmt.Errorf("reuse: %s's imports: %w", s.Name, err)
	}
	named := keysOf(s.Reuse.Units)
	maps.Copy(named, keysOf(s.Reuse.Markdown))
	for _, unit := range sortedKeys(named) {
		if err := addUnitDeclared(d, set, s, unit); err != nil {
			return nil, fmt.Errorf("reuse: %s's unit %s: %w", s.Name, unit, err)
		}
	}
	if runsNode(s) {
		scopes, err := newScope(d, NewImportGraph(d.Repo))
		if err != nil {
			return nil, err
		}
		if err := scopes.add(set); err != nil {
			return nil, fmt.Errorf("reuse: %s's scope: %w", s.Name, err)
		}
	}
	return set, nil
}

// sortedKeys is m's keys, sorted.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// addSuiteTree places a suite's own directory (a roster path) as a hashed
// subtree.
func addSuiteTree(d Deps, set *confine.InputSet, p string) error {
	rel, _, err := RepoPath(d, p)
	if err != nil {
		return err
	}
	return set.AddTree(rel)
}

// addRunnerDir places one of the runner's per-kind directories (its vitest
// reporter, its ERT driver) flat.
func addRunnerDir(d Deps, set *confine.InputSet, p string) error {
	rel, _, err := RepoPath(d, p)
	if err != nil {
		return err
	}
	return set.AddFlatDir(rel)
}

// addPrograms places the build graph of every shared program the suite's
// tests run, each once (addProgramGraphs).
func addPrograms(d Deps, set *confine.InputSet, s roster.Suite) error {
	names := map[string]bool{}
	for _, ps := range s.Programs {
		for _, p := range ps {
			names[p] = true
		}
	}
	return addProgramGraphs(d, set, s, sortedKeys(names), AddGoPackages)
}

// RepoPath resolves a roster path (module-relative, or repository-relative
// with a leading "/") to a repository-relative one, and whether it names a
// subtree (a trailing "/").
func RepoPath(d Deps, p string) (string, bool, error) {
	tree := strings.HasSuffix(p, "/")
	rel, err := filepath.Rel(d.Repo, roster.Resolve(d.Repo, p))
	if err != nil {
		return "", false, err
	}
	c, err := confine.Clean(filepath.ToSlash(rel))
	if err != nil {
		return "", false, fmt.Errorf("the roster path %q: %w", p, err)
	}
	return c, tree, nil
}

// addDeclared places what r declares every unit of a suite of kind reads: its
// Inputs, hashed, its Generated subtrees, readable, its Lookups, wherever a file
// is there, and the Markdown that is data to every unit.
func addDeclared(d Deps, set *confine.InputSet, kind roster.Kind, r *roster.Reuse) error {
	if err := addInputs(d, set, kind, r.Inputs); err != nil {
		return err
	}
	for _, p := range r.Generated {
		rel, tree, err := RepoPath(d, p)
		if err != nil {
			return err
		}
		if !tree {
			return fmt.Errorf("the generated path %q is not a subtree (end it with /)", p)
		}
		if err := set.AddGenerated(rel); err != nil {
			return err
		}
	}
	if err := addMarkdown(d, set, r.Markdown[""]); err != nil {
		return err
	}
	graph := NewImportGraph(d.Repo)
	for _, p := range r.Lookups {
		rel, tree, err := RepoPath(d, p)
		if err != nil {
			return err
		}
		if tree {
			return fmt.Errorf("the lookup %q is a subtree, and a tool looks for a file", p)
		}
		if err := graph.addLookup(set, rel); err != nil {
			return err
		}
	}
	return nil
}

// addUnitDeclared places what s declares its unit named name reads beyond what
// every unit does (addDeclared).
func addUnitDeclared(d Deps, set *confine.InputSet, s roster.Suite, name string) error {
	if err := addInputs(d, set, s.Kind, s.Reuse.Units[name]); err != nil {
		return err
	}
	return addMarkdown(d, set, s.Reuse.Markdown[name])
}

// addMarkdown places directories whose Markdown is data (roster.Reuse.Markdown),
// each of which must hold some.
func addMarkdown(d Deps, set *confine.InputSet, dirs []string) error {
	for _, p := range dirs {
		rel, _, err := RepoPath(d, p)
		if err != nil {
			return err
		}
		if err := holdsMarkdown(d, rel); err != nil {
			return err
		}
		if err := set.AddMarkdown(rel); err != nil {
			return err
		}
	}
	return nil
}

// NoMarkdownError is a directory of Reuse.Markdown that holds no document. Like a
// missing input it is a defect of the checkout, and fails its suite alone.
type NoMarkdownError struct {
	// Dir is the repository-relative directory.
	Dir string
}

func (e *NoMarkdownError) Error() string {
	return fmt.Sprintf("reuse: the roster declares that the Markdown of %s/ is read as data, and it holds none (Reuse.Markdown)", e.Dir)
}

func (e *NoMarkdownError) suiteDefect() {}

// holdsMarkdown refuses the repository-relative directory dir when no document
// lies in it, but for what git ignores.
func holdsMarkdown(d Deps, dir string) error {
	found := false
	err := filepath.WalkDir(filepath.Join(d.Repo, filepath.FromSlash(dir)), func(abs string, e fs.DirEntry, err error) error {
		if err != nil {
			return placedErr("look for the Markdown of", dir, err)
		}
		rel, err := filepath.Rel(d.Repo, abs)
		if err != nil {
			return err
		}
		switch rel = filepath.ToSlash(rel); {
		case d.Ignored.Has(rel) && e.IsDir():
			return fs.SkipDir
		case !d.Ignored.Has(rel) && e.Type().IsRegular() && confine.IsDocument(rel):
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if err == nil && !found {
		return &NoMarkdownError{Dir: dir}
	}
	return err
}

// addInputs places the input paths a suite of kind declares. A module resolver
// (esbuild, node) lists a file's directory to find it, so a declared file's
// directory listing is read too, and hashed. Emacs opens a file by its name:
// an ERT suite that lists a directory declares it, so a file added beside a
// declared one reruns nothing, and a listing nobody declared is refused.
func addInputs(d Deps, set *confine.InputSet, kind roster.Kind, paths []string) error {
	for _, p := range paths {
		if err := placeRosterPath(d, set, p, kind != roster.ERT); err != nil {
			return err
		}
	}
	return nil
}

// placeRosterPath places one roster path in set: a subtree when it ends in
// "/", else one file, and with listDir also the file's directory listing.
func placeRosterPath(d Deps, set *confine.InputSet, p string, listDir bool) error {
	rel, tree, err := RepoPath(d, p)
	if err != nil {
		return err
	}
	if tree {
		return set.AddTree(rel)
	}
	// A directory named without the "/" of a subtree is its listing alone:
	// a scan that lists it, or looks up what is in it, reads nothing more.
	if info, err := os.Stat(filepath.Join(d.Repo, filepath.FromSlash(rel))); err == nil && info.IsDir() {
		return set.AddDir(rel)
	}
	if listDir {
		return errors.Join(set.AddFile(rel), set.AddDir(path.Dir(rel)))
	}
	return set.AddFile(rel)
}

// Source names the checkout state a record passed on, never claiming a commit
// holds bytes it does not: a dirty checkout's record says so.
func Source(r Record) string {
	commit := r.Commit
	if len(commit) > 10 {
		commit = commit[:10]
	}
	if r.Dirty {
		return fmt.Sprintf("%s %s with uncommitted changes", r.Branch, commit)
	}
	return fmt.Sprintf("%s %s", r.Branch, commit)
}

// Runner is the run's reuse seam over the real host: Deps, and the checkout's
// file list for the placement check.
type Runner struct {
	Deps  Deps
	Files func() ([]string, error)
	// IgnoredList is the file StartDeciding names what git ignores in, for
	// the suites whose tests read sources alone (testenv.IgnoredFile).
	IgnoredList string
}

// StartDeciding starts the run's decision phase, once every suite is built
// and before the first is decided.
//
// A BUILD CHANGES THE CHECKOUT: it installs a package's node_modules, under a
// lock directory beside it, and lists tests through a vitest that keeps a
// cache of its own. All of it is ignored by git, though no list read before
// the builds names what they made. So what git ignores is read here, for the
// keys, the profiles and the list the units are handed alike, and the phase's
// cache starts empty here, holding nothing a build then removes.
func (r *Runner) StartDeciding() error {
	if r.Deps.ListIgnored == nil {
		return errors.New("reuse: start deciding: no ListIgnored to read what git ignores now")
	}
	ignored, err := r.Deps.ListIgnored()
	if err != nil {
		return fmt.Errorf("reuse: start deciding: %w", err)
	}
	if err := testenv.WriteIgnored(r.IgnoredList, testenv.IgnoredList{Repo: r.Deps.Repo, Ignored: ignored}); err != nil {
		return fmt.Errorf("reuse: start deciding: %w", err)
	}
	if r.Deps.ReadBindings == nil {
		return errors.New("reuse: start deciding: no ReadBindings to read the generated protobuf code by")
	}
	bindings, err := r.Deps.ReadBindings()
	if err != nil {
		return fmt.Errorf("reuse: start deciding: %w", err)
	}
	r.Deps.Ignored, r.Deps.Bindings, r.Deps.Hashes = ignored, bindings, NewHashCache()
	return nil
}

// Probe is whether this host can confine a unit (Deps.Probe), asked once
// per run: nil when it can.
func (r Runner) Probe() error { return r.Deps.Probe() }

// Decide cuts suite s, whose units the run built as u, into its reuse units
// (Derive) and decides which this run reuses (Decide). sandboxErr is the
// run's Probe answer. The decision phase has started (StartDeciding).
func (r Runner) Decide(s roster.Suite, u suites.Units, mode Mode, sandboxErr error) (SuiteVerdict, error) {
	if r.Deps.Hashes == nil {
		panic(fmt.Sprintf("reuse: %s is decided before StartDeciding", s.Name))
	}
	d := r.Deps
	if mode != Targeted {
		d = d.listingWhole()
	}
	su, err := Derive(d, s, u, mode != Targeted)
	if err != nil {
		return SuiteVerdict{}, err
	}
	return Decide(d, su, mode, sandboxErr)
}

// Unplaced is every file of the checkout that no region places. It places
// the envelope of every keyed suite of the roster, selected or not, reusing
// the envelopes verdicts already hold.
func (r Runner) Unplaced(verdicts []SuiteVerdict) ([]string, error) {
	sets := map[string]*confine.InputSet{}
	for _, v := range verdicts {
		if v.Envelope != nil {
			sets[v.Suite.Name] = v.Envelope
		}
	}
	for _, s := range roster.Suites {
		if s.Reuse == nil || sets[s.Name] != nil {
			continue
		}
		set, err := SuiteInputs(r.Deps.listingWhole(), s)
		if err != nil {
			return nil, fmt.Errorf("reuse: derive %s's inputs for the placement check: %w", s.Name, err)
		}
		sets[s.Name] = set
	}
	regions, err := BuildRegions(r.Deps, roster.Suites, roster.AlwaysRunRegions, roster.ReadByNoSuite, sets)
	if err != nil {
		return nil, err
	}
	files, err := r.Files()
	if err != nil {
		return nil, err
	}
	return regions.Unplaced(files), nil
}

// Confine is Confine with r's runner binary.
func (r Runner) Confine(v SuiteVerdict, u suites.Units) suites.Units {
	return Confine(r.Deps.Self, r.Deps.Repo, v, u)
}

// Record is RecordOutcomes over r's Deps.
func (r Runner) Record(mode Mode, verdicts []SuiteVerdict, results []run.Result) error {
	return RecordOutcomes(r.Deps, mode, verdicts, results)
}

// keyEnv is what this run's keys are computed with, through CACHE.
func (d Deps) keyEnv(cache *HashCache) KeyEnv {
	return KeyEnv{Cache: cache, Ignored: d.Ignored, Bindings: d.Bindings}
}
